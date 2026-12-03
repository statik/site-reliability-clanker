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
	for _, form := range []string{markerFile, encoded, "marker-line-that-is-secret-7f3a"} {
		if got := scrub.Text("log: " + form); strings.Contains(got, "7f3a") ||
			strings.Contains(got, encoded) {
			t.Errorf("the scrubber left %q", got)
		}
	}
}

func TestALicenceKeyIsEnoughForTheGroup(t *testing.T) {
	values, err := packInputs(licensed(t), settings(map[string]string{
		keySetting: "  key-value-of-a-test  "}))
	if err != nil || len(values) != 1 || values["license-key"] != "key-value-of-a-test" {
		t.Errorf("packInputs() = %v, %v", values, err)
	}
}

func TestAnInputThatIsNotValidStopsTheStartWithoutItsValue(t *testing.T) {
	cases := map[string]struct {
		setting, value, want string
	}{
		"a file that is not base64": {fileSetting, "not*base64*value", "it is not base64"},
		"a file that is not text": {fileSetting,
			base64.StdEncoding.EncodeToString([]byte{0xff, 0xfe, 0x00}), "not text in UTF-8"},
		"a file over the limit": {fileSetting,
			base64.StdEncoding.EncodeToString(make([]byte, maxFileInput+1)), "the limit is"},
		"a key of two lines": {keySetting, "first-line\nsecond-line", "must be one line"},
		"a key over the limit": {keySetting, strings.Repeat("k", maxTextInput+1),
			"must be one line"},
	}
	for name, tc := range cases {
		_, err := packInputs(licensed(t), settings(map[string]string{tc.setting: tc.value}))
		if err == nil || !strings.Contains(err.Error(), tc.want) ||
			!strings.Contains(err.Error(), tc.setting) {
			t.Errorf("%s: error %v, want one with %q and the setting", name, err, tc.want)
			continue
		}
		if strings.Contains(err.Error(), tc.value[:min(8, len(tc.value))]) {
			t.Errorf("%s: the error %q holds the value", name, err)
		}
	}
}

func TestTheRevisionChangesOnlyWithAValueOrTheKey(t *testing.T) {
	first := inputsRevision([]byte("k"), map[string]string{"license-key": "one"})
	if again := inputsRevision([]byte("k"), map[string]string{"license-key": "one"}); again != first {
		t.Errorf("the same value gave %d and %d", first, again)
	}
	if other := inputsRevision([]byte("k"), map[string]string{"license-key": "two"}); other == first {
		t.Errorf("a new value kept the revision %d", first)
	}
	if other := inputsRevision([]byte("j"), map[string]string{"license-key": "one"}); other == first {
		t.Errorf("another key gave the same revision %d", first)
	}
}
