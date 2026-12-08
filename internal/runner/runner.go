// Package runner executes the jobs of the control plane: OpenTofu for one layer of one
// environment, a runbook script, or a read-only kubectl command. It starts the same
// programs that an operator uses. It never decides whether a change is permitted: the
// orchestrator gives it a credential from the access broker and a saved plan to apply.
//
// The runner owns every file of a job. A job comes in as values (the archive of a commit,
// the bytes of a plan, the text of a credential) and its results go back as values, so the
// runner can run in another process or on another machine than the orchestrator.
package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

// ErrStalePlan means that the state changed after the plan was saved.
var ErrStalePlan = jobspec.ErrStalePlan

// Runner runs the jobs.
type Runner struct {
	// StateRoot holds one directory of state for each environment.
	StateRoot string
	// PluginCache is shared by all jobs so that each provider downloads once.
	PluginCache string
	// Tofu is the path of the OpenTofu program. Empty means tofu on PATH, as in the runner
	// image and on the local target; the commands of the operator on AWS give the program
	// that the installer chose.
	Tofu string
	// Clanker is the path of the clanker program that the layers on AWS run for the token
	// of the EKS cluster: `clanker eks token`. Empty means this program, which is clanker in
	// the runner image and in the installer.
	Clanker string
	// WorkRoot holds the unpacked checkouts and the temporary files of the jobs.
	WorkRoot string
	// ExtraEnv is added to the environment of every job, for example TF_VAR_admin_token.
	ExtraEnv []string
	// StopGrace is how long the program of a job has to end after the context of the job
	// ended and the runner interrupted the program. Then the runner kills it. Zero means 30
	// minutes, for the commands of the operator. A runner that a launcher started has
	// TaskStopGrace, or CloudRunStopGrace on Cloud Run.
	StopGrace time.Duration

	digestOnce sync.Once
	digest     string
	dockerHost string
	helmHome   string
	unpack     sync.Mutex
}

// registryConfigText is the registry configuration of every OpenTofu job, for Helm and Docker.
// Helm's registry client reads a Helm file (HELM_REGISTRY_CONFIG, or registry/config.json
// below HELM_CONFIG_HOME, depending on the code path of the Helm provider) and then the
// Docker configuration (DOCKER_CONFIG). A file that configures no credential makes the
// client ask the native credential store of the platform, and the Docker configuration of
// the user can name the helper of Docker Desktop. On a Mac such a helper can wait for the
// keychain, so a pull from ghcr.io hangs until the Helm timeout. One entry for a name that
// never resolves configures a credential, so the client asks no helper and pulls public
// charts and images anonymously.
const registryConfigText = `{"auths": {"registry.invalid": {}}}` + "\n"

// New returns a runner that keeps its files below dir.
func New(dir string) (*Runner, error) {
	r := &Runner{
		StateRoot:   filepath.Join(dir, "state"),
		PluginCache: filepath.Join(dir, "plugin-cache"),
		WorkRoot:    filepath.Join(dir, "work"),
	}
	for _, sub := range []string{r.StateRoot, r.PluginCache, r.WorkRoot} {
		if err := os.MkdirAll(sub, 0o755); err != nil {
			return nil, fmt.Errorf("create runner directory %s: %w", sub, err)
		}
	}
	r.helmHome = filepath.Join(r.WorkRoot, "helm")
	if err := os.MkdirAll(filepath.Dir(r.registryConfig()), 0o755); err != nil {
		return nil, fmt.Errorf("create registry directory of %s: %w", r.helmHome, err)
	}
	if err := os.WriteFile(r.registryConfig(), []byte(registryConfigText), 0o644); err != nil {
		return nil, fmt.Errorf("write registry configuration %s: %w", r.registryConfig(), err)
	}
	out, err := exec.Command("docker", "context", "inspect", "--format",
		"{{.Endpoints.docker.Host}}").Output()
	if err == nil {
		r.dockerHost = strings.TrimSpace(string(out))
	}
	return r, nil
}

