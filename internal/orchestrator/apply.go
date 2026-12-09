package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/policy"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// User is a person who can sign in to the dashboard.
type User struct {
	Name     string `json:"name"`
	Display  string `json:"display"`
	Role     string `json:"role"`
	Email    string `json:"email"`
	LastSeen string `json:"last_seen"`
	// SelfDeclared says that the person gave the name and no identity provider
	// confirmed it.
	SelfDeclared bool `json:"self_declared"`
}

// GetUser returns one user.
func (o *Orchestrator) GetUser(name string) (User, error) {
	var u User
	err := o.DB.QueryRow(`SELECT name, display, role, email, last_seen, self_declared
		FROM users WHERE name = $1`, name).Scan(&u.Name, &u.Display, &u.Role, &u.Email,
		&u.LastSeen, &u.SelfDeclared)
	if err != nil {
		return User{}, fmt.Errorf("user %q is not known: %w", name, err)
	}
	return u, nil
}

// GetUserByEmail returns the user with this email address. Upper and lower case are the
// same.
func (o *Orchestrator) GetUserByEmail(email string) (User, error) {
	var u User
	err := o.DB.QueryRow(`SELECT name, display, role, email, last_seen, self_declared
		FROM users WHERE lower(email) = lower($1)`, email).Scan(&u.Name, &u.Display, &u.Role,
		&u.Email, &u.LastSeen, &u.SelfDeclared)
	if err != nil {
		return User{}, fmt.Errorf("no user has the email address %q: %w", email, err)
	}
	return u, nil
}

func planHashes(plans []Plan) map[string]string {
	hashes := map[string]string{}
	for _, p := range plans {
		hashes[p.Layer] = p.SHA256
	}
	return hashes
}

