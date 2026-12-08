package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"strconv"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/setup"
)

// installFlags are the inputs of `clanker install --cloud aws`. An input that is not given
// takes its value from ~/.clanker/aws/<env>/home.tfvars, when that file exists.
type installFlags struct {
	network       string
	subnets       string
	routerGroup   string
	accessCIDRs   cidrFlags
	zoneID        string
	nanos         string
	modelKeyFile  string
	modelProvider string
	bedrockModels roleModels
	tags          tagFlags
	// t3Approvers is the number of people who must approve a change of tier T3, as text.
	t3Approvers string
	// databaseClass is the class of the database of the core, and backupDays the days of
	// its automatic backups, as text.
	databaseClass string
	backupDays    string
	// multiAZ is --multi-az as text: true, false, or empty to keep home.tfvars.
	multiAZ string
	// finalSnapshot says that uninstall takes a final snapshot of the database. snapshot is
	// the snapshot that restore-drill restores, or "" for the newest.
	finalSnapshot bool
	snapshot      string
	// portal chooses the sign-in with IAM Identity Center when no --profile is given.
	portal portalFlags
	// allowDowngrade confirms that the run may replace the core that runs with the core of
	// an older release.
	allowDowngrade bool
	// gcp are the inputs of an installation on Google Cloud.
	gcp gcpInstallFlags
}

// roleModels collects --bedrock-model ROLE=ID and --vertex-model ROLE=ID.
type roleModels map[string]string

func (m *roleModels) String() string { return fmt.Sprintf("%d models", len(*m)) }

func (m *roleModels) Set(text string) error {
	role, id, found := strings.Cut(text, "=")
	if !found || strings.TrimSpace(role) == "" || id == "" {
		return errors.New("give a model as ROLE=ID, for example " +
			"author=us.anthropic.claude-sonnet-5-5 or author=gemini-3.1-pro-preview")
	}
	if *m == nil {
		*m = roleModels{}
	}
	(*m)[role] = id
	return nil
}

// cidrFlags collects --access-cidr RANGE: IPv4 address ranges outside the VPC that the
// load balancer admits.
type cidrFlags []string

func (c *cidrFlags) String() string { return strings.Join(*c, ",") }

func (c *cidrFlags) Set(text string) error {
	parsed, err := netip.ParsePrefix(text)
	if err != nil || !parsed.Addr().Is4() || parsed.Masked() != parsed {
		return fmt.Errorf("give an IPv4 address range without host bits, such as 10.8.0.0/16, "+
			"not %q", text)
	}
	*c = append(*c, parsed.String())
	return nil
}

// tagFlags collects --tag KEY=VALUE. The values are never printed.
type tagFlags map[string]string

func (t *tagFlags) String() string { return fmt.Sprintf("%d tags", len(*t)) }

func (t *tagFlags) Set(text string) error {
	key, value, found := strings.Cut(text, "=")
	if !found || strings.TrimSpace(key) == "" || value == "" {
		return errors.New("give a tag as KEY=VALUE")
	}
	if *t == nil {
		*t = tagFlags{}
	}
	(*t)[key] = value
	return nil
}

// awsLayers runs `clanker bootstrap --cloud aws` and `clanker destroy --cloud aws` in this
// process for the installer.
type awsLayers struct {
	o options
}

func (l awsLayers) options(request setup.LayerRequest) options {
	o := l.o
	o.env, o.cloud, o.profile, o.region = request.Env, setup.TargetAWS, request.Profile,
		request.Region
	o.keys = request.Keys
	o.brokerPrincipal, o.parameterPath = request.BrokerPrincipal, request.ParameterPath
	o.kmsKey, o.dataDir, o.layerVariables = request.KMSKey, request.DataDir, request.Variables
	o.tofu = request.Tofu
	return o
}

func (l awsLayers) Bootstrap(ctx context.Context, request setup.LayerRequest) error {
	return bootstrapAWS(ctx, l.options(request), request.Log)
}

func (l awsLayers) Destroy(ctx context.Context, request setup.LayerRequest) error {
	return destroyAWS(ctx, l.options(request), request.Log)
}

// Source returns the files that bootstrapAWS and destroyAWS copy the layers from.
func (l awsLayers) Source() fs.FS { return l.o.source }

func installer(o options) *setup.Installer {
	return &setup.Installer{Layers: awsLayers{o: o}, Version: version,
		Release: o.release, SDK: setup.NewSDK(o.awsClients), Tofu: opentofu(o)}
}

