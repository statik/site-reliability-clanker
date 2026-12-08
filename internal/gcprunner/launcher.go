// Package gcprunner starts the runners of jobs on Google Cloud: each runner is one execution
// of a Cloud Run job, and each identity (planner, applier-<layer>) has its own job and its
// own runner account. A runner reaches the core through the internal load balancer, so the
// core cannot tell it by its address. It proves which runner it is with the first fetch of
// its job instead, and the launcher checks that proof (Verify). The package starts no
// program, so the core of the control plane can use it.
package gcprunner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/statik/site-reliability-clanker/internal/dispatch"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

const (
	// DefaultRunURL is the root of the Cloud Run Admin API v2.
	DefaultRunURL = "https://run.googleapis.com/v2/"
	// defaultPoll is the time between two looks at a running execution.
	defaultPoll = 10 * time.Second
	// maxMisses is how many looks in a row can fail before the launcher gives up on an
	// execution.
	maxMisses = 3
	// timeoutAfterCredential is how long a task may run after the credential of its job
	// expired: the design of #388 sets the task timeout to the grant and 10 minutes, so that
	// a runner can still report a failure after its credential ended.
	timeoutAfterCredential = 10 * time.Minute
	// cancelTimeout bounds the request that cancels an execution after its job ended. Cloud
	// Run gives a cancelled task 10 seconds from SIGTERM to SIGKILL (the container runtime
	// contract of Cloud Run), so the launcher waits no longer for the answer and does not
	// wait for the task to end.
	cancelTimeout = 10 * time.Second
	// maxAnswer bounds an answer of Cloud Run.
	maxAnswer = 1 << 20
	// hiddenToken stands for the job token in a text that Cloud Run returns.
	hiddenToken = "[job token]"
)

// identityPattern is an identity of a runner: planner or applier-<layer>.
var identityPattern = regexp.MustCompile(`^(planner|applier-[0-9]{2}-[a-z][a-z0-9-]*)$`)

// Runner is the Cloud Run job and the runner account of one identity.
type Runner struct {
	// Job is the name of the Cloud Run job, without its project and region.
	Job string
	// Email is the email of the runner account that the job runs as. Errors name it.
	Email string
	// UniqueID is the unique ID of the runner account: the sub claim of its ID tokens. The
	// core compares this ID, not the email, because a new account can have the email of a
	// deleted one.
	UniqueID string
}

// Config says where the runners run on Google Cloud.
type Config struct {
	Project string
	Region  string
	// CoreURL is the address of the core as a runner reaches it: the name of the dashboard
	// on the internal load balancer. Each runner gets it, and each ID token of a runner must
	// have it as its audience.
	CoreURL string
	// Container is the name of the runner container in each job. It gets the address of the
	// core and the token of the job.
	Container string
	// Runners has the job and the runner account of each identity: planner and
	// applier-<layer>.
	Runners map[string]Runner
}

// Check returns an error when the config is not complete, or when two identities share a
// job or a runner account. An ID token proves the account, not the execution, so each
// identity needs an account of its own: otherwise the code of a plan could take the job of
// an apply.
func (c Config) Check() error {
	for _, field := range []struct{ name, value string }{{"project", c.Project},
		{"region", c.Region}, {"core URL", c.CoreURL}, {"container", c.Container}} {
		if field.value == "" {
			return fmt.Errorf("the runner setting on Google Cloud has no %s", field.name)
		}
	}
	if address, err := url.Parse(c.CoreURL); err != nil || address.Scheme != "https" ||
		address.Host == "" {
		return fmt.Errorf("the core URL %q of the runners is not an https URL with a host",
			c.CoreURL)
	}
	if _, found := c.Runners["planner"]; !found {
		return errors.New("the runner setting on Google Cloud has no job for the planner")
	}
	return c.checkRunners()
}

// checkRunners returns an error when a runner has an identity that is not known or is not
// complete, or when two identities share a job or a runner account.
func (c Config) checkRunners() error {
	seen := map[string]string{}
	for identity, runner := range c.Runners {
		if err := checkRunnerSetting(identity, runner); err != nil {
			return err
		}
		for _, part := range []string{"job " + runner.Job, "account " + runner.UniqueID,
			"account " + runner.Email} {
			if other, shared := seen[part]; shared {
				return fmt.Errorf("%s and %s share the %s: each identity needs its own job "+
					"and runner account", other, identity, part)
			}
			seen[part] = identity
		}
	}
	return nil
}

