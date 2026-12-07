package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"

	"golang.org/x/oauth2"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	secretmanager "google.golang.org/api/secretmanager/v1"
	storage "google.golang.org/api/storage/v1"

	"github.com/statik/site-reliability-clanker/internal/gcpauth"
	"github.com/statik/site-reliability-clanker/internal/gcpsecrets"
	"github.com/statik/site-reliability-clanker/internal/gcptarget"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/runner"
	"github.com/statik/site-reliability-clanker/internal/setup"
)

// gcpBootstrapEnv holds the outputs of layer 00-bootstrap on Google Cloud, as
// CLANKER_AWS_BOOTSTRAP does on AWS: what `tofu output -json` prints for that layer. It is the
// secret clanker-<env>-CLANKER_GCP_BOOTSTRAP of Secret Manager, which the core reads with its
// other settings (internal/gcpsecrets).
const gcpBootstrapEnv = "CLANKER_GCP_BOOTSTRAP"

var (
	// gcpProjectID is the ID of a Google Cloud project without the domain of an older one:
	// the names of the buckets of 00-bootstrap start with it.
	gcpProjectID = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	// gcpRegionName is the name of a Google Cloud region, such as us-central1.
	gcpRegionName = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
)

// gcpTarget is an environment on Google Cloud as the commands of the operator see it: the
// project and the region, the Google Cloud sign-in of this machine, and the bucket that holds
// the state of the layers.
type gcpTarget struct {
	o       options
	project string
	region  string
	// withoutDenyGuard is the choice of --deny-guard=false: 00-bootstrap makes no IAM deny
	// policy for the agent identities.
	withoutDenyGuard bool
	tokens           oauth2.TokenSource
	// apis is the address of a stand-in for the Google APIs, or "" for Google.
	apis   string
	bucket string
	out    io.Writer
}

// gcpTargetOf checks the flags of bootstrap and destroy on Google Cloud, before any call.
func gcpTargetOf(o options, out io.Writer) (gcpTarget, error) {
	if o.env == "local" {
		return gcpTarget{}, errors.New("name the environment: --env NAME")
	}
	if err := setup.CheckGCPEnv(o.env); err != nil {
		return gcpTarget{}, err
	}
	project := o.install.gcp.project
	if !gcpProjectID.MatchString(project) {
		return gcpTarget{}, fmt.Errorf("%q is not the ID of a Google Cloud project: give "+
			"--project ID", project)
	}
	if !gcpRegionName.MatchString(o.region) {
		return gcpTarget{}, fmt.Errorf("%q is not a Google Cloud region: give --region, such "+
			"as us-central1", o.region)
	}
	without, err := withoutDenyGuard(o.install.gcp.denyGuard)
	if err != nil {
		return gcpTarget{}, err
	}
	return gcpTarget{o: o, project: project, region: o.region, withoutDenyGuard: without,
		bucket: gcpStateBucket(project, o.env), out: out}, nil
}

// openGCPTarget checks the flags and the sign-in, and returns the target with the runner of
// its layers. The sign-in is the one of `clanker install --cloud gcp` (gcpTokens).
func openGCPTarget(ctx context.Context, o options, out io.Writer) (gcpTarget,
	*runner.Runner, error) {
	t, err := gcpTargetOf(o, out)
	if err != nil {
		return gcpTarget{}, nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return gcpTarget{}, nil, fmt.Errorf("find the home directory for the Google Cloud "+
			"sign-in: %w", err)
	}
	if t.tokens, err = gcpTokens(ctx, os.Getenv, home); err != nil {
		return gcpTarget{}, nil, err
	}
	if _, err := t.tokens.Token(); err != nil {
		return gcpTarget{}, nil, fmt.Errorf("the Google Cloud sign-in gives no access token: "+
			"%w. Sign in with `clanker gcp login`, then run the command again", err)
	}
	google, err := gcpauth.New(home)
	if err != nil {
		return gcpTarget{}, nil, err
	}
	t.apis = google.Endpoints.APIs
	r, err := jobRunner(ctx, o, out)
	if err != nil {
		return gcpTarget{}, nil, err
	}
	return t, r, nil
}

// gcpStateBucket is the bucket that layer 00-bootstrap creates for the state of the layers.
// Its name follows the evidence and the backup buckets of the layer,
// <project>-<env>-evidence and <project>-<env>-backup.
func gcpStateBucket(project, env string) string { return project + "-" + env + "-state" }

