package gcptarget

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
	"github.com/statik/site-reliability-clanker/internal/store"
)

const (
	plannerAccount = "clanker-sandbox-planner@fixture-project.iam.gserviceaccount.com"
	applierAccount = "clanker-sandbox-apply-30@fixture-project.iam.gserviceaccount.com"
	coreToken      = "ya29.fixture-token-of-the-core"
	plannerToken   = "ya29.fixture-token-of-the-planner"
	applierToken   = "ya29.fixture-token-of-the-applier"
	grantID        = "G-9f3c1e7a2b4d"
)

// minted is the time at which the stand-in mints each token.
var minted = time.Date(2026, 12, 7, 21, 0, 0, 0, time.UTC)

// The issuer is the issuer of the broker on Google Cloud.
var _ broker.Issuer = Credentials{}

// coreSource gives the token of the core and counts the calls.
type coreSource struct {
	token string
	err   error
	calls int
}

func (s *coreSource) Token() (*oauth2.Token, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return &oauth2.Token{AccessToken: s.token, TokenType: "Bearer"}, nil
}

// recorder keeps the audit events.
type recorder struct {
	events []audit.Event
	err    error
}

func (r *recorder) record(e audit.Event) error {
	r.events = append(r.events, e)
	return r.err
}

// standIn is IAM Credentials on this machine. It takes the token of the core only and mints
// a token for the planner and for the applier of 30-data.
func standIn(t *testing.T) *gcptest.Project {
	t.Helper()
	return gcptest.Start(t, &gcptest.Project{Token: coreToken, MintTime: minted,
		AccessTokens: map[string]string{plannerAccount: plannerToken,
			applierAccount: applierToken}})
}

// issuer is the issuer of the environment sandbox, which calls the stand-in at endpoint.
func issuer(endpoint string, core *coreSource, r *recorder) Credentials {
	return Credentials{Endpoint: endpoint, Client: &http.Client{Timeout: 5 * time.Second},
		Core: core, Project: gcptest.DefaultID, Record: r.record,
		Accounts: map[string]string{"planner": plannerAccount, "applier-30-data": applierAccount}}
}

func iamCredentials(project *gcptest.Project) string { return project.URL() + "/iamcredentials/" }

func grantOf(env, identity string) broker.Grant {
	return broker.Grant{ID: grantID, WorkItem: "WI-0142", Env: env, Layer: "30-data",
		Identity: identity, Kind: broker.KindApply, Commit: "9f3c1e7",
		PlanSHA256: "5b1d0123456789abcdefe02a", Approvers: []string{"approver.one@example.com"},
		Expires: store.FormatTime(minted.Add(time.Hour))}
}

func applyGrant() broker.Grant { return grantOf("sandbox", "applier-30-data") }

// body decodes the body of a call.
func body(t *testing.T, call gcptest.Call) map[string]any {
	t.Helper()
	decoded := map[string]any{}
	if err := json.Unmarshal(call.Body, &decoded); err != nil {
		t.Fatalf("body %s: %v", call.Body, err)
	}
	return decoded
}