// checkRunnerSetting returns an error when the identity of a runner is not planner or
// applier-<layer>, or when the runner has no job, no email or no unique ID.
func checkRunnerSetting(identity string, runner Runner) error {
	if !identityPattern.MatchString(identity) {
		return fmt.Errorf("the runner setting names the identity %q, which is not planner "+
			"or applier-<layer>", identity)
	}
	if runner.Job == "" || runner.Email == "" || runner.UniqueID == "" {
		return fmt.Errorf("the runner of %s has no job, no email or no unique ID", identity)
	}
	return nil
}

// Launcher starts each runner as an execution of the Cloud Run job of the identity of its
// job. It keeps each execution while its job runs, so use one *Launcher for all jobs. New
// makes one and sets each field.
type Launcher struct {
	Config Config
	// Tokens gives the access tokens of the core, which may run the jobs with overrides.
	Tokens oauth2.TokenSource
	// HTTP makes the calls to Cloud Run and the reads of the keys of Google.
	HTTP *http.Client
	// RunURL is the root of the Cloud Run Admin API v2, DefaultRunURL, and KeysURL the
	// address of the keys of Google, DefaultKeysURL. Tests point them at stand-ins.
	RunURL, KeysURL string
	// Poll is the time between two looks at a running execution: 10 seconds.
	Poll time.Duration
	// Now gives the time: time.Now. Tests replace it.
	Now func() time.Time

	mu       sync.Mutex
	launches map[string]*launch
	keys     keyCache
}

var (
	_ dispatch.Launcher = (*Launcher)(nil)
	_ dispatch.Verifier = (*Launcher)(nil)
)

// New returns a launcher with config, which it checks, and the access tokens of the core.
func New(config Config, tokens oauth2.TokenSource) (*Launcher, error) {
	if err := config.Check(); err != nil {
		return nil, err
	}
	return &Launcher{Config: config, Tokens: tokens, HTTP: &http.Client{Timeout: time.Minute},
		RunURL: DefaultRunURL, KeysURL: DefaultKeysURL, Poll: defaultPoll, Now: time.Now}, nil
}

// launch is what the launcher keeps of one job while its runner runs.
type launch struct {
	identity string
	runner   Runner
	// started is the time just before the call that started the execution.
	started time.Time
	// execution is the ID of the execution, the last part of its name. It is empty until
	// Cloud Run answered the call.
	execution string
}

// Launch runs the Cloud Run job of the identity of the job, and returns when the execution
// ended. It returns nil when the execution succeeded. When ctx ends first, Launch cancels
// the execution. Only plan and apply jobs have an identity with a job on Google Cloud.
//
// The token goes only into the overrides of the execution. No error and no log line holds
// it.
func (l *Launcher) Launch(ctx context.Context, token string, spec jobspec.Spec) error {
	identity, err := identityOf(spec)
	if err != nil {
		return err
	}
	runner, found := l.Config.Runners[identity]
	if !found {
		return fmt.Errorf("the control plane has no Cloud Run job for the identity %s, so it "+
			"cannot start the runner of the %s job of %s", identity, spec.Kind, spec.Layer)
	}
	timeout, err := l.timeout(spec)
	if err != nil {
		return err
	}
	hide := hider(token)
	l.remember(token, &launch{identity: identity, runner: runner, started: l.Now()})
	defer l.forget(token)
	name, err := l.run(ctx, runner.Job, token, timeout, hide)
	if err != nil {
		return err
	}
	l.recordExecution(token, name)
	slog.Info("a runner execution started", "identity", identity, "execution", name,
		"timeout", timeout)
	return l.wait(ctx, name, hide)
}

// identityOf returns the identity of the runner of a job, named as broker.IdentityFor names
// it.
func identityOf(spec jobspec.Spec) (string, error) {
	switch spec.Kind {
	case jobspec.KindPlan:
		return "planner", nil
	case jobspec.KindApply:
		if spec.Layer == "" {
			return "", errors.New("the apply job names no layer, so the control plane cannot " +
				"tell its applier")
		}
		return "applier-" + spec.Layer, nil
	default:
		return "", fmt.Errorf("a %s job has no runner on Google Cloud yet: only plan and apply "+
			"jobs have a Cloud Run job", spec.Kind)
	}
}