// operator returns the steps of bootstrap and destroy on the target.
func (t gcpTarget) operator(r *runner.Runner) operator {
	return operator{target: t, o: t.o, r: r, cloud: setup.TargetGCP, bucket: t.bucket,
		signedIn: "the Google Cloud sign-in of this machine", out: t.out}
}

// coreAccount is the service account of the core, which the home stack names
// clanker-<env>-core: the only member that mints tokens for the agent identities, and the
// only reader of the setting.
func (t gcpTarget) coreAccount() string {
	return "clanker-" + t.o.env + "-core@" + t.project + ".iam.gserviceaccount.com"
}

// vars are the inputs that a job gives to each layer on Google Cloud (platform/CONTRACT.md).
func (t gcpTarget) vars() map[string]string {
	return map[string]string{"env_name": t.o.env, "state_location": t.bucket,
		"region": t.region, "project_id": t.project}
}

// bootstrapVars are the inputs of 00-bootstrap: the account of the core as the broker, and
// deny_guard = false when the person chose to run without the deny policy.
func (t gcpTarget) bootstrapVars() map[string]string {
	vars := t.vars()
	vars["broker_principal"] = "serviceAccount:" + t.coreAccount()
	if t.withoutDenyGuard {
		vars["deny_guard"] = "false"
	}
	return vars
}

// backend is the gcs backend of a layer: the prefix <env>/<layer> in the bucket.
func (t gcpTarget) backend(layer string) map[string]string {
	return runner.GCSBackend(t.bucket, t.o.env, layer)
}

// clientOptions are the options of a client of a Google API: the sign-in, the project as the
// quota project, and the stand-in at prefix when there is one.
func (t gcpTarget) clientOptions(prefix string) []option.ClientOption {
	options := []option.ClientOption{option.WithTokenSource(t.tokens),
		option.WithQuotaProject(t.project), option.WithUserAgent("clanker")}
	if t.apis != "" {
		options = append(options, option.WithEndpoint(t.apis+prefix))
	}
	return options
}

// stateInBucket asks the JSON API of Cloud Storage for the object of the state of
// 00-bootstrap, <env>/00-bootstrap/default.tfstate. Cloud Storage answers 404 for a bucket
// that does not exist too.
func (t gcpTarget) stateInBucket(ctx context.Context) (bool, error) {
	object := t.o.env + "/" + bootstrapLayer + "/default.tfstate"
	service, err := storage.NewService(ctx, t.clientOptions("/storage/v1/")...)
	if err != nil {
		return false, fmt.Errorf("make the client of Cloud Storage: %w", err)
	}
	_, err = service.Objects.Get(t.bucket, object).Fields("name").Context(ctx).Do()
	var answer *googleapi.Error
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &answer) && answer.Code == http.StatusNotFound:
		return false, nil
	}
	return false, fmt.Errorf("check whether the bucket %s holds the state of %s: %w",
		t.bucket, bootstrapLayer, err)
}

// guard is setup.GuardGCPLayerPlan: the plan changes only resources with the label of the
// environment, their parts, and resources with the names of the environment.
func (t gcpTarget) guard(plan []byte, layer, title string) (setup.PlanSummary, error) {
	return setup.GuardGCPLayerPlan(plan, t.o.env, layer, title)
}

// checkOutputs refuses outputs that the control plane does not read as CLANKER_GCP_BOOTSTRAP.
func (t gcpTarget) checkOutputs(text string) error {
	if _, err := gcptarget.ParseBootstrap(text); err != nil {
		return fmt.Errorf("the outputs of %s are not a valid %s: %w", bootstrapLayer,
			gcpBootstrapEnv, err)
	}
	return nil
}

// signIn gives the job the access token of the Google Cloud sign-in, as each run of
// OpenTofu of the installer gets it. The runner puts it into the environment of OpenTofu as
// GOOGLE_OAUTH_ACCESS_TOKEN and leaves out every other Google sign-in of this machine, the
// list of gcpauth.Environment. Each job asks the sign-in again, so a long destroy gets a
// token that has not ended.
func (t gcpTarget) signIn(j runner.Job) (runner.Job, error) {
	token, err := t.tokens.Token()
	if err != nil {
		return j, fmt.Errorf("get an access token of the Google Cloud sign-in for OpenTofu: %w",
			err)
	}
	j.GCP = &jobspec.GCPToken{AccessToken: token.AccessToken, Expires: token.Expiry}
	return j, nil
}

