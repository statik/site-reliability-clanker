package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/statik/site-reliability-clanker/internal/awshost"
)

const hostUsage = "usage: clanker host run --region NAME --instance ID --document NAME " +
	"[--document-version N] --step NAME --timeout SECONDS"

// The limits of the time of one step on a host (deploy.timeout_seconds of a host pack).
const (
	minStepSeconds = 60
	maxStepSeconds = 3600
)

var (
	instancePattern = regexp.MustCompile(`^i-[0-9a-f]{8,17}$`)
	documentPattern = regexp.MustCompile(`^clanker-[a-z0-9-]{1,100}$`)
	versionPattern  = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)
	stepPattern     = regexp.MustCompile(`^[a-z][a-z-]{0,30}$`)
)

// hostStep is the command line of `clanker host run`.
type hostStep struct {
	region  string
	command awshost.Command
}

// runHost is `clanker host run`: it runs a step of a host pack on its host with Run Command
// of AWS Systems Manager, and is the command of a local-exec provisioner of 50-app on AWS
// (docs/PACKS.md E.5). It signs with the AWS credentials of its environment, the keys of
// the job. It prints the output of the step and fails when the step fails.
func runHost(ctx context.Context, args []string, out io.Writer,
	newAPI func(context.Context, string) (awshost.API, error)) error {
	if len(args) == 0 || args[0] != "run" {
		return errors.New(hostUsage)
	}
	step, err := parseHostStep(args[1:])
	if err != nil {
		return err
	}
	api, err := newAPI(ctx, step.region)
	if err != nil {
		return err
	}
	return runHostStep(ctx, awshost.New(api), step.command, out)
}

// runHostStep runs the command and prints its output.
func runHostStep(ctx context.Context, client awshost.Client, cmd awshost.Command,
	out io.Writer) error {
	fmt.Fprintf(out, "Run the step %s of %s on the host %s.\n", cmd.Parameters["step"][0],
		cmd.Document, cmd.Instance)
	result, err := client.Run(ctx, cmd)
	if err != nil {
		return err
	}
	printHostResult(out, result)
	if !result.Succeeded() {
		return fmt.Errorf("the step %s of %s on the host %s ended with %s (exit code %d, "+
			"command %s)", cmd.Parameters["step"][0], cmd.Document, cmd.Instance, result.Status,
			result.ResponseCode, result.CommandID)
	}
	return nil
}

// printHostResult prints the output of a command, and says when Systems Manager cut it.
func printHostResult(out io.Writer, result awshost.Result) {
	for _, part := range []struct{ name, text string }{{"output", result.Output},
		{"errors", result.Errors}} {
		if part.text == "" {
			continue
		}
		fmt.Fprintf(out, "--- %s of the command %s\n%s", part.name, result.CommandID, part.text)
		if part.text[len(part.text)-1] != '\n' {
			fmt.Fprintln(out)
		}
		if len(part.text) >= awshost.OutputLimit {
			fmt.Fprintf(out, "--- Systems Manager cut the %s at %d characters\n", part.name,
				awshost.OutputLimit)
		}
	}
	fmt.Fprintf(out, "--- %s (%s), exit code %d\n", result.Status, result.Details,
		result.ResponseCode)
}

// parseHostStep reads and checks the flags of `clanker host run`.
func parseHostStep(args []string) (hostStep, error) {
	flags := flag.NewFlagSet("clanker host run", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	region := flags.String("region", "", "AWS region of the host")
	instance := flags.String("instance", "", "ID of the instance of the host")
	document := flags.String("document", "", "name of the deploy document")
	version := flags.String("document-version", "", "version of the document")
	step := flags.String("step", "", "the step of the document")
	seconds := flags.Int("timeout", 0, "execution timeout of the step in seconds")
	if err := flags.Parse(args); err != nil {
		return hostStep{}, fmt.Errorf("%w\n%s", err, hostUsage)
	}
	if flags.NArg() > 0 {
		return hostStep{}, fmt.Errorf("clanker host run takes no argument %q\n%s",
			flags.Arg(0), hostUsage)
	}
	err := checkHostFlags([]hostFlag{{"--region", *region, regionPattern, false},
		{"--instance", *instance, instancePattern, false},
		{"--document", *document, documentPattern, false},
		{"--document-version", *version, versionPattern, true},
		{"--step", *step, stepPattern, false}})
	if err != nil {
		return hostStep{}, err
	}
	if *seconds < minStepSeconds || *seconds > maxStepSeconds {
		return hostStep{}, fmt.Errorf("--timeout is %d; it must be from %d to %d seconds\n%s",
			*seconds, minStepSeconds, maxStepSeconds, hostUsage)
	}
	return hostStep{region: *region, command: awshost.Command{Instance: *instance,
		Document: *document, DocumentVersion: *version,
		Parameters: map[string][]string{"step": {*step}},
		Timeout:    time.Duration(*seconds) * time.Second,
		Comment:    "clanker step " + *step}}, nil
}

// hostFlag is a flag of `clanker host run` with the pattern of its value.
type hostFlag struct {
	name, value string
	pattern     *regexp.Regexp
	optional    bool
}

// checkHostFlags refuses a flag whose value does not match its pattern. An optional flag
// can be empty.
func checkHostFlags(flags []hostFlag) error {
	for _, f := range flags {
		if (f.value != "" || !f.optional) && !f.pattern.MatchString(f.value) {
			return fmt.Errorf("%s is %q; it must match %s\n%s", f.name, f.value, f.pattern,
				hostUsage)
		}
	}
	return nil
}

// newSSMAPI returns the client of Systems Manager of a region, with the credentials of the
// environment.
func newSSMAPI(ctx context.Context, region string) (awshost.API, error) {
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("read the AWS configuration for Run Command in %s: %w. Give "+
			"the credentials in the environment: AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, "+
			"or a profile in AWS_PROFILE", region, err)
	}
	return ssm.NewFromConfig(cfg), nil
}
