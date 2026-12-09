// Package dispatch gives jobs to runners and takes their results. It is the side of the
// core: it starts no program itself. A Launcher starts a runner, and the runner then talks
// to this package over HTTP with the token of its one job. The first fetch of the job gives
// the runner a runner key, and each later request must carry it as well. When the launcher
// knows where its runners run (a Locator), only the runner that it started can make that
// first fetch. When its runners reach the core through a load balancer, the launcher checks
// a proof that the runner sends with that fetch instead (a Verifier).
package dispatch

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

// Launcher starts a runner for one job. The runner gets the token and asks the core for
// the job.
//
// Launch can return when the runner started, or block until the runner ended. An error
// means that no runner will report for this job. spec is the job that the runner will
// fetch: a launcher that starts a different runner for each kind of job, or that bounds a
// runner by the lifetime of its credential, reads it. It holds the credential of the job,
// so a launcher must not put it in an error, a log line or the request of the launch.
type Launcher interface {
	Launch(ctx context.Context, token string, spec jobspec.Spec) error
}

// A Locator is a Launcher that knows the network address of each runner that it started, as
// the core sees the requests of that runner. The dispatcher then gives a job only to a first
// fetch from that address, so a job token that someone else read, for example in the
// request of the launch, opens nothing. On AWS the address is the private address of the
// runner task, which reaches the core directly, not through a load balancer.
type Locator interface {
	// Locate returns the address of the runner that the launcher started with token. It
	// fails when the launcher started no runner with token, or cannot tell its address.
	Locate(ctx context.Context, token string) (netip.Addr, error)
}

// A Verifier is a Launcher whose runners reach the core through a load balancer, so that the
// address of a request names a proxy of the load balancer and not the runner. The runner
// proves instead which runner it is with the first fetch of its job: on Google Cloud with an
// ID token of its account and the name of its Cloud Run execution, in the headers
// jobspec.RunnerIdentityHeader and jobspec.RunnerExecutionHeader. A launcher is a Locator or
// a Verifier, never both.
type Verifier interface {
	// Verify reports whether r, the first fetch of the job of token, comes from the runner
	// that the launcher started. An error that wraps ErrCannotVerify gives 503; any other
	// error gives 403. The error is in the answer to the request and in the audit log, so it
	// must hold no secret: never the ID token.
	Verify(ctx context.Context, token string, r *http.Request) error
}

// ErrCannotVerify means that a Verifier cannot check the runner now, for example because a
// service that it asks did not answer. The fetch binds nothing, so a later fetch can still
// have the job.
var ErrCannotVerify = errors.New("the core cannot check the runner")

// Environment variables that tell a runner where its core is and which job is its own.
// Each launcher gives them to the runner that it starts.
const (
	CoreURLEnv = "CLANKER_CORE_URL"
	TokenEnv   = "CLANKER_JOB_TOKEN"
)

const (
	// maxPlan bounds an uploaded plan file or plan JSON.
	maxPlan = 256 << 20
	// maxLog bounds one piece of a log.
	maxLog = 4 << 20
	// maxRefusals bounds the refused requests of one job that Dispatcher.Refused learns of,
	// so that a holder of a token cannot fill the audit log.
	maxRefusals = 10
	// maxForwarded bounds the entries of X-Forwarded-For in the record of a refusal. A load
	// balancer adds its entries at the end, and the caller can write any number before them.
	maxForwarded = 4
)

// Refusal is a request with the token of a running job that the dispatcher refused. It
// holds no secret: no token, no runner key and no credential of the job.
type Refusal struct {
	// Kind, Env, Layer and CheckoutID name the job.
	Kind, Env, Layer, CheckoutID string
	// Request is the method and the path of the request.
	Request string
	// Remote is the address that the request came from. With a Verifier as the launcher, that
	// is a proxy of the load balancer, so Remote also holds the last entries of the
	// X-Forwarded-For header of the request, each an address or "?". The load balancer adds
	// its entries at the end; the caller can write any entries before them. No decision of
	// the dispatcher reads that header.
	Remote string
	Reason string
}

// Dispatcher runs jobs on runners.
type Dispatcher struct {
	Launcher Launcher
	// Silence is how long a runner can say nothing before its job fails. A runner sends a
	// heartbeat every few seconds.
	Silence time.Duration
	// StartGrace is how long a runner has from its launch to its first request. A runner in
	// the cloud must first get a machine and pull its image. When it is 0, Silence counts
	// from the launch.
	StartGrace time.Duration
	// Refused, when it is set, learns of the first refused requests of each job that had
	// the job token: a second fetch of the job, or a request without the runner key of the
	// first fetch. Someone other than the runner has the token. The core records them in
	// the audit log.
	Refused func(Refusal)

	mu      sync.Mutex
	pending map[string]*pending
}

