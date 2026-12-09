package setup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// RemoveSteps are the steps of the removal, in the order of the teardown of #133 and of the
// README of the home stack.
var RemoveSteps = []string{
	"Check this machine and the AWS session",
	"Stop the control plane",
	"Stop the runner tasks",
	"Take the final snapshot of the database",
	"Destroy the layers of the environment",
	"Turn off the deletion protection of the database",
	"Destroy the home of the control plane",
	"Remove the machine images and the task definitions",
	"Delete the snapshots of the database from upgrades",
	"Check that nothing is left",
}

// Uninstall removes everything that the installation created, in the order of the
// teardown, and checks at the end that nothing with the name or the tag of the environment
// is left. Each step checks before it reports.
func (i *Installer) Uninstall(ctx context.Context, in InstallInput, report Report) error {
	r, err := i.begin(in, &report)
	if err != nil {
		return err
	}
	if _, err := os.Stat(r.home.vars()); err != nil {
		return fmt.Errorf("the environment %s has no %s: it was not installed from this "+
			"machine, or its inputs are gone", in.Env, r.home.vars())
	}
	err = r.steps(ctx, report, RemoveSteps, []func(context.Context) error{r.removalPreflight,
		r.stopCore, r.stopTasks, r.finalSnapshot, r.destroyLayers, r.unprotectDatabase,
		r.destroyHome, r.removeCoreImages, r.removeUpgradeSnapshots, r.prove})
	if err != nil {
		return err
	}
	r.record = installRecord{Env: in.Env, FinalSnapshot: r.record.FinalSnapshot}
	if err := r.save(); err != nil {
		return err
	}
	r.log("The environment %s is removed: each step was checked. Its inputs stay in %s.%s",
		in.Env, r.home.vars(), keptFinal(r.record))
	r.out.Flush()
	return nil
}

