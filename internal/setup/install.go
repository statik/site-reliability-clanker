package setup

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/tofu"
)

// DefaultNanos is the Nanos release whose kernel the image of the core boots: the kernel of
// the disk image of a release, and the default of a build from a checkout.
const DefaultNanos = release.Nanos

// releaseNanos returns the kernel of the disk image of a release, or DefaultNanos for a
// development build. Another kernel makes the image with ops.
func releaseNanos(manifest *release.Manifest) string {
	if manifest == nil {
		return DefaultNanos
	}
	return manifest.CoreImage.Nanos
}

// InstallSteps are the steps of the installation, in order. The wizard lists them.
var InstallSteps = []string{
	"Check this machine and the AWS session",
	"Check the inputs",
	"Create the home of the control plane (phase 1)",
	"Reach Keycloak through the load balancer",
	"Put the runner image into the account",
	"Put the images of the application into the account",
	"Make the machine image of the core",
	"Apply layer 00-bootstrap",
	"Take a snapshot of the database before the upgrade",
	"Apply the parameters of the database",
	"Start the control plane (phase 2)",
	"Check the dashboard through the load balancer",
	"Remove the old machine images of the core",
}

// LayerRequest names an environment on AWS for the commands of its layers.
type LayerRequest struct {
	Env string
	// Profile is the profile of the sign-in, or empty for a sign-in with Keys.
	Profile string
	Keys    Keys
	Region  string
	// BrokerPrincipal, ParameterPath and KMSKey come from the outputs of the home stack.
	BrokerPrincipal string
	ParameterPath   string
	KMSKey          string
	// DataDir holds the copies of the layers and the local state of 00-bootstrap.
	DataDir string
	// Variables go to each layer as TF_VAR_<name>, as the core gives them from
	// CLANKER_AWS_LAYER_VARIABLES. A list or a map is JSON.
	Variables map[string]string
	// Tofu is the OpenTofu that the installer chose for the run, with its plugin cache.
	Tofu tofu.Program
	Log  io.Writer
}

// Layers applies and destroys the layers of an environment on AWS with the sign-in of the
// installer: `clanker bootstrap --cloud aws` and `clanker destroy --cloud aws`.
type Layers interface {
	Bootstrap(ctx context.Context, request LayerRequest) error
	Destroy(ctx context.Context, request LayerRequest) error
	// Source returns the files of the repository whose layers Bootstrap and Destroy apply:
	// a checkout, or the files that this binary carries.
	Source() fs.FS
}

// Installer creates and removes the home of the control plane on AWS. The wizard and
// `clanker install --cloud aws` run the same steps.
type Installer struct {
	// SDK makes the clients of the AWS SDK. Without it, the installer cannot check the
	// sign-in.
	SDK *SDK
	// Layers applies 00-bootstrap and destroys the layers.
	Layers Layers
	// Tofu chooses the OpenTofu of each run: the pinned release in a release build, the
	// one on PATH in a development build. Its LookPath defaults to the LookPath of this
	// package.
	Tofu tofu.Finder
	// Root holds a directory for each environment. Empty means ~/.clanker/aws.
	Root string
	// Version is the release of this binary, or "dev".
	Version string
	// Release is the manifest of the release of this binary, or nil for a development
	// build. A run without a checkout deploys this release: it copies the images of the
	// manifest by their digests and makes the machine image of the core from the release
	// asset that the manifest pins.
	Release *release.Manifest
	// Files are the files that this binary carries, with the application pack of the
	// release. Nil means the bundle of the binary.
	Files fs.FS
	// Downloads is the address below which each release has its assets. Empty means the
	// releases of the repository on GitHub.
	Downloads string
	// HTTP checks Keycloak and the dashboard. Nil means a client with a timeout.
	HTTP *http.Client
	// Dial opens the connections of the reachability probe. Nil means a real dial.
	Dial Dialer
	// Resolve finds the addresses of a name. Nil means the resolver of this machine.
	Resolve func(ctx context.Context, host string) ([]string, error)
	// Wait is the pause between two checks. Zero means 10 seconds.
	Wait time.Duration
	// Watch is the pause between two looks at the core while phase 2 runs. Zero means 15
	// seconds.
	Watch time.Duration
}

