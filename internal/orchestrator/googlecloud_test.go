package orchestrator

import (
	"reflect"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/policy"
)

var googleEnvironment = EnvConfig{Name: "gcp-prod", Cloud: "gcp", Region: "us-central1",
	Project: "example-project", Backend: map[string]string{"bucket": "state-of-gcp-prod"}}

func TestTheBackendOnGoogleCloudHasABucketAndAPrefixAndNoKey(t *testing.T) {
	want := map[string]string{"bucket": "state-of-gcp-prod", "prefix": "gcp-prod/30-data"}
	if got := cloudBackend(googleEnvironment, "30-data"); !reflect.DeepEqual(got, want) {
		t.Errorf("backend = %v, want %v", got, want)
	}
	if _, found := googleEnvironment.Backend["prefix"]; found {
		t.Error("cloudBackend changed the backend of the environment")
	}
}

func TestTheVariablesOnGoogleCloudHaveTheProject(t *testing.T) {
	got := cloudVariables(googleEnvironment, map[string]string{"TF_VAR_admin_token": "token"})
	want := map[string]string{"TF_VAR_admin_token": "token", "TF_VAR_env_name": "gcp-prod",
		"TF_VAR_region": "us-central1", "TF_VAR_state_location": "state-of-gcp-prod",
		"TF_VAR_project_id": "example-project"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("variables = %v, want %v", got, want)
	}
}

func TestTheVariablesOnAWSHaveNoProject(t *testing.T) {
	env := EnvConfig{Name: "aws-prod", Cloud: "aws", Region: "eu-west-1",
		Backend: map[string]string{"bucket": "state"}}
	if _, found := cloudVariables(env, nil)["TF_VAR_project_id"]; found {
		t.Error("an environment on AWS got TF_VAR_project_id")
	}
}

func TestTheApplyWindowOnGoogleCloudIsOneHour(t *testing.T) {
	if got := googleEnvironment.ApplyWindow(); got != time.Hour {
		t.Errorf("apply window = %s, want one hour", got)
	}
	if got := (EnvConfig{Cloud: "local"}).ApplyWindow(); got != policy.WindowReserve {
		t.Errorf("apply window of the local target = %s, want %s", got, policy.WindowReserve)
	}
}
