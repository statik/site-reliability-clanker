package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/statik/site-reliability-clanker/internal/gcpauth"
	"github.com/statik/site-reliability-clanker/internal/setup"
)

// gcpInstallFlags are the inputs of `clanker install --cloud gcp` that AWS does not have. An
// input that is not given takes its value from ~/.clanker/gcp/<env>/home.tfvars.json.
type gcpInstallFlags struct {
	project      string
	network      string
	subnet       string
	dnsDomain    string
	proxyRange   string
	access       string
	databaseTier string
	// denyGuard is --deny-guard as text: false is the choice to run without the IAM deny
	// policy of the guard, and empty or true keeps it.
	denyGuard string
}

// gcpInstallInput turns the flags into the input of the installer on Google Cloud.
func gcpInstallInput(o options) (setup.GCPInstallInput, error) {
	if o.env == "local" {
		return setup.GCPInstallInput{}, fmt.Errorf("name the environment: --env NAME")
	}
	flags := o.install.gcp
	in := setup.GCPInstallInput{Env: o.env, Project: flags.project, Region: o.region,
		Network: flags.network, Subnet: flags.subnet, Domain: flags.dnsDomain,
		ProxyRange: flags.proxyRange, Access: flags.access, DatabaseTier: flags.databaseTier,
		NoFinalBackup: !o.install.finalSnapshot}
	switch flags.denyGuard {
	case "", "true":
	case "false":
		in.WithoutDenyGuard = true
	default:
		return setup.GCPInstallInput{}, fmt.Errorf("--deny-guard %q is not valid: give "+
			"false to run without the IAM deny policy of the guard", flags.denyGuard)
	}
	if flags.databaseTier != "" && flags.databaseTier != setup.DefaultDatabaseTier &&
		flags.databaseTier != setup.ProductionDatabaseTier {
		return setup.GCPInstallInput{}, fmt.Errorf("--database-tier %q is not valid: give %s "+
			"(test) or %s (production)", flags.databaseTier, setup.DefaultDatabaseTier,
			setup.ProductionDatabaseTier)
	}
	var err error
	if in.T3Approvers, err = t3ApproversFlag(o.install.t3Approvers); err != nil {
		return setup.GCPInstallInput{}, err
	}
	if in.BackupDays, err = backupDaysFlag(o.install.backupDays); err != nil {
		return setup.GCPInstallInput{}, err
	}
	return in, nil
}

// gcpInstaller returns the installer on Google Cloud with the sign-in of this machine: the
// token of GOOGLE_OAUTH_ACCESS_TOKEN, else the sign-in of `clanker gcp login`, else gcloud's
// application-default credentials.
func gcpInstaller(ctx context.Context, o options) (*setup.GCPInstaller, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("find the home directory: %w", err)
	}
	tokens, err := gcpTokens(ctx, os.Getenv, home)
	if err != nil {
		return nil, err
	}
	google, err := gcpauth.New(home)
	if err != nil {
		return nil, err
	}
	return &setup.GCPInstaller{Tokens: tokens, APIs: google.Endpoints.APIs,
		Tofu: opentofu(o)}, nil
}

// runGCPInstall runs `clanker install --cloud gcp`.
func runGCPInstall(ctx context.Context, o options) error {
	in, err := gcpInstallInput(o)
	if err != nil {
		return err
	}
	installer, err := gcpInstaller(ctx, o)
	if err != nil {
		return err
	}
	_, err = installer.Install(ctx, in, printReport())
	return err
}

// runGCPUninstall runs `clanker uninstall --cloud gcp`.
func runGCPUninstall(ctx context.Context, o options) error {
	in, err := gcpInstallInput(o)
	if err != nil {
		return err
	}
	installer, err := gcpInstaller(ctx, o)
	if err != nil {
		return err
	}
	return installer.Uninstall(ctx, in, printReport())
}

// gcpInstallFlagSet adds the flags of an installation on Google Cloud.
func gcpInstallFlagSet(flags *flag.FlagSet, f *gcpInstallFlags) {
	flags.StringVar(&f.project, "project", "", "install --cloud gcp: ID of the project")
	flags.StringVar(&f.network, "network", "", "install --cloud gcp: the network, "+
		"projects/<project>/global/networks/<name>")
	flags.StringVar(&f.subnet, "subnet", "", "install --cloud gcp: the subnet, "+
		"projects/<project>/regions/<region>/subnetworks/<name>")
	flags.StringVar(&f.dnsDomain, "dns-domain", "", "install --cloud gcp: the delegated "+
		"domain of the names, such as gcp.example.com")
	flags.StringVar(&f.proxyRange, "proxy-subnet-range", "", "install --cloud gcp: the "+
		"range of the proxy-only subnet, when the network has none in the region")
	flags.StringVar(&f.access, "access", "", "install --cloud gcp: network, or tunnel for "+
		"the tunnel of the desktop app")
	flags.StringVar(&f.databaseTier, "database-tier", "", "install --cloud gcp: "+
		setup.DefaultDatabaseTier+" (test) or "+setup.ProductionDatabaseTier+" (production)")
	flags.StringVar(&f.denyGuard, "deny-guard", "", "install --cloud gcp: false to run "+
		"without the IAM deny policy of the guard")
}
