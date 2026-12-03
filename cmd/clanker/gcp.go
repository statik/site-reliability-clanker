package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/statik/site-reliability-clanker/internal/gcpauth"
	"github.com/statik/site-reliability-clanker/internal/gcpsurvey"
)

const gcpUsage = `usage:
  clanker gcp login [--no-browser]   sign in to Google Cloud in the browser
  clanker gcp whoami                 show the person of the sign-in and the end of its token
  clanker gcp logout                 revoke the sign-in at Google and remove it
  clanker gcp survey --project ID [--region NAME] [--check-model] [--json]
                                     read the project and report what the home stack needs
  clanker gcp import-image ...       make an image of the core on Compute Engine (see clanker help)`

// gcpCommand is `clanker gcp`: the sign-in to Google Cloud of this machine, with no gcloud,
// and the survey of a project. open shows a page in the browser.
type gcpCommand struct {
	google *gcpauth.Google
	open   func(address string)
	out    io.Writer
}

// runGCP runs a command of `clanker gcp`. No command prints a token.
func runGCP(ctx context.Context, args []string, c gcpCommand) error {
	if len(args) == 0 {
		return errors.New(gcpUsage)
	}
	commands := map[string]func(context.Context, []string) error{"login": c.login,
		"whoami": noArguments(c.whoami), "logout": noArguments(c.logout), "survey": c.survey}
	command, found := commands[args[0]]
	if !found {
		return fmt.Errorf("command %q of clanker gcp does not exist\n%s", args[0], gcpUsage)
	}
	return command(ctx, args[1:])
}

// noArguments runs a command that takes no argument and no flag.
func noArguments(command func(context.Context) error) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		if len(args) > 0 {
			return errors.New(gcpUsage)
		}
		return command(ctx)
	}
}

// parseGCP parses the flags of a command and refuses other arguments.
func parseGCP(flags *flag.FlagSet, args []string) error {
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return errors.New(gcpUsage)
	}
	return nil
}

func (c gcpCommand) login(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("clanker gcp login", flag.ContinueOnError)
	noBrowser := flags.Bool("no-browser", false, "print the address of the sign-in and do "+
		"not open it")
	if err := parseGCP(flags, args); err != nil {
		return err
	}
	if *noBrowser {
		c.open = nil
	}
	login, err := c.google.StartLogin(ctx)
	if err != nil {
		return err
	}
	defer login.Stop()
	fmt.Fprintf(c.out, "Sign in to Google Cloud in your browser. If no page opens, open "+
		"this address:\n\n  %s\n\n", login.URL)
	if c.open != nil {
		c.open(login.URL)
	}
	account, err := login.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Signed in to Google Cloud as %s. The refresh token is in %s.\n",
		account.Email, c.google.Secrets.Name())
	return nil
}

func (c gcpCommand) whoami(ctx context.Context) error {
	identity, err := c.google.WhoAmI(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Signed in to Google Cloud as %s.\nThe access token is valid until "+
		"%s; S.R.C. renews it.\nThe refresh token is in %s.\n", identity.Email,
		identity.Expires.Local().Format(time.DateTime), identity.Where)
	return nil
}

func (c gcpCommand) logout(ctx context.Context) error {
	if err := c.google.Logout(ctx); err != nil {
		return err
	}
	fmt.Fprintln(c.out, "Signed out of Google Cloud: Google revoked the sign-in, and it is "+
		"removed from this machine.")
	return nil
}

// gcpRegion is the region of the survey when the person names none.
const gcpRegion = "us-central1"

// survey reads a project and prints what the home stack needs from it. It changes nothing.
func (c gcpCommand) survey(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("clanker gcp survey", flag.ContinueOnError)
	project := flags.String("project", "", "ID of the Google Cloud project")
	region := flags.String("region", gcpRegion, "region of the control plane")
	checkModel := flags.Bool("check-model", false, "call "+gcpsurvey.DefaultModel+" on "+
		"Vertex AI once, with one token, which costs a fraction of a cent")
	asJSON := flags.Bool("json", false, "print the report as JSON")
	if err := parseGCP(flags, args); err != nil {
		return err
	}
	request := gcpsurvey.Request{Project: *project, Region: *region}
	if *checkModel {
		request.Model = gcpsurvey.DefaultModel
	}
	if err := request.Check(); err != nil {
		return fmt.Errorf("%w\n%s", err, gcpUsage)
	}
	report, err := surveyGCP(ctx, c.google, request)
	if err != nil {
		return err
	}
	if *asJSON {
		encoder := json.NewEncoder(c.out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(report)
	}
	return gcpsurvey.Write(c.out, report)
}

// surveyGCP runs the survey with the sign-in of this machine.
func surveyGCP(ctx context.Context, google *gcpauth.Google, request gcpsurvey.Request) (
	gcpsurvey.Report, error) {
	source, err := google.TokenSource(ctx)
	if err != nil {
		return gcpsurvey.Report{}, err
	}
	services, err := gcpsurvey.NewServices(ctx, source, google.Client(source),
		request.Project, google.Endpoints.APIs)
	if err != nil {
		return gcpsurvey.Report{}, err
	}
	return gcpsurvey.Survey(ctx, services, request)
}
