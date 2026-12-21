package setup

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/quick"
)

func TestReadHomeVarsReadsTheExampleOfTheStack(t *testing.T) {
	vars, found, err := ReadHomeVars(filepath.Join("stack", "aws", "terraform.tfvars.example"))
	if err != nil || !found {
		t.Fatalf("found %v, %v", found, err)
	}
	want := HomeVars{Env: "prod", Region: "us-west-2", Network: "vpc-0123456789abcdef0",
		Subnets: []string{"subnet-0123456789abcdef0", "subnet-0123456789abcdef1"},
		ZoneID:  "Z0EXAMPLE", T3Approvers: 1,
		Tags: map[string]string{"example:project": "example", "example:owner": "owner@example.com"}}
	if !reflect.DeepEqual(vars, want) {
		t.Errorf("vars = %+v, want %+v", vars, want)
	}
}

func TestReadHomeVarsWithoutAFileGivesNoValues(t *testing.T) {
	vars, found, err := ReadHomeVars(filepath.Join(t.TempDir(), "home.tfvars"))
	if err != nil || found || !reflect.DeepEqual(vars, HomeVars{}) {
		t.Errorf("vars %+v, found %v, err %v", vars, found, err)
	}
}

func TestHomeVarsSurviveAWriteAndARead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home.tfvars")
	check := func(env, key, value, model string) bool {
		vars := HomeVars{Env: env, Region: "r", Network: "n", Subnets: []string{value, key},
			RouterGroup: "g", ZoneID: "z", Tags: map[string]string{key: value}, ModelKey: model}
		if err := WriteHomeVars(path, vars); err != nil {
			t.Fatal(err)
		}
		read, _, err := ReadHomeVars(path)
		if err != nil {
			t.Logf("read %q: %v", env, err)
			return false
		}
		if model == "" {
			read.ModelKey = ""
		}
		return reflect.DeepEqual(read, vars)
	}
	if err := quick.Check(check, nil); err != nil {
		t.Error(err)
	}
	for _, text := range []string{`a"b`, `c\d`, "${x}", "%{if}", "$${y}", "line\nend", "é"} {
		if !check(text, text, text, text) {
			t.Errorf("the value %q changed in the round trip", text)
		}
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v; want 0600", info.Mode(), err)
	}
}

func TestReadHomeVarsNamesTheLineAndNotTheValue(t *testing.T) {
	cases := map[string]string{
		"unknown_input = \"secret-value\"\n":        "has no input unknown_input",
		"zone_id = \"a\"\nregion = secret-value\n":  "line 2",
		"required_tags = {\n  k = \"secret-value\"": "line 2",
		"vpc_id = [\"secret-value\"]\n":             "another kind",
		"region = \"a\"\nregion = \"secret-value\"": "set twice",
		"zone_id = \"${secret-value}\"\n":           "template",
	}
	for text, want := range cases {
		path := filepath.Join(t.TempDir(), "home.tfvars")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, err := ReadHomeVars(path)
		if err == nil || !strings.Contains(err.Error(), want) ||
			strings.Contains(err.Error(), "secret-value") {
			t.Errorf("%q: err = %v, want %q and no value", text, err, want)
		}
	}
}

func TestMergeKeepsTheSavedValueOfAnEmptyInput(t *testing.T) {
	saved := HomeVars{Region: "us-west-2", Network: "vpc-1", Subnets: []string{"subnet-1"},
		RouterGroup: "sg-1", ZoneID: "Z1", Tags: map[string]string{"a": "1", "b": "2"},
		ModelKey: "key"}
	merged := merge(InstallInput{Env: "e", ZoneID: "Z2", Tags: map[string]string{"a": "",
		"c": "3"}}, saved)
	if merged.Env != "e" || merged.ZoneID != "Z2" || merged.Network != "vpc-1" ||
		merged.ModelKey != "key" || !maps.Equal(merged.Tags, map[string]string{"a": "1", "c": "3"}) {
		t.Errorf("merged = %+v", merged)
	}
}

func TestTheNumberOfT3ApproversSurvivesAWriteAndARead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home.tfvars")
	for _, number := range []int{1, 2} {
		vars := HomeVars{Env: "e", Region: "r", Network: "n", Subnets: []string{"s"},
			RouterGroup: "g", ZoneID: "z", Tags: map[string]string{}, T3Approvers: number}
		if err := WriteHomeVars(path, vars); err != nil {
			t.Fatal(err)
		}
		read, _, err := ReadHomeVars(path)
		if err != nil || !reflect.DeepEqual(read, vars) {
			t.Errorf("read %+v, %v; want %+v", read, err, vars)
		}
	}
	// A person can write the number with quotes, as a string of HCL.
	for text, want := range map[string]int{"t3_approvers = 2\n": 2,
		"t3_approvers = \"1\"\n": 1, "# a comment\nt3_approvers=2 # two\n": 2} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		read, _, err := ReadHomeVars(path)
		if err != nil || read.T3Approvers != want {
			t.Errorf("%q: %d approvers and error %v, want %d", text, read.T3Approvers, err,
				want)
		}
	}
}

