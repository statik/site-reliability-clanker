package runner

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

// statePlan has a namespace and a Secret in its state, and a Helm release, which is no
// Kubernetes object of the provider.
const statePlan = `{"prior_state": {"values": {"root_module": {"resources": [
 {"address": "kubernetes_namespace_v1.app", "mode": "managed",
  "type": "kubernetes_namespace_v1", "values": {"metadata": [{"name": "harbor"}]}},
 {"address": "kubernetes_secret_v1.db", "mode": "managed", "type": "kubernetes_secret_v1",
  "values": {"metadata": [{"name": "harbor-db", "namespace": "harbor"}],
   "data": {"PGPASSWORD": "must-not-be-read"}}},
 {"address": "helm_release.app", "mode": "managed", "type": "helm_release",
  "values": {"name": "harbor"}}]}}}}`

// A plan job of a drift check reads the metadata of each object of its state and of each
// Secret that another tool supplies, and nothing more.
func TestADriftCheckReadsTheMetadataOfEachObject(t *testing.T) {
	started := [][]string{}
	kubectl := func(args ...string) ([]byte, error) {
		started = append(started, args)
		switch args[2] {
		case "harbor-inputs":
			return []byte(`Error from server (NotFound): secrets "harbor-inputs" not found`),
				errors.New("exit status 1")
		case "harbor":
			return []byte(`{"labels":{"team":"blue"},"managedFields":[{"manager":"kyverno",` +
				`"fieldsV1":{"f:metadata":{"f:labels":{"f:team":{}}}}}]}`), nil
		}
		return []byte(`{"labels":{}}`), nil
	}
	var log bytes.Buffer
	more := []jobspec.ObjectRef{{Resource: "secret", Namespace: "harbor", Name: "harbor-inputs"}}
	objects, err := inspect([]byte(statePlan), more, kubectl, &log)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"get", "namespace", "harbor", "-o", "jsonpath={.metadata}"},
		{"get", "secret", "harbor-db", "-o", "jsonpath={.metadata}", "-n", "harbor"},
		{"get", "secret", "harbor-inputs", "-o", "jsonpath={.metadata}", "-n", "harbor"},
	}
	if !reflect.DeepEqual(started, want) {
		t.Errorf("started %q, want %q", started, want)
	}
	if len(objects) != 3 || objects[0].Labels["team"] != "blue" ||
		objects[0].Managers[0].Fields[0] != "metadata.labels.team" ||
		objects[0].Address != "kubernetes_namespace_v1.app" {
		t.Fatalf("the objects are %+v", objects)
	}
	if !objects[2].Missing || objects[2].Address != "" {
		t.Errorf("the supplied Secret is %+v", objects[2])
	}
	if !strings.Contains(log.String(), "read the metadata of 3 objects") {
		t.Errorf("the log is %q", log.String())
	}
}

func TestAPlanThatCannotBeReadIsNoInspection(t *testing.T) {
	var log bytes.Buffer
	_, err := inspect([]byte("{"), nil, func(...string) ([]byte, error) {
		t.Error("a program started")
		return nil, nil
	}, &log)
	if err == nil || !strings.Contains(log.String(), "were not read") {
		t.Errorf("want an error and a line in the log, got %v and %q", err, log.String())
	}
}
