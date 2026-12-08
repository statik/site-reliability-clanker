package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/oauth2"
	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/option"

	"github.com/statik/site-reliability-clanker/internal/gcpauth"
	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/setup/stack"
	"github.com/statik/site-reliability-clanker/internal/tofu"
)

// GCPInstallSteps are the steps of an installation on Google Cloud, in order: phase 1 of the
// home stack, the check of the models of the core, layer 00-bootstrap, then the core and the
// jobs of its runners in phase 2 (#388). The core reads the outputs of 00-bootstrap at its
// first start, as on AWS.
var GCPInstallSteps = []string{
	"Check this machine and the Google Cloud sign-in",
	"Check the inputs",
	"Create the home of the control plane (phase 1)",
	"Delegate the zone of the names",
	"Wait for the certificate of the names",
	"Reach Keycloak through the load balancer",
	"Check the models of the core on Vertex AI",
	"Copy the runner image",
	"Make the image of the core",
	"Apply layer 00-bootstrap",
	"Take a backup of the database before the upgrade",
	"Start the core (phase 2)",
	"Reach the dashboard through the load balancer",
	"Remove the old images of the core",
}

// How people reach the internal load balancer on Google Cloud, a choice of the
// installation: through a path into the network, or through the tunnel of the desktop app.
const (
	AccessNetwork = "network"
	AccessTunnel  = "tunnel"
)

// gcpWeeklyUSD is the price of one week of the home with its core at the list prices of the
// README of the home stack: about 139 USD a month.
const gcpWeeklyUSD = 32.0

// GCPInstaller creates and removes the home of the control plane on Google Cloud. The wizard
// and `clanker install --cloud gcp` run the same steps.
type GCPInstaller struct {
	// Tokens is the sign-in of the person. The calls of the installer and each OpenTofu
	// process get its access tokens.
	Tokens oauth2.TokenSource
	// APIs is the address of a stand-in for the Google APIs, or "" for Google.
	APIs string
	// Tofu chooses the OpenTofu of each run. Its LookPath defaults to the LookPath of this
	// package.
	Tofu tofu.Finder
	// Root holds a directory for each environment. Empty means ~/.clanker/gcp.
	Root string
	// HTTP asks Keycloak for its discovery document. Nil means a client with a timeout.
	HTTP *http.Client
	// Resolve finds the addresses of a name, and LookupNS its name servers. Nil means the
	// resolver of this machine.
	Resolve  func(ctx context.Context, host string) ([]string, error)
	LookupNS func(ctx context.Context, domain string) ([]string, error)
	// Wait is the pause between two checks. Zero means 10 seconds.
	Wait time.Duration
	// Now is the time of a recorded choice. Nil means time.Now.
	Now func() time.Time
	// Release is the manifest of this binary, or nil for a development build.
	Release *release.Manifest
	// CoreImage and CoreImageInfo are the disk image of the core of a development build and
	// its description, from scripts/release/coreimage -cloud gcp -arch amd64. A release
	// brings its own.
	CoreImage, CoreImageInfo string
	// RunnerImage is the runner image of a development build, as REPOSITORY@sha256:DIGEST:
	// an index with linux/amd64 that its registry gives without a sign-in. A release brings
	// its own.
	RunnerImage string
	// Downloads is the address below which each release has its assets. Empty means the
	// releases of the repository on GitHub.
	Downloads string
	// IAP is the address of the TCP forwarding of Identity-Aware Proxy, or "" for Google.
	IAP string
	// Layers applies 00-bootstrap and destroys the layers with the sign-in of the person.
	Layers GCPLayers
	// delegationTime, certificateTime and proofTime are the waits for the delegation, the
	// certificate and the proof of the removal, coreGrace the time that a new core has to be
	// healthy, reachTime the wait for the dashboard, and stopTime the wait for the core and
	// the runners to stop in the removal. Zero means the constants of the package.
	delegationTime, certificateTime, proofTime, coreGrace, reachTime, stopTime time.Duration
}

