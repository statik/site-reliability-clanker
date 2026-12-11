// Command clanker is the control plane of the Site Reliability Clanker prototype.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/statik/site-reliability-clanker/internal/bundle"
	"github.com/statik/site-reliability-clanker/internal/ownsettings"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/setup"
	"github.com/statik/site-reliability-clanker/internal/tofu"
)

// version is the release of this binary. `make release` sets it.
var version = "dev"

const usage = `clanker runs the Site Reliability Clanker control plane.

Usage:
  clanker setup                     open the first-run wizard in the browser. --region NAME
                                    is the default region of the sign-in on AWS
  clanker preflight                check that the required tools are installed
  clanker discover --profile NAME   survey an AWS account and propose where to install; it
                                    only reads. --region NAME surveys that region
  clanker bootstrap --cloud local   apply layer 00-bootstrap with your own credentials
  clanker bootstrap --cloud aws --env NAME --profile NAME --region NAME
          --broker-principal ARN --parameter-path PATH [--kms-key KEY]
                                    apply layer 00-bootstrap on AWS with the session of the
                                    profile, move its state into the bucket that it creates
                                    and print the setting CLANKER_AWS_BOOTSTRAP. With
                                    --kms-key it also writes the setting below PATH in
                                    Parameter Store
  clanker bootstrap --cloud gcp --env NAME --project ID --region NAME [--deny-guard=false]
                                    apply layer 00-bootstrap on Google Cloud with the
                                    sign-in that clanker gcp survey uses, move its state into
                                    the bucket ID-NAME-state that it creates, and add the
                                    setting CLANKER_GCP_BOOTSTRAP as a version of the secret
                                    clanker-NAME-CLANKER_GCP_BOOTSTRAP, which the home stack
                                    makes. clanker install --cloud gcp runs it too.
                                    --deny-guard=false makes no IAM deny policy for the
                                    agent identities
  clanker install --cloud aws --env NAME [--profile NAME]
                                    create the control plane on AWS and start it, as the
                                    wizard does: preflight, inputs with a test of the path
                                    from this machine into the VPC, home stack phase 1, a
                                    request to Keycloak through the load balancer, runner
                                    image, application images, image of the core,
                                    00-bootstrap, the parameters of the database (one
                                    restart when RDS needs it), phase 2 and the health
                                    check. A run after a failure goes on from the step that
                                    failed. The inputs that are not given come from
                                    ~/.clanker/aws/NAME/home.tfvars
  clanker install --cloud gcp --env NAME --project ID --region NAME --network PATH
          --subnet PATH --dns-domain DOMAIN [--proxy-subnet-range RANGE]
          [--access network|tunnel] [--deny-guard=false] [--database-tier TIER]
          [--vertex-model ROLE=ID]...
          [--core-image FILE --core-image-info FILE --runner-image REPOSITORY@DIGEST]
                                    create the control plane on Google Cloud. Phase 1 is the
                                    home stack (service accounts, Secret Manager, Cloud SQL
                                    through Private Service Connect, Artifact Registry, the
                                    internal load balancer with its certificate and the zone
                                    of DOMAIN, Cloud NAT, the firewall rules and Keycloak),
                                    then the 4 NS records to add in the parent zone of
                                    DOMAIN, a wait for the certificate and a request to
                                    Keycloak through the load balancer. Then one short call
                                    of each Gemini model of the core on the global endpoint
                                    of Vertex AI with the sign-in. --vertex-model ROLE=ID
                                    gives a role (triage, explainer, author, investigator,
                                    reviewer) another model; a role without one keeps the
                                    model of home.tfvars.json, or gemini-3.5-flash-lite for
                                    triage and gemini-3.1-pro-preview for the others. Then a
                                    copy of the runner image of the release into Artifact
                                    Registry (a development build gives it with
                                    --runner-image), the image of the core from the x86-64
                                    disk image of the release (a development build gives it
                                    with --core-image and --core-image-info), a backup of
                                    the database before an upgrade, phase 2 (the core in a
                                    managed instance group of one, whose serial port the run
                                    shows, and a Cloud Run job for each runner), a request
                                    to the dashboard through the load balancer (with
                                    --access tunnel through the IAP tunnel) and the removal
                                    of old images. Without the right to create the IAM deny
                                    policy of the guard it stops, unless --deny-guard=false.
                                    It signs in as clanker gcp survey does. The inputs that
                                    are not given come from
                                    ~/.clanker/gcp/NAME/home.tfvars.json
  clanker uninstall --cloud aws --env NAME [--profile NAME] [--final-snapshot=false]
                                    remove all that install created, in the order of the
                                    teardown, and check that nothing is left. It first takes
                                    a final snapshot of the database, which RDS keeps until
                                    you delete it (0.095 USD per GiB each month), unless
                                    --final-snapshot=false; then it turns off the deletion
                                    protection of the database
  clanker uninstall --cloud gcp --env NAME [--final-snapshot=false]
                                    remove all that install --cloud gcp created: turn off the
                                    deletion protection of the database, destroy the home
                                    stack through its guard, record the final backup that
                                    Cloud SQL keeps for 30 days (none with
                                    --final-snapshot=false), print the NS records to delete in
                                    the parent zone, and check with Cloud Asset Inventory and
                                    lists of the types without labels that nothing is left
  clanker restore-drill --cloud aws --env NAME [--profile NAME] [--snapshot ID]
                                    prove that a snapshot of the database restores: restore
                                    it into a new database next to the one that runs (10 to
                                    30 minutes), connect to it read-only from this machine,
                                    check its audit chain, and delete it again. Without
                                    --snapshot it takes the newest snapshot. It changes
                                    nothing of the control plane
  clanker password --env NAME [--user admin|approver]
                                    print the password of a user of Keycloak of the
                                    environment on AWS, and nothing else. It needs no AWS
                                    sign-in. On macOS, add | pbcopy to copy it
  clanker password --pack NAME [--input KEY] [--data DIR | --cloud aws --env NAME]
                                    print a generated input of a pack, such as the password
                                    of the user admin of Posit Connect (--pack connect), and
                                    nothing else. The core makes it from the signing key of
                                    the broker: broker.key of the data directory, or the
                                    state of the home stack on AWS
  clanker up                        start the control plane and the dashboard. With
                                    --exit-delay DURATION, such as 2m, a start that fails
                                    prints its error and waits that long before it stops,
                                    so that the console of a cloud instance keeps the error.
                                    On AWS, --instance-settings reads --env, the region and
                                    the path of the settings in Parameter Store from the
                                    user data of the instance, which the home stack writes.
                                    With --cloud gcp the core on Compute Engine reads its
                                    project and zone from the metadata server, checks DNS,
                                    and reads the secrets clanker-<env>-<NAME> of Secret
                                    Manager as its settings, with the token of the
                                    instance. <env> is --env or the instance attribute
                                    clanker-env. When a read fails it stands by with the
                                    reason; when it works it stops, because the runner
                                    launcher and the state backend of Google Cloud are not
                                    built yet
  clanker destroy --env local       destroy every layer of an environment
  clanker destroy --cloud aws --env NAME --profile NAME --region NAME --broker-principal ARN
                                    check the state of each layer of an AWS environment,
                                    destroy each layer with resources from 50-app down, then
                                    move 00-bootstrap out of its bucket and destroy it. An
                                    input that neither terraform.tfvars nor the command gives,
                                    such as image_registry of 10-network, comes from TF_VAR_*
  clanker destroy --cloud gcp --env NAME --project ID --region NAME
                                    check the state of each layer of a Google Cloud
                                    environment, destroy each layer with resources from 50-app
                                    down, then move 00-bootstrap out of its bucket, destroy it
                                    and destroy the versions of the secret
                                    clanker-NAME-CLANKER_GCP_BOOTSTRAP. It destroys nothing
                                    while 20-cluster or a layer above it has resources
  clanker reset                     destroy the local environment and remove its history
                                    and its saved setup; the next start begins again
  clanker sink                      run the local webhook sink alone
  clanker login --server URL        sign this machine in to a control plane, for git and scripts
  clanker token --server URL        print the token of this machine, for a script
  clanker gcp login [--no-browser]  sign in to Google Cloud in the browser, with no gcloud.
                                    It needs the OAuth client of S.R.C. in
                                    ~/.clanker/gcp/oauth-client.json. The refresh token goes
                                    into the macOS keychain, or into
                                    ~/.clanker/gcp/token.json on another system
  clanker gcp whoami                print the person of the Google Cloud sign-in and when
                                    its access token ends, never a token
  clanker gcp logout                revoke the Google Cloud sign-in at Google and remove it
                                    from this machine
  clanker gcp import-image --project ID --bucket NAME --image NAME --env NAME --asset FILE
          --info FILE               make an image of the core on Compute Engine from the
                                    disk image of scripts/release/coreimage -cloud gcp: check
                                    its SHA-256 against the JSON file of -info, upload it to
                                    the bucket, make the ARM64 image with the label
                                    clanker_env and delete the uploaded object. It needs no
                                    gcloud. It signs in with GOOGLE_OAUTH_ACCESS_TOKEN when
                                    it is set, else with the sign-in of clanker gcp login,
                                    else with the application-default credentials of gcloud
  clanker gcp survey --project ID [--region NAME] [--check-model] [--json]
                                    read a Google Cloud project with the sign-in and report
                                    what the home stack needs: your permissions, whether you
                                    can create the IAM deny policy of the guard, the
                                    organization policies that block a part of the plan, the
                                    APIs that are not enabled, the Arm machines and the CPU
                                    quota of the region (default us-central1). It changes
                                    nothing. --check-model calls Gemini on Vertex AI once,
                                    with a short answer. It signs in as import-image does:
                                    GOOGLE_OAUTH_ACCESS_TOKEN, else the sign-in of clanker
                                    gcp login, else the application-default credentials of
                                    gcloud, which need no OAuth client of S.R.C.
  clanker gcp audit names|roles|troubleshoot|setup|teardown --project ID ...
                                    check platform/stacks/gcp/permissions.yaml against a
                                    project with IAM and Policy Troubleshooter, which need
                                    no billing: the permission names, the predefined roles,
                                    and whether a principal has the permissions of its
                                    layer. setup --yes-create and teardown --yes-delete make
                                    and remove the agent identities for that check; nothing
                                    else changes the project. See clanker gcp audit
  clanker tunnel --cloud gcp --project ID --zone ZONE --group NAME --dashboard HOST
          --keycloak HOST [--relay-port 8443]
                                    reach a control plane on Google Cloud with no private
                                    path into its network: find the running instance of the
                                    core (the instance NAME, or an instance of the managed
                                    instance group NAME), open an IAP TCP tunnel to its relay
                                    port, and serve an HTTP CONNECT proxy on a random port of
                                    127.0.0.1 that tunnels only to the two host names on 443.
                                    The macOS app starts it and shows the dashboard through
                                    it. It signs in as import-image does
  clanker eks token --cluster NAME --region NAME
                                    print the token of an EKS cluster as an ExecCredential,
                                    signed with the AWS credentials of the environment: the
                                    exec plugin of the layers on AWS and of kubeconfigs
  clanker eks remove-gp2 --cluster NAME --region NAME --server URL --ca-data BASE64
                                    delete the StorageClass gp2 that EKS makes, unless a
                                    volume or a claim names it: a step of 30-data on AWS
  clanker host run --region NAME --env NAME --pack NAME --step NAME --timeout SECONDS
                                    run a step of the deploy document of a host pack on its
                                    host with Run Command, print its output and fail when it
                                    fails: the local-exec command of 50-app on AWS.
                                    --document-version N pins the version of the document
  clanker claim release --namespace NAME --claim NAME
                                    delete the pods that still mount a claim, with their
                                    controllers, and wait until none does: the step that
                                    40-platform runs before it destroys the claim of a pack
  clanker pack validate DIR         check the application pack in a directory
  clanker pack import URL --tag TAG copy a version of a pack from a git repository to the
                                    data directory; --dir NAME is its directory there
  clanker model status              print the language model that a running control plane
                                    uses, and the state of the local inference
  clanker model start               start the local inference of a running control plane
  clanker model stop                stop the local inference of a running control plane

Common flags:
  --data DIR     data directory of the control plane (default .clanker in a checkout,
                 ~/.clanker for a released binary)
  --source DIR   checkout of this repository (default . in a checkout; a released binary
                 carries the files and needs no checkout)
  --pack DIR     application pack of setup and up (default: the pack that comes with the
                 control plane)

Flags of bootstrap and destroy on AWS:
  --profile NAME          AWS profile whose session runs OpenTofu
  --region NAME           region of the environment
  --broker-principal ARN  IAM role that the control plane runs as, from its home stack
  --parameter-path PATH   Parameter Store path of the settings of the control plane, below
                          /src, for example /src/prod. No agent role can read below /src
  --kms-key KEY           KMS key of those settings: bootstrap writes CLANKER_AWS_BOOTSTRAP
                          with it

Sign-in of install and uninstall on AWS:
  --profile NAME          a profile of the AWS configuration, such as one of Granted or of
                          aws configure sso. Without it, the installer uses the AWS keys of
                          the environment, or signs in with IAM Identity Center in this
                          terminal: it prints the page of the access portal and a code,
                          opens the page and waits for the approval. The sign-in stays in
                          memory, and a sign-in that ends during the run asks for a new one
  --sso-start-url URL     the access portal, such as https://example.awsapps.com/start
                          (default: the one portal that ~/.aws/config names)
  --sso-region NAME       the region of IAM Identity Center of the portal
  --sso-account ID, --sso-role NAME
                          the account and the role (default: the only one, or a question)

Flags of install on AWS (each one replaces the value of home.tfvars):
  --source DIR            checkout of this repository, for development: the runner, the
                          core and the application images are built from it with Docker.
                          Without it, a released binary deploys its own release; a
                          development build needs it, or runs in a checkout
  --region NAME           region of the environment
  --vpc ID, --subnets ID,ID
                          the VPC, which can be one that another account shares, and two
                          private subnets or more in two zones with outbound access
                          (clanker discover proposes them). The load balancer admits the
                          address ranges of the VPC
  --access-cidr RANGE     an IPv4 address range outside the VPC that the load balancer
                          admits too, such as the range of a VPN; repeat it
  --router-sg ID          optional: the security group of a router in the VPC, such as a
                          Tailscale subnet router, that the load balancer admits too
  --zone-id ID            a public Route 53 zone that its parent zone delegates
  --tag KEY=VALUE         a tag that the organization requires; repeat it. The values are
                          never printed
  --nanos VERSION         Nanos release of the kernel of the core (default: the kernel of
                          the release). Another release is for development: the installer
                          then makes the image of the core with ops
  --model-provider NAME   bedrock: the core calls Amazon Bedrock in the account with the
                          role of its instance, and needs no key. openrouter: the core
                          uses the key of --model-key-file. The installer calls each Bedrock
                          model once with the profile before it creates anything. Without a
                          choice, the choice of home.tfvars stays
  --bedrock-model ROLE=ID the inference profile of one role (triage, explainer, author,
                          investigator, reviewer); repeat it. A role without one keeps its
                          profile of home.tfvars, or us.anthropic.claude-haiku-5-5 for triage
                          and explainer and us.anthropic.claude-sonnet-5-5 for the others
  --model-key-file PATH   file with the OpenRouter API key of the core
  --t3-approvers N        the number of people who must approve a high-risk (T3) change:
                          1 or 2 (default 1). The core writes it into its runbooks
                          repository at its first start; after that start the repository
                          rules, and a new value changes nothing
  --database-class CLASS  the class of the database: db.t4g.micro for a test environment
                          (default), or db.t4g.small for production. RDS changes the class
                          in place, and the database is away for a few minutes
  --backup-days N         the days of the automatic backups of the database, 7 to 35 (default
                          7). The database can go back to any second of them
  --multi-az true|false   a standby database in a second zone, which takes over when the
                          database or its zone fails (default false). It about doubles the
                          price of the database; RDS adds or removes it without a restart
  --allow-downgrade       replace the core that runs with the core of an older release.
                          Without it the installer refuses such a run: the database keeps
                          what the newer core wrote
`

