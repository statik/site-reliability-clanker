package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/gcprunner"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// homeRunnerSetting is the setting CLANKER_GCP_RUNNER of the home stack on Google Cloud. The
// tofu test the_runner_setting_is_the_json_that_the_core_reads checks that phase 2 of the
// stack writes this JSON, with the email and the unique ID of the account of each identity.
var homeRunnerSetting = filepath.Join("..", "..", "internal", "setup", "stack", "gcp", "tests",
	"runner-setting.json")

// TestTheCoreReadsTheRunnerSettingOfTheHomeStack is the other half of that tofu test: the
// core reads the same file into a launcher, with a job and a runner account for each identity
// that the broker names for a plan and for the apply of each layer above 00-bootstrap. So a
// field that the stack adds, renames or drops fails one of the two tests.
func TestTheCoreReadsTheRunnerSettingOfTheHomeStack(t *testing.T) {
	text, err := os.ReadFile(homeRunnerSetting)
	if err != nil {
		t.Fatal(err)
	}
	config, err := parseGCPRunner(string(text))
	if err != nil {
		t.Fatalf("the core refuses the setting of the home stack: %v", err)
	}
	config.CoreURL = "https://src-test.gcp.example.com"
	if _, err := gcprunner.New(config, nil); err != nil {
		t.Fatalf("the launcher refuses the setting of the home stack: %v", err)
	}
	identities := []string{broker.IdentityFor(broker.KindPlan, "")}
	for _, layer := range orchestrator.Layers[1:] {
		identities = append(identities, broker.IdentityFor(broker.KindApply, layer))
	}
	slices.Sort(identities)
	if got := slices.Sorted(maps.Keys(config.Runners)); !slices.Equal(got, identities) {
		t.Errorf("the setting has the runners of %v, want %v", got, identities)
	}
	where := [3]string{config.Project, config.Region, config.Container}
	if where != [3]string{"test-project", "us-central1", "runner"} {
		t.Errorf("config = %+v", config)
	}
}
