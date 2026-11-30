package setup

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestTheProofFindsWhatTheClusterAndTheAgentsLeft(t *testing.T) {
	cli := &fakeCLI{answers: map[string]string{
		"resourcegroupstaggingapi get-resources": `[]`,
		"ec2 describe-security-groups":           `[]`,
		"iam list-policies":                      `[]`,
	}, errors: map[string]error{
		"s3api head-bucket": &CLIError{Command: "aws s3api", Err: errors.New("exit status 254"),
			Stderr: "An error occurred (404) when calling the HeadBucket operation"},
	}}
	cli.onCall = func(args []string) {
		// Every other list of the proof is empty.
		if _, known := cli.answers[args[0]+" "+args[1]]; !known {
			cli.answers[args[0]+" "+args[1]] = `[]`
		}
		joined := strings.Join(args, " ")
		cli.answers["iam list-roles"] = `[]`
		cli.answers["ec2 describe-network-interfaces"] = `[]`
		switch {
		case strings.Contains(joined, "--path-prefix /clanker-workload/"):
			cli.answers["iam list-roles"] = `[["paperboat-pods","paperboat-pods"],` +
				`["clanker-fixture-node","clanker-fixture-node"],["other-pods","other-pods"]]`
		case strings.Contains(joined, "Name=description,Values=Amazon EKS clanker-fixture"):
			cli.answers["ec2 describe-network-interfaces"] = `["eni-0eks"]`
		case args[1] == "list-role-tags":
			cli.answers["iam list-role-tags"] = `"other"`
			if args[3] == "paperboat-pods" {
				cli.answers["iam list-role-tags"] = `"fixture"`
			}
		}
	}
	r := &installRun{in: InstallInput{Env: "fixture"}, account: "111122223333",
		vars: HomeVars{Network: "vpc-0f1c7e01", ZoneID: "Z1"},
		aws:  AWS{Profile: "p", Region: "us-west-2", Env: "fixture", Run: cli.run}}
	var lines []string
	r.out = &lineWriter{send: func(line string) { lines = append(lines, line) }}
	err := r.prove(context.Background())
	r.out.Flush()
	if err == nil || !strings.Contains(err.Error(), "2 parts are left") {
		t.Fatalf("err = %v, want two parts left", err)
	}
	for _, want := range []string{"Left: IAM role under /clanker-workload/ with the tag: " +
		"paperboat-pods", "Left: network interfaces of EKS: eni-0eks"} {
		if !slices.Contains(lines, want) {
			t.Errorf("the proof did not print %q: %q", want, lines)
		}
	}
	for _, call := range cli.calls {
		if call[1] == "list-role-tags" && call[3] != "paperboat-pods" && call[3] != "other-pods" {
			t.Errorf("the proof read the tags of a role with the name of the environment: %q",
				call)
		}
		if call[1] == "describe-network-interfaces" &&
			!slices.Contains(call, "Name=vpc-id,Values=vpc-0f1c7e01") {
			t.Errorf("a list of network interfaces outside the network: %q", call)
		}
	}
}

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