func (r *installRun) stateExists() (bool, error) {
	_, err := os.Stat(r.home.state())
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// removalPreflight checks the session and the path from this machine to the API server of
// the cluster, which the removal needs while the cluster exists (#398), and reads the
// outputs of the home stack from its state, which knows more than the record when a run
// stopped. A machine without that path stops here, before the core stops.
func (r *installRun) removalPreflight(ctx context.Context) error {
	if err := r.session(ctx); err != nil {
		return err
	}
	if err := r.chooseTofu(ctx); err != nil {
		return err
	}
	if err := r.aws.CheckClusterReach(ctx, r.Dial, r.in.Env, r.out); err != nil {
		return err
	}
	exists, err := r.stateExists()
	if err != nil || !exists {
		return err
	}
	if err := r.stack.prepare(ctx); err != nil {
		return err
	}
	resources, err := r.stack.resources(ctx)
	if err != nil || len(resources) == 0 {
		return err
	}
	outputs, err := r.stack.outputs(ctx)
	if err != nil {
		return err
	}
	r.record.Outputs = outputs
	return r.save()
}

func (r *installRun) names() (group, cluster, runnerFamily, keycloakFamily string) {
	name := "clanker-" + r.in.Env
	return name + "-core", name, name + "-runner", name + "-keycloak"
}

// stopCore takes the core out of service first, so that it starts no runner task during
// the teardown.
func (r *installRun) stopCore(ctx context.Context) error {
	group, _, _, _ := r.names()
	count := func() (int, error) {
		groups, err := r.aws.scalingGroups(ctx, group)
		if err != nil || len(groups) == 0 {
			return -1, err
		}
		return len(groups[0].Instances), nil
	}
	instances, err := count()
	if err != nil {
		return err
	}
	if instances < 0 {
		r.log("The auto scaling group %s does not exist: the core does not run.", group)
		return nil
	}
	if err := r.aws.emptyGroup(ctx, group); err != nil {
		return fmt.Errorf("stop the core: %w", err)
	}
	stopped, err := r.poll(ctx, 60, func() (bool, error) {
		instances, err := count()
		return instances <= 0, err
	})
	if err != nil {
		return err
	}
	if !stopped {
		return fmt.Errorf("the auto scaling group %s still has an instance", group)
	}
	r.log("The core is stopped: the auto scaling group %s has no instance.", group)
	return nil
}

// emptyGroup sets the minimum and the desired size of an Auto Scaling group to 0.
func (a AWS) emptyGroup(ctx context.Context, group string) error {
	client, err := sdkClient(ctx, a, "", newAutoScaling)
	if err != nil {
		return err
	}
	_, err = client.UpdateAutoScalingGroup(ctx, &autoscaling.UpdateAutoScalingGroupInput{
		AutoScalingGroupName: aws.String(group), MinSize: aws.Int32(0),
		DesiredCapacity: aws.Int32(0)})
	return a.sdkFailure(err)
}

// stopTasks stops the runner tasks. A cluster with a running task cannot be deleted.
func (r *installRun) stopTasks(ctx context.Context) error {
	_, cluster, family, _ := r.names()
	client, err := sdkClient(ctx, r.aws, "", newECS)
	if err != nil {
		return err
	}
	active, err := r.aws.ecsStates(ctx, cluster)
	if err != nil {
		return err
	}
	if !slices.Contains(active, "ACTIVE") {
		r.log("The cluster %s does not exist: no runner task runs.", cluster)
		return nil
	}
	tasks, err := r.aws.taskARNs(ctx, cluster, family, "")
	if err != nil {
		return err
	}
	for _, task := range tasks {
		if _, err := client.StopTask(ctx, &ecs.StopTaskInput{Cluster: aws.String(cluster),
			Task: aws.String(task), Reason: aws.String("removal of the environment")}); err != nil {
			return fmt.Errorf("stop the runner task %s: %w", task, r.aws.sdkFailure(err))
		}
	}
	stopped, err := r.poll(ctx, 30, func() (bool, error) {
		return r.tasksStopped(ctx, client, cluster, family, tasks)
	})
	if err != nil {
		return err
	}
	if !stopped {
		return fmt.Errorf("runner tasks in %s did not stop", cluster)
	}
	r.log("No runner task runs in %s. Stopped tasks: %d.", cluster, len(tasks))
	return nil
}

// tasksStopped reports whether no runner task of the family runs and each stopped task has
// reached STOPPED.
func (r *installRun) tasksStopped(ctx context.Context, client *ecs.Client, cluster,
	family string, tasks []string) (bool, error) {
	running, err := r.aws.taskARNs(ctx, cluster, family, ecstypes.DesiredStatusRunning)
	if err != nil || len(running) > 0 || len(tasks) == 0 {
		return len(running) == 0, err
	}
	for chunk := range slices.Chunk(tasks, 100) {
		answer, err := client.DescribeTasks(ctx, &ecs.DescribeTasksInput{
			Cluster: aws.String(cluster), Tasks: chunk})
		if err != nil {
			return false, r.aws.sdkFailure(err)
		}
		for _, task := range answer.Tasks {
			if aws.ToString(task.LastStatus) != "STOPPED" {
				return false, nil
			}
		}
	}
	return true, nil
}

// destroyLayers destroys the layers from 50-app down and 00-bootstrap. Its agent roles
// trust the role of the core, so they go before the home stack. A run after one that
// destroyed the layers finds no state of them and passes.
func (r *installRun) destroyLayers(ctx context.Context) error {
	outputs := r.record.Outputs
	bucket := "clanker-" + r.in.Env + "-state-" + r.account
	_, err := r.aws.headBucket(ctx, bucket)
	if err != nil && httpStatus(err) != 404 {
		return fmt.Errorf("check the state bucket %s: %w", bucket, err)
	}
	inBucket := err == nil
	local := filepath.Join(r.home.layers(), "state", r.in.Env, "00-bootstrap.tfstate")
	_, err = os.Stat(local)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("check the state file %s: %w", local, err)
	}
	inFile := err == nil
	switch {
	case !inBucket && !inFile:
		r.log("No layer exists: the state bucket %s does not exist, and %s does not exist.",
			bucket, local)
		return nil
	case outputs.CoreRole == "":
		return errors.New("the state of the layers exists, and the home stack has no role " +
			"of the core, which its destroy needs: run `clanker destroy --cloud aws` with " +
			"--broker-principal")
	}
	identity, err := r.aws.WhoAmI(ctx)
	if err != nil {
		return err
	}
	operator, err := r.aws.principalARN(ctx, identity)
	if err != nil {
		return fmt.Errorf("find the role of %s: %w", identity.Arn, err)
	}
	variables, err := layerVariables(r.vars, outputs, operator)
	if err != nil {
		return err
	}
	return r.Layers.Destroy(ctx, LayerRequest{Env: r.in.Env, Profile: r.in.Profile, Keys: r.aws.Keys,
		Region: r.aws.Region, BrokerPrincipal: outputs.CoreRole,
		ParameterPath: outputs.ParameterPath, KMSKey: outputs.ParameterKey,
		DataDir: r.home.layers(), Variables: variables, Tofu: r.stack.opentofu, Log: r.out})
}

// destroyHome destroys the home stack and checks that its state is empty.
func (r *installRun) destroyHome(ctx context.Context) error {
	exists, err := r.stateExists()
	if err != nil {
		return err
	}
	if !exists {
		r.log("The home stack has no state at %s: it was never applied.", r.home.state())
		return nil
	}
	if err := r.stack.destroy(ctx, r.record.Applied); err != nil {
		return err
	}
	r.record.Applied, r.record.Application, r.record.Settings = phaseVars{}, "", nil
	r.record.DatabaseCode = ""
	r.record.Runner.Release, r.record.Runner.Digest = "", ""
	r.log("The home stack is destroyed: its state holds no resource.")
	return r.save()
}

