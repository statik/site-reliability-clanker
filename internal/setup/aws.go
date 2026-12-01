package setup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// ErrNeedsLogin means that the sign-in has no valid session: the person must sign in again.
var ErrNeedsLogin = errors.New("the AWS sign-in has no valid session")

var (
	envNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,22}[a-z0-9]$`)
	regionPattern  = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-\d$`)
	profilePattern = regexp.MustCompile(`^[A-Za-z0-9_.@+=,][A-Za-z0-9_.@+=,/-]{0,127}$`)
)

// CLI runs the aws program and returns its standard output. env is the whole environment
// of the program, or nil for the environment of this one. Tests replace it.
type CLI func(ctx context.Context, env []string, args ...string) ([]byte, error)

func realCLI(ctx context.Context, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "aws", args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, &CLIError{Command: "aws " + strings.Join(args[:min(2, len(args))], " "),
			Err: err, Stderr: stderr.String()}
	}
	return stdout.Bytes(), nil
}

// CLIError is a failed run of the aws program. Its text names the command, never its
// arguments, and has the end of what the program printed on standard error. Stderr has all
// of it, for an answer that is longer than that end, such as an encoded authorization
// message.
type CLIError struct {
	Command string
	Err     error
	Stderr  string
}

func (e *CLIError) Error() string {
	return fmt.Sprintf("%s: %v: %s", e.Command, e.Err, lastPart(e.Stderr))
}

func (e *CLIError) Unwrap() error { return e.Err }

// stderrOf returns all that the aws program printed on standard error for a failed call,
// or the text of another error.
func stderrOf(err error) string {
	var failed *CLIError
	if errors.As(err, &failed) {
		return failed.Stderr
	}
	return err.Error()
}

// lastPart returns the end of the output of a program, where its error is.
func lastPart(output string) string {
	text := strings.TrimSpace(output)
	if len(text) > 600 {
		text = text[len(text)-600:]
	}
	return text
}

// AWS talks to one account with the sign-in of the person who runs the wizard: a profile
// of the AWS configuration, or Keys. It stores no credential.
type AWS struct {
	Profile string
	// Keys gives the credentials of a sign-in that is not a profile. Nil for a profile.
	Keys   Keys
	Region string
	Env    string
	Run    CLI
	// SDK makes the clients of the AWS SDK. Without it, a call of the SDK fails.
	SDK *SDK
}

// Validate checks the sign-in and the names before they go into a command line.
func (a AWS) Validate() error {
	if err := a.checkSignIn(); err != nil {
		return err
	}
	if !regionPattern.MatchString(a.Region) {
		return fmt.Errorf("the region %q is not valid: use a name such as us-east-1", a.Region)
	}
	if !envNamePattern.MatchString(a.Env) {
		return fmt.Errorf("the environment name %q is not valid: use 3 to 24 lowercase "+
			"letters, digits or hyphens, and start with a letter", a.Env)
	}
	return nil
}

func (a AWS) cli(ctx context.Context, args ...string) ([]byte, error) {
	env, err := a.cliEnvironment(ctx)
	if err != nil {
		return nil, err
	}
	full := append(append(args, a.profileArgs()...), "--region", a.Region, "--output", "json")
	return a.Run(ctx, env, full...)
}

// Identity is the answer of AWS to "who am I".
type Identity struct {
	Account string `json:"Account"`
	Arn     string `json:"Arn"`
}

// WhoAmI returns the account and principal of the sign-in with STS, or an error that
// ErrNeedsLogin matches when the person must sign in again.
func (a AWS) WhoAmI(ctx context.Context) (Identity, error) {
	cfg, err := a.config(ctx, a.Region)
	if err != nil {
		return Identity{}, signInFailure(err)
	}
	answer, err := a.SDK.clients.STS(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		err = signInFailure(fmt.Errorf("ask STS who signed in: %w", err))
		if errors.Is(err, ErrNeedsLogin) && !a.usesKeys() {
			a.SDK.forget(a.Profile)
		}
		return Identity{}, err
	}
	return Identity{Account: aws.ToString(answer.Account), Arn: aws.ToString(answer.Arn)}, nil
}

// Login starts the browser sign-in of the profile and waits for it.
func (a AWS) Login(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if _, err := a.Run(ctx, nil, "sso", "login", "--profile", a.Profile); err != nil {
		return fmt.Errorf("%w. If the profile %s gets its credentials from another tool, "+
			"sign in with that tool and choose \"Sign in\" again", err, a.Profile)
	}
	return nil
}

// Change is one part that the review lists, with what the run does to it: one of the
// actions of installreview.go for AWS, or Add on this machine.
type Change struct {
	Action string `json:"action"`
	ID     string `json:"id"`
	Type   string `json:"type"`
}
