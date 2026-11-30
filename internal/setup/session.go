package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/statik/site-reliability-clanker/internal/awssso"
)

// Keys gives the credentials of a sign-in that is not a profile of the AWS configuration:
// the role of an IAM Identity Center sign-in in the wizard or in the terminal, or the keys
// in the environment of this program. Retrieve returns credentials that last for one more
// program, and renews them before that when it can. When only the person can renew them,
// its error matches ErrNeedsLogin or awssso.ErrSignInEnded.
type Keys interface {
	Retrieve(ctx context.Context) (aws.Credentials, error)
}

// signInVariables choose the sign-in and the region of a program that calls AWS. A program
// of the installer gets those of the chosen sign-in only.
var signInVariables = []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY",
	"AWS_SESSION_TOKEN", "AWS_CREDENTIAL_EXPIRATION", "AWS_PROFILE", "AWS_DEFAULT_PROFILE",
	"AWS_REGION", "AWS_DEFAULT_REGION"}

// withoutSignIn returns base without the variables that choose a sign-in and a region.
func withoutSignIn(base []string) []string {
	env := make([]string, 0, len(base)+4)
	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		if !slices.Contains(signInVariables, name) {
			env = append(env, entry)
		}
	}
	return env
}

// usesKeys reports whether the session is a sign-in with keys rather than a profile.
func (a AWS) usesKeys() bool { return a.Keys != nil }

// retrieve returns the current keys of the session. A sign-in that has ended gives an error
// that ErrNeedsLogin matches.
func (a AWS) retrieve(ctx context.Context) (aws.Credentials, error) {
	keys, err := a.Keys.Retrieve(ctx)
	if err == nil {
		return keys, nil
	}
	if errors.Is(err, ErrNeedsLogin) || errors.Is(err, awssso.ErrSignInEnded) {
		return aws.Credentials{}, fmt.Errorf("%w: %v", ErrNeedsLogin, err)
	}
	return aws.Credentials{}, fmt.Errorf("get the credentials of the AWS sign-in: %w", err)
}

// Variables returns the variables that give a program the sign-in: AWS_PROFILE for a
// profile, or the three keys of a sign-in with keys, which last for one more program.
func (a AWS) Variables(ctx context.Context) ([]string, error) {
	if err := a.checkSignIn(); err != nil {
		return nil, err
	}
	if !a.usesKeys() {
		return []string{"AWS_PROFILE=" + a.Profile}, nil
	}
	keys, err := a.retrieve(ctx)
	if err != nil {
		return nil, err
	}
	return []string{"AWS_ACCESS_KEY_ID=" + keys.AccessKeyID,
		"AWS_SECRET_ACCESS_KEY=" + keys.SecretAccessKey,
		"AWS_SESSION_TOKEN=" + keys.SessionToken}, nil
}

// environment returns the environment of a program that calls AWS, such as ops or tofu:
// base with the sign-in and the region of the session only. Keys in the environment would
// win over the profile, so the program would work in another account than the one that the
// survey read.
func (a AWS) environment(ctx context.Context, base []string) ([]string, error) {
	variables, err := a.Variables(ctx)
	if err != nil {
		return nil, err
	}
	env := append(withoutSignIn(base), variables...)
	return append(env, "AWS_REGION="+a.Region), nil
}

// cliEnvironment returns the environment of a call of the aws program. A profile goes into
// --profile and keeps the environment of this program; a sign-in with keys replaces the
// sign-in variables of the environment.
func (a AWS) cliEnvironment(ctx context.Context) ([]string, error) {
	if err := a.checkSignIn(); err != nil {
		return nil, err
	}
	if !a.usesKeys() {
		return nil, nil
	}
	variables, err := a.Variables(ctx)
	if err != nil {
		return nil, err
	}
	return append(withoutSignIn(os.Environ()), variables...), nil
}

// profileArgs returns --profile with the name of the profile, or nothing for a sign-in
// with keys.
func (a AWS) profileArgs() []string {
	if a.usesKeys() {
		return nil
	}
	return []string{"--profile", a.Profile}
}

// checkSignIn checks that the session is a valid profile name or a sign-in with keys.
func (a AWS) checkSignIn() error {
	switch {
	case a.usesKeys() && a.Profile != "":
		return errors.New("the session has a profile and keys: choose one sign-in")
	case a.usesKeys():
		return nil
	case a.Profile == "":
		return fmt.Errorf("%w: sign in to AWS again. The wizard keeps a sign-in with IAM "+
			"Identity Center or with keys in memory only", ErrNeedsLogin)
	case !profilePattern.MatchString(a.Profile):
		return fmt.Errorf("the profile name %q is not valid", a.Profile)
	}
	return nil
}

// Call runs the aws program with the sign-in and the region of the session, and returns
// its JSON answer.
func (a AWS) Call(ctx context.Context, args ...string) ([]byte, error) {
	return a.cli(ctx, args...)
}

// SignInName names the sign-in of the session for a message: the profile, or the sign-in
// with keys.
func (a AWS) SignInName() string {
	if a.usesKeys() {
		return "the sign-in with keys"
	}
	return "the profile " + a.Profile
}

// RoleOf returns the role of an assumed-role ARN, its middle part, or the last part of
// another ARN. The session name at the end of an assumed role is often the address of the
// person, so no log shows it. The wizard shows the same part.
func RoleOf(principal string) string {
	parts := strings.Split(principal, "/")
	if strings.Contains(principal, ":assumed-role/") && len(parts) >= 3 {
		return parts[len(parts)-2]
	}
	return parts[len(parts)-1]
}

// EnvironmentKeys are the keys in the environment of this program, as a sign-in: for a
// person who got them from another tool, such as `assume` of Granted. They cannot be
// renewed here.
type EnvironmentKeys struct {
	keys aws.Credentials
	now  func() time.Time
}

// KeysFromEnvironment reads AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, AWS_SESSION_TOKEN and
// AWS_CREDENTIAL_EXPIRATION, the end of the keys that some tools give. It reports false
// when the environment has no keys.
func KeysFromEnvironment() (*EnvironmentKeys, bool) {
	id, secret := os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY")
	if id == "" || secret == "" {
		return nil, false
	}
	keys := aws.Credentials{AccessKeyID: id, SecretAccessKey: secret,
		SessionToken: os.Getenv("AWS_SESSION_TOKEN"), Source: "environment"}
	end, err := time.Parse(time.RFC3339, os.Getenv("AWS_CREDENTIAL_EXPIRATION"))
	if err == nil {
		keys.CanExpire, keys.Expires = true, end
	}
	return &EnvironmentKeys{keys: keys, now: time.Now}, true
}

// Retrieve returns the keys of the environment while they last.
func (k *EnvironmentKeys) Retrieve(context.Context) (aws.Credentials, error) {
	if k.keys.CanExpire && !k.now().Before(k.keys.Expires) {
		return aws.Credentials{}, fmt.Errorf("%w: the keys of the environment ended at %s",
			ErrNeedsLogin, k.keys.Expires.Format(time.RFC3339))
	}
	return k.keys, nil
}

// renewable is a source of keys that can drop the keys that it holds, so that its next
// Retrieve gets new ones: AWS refused them although they had not ended by their clock.
type renewable interface {
	Invalidate()
}

// String hides the keys.
func (k *EnvironmentKeys) String() string { return "the keys of the environment" }

// GoString hides the keys.
func (k *EnvironmentKeys) GoString() string { return k.String() }
