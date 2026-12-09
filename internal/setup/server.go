package setup

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/statik/site-reliability-clanker/internal/awssso"
	"github.com/statik/site-reliability-clanker/internal/gcpauth"
	"github.com/statik/site-reliability-clanker/internal/ollama"
	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/tofu"
)

//go:embed ui
var uiFiles embed.FS

// PackChoice is an application pack that the wizard offers for the first installation.
type PackChoice struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// Config is what the wizard needs from the program that starts it.
type Config struct {
	// DataDir is the data directory of the control plane on this machine.
	DataDir string
	// Packs are the application packs that the local target can start with, the first of
	// them the one that it starts with when the person chooses none.
	Packs []PackChoice
	// Version is the release of this binary, or "dev".
	Version string
	// DashboardURL is where the dashboard answers on this machine.
	DashboardURL string
	// InApp says that the macOS app shows the wizard in its own window. The pages then
	// say how to stop and start with the app, not with a terminal.
	InApp bool
	// StartLocal starts the control plane for the local target in this process. It
	// returns at once; the wizard waits for the dashboard.
	// The operator is the person who ran the wizard, t3Approvers the number of people who
	// must approve a change of tier T3, and packs the names of the application packs that a
	// new environment starts with. Zero keeps the number of the source files.
	StartLocal func(ctx context.Context, env, operator string, t3Approvers int,
		packs []string) error
	// Clients makes the clients of the AWS SDK. Nil means the real ones.
	Clients Clients
	// Portal makes the clients of IAM Identity Center of a region. Nil means the real ones.
	Portal func(region string) awssso.Clients
	// OpenURL shows the page of an access portal that approves a sign-in in the browser of
	// the person. Nil leaves it to the person, who sees the address in the wizard.
	OpenURL func(address string)
	// OllamaURL is where Ollama answers on this machine. Empty means its usual address.
	OllamaURL string
	// Layers applies 00-bootstrap and destroys the layers for the installer on AWS.
	Layers Layers
	// Checkout is the checkout of this repository that the wizard runs from, or "" for a
	// released binary. It fills the field of a build from a checkout.
	Checkout string
	// Release is the manifest of the release of this binary, or nil for a development
	// build. With it the installer on AWS deploys this release by default; without it the
	// installer builds the images from a checkout.
	Release *release.Manifest
	// AWSRoot holds the directory of each environment on AWS. Empty means ~/.clanker/aws.
	AWSRoot string
	// Region is the AWS region of --region. It is the default of the sign-in and of the
	// survey; empty means the saved region, or the region that is used most.
	Region string
	// Dial opens the connections of the reachability probe. Nil means a real dial.
	Dial Dialer
	// ReleaseAPI is the API of GitHub for the check of the newest release. Empty means
	// api.github.com.
	ReleaseAPI string
	// Tofu chooses the OpenTofu that the installer on AWS runs.
	Tofu tofu.Finder
	// Google is the Google Cloud sign-in of this machine. Nil means the one of the home
	// directory of this user.
	Google *gcpauth.Google
	// GCP is the installer on Google Cloud, without its sign-in, which the wizard adds: the
	// sign-in of Google, its stand-in and Tofu come from this configuration.
	GCP GCPInstaller
}

