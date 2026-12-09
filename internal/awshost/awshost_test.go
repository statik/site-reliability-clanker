package awshost_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/statik/site-reliability-clanker/internal/awshost"
)

const instance = "i-0123456789abcdef0"

// fakeSSM is a Systems Manager that answers from lists: each read takes the next answer,
// and the last answer repeats.
type fakeSSM struct {
	pings       []types.PingStatus
	invocations []invocation
	sendErr     error
	sent        []*ssm.SendCommandInput
	reads       int
}

type invocation struct {
	status types.CommandInvocationStatus
	err    error
}

func (f *fakeSSM) DescribeInstanceInformation(_ context.Context,
	in *ssm.DescribeInstanceInformationInput, _ ...func(*ssm.Options)) (
	*ssm.DescribeInstanceInformationOutput, error) {
	if len(in.Filters) != 1 || aws.ToString(in.Filters[0].Key) != "InstanceIds" ||
		in.Filters[0].Values[0] != instance {
		return nil, errors.New("the filter must name the instance")
	}
	ping := f.pings[0]
	if len(f.pings) > 1 {
		f.pings = f.pings[1:]
	}
	if ping == "" {
		return &ssm.DescribeInstanceInformationOutput{}, nil
	}
	return &ssm.DescribeInstanceInformationOutput{InstanceInformationList: []types.
		InstanceInformation{{InstanceId: aws.String(instance), PingStatus: ping}}}, nil
}

func (f *fakeSSM) SendCommand(_ context.Context, in *ssm.SendCommandInput,
	_ ...func(*ssm.Options)) (*ssm.SendCommandOutput, error) {
	f.sent = append(f.sent, in)
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	return &ssm.SendCommandOutput{Command: &types.Command{CommandId: aws.String("cmd-1")}}, nil
}

func (f *fakeSSM) GetCommandInvocation(_ context.Context, in *ssm.GetCommandInvocationInput,
	_ ...func(*ssm.Options)) (*ssm.GetCommandInvocationOutput, error) {
	if aws.ToString(in.CommandId) != "cmd-1" || aws.ToString(in.InstanceId) != instance {
		return nil, errors.New("the read must name the command and the instance")
	}
	f.reads++
	next := f.invocations[0]
	if len(f.invocations) > 1 {
		f.invocations = f.invocations[1:]
	}
	if next.err != nil {
		return nil, next.err
	}
	return &ssm.GetCommandInvocationOutput{Status: next.status, ResponseCode: 3,
		StatusDetails: aws.String(string(next.status)), StandardOutputContent: aws.String("out\n"),
		StandardErrorContent: aws.String("err\n")}, nil
}

// fakeClock moves on by the time of each sleep.
type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.now = c.now.Add(d)
	return nil
}

func client(api awshost.API) (awshost.Client, *fakeClock) {
	clock := &fakeClock{now: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)}
	return awshost.Client{API: api, Now: clock.Now, Sleep: clock.Sleep}, clock
}

var step = awshost.Command{Instance: instance, Document: "clanker-test-env-deploy-ledger",
	DocumentVersion: "4", Parameters: map[string][]string{"step": {"install"}},
	Timeout: 30 * time.Minute, Comment: "clanker step install"}

func TestRunWaitsForTheAgentAndTheEndOfTheCommand(t *testing.T) {
	api := &fakeSSM{
		pings: []types.PingStatus{"", types.PingStatusConnectionLost, types.PingStatusOnline},
		invocations: []invocation{{err: &types.InvocationDoesNotExist{}},
			{status: types.CommandInvocationStatusPending},
			{status: types.CommandInvocationStatusInProgress},
			{status: types.CommandInvocationStatusSuccess}},
	}
	c, _ := client(api)
	result, err := c.Run(context.Background(), step)
	if err != nil {
		t.Fatal(err)
	}
	want := awshost.Result{CommandID: "cmd-1", Status: types.CommandInvocationStatusSuccess,
		ResponseCode: 3, Details: "Success", Output: "out\n", Errors: "err\n"}
	if result != want {
		t.Fatalf("result %+v, want %+v", result, want)
	}
	if len(api.sent) != 1 || api.reads != 4 {
		t.Fatalf("sent %d commands and read %d times, want 1 and 4", len(api.sent), api.reads)
	}
	checkSent(t, api.sent[0])
}

