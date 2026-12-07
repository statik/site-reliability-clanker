package gcprunner_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/statik/site-reliability-clanker/internal/dispatch"
	"github.com/statik/site-reliability-clanker/internal/gcprunner"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

const (
	coreURL      = "https://core.example.test"
	accessToken  = "ya29.access-token-of-the-core"
	plannerJob   = "clanker-dev-planner"
	applierJob   = "clanker-dev-applier-10"
	plannerID    = "100000000000000000001"
	applierID    = "100000000000000000002"
	plannerEmail = "clanker-dev-run-planner@fixture-project.iam.gserviceaccount.com"
	applierEmail = "clanker-dev-run-applier-10@fixture-project.iam.gserviceaccount.com"
)

// clock is the time of a launcher, which a test moves.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(by time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(by)
}

// fixture is a launcher with a planner and the applier of 10-network, against a Cloud Run
// stand-in and the keys of a signer.
type fixture struct {
	launcher *gcprunner.Launcher
	run      *gcptest.CloudRun
	signer   *gcptest.Signer
	clock    *clock
}

func config() gcprunner.Config {
	return gcprunner.Config{Project: gcptest.DefaultID, Region: "us-central1",
		CoreURL: coreURL, Container: "runner", Runners: map[string]gcprunner.Runner{
			"planner": {Job: plannerJob, Email: plannerEmail, UniqueID: plannerID},
			"applier-10-network": {Job: applierJob, Email: applierEmail,
				UniqueID: applierID}}}
}

// newFixture returns a launcher whose executions end with outcome.
func newFixture(t *testing.T, outcome string) *fixture {
	t.Helper()
	run := &gcptest.CloudRun{Jobs: []string{plannerJob, applierJob}, Token: accessToken,
		Outcome: outcome, Pending: 1}
	runURL := gcptest.StartCloudRun(t, run)
	signer := gcptest.StartSigner(t)
	l, err := gcprunner.New(config(), oauth2.StaticTokenSource(
		&oauth2.Token{AccessToken: accessToken}))
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{now: time.Now().Truncate(time.Second)}
	l.RunURL, l.KeysURL, l.Poll, l.Now = runURL, signer.URL(), 5*time.Millisecond, c.Now
	return &fixture{launcher: l, run: run, signer: signer, clock: c}
}

// plan and apply are jobs whose Google credential expires after left.
func (f *fixture) plan(left time.Duration) jobspec.Spec {
	return jobspec.Spec{Kind: jobspec.KindPlan, Env: "dev", Cloud: "gcp", Layer: "10-network",
		GCP: &jobspec.GCPToken{AccessToken: "ya29.credential-of-the-job",
			ServiceAccount: "clanker-dev-planner@fixture", Expires: f.clock.Now().Add(left)}}
}

func (f *fixture) apply(layer string, left time.Duration) jobspec.Spec {
	spec := f.plan(left)
	spec.Kind, spec.Layer = jobspec.KindApply, layer
	return spec
}

// launched is a launch that runs in the background.
type launched struct {
	token     string
	execution gcptest.Execution
	cancel    context.CancelFunc
	done      chan error
}