// options are the settings shared by the commands.
type options struct {
	// dataDir and sourceDir are empty for the core on a cloud, which uses no directory.
	// sourceGiven says that --source named the checkout.
	dataDir     string
	sourceDir   string
	sourceGiven bool
	// release is the manifest of the release of this binary for `install` and `setup`, or
	// nil for a development build.
	release *release.Manifest
	// source holds the files of this repository: a checkout, or the files that a released
	// binary carries.
	source   fs.FS
	addr     string
	sinkAddr string
	env      string
	cloud    string
	demo     bool
	// exitDelay is how long `up` waits after a failed start before it stops (see holdError).
	exitDelay time.Duration
	// instanceSettings makes `up` on AWS read env, the region and the path of the settings
	// from the user data of its instance (see readInstanceSettings).
	instanceSettings bool
	// packDirs are the directories of --pack: in the source files, or on this machine. They
	// name the packs that a new environment starts with, in their order; with none, it
	// starts with the one pack in the directory apps of the source files. catalog holds the
	// packs that this start can install (docs/PACKS.md C.1), starting the names of the packs
	// that a new environment starts with, and app the first of them.
	packDirs packFlags
	catalog  []catalogPack
	starting []string
	app      pack.Pack
	// operator is the name of the person who ran the wizard for the local target, and
	// t3Approvers the number of approvers of tier T3 that the person chose there.
	operator    string
	t3Approvers string
	setupAddr   string
	noBrowser   bool
	// inApp says that the macOS app started the wizard and shows it in its own window.
	inApp bool
	// profile and region are the AWS profile and the region of `clanker discover`, and
	// of bootstrap and destroy on AWS.
	profile string
	region  string
	// keys replaces profile for the installer when the person signed in with IAM Identity
	// Center, or with the keys of the environment.
	keys setup.Keys
	// awsClients makes the clients of the AWS SDK of bootstrap and destroy on AWS. Nil means
	// the real ones; tests replace them.
	awsClients setup.Clients
	// brokerPrincipal, parameterPath and kmsKey come from the home stack of the control
	// plane on AWS. Bootstrap and destroy on AWS use them.
	brokerPrincipal string
	parameterPath   string
	kmsKey          string
	// layerVariables are inputs of the layers on AWS that the installer gives a destroy,
	// as TF_VAR_<name>: the values of CLANKER_AWS_LAYER_VARIABLES.
	layerVariables map[string]string
	// tofu is the OpenTofu that the installer chose for the layers on AWS. Empty: the
	// command chooses it as the installer does.
	tofu    tofu.Program
	install installFlags
	// fakeAWS is for the checks only: the core on AWS calls the stand-in at
	// CLANKER_TEST_AWS_ENDPOINT. aws makes the clients of AWS for `up`.
	fakeAWS bool
	aws     awsAPIs
	// gcp is the metadata server and the Google APIs of the core on Google Cloud. The core
	// sets it when it starts the control plane there (gcpStandby).
	gcp gcpAPIs
}