// registryConfig returns the file with the registry configuration of the jobs. It is where
// Helm looks below its configuration directory, and its name is the one that Docker reads.
func (r *Runner) registryConfig() string {
	return filepath.Join(r.helmHome, "registry", "config.json")
}

// Checkout is the tree of one commit that a job works on.
type Checkout struct {
	// ID names the checkout. Two jobs with the same ID share one unpacked directory, so a
	// plan and its apply run in the same place.
	ID string
	// Archive is the tree as a gzip-compressed tar file.
	Archive []byte
	// Dir is a directory that holds the tree already. The command line uses it for a
	// checkout of the repository. When it is set, ID and Archive are not used.
	Dir string
}

// Job is one OpenTofu run.
type Job struct {
	Env      string
	Cloud    string
	Layer    string
	Checkout Checkout
	// KubeConfig is the text of the credential file from the access broker. It is empty
	// when the layer needs no cluster credential.
	KubeConfig string
	// AWS is the AWS credential from the access broker. It is nil when the job has none.
	AWS *jobspec.AWSSession
	// GCP is the Google Cloud access token from the access broker. It is nil when the job
	// has none. It is only in the environment of OpenTofu.
	GCP *jobspec.GCPToken
	// Backend holds the settings of a remote state backend, as `tofu init -backend-config`
	// takes them. When it is empty the state is a file in the state directory.
	Backend map[string]string
	// LocalState keeps the state of a job on a cloud target in the state directory, with
	// the local backend. The stack must then have a local backend: the commands of the
	// operator give layer 00-bootstrap one with an override file in a copy of the stack,
	// while the bucket that the layer creates does not hold its state.
	LocalState bool
	// DataDir is the directory for the working data of OpenTofu (TF_DATA_DIR), which
	// records the backend. Empty: the directory .terraform of the stack, or for the
	// commands of the operator a directory below the work directory of the runner.
	DataDir string
	// Vars are given with -var to an apply or a destroy without a saved plan, so they
	// replace the values of terraform.tfvars. Only the commands of the operator set them.
	Vars map[string]string
	Log  io.Writer
}

// StateDir returns the state directory of an environment.
func (r *Runner) StateDir(env string) string { return filepath.Join(r.StateRoot, env) }

// StatePath returns the state file of a layer in the state directory: the state of every
// layer on the local target, and of layer 00-bootstrap on a cloud while it is local.
func (r *Runner) StatePath(env, layer string) string {
	return filepath.Join(r.StateDir(env), layer+".tfstate")
}

// checkoutDir returns the directory with the tree of the checkout. It unpacks the archive
// on the first use of an ID.
func (r *Runner) checkoutDir(c Checkout) (string, error) {
	if c.Dir != "" {
		return c.Dir, nil
	}
	if c.ID == "" || strings.Contains(c.ID, "..") || filepath.IsAbs(c.ID) {
		return "", fmt.Errorf("the checkout ID %q is not valid", c.ID)
	}
	r.unpack.Lock()
	defer r.unpack.Unlock()
	dir := filepath.Join(r.WorkRoot, "checkouts", filepath.FromSlash(c.ID))
	marker := filepath.Join(dir, ".complete")
	if _, err := os.Stat(marker); err == nil {
		return dir, nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", fmt.Errorf("remove incomplete checkout %s: %w", dir, err)
	}
	if err := untar(c.Archive, dir); err != nil {
		return "", fmt.Errorf("unpack checkout %s: %w", c.ID, err)
	}
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		return "", fmt.Errorf("mark checkout %s as complete: %w", c.ID, err)
	}
	return dir, nil
}

// outside reports whether a clean relative path leads out of its directory with "..".
func outside(name string) bool {
	return name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator))
}

// entryName returns the clean name of an archive entry, relative to the directory of the
// archive. It refuses a name outside that directory: an absolute name, or a name that leads
// out of it with "..".
func entryName(header string) (string, error) {
	name := filepath.Clean(header)
	if filepath.IsAbs(name) || outside(name) {
		return "", fmt.Errorf("the archive has an entry outside its directory: %q", header)
	}
	return name, nil
}