// launchInBackground starts Launch with a new token and returns when the launcher recorded
// the execution: Cloud Run got the first look at it, which comes after the record.
func (f *fixture) launchInBackground(t *testing.T, spec jobspec.Spec) launched {
	t.Helper()
	started := launched{token: fmt.Sprintf("job-token-%d-%d", time.Now().UnixNano(),
		len(f.run.Executions())), done: make(chan error, 1)}
	var ctx context.Context
	ctx, started.cancel = context.WithCancel(context.Background())
	t.Cleanup(started.cancel)
	go func() { started.done <- f.launcher.Launch(ctx, started.token, spec) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, execution := range f.run.Executions() {
			if execution.Env[dispatch.TokenEnv] == started.token && looked(f.run, execution) {
				started.execution = execution
				return started
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("the launcher started no execution that Cloud Run was asked about")
	return launched{}
}

func looked(run *gcptest.CloudRun, execution gcptest.Execution) bool {
	for _, call := range run.Calls("run.executions.get") {
		if strings.HasSuffix(call.Path, "/executions/"+execution.ID()) {
			return true
		}
	}
	return false
}

func TestLaunchRunsTheJobOfTheIdentityWithTheOverrides(t *testing.T) {
	cases := []struct {
		name        string
		spec        func(f *fixture) jobspec.Spec
		job, timout string
	}{
		{"a plan runs as the planner", func(f *fixture) jobspec.Spec {
			return f.plan(15 * time.Minute)
		}, plannerJob, "1500s"},
		{"an apply runs as the applier of its layer", func(f *fixture) jobspec.Spec {
			return f.apply("10-network", time.Hour)
		}, applierJob, "4200s"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, gcptest.ExecutionSucceeded)
			if err := f.launcher.Launch(context.Background(), "job-token-1", c.spec(f)); err != nil {
				t.Fatal(err)
			}
			executions := f.run.Executions()
			if len(executions) != 1 {
				t.Fatalf("Cloud Run started %d executions, want 1", len(executions))
			}
			got := executions[0]
			want := map[string]string{dispatch.CoreURLEnv: coreURL,
				dispatch.TokenEnv: "job-token-1"}
			if got.Job != c.job || got.Container != "runner" || got.TaskCount != 1 ||
				got.Timeout != c.timout || len(got.Env) != 2 ||
				got.Env[dispatch.CoreURLEnv] != want[dispatch.CoreURLEnv] ||
				got.Env[dispatch.TokenEnv] != want[dispatch.TokenEnv] {
				t.Errorf("Cloud Run ran %+v, want the job %s with the container runner, 1 task, "+
					"the timeout %s and the env %v", got, c.job, c.timout, want)
			}
			for _, call := range f.run.Calls("") {
				if call.Token != accessToken {
					t.Errorf("%s carried the token %q, want the access token of the core",
						call.Method, call.Token)
				}
			}
		})
	}
}

func TestAJobWithoutARunnerOnGoogleCloudStartsNothing(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionSucceeded)
	noCredential := f.plan(time.Hour)
	noCredential.GCP = nil
	cases := []struct {
		name string
		spec jobspec.Spec
		want string
	}{
		{"a runbook", jobspec.Spec{Kind: jobspec.KindRunbook, Runbook: "restart"},
			"a runbook job has no runner on Google Cloud yet"},
		{"a diagnose job", jobspec.Spec{Kind: jobspec.KindDiagnose},
			"a diagnose job has no runner on Google Cloud yet"},
		{"an apply of a layer without a job", f.apply("20-cluster", time.Hour),
			"no Cloud Run job for the identity applier-20-cluster"},
		{"an apply without a layer", f.apply("", time.Hour), "names no layer"},
		{"no credential", noCredential, "has no Google credential"},
		{"an expired credential", f.apply("10-network", -time.Second), "expired at"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := f.launcher.Launch(context.Background(), "job-token-1", c.spec)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
		})
	}
	if calls := f.run.Calls(""); len(calls) != 0 {
		t.Errorf("Cloud Run got %d calls, want none", len(calls))
	}
}

func TestAnExecutionThatDoesNotSucceedIsAnError(t *testing.T) {
	cases := []struct{ outcome, want string }{
		{gcptest.ExecutionFailed, "failed: Task runner-0 exited with exit code 1"},
		{gcptest.ExecutionCancelled, "was cancelled: The execution was cancelled."},
	}
	for _, c := range cases {
		t.Run(c.outcome, func(t *testing.T) {
			f := newFixture(t, c.outcome)
			const token = "job-token-in-the-message"
			f.run.FailedMessage = "Task runner-0 exited with exit code 1 (" + token + ")"
			err := f.launcher.Launch(context.Background(), token, f.plan(time.Hour))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
			checkNoSecret(t, err, token)
		})
	}
}

func TestTheEndOfTheJobCancelsItsExecution(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionRunning)
	started := f.launchInBackground(t, f.plan(time.Hour))
	started.cancel()
	var err error
	select {
	case err = <-started.done:
	case <-time.After(5 * time.Second):
		t.Fatal("Launch did not return after the end of its context")
	}
	if err == nil || !errors.Is(err, context.Canceled) ||
		!strings.Contains(err.Error(), "told Cloud Run to cancel the runner execution "+
			started.execution.Name) {
		t.Fatalf("error = %v, want the end of the job and the cancel of its execution", err)
	}
	cancels := f.run.Calls("run.executions.cancel")
	if len(cancels) != 1 || !strings.HasSuffix(cancels[0].Path, started.execution.ID()+
		":cancel") || cancels[0].Token != accessToken {
		t.Errorf("Cloud Run got the cancels %+v, want one of %s", cancels, started.execution.Name)
	}
}

func TestAnExecutionThatCannotBeReadIsCancelled(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionRunning)
	f.run.Fail("run.executions.get", gcptest.Error{Status: http.StatusInternalServerError,
		Reason: "INTERNAL", Message: "backend error"})
	err := f.launcher.Launch(context.Background(), "job-token-1", f.plan(time.Hour))
	if err == nil || !strings.Contains(err.Error(), "backend error") ||
		!strings.Contains(err.Error(), "told Cloud Run to cancel") {
		t.Fatalf("error = %v, want the failed reads and the cancel", err)
	}
	if gets := len(f.run.Calls("run.executions.get")); gets != 3 {
		t.Errorf("the launcher looked %d times, want 3 before it gave up", gets)
	}
	if cancels := len(f.run.Calls("run.executions.cancel")); cancels != 1 {
		t.Errorf("the launcher sent %d cancels, want 1", cancels)
	}
}

