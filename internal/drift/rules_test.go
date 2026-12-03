package drift_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/drift"
)

// fixture is the rules file of the test of the drift module of OpenTofu, so that the Go
// checks and the module read the same file.
const fixture = "../../platform/stacks/local/40-platform/tests/drift-rules.json"

func readFixture(t *testing.T) drift.Rules {
	t.Helper()
	text, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := drift.Parse(text)
	if err != nil {
		t.Fatalf("the fixture of the module is not valid: %v", err)
	}
	return rules
}

func TestTheFixtureOfTheModuleIsValidAndNamesEachOwner(t *testing.T) {
	rules := readFixture(t)
	if owner, found := rules.LabelOwner("policy.kyverno.io/severity"); !found ||
		owner.Owner != "kyverno" {
		t.Errorf("a key of a delegated prefix has the owner %+v, %v", owner, found)
	}
	if _, found := rules.LabelOwner("team"); !found {
		t.Error("an exact delegated key has no owner")
	}
	if _, found := rules.LabelOwner("teams"); found {
		t.Error("an exact pattern matches a longer key")
	}
	if _, found := rules.LabelOwner("policy.kyverno.io"); found {
		t.Error("a prefix pattern matches its domain without the slash")
	}
	if _, found := rules.AnnotationOwner("team"); found {
		t.Error("a label pattern matches an annotation")
	}
	if owner, found := rules.InputsOwner("harbor"); !found || owner.Owner != "external-secrets" {
		t.Errorf("the inputs of harbor have the owner %+v, %v", owner, found)
	}
	if _, found := rules.InputsOwner("other"); found {
		t.Error("a pack without a delegation has an owner of its inputs")
	}
}

func TestNoTextHasNoRules(t *testing.T) {
	rules, err := drift.Parse([]byte(" \n"))
	if err != nil || len(rules.Keep)+len(rules.Delegate) != 0 {
		t.Fatalf("empty text gives %+v, %v", rules, err)
	}
}

func TestEncodeReadsBack(t *testing.T) {
	rules := readFixture(t)
	text, err := rules.Encode()
	if err != nil {
		t.Fatal(err)
	}
	again, err := drift.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	if change := drift.Compare(rules, again); change.Changed() {
		t.Errorf("the encoded rules differ: %+v\n%s", change, text)
	}
}

const record = `"reason": "why", "requested_by": "alice", "work_item": "WI-0007"`

func TestTheChecksRefuseRulesThatAreNotValid(t *testing.T) {
	cases := map[string]struct{ text, want string }{
		"unknown field": {`{"keep": [], "ignore": []}`, "unknown field"},
		"no reason": {`{"delegate": [{"owner": "kyverno", "labels": ["team"],
			"requested_by": "alice", "work_item": "WI-0007"}]}`, "reason is empty"},
		"no work item": {`{"delegate": [{"owner": "kyverno", "labels": ["team"],
			"reason": "why", "requested_by": "alice"}]}`, "is not a work item"},
		"key of the platform": {`{"delegate": [{"owner": "kyverno", "labels": ["clanker_env"],
			` + record + `}]}`, "matches keys of the platform"},
		"prefix of the platform": {`{"delegate": [{"owner": "kyverno",
			"labels": ["clanker.dev/*"], ` + record + `}]}`, "matches keys of the platform"},
		"regular expression": {`{"delegate": [{"owner": "kyverno", "labels": ["^team.*$"],
			` + record + `}]}`, "neither a key nor a prefix"},
		"bare star": {`{"delegate": [{"owner": "kyverno", "annotations": ["*"],
			` + record + `}]}`, "neither a key nor a prefix"},
		"other secret": {`{"delegate": [{"owner": "eso", "secrets": ["harbor/harbor-db"],
			` + record + `}]}`, "not the Secret of the inputs"},
		"nothing delegated": {`{"delegate": [{"owner": "kyverno", ` + record + `}]}`,
			"delegates no label"},
		"owner with a space": {`{"delegate": [{"owner": "Kyverno policies",
			"labels": ["team"], ` + record + `}]}`, "owner is not the name"},
		"kept key of the platform": {`{"keep": [{"namespace": "harbor",
			"labels": {"clanker_ttl": "1"}, ` + record + `}]}`, "is a key of the platform"},
		"kept value": {`{"keep": [{"namespace": "harbor", "labels": {"team": "a b"},
			` + record + `}]}`, "is not a label value"},
		"kept nothing": {`{"keep": [{"namespace": "harbor", ` + record + `}]}`,
			"keeps no label"},
		"kept and delegated": {`{"keep": [{"namespace": "harbor", "labels": {"team": "a"},
			` + record + `}], "delegate": [{"owner": "kyverno", "labels": ["team"],
			` + record + `}]}`, "is kept and delegated to kyverno"},
		"kept twice": {`{"keep": [{"namespace": "harbor", "labels": {"team": "a"},
			` + record + `}, {"namespace": "harbor", "labels": {"team": "b"}, ` + record +
			`}]}`, "keeps label team twice"},
		"two owners": {`{"delegate": [{"owner": "kyverno", "labels": ["team"], ` + record +
			`}, {"owner": "gatekeeper", "labels": ["team"], ` + record + `}]}`,
			"delegated to kyverno and to gatekeeper"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := drift.Parse([]byte(c.text))
			if !errors.Is(err, drift.ErrInvalid) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("want %q, got %v", c.want, err)
			}
		})
	}
}

