package main

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/statik/site-reliability-clanker/internal/awshost"
)

const (
	testInstance = "i-0123456789abcdef0"
	testVolume   = "vol-0fedcba9876543210"
)

var hostArgs = []string{"run", "--region", "us-east-1", "--env", "test-env", "--pack",
	"ledger", "--document-version", "2", "--step", "install", "--timeout", "1800"}

// endingSSM is a Systems Manager whose host is online and whose command ends with a status.
type endingSSM struct {
	status types.CommandInvocationStatus
	output string
	sent   *ssm.SendCommandInput
}

func (f *endingSSM) DescribeInstanceInformation(context.Context,
	*ssm.DescribeInstanceInformationInput, ...func(*ssm.Options)) (
	*ssm.DescribeInstanceInformationOutput, error) {
	return &ssm.DescribeInstanceInformationOutput{InstanceInformationList: []types.
		InstanceInformation{{InstanceId: aws.String(testInstance),
		PingStatus: types.PingStatusOnline}}}, nil
}

func (f *endingSSM) SendCommand(_ context.Context, in *ssm.SendCommandInput,
	_ ...func(*ssm.Options)) (*ssm.SendCommandOutput, error) {
	f.sent = in
	return &ssm.SendCommandOutput{Command: &types.Command{CommandId: aws.String("cmd-7")}}, nil
}

func (f *endingSSM) GetCommandInvocation(context.Context, *ssm.GetCommandInvocationInput,
	...func(*ssm.Options)) (*ssm.GetCommandInvocationOutput, error) {
	out := &ssm.GetCommandInvocationOutput{Status: f.status, ResponseCode: 1,
		StatusDetails: aws.String(string(f.status)), StandardOutputContent: aws.String(f.output)}
	return out, nil
}

// oneHost is an EC2 with the host of the pack ledger and its data volume.
type oneHost struct{}

func (oneHost) DescribeInstances(context.Context, *ec2.DescribeInstancesInput,
	...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	return &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{Instances: []ec2types.
		Instance{{InstanceId: aws.String(testInstance)}}}}}, nil
}

func (oneHost) DescribeVolumes(context.Context, *ec2.DescribeVolumesInput,
	...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error) {
	return &ec2.DescribeVolumesOutput{Volumes: []ec2types.Volume{{VolumeId: aws.String(testVolume),
		Attachments: []ec2types.VolumeAttachment{{InstanceId: aws.String(testInstance),
			State: ec2types.VolumeAttachmentStateAttached}}}}}, nil
}

// hostRun runs `clanker host run` with fakes of AWS and an instant clock.
func hostRun(t *testing.T, api *endingSSM, args []string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	step, err := parseHostStep(args[1:])
	if err != nil {
		return "", err
	}
	if step.region != "us-east-1" {
		t.Fatalf("region %q", step.region)
	}
	client := awshost.Client{API: api, Now: time.Now,
		Sleep: func(context.Context, time.Duration) error { return nil }}
	err = runHostStep(context.Background(), hostAPIs{ssm: api, ec2: oneHost{}}, client, step,
		&out)
	return out.String(), err
}

func TestHostRunSendsTheStepToTheHostOfThePack(t *testing.T) {
	api := &endingSSM{status: types.CommandInvocationStatusSuccess, output: "mounted\nstarted"}
	out, err := hostRun(t, api, hostArgs)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Run the step install of clanker-test-env-deploy-ledger " +
		"on the host " + testInstance + " with the data volume " + testVolume,
		"--- output of the command cmd-7\nmounted\nstarted\n", "--- Success"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q lacks %q", out, want)
		}
	}
	sent := api.sent
	got := []string{aws.ToString(sent.DocumentName), aws.ToString(sent.DocumentVersion),
		sent.InstanceIds[0], sent.Parameters["step"][0], sent.Parameters["volume"][0]}
	want := []string{"clanker-test-env-deploy-ledger", "2", testInstance, "install", testVolume}
	if !slices.Equal(got, want) {
		t.Fatalf("sent the document, version, instance, step and volume %v, want %v", got, want)
	}
}

func TestHostRunFailsWhenTheStepFails(t *testing.T) {
	api := &endingSSM{status: types.CommandInvocationStatusFailed,
		output: strings.Repeat("x", awshost.OutputLimit)}
	out, err := hostRun(t, api, hostArgs)
	if err == nil || !strings.Contains(err.Error(), "ended with Failed (exit code 1, command "+
		"cmd-7)") {
		t.Fatalf("error %v", err)
	}
	if !strings.Contains(out, "Systems Manager cut the output at 24000 characters") {
		t.Fatalf("output does not say that it was cut: %q", out[len(out)-200:])
	}
}

func TestHostRunRefusesItsArgumentsBeforeItCallsAWS(t *testing.T) {
	with := func(flag, value string) []string {
		args := append([]string{}, hostArgs...)
		for i := range args {
			if args[i] == flag {
				args[i+1] = value
			}
		}
		return args
	}
	cases := map[string]struct {
		args []string
		want string
	}{
		"another command":    {[]string{"read"}, "usage: clanker host run"},
		"no command":         {nil, "usage: clanker host run"},
		"an env with a dot":  {with("--env", "test.env"), `--env is "test.env"`},
		"a pack path":        {with("--pack", "../ledger"), `--pack is "../ledger"`},
		"a version name":     {with("--document-version", "$LATEST"), "--document-version is"},
		"a step with spaces": {with("--step", "rm -rf"), "--step is"},
		"a short timeout":    {with("--timeout", "5"), "--timeout is 5"},
		"a long timeout":     {with("--timeout", "7200"), "--timeout is 7200"},
		"no region":          {with("--region", ""), `--region is ""`},
		"an argument":        {append(append([]string{}, hostArgs...), "extra"), `"extra"`},
		"an unknown flag":    {append(append([]string{}, hostArgs...), "--force"), "-force"},
	}
	called := false
	newAPIs := func(context.Context, string) (hostAPIs, error) {
		called = true
		return hostAPIs{}, errors.New("no AWS in a test")
	}
	for name, c := range cases {
		err := runHost(context.Background(), c.args, &bytes.Buffer{}, newAPIs)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", name, err, c.want)
		}
	}
	if called {
		t.Fatal("a refused command line reached AWS")
	}
}

func TestHostRunWithoutAVersionUsesTheDefault(t *testing.T) {
	args := []string{}
	for i := 0; i < len(hostArgs); i++ {
		if hostArgs[i] == "--document-version" {
			i++
			continue
		}
		args = append(args, hostArgs[i])
	}
	step, err := parseHostStep(args[1:])
	if err != nil {
		t.Fatal(err)
	}
	if step.version != "" || step.timeout != 30*time.Minute {
		t.Fatalf("step %+v", step)
	}
}
