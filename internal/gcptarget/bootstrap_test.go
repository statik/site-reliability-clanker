package gcptarget

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// fixtureText is what `tofu output -json` prints for layer 00-bootstrap of the environment
// sandbox in the project fixture-project.
func fixtureText(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile("testdata/bootstrap-outputs.json")
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// fixtureOutputs returns the outputs of the fixture, to change before encode.
func fixtureOutputs(t *testing.T) map[string]map[string]any {
	t.Helper()
	outputs := map[string]map[string]any{}
	if err := json.Unmarshal([]byte(fixtureText(t)), &outputs); err != nil {
		t.Fatal(err)
	}
	return outputs
}

func encode(t *testing.T, outputs any) string {
	t.Helper()
	raw, err := json.Marshal(outputs)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestParseBootstrapGivesTheProjectTheRegionTheBackendAndTheAccounts(t *testing.T) {
	b, err := ParseBootstrap(fixtureText(t))
	if err != nil {
		t.Fatal(err)
	}
	if b.Project != "fixture-project" || b.Region != "us-central1" || !b.DenyGuard {
		t.Errorf("project %q, region %q, deny guard %t", b.Project, b.Region, b.DenyGuard)
	}
	if want := map[string]string{"bucket": "fixture-project-sandbox-state"}; !reflect.DeepEqual(
		b.Backend, want) {
		t.Errorf("backend = %v, want %v", b.Backend, want)
	}
	if len(b.Accounts) != 8 || b.Accounts["planner"] != plannerAccount ||
		b.Accounts["applier-30-data"] != applierAccount {
		t.Errorf("accounts = %v", b.Accounts)
	}
	// The outputs have the form of the outputs of an apply job: the value of each, by name.
	if len(b.Outputs) != len(bootstrapOutputs) || b.Outputs["clanker_ttl"] != "72h" ||
		b.Outputs["deny_guard"] != true || b.Outputs["project_id"] != "fixture-project" {
		t.Errorf("outputs = %v", b.Outputs)
	}
	identities, isMap := b.Outputs["identities"].(map[string]any)
	if !isMap || identities["planner"] != plannerAccount {
		t.Errorf("output identities = %#v", b.Outputs["identities"])
	}
}

func TestEachOutputOfTheLayerIsRequired(t *testing.T) {
	for _, name := range bootstrapOutputs {
		outputs := fixtureOutputs(t)
		delete(outputs, name)
		want := "the output " + name + " of layer 00-bootstrap is missing: apply layer " +
			"00-bootstrap of this release"
		if _, err := ParseBootstrap(encode(t, outputs)); err == nil ||
			!strings.Contains(err.Error(), want) {
			t.Errorf("without %s: error = %v, want %q", name, err, want)
		}
	}
}

// bootstrapRefusal is one change of the fixture that ParseBootstrap refuses.
type bootstrapRefusal struct {
	name   string
	change func(map[string]map[string]any)
	want   string
}

// setValue returns a change that sets the value of an output.
func setValue(name string, value any) func(map[string]map[string]any) {
	return func(o map[string]map[string]any) { o[name]["value"] = value }
}

// setAccount returns a change that sets the account of an identity.
func setAccount(identity, email string) func(map[string]map[string]any) {
	return func(o map[string]map[string]any) {
		accounts, _ := o["identities"]["value"].(map[string]any)
		accounts[identity] = email
	}
}

func outputRefusals() []bootstrapRefusal {
	return []bootstrapRefusal{
		{"unknown output", func(o map[string]map[string]any) {
			o["cluster_name"] = o["clanker_ttl"]
		}, `layer 00-bootstrap has no output "cluster_name"`},
		{"sensitive output", func(o map[string]map[string]any) {
			o["evidence_bucket"]["sensitive"] = true
		}, "the output evidence_bucket of layer 00-bootstrap is sensitive"},
		{"no value", func(o map[string]map[string]any) {
			delete(o["region"], "value")
		}, "the output region of layer 00-bootstrap has no `sensitive` or no `value`"},
		{"no sensitive", func(o map[string]map[string]any) {
			delete(o["project_id"], "sensitive")
		}, "the output project_id of layer 00-bootstrap has no `sensitive` or no `value`"},
		{"unknown field of an output", func(o map[string]map[string]any) {
			o["clanker_ttl"]["description"] = "lifetime"
		}, `unknown field "description"`},
	}
}

func valueRefusals() []bootstrapRefusal {
	return []bootstrapRefusal{
		{"prefix in the backend", setValue("state_backend", map[string]any{
			"bucket": "fixture-project-sandbox-state", "prefix": "other/10-network"}),
			`state_backend of layer 00-bootstrap has the setting "prefix"`},
		{"backend with no bucket", setValue("state_backend", map[string]any{}),
			"state_backend of layer 00-bootstrap has no value for bucket"},
		{"backend that is not text", setValue("state_backend", map[string]any{"bucket": 7}),
			"state_backend of layer 00-bootstrap is not a map of text values"},
		{"project that is not text", setValue("project_id", 12345678),
			"the output project_id of layer 00-bootstrap is not text"},
		{"project that is not a project ID", setValue("project_id", "Fixture Project"),
			`the output project_id of layer 00-bootstrap is "Fixture Project", which is not a ` +
				"project ID"},
		{"empty region", setValue("region", ""),
			`the output region of layer 00-bootstrap is "", which is not the name of a region`},
		{"zone for a region", setValue("region", "us-central1-a"),
			`the output region of layer 00-bootstrap is "us-central1-a"`},
		{"deny guard that is text", setValue("deny_guard", "true"),
			"the output deny_guard of layer 00-bootstrap is not true or false"},
		{"identities that are a list", setValue("identities", []string{plannerAccount}),
			"the output identities of layer 00-bootstrap is not a map of text values"},
		{"no identity", setValue("identities", map[string]string{}),
			"the accounts of the identities name no identity"},
		{"account of another project", setAccount("planner",
			"clanker-sandbox-planner@other-project.iam.gserviceaccount.com"),
			`the account of the identity planner is "clanker-sandbox-planner@other-project.` +
				`iam.gserviceaccount.com", which is not the email of a service account of the ` +
				"project fixture-project"},
		{"account that is a member", setAccount("planner", "serviceAccount:"+plannerAccount),
			"which is not the email of a service account"},
		{"account with no name", setAccount("planner", "@fixture-project.iam.gserviceaccount.com"),
			"which is not the email of a service account"},
	}
}

func TestParseBootstrapRefusesOutputsThatAreNotThoseOfTheLayer(t *testing.T) {
	for _, c := range append(outputRefusals(), valueRefusals()...) {
		outputs := fixtureOutputs(t)
		c.change(outputs)
		if _, err := ParseBootstrap(encode(t, outputs)); err == nil ||
			!strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error = %v, want %q", c.name, err, c.want)
		}
	}
	for _, text := range []string{"", "not JSON", `["state_backend"]`} {
		if _, err := ParseBootstrap(text); err == nil ||
			!strings.Contains(err.Error(), "not what `tofu output -json` prints") {
			t.Errorf("%q: error = %v", text, err)
		}
	}
}

func TestBootstrapOutputsAreTheOutputsOfTheStack(t *testing.T) {
	source, err := os.ReadFile("../../platform/stacks/gcp/00-bootstrap/outputs.tf")
	if err != nil {
		t.Fatal(err)
	}
	declared := []string{}
	for _, match := range regexp.MustCompile(`(?m)^output "([^"]+)"`).FindAllStringSubmatch(
		string(source), -1) {
		declared = append(declared, match[1])
	}
	slices.Sort(declared)
	if !slices.Equal(declared, bootstrapOutputs) {
		t.Fatalf("outputs.tf declares %v, the control plane reads %v: change both together",
			declared, bootstrapOutputs)
	}
	fixture := []string{}
	for name := range fixtureOutputs(t) {
		fixture = append(fixture, name)
	}
	slices.Sort(fixture)
	if !slices.Equal(fixture, bootstrapOutputs) {
		t.Fatalf("the fixture has the outputs %v, the control plane reads %v", fixture,
			bootstrapOutputs)
	}
}

// The issuer finds the account of each identity of the layer in the environment of the
// fixture.
func TestTheAccountsOfTheLayerAreThoseThatTheIssuerAccepts(t *testing.T) {
	b, err := ParseBootstrap(fixtureText(t))
	if err != nil {
		t.Fatal(err)
	}
	issuer := New(nil, b, nil)
	for identity, email := range b.Accounts {
		got, err := issuer.account(grantOf("sandbox", identity))
		if err != nil || got != email {
			t.Errorf("identity %s: account %q, error %v; want %s", identity, got, err, email)
		}
	}
}

// accountID builds the account ID as the module of the agent identities does. The module
// is HCL, so this test checks the lines that make the ID.
func TestAccountIDsFollowTheModuleOfTheAgentIdentities(t *testing.T) {
	source, err := os.ReadFile("../../platform/modules/gcp/agent-identities/main.tf")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		`{ observer = "observer", planner = "planner", debugger = "debugger" },`,
		`{ for layer in local.layers : "applier-${layer}" => "apply-${split("-", layer)[0]}" },`,
		`account_prefix = "clanker-${var.env_name}"`,
		`account_id   = "${local.account_prefix}-${each.value}"`,
	} {
		if !strings.Contains(string(source), line) {
			t.Errorf("main.tf of the agent identities has no line %s: change accountID and the "+
				"module together", line)
		}
	}
	cases := map[string]string{"planner": "clanker-sandbox-planner",
		"debugger": "clanker-sandbox-debugger", "observer": "clanker-sandbox-observer",
		"applier-10-network":  "clanker-sandbox-apply-10",
		"applier-40-platform": "clanker-sandbox-apply-40"}
	for identity, want := range cases {
		if got := accountID("sandbox", identity); got != want {
			t.Errorf("accountID(sandbox, %s) = %q, want %q", identity, got, want)
		}
	}
}