// State is what the wizard remembers between starts. It holds no secret.
type State struct {
	Target string `json:"target"`
	Env    string `json:"env"`
	// Operator is the name of the person who sets up the local target. The control
	// plane there has no sign-in, so this name is its first approver.
	Operator string `json:"operator"`
	// T3Approvers is the number of people who must approve a change of tier T3: 1 or 2.
	// The first start of the control plane writes it into its runbooks repository, and
	// after that start the file there rules.
	T3Approvers int `json:"t3_approvers"`
	// Packs are the names of the application packs that the local target starts with, in
	// their order. The first start of the control plane records them, and after that start
	// the environment keeps its packs.
	Packs []string `json:"packs,omitempty"`
	// SignIn is how the person signed in to AWS: SignInProfile with Profile, SignInPortal
	// with the role Role of Portal, or SignInEnvironment. Empty is a profile, from before
	// the other ways. The keys of the last two stay in memory.
	SignIn  string         `json:"sign_in,omitempty"`
	Profile string         `json:"profile"`
	Portal  *awssso.Portal `json:"portal,omitempty"`
	Role    string         `json:"role,omitempty"`
	Region  string         `json:"region"`
	Account string         `json:"account"`
	// Principal is the role or the user of the sign-in, without the session name of an
	// assumed role, which can name the person.
	Principal string `json:"principal"`
	KeyChoice string `json:"key_choice"`
	// BedrockModels is the inference profile of each role when KeyChoice is ModelBedrock.
	BedrockModels map[string]string `json:"bedrock_models,omitempty"`
	Deployed      bool              `json:"deployed"`
	// PlaceMode says whether the control plane goes into a network that exists or into a
	// new one. Network and Subnets name the network that exists; NetworkCIDR is the
	// address range of the new one. Access says whether the survey found a Tailscale
	// subnet router that serves the network.
	PlaceMode   string   `json:"place_mode"`
	Network     string   `json:"network"`
	Subnets     []string `json:"subnets"`
	NetworkCIDR string   `json:"network_cidr"`
	Access      string   `json:"access"`
	// RouterGroup is the security group of a router that the survey found in the network,
	// or "". The load balancer admits it. AccessCIDRs are the address ranges outside the
	// network that the load balancer admits too.
	RouterGroup string   `json:"router_group"`
	AccessCIDRs []string `json:"access_cidrs"`
	// Reach is the last test from this machine to the network, when the person ran one.
	Reach *Reach `json:"reach,omitempty"`
	// ZoneID and ZoneName name the public zone of the names on AWS. TagKeys are the keys
	// of the required tags: their values stay in memory and in home.tfvars. Source is the
	// checkout that the installer builds from, and Nanos the release of the kernel.
	// FromCheckout says that the person chose to build from the checkout although this
	// binary is a release: an option for development. A development build always builds
	// from the checkout.
	ZoneID       string   `json:"zone_id"`
	ZoneName     string   `json:"zone_name"`
	TagKeys      []string `json:"tag_keys"`
	Source       string   `json:"source"`
	FromCheckout bool     `json:"from_checkout"`
	Nanos        string   `json:"nanos"`
	// DatabaseClass is the class of the database that the person chose on Names and tags:
	// db.t4g.micro for a test environment, db.t4g.small for production. Empty keeps the
	// class of home.tfvars, or gives DefaultDatabaseClass.
	DatabaseClass string `json:"database_class"`
	// BackupDays is the number of days of the automatic backups of the database that the
	// person chose, 7 to 35. Zero keeps the number of home.tfvars, or gives 7.
	BackupDays int `json:"backup_days"`
	// MultiAZ is the choice of a standby database in a second zone, or nil to keep the
	// choice of home.tfvars.
	MultiAZ *bool `json:"multi_az,omitempty"`
	// Installed says that the installer on AWS ended with every step, and Result is what
	// it printed at the end.
	Installed bool           `json:"installed"`
	Result    *InstallResult `json:"result,omitempty"`
	// GCPProject is the Google Cloud project that the person chose for the environment, and
	// GCPRegion the region of its last survey.
	GCPProject string `json:"gcp_project,omitempty"`
	GCPRegion  string `json:"gcp_region,omitempty"`
	// GCPPlace is the choice of the step Network of Google Cloud, and GCPResult the result of
	// the last installation there, until a removal.
	GCPPlace  *GCPPlace         `json:"gcp_place,omitempty"`
	GCPResult *GCPInstallResult `json:"gcp_result,omitempty"`
}