func TestTheRunnerReleasesKeptSurviveAWriteAndARead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home.tfvars")
	vars := HomeVars{Env: "e", Region: "r", Network: "n", Subnets: []string{"s"},
		ZoneID: "z", Tags: map[string]string{}, RunnerReleasesKept: 8}
	if err := WriteHomeVars(path, vars); err != nil {
		t.Fatal(err)
	}
	read, _, err := ReadHomeVars(path)
	if err != nil || !reflect.DeepEqual(read, vars) {
		t.Errorf("read %+v, %v; want %+v", read, err, vars)
	}
	if merged := merge(InstallInput{Env: "e"}, read); merged.RunnerReleasesKept != 8 {
		t.Errorf("a run keeps %d releases, want the 8 of home.tfvars",
			merged.RunnerReleasesKept)
	}
	for _, text := range []string{"runner_releases_kept = 1\n", "runner_releases_kept = 0\n",
		"runner_releases_kept = \"five\"\n"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ReadHomeVars(path); err == nil ||
			!strings.Contains(err.Error(), "2 or more") {
			t.Errorf("%q: err = %v, want a refusal", text, err)
		}
	}
}

func TestReadHomeVarsRefusesANumberOfT3ApproversThatIsNot1Or2(t *testing.T) {
	for _, text := range []string{"t3_approvers = 3\n", "t3_approvers = 0\n",
		"t3_approvers = \"two\"\n", "t3_approvers = \"\"\n", "t3_approvers = 01x\n",
		"t3_approvers = -1\n", "t3_approvers = [1]\n"} {
		path := filepath.Join(t.TempDir(), "home.tfvars")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ReadHomeVars(path); err == nil {
			t.Errorf("%q: no error", text)
		}
	}
}

func TestMergeKeepsTheSavedNumberOfT3ApproversOrGivesOne(t *testing.T) {
	for _, tc := range []struct{ in, saved, want int }{
		{0, 0, 1}, {0, 2, 2}, {1, 2, 1}, {2, 1, 2}, {2, 0, 2},
	} {
		merged := merge(InstallInput{Env: "e", T3Approvers: tc.in}, HomeVars{T3Approvers: tc.saved})
		if merged.T3Approvers != tc.want {
			t.Errorf("input %d, saved %d: %d approvers, want %d", tc.in, tc.saved,
				merged.T3Approvers, tc.want)
		}
	}
}

func TestMergeChoosesOneModelAndNeverABilledOneByItself(t *testing.T) {
	withKey := HomeVars{ModelKey: "key"}
	withBedrock := HomeVars{BedrockModels: bedrockChoice(map[string]string{
		"author": "global.anthropic.claude-sonnet-5-5"}, nil)}
	cases := []struct {
		name     string
		in       InstallInput
		saved    HomeVars
		key      string
		author   string
		explains string
	}{
		{"no choice and nothing saved", InstallInput{}, HomeVars{}, "", "", ""},
		{"no choice keeps the key", InstallInput{}, withKey, "key", "", ""},
		{"no choice keeps Bedrock", InstallInput{}, withBedrock, "",
			"global.anthropic.claude-sonnet-5-5", "us.anthropic.claude-haiku-5-5"},
		{"Bedrock replaces the key", InstallInput{ModelProvider: ProviderBedrock}, withKey, "",
			"us.anthropic.claude-sonnet-5-5", "us.anthropic.claude-haiku-5-5"},
		{"Bedrock keeps the saved models of the other roles", InstallInput{
			ModelProvider: ProviderBedrock, BedrockModels: map[string]string{
				"explainer": "us.anthropic.claude-sonnet-5-5"}}, withBedrock, "",
			"global.anthropic.claude-sonnet-5-5", "us.anthropic.claude-sonnet-5-5"},
		{"a key replaces Bedrock", InstallInput{ModelKey: "new"}, withBedrock, "new", "", ""},
		{"OpenRouter keeps the saved key", InstallInput{ModelProvider: ProviderOpenRouter},
			HomeVars{ModelKey: "key", BedrockModels: withBedrock.BedrockModels}, "key", "", ""},
	}
	for _, tc := range cases {
		merged := merge(tc.in, tc.saved)
		if merged.ModelKey != tc.key || merged.BedrockModels["author"] != tc.author ||
			merged.BedrockModels["explainer"] != tc.explains {
			t.Errorf("%s: key %q, models %v", tc.name, merged.ModelKey, merged.BedrockModels)
		}
		if tc.author == "" && merged.BedrockModels != nil {
			t.Errorf("%s: models %v, want none", tc.name, merged.BedrockModels)
		}
	}
}

