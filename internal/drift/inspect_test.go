package drift_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/drift"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

func TestTheObjectsOfTheStateAreItsManagedKubernetesResources(t *testing.T) {
	objects, err := drift.ObjectsOfState([]byte(platformPlan))
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, o := range objects {
		got = append(got, o.Resource+" "+o.Namespace+"/"+o.Name+" "+o.Address)
	}
	slices.Sort(got)
	want := []string{
		"configmap clanker-platform/policy module.platform.kubernetes_config_map_v1.policy",
		"namespace /clanker-gateway module.platform.kubernetes_namespace_v1.gateway",
		"namespace /harbor " + harborAddress,
		"secret clanker-observe/collector module.platform.kubernetes_secret_v1.collector",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the objects are\n%s\nwant\n%s", strings.Join(got, "\n"),
			strings.Join(want, "\n"))
	}
}

func TestAReadAsksForTheMetadataOnly(t *testing.T) {
	args, err := drift.ReadArgs(jobspec.ObjectRef{Resource: "secret", Namespace: "harbor",
		Name: "harbor-inputs"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"get", "secret", "harbor-inputs", "-o", "jsonpath={.metadata}", "-n",
		"harbor"}
	if !slices.Equal(args, want) {
		t.Errorf("the read is %q", args)
	}
	args, err = drift.ReadArgs(jobspec.ObjectRef{Resource: "clusterrole.rbac.authorization.k8s.io",
		Name: "system:aggregate-to-admin"})
	if err != nil || slices.Contains(args, "-n") {
		t.Errorf("a cluster object: %q, %v", args, err)
	}
}

func TestAReadRefusesAFlagOrAResourceThatItDoesNotKnow(t *testing.T) {
	for _, ref := range []jobspec.ObjectRef{
		{Resource: "secret", Namespace: "harbor", Name: "--raw=/api"},
		{Resource: "secret", Namespace: "-A", Name: "harbor-inputs"},
		{Resource: "pods/exec", Namespace: "harbor", Name: "harbor"},
		{Resource: "secret", Namespace: "harbor", Name: ""},
	} {
		if args, err := drift.ReadArgs(ref); err == nil {
			t.Errorf("%+v gives the read %q", ref, args)
		}
	}
}

// printedMetadata is what kubectl prints for jsonpath={.metadata} of a Secret: the metadata
// with managedFields, and annotations that can hold a copy of the data.
const printedMetadata = `{"name":"harbor-inputs","namespace":"harbor",
 "labels":{"team":"blue"},
 "annotations":{
   "kubectl.kubernetes.io/last-applied-configuration":"{\"data\":{\"key\":\"c2VjcmV0\"}}",
   "reconcile.external-secrets.io/data-hash":"abc"},
 "managedFields":[
  {"apiVersion":"v1","fieldsType":"FieldsV1","manager":"HashiCorp","operation":"Update",
   "time":"2026-12-03T19:55:17Z",
   "fieldsV1":{"f:metadata":{"f:labels":{".":{},"f:clanker_env":{}}},"f:type":{}}},
  {"apiVersion":"v1","fieldsType":"FieldsV1","manager":"external-secrets","operation":"Apply",
   "time":"2026-12-03T19:55:22Z",
   "fieldsV1":{"f:data":{"f:license-file":{}},
     "f:metadata":{"f:annotations":{".":{},"f:reconcile.external-secrets.io/data-hash":{}}}}}]}`

func TestAReadKeepsLabelsKeysOfAnnotationsAndManagers(t *testing.T) {
	ref := jobspec.Object{ObjectRef: jobspec.ObjectRef{Resource: "secret", Namespace: "harbor",
		Name: "harbor-inputs"}}
	object := drift.ParseRead(ref, []byte(printedMetadata), nil)
	if object.Failure != "" || object.Missing || object.Labels["team"] != "blue" {
		t.Fatalf("the object is %+v", object)
	}
	if !slices.Equal(object.AnnotationKeys, []string{
		"kubectl.kubernetes.io/last-applied-configuration",
		"reconcile.external-secrets.io/data-hash"}) {
		t.Errorf("the annotation keys are %q", object.AnnotationKeys)
	}
	if len(object.Managers) != 2 {
		t.Fatalf("the managers are %+v", object.Managers)
	}
	eso := object.Managers[1]
	if eso.Manager != "external-secrets" || eso.Operation != "Apply" ||
		!slices.Equal(eso.Fields, []string{"data.license-file",
			"metadata.annotations.reconcile.external-secrets.io/data-hash"}) {
		t.Errorf("the manager is %+v", eso)
	}
	if provider := object.Managers[0]; !slices.Equal(provider.Fields,
		[]string{"metadata.labels.clanker_env", "type"}) {
		t.Errorf("the provider wrote %q", provider.Fields)
	}
	for _, field := range []string{"c2VjcmV0", "data\\\":"} {
		if strings.Contains(strings.Join(object.AnnotationKeys, " "), field) {
			t.Errorf("the object holds a value of an annotation: %+v", object)
		}
	}
}

func TestAReadThatFailsSaysWhy(t *testing.T) {
	ref := jobspec.Object{ObjectRef: jobspec.ObjectRef{Resource: "secret", Namespace: "harbor",
		Name: "harbor-inputs"}}
	missing := drift.ParseRead(ref, []byte(`Error from server (NotFound): secrets `+
		`"harbor-inputs" not found`), errors.New("exit status 1"))
	if !missing.Missing || missing.Failure != "" {
		t.Errorf("a missing object is %+v", missing)
	}
	denied := drift.ParseRead(ref, []byte("Error from server (Forbidden): secrets is "+
		"forbidden\nmore"), errors.New("exit status 1"))
	if denied.Missing || !strings.Contains(denied.Failure, "Forbidden") ||
		strings.Contains(denied.Failure, "more") {
		t.Errorf("a refused read is %+v", denied)
	}
	garbled := drift.ParseRead(ref, []byte("Warning: something\n{"), nil)
	if !strings.Contains(garbled.Failure, "decode the metadata") {
		t.Errorf("output that is not JSON gives %+v", garbled)
	}
}
