package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/awssso"
	"github.com/statik/site-reliability-clanker/internal/setup"
)

// portalFlags choose the IAM Identity Center sign-in of install and uninstall without a
// profile. An empty flag takes the one portal of ~/.aws/config, or the one account or role
// of the person, or asks in the terminal.
type portalFlags struct {
	startURL string
	region   string
	account  string
	role     string
}

// terminal is the sign-in in a terminal: the clients of IAM Identity Center, the input of
// the person and what the program prints. open shows a page in the browser, or is nil.
type terminal struct {
	flags   portalFlags
	clients func(region string) awssso.Clients
	config  string
	in      *bufio.Reader
	out     io.Writer
	open    func(address string)
}

// newTerminal returns the sign-in in this terminal with the real IAM Identity Center.
func newTerminal(o options, in io.Reader, out io.Writer) (terminal, error) {
	config, err := awssso.ConfigPath()
	if err != nil {
		return terminal{}, err
	}
	t := terminal{flags: o.install.portal, clients: awssso.NewClients, config: config,
		in: bufio.NewReader(in), out: out}
	if !o.noBrowser {
		t.open = openBrowser
	}
	return t, nil
}

// signInForInstall gives the installer its sign-in when no --profile names one: the keys
// of the environment, or a sign-in with IAM Identity Center in this terminal. It returns
// the function that signs in again when the sign-in ends during the run.
func signInForInstall(ctx context.Context, t terminal) (setup.Keys, func(context.Context) error,
	error) {
	if keys, found := setup.KeysFromEnvironment(); found && t.flags == (portalFlags{}) {
		fmt.Fprintln(t.out, "Signing in with the AWS keys of the environment.")
		return keys, nil, nil
	}
	portal, err := t.portal()
	if err != nil {
		return nil, nil, err
	}
	token, err := t.approve(ctx, portal)
	if err != nil {
		return nil, nil, err
	}
	role, err := t.chooseRole(ctx, token)
	if err != nil {
		return nil, nil, err
	}
	again := func(ctx context.Context) error {
		token, err := t.approve(ctx, portal)
		if err != nil {
			return err
		}
		role.Use(token)
		return nil
	}
	return role, again, nil
}

// portal returns the access portal of the flags, or of the AWS configuration.
func (t terminal) portal() (awssso.Portal, error) {
	found, err := awssso.Configured(t.config)
	if err != nil {
		return awssso.Portal{}, err
	}
	portal := awssso.Portal{StartURL: t.flags.startURL, Region: t.flags.region}
	if portal.StartURL == "" {
		names := make([]string, 0, len(found))
		for _, one := range found {
			names = append(names, one.StartURL+" ("+one.Region+")")
		}
		index, err := t.choose("access portal", names, "give --sso-start-url URL and "+
			"--sso-region REGION, the access portal of IAM Identity Center of your organization")
		if err != nil {
			return awssso.Portal{}, err
		}
		portal = found[index]
	}
	for _, one := range found {
		if one.StartURL == portal.StartURL && portal.Region == "" {
			portal.Region, portal.Session = one.Region, one.Session
		}
	}
	if err := checkPortal(portal); err != nil {
		return awssso.Portal{}, err
	}
	return portal, nil
}

// checkPortal checks the start URL and the region before they go to AWS.
func checkPortal(portal awssso.Portal) error {
	parsed, err := url.Parse(portal.StartURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return fmt.Errorf("--sso-start-url %q is not the address of an AWS access portal: "+
			"give one such as https://example.awsapps.com/start", portal.StartURL)
	}
	if portal.Region == "" {
		return errors.New("give --sso-region, the region of IAM Identity Center of the portal")
	}
	return nil
}

// approve runs the device authorization: it prints the page and the code, opens the page
// and waits for the approval.
func (t terminal) approve(ctx context.Context, portal awssso.Portal) (*awssso.Token, error) {
	authorization, err := awssso.Begin(ctx, t.clients(portal.Region), portal)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(t.out, "Sign in to AWS on the access portal of your organization:\n\n  %s\n\n"+
		"Check that the page shows the code %s, then approve it. The code ends at %s.\n",
		authorization.VerificationURIComplete, authorization.UserCode,
		authorization.Expires.Local().Format("15:04"))
	if t.open != nil {
		t.open(authorization.VerificationURIComplete)
	}
	token, err := authorization.Wait(ctx)
	if err != nil {
		return nil, err
	}
	fmt.Fprintln(t.out, "Signed in with IAM Identity Center.")
	return token, nil
}

// chooseRole chooses the account and the role of the flags, or the only ones, or asks.
func (t terminal) chooseRole(ctx context.Context, token *awssso.Token) (*awssso.Role, error) {
	account := t.flags.account
	if account == "" {
		accounts, err := token.Accounts(ctx)
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(accounts))
		for _, one := range accounts {
			names = append(names, one.ID+" "+one.Name)
		}
		index, err := t.choose("account", names, "give --sso-account ID")
		if err != nil {
			return nil, err
		}
		account = accounts[index].ID
	}
	name := t.flags.role
	if name == "" {
		roles, err := token.Roles(ctx, account)
		if err != nil {
			return nil, err
		}
		index, err := t.choose("role in "+account, roles, "give --sso-role NAME")
		if err != nil {
			return nil, err
		}
		name = roles[index]
	}
	fmt.Fprintf(t.out, "The installer works as the role %s in the account %s.\n", name, account)
	return token.Role(account, name), nil
}

// choose returns the index of the one choice, or asks the person for a number. Without
// choices, or without an answer, it fails with the advice.
func (t terminal) choose(what string, choices []string, advice string) (int, error) {
	switch len(choices) {
	case 0:
		return 0, fmt.Errorf("found no %s: %s", what, advice)
	case 1:
		return 0, nil
	}
	fmt.Fprintf(t.out, "Choose the %s:\n", what)
	for index, choice := range choices {
		fmt.Fprintf(t.out, "  %d. %s\n", index+1, choice)
	}
	fmt.Fprint(t.out, "Number: ")
	line, err := t.in.ReadString('\n')
	number, convErr := strconv.Atoi(strings.TrimSpace(line))
	if convErr != nil || number < 1 || number > len(choices) {
		if err != nil {
			return 0, fmt.Errorf("no %s chosen: %s", what, advice)
		}
		return 0, fmt.Errorf("%q is not one of the numbers 1 to %d: %s", strings.TrimSpace(line),
			len(choices), advice)
	}
	return number - 1, nil
}
