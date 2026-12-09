package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	scalingtypes "github.com/aws/aws-sdk-go-v2/service/autoscaling/types"

	"github.com/statik/site-reliability-clanker/internal/release"
)

// checkHealth asks the load balancer for the health of the core, then calls /healthz
// from this machine. The two are separate: this machine reaches the internal load balancer
// only through a private path into the network. The first check passes only for an
// instance of the launch template version that the group uses: after an upgrade, the
// instance of the old image can answer until the group replaced it.
//
// The load balancer checks /livez, the liveness: a healthy target is a core that runs, also
// one that still starts or waits for the writer lock. /healthz is the readiness, so the
// check passes only when /healthz answers 200 from this machine.
func (r *installRun) checkHealth(ctx context.Context) error {
	group := r.record.Outputs.AutoScalingGroup
	if group == "" {
		return errors.New("the home stack has no group of the core in its outputs: run the " +
			"installation again")
	}
	var health coreHealth
	healthy, err := r.poll(ctx, 30, func() (bool, error) {
		var readErr error
		health, readErr = r.readCoreHealth(ctx, group)
		return health.current() != "", readErr
	})
	if err != nil {
		return err
	}
	if !healthy {
		return health.failure()
	}
	r.log("The load balancer reports the core healthy: the instance %s, of version %s of the "+
		"launch template, the version of the group.", health.current(), health.version)
	url := r.record.Outputs.CoreURL + "/healthz"
	var last error
	var reported string
	reached, err := r.poll(ctx, 12, func() (bool, error) {
		reported, last = r.get(ctx, url)
		return last == nil, nil
	})
	if err != nil {
		return err
	}
	var answered notReady
	switch {
	case !reached && errors.As(last, &answered):
		return fmt.Errorf("the core runs, but it is not ready: %s answers %v. Run the "+
			"installation again when it is ready: it goes on from this check", url, last)
	case !reached:
		return fmt.Errorf("the load balancer reports the core healthy, but this machine "+
			"cannot reach %s: %v. %s, then run the installation again: it goes on from "+
			"this check", url, last, awsIdentityAdvice.path)
	}
	r.log("%s answers from this machine.", url)
	return r.checkCoreVersion(url, reported)
}

// checkCoreVersion compares the release that the core names on /healthz with the release
// of the run. A core of a release before the header names none.
func (r *installRun) checkCoreVersion(url, reported string) error {
	switch reported {
	case "":
		r.log("The core does not name its release: a core of an earlier release names none.")
		return nil
	case r.release:
		r.log("The core runs %s.", reported)
		return nil
	}
	return fmt.Errorf("%s answers as the core of %s, not of %s, the release of this run. "+
		"Run the installation again: it goes on from this check", url, reported, r.release)
}

// coreHealth is what the check of the core read: the launch template version that the
// group uses, the version of each instance of the group, and the targets of the core.
type coreHealth struct {
	group   string
	version string
	// instances maps the ID of each instance of the group to its launch template version.
	instances map[string]string
	targets   []targetHealth
}

// readCoreHealth reads the group of the core and the health of its targets.
func (r *installRun) readCoreHealth(ctx context.Context, group string) (coreHealth, error) {
	groups, err := r.aws.scalingGroups(ctx, group)
	if err != nil {
		return coreHealth{}, fmt.Errorf("read the group %s of the core: %w", group, err)
	}
	if len(groups) != 1 {
		return coreHealth{}, fmt.Errorf("the group %s of the core does not exist: run the "+
			"installation again", group)
	}
	return r.healthOf(ctx, groups[0])
}

// healthOf reads the health of the targets of the core for a group that it read.
func (r *installRun) healthOf(ctx context.Context, group scalingtypes.AutoScalingGroup) (
	coreHealth, error) {
	health := coreHealth{group: aws.ToString(group.AutoScalingGroupName),
		version: templateVersion(group.LaunchTemplate), instances: map[string]string{}}
	for _, instance := range group.Instances {
		health.instances[aws.ToString(instance.InstanceId)] =
			templateVersion(instance.LaunchTemplate)
	}
	targets, err := r.aws.targetHealth(ctx, r.record.Outputs.TargetGroup)
	if err != nil {
		return coreHealth{}, fmt.Errorf("read the health of the core from the load balancer: "+
			"%w", err)
	}
	health.targets = targets
	return health, nil
}

// templateVersion returns the version of a launch template, or "" without one.
func templateVersion(template *scalingtypes.LaunchTemplateSpecification) string {
	if template == nil {
		return ""
	}
	return aws.ToString(template.Version)
}

// current returns the ID of a healthy target that is an instance of the version of the
// group, or "".
func (h coreHealth) current() string {
	for _, target := range h.targets {
		version, member := h.instances[target.ID]
		if target.State == "healthy" && member && version == h.version {
			return target.ID
		}
	}
	return ""
}

// failure says why no instance of the version of the group is healthy.
func (h coreHealth) failure() error {
	for _, target := range h.targets {
		if target.State == "healthy" {
			return fmt.Errorf("the load balancer reports healthy only instances that are not "+
				"of version %s of the launch template, which the group %s uses: %s. No "+
				"instance refresh replaced them. The log of a new instance is in the console "+
				"of EC2 (Get system log). Start an instance refresh of the group in the "+
				"console of EC2 Auto Scaling, then run the installation again: it waits for "+
				"the refresh", h.version, h.group, h.describe())
		}
	}
	return fmt.Errorf("the load balancer reports no healthy instance of the core: %s. The "+
		"log of the instance is in the console of EC2 (Get system log)", h.describe())
}

// describe lists each target with the launch template version of its instance and its
// health, then the instances of the group that are no target.
func (h coreHealth) describe() string {
	parts := []string{}
	targets := map[string]bool{}
	for _, target := range h.targets {
		targets[target.ID] = true
		version, member := h.instances[target.ID]
		of := "version " + version
		if !member {
			of = "not in the group"
		}
		parts = append(parts, fmt.Sprintf("%s (%s) is %s", target.ID, of, target))
	}
	for _, id := range slices.Sorted(maps.Keys(h.instances)) {
		if !targets[id] {
			parts = append(parts, fmt.Sprintf("%s (version %s) is not registered", id,
				h.instances[id]))
		}
	}
	if len(parts) == 0 {
		return "the group has no instance and the load balancer no target"
	}
	return strings.Join(parts, "; ")
}

// notReady is the answer of a core that runs and is not ready: 503 with the reason that the
// core gives, such as "waiting for the writer lock; held by …".
type notReady struct{ reason string }

func (e notReady) Error() string { return "HTTP 503: " + e.reason }

// get asks the health path of the core and returns the release that the core names.
func (r *installRun) get(ctx context.Context, url string) (string, error) {
	client := r.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusServiceUnavailable {
		reason, _ := io.ReadAll(io.LimitReader(response.Body, 300))
		return "", notReady{reason: strings.TrimSpace(string(reason))}
	}
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", response.StatusCode)
	}
	return response.Header.Get(release.VersionHeader), nil
}