// extractEntry writes one entry of the archive to name below root. It writes a file or a
// link, and skips each other type of entry. The root refuses a name that a link leads out
// of the directory.
func extractEntry(root *os.Root, reader *tar.Reader, header *tar.Header, name string) error {
	switch header.Typeflag {
	case tar.TypeReg:
		content, err := io.ReadAll(reader)
		if err != nil {
			return fmt.Errorf("read %s from the archive: %w", header.Name, err)
		}
		mode := os.FileMode(0o644)
		if header.Mode&0o111 != 0 {
			mode = 0o755
		}
		if err := root.WriteFile(name, content, mode); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	case tar.TypeSymlink:
		if err := root.Symlink(header.Linkname, name); err != nil {
			return fmt.Errorf("link %s: %w", name, err)
		}
	}
	return nil
}

// unpack writes each entry of the archive below root. It checks the name of each entry
// before it creates anything for that entry.
func unpack(reader *tar.Reader, root *os.Root) error {
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the archive: %w", err)
		}
		name, err := entryName(header.Name)
		if err != nil {
			return err
		}
		if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return fmt.Errorf("create %s: %w", filepath.Dir(name), err)
		}
		if err := extractEntry(root, reader, header, name); err != nil {
			return err
		}
	}
}

// checkLinks refuses a link below dir that leads to nothing, or to a file or a directory
// outside dir. The unpack writes only inside dir, but the programs of a job follow the links
// of the checkout, and a chain of links can lead out where each link alone stays inside.
func checkLinks(dir string) error {
	top, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", dir, err)
	}
	return filepath.WalkDir(top, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		name, _ := filepath.Rel(top, path)
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("the archive has a link %s that leads to nothing: %w", name, err)
		}
		if rel, err := filepath.Rel(top, target); err != nil || outside(rel) {
			return fmt.Errorf("the archive has a link %s that leads outside its directory", name)
		}
		return nil
	})
}

// untar unpacks a gzip-compressed tar archive into dir. It writes only inside dir, and it
// refuses an archive with a link that leads out of dir.
func untar(archive []byte, dir string) error {
	unzipped, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("open the archive: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	defer root.Close()
	if err := unpack(tar.NewReader(unzipped), root); err != nil {
		return err
	}
	return checkLinks(dir)
}

// credentialFile writes the text of a credential to a file that only this user can read.
// The returned function removes it. An empty text gives an empty path.
func (r *Runner) credentialFile(text string) (string, func(), error) {
	if text == "" {
		return "", func() {}, nil
	}
	dir := filepath.Join(r.WorkRoot, "credentials")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("create credential directory %s: %w", dir, err)
	}
	file, err := os.CreateTemp(dir, "*.kubeconfig")
	if err != nil {
		return "", nil, fmt.Errorf("create credential file: %w", err)
	}
	remove := func() { os.Remove(file.Name()) }
	if _, err := file.WriteString(text); err != nil {
		file.Close()
		remove()
		return "", nil, fmt.Errorf("write credential file: %w", err)
	}
	if err := file.Close(); err != nil {
		remove()
		return "", nil, fmt.Errorf("close credential file: %w", err)
	}
	return file.Name(), remove, nil
}

// run is one prepared job: where its stack is, its environment, and the arguments of
// `tofu init` that say where its state is.
type run struct {
	job     Job
	stack   string
	environ []string
	backend []string
}

func (r *Runner) prepare(j Job) (run, func(), error) {
	checkout, err := r.checkoutDir(j.Checkout)
	if err != nil {
		return run{}, nil, err
	}
	stack := filepath.Join(checkout, "platform", "stacks", j.Cloud, j.Layer)
	if _, err := os.Stat(stack); err != nil {
		return run{}, nil, fmt.Errorf("find stack for %s/%s in the checkout: %w",
			j.Env, j.Layer, err)
	}
	backend, err := r.backendConfig(j)
	if err != nil {
		return run{}, nil, err
	}
	stateLocation, err := r.stateLocation(j)
	if err != nil {
		return run{}, nil, err
	}
	kubeconfig, remove, err := r.credentialFile(j.KubeConfig)
	if err != nil {
		return run{}, nil, err
	}
	env, err := r.environ(j, stateLocation, kubeconfig)
	if err != nil {
		remove()
		return run{}, nil, err
	}
	return run{job: j, stack: stack, environ: env, backend: backend}, remove, nil
}