// New returns a dispatcher that starts runners with launcher.
func New(launcher Launcher) *Dispatcher {
	return &Dispatcher{Launcher: launcher, Silence: 90 * time.Second, pending: map[string]*pending{}}
}

// pending is one job that a runner works on.
type pending struct {
	job jobspec.Job
	// locator or verifier, when one is set, checks the first fetch of the job: the launcher
	// of the job is that one.
	locator  Locator
	verifier Verifier
	done     chan struct{}

	mu sync.Mutex
	// seen is the launch, and after the first request of the runner its last request.
	seen    time.Time
	started bool
	// runnerKey is the hash of the runner key that the first fetch gave. It is empty
	// before that fetch. A token gives its job once.
	runnerKey string
	refusals  int
	plan      []byte
	planJSON  []byte
	result    *jobspec.Result
}

func (p *pending) touch(now time.Time) {
	p.mu.Lock()
	p.seen, p.started = now, true
	p.mu.Unlock()
}

// bind gives the job to the runner that asks first and returns a new runner key. It is
// false when the job was given.
func (p *pending) bind() (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.runnerKey != "" {
		return "", false
	}
	runnerKey := rand.Text()
	p.runnerKey = key(runnerKey)
	return runnerKey, true
}

// refusal returns why a request with runnerKey cannot act for the job, or "" when it can.
func (p *pending) refusal(runnerKey string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.runnerKey == "":
		return "the job was not fetched yet"
	case runnerKey == "":
		return "the request has no runner key"
	case subtle.ConstantTimeCompare([]byte(key(runnerKey)), []byte(p.runnerKey)) != 1:
		return "the runner key is not the one that the first fetch of the job gave"
	}
	return ""
}

func (p *pending) finish(result jobspec.Result) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.result != nil {
		return false
	}
	result.Plan, result.PlanJSON = p.plan, p.planJSON
	p.result = &result
	close(p.done)
	return true
}

