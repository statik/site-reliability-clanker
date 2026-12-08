package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/setup"
)

func TestTheFlagsOfAnInstallationOnGoogleCloud(t *testing.T) {
	o, err := parse("install", []string{"--cloud", "gcp", "--env", "test", "--project",
		"fixture-project", "--region", "us-central1", "--network",
		"projects/fixture-project/global/networks/net", "--subnet",
		"projects/fixture-project/regions/us-central1/subnetworks/apps", "--dns-domain",
		"gcp.example.com", "--proxy-subnet-range", "10.129.0.0/23", "--access", "tunnel",
		"--deny-guard=false", "--database-tier", "db-custom-1-3840", "--t3-approvers", "2",
		"--backup-days", "14", "--vertex-model", "triage=gemini-3.8-flash", "--vertex-model",
		"author=gemini-3.5-flash", "--source", "../.."})
	if err != nil {
		t.Fatal(err)
	}
	in, err := gcpInstallInput(o)
	if err != nil {
		t.Fatal(err)
	}
	want := setup.GCPInstallInput{Env: "test", Project: "fixture-project",
		Region: "us-central1", Network: "projects/fixture-project/global/networks/net",
		Subnet:     "projects/fixture-project/regions/us-central1/subnetworks/apps",
		Domain:     "gcp.example.com",
		ProxyRange: "10.129.0.0/23", Access: setup.AccessTunnel, WithoutDenyGuard: true,
		T3Approvers: 2, DatabaseTier: setup.ProductionDatabaseTier, BackupDays: 14,
		VertexModels: map[string]string{"triage": "gemini-3.8-flash",
			"author": "gemini-3.5-flash"}}
	if !reflect.DeepEqual(in, want) {
		t.Errorf("input = %+v, want %+v", in, want)
	}
}

func TestTheGCPInstallerRefusesFlagsThatAreNotValid(t *testing.T) {
	cases := map[string][]string{
		`--deny-guard "no" is not valid`:             {"--deny-guard", "no"},
		`--database-tier "db-f1-micro" is not valid`: {"--database-tier", "db-f1-micro"},
		`--t3-approvers "3" is not valid`:            {"--t3-approvers", "3"},
		"name the environment":                       {"--env", "local"},
	}
	for want, extra := range cases {
		args := append([]string{"--cloud", "gcp", "--env", "test", "--source", "../.."},
			extra...)
		o, err := parse("install", args)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := gcpInstallInput(o); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: err = %v, want %q", extra, err, want)
		}
	}
}

func TestAVertexModelWithoutARoleIsRefused(t *testing.T) {
	_, err := parse("install", []string{"--cloud", "gcp", "--vertex-model",
		"gemini-3.8-flash"})
	if err == nil || !strings.Contains(err.Error(), "give a model as ROLE=ID") {
		t.Fatalf("err = %v", err)
	}
}