// InstallInput is what the person chooses: in the wizard or with the flags of the command.
// An empty field takes the value of home.tfvars, when the file has one.
type InstallInput struct {
	Env string
	// Profile is the profile of the AWS configuration that the installer works with. Keys
	// replaces it for a sign-in in the wizard or the terminal.
	Profile string
	Keys    Keys
	Region  string
	// Network and Subnets are the VPC and its private subnets. RouterGroup is the security
	// group of a router in the VPC, which the load balancer admits, or "". AccessCIDRs are
	// address ranges outside the VPC that the load balancer admits: nil keeps those of
	// home.tfvars, and an empty list removes them.
	Network     string
	Subnets     []string
	RouterGroup string
	AccessCIDRs []string
	ZoneID      string
	// Tags are the tags that the organization requires. A key with an empty value keeps
	// the value of home.tfvars. No log, error or record holds a value.
	Tags map[string]string
	// ModelProvider is ProviderBedrock or ProviderOpenRouter. Empty keeps the choice of
	// home.tfvars; a ModelKey alone chooses OpenRouter.
	ModelProvider string
	// ModelKey is the OpenRouter key of the core. Empty keeps the key of home.tfvars.
	ModelKey string
	// BedrockModels is the inference profile of Amazon Bedrock for some roles. A role
	// without one keeps the profile of home.tfvars, or gets its default.
	BedrockModels map[string]string
	// T3Approvers is the number of people who must approve a change of tier T3: 1 or 2.
	// Zero keeps the number of home.tfvars, or gives DefaultT3Approvers.
	T3Approvers int
	// DatabaseClass is the class of the database: db.t4g.micro for a test environment,
	// db.t4g.small for production. Empty keeps the class of home.tfvars, or gives
	// DefaultDatabaseClass.
	DatabaseClass string
	// BackupDays is the number of days of the automatic backups of the database, 7 to 35.
	// Zero keeps the number of home.tfvars, or gives DefaultBackupDays.
	BackupDays int
	// MultiAZ chooses a standby database in a second zone. Nil keeps the choice of
	// home.tfvars, or one zone.
	MultiAZ *bool
	Nanos   string
	// Downgrade confirms that the run may replace the core that runs with the core of an
	// older release. Without it the installer refuses such a run.
	Downgrade bool
	// NoFinalSnapshot says that the removal deletes the database without a final snapshot.
	NoFinalSnapshot bool
	// Source is a checkout of this repository, for development: the runner image, the
	// binary of the core and the images of the application are then built from it. Empty
	// deploys the release of this binary, which a development build does not have.
	Source string
}

// Report receives the progress: the start of each step, each line of output, the summary
// of each plan of the home stack and what the installer sees of the core while phase 2
// runs. The lines are redacted.
//
// SignIn is called when the AWS sign-in has ended and only the person can renew it. It
// returns when the person signed in again with the same account, and the step then goes
// on; or with an error, which stops the run. Nil stops the run at once.
type Report struct {
	Step   func(index int, title string)
	Line   func(text string)
	Plan   func(summary PlanSummary)
	Core   func(view CoreView)
	SignIn func(ctx context.Context) error
}

// InstallResult is what the person needs after the installation. It holds no password:
// Installer.Password reads one when the person asks for it.
type InstallResult struct {
	DashboardURL  string  `json:"dashboard_url"`
	KeycloakURL   string  `json:"keycloak_url"`
	AdminEmail    string  `json:"admin_email"`
	ApproverEmail string  `json:"approver_email"`
	Directory     string  `json:"directory"`
	WeeklyUSD     float64 `json:"weekly_usd"`
}

