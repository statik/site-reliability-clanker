package setup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
)

// refreshTimeout is how long the installer waits for an instance refresh of the group of
// the core: wait_for_capacity_timeout of the group in stack/aws/core.tf, the time that
// OpenTofu waits for the first core.
const refreshTimeout = 15 * time.Minute

// refreshLogEvery is the longest time between two lines about a refresh that runs.
const refreshLogEvery = time.Minute

// refreshSuccessful is the status of a refresh that replaced the instances.
const refreshSuccessful = "Successful"

// refreshFailures are the statuses of a refresh that ended without the replacement. Any
// status that is not one of these and not refreshSuccessful means that the refresh runs.
var refreshFailures = []string{"Failed", "Cancelled", "RollbackSuccessful", "RollbackFailed"}

// instanceRefresh is an instance refresh of the group of the core, as AWS reports it.
type instanceRefresh struct {
	ID      string
	Status  string
	Reason  string
	Percent int
	Start   string
	End     string
}

func (f instanceRefresh) ended() bool {
	return f.Status == refreshSuccessful || slices.Contains(refreshFailures, f.Status)
}

// String is the status, the progress and the reason of the status, without a period at
// the end.
func (f instanceRefresh) String() string {
	text := fmt.Sprintf("%s, %d%% complete", f.Status, f.Percent)
	if reason := strings.TrimRight(strings.TrimSpace(f.Reason), "."); reason != "" {
		text += ": " + reason
	}
	return text
}

// took is how long the refresh ran by the times that AWS reports, or waited when AWS
// reports no usable times.
func (f instanceRefresh) took(waited time.Duration) time.Duration {
	start, startErr := time.Parse(time.RFC3339, f.Start)
	end, endErr := time.Parse(time.RFC3339, f.End)
	if startErr != nil || endErr != nil || end.Before(start) {
		return waited
	}
	return end.Sub(start).Round(time.Second)
}

// latestRefresh returns the newest instance refresh of the group, or one without an ID
// when the group has none. AWS lists the newest first.
func (r *installRun) latestRefresh(ctx context.Context, group string) (instanceRefresh,
	error) {
	client, err := sdkClient(ctx, r.aws, "", newAutoScaling)
	if err != nil {
		return instanceRefresh{}, err
	}
	answer, err := client.DescribeInstanceRefreshes(ctx,
		&autoscaling.DescribeInstanceRefreshesInput{AutoScalingGroupName: aws.String(group)})
	if err != nil {
		return instanceRefresh{}, fmt.Errorf("read the instance refreshes of the group %s: %w",
			group, r.aws.sdkFailure(err))
	}
	if len(answer.InstanceRefreshes) == 0 {
		return instanceRefresh{}, nil
	}
	newest := answer.InstanceRefreshes[0]
	return instanceRefresh{ID: aws.ToString(newest.InstanceRefreshId),
		Status: string(newest.Status), Reason: aws.ToString(newest.StatusReason),
		Percent: int(aws.ToInt32(newest.PercentageComplete)), Start: timeText(newest.StartTime),
		End: timeText(newest.EndTime)}, nil
}

// timeText returns a time of AWS in RFC 3339, or "" without a time.
func timeText(at *time.Time) string {
	if at == nil {
		return ""
	}
	return at.UTC().Format(time.RFC3339)
}

// refreshBefore returns the ID of the newest instance refresh of the group of the core
// before phase 2, or "" when the group does not exist yet.
func (r *installRun) refreshBefore(ctx context.Context) (string, error) {
	group := r.record.Outputs.AutoScalingGroup
	if group == "" {
		return "", nil
	}
	refresh, err := r.latestRefresh(ctx, group)
	return refresh.ID, err
}

// waitForRefresh waits until the instance refresh of the group of the core ends, when
// phase 2 started one or one still runs. A new image of the core starts a refresh that
// replaces the one instance in the background, after the apply ended. before is the ID of
// the newest refresh before the apply. limit is the longest wait.
func (r *installRun) waitForRefresh(ctx context.Context, before string,
	limit time.Duration) error {
	group := r.record.Outputs.AutoScalingGroup
	if group == "" {
		return errors.New("the home stack has no group of the core in its outputs after " +
			"phase 2: run the installation again")
	}
	refresh, err := r.latestRefresh(ctx, group)
	if err != nil {
		return err
	}
	if refresh.ID == "" || (refresh.ID == before && refresh.ended()) {
		return nil
	}
	r.log("The group %s replaces the instance of the core with the instance refresh %s. "+
		"The dashboard is away while the one instance is replaced. The installer waits up "+
		"to %s.", group, refresh.ID, limit)
	started := time.Now()
	refresh, err = r.followRefresh(ctx, group, refresh, started, limit)
	if err != nil {
		return err
	}
	took := refresh.took(time.Since(started).Round(time.Second))
	if refresh.Status != refreshSuccessful {
		return fmt.Errorf("the instance refresh %s of the group %s ended after %s with the "+
			"status %s. The log of the new instance is in the console of EC2 (Get system "+
			"log). Fix the cause, then run the installation again", refresh.ID, group, took,
			refresh)
	}
	r.log("The instance refresh ended after %s: the group replaced the instance of the "+
		"core.", took)
	return nil
}

// followRefresh reads the refresh until it ends, and logs its progress when it changes,
// or each refreshLogEvery. It fails when the refresh runs longer than limit after started.
func (r *installRun) followRefresh(ctx context.Context, group string,
	refresh instanceRefresh, started time.Time, limit time.Duration) (instanceRefresh, error) {
	shown, shownAt := "", time.Time{}
	for !refresh.ended() {
		if text := refresh.String(); text != shown || time.Since(shownAt) >= refreshLogEvery {
			r.log("After %s the instance refresh is %s.", time.Since(started).Round(time.Second),
				text)
			shown, shownAt = text, time.Now()
		}
		if time.Since(started) > limit {
			return refresh, fmt.Errorf("the instance refresh %s of the group %s did not end "+
				"within %s: it is %s. The log of the new instance is in the console of EC2 "+
				"(Get system log). Run the installation again: it waits for a refresh that "+
				"runs, and then checks the core", refresh.ID, group, limit, refresh)
		}
		select {
		case <-ctx.Done():
			return refresh, ctx.Err()
		case <-time.After(r.wait()):
		}
		id := refresh.ID
		var err error
		if refresh, err = r.latestRefresh(ctx, group); err != nil {
			return refresh, err
		}
		if refresh.ID != id {
			r.log("A new instance refresh %s replaced %s.", refresh.ID, id)
		}
	}
	return refresh, nil
}
