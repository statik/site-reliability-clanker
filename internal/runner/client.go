package runner

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/statik/site-reliability-clanker/internal/drift"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

// Client is a runner that works for a core: it asks the core for the one job of its token,
// runs it, and sends back the log and the result.
type Client struct {
	// CoreURL is the address of the control plane, for example http://127.0.0.1:7070.
	CoreURL string
	// Token is the token of the one job.
	Token  string
	Runner *Runner
	HTTP   *http.Client
	// Identity, when it is set, gives the proof of which runner this is: a Google ID token of
	// the account of the runner and the name of its Cloud Run execution. Only the first fetch
	// of the job sends them, in jobspec.RunnerIdentityHeader and
	// jobspec.RunnerExecutionHeader, and the core checks them before it gives the job. Each
	// later request carries the runner key instead. An error stops the runner before it asks
	// for the job.
	Identity func(ctx context.Context) (idToken, execution string, err error)

	// key is the runner key from the answer to the first fetch of the job. Each later
	// request sends it.
	key string
}

const (
	logInterval       = 500 * time.Millisecond
	heartbeatInterval = 10 * time.Second
	// FirstFetchFor is the most time that the first fetch of the job takes. The runner asks
	// again for that long after its first attempt while the core answers 503 Service
	// Unavailable or no answer comes. A Verifier answers 503 when it cannot check the proof
	// of the runner yet, for example before Cloud Run named the execution. No answer comes
	// while the network of a new task does not connect yet: Google documents delays of a
	// minute or more at the start of an instance with Direct VPC egress
	// (https://docs.cloud.google.com/run/docs/configuring/vpc-direct-vpc). The waits between
	// the attempts start at firstFetchWait and double up to 16 times it: 2, 4, 8, 16, 32, 32
	// and 32 seconds, so the seventh attempt starts after 94 seconds. Each attempt ends when
	// the time is over.
	FirstFetchFor = 2 * time.Minute
)

// firstFetchWait is the wait before the second attempt of the first fetch, and
// firstFetchTime the time of all its attempts. Tests shorten them.
var (
	firstFetchWait = 2 * time.Second
	firstFetchTime = FirstFetchFor
)

// statusError is an answer of the core with a status of 300 or more.
type statusError struct {
	method, path string
	status       int
	text         string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%s %s: the core answered %d: %s", e.method, e.path, e.status, e.text)
}

func (c *Client) call(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	answer, _, err := c.exchange(ctx, method, path, body, nil)
	return answer, err
}

// exchange sends one request to the core with the headers of extra and returns the body and
// the header of the answer. No error holds a value of extra.
func (c *Client) exchange(ctx context.Context, method, path string, body []byte,
	extra http.Header) ([]byte, http.Header, error) {
	request, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.CoreURL, "/")+
		"/runner/v1/"+path, bytes.NewReader(body))
	if err != nil {
		return nil, nil, fmt.Errorf("build the request for %s: %w", path, err)
	}
	for name, values := range extra {
		request.Header[name] = values
	}
	request.Header.Set("Authorization", "Bearer "+c.Token)
	if c.key != "" {
		request.Header.Set(jobspec.RunnerKeyHeader, c.key)
	}
	response, err := c.HTTP.Do(request)
	if err != nil {
		return nil, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("read the answer of %s %s: %w", method, path, err)
	}
	if response.StatusCode >= 300 {
		return nil, nil, &statusError{method: method, path: path, status: response.StatusCode,
			text: strings.TrimSpace(string(answer))}
	}
	return answer, response.Header, nil
}

// logSender sends what a job prints to the core, in pieces.
type logSender struct {
	client *Client
	ctx    context.Context

	mu      sync.Mutex
	pending []byte
}

func (l *logSender) Write(text []byte) (int, error) {
	l.mu.Lock()
	l.pending = append(l.pending, text...)
	l.mu.Unlock()
	return len(text), nil
}

