// Package awshost runs a document of AWS Systems Manager Run Command on a host that a layer
// makes on AWS (docs/PACKS.md part E). It waits until the agent of the host is online,
// sends the document, waits for the end of the command, and returns its status and output.
// `clanker host run` uses it for the steps of 50-app, from a local-exec provisioner with
// the AWS keys of the job.
//
// It uses only the calls that the policies of the layer allow: ssm:DescribeInstanceInformation,
// ssm:SendCommand and ssm:GetCommandInvocation. It cannot cancel a command.
package awshost

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

// The times of a command. A new instance registers its agent in a minute or two.
const (
	// OnlineWait is how long Run waits for the agent of the host to be online.
	OnlineWait = 10 * time.Minute
	// DeliveryTimeout is how long Systems Manager keeps a command that has not started on
	// the host. After it the command does not run.
	DeliveryTimeout = 10 * time.Minute
	// PollInterval is the time between two reads of the state of the host or the command.
	PollInterval = 5 * time.Second
	// margin is the time that Run waits beyond the timeouts of the command.
	margin = 2 * time.Minute
	// OutputLimit is the number of characters of the output that GetCommandInvocation
	// gives at most; Systems Manager cuts the rest.
	OutputLimit = 24000
)

// API is the part of the client of Systems Manager that Run uses.
type API interface {
	DescribeInstanceInformation(context.Context, *ssm.DescribeInstanceInformationInput,
		...func(*ssm.Options)) (*ssm.DescribeInstanceInformationOutput, error)
	SendCommand(context.Context, *ssm.SendCommandInput, ...func(*ssm.Options)) (
		*ssm.SendCommandOutput, error)
	GetCommandInvocation(context.Context, *ssm.GetCommandInvocationInput,
		...func(*ssm.Options)) (*ssm.GetCommandInvocationOutput, error)
}

// Command is one document that runs on one host.
type Command struct {
	// Instance is the ID of the instance of the host.
	Instance string
	// Document is the name of the document, and DocumentVersion its version, or "" for the
	// default version.
	Document, DocumentVersion string
	// Parameters are the parameters of the document. They hold no secret: the command
	// history of the account shows them to each reader.
	Parameters map[string][]string
	// Timeout is the execution timeout of the document on the host.
	Timeout time.Duration
	// Comment is the comment of the command in the command history.
	Comment string
}

// Result is the end of a command on its host.
type Result struct {
	CommandID string
	// Status is Success, Failed, TimedOut or Cancelled.
	Status types.CommandInvocationStatus
	// ResponseCode is the exit code of the script, or -1.
	ResponseCode int32
	// Details is the detailed status of Systems Manager.
	Details string
	// Output and Errors are the standard output and error of the script, each cut by
	// Systems Manager at OutputLimit characters.
	Output, Errors string
}

// Succeeded reports whether the command ended with success.
func (r Result) Succeeded() bool { return r.Status == types.CommandInvocationStatusSuccess }

// Client sends commands with an API.
type Client struct {
	API API
	// Now and Sleep are the clock. Sleep returns early with the error of the context.
	Now   func() time.Time
	Sleep func(context.Context, time.Duration) error
}

