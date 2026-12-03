package main

import (
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/packinputs"
	"github.com/statik/site-reliability-clanker/internal/setup"
)

// passwordFlags are the flags of `clanker password`.
type passwordFlags struct {
	cloud, env, user, pack, input, data, source string
}

// runPassword prints one password and nothing else, so that it can go to the clipboard:
// `clanker password --env NAME --user admin | pbcopy`. Without --pack it is the password
// of a user of Keycloak of an environment on AWS, from the state of the home stack in
// ~/.clanker/aws/NAME. With --pack it is a generated input of a pack, such as the password
// of the first administrator of Posit Connect, which it makes from the signing key of the
// broker: broker.key of the data directory on the local target, the state of the home
// stack on AWS. It needs no AWS sign-in.
func runPassword(args []string, out io.Writer) error {
	var f passwordFlags
	flags := flag.NewFlagSet("clanker password", flag.ContinueOnError)
	flags.StringVar(&f.cloud, "cloud", "", "cloud of the environment: aws (the default "+
		"without --pack) or local (the default with --pack)")
	flags.StringVar(&f.env, "env", "", "environment name")
	flags.StringVar(&f.user, "user", "admin", "user of Keycloak: admin or approver")
	flags.StringVar(&f.pack, "pack", "", "a pack of the environment, such as connect: "+
		"print its generated input")
	flags.StringVar(&f.input, "input", "", "the generated input of the pack (default: its "+
		"only one)")
	flags.StringVar(&f.data, "data", "", "data directory of the local control plane")
	flags.StringVar(&f.source, "source", "", "checkout of this repository")
	if err := flags.Parse(args); err != nil {
		return err
	}
	password, err := f.password()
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

// password returns the password that the flags name.
func (f passwordFlags) password() (string, error) {
	if f.pack != "" {
		return f.packPassword()
	}
	if f.cloud != "" && f.cloud != setup.TargetAWS {
		return "", fmt.Errorf("only an environment on AWS has passwords of Keycloak: give "+
			"--cloud aws, not %q, or name a pack with --pack", f.cloud)
	}
	if f.env == "" {
		return "", errors.New("name the environment: --env NAME")
	}
	return (&setup.Installer{}).Password(f.env, f.user)
}

// packPassword returns the generated input of a pack of the catalog, made from the signing
// key of the environment.
func (f passwordFlags) packPassword() (string, error) {
	o := options{dataDir: f.data, sourceDir: f.source}
	if err := locate(&o); err != nil {
		return "", err
	}
	input, err := generatedInput(builtInPacks(&o), f.pack, f.input)
	if err != nil {
		return "", err
	}
	var key []byte
	switch f.cloud {
	case "", "local":
		key, err = localKey(o.dataDir)
	case setup.TargetAWS:
		if f.env == "" {
			return "", errors.New("name the environment: --env NAME")
		}
		key, err = (&setup.Installer{}).SigningKey(f.env)
	default:
		return "", fmt.Errorf("the cloud %q has no generated inputs here: give local or aws",
			f.cloud)
	}
	if err != nil {
		return "", err
	}
	return packinputs.Generated(key, f.pack, input)
}

// generatedInput returns the key of the generated input of the pack: the one that the
// caller names, or the only one that the pack has.
func generatedInput(catalog []catalogPack, name, wanted string) (string, error) {
	index := slices.IndexFunc(catalog, func(entry catalogPack) bool {
		return entry.pack.Name == name
	})
	if index < 0 {
		return "", fmt.Errorf("the catalog has no pack %q", name)
	}
	generated := generatedKeys(catalog[index].pack)
	switch {
	case wanted != "" && slices.Contains(generated, wanted):
		return wanted, nil
	case wanted == "" && len(generated) == 1:
		return generated[0], nil
	case len(generated) == 0:
		return "", fmt.Errorf("the pack %s has no generated input", name)
	}
	return "", fmt.Errorf("give the input of the pack %s with --input: one of %s", name,
		strings.Join(generated, ", "))
}

// generatedKeys returns the keys of the generated inputs of a pack.
func generatedKeys(p pack.Pack) []string {
	keys := []string{}
	for _, input := range p.Deploy.Inputs {
		if input.Kind == pack.InputGenerated {
			keys = append(keys, input.Key)
		}
	}
	return keys
}

// localKey reads the signing key of the broker of the local target from the data
// directory. It makes none: a missing key is an environment that never started.
func localKey(dataDir string) ([]byte, error) {
	path := filepath.Join(dataDir, "broker.key")
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("the data directory %s has no broker.key: no control plane "+
			"started there. Give the data directory of the environment with --data", dataDir)
	}
	if err != nil {
		return nil, fmt.Errorf("read the signing key %s: %w", path, err)
	}
	if len(key) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("the signing key %s has %d bytes, want %d", path, len(key),
			ed25519.PrivateKeySize)
	}
	return key, nil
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
