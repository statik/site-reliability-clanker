// Package orchestrator owns the work-item state machine. It connects the forge, the runner,
// the policy engine and the access broker, and it writes every step to the audit log.
package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sync"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/permtable"
	"github.com/statik/site-reliability-clanker/internal/planfacts"
	"github.com/statik/site-reliability-clanker/internal/policy"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// KindBlankSlate is the kind of the work item that deploys an environment for the
// first time.
const KindBlankSlate = "blank-slate"

// KindPackAdd and KindPackRemove are the kinds of the work items that add an application
// pack to an environment and remove one with its database (docs/PACKS.md C.5).
const (
	KindPackAdd    = "pack-add"
	KindPackRemove = "pack-remove"
)

// KindDebugSession is the kind of the work item of a read-only debug session.
const KindDebugSession = "debug-session"

// Work item states, from section 5.1 of the plan.

const (
	StateDetected         = "Detected"
	StateDrafting         = "Drafting"
	StatePlanned          = "Planned"
	StateAwaitingApproval = "AwaitingApproval"
	StateChangesRequested = "ChangesRequested"
	StateApproved         = "Approved"
	StateScheduled        = "Scheduled"
	StateApplying         = "Applying"
	StateVerifying        = "Verifying"
	StateDone             = "Done"
	StateFailed           = "Failed"
	StateRolledBack       = "RolledBack"
	StateRejected         = "Rejected"
	// StateNeedsHuman is the state of an incident that the Investigator could not mitigate
	// with a routine runbook. It waits until a person resolves it.
	StateNeedsHuman = "NeedsHuman"
	// StateSuperseded is the state of a work item that later work replaced, so it needs no
	// attention (supersede.go). It comes in two ways:
	//   - A failed work item: a later work item applied the layers that it did not apply,
	//     and at least one of its layers, and then passed its verification of the whole
	//     environment.
	//   - An update of the platform code that did not start its apply: the update of a newer
	//     release of the same environment waits for approval or ended Done. The newer one has
	//     its changes. Its pull request is closed and its plans are superseded, so nobody can
	//     approve it.
	StateSuperseded = "Superseded"
)

// Errors that the API maps to HTTP status codes.
var (
	// ErrForbidden means that the user may not do this.
	ErrForbidden = errors.New("not permitted")
	// ErrConflict means that the work item is not in a state that allows this.
	ErrConflict = errors.New("wrong state")
	// ErrInvalid means that the request is not valid.
	ErrInvalid = errors.New("invalid request")
)

// Layers lists the layers in apply order.
var Layers = []string{"00-bootstrap", "10-network", "20-cluster", "30-data", "40-platform",
	"50-app"}

// PlatformRepo is the forge repository with the OpenTofu code of every environment.
const PlatformRepo = "platform-live"

// RunbooksRepo is the forge repository with runbook jobs and policies.
const RunbooksRepo = "runbooks"

// RunbookJobsDir is the directory of that repository with the runbooks of each application
// pack: jobs/<pack>/ has one definition <name>.json and one script <name>.sh for each.
const RunbookJobsDir = "jobs"

// runbookPath returns the path of a file of a runbook in the runbooks repository, with the
// extension ".json" of the definition or ".sh" of the script.
func runbookPath(pack, name, extension string) string {
	return path.Join(RunbookJobsDir, pack, name+extension)
}

// Explanation is the prose on the approval page. The facts next to it come from the plan.
type Explanation struct {
	Sentence     string   `json:"sentence"`
	Why          string   `json:"why"`
	Downtime     string   `json:"downtime"`
	UserEffect   string   `json:"user_effect"`
	CostChange   string   `json:"cost_change"`
	Duration     string   `json:"duration"`
	PreChecks    []string `json:"pre_checks"`
	Backup       string   `json:"backup"`
	Rollback     string   `json:"rollback"`
	Verification string   `json:"verification"`
	IfDeferred   string   `json:"if_deferred"`
	// Source is "template", "replay" or the model name.
	Source string `json:"source"`
}

