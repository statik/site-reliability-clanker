package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/drift"
)

// The actions on drift (docs/PLAN.md section 5.8). Keep this change and Delegate each open a
// work item with a pull request on the rules of drift of the environment. One taken on a
// drift check first rejects its reconciliation: its saved plan would undo the change.

// rulesAuthor is the author of the commits and the pull requests of the rules of drift.
const rulesAuthor = "clanker-drift"

// pendingWorkItem stands for the work item of a pull request in the rules while they are
// checked before the work item exists.
const pendingWorkItem = "WI-0000"

// DelegationRequest asks to hand keys or Secrets of an environment to another tool.
type DelegationRequest struct {
	Owner  string `json:"owner"`
	Reason string `json:"reason"`
	// Labels and Annotations are keys, or prefixes that end in "/*". Secrets are Secrets
	// <pack>/<pack>-inputs that the tool supplies in place of the platform.
	Labels      []string `json:"labels"`
	Annotations []string `json:"annotations"`
	Secrets     []string `json:"secrets"`
	// Drift is the drift check whose differences the delegation covers; it ends rejected.
	// Empty: the delegation is made ahead, such as for a Secret before the tool writes it.
	Drift string `json:"drift"`
}

// ruleChanger returns the user who changes the rules of drift: an approver or an admin.
func (o *Orchestrator) ruleChanger(actor string) (User, error) {
	user, err := o.GetUser(actor)
	if err != nil {
		return User{}, fmt.Errorf("%w: %v", ErrForbidden, err)
	}
	if user.Role != "approver" && user.Role != "admin" {
		return User{}, fmt.Errorf("%w: %s has role %s; only an approver or an admin keeps "+
			"or delegates drift", ErrForbidden, user.Name, user.Role)
	}
	return user, nil
}

// driftCheck returns a drift check of the environment that waits for a decision, with its
// report.
func (o *Orchestrator) driftCheck(env, id string) (WorkItem, drift.Report, error) {
	wi, err := o.Get(id)
	if err != nil {
		return WorkItem{}, drift.Report{}, err
	}
	if wi.Kind != KindDrift || wi.Env != env {
		return WorkItem{}, drift.Report{}, fmt.Errorf("%w: %s is not a drift check of %s",
			ErrInvalid, id, env)
	}
	if wi.State != StateAwaitingApproval {
		return WorkItem{}, drift.Report{}, fmt.Errorf("%w: %s is in state %s; only a drift "+
			"check that waits for a decision can be kept or delegated", ErrConflict, id,
			wi.State)
	}
	report, found, err := o.DriftReport(id)
	if err == nil && !found {
		err = fmt.Errorf("%w: %s has no drift report", ErrConflict, id)
	}
	return wi, report, err
}

// KeepDrift opens the work item that keeps differences of a drift check in the code: a pull
// request adds the labels and annotations to the list keep of the rules of drift, which
// 40-platform merges into the namespace. The drift check ends rejected. Only a difference
// that the report marks keepable can be kept.
func (o *Orchestrator) KeepDrift(ctx context.Context, env, driftID, actor, reason string,
	ids []string) (WorkItem, error) {
	user, err := o.ruleChanger(actor)
	if err != nil {
		return WorkItem{}, err
	}
	check, report, err := o.driftCheck(env, driftID)
	if err != nil {
		return WorkItem{}, err
	}
	kept, err := keptEntries(report, ids, drift.Record{Reason: strings.TrimSpace(reason),
		RequestedBy: user.Name, WorkItem: pendingWorkItem})
	if err != nil {
		return WorkItem{}, err
	}
	rules, err := o.keptRules(env, kept)
	if err != nil {
		return WorkItem{}, err
	}
	title := "Keep the drift of " + strings.Join(keptNamespaces(kept), ", ")
	wi, err := o.replaceCheck(ctx, check, user, NewWorkItem{Title: title,
		Kind: KindDriftKeep, Env: env, Layers: RulesLayers, Actor: user.Name,
		Trigger: fmt.Sprintf("%s chose Keep this change on %s: %s", user.Display, driftID,
			reason)})
	if err != nil {
		return WorkItem{}, err
	}
	for i := range kept {
		rules.Keep[len(rules.Keep)-len(kept)+i].WorkItem = wi.ID
	}
	body := fmt.Sprintf("Keeps in the code what %s found in %s: %s. The platform module "+
		"merges these labels and annotations into the namespaces, so the next drift check "+
		"finds no difference. Reason: %s", driftID, env, keptText(kept), reason)
	return o.openRulesPull(ctx, wi, rules, body)
}

