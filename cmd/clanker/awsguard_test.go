package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// foreignDestroyPlan is a destroy plan that would delete a security group of another
// environment, as a state that an approved plan filled with an import would hold.
const foreignDestroyPlan = `{"format_version":"1.2","resource_changes":[{"address":` +
	`"aws_security_group.borrowed","mode":"managed","type":"aws_security_group","change":` +
	`{"actions":["delete"],"before":{"id":"sg-0f0e","tags_all":{"clanker_env":"other-env"}}}}]}`

func TestDestroyOnAWSDeletesNothingOfAPlanThatTheGuardRefuses(t *testing.T) {
	f := newOperatorFake(t)
	withLayerStates(f)
	f.write(filepath.Join(f.dir, "destroy-plan.json"), foreignDestroyPlan)
	var out bytes.Buffer
	err := destroyAWS(context.Background(), f.options(), &out)
	if err == nil || !strings.Contains(err.Error(), "the installer refused the plan of layer "+
		"30-data (removal), and nothing of it was applied: it would delete "+
		"aws_security_group.borrowed (sg-0f0e), which carries clanker_env=other-env") {
		t.Fatalf("error = %v, want the refusal of the plan of 30-data", err)
	}
	if !strings.Contains(out.String(), "The plan of layer 30-data (removal): 0 to add, 0 to "+
		"change, 1 to destroy.") {
		t.Errorf("the output lacks the summary of the plan: %s", out.String())
	}
	checkNothingApplied(t, f)
	state, readErr := os.ReadFile(f.s3Path("30-data"))
	if readErr != nil || string(state) != appliedState {
		t.Errorf("the state of 30-data changed: %s, %v", state, readErr)
	}
}

// checkNothingApplied checks that no call applied a plan or moved a state.
func checkNothingApplied(t *testing.T, f *operatorFake) {
	t.Helper()
	for _, call := range f.calls() {
		if strings.Contains(call, "|apply") || strings.Contains(call, "-migrate-state") {
			t.Errorf("a refused plan was followed by %q", call)
		}
	}
}

func TestBootstrapOnAWSAppliesNothingOfAPlanThatTheGuardRefuses(t *testing.T) {
	f := newOperatorFake(t)
	f.write(filepath.Join(f.dir, "apply-plan.json"), `{"resource_changes":[{"address":`+
		`"module.agent_identities.aws_iam_role.standing[\"planner\"]","mode":"managed",`+
		`"type":"aws_iam_role","change":{"actions":["update"],"before":{"id":"team-role",`+
		`"tags_all":{"team":"other"}}}}]}`)
	err := bootstrapAWS(context.Background(), f.options(), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "the installer refused the plan of layer "+
		"00-bootstrap (apply)") || !strings.Contains(err.Error(), "(team-role), which does "+
		"not carry the tag clanker_env") {
		t.Fatalf("error = %v, want the refusal of the plan of 00-bootstrap", err)
	}
	if applies := f.callsOf("00-bootstrap", "apply"); len(applies) != 0 {
		t.Errorf("a refused plan was applied: %q", applies)
	}
	if put := f.put(); put != nil {
		t.Errorf("a setting was written after a refused plan: %+v", put)
	}
}