// WorkItem is one unit of work on the dashboard.
type WorkItem struct {
	ID     string   `json:"id"`
	Title  string   `json:"title"`
	Kind   string   `json:"kind"`
	Env    string   `json:"env"`
	Layers []string `json:"layers"`
	// Packs are the application packs whose files alone the change touches in the
	// application layer. The plan of that layer has their modules only, and the check
	// after the apply checks them. Empty: the change plans the whole layer and the check
	// after the apply checks every pack of the environment.
	Packs        []string    `json:"packs"`
	State        string      `json:"state"`
	Tier         string      `json:"tier"`
	TierRule     string      `json:"tier_rule"`
	Trigger      string      `json:"trigger"`
	PRID         int64       `json:"pr_id"`
	Commit       string      `json:"commit"`
	BaseCommit   string      `json:"base_commit"`
	Summary      string      `json:"summary"`
	Explanation  Explanation `json:"explanation"`
	ScheduledFor string      `json:"scheduled_for"`
	// MaintenanceWindow is the start of the maintenance window that a scheduled work
	// item waits for. It is empty when the work item does not wait for a window.
	MaintenanceWindow string `json:"maintenance_window"`
	RollbackOf        string `json:"rollback_of"`
	// RetryOf is the work item that this one runs again. It is empty for a work item that
	// runs for the first time.
	RetryOf   string `json:"retry_of"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// Plan is a saved plan for one layer of a work item.
type Plan struct {
	ID       int64           `json:"id"`
	WorkItem string          `json:"work_item"`
	Layer    string          `json:"layer"`
	Commit   string          `json:"commit"`
	SHA256   string          `json:"plan_sha256"`
	Facts    planfacts.Facts `json:"facts"`
	Policy   policy.Decision `json:"policy"`
	// Rehearsal is what the IAM simulator says about the calls of the apply of the plan.
	// It is nil when the core did not rehearse the plan, as on the local target.
	Rehearsal  *permtable.Rehearsal `json:"rehearsal,omitempty"`
	Superseded bool                 `json:"superseded"`
	CreatedAt  string               `json:"created_at"`
}

// Approval is one decision by a human.
type Approval struct {
	ID         int64             `json:"id"`
	WorkItem   string            `json:"work_item"`
	Approver   string            `json:"approver"`
	Decision   string            `json:"decision"`
	Comment    string            `json:"comment"`
	Commit     string            `json:"commit"`
	PlanHashes map[string]string `json:"plan_hashes"`
	At         string            `json:"at"`
}

// Job is one run of the runner.
type Job struct {
	ID         int64  `json:"id"`
	WorkItem   string `json:"work_item"`
	Layer      string `json:"layer"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	GrantID    string `json:"grant_id"`
	ToolDigest string `json:"tool_digest"`
	StartedAt  string `json:"started_at"`
	EndedAt    string `json:"ended_at"`
}

// localCloud is the cloud of the local target. Its runner keeps the state of each layer
// in its own directory, and the orchestrator applies every layer there.
const localCloud = "local"

// EnvConfig describes one environment.
type EnvConfig struct {
	Name  string `json:"name"`
	Cloud string `json:"cloud"`
	// Region is the region of an environment on a cloud. It is empty on the local target.
	Region string `json:"region,omitempty"`
	// Project is the ID of the project of an environment on Google Cloud. It is empty on
	// the other targets.
	Project string `json:"project,omitempty"`
	// Backend holds the settings of the state backend of the layers on a cloud, without the
	// key of a layer: the output state_backend of layer 00-bootstrap. It is empty on the
	// local target, and on a cloud before layer 00-bootstrap exists.
	Backend map[string]string `json:"backend,omitempty"`
	// Variables are the inputs of the layers on a cloud that belong to its account, as
	// TF_VAR_<name> to the value. Only the jobs of the layers get them. The common inputs
	// of the platform contract replace a variable of the same name.
	Variables map[string]string `json:"-"`
	// NoRunner says why the control plane cannot start a runner for the environment, or is
	// empty when it can. Then each step that needs a runner, such as a plan, an apply or a
	// run of a runbook, fails at its start with this reason: no grant is issued, no job is
	// recorded and nothing pretends to run.
	NoRunner string `json:"no_runner,omitempty"`
}

