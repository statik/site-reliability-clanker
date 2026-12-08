package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/runner"
	"github.com/statik/site-reliability-clanker/internal/setup"
)

// stateBucketModule starts the address of each resource of the state bucket in the state
// of layer 00-bootstrap (module "state_bucket" in platform/stacks/<cloud>/00-bootstrap).
const stateBucketModule = "module.state_bucket."

// layerTarget is what `clanker bootstrap` and `clanker destroy` need to know of a cloud: the
// inputs and the state backend of the layers, where the state of 00-bootstrap is, the guard
// of a plan, the setting of the outputs of 00-bootstrap, the sign-in of OpenTofu and the
// steps in the cluster around a destroy. operator runs the steps that the clouds share.
type layerTarget interface {
	// vars are the inputs that a job gives each layer (platform/CONTRACT.md).
	vars() map[string]string
	// bootstrapVars are vars with the inputs that only 00-bootstrap has.
	bootstrapVars() map[string]string
	// backend returns the settings of the state backend of a layer in the bucket.
	backend(layer string) map[string]string
	// stateInBucket reports whether the bucket holds the state of 00-bootstrap. A bucket
	// that does not exist holds none.
	stateInBucket(ctx context.Context) (bool, error)
	// guard checks a plan of a layer in the JSON of `tofu show -json`.
	guard(plan []byte, layer, title string) (setup.PlanSummary, error)
	// checkOutputs checks what `tofu output -json` prints for 00-bootstrap with the check
	// that the control plane makes of the setting at each start.
	checkOutputs(text string) error
	// writeSetting prints the outputs of 00-bootstrap and writes them as a setting of the
	// control plane.
	writeSetting(ctx context.Context, setting []byte) error
	// signIn gives a job the sign-in of the person for OpenTofu, just before it runs.
	signIn(j runner.Job) (runner.Job, error)
	// teardownSteps returns the steps in the cluster around the destroy of 40-platform. It
	// runs before any destroy. clusterOutputs reads what `tofu output -json` prints for
	// 20-cluster.
	teardownSteps(ctx context.Context, found survey,
		clusterOutputs func(context.Context) ([]byte, error)) (clusterSteps, error)
}

// operator runs `clanker bootstrap` and `clanker destroy` on a cloud with the sign-in of the
// person: the steps that AWS and Google Cloud share. target holds what differs.
type operator struct {
	target layerTarget
	o      options
	r      *runner.Runner
	// cloud is the directory of the stacks of the cloud below platform/stacks.
	cloud string
	// bucket holds the state of the layers. signedIn names the sign-in in what the command
	// prints.
	bucket   string
	signedIn string
	// out gets what the command prints and the output of OpenTofu.
	out io.Writer
}

// layerJob returns a job for a layer above 00-bootstrap, with its state in the bucket.
func (op operator) layerJob(layer string, log io.Writer) runner.Job {
	return runner.Job{Env: op.o.env, Cloud: op.cloud, Layer: layer,
		Checkout: runner.Checkout{Dir: op.o.sourceDir},
		Backend:  op.target.backend(layer), Vars: op.target.vars(), Log: log}
}

// bootstrapJobs returns the two jobs of layer 00-bootstrap in the copy: with its state in
// the bucket, and with its state in the state directory.
func (op operator) bootstrapJobs(w workCopy, log io.Writer) (runner.Job, runner.Job) {
	inBucket := runner.Job{Env: op.o.env, Cloud: op.cloud, Layer: bootstrapLayer,
		Checkout: runner.Checkout{Dir: w.source}, DataDir: w.dataDir,
		Vars: op.target.bootstrapVars(), Log: log, Backend: op.target.backend(bootstrapLayer)}
	local := inBucket
	local.Backend, local.LocalState = nil, true
	return inBucket, local
}

// localState reports whether the state of layer 00-bootstrap is in the state directory:
// before it moved into the bucket, or after it moved back for a destroy. The file is then
// newer than a copy in the bucket.
func (op operator) localState() (bool, error) {
	_, err := os.Stat(op.r.StatePath(op.o.env, bootstrapLayer))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check the state file of %s: %w", bootstrapLayer, err)
	}
	return true, nil
}

// removeLocalState removes the state file of layer 00-bootstrap and its backup.
func (op operator) removeLocalState() error {
	path := op.r.StatePath(op.o.env, bootstrapLayer)
	for _, file := range []string{path, path + ".backup"} {
		if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove the state file %s: %w", file, err)
		}
	}
	return nil
}