func parse(command string, args []string) (options, error) {
	var o options
	flags := flag.NewFlagSet("clanker", flag.ContinueOnError)
	flags.StringVar(&o.dataDir, "data", "", "data directory")
	flags.StringVar(&o.sourceDir, "source", "", "checkout of this repository")
	flags.StringVar(&o.setupAddr, "setup-addr", "127.0.0.1:7069", "listen address of the wizard")
	flags.BoolVar(&o.noBrowser, "no-browser", false, "do not open the wizard in the browser")
	flags.BoolVar(&o.inApp, "app", false, "the macOS app shows the wizard: open no browser, "+
		"and stop when the app is gone")
	flags.StringVar(&o.addr, "addr", "127.0.0.1:7070", "listen address of the control plane")
	flags.StringVar(&o.sinkAddr, "sink-addr", "127.0.0.1:7071", "listen address of the sink")
	flags.StringVar(&o.env, "env", "local", "environment name")
	flags.Var(&o.packDirs, "pack", "directory of an application pack that a new "+
		"environment starts with, in the source files or on this machine; repeat it for "+
		"several packs (default: the one pack in apps)")
	flags.StringVar(&o.cloud, "cloud", "local", "cloud of the environment")
	flags.BoolVar(&o.demo, "demo", true, "demo mode: simulator, local mail and webhook sink")
	flags.DurationVar(&o.exitDelay, "exit-delay", 0, "up: after a failed start, wait this "+
		"long before the control plane stops, so that the console keeps the error")
	flags.BoolVar(&o.instanceSettings, "instance-settings", false, "up on AWS: read the "+
		"environment, the region and the path of the settings from the user data of the "+
		"EC2 instance")
	flags.StringVar(&o.profile, "profile", "", "AWS profile of the account")
	flags.StringVar(&o.region, "region", "", "AWS region (discover: default the most used one)")
	flags.StringVar(&o.brokerPrincipal, "broker-principal", "", "ARN of the IAM role that the "+
		"control plane runs as")
	flags.StringVar(&o.parameterPath, "parameter-path", "", "Parameter Store path of the "+
		"settings of the control plane")
	flags.StringVar(&o.kmsKey, "kms-key", "", "KMS key of the settings of the control plane")
	flags.StringVar(&o.install.network, "vpc", "", "install: ID of the VPC")
	flags.StringVar(&o.install.subnets, "subnets", "", "install: private subnets, with commas")
	flags.StringVar(&o.install.routerGroup, "router-sg", "", "install: optional security "+
		"group of a router in the VPC")
	flags.Var(&o.install.accessCIDRs, "access-cidr", "install: an IPv4 address range outside "+
		"the VPC that the load balancer admits; repeat it")
	flags.StringVar(&o.install.zoneID, "zone-id", "", "install: ID of a public Route 53 zone")
	flags.Var(&o.install.tags, "tag", "install: a required tag, KEY=VALUE; repeat it")
	flags.StringVar(&o.install.nanos, "nanos", "", "install: release of the Nanos kernel "+
		"(default "+setup.DefaultNanos+")")
	flags.StringVar(&o.install.modelKeyFile, "model-key-file", "", "install: file that "+
		"holds the OpenRouter API key")
	flags.StringVar(&o.install.modelProvider, "model-provider", "", "install: bedrock or "+
		"openrouter")
	flags.Var(&o.install.bedrockModels, "bedrock-model", "install: the inference profile "+
		"of a role, ROLE=ID; repeat it")
	flags.BoolVar(&o.install.allowDowngrade, "allow-downgrade", false, "install: replace the "+
		"core that runs with the core of this older release")
	flags.StringVar(&o.install.t3Approvers, "t3-approvers", "", "install: 1 or 2 people "+
		"approve a high-risk (T3) change")
	flags.StringVar(&o.install.databaseClass, "database-class", "", "install: the class of "+
		"the database, db.t4g.micro (test) or db.t4g.small (production)")
	flags.StringVar(&o.install.backupDays, "backup-days", "", "install: the days of the "+
		"automatic backups of the database, 7 to 35")
	flags.StringVar(&o.install.multiAZ, "multi-az", "", "install: true for a standby "+
		"database in a second zone, false for one zone")
	flags.BoolVar(&o.install.finalSnapshot, "final-snapshot", true, "uninstall: keep a "+
		"final snapshot of the database")
	gcpInstallFlagSet(flags, &o.install.gcp)
	flags.StringVar(&o.install.snapshot, "snapshot", "", "restore-drill: the snapshot of "+
		"the database to restore (default: the newest)")
	flags.StringVar(&o.install.portal.startURL, "sso-start-url", "", "install without "+
		"--profile: start URL of the AWS access portal of IAM Identity Center")
	flags.StringVar(&o.install.portal.region, "sso-region", "", "install without --profile: "+
		"region of IAM Identity Center")
	flags.StringVar(&o.install.portal.account, "sso-account", "", "install without "+
		"--profile: ID of the account")
	flags.StringVar(&o.install.portal.role, "sso-role", "", "install without --profile: "+
		"name of the role")
	flags.BoolVar(&o.fakeAWS, "fake-aws", false, "for the checks only: send the AWS calls of "+
		"the core to the stand-in at "+testEndpointEnv)
	if err := flags.Parse(args); err != nil {
		return options{}, err
	}
	o.sourceGiven = o.sourceDir != ""
	if command == "install" || command == "setup" {
		var err error
		if o.release, err = release.ForProgram(version); err != nil {
			return options{}, err
		}
	}
	// The options come back with an error too, so that `up` still has its exit delay.
	return o, locateFiles(command, &o)
}