// recordedImage is a machine image of the core with the release and the kernel it has, and
// the SHA-256 of the binary of the core in it. A record of an earlier version has no
// SHA-256.
type recordedImage struct {
	Image
	Release string `json:"release"`
	Nanos   string `json:"nanos"`
	Binary  string `json:"binary_sha256,omitempty"`
}

// installRecord is what the installer did, in install.json. It holds no secret and no
// value of a tag, so the next run can resume and the removal finds what is outside the
// state of the home stack.
type installRecord struct {
	Env     string      `json:"env"`
	Outputs HomeOutputs `json:"outputs"`
	// Runner is the runner image of a release in its repository. From is the image of the
	// release that the installer copied, by its digest; it is empty for an image that was
	// built from a checkout.
	Runner struct {
		Release string `json:"release"`
		Digest  string `json:"digest"`
		From    string `json:"from,omitempty"`
	} `json:"runner"`
	// Application is the release whose application images are in their repository.
	Application string `json:"application_release"`
	// Images are the machine images that the installer built and did not remove.
	Images []recordedImage `json:"images"`
	// UnfinishedSnapshots are the snapshots of uploads of the disk image of the core that
	// did not end with an image. The next run and the removal delete them.
	UnfinishedSnapshots []string `json:"unfinished_snapshots,omitempty"`
	// CheckedImages are the machine images of the core that passed the health check, the
	// latest first: the image that runs and the image before it, which the pruning keeps
	// for a rollback. PrunedSnapshots are the snapshots of images that the pruning
	// deregistered and that AWS did not delete. The next run and the removal delete them.
	CheckedImages   []string `json:"checked_core_images,omitempty"`
	PrunedSnapshots []string `json:"pruned_snapshots,omitempty"`
	// Applied are the inputs of phase 2 of the last apply of the home stack.
	Applied phaseVars `json:"applied"`
	// BootstrapCode is the SHA-256 of the code of 00-bootstrap at its last apply
	// (bootstrapCode). Settings is the SHA-256 of each setting that the last phase 2 wrote
	// from the inputs of the installer, by its name (settingDigests): never a value. A
	// record of an earlier version has neither.
	BootstrapCode string            `json:"bootstrap_code_sha256,omitempty"`
	Settings      map[string]string `json:"settings_sha256,omitempty"`
	// DatabaseCode is the SHA-256 of the settings of the database in the home stack at the
	// last apply of phase 1 (databaseCode). A record of an earlier version has none.
	DatabaseCode string `json:"database_code_sha256,omitempty"`
	// UpgradeSnapshot is the snapshot of the database that a run takes before phase 2 of an
	// upgrade, until the run ends. FinalSnapshot is the snapshot that the removal took; the
	// record keeps it after the removal, until a new installation starts.
	UpgradeSnapshot string `json:"upgrade_snapshot,omitempty"`
	FinalSnapshot   string `json:"final_snapshot,omitempty"`
	Installed       bool   `json:"installed"`
}

func readRecord(path string) (installRecord, error) {
	var record installRecord
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return record, nil
	}
	if err != nil {
		return record, fmt.Errorf("read the record of the installer: %w", err)
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return record, fmt.Errorf("read %s: %w; it is the record of the installer, and a "+
			"removal needs it", path, err)
	}
	return record, nil
}

func writeRecord(path string, record installRecord) error {
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the record of the installer: %w", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write the record of the installer: %w", err)
	}
	return nil
}

// opentofu returns the finder of the OpenTofu of a run.
func (i *Installer) opentofu() tofu.Finder {
	finder := i.Tofu
	if finder.LookPath == nil {
		finder.LookPath = LookPath
	}
	return finder
}

func (i *Installer) home(env string) (stackHome, error) {
	root := i.Root
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return stackHome{}, fmt.Errorf("find the home directory: %w", err)
		}
		root = filepath.Join(home, ".clanker", "aws")
	}
	if !envNamePattern.MatchString(env) {
		return stackHome{}, fmt.Errorf("the environment name %q is not valid: use 3 to 24 "+
			"lowercase letters, digits or hyphens, and start with a letter", env)
	}
	return stackHome{dir: filepath.Join(root, env)}, nil
}