// removeCoreImages removes the images with removeImages, and then the snapshots of uploads
// of the image of the core that did not finish, which an image can use.
func (r *installRun) removeCoreImages(ctx context.Context) error {
	if err := r.removeImages(ctx); err != nil {
		return err
	}
	if err := r.removeUnfinishedSnapshots(ctx); err != nil {
		return err
	}
	if kept := r.record.UnfinishedSnapshots; len(kept) > 0 {
		return fmt.Errorf("AWS did not delete the snapshots %s of an upload that did not "+
			"finish, for the reason in the log. While an upload is pending, AWS cancels it "+
			"after %d minutes without a block: run the removal again then",
			strings.Join(kept, ", "), snapshotTimeout)
	}
	return r.removePrunedSnapshots(ctx)
}

// removePrunedSnapshots deletes the snapshots of images that the pruning removed and AWS
// did not delete then. It fails when one stays.
func (r *installRun) removePrunedSnapshots(ctx context.Context) error {
	if len(r.record.PrunedSnapshots) == 0 {
		return nil
	}
	client, err := sdkClient(ctx, r.aws, "", newEC2)
	if err != nil {
		return err
	}
	kept, err := r.deletePrunedSnapshots(ctx, client)
	if err != nil {
		return fmt.Errorf("delete the snapshots of removed images of the core: %w", err)
	}
	if len(kept) > 0 {
		return fmt.Errorf("AWS did not delete the snapshots %s of removed images of the "+
			"core, for the reason in the log: delete them, then run the removal again",
			strings.Join(kept, ", "))
	}
	return nil
}

// removeImages removes the machine images of the core, recorded or tagged with the
// environment, and the task definitions that the destroy left inactive.
func (r *installRun) removeImages(ctx context.Context) error {
	tagged, err := r.aws.ownImages(ctx, ec2Filter("tag:"+planTagKey, r.in.Env))
	if err != nil {
		return fmt.Errorf("look for the images of %s: %w", r.in.Env, err)
	}
	images := map[string]Image{}
	for _, image := range r.record.Images {
		images[image.ID] = image.Image
	}
	for _, image := range tagged {
		images[image.ID] = image
	}
	for _, id := range slices.Sorted(maps.Keys(images)) {
		if err := r.aws.RemoveImage(ctx, images[id]); err != nil {
			return err
		}
		r.log("Removed the image %s and its snapshot %s.", id, images[id].SnapshotID)
	}
	r.record.Images = nil
	if err := r.save(); err != nil {
		return err
	}
	_, _, runner, keycloak := r.names()
	for _, family := range []string{runner, keycloak} {
		if err := r.deleteTaskDefinitions(ctx, family); err != nil {
			return err
		}
	}
	return nil
}

// taskDefinitions lists the revisions of one family with a status.
func (r *installRun) taskDefinitions(ctx context.Context, family, status string) ([]string,
	error) {
	arns, err := r.aws.taskDefinitionARNs(ctx, family, ecstypes.TaskDefinitionStatus(status))
	if err != nil {
		return nil, err
	}
	exact := []string{}
	for _, arn := range arns {
		name, _, _ := strings.Cut(arn[strings.LastIndex(arn, "/")+1:], ":")
		if name == family {
			exact = append(exact, arn)
		}
	}
	return exact, nil
}

// deleteTaskDefinitions deletes the inactive revisions of a family. A destroy only
// deregisters them.
func (r *installRun) deleteTaskDefinitions(ctx context.Context, family string) error {
	active, err := r.taskDefinitions(ctx, family, "ACTIVE")
	if err != nil {
		return err
	}
	if len(active) > 0 {
		return fmt.Errorf("the task definitions %s are still active after the destroy",
			strings.Join(active, ", "))
	}
	inactive, err := r.taskDefinitions(ctx, family, "INACTIVE")
	if err != nil {
		return err
	}
	client, err := sdkClient(ctx, r.aws, "", newECS)
	if err != nil {
		return err
	}
	for chunk := range slices.Chunk(inactive, describeLimit) {
		if _, err := client.DeleteTaskDefinitions(ctx, &ecs.DeleteTaskDefinitionsInput{
			TaskDefinitions: chunk}); err != nil {
			return fmt.Errorf("delete the task definitions of %s: %w", family,
				r.aws.sdkFailure(err))
		}
	}
	r.log("The family %s has no task definition left: %d were deleted.", family,
		len(inactive))
	return nil
}
