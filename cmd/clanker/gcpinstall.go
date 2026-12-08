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
	// coreImage and coreImageInfo are the disk image of the core of a development build and
	// its description, from scripts/release/coreimage -cloud gcp -arch amd64.
	coreImage     string
	coreImageInfo string
	// runnerImage is the runner image of a development build, by its digest.
	runnerImage string
	// vertexModels are the Gemini models of some roles of the core, from --vertex-model.
	vertexModels roleModels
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
		NoFinalBackup: !o.install.finalSnapshot, VertexModels: flags.vertexModels}
	var err error
	if in.WithoutDenyGuard, err = withoutDenyGuard(flags.denyGuard); err != nil {
		return setup.GCPInstallInput{}, err
	}
	if flags.databaseTier != "" && flags.databaseTier != setup.DefaultDatabaseTier &&
		flags.databaseTier != setup.ProductionDatabaseTier {
		return setup.GCPInstallInput{}, fmt.Errorf("--database-tier %q is not valid: give %s "+
			"(test) or %s (production)", flags.databaseTier, setup.DefaultDatabaseTier,
			setup.ProductionDatabaseTier)
	}
	if in.T3Approvers, err = t3ApproversFlag(o.install.t3Approvers); err != nil {
		return setup.GCPInstallInput{}, err
	}
	if in.BackupDays, err = backupDaysFlag(o.install.backupDays); err != nil {
		return setup.GCPInstallInput{}, err
	}
	return in, nil
}

// withoutDenyGuard reads --deny-guard: false is the choice to run without the IAM deny
// policy of the guard, and empty or true keeps it.
func withoutDenyGuard(flag string) (bool, error) {
	switch flag {
	case "", "true":
		return false, nil
	case "false":
		return true, nil
	}
	return false, fmt.Errorf("--deny-guard %q is not valid: give false to run without the "+
		"IAM deny policy of the guard", flag)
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
	installer := gcpWizardInstaller(o)
	installer.Tokens, installer.APIs, installer.Tofu = tokens, google.Endpoints.APIs, opentofu(o)
	return &installer, nil
}

// gcpWizardInstaller is the installer on Google Cloud without its sign-in: the release of
// this binary, or the disk image of the core and the runner image of a development build,
// and the layers of this process. The wizard gives it the sign-in of the person.
func gcpWizardInstaller(o options) setup.GCPInstaller {
	return setup.GCPInstaller{Release: o.release, CoreImage: o.install.gcp.coreImage,
		CoreImageInfo: o.install.gcp.coreImageInfo, RunnerImage: o.install.gcp.runnerImage,
		Layers: gcpLayers{o: o}}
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
	flags.StringVar(&f.project, "project", "", "install, bootstrap and destroy --cloud gcp: "+
		"ID of the project")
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
	flags.StringVar(&f.denyGuard, "deny-guard", "", "install and bootstrap --cloud gcp: false "+
		"to run without the IAM deny policy of the guard")
	flags.StringVar(&f.coreImage, "core-image", "", "install --cloud gcp and setup, a "+
		"development build: the disk image of the core, from scripts/release/coreimage "+
		"-cloud gcp -arch amd64")
	flags.StringVar(&f.coreImageInfo, "core-image-info", "", "install --cloud gcp and "+
		"setup, a development build: the -info file of that disk image")
	flags.StringVar(&f.runnerImage, "runner-image", "", "install --cloud gcp and setup, a "+
		"development build: the runner image as REPOSITORY@sha256:DIGEST, an index with "+
		"linux/amd64 that its registry gives without a sign-in")
	flags.Var(&f.vertexModels, "vertex-model", "install --cloud gcp: the Gemini model of a "+
		"role, ROLE=ID; repeat it")
}