// locateFiles fills in the directories, the source files and the application pack.
func locateFiles(command string, o *options) error {
	locator := locate
	if command == "up" && o.cloud != "local" {
		locator = locateCore
	}
	if err := locator(o); err != nil {
		return err
	}
	if _, err := fs.Stat(o.source, "platform/CONTRACT.md"); err != nil {
		return fmt.Errorf("the files of this repository are not at %q: run clanker "+
			"from the repository root or set --source", o.sourceDir)
	}
	return locatePacks(o)
}

// locateCore fills in the source files of the core on a cloud. That core has no disk to
// write on: a released binary reads the files that it carries from memory, and there is no
// data directory.
func locateCore(o *options) error {
	if o.dataDir != "" {
		return fmt.Errorf("the control plane on %s keeps no file: remove --data", o.cloud)
	}
	if o.sourceDir == "" && bundle.Present() {
		var err error
		o.source, err = bundle.FS()
		return err
	}
	return locateCheckout(o)
}

// locateCheckout fills in the source directory from --source or the current directory.
func locateCheckout(o *options) error {
	if o.sourceDir == "" {
		o.sourceDir = "."
	}
	var err error
	if o.sourceDir, err = filepath.Abs(o.sourceDir); err != nil {
		return fmt.Errorf("resolve source directory: %w", err)
	}
	o.source = os.DirFS(o.sourceDir)
	return nil
}