func (l *logSender) flush() error {
	l.mu.Lock()
	text := l.pending
	l.pending = nil
	l.mu.Unlock()
	if len(text) == 0 {
		return nil
	}
	_, err := l.client.call(l.ctx, http.MethodPost, "job/log", text)
	return err
}

// identity returns the headers of the first fetch of the job: the proof of Identity, or none
// without it. No error holds the ID token.
func (c *Client) identity(ctx context.Context) (http.Header, error) {
	if c.Identity == nil {
		return nil, nil
	}
	idToken, execution, err := c.Identity(ctx)
	if err != nil {
		return nil, fmt.Errorf("the runner cannot get the proof of which runner it is, so it "+
			"does not ask the core for its job: %w", err)
	}
	if idToken == "" || execution == "" {
		return nil, errors.New("the runner got an empty ID token or an empty execution name " +
			"as the proof of which runner it is, so it does not ask the core for its job")
	}
	header := http.Header{}
	header.Set(jobspec.RunnerIdentityHeader, idToken)
	header.Set(jobspec.RunnerExecutionHeader, execution)
	return header, nil
}

// fetch makes the first fetch of the job, keeps the runner key of the answer and returns the
// job.
func (c *Client) fetch(ctx context.Context) (jobspec.Spec, error) {
	identity, err := c.identity(ctx)
	if err != nil {
		return jobspec.Spec{}, err
	}
	raw, header, err := c.firstFetch(ctx, identity)
	if err != nil {
		return jobspec.Spec{}, err
	}
	c.key = header.Get(jobspec.RunnerKeyHeader)
	if c.key == "" {
		return jobspec.Spec{}, errors.New("the core gave the job without a runner key, so the " +
			"runner cannot send its log or its result: the core and the runner are of " +
			"different versions. Build the runner image from the commit of the core")
	}
	var spec jobspec.Spec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return jobspec.Spec{}, fmt.Errorf("decode the job: %w", err)
	}
	return spec, nil
}

// firstFetch asks the core for the job with the headers of identity. While the core answers
// 503 Service Unavailable, or no answer comes, it asks again with the same headers until
// firstFetchTime is over. Every other answer ends it. When the time ends an attempt, the
// error is that of the attempt before it, which says why the runner did not get the job.
func (c *Client) firstFetch(ctx context.Context, identity http.Header) ([]byte, http.Header,
	error) {
	start := time.Now()
	attempts, cancel := context.WithDeadline(ctx, start.Add(firstFetchTime))
	defer cancel()
	wait := firstFetchWait
	var previous error
	for attempt := 1; ; attempt++ {
		raw, header, err := c.exchange(attempts, http.MethodGet, "job", nil, identity)
		if err == nil || !askAgain(err) || ctx.Err() != nil {
			return raw, header, err
		}
		err = causeOf(err, previous)
		previous = err
		if time.Since(start)+wait >= firstFetchTime {
			return nil, nil, fmt.Errorf("%w. The runner asked %d times in %s", err, attempt,
				time.Since(start).Round(time.Second))
		}
		slog.Warn(waitReason(err), "attempt", attempt, "wait", wait, "error", err.Error())
		select {
		case <-ctx.Done():
			return nil, nil, fmt.Errorf("%w (last answer: %w)", ctx.Err(), err)
		case <-time.After(wait):
		}
		wait = min(wait*2, 16*firstFetchWait)
	}
}

// causeOf returns the error of an attempt of the first fetch, or the error of the attempt
// before it when the end of the time of the first fetch stopped this one.
func causeOf(err, previous error) error {
	if previous != nil && errors.Is(err, context.DeadlineExceeded) {
		return previous
	}
	return err
}