func TestIssueAsksForATokenOfTheAccountOfTheIdentityWithTheTokenOfTheCore(t *testing.T) {
	project, core := standIn(t), &coreSource{token: coreToken}
	cred, err := issuer(iamCredentials(project), core, &recorder{}).Issue(context.Background(),
		applyGrant(), 20*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	calls := project.Calls("")
	if len(calls) != 1 || calls[0].Method != gcptest.MethodGenerateAccessToken {
		t.Fatalf("calls = %+v, want one generateAccessToken", calls)
	}
	if want := "/iamcredentials/v1/projects/-/serviceAccounts/" + applierAccount +
		":generateAccessToken"; calls[0].Path != want {
		t.Errorf("path = %s, want %s", calls[0].Path, want)
	}
	if calls[0].Token != coreToken {
		t.Errorf("bearer token = %q, want the token of the core", calls[0].Token)
	}
	want := map[string]any{"delegates": []any{}, "lifetime": "1200s",
		"scope": []any{"https://www.googleapis.com/auth/cloud-platform"}}
	if got := body(t, calls[0]); !reflect.DeepEqual(got, want) {
		t.Errorf("body = %v, want %v", got, want)
	}
	if cred.GCP == nil || cred.GCP.AccessToken != applierToken ||
		cred.GCP.ServiceAccount != applierAccount ||
		!cred.GCP.Expires.Equal(minted.Add(20*time.Minute)) {
		t.Fatalf("credential = %v", cred.GCP)
	}
	if cred.AWS != nil || cred.KubeConfig != "" {
		t.Fatal("a Google token has no AWS keys and no kubeconfig")
	}
}

func TestAPlanGrantGetsATokenOfThePlanner(t *testing.T) {
	project := standIn(t)
	g := grantOf("sandbox", "planner")
	g.Kind = broker.KindPlan
	cred, err := issuer(iamCredentials(project), &coreSource{token: coreToken}, &recorder{}).
		Issue(context.Background(), g, 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if cred.GCP.AccessToken != plannerToken || cred.GCP.ServiceAccount != plannerAccount {
		t.Fatalf("credential = %v", cred.GCP)
	}
	if got := body(t, project.Calls("")[0])["lifetime"]; got != "900s" {
		t.Errorf("lifetime = %v, want 900s", got)
	}
}

func TestTheTokenLivesAsLongAsTheGrantAndAtMostOneHour(t *testing.T) {
	cases := []struct {
		remaining time.Duration
		want      int
	}{
		{5 * time.Minute, 300},
		{5*time.Minute + 999*time.Millisecond, 300},
		{20*time.Minute + 900*time.Millisecond, 1200},
		{time.Hour - 2*time.Second, 3598},
		{time.Hour, 3600},
		{time.Hour + time.Second, 3600},
		{2 * time.Hour, 3600},
	}
	for _, c := range cases {
		project := standIn(t)
		cred, err := issuer(iamCredentials(project), &coreSource{token: coreToken},
			&recorder{}).Issue(context.Background(), applyGrant(), c.remaining)
		if err != nil {
			t.Fatalf("remaining %s: %v", c.remaining, err)
		}
		if got := body(t, project.Calls("")[0])["lifetime"]; got != fmt.Sprintf("%ds", c.want) {
			t.Errorf("remaining %s: lifetime = %v, want %ds", c.remaining, got, c.want)
		}
		if want := minted.Add(time.Duration(c.want) * time.Second); !cred.GCP.Expires.Equal(want) {
			t.Errorf("remaining %s: expires %s, want %s", c.remaining, cred.GCP.Expires, want)
		}
	}
}

func TestAGrantNearItsEndGetsNoToken(t *testing.T) {
	for _, remaining := range []time.Duration{-time.Minute, 0, time.Second,
		5*time.Minute - time.Millisecond} {
		project, core, events := standIn(t), &coreSource{token: coreToken}, &recorder{}
		cred, err := issuer(iamCredentials(project), core, events).Issue(context.Background(),
			applyGrant(), remaining)
		if err == nil || !strings.Contains(err.Error(), "grant "+grantID+" has") ||
			!strings.Contains(err.Error(), "no token for less than 5m0s") {
			t.Errorf("remaining %s: error = %v", remaining, err)
		}
		if cred.GCP != nil || len(project.Calls("")) != 0 || core.calls != 0 ||
			len(events.events) != 0 {
			t.Errorf("remaining %s: credential %v, %d calls, %d tokens of the core, %d events",
				remaining, cred.GCP, len(project.Calls("")), core.calls, len(events.events))
		}
	}
}

func TestAnIdentityOrAnAccountOutsideTheEnvironmentGetsNoToken(t *testing.T) {
	cases := []struct {
		name     string
		identity string
		accounts map[string]string
		project  string
		want     string
	}{
		{"identity with no account", "runbook", nil, gcptest.DefaultID,
			"layer 00-bootstrap gives no agent account for the identity runbook on Google Cloud"},
		{"account of another environment", "applier-30-data", map[string]string{
			"applier-30-data": "clanker-other-apply-30@fixture-project.iam.gserviceaccount.com"},
			gcptest.DefaultID, "not the account of that identity in the environment sandbox: " +
				"want " + applierAccount},
		{"account of an environment whose name starts with this one", "planner",
			map[string]string{"planner": "clanker-sandbox-eu-planner@fixture-project.iam." +
				"gserviceaccount.com"}, gcptest.DefaultID,
			"not the account of that identity in the environment sandbox"},
		{"account of another project", "applier-30-data", map[string]string{
			"applier-30-data": "clanker-sandbox-apply-30@other-project.iam.gserviceaccount.com"},
			gcptest.DefaultID, `not in the project "fixture-project" of the issuer`},
		{"account of another identity", "applier-30-data", map[string]string{
			"applier-30-data": plannerAccount}, gcptest.DefaultID,
			"not the account of that identity in the environment sandbox"},
		{"issuer with no project", "applier-30-data", nil, "",
			`not in the project "" of the issuer`},
	}
	for _, c := range cases {
		project, core, events := standIn(t), &coreSource{token: coreToken}, &recorder{}
		credentials := issuer(iamCredentials(project), core, events)
		credentials.Project = c.project
		for identity, email := range c.accounts {
			credentials.Accounts[identity] = email
		}
		cred, err := credentials.Issue(context.Background(), grantOf("sandbox", c.identity),
			time.Hour)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error = %v, want %q", c.name, err, c.want)
		}
		if cred.GCP != nil || len(project.Calls("")) != 0 || core.calls != 0 ||
			len(events.events) != 0 {
			t.Errorf("%s: credential %v, %d calls, %d tokens of the core, %d events", c.name,
				cred.GCP, len(project.Calls("")), core.calls, len(events.events))
		}
	}
}

// secrets are the tokens, the approver and the address that no error, log or event holds.
var secrets = []string{coreToken, plannerToken, applierToken, "ya29.", "approver", "example.com"}

// leaks fails the test when text holds a token or an approver.
func leaks(t *testing.T, where, text string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Errorf("%s holds %q: %s", where, secret, text)
		}
	}
}