// LogValue is what a structured log prints: the job without its credentials. A log handler
// would otherwise print the fields of the credentials, which hold the keys.
func (j Job) LogValue() slog.Value {
	// The type without methods stops the log from asking for the value again.
	type withoutCredentials Job
	printed := withoutCredentials(j)
	printed.KubeConfig, printed.AWS, printed.GCP = "", nil, nil
	return slog.AnyValue(printed)
}

// environ returns the environment of the OpenTofu of a job.
func (r *Runner) environ(j Job, stateLocation, kubeconfig string) ([]string, error) {
	env := append(os.Environ(),
		"TF_IN_AUTOMATION=1",
		"TF_INPUT=0",
		"TF_PLUGIN_CACHE_DIR="+r.PluginCache,
		"HELM_CONFIG_HOME="+r.helmHome,
		"HELM_REGISTRY_CONFIG="+r.registryConfig(),
		"DOCKER_CONFIG="+filepath.Dir(r.registryConfig()),
	)
	if stateLocation != "" {
		env = append(env, "TF_VAR_state_location="+stateLocation)
	}
	if j.Cloud == "local" {
		env = append(env, "KIND_EXPERIMENTAL_DOCKER_NETWORK=clanker-"+j.Env)
	}
	// The variables of the job come after the values above, so they replace them.
	env = append(env, r.ExtraEnv...)
	if r.dockerHost != "" {
		env = append(env, "DOCKER_HOST="+r.dockerHost)
	}
	if j.DataDir != "" {
		env = append(env, "TF_DATA_DIR="+j.DataDir)
	}
	// After the variables of the job: the program that runs the layer gives its own path.
	// The destroy-time step of the claim of a pack runs it as CLANKER_PROGRAM.
	clanker, err := r.clankerProgram()
	if err != nil {
		return nil, err
	}
	env = append(env, "CLANKER_PROGRAM="+clanker)
	if j.Cloud == "aws" {
		env = append(env, "TF_VAR_eks_token_command="+clanker)
	}
	if kubeconfig != "" {
		env = append(env, "KUBE_CONFIG_PATH="+kubeconfig, "KUBECONFIG="+kubeconfig)
	} else {
		env = append(env, "KUBE_CONFIG_PATH=", "KUBECONFIG=/dev/null")
	}
	env = append(env, awsEnv(j.AWS)...)
	return gcpEnv(env, j.GCP), nil
}

// googleSignIn reports whether a variable gives OpenTofu or the Google SDKs a sign-in,
// which would win over the token of the job or change who acts. It is the list of
// gcpauth.Environment.
func googleSignIn(name string) bool {
	switch name {
	case "GOOGLE_OAUTH_ACCESS_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CREDENTIALS",
		"GOOGLE_CLOUD_KEYFILE_JSON", "GCLOUD_KEYFILE_JSON",
		"GOOGLE_IMPERSONATE_SERVICE_ACCOUNT", "GOOGLE_BACKEND_CREDENTIALS":
		return true
	}
	return strings.HasPrefix(name, "CLOUDSDK_")
}

// gcpEnv returns env for a job with a Google token: without any Google sign-in, and with
// the token as GOOGLE_OAUTH_ACCESS_TOKEN. A job without a token keeps env as it is.
func gcpEnv(env []string, token *jobspec.GCPToken) []string {
	if token == nil {
		return env
	}
	signedOut := make([]string, 0, len(env)+1)
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if !googleSignIn(name) {
			signedOut = append(signedOut, entry)
		}
	}
	return append(signedOut, "GOOGLE_OAUTH_ACCESS_TOKEN="+token.AccessToken)
}