// ErrNoRunner is the error of a step that needs a runner in an environment that has none
// (EnvConfig.NoRunner). Its text is the reason of the environment.
var ErrNoRunner = errors.New("the environment has no runner")

// noRunner is the reason of an environment without a runner, as an error that is
// ErrNoRunner.
type noRunner struct{ reason string }

func (e noRunner) Error() string { return e.reason }

func (e noRunner) Is(target error) bool { return target == ErrNoRunner }

// needsRunner returns the reason of the environment as an error when it has no runner.
func (o *Orchestrator) needsRunner(env string) error {
	if reason := o.Envs[env].NoRunner; reason != "" {
		return noRunner{reason: reason}
	}
	return nil
}

// OnCloud reports whether the environment is on a cloud and not on the local target.
func (e EnvConfig) OnCloud() bool { return e.Cloud != localCloud }

// BlankSlateLayers returns the layers of the first deployment of an environment. On a
// cloud an operator applies layer 00-bootstrap with `clanker bootstrap`, and no agent role
// can apply it, so the first deployment starts at the layer above it.
func (e EnvConfig) BlankSlateLayers() []string {
	if e.OnCloud() {
		return slices.Clone(Layers[1:])
	}
	return slices.Clone(Layers)
}

// awsCloud is the cloud of an environment on AWS.
const awsCloud = "aws"

// gcpCloud is the cloud of an environment on Google Cloud.
const gcpCloud = "gcp"

// OnlyPushedChanges reports whether only the changes that people push run plans in the
// environment. Then the control plane proposes no work of its own: no blank-slate deployment
// at its first start and no nightly drift check.
//
// It is true on Google Cloud only, by the decision of the owner of 2026-12-07 in #388: until
// slice 8 builds the layers above 10-network there, the core on Google Cloud makes no
// blank-slate deployment proposal and runs no nightly drift check. Slice 8 removes this
// switch and the checks of it.
func (e EnvConfig) OnlyPushedChanges() bool { return e.Cloud == gcpCloud }

// awsApplyWindow is the apply window of a layer on AWS. It is the longest session that STS
// gives when the role of the control plane assumes an agent role (role chaining), and
// creating a cluster with its add-ons can take close to 30 minutes.
const awsApplyWindow = time.Hour

// ApplyWindow returns how long the apply grant of one layer lasts, and with it the
// credential of the target. On AWS and Google Cloud it is one hour, the longest credential
// that each gives. Elsewhere it is policy.WindowReserve, the time that must be left in a
// maintenance window when an apply starts.
func (e EnvConfig) ApplyWindow() time.Duration {
	if e.Cloud == awsCloud || e.Cloud == gcpCloud {
		return awsApplyWindow
	}
	return policy.WindowReserve
}

// Clock gives the virtual time.
type Clock interface{ Now() time.Time }

