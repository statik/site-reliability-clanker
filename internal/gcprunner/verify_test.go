package gcprunner_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/dispatch"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

// claimsOf are the claims of an ID token that the metadata server gives a task that runs as
// the account with this unique ID and email, now, for the core.
func (f *fixture) claimsOf(uniqueID, email string) map[string]any {
	now := f.clock.Now()
	return map[string]any{"iss": "https://accounts.google.com", "aud": coreURL,
		"azp": uniqueID, "sub": uniqueID, "email": email, "email_verified": true,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}
}

// fetch is the first fetch of a job with an ID token and an execution in its headers.
func fetch(idToken, execution string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, coreURL+"/runner/v1/job", nil)
	if idToken != "" {
		r.Header.Set(jobspec.RunnerIdentityHeader, idToken)
	}
	if execution != "" {
		r.Header.Set(jobspec.RunnerExecutionHeader, execution)
	}
	return r
}

// refused fails unless err is a refusal (403): not nil, and not dispatch.ErrCannotVerify.
func refused(t *testing.T, err error, want string, secrets ...string) {
	t.Helper()
	if err == nil || errors.Is(err, dispatch.ErrCannotVerify) ||
		!strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want a refusal with %q", err, want)
	}
	checkNoSecret(t, err, secrets...)
}

// notNow fails unless err wraps dispatch.ErrCannotVerify (503).
func notNow(t *testing.T, err error, want string, secrets ...string) {
	t.Helper()
	if !errors.Is(err, dispatch.ErrCannotVerify) || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want %v with %q", err, dispatch.ErrCannotVerify, want)
	}
	checkNoSecret(t, err, secrets...)
}

func TestTheRunnerOfThePlanIsVerified(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionRunning)
	plan := f.launchInBackground(t, f.plan(15*time.Minute))
	idToken := f.signer.Sign(t, f.claimsOf(plannerID, plannerEmail))
	err := f.launcher.Verify(context.Background(), plan.token, fetch(idToken,
		plan.execution.ID()))
	if err != nil {
		t.Fatalf("the runner of the plan was refused: %v", err)
	}
}

// TestEachWrongClaimIsRefused changes one claim or header of the first fetch of a plan at a
// time. Each gets a refusal (403) that holds neither the ID token nor the job token.
func TestEachWrongClaimIsRefused(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionRunning)
	plan := f.launchInBackground(t, f.plan(15*time.Minute))
	apply := f.launchInBackground(t, f.apply("10-network", time.Hour))
	launchedAt := f.clock.Now()
	with := func(name string, value any) string {
		claims := f.claimsOf(plannerID, plannerEmail)
		claims[name] = value
		return f.signer.Sign(t, claims)
	}
	good := f.signer.Sign(t, f.claimsOf(plannerID, plannerEmail))
	cases := []struct {
		name, idToken, execution, want string
	}{
		{"a forged signature", f.signer.Forge(t, f.claimsOf(plannerID, plannerEmail)),
			plan.execution.ID(), "the signature of the ID token is not valid"},
		{"a key that Google does not publish", f.signer.SignUnpublished(t,
			f.claimsOf(plannerID, plannerEmail)), plan.execution.ID(),
			"signed with a key that Google does not publish"},
		{"not a JSON Web Token", "not-a-token", plan.execution.ID(),
			"not a JSON Web Token signed with RS256"},
		{"another issuer", with("iss", "https://issuer.example.test"), plan.execution.ID(),
			"not issued by Google"},
		{"another audience", with("aud", "https://other.example.test"), plan.execution.ID(),
			"the audience of the ID token is not " + coreURL},
		{"two audiences", with("aud", []string{coreURL, "https://other.example.test"}),
			plan.execution.ID(), "the audience of the ID token is not"},
		{"no expiry", with("exp", nil), plan.execution.ID(), "has no expiry"},
		{"expired", with("exp", launchedAt.Add(-31*time.Second).Unix()), plan.execution.ID(),
			"the ID token expired at"},
		{"no time of issue", with("iat", nil), plan.execution.ID(), "has no time of issue"},
		{"issued before the launch", with("iat", launchedAt.Add(-31*time.Second).Unix()),
			plan.execution.ID(), "more than 30s before the launch"},
		{"another runner account", f.signer.Sign(t, f.claimsOf(applierID, applierEmail)),
			plan.execution.ID(), "is not of " + plannerEmail + ", the runner account of planner"},
		{"the email of the runner account with another ID", with("sub",
			"100000000000000000099"), plan.execution.ID(), "is not of " + plannerEmail},
		{"an email that is not verified", with("email_verified", false), plan.execution.ID(),
			"the email of its account is not verified"},
		{"another execution of the job", good, "clanker-dev-planner-99999",
			"is not " + plan.execution.ID() + ", the execution that the control plane started"},
		{"the execution of another job", good, apply.execution.ID(), "is not " +
			plan.execution.ID()},
		{"no ID token", "", plan.execution.ID(), "carries no ID token"},
		{"no execution", good, "", "or no execution"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := f.launcher.Verify(context.Background(), plan.token, fetch(c.idToken,
				c.execution))
			refused(t, err, c.want, c.idToken, plan.token)
		})
	}
}

