package setup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/setup/stack"
)

const (
	refreshesCall = "autoscaling describe-instance-refreshes"
	groupCall     = "autoscaling describe-auto-scaling-groups"
	targetsCall   = "elbv2 describe-target-health"
	warmingUp     = "Waiting for instances to warm up before continuing. For example: " +
		"i-new is warming up."
)

// coreRun is a run of the installer after the apply of phase 2, with a fake AWS command
// line and a dashboard at healthz.
func coreRun(cli *fakeCLI, healthz string) (*installRun, *[]string) {
	lines := []string{}
	run := &installRun{Installer: &Installer{Wait: time.Millisecond},
		aws: AWS{Profile: "fixture-operator", Region: "us-west-2", Env: "fixture",
			Run: cli.run},
		out: &lineWriter{send: func(line string) { lines = append(lines, line) }}}
	run.record.Outputs = HomeOutputs{AutoScalingGroup: "clanker-fixture-core",
		TargetGroup: "arn:aws:elasticloadbalancing:us-west-2:000000000000:targetgroup/core/1",
		CoreURL:     healthz}
	return run, &lines
}

// inTurn makes the fake answer the calls of each key with its answers in turn, and then
// with the last one again.
func inTurn(cli *fakeCLI, answers map[string][]string) {
	if cli.answers == nil {
		cli.answers = map[string]string{}
	}
	cli.onCall = func(args []string) {
		key := args[0] + " " + args[1]
		if next := answers[key]; len(next) > 0 {
			cli.answers[key] = next[0]
			if len(next) > 1 {
				answers[key] = next[1:]
			}
		}
	}
}

// countCalls counts the calls of the fake with a key.
func countCalls(cli *fakeCLI, key string) int {
	count := 0
	for _, call := range cli.calls {
		if call[0]+" "+call[1] == key {
			count++
		}
	}
	return count
}

// refreshes is the answer of describe-instance-refreshes with one refresh. An empty end
// means that the refresh runs.
func refreshes(id, status, reason string, percent int, end string) string {
	ended := "null"
	if end != "" {
		ended = fmt.Sprintf("%q", end)
	}
	return fmt.Sprintf(`[{"id":%q,"status":%q,"reason":%q,"percent":%d,`+
		`"start":"2026-11-30T12:00:00+00:00","end":%s}]`, id, status, reason, percent, ended)
}

func TestPhaseTwoDoesNotWaitWithoutARefresh(t *testing.T) {
	cli := &fakeCLI{answers: map[string]string{refreshesCall: "[]"}}
	run, lines := coreRun(cli, "")
	if err := run.waitForRefresh(context.Background(), "", refreshTimeout); err != nil {
		t.Fatal(err)
	}
	if len(*lines) != 0 || len(cli.calls) != 1 {
		t.Errorf("a run without a refresh logged %q and made %d calls", *lines, len(cli.calls))
	}
}

// A refresh that was the newest before the apply and has ended is not of this apply: an
// old failure does not fail the step.
func TestPhaseTwoLeavesOutARefreshThatEndedBeforeTheApply(t *testing.T) {
	for _, status := range []string{"Successful", "Failed"} {
		cli := &fakeCLI{answers: map[string]string{
			refreshesCall: refreshes("refresh-old", status, "", 100, "2026-11-30T12:02:00Z")}}
		run, lines := coreRun(cli, "")
		if err := run.waitForRefresh(context.Background(), "refresh-old",
			refreshTimeout); err != nil {
			t.Errorf("%s: %v", status, err)
		}
		if len(*lines) != 0 {
			t.Errorf("%s: the run logged %q", status, *lines)
		}
	}
}

