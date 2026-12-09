// Package monitor probes the managed application, keeps the health history, takes
// point-in-time snapshots for the history store, and verifies an environment after an apply.
package monitor

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/statik/site-reliability-clanker/internal/observation"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// Clock gives the virtual time.
type Clock interface{ Now() time.Time }

// Monitor probes environments.
type Monitor struct {
	DB    *sql.DB
	Clock Clock
	// App is the application pack that the methods probe and check. It names the layer, the
	// outputs and the checks. ForPack returns the monitor of another pack.
	App pack.Pack
	// Packs returns the installed packs of an environment. Run probes each one, and Verify
	// checks those of a work item. Nil: the environment has App only.
	Packs func(env string) ([]pack.Pack, error)
	// Wall gives the wall-clock time for the age of an observation. Nil is time.Now.
	Wall   func() time.Time
	client *http.Client
	// verifyWait is how long Verify waits for the application to be healthy at the wanted
	// version, and verifyPause is the pause between two tries.
	verifyWait, verifyPause time.Duration
	// firstAnswerWait is how long Verify waits on a first deployment for the address of the
	// application to answer at all, before verifyWait starts.
	firstAnswerWait time.Duration
}

// New returns a monitor.
func New(db *sql.DB, clock Clock) *Monitor {
	return &Monitor{DB: db, Clock: clock, client: &http.Client{Timeout: 4 * time.Second},
		verifyWait: 90 * time.Second, verifyPause: 3 * time.Second,
		firstAnswerWait: 10 * time.Minute}
}

// ForPack returns a monitor of the same environments for another pack.
func (m *Monitor) ForPack(p pack.Pack) *Monitor {
	other := *m
	other.App = p
	return &other
}

// packsOf returns the installed packs of env.
func (m *Monitor) packsOf(env string) ([]pack.Pack, error) {
	if m.Packs == nil {
		return []pack.Pack{m.App}, nil
	}
	return m.Packs(env)
}

// AppURL returns the URL of the application in env, or "" when it is not deployed.
func (m *Monitor) AppURL(env string) string {
	outputs, err := store.LayerOutputs(m.DB, env, m.App.Layer)
	if err != nil {
		return ""
	}
	url, _ := outputs[m.App.URLOutput].(string)
	return url
}

func (m *Monitor) getJSON(ctx context.Context, url string, into any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, fmt.Errorf("build request for %s: %w", url, err)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("get %s: %w", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("read %s: %w", url, err)
	}
	if into != nil && resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(body, into); err != nil {
			return resp.StatusCode, fmt.Errorf("decode %s: %w", url, err)
		}
	}
	return resp.StatusCode, nil
}

// Sample is the result of one round of probes of one pack.
type Sample struct {
	TS  string `json:"ts"`
	Env string `json:"env"`
	// App is the name of the pack.
	App     string  `json:"app"`
	OK      int     `json:"ok"`
	Total   int     `json:"total"`
	P95MS   float64 `json:"p95_ms"`
	Version string  `json:"version"`
}

// Probe sends count requests to the probe path of the application and reads the version.
func (m *Monitor) Probe(ctx context.Context, env string, count int) (Sample, error) {
	base := m.AppURL(env)
	if base == "" {
		return Sample{}, fmt.Errorf("probe %s: the application is not deployed", env)
	}
	version, err := m.probeVersion(ctx, env, base)
	if err != nil {
		return Sample{}, err
	}
	sample := Sample{TS: store.FormatTime(m.Clock.Now()), Env: env, App: m.App.Name,
		Total: count, Version: version}
	durations := []float64{}
	primary := m.App.PrimaryCheck()
	for range count {
		start := time.Now()
		status, err := m.getJSON(ctx, base+primary.Path, nil)
		durations = append(durations, float64(time.Since(start).Microseconds())/1000)
		if err == nil && status == primary.PassStatus() {
			sample.OK++
		}
	}
	sort.Float64s(durations)
	if len(durations) > 0 {
		sample.P95MS = durations[min(len(durations)-1, len(durations)*95/100)]
	}
	return sample, nil
}