// GCPInstallInput is what the person chooses. An empty field takes the value of
// home.tfvars.json or of the record, when they have one.
type GCPInstallInput struct {
	Env     string
	Project string
	Region  string
	// Network and Subnet are the network of the person and its subnet in the region, by
	// their paths. Domain is the delegated domain of the names.
	Network string
	Subnet  string
	Domain  string
	// ProxyRange is the range of the proxy-only subnet that the stack makes when the network
	// has no active one in the region.
	ProxyRange string
	// Access is AccessNetwork or AccessTunnel.
	Access string
	// WithoutDenyGuard is the choice to run without the IAM deny policy of the guard, which
	// a person without roles/iam.denyAdmin on the organization must make explicitly.
	WithoutDenyGuard bool
	T3Approvers      int
	// DatabaseTier is db-g1-small (test) or db-custom-1-3840 (production).
	DatabaseTier string
	BackupDays   int
	// NoFinalBackup says that the removal deletes the database without a final backup.
	NoFinalBackup bool
	// VertexModels are Gemini models for some roles of the core, by role, such as
	// {"triage": "gemini-3.5-flash"}. A role without one keeps the model of an earlier run,
	// else the default of the core.
	VertexModels map[string]string
}

// GCPInstallResult is what the person needs after the installation. It holds no password.
// Project, Zone and Group are what the window of the app that opens the dashboard through
// the tunnel asks for.
type GCPInstallResult struct {
	DashboardURL  string   `json:"dashboard_url"`
	KeycloakURL   string   `json:"keycloak_url"`
	Access        string   `json:"access"`
	Project       string   `json:"project"`
	Zone          string   `json:"zone"`
	Group         string   `json:"group"`
	AdminEmail    string   `json:"admin_email"`
	ApproverEmail string   `json:"approver_email"`
	Domain        string   `json:"dns_domain"`
	NameServers   []string `json:"name_servers"`
	Directory     string   `json:"directory"`
	WeeklyUSD     float64  `json:"weekly_usd"`
}

// gcpRun is one run of the installer or of the removal on Google Cloud.
type gcpRun struct {
	*GCPInstaller
	in     GCPInstallInput
	vars   GCPHomeVars
	home   stackHome
	record gcpRecord
	out    *lineWriter
	output *stepOutput
	redact redactor
	stack  homeStack
	// asset is the disk image of the core, and showCore gets what the watch of phase 2 sees.
	asset    coreAsset
	showCore func(CoreView)
	// runner is the runner image of the run, by its digest, with the tag of its copy.
	runner release.Image
}

func (i *GCPInstaller) home(env string) (stackHome, error) {
	if err := CheckGCPEnv(env); err != nil {
		return stackHome{}, err
	}
	root := i.Root
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return stackHome{}, fmt.Errorf("find the home directory: %w", err)
		}
		root = filepath.Join(home, ".clanker", "gcp")
	}
	return stackHome{dir: filepath.Join(root, env)}, nil
}

// gcpSession gives OpenTofu the access token of the sign-in of the person, and no other
// Google credential.
type gcpSession struct{ tokens oauth2.TokenSource }

func (s gcpSession) environment(_ context.Context, base []string) ([]string, error) {
	env, err := gcpauth.Environment(s.tokens, base)
	if err != nil {
		return nil, fmt.Errorf("get an access token of the Google Cloud sign-in for "+
			"OpenTofu: %w", err)
	}
	return env, nil
}

func (i *GCPInstaller) begin(in GCPInstallInput, report *Report) (*gcpRun, error) {
	report.complete()
	home, err := i.home(in.Env)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(home.dir, 0o700); err != nil {
		return nil, fmt.Errorf("create the directory of the environment %s: %w", home.dir, err)
	}
	if err := os.Chmod(home.dir, 0o700); err != nil {
		return nil, fmt.Errorf("make %s readable only by you: %w", home.dir, err)
	}
	saved, _, err := readGCPVars(home.jsonVars())
	if err != nil {
		return nil, err
	}
	record, err := readGCPRecord(home.record())
	if err != nil {
		return nil, err
	}
	r := &gcpRun{GCPInstaller: i, in: in, vars: mergeGCP(in, saved), home: home,
		record: record, redact: newRedactor(), output: &stepOutput{}, showCore: report.Core}
	r.record.Env = in.Env
	r.out = &lineWriter{redact: r.redact, send: func(line string) {
		r.output.add(line)
		report.Line(line)
	}}
	r.stack = homeStack{home: home, env: in.Env, session: gcpSession{tokens: i.Tokens},
		files: stack.GCP, varsFile: home.jsonVars(), guard: guardGCPPlan, out: r.out,
		redact: r.redact, planned: report.Plan}
	return r, nil
}