// quiet returns the job with no log, for a check whose result the command prints itself.
func quiet(j runner.Job) runner.Job {
	j.Log = nil
	return j
}

// resources returns the managed resources in the state of the layer of the job, with the
// sign-in of the target.
func (op operator) resources(ctx context.Context, j runner.Job) ([]string, error) {
	j, err := op.target.signIn(j)
	if err != nil {
		return nil, err
	}
	return op.r.Resources(ctx, j)
}

// printedOutputs returns what `tofu output -json` prints for the layer of the job, with the
// sign-in of the target.
func (op operator) printedOutputs(ctx context.Context, j runner.Job) ([]byte, error) {
	j, err := op.target.signIn(j)
	if err != nil {
		return nil, err
	}
	return op.r.PrintedOutputs(ctx, j)
}

// moveState moves the state of the layer of the job into its backend, with the sign-in of
// the target.
func (op operator) moveState(ctx context.Context, j runner.Job) error {
	j, err := op.target.signIn(j)
	if err != nil {
		return err
	}
	return op.r.MoveState(ctx, j)
}

// bootstrap applies layer 00-bootstrap with the sign-in of the person, moves its state into
// the bucket that it creates, and writes its outputs as the setting of the control plane.
func (op operator) bootstrap(ctx context.Context) error {
	w, err := newWorkCopy(op.r, op.o.source, op.o.env)
	if err != nil {
		return err
	}
	inBucket, local := op.bootstrapJobs(w, op.out)
	moved, err := op.applyBootstrap(ctx, w, inBucket, local)
	if err != nil {
		return err
	}
	setting, err := op.settingFromBucket(ctx, inBucket)
	if err != nil {
		return err
	}
	if moved {
		if err := op.removeLocalState(); err != nil {
			return err
		}
	}
	return op.target.writeSetting(ctx, setting)
}

// settingFromBucket reads the state of layer 00-bootstrap from the bucket, which must hold
// its resources, and returns its outputs as the setting of the control plane.
func (op operator) settingFromBucket(ctx context.Context, inBucket runner.Job) ([]byte, error) {
	resources, err := op.resources(ctx, quiet(inBucket))
	if err != nil {
		return nil, fmt.Errorf("read the state of %s from the bucket %s: %w", bootstrapLayer,
			op.bucket, err)
	}
	if len(resources) == 0 {
		return nil, fmt.Errorf("the bucket %s holds no resource of %s after the apply",
			op.bucket, bootstrapLayer)
	}
	setting, err := op.printedOutputs(ctx, quiet(inBucket))
	if err != nil {
		return nil, err
	}
	// The control plane reads the setting with the same check at each start.
	if err := op.target.checkOutputs(string(setting)); err != nil {
		return nil, err
	}
	fmt.Fprintf(op.out, "\nBootstrap of %s is complete. The bucket %s holds the state of %s: %d "+
		"resources.\n", op.o.env, op.bucket, bootstrapLayer, len(resources))
	return setting, nil
}

// applyBootstrap applies layer 00-bootstrap. When the bucket holds its state, it applies
// with that state. Otherwise it applies with a local state, as on the first run when the
// bucket does not exist yet, and then moves the state into the bucket. It reports whether
// it moved the state.
func (op operator) applyBootstrap(ctx context.Context, w workCopy, inBucket,
	local runner.Job) (bool, error) {
	isLocal, err := op.localState()
	if err != nil {
		return false, err
	}
	if !isLocal {
		held, err := op.target.stateInBucket(ctx)
		if err != nil {
			return false, err
		}
		if held {
			fmt.Fprintf(op.out, "The bucket %s holds the state of %s/%s. Applying the layer with it.\n",
				op.bucket, op.o.env, bootstrapLayer)
			return false, op.guarded(ctx, inBucket, false)
		}
	}
	fmt.Fprintf(op.out, "Applying layer %s of %s with %s. Its state stays in %s until the "+
		"bucket %s holds it.\n", bootstrapLayer, op.o.env, op.signedIn,
		op.r.StatePath(op.o.env, bootstrapLayer), op.bucket)
	if err := w.setLocalBackend(op.cloud, true); err != nil {
		return false, err
	}
	if err := op.guarded(ctx, local, false); err != nil {
		return false, err
	}
	if err := w.setLocalBackend(op.cloud, false); err != nil {
		return false, err
	}
	fmt.Fprintf(op.out, "\nMoving the state of %s into the bucket %s.\n", bootstrapLayer, op.bucket)
	return true, op.moveState(ctx, inBucket)
}