// checkoutSource returns the checkout that the installer on AWS builds the images from:
// the checkout of --source, or for a development build the checkout that it runs in. A
// release build without --source deploys its own release and gets "".
func checkoutSource(o options) string {
	if o.sourceGiven || o.release == nil {
		return o.sourceDir
	}
	return ""
}

// installInput turns the flags into the input of the installer.
func installInput(o options) (setup.InstallInput, error) {
	if err := checkInstallTarget(o); err != nil {
		return setup.InstallInput{}, err
	}
	in := baseInstallInput(o)
	if err := modelInput(o.install, &in); err != nil {
		return setup.InstallInput{}, err
	}
	var err error
	if in.T3Approvers, err = t3ApproversFlag(o.install.t3Approvers); err != nil {
		return setup.InstallInput{}, err
	}
	if err := databaseInput(o.install, &in); err != nil {
		return setup.InstallInput{}, err
	}
	if o.install.modelKeyFile != "" {
		if in.ModelKey, err = readModelKeyFile(o.install.modelKeyFile); err != nil {
			return setup.InstallInput{}, err
		}
	}
	return in, nil
}

// baseInstallInput copies the flags that need no check into the input of the installer.
func baseInstallInput(o options) setup.InstallInput {
	in := setup.InstallInput{Env: o.env, Profile: o.profile, Region: o.region,
		Network: o.install.network, RouterGroup: o.install.routerGroup,
		ZoneID: o.install.zoneID, Nanos: o.install.nanos, Source: checkoutSource(o),
		Downgrade: o.install.allowDowngrade}
	if o.install.subnets != "" {
		in.Subnets = strings.Split(o.install.subnets, ",")
	}
	if o.install.tags != nil {
		in.Tags = o.install.tags
	}
	// No flag leaves the list nil, which keeps the ranges of home.tfvars.
	in.AccessCIDRs = o.install.accessCIDRs
	return in
}

// checkInstallTarget refuses the flags that name no target, no environment, or two sign-ins.
func checkInstallTarget(o options) error {
	if o.cloud != setup.TargetAWS {
		return fmt.Errorf("the installer sets up AWS and Google Cloud: "+
			"give --cloud aws or --cloud gcp, not %q", o.cloud)
	}
	if o.env == "local" {
		return errors.New("name the environment: --env NAME")
	}
	if o.profile != "" && o.install.portal != (portalFlags{}) {
		return errors.New("choose one sign-in: --profile NAME, or the " +
			"flags --sso-* of IAM Identity Center")
	}
	return nil
}

// databaseInput reads the flags of the database into the input of the installer.
func databaseInput(flags installFlags, in *setup.InstallInput) error {
	if flags.databaseClass != "" {
		if err := setup.CheckDatabaseClass(flags.databaseClass); err != nil {
			return fmt.Errorf("--database-class: %w", err)
		}
		in.DatabaseClass = flags.databaseClass
	}
	var err error
	if in.BackupDays, err = backupDaysFlag(flags.backupDays); err != nil {
		return err
	}
	in.NoFinalSnapshot = !flags.finalSnapshot
	if flags.multiAZ != "" {
		on, err := strconv.ParseBool(flags.multiAZ)
		if err != nil || (flags.multiAZ != "true" && flags.multiAZ != "false") {
			return fmt.Errorf("--multi-az %q is not valid: give true or "+
				"false", flags.multiAZ)
		}
		in.MultiAZ = &on
	}
	return nil
}

// readModelKeyFile reads an API key from a file and checks that the file holds the key alone.
func readModelKeyFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read the model key: %w", err)
	}
	key := strings.TrimSpace(string(data))
	if len(key) < 20 || strings.ContainsAny(key, " \t\r\n\"'") {
		return "", fmt.Errorf("%s does not hold an API key alone", path)
	}
	return key, nil
}

// t3ApproversFlag reads --t3-approvers. No value gives zero: the installer keeps the
// number of home.tfvars.
func t3ApproversFlag(text string) (int, error) {
	if text == "" {
		return 0, nil
	}
	number, err := strconv.Atoi(text)
	if err != nil || (number != 1 && number != 2) {
		return 0, fmt.Errorf("--t3-approvers %q is not valid: give 1 or 2, the number of "+
			"people who must approve a high-risk (T3) change", text)
	}
	return number, nil
}