// askAgain reports whether the first fetch asks again after err: the core answered 503, or
// no answer came. Another status is a refusal of the core, and a certificate that the runner
// does not trust stays the same after a wait: neither is asked again.
func askAgain(err error) bool {
	var answer *statusError
	if errors.As(err, &answer) {
		return answer.status == http.StatusServiceUnavailable
	}
	var noAnswer *url.Error
	var certificate *tls.CertificateVerificationError
	return errors.As(err, &noAnswer) && !errors.As(err, &certificate)
}

// waitReason is the line of the log of an attempt of the first fetch that the runner makes
// again.
func waitReason(err error) string {
	var answer *statusError
	if errors.As(err, &answer) {
		return "the core cannot give the job now, so the runner asks again"
	}
	return "the runner does not reach the core now, so it asks again"
}

// Serve runs the one job of the token and reports its result. It returns an error only
// when the runner could not get the job or could not report.
func (c *Client) Serve(ctx context.Context) error {
	if c.HTTP == nil {
		c.HTTP = &http.Client{Timeout: 2 * time.Minute}
	}
	spec, err := c.fetch(ctx)
	if err != nil {
		return err
	}
	log := &logSender{client: c, ctx: ctx}
	stop := make(chan struct{})
	var background sync.WaitGroup
	background.Add(1)
	go func() {
		defer background.Done()
		send, beat := time.NewTicker(logInterval), time.NewTicker(heartbeatInterval)
		defer send.Stop()
		defer beat.Stop()
		for {
			select {
			case <-stop:
				return
			case <-send.C:
				_ = log.flush()
			case <-beat.C:
				_, _ = c.call(ctx, http.MethodPost, "job/heartbeat", nil)
			}
		}
	}()
	result := c.run(ctx, spec, log)
	close(stop)
	background.Wait()
	if err := log.flush(); err != nil {
		return fmt.Errorf("send the end of the log: %w", err)
	}
	if spec.Kind == jobspec.KindPlan && result.Status == jobspec.StatusOK {
		if _, err := c.call(ctx, http.MethodPut, "job/plan", result.Plan); err != nil {
			return err
		}
		if _, err := c.call(ctx, http.MethodPut, "job/plan-json", result.PlanJSON); err != nil {
			return err
		}
	}
	body, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("encode the result: %w", err)
	}
	_, err = c.call(ctx, http.MethodPost, "job/result", body)
	return err
}

func failed(err error) jobspec.Result {
	status := jobspec.StatusFailed
	if errors.Is(err, ErrStalePlan) {
		status = jobspec.StatusStale
	}
	return jobspec.Result{Status: status, Error: err.Error()}
}

// run executes the job. Every failure is in the result.
func (c *Client) run(ctx context.Context, spec jobspec.Spec, log io.Writer) jobspec.Result {
	result, err := c.execute(ctx, spec, log)
	if err != nil {
		result = failed(err)
	} else {
		result.Status = jobspec.StatusOK
	}
	result.ToolDigest = c.Runner.ToolDigest()
	return result
}

