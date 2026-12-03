package broker_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/policy"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

type testClock struct{ t time.Time }

func (c *testClock) Now() time.Time { return c.t }

// fakeIssuer stands in for the API of a target.
type fakeIssuer struct {
	issueErr    error
	withdrawErr error
	issued      []string
	withdrawn   []string
	remaining   time.Duration
}

func (f *fakeIssuer) Issue(_ context.Context, g broker.Grant, remaining time.Duration) (
	broker.Credential, error) {
	f.issued = append(f.issued, g.ID)
	f.remaining = remaining
	if f.issueErr != nil {
		return broker.Credential{}, f.issueErr
	}
	return broker.Credential{KubeConfig: "kubeconfig of " + g.Identity, Mechanism: "fake"}, nil
}

func (f *fakeIssuer) Withdraw(_ context.Context, g broker.Grant) error {
	f.withdrawn = append(f.withdrawn, g.ID)
	return f.withdrawErr
}

func newBrokerWith(t *testing.T, issuer broker.Issuer) (*broker.Broker, *testClock) {
	t.Helper()
	return newBrokerWithApprovals(t, issuer, nil)
}

func newBrokerWithApprovals(t *testing.T, issuer broker.Issuer,
	approvals func() (policy.Approvals, error)) (*broker.Broker, *testClock) {
	t.Helper()
	key, err := broker.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	db := storetest.Open(t)
	clock := &testClock{time.Date(2026, 11, 21, 2, 0, 0, 0, time.UTC)}
	b, err := broker.New(db, clock, key, issuer, approvals)
	if err != nil {
		t.Fatal(err)
	}
	return b, clock
}

func newBroker(t *testing.T) (*broker.Broker, *testClock) {
	t.Helper()
	return newBrokerWith(t, nil)
}

var held = broker.Presentation{Commit: "9f3c1e7", PlanSHA256: "5b1d"}

func status(t *testing.T, b *broker.Broker, id string) string {
	t.Helper()
	stored, err := b.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return stored.Status
}

func TestExchangeGivesTheCredentialOfTheIssuer(t *testing.T) {
	issuer := &fakeIssuer{}
	b, clock := newBrokerWith(t, issuer)
	g, err := b.Issue(applyRequest())
	if err != nil {
		t.Fatal(err)
	}
	clock.t = clock.t.Add(20 * time.Minute)
	cred, err := b.Exchange(context.Background(), g, held)
	if err != nil {
		t.Fatal(err)
	}
	if cred.GrantID != g.ID || cred.KubeConfig != "kubeconfig of applier-30-data" {
		t.Errorf("unexpected credential %+v", cred)
	}
	if issuer.remaining != 40*time.Minute {
		t.Errorf("want 40 minutes until the grant expires, got %s", issuer.remaining)
	}
	if got := status(t, b, g.ID); got != "active" {
		t.Errorf("want status active, got %s", got)
	}
}

func TestExchangeRefusedGrantNeverReachesTheIssuer(t *testing.T) {
	issuer := &fakeIssuer{}
	b, _ := newBrokerWith(t, issuer)
	g, err := b.Issue(applyRequest())
	if err != nil {
		t.Fatal(err)
	}
	stale := broker.Presentation{Commit: "9f3c1e7", PlanSHA256: "other"}
	if _, err := b.Exchange(context.Background(), g, stale); err == nil {
		t.Fatal("want the exchange of a stale plan refused")
	}
	if len(issuer.issued) != 0 {
		t.Errorf("the issuer was called for a refused grant: %v", issuer.issued)
	}
}

func TestExchangeIssuerFailureLeavesTheStatus(t *testing.T) {
	issuer := &fakeIssuer{issueErr: errors.New("the target is down")}
	b, _ := newBrokerWith(t, issuer)
	g, err := b.Issue(applyRequest())
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.Exchange(context.Background(), g, held)
	if err == nil || !strings.Contains(err.Error(), "the target is down") {
		t.Fatalf("want the error of the issuer, got %v", err)
	}
	if got := status(t, b, g.ID); got != "issued" {
		t.Errorf("want status issued, got %s", got)
	}
}

func TestExchangeWithoutAnIssuerIsRefused(t *testing.T) {
	b, _ := newBroker(t)
	g, err := b.Issue(applyRequest())
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.Exchange(context.Background(), g, held)
	if err == nil || !strings.Contains(err.Error(), "no credential issuer") {
		t.Fatalf("want an error that names the missing issuer, got %v", err)
	}
	if err := b.Revoke(context.Background(), g, "failed"); err != nil {
		t.Fatalf("a revoke without an issuer must end the grant, got %v", err)
	}
	if got := status(t, b, g.ID); got != "failed" {
		t.Errorf("want status failed, got %s", got)
	}
}

