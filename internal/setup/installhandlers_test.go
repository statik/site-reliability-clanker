package setup

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

// placedServer is a wizard after the survey and the choice of the network of
// surveyAccount, with an empty directory for the environments.
func placedServer(t *testing.T) (*Server, http.Handler, *fakeCaller) {
	t.Helper()
	caller := accountCaller()
	awstest.Start(t, surveyAccount())
	server, handler := newServer(t, caller)
	server.installer.Root = t.TempDir()
	for _, step := range []struct{ path, body string }{
		{"/api/target", `{"target":"aws","env":"prod-1"}`},
		{"/api/model", `{"choice":"live","key":"sk-or-v1-0123456789abcdef0123456789"}`},
		{"/api/aws/signin", `{"profile":"team/operator","region":""}`},
		{"/api/aws/discover", `{"profile":"team/operator","region":"eu-west-1"}`},
		{"/api/aws/place", `{"mode":"existing","network":"vpc-1"}`},
	} {
		if code, body := post(t, server, handler, step.path, step.body); code != http.StatusOK {
			t.Fatalf("%s: status = %d, body = %v", step.path, code, body)
		}
	}
	lookup := LookupNS
	LookupNS = func(context.Context, string) ([]*net.NS, error) {
		return []*net.NS{{Host: "ns-1.example.net."}}, nil
	}
	t.Cleanup(func() { LookupNS = lookup })
	return server, handler, caller
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestDetailsKeepTheValuesOfTheTagsOutOfTheState(t *testing.T) {
	server, handler, _ := placedServer(t)
	body := `{"zone_id":"ZLIVE","tags":{"example:owner":"owner@example.com"},"checkout":"` +
		repoRoot(t) + `","nanos":""}`
	if code, answer := post(t, server, handler, "/api/aws/details", body); code != http.StatusOK {
		t.Fatalf("status = %d, body = %v", code, answer)
	}
	if server.state.ZoneName != "example.org" || server.state.Nanos != "" ||
		strings.Join(server.state.TagKeys, ",") != "example:owner" ||
		server.tags["example:owner"] != "owner@example.com" {
		t.Errorf("state = %+v, tags = %v", server.state, server.tags)
	}
	saved, err := os.ReadFile(server.statePath())
	if err != nil || strings.Contains(string(saved), "owner@example.com") {
		t.Errorf("setup.json holds the value of a tag: %v", err)
	}
	code, state := request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
	encoded, err := json.Marshal(state)
	if code != http.StatusOK || err != nil || strings.Contains(string(encoded), "owner@example.com") {
		t.Errorf("/api/state holds the value of a tag")
	}
}

func TestDetailsRefuseATagWithoutAValueAWrongCheckoutAndAWrongZone(t *testing.T) {
	server, handler, _ := placedServer(t)
	checkout := `"checkout":"` + repoRoot(t) + `"`
	cases := map[string]string{
		`{"zone_id":"ZLIVE","tags":{"example:owner":""},` + checkout + `}`: "give a value",
		`{"zone_id":"ZLIVE","tags":{},"checkout":"/nonexistent"}`:          "not a checkout",
		`{"zone_id":"not-a-zone","tags":{},` + checkout + `}`:              "not valid",
	}
	for body, want := range cases {
		code, answer := post(t, server, handler, "/api/aws/details", body)
		message, _ := answer["error"].(string)
		if code != http.StatusBadRequest || !strings.Contains(message, want) {
			t.Errorf("%s: status = %d, error = %q, want %q", body, code, message, want)
		}
	}
}

// The step Names and tags chooses the class and the days of backups of the database, and
// the review and the installer take them.
func TestDetailsChooseTheDatabase(t *testing.T) {
	server, handler, _ := placedServer(t)
	checkout := `"checkout":"` + repoRoot(t) + `"`
	for body, want := range map[string]string{
		`{"zone_id":"ZLIVE","tags":{},"database_class":"db.r7g.large",` + checkout + `}`: "not offered",
		`{"zone_id":"ZLIVE","tags":{},"backup_days":3,` + checkout + `}`:                 "choose 7 to 35",
	} {
		code, answer := post(t, server, handler, "/api/aws/details", body)
		message, _ := answer["error"].(string)
		if code != http.StatusBadRequest || !strings.Contains(message, want) {
			t.Errorf("%s: status = %d, error = %q, want %q", body, code, message, want)
		}
	}
	body := `{"zone_id":"ZLIVE","tags":{},"database_class":"db.t4g.small","backup_days":14,` +
		checkout + `}`
	if code, answer := post(t, server, handler, "/api/aws/details", body); code != http.StatusOK {
		t.Fatalf("status = %d, body = %v", code, answer)
	}
	in := server.installInput()
	if in.DatabaseClass != "db.t4g.small" || in.BackupDays != 14 {
		t.Errorf("input = %+v, want the class and the days of the step", in)
	}
	plan := details(server.awsPlan(server.state))
	if !strings.Contains(plan, "db.t4g.small, the class for production") ||
		!strings.Contains(plan, "automatic backups for 14 days, with point-in-time restore") {
		t.Errorf("the plan does not name the choices: %s", plan)
	}
	_, state := request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
	price, _ := state["final_snapshot"].(map[string]any)
	if price["gib"] != float64(20) || price["monthly_usd"] == nil {
		t.Errorf("the state has the price of a final snapshot %v", state["final_snapshot"])
	}
}

// The step Names and tags shows the tag policy of the organization, and refuses a tag that
// it refuses, also one whose value home.tfvars keeps. The answer names the key and what the
// policy allows, never the value.
func TestDetailsRefuseATagThatTheTagPolicyRefuses(t *testing.T) {
	server, handler, _ := placedServer(t)
	account := surveyAccount()
	account.TagPolicy = examplePolicy
	awstest.Start(t, account)
	_, details := request(t, handler, server.Token(), http.MethodGet, "/api/aws/details", "")
	policy, _ := details["tag_policy"].(map[string]any)
	if rules, _ := policy["rules"].([]any); policy["known"] != true || len(rules) != 5 {
		t.Fatalf("the details show the tag policy %v", details["tag_policy"])
	}
	home := filepath.Join(server.installer.Root, "prod-1")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteHomeVars(filepath.Join(home, "home.tfvars"), HomeVars{Env: "prod-1",
		Tags: map[string]string{"CostCenter": "kept-999"}}); err != nil {
		t.Fatal(err)
	}
	checkout := `,"checkout":"` + repoRoot(t) + `"}`
	for tags, want := range map[string]string{
		`{"CostCenter":"refused-400"}`: "it allows 100, 200, 300*",
		`{"costcenter":"100"}`:         "writes the key costcenter as CostCenter",
		`{"CostCenter":""}`:            "the value of the tag CostCenter",
	} {
		code, answer := post(t, server, handler, "/api/aws/details",
			`{"zone_id":"ZLIVE","tags":`+tags+checkout)
		message, _ := answer["error"].(string)
		if code != http.StatusBadRequest || !strings.Contains(message, want) ||
			strings.Contains(message, "refused-400") || strings.Contains(message, "kept-999") {
			t.Errorf("%s: status = %d, error = %q, want %q and no value", tags, code, message,
				want)
		}
	}
	body := `{"zone_id":"ZLIVE","tags":{"CostCenter":"300-west"}` + checkout
	if code, answer := post(t, server, handler, "/api/aws/details", body); code != http.StatusOK {
		t.Fatalf("an allowed value: status = %d, body = %v", code, answer)
	}
}

// A tag policy that the wizard cannot read does not block the step: the details say why.
func TestDetailsGoOnWhenTheTagPolicyCannotBeRead(t *testing.T) {
	server, handler, _ := placedServer(t)
	account := surveyAccount()
	account.TagPolicy = examplePolicy
	awstest.Start(t, account).Fail("organizations DescribeEffectivePolicy", awstest.Error{
		Status: 400, Code: "AccessDeniedException", Message: "You don't have permissions."})
	_, details := request(t, handler, server.Token(), http.MethodGet, "/api/aws/details", "")
	policy, _ := details["tag_policy"].(map[string]any)
	if note, _ := policy["note"].(string); policy["known"] != false ||
		!strings.Contains(note, "could not be read") {
		t.Errorf("the details show the tag policy %v", details["tag_policy"])
	}
	body := `{"zone_id":"ZLIVE","tags":{"CostCenter":"refused-400"},"checkout":"` +
		repoRoot(t) + `"}`
	if code, answer := post(t, server, handler, "/api/aws/details", body); code != http.StatusOK {
		t.Errorf("status = %d, body = %v, want the step to go on", code, answer)
	}
}

func TestCreateOnAWSNeedsNoRouter(t *testing.T) {
	server, handler, _ := placedServer(t)
	body := `{"zone_id":"ZLIVE","tags":{},"checkout":"` + repoRoot(t) + `"}`
	if code, answer := post(t, server, handler, "/api/aws/details", body); code != http.StatusOK {
		t.Fatalf("details: status = %d, body = %v", code, answer)
	}
	server.state.RouterGroup, server.state.Access = "", AccessNone
	plan := server.awsPlan(server.state)
	if len(plan.Blocked) != 0 || strings.Contains(plan.Access, "Tailscale") {
		t.Fatalf("blocked = %v, access = %q", plan.Blocked, plan.Access)
	}
	in := server.installInput()
	if in.RouterGroup != "" || in.AccessCIDRs == nil {
		t.Fatalf("input = %+v, want no router and the access ranges of the wizard", in)
	}
}

func TestRemoveNeedsTheNameOfTheEnvironment(t *testing.T) {
	server, handler, _ := placedServer(t)
	code, answer := post(t, server, handler, "/api/aws/remove", `{"env":"prod-2"}`)
	message, _ := answer["error"].(string)
	if code != http.StatusBadRequest || !strings.Contains(message, "type the name") {
		t.Fatalf("status = %d, error = %q", code, message)
	}
	if server.job != nil {
		t.Fatal("a removal started")
	}
}