// Record stores a sample in the health history.
func (m *Monitor) Record(s Sample) error {
	_, err := m.DB.Exec(`INSERT INTO health (ts, env, app, ok, total, p95_ms, version)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, s.TS, s.Env, s.App, s.OK, s.Total, s.P95MS, s.Version)
	if err != nil {
		return fmt.Errorf("record health sample of %s for %s: %w", s.App, s.Env, err)
	}
	return nil
}

// Run probes each pack of every environment on an interval until ctx ends.
func (m *Monitor) Run(ctx context.Context, envs []string, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, env := range envs {
				m.probeEach(ctx, env)
			}
		}
	}
}

// probeEach probes each pack of env once and records the samples. A pack that is not
// deployed has no sample.
func (m *Monitor) probeEach(ctx context.Context, env string) {
	packs, err := m.packsOf(env)
	if err != nil {
		return
	}
	for _, p := range packs {
		sample, err := m.ForPack(p).Probe(ctx, env, 8)
		if err != nil {
			continue
		}
		if err := m.Record(sample); err != nil {
			store.Unwritable(m.DB, "health table", err)
		}
	}
}

// History returns the health samples of the pack in env between from and to, oldest first.
func (m *Monitor) History(env, from, to string, limit int) ([]Sample, error) {
	if to == "" {
		to = "9999"
	}
	rows, err := m.DB.Query(`SELECT ts, env, app, ok, total, p95_ms, version FROM (
		SELECT * FROM health WHERE env = $1 AND app = $2 AND ts >= $3 AND ts <= $4
		ORDER BY ts DESC LIMIT $5) ORDER BY ts ASC`, env, m.App.Name, from, to, limit)
	if err != nil {
		return nil, fmt.Errorf("read health history of %s: %w", env, err)
	}
	defer rows.Close()
	samples := []Sample{}
	for rows.Next() {
		var s Sample
		if err := rows.Scan(&s.TS, &s.Env, &s.App, &s.OK, &s.Total, &s.P95MS,
			&s.Version); err != nil {
			return nil, fmt.Errorf("scan health sample: %w", err)
		}
		samples = append(samples, s)
	}
	return samples, rows.Err()
}

// probeVersion returns the version that runs in env as the source of the pack gives it, or
// "" when it is not known. With the source image it reads the newest observation, and an
// observation that is stale gives "".
func (m *Monitor) probeVersion(ctx context.Context, env, base string) (string, error) {
	if m.App.AppVersion.Source != pack.VersionImage {
		return m.reportedVersion(ctx, base), nil
	}
	current, err := m.Observation(env)
	if err != nil || current.Stale {
		return "", err
	}
	return componentVersion(current.Observation, m.App.AppVersion.Component), nil
}

// reportedVersion returns the version in the answer of the version path of the
// application, or "" when it has none.
func (m *Monitor) reportedVersion(ctx context.Context, base string) string {
	var version struct {
		Version string `json:"version"`
	}
	if _, err := m.getJSON(ctx, base+m.App.AppVersion.Path, &version); err != nil {
		return ""
	}
	return observation.NormalizeVersion(version.Version)
}

// componentVersion returns the version of the instances of a component in the record when
// each one reports the same version, or "".
func componentVersion(record observation.Observation, component string) string {
	version := ""
	for _, instance := range instancesOf(record, component) {
		if instance.Version == "" || (version != "" && instance.Version != version) {
			return ""
		}
		version = instance.Version
	}
	return version
}

// instancesOf returns the instances of a component in the record.
func instancesOf(record observation.Observation, component string) []observation.Instance {
	for _, found := range record.Components {
		if found.Name == component {
			return found.Instances
		}
	}
	return nil
}

// Verify is the check after an apply of each pack that the work item changed, or of each
// pack of the environment when it changed shared code or removed a pack. Each must pass;
// with several packs, each line and a failure start with the title of the pack. See
// verifyPack for one pack.
func (m *Monitor) Verify(ctx context.Context, wi orchestrator.WorkItem) (orchestrator.VerifyResult, error) {
	packs, err := m.verifiedPacks(wi)
	if err != nil {
		return orchestrator.VerifyResult{}, err
	}
	total := orchestrator.VerifyResult{OK: true, Checks: []string{}}
	for _, p := range packs {
		result, err := m.ForPack(p).verifyPack(ctx, wi)
		if err != nil {
			return orchestrator.VerifyResult{}, err
		}
		prefix := ""
		if len(packs) > 1 {
			prefix = p.Title + ": "
		}
		for _, check := range result.Checks {
			total.Checks = append(total.Checks, prefix+check)
		}
		if !result.OK {
			total.OK, total.Reason = false, prefix+result.Reason
			return total, nil
		}
	}
	return total, nil
}

// hostWithoutRoute is the check after an apply of a host pack whose route is not built yet
// (docs/PACKS.md E.16): its URL output is empty, so no check reaches it through the gateway.
// The step install checked the first check of the pack on the loopback address of its host
// and the installed version before the apply ended, so the version output stands for them.
// A pack that needs a licence passes too, and the check says so: that is a finding for a
// person, not a failure, an incident or a rollback (docs/PACKS.md E.12).
func (m *Monitor) hostWithoutRoute(env, version string) (orchestrator.VerifyResult, error) {
	p := m.App
	if version == "" {
		return orchestrator.VerifyResult{Reason: fmt.Sprintf("the layer %s has no output %s: "+
			"the step install of %s on its host did not end", p.Layer, p.VersionVariable,
			p.Title)}, nil
	}
	result := orchestrator.VerifyResult{OK: true, Checks: []string{fmt.Sprintf("%s has no "+
		"route yet; the step install on its host checked %s on the loopback address and the "+
		"version %s", p.Title, p.Checks[0].Path, version)}}
	licence, takes, err := orchestrator.HostLicence(m.DB, env, p)
	if err != nil || !takes || !licence.Needed {
		return result, err
	}
	result.Checks = append(result.Checks, fmt.Sprintf("%s needs a licence: it runs, and "+
		"answers 402 until a person gives one with \"Give a licence\" on the Overview",
		p.Title))
	return result, nil
}

// verifiedPacks returns the packs that the check after the apply of a work item checks: the
// packs of the work item, or every pack of the environment when it has none or removed one.
func (m *Monitor) verifiedPacks(wi orchestrator.WorkItem) ([]pack.Pack, error) {
	installed, err := m.packsOf(wi.Env)
	if err != nil || len(wi.Packs) == 0 || wi.Kind == orchestrator.KindPackRemove {
		return installed, err
	}
	packs := []pack.Pack{}
	for _, p := range installed {
		if slices.Contains(wi.Packs, p.Name) {
			packs = append(packs, p)
		}
	}
	return packs, nil
}

// verifyPack is the check after an apply of one pack. When the application is deployed it
// must answer the health check, report the version that the application layer declares, and
// answer the probe with an error rate under ten percent. With the version source image, only an
// observation that arrived after the start of Verify, which is the end of the apply,
// counts: each instance of the component must be ok there and run the wanted version.
//
// On a first deployment, Verify first waits up to firstAnswerWait for the address of the
// application to answer at all, and the wait of verifyWait for a healthy application starts
// after that. See firstAnswer.
func (m *Monitor) verifyPack(ctx context.Context, wi orchestrator.WorkItem) (
	orchestrator.VerifyResult, error) {
	applied := m.wallNow()
	outputs, err := store.LayerOutputs(m.DB, wi.Env, m.App.Layer)
	if err != nil {
		return orchestrator.VerifyResult{}, err
	}
	base, _ := outputs[m.App.URLOutput].(string)
	want, _ := outputs[m.App.VersionVariable].(string)
	if len(outputs) == 0 {
		return orchestrator.VerifyResult{OK: true,
			Checks: []string{"the application layer is not applied; no application check"}}, nil
	}
	if base == "" && m.App.IsHost() {
		return m.hostWithoutRoute(wi.Env, want)
	}
	if base == "" {
		return orchestrator.VerifyResult{Reason: fmt.Sprintf("the layer %s has no output %s "+
			"with the address of the application", m.App.Layer, m.App.URLOutput)}, nil
	}
	result, err := m.firstAnswer(ctx, wi, base)
	if err != nil || result.Reason != "" {
		return result, err
	}
	if err := m.waitForHealthy(ctx, &result, wi.Env, base, want, applied); err != nil ||
		result.Reason != "" {
		return result, err
	}
	return m.canary(ctx, result, wi.Env, want)
}

// firstAnswer waits on a first deployment until the address of the application answers at
// all, with any status, for at most firstAnswerWait. A new load balancer answers only after
// the first health checks of its targets pass, which can take several minutes. Other work
// does not wait here: its address answered before, and a change that leaves it with no
// answer must fail, and roll back, within verifyWait. The result has a line in Checks, or
// the Reason of the failure.
func (m *Monitor) firstAnswer(ctx context.Context, wi orchestrator.WorkItem,
	base string) (orchestrator.VerifyResult, error) {
	if wi.Kind != orchestrator.KindBlankSlate && wi.Kind != orchestrator.KindPackAdd {
		return orchestrator.VerifyResult{}, nil
	}
	waited, answered, err := m.waitForAnswer(ctx, base, m.firstAnswerWait)
	if err != nil {
		return orchestrator.VerifyResult{}, err
	}
	if !answered {
		return orchestrator.VerifyResult{Reason: fmt.Sprintf("the address of the "+
			"application gave no answer for %s; a new load balancer can take several "+
			"minutes", waitText(m.firstAnswerWait))}, nil
	}
	return orchestrator.VerifyResult{Checks: []string{fmt.Sprintf("the address of the "+
		"application answered after %s", waitText(waited))}}, nil
}

// waitForAnswer asks the address until it answers, for at most limit. It returns how long it
// waited and whether an answer came.
func (m *Monitor) waitForAnswer(ctx context.Context, url string,
	limit time.Duration) (time.Duration, bool, error) {
	start := time.Now()
	for {
		answered, err := m.answers(ctx, url)
		if err != nil || answered {
			return time.Since(start), answered, err
		}
		if time.Since(start) >= limit {
			return time.Since(start), false, nil
		}
		if err := pause(ctx, m.verifyPause); err != nil {
			return time.Since(start), false, err
		}
	}
}

// answers reports whether a request to the address gets an HTTP answer, of any status. It
// does not follow a redirect: the redirect is the answer. The error is for an address that
// is not a URL.
func (m *Monitor) answers(ctx context.Context, url string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, fmt.Errorf("the address of the application %q is not a URL: %w", url, err)
	}
	client := *m.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, nil
	}
	_ = resp.Body.Close()
	return true, nil
}

// waitForHealthy waits for at most verifyWait until each check of the application passes
// and it runs the version want. It adds the passed checks to the result, or sets its Reason.
func (m *Monitor) waitForHealthy(ctx context.Context, result *orchestrator.VerifyResult, env,
	base, want string, applied time.Time) error {
	deadline := time.Now().Add(m.verifyWait)
	for {
		failed := m.failedCheck(ctx, base)
		running, wanted, err := m.versionCheck(ctx, env, base, want, applied)
		if err != nil {
			return err
		}
		if failed == "" && wanted {
			result.Checks = append(result.Checks, m.passedChecks()...)
			result.Checks = append(result.Checks, "running version is "+want)
			return nil
		}
		if time.Now().After(deadline) {
			result.Reason = fmt.Sprintf("after %.0f s the application does not report healthy "+
				"version %s (%s, %s)", m.verifyWait.Seconds(), want,
				orText(failed, "each check passes"), running)
			return nil
		}
		if err := pause(ctx, m.verifyPause); err != nil {
			return err
		}
	}
}

// canary probes the primary check of the application 40 times, records the sample, and
// passes the result when under ten percent of the requests fail.
func (m *Monitor) canary(ctx context.Context, result orchestrator.VerifyResult, env,
	want string) (orchestrator.VerifyResult, error) {
	sample, err := m.Probe(ctx, env, 40)
	if err != nil {
		return orchestrator.VerifyResult{}, err
	}
	if err := m.Record(sample); err != nil {
		return orchestrator.VerifyResult{}, err
	}
	errorRate := 100 * float64(sample.Total-sample.OK) / float64(sample.Total)
	check := fmt.Sprintf("canary: %d of %d %s requests succeeded (error rate %.0f%%)",
		sample.OK, sample.Total, m.App.PrimaryCheck().Name, errorRate)
	result.Checks = append(result.Checks, check)
	if errorRate >= 10 {
		result.Reason = fmt.Sprintf("canary failed: error rate %.0f%% is over the 10%% limit "+
			"on version %s", errorRate, want)
		return result, nil
	}
	result.OK = true
	return result, nil
}

// pause waits for d, or returns an error when ctx ends first.
func pause(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("the verification stopped while it waited: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}

// waitText says how long a wait was or can be: in minutes when it is a whole number of
// minutes above one, and else in seconds.
func waitText(d time.Duration) string {
	if d > time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d minutes", d/time.Minute)
	}
	return fmt.Sprintf("%.0f s", d.Seconds())
}

// versionCheck reports whether the application runs the version want, with a text that
// says what runs. With the source image it reads only an observation that arrived after
// applied.
func (m *Monitor) versionCheck(ctx context.Context, env, base, want string,
	applied time.Time) (string, bool, error) {
	if m.App.AppVersion.Source != pack.VersionImage {
		running := m.reportedVersion(ctx, base)
		return "version " + orText(running, "unknown"), running != "" && running == want, nil
	}
	stored, found, err := m.storedObservation(env)
	if err != nil {
		return "", false, err
	}
	if problem := imageProblem(stored, found, applied, m.App.AppVersion.Component,
		want); problem != "" {
		return problem, false, nil
	}
	return "version " + want, true, nil
}

// imageProblem returns "" when the stored observation arrived after applied and each
// instance of the component in it is ok and runs the version want. Otherwise it returns
// what the observation shows instead. No observation never passes.
func imageProblem(stored storedObservation, found bool, applied time.Time, component,
	want string) string {
	if !found {
		return "no data from the collector"
	}
	if !stored.Received.After(applied) {
		return "no data from the collector since the apply"
	}
	instances := instancesOf(stored.Observation, component)
	if len(instances) == 0 {
		return "the collector reports no instance of " + component
	}
	for _, instance := range instances {
		if instance.State != observation.StateOK {
			return fmt.Sprintf("instance %s of %s is %s", instance.ID, component,
				instance.State)
		}
		if instance.Version == "" || instance.Version != want {
			return fmt.Sprintf("instance %s of %s runs version %s", instance.ID, component,
				orText(instance.Version, "unknown"))
		}
	}
	return ""
}

// failedCheck sends one request for each check that is not the primary check. It returns
// "" when each one passes, or the text of the first one that fails. The canary measures
// the primary check after these pass.
func (m *Monitor) failedCheck(ctx context.Context, base string) string {
	for _, check := range m.App.Checks {
		if check.Primary {
			continue
		}
		status, err := m.getJSON(ctx, base+check.Path, nil)
		if err != nil {
			return fmt.Sprintf("check %s got no answer", check.Name)
		}
		if status != check.PassStatus() {
			return fmt.Sprintf("check %s answers %d", check.Name, status)
		}
	}
	return ""
}

// passedChecks returns one line for each check that is not the primary check.
func (m *Monitor) passedChecks() []string {
	lines := []string{}
	for _, check := range m.App.Checks {
		if !check.Primary {
			lines = append(lines, fmt.Sprintf("check %s answers %d", check.Name,
				check.PassStatus()))
		}
	}
	return lines
}

func orText(text, empty string) string {
	if text == "" {
		return empty
	}
	return text
}

// Snapshot is the state of one environment at one time.
type Snapshot struct {
	ID     int64                     `json:"id"`
	TS     string                    `json:"ts"`
	Env    string                    `json:"env"`
	Reason string                    `json:"reason"`
	Layers map[string]map[string]any `json:"layers"`
	// Health is the health of the first pack, and Packs the health of each pack by its name.
	Health *Sample            `json:"health,omitempty"`
	Packs  map[string]*Sample `json:"packs,omitempty"`
}

// packHealth probes each pack of env, and returns nil when env has one pack.
func (m *Monitor) packHealth(ctx context.Context, env string) map[string]*Sample {
	packs, err := m.packsOf(env)
	if err != nil || len(packs) < 2 {
		return nil
	}
	health := map[string]*Sample{}
	for _, p := range packs {
		if sample, err := m.ForPack(p).Probe(ctx, env, 5); err == nil {
			health[p.Name] = &sample
		}
	}
	return health
}

// TakeSnapshot records the outputs of every layer and the current health.
func (m *Monitor) TakeSnapshot(ctx context.Context, env, reason string) (Snapshot, error) {
	snap := Snapshot{TS: store.FormatTime(m.Clock.Now()), Env: env, Reason: reason,
		Layers: map[string]map[string]any{}}
	for _, layer := range orchestrator.Layers {
		outputs, err := store.LayerOutputs(m.DB, env, layer)
		if err != nil {
			return Snapshot{}, err
		}
		if len(outputs) > 0 {
			snap.Layers[layer] = outputs
		}
	}
	if sample, err := m.Probe(ctx, env, 5); err == nil {
		snap.Health = &sample
	}
	snap.Packs = m.packHealth(ctx, env)
	data, err := json.Marshal(snap)
	if err != nil {
		return Snapshot{}, fmt.Errorf("encode snapshot of %s: %w", env, err)
	}
	err = m.DB.QueryRow(`INSERT INTO snapshots (ts, env, reason, data) VALUES ($1,$2,$3,$4) RETURNING id`,
		snap.TS, env, reason, string(data)).Scan(&snap.ID)
	if err != nil {
		return Snapshot{}, fmt.Errorf("store snapshot of %s: %w", env, err)
	}
	return snap, nil
}

// SnapshotAt returns the newest snapshot of env at or before asOf. An empty asOf means now.
// The second result is false when no snapshot exists.
func (m *Monitor) SnapshotAt(env, asOf string) (Snapshot, bool, error) {
	if asOf == "" {
		asOf = "9999"
	}
	var id int64
	var data string
	err := m.DB.QueryRow(`SELECT id, data FROM snapshots WHERE env = $1 AND ts <= $2
		ORDER BY ts DESC, id DESC LIMIT 1`, env, asOf).Scan(&id, &data)
	if err == sql.ErrNoRows {
		return Snapshot{}, false, nil
	}
	if err != nil {
		return Snapshot{}, false, fmt.Errorf("read snapshot of %s: %w", env, err)
	}
	var snap Snapshot
	if err := json.Unmarshal([]byte(data), &snap); err != nil {
		return Snapshot{}, false, fmt.Errorf("decode snapshot %d: %w", id, err)
	}
	snap.ID = id
	return snap, true, nil
}