func TestRevokeEndsTheGrantWhenWithdrawFails(t *testing.T) {
	issuer := &fakeIssuer{withdrawErr: errors.New("the target is down")}
	b, _ := newBrokerWith(t, issuer)
	g, err := b.Issue(applyRequest())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Exchange(context.Background(), g, held); err != nil {
		t.Fatal(err)
	}
	err = b.Revoke(context.Background(), g, "used")
	if err == nil || !strings.Contains(err.Error(), "the target is down") {
		t.Fatalf("want the error of the issuer, got %v", err)
	}
	if got := status(t, b, g.ID); got != "used" {
		t.Errorf("want status used, got %s", got)
	}
	if len(issuer.withdrawn) != 1 || issuer.withdrawn[0] != g.ID {
		t.Errorf("want one withdraw of %s, got %v", g.ID, issuer.withdrawn)
	}
	if err := b.Check(g, held); err == nil {
		t.Error("an ended grant must stay refused")
	}
}

func applyRequest() broker.Request {
	return broker.Request{WorkItem: "WI-0142", Env: "local", Layer: "30-data",
		Kind: broker.KindApply, Commit: "9f3c1e7", PlanSHA256: "5b1d", Tier: "T3",
		Approvers: []string{"alice", "bob"}, Duration: time.Hour}
}

func TestIssueNeedsTheApproversOfTheTier(t *testing.T) {
	b, _ := newBroker(t)
	cases := []struct {
		tier      string
		approvers []string
		wantErr   bool
	}{
		{"T3", []string{"alice", "bob"}, false},
		{"T3", []string{"alice"}, true},
		{"T3", []string{"alice", "alice"}, true},
		{"T3", []string{"alice", ""}, true},
		{"T2", []string{"alice"}, false},
		{"T2", nil, true},
	}
	for _, tc := range cases {
		req := applyRequest()
		req.Tier, req.Approvers = tc.tier, tc.approvers
		_, err := b.Issue(req)
		if (err != nil) != tc.wantErr {
			t.Errorf("tier %s with approvers %q: error = %v, want error %v", tc.tier,
				tc.approvers, err, tc.wantErr)
		}
	}
}

// settings returns a lookup that gives the settings of a file with this content.
func settings(t *testing.T, content string) func() (policy.Approvals, error) {
	t.Helper()
	approvals, err := policy.ParseApprovals([]byte(content))
	if err != nil {
		t.Fatal(err)
	}
	return func() (policy.Approvals, error) { return approvals, nil }
}

func TestIssueReadsTheNumberOfApproversForT3(t *testing.T) {
	cases := []struct {
		name      string
		approvals func() (policy.Approvals, error)
		approvers []string
		wantErr   string
	}{
		{"one needed, one given", settings(t, `{"t3_approvers": 1}`), []string{"alice"}, ""},
		{"one needed, none given", settings(t, `{"t3_approvers": 1}`), nil,
			"tier T3 needs 1 approvers, got 0"},
		{"two needed, one given", settings(t, `{"t3_approvers": 2}`), []string{"alice"},
			"tier T3 needs 2 approvers, got 1"},
		{"two needed, two given", settings(t, `{"t3_approvers": 2}`),
			[]string{"alice", "bob"}, ""},
		{"no lookup, one given", nil, []string{"alice"}, "tier T3 needs 2 approvers, got 1"},
		{"no lookup, two given", nil, []string{"alice", "bob"}, ""},
	}
	for _, tc := range cases {
		b, _ := newBrokerWithApprovals(t, nil, tc.approvals)
		req := applyRequest()
		req.Tier, req.Approvers = "T3", tc.approvers
		_, err := b.Issue(req)
		if tc.wantErr == "" && err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%s: want an error with %q, got %v", tc.name, tc.wantErr, err)
		}
	}
}

func TestTheApplyOfAT3ChangeDoesNotCountItsAuthor(t *testing.T) {
	cases := []struct {
		name      string
		content   string
		tier      string
		approvers []string
		wantErr   string
	}{
		{"the author and one other", `{"t3_approvers": 2}`, "T3", []string{"carol", "alice"},
			`needs 2 approvers besides "carol", who proposed the change; got 1`},
		{"two others", `{"t3_approvers": 2}`, "T3", []string{"alice", "bob"}, ""},
		{"one person alone, the author", `{"t3_approvers": 1}`, "T3", []string{"carol"}, ""},
		{"tier T2, the author", `{"t3_approvers": 2}`, "T2", []string{"carol"}, ""},
	}
	for _, tc := range cases {
		b, _ := newBrokerWithApprovals(t, nil, settings(t, tc.content))
		req := applyRequest()
		req.Tier, req.Approvers, req.Requester = tc.tier, tc.approvers, "carol"
		_, err := b.Issue(req)
		if tc.wantErr == "" && err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%s: want an error with %q, got %v", tc.name, tc.wantErr, err)
		}
	}
}