// timeout returns the task timeout of the runner of a job: the time until its credential
// expires and timeoutAfterCredential. The credential lasts as long as the grant, at most
// one hour.
func (l *Launcher) timeout(spec jobspec.Spec) (time.Duration, error) {
	if spec.GCP == nil {
		return 0, fmt.Errorf("the %s job of %s has no Google credential, so the control "+
			"plane cannot bound the time of its runner", spec.Kind, spec.Layer)
	}
	left := spec.GCP.Expires.Sub(l.Now())
	if left <= 0 {
		return 0, fmt.Errorf("the Google credential of the %s job of %s expired at %s, before "+
			"its runner started", spec.Kind, spec.Layer, spec.GCP.Expires.UTC().Format(
			time.RFC3339))
	}
	return (left + timeoutAfterCredential).Round(time.Second), nil
}

func (l *Launcher) remember(token string, started *launch) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.launches == nil {
		l.launches = map[string]*launch{}
	}
	l.launches[tokenKey(token)] = started
}

// recordExecution records the execution of the job of token from its full name.
func (l *Launcher) recordExecution(token, name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if known := l.launches[tokenKey(token)]; known != nil {
		known.execution = name[strings.LastIndex(name, "/")+1:]
	}
}

func (l *Launcher) forget(token string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.launches, tokenKey(token))
}

// launchOf returns a copy of the launch of the job of token.
func (l *Launcher) launchOf(token string) (launch, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	known := l.launches[tokenKey(token)]
	if known == nil {
		return launch{}, false
	}
	return *known, true
}

// tokenKey is what the launcher keeps of a job token: its hash.
func tokenKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// hider returns a function that replaces the token in a text.
func hider(token string) func(string) string {
	return func(text string) string {
		if token == "" {
			return text
		}
		return strings.ReplaceAll(text, token, hiddenToken)
	}
}

// variable, override, overrides and runRequest are the body of jobs.run.
type variable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type override struct {
	Name string     `json:"name"`
	Env  []variable `json:"env"`
}

type overrides struct {
	ContainerOverrides []override `json:"containerOverrides"`
	TaskCount          int        `json:"taskCount"`
	Timeout            string     `json:"timeout"`
}

type runRequest struct {
	Overrides overrides `json:"overrides"`
}

// executionName is the shape of the full name of an execution of a job.
func executionName(job string) *regexp.Regexp {
	return regexp.MustCompile(`^projects/[^/]+/locations/[^/]+/jobs/` + regexp.QuoteMeta(job) +
		`/executions/[a-z0-9-]+$`)
}

// run starts an execution of a job with the token and returns the full name of the
// execution.
func (l *Launcher) run(ctx context.Context, job, token string, timeout time.Duration,
	hide func(string) string) (string, error) {
	body, err := json.Marshal(runRequest{Overrides: overrides{
		ContainerOverrides: []override{{Name: l.Config.Container, Env: []variable{
			{Name: dispatch.CoreURLEnv, Value: l.Config.CoreURL},
			{Name: dispatch.TokenEnv, Value: token}}}},
		TaskCount: 1, Timeout: fmt.Sprintf("%ds", int64(timeout/time.Second))}})
	if err != nil {
		return "", fmt.Errorf("encode the run of the Cloud Run job %s: %w", job, err)
	}
	var operation struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	path := "projects/" + l.Config.Project + "/locations/" + l.Config.Region + "/jobs/" + job +
		":run"
	runCall := apiCall{method: http.MethodPost, path: path, body: body}
	if err := l.call(ctx, runCall, &operation, hide); err != nil {
		return "", fmt.Errorf("start the Cloud Run job %s: %w. The account of the core needs "+
			"run.jobs.runWithOverrides on the job (roles/run.jobsExecutorWithOverrides), "+
			"which the home stack grants on each job", job, err)
	}
	name := operation.Metadata.Name
	if !executionName(job).MatchString(name) {
		return "", fmt.Errorf("the operation of the run of the Cloud Run job %s names no "+
			"execution of that job: %q", job, hide(name))
	}
	return name, nil
}

// execution is the part of an execution of Cloud Run that the launcher reads.
type execution struct {
	CompletionTime string `json:"completionTime"`
	SucceededCount int    `json:"succeededCount"`
	FailedCount    int    `json:"failedCount"`
	CancelledCount int    `json:"cancelledCount"`
	Conditions     []struct {
		Type            string `json:"type"`
		State           string `json:"state"`
		Message         string `json:"message"`
		ExecutionReason string `json:"executionReason"`
	} `json:"conditions"`
}