func TestPhaseTwoWaitsUntilTheRefreshSucceeds(t *testing.T) {
	cli := &fakeCLI{}
	inTurn(cli, map[string][]string{refreshesCall: {
		refreshes("refresh-new", "Pending", "", 0, ""),
		refreshes("refresh-new", "InProgress", warmingUp, 0, ""),
		refreshes("refresh-new", "InProgress", warmingUp, 0, ""),
		refreshes("refresh-new", "Successful", "", 100, "2026-11-30T12:02:31+00:00"),
	}})
	run, lines := coreRun(cli, "")
	if err := run.waitForRefresh(context.Background(), "refresh-old",
		refreshTimeout); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(*lines, "\n"))
	}
	if reads := countCalls(cli, refreshesCall); reads != 4 {
		t.Errorf("the run read the refresh %d times, want until it ended", reads)
	}
	log := strings.Join(*lines, "\n")
	checkText(t, "the log", log, "The group clanker-fixture-core replaces the instance of "+
		"the core with the instance refresh refresh-new. The dashboard is away while the one "+
		"instance is replaced. The installer waits up to 15m0s.",
		"the instance refresh is Pending, 0% complete.",
		"the instance refresh is InProgress, 0% complete: "+warmingUp,
		"The instance refresh ended after 2m31s: the group replaced the instance of the core.")
	if strings.Count(log, warmingUp) != 1 {
		t.Errorf("the log repeats a progress that did not change:\n%s", log)
	}
}

// A run after an interrupted wait waits for the refresh that still runs, though the apply
// started none.
func TestPhaseTwoWaitsForARefreshThatStillRuns(t *testing.T) {
	cli := &fakeCLI{}
	inTurn(cli, map[string][]string{refreshesCall: {
		refreshes("refresh-new", "InProgress", warmingUp, 0, ""),
		refreshes("refresh-new", "Successful", "", 100, "2026-11-30T12:05:00Z"),
	}})
	run, lines := coreRun(cli, "")
	if err := run.waitForRefresh(context.Background(), "refresh-new",
		refreshTimeout); err != nil {
		t.Fatal(err)
	}
	checkText(t, "the log", strings.Join(*lines, "\n"), "The instance refresh ended after 5m0s")
}

func TestPhaseTwoFailsWithTheReasonOfARefreshThatFailed(t *testing.T) {
	for _, status := range refreshFailures {
		cli := &fakeCLI{}
		inTurn(cli, map[string][]string{refreshesCall: {
			refreshes("refresh-new", "InProgress", warmingUp, 0, ""),
			refreshes("refresh-new", status, "The instance i-new failed its health checks.", 0,
				"2026-11-30T12:09:00Z"),
		}})
		run, _ := coreRun(cli, "")
		err := run.waitForRefresh(context.Background(), "", refreshTimeout)
		if err == nil {
			t.Fatalf("a refresh that ended %s passed", status)
		}
		checkText(t, "the error", err.Error(), "the instance refresh refresh-new of the group "+
			"clanker-fixture-core ended after 9m0s with the status "+status+", 0% complete: "+
			"The instance i-new failed its health checks.", "console of EC2 (Get system log)")
	}
}

func TestPhaseTwoStopsWaitingForARefreshAfterTheLimit(t *testing.T) {
	cli := &fakeCLI{answers: map[string]string{
		refreshesCall: refreshes("refresh-new", "InProgress", warmingUp, 0, "")}}
	run, _ := coreRun(cli, "")
	err := run.waitForRefresh(context.Background(), "", 20*time.Millisecond)
	if err == nil {
		t.Fatal("a refresh that does not end passed")
	}
	checkText(t, "the error", err.Error(), "did not end within 20ms: it is InProgress, 0% "+
		"complete: "+warmingUp, "Get system log", "Run the installation again")
}

func TestPhaseTwoFailsWhenItCannotReadTheRefreshes(t *testing.T) {
	cli := &fakeCLI{errors: map[string]error{refreshesCall: errors.New("aws autoscaling " +
		"describe-instance-refreshes: AccessDenied")}}
	run, _ := coreRun(cli, "")
	if _, err := run.refreshBefore(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "read the instance refreshes of the group "+
			"clanker-fixture-core: aws autoscaling describe-instance-refreshes: AccessDenied") {
		t.Errorf("err = %v, want the failed read", err)
	}
	run.record.Outputs.AutoScalingGroup = ""
	if before, err := run.refreshBefore(context.Background()); before != "" || err != nil {
		t.Errorf("before a first phase 2 = %q, %v; want no read", before, err)
	}
}

// groups is the answer of describe-auto-scaling-groups for the check of the health: the
// version of the group, and instances as pairs of ID and version.
func groups(version string, instances ...string) string {
	parts := []string{}
	for index := 0; index+1 < len(instances); index += 2 {
		parts = append(parts, fmt.Sprintf(`{"id":%q,"version":%q}`, instances[index],
			instances[index+1]))
	}
	return fmt.Sprintf(`[{"version":%q,"instances":[%s]}]`, version, strings.Join(parts, ","))
}