// key is what the dispatcher keeps of a token or a runner key: its hash.
func key(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// checks returns how the dispatcher checks the first fetch of a job of launcher: by the
// address of the request (a Locator), by a proof of the runner (a Verifier), or not at all,
// as on the local target, where the runner is a process on the machine of the core.
func checks(launcher Launcher) (Locator, Verifier, error) {
	if launcher == nil {
		return nil, nil, errors.New("the dispatcher has no launcher, so it cannot start a runner")
	}
	locator, locates := launcher.(Locator)
	verifier, verifies := launcher.(Verifier)
	if locates && verifies {
		return nil, nil, fmt.Errorf("the launcher %T is both a Locator and a Verifier, so the "+
			"core cannot tell whether to check the address or the proof of its runners: a "+
			"launcher must be one of them, not both", launcher)
	}
	return locator, verifier, nil
}

// Run gives the job to a new runner and waits for the result. A failed job is an error.
// A stale plan is an error that wraps jobspec.ErrStalePlan. A launcher that is both a
// Locator and a Verifier starts no runner: Run fails at once.
func (d *Dispatcher) Run(ctx context.Context, job jobspec.Job) (jobspec.Result, error) {
	locator, verifier, err := checks(d.Launcher)
	if err != nil {
		return jobspec.Result{}, fmt.Errorf("start a runner for the %s job: %w", job.Kind, err)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return jobspec.Result{}, fmt.Errorf("make the token of the job: %w", err)
	}
	token := hex.EncodeToString(raw)
	p := &pending{job: job, locator: locator, verifier: verifier, done: make(chan struct{}),
		seen: time.Now()}
	d.mu.Lock()
	d.pending[key(token)] = p
	d.mu.Unlock()
	// After this the token opens nothing.
	defer func() {
		d.mu.Lock()
		delete(d.pending, key(token))
		d.mu.Unlock()
	}()

	launched := make(chan error, 1)
	go func() { launched <- d.Launcher.Launch(ctx, token, job.Spec) }()
	check := time.NewTicker(time.Second)
	defer check.Stop()
	for {
		select {
		case <-p.done:
			return outcome(job, *p.result)
		case err := <-launched:
			launched = nil
			// The runner can end just after it reported.
			select {
			case <-p.done:
				return outcome(job, *p.result)
			default:
			}
			if err != nil {
				return jobspec.Result{}, fmt.Errorf("the runner of the %s job gave no result: %w",
					job.Kind, err)
			}
		case now := <-check.C:
			if err := d.overdue(p, now); err != nil {
				return jobspec.Result{}, err
			}
		case <-ctx.Done():
			return jobspec.Result{}, fmt.Errorf("the %s job was stopped: %w", job.Kind, ctx.Err())
		}
	}
}

// overdue returns an error when the runner of p was quiet at now for longer than it may be.
// Before its first request StartGrace applies, after it Silence.
func (d *Dispatcher) overdue(p *pending, now time.Time) error {
	p.mu.Lock()
	silent, started := now.Sub(p.seen), p.started
	p.mu.Unlock()
	if !started && d.StartGrace > 0 {
		if silent > d.StartGrace {
			return fmt.Errorf("the runner of the %s job made no request in the %s after its launch",
				p.job.Kind, silent.Round(time.Second))
		}
		return nil
	}
	if silent > d.Silence {
		return fmt.Errorf("the runner of the %s job said nothing for %s", p.job.Kind,
			silent.Round(time.Second))
	}
	return nil
}

func outcome(job jobspec.Job, result jobspec.Result) (jobspec.Result, error) {
	switch result.Status {
	case jobspec.StatusOK:
		return result, nil
	case jobspec.StatusStale:
		return result, fmt.Errorf("%w: %s", jobspec.ErrStalePlan, result.Error)
	case jobspec.StatusFailed:
		return result, errors.New(result.Error)
	default:
		return result, fmt.Errorf("the runner of the %s job reported the status %q, which "+
			"does not exist", job.Kind, result.Status)
	}
}

// open returns the job of the token of a request, and the token. For a request without the
// token of a running job it answers 401 Unauthorized and returns nil.
func (d *Dispatcher) open(w http.ResponseWriter, r *http.Request) (*pending, string) {
	token, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	d.mu.Lock()
	p := d.pending[key(token)]
	d.mu.Unlock()
	if !found || p == nil {
		http.Error(w, "the token opens no running job", http.StatusUnauthorized)
		return nil, ""
	}
	return p, token
}

// origin returns why the first fetch of a job cannot have the job, with the status of the
// answer, or "" when it can. With a Locator as the launcher, the fetch must come from the
// address of the runner that the launcher started with the token. With a Verifier, the
// Verifier must accept the fetch. The reason holds no secret.
func (p *pending) origin(r *http.Request, token string) (string, int) {
	if p.verifier != nil {
		return verified(p.verifier, r, token)
	}
	locator := p.locator
	if locator == nil {
		return "", 0
	}
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return fmt.Sprintf("the core cannot read the address %q of the request", r.RemoteAddr),
			http.StatusForbidden
	}
	want, err := locator.Locate(r.Context(), token)
	if err != nil {
		return "the core cannot tell the address of the runner that it started for the job: " +
			err.Error(), http.StatusServiceUnavailable
	}
	if got := remote.Addr().Unmap(); got != want.Unmap() {
		return fmt.Sprintf("the first fetch of the job comes from %s, not from %s, the runner "+
			"that the core started. A runner must reach the core directly, not through a load "+
			"balancer or a proxy", got, want.Unmap()), http.StatusForbidden
	}
	return "", 0
}

// verified returns why verifier refuses r, the first fetch of the job of token, with the
// status of the answer, or "" when it accepts the fetch.
func verified(verifier Verifier, r *http.Request, token string) (string, int) {
	err := verifier.Verify(r.Context(), token, r)
	switch {
	case err == nil:
		return "", 0
	case errors.Is(err, ErrCannotVerify):
		return "the core cannot check now that the first fetch of the job comes from the " +
			"runner that it started: " + err.Error(), http.StatusServiceUnavailable
	default:
		return "the first fetch of the job does not come from the runner that the core " +
			"started: " + err.Error(), http.StatusForbidden
	}
}

// remote returns where r, a refused request of the job, came from, for the record. Behind
// the load balancer of a Verifier, the address of r is a proxy, so the entries of
// X-Forwarded-For follow it.
func (p *pending) remote(r *http.Request) string {
	if p.verifier == nil {
		return r.RemoteAddr
	}
	forwarded := forwardedFor(r.Header.Values("X-Forwarded-For"))
	if forwarded == "" {
		return r.RemoteAddr
	}
	return r.RemoteAddr + " (X-Forwarded-For: " + forwarded + ")"
}

// forwardedFor returns the last maxForwarded entries of the X-Forwarded-For values, each as an
// address without a zone or as "?" when it is not one, so that the record holds no text that
// the caller chose. It is "" for no entries.
func forwardedFor(values []string) string {
	joined := strings.Join(values, ",")
	if strings.TrimSpace(joined) == "" {
		return ""
	}
	entries := strings.Split(joined, ",")
	shown := []string{}
	if len(entries) > maxForwarded {
		entries = entries[len(entries)-maxForwarded:]
		shown = append(shown, "...")
	}
	for _, entry := range entries {
		address, err := netip.ParseAddr(strings.TrimSpace(entry))
		if err != nil {
			shown = append(shown, "?")
			continue
		}
		shown = append(shown, address.WithZone("").String())
	}
	return strings.Join(shown, ", ")
}

