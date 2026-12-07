package awsrunner_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/statik/site-reliability-clanker/internal/awsrunner"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

// running is a task that runs, with the details of its network interface as ECS gives them.
func running(details ...types.KeyValuePair) reply {
	return reply{out: &ecs.DescribeTasksOutput{Tasks: []types.Task{{
		TaskArn: aws.String(taskARN), LastStatus: aws.String("RUNNING"),
		Attachments: []types.Attachment{{Type: aws.String("ElasticNetworkInterface"),
			Status: aws.String("ATTACHED"), Details: details}}}}}}
}

func detail(name, value string) types.KeyValuePair {
	return types.KeyValuePair{Name: aws.String(name), Value: aws.String(value)}
}

// launchInBackground starts Launch and returns when the launcher looked at the task once,
// so that the task is known. Cancel stops the launch, and the channel gets its error.
func launchInBackground(t *testing.T, f *awsrunner.Fargate, fake *fakeECS) (
	context.CancelFunc, chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.Launch(ctx, token, jobspec.Spec{}) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		fake.mu.Lock()
		looked := len(fake.describeIn) > 0
		fake.mu.Unlock()
		if looked {
			return cancel, done
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("the launcher did not look at its task")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestLocateGivesThePrivateAddressOfTheTaskOfTheToken(t *testing.T) {
	fake := &fakeECS{replies: []reply{running(detail("subnetId", "subnet-0123456789abcdef0"),
		detail("privateIPv4Address", "10.0.2.31"))}}
	f := launcher(fake)
	cancel, done := launchInBackground(t, f, fake)
	address, err := f.Locate(context.Background(), token)
	if err != nil || address.String() != "10.0.2.31" {
		t.Fatalf("Locate = %s, %v, want 10.0.2.31", address, err)
	}
	if _, err := f.Locate(context.Background(), "another-token"); err == nil ||
		!strings.Contains(err.Error(), "runs no runner task with this token") {
		t.Fatalf("Locate of another token: %v, want an error", err)
	}
	cancel()
	<-done
	// After its launch ended, the token has no task.
	if _, err := f.Locate(context.Background(), token); err == nil {
		t.Fatal("Locate found a task after its launch ended")
	}
}

func TestLocateFailsWhileTheTaskHasNoAddress(t *testing.T) {
	cases := map[string]struct {
		reply reply
		want  string
	}{
		"no interface yet": {status("PROVISIONING"),
			"ECS gives no private IPv4 address of the runner task " + taskARN + " (status " +
				"PROVISIONING)"},
		"no address yet": {running(detail("subnetId", "subnet-0123456789abcdef0")),
			"ECS gives no private IPv4 address"},
		"not an address": {running(detail("privateIPv4Address", "fd00::5")),
			`ECS gives "fd00::5" as the private IPv4 address`},
		"an error that holds the token": {reply{err: errors.New("throttled: " + token)},
			"describe the runner task " + taskARN + ": throttled: [job token]"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fake := &fakeECS{replies: []reply{status("PROVISIONING"), tc.reply}}
			f := launcher(fake)
			// Slow looks, so that Locate makes the second request, and three failed looks
			// do not end the launch before it.
			f.Poll = 100 * time.Millisecond
			cancel, done := launchInBackground(t, f, fake)
			defer func() {
				cancel()
				<-done
			}()
			_, err := f.Locate(context.Background(), token)
			if err == nil || !strings.Contains(err.Error(), tc.want) ||
				strings.Contains(err.Error(), token) {
				t.Fatalf("Locate: %v, want %q and no token", err, tc.want)
			}
		})
	}
}
