package drift_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/drift"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/planfacts"
)

// platformPlan is a drift plan of 40-platform in the form of `tofu show -json`. A policy
// engine added a label and an annotation to the namespace harbor, a person changed the
// retention of a ConfigMap, and a controller wrote the data of a Secret. The provider
// ignores the delegated keys, so neither the state nor a change holds them.
const platformPlan = `{
 "resource_changes": [
  {"address": "module.platform.module.pack[\"harbor\"].kubernetes_namespace_v1.app",
   "type": "kubernetes_namespace_v1", "name": "app",
   "change": {"actions": ["update"],
    "before": {"id": "harbor", "metadata": [{"name": "harbor", "generation": 0,
      "labels": {"clanker_env": "local", "clanker.dev/application": "true",
        "policy.example.com/owner": "payments"},
      "annotations": {"example.com/contact": "team-a"}}]},
    "after": {"id": "harbor", "metadata": [{"name": "harbor",
      "labels": {"clanker_env": "local", "clanker.dev/application": "true"},
      "annotations": null}]},
    "before_sensitive": {}, "after_sensitive": {}}},
  {"address": "module.platform.kubernetes_config_map_v1.policy",
   "type": "kubernetes_config_map_v1", "name": "policy",
   "change": {"actions": ["update"],
    "before": {"metadata": [{"name": "policy", "namespace": "clanker-platform",
      "labels": {"clanker_env": "local"}}], "data": {"retention": "1"}},
    "after": {"metadata": [{"name": "policy", "namespace": "clanker-platform",
      "labels": {"clanker_env": "local"}}], "data": {"retention": "7"}},
    "before_sensitive": {}, "after_sensitive": {}}},
  {"address": "module.platform.kubernetes_secret_v1.collector",
   "type": "kubernetes_secret_v1", "name": "collector",
   "change": {"actions": ["update"],
    "before": {"metadata": [{"name": "collector", "namespace": "clanker-observe",
      "annotations": {"kubectl.kubernetes.io/last-applied-configuration": "secret-copy"}}],
      "data": {"token": "old-token"}},
    "after": {"metadata": [{"name": "collector", "namespace": "clanker-observe",
      "annotations": {}}], "data": {"token": "new-token"}},
    "before_sensitive": {"data": true}, "after_sensitive": {"data": true}}},
  {"address": "module.platform.kubernetes_namespace_v1.gateway",
   "type": "kubernetes_namespace_v1", "name": "gateway",
   "change": {"actions": ["no-op"],
    "before": {"metadata": [{"name": "clanker-gateway", "labels": {"clanker_env": "local"}}]},
    "after": {"metadata": [{"name": "clanker-gateway", "labels": {"clanker_env": "local"}}]}}}
 ],
 "output_changes": {"public_address": {"actions": ["update"]}},
 "prior_state": {"values": {"root_module": {"resources": [
   {"address": "data.kubernetes_secret_v1.postgres_admin", "mode": "data",
    "type": "kubernetes_secret_v1",
    "values": {"metadata": [{"name": "postgres-admin", "namespace": "clanker-data"}]}}],
  "child_modules": [{"resources": [
   {"address": "module.platform.kubernetes_namespace_v1.gateway", "mode": "managed",
    "type": "kubernetes_namespace_v1",
    "values": {"metadata": [{"name": "clanker-gateway", "labels": {"clanker_env": "local"}}]}},
   {"address": "module.platform.kubernetes_secret_v1.collector", "mode": "managed",
    "type": "kubernetes_secret_v1",
    "values": {"metadata": [{"name": "collector", "namespace": "clanker-observe"}]}},
   {"address": "module.platform.kubernetes_config_map_v1.policy", "mode": "managed",
    "type": "kubernetes_config_map_v1",
    "values": {"metadata": [{"name": "policy", "namespace": "clanker-platform"}]}},
   {"address": "module.platform.helm_release.gateway", "mode": "managed",
    "type": "helm_release", "values": {"name": "gateway"}}],
   "child_modules": [{"resources": [
    {"address": "module.platform.module.pack[\"harbor\"].kubernetes_namespace_v1.app",
     "mode": "managed", "type": "kubernetes_namespace_v1",
     "values": {"metadata": [{"name": "harbor",
       "labels": {"clanker_env": "local", "clanker.dev/application": "true"}}]}}]}]}]}}}
}`

const harborAddress = `module.platform.module.pack["harbor"].kubernetes_namespace_v1.app`