// refuse answers a request that had the token of the job of p with status and reason, and
// tells Refused of it. The reason holds no secret.
func (d *Dispatcher) refuse(p *pending, w http.ResponseWriter, r *http.Request, status int,
	reason string) {
	http.Error(w, reason, status)
	if d.Refused == nil {
		return
	}
	p.mu.Lock()
	p.refusals++
	tell := p.refusals <= maxRefusals
	p.mu.Unlock()
	if tell {
		d.Refused(Refusal{Kind: p.job.Kind, Env: p.job.Env, Layer: p.job.Layer,
			CheckoutID: p.job.CheckoutID, Request: r.Method + " " + r.URL.Path,
			Remote: p.remote(r), Reason: reason})
	}
}

// fetchJob answers the first fetch of a job with its specification and a new runner key,
// when the fetch comes from the runner of the job.
func (d *Dispatcher) fetchJob(w http.ResponseWriter, r *http.Request) {
	p, token := d.open(w, r)
	if p == nil {
		return
	}
	if reason, status := p.origin(r, token); reason != "" {
		d.refuse(p, w, r, status, reason)
		return
	}
	runnerKey, given := p.bind()
	if !given {
		d.refuse(p, w, r, http.StatusConflict, "the job was given to a runner already")
		return
	}
	p.touch(time.Now())
	w.Header().Set(jobspec.RunnerKeyHeader, runnerKey)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(p.job.Spec)
}

// Handler serves the runners. Mount it at "/runner/v1/". A request carries the token of its
// job as a bearer token, and reaches only that job. The first GET of the job specification
// binds the job to its runner: the answer has a new runner key in the header
// jobspec.RunnerKeyHeader, and a later GET gets 409 Conflict. With a Locator as the
// launcher, a GET from another address than the runner's gets 403 Forbidden and binds
// nothing. With a Verifier, a GET that it refuses gets 403 Forbidden, or 503 Service
// Unavailable when it cannot check the GET now, and binds nothing. Every other request must
// carry the runner key in the same header, or it gets 403 Forbidden. A refused request does
// not count as a sign of life of the runner.
func (d *Dispatcher) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /runner/v1/job", d.fetchJob)
	route := func(pattern string, handle func(p *pending, w http.ResponseWriter, r *http.Request)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			p, _ := d.open(w, r)
			if p == nil {
				return
			}
			if reason := p.refusal(r.Header.Get(jobspec.RunnerKeyHeader)); reason != "" {
				d.refuse(p, w, r, http.StatusForbidden, reason)
				return
			}
			p.touch(time.Now())
			handle(p, w, r)
		})
	}
	route("GET /runner/v1/job/checkout", func(p *pending, w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(p.job.Checkout)
	})
	route("GET /runner/v1/job/plan", func(p *pending, w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(p.job.Plan)
	})
	route("POST /runner/v1/job/heartbeat", func(_ *pending, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	route("POST /runner/v1/job/log", func(p *pending, w http.ResponseWriter, r *http.Request) {
		text, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxLog))
		if err != nil {
			http.Error(w, "read the log: "+err.Error(), http.StatusBadRequest)
			return
		}
		if p.job.Log != nil {
			if _, err := p.job.Log.Write(text); err != nil {
				http.Error(w, "store the log: "+err.Error(), http.StatusInternalServerError)
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})
	upload := func(set func(p *pending, data []byte)) func(*pending, http.ResponseWriter, *http.Request) {
		return func(p *pending, w http.ResponseWriter, r *http.Request) {
			data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPlan))
			if err != nil {
				http.Error(w, "read the upload: "+err.Error(), http.StatusBadRequest)
				return
			}
			p.mu.Lock()
			set(p, data)
			p.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		}
	}
	route("PUT /runner/v1/job/plan", upload(func(p *pending, data []byte) { p.plan = data }))
	route("PUT /runner/v1/job/plan-json", upload(func(p *pending, data []byte) { p.planJSON = data }))
	route("POST /runner/v1/job/result", func(p *pending, w http.ResponseWriter, r *http.Request) {
		var result jobspec.Result
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLog)).Decode(&result); err != nil {
			http.Error(w, "read the result: "+err.Error(), http.StatusBadRequest)
			return
		}
		if !p.finish(result) {
			http.Error(w, "the job has a result already", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}