// New returns a client with the real clock.
func New(api API) Client {
	return Client{API: api, Now: time.Now, Sleep: sleep}
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// ErrNotOnline is the error of a host whose agent did not come online in OnlineWait.
var ErrNotOnline = errors.New("the agent of Systems Manager on the host is not online")

// ErrNoEnd is the error of a command that did not end before the wait ended.
var ErrNoEnd = errors.New("the command did not end in time")

// Run sends the command and waits for its end. It returns an error when it cannot send the
// command or read its end. A command that ends with another status than Success is a
// Result without an error: the caller prints its output and fails.
func (c Client) Run(ctx context.Context, cmd Command) (Result, error) {
	if err := c.waitOnline(ctx, cmd.Instance); err != nil {
		return Result{}, err
	}
	sent, err := c.API.SendCommand(ctx, &ssm.SendCommandInput{
		DocumentName:    aws.String(cmd.Document),
		DocumentVersion: optional(cmd.DocumentVersion),
		InstanceIds:     []string{cmd.Instance},
		Parameters:      cmd.Parameters,
		TimeoutSeconds:  aws.Int32(int32(DeliveryTimeout / time.Second)),
		Comment:         optional(cmd.Comment),
	})
	if err != nil {
		return Result{}, fmt.Errorf("send the document %s to the host %s: %w", cmd.Document,
			cmd.Instance, err)
	}
	if sent.Command == nil || aws.ToString(sent.Command.CommandId) == "" {
		return Result{}, fmt.Errorf("send the document %s to the host %s: the answer has "+
			"no command ID", cmd.Document, cmd.Instance)
	}
	id := aws.ToString(sent.Command.CommandId)
	return c.wait(ctx, id, cmd)
}

// waitOnline waits until the agent of the instance is online.
func (c Client) waitOnline(ctx context.Context, instance string) error {
	deadline := c.Now().Add(OnlineWait)
	last := "not registered"
	for {
		info, err := c.API.DescribeInstanceInformation(ctx,
			&ssm.DescribeInstanceInformationInput{Filters: []types.InstanceInformationStringFilter{
				{Key: aws.String("InstanceIds"), Values: []string{instance}},
			}})
		if err != nil {
			return fmt.Errorf("read the state of the agent of Systems Manager on the host %s: "+
				"%w", instance, err)
		}
		for _, item := range info.InstanceInformationList {
			if aws.ToString(item.InstanceId) == instance {
				last = string(item.PingStatus)
			}
		}
		if last == string(types.PingStatusOnline) {
			return nil
		}
		if !c.Now().Before(deadline) {
			return fmt.Errorf("%w: the host %s is %s after %s. The instance must run, reach "+
				"Systems Manager over HTTPS, and have its instance profile", ErrNotOnline,
				instance, last, OnlineWait)
		}
		if err := c.Sleep(ctx, PollInterval); err != nil {
			return err
		}
	}
}

// wait reads the command until it ends.
func (c Client) wait(ctx context.Context, id string, cmd Command) (Result, error) {
	limit := DeliveryTimeout + cmd.Timeout + margin
	deadline := c.Now().Add(limit)
	status := "not started"
	for {
		if err := c.Sleep(ctx, PollInterval); err != nil {
			return Result{}, err
		}
		out, err := c.API.GetCommandInvocation(ctx, &ssm.GetCommandInvocationInput{
			CommandId: aws.String(id), InstanceId: aws.String(cmd.Instance)})
		var missing *types.InvocationDoesNotExist
		switch {
		case errors.As(err, &missing):
			// The invocation exists some seconds after SendCommand answers.
		case err != nil:
			return Result{}, fmt.Errorf("read the command %s on the host %s: %w", id,
				cmd.Instance, err)
		case ended(out.Status):
			return result(id, out), nil
		default:
			status = string(out.Status)
		}
		if !c.Now().Before(deadline) {
			return Result{CommandID: id}, fmt.Errorf("%w: the command %s of the document %s "+
				"on the host %s is %s after %s", ErrNoEnd, id, cmd.Document, cmd.Instance,
				status, limit)
		}
	}
}

// ended reports whether a status is the end of a command.
func ended(status types.CommandInvocationStatus) bool {
	switch status {
	case types.CommandInvocationStatusSuccess, types.CommandInvocationStatusFailed,
		types.CommandInvocationStatusTimedOut, types.CommandInvocationStatusCancelled:
		return true
	}
	return false
}

func result(id string, out *ssm.GetCommandInvocationOutput) Result {
	return Result{CommandID: id, Status: out.Status, ResponseCode: out.ResponseCode,
		Details: aws.ToString(out.StatusDetails), Output: aws.ToString(out.StandardOutputContent),
		Errors: aws.ToString(out.StandardErrorContent)}
}

// optional returns nil for an empty string.
func optional(value string) *string {
	if value == "" {
		return nil
	}
	return aws.String(value)
}
