package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/scrub"
)

// deniedRunners fail each job of kind as a runner fails a job that AWS denied: the log has
// the whole output, with the denial near its start, and the error only its end.
type deniedRunners struct {
	fakeRunners
	kind string
}

const deniedOutput = "Error: creating IAM Role (role-a): api error AccessDenied: not " +
	"authorized to perform: iam:TagRole. call the GetRequestAuthorizationDetails API with " +
	"the following authorization id: abcdefghijklmnopqrstuvwxy\n"

func (r *deniedRunners) Run(ctx context.Context, job jobspec.Job) (jobspec.Result, error) {
	if job.Spec.Kind != r.kind {
		return r.fakeRunners.Run(ctx, job)
	}
	fmt.Fprint(job.Log, deniedOutput+strings.Repeat("more output\n", 500))
	return jobspec.Result{}, errors.New("tofu " + r.kind + ": exit status 1: more output")
}

// denialHook records the output that it gets and gives one reason, which holds a value that
// the scrubber knows.
type denialHook struct {
	mu      sync.Mutex
	outputs []string
}

const scrubbedTag = "denial-hook-tag-value-0001"

func (h *denialHook) explain(_ context.Context, output string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.outputs = append(h.outputs, output)
	return []string{"AWS refused iam:TagRole (authorization abcdefghijklmnopqrstuvwxy):\n" +
		"  tags of the request (aws:RequestTag): owner=" + scrubbedTag}
}

func lastEvent(t *testing.T, o *Orchestrator, kind string) audit.Event {
	t.Helper()
	events, err := o.Audit.Query(audit.Filter{Types: []string{kind}, Descending: true,
		Limit: 1})
	if err != nil || len(events) != 1 {
		t.Fatalf("events %s: %v, %v", kind, events, err)
	}
	return events[0]
}

func checkDenials(t *testing.T, o *Orchestrator, hook *denialHook, event audit.Event) {
	t.Helper()
	if len(hook.outputs) != 1 || !strings.Contains(hook.outputs[0], deniedOutput) {
		t.Fatalf("the hook got %d outputs, want the whole log of the failed job once",
			len(hook.outputs))
	}
	want := []any{"AWS refused iam:TagRole (authorization abcdefghijklmnopqrstuvwxy):\n" +
		"  tags of the request (aws:RequestTag): owner=[REDACTED]"}
	if got := event.Data["denials"]; !reflect.DeepEqual(got, want) {
		t.Errorf("denials of %s = %#v, want %#v", event.Type, got, want)
	}
	log, err := o.JobLog(int64(event.Data["job"].(float64)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log, "\nWhy the cloud denied access:\nAWS refused iam:TagRole") ||
		strings.Contains(log, scrubbedTag) ||
		strings.Index(log, "Why the cloud denied") > strings.Index(log, "JOB FAILED") {
		t.Errorf("the job log lacks the scrubbed reason before the failure:\n%s",
			log[max(0, len(log)-600):])
	}
}

func TestAFailedPlanOnTheCloudCarriesTheReasonsOfItsDenials(t *testing.T) {
	scrub.Add(scrubbedTag)
	o, _ := cloudOrchestrator(t, sandbox, &sessionIssuer{}, "00-bootstrap")
	o.Runners = &deniedRunners{kind: jobspec.KindPlan}
	hook := &denialHook{}
	o.Hooks.Denials = hook.explain
	wi, err := planNew(t, o, sandbox.Name, sandbox.BlankSlateLayers())
	if err == nil || wi.State != StateFailed {
		t.Fatalf("state %s, error %v; want a failed plan", wi.State, err)
	}
	checkDenials(t, o, hook, lastEvent(t, o, "plan.failed"))
}

func TestAFailedApplyOnTheCloudCarriesTheReasonsOfItsDenials(t *testing.T) {
	scrub.Add(scrubbedTag)
	o, _ := cloudOrchestrator(t, sandbox, &sessionIssuer{}, "00-bootstrap")
	o.Runners = &deniedRunners{kind: jobspec.KindApply}
	hook := &denialHook{}
	o.Hooks.Denials = hook.explain
	if wi := approvedApply(t, o, sandbox.Name, "10-network"); wi.State != StateFailed {
		t.Fatalf("state %s, want Failed", wi.State)
	}
	checkDenials(t, o, hook, lastEvent(t, o, "apply.failed"))
}

func TestWithoutTheHookOrADenialAFailedJobCarriesNoReasons(t *testing.T) {
	o, _ := cloudOrchestrator(t, localEnv, nil)
	o.Runners = &deniedRunners{kind: jobspec.KindPlan}
	if _, err := planNew(t, o, localEnv.Name, []string{"00-bootstrap"}); err == nil {
		t.Fatal("the plan did not fail")
	}
	event := lastEvent(t, o, "plan.failed")
	if _, found := event.Data["denials"]; found {
		t.Errorf("a plan.failed without the hook has denials: %v", event.Data)
	}
	log, err := o.JobLog(int64(event.Data["job"].(float64)))
	if err != nil || strings.Contains(log, "Why the cloud") {
		t.Errorf("the log has reasons without the hook: %v", err)
	}

	o, _ = cloudOrchestrator(t, sandbox, &sessionIssuer{}, "00-bootstrap")
	o.Runners = &deniedRunners{kind: jobspec.KindPlan}
	o.Hooks.Denials = func(context.Context, string) []string { return nil }
	if _, err := planNew(t, o, sandbox.Name, sandbox.BlankSlateLayers()); err == nil {
		t.Fatal("the plan did not fail")
	}
	if _, found := lastEvent(t, o, "plan.failed").Data["denials"]; found {
		t.Error("a plan.failed whose output the hook did not explain has denials")
	}
}