// awsEnv returns the keys of the AWS session of a job as environment variables, or none
// for a job without one. The keys exist only in the environment of the programs of the
// job, which `clanker eks token` in a kubeconfig or in a layer also reads. They come last,
// so they replace keys that the runner itself has. No file holds them.
func awsEnv(session *jobspec.AWSSession) []string {
	if session == nil {
		return nil
	}
	return []string{"AWS_ACCESS_KEY_ID=" + session.AccessKeyID,
		"AWS_SECRET_ACCESS_KEY=" + session.SecretAccessKey,
		"AWS_SESSION_TOKEN=" + session.SessionToken}
}

// stateLocation returns the value of the input state_location of the stacks. With a
// backend it is the bucket of the backend. A backend with no bucket gives an empty value,
// and the variables of the job must then give it. Without a backend it is the state
// directory of the environment, which it creates. On a cloud target a local state is not
// the state location: the job gives the bucket in its variables.
func (r *Runner) stateLocation(j Job) (string, error) {
	if len(j.Backend) > 0 {
		return j.Backend["bucket"], nil
	}
	dir := r.StateDir(j.Env)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create state directory for %s: %w", j.Env, err)
	}
	if j.Cloud != "local" {
		return "", nil
	}
	return dir, nil
}

// clankerProgram returns this program for the layers: the EKS token of the layers on AWS,
// which they take from TF_VAR_eks_token_command and not with -var, because the layers that
// configure no Kubernetes provider do not declare the variable, and the destroy-time step
// of the claim of a pack, which takes it from CLANKER_PROGRAM.
func (r *Runner) clankerProgram() (string, error) {
	if r.Clanker != "" {
		return r.Clanker, nil
	}
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find the path of this program, which the layers on AWS run "+
			"for the token of the EKS cluster: %w", err)
	}
	return self, nil
}

// tofuProgram returns the OpenTofu program of the jobs.
func (r *Runner) tofuProgram() string {
	if r.Tofu == "" {
		return "tofu"
	}
	return r.Tofu
}

func (r *Runner) tofu(ctx context.Context, p run, log, capture io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, r.tofuProgram(), args...)
	cmd.Dir = p.stack
	cmd.Env = p.environ
	interruptOnStop(cmd, r.stopGrace())
	var output bytes.Buffer
	writers := []io.Writer{&output}
	if log != nil {
		fmt.Fprintf(log, "$ tofu %s\n", strings.Join(args, " "))
		writers = append(writers, log)
	}
	cmd.Stderr = io.MultiWriter(writers...)
	if capture != nil {
		cmd.Stdout = capture
	} else {
		cmd.Stdout = cmd.Stderr
	}
	err := cmd.Run()
	killLeftovers(cmd)
	if err == nil {
		return nil
	}
	text := output.String()
	if strings.Contains(text, "Saved plan is stale") {
		return fmt.Errorf("%w: tofu %s for %s/%s", ErrStalePlan, args[0], p.job.Env, p.job.Layer)
	}
	reason := failureReason(text)
	if reason == "" {
		return fmt.Errorf("tofu %s for %s/%s: %w", args[0], p.job.Env, p.job.Layer, err)
	}
	return fmt.Errorf("tofu %s for %s/%s: %w: %s", args[0], p.job.Env, p.job.Layer, err, reason)
}

// backendConfig returns the arguments of `tofu init` that say where the state of the job is.
// The stacks of the local target, and a stack with LocalState, have the local backend,
// which takes a path. A job on another target must bring the settings of its backend. On
// AWS and Google Cloud they are checked, so that a backend gets complete settings and no
// local one.
func (r *Runner) backendConfig(j Job) ([]string, error) {
	if j.LocalState && len(j.Backend) > 0 {
		return nil, fmt.Errorf("the job for %s/%s has backend settings and keeps its state in "+
			"the state directory: give one of them", j.Env, j.Layer)
	}
	if len(j.Backend) == 0 {
		if j.Cloud != "local" && !j.LocalState {
			return nil, fmt.Errorf("the job for %s/%s on %s has no backend settings: only the "+
				"stacks of the local target keep their state in the state directory", j.Env,
				j.Layer, j.Cloud)
		}
		return []string{"-backend-config=path=" + r.StatePath(j.Env, j.Layer)}, nil
	}
	check := map[string]func(map[string]string) error{"aws": checkS3Backend,
		"gcp": checkGCSBackend}[j.Cloud]
	if check != nil {
		if err := check(j.Backend); err != nil {
			return nil, fmt.Errorf("the job for %s/%s: %w", j.Env, j.Layer, err)
		}
	}
	names := make([]string, 0, len(j.Backend))
	for name := range j.Backend {
		names = append(names, name)
	}
	sort.Strings(names)
	config := make([]string, 0, len(names))
	for _, name := range names {
		config = append(config, "-backend-config="+name+"="+j.Backend[name])
	}
	return config, nil
}