// checkSent checks the request of the command of the test step.
func checkSent(t *testing.T, sent *ssm.SendCommandInput) {
	t.Helper()
	if aws.ToString(sent.DocumentName) != step.Document ||
		aws.ToString(sent.DocumentVersion) != "4" || sent.InstanceIds[0] != instance {
		t.Errorf("document %s version %s to %v", aws.ToString(sent.DocumentName),
			aws.ToString(sent.DocumentVersion), sent.InstanceIds)
	}
	if sent.Parameters["step"][0] != "install" || aws.ToInt32(sent.TimeoutSeconds) != 600 ||
		aws.ToString(sent.Comment) != "clanker step install" {
		t.Errorf("parameters %v, delivery timeout %d, comment %q", sent.Parameters,
			aws.ToInt32(sent.TimeoutSeconds), aws.ToString(sent.Comment))
	}
}

func TestADefaultVersionSendsNoVersion(t *testing.T) {
	api := &fakeSSM{pings: []types.PingStatus{types.PingStatusOnline},
		invocations: []invocation{{status: types.CommandInvocationStatusSuccess}}}
	c, _ := client(api)
	cmd := step
	cmd.DocumentVersion = ""
	if _, err := c.Run(context.Background(), cmd); err != nil {
		t.Fatal(err)
	}
	if api.sent[0].DocumentVersion != nil {
		t.Fatalf("version %q, want none", aws.ToString(api.sent[0].DocumentVersion))
	}
}

func TestAFailedCommandIsAResult(t *testing.T) {
	for _, status := range []types.CommandInvocationStatus{
		types.CommandInvocationStatusFailed, types.CommandInvocationStatusTimedOut,
		types.CommandInvocationStatusCancelled} {
		api := &fakeSSM{pings: []types.PingStatus{types.PingStatusOnline},
			invocations: []invocation{{status: types.CommandInvocationStatusCancelling},
				{status: status}}}
		c, _ := client(api)
		result, err := c.Run(context.Background(), step)
		if err != nil {
			t.Fatal(err)
		}
		if result.Succeeded() || result.Status != status || result.Output != "out\n" {
			t.Fatalf("%s: result %+v", status, result)
		}
	}
}

func TestAHostThatIsNotOnlineGetsNoCommand(t *testing.T) {
	api := &fakeSSM{pings: []types.PingStatus{types.PingStatusConnectionLost}}
	c, clock := client(api)
	start := clock.now
	_, err := c.Run(context.Background(), step)
	if !errors.Is(err, awshost.ErrNotOnline) {
		t.Fatalf("error %v, want ErrNotOnline", err)
	}
	if waited := clock.now.Sub(start); waited < awshost.OnlineWait ||
		waited > awshost.OnlineWait+awshost.PollInterval {
		t.Fatalf("waited %s, want %s", waited, awshost.OnlineWait)
	}
	if len(api.sent) != 0 {
		t.Fatal("a command went to a host that is not online")
	}
}

func TestACommandThatDoesNotEndStopsTheWait(t *testing.T) {
	api := &fakeSSM{pings: []types.PingStatus{types.PingStatusOnline},
		invocations: []invocation{{status: types.CommandInvocationStatusInProgress}}}
	c, clock := client(api)
	start := clock.now
	result, err := c.Run(context.Background(), step)
	if !errors.Is(err, awshost.ErrNoEnd) || result.CommandID != "cmd-1" {
		t.Fatalf("error %v, result %+v; want ErrNoEnd with the command", err, result)
	}
	want := awshost.DeliveryTimeout + step.Timeout
	if waited := clock.now.Sub(start); waited < want {
		t.Fatalf("waited %s, want at least the delivery and the execution timeouts %s",
			waited, want)
	}
}

func TestErrorsOfSystemsManagerStopTheRun(t *testing.T) {
	refused := errors.New("AccessDeniedException")
	cases := map[string]*fakeSSM{
		"send": {pings: []types.PingStatus{types.PingStatusOnline}, sendErr: refused},
		"read": {pings: []types.PingStatus{types.PingStatusOnline},
			invocations: []invocation{{err: refused}}},
	}
	for name, api := range cases {
		c, _ := client(api)
		if _, err := c.Run(context.Background(), step); !errors.Is(err, refused) {
			t.Errorf("%s: error %v, want the refusal", name, err)
		}
	}
}

func TestACancelledContextStopsTheWait(t *testing.T) {
	api := &fakeSSM{pings: []types.PingStatus{types.PingStatusConnectionLost}}
	c, _ := client(api)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Run(ctx, step); !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v, want context.Canceled", err)
	}
}