// Binding is one value for what an approval covers: the commit and the hash of each plan.
// A message in a chat carries it, so that a click on a message of an older plan is refused.
func Binding(commit string, hashes map[string]string) string {
	sum := sha256.New()
	sum.Write([]byte(commit))
	for _, layer := range slices.Sorted(maps.Keys(hashes)) {
		sum.Write([]byte("\x1f" + layer + "\x1f" + hashes[layer]))
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// Binding returns the binding of the current commit and the current plans of a work item.
func (o *Orchestrator) Binding(wi WorkItem) (string, error) {
	plans, err := o.Plans(wi.ID, false)
	if err != nil {
		return "", err
	}
	return Binding(wi.Commit, planHashes(plans)), nil
}

// ValidApprovers returns the people whose approval covers the current commit and plans.
func (o *Orchestrator) ValidApprovers(wi WorkItem) ([]string, error) { return o.validApprovers(wi) }

// validApprovers returns the distinct people whose approval covers the current commit and
// the current plan hashes. An approval of an older commit or plan does not count, and
// neither does the person who asked for a run of a runbook, unless one person approves
// alone.
func (o *Orchestrator) validApprovers(wi WorkItem) ([]string, error) {
	plans, err := o.Plans(wi.ID, false)
	if err != nil {
		return nil, err
	}
	approvals, err := o.Approvals(wi.ID)
	if err != nil {
		return nil, err
	}
	current := planHashes(plans)
	approvers := []string{}
	for _, a := range approvals {
		if a.Decision != "approve" || a.Commit != wi.Commit {
			continue
		}
		if !maps.Equal(a.PlanHashes, current) || slices.Contains(approvers, a.Approver) {
			continue
		}
		approvers = append(approvers, a.Approver)
	}
	return o.countedApprovers(wi, approvers)
}

// Decision is what an approver submits.
type Decision struct {
	User         string
	Decision     string
	Comment      string
	ScheduledFor string
	// Binding is set when the person saw the change outside the dashboard. The decision is
	// refused when it is not the binding of the current commit and plans.
	Binding string
	// Origin says where the decision came from when it is not the dashboard, for example the
	// chat platform and the chat account. The audit event of the decision records it.
	Origin map[string]string
}

// record adds the origin of a decision to the data of its audit event. A decision through
// the MCP server also has via "mcp" and the client.
func (d Decision) record(data map[string]any) map[string]any {
	if d.Origin != nil {
		data["origin"] = d.Origin
	}
	if d.Origin["platform"] == MCPPlatform {
		data["via"], data["client"] = MCPPlatform, d.Origin["client"]
	}
	return data
}

// through names the way of a decision through the MCP server for the summary of its event,
// or is empty.
func (d Decision) through() string {
	if d.Origin["platform"] != MCPPlatform {
		return ""
	}
	return " through MCP with " + d.Origin["client"]
}

// Decide records a decision of a human on a work item that waits for approval. The decision
// is bound to the commit and to the hash of each saved plan. A refused decision is recorded
// in the audit log. Two decisions on one work item run one after the other, so that two
// clicks at the same moment do not both find the work item waiting.
func (o *Orchestrator) Decide(ctx context.Context, id string, d Decision) (WorkItem, error) {
	unlock := o.lockDecisions(id)
	defer unlock()
	wi, err := o.decide(ctx, id, d)
	if err != nil && (errors.Is(err, ErrForbidden) || errors.Is(err, ErrConflict) ||
		errors.Is(err, ErrInvalid)) {
		o.emit(audit.Event{Type: "approval.refused", Actor: d.User, WorkItem: id,
			Summary: "Decision refused: " + err.Error(),
			Data:    d.record(map[string]any{"decision": d.Decision, "reason": err.Error()})})
	}
	return wi, err
}

// decide checks a decision, records it, and then carries it out. Each check comes before
// the record of the decision.
func (o *Orchestrator) decide(ctx context.Context, id string, d Decision) (WorkItem, error) {
	wi, err := o.Get(id)
	if err != nil {
		return WorkItem{}, err
	}
	user, err := o.GetUser(d.User)
	if err != nil {
		return WorkItem{}, fmt.Errorf("%w: %v", ErrForbidden, err)
	}
	if err := o.checkDecisionOn(wi, user, d); err != nil {
		return WorkItem{}, err
	}
	plans, err := o.Plans(wi.ID, false)
	if err != nil {
		return WorkItem{}, err
	}
	if err := checkPlans(wi, plans, d); err != nil {
		return WorkItem{}, err
	}
	if err := o.recordDecision(wi, user, d, plans); err != nil {
		return WorkItem{}, err
	}
	return o.carryOut(ctx, wi, user, d)
}

// checkDecisionOn runs the checks of a decision that do not need the plans, in this order:
// the role of the person, the decision and its comment, the rules of the work item on who
// decides, the time for the apply, and that the work item waits for a decision.
func (o *Orchestrator) checkDecisionOn(wi WorkItem, user User, d Decision) error {
	if err := checkDecision(user, d, wi.ID); err != nil {
		return err
	}
	if err := o.checkDecider(wi, user, d); err != nil {
		return err
	}
	if err := o.checkScheduledFor(d.ScheduledFor); err != nil {
		return err
	}
	return o.checkWaits(wi, d)
}

// checkPlans refuses an approval of plans that the plan guard refused, and a decision with a
// binding that is not the binding of the current commit and plans.
func checkPlans(wi WorkItem, plans []Plan, d Decision) error {
	if err := approvable(plans, d.Decision); err != nil {
		return err
	}
	if d.Binding != "" && d.Binding != Binding(wi.Commit, planHashes(plans)) {
		return fmt.Errorf("%w: the plan of %s changed after this request for "+
			"approval: decide on the current plan", ErrConflict, wi.ID)
	}
	return nil
}

// recordDecision stores a decision with the commit and the plan hashes that it covers, and
// records it in the audit log.
func (o *Orchestrator) recordDecision(wi WorkItem, user User, d Decision, plans []Plan) error {
	hashes, _ := json.Marshal(planHashes(plans))
	at := o.now()
	if _, err := o.DB.Exec(`INSERT INTO approvals (work_item, approver, decision, comment,
		commit_sha, plan_hashes, at) VALUES ($1,$2,$3,$4,$5,$6,$7)`, wi.ID, user.Name, d.Decision,
		d.Comment, wi.Commit, string(hashes), at); err != nil {
		return fmt.Errorf("record decision on %s: %w", wi.ID, err)
	}
	o.emit(audit.Event{Type: "approval.recorded", Actor: user.Name, Env: wi.Env,
		WorkItem: wi.ID, Summary: fmt.Sprintf("%s: %s by %s%s", wi.Title, d.Decision,
			user.Display, d.through()),
		Data: d.record(map[string]any{"decision": d.Decision, "comment": d.Comment,
			"commit": wi.Commit, "plan_hashes": planHashes(plans), "tier": wi.Tier})})
	return nil
}

// carryOut moves a work item on after a recorded decision. A reject closes the pull request
// and rejects the work item, a request for changes sends it back, and an approval keeps the
// time for the apply and counts the approvals.
func (o *Orchestrator) carryOut(ctx context.Context, wi WorkItem, user User,
	d Decision) (WorkItem, error) {
	switch d.Decision {
	case "reject":
		if wi.PRID != 0 {
			if err := o.Forge.ClosePull(wi.PRID); err != nil {
				return WorkItem{}, err
			}
		}
		wi.MaintenanceWindow = ""
		return wi, o.setState(&wi, StateRejected, user.Name, d.Comment)
	case "request_changes":
		return wi, o.setState(&wi, StateChangesRequested, user.Name, d.Comment)
	default:
		// A window from any approver is kept, also when this approval is not the last one.
		if d.ScheduledFor != "" {
			wi.ScheduledFor = store.FormatTime(store.ParseTime(d.ScheduledFor))
			if err := o.save(wi); err != nil {
				return WorkItem{}, err
			}
		}
		return o.afterApproval(ctx, wi, d)
	}
}

// checkDecider refuses a decision of a person whom a rule of the work item does not let
// decide it so: the rule of the person who asked for a run, the rule of the author of a
// proposal, and the rules of an approval through the MCP server.
func (o *Orchestrator) checkDecider(wi WorkItem, user User, d Decision) error {
	if err := o.checkRunDecision(wi, user, d); err != nil {
		return err
	}
	if err := o.checkProposalDecision(wi, user, d); err != nil {
		return err
	}
	return o.checkMCPDecision(wi, user, d)
}

// lockDecisions takes the lock of the decisions on one work item and returns its unlock.
func (o *Orchestrator) lockDecisions(id string) func() {
	value, _ := o.decideLocks.LoadOrStore(id, &sync.Mutex{})
	mu, _ := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// checkWaits refuses a decision on a work item that does not wait for one. A person can end
// the wait of a scheduled work item: a reject is the one decision that it accepts. The
// refusal of a superseded work item names the work item that superseded it.
func (o *Orchestrator) checkWaits(wi WorkItem, d Decision) error {
	endsWait := wi.State == StateScheduled && d.Decision == "reject"
	if wi.State == StateAwaitingApproval || endsWait {
		return nil
	}
	if wi.State == StateSuperseded {
		links, err := o.Links(wi.ID)
		if err != nil {
			return err
		}
		if links.SupersededBy != "" {
			return fmt.Errorf("%w: %s does not wait for approval: %s superseded it",
				ErrConflict, wi.ID, links.SupersededBy)
		}
	}
	return fmt.Errorf("%w: %s is in state %s and does not wait for approval", ErrConflict,
		wi.ID, wi.State)
}

// checkDecision refuses a person who is not an approver or an admin, a decision that is not
// known, and a reject or a request for changes without a comment.
func checkDecision(user User, d Decision, id string) error {
	if user.Role != "approver" && user.Role != "admin" {
		return fmt.Errorf("%w: %s has role %s and cannot decide on %s: an approver "+
			"or admin must decide", ErrForbidden, user.Name, user.Role, id)
	}
	if !slices.Contains([]string{"approve", "reject", "request_changes"}, d.Decision) {
		return fmt.Errorf("%w: decision %q is not one of approve, reject, "+
			"request_changes", ErrInvalid, d.Decision)
	}
	if d.Decision != "approve" && strings.TrimSpace(d.Comment) == "" {
		return fmt.Errorf("%w: a comment is required to reject or to request "+
			"changes", ErrInvalid)
	}
	return nil
}

// approvable refuses an approval of plans of which the plan guard refused one. A reject or a
// request for changes stays possible.
func approvable(plans []Plan, decision string) error {
	if decision != "approve" {
		return nil
	}
	for _, plan := range plans {
		if err := refusal(plan); err != nil {
			return fmt.Errorf("%w: %v. No approval covers such a plan: reject the work item "+
				"or request changes", ErrForbidden, err)
		}
	}
	return nil
}

// checkScheduledFor refuses a time for the apply that is not a time or that is past.
func (o *Orchestrator) checkScheduledFor(scheduledFor string) error {
	if scheduledFor == "" {
		return nil
	}
	when := store.ParseTime(scheduledFor)
	if when.IsZero() {
		return fmt.Errorf("%w: scheduled_for %q is not an RFC 3339 time", ErrInvalid,
			scheduledFor)
	}
	if when.Before(o.Clock.Now()) {
		return fmt.Errorf("%w: scheduled_for %s is in the past; the control plane time is %s",
			ErrInvalid, scheduledFor, o.now())
	}
	return nil
}

func (o *Orchestrator) afterApproval(ctx context.Context, wi WorkItem,
	d Decision) (WorkItem, error) {
	approvers, err := o.validApprovers(wi)
	if err != nil {
		return WorkItem{}, err
	}
	need, err := o.ApproversNeeded(wi)
	if err != nil {
		return WorkItem{}, fmt.Errorf("count the approvals of %s: %w", wi.ID, err)
	}
	if len(approvers) < need {
		return wi, nil
	}
	// The windows are read before the state changes: with a windows file that is not
	// valid, the work item is not approved.
	windows, err := o.windowsFor(wi)
	if err != nil {
		return WorkItem{}, fmt.Errorf("find the maintenance window of %s: %w", wi.ID, err)
	}
	if err := o.setState(&wi, StateApproved, d.User,
		fmt.Sprintf("%d of %d approvers", len(approvers), need)); err != nil {
		return WorkItem{}, err
	}
	waits, err := o.wait(&wi, windows)
	if err != nil {
		return WorkItem{}, err
	}
	if !waits {
		o.applies.Go(func() { o.applyInBackground(wi) })
	}
	return wi, nil
}

// wait puts an approved work item in the state Scheduled when its apply cannot start
// now, and reports whether it did. The apply starts at the time that an approver asked
// for, or now when no approver asked or that time is past. With maintenance windows, it
// starts at the first moment from then that is in a window with policy.WindowReserve
// left.
func (o *Orchestrator) wait(wi *WorkItem, windows policy.Windows) (bool, error) {
	now := o.Clock.Now()
	from := now
	if asked := store.ParseTime(wi.ScheduledFor); asked.After(now) {
		from = asked
	}
	at, windowStart := windows.Next(from)
	if !at.After(now) {
		return false, nil
	}
	wi.ScheduledFor, wi.MaintenanceWindow = store.FormatTime(at), ""
	if windowStart.IsZero() {
		return true, o.setState(wi, StateScheduled, "orchestrator",
			"waits for the window at "+wi.ScheduledFor)
	}
	wi.MaintenanceWindow = store.FormatTime(windowStart)
	if err := o.setState(wi, StateScheduled, "orchestrator",
		"waits for the maintenance window that starts at "+wi.MaintenanceWindow); err != nil {
		return false, err
	}
	o.emit(audit.Event{Type: "apply.waits_for_window", Actor: "orchestrator", Env: wi.Env,
		WorkItem: wi.ID,
		Summary: fmt.Sprintf("%s waits for the maintenance window that starts at %s",
			wi.Title, wi.MaintenanceWindow),
		Data: map[string]any{"window_start": wi.MaintenanceWindow,
			"apply_at": wi.ScheduledFor, "tier": wi.Tier}})
	return true, nil
}

// defaultApplyTimeout is how long the apply of a work item can take off AWS.
const defaultApplyTimeout = 45 * time.Minute

// cloudApplyMargin is how long the apply of a work item on AWS or Google Cloud can run after
// the apply windows of its layers: for the plans of deferred layers, the verification and a
// rollback. The verification of a first deployment can take about 14 minutes, because it
// waits up to 10 minutes for a new load balancer to answer.
const cloudApplyMargin = 20 * time.Minute

// applyTimeout returns how long the apply of a work item can take. On AWS and Google Cloud
// each layer can use its apply window, and cloudApplyMargin follows. Elsewhere it is
// defaultApplyTimeout.
func (o *Orchestrator) applyTimeout(wi WorkItem) time.Duration {
	env := o.Envs[wi.Env]
	_, _, isRunbook := RunbookOf(wi)
	if isRunbook || (env.Cloud != awsCloud && env.Cloud != gcpCloud) {
		return defaultApplyTimeout
	}
	return time.Duration(len(wi.Layers))*env.ApplyWindow() + cloudApplyMargin
}

func (o *Orchestrator) applyInBackground(wi WorkItem) {
	ctx, cancel := context.WithTimeout(context.Background(), o.applyTimeout(wi))
	defer cancel()
	if _, err := o.Apply(ctx, wi.ID); err != nil {
		o.emit(audit.Event{Type: "apply.error", Actor: "orchestrator", WorkItem: wi.ID,
			Summary: "Apply stopped: " + err.Error()})
	}
}

// RunDue starts the apply of scheduled work items whose window opened. It looks at the
// maintenance windows again, because the control plane can be stopped while a window is
// open and the windows file can change during the wait. A failure with one work item
// does not stop the others.
func (o *Orchestrator) RunDue() error {
	items, err := o.List()
	if err != nil {
		return err
	}
	if o.afterDueList != nil {
		o.afterDueList()
	}
	var failures []error
	for _, wi := range items {
		if wi.State != StateScheduled {
			continue
		}
		started, err := o.startDue(wi.ID)
		if err != nil {
			failures = append(failures, fmt.Errorf("start scheduled %s: %w", wi.ID, err))
		} else if started != nil {
			o.applies.Go(func() { o.applyInBackground(*started) })
		}
	}
	return errors.Join(failures...)
}

// startDue reads a scheduled work item again under the lock of its environment and the lock
// of its decisions, the order that Apply and the supersede step use. A decision can have
// moved the work item on since RunDue listed it, and the state Scheduled must not replace
// that decision. It returns the work item when its apply can start now, and nil otherwise.
func (o *Orchestrator) startDue(id string) (*WorkItem, error) {
	wi, err := o.Get(id)
	if err != nil {
		return nil, err
	}
	unlockEnv := o.lockEnv(wi.Env)
	defer unlockEnv()
	unlock := o.lockDecisions(id)
	defer unlock()
	if wi, err = o.Get(id); err != nil || wi.State != StateScheduled {
		return nil, err
	}
	ready, err := o.ready(&wi)
	if err != nil || !ready {
		return nil, err
	}
	return &wi, nil
}

// ready reports whether the apply of an approved or scheduled work item can start now.
// A work item that is due outside a maintenance window waits for the next window.
func (o *Orchestrator) ready(wi *WorkItem) (bool, error) {
	if wi.State == StateScheduled && o.Clock.Now().Before(store.ParseTime(wi.ScheduledFor)) {
		return false, nil
	}
	windows, err := o.windowsFor(*wi)
	if err != nil {
		return false, fmt.Errorf("find the maintenance window of %s: %w", wi.ID, err)
	}
	waits, err := o.wait(wi, windows)
	return !waits, err
}

// errOutsideEnvelope means that a deferred layer wants to do more than create resources.
var errOutsideEnvelope = errors.New("the plan is outside the create-only envelope")

// Apply runs the approved change layer by layer, then verifies the environment.
func (o *Orchestrator) Apply(ctx context.Context, id string) (WorkItem, error) {
	wi, err := o.Get(id)
	if err != nil {
		return WorkItem{}, err
	}
	unlock := o.lockEnv(wi.Env)
	defer unlock()
	wi, err = o.Get(id)
	if err != nil {
		return WorkItem{}, err
	}
	if wi.State != StateApproved && wi.State != StateScheduled {
		return wi, fmt.Errorf("%s is in state %s and cannot be applied", id, wi.State)
	}
	// The apply can wait for the lock of the environment until the window is over.
	if ready, err := o.ready(&wi); err != nil || !ready {
		return wi, err
	}
	return o.applyApproved(ctx, wi)
}

// applyApproved runs the apply of an approved work item that can start now: the run of a
// runbook, the runbooks of a change, or the layers of a change.
func (o *Orchestrator) applyApproved(ctx context.Context, wi WorkItem) (WorkItem, error) {
	if _, _, isRunbook := RunbookOf(wi); isRunbook {
		return o.applyRunbook(ctx, wi)
	}
	if RunbooksWork(wi) {
		return o.applyRunbooks(ctx, wi)
	}
	return o.applyChange(ctx, wi)
}

// applyChange applies the layers of a change under the approval of its approvers, merges its
// pull request, and then verifies the environment.
func (o *Orchestrator) applyChange(ctx context.Context, wi WorkItem) (WorkItem, error) {
	approvers, err := o.validApprovers(wi)
	if err != nil {
		return WorkItem{}, err
	}
	wi.MaintenanceWindow = ""
	if err := o.setState(&wi, StateApplying, "orchestrator", "apply started"); err != nil {
		return WorkItem{}, err
	}
	if err := o.applyLayers(ctx, &wi, approvers); err != nil {
		return o.layerFailed(ctx, wi, err)
	}
	if wi.PRID != 0 {
		if err := o.mergePull(wi, fmt.Sprintf("Pull request #%d merged after apply",
			wi.PRID)); err != nil {
			return wi, o.setState(&wi, StateFailed, "forge", err.Error())
		}
		if err := o.merged(ctx, wi, approvers); err != nil {
			return wi, o.setState(&wi, StateFailed, "orchestrator", err.Error())
		}
	}
	return o.verify(ctx, wi, approvers)
}

// applyLayers applies each layer of a work item in order and runs the step after each one.
// It stops at the first error.
func (o *Orchestrator) applyLayers(ctx context.Context, wi *WorkItem, approvers []string) error {
	for _, layer := range wi.Layers {
		err := o.applyLayer(ctx, wi, layer, approvers)
		if err == nil {
			err = o.afterLayer(ctx, *wi, layer)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// layerFailed handles the error of the apply of a layer. A plan that is stale or outside the
// create-only envelope sends the work item back to approval. Any other error fails it.
func (o *Orchestrator) layerFailed(ctx context.Context, wi WorkItem, err error) (WorkItem, error) {
	if errors.Is(err, jobspec.ErrStalePlan) || errors.Is(err, errOutsideEnvelope) {
		return o.backToApproval(ctx, wi, err)
	}
	stateErr := o.setState(&wi, StateFailed, failedBy(err), err.Error())
	if stateErr != nil {
		return WorkItem{}, stateErr
	}
	return wi, err
}

// merged records what the merged pull request of a work item changed: the packs of the
// environment, and the rules of drift.
func (o *Orchestrator) merged(ctx context.Context, wi WorkItem, approvers []string) error {
	if err := o.packsMerged(ctx, wi); err != nil {
		return err
	}
	return o.rulesMerged(wi, approvers)
}

// mergePull merges the pull request of a work item at the commit that was planned, and
// records the merge with the summary.
func (o *Orchestrator) mergePull(wi WorkItem, summary string) error {
	merged, err := o.Forge.MergePull(wi.PRID, wi.Commit, "clanker-orchestrator", o.now())
	if err != nil {
		return err
	}
	o.emit(audit.Event{Type: "pr.merged", Actor: "orchestrator", Env: wi.Env,
		WorkItem: wi.ID, Summary: summary,
		Data: map[string]any{"pr": wi.PRID, "merge_commit": merged, "commit": wi.Commit}})
	return nil
}

// backToApproval handles a plan that no longer matches what was approved. The old approvals
// do not cover the new plan hash, so the work item waits for approval again.
func (o *Orchestrator) backToApproval(ctx context.Context, wi WorkItem,
	cause error) (WorkItem, error) {
	o.emit(audit.Event{Type: "apply.refused", Actor: "runner", Env: wi.Env, WorkItem: wi.ID,
		Summary: "Apply refused: " + cause.Error(),
		Data:    map[string]any{"reason": cause.Error()}})
	if err := o.setState(&wi, StatePlanned, "orchestrator", cause.Error()); err != nil {
		return WorkItem{}, err
	}
	if wi.PRID != 0 {
		// Main moved under this change. Plan the branch together with what merged since, so
		// that the new plan does not undo another approved change.
		pr, err := o.Forge.SyncPull(wi.PRID)
		if err != nil {
			return wi, o.setState(&wi, StateChangesRequested, "forge",
				o.pullConflictReason(wi.PRID, err))
		}
		if pr.HeadCommit != wi.Commit {
			o.emit(audit.Event{Type: "pr.updated", Actor: "orchestrator", Env: wi.Env,
				WorkItem: wi.ID, Summary: fmt.Sprintf("Pull request #%d updated with main", pr.ID),
				Data: map[string]any{"pr": pr.ID, "commit": pr.HeadCommit}})
		}
		wi.Commit, wi.BaseCommit = pr.HeadCommit, pr.BaseCommit
	}
	for _, layer := range wi.Layers {
		if !o.canPlan(wi.Env, layer) {
			continue
		}
		if _, err := o.planAccepted(ctx, wi, layer); err != nil {
			return wi, o.setState(&wi, StateFailed, failedBy(err), err.Error())
		}
	}
	return o.requestApproval(ctx, wi, true)
}

func (o *Orchestrator) currentPlan(wi WorkItem, layer string) (Plan, bool, error) {
	plans, err := o.Plans(wi.ID, false)
	if err != nil {
		return Plan{}, false, err
	}
	for _, p := range plans {
		if p.Layer == layer && p.Commit == wi.Commit {
			return p, true, nil
		}
	}
	return Plan{}, false, nil
}

// applyLayer applies one layer under a grant. A layer without a saved plan was deferred at
// approval time: it is planned now and must only create resources. A plan that the plan
// guard refused fails the work item, also when it changes nothing.
func (o *Orchestrator) applyLayer(ctx context.Context, wi *WorkItem, layer string,
	approvers []string) error {
	plan, found, err := o.currentPlan(*wi, layer)
	if err != nil {
		return err
	}
	if !found {
		plan, err = o.planLayer(ctx, *wi, layer)
		if err != nil {
			return err
		}
	}
	if err := refusal(plan); err != nil {
		return err
	}
	if !found {
		if !plan.Policy.CreateOnly {
			return fmt.Errorf("%w: layer %s", errOutsideEnvelope, layer)
		}
		o.emit(audit.Event{Type: "plan.within_envelope", Actor: "policy", Env: wi.Env,
			Layer: layer, WorkItem: wi.ID,
			Summary: fmt.Sprintf("Plan of %s only creates resources; the approval covers it",
				layer),
			Data: map[string]any{"plan_sha256": plan.SHA256}})
	}
	if !plan.Facts.HasChanges() {
		return nil
	}
	return o.applyPlan(ctx, *wi, plan, approvers)
}

// applyPlan applies one saved plan under a new grant. It is the one way to an apply, so it
// refuses a plan that the plan guard refused.
func (o *Orchestrator) applyPlan(ctx context.Context, wi WorkItem, plan Plan,
	approvers []string) error {
	if err := refusal(plan); err != nil {
		return err
	}
	if err := o.needsRunner(wi.Env); err != nil {
		return err
	}
	layer := plan.Layer
	author, err := o.grantRequester(wi)
	if err != nil {
		return err
	}
	grant, err := o.Broker.Issue(broker.Request{WorkItem: wi.ID, Env: wi.Env, Layer: layer,
		Kind: broker.KindApply, Commit: wi.Commit, PlanSHA256: plan.SHA256, Tier: wi.Tier,
		Approvers: approvers, Requester: author, Duration: o.Envs[wi.Env].ApplyWindow()})
	if err != nil {
		return err
	}
	o.emit(audit.Event{Type: "grant.issued", Actor: "broker", Env: wi.Env, Layer: layer,
		WorkItem: wi.ID,
		Summary: fmt.Sprintf("Grant %s: %s may apply %s until %s", grant.ID, grant.Identity,
			layer, grant.Expires),
		Data: map[string]any{"grant": grant.ID, "identity": grant.Identity, "kind": grant.Kind,
			"commit": grant.Commit, "plan_sha256": grant.PlanSHA256, "tier": grant.Tier,
			"approvers": grant.Approvers, "not_before": grant.NotBefore,
			"expires": grant.Expires}})
	job, logFile, err := o.startJob(wi, layer, "apply", grant.ID)
	if err != nil {
		return err
	}
	applyErr := o.runApply(ctx, wi, plan, grant, startedJob{row: &job, log: logFile})
	denials := o.denials(ctx, job, logFile, applyErr)
	o.endJob(job, logFile, applyErr)
	if layer == AppLayer {
		o.recordLicenceStatus(wi, job.ID)
	}
	o.awaitTrail(wi, layer, grant.ID, job)
	outcome := "used"
	if applyErr != nil {
		outcome = "revoked"
	}
	if err := o.Broker.Revoke(ctx, grant, outcome); err != nil {
		o.emit(audit.Event{Type: "grant.revoke_failed", Actor: "broker", Env: wi.Env,
			Layer: layer, WorkItem: wi.ID, Summary: err.Error()})
	} else {
		o.emit(audit.Event{Type: "grant.revoked", Actor: "broker", Env: wi.Env, Layer: layer,
			WorkItem: wi.ID, Summary: fmt.Sprintf("Grant %s ended; the credential is gone",
				grant.ID), Data: map[string]any{"grant": grant.ID, "outcome": outcome}})
	}
	eventType, summary := "apply.succeeded", fmt.Sprintf("Applied %s", layer)
	data := map[string]any{"job": job.ID, "grant": grant.ID, "plan_sha256": plan.SHA256,
		"commit": wi.Commit, "tool_digest": job.ToolDigest}
	if applyErr != nil {
		eventType, summary = "apply.failed", fmt.Sprintf("Apply of %s failed", layer)
		data["error"] = applyErr.Error()
	}
	if len(denials) > 0 {
		data["denials"] = denials
	}
	o.emit(audit.Event{Type: eventType, Actor: "runner", Env: wi.Env, Layer: layer,
		WorkItem: wi.ID, Summary: summary, Data: data})
	return applyErr
}

// startedJob is the row of a job that started and the log that the job writes to.
type startedJob struct {
	row *Job
	log *jobLog
}

// runApply exchanges the grant for a credential, runs the apply job of a saved plan, and
// stores the outputs of its layer.
func (o *Orchestrator) runApply(ctx context.Context, wi WorkItem, plan Plan, grant broker.Grant,
	job startedJob) error {
	logFile := job.log
	spec, err := o.layerJob(wi, jobspec.KindApply, plan.Layer)
	if err != nil {
		return err
	}
	planFile, err := o.planFile(plan.ID)
	if err != nil {
		return err
	}
	// The broker compares the hash of the stored plan with the grant. The runner gets
	// these same bytes and compares them again before it applies.
	cred, err := o.Broker.Exchange(ctx, grant, broker.Presentation{Commit: wi.Commit,
		PlanSHA256: jobspec.SHA256(planFile)})
	if err != nil {
		return fmt.Errorf("the broker refused the grant: %w", err)
	}
	fmt.Fprintf(logFile, "grant %s accepted: %s\n", grant.ID, cred.Mechanism)
	o.emit(audit.Event{Type: "apply.started", Actor: "runner", Env: wi.Env, Layer: plan.Layer,
		WorkItem: wi.ID, Summary: fmt.Sprintf("Apply of %s started", plan.Layer),
		Data: map[string]any{"grant": grant.ID, "credential": cred.Mechanism,
			"plan_sha256": plan.SHA256}})
	cred.Into(&spec.Spec)
	spec.Log = logFile
	spec.Plan, spec.PlanSHA256 = planFile, grant.PlanSHA256
	result, err := o.run(ctx, job.row, spec)
	if err != nil {
		return err
	}
	return store.SetLayerOutputs(o.DB, wi.Env, plan.Layer, result.Outputs, o.now())
}