func TestIssueReadsTheSettingsAtEachGrant(t *testing.T) {
	content := `{"t3_approvers": 2}`
	b, _ := newBrokerWithApprovals(t, nil, func() (policy.Approvals, error) {
		return policy.ParseApprovals([]byte(content))
	})
	req := applyRequest()
	req.Tier, req.Approvers = "T3", []string{"alice"}
	if _, err := b.Issue(req); err == nil {
		t.Fatal("want no grant for one approver while the settings say two")
	}
	content = `{"t3_approvers": 1}`
	if _, err := b.Issue(req); err != nil {
		t.Fatalf("the settings say one approver now: %v", err)
	}
}

func TestIssueGivesNoApplyGrantWhenTheSettingsCannotBeRead(t *testing.T) {
	failure := errors.New("policy/approvals.json has t3_approvers = 0")
	b, _ := newBrokerWithApprovals(t, nil, func() (policy.Approvals, error) {
		return policy.Approvals{}, failure
	})
	for _, tier := range []string{"T3", "T2"} {
		req := applyRequest()
		req.Tier, req.Approvers = tier, []string{"alice", "bob", "carol"}
		g, err := b.Issue(req)
		if !errors.Is(err, failure) {
			t.Errorf("tier %s: want the error of the settings, got grant %q and %v", tier,
				g.ID, err)
		}
	}
	grants, err := b.List(true)
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 0 {
		t.Errorf("%d grants recorded, want none", len(grants))
	}
	req := applyRequest()
	req.Kind, req.Tier, req.Approvers = broker.KindPlan, "", nil
	if _, err := b.Issue(req); err != nil {
		t.Errorf("a plan grant needs no approver and no settings: %v", err)
	}
}

func TestIssueApplyGrantNeedsCommitAndPlanHash(t *testing.T) {
	b, _ := newBroker(t)
	req := applyRequest()
	req.PlanSHA256 = ""
	if _, err := b.Issue(req); err == nil {
		t.Error("want an error for an apply grant without a plan hash")
	}
	req = applyRequest()
	req.Commit = ""
	if _, err := b.Issue(req); err == nil {
		t.Error("want an error for an apply grant without a commit")
	}
}

func TestCheckAcceptsTheExactCommitAndPlan(t *testing.T) {
	b, _ := newBroker(t)
	g, err := b.Issue(applyRequest())
	if err != nil {
		t.Fatal(err)
	}
	if g.Identity != "applier-30-data" {
		t.Errorf("want identity applier-30-data, got %s", g.Identity)
	}
	if err := b.Check(g, broker.Presentation{Commit: "9f3c1e7", PlanSHA256: "5b1d"}); err != nil {
		t.Fatalf("want the grant accepted, got %v", err)
	}
}

func TestCheckRefusals(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(g *broker.Grant, p *broker.Presentation, clock *testClock)
		wantErr string
	}{
		{"stale plan", func(_ *broker.Grant, p *broker.Presentation, _ *testClock) {
			p.PlanSHA256 = "other"
		}, "runner holds plan"},
		{"other commit", func(_ *broker.Grant, p *broker.Presentation, _ *testClock) {
			p.Commit = "abc"
		}, "runner holds commit"},
		{"expired", func(_ *broker.Grant, _ *broker.Presentation, c *testClock) {
			c.t = c.t.Add(time.Hour)
		}, "expired"},
		{"before the window", func(_ *broker.Grant, _ *broker.Presentation, c *testClock) {
			c.t = c.t.Add(-time.Minute)
		}, "not valid before"},
		{"layer edited after signing", func(g *broker.Grant, _ *broker.Presentation, _ *testClock) {
			g.Layer = "00-bootstrap"
		}, "signature is not valid"},
		{"expiry edited after signing", func(g *broker.Grant, _ *broker.Presentation, _ *testClock) {
			g.Expires = "2099-01-01T00:00:00.000Z"
		}, "signature is not valid"},
		{"forged signature", func(g *broker.Grant, _ *broker.Presentation, _ *testClock) {
			g.Signature = "AAAA"
		}, "signature is not valid"},
	}
	for _, tc := range cases {
		b, clock := newBroker(t)
		g, err := b.Issue(applyRequest())
		if err != nil {
			t.Fatal(err)
		}
		p := broker.Presentation{Commit: "9f3c1e7", PlanSHA256: "5b1d"}
		tc.mutate(&g, &p, clock)
		err = b.Check(g, p)
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: want an error with %q, got %v", tc.name, tc.wantErr, err)
		}
	}
}