// Server is the wizard. One person uses it, on the loopback address.
type Server struct {
	cfg   Config
	token string

	mu    sync.Mutex
	state State
	key   string
	// modelChosen says that the person chose the language model in this start. Only then
	// does the start of the control plane write the model settings.
	modelChosen bool
	review      []Change
	// downgrade says that the person confirmed the downgrade of the last review of AWS.
	downgrade bool
	// preflight is the check of the account that the last review of AWS made.
	preflight *Preflight
	// found is the last survey of the account. A placement must come from it. probes are
	// the tests from this machine to its networks, by network.
	found   *Discovery
	probes  map[string]Reach
	job     *job
	baseCtx context.Context
	// tags are the values of the required tags that the person gave in this start.
	tags      map[string]string
	installer *Installer
	// sdk holds the clients of the AWS SDK and the configuration of each profile.
	sdk *SDK
	// portal is the sign-in with IAM Identity Center of this start, and keys the
	// credentials of a sign-in that is not a profile. Both live in memory only.
	portal *portalSignIn
	keys   Keys
	// resume is closed when the person signed in again for a job that waits for it.
	resume chan struct{}
	// release asks GitHub once for each start whether a newer release is out.
	release *release.Checker
	// awsDashboard keeps the last check of the control plane on AWS.
	awsDashboard dashboardCheck
	// google is the Google Cloud sign-in of this machine, and gcp the sign-in with Google
	// of this start.
	google *gcpauth.Google
	gcp    *gcpSignIn
}

// New loads the saved state and makes the token of this start.
func New(ctx context.Context, cfg Config) (*Server, error) {
	if cfg.OllamaURL == "" {
		cfg.OllamaURL = ollama.DefaultURL
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("make the access token: %w", err)
	}
	if cfg.Region != "" && !regionPattern.MatchString(cfg.Region) {
		return nil, fmt.Errorf("the region %q is not valid: use a name such as us-east-1",
			cfg.Region)
	}
	google := cfg.Google
	if google == nil {
		var err error
		if google, err = gcpauth.Default(); err != nil {
			return nil, err
		}
	}
	sdk := NewSDK(cfg.Clients)
	s := &Server{cfg: cfg, token: hex.EncodeToString(raw), baseCtx: ctx, sdk: sdk,
		google: google, installer: &Installer{Layers: cfg.Layers, Version: cfg.Version,
			Release: cfg.Release, Root: cfg.AWSRoot, Dial: cfg.Dial, SDK: sdk, Tofu: cfg.Tofu},
		release: &release.Checker{Client: release.Client{API: cfg.ReleaseAPI,
			Version: cfg.Version}}}
	if err := loadState(s.statePath(), &s.state); err != nil {
		return nil, err
	}
	s.state.KeyChoice = knownChoice(s.state.KeyChoice)
	return s, nil
}

// loadState reads the saved state. Without a file the state stays empty.
func loadState(path string, state *State) error {
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("read the saved setup state: %w", err)
	}
	if err := json.Unmarshal(data, state); err != nil {
		return fmt.Errorf("decode %s: %w; remove the file to start again", path, err)
	}
	return nil
}

// Token is the secret that the browser must send with each request.
func (s *Server) Token() string { return s.token }

func (s *Server) statePath() string { return filepath.Join(s.cfg.DataDir, "setup.json") }

// save writes the state. The caller holds the lock.
func (s *Server) save() error {
	if err := os.MkdirAll(s.cfg.DataDir, 0o755); err != nil {
		return fmt.Errorf("create the data directory %s: %w", s.cfg.DataDir, err)
	}
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the setup state: %w", err)
	}
	if err := os.WriteFile(s.statePath(), data, 0o600); err != nil {
		return fmt.Errorf("save the setup state: %w", err)
	}
	return nil
}

// aws returns the session of the sign-in. The caller holds the lock.
func (s *Server) aws() AWS {
	session := AWS{Profile: s.state.Profile, Region: s.state.Region, Env: s.state.Env,
		SDK: s.sdk}
	if s.state.SignIn == SignInPortal || s.state.SignIn == SignInEnvironment {
		session.Profile, session.Keys = "", s.keys
	}
	return session
}

