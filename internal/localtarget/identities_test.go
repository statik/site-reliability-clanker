package localtarget

import (
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/pack"
)

func TestTheBindingsAreInTheNamespacesOfTheTargets(t *testing.T) {
	text := string(appIdentities([]pack.Targets{{Namespace: "harbor", DataNamespace: "harbor-store",
		WorkloadsNamespace: "harbor-workloads"}}))
	if strings.Contains(text, "{{") {
		t.Fatalf("a placeholder is left:\n%s", text)
	}
	inApp := strings.Count(text, "namespace: harbor}")
	inData := strings.Count(text, "namespace: harbor-store}")
	inWorkloads := strings.Count(text, "namespace: harbor-workloads}")
	if inApp != strings.Count(string(appIdentitiesManifest), "namespace: {{namespace}}}") ||
		inApp == 0 ||
		inData != strings.Count(string(dataIdentitiesManifest), "{{data_namespace}}") ||
		inData == 0 || inWorkloads != 1 {
		t.Errorf("%d bindings in harbor, %d in harbor-store and %d in harbor-workloads:\n%s",
			inApp, inData, inWorkloads, text)
	}
	if documents := strings.Count(text, "\nkind: "); documents != inApp+inData+inWorkloads {
		t.Errorf("%d documents for %d bindings:\n%s", documents, inApp+inData+inWorkloads,
			text)
	}
}

// The pods of the workloads namespace can have any spec. The applier of the application
// layer gets admin there, for the Role of the chart; the runbook and the debugger get
// nothing.
func TestOnlyTheApplierHasRightsInTheWorkloadsNamespace(t *testing.T) {
	text := string(appIdentities([]pack.Targets{{Namespace: "coder", DataNamespace: "clanker-data",
		WorkloadsNamespace: "coder-workloads"}}))
	there := []string{}
	for _, document := range strings.Split(text, "---\n") {
		if strings.Contains(document, "namespace: coder-workloads}") {
			there = append(there, document)
		}
	}
	applier := "subjects:\n  - {kind: ServiceAccount, name: clanker-applier-50-app, " +
		"namespace: clanker-system}\n"
	if len(there) != 1 || !strings.Contains(there[0], "kind: RoleBinding\n") ||
		!strings.Contains(there[0], "kind: ClusterRole, name: admin}") ||
		!strings.HasSuffix(there[0], applier) {
		t.Errorf("the documents in coder-workloads are not one binding of the applier to "+
			"admin:\n%s", strings.Join(there, "---\n"))
	}
	for _, identity := range []string{"clanker-runbook", "clanker-debugger", "clanker-observer"} {
		for _, document := range there {
			if strings.Contains(document, identity) {
				t.Errorf("%s has rights in coder-workloads:\n%s", identity, document)
			}
		}
	}
}

func TestATargetWithNoDataNamespaceGetsNoBindingForOne(t *testing.T) {
	text := string(appIdentities([]pack.Targets{{Namespace: "harbor"}}))
	if strings.Contains(text, "{{") ||
		strings.Count(text, "pods/exec") != strings.Count(string(appIdentitiesManifest),
			"pods/exec") ||
		strings.Count(text, "\nkind: ") != strings.Count(string(appIdentitiesManifest),
			"\nkind: ") {
		t.Errorf("the bindings have a placeholder or the rights of the data namespace:\n%s", text)
	}
	if !strings.Contains(text, "name: clanker-debugger, namespace: harbor}") {
		t.Errorf("the debugger has no binding in the namespace:\n%s", text)
	}
}

// With no targets, the layer of the platform is not applied and no namespace exists.
func TestNoBindingIsMadeBeforeTheTargetsAreKnown(t *testing.T) {
	known := false
	c := Credentials{Targets: func(env string) ([]pack.Targets, bool) {
		return []pack.Targets{{Namespace: "harbor-" + env}}, known
	}}
	if got := c.bindings("local"); got != nil {
		t.Errorf("bindings before the targets are known:\n%s", got)
	}
	known = true
	if got := string(c.bindings("local")); !strings.Contains(got, "namespace: harbor-local}") {
		t.Errorf("the bindings are not in the namespace of the environment:\n%s", got)
	}
}

// Each pack gets the bindings in its namespaces. The packs share the data namespace, which
// gets its bindings once.
func TestEachPackGetsTheBindingsInItsNamespaces(t *testing.T) {
	text := string(appIdentities([]pack.Targets{
		{Namespace: "paperboat", DataNamespace: "clanker-data"},
		{Namespace: "coder", DataNamespace: "clanker-data", WorkloadsNamespace: "coder-workloads"},
	}))
	perApp := strings.Count(string(appIdentitiesManifest), "namespace: {{namespace}}}")
	perData := strings.Count(string(dataIdentitiesManifest), "{{data_namespace}}")
	if strings.Count(text, "namespace: paperboat}") != perApp ||
		strings.Count(text, "namespace: coder}") != perApp ||
		strings.Count(text, "namespace: clanker-data}") != perData ||
		strings.Count(text, "namespace: coder-workloads}") != 1 {
		t.Errorf("the bindings of two packs:\n%s", text)
	}
}

// The runbook identity may exec into the data pod <namespace>-data-0 of a pack, which mounts
// the claim and runs no program of its own, and into no other pod of the namespace.
func TestTheRunbookExecsOnlyIntoTheDataPodOfAPack(t *testing.T) {
	text := string(appIdentities([]pack.Targets{{Namespace: "connect"}}))
	exec := "  - apiGroups: [\"\"]\n    resources: [\"pods/exec\"]\n" +
		"    resourceNames: [\"connect-data-0\"]\n    verbs: [\"create\", \"get\"]\n"
	if strings.Count(text, "pods/exec") != 1 || !strings.Contains(text, exec) {
		t.Errorf("the runbook role does not exec into connect-data-0 alone:\n%s", text)
	}
	runbook := strings.Split(text, "---\n")[1]
	if !strings.Contains(runbook, "kind: Role\nmetadata: {name: clanker-runbook, "+
		"namespace: connect}") || !strings.Contains(runbook, exec) {
		t.Errorf("the exec rule is not in the runbook role of the namespace:\n%s", runbook)
	}
}

// kubectl rollout status in the restart runbooks watches the deployment. Without watch it
// logs an error for each refused watch.
func TestTheRunbookRoleCanWatchTheDeploymentsItRestarts(t *testing.T) {
	text := string(appIdentities([]pack.Targets{{Namespace: "harbor"}}))
	want := "  - apiGroups: [\"apps\"]\n    resources: [\"deployments\"]\n" +
		"    verbs: [\"get\", \"list\", \"watch\", \"patch\"]\n"
	for _, document := range strings.Split(text, "---\n") {
		if !strings.Contains(document, "kind: Role\nmetadata: {name: clanker-runbook,") {
			continue
		}
		if !strings.Contains(document, want) {
			t.Errorf("the runbook role cannot watch deployments:\n%s", document)
		}
		return
	}
	t.Fatalf("no runbook role in harbor:\n%s", text)
}