func TestExpireOverdueMarksGrants(t *testing.T) {
	b, clock := newBroker(t)
	g, err := b.Issue(applyRequest())
	if err != nil {
		t.Fatal(err)
	}
	if overdue, err := b.ExpireOverdue(); err != nil || len(overdue) != 0 {
		t.Fatalf("no grant is overdue yet: %v, %v", overdue, err)
	}
	clock.t = clock.t.Add(2 * time.Hour)
	overdue, err := b.ExpireOverdue()
	if err != nil || len(overdue) != 1 || overdue[0].ID != g.ID {
		t.Fatalf("want grant %s expired, got %v, %v", g.ID, overdue, err)
	}
	stored, err := b.Get(g.ID)
	if err != nil || stored.Status != "expired" {
		t.Fatalf("want status expired, got %s, %v", stored.Status, err)
	}
	clock.t = clock.t.Add(-2 * time.Hour)
	err = b.Check(g, broker.Presentation{Commit: "9f3c1e7", PlanSHA256: "5b1d"})
	if err == nil || !strings.Contains(err.Error(), "status is expired") {
		t.Fatalf("an expired grant must stay refused, got %v", err)
	}
}

func TestNewRefusesAKeyOfTheWrongSize(t *testing.T) {
	_, err := broker.New(storetest.Open(t), &testClock{}, []byte("short"), nil, nil)
	if err == nil || !strings.Contains(err.Error(), "has 5 bytes") {
		t.Fatalf("want an error that gives the size of the key, got %v", err)
	}
}

func TestNewRefusesSixtyFourBytesThatAreNotAKey(t *testing.T) {
	key, err := broker.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	// Random bytes in the place of the public key: no signature of this key verifies.
	key[63] ^= 0xff
	_, err = broker.New(storetest.Open(t), &testClock{}, key, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "is not an Ed25519 private key") {
		t.Fatalf("want an error that the key is not a key, got %v", err)
	}
}

// homeStackKey makes a signing key as internal/setup/stack/aws/settings.tf writes it: the
// 32 bytes after the 16-byte header of the PKCS #8 form of a new Ed25519 key, then the 32
// bytes after the 12-byte header of its SubjectPublicKeyInfo, in base64. It also checks the
// two headers that the precondition of that file checks.
func homeStackKey(t *testing.T) string {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	spki, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	if len(pkcs8) != 48 || len(spki) != 44 ||
		base64.StdEncoding.EncodeToString(pkcs8[:16]) != "MC4CAQAwBQYDK2VwBCIEIA==" ||
		base64.StdEncoding.EncodeToString(spki[:12]) != "MCowBQYDK2VwAyEA" {
		t.Fatalf("the DER forms are not the layout of settings.tf: %x, %x", pkcs8, spki)
	}
	return base64.StdEncoding.EncodeToString(append(pkcs8[16:48:48], spki[12:44]...))
}

func TestTheKeyOfTheHomeStackSignsGrantsThatVerify(t *testing.T) {
	key, err := base64.StdEncoding.DecodeString(homeStackKey(t))
	if err != nil {
		t.Fatal(err)
	}
	clock := &testClock{time.Date(2026, 11, 21, 2, 0, 0, 0, time.UTC)}
	b, err := broker.New(storetest.Open(t), clock, key, &fakeIssuer{}, nil)
	if err != nil {
		t.Fatalf("the broker refused the key of the home stack: %v", err)
	}
	g, err := b.Issue(applyRequest())
	if err != nil {
		t.Fatal(err)
	}
	clock.t = clock.t.Add(20 * time.Minute)
	if _, err := b.Exchange(context.Background(), g, held); err != nil {
		t.Fatalf("a grant signed with the key of the home stack did not verify: %v", err)
	}
}

func TestIdentityFor(t *testing.T) {
	cases := map[[2]string]string{
		{broker.KindPlan, "50-app"}:    "planner",
		{broker.KindApply, "50-app"}:   "applier-50-app",
		{broker.KindRunbook, "any"}:    "runbook",
		{broker.KindDebug, "whatever"}: "debugger",
	}
	for in, want := range cases {
		if got := broker.IdentityFor(in[0], in[1]); got != want {
			t.Errorf("IdentityFor(%s, %s) = %s, want %s", in[0], in[1], got, want)
		}
	}
}