// Handler serves the pages and the API. listenHost is the host and port that the browser
// uses; a request for another host is refused, so that another site cannot reach the
// wizard through a DNS name that points at this machine.
func (s *Server) Handler(listenHost string) (http.Handler, error) {
	pages, err := fs.Sub(uiFiles, "ui")
	if err != nil {
		return nil, fmt.Errorf("open the wizard pages: %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(pages))
	api := func(pattern string, handler func(*http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Setup-Token")),
				[]byte(s.token)) != 1 {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "the access " +
					"token is missing or wrong: open the address that `clanker setup` printed"})
				return
			}
			result, err := handler(r)
			if err != nil {
				writeJSON(w, statusOf(err), map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, result)
		})
	}
	api("GET /api/state", s.getState)
	api("GET /api/release", s.getRelease)
	api("GET /api/checks", s.getChecks)
	api("POST /api/target", s.postTarget)
	api("POST /api/model", s.postModel)
	api("GET /api/model/local", s.getLocalModel)
	api("GET /api/aws/profiles", s.getProfiles)
	api("GET /api/aws/bedrock", s.getBedrockProfiles)
	api("POST /api/aws/signin", s.postSignIn)
	api("POST /api/aws/discover", s.postDiscover)
	api("POST /api/aws/place", s.postPlace)
	api("POST /api/aws/probe", s.postProbe)
	api("POST /api/aws/login", s.postLogin)
	api("POST /api/aws/portal", s.postPortal)
	api("GET /api/aws/portal/accounts", s.getPortalAccounts)
	api("GET /api/aws/portal/roles", s.getPortalRoles)
	api("POST /api/aws/portal/role", s.postPortalRole)
	api("POST /api/aws/resume", s.postResume)
	api("GET /api/aws/details", s.getDetails)
	api("POST /api/aws/details", s.postDetails)
	api("POST /api/aws/remove", s.postRemove)
	api("POST /api/aws/password", s.postPassword)
	api("POST /api/gcp/signin", s.postGCPSignIn)
	api("GET /api/gcp/projects", s.getGCPProjects)
	api("POST /api/gcp/project", s.postGCPProject)
	api("POST /api/gcp/survey", s.postGCPSurvey)
	api("POST /api/gcp/place", s.postGCPPlace)
	api("POST /api/gcp/remove", s.postGCPRemove)
	api("POST /api/review", s.postReview)
	api("POST /api/deploy", s.postDeploy)
	_, port, err := net.SplitHostPort(listenHost)
	if err != nil {
		return nil, fmt.Errorf("read the listen address %q: %w", listenHost, err)
	}
	allowed := map[string]bool{"127.0.0.1:" + port: true, "localhost:" + port: true}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowed[r.Host] {
			http.Error(w, "this address does not serve the wizard", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	}), nil
}

// userError is a mistake of the person, not of the program.
type userError struct{ message string }

func (e userError) Error() string { return e.message }

func invalid(format string, args ...any) error {
	return userError{fmt.Sprintf(format, args...)}
}

func statusOf(err error) int {
	var mistake userError
	switch {
	case errors.As(err, &mistake):
		return http.StatusBadRequest
	case errors.Is(err, ErrNeedsLogin), errors.Is(err, errBusy):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func decode(r *http.Request, into any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<16)
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		return invalid("the request body is not valid JSON: %v", err)
	}
	return nil
}

// dashboardUp reports whether the control plane answers on this machine.
func (s *Server) dashboardUp(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		s.cfg.DashboardURL+"/api/v1/work-items", nil)
	if err != nil {
		return false
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false
	}
	response.Body.Close()
	return response.StatusCode == http.StatusOK
}

func (s *Server) waitDashboard(ctx context.Context, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if s.dashboardUp(ctx) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return fmt.Errorf("the dashboard did not answer at %s in %s", s.cfg.DashboardURL, limit)
}