func TestARefusalOfGoogleNamesTheRoleTheAccountAndTheBrokerPrincipal(t *testing.T) {
	refusals := []struct {
		name    string
		project *gcptest.Project
		status  string
		message string
	}{
		{"403 for a caller without the role",
			&gcptest.Project{Token: coreToken, AccessTokens: map[string]string{}}, "403",
			"Permission 'iam.serviceAccounts.getAccessToken' denied"},
		{"404 for an account that does not exist", &gcptest.Project{Token: coreToken}, "404",
			"Not found; Gaia id not found"},
	}
	for _, c := range refusals {
		project := gcptest.Start(t, c.project)
		if c.status == "404" {
			project.Fail(gcptest.MethodGenerateAccessToken, gcptest.Error{
				Status: http.StatusNotFound, Reason: "notFound",
				Message: "Not found; Gaia id not found for email " + applierAccount})
		}
		events := &recorder{}
		cred, err := issuer(iamCredentials(project), &coreSource{token: coreToken}, events).
			Issue(context.Background(), applyGrant(), time.Hour)
		if err == nil {
			t.Fatalf("%s: no error", c.name)
		}
		for _, part := range []string{"grant " + grantID, applierAccount, c.status, c.message,
			"roles/iam.serviceAccountTokenCreator on that account", "broker_principal",
			"layer 00-bootstrap of the environment sandbox"} {
			if !strings.Contains(err.Error(), part) {
				t.Errorf("%s: error %q does not name %q", c.name, err, part)
			}
		}
		leaks(t, c.name+": the error", fmt.Sprintf("%v %+v %#v %s", err, err, err, err))
		if cred.GCP != nil || len(events.events) != 0 {
			t.Errorf("%s: credential %v, %d events, want none", c.name, cred.GCP,
				len(events.events))
		}
	}
}