// teardownSteps refuses a destroy while layer 20-cluster has resources: the steps in a GKE
// cluster around the destroy of 40-platform are not built (#388). Without a cluster, no
// layer needs a step.
func (t gcpTarget) teardownSteps(_ context.Context, found survey,
	_ func(context.Context) ([]byte, error)) (clusterSteps, error) {
	if count := found.resources[clusterLayer]; count > 0 {
		return clusterSteps{}, fmt.Errorf("layer %s of %s has %d resources: `clanker destroy "+
			"--cloud gcp` does not run the steps in a GKE cluster around the destroy of %s "+
			"yet. Nothing was destroyed", clusterLayer, t.o.env, count, pack.TargetsLayer)
	}
	return clusterSteps{out: t.out, timeout: teardownTimeout}, nil
}

// setting is CLANKER_GCP_BOOTSTRAP in Secret Manager, which only the core reads.
func (t gcpTarget) setting() gcpsecrets.Setting {
	return gcpsecrets.Setting{Project: t.project, Region: t.region, Env: t.o.env,
		Name: gcpBootstrapEnv, Reader: "serviceAccount:" + t.coreAccount(),
		Labels: map[string]string{gcpEnvLabel: t.o.env, "clanker_layer": bootstrapLayer}}
}

func (t gcpTarget) secretManager(ctx context.Context) (*secretmanager.Service, error) {
	service, err := secretmanager.NewService(ctx, t.clientOptions("/secretmanager/")...)
	if err != nil {
		return nil, fmt.Errorf("make the client of Secret Manager: %w", err)
	}
	return service, nil
}

// writeSetting prints the setting CLANKER_GCP_BOOTSTRAP and writes it to Secret Manager as
// the home stack writes the settings of the core: the secret
// clanker-<env>-CLANKER_GCP_BOOTSTRAP, with its replica in the region, which only the service
// account of the core reads. A run that gives the same outputs adds no version.
func (t gcpTarget) writeSetting(ctx context.Context, setting []byte) error {
	s := t.setting()
	fmt.Fprintf(t.out, "\nThe setting %s of the control plane. It holds no secret:\n%s\n",
		gcpBootstrapEnv, setting)
	service, err := t.secretManager(ctx)
	if err != nil {
		return err
	}
	added, err := gcpsecrets.Write(ctx, service, s, setting)
	if err != nil {
		return fmt.Errorf("write the setting %s to Secret Manager: %w", gcpBootstrapEnv, err)
	}
	if !added {
		fmt.Fprintf(t.out, "\nThe secret %s of Secret Manager holds it already.\n", s.ID())
		return nil
	}
	fmt.Fprintf(t.out, "\nWritten to Secret Manager as the secret %s, which only %s reads.\n",
		s.ID(), t.coreAccount())
	return nil
}

// removeSetting deletes the secret of CLANKER_GCP_BOOTSTRAP after the destroy of
// 00-bootstrap, whose outputs it held.
func (t gcpTarget) removeSetting(ctx context.Context) error {
	service, err := t.secretManager(ctx)
	if err != nil {
		return err
	}
	s := t.setting()
	deleted, err := gcpsecrets.Delete(ctx, service, s)
	if err != nil {
		return fmt.Errorf("delete the setting %s: %w", gcpBootstrapEnv, err)
	}
	if deleted {
		fmt.Fprintf(t.out, "\nDeleted the secret %s of Secret Manager, which held the outputs "+
			"of %s.\n", s.ID(), bootstrapLayer)
	}
	return nil
}

// bootstrapGCP applies layer 00-bootstrap on Google Cloud with the Google Cloud sign-in of
// this machine, moves its state into the bucket that it creates, and writes the setting
// CLANKER_GCP_BOOTSTRAP to Secret Manager.
func bootstrapGCP(ctx context.Context, o options, out io.Writer) error {
	t, r, err := openGCPTarget(ctx, o, out)
	if err != nil {
		return err
	}
	return t.operator(r).bootstrap(ctx)
}

// destroyGCP destroys each layer of an environment on Google Cloud that has resources, from
// 50-app down to 10-network, while no cluster exists, then moves the state of 00-bootstrap
// out of its bucket, destroys it and deletes the setting CLANKER_GCP_BOOTSTRAP. It reads the
// state of every layer first, and destroys nothing when one cannot be read.
func destroyGCP(ctx context.Context, o options, out io.Writer) error {
	t, r, err := openGCPTarget(ctx, o, out)
	if err != nil {
		return err
	}
	found, err := t.operator(r).destroy(ctx)
	if err != nil {
		return err
	}
	if err := t.removeSetting(ctx); err != nil {
		return err
	}
	fmt.Fprintf(out, "\n%s\n", found.result(o.env))
	return nil
}
