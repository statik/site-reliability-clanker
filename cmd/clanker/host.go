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
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/statik/site-reliability-clanker/internal/awshost"
)

const hostUsage = "usage: clanker host run --region NAME --env NAME --pack NAME " +
	"[--document-version N] --step NAME --timeout SECONDS"

// The limits of the time of one step on a host (deploy.timeout_seconds of a host pack).
const (
	minStepSeconds = 60
	maxStepSeconds = 3600
)

var (
	hostPackPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	versionPattern  = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)
	stepPattern     = regexp.MustCompile(`^[a-z][a-z-]{0,30}$`)
)

// hostStep is the command line of `clanker host run`.
type hostStep struct {
	region, env, pack, step, version string
	timeout                          time.Duration
}

// hostAPIs are the clients of AWS that `clanker host run` uses.
type hostAPIs struct {
	ssm awshost.API
	ec2 awshost.EC2
}

// runHost is `clanker host run`: it runs a step of a host pack on its host with Run Command
// of AWS Systems Manager, and is the command of a local-exec provisioner of 50-app on AWS
// (docs/PACKS.md E.5). It finds the host and its data volume by their names when it runs,
// because the plan of the addition of a pack is made before 40-platform makes the host. It
// signs with the AWS credentials of its environment, the keys of the job. It prints the
// output of the step and fails when the step fails.
func runHost(ctx context.Context, args []string, out io.Writer,
	newAPIs func(context.Context, string) (hostAPIs, error)) error {
	if len(args) == 0 || args[0] != "run" {
		return errors.New(hostUsage)
	}
	step, err := parseHostStep(args[1:])
	if err != nil {
		return err
	}
	apis, err := newAPIs(ctx, step.region)
	if err != nil {
		return err
	}
	return runHostStep(ctx, apis, awshost.New(apis.ssm), step, out)
}

// runHostStep finds the host, runs the step and prints its output.
func runHostStep(ctx context.Context, apis hostAPIs, client awshost.Client, step hostStep,
	out io.Writer) error {
	host, err := awshost.Find(ctx, apis.ec2, step.env, step.pack)
	if err != nil {
		return err
	}
	document := awshost.DeployDocument(step.env, step.pack)
	fmt.Fprintf(out, "Run the step %s of %s on the host %s with the data volume %s.\n",
		step.step, document, host.Instance, host.Volume)
	result, err := client.Run(ctx, awshost.Command{Instance: host.Instance,
		Document: document, DocumentVersion: step.version,
		Parameters: map[string][]string{"step": {step.step}, "volume": {host.Volume}},
		Timeout:    step.timeout, Comment: "clanker " + step.pack + " step " + step.step})
	if err != nil {
		return err
	}
	printHostResult(out, result)
	if !result.Succeeded() {
		return fmt.Errorf("the step %s of %s on the host %s ended with %s (exit code %d, "+
			"command %s)", step.step, document, host.Instance, result.Status,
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
	var step hostStep
	flags.StringVar(&step.region, "region", "", "AWS region of the host")
	flags.StringVar(&step.env, "env", "", "the environment")
	flags.StringVar(&step.pack, "pack", "", "the host pack")
	flags.StringVar(&step.version, "document-version", "", "version of the deploy document")
	flags.StringVar(&step.step, "step", "", "the step of the deploy document")
	seconds := flags.Int("timeout", 0, "execution timeout of the step in seconds")
	if err := flags.Parse(args); err != nil {
		return hostStep{}, fmt.Errorf("%w\n%s", err, hostUsage)
	}
	if flags.NArg() > 0 {
		return hostStep{}, fmt.Errorf("clanker host run takes no argument %q\n%s",
			flags.Arg(0), hostUsage)
	}
	err := checkHostFlags([]hostFlag{{"--region", step.region, regionPattern, false},
		{"--env", step.env, envNamePattern, false},
		{"--pack", step.pack, hostPackPattern, false},
		{"--document-version", step.version, versionPattern, true},
		{"--step", step.step, stepPattern, false}})
	if err != nil {
		return hostStep{}, err
	}
	if *seconds < minStepSeconds || *seconds > maxStepSeconds {
		return hostStep{}, fmt.Errorf("--timeout is %d; it must be from %d to %d seconds\n%s",
			*seconds, minStepSeconds, maxStepSeconds, hostUsage)
	}
	step.timeout = time.Duration(*seconds) * time.Second
	return step, nil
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

// newHostAPIs returns the clients of Systems Manager and EC2 of a region, with the
// credentials of the environment.
func newHostAPIs(ctx context.Context, region string) (hostAPIs, error) {
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return hostAPIs{}, fmt.Errorf("read the AWS configuration for Run Command in %s: %w. "+
			"Give the credentials in the environment: AWS_ACCESS_KEY_ID and "+
			"AWS_SECRET_ACCESS_KEY, or a profile in AWS_PROFILE", region, err)
	}
	return hostAPIs{ssm: ssm.NewFromConfig(cfg), ec2: ec2.NewFromConfig(cfg)}, nil
}