// platformObjects are the objects that the plan job read after the plan.
func platformObjects() []jobspec.Object {
	provider := jobspec.FieldManager{Manager: "HashiCorp", Operation: "Update",
		Fields: []string{"data", "metadata.labels.clanker_env", "spec.replicas"}}
	return []jobspec.Object{
		{Address: harborAddress, ObjectRef: jobspec.ObjectRef{Resource: "namespace",
			Name: "harbor"},
			Labels: map[string]string{"clanker_env": "local", "clanker.dev/application": "true",
				"policy.example.com/owner": "payments", "kubernetes.io/metadata.name": "harbor"},
			AnnotationKeys: []string{"example.com/contact"},
			Managers: []jobspec.FieldManager{provider, {Manager: "policy-engine",
				Fields: []string{"metadata.annotations.example.com/contact",
					"metadata.labels.policy.example.com/owner"}}}},
		{Address: "module.platform.kubernetes_namespace_v1.gateway",
			ObjectRef: jobspec.ObjectRef{Resource: "namespace", Name: "clanker-gateway"},
			Labels:    map[string]string{"clanker_env": "local", "team": "blue"},
			AnnotationKeys: []string{"policies.kyverno.io/last-applied-patches",
				"example.com/other"},
			Managers: []jobspec.FieldManager{provider, {Manager: "kyverno",
				Fields: []string{"metadata.annotations.policies.kyverno.io/last-applied-patches",
					"metadata.labels.team"}}}},
		{Address: "module.platform.kubernetes_config_map_v1.policy",
			ObjectRef: jobspec.ObjectRef{Resource: "configmap", Namespace: "clanker-platform",
				Name: "policy"},
			Managers: []jobspec.FieldManager{provider, {Manager: "kubectl-edit",
				Fields: []string{"data.retention"}}}},
		{Address: "module.platform.kubernetes_secret_v1.collector",
			ObjectRef: jobspec.ObjectRef{Resource: "secret", Namespace: "clanker-observe",
				Name: "collector"},
			Managers: []jobspec.FieldManager{provider, {Manager: "sealed-secrets-controller",
				Fields: []string{"data.token"}}}},
		{ObjectRef: jobspec.ObjectRef{Resource: "secret", Namespace: "harbor",
			Name: "harbor-inputs"},
			Managers: []jobspec.FieldManager{{Manager: "external-secrets",
				Fields: []string{"data.license-file", "metadata.labels.team"}}}},
	}
}