// locate fills in the data directory and the source directory. A released binary carries
// the source files: it unpacks them into the data directory and needs no checkout.
func locate(o *options) error {
	bundled := o.sourceDir == "" && bundle.Present()
	if o.dataDir == "" {
		o.dataDir = ".clanker"
		if bundled {
			home, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("find the home directory for the data directory: %w; "+
					"set --data", err)
			}
			o.dataDir = filepath.Join(home, ".clanker")
		}
	}
	var err error
	if o.dataDir, err = filepath.Abs(o.dataDir); err != nil {
		return fmt.Errorf("resolve data directory: %w", err)
	}
	if bundled {
		if err := os.MkdirAll(o.dataDir, 0o755); err != nil {
			return fmt.Errorf("create data directory %s: %w", o.dataDir, err)
		}
		if o.sourceDir, err = bundle.Extract(o.dataDir); err != nil {
			return err
		}
		o.source = os.DirFS(o.sourceDir)
		return nil
	}
	return locateCheckout(o)
}

// loadDotEnv reads KEY=VALUE lines from .env in the source directory. A variable that is
// already set in the environment wins.
func loadDotEnv(dir string) error { return loadEnvFile(filepath.Join(dir, ".env")) }

// loadEnvFiles reads .env of the source directory and secrets.env of the data directory.
// The core on a cloud has neither directory.
func loadEnvFiles(o options) error {
	if o.sourceDir != "" {
		if err := loadDotEnv(o.sourceDir); err != nil {
			return err
		}
	}
	if o.dataDir == "" {
		return nil
	}
	return loadEnvFile(filepath.Join(o.dataDir, ownsettings.FileName))
}