func TestAFailedCancelIsInTheError(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionRunning)
	f.run.Fail("run.executions.cancel", gcptest.Error{Status: http.StatusForbidden,
		Reason: "PERMISSION_DENIED", Message: "Permission 'run.executions.cancel' denied"})
	started := f.launchInBackground(t, f.plan(time.Hour))
	started.cancel()
	err := <-started.done
	if err == nil || !strings.Contains(err.Error(), "could not cancel") ||
		!strings.Contains(err.Error(), "Permission 'run.executions.cancel' denied") {
		t.Fatalf("error = %v, want the refused cancel", err)
	}
}

func TestARefusedRunHidesTheJobToken(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionSucceeded)
	const token = "job-token-that-google-echoes"
	f.run.Fail("run.jobs.run", gcptest.Error{Status: http.StatusBadRequest,
		Reason: "INVALID_ARGUMENT", Message: "env CLANKER_JOB_TOKEN=" + token + " is not valid"})
	err := f.launcher.Launch(context.Background(), token, f.plan(time.Hour))
	if err == nil || !strings.Contains(err.Error(), "CLANKER_JOB_TOKEN=[job token] is not valid") ||
		!strings.Contains(err.Error(), "roles/run.jobsExecutorWithOverrides") {
		t.Fatalf("error = %v, want the refusal without the token and the role to grant", err)
	}
	checkNoSecret(t, err, token)
}

func TestAJobThatCloudRunDoesNotHaveIsAnError(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionSucceeded)
	f.run.Jobs = nil
	err := f.launcher.Launch(context.Background(), "job-token-1", f.plan(time.Hour))
	if err == nil || !strings.Contains(err.Error(), "start the Cloud Run job "+plannerJob) ||
		!strings.Contains(err.Error(), "404") {
		t.Fatalf("error = %v, want the failed start", err)
	}
}

func TestARunWithoutAnExecutionNameIsAnError(t *testing.T) {
	f := newFixture(t, gcptest.ExecutionSucceeded)
	f.run.Unnamed = true
	err := f.launcher.Launch(context.Background(), "job-token-1", f.plan(time.Hour))
	if err == nil || !strings.Contains(err.Error(), "names no execution of that job") {
		t.Fatalf("error = %v, want the missing execution", err)
	}
	if gets := len(f.run.Calls("run.executions.get")); gets != 0 {
		t.Errorf("the launcher looked %d times at an execution without a name", gets)
	}
}

// checkNoSecret fails when the error, in each of its printed forms, holds a secret. An empty
// secret is no secret.
func checkNoSecret(t *testing.T, err error, secrets ...string) {
	t.Helper()
	for _, form := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		printed := fmt.Sprintf(form, err)
		for _, secret := range secrets {
			if secret != "" && strings.Contains(printed, secret) {
				t.Errorf("the error printed with %s holds a secret", form)
			}
		}
	}
}

// captureLog sends the log lines of the test to a buffer.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var printed bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&lockedWriter{w: &printed}, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &printed
}

// lockedWriter lets the goroutine of a launch and the test write the same buffer.
type lockedWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func TestConfigNeedsOneJobAndOneAccountForEachIdentity(t *testing.T) {
	cases := []struct {
		name   string
		change func(c *gcprunner.Config)
		want   string
	}{
		{"no project", func(c *gcprunner.Config) { c.Project = "" }, "has no project"},
		{"no container", func(c *gcprunner.Config) { c.Container = "" }, "has no container"},
		{"a core URL without TLS", func(c *gcprunner.Config) { c.CoreURL = "http://10.0.0.5:7070" },
			"not an https URL"},
		{"no planner", func(c *gcprunner.Config) { delete(c.Runners, "planner") },
			"no job for the planner"},
		{"another identity", func(c *gcprunner.Config) {
			c.Runners["runbook"] = gcprunner.Runner{Job: "j", Email: "e", UniqueID: "3"}
		}, `the identity "runbook"`},
		{"no unique ID", func(c *gcprunner.Config) {
			c.Runners["planner"] = gcprunner.Runner{Job: plannerJob, Email: plannerEmail}
		}, "the runner of planner has no job, no email or no unique ID"},
		{"a shared account", func(c *gcprunner.Config) {
			c.Runners["applier-10-network"] = gcprunner.Runner{Job: applierJob,
				Email: applierEmail, UniqueID: plannerID}
		}, "share the account " + plannerID},
		{"a shared email", func(c *gcprunner.Config) {
			c.Runners["applier-10-network"] = gcprunner.Runner{Job: applierJob,
				Email: plannerEmail, UniqueID: applierID}
		}, "share the account " + plannerEmail},
		{"a shared job", func(c *gcprunner.Config) {
			c.Runners["applier-10-network"] = gcprunner.Runner{Job: plannerJob,
				Email: applierEmail, UniqueID: applierID}
		}, "share the job " + plannerJob},
	}
	if err := config().Check(); err != nil {
		t.Fatalf("the config of the fixture: %v", err)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			changed := config()
			c.change(&changed)
			_, err := gcprunner.New(changed, oauth2.StaticTokenSource(&oauth2.Token{}))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
		})
	}
}