func TestBedrockModelsSurviveAWriteAndARead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home.tfvars")
	vars := HomeVars{Env: "e", Region: "us-west-2", Network: "n", Subnets: []string{"s"},
		RouterGroup: "g", ZoneID: "z", Tags: map[string]string{},
		BedrockModels: bedrockChoice(nil, nil)}
	if err := WriteHomeVars(path, vars); err != nil {
		t.Fatal(err)
	}
	read, _, err := ReadHomeVars(path)
	if err != nil || !reflect.DeepEqual(read, vars) {
		t.Errorf("read %+v, %v; want %+v", read, err, vars)
	}
	text, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(text),
		"bedrock_models = {\n  \"author\" = \"us.anthropic.claude-sonnet-5-5\"\n") {
		t.Errorf("home.tfvars = %s, %v", text, err)
	}
}

func TestLineWriterHidesPrivateValuesInEachLine(t *testing.T) {
	lines := []string{}
	w := &lineWriter{send: func(line string) { lines = append(lines, line) },
		redact: newRedactor("owner@example.com", "", "owner")}
	for _, part := range []string{"tag = \"owner@exa", "mple.com\"\r\nsecond ", "owner"} {
		if _, err := w.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	w.Flush()
	want := []string{`tag = "(hidden)"`, "second (hidden)"}
	if !reflect.DeepEqual(lines, want) {
		t.Errorf("lines = %q, want %q", lines, want)
	}
}

func TestLineWriterKeepsTheWordsThatHoldAShortPrivateValue(t *testing.T) {
	lines := []string{}
	w := &lineWriter{send: func(line string) { lines = append(lines, line) },
		redact: newRedactor("ent", "xy")}
	w.line(`module.agent-identities.aws_iam_role.this: tags_all = {"team" = "ent", ` +
		`"owner" = "xy"} (TestEntityTags in xyz/ent.go)`)
	want := []string{`module.agent-identities.aws_iam_role.this: tags_all = ` +
		`{"team" = "(hidden)", "owner" = "(hidden)"} (TestEntityTags in xyz/ent.go)`}
	if !reflect.DeepEqual(lines, want) {
		t.Errorf("lines = %q, want %q", lines, want)
	}
}

const testLicenceKey = "TEST-KEY-0042-ABCD"

func TestTheLicenceKeyOfConnectSurvivesARunOfTheInstaller(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home.tfvars")
	text := "env_name = \"e\"\nconnect_license_key = \"" + testLicenceKey + "\"\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	saved, _, err := ReadHomeVars(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteHomeVars(path, merge(InstallInput{Env: "e"}, saved)); err != nil {
		t.Fatal(err)
	}
	read, _, err := ReadHomeVars(path)
	if err != nil || read.ConnectLicenseKey != testLicenceKey {
		t.Errorf("the key is %q, %v", read.ConnectLicenseKey, err)
	}
}

func TestTheLicenceKeyOfConnectIsNotShown(t *testing.T) {
	vars := HomeVars{Env: "e", ConnectLicenseKey: testLicenceKey}
	shown := secretsOf(vars).err(errors.New("apply: " + testLicenceKey))
	if strings.Contains(shown.Error(), testLicenceKey) {
		t.Errorf("an error shows the key: %v", shown)
	}
	if lines := reviewLines(inputChanges(HomeVars{Env: "e"}, vars)); !slices.Equal(lines,
		[]string{"Change: The licence key of Connect (not shown)"}) {
		t.Errorf("a new licence key gives %v", lines)
	}
}

func TestTheLicenceKeyOfConnectIsASettingOfBothPacks(t *testing.T) {
	settings, err := installerSettings(HomeVars{ConnectLicenseKey: testLicenceKey},
		HomeOutputs{})
	if err != nil || settings["CLANKER_PACK_CONNECT_LICENSE_KEY"] != testLicenceKey ||
		settings["CLANKER_PACK_CONNECT_VM_LICENSE_KEY"] != testLicenceKey {
		t.Errorf("the settings do not have the key for both packs: %v", err)
	}
}