// Defaults reads home.tfvars of an environment: the values that an empty input takes.
func (i *Installer) Defaults(env string) (HomeVars, bool, error) {
	home, err := i.home(env)
	if err != nil {
		return HomeVars{}, false, err
	}
	return ReadHomeVars(home.vars())
}

// Directory returns the directory of an environment on this machine.
func (i *Installer) Directory(env string) (string, error) {
	home, err := i.home(env)
	return home.dir, err
}

func (i *Installer) wait() time.Duration {
	if i.Wait > 0 {
		return i.Wait
	}
	return 10 * time.Second
}

// poll calls check until it reports done, at most tries times, with a pause between.
func (i *Installer) poll(ctx context.Context, tries int, check func() (bool, error)) (bool,
	error) {
	for try := 0; try < tries; try++ {
		done, err := check()
		if err != nil || done {
			return done, err
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(i.wait()):
		}
	}
	return false, nil
}

// merge fills the empty fields of the input with the values of home.tfvars.
func merge(in InstallInput, saved HomeVars) HomeVars {
	vars := saved
	vars.Env = in.Env
	pick := func(value, fallback string) string {
		if value != "" {
			return value
		}
		return fallback
	}
	vars.Region = pick(in.Region, saved.Region)
	vars.Network = pick(in.Network, saved.Network)
	// The router and the access ranges of another network do not apply to this one.
	if vars.Network != saved.Network {
		saved.RouterGroup, saved.AccessCIDRs = "", nil
	}
	vars.RouterGroup = pick(in.RouterGroup, saved.RouterGroup)
	vars.AccessCIDRs = saved.AccessCIDRs
	if in.AccessCIDRs != nil {
		vars.AccessCIDRs = in.AccessCIDRs
	}
	vars.ZoneID = pick(in.ZoneID, saved.ZoneID)
	vars.T3Approvers = cmp.Or(in.T3Approvers, saved.T3Approvers, DefaultT3Approvers)
	vars.DatabaseClass = cmp.Or(in.DatabaseClass, saved.DatabaseClass, DefaultDatabaseClass)
	vars.BackupDays = cmp.Or(in.BackupDays, saved.BackupDays, DefaultBackupDays)
	if in.MultiAZ != nil {
		vars.MultiAZ = *in.MultiAZ
	}
	mergeModel(in, saved, &vars)
	if len(in.Subnets) > 0 {
		vars.Subnets = in.Subnets
	}
	if in.Tags != nil {
		vars.Tags = map[string]string{}
		for key, value := range in.Tags {
			vars.Tags[key] = pick(value, saved.Tags[key])
		}
	}
	if vars.Tags == nil {
		vars.Tags = map[string]string{}
	}
	return vars
}

// mergeModel chooses the model of the core: Amazon Bedrock with a profile for each role, or
// OpenRouter with its key. One choice removes the other. Without a choice the saved one
// stays, so a run never moves an environment to a model that bills by itself.
func mergeModel(in InstallInput, saved HomeVars, vars *HomeVars) {
	provider := in.ModelProvider
	if provider == "" && in.ModelKey != "" {
		provider = ProviderOpenRouter
	}
	switch provider {
	case ProviderBedrock:
		vars.ModelKey = ""
		vars.BedrockModels = bedrockChoice(in.BedrockModels, saved.BedrockModels)
	case ProviderOpenRouter:
		vars.BedrockModels = nil
		if in.ModelKey != "" {
			vars.ModelKey = in.ModelKey
		}
	}
}

// secretsOf returns the values that no output may show.
func secretsOf(vars HomeVars) redactor {
	values := []string{vars.ModelKey, vars.ConnectLicenseKey}
	for _, value := range vars.Tags {
		values = append(values, value)
	}
	return newRedactor(values...)
}

// program runs a program with its output in a log, and fails with the end of its output.
type program struct {
	out    io.Writer
	redact redactor
}