func (r *Runner) init(ctx context.Context, p run) error {
	args := append([]string{"init", "-no-color", "-input=false"}, p.backend...)
	return r.tofu(ctx, p, p.job.Log, nil, args...)
}

// PlanResult is a saved plan.
type PlanResult struct {
	// Plan is the plan file of OpenTofu. Apply needs exactly these bytes.
	Plan []byte
	// JSON is the same plan in the JSON form.
	JSON []byte
	// SHA256 is the hash of Plan. It identifies exactly what an approver agrees to.
	SHA256 string
}

// planFile makes an empty temporary directory for one plan file.
func (r *Runner) planFile(layer string) (string, func(), error) {
	dir, err := os.MkdirTemp(r.WorkRoot, "plan-")
	if err != nil {
		return "", nil, fmt.Errorf("create plan directory: %w", err)
	}
	return filepath.Join(dir, layer+".tfplan"), func() { os.RemoveAll(dir) }, nil
}

// Plan runs init and plan for the layer and returns the saved plan.
func (r *Runner) Plan(ctx context.Context, j Job) (PlanResult, error) {
	p, done, err := r.prepare(j)
	if err != nil {
		return PlanResult{}, err
	}
	defer done()
	path, remove, err := r.planFile(j.Layer)
	if err != nil {
		return PlanResult{}, err
	}
	defer remove()
	if err := r.init(ctx, p); err != nil {
		return PlanResult{}, err
	}
	if err := r.tofu(ctx, p, j.Log, nil, "plan", "-no-color", "-input=false",
		"-lock-timeout=60s", "-out="+path); err != nil {
		return PlanResult{}, err
	}
	var planJSON bytes.Buffer
	if err := r.tofu(ctx, p, nil, &planJSON, "show", "-json", path); err != nil {
		return PlanResult{}, err
	}
	plan, err := os.ReadFile(path)
	if err != nil {
		return PlanResult{}, fmt.Errorf("read the saved plan of %s/%s: %w", j.Env, j.Layer, err)
	}
	return PlanResult{Plan: plan, JSON: planJSON.Bytes(), SHA256: jobspec.SHA256(plan)}, nil
}

// Apply applies a saved plan and returns the outputs of the layer. It checks first that
// the plan has the approved hash. It never makes a new plan.
func (r *Runner) Apply(ctx context.Context, j Job, plan []byte,
	wantSHA256 string) (map[string]any, error) {
	if sum := jobspec.SHA256(plan); sum != wantSHA256 {
		return nil, fmt.Errorf("apply %s/%s: plan hash %s is not the approved hash %s",
			j.Env, j.Layer, sum, wantSHA256)
	}
	p, done, err := r.prepare(j)
	if err != nil {
		return nil, err
	}
	defer done()
	path, remove, err := r.planFile(j.Layer)
	if err != nil {
		return nil, err
	}
	defer remove()
	if err := os.WriteFile(path, plan, 0o600); err != nil {
		return nil, fmt.Errorf("write the plan of %s/%s: %w", j.Env, j.Layer, err)
	}
	if err := r.init(ctx, p); err != nil {
		return nil, err
	}
	if err := r.tofu(ctx, p, j.Log, nil, "apply", "-no-color", "-input=false",
		"-lock-timeout=60s", path); err != nil {
		return nil, err
	}
	return r.outputs(ctx, p)
}

