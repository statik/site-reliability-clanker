package setup

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestTaggedLeftSkipsWhatWaitsForItsDeletion(t *testing.T) {
	instance := "arn:aws:ec2:us-west-2:111122223333:instance/i-0123"
	key := "arn:aws:kms:us-west-2:111122223333:key/0f1c"
	database := "arn:aws:rds:us-west-2:111122223333:db:clanker"
	cli := &fakeCLI{answers: map[string]string{
		"resourcegroupstaggingapi get-resources": `["` + instance + `","` + key + `","` +
			database + `"]`,
		"ec2 describe-instances": `["terminated"]`,
		"kms describe-key":       `"PendingDeletion"`,
	}}
	r := &installRun{in: InstallInput{Env: "fixture"},
		aws: AWS{Profile: "p", Region: "us-west-2", Env: "fixture", Run: cli.run},
		out: &lineWriter{send: func(string) {}}}
	left, err := r.taggedLeft(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || !strings.Contains(left[0], database) {
		t.Errorf("left = %q, want only the database", left)
	}
	cli.answers["ec2 describe-instances"] = `["running"]`
	if left, _ := r.taggedLeft(context.Background()); len(left) != 2 {
		t.Errorf("left = %q, want the running instance and the database", left)
	}
}

func TestTaggedLeftSkipsADeletedECSClusterAndService(t *testing.T) {
	cluster := "arn:aws:ecs:us-west-2:111122223333:cluster/clanker-fixture"
	service := "arn:aws:ecs:us-west-2:111122223333:service/clanker-fixture/clanker-fixture-idp"
	cli := &fakeCLI{answers: map[string]string{
		"resourcegroupstaggingapi get-resources": `["` + cluster + `","` + service + `"]`,
		"ecs describe-clusters":                  `["INACTIVE"]`,
		"ecs describe-services":                  `["DRAINING"]`,
	}}
	r := &installRun{in: InstallInput{Env: "fixture"},
		aws: AWS{Profile: "p", Region: "us-west-2", Env: "fixture", Run: cli.run},
		out: &lineWriter{send: func(string) {}}}
	left, err := r.taggedLeft(context.Background())
	if err != nil || len(left) != 0 {
		t.Fatalf("left = %q, error %v; want nothing left", left, err)
	}
	for _, call := range cli.calls {
		if call[1] == "describe-services" && !slices.Contains(call, "clanker-fixture") {
			t.Errorf("describe-services %q does not name the cluster of the service", call)
		}
	}
	cli.answers["ecs describe-clusters"] = `["ACTIVE"]`
	cli.answers["ecs describe-services"] = `["ACTIVE"]`
	if left, _ := r.taggedLeft(context.Background()); len(left) != 2 {
		t.Errorf("left = %q, want the active cluster and service", left)
	}
	cli.answers["ecs describe-clusters"] = `[]`
	cli.answers["ecs describe-services"] = `["INACTIVE"]`
	if left, _ := r.taggedLeft(context.Background()); len(left) != 0 {
		t.Errorf("left = %q, want nothing: ECS no longer knows the cluster", left)
	}
}