func (c *Client) execute(ctx context.Context, spec jobspec.Spec, log io.Writer) (jobspec.Result, error) {
	names := make([]string, 0, len(spec.Variables))
	for name := range spec.Variables {
		names = append(names, name)
	}
	sort.Strings(names)
	c.Runner.ExtraEnv = nil
	for _, name := range names {
		c.Runner.ExtraEnv = append(c.Runner.ExtraEnv, name+"="+spec.Variables[name])
	}
	checkout := Checkout{ID: spec.CheckoutID}
	if spec.Kind != jobspec.KindDiagnose {
		archive, err := c.call(ctx, http.MethodGet, "job/checkout", nil)
		if err != nil {
			return jobspec.Result{}, err
		}
		checkout.Archive = archive
	}
	job := Job{Env: spec.Env, Cloud: spec.Cloud, Layer: spec.Layer, Checkout: checkout,
		KubeConfig: spec.KubeConfig, AWS: spec.AWS, GCP: spec.GCP, Backend: spec.Backend,
		Log: log}
	switch spec.Kind {
	case jobspec.KindPlan:
		return c.plan(ctx, spec, job)
	case jobspec.KindApply:
		plan, err := c.call(ctx, http.MethodGet, "job/plan", nil)
		if err != nil {
			return jobspec.Result{}, err
		}
		outputs, err := c.Runner.Apply(ctx, job, plan, spec.PlanSHA256)
		return jobspec.Result{Outputs: outputs}, err
	case jobspec.KindRunbook:
		outputs, err := c.Runner.Runbook(ctx, RunbookJob{Env: spec.Env, Checkout: checkout,
			Name: spec.Runbook, Params: spec.Params, KubeConfig: spec.KubeConfig, AWS: spec.AWS,
			Namespace: spec.Namespace, DataNamespace: spec.DataNamespace, Log: log})
		return jobspec.Result{Outputs: outputs}, err
	case jobspec.KindDiagnose:
		kubectl := func(args ...string) ([]byte, error) {
			return c.Runner.Kubectl(ctx, spec.KubeConfig, spec.AWS, args...)
		}
		return jobspec.Result{Commands: diagnose(spec, kubectl)}, nil
	default:
		return jobspec.Result{}, fmt.Errorf("the job kind %q does not exist", spec.Kind)
	}
}

// plan runs a plan job. A job with Inspect then reads the objects of its layer.
func (c *Client) plan(ctx context.Context, spec jobspec.Spec, job Job) (jobspec.Result, error) {
	plan, err := c.Runner.Plan(ctx, job)
	if err != nil {
		return jobspec.Result{}, err
	}
	result := jobspec.Result{Plan: plan.Plan, PlanJSON: plan.JSON, PlanSHA256: plan.SHA256}
	if spec.Inspect {
		kubectl := func(args ...string) ([]byte, error) {
			return c.Runner.Kubectl(ctx, spec.KubeConfig, spec.AWS, args...)
		}
		result.Objects, err = inspect(plan.JSON, spec.InspectMore, kubectl, job.Log)
		result.Inspected = err == nil
	}
	return result, nil
}

// inspect reads the metadata of each Kubernetes object in the state of the plan and of each
// object of more, for the report of a drift check (internal/drift). It prints and returns
// no data of an object. A read that fails is in the object; only a plan that cannot be
// read is an error, which the log of the job names.
func inspect(planJSON []byte, more []jobspec.ObjectRef,
	kubectl func(args ...string) ([]byte, error), log io.Writer) ([]jobspec.Object, error) {
	objects, err := drift.ObjectsOfState(planJSON)
	if err != nil {
		fmt.Fprintf(log, "drift check: the objects of the layer were not read: %v\n", err)
		return nil, err
	}
	for _, ref := range more {
		objects = append(objects, jobspec.Object{ObjectRef: ref})
	}
	for i, object := range objects {
		args, err := drift.ReadArgs(object.ObjectRef)
		if err != nil {
			objects[i].Failure = err.Error()
			continue
		}
		printed, err := kubectl(args...)
		objects[i] = drift.ParseRead(object, printed, err)
	}
	fmt.Fprintf(log, "drift check: read the metadata of %d objects\n", len(objects))
	return objects, nil
}

// diagnose runs each read of a diagnose job with kubectl and returns one result for each,
// in the same order. A read that is not valid starts no program: it is a failure.
func diagnose(spec jobspec.Spec,
	kubectl func(args ...string) ([]byte, error)) []jobspec.CommandOutput {
	outputs := make([]jobspec.CommandOutput, 0, len(spec.Reads))
	for _, read := range spec.Reads {
		args, err := read.KubectlArgs(spec.Namespace)
		if err != nil {
			outputs = append(outputs, jobspec.CommandOutput{Failure: err.Error()})
			continue
		}
		raw, err := kubectl(args...)
		output := jobspec.CommandOutput{Output: string(raw)}
		if err != nil {
			output.Failure = err.Error()
		}
		outputs = append(outputs, output)
	}
	return outputs
}