// outputs returns the outputs of the layer that are not sensitive. `tofu output -json`
// reads them from the backend of the job, so a bucket gives them as a local file does. It
// prints the sensitive values too, so what it prints goes to no log.
func (r *Runner) outputs(ctx context.Context, p run) (map[string]any, error) {
	var printed bytes.Buffer
	if err := r.tofu(ctx, p, p.job.Log, &printed, "output", "-json"); err != nil {
		return nil, err
	}
	var all map[string]struct {
		Value     any  `json:"value"`
		Sensitive bool `json:"sensitive"`
	}
	if err := json.Unmarshal(printed.Bytes(), &all); err != nil {
		return nil, fmt.Errorf("decode the outputs of %s/%s: %w", p.job.Env, p.job.Layer, err)
	}
	outputs := make(map[string]any, len(all))
	for name, output := range all {
		if !output.Sensitive {
			outputs[name] = output.Value
		}
	}
	return outputs, nil
}

// Destroy removes every resource of a layer. Only the CLI teardown of the local target calls
// it; on AWS the teardown destroys through GuardedApply. The teardown gives the stack
// directories of the sources, which all data directories share. Thus the working data of
// OpenTofu, which records the backend, stays out of the stack directory.
func (r *Runner) Destroy(ctx context.Context, j Job) error {
	p, done, err := r.prepare(r.withOperatorDataDir(j))
	if err != nil {
		return err
	}
	defer done()
	if err := r.init(ctx, p); err != nil {
		return err
	}
	args := append([]string{"destroy", "-no-color", "-input=false", "-auto-approve"},
		varArgs(j.Vars)...)
	return r.tofu(ctx, p, j.Log, nil, args...)
}

// ApplyDirect plans and applies a layer in one step with the credentials of the operator,
// and returns the outputs of the layer. Only `clanker bootstrap` of the local target calls
// it, for layer 00-bootstrap. On AWS the operator applies through GuardedApply.
func (r *Runner) ApplyDirect(ctx context.Context, j Job) (map[string]any, error) {
	p, done, err := r.prepare(j)
	if err != nil {
		return nil, err
	}
	defer done()
	if err := r.init(ctx, p); err != nil {
		return nil, err
	}
	args := append([]string{"apply", "-no-color", "-input=false", "-auto-approve"},
		varArgs(j.Vars)...)
	if err := r.tofu(ctx, p, j.Log, nil, args...); err != nil {
		return nil, err
	}
	return r.outputs(ctx, p)
}

// RunbookJob is one run of a script from the runbooks repository.
type RunbookJob struct {
	Env string
	// Checkout is the runbooks repository at the commit of the work item.
	Checkout Checkout
	// Name is the name of the script in the jobs directory, without ".sh".
	Name       string
	Params     map[string]string
	KubeConfig string
	// AWS is the AWS session of the grant of the run. It is nil when the run has none. On
	// AWS the kubeconfig gets its tokens with it.
	AWS *jobspec.AWSSession
	// Namespace and DataNamespace are the targets of the environment: the namespace of the
	// application, and the namespace of its data services or "" when there is none.
	Namespace     string
	DataNamespace string
	Log           io.Writer
}

// Runbook runs the script with the credential, the AWS session, the targets and the
// parameters in its environment. It returns the outputs that the script wrote to the file
// that OUTPUT_FILE names, one "name=value" on each line. The core checks them against the
// definition of the runbook.
func (r *Runner) Runbook(ctx context.Context, j RunbookJob) (map[string]any, error) {
	checkout, err := r.checkoutDir(j.Checkout)
	if err != nil {
		return nil, err
	}
	script := filepath.Join(checkout, "jobs", j.Name+".sh")
	if _, err := os.Stat(script); err != nil {
		return nil, fmt.Errorf("runbook %s is not in the checkout %s", j.Name, j.Checkout.ID)
	}
	kubeconfig, remove, err := r.credentialFile(j.KubeConfig)
	if err != nil {
		return nil, err
	}
	defer remove()
	outputFile, removeOutputs, err := r.outputFile()
	if err != nil {
		return nil, fmt.Errorf("runbook %s: %w", j.Name, err)
	}
	defer removeOutputs()
	cmd := exec.CommandContext(ctx, "bash", script)
	cmd.Env = append(os.Environ(), "KUBECONFIG="+kubeconfig, "STATE_DIR="+r.StateDir(j.Env),
		"OUTPUT_FILE="+outputFile, "TARGET_APPLICATION="+j.Namespace,
		"TARGET_DATA="+j.DataNamespace)
	cmd.Env = append(cmd.Env, paramEnv(j.Params)...)
	cmd.Env = append(cmd.Env, awsEnv(j.AWS)...)
	cmd.Stdout, cmd.Stderr = j.Log, j.Log
	interruptOnStop(cmd, r.stopGrace())
	err = cmd.Run()
	killLeftovers(cmd)
	if err != nil {
		return nil, fmt.Errorf("runbook %s: %w", j.Name, err)
	}
	raw, err := os.ReadFile(outputFile)
	if err != nil {
		return nil, fmt.Errorf("read the outputs of runbook %s: %w", j.Name, err)
	}
	outputs, err := parseOutputs(string(raw))
	if err != nil {
		return nil, fmt.Errorf("runbook %s: %w", j.Name, err)
	}
	return outputs, nil
}