// backupDaysFlag reads --backup-days. No value gives zero: the installer keeps the number of
// home.tfvars.
func backupDaysFlag(text string) (int, error) {
	if text == "" {
		return 0, nil
	}
	days, err := strconv.Atoi(text)
	if err == nil {
		err = setup.CheckBackupDays(days)
	}
	if err != nil {
		return 0, fmt.Errorf("--backup-days %q is not valid: give a whole number of days from 7 "+
			"to 35", text)
	}
	return days, nil
}

// modelInput reads the choice of the model. A --bedrock-model alone chooses Bedrock, and a
// key file alone chooses OpenRouter.
func modelInput(flags installFlags, in *setup.InstallInput) error {
	in.ModelProvider = flags.modelProvider
	if in.ModelProvider == "" && len(flags.bedrockModels) > 0 {
		in.ModelProvider = setup.ProviderBedrock
	}
	switch in.ModelProvider {
	case "", setup.ProviderOpenRouter:
		if len(flags.bedrockModels) > 0 {
			return errors.New("--bedrock-model is for --model-provider bedrock")
		}
	case setup.ProviderBedrock:
		if flags.modelKeyFile != "" {
			return errors.New("--model-key-file is for OpenRouter: the core calls Amazon " +
				"Bedrock with the role of its instance and needs no key")
		}
		in.BedrockModels = flags.bedrockModels
	default:
		return fmt.Errorf("--model-provider %q does not exist: use %s or %s",
			in.ModelProvider, setup.ProviderBedrock, setup.ProviderOpenRouter)
	}
	return nil
}

// printReport prints the progress of the installer.
func printReport() setup.Report {
	return setup.Report{Step: func(int, string) {}, Line: func(text string) {
		fmt.Println(text)
	}}
}

// signedInInput returns the input of install and uninstall with its sign-in, and the report
// that signs in again in this terminal when the sign-in ends during the run.
func signedInInput(ctx context.Context, o options) (setup.InstallInput, setup.Report, error) {
	in, err := installInput(o)
	if err != nil {
		return setup.InstallInput{}, setup.Report{}, err
	}
	report := printReport()
	if in.Profile != "" {
		report.SignIn = profileAgain(bufio.NewReader(os.Stdin), os.Stdout, in.Profile)
		return in, report, nil
	}
	t, err := newTerminal(o, os.Stdin, os.Stdout)
	if err != nil {
		return setup.InstallInput{}, setup.Report{}, err
	}
	if in.Keys, report.SignIn, err = signInForInstall(ctx, t); err != nil {
		return setup.InstallInput{}, setup.Report{}, err
	}
	return in, report, nil
}

// profileAgain asks the person to sign in again with the tool of the profile, and waits
// for Enter.
func profileAgain(in *bufio.Reader, out io.Writer, profile string) func(context.Context) error {
	return func(context.Context) error {
		fmt.Fprintf(out, "Sign in again with `aws sso login --profile %s`, or with the tool "+
			"that gives the profile its credentials, then press Enter.\n", profile)
		if _, err := in.ReadString('\n'); err != nil {
			return fmt.Errorf("no new sign-in of the profile %s: %w", profile, err)
		}
		return nil
	}
}

func runInstall(ctx context.Context, o options) error {
	if o.cloud == setup.TargetGCP {
		return runGCPInstall(ctx, o)
	}
	in, report, err := signedInInput(ctx, o)
	if err != nil {
		return err
	}
	_, err = installer(o).Install(ctx, in, report)
	return err
}

// runRestoreDrill restores a snapshot of the database into a new database, checks its audit
// chain and removes it again.
func runRestoreDrill(ctx context.Context, o options) error {
	in, report, err := signedInInput(ctx, o)
	if err != nil {
		return err
	}
	result, err := installer(o).RestoreDrill(ctx, in, o.install.snapshot, report)
	if err != nil {
		return err
	}
	fmt.Printf("The snapshot %s restores: its audit chain of %d events verifies, with the "+
		"head %s. The restored database %s is removed.\n", result.Snapshot, result.Events,
		result.HeadHash, result.Database)
	return nil
}

func runUninstall(ctx context.Context, o options) error {
	if o.cloud == setup.TargetGCP {
		return runGCPUninstall(ctx, o)
	}
	in, report, err := signedInInput(ctx, o)
	if err != nil {
		return err
	}
	return installer(o).Uninstall(ctx, in, report)
}
