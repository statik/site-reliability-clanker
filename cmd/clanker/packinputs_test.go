package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/scrub"
)

const (
	keySetting  = "CLANKER_PACK_HARBOR_LICENSE_KEY"
	fileSetting = "CLANKER_PACK_HARBOR_LICENSE_FILE"
	// The file is a marker with no form of a real licence.
	markerFile = "marker-header\nmarker-line-that-is-secret-7f3a\nshort\n"
)

// licensed returns the second test pack with a licence that is a key or a file.
func licensed(t *testing.T) pack.Pack {
	t.Helper()
	app := packtest.Second(t)
	app.Deploy.Inputs = []pack.Input{
		{Key: "license-key", Title: "Licence key", Kind: pack.InputText, Group: "license"},
		{Key: "license-file", Title: "Licence file", Kind: pack.InputFile, Group: "license"},
	}
	return app
}

func settings(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestAPackWithoutInputsGivesTheJobsNoInput(t *testing.T) {
	orch := &orchestrator.Orchestrator{}
	if err := addPackInputs(orch, []pack.Pack{packtest.Second(t)}, nil, []byte("k"), settings(nil)); err != nil {
		t.Fatal(err)
	}
	if len(orch.JobVariables) != 0 {
		t.Errorf("JobVariables = %v", orch.JobVariables)
	}
}

func TestAPackWithoutItsLicenceDoesNotStart(t *testing.T) {
	err := addPackInputs(&orchestrator.Orchestrator{}, []pack.Pack{licensed(t)}, nil, []byte("k"),
		settings(nil))
	if err == nil {
		t.Fatal("the pack started without its licence")
	}
	for _, want := range []string{"the pack harbor", "does not install without its inputs",
		keySetting + " (Licence key) or " + fileSetting + " (Licence file, the file in base64)",
		"secrets.env", "SecureString"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not have %q", err, want)
		}
	}
}

func TestTheLicenceFileGoesToTheJobsAsTextAndTheScrubberHidesIt(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte(markerFile))
	orch := &orchestrator.Orchestrator{}
	err := addPackInputs(orch, []pack.Pack{packtest.Example(t), licensed(t)}, nil, []byte("k"),
		settings(map[string]string{
			fileSetting: encoded}))
	if err != nil {
		t.Fatal(err)
	}
	inputs := map[string]map[string]string{}
	if err := json.Unmarshal([]byte(orch.JobVariables[packInputsVariable]), &inputs); err != nil {
		t.Fatal(err)
	}
	if got := inputs["harbor"]; len(got) != 1 || got["license-file"] != markerFile {
		t.Errorf("the inputs of the jobs are %v", inputs)
	}
	revision := map[string]uint32{}
	if err := json.Unmarshal([]byte(orch.JobVariables[packInputsRevisionVariable]),
		&revision); err != nil || revision["harbor"] < 1 || revision["harbor"] > 1<<31 {
		t.Errorf("the revision is %v (%v)", revision, err)
	}
	// The core compares the same revision with the last apply of 40-platform.
	if orch.InputRevisions["harbor"] != revision["harbor"] {
		t.Errorf("InputRevisions = %v, the jobs get %v", orch.InputRevisions, revision)
	}
	for _, form := range []string{markerFile, encoded, "marker-line-that-is-secret-7f3a"} {
		if got := scrub.Text("log: " + form); strings.Contains(got, "7f3a") ||
			strings.Contains(got, encoded) {
			t.Errorf("the scrubber left %q", got)
		}
	}
}

// The core makes the value of a generated input and gives it to the jobs with the others;
// it needs no setting.
func TestAGeneratedInputGoesToTheJobsWithoutASetting(t *testing.T) {
	app := licensed(t)
	app.Deploy.Inputs = append(app.Deploy.Inputs,
		pack.Input{Key: "admin-password", Title: "Admin password", Kind: pack.InputGenerated})
	orch := &orchestrator.Orchestrator{}
	err := addPackInputs(orch, []pack.Pack{app}, nil, []byte("k"),
		settings(map[string]string{keySetting: "key-value-of-a-test"}))
	if err != nil {
		t.Fatal(err)
	}
	inputs := map[string]map[string]string{}
	if err := json.Unmarshal([]byte(orch.JobVariables[packInputsVariable]), &inputs); err != nil {
		t.Fatal(err)
	}
	if got := inputs["harbor"]; len(got) != 2 || len(got["admin-password"]) != 32 ||
		got["license-key"] != "key-value-of-a-test" {
		t.Errorf("the inputs of the jobs are %v", inputs)
	}
}

// The licence of a host pack never goes to a job: 40-platform would write it into a Secret
// of the cluster. The core writes it into the parameters of the host instead (E.12).
func TestTheInputsOfAHostPackGoToNoJob(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte(markerFile))
	orch := &orchestrator.Orchestrator{}
	err := addPackInputs(orch, []pack.Pack{packtest.Example(t), packtest.Host(t)}, nil,
		[]byte("k"), settings(map[string]string{"CLANKER_PACK_LEDGER_LICENSE_FILE": encoded}))
	if err != nil {
		t.Fatal(err)
	}
	if len(orch.JobVariables) != 0 || len(orch.InputRevisions) != 0 {
		t.Errorf("JobVariables = %v, InputRevisions = %v", orch.JobVariables,
			orch.InputRevisions)
	}
}

// The core reads the licence of a host pack from the setting of its name, and never a
// setting for a value that it makes itself.
func TestAHostPackReadsItsOwnSettings(t *testing.T) {
	got := hostSettings(settings(map[string]string{
		"CLANKER_PACK_LEDGER_LICENSE_KEY":    "key-of-ledger",
		"CLANKER_PACK_LEDGER_ADMIN_PASSWORD": "not-read",
		keySetting:                           "key-of-harbor"}))(packtest.Host(t))
	if len(got) != 1 || got["license-key"] != "key-of-ledger" {
		t.Errorf("settings = %v", got)
	}
}