func (p program) run(ctx context.Context, dir string, env []string, stdin io.Reader,
	name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env, cmd.Stdin = dir, env, stdin
	var tail bytes.Buffer
	fmt.Fprintf(p.out, "$ %s %s\n", name, strings.Join(args, " "))
	cmd.Stdout = io.MultiWriter(&tail, p.out)
	cmd.Stderr = cmd.Stdout
	if err := cmd.Run(); err != nil {
		return p.redact.err(fmt.Errorf("%s %s: %w: %s", name, args[0], err,
			lastPart(tail.String())))
	}
	return nil
}

// output runs a program and returns what it printed on standard output.
func (p program) output(ctx context.Context, dir string, name string, args ...string) (string,
	error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", p.redact.err(fmt.Errorf("%s %s: %w: %s", name, args[0], err,
			lastPart(stderr.String())))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// layerVariables are the inputs of the layers that the home stack writes to
// CLANKER_AWS_LAYER_VARIABLES, as TF_VAR_ values: a destroy of the layers needs them.
func layerVariables(vars HomeVars, outputs HomeOutputs, operator string) (map[string]string,
	error) {
	subnets, err := json.Marshal(vars.Subnets)
	if err != nil {
		return nil, err
	}
	tags, err := json.Marshal(vars.Tags)
	if err != nil {
		return nil, err
	}
	variables := map[string]string{"existing_network_id": vars.Network,
		"existing_private_subnet_ids": string(subnets), "image_registry": outputs.ImageRegistry,
		"required_tags": string(tags), "operator_principal_arn": operator}
	maps.Copy(variables, recordVariables(vars, outputs))
	api, err := clusterAPIVariables(vars, outputs)
	if err != nil {
		return nil, err
	}
	maps.Copy(variables, api)
	return variables, nil
}

// clusterAPIVariables are the inputs of the private API server of 20-cluster (#398), as
// settings.tf of the home stack makes them: the access ranges, and the security groups of
// the core, of the runners and of the router that it knows.
func clusterAPIVariables(vars HomeVars, outputs HomeOutputs) (map[string]string, error) {
	ranges, err := json.Marshal(append([]string{}, vars.AccessCIDRs...))
	if err != nil {
		return nil, err
	}
	groups := []string{}
	for _, group := range []string{outputs.CoreGroup, outputs.RunnerGroup, vars.RouterGroup} {
		if group != "" {
			groups = append(groups, group)
		}
	}
	encoded, err := json.Marshal(groups)
	if err != nil {
		return nil, err
	}
	return map[string]string{"cluster_api_cidrs": string(ranges),
		"cluster_api_security_group_ids": string(encoded)}, nil
}

// recordVariables are the inputs of the record of the applications of the packs: the zone of
// the installation and the domain of the host names of the packs, which is the host name of
// the dashboard, src-<env>.<zone>. 00-bootstrap lets applier-40-platform change only the
// record *.<app_domain>, and 40-platform makes it. Without the zone or a URL of the core with
// a DNS name there are none, as for a record of an installation that has not applied the
// home stack.
func recordVariables(vars HomeVars, outputs HomeOutputs) map[string]string {
	domain := ""
	if parsed, err := url.Parse(outputs.CoreURL); err == nil {
		domain = strings.ToLower(parsed.Hostname())
	}
	if vars.ZoneID == "" || !dnsDomain.MatchString(domain) {
		return map[string]string{}
	}
	return map[string]string{"dns_zone_id": vars.ZoneID, "app_domain": domain}
}

// dnsDomain is a DNS domain in lowercase, as the layers check app_domain. An address is not.
var dnsDomain = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?[.])+[a-z]{2,63}$`)

// weeklyPrice is the price of one week of what runs all the time with the inputs.
func weeklyPrice(vars HomeVars) float64 {
	total := 0.0
	for _, line := range homeStackPrices(shapeOf(vars)) {
		total += line.Weekly
	}
	return total
}

var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