// guarded applies the layer of the job, or destroys it for a removal, through a saved plan
// that the guard of the target accepts. The sign-in of the person applies it, where no
// permission boundary or deny policy of S.R.C. applies, so the guard keeps the command to
// the resources of the environment. It prints what the plan does.
func (op operator) guarded(ctx context.Context, j runner.Job, removal bool) error {
	title := "apply"
	if removal {
		title = "removal"
	}
	j, err := op.target.signIn(j)
	if err != nil {
		return err
	}
	_, err = op.r.GuardedApply(ctx, j, removal, func(plan []byte) error {
		summary, err := op.target.guard(plan, j.Layer, title)
		fmt.Fprintln(op.out, summary.Describe("layer "+j.Layer))
		return err
	})
	return err
}

// upperLayersTopDown returns the layers above 00-bootstrap, the top one first.
func upperLayersTopDown() []string {
	layers := slices.Clone(orchestrator.Layers[1:])
	slices.Reverse(layers)
	return layers
}

// survey is what the check of an environment found before anything is destroyed.
type survey struct {
	// resources is the number of managed resources in the state of each layer.
	resources map[string]int
	// localBootstrap says that the state of 00-bootstrap is in the state directory.
	localBootstrap bool
	// upperChecked says that the state of each layer above 00-bootstrap was read. It is
	// false when the local state of 00-bootstrap has no state bucket, so no such state exists.
	upperChecked bool
}

// destroy destroys each layer of the environment that has resources, from 50-app down to
// 10-network, then moves the state of 00-bootstrap out of its bucket and destroys it. It
// reads the state of every layer first, and destroys nothing when one cannot be read. It
// returns what the check found.
func (op operator) destroy(ctx context.Context) (survey, error) {
	w, err := newWorkCopy(op.r, op.o.source, op.o.env)
	if err != nil {
		return survey{}, err
	}
	found, steps, err := op.checkAndSteps(ctx, w)
	if err != nil {
		return survey{}, err
	}
	if err := op.destroyUpperLayers(ctx, found, steps); err != nil {
		return survey{}, err
	}
	if err := op.destroyBootstrap(ctx, w, found); err != nil {
		return survey{}, err
	}
	return found, nil
}

// checkAndSteps reads the state of each layer and returns what it found with the steps in
// the cluster of the target, or the refusal of the target.
func (op operator) checkAndSteps(ctx context.Context, w workCopy) (survey, clusterSteps,
	error) {
	found, err := op.check(ctx, w)
	if err != nil {
		return survey{}, clusterSteps{}, err
	}
	steps, err := op.target.teardownSteps(ctx, found, func(ctx context.Context) ([]byte, error) {
		return op.printedOutputs(ctx, quiet(op.layerJob(clusterLayer, nil)))
	})
	return found, steps, err
}

// checkDestroy reads the state of each layer as destroy does, and fails where destroy would
// refuse. It destroys nothing.
func (op operator) checkDestroy(ctx context.Context) error {
	w, err := newWorkCopy(op.r, op.o.source, op.o.env)
	if err != nil {
		return err
	}
	_, _, err = op.checkAndSteps(ctx, w)
	return err
}

// result is the last line of a destroy that passed. It names the layers that were not
// checked.
func (s survey) result(env string) string {
	if !s.upperChecked {
		return fmt.Sprintf("Environment %s is destroyed: layer %s was checked and each of its "+
			"resources was destroyed. The layers above it were not checked: their state has no "+
			"bucket, because the state of %s has no state bucket.", env, bootstrapLayer,
			bootstrapLayer)
	}
	return fmt.Sprintf("Environment %s is destroyed: each layer was checked, and each layer "+
		"with resources was destroyed.", env)
}

