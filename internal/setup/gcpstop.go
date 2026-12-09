package setup

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"path"
	"time"

	run "google.golang.org/api/run/v2"
)

// stopTime is how long the removal waits for the core to stop, and for the runner
// executions to end after their cancel.
const stopTime = 5 * time.Minute

// stopTries is the number of looks at the core or the runners within the stop time.
func (r *gcpRun) stopTries() (int, time.Duration) {
	limit := cmp.Or(r.GCPInstaller.stopTime, stopTime)
	return int(limit/r.wait()) + 1, limit
}

// stopCore takes the core out of service first, so that it starts no runner during the
// removal: the group of the core goes to no VM. A home without the group has no core.
func (r *gcpRun) stopCore(ctx context.Context) error {
	zone, group := r.record.Outputs.CoreZone, r.record.Outputs.CoreGroup
	if zone == "" || group == "" {
		r.log("The home has no group of the core: the core does not run.")
		return nil
	}
	service, err := r.compute(ctx)
	if err != nil {
		return err
	}
	_, err = service.InstanceGroupManagers.Resize(r.vars.Project, zone, group, 0).
		Context(ctx).Do()
	if googleStatus(err) == http.StatusNotFound {
		r.log("The group %s does not exist: the core does not run.", group)
		return nil
	}
	if err != nil {
		return fmt.Errorf("resize the group %s of the core to no VM: %w", group, err)
	}
	return r.awaitCore(ctx, &gcpWatch{run: r, service: service, group: group, zone: zone})
}

// awaitCore waits until the group of the core has no VM.
func (r *gcpRun) awaitCore(ctx context.Context, watch *gcpWatch) error {
	group := watch.group
	left, listErr := 0, error(nil)
	tries, limit := r.stopTries()
	stopped, err := r.poll(ctx, tries, func(int) bool {
		vms, err := watch.members(ctx)
		left, listErr = len(vms), err
		return err != nil || left == 0
	})
	switch {
	case err != nil:
		return err
	case listErr != nil:
		return fmt.Errorf("list the VMs of the group %s of the core: %w", group, listErr)
	case !stopped:
		return fmt.Errorf("the group %s of the core still has %d VMs, %s after the resize "+
			"to no VM", group, left, limit)
	}
	r.log("The core is stopped: the group %s has no VM.", group)
	return nil
}

// stopRunners cancels each execution of a runner job of the home that has not ended, so
// that no runner changes a layer or holds the lock of a state during the destroy, and waits
// until each one ended. An execution has ended when Cloud Run gives its completion time.
func (r *gcpRun) stopRunners(ctx context.Context) error {
	service, err := run.NewService(ctx, r.options("/run/")...)
	if err != nil {
		return fmt.Errorf("make the client of Cloud Run: %w", err)
	}
	jobs, err := r.jobsLeft(service)(ctx)
	if err != nil {
		return fmt.Errorf("list the runner jobs of the home: %w", err)
	}
	running, err := r.runningExecutions(ctx, service, jobs)
	if err != nil {
		return err
	}
	for _, name := range running {
		_, err := service.Projects.Locations.Jobs.Executions.Cancel(name,
			&run.GoogleCloudRunV2CancelExecutionRequest{}).Context(ctx).Do()
		if err != nil && googleStatus(err) != http.StatusNotFound {
			return fmt.Errorf("cancel the runner execution %s: %w", name, err)
		}
		r.log("Cancelled the runner execution %s.", path.Base(name))
	}
	return r.awaitRunners(ctx, service, jobs, len(running))
}

// awaitRunners waits until no execution of the jobs runs.
func (r *gcpRun) awaitRunners(ctx context.Context, service *run.Service, jobs []string,
	cancelled int) error {
	var running []string
	var listErr error
	tries, limit := r.stopTries()
	ended, err := r.poll(ctx, tries, func(int) bool {
		running, listErr = r.runningExecutions(ctx, service, jobs)
		return listErr != nil || len(running) == 0
	})
	switch {
	case err != nil:
		return err
	case listErr != nil:
		return listErr
	case !ended:
		return fmt.Errorf("%d runner executions still run %s after their cancel: %v",
			len(running), limit, running)
	}
	r.log("No runner execution runs: %d jobs, %d executions cancelled.", len(jobs), cancelled)
	return nil
}

// runningExecutions lists the executions of the jobs that have not ended, by their names.
func (r *gcpRun) runningExecutions(ctx context.Context, service *run.Service,
	jobs []string) ([]string, error) {
	running := []string{}
	for _, job := range jobs {
		name := r.location() + "/jobs/" + job
		err := service.Projects.Locations.Jobs.Executions.List(name).Pages(ctx,
			func(page *run.GoogleCloudRunV2ListExecutionsResponse) error {
				for _, execution := range page.Executions {
					if execution.CompletionTime == "" {
						running = append(running, execution.Name)
					}
				}
				return nil
			})
		if err != nil {
			return nil, fmt.Errorf("list the executions of the runner job %s: %w", job, err)
		}
	}
	return running, nil
}