// TestTheEdgesOfTheClaimsAreAccepted checks the other side of each limit of the claims.
func TestTheEdgesOfTheClaimsAreAccepted(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionRunning)
	plan := f.launchInBackground(t, f.plan(15*time.Minute))
	launchedAt := f.clock.Now()
	cases := []struct {
		name  string
		claim string
		value any
	}{
		{"the issuer without https", "iss", "accounts.google.com"},
		{"expired within the clock skew", "exp", launchedAt.Add(-29 * time.Second).Unix()},
		{"issued within 30 seconds before the launch", "iat",
			launchedAt.Add(-29 * time.Second).Unix()},
		{"no email_verified claim", "email_verified", nil},
		{"the audience in a list", "aud", []string{coreURL}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			claims := f.claimsOf(plannerID, plannerEmail)
			if c.value == nil {
				delete(claims, c.claim)
			} else {
				claims[c.claim] = c.value
			}
			idToken := f.signer.Sign(t, claims)
			err := f.launcher.Verify(context.Background(), plan.token, fetch(idToken,
				plan.execution.ID()))
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
		})
	}
}

// One runner account for each identity: the code of a plan can get an ID token of the
// planner's account, and it can read the job token of an apply in the overrides. Neither
// gives it the job of the apply.
func TestAnIDTokenOfThePlannerDoesNotOpenAnApply(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionRunning)
	plan := f.launchInBackground(t, f.plan(15*time.Minute))
	apply := f.launchInBackground(t, f.apply("10-network", time.Hour))
	planner := f.signer.Sign(t, f.claimsOf(plannerID, plannerEmail))
	for _, execution := range []string{plan.execution.ID(), apply.execution.ID()} {
		err := f.launcher.Verify(context.Background(), apply.token, fetch(planner, execution))
		refused(t, err, "is not of "+applierEmail+", the runner account of "+
			"applier-10-network", planner, apply.token)
	}
	applier := f.signer.Sign(t, f.claimsOf(applierID, applierEmail))
	if err := f.launcher.Verify(context.Background(), apply.token, fetch(applier,
		apply.execution.ID())); err != nil {
		t.Fatalf("the runner of the apply was refused: %v", err)
	}
}

func TestAKeyThatCannotBeReadMeansTryAgain(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionRunning)
	plan := f.launchInBackground(t, f.plan(15*time.Minute))
	idToken := f.signer.Sign(t, f.claimsOf(plannerID, plannerEmail))
	f.signer.SetStatus(http.StatusServiceUnavailable)
	err := f.launcher.Verify(context.Background(), plan.token, fetch(idToken,
		plan.execution.ID()))
	notNow(t, err, "read the keys of Google from "+f.signer.URL(), idToken, plan.token)
	// The fetch bound nothing, so the next one, once Google answers, has the job.
	f.signer.SetStatus(0)
	if err := f.launcher.Verify(context.Background(), plan.token, fetch(idToken,
		plan.execution.ID())); err != nil {
		t.Fatalf("the fetch after Google answered again was refused: %v", err)
	}
}