// keptRules returns the rules of drift on main with the kept entries added at the end. A
// key that the code keeps with another value gets the value of the environment.
func (o *Orchestrator) keptRules(env string, kept []drift.Kept) (drift.Rules, error) {
	rules, err := o.editableRules(env)
	if err != nil {
		return drift.Rules{}, err
	}
	for _, k := range kept {
		for key := range k.Labels {
			rules.Unkeep(k.Namespace, drift.FieldLabel, key)
		}
		for key := range k.Annotations {
			rules.Unkeep(k.Namespace, drift.FieldAnnotation, key)
		}
	}
	rules.Keep = append(rules.Keep, kept...)
	if err := rules.Validate(); err != nil {
		return drift.Rules{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return rules, nil
}

// keptEntries returns the entries of the list keep for the differences of a report, one
// for each namespace.
func keptEntries(report drift.Report, ids []string, rec drift.Record) ([]drift.Kept, error) {
	if rec.Reason == "" {
		return nil, fmt.Errorf("%w: give the reason to keep the change", ErrInvalid)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("%w: choose at least one difference to keep", ErrInvalid)
	}
	kept := []drift.Kept{}
	for _, id := range ids {
		at := slices.IndexFunc(report.Unexpected, func(d drift.Difference) bool {
			return d.ID == id
		})
		if at < 0 {
			return nil, fmt.Errorf("%w: the drift report has no difference %q", ErrInvalid, id)
		}
		d := report.Unexpected[at]
		if !d.Keepable {
			return nil, fmt.Errorf("%w: the core cannot write the difference %s (%s %s of %s "+
				"%s) into the code; change the code in a pull request", ErrInvalid, id, d.Field,
				d.Key, d.Kind, d.Name)
		}
		entry := slices.IndexFunc(kept, func(k drift.Kept) bool { return k.Namespace == d.Name })
		if entry < 0 {
			kept = append(kept, drift.Kept{Namespace: d.Name, Record: rec})
			entry = len(kept) - 1
		}
		kept[entry].Set(d.Field, d.Key, d.Environment)
	}
	return kept, nil
}

func keptNamespaces(kept []drift.Kept) []string {
	names := []string{}
	for _, k := range kept {
		names = append(names, "namespace "+k.Namespace)
	}
	return names
}

func keptText(kept []drift.Kept) string {
	parts := []string{}
	for _, k := range kept {
		for key, value := range k.Labels {
			parts = append(parts, fmt.Sprintf("label %s=%s on namespace %s", key, value,
				k.Namespace))
		}
		for key := range k.Annotations {
			parts = append(parts, fmt.Sprintf("annotation %s on namespace %s", key,
				k.Namespace))
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, "; ")
}

// Delegate opens the work item that hands keys or Secrets of an environment to another
// tool: a pull request adds a delegation to the rules of drift. The tier of its work item is
// T3 at least. With a drift check, the check ends rejected.
func (o *Orchestrator) Delegate(ctx context.Context, env, actor string,
	req DelegationRequest) (WorkItem, error) {
	user, err := o.ruleChanger(actor)
	if err != nil {
		return WorkItem{}, err
	}
	if err := o.checkDelegatedSecrets(req.Secrets); err != nil {
		return WorkItem{}, err
	}
	rules, err := o.editableRules(env)
	if err != nil {
		return WorkItem{}, err
	}
	rules.Delegate = append(rules.Delegate, drift.Delegation{Owner: req.Owner,
		Labels: req.Labels, Annotations: req.Annotations, Secrets: req.Secrets,
		Record: drift.Record{Reason: strings.TrimSpace(req.Reason), RequestedBy: user.Name,
			WorkItem: pendingWorkItem}})
	if err := rules.Validate(); err != nil {
		return WorkItem{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	n := NewWorkItem{Title: "Delegate to " + req.Owner + ": " + delegationText(req),
		Kind: KindDriftDelegate, Env: env, Layers: RulesLayers, Actor: user.Name,
		Trigger: fmt.Sprintf("%s delegated to %s: %s", user.Display, req.Owner, req.Reason)}
	wi, err := o.startDelegation(ctx, req.Drift, user, n)
	if err != nil {
		return WorkItem{}, err
	}
	rules.Delegate[len(rules.Delegate)-1].WorkItem = wi.ID
	body := fmt.Sprintf("Hands %s of %s to %s. The Kubernetes provider of 30-data and "+
		"40-platform ignores these keys, and the platform does not make these Secrets; the "+
		"drift report lists them as owned by %s. Reason: %s", delegationText(req), env,
		req.Owner, req.Owner, req.Reason)
	return o.openRulesPull(ctx, wi, rules, body)
}

// startDelegation creates the work item of a delegation. With a drift check, it replaces
// the reconciliation of that check.
func (o *Orchestrator) startDelegation(ctx context.Context, driftID string, user User,
	n NewWorkItem) (WorkItem, error) {
	if driftID == "" {
		return o.StartWork(n)
	}
	check, _, err := o.driftCheck(n.Env, driftID)
	if err != nil {
		return WorkItem{}, err
	}
	return o.replaceCheck(ctx, check, user, n)
}

// checkDelegatedSecrets refuses the Secret of the inputs of a host pack: its inputs are
// parameters of its host, not a Secret.
func (o *Orchestrator) checkDelegatedSecrets(secrets []string) error {
	for _, secret := range secrets {
		name, _, _ := strings.Cut(secret, "/")
		if entry, found := o.Catalog[name]; found && entry.Pack.IsHost() {
			return fmt.Errorf("%w: %s runs on a machine of its own, and its inputs are "+
				"parameters of the machine, not the Secret %s", ErrInvalid, name, secret)
		}
	}
	return nil
}

func delegationText(req DelegationRequest) string {
	parts := []string{}
	for _, key := range req.Labels {
		parts = append(parts, "label "+key)
	}
	for _, key := range req.Annotations {
		parts = append(parts, "annotation "+key)
	}
	for _, secret := range req.Secrets {
		parts = append(parts, "Secret "+secret)
	}
	return strings.Join(parts, ", ")
}

// RemoveDelegation opens the work item that takes back what a delegation hands to another
// tool: a pull request removes it from the rules of drift. The work item that added the
// delegation names it. The tier of the new work item is T3 at least.
func (o *Orchestrator) RemoveDelegation(ctx context.Context, env, actor, workItem,
	reason string) (WorkItem, error) {
	user, err := o.ruleChanger(actor)
	if err != nil {
		return WorkItem{}, err
	}
	if strings.TrimSpace(reason) == "" {
		return WorkItem{}, fmt.Errorf("%w: give the reason to remove the delegation",
			ErrInvalid)
	}
	rules, err := o.editableRules(env)
	if err != nil {
		return WorkItem{}, err
	}
	at := slices.IndexFunc(rules.Delegate, func(d drift.Delegation) bool {
		return d.WorkItem == workItem
	})
	if at < 0 {
		return WorkItem{}, fmt.Errorf("%w: %s has no delegation of work item %s", ErrInvalid,
			env, workItem)
	}
	removed := rules.Delegate[at]
	rules.Delegate = slices.Delete(rules.Delegate, at, at+1)
	wi, err := o.StartWork(NewWorkItem{Title: "Remove the delegation to " + removed.Owner,
		Kind: KindDriftDelegate, Env: env, Layers: RulesLayers, Actor: user.Name,
		Trigger: fmt.Sprintf("%s removed the delegation of %s to %s: %s", user.Display,
			workItem, removed.Owner, reason)})
	if err != nil {
		return WorkItem{}, err
	}
	body := fmt.Sprintf("Removes the delegation to %s that %s added. The platform manages "+
		"those keys and Secrets again: the plan shows what it changes back. Reason: %s",
		removed.Owner, workItem, reason)
	return o.openRulesPull(ctx, wi, rules, body)
}

// replaceCheck creates the work item that replaces the reconciliation of a drift check, and
// rejects the check with a note that names it. No other open work item may change the
// layers of the new one.
func (o *Orchestrator) replaceCheck(ctx context.Context, check WorkItem, user User,
	n NewWorkItem) (WorkItem, error) {
	o.startMu.Lock()
	items, err := o.List()
	if err != nil {
		o.startMu.Unlock()
		return WorkItem{}, err
	}
	others := slices.DeleteFunc(items, func(wi WorkItem) bool { return wi.ID == check.ID })
	if other, layer, found := OpenWorkIn(others, n.Env, n.Layers); found {
		o.startMu.Unlock()
		return WorkItem{}, fmt.Errorf("%w: %s", ErrConflict, busy(other, layer))
	}
	wi, err := o.Create(n)
	o.startMu.Unlock()
	if err != nil {
		return WorkItem{}, err
	}
	comment := fmt.Sprintf("%s replaces the reconciliation: %s", wi.ID, wi.Title)
	if _, err := o.Decide(ctx, check.ID, Decision{User: user.Name, Decision: "reject",
		Comment: comment}); err != nil {
		return wi, o.fail(&wi, "orchestrator", fmt.Errorf("reject %s: %w", check.ID, err))
	}
	return wi, nil
}

// openRulesPull commits the rules of drift of the work item on a new branch and opens its
// pull request.
func (o *Orchestrator) openRulesPull(ctx context.Context, wi WorkItem, rules drift.Rules,
	body string) (WorkItem, error) {
	text, err := rules.Encode()
	if err != nil {
		return wi, o.fail(&wi, "orchestrator", err)
	}
	branch := fmt.Sprintf("%s/%s", wi.Kind, strings.ToLower(wi.ID))
	return o.openPull(ctx, wi, change{branch: branch, author: rulesAuthor, body: body,
		files: map[string]string{drift.Path(wi.Env): string(text)}})
}
