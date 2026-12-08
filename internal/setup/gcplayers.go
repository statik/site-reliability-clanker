package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/oauth2"
	storage "google.golang.org/api/storage/v1"

	"github.com/statik/site-reliability-clanker/internal/gcpsurvey"
	"github.com/statik/site-reliability-clanker/internal/tofu"
)

// GCPLayerRequest names an environment on Google Cloud for the commands of its layers.
type GCPLayerRequest struct {
	Env     string
	Project string
	Region  string
	// WithoutDenyGuard is the choice to run without the IAM deny policy of 00-bootstrap.
	WithoutDenyGuard bool
	// Tokens is the sign-in of the person, and APIs the address of a stand-in for the Google
	// APIs, or "" for Google.
	Tokens oauth2.TokenSource
	APIs   string
	// DataDir holds the copies of the layers and the local state of 00-bootstrap.
	DataDir string
	// Tofu is the OpenTofu that the installer chose for the run, with its plugin cache.
	Tofu tofu.Program
	Log  io.Writer
}

// GCPLayers applies, checks and destroys the layers of an environment on Google Cloud with
// the sign-in of the person. The installer, `clanker bootstrap --cloud gcp` and `clanker
// destroy --cloud gcp` run the same code (cmd/clanker).
type GCPLayers interface {
	// Bootstrap applies 00-bootstrap, moves its state into the state bucket that it makes,
	// and adds its outputs as a version of the secret of CLANKER_GCP_BOOTSTRAP.
	Bootstrap(ctx context.Context, request GCPLayerRequest) error
	// Check reads the state of each layer and refuses what Destroy refuses. It changes
	// nothing in the project.
	Check(ctx context.Context, request GCPLayerRequest) error
	// Destroy destroys each layer above 00-bootstrap that has resources, the top one first,
	// then 00-bootstrap, and destroys the versions of the secret of CLANKER_GCP_BOOTSTRAP.
	Destroy(ctx context.Context, request GCPLayerRequest) error
}

// GCPStateBucket is the bucket that layer 00-bootstrap makes for the state of the layers of
// an environment. Its name follows the evidence and the backup buckets of the layer,
// <project>-<env>-evidence and <project>-<env>-backup.
func GCPStateBucket(project, env string) string { return project + "-" + env + "-state" }

// gcpBootstrapBuckets are the buckets that 00-bootstrap makes.
func gcpBootstrapBuckets(project, env string) []string {
	prefix := project + "-" + env + "-"
	return []string{GCPStateBucket(project, env), prefix + "evidence", prefix + "backup"}
}

// layerRequest names the environment of the run for its layers.
func (r *gcpRun) layerRequest() GCPLayerRequest {
	guard := r.record.DenyGuard
	return GCPLayerRequest{Env: r.in.Env, Project: r.vars.Project, Region: r.vars.Region,
		WithoutDenyGuard: guard != nil && !guard.Enabled, Tokens: r.Tokens, APIs: r.APIs,
		DataDir: r.home.layers(), Tofu: r.stack.opentofu, Log: r.out}
}

func (r *gcpRun) layers() (GCPLayers, error) {
	if r.Layers == nil {
		return nil, errors.New("the installer has no runner of the layers")
	}
	return r.Layers, nil
}

// bootstrapLayers applies layer 00-bootstrap before the core starts, so that the core reads
// CLANKER_GCP_BOOTSTRAP at its first start and plans the layers above it. A run on an
// installation applies the layer with its state in the bucket, and adds no version when the
// outputs did not change.
func (r *gcpRun) bootstrapLayers(ctx context.Context) error {
	layers, err := r.layers()
	if err != nil {
		return err
	}
	return layers.Bootstrap(ctx, r.layerRequest())
}

// localBootstrapState is the state of 00-bootstrap on this machine before it moves into the
// bucket, and after it moves back for its destroy.
func (r *gcpRun) localBootstrapState() string {
	return filepath.Join(r.home.layers(), "state", r.in.Env, "00-bootstrap.tfstate")
}

// layerState reports whether a layer of the environment can have state: the state bucket
// exists, or this machine holds the state of 00-bootstrap. Without either, no layer exists.
func (r *gcpRun) layerState(ctx context.Context) (bool, error) {
	local := r.localBootstrapState()
	_, err := os.Stat(local)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("check the state file %s: %w", local, err)
	}
	service, err := storage.NewService(ctx, r.options("/storage/v1/")...)
	if err != nil {
		return false, fmt.Errorf("make the client of Cloud Storage: %w", err)
	}
	bucket := GCPStateBucket(r.vars.Project, r.in.Env)
	_, err = service.Buckets.Get(bucket).Fields("name").Context(ctx).Do()
	switch {
	case err == nil:
		return true, nil
	case googleStatus(err) == http.StatusNotFound:
		r.log("No layer exists: the state bucket %s does not exist, and %s does not exist.",
			bucket, local)
		return false, nil
	}
	return false, fmt.Errorf("check the state bucket %s: %w", bucket, err)
}

// checkLayers reads the state of each layer before the removal stops anything, and refuses
// what the destroy of the layers would refuse.
func (r *gcpRun) checkLayers(ctx context.Context) error {
	exists, err := r.layerState(ctx)
	if err != nil || !exists {
		return err
	}
	layers, err := r.layers()
	if err != nil {
		return err
	}
	return layers.Check(ctx, r.layerRequest())
}

// destroyLayers destroys the layers of the environment with the sign-in of the person,
// after the core and the runners stopped and before the home goes: the destroy of
// 00-bootstrap removes the bindings of the core on the agent identities.
func (r *gcpRun) destroyLayers(ctx context.Context) error {
	exists, err := r.layerState(ctx)
	if err != nil || !exists {
		return err
	}
	layers, err := r.layers()
	if err != nil {
		return err
	}
	return layers.Destroy(ctx, r.layerRequest())
}

// checkRights asks Google whether the person has each permission that the run needs, on the
// project and on the state bucket of the environment, before the run changes anything.
func (r *gcpRun) checkRights(ctx context.Context, run gcpsurvey.Use) error {
	services, err := gcpsurvey.NewServices(ctx, r.Tokens, nil, r.vars.Project, r.APIs)
	if err != nil {
		return err
	}
	bucket := GCPStateBucket(r.vars.Project, r.in.Env)
	rights, err := gcpsurvey.Lacking(ctx, services, r.vars.Project, bucket, run)
	if err != nil {
		return fmt.Errorf("test the permissions of the sign-in on the project %s: %w",
			r.vars.Project, err)
	}
	if len(rights.Lacking) > 0 {
		return fmt.Errorf("the sign-in lacks %d permissions on the project %s that the run "+
			"needs: %s. Get a role that holds them (platform/stacks/gcp/permissions.yaml lists "+
			"what the person needs), then run it again. This run changed nothing",
			len(rights.Lacking), r.vars.Project, strings.Join(rights.Lacking, ", "))
	}
	if len(rights.NotTested) > 0 {
		r.log("Not tested: %s. The state bucket %s does not exist yet. An owner or an editor "+
			"of the project gets them on the bucket that they make, through its default policy; "+
			"a custom role without them fails at the step that writes the bucket.",
			strings.Join(rights.NotTested, ", "), bucket)
	}
	r.log("The sign-in has each permission that the run needs and that Google tested.")
	return nil
}