func TestAJobWhoseLaunchIsNotRecordedYetMeansTryAgain(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionRunning)
	idToken := f.signer.Sign(t, f.claimsOf(plannerID, plannerEmail))
	err := f.launcher.Verify(context.Background(), "job-token-not-launched",
		fetch(idToken, "clanker-dev-planner-00001"))
	notNow(t, err, "has not recorded its launch yet", idToken, "job-token-not-launched")
}

func TestTheTokenOfAnEndedLaunchOpensNothing(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionRunning)
	plan := f.launchInBackground(t, f.plan(15*time.Minute))
	idToken := f.signer.Sign(t, f.claimsOf(plannerID, plannerEmail))
	plan.cancel()
	<-plan.done
	err := f.launcher.Verify(context.Background(), plan.token, fetch(idToken,
		plan.execution.ID()))
	notNow(t, err, "or the launch ended", idToken, plan.token)
}

// holdRuns holds each call of jobs.run until release is closed, as a slow answer of Cloud
// Run does, and tells held of it.
type holdRuns struct {
	held, release chan struct{}
	once          sync.Once
}

func (h *holdRuns) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, ":run") {
		h.once.Do(func() { close(h.held) })
		<-h.release
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestAnExecutionThatCloudRunDidNotNameYetMeansTryAgain(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionRunning)
	hold := &holdRuns{held: make(chan struct{}), release: make(chan struct{})}
	f.launcher.HTTP = &http.Client{Transport: hold}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.launcher.Launch(ctx, "job-token-held", f.plan(time.Hour)) }()
	<-hold.held
	idToken := f.signer.Sign(t, f.claimsOf(plannerID, plannerEmail))
	err := f.launcher.Verify(context.Background(), "job-token-held",
		fetch(idToken, "clanker-dev-planner-00001"))
	notNow(t, err, "has not named the execution", idToken, "job-token-held")
	close(hold.release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		err = f.launcher.Verify(context.Background(), "job-token-held",
			fetch(idToken, "clanker-dev-planner-00001"))
		if !errors.Is(err, dispatch.ErrCannotVerify) || time.Now().After(deadline) {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("the fetch after Cloud Run named the execution was refused: %v", err)
	}
	cancel()
	<-done
}

func TestAnUnknownKeyIDReadsTheKeysAgainOnce(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionRunning)
	plan := f.launchInBackground(t, f.plan(15*time.Minute))
	verify := func(idToken string) error {
		return f.launcher.Verify(context.Background(), plan.token, fetch(idToken,
			plan.execution.ID()))
	}
	if err := verify(f.signer.Sign(t, f.claimsOf(plannerID, plannerEmail))); err != nil {
		t.Fatal(err)
	}
	unknown := f.signer.SignUnpublished(t, f.claimsOf(plannerID, plannerEmail))
	// Just after a read, an unknown key ID reads nothing.
	refused(t, verify(unknown), "a key that Google does not publish", unknown)
	if fetches := f.signer.Fetches(); fetches != 1 {
		t.Fatalf("the keys were read %d times, want 1", fetches)
	}
	// Later, it reads the keys once more.
	f.clock.advance(2 * time.Minute)
	refused(t, verify(unknown), "a key that Google does not publish", unknown)
	refused(t, verify(unknown), "a key that Google does not publish", unknown)
	if fetches := f.signer.Fetches(); fetches != 2 {
		t.Fatalf("the keys were read %d times, want 2", fetches)
	}
	// Google signs with a new key: the next read finds it.
	f.signer.Rotate(t)
	f.clock.advance(2 * time.Minute)
	rotated := f.signer.Sign(t, f.claimsOf(plannerID, plannerEmail))
	if err := verify(rotated); err != nil {
		t.Fatalf("an ID token of the new key was refused: %v", err)
	}
	if fetches := f.signer.Fetches(); fetches != 3 {
		t.Fatalf("the keys were read %d times, want 3", fetches)
	}
}

