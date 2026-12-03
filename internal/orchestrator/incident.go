package orchestrator

import (
	"fmt"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/runbook"
)

// KindIncident is the kind of the work item of an incident.
const KindIncident = "incident"

// IncidentRoles are the roles that may act on an incident that needs a human.
var IncidentRoles = []string{"approver", "admin"}

// WaitsForDecision reports whether a work item in this state waits for a decision of a
// person: a change that waits for approval, or an incident that needs a human.
func WaitsForDecision(state string) bool {
	return state == StateAwaitingApproval || state == StateNeedsHuman
}

// CheckIncident says whether a person can act on the incident now: resolve it, run a
// routine runbook for it, open a debug session for it or ask the Author to propose a
// change. Only an incident in NeedsHuman takes these actions.
func CheckIncident(wi WorkItem) ActionCheck {
	if wi.Kind != KindIncident {
		return cannot(ErrInvalid, "", "%s is a work item of kind %s, not an incident", wi.ID,
			wi.Kind)
	}
	if wi.State != StateNeedsHuman {
		return cannot(ErrConflict, "", "%s is in state %s. Only an incident that needs a human "+
			"takes this action", wi.ID, wi.State)
	}
	return possible
}

// incidentFor returns the incident when the person may act on it now. A refusal wraps
// ErrForbidden, ErrInvalid or ErrConflict and says why.
func (o *Orchestrator) incidentFor(id string, actor User) (WorkItem, error) {
	if !slices.Contains(IncidentRoles, actor.Role) {
		return WorkItem{}, fmt.Errorf("%w: %s has role %s; an incident needs an approver or "+
			"an admin", ErrForbidden, actor.Name, actor.Role)
	}
	wi, err := o.Get(id)
	if err != nil {
		return WorkItem{}, err
	}
	if check := CheckIncident(wi); !check.Possible {
		return WorkItem{}, fmt.Errorf("%w: %s", check.cause, check.Reason)
	}
	return wi, nil
}

// ResolveIncident ends an incident that needs a human as Done. The note of the person says
// why, for example "transient during a deployment", and it is the reason of the change of
// state. It records incident.resolved.
func (o *Orchestrator) ResolveIncident(id string, actor User, note string) (WorkItem, error) {
	note = strings.TrimSpace(note)
	if note == "" {
		return WorkItem{}, fmt.Errorf("%w: a note is required: say why the incident is "+
			"resolved, for example \"transient during a deployment\"", ErrInvalid)
	}
	o.startMu.Lock()
	defer o.startMu.Unlock()
	wi, err := o.incidentFor(id, actor)
	if err != nil {
		return WorkItem{}, err
	}
	o.emit(audit.Event{Type: "incident.resolved", Actor: actor.Name, Env: wi.Env,
		WorkItem: wi.ID, Summary: fmt.Sprintf("Incident resolved by %s: %s", actor.Display, note),
		Data: map[string]any{"note": note}})
	return wi, o.setState(&wi, StateDone, actor.Name, note)
}

// CheckIncidentRunbook checks a request to run a routine runbook for an incident that needs a
// human, as a run from the Runbooks page is checked: the runbook must exist, a standing
// approval must cover it, and the parameters must be its inputs with permitted values. It
// changes nothing and returns the incident. The caller then runs the runbook with
// RunRunbook and the incident in RunbookRequest.Incident.
func (o *Orchestrator) CheckIncidentRunbook(id string, actor User, name string,
	params map[string]string) (WorkItem, error) {
	wi, err := o.incidentFor(id, actor)
	if err != nil {
		return WorkItem{}, err
	}
	packName := o.IncidentPack(wi)
	if _, err := o.CheckRunbook(packName, name, params); err != nil {
		return WorkItem{}, err
	}
	approver, err := o.StandingApprover(packName, name)
	if err != nil {
		return WorkItem{}, err
	}
	if approver == "" {
		return WorkItem{}, fmt.Errorf("%w: runbook %s/%s has no standing approval: an approver "+
			"must sign one first on the Runbooks page", ErrConflict, packName, name)
	}
	return wi, nil
}

// IncidentPack returns the pack of an incident: the pack whose health opened it. An incident
// from before several packs names none, and was of the first pack of the core.
func (o *Orchestrator) IncidentPack(incident WorkItem) string {
	if len(incident.Packs) > 0 {
		return incident.Packs[0]
	}
	return o.App.Name
}

// IncidentRunbookRequest is the run of a runbook of the pack of an incident: it runs on the
// environment of the incident and names the incident.
func (o *Orchestrator) IncidentRunbookRequest(incident WorkItem, actor User, name string,
	params map[string]string) RunbookRequest {
	return RunbookRequest{Env: incident.Env, Pack: o.IncidentPack(incident), Name: name,
		Params: params, Actor: actor.Name,
		Trigger: fmt.Sprintf("For incident %s, by %s", incident.ID, actor.Display),
		Title:   fmt.Sprintf("Runbook %s for %s", name, incident.ID), Incident: incident.ID}
}

