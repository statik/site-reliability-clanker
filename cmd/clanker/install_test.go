package main

import (
	"flag"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/setup"
)

func TestAReleaseBuildInstallsItsReleaseUnlessSourceIsGiven(t *testing.T) {
	manifest := &release.Manifest{Version: "v0.5.0"}
	cases := []struct {
		name string
		o    options
		want string
	}{
		{"a development build builds from the checkout it runs in",
			options{sourceDir: "/checkout"}, "/checkout"},
		{"a release build deploys its release",
			options{sourceDir: "/home/.clanker/source-1", release: manifest}, ""},
		{"a release build builds from --source",
			options{sourceDir: "/checkout", sourceGiven: true, release: manifest}, "/checkout"},
	}
	for _, tc := range cases {
		tc.o.cloud, tc.o.env, tc.o.profile = setup.TargetAWS, "prod-1", "team/operator"
		in, err := installInput(tc.o)
		if err != nil || in.Source != tc.want || in.Downgrade {
			t.Errorf("%s: source %q, downgrade %v, %v; want %q", tc.name, in.Source,
				in.Downgrade, err, tc.want)
		}
	}
	o, err := parse("install", []string{"--cloud", "aws", "--env", "prod-1", "--profile",
		"team/operator", "--allow-downgrade", "--source", filepath.Join("..", "..")})
	if err != nil {
		t.Fatal(err)
	}
	if in, err := installInput(o); err != nil || !in.Downgrade {
		t.Errorf("--allow-downgrade gives downgrade %v, %v", in.Downgrade, err)
	}
}

func TestInstallFlagsChooseTheModel(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte("sk-or-v1-0123456789abcdef0123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := options{cloud: setup.TargetAWS, env: "prod-1", profile: "team/operator"}
	cases := []struct {
		name     string
		flags    installFlags
		provider string
		models   map[string]string
		key      string
		err      string
	}{
		{"no choice", installFlags{}, "", nil, "", ""},
		{"Bedrock with the defaults", installFlags{modelProvider: "bedrock"}, "bedrock", nil,
			"", ""},
		{"a model alone chooses Bedrock", installFlags{bedrockModels: roleModels{
			"author": "global.anthropic.claude-sonnet-5-5"}}, "bedrock",
			map[string]string{"author": "global.anthropic.claude-sonnet-5-5"}, "", ""},
		{"a key file alone keeps the provider to the installer", installFlags{
			modelKeyFile: keyFile}, "", nil, "sk-or-v1-0123456789abcdef0123", ""},
		{"Bedrock with a key", installFlags{modelProvider: "bedrock", modelKeyFile: keyFile},
			"", nil, "", "needs no key"},
		{"OpenRouter with a model", installFlags{modelProvider: "openrouter",
			bedrockModels: roleModels{"author": "x.y.z"}}, "", nil, "", "--bedrock-model is for"},
		{"another provider", installFlags{modelProvider: "openai"}, "", nil, "",
			`"openai" does not exist`},
	}
	for _, tc := range cases {
		o := base
		o.install = tc.flags
		in, err := installInput(o)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: error %v, want %q", tc.name, err, tc.err)
			}
			continue
		}
		if err != nil || in.ModelProvider != tc.provider || in.ModelKey != tc.key ||
			!maps.Equal(in.BedrockModels, tc.models) {
			t.Errorf("%s: provider %q, key %q, models %v, %v", tc.name, in.ModelProvider,
				in.ModelKey, in.BedrockModels, err)
		}
	}
	var models roleModels
	if err := models.Set("author"); err == nil || !strings.Contains(err.Error(), "ROLE=ID") {
		t.Errorf("a model without = gave %v", err)
	}
}

func TestTheAccessCIDRFlagRepeatsAndRefusesWhatIsNotARange(t *testing.T) {
	o := options{cloud: setup.TargetAWS, env: "prod-1", profile: "team/operator"}
	set := flag.NewFlagSet("install", flag.ContinueOnError)
	set.Var(&o.install.accessCIDRs, "access-cidr", "")
	if err := set.Parse([]string{"--access-cidr", "10.8.0.0/16", "--access-cidr",
		"192.168.40.0/24"}); err != nil {
		t.Fatal(err)
	}
	in, err := installInput(o)
	if err != nil || !slices.Equal(in.AccessCIDRs, []string{"10.8.0.0/16", "192.168.40.0/24"}) {
		t.Fatalf("input = %+v, %v", in, err)
	}
	o.install.accessCIDRs = nil
	if in, err = installInput(o); err != nil || in.AccessCIDRs != nil {
		t.Fatalf("without the flag the input keeps home.tfvars: %#v, %v", in.AccessCIDRs, err)
	}
	for _, bad := range []string{"10.8.0.1/16", "fd00::/56", "ten", "10.8.0.0"} {
		var ranges cidrFlags
		if err := ranges.Set(bad); err == nil || !strings.Contains(err.Error(), "IPv4 address range") {
			t.Errorf("--access-cidr %q: error %v", bad, err)
		}
	}
}