func TestOldKeysAreReadAgain(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionRunning)
	plan := f.launchInBackground(t, f.plan(15*time.Minute))
	for range 2 {
		idToken := f.signer.Sign(t, f.claimsOf(plannerID, plannerEmail))
		if err := f.launcher.Verify(context.Background(), plan.token, fetch(idToken,
			plan.execution.ID())); err != nil {
			t.Fatal(err)
		}
	}
	if fetches := f.signer.Fetches(); fetches != 1 {
		t.Fatalf("the keys were read %d times for two tokens, want 1", fetches)
	}
	f.clock.advance(61 * time.Minute)
	idToken := f.signer.Sign(t, f.claimsOf(plannerID, plannerEmail))
	if err := f.launcher.Verify(context.Background(), plan.token, fetch(idToken,
		plan.execution.ID())); err != nil {
		t.Fatal(err)
	}
	if fetches := f.signer.Fetches(); fetches != 2 {
		t.Errorf("the keys were read %d times after an hour, want 2", fetches)
	}
}

// TestOnlyRSASigningKeysWithAKeyIDAreRead changes one field of the key of Google at a time.
// A key with no use and no algorithm is kept. A key to encrypt, a key of another algorithm
// and a key with no key ID are left out: with no key left, the core cannot check now.
func TestOnlyRSASigningKeysWithAKeyIDAreRead(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(key map[string]any)
		kept   bool
	}{
		"a key with no use and no algorithm": {func(key map[string]any) {
			delete(key, "use")
			delete(key, "alg")
		}, true},
		"a key to encrypt":     {func(key map[string]any) { key["use"] = "enc" }, false},
		"a key of RS512":       {func(key map[string]any) { key["alg"] = "RS512" }, false},
		"a key with no key ID": {func(key map[string]any) { delete(key, "kid") }, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, gcptest.ExecutionRunning)
			f.launcher.KeysURL = changedKeys(t, f.signer.URL(), tc.change)
			plan := f.launchInBackground(t, f.plan(15*time.Minute))
			idToken := f.signer.Sign(t, f.claimsOf(plannerID, plannerEmail))
			err := f.launcher.Verify(context.Background(), plan.token, fetch(idToken,
				plan.execution.ID()))
			if !tc.kept {
				notNow(t, err, "the answer holds no RSA signing key", idToken, plan.token)
			} else if err != nil {
				t.Fatalf("the runner of the plan was refused: %v", err)
			}
		})
	}
}

// changedKeys reads the key set at keysURL, makes the change to each key, and serves the
// result. It returns the address of the changed set.
func changedKeys(t *testing.T, keysURL string, change func(key map[string]any)) string {
	t.Helper()
	response, err := http.Get(keysURL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var set struct {
		Keys []map[string]any `json:"keys"`
	}
	if err := json.NewDecoder(response.Body).Decode(&set); err != nil {
		t.Fatal(err)
	}
	for _, key := range set.Keys {
		change(key)
	}
	data, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// TestNoLogLineHoldsATokenOfTheRunner runs a launch and its checks, accepted and refused,
// and looks for the job token and the ID token in each log line.
func TestNoLogLineHoldsATokenOfTheRunner(t *testing.T) {
	printed := captureLog(t)
	f := newFixture(t, gcptest.ExecutionRunning)
	f.run.FailOnce("run.executions.get", gcptest.Error{Status: http.StatusInternalServerError,
		Reason: "INTERNAL", Message: "backend error"})
	plan := f.launchInBackground(t, f.plan(15*time.Minute))
	idToken := f.signer.Sign(t, f.claimsOf(plannerID, plannerEmail))
	other := f.signer.Sign(t, f.claimsOf(applierID, applierEmail))
	if err := f.launcher.Verify(context.Background(), plan.token, fetch(idToken,
		plan.execution.ID())); err != nil {
		t.Fatal(err)
	}
	refused(t, f.launcher.Verify(context.Background(), plan.token, fetch(other,
		plan.execution.ID())), "is not of", other, plan.token)
	plan.cancel()
	<-plan.done
	text := printed.String()
	if !strings.Contains(text, "a runner execution started") ||
		!strings.Contains(text, "cannot get the runner execution") {
		t.Fatalf("the log has not the start and the failed look of the execution")
	}
	for _, secret := range []string{plan.token, idToken, other, accessToken} {
		if strings.Contains(text, secret) {
			t.Error("a log line holds a token")
		}
	}
}