func TestOtherFailuresAreClearErrorsWithNoToken(t *testing.T) {
	shortWaits(t, time.Millisecond)
	failed := gcptest.Start(t, &gcptest.Project{Token: coreToken})
	failed.Fail(gcptest.MethodGenerateAccessToken, gcptest.Error{
		Status: http.StatusServiceUnavailable, Reason: "backendError",
		Message: "The service is currently unavailable."})
	cases := []struct {
		name     string
		endpoint string
		core     *coreSource
		want     string
	}{
		{"the token of the core is not valid", iamCredentials(standIn(t)),
			&coreSource{token: "ya29.fixture-old-token-of-the-core"},
			"IAM Credentials did not take the access token of the service account of the core " +
				"(401: Request had invalid authentication credentials.)"},
		{"the core has no token", iamCredentials(standIn(t)),
			&coreSource{err: errors.New("the metadata server answered 404")},
			"get the access token of the service account of the core: the metadata server " +
				"answered 404"},
		{"the core has an empty token", iamCredentials(standIn(t)), &coreSource{},
			"the service account of the core got an empty access token"},
		{"IAM Credentials is away", iamCredentials(failed), &coreSource{token: coreToken},
			"IAM Credentials answered 503 for a token of " + applierAccount +
				": The service is currently unavailable."},
	}
	for _, c := range cases {
		cred, err := issuer(c.endpoint, c.core, &recorder{}).Issue(context.Background(),
			applyGrant(), time.Hour)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error = %v, want %q", c.name, err, c.want)
		}
		if err != nil {
			leaks(t, c.name+": the error", fmt.Sprintf("%v %#v", err, err))
		}
		if cred.GCP != nil {
			t.Errorf("%s: credential %v", c.name, cred.GCP)
		}
	}
}

// An answer that is not a token gives an error that does not hold the answer, which can
// hold the token.
func TestAnAnswerThatIsNotATokenGivesAnErrorWithoutTheAnswer(t *testing.T) {
	cases := []struct{ answer, want string }{
		{`{"accessToken": "ya29.fixture-leak", "expireTime": "soon"}`,
			`gave the token of ` + applierAccount + ` the expiry "soon", which is not a time`},
		{`{"accessToken": "ya29.fixture-leak", "expireTime": `,
			"the answer of IAM Credentials for " + applierAccount + " is not the JSON of a token"},
		{`{"accessToken": "", "expireTime": "2026-12-07T22:00:00Z"}`,
			"IAM Credentials gave no access token for " + applierAccount},
	}
	for _, c := range cases {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,
			_ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(c.answer))
		}))
		cred, err := issuer(server.URL+"/", &coreSource{token: coreToken}, &recorder{}).
			Issue(context.Background(), applyGrant(), time.Hour)
		server.Close()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("answer %s: error = %v, want %q", c.answer, err, c.want)
		}
		if err != nil {
			leaks(t, "the error", fmt.Sprintf("%v %#v", err, err))
		}
		if cred.GCP != nil {
			t.Errorf("answer %s: credential %v", c.answer, cred.GCP)
		}
	}
}