func classify(t *testing.T, objects []jobspec.Object) drift.Report {
	t.Helper()
	facts, err := planfacts.Parse([]byte(platformPlan))
	if err != nil {
		t.Fatal(err)
	}
	report, err := drift.Classify(readFixture(t), []drift.LayerPlan{{Layer: "40-platform",
		PlanJSON: []byte(platformPlan), Facts: facts, Objects: objects}})
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func find(differences []drift.Difference, field, key string) (drift.Difference, bool) {
	at := slices.IndexFunc(differences, func(d drift.Difference) bool {
		return d.Field == field && d.Key == key
	})
	if at < 0 {
		return drift.Difference{}, false
	}
	return differences[at], true
}

func TestALabelThatAPolicyAddedIsADifferenceThatCanBeKept(t *testing.T) {
	report := classify(t, platformObjects())
	label, found := find(report.Unexpected, drift.FieldLabel, "policy.example.com/owner")
	if !found {
		t.Fatalf("the added label is not a difference: %+v", report.Unexpected)
	}
	if label.Kind != "Namespace" || label.Name != "harbor" || label.Environment != "payments" ||
		label.Code != "" || !label.Keepable || label.Layer != "40-platform" {
		t.Errorf("the label is %+v", label)
	}
	if !slices.Equal(label.ChangedBy, []string{"policy-engine"}) {
		t.Errorf("the label was changed by %q; want the policy engine, not the provider",
			label.ChangedBy)
	}
	annotation, found := find(report.Unexpected, drift.FieldAnnotation, "example.com/contact")
	if !found || annotation.Environment != "team-a" || !annotation.Keepable {
		t.Errorf("the annotation of the namespace is %+v, %v", annotation, found)
	}
}

func TestAnAttributeNamesItsManagerAndNoSecretValue(t *testing.T) {
	report := classify(t, platformObjects())
	retention := slices.IndexFunc(report.Unexpected, func(d drift.Difference) bool {
		return d.Detail == "data.retention: 1 → 7"
	})
	if retention < 0 {
		t.Fatalf("the change of the ConfigMap is not a difference: %+v", report.Unexpected)
	}
	if d := report.Unexpected[retention]; d.Keepable ||
		!slices.Equal(d.ChangedBy, []string{"kubectl-edit"}) || d.Kind != "ConfigMap" ||
		d.Namespace != "clanker-platform" {
		t.Errorf("the retention is %+v", d)
	}
	text := strings.Join(differenceTexts(report), "\n")
	for _, secret := range []string{"old-token", "new-token", "secret-copy"} {
		if strings.Contains(text, secret) {
			t.Errorf("the report holds %q:\n%s", secret, text)
		}
	}
	data := slices.IndexFunc(report.Unexpected, func(d drift.Difference) bool {
		return d.Kind == "Secret" && d.Detail == "data.token: (sensitive value changes)"
	})
	if data < 0 || !slices.Equal(report.Unexpected[data].ChangedBy,
		[]string{"sealed-secrets-controller"}) {
		t.Errorf("the data of the Secret: %+v", report.Unexpected)
	}
	if _, found := find(report.Unexpected, drift.FieldOutput, "public_address"); !found {
		t.Errorf("the output is not a difference: %+v", report.Unexpected)
	}
}

func differenceTexts(report drift.Report) []string {
	texts := []string{}
	for _, d := range append(slices.Clone(report.Unexpected), report.Delegated...) {
		texts = append(texts, d.Key, d.Environment, d.Code, d.Detail)
	}
	return texts
}

func TestADelegatedKeyIsOwnedByItsToolAndNotADifference(t *testing.T) {
	report := classify(t, platformObjects())
	team, found := find(report.Delegated, drift.FieldLabel, "team")
	if !found || team.Owner != "kyverno" || team.Name != "clanker-gateway" ||
		team.Environment != "blue" || team.WorkItem != "WI-0033" ||
		!slices.Equal(team.ChangedBy, []string{"kyverno"}) || team.Reason == "" {
		t.Errorf("the delegated label is %+v, %v", team, found)
	}
	patches, found := find(report.Delegated, drift.FieldAnnotation,
		"policies.kyverno.io/last-applied-patches")
	if !found || patches.Owner != "kyverno" {
		t.Errorf("the delegated annotation is %+v, %v", patches, found)
	}
}

func TestOnlyADelegatedKeyIsOwnedAndEachEntryHasAnID(t *testing.T) {
	report := classify(t, platformObjects())
	if _, found := find(report.Delegated, drift.FieldAnnotation, "example.com/other"); found {
		t.Error("an annotation that no delegation matches is listed as owned")
	}
	if _, found := find(report.Delegated, drift.FieldLabel, "kubernetes.io/metadata.name"); found {
		t.Error("a label of Kubernetes is listed as owned")
	}
	if _, found := find(report.Unexpected, drift.FieldLabel, "team"); found {
		t.Error("a delegated label is a difference")
	}
	if len(report.Unexpected) != 6 || len(report.Delegated) != 3 {
		t.Errorf("want 6 differences and 3 delegated entries, got %d and %d: %+v",
			len(report.Unexpected), len(report.Delegated), report)
	}
	if report.Unexpected[0].ID != "u1" || report.Delegated[0].ID != "d1" {
		t.Errorf("the IDs are %s and %s", report.Unexpected[0].ID, report.Delegated[0].ID)
	}
}

func TestASuppliedSecretIsOwnedAndSaysWhetherItExists(t *testing.T) {
	report := classify(t, platformObjects())
	secret, found := find(report.Delegated, drift.FieldSecret, "")
	if !found || secret.Owner != "external-secrets" || secret.Name != "harbor-inputs" ||
		secret.Environment != "present" || !slices.Equal(secret.ChangedBy,
		[]string{"external-secrets"}) {
		t.Errorf("the supplied Secret is %+v, %v", secret, found)
	}
	objects := platformObjects()
	objects[4].Missing, objects[4].Managers = true, nil
	report = classify(t, objects)
	secret, _ = find(report.Delegated, drift.FieldSecret, "")
	if secret.Environment != "missing" || !strings.Contains(secret.Detail,
		"external-secrets has not written it yet") {
		t.Errorf("a missing supplied Secret is %+v", secret)
	}
}

func TestAFailedReadIsANoteAndNotAnOwner(t *testing.T) {
	objects := platformObjects()
	objects[1].Failure = "forbidden"
	report := classify(t, objects)
	if _, found := find(report.Delegated, drift.FieldLabel, "team"); found {
		t.Error("an object whose read failed has an owned key")
	}
	if len(report.Notes) != 1 || !strings.Contains(report.Notes[0],
		"Namespace clanker-gateway failed: forbidden") {
		t.Errorf("the notes are %q", report.Notes)
	}
}

func TestWithoutObjectsTheReportHasTheDifferencesOnly(t *testing.T) {
	report := classify(t, nil)
	label, found := find(report.Unexpected, drift.FieldLabel, "policy.example.com/owner")
	if !found || len(label.ChangedBy) != 0 || len(report.Delegated) != 0 {
		t.Errorf("without objects: %+v", report)
	}
}

func TestAPlanThatIsNotJSONIsAnError(t *testing.T) {
	_, err := drift.Classify(drift.Rules{}, []drift.LayerPlan{{Layer: "30-data",
		PlanJSON: []byte("not json")}})
	if err == nil || !strings.Contains(err.Error(), "plan of 30-data") {
		t.Errorf("want an error that names the layer, got %v", err)
	}
}

func TestTheSecretsToReadAreTheSuppliedSecrets(t *testing.T) {
	refs := readFixture(t).SecretsToRead()
	want := []jobspec.ObjectRef{{Resource: "secret", Namespace: "harbor",
		Name: "harbor-inputs"}}
	if !slices.Equal(refs, want) {
		t.Errorf("the Secrets to read are %+v", refs)
	}
}