func TestTheInstallFlagChoosesTheClassOfTheDatabase(t *testing.T) {
	o := options{cloud: setup.TargetAWS, env: "prod-1", profile: "team/operator"}
	for _, flag := range []string{"", "db.t4g.micro", "db.t4g.small"} {
		o.install.databaseClass = flag
		in, err := installInput(o)
		if err != nil || in.DatabaseClass != flag {
			t.Errorf("--database-class %q: %q and error %v", flag, in.DatabaseClass, err)
		}
	}
	o.install.databaseClass = "db.r7g.large"
	_, err := installInput(o)
	if err == nil || !strings.Contains(err.Error(), "--database-class") ||
		!strings.Contains(err.Error(), "db.t4g.small for production") {
		t.Errorf("--database-class db.r7g.large: error %v", err)
	}
}

func TestTheFlagsChooseTheBackupsAndTheFinalSnapshot(t *testing.T) {
	o := options{cloud: setup.TargetAWS, env: "prod-1", profile: "team/operator"}
	o.install.finalSnapshot = true
	for flag, want := range map[string]int{"": 0, "7": 7, "35": 35} {
		o.install.backupDays = flag
		in, err := installInput(o)
		if err != nil || in.BackupDays != want || in.NoFinalSnapshot {
			t.Errorf("--backup-days %q: %d days, no final snapshot %v, error %v", flag,
				in.BackupDays, in.NoFinalSnapshot, err)
		}
	}
	for _, flag := range []string{"6", "36", "week"} {
		o.install.backupDays = flag
		if _, err := installInput(o); err == nil || !strings.Contains(err.Error(),
			"--backup-days") || !strings.Contains(err.Error(), "from 7 to 35") {
			t.Errorf("--backup-days %q: error %v", flag, err)
		}
	}
	o.install.backupDays, o.install.finalSnapshot = "", false
	if in, err := installInput(o); err != nil || !in.NoFinalSnapshot {
		t.Errorf("--final-snapshot=false: no final snapshot %v, %v", in.NoFinalSnapshot, err)
	}
}

func TestTheInstallFlagChoosesAStandbyInASecondZone(t *testing.T) {
	o := options{cloud: setup.TargetAWS, env: "prod-1", profile: "team/operator"}
	for flag, want := range map[string]string{"": "keep", "true": "on", "false": "off"} {
		o.install.multiAZ = flag
		in, err := installInput(o)
		got := "keep"
		if in.MultiAZ != nil && *in.MultiAZ {
			got = "on"
		} else if in.MultiAZ != nil {
			got = "off"
		}
		if err != nil || got != want {
			t.Errorf("--multi-az %q: %s, %v; want %s", flag, got, err, want)
		}
	}
	o.install.multiAZ = "yes"
	if _, err := installInput(o); err == nil || !strings.Contains(err.Error(), "--multi-az") {
		t.Errorf("--multi-az yes: error %v", err)
	}
}

func TestTheInstallFlagChoosesTheNumberOfT3Approvers(t *testing.T) {
	o := options{cloud: setup.TargetAWS, env: "prod-1", profile: "team/operator"}
	for flag, want := range map[string]int{"": 0, "1": 1, "2": 2} {
		o.install.t3Approvers = flag
		in, err := installInput(o)
		if err != nil || in.T3Approvers != want {
			t.Errorf("--t3-approvers %q: %d approvers and error %v, want %d", flag,
				in.T3Approvers, err, want)
		}
	}
	for _, flag := range []string{"0", "3", "two", "-1"} {
		o.install.t3Approvers = flag
		_, err := installInput(o)
		if err == nil || !strings.Contains(err.Error(), "--t3-approvers") ||
			!strings.Contains(err.Error(), "1 or 2") {
			t.Errorf("--t3-approvers %q: error %v", flag, err)
		}
	}
}