// OpenIncidentDebugSession creates the work item of a read-only debug session for an
// incident that needs a human, and records incident.debug_session_opened on the incident.
// The caller runs the session with DebugSession, as for any debug session. The incident
// stays in NeedsHuman.
func (o *Orchestrator) OpenIncidentDebugSession(id string, actor User) (WorkItem, error) {
	o.startMu.Lock()
	defer o.startMu.Unlock()
	incident, err := o.incidentFor(id, actor)
	if err != nil {
		return WorkItem{}, err
	}
	session, err := o.Create(NewWorkItem{Title: "Debug session: why " + incident.ID +
		" needs a human", Kind: KindDebugSession, Env: incident.Env,
		Trigger: fmt.Sprintf("For incident %s, by %s", incident.ID, actor.Display),
		Actor:   actor.Name})
	if err != nil {
		return WorkItem{}, err
	}
	o.emit(audit.Event{Type: "incident.debug_session_opened", Actor: actor.Name,
		Env: incident.Env, WorkItem: incident.ID,
		Summary: fmt.Sprintf("%s opened debug session %s", actor.Display, session.ID),
		Data:    map[string]any{"session": session.ID}})
	return session, nil
}

// RequestIncidentChange records that a person asks the Author to propose a change for an
// incident that needs a human, with an optional note on what should change. It returns
// the incident and the event incident.change_requested; the caller hands both to the
// Author. The incident stays in NeedsHuman.
func (o *Orchestrator) RequestIncidentChange(id string, actor User, note string) (WorkItem,
	audit.Event, error) {
	wi, err := o.incidentFor(id, actor)
	if err != nil {
		return WorkItem{}, audit.Event{}, err
	}
	note = strings.TrimSpace(note)
	summary := fmt.Sprintf("%s asked the Author to propose a change", actor.Display)
	if note != "" {
		summary += ": " + note
	}
	event := o.emit(audit.Event{Type: "incident.change_requested", Actor: actor.Name,
		Env: wi.Env, WorkItem: wi.ID, Summary: summary, Data: map[string]any{"note": note}})
	return wi, event, nil
}

// RoutineRunbooks returns the runbooks of a pack that can run for an incident of that pack
// now: tier T1, the tier of a routine runbook, with a standing approval that a person
// signed. Each runs on the environment of the incident.
func (o *Orchestrator) RoutineRunbooks(packName string) ([]runbook.Definition, error) {
	definitions, err := o.Runbooks()
	if err != nil {
		return nil, err
	}
	routine := []runbook.Definition{}
	for _, definition := range definitions {
		if definition.Pack != packName || definition.Tier != runbook.StandingTier {
			continue
		}
		approver, err := o.StandingApprover(definition.Pack, definition.Name)
		if err != nil {
			return nil, err
		}
		if approver != "" {
			routine = append(routine, definition)
		}
	}
	return routine, nil
}

// waitingReason says why an incident that ended Failed before a failed incident waited for a
// person now waits for one. It keeps the reason of the failure. found is false for a work
// item that is not a failed incident.
func (o *Orchestrator) waitingReason(wi WorkItem) (reason string, found bool, err error) {
	if wi.Kind != KindIncident || wi.State != StateFailed {
		return "", false, nil
	}
	events, err := o.Audit.Query(audit.Filter{WorkItem: wi.ID,
		Types: []string{"incident.escalated"}, Limit: 1})
	if err != nil {
		return "", false, err
	}
	if len(events) > 0 {
		return "the Investigator escalated this incident before the state Needs a human " +
			"existed; a person decides the next step", true, nil
	}
	outcome, err := o.Outcome(wi)
	if err != nil {
		return "", false, err
	}
	return fmt.Sprintf("this incident failed before a failed incident waited for a person "+
		"(%s); a person decides the next step", outcome.Reason), true, nil
}

// MoveFailedIncidents moves each incident that ended Failed, before an incident that the
// Investigator cannot end waited for a person, from Failed to NeedsHuman, so that it offers
// the actions of an incident that needs a human. The reason keeps the reason of the failure.
// It returns the incidents that it moved. Call it at start; a second call moves nothing.
func (o *Orchestrator) MoveFailedIncidents() ([]string, error) {
	items, err := o.List()
	if err != nil {
		return nil, err
	}
	moved := []string{}
	for _, wi := range items {
		reason, found, err := o.waitingReason(wi)
		if err != nil {
			return moved, err
		}
		if !found {
			continue
		}
		if err := o.setState(&wi, StateNeedsHuman, "orchestrator", reason); err != nil {
			return moved, err
		}
		moved = append(moved, wi.ID)
	}
	return moved, nil
}