func targets(entries ...string) string {
	return "[" + strings.Join(entries, ",") + "]"
}

// dashboard stands in for the dashboard behind the load balancer.
func dashboard(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestCheckHealthPassesForAHealthyInstanceOfTheVersionOfTheGroup(t *testing.T) {
	cli := &fakeCLI{}
	// The group replaces i-old of version 2 with i-new of version 3.
	inTurn(cli, map[string][]string{
		groupCall: {groups("3", "i-old", "2"), groups("3", "i-old", "2", "i-new", "3"),
			groups("3", "i-new", "3")},
		targetsCall: {targets(target("i-old", "healthy", "", "")),
			targets(target("i-old", "draining", "", ""), target("i-new", "initial", "", "")),
			targets(target("i-new", "healthy", "", ""))},
	})
	run, lines := coreRun(cli, dashboard(t))
	if err := run.checkHealth(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(*lines, "\n"))
	}
	if reads := countCalls(cli, targetsCall); reads != 3 {
		t.Errorf("the check read the targets %d times, want 3", reads)
	}
	if !slices.Contains(*lines, "The load balancer reports the core healthy: the instance "+
		"i-new, of version 3 of the launch template, the version of the group.") {
		t.Errorf("the log does not name the new instance:\n%s", strings.Join(*lines, "\n"))
	}
	checkText(t, "the log", strings.Join(*lines, "\n"), "/healthz answers from this machine.")
}

func TestCheckHealthFailsWhenOnlyAnInstanceOfAnOlderVersionIsHealthy(t *testing.T) {
	cli := &fakeCLI{answers: map[string]string{
		groupCall:   groups("3", "i-old", "2", "i-new", "3"),
		targetsCall: targets(target("i-old", "healthy", "", ""))}}
	run, lines := coreRun(cli, dashboard(t))
	err := run.checkHealth(context.Background())
	if err == nil {
		t.Fatalf("the check passed for an instance of an older version:\n%s",
			strings.Join(*lines, "\n"))
	}
	if reads := countCalls(cli, targetsCall); reads != 30 {
		t.Errorf("the check read the targets %d times, want 30 before it fails", reads)
	}
	checkText(t, "the error", err.Error(), "healthy only instances that are not of version 3 "+
		"of the launch template, which the group clanker-fixture-core uses: i-old (version 2) "+
		"is healthy; i-new (version 3) is not registered", "Get system log",
		"Start an instance refresh of the group")
}

func TestCheckHealthFailsWhenNoInstanceIsHealthy(t *testing.T) {
	cli := &fakeCLI{answers: map[string]string{
		groupCall: groups("3", "i-new", "3"),
		targetsCall: targets(target("i-new", "unhealthy", "Target.Timeout",
			"Request timed out"))}}
	run, _ := coreRun(cli, dashboard(t))
	err := run.checkHealth(context.Background())
	if err == nil {
		t.Fatal("the check passed without a healthy target")
	}
	checkText(t, "the error", err.Error(), "the load balancer reports no healthy instance "+
		"of the core: i-new (version 3) is unhealthy (Target.Timeout: Request timed out)",
		"Get system log")
}

func TestCheckHealthFailsWhenTheGroupIsMissing(t *testing.T) {
	cli := &fakeCLI{answers: map[string]string{groupCall: "[]", targetsCall: "[]"}}
	run, _ := coreRun(cli, dashboard(t))
	err := run.checkHealth(context.Background())
	if err == nil || !strings.Contains(err.Error(), "the group clanker-fixture-core of the "+
		"core does not exist") {
		t.Errorf("err = %v, want the missing group", err)
	}
}

// The wait for a refresh lasts as long as OpenTofu waits for the first core.
func TestRefreshTimeoutIsTheCapacityTimeoutOfTheGroup(t *testing.T) {
	files, err := stack.AWS()
	if err != nil {
		t.Fatal(err)
	}
	core, err := fs.ReadFile(files, "core.tf")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`wait_for_capacity_timeout\s*=\s*"([^"]+)"`).FindSubmatch(core)
	if found == nil {
		t.Fatal("core.tf has no wait_for_capacity_timeout")
	}
	timeout, err := time.ParseDuration(string(found[1]))
	if err != nil || timeout != refreshTimeout {
		t.Fatalf("core.tf waits %q for capacity, the installer %s for a refresh", found[1],
			refreshTimeout)
	}
}