// Hooks are the points where other components take part in the pipeline.
type Hooks struct {
	// Explain writes the prose for the approval page. Nil selects the template text.
	Explain func(ctx context.Context, wi WorkItem, plans []Plan) (Explanation, error)
	// Review is the adversarial review of a planned change: it looks for reasons why the
	// change needs a higher tier than policyTier, the tier of the policy engine. Nil skips
	// the review. The orchestrator uses the result only to make the tier higher.
	Review func(ctx context.Context, wi WorkItem, plans []Plan, policyTier string) (Review, error)
	// Verify checks the environment after an apply. Nil skips the check.
	Verify func(ctx context.Context, wi WorkItem) (VerifyResult, error)
	// LayerApplied runs after each layer of a work item is applied. An error stops the apply.
	LayerApplied func(ctx context.Context, wi WorkItem, layer string) error
	// Applied runs after a successful apply and verification, for example to take a snapshot.
	Applied func(ctx context.Context, wi WorkItem)
	// Denials explains the access denials of the cloud in the output of a failed plan or
	// apply: one block of lines for each denial. Nil explains nothing, as on the local
	// target.
	Denials func(ctx context.Context, output string) []string
	// PacksChanged runs after the pull request of an addition or a removal of a pack
	// merged and the core recorded the packs of the environment. An error fails the work
	// item.
	PacksChanged func(ctx context.Context, env string) error
	// Rehearse asks the cloud whether the applier role of a layer may make the calls of the
	// apply of a plan, with the permission table of the platform code of the plan. It
	// never fails: a rehearsal that cannot run says why. Nil rehearses nothing, as on the
	// local target.
	Rehearse func(ctx context.Context, env EnvConfig, layer string, table permtable.Table,
		changes []permtable.Change) permtable.Rehearsal
}

// Tiers are the risk tiers, from the lowest to the highest. They sort as text.
var Tiers = []string{"T0", "T1", "T2", "T3"}

// Review is the result of the adversarial review of a planned change.
type Review struct {
	// Tier is the tier that the reviewer thinks the change needs. It is empty when there
	// was no review.
	Tier string `json:"tier"`
	// Concerns are the reasons of the reviewer, for the approver to read.
	Concerns []string `json:"concerns"`
	// Source is the model that reviewed.
	Source string `json:"source,omitempty"`
}

// VerifyResult is the outcome of the check after an apply.
type VerifyResult struct {
	OK     bool     `json:"ok"`
	Checks []string `json:"checks"`
	Reason string   `json:"reason"`
}

// Executor runs one job on a runner and returns its result. A failed job is an error, and
// a stale plan is an error that wraps jobspec.ErrStalePlan.
type Executor interface {
	Run(ctx context.Context, job jobspec.Job) (jobspec.Result, error)
}

// Orchestrator runs work items.
type Orchestrator struct {
	DB    *sql.DB
	Audit *audit.Log
	Forge *forge.Forge
	// Runners runs the jobs. The orchestrator starts no program itself.
	Runners Executor
	Broker  *broker.Broker
	Clock   Clock
	// App is the first application pack of the environments, for the parts that read one.
	App pack.Pack
	// Catalog has each pack that the control plane can install, by its name.
	Catalog map[string]CatalogPack
	// PlatformSource is the platform directory of the source files of the release of the
	// core. The addition and the removal of a pack write the layer files from it.
	PlatformSource fs.FS
	// PackInputs says why a pack cannot run with the settings of the core, for example a
	// licence that no setting has (deploy.inputs), or returns nil. Nil: every pack can.
	PackInputs func(p pack.Pack) error
	// InputRevisions is the revision of the inputs of each pack from the settings of the
	// core (packinputs.Revision), as the jobs get it. ApplyNewInputs compares it with the
	// last apply of 40-platform. A pack with no inputs has none, and a host pack has none:
	// its revision is in the database (hostinputs.go).
	InputRevisions map[string]uint32
	// HostInputs writes the inputs of host packs into the parameters of their hosts, and
	// InputSecrets makes their generated values and revisions. Nil: this core gives no host
	// pack an input, as on the local target.
	HostInputs   HostInputStore
	InputSecrets InputSecrets
	// HostSettings returns the inputs of a host pack that the settings of the core have, as
	// GiveInputs takes them: the text of each setting by the key of its input. The core
	// gives them to a pack that has no input from a person. Nil: no setting has one.
	HostSettings func(p pack.Pack) map[string]string
	// DataDir is the data directory of the control plane. The API hides it in job logs.
	DataDir string
	Envs    map[string]EnvConfig
	Hooks   Hooks
	// JobVariables are added to the environment of OpenTofu in every job.
	JobVariables map[string]string

	envLocks sync.Map
	// applies counts the applies that run in the background.
	applies sync.WaitGroup
	// decideLocks holds one lock for each work item that somebody decided on, or that a newer
	// update of the platform code superseded (lockDecisions).
	decideLocks sync.Map
	idMu        sync.Mutex
	// afterDueList is a test seam that runs after RunDue lists the work items.
	afterDueList func()
	// startMu makes the check for open work and the creation of a work item one step.
	startMu sync.Mutex
}