// loadEnvFile sets each setting of a file that the environment does not set.
func loadEnvFile(path string) error {
	values, err := readEnvFile(path)
	if err != nil {
		return err
	}
	for key, value := range values {
		if os.Getenv(key) != "" {
			continue
		}
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("set %s from %s: %w", key, path, err)
		}
	}
	return nil
}

// readEnvFile reads the lines KEY=VALUE of a file; the first line of a key counts. It
// leaves out comments, empty values and the placeholder of a setting that the core writes.
// A file that does not exist has no settings.
func readEnvFile(path string) (map[string]string, error) {
	values := map[string]string{}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return values, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		key, value, ok := envLine(scanner.Text())
		if _, seen := values[key]; ok && !seen {
			values[key] = value
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return values, nil
}

// envLine reads a line KEY=VALUE. ok is false for a comment, an empty value and the
// placeholder of a setting that the core writes.
func envLine(line string) (key, value string, ok bool) {
	line = strings.TrimSpace(line)
	key, value, found := strings.Cut(line, "=")
	if !found || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	key, value = strings.TrimSpace(key), strings.Trim(strings.TrimSpace(value), `"'`)
	return key, value, value != "" && !ownsettings.NotSet(key, value)
}

// preflight checks the tools of a target before anything starts, so that a first run
// fails with one clear list and not in the middle of a job. On AWS and Google Cloud a
// release build brings its OpenTofu.
func preflight(o options, target string) error {
	checks, err := setup.Checks(target)
	if err != nil {
		return err
	}
	if target == setup.TargetAWS || target == setup.TargetGCP {
		checks = append(checks, setup.TofuCheck(opentofu(o)))
	}
	lines := []string{}
	for _, c := range checks {
		if !c.OK {
			lines = append(lines, fmt.Sprintf("  %s (%s): %s. %s", c.Name, c.Why, c.Detail, c.Fix))
		}
	}
	if len(lines) > 0 {
		return fmt.Errorf("this machine is not ready for the %s target:\n%s", target,
			strings.Join(lines, "\n"))
	}
	return nil
}

// signalContext returns a context that ends on an interrupt or a terminate signal.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// contextCommands are the commands that talk to a control plane somewhere else, or read a pack,
// and that stop on an interrupt. They need no checkout. A runner needs no checkout and no
// database either: it gets its job from the core.
func contextCommands() map[string]func(ctx context.Context, args []string) error {
	return map[string]func(ctx context.Context, args []string) error{
		"runner": runRunner,
		"model": func(ctx context.Context, args []string) error {
			return runModel(ctx, args, os.Stdout)
		},
		"pack": func(ctx context.Context, args []string) error {
			return runPack(ctx, args, os.Stdout)
		},
		"login": runLogin,
		"eks": func(ctx context.Context, args []string) error {
			return runEKS(ctx, args, os.Stdout)
		},
		"gcp": gcpMain,
		"tunnel": func(ctx context.Context, args []string) error {
			return runTunnel(ctx, args, defaultTunnelEnv())
		},
		"host": func(ctx context.Context, args []string) error {
			return runHost(ctx, args, os.Stdout, newHostAPIs)
		},
		"claim": func(ctx context.Context, args []string) error {
			return runClaim(ctx, args, os.Stdout)
		},
	}
}

// plainCommands are the commands that need no checkout and no signal context.
func plainCommands() map[string]func(args []string) error {
	return map[string]func(args []string) error{
		"token": runToken,
		"password": func(args []string) error {
			return runPassword(args, os.Stdout)
		},
		"git-credential": runGitCredential,
		"up":             runUp,
	}
}

// runStandalone runs a command that needs no checkout. The boolean is false when the command is
// not one of them.
func runStandalone(command string, args []string) (bool, error) {
	if fn, ok := contextCommands()[command]; ok {
		ctx, stop := signalContext()
		defer stop()
		return true, fn(ctx, args)
	}
	if fn, ok := plainCommands()[command]; ok {
		return true, fn(args)
	}
	return false, nil
}

// preflightFor checks the machine for a cloud target before the command that needs it runs.
func preflightFor(o options) error {
	if o.cloud == setup.TargetLocal || o.cloud == setup.TargetAWS || o.cloud == setup.TargetGCP {
		return preflight(o, o.cloud)
	}
	return nil
}

// preflightCloud checks the machine for a remote cloud target before the command runs.
func preflightCloud(o options) error {
	if o.cloud == setup.TargetAWS || o.cloud == setup.TargetGCP {
		return preflight(o, o.cloud)
	}
	return nil
}

func run() error {
	args := os.Args[1:]
	if len(args) == 0 {
		if !bundle.Present() {
			fmt.Print(usage)
			return nil
		}
		// A released binary that is started with no command opens the wizard.
		args = []string{"setup"}
	}
	command := args[0]
	if done := printInfo(command); done {
		return nil
	}
	if done, err := runStandalone(command, args[1:]); done {
		return err
	}
	o, err := parse(command, args[1:])
	if err != nil {
		return err
	}
	if err := loadEnvFiles(o); err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	return runWithOptions(ctx, command, o)
}

// printInfo prints the usage or the version when the command asks for it. The result is true
// when it printed.
func printInfo(command string) bool {
	switch command {
	case "help", "--help", "-h":
		fmt.Print(usage)
		return true
	case "version", "--version":
		fmt.Println(version)
		return true
	}
	return false
}

// optionCommands are the commands that run on the shared options and need no step before.
func optionCommands() map[string]func(ctx context.Context, o options) error {
	return map[string]func(ctx context.Context, o options) error{
		"setup":         runSetup,
		"discover":      runDiscover,
		"install":       runInstall,
		"uninstall":     runUninstall,
		"restore-drill": runRestoreDrill,
		"reset": func(ctx context.Context, o options) error {
			return newResetter(os.Stdout).run(ctx, o)
		},
		"sink": func(ctx context.Context, o options) error {
			return runSink(ctx, o.sinkAddr)
		},
		"preflight": func(_ context.Context, o options) error {
			if err := preflight(o, setup.TargetLocal); err != nil {
				return err
			}
			fmt.Println("All required tools are present and Docker answers.")
			return nil
		},
		"bootstrap": func(ctx context.Context, o options) error {
			if err := preflightFor(o); err != nil {
				return err
			}
			return bootstrap(ctx, o)
		},
		"destroy": func(ctx context.Context, o options) error {
			if err := preflightCloud(o); err != nil {
				return err
			}
			return destroy(ctx, o)
		},
	}
}

// runWithOptions runs a command that reads the shared options.
func runWithOptions(ctx context.Context, command string, o options) error {
	fn, ok := optionCommands()[command]
	if !ok {
		return fmt.Errorf("command %q does not exist\n\n%s", command, usage)
	}
	return fn(ctx, o)
}

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err := run(); err != nil {
		var printed printedError
		if !errors.As(err, &printed) {
			fmt.Fprintln(os.Stderr, "clanker:", err)
		}
		os.Exit(1)
	}
}