// check reads the state of each layer and prints how many resources it has. It fails with
// the name of the first layer whose state it cannot read.
func (op operator) check(ctx context.Context, w workCopy) (survey, error) {
	local, err := op.localState()
	if err != nil {
		return survey{}, err
	}
	found := survey{resources: map[string]int{}, localBootstrap: local}
	inBucket, inFile := op.bootstrapJobs(w, nil)
	job, where := inBucket, "in the bucket "+op.bucket
	if local {
		if err := w.setLocalBackend(op.cloud, true); err != nil {
			return survey{}, err
		}
		job, where = inFile, "in "+op.r.StatePath(op.o.env, bootstrapLayer)
	}
	addresses, err := op.resources(ctx, job)
	if err != nil {
		return survey{}, fmt.Errorf("check layer %s of %s %s: %w. Nothing was destroyed",
			bootstrapLayer, op.o.env, where, err)
	}
	found.resources[bootstrapLayer] = len(addresses)
	fmt.Fprintf(op.out, "Resources in the state of each layer of %s:\n", op.o.env)
	if local && !slices.ContainsFunc(addresses, isStateBucket) {
		fmt.Fprintf(op.out, "  10-network to 50-app: no state, because the state of %s has no state "+
			"bucket\n", bootstrapLayer)
	} else {
		if err := op.checkUpperLayers(ctx, found); err != nil {
			return survey{}, err
		}
		found.upperChecked = true
	}
	fmt.Fprintf(op.out, "  %-13s %d (state %s)\n", bootstrapLayer, len(addresses), where)
	return found, nil
}

func isStateBucket(address string) bool { return strings.HasPrefix(address, stateBucketModule) }

// checkUpperLayers reads the state of each layer above 00-bootstrap from the bucket.
func (op operator) checkUpperLayers(ctx context.Context, found survey) error {
	for _, layer := range upperLayersTopDown() {
		addresses, err := op.resources(ctx, op.layerJob(layer, nil))
		if err != nil {
			return fmt.Errorf("check layer %s of %s in the bucket %s: %w. Nothing was destroyed",
				layer, op.o.env, op.bucket, err)
		}
		found.resources[layer] = len(addresses)
		fmt.Fprintf(op.out, "  %-13s %d\n", layer, len(addresses))
	}
	return nil
}

// destroyUpperLayers destroys each layer above 00-bootstrap that has resources, the top
// layer first, with the steps in the cluster around 40-platform.
func (op operator) destroyUpperLayers(ctx context.Context, found survey,
	steps clusterSteps) error {
	for _, layer := range upperLayersTopDown() {
		if err := op.destroyUpperLayer(ctx, found, steps, layer); err != nil {
			return err
		}
	}
	return nil
}

// destroyUpperLayer destroys one layer if it has resources. While the cluster exists, the
// step after 40-platform also runs when a first run destroyed the layer, so that a second
// run removes what the first one left in the cloud. In that second run a failure of the
// step does not stop the destroy: the check at the end of the removal lists what is left.
func (op operator) destroyUpperLayer(ctx context.Context, found survey, steps clusterSteps,
	layer string) error {
	if found.resources[layer] > 0 {
		if err := steps.before(ctx, layer); err != nil {
			return err
		}
		fmt.Fprintf(op.out, "\nDestroying %s/%s\n", op.o.env, layer)
		if err := op.guarded(ctx, op.layerJob(layer, op.out), true); err != nil {
			return err
		}
	}
	err := steps.after(ctx, layer)
	if err != nil && found.resources[layer] == 0 {
		fmt.Fprintf(op.out, "The step after %s did not end: %v. The destroy goes on; the "+
			"check at the end of `clanker uninstall` lists what is left.\n", layer, err)
		return nil
	}
	return err
}

// destroyBootstrap destroys layer 00-bootstrap from a local state. A state in the bucket
// moves out first: the destroy removes the bucket.
func (op operator) destroyBootstrap(ctx context.Context, w workCopy, found survey) error {
	if found.resources[bootstrapLayer] == 0 {
		fmt.Fprintf(op.out, "\nLayer %s of %s has no resources.\n", bootstrapLayer, op.o.env)
		return op.removeLocalState()
	}
	_, local := op.bootstrapJobs(w, op.out)
	if !found.localBootstrap {
		if err := w.setLocalBackend(op.cloud, true); err != nil {
			return err
		}
		fmt.Fprintf(op.out, "\nMoving the state of %s from the bucket %s to %s.\n", bootstrapLayer,
			op.bucket, op.r.StatePath(op.o.env, bootstrapLayer))
		if err := op.moveState(ctx, local); err != nil {
			return err
		}
	}
	fmt.Fprintf(op.out, "\nDestroying %s/%s\n", op.o.env, bootstrapLayer)
	if err := op.guarded(ctx, local, true); err != nil {
		return err
	}
	return op.removeLocalState()
}