// WaitForApplies waits until every apply that an approval or a schedule started in the
// background has ended, with its last audit event written.
func (o *Orchestrator) WaitForApplies() { o.applies.Wait() }

func (o *Orchestrator) lockEnv(env string) func() {
	value, _ := o.envLocks.LoadOrStore(env, &sync.Mutex{})
	mu, _ := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (o *Orchestrator) now() string { return store.FormatTime(o.Clock.Now()) }

const workItemColumns = `id, title, kind, env, layers, state, tier, tier_rule, trigger, pr_id,
	commit_sha, base_commit, summary, explanation, scheduled_for, maintenance_window,
	rollback_of, retry_of, created_at, updated_at, packs`

func scanWorkItem(row interface{ Scan(...any) error }) (WorkItem, error) {
	var wi WorkItem
	var layers, explanation, packs string
	err := row.Scan(&wi.ID, &wi.Title, &wi.Kind, &wi.Env, &layers, &wi.State, &wi.Tier,
		&wi.TierRule, &wi.Trigger, &wi.PRID, &wi.Commit, &wi.BaseCommit, &wi.Summary,
		&explanation, &wi.ScheduledFor, &wi.MaintenanceWindow, &wi.RollbackOf, &wi.RetryOf,
		&wi.CreatedAt, &wi.UpdatedAt, &packs)
	if err != nil {
		return WorkItem{}, err
	}
	if err := json.Unmarshal([]byte(packs), &wi.Packs); err != nil {
		return WorkItem{}, fmt.Errorf("decode packs of %s: %w", wi.ID, err)
	}
	if err := json.Unmarshal([]byte(layers), &wi.Layers); err != nil {
		return WorkItem{}, fmt.Errorf("decode layers of %s: %w", wi.ID, err)
	}
	if err := json.Unmarshal([]byte(explanation), &wi.Explanation); err != nil {
		return WorkItem{}, fmt.Errorf("decode explanation of %s: %w", wi.ID, err)
	}
	return wi, nil
}

// Get returns one work item.
func (o *Orchestrator) Get(id string) (WorkItem, error) {
	wi, err := scanWorkItem(o.DB.QueryRow(`SELECT `+workItemColumns+
		` FROM work_items WHERE id = $1`, id))
	if err == sql.ErrNoRows {
		return WorkItem{}, fmt.Errorf("work item %s does not exist", id)
	}
	return wi, err
}

// List returns all work items, newest first.
func (o *Orchestrator) List() ([]WorkItem, error) {
	rows, err := o.DB.Query(`SELECT ` + workItemColumns +
		` FROM work_items ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("list work items: %w", err)
	}
	defer rows.Close()
	items := []WorkItem{}
	for rows.Next() {
		wi, err := scanWorkItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, wi)
	}
	return items, rows.Err()
}

func (o *Orchestrator) save(wi WorkItem) error {
	layers, _ := json.Marshal(wi.Layers)
	explanation, _ := json.Marshal(wi.Explanation)
	packs, _ := json.Marshal(packList(wi.Packs))
	wi.UpdatedAt = o.now()
	_, err := o.DB.Exec(`UPDATE work_items SET title=$1, layers=$2, state=$3, tier=$4, tier_rule=$5,
		pr_id=$6, commit_sha=$7, base_commit=$8, summary=$9, explanation=$10, scheduled_for=$11,
		rollback_of=$12, updated_at=$13, maintenance_window=$14, packs=$15 WHERE id=$16`,
		wi.Title, string(layers), wi.State, wi.Tier, wi.TierRule, wi.PRID, wi.Commit,
		wi.BaseCommit, wi.Summary, string(explanation), wi.ScheduledFor, wi.RollbackOf,
		wi.UpdatedAt, wi.MaintenanceWindow, string(packs), wi.ID)
	if err != nil {
		return fmt.Errorf("save work item %s: %w", wi.ID, err)
	}
	return nil
}

// NewWorkItem describes a work item to create.
type NewWorkItem struct {
	Title   string
	Kind    string
	Env     string
	Layers  []string
	Trigger string
	Actor   string
	// RetryOf names the work item that the new one runs again, or is empty.
	RetryOf string
	// Packs are the packs of the work item (WorkItem.Packs).
	Packs []string
	// RequestedVia is set when a person asked for the work item through the MCP server.
	// The event workitem.created records it before the work item can wait for a decision.
	RequestedVia *RequestedVia
}

// packList returns the packs of a work item, an empty list for none.
func packList(packs []string) []string {
	if packs == nil {
		return []string{}
	}
	return packs
}

// Create records a new work item in state Detected.
func (o *Orchestrator) Create(n NewWorkItem) (WorkItem, error) {
	if _, ok := o.Envs[n.Env]; !ok {
		return WorkItem{}, fmt.Errorf("create work item: environment %q is not configured", n.Env)
	}
	o.idMu.Lock()
	defer o.idMu.Unlock()
	var count int
	if err := o.DB.QueryRow(`SELECT COUNT(*) FROM work_items`).Scan(&count); err != nil {
		return WorkItem{}, fmt.Errorf("count work items: %w", err)
	}
	now := o.now()
	wi := WorkItem{
		ID: fmt.Sprintf("WI-%04d", count+1), Title: n.Title, Kind: n.Kind, Env: n.Env,
		Layers: n.Layers, State: StateDetected, Trigger: n.Trigger, RetryOf: n.RetryOf,
		CreatedAt: now, UpdatedAt: now,
	}
	if wi.Layers == nil {
		wi.Layers = []string{}
	}
	layers, _ := json.Marshal(wi.Layers)
	wi.Packs = packList(n.Packs)
	packs, _ := json.Marshal(wi.Packs)
	_, err := o.DB.Exec(`INSERT INTO work_items (id, title, kind, env, layers, state, trigger,
		retry_of, created_at, updated_at, packs) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		wi.ID, wi.Title, wi.Kind, wi.Env, string(layers), wi.State, wi.Trigger, wi.RetryOf, now,
		now, string(packs))
	if err != nil {
		return WorkItem{}, fmt.Errorf("insert work item %s: %w", wi.ID, err)
	}
	data := map[string]any{"kind": wi.Kind, "trigger": wi.Trigger}
	if wi.RetryOf != "" {
		data["retry_of"] = wi.RetryOf
	}
	if n.RequestedVia != nil {
		data["requested_via"] = n.RequestedVia.record()
	}
	o.emit(audit.Event{Type: "workitem.created", Actor: n.Actor, Env: wi.Env, WorkItem: wi.ID,
		Summary: wi.Title, Data: data})
	return wi, nil
}

// emit appends an audit event. A failure to write the audit log stops the work: the control
// plane must not act without a record (see audit.Log.MustAppend).
func (o *Orchestrator) emit(e audit.Event) audit.Event {
	return o.Audit.MustAppend(e)
}

func (o *Orchestrator) setState(wi *WorkItem, state, actor, reason string) error {
	from := wi.State
	wi.State = state
	if err := o.save(*wi); err != nil {
		return err
	}
	if err := o.closeFindings(*wi); err != nil {
		return err
	}
	o.emit(audit.Event{Type: "workitem.state_changed", Actor: actor, Env: wi.Env,
		WorkItem: wi.ID, Summary: fmt.Sprintf("%s: %s → %s", wi.Title, from, state),
		Data: map[string]any{"from": from, "to": state, "reason": reason, "tier": wi.Tier,
			"kind": wi.Kind, "title": wi.Title}})
	if ended := *wi; slices.Contains(endStates, state) {
		// In the background: a caller can hold the lock of the start of work items.
		o.applies.Go(func() { o.applyNewInputsAfter(context.Background(), ended) })
	}
	return nil
}

// endStates are the states in which a work item ends.
var endStates = []string{StateDone, StateFailed, StateRolledBack, StateRejected,
	StateSuperseded}

// closeFindings marks the findings of a work item when the work item ends.
func (o *Orchestrator) closeFindings(wi WorkItem) error {
	outcome := map[string]string{StateDone: "resolved", StateRolledBack: "rolled back",
		StateFailed: "failed", StateRejected: "rejected",
		StateSuperseded: "superseded"}[wi.State]
	if outcome == "" {
		return nil
	}
	if _, err := o.DB.Exec(`UPDATE findings SET state = $1 WHERE work_item = $2`, outcome,
		wi.ID); err != nil {
		return fmt.Errorf("close findings of %s: %w", wi.ID, err)
	}
	return nil
}

// Plans returns the plans of a work item. Superseded plans are included when all is set.
func (o *Orchestrator) Plans(workItem string, all bool) ([]Plan, error) {
	query := `SELECT id, work_item, layer, commit_sha, plan_sha256, facts,
		policy, rehearsal, superseded, created_at FROM plans WHERE work_item = $1`
	if !all {
		query += ` AND superseded = 0`
	}
	rows, err := o.DB.Query(query+` ORDER BY layer, id`, workItem)
	if err != nil {
		return nil, fmt.Errorf("list plans of %s: %w", workItem, err)
	}
	defer rows.Close()
	plans := []Plan{}
	for rows.Next() {
		var p Plan
		var facts, decision, rehearsal string
		if err := rows.Scan(&p.ID, &p.WorkItem, &p.Layer, &p.Commit, &p.SHA256, &facts,
			&decision, &rehearsal, &p.Superseded, &p.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan plan: %w", err)
		}
		if err := p.decode(facts, decision, rehearsal); err != nil {
			return nil, err
		}
		plans = append(plans, p)
	}
	return plans, rows.Err()
}

// decode reads the JSON columns of a plan. An empty rehearsal leaves Rehearsal nil.
func (p *Plan) decode(facts, decision, rehearsal string) error {
	if err := json.Unmarshal([]byte(facts), &p.Facts); err != nil {
		return fmt.Errorf("decode facts of plan %d: %w", p.ID, err)
	}
	if err := json.Unmarshal([]byte(decision), &p.Policy); err != nil {
		return fmt.Errorf("decode policy of plan %d: %w", p.ID, err)
	}
	if rehearsal == "" {
		return nil
	}
	p.Rehearsal = &permtable.Rehearsal{}
	if err := json.Unmarshal([]byte(rehearsal), p.Rehearsal); err != nil {
		return fmt.Errorf("decode the rehearsal of plan %d: %w", p.ID, err)
	}
	return nil
}

// Approvals returns the decisions on a work item, oldest first.
func (o *Orchestrator) Approvals(workItem string) ([]Approval, error) {
	rows, err := o.DB.Query(`SELECT id, work_item, approver, decision, comment, commit_sha,
		plan_hashes, at FROM approvals WHERE work_item = $1 ORDER BY id`, workItem)
	if err != nil {
		return nil, fmt.Errorf("list approvals of %s: %w", workItem, err)
	}
	defer rows.Close()
	approvals := []Approval{}
	for rows.Next() {
		var a Approval
		var hashes string
		if err := rows.Scan(&a.ID, &a.WorkItem, &a.Approver, &a.Decision, &a.Comment, &a.Commit,
			&hashes, &a.At); err != nil {
			return nil, fmt.Errorf("scan approval: %w", err)
		}
		if err := json.Unmarshal([]byte(hashes), &a.PlanHashes); err != nil {
			return nil, fmt.Errorf("decode plan hashes of approval %d: %w", a.ID, err)
		}
		approvals = append(approvals, a)
	}
	return approvals, rows.Err()
}

// Jobs returns the runner jobs of a work item, oldest first.
func (o *Orchestrator) Jobs(workItem string) ([]Job, error) {
	rows, err := o.DB.Query(`SELECT id, work_item, layer, kind, status, grant_id,
		tool_digest, started_at, ended_at FROM jobs WHERE work_item = $1 ORDER BY id`, workItem)
	if err != nil {
		return nil, fmt.Errorf("list jobs of %s: %w", workItem, err)
	}
	defer rows.Close()
	jobs := []Job{}
	for rows.Next() {
		var j Job
		if err := rows.Scan(&j.ID, &j.WorkItem, &j.Layer, &j.Kind, &j.Status,
			&j.GrantID, &j.ToolDigest, &j.StartedAt, &j.EndedAt); err != nil {
			return nil, fmt.Errorf("scan job: %w", err)
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// Job returns one job.
func (o *Orchestrator) Job(id int64) (Job, error) {
	var j Job
	err := o.DB.QueryRow(`SELECT id, work_item, layer, kind, status, grant_id,
		tool_digest, started_at, ended_at FROM jobs WHERE id = $1`, id).Scan(&j.ID, &j.WorkItem,
		&j.Layer, &j.Kind, &j.Status, &j.GrantID, &j.ToolDigest, &j.StartedAt, &j.EndedAt)
	if err != nil {
		return Job{}, fmt.Errorf("read job %d: %w", id, err)
	}
	return j, nil
}

// JobLog returns what the job wrote so far. A job that still runs has a partial log.
func (o *Orchestrator) JobLog(id int64) (string, error) {
	var log string
	if err := o.DB.QueryRow(`SELECT log FROM jobs WHERE id = $1`, id).Scan(&log); err != nil {
		return "", fmt.Errorf("read log of job %d: %w", id, err)
	}
	return log, nil
}

// PlanJSON returns the JSON form of a saved plan.
func (o *Orchestrator) PlanJSON(planID int64) ([]byte, error) {
	var raw []byte
	err := o.DB.QueryRow(`SELECT plan_json FROM plans WHERE id = $1`, planID).Scan(&raw)
	if err != nil {
		return nil, fmt.Errorf("read JSON of plan %d: %w", planID, err)
	}
	return raw, nil
}

// planFile returns the plan file of a saved plan: the exact bytes that an apply needs.
// A plan file can hold secret values in clear text. Nothing serves it to a client.
func (o *Orchestrator) planFile(planID int64) ([]byte, error) {
	var raw []byte
	if err := o.DB.QueryRow(`SELECT plan FROM plans WHERE id = $1`, planID).Scan(&raw); err != nil {
		return nil, fmt.Errorf("read plan %d: %w", planID, err)
	}
	return raw, nil
}

// Transition moves a work item to a state outside the plan-and-apply pipeline, for example
// for an incident. It records the change in the audit log.
func (o *Orchestrator) Transition(id, state, actor, reason string) (WorkItem, error) {
	wi, err := o.Get(id)
	if err != nil {
		return WorkItem{}, err
	}
	return wi, o.setState(&wi, state, actor, reason)
}

// SetExplanation stores the prose of a work item.
func (o *Orchestrator) SetExplanation(id string, e Explanation) error {
	wi, err := o.Get(id)
	if err != nil {
		return err
	}
	wi.Explanation, wi.Summary = e, e.Sentence
	return o.save(wi)
}
