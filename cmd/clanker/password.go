package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/statik/site-reliability-clanker/internal/setup"
)

// runPassword prints the password of a user of Keycloak of an environment on AWS, and
// nothing else, so that it can go to the clipboard:
// `clanker password --env NAME --user admin | pbcopy`. It reads the state of the home stack
// in ~/.clanker/aws/NAME and needs no AWS sign-in.
func runPassword(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("clanker password", flag.ContinueOnError)
	cloud := flags.String("cloud", setup.TargetAWS, "cloud of the environment")
	env := flags.String("env", "", "environment name")
	user := flags.String("user", "admin", "user of Keycloak: admin or approver")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *cloud != setup.TargetAWS {
		return fmt.Errorf("only an environment on AWS has passwords: give --cloud aws, not %q",
			*cloud)
	}
	if *env == "" {
		return errors.New("name the environment: --env NAME")
	}
	password, err := (&setup.Installer{}).Password(*env, *user)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprint(out, password); err != nil {
		return fmt.Errorf("print the password: %w", err)
	}
	if isTerminal(out) {
		_, err = fmt.Fprintln(out)
	}
	return err
}

// isTerminal reports whether out is a terminal. A pipe gets no line end, so that the
// clipboard holds the password alone.
func isTerminal(out io.Writer) bool {
	file, ok := out.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