// wait looks at the execution until it ended, and returns its outcome. When ctx ends, or
// Cloud Run cannot give the execution several times in a row, it cancels the execution.
func (l *Launcher) wait(ctx context.Context, name string, hide func(string) string) error {
	tick := time.NewTicker(l.Poll)
	defer tick.Stop()
	misses := 0
	for {
		select {
		case <-ctx.Done():
			return l.cancel(ctx, name, hide, fmt.Errorf("the job ended before its runner "+
				"execution %s ended: %w", name, ctx.Err()))
		case <-tick.C:
		}
		var state execution
		err := l.call(ctx, apiCall{method: http.MethodGet, path: name}, &state, hide)
		if err == nil {
			if state.CompletionTime != "" {
				return outcome(state, name, hide)
			}
			misses = 0
			continue
		}
		// The next turn of the loop cancels the execution.
		if ctx.Err() != nil {
			continue
		}
		err = fmt.Errorf("get the runner execution %s: %w. The account of the core needs "+
			"run.executions.get on the job (roles/run.viewer)", name, err)
		if misses++; misses >= maxMisses {
			return l.cancel(ctx, name, hide, err)
		}
		slog.Warn("cannot get the runner execution", "execution", name, "error", err)
	}
}

// outcome returns nil when the one task of an ended execution succeeded.
func outcome(state execution, name string, hide func(string) string) error {
	detail := "Cloud Run gave no reason"
	for _, condition := range state.Conditions {
		if condition.Type == "Completed" && condition.Message != "" {
			detail = hide(condition.Message)
		}
	}
	switch {
	case state.SucceededCount >= 1 && state.FailedCount == 0 && state.CancelledCount == 0:
		return nil
	case state.CancelledCount > 0:
		return fmt.Errorf("the runner execution %s was cancelled: %s", name, detail)
	default:
		return fmt.Errorf("the runner execution %s failed: %s", name, detail)
	}
}

// cancel asks Cloud Run to cancel the execution of a job that ends, and returns cause. The
// context of the job can be over already, so the request has a context of its own.
func (l *Launcher) cancel(ctx context.Context, name string, hide func(string) string,
	cause error) error {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), cancelTimeout)
	defer stop()
	cancelCall := apiCall{method: http.MethodPost, path: name + ":cancel", body: []byte("{}")}
	if err := l.call(ctx, cancelCall, nil, hide); err != nil {
		return fmt.Errorf("%w. The control plane could not cancel the runner execution %s: "+
			"%w. The account of the core needs run.executions.cancel", cause, name, err)
	}
	return fmt.Errorf("%w. The control plane told Cloud Run to cancel the runner execution %s",
		cause, name)
}

// apiCall is one call of the Cloud Run API: its method, its path under RunURL, and its body,
// which is nil when the call sends no body.
type apiCall struct {
	method, path string
	body         []byte
}

// call makes one call of Cloud Run with an access token of the core and decodes the answer
// into answer, when it is not nil. No error holds the token of the job or the access token.
func (l *Launcher) call(ctx context.Context, c apiCall, answer any,
	hide func(string) string) error {
	method, path, body := c.method, c.path, c.body
	access, err := l.Tokens.Token()
	if err != nil {
		return fmt.Errorf("get an access token of the core: %w", err)
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, l.RunURL+path, reader)
	if err != nil {
		return fmt.Errorf("build the request %s %s: %w", method, path, err)
	}
	request.Header.Set("Authorization", "Bearer "+access.AccessToken)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := l.HTTP.Do(request)
	if err != nil {
		return fmt.Errorf("%s %s: %s", method, path, hide(err.Error()))
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer))
	if err != nil {
		return fmt.Errorf("read the answer of %s %s: %w", method, path, err)
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("the Cloud Run API answered %s: %s", response.Status,
			hide(googleMessage(data)))
	}
	if answer == nil {
		return nil
	}
	if err := json.Unmarshal(data, answer); err != nil {
		return fmt.Errorf("decode the answer of %s %s: %w", method, path, err)
	}
	return nil
}

// googleMessage returns the message of the error body of a Google API, or the start of the
// body when it has none.
func googleMessage(data []byte) string {
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &body) == nil && body.Error.Message != "" {
		return body.Error.Message
	}
	text := strings.TrimSpace(string(data))
	if len(text) > 300 {
		text = text[:300]
	}
	return text
}
