package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/statik/site-reliability-clanker/internal/gcpauth"
)

const gcpUsage = `usage:
  clanker gcp login [--no-browser]   sign in to Google Cloud in the browser
  clanker gcp whoami                 show the person of the sign-in and the end of its token
  clanker gcp logout                 revoke the sign-in at Google and remove it
  clanker gcp import-image ...       make an image of the core on Compute Engine (see clanker help)`

// gcpCommand is `clanker gcp`: the sign-in to Google Cloud of this machine, with no gcloud.
// open shows a page in the browser.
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
	noBrowser, err := gcpFlags(args)
	if err != nil {
		return err
	}
	if noBrowser {
		c.open = nil
	}
	commands := map[string]func(context.Context) error{"login": c.login,
		"whoami": c.whoami, "logout": c.logout}
	command, found := commands[args[0]]
	if !found {
		return fmt.Errorf("command %q of clanker gcp does not exist\n%s", args[0], gcpUsage)
	}
	return command(ctx)
}

// gcpFlags reads the flags of a command of `clanker gcp`: --no-browser of login.
func gcpFlags(args []string) (noBrowser bool, err error) {
	flags := flag.NewFlagSet("clanker gcp "+args[0], flag.ContinueOnError)
	flags.BoolVar(&noBrowser, "no-browser", false, "print the address of the sign-in and "+
		"do not open it")
	if err := flags.Parse(args[1:]); err != nil {
		return false, err
	}
	if flags.NArg() > 0 || (noBrowser && args[0] != "login") {
		return false, errors.New(gcpUsage)
	}
	return noBrowser, nil
}

func (c gcpCommand) login(ctx context.Context) error {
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