// mergeGCP fills the empty fields of the input with the values of home.tfvars.json. A run
// in another network finds its proxy-only subnet and its NAT again.
func mergeGCP(in GCPInstallInput, saved GCPHomeVars) GCPHomeVars {
	vars := saved
	vars.Env = in.Env
	vars.Project = cmp.Or(in.Project, saved.Project)
	vars.Region = cmp.Or(in.Region, saved.Region)
	vars.Network = cmp.Or(in.Network, saved.Network)
	vars.Subnet = cmp.Or(in.Subnet, saved.Subnet)
	vars.Domain = cmp.Or(in.Domain, saved.Domain)
	vars.ProxyRange = cmp.Or(in.ProxyRange, saved.ProxyRange)
	vars.DatabaseTier = cmp.Or(in.DatabaseTier, saved.DatabaseTier, DefaultDatabaseTier)
	vars.BackupDays = cmp.Or(in.BackupDays, saved.BackupDays, DefaultBackupDays)
	vars.T3Approvers = cmp.Or(in.T3Approvers, saved.T3Approvers, DefaultT3Approvers)
	vars.VertexModels = vertexChoice(in.VertexModels, saved.VertexModels)
	return vars
}

// The machine types of the database on Google Cloud: DefaultDatabaseTier for a test
// environment, ProductionDatabaseTier for production.
const (
	DefaultDatabaseTier    = "db-g1-small"
	ProductionDatabaseTier = "db-custom-1-3840"
)

func (r *gcpRun) log(format string, args ...any) {
	fmt.Fprintf(r.out, format+"\n", args...)
}

func (r *gcpRun) save() error { return writeGCPRecord(r.home.record(), r.record) }

func (r *gcpRun) wait() time.Duration {
	if r.Wait > 0 {
		return r.Wait
	}
	return 10 * time.Second
}

func (r *gcpRun) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// steps runs the steps in order and stops at the first that fails. A step that a run
// before finished checks that its result still exists and then does nothing again.
func (r *gcpRun) steps(ctx context.Context, report Report, titles []string,
	steps []func(context.Context) error) error {
	defer r.out.Flush()
	for index, step := range steps {
		report.Step(index, titles[index])
		r.output.reset()
		r.log("== Step %d of %d: %s", index+1, len(steps), titles[index])
		if err := step(ctx); err != nil {
			r.out.Flush()
			return r.redact.err(fmt.Errorf("step %d of %d (%s) failed: %w. Run it again to "+
				"continue from this step", index+1, len(steps), titles[index], err))
		}
	}
	return nil
}

// Install creates phase 1 of the home of the control plane on Google Cloud. Each step can
// run again: a run after a failure continues where the last one stopped.
func (i *GCPInstaller) Install(ctx context.Context, in GCPInstallInput, report Report) (
	GCPInstallResult, error) {
	r, err := i.begin(in, &report)
	if err != nil {
		return GCPInstallResult{}, err
	}
	// A new installation makes a new database: the final backup of a removal before it stays
	// in Cloud SQL, and the record no longer names it.
	r.record.FinalBackup = ""
	err = r.steps(ctx, report, GCPInstallSteps, []func(context.Context) error{r.installPreflight,
		r.checkInputs, r.phaseOne, r.delegate, r.waitCertificate, r.reachKeycloak,
		r.checkVertex, r.copyRunner, r.makeImage, r.bootstrapLayers, r.backupBeforeUpgrade,
		r.phaseTwo, r.reachDashboard, r.pruneImages})
	if err != nil {
		return GCPInstallResult{}, err
	}
	r.record.Installed = true
	if err := r.save(); err != nil {
		return GCPInstallResult{}, err
	}
	result := r.result()
	r.log("The control plane runs in the project %s: the dashboard at %s, Keycloak at %s. "+
		"It plans the layers above 00-bootstrap with the agent identities of that layer and "+
		"starts its runners on Cloud Run.", r.vars.Project, result.DashboardURL,
		result.KeycloakURL)
	if result.Access == AccessTunnel {
		r.log("Open the dashboard through the tunnel: in the desktop app, choose Open "+
			"Dashboard Through Tunnel… with the project %s, the zone %s, the group %s and the "+
			"names %s and %s. Or run clanker tunnel --cloud gcp --project %s --zone %s "+
			"--group %s --dashboard %s --keycloak %s.", result.Project, result.Zone,
			result.Group, hostOf(result.DashboardURL), hostOf(result.KeycloakURL),
			result.Project, result.Zone, result.Group, hostOf(result.DashboardURL),
			hostOf(result.KeycloakURL))
	}
	r.log("It costs about %.0f USD each week until you remove it: clanker uninstall --cloud "+
		"gcp --env %s.", result.WeeklyUSD, r.in.Env)
	r.out.Flush()
	return result, nil
}