func TestNoTokenAndNoApproverIsInTheAuditLogTheMechanismOrALog(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(previous)

	project, events := standIn(t), &recorder{}
	credentials := issuer(iamCredentials(project), &coreSource{token: coreToken}, events)
	g := applyGrant()
	cred, err := credentials.Issue(context.Background(), g, 20*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := credentials.Withdraw(context.Background(), g); err != nil {
		t.Fatal(err)
	}
	slog.Info("credential", "credential", cred, "gcp", cred.GCP, "value", *cred.GCP)
	leaks(t, "the log", logged.String())
	leaks(t, "the mechanism", cred.Mechanism)
	leaks(t, "the printed credential", fmt.Sprintf("%v %+v %#v %s %v %+v %#v", cred, cred, cred,
		cred.GCP, *cred.GCP, *cred.GCP, *cred.GCP))
	if len(events.events) != 2 {
		t.Fatalf("%d audit events, want one for the issue and one for the end", len(events.events))
	}
	for _, e := range events.events {
		leaks(t, "the audit event "+e.Type, fmt.Sprintf("%+v", e))
	}
	wants := []struct {
		kind string
		data map[string]any
	}{
		{"credential.issued", map[string]any{"grant": grantID, "service_account": applierAccount,
			"expires": "2026-12-07T21:20:00Z"}},
		{"credential.left_to_expire", map[string]any{"grant": grantID,
			"service_account": applierAccount, "expires": "2026-12-07T22:00:00Z"}},
	}
	for index, want := range wants {
		e := events.events[index]
		if e.Type != want.kind || !reflect.DeepEqual(e.Data, want.data) || e.Actor != "broker" ||
			e.Env != "sandbox" || e.Layer != "30-data" || e.WorkItem != "WI-0142" {
			t.Errorf("event %d = %+v, want %s with %v", index, e, want.kind, want.data)
		}
	}
	if want := "IAM Credentials generateAccessToken for the service account " + applierAccount +
		", scope cloud-platform, expires 2026-12-07T21:20:00Z"; cred.Mechanism != want {
		t.Errorf("mechanism = %q, want %q", cred.Mechanism, want)
	}
}

func TestTheTokenIsDroppedWhenTheAuditLogDoesNotTakeTheEvent(t *testing.T) {
	events := &recorder{err: errors.New("the database is away")}
	cred, err := issuer(iamCredentials(standIn(t)), &coreSource{token: coreToken}, events).
		Issue(context.Background(), applyGrant(), time.Hour)
	if err == nil || !strings.Contains(err.Error(), "the database is away") {
		t.Fatalf("error = %v", err)
	}
	leaks(t, "the error", err.Error())
	if cred.GCP != nil {
		t.Fatal("a credential came back without its audit event")
	}
}

func TestWithdrawRecordsThatTheTokenIsLeftToExpireAndMakesNoCall(t *testing.T) {
	project, core, events := standIn(t), &coreSource{token: coreToken}, &recorder{}
	credentials := issuer(iamCredentials(project), core, events)
	if err := credentials.Withdraw(context.Background(), applyGrant()); err != nil {
		t.Fatal(err)
	}
	if len(project.Calls("")) != 0 || core.calls != 0 {
		t.Fatal("Withdraw called Google, which has no call that revokes an access token")
	}
	if len(events.events) != 1 || events.events[0].Type != "credential.left_to_expire" ||
		!strings.Contains(events.events[0].Summary, "Google cannot revoke the token of "+
			applierAccount) {
		t.Fatalf("events = %+v", events.events)
	}
	for _, g := range []broker.Grant{grantOf("sandbox", "runbook"),
		grantOf("other", "applier-30-data")} {
		if err := credentials.Withdraw(context.Background(), g); err != nil {
			t.Fatal(err)
		}
	}
	if len(events.events) != 1 {
		t.Fatalf("events = %+v: a grant that Issue refuses has no token to record",
			events.events)
	}
	events.err = errors.New("the database is away")
	if err := credentials.Withdraw(context.Background(), applyGrant()); err == nil ||
		!strings.Contains(err.Error(), "the database is away") {
		t.Fatalf("error = %v", err)
	}
}

func TestNewCallsGoogleWithATimeoutAndTheAccountsOfTheLayer(t *testing.T) {
	b, err := ParseBootstrap(fixtureText(t))
	if err != nil {
		t.Fatal(err)
	}
	core := &coreSource{token: coreToken}
	credentials := New(core, b, (&recorder{}).record)
	if credentials.Endpoint != DefaultEndpoint || credentials.Client == nil ||
		credentials.Client.Timeout <= 0 {
		t.Errorf("endpoint %q, client %v", credentials.Endpoint, credentials.Client)
	}
	if credentials.Project != "fixture-project" ||
		!reflect.DeepEqual(credentials.Accounts, b.Accounts) || credentials.Core != core {
		t.Errorf("issuer = %+v", credentials)
	}
	if core.calls != 0 {
		t.Error("New asked for a token of the core")
	}
}