// outputFile makes the empty file that a script writes its outputs to. The returned
// function removes it.
func (r *Runner) outputFile() (string, func(), error) {
	file, err := os.CreateTemp(r.WorkRoot, "outputs-*")
	if err != nil {
		return "", nil, fmt.Errorf("create the output file: %w", err)
	}
	remove := func() { os.Remove(file.Name()) }
	if err := file.Close(); err != nil {
		remove()
		return "", nil, fmt.Errorf("close the output file: %w", err)
	}
	return file.Name(), remove, nil
}

// paramEnv gives each parameter as PARAM_<NAME> in upper case, in the order of the names.
func paramEnv(params map[string]string) []string {
	names := make([]string, 0, len(params))
	for name := range params {
		names = append(names, name)
	}
	sort.Strings(names)
	env := make([]string, 0, len(names))
	for _, name := range names {
		env = append(env, "PARAM_"+strings.ToUpper(name)+"="+params[name])
	}
	return env
}

// parseOutputs reads the lines "name=value" of an output file. An empty line is skipped.
func parseOutputs(text string) (map[string]any, error) {
	outputs := map[string]any{}
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		name, value, found := strings.Cut(line, "=")
		if !found || name == "" {
			return nil, fmt.Errorf("the output line %q is not name=value", line)
		}
		if _, twice := outputs[name]; twice {
			return nil, fmt.Errorf("the output %q is written twice", name)
		}
		outputs[name] = value
	}
	return outputs, nil
}

// Kubectl runs one kubectl command with the credential and returns what it printed. The
// output comes back also when the command fails. session is the AWS session of the
// grant, or nil: on AWS the kubeconfig gets its tokens with it.
func (r *Runner) Kubectl(ctx context.Context, kubeConfig string, session *jobspec.AWSSession,
	args ...string) ([]byte, error) {
	path, remove, err := r.credentialFile(kubeConfig)
	if err != nil {
		return nil, err
	}
	defer remove()
	cmd := exec.CommandContext(ctx, "kubectl", append([]string{"--kubeconfig", path}, args...)...)
	cmd.Env = append(os.Environ(), awsEnv(session)...)
	interruptOnStop(cmd, readStopGrace)
	out, err := cmd.CombinedOutput()
	killLeftovers(cmd)
	return out, err
}

// ToolDigest identifies the exact tool versions that run jobs. It stands in for the digest of
// the Nix-built runner image until that image runs the jobs.
func (r *Runner) ToolDigest() string {
	r.digestOnce.Do(func() {
		h := sha256.New()
		for _, args := range [][]string{
			{r.tofuProgram(), "version"}, {"helm", "version", "--short"},
			{"kubectl", "version", "--client"},
		} {
			out, err := exec.Command(args[0], args[1:]...).Output()
			if err != nil {
				fmt.Fprintf(h, "%s: unavailable\n", args[0])
				continue
			}
			h.Write(out)
		}
		r.digest = "tools-sha256:" + hex.EncodeToString(h.Sum(nil))[:32]
	})
	return r.digest
}