func (r *gcpRun) result() GCPInstallResult {
	outputs := r.record.Outputs
	return GCPInstallResult{DashboardURL: outputs.CoreURL, KeycloakURL: outputs.IDPURL,
		Access: r.record.Access, Project: r.vars.Project, Zone: outputs.CoreZone,
		Group:      outputs.CoreGroup,
		AdminEmail: outputs.AdminEmail, ApproverEmail: outputs.ApproverEmail,
		Domain: outputs.Domain, NameServers: outputs.NameServers, Directory: r.home.dir,
		WeeklyUSD: gcpWeeklyUSD}
}

// preflight checks the names of the run, the sign-in and the OpenTofu of the run. The log
// names the project, never the person.
func (r *gcpRun) preflight(ctx context.Context) error {
	if !gcpProjectPattern.MatchString(r.vars.Project) {
		return fmt.Errorf("%q is not the ID of a Google Cloud project: give --project",
			r.vars.Project)
	}
	if !gcpRegion.MatchString(r.vars.Region) {
		return fmt.Errorf("%q is not a Google Cloud region: give --region, such as "+
			"us-central1", r.vars.Region)
	}
	if r.Tokens == nil {
		return errors.New("the installer has no Google Cloud sign-in")
	}
	if _, err := r.Tokens.Token(); err != nil {
		return fmt.Errorf("the Google Cloud sign-in gives no access token: %w. Sign in "+
			"with `clanker gcp login`, then run the installation again", err)
	}
	r.log("Signed in to Google Cloud. The project is %s, the region %s.", r.vars.Project,
		r.vars.Region)
	finder := r.Tofu
	if finder.LookPath == nil {
		finder.LookPath = LookPath
	}
	program, err := finder.Find(ctx, r.out)
	if err != nil {
		return err
	}
	r.stack.opentofu = program
	return nil
}

// installPreflight is the preflight of an installation, which chooses the disk image of the
// core and the runner image too. The removal needs neither.
func (r *gcpRun) installPreflight(ctx context.Context) error {
	if err := r.preflight(ctx); err != nil {
		return err
	}
	if err := r.chooseAsset(); err != nil {
		return err
	}
	return r.chooseRunner()
}

// options are the options of a client of a Google API: the sign-in, the project as the
// quota project, and the stand-in at prefix when there is one.
func (r *gcpRun) options(prefix string) []option.ClientOption {
	options := []option.ClientOption{option.WithTokenSource(r.Tokens),
		option.WithQuotaProject(r.vars.Project), option.WithUserAgent("clanker")}
	if r.APIs != "" {
		options = append(options, option.WithEndpoint(r.APIs+prefix))
	}
	return options
}

func (r *gcpRun) compute(ctx context.Context) (*compute.Service, error) {
	service, err := compute.NewService(ctx, r.options("/compute/v1/")...)
	if err != nil {
		return nil, fmt.Errorf("make the client of Compute Engine: %w", err)
	}
	return service, nil
}

func (r *gcpRun) resolve(ctx context.Context, host string) ([]string, error) {
	if r.Resolve != nil {
		return r.Resolve(ctx, host)
	}
	return net.DefaultResolver.LookupHost(ctx, host)
}

func (r *gcpRun) lookupNS(ctx context.Context, domain string) ([]string, error) {
	if r.LookupNS != nil {
		return r.LookupNS(ctx, domain)
	}
	servers, err := net.DefaultResolver.LookupNS(ctx, domain)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, server := range servers {
		names = append(names, server.Host)
	}
	return names, nil
}