func TestAChangeOfTheDelegationsNeedsT3AndOfTheKeptLabelsT2(t *testing.T) {
	base := readFixture(t)
	if tier, rule := drift.Compare(base, base).Floor(); tier != "" || rule != "" {
		t.Errorf("rules that do not change have the floor %s %s", tier, rule)
	}
	kept := readFixture(t)
	kept.Keep[0].Labels["policy.example.com/owner"] = "research"
	change := drift.Compare(base, kept)
	if tier, rule := change.Floor(); tier != "T2" || rule != "kept-change" {
		t.Errorf("a change of a kept label has the floor %s %s", tier, rule)
	}
	removed := readFixture(t)
	removed.Delegate = removed.Delegate[:1]
	if tier, rule := drift.Compare(base, removed).Floor(); tier != "T3" ||
		rule != "delegation-change" {
		t.Errorf("the removal of a delegation has the floor %s %s", tier, rule)
	}
	if err := drift.Compare(base, removed).CheckAdded("WI-0099"); err != nil {
		t.Errorf("a removal adds no entry, but: %v", err)
	}
}

func TestAnAddedEntryMustNameTheWorkItemOfItsPullRequest(t *testing.T) {
	base := readFixture(t)
	head := readFixture(t)
	head.Delegate = append(head.Delegate, drift.Delegation{Owner: "gatekeeper",
		Labels: []string{"gatekeeper.sh/*"}, Record: drift.Record{Reason: "why",
			RequestedBy: "alice", WorkItem: "WI-0031"}})
	change := drift.Compare(base, head)
	if len(change.Added) != 1 {
		t.Fatalf("want one added entry, got %+v", change.Added)
	}
	if err := change.CheckAdded("WI-0040"); !errors.Is(err, drift.ErrInvalid) ||
		!strings.Contains(err.Error(), "set its work_item to WI-0040") {
		t.Errorf("an entry that names another work item: %v", err)
	}
	if err := change.CheckAdded("WI-0031"); err != nil {
		t.Errorf("an entry that names its work item: %v", err)
	}
}

func TestKeptSetPutsALabelOrAnAnnotation(t *testing.T) {
	var kept drift.Kept
	kept.Set(drift.FieldLabel, "team", "a")
	kept.Set(drift.FieldAnnotation, "example.com/contact", "b")
	if kept.Labels["team"] != "a" || kept.Annotations["example.com/contact"] != "b" ||
		len(kept.Labels)+len(kept.Annotations) != 2 {
		t.Errorf("kept is %+v", kept)
	}
}

func TestAPathIsTheFileOfOneEnvironment(t *testing.T) {
	if got := drift.Path("local"); got != "platform/drift/local.json" ||
		!strings.HasPrefix(got, drift.Dir) {
		t.Errorf("the path is %s", got)
	}
}

func TestUnkeepLetsANewEntryKeepAnotherValue(t *testing.T) {
	rules := readFixture(t)
	rules.Unkeep("harbor", drift.FieldLabel, "policy.example.com/owner")
	if len(rules.Keep) != 1 || rules.Keep[0].Annotations["example.com/contact"] != "team-a" {
		t.Fatalf("the entry that kept only the label must go, the other stay: %+v", rules.Keep)
	}
	rules.Keep = append(rules.Keep, drift.Kept{Namespace: "harbor",
		Labels: map[string]string{"policy.example.com/owner": "research"},
		Record: drift.Record{Reason: "why", RequestedBy: "alice", WorkItem: "WI-0040"}})
	if err := rules.Validate(); err != nil {
		t.Errorf("a new value of a key that is no longer kept: %v", err)
	}
	rules.Unkeep("other", drift.FieldAnnotation, "example.com/contact")
	if len(rules.Keep) != 2 {
		t.Errorf("a key of another namespace changed the rules: %+v", rules.Keep)
	}
}
