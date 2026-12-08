package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/detect"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/runbook"
	"github.com/statik/site-reliability-clanker/internal/scrub"
	"github.com/statik/site-reliability-clanker/internal/store"
)

type diagnosis struct {
	Diagnosis       string `json:"diagnosis"`
	Evidence        string `json:"evidence"`
	ProposedRunbook string `json:"proposed_runbook"`
	Component       string `json:"component"`
	WriteUp         string `json:"write_up"`
}

func (a *Agent) diagnose(ctx context.Context, wi orchestrator.WorkItem, f detect.Finding,
	transcript string) (diagnosis, string, error) {
	history, err := a.recentChanges(wi.Env)
	if err != nil {
		return diagnosis{}, "", err
	}
	evidence := map[string]any{"alert": f, "change_history": strings.Split(history, "\n"),
		"debug_session": scrub.Cut(transcript, 14000)}
	denials, err := a.recentDenials(wi.Env)
	if err != nil {
		return diagnosis{}, "", err
	}
	// Only a failed change on a cloud has denials; the input of the other runs stays the same.
	if len(denials) > 0 {
		evidence["cloud_access_denials"] = denials
	}
	resp, err := a.complete(ctx, RoleInvestigator, wi.ID, Request{
		ReplayKey: "investigate_incident",
		Messages: []ChatMessage{
			{Role: "system", Content: a.App.Render(investigatorSystem)},
			dataMessage("", evidence),
		}})
	if errors.Is(err, ErrNoRecording) {
		return a.templateDiagnosis(), "template", nil
	}
	if err != nil {
		return diagnosis{}, "", err
	}
	var d diagnosis
	content, err := firstObject(resp.Message.Content)
	if err == nil {
		err = json.Unmarshal([]byte(content), &d)
	}
	if err != nil {
		return diagnosis{}, "", fmt.Errorf("the investigator did not return the JSON object: %w",
			err)
	}
	return d, resp.Model, nil
}

// templateDiagnosis is the diagnosis when no model gives one. It proposes the mitigation
// that the pack names for that case. A pack with none proposes nothing, and the incident
// goes to a person.
func (a *Agent) templateDiagnosis() diagnosis {
	d := diagnosis{Diagnosis: "No model diagnosis is available in replay mode.",
		Evidence: "See the recorded debug session.", ProposedRunbook: "none"}
	if incident := a.App.Incident; incident != nil {
		d.ProposedRunbook, d.Component = incident.Runbook, incident.Component
	}
	return d
}

// isFinishedChange reports whether a work item is a change of the environment that is not an
// incident and has a tier above T0.
func isFinishedChange(wi orchestrator.WorkItem, env string) bool {
	return wi.Env == env && wi.Kind != orchestrator.KindIncident && wi.Tier != "" &&
		wi.Tier != "T0"
}

// recentChanges lists the last finished changes of an environment with their age, so the
// Investigator can tell a fresh release from one that ran for weeks.
func (a *Agent) recentChanges(env string) (string, error) {
	items, err := a.Orch.List()
	if err != nil {
		return "", err
	}
	var lines []string
	for _, wi := range items {
		if !isFinishedChange(wi, env) {
			continue
		}
		age := a.Clock.Now().Sub(store.ParseTime(wi.UpdatedAt)).Round(time.Minute)
		lines = append(lines, fmt.Sprintf("%s %s: %s, %s ago", wi.ID, wi.Title, wi.State, age))
		if len(lines) == 8 {
			break
		}
	}
	if len(lines) == 0 {
		return "no change is on record", nil
	}
	return strings.Join(lines, "\n"), nil
}

// The Investigator gets the reasons of at most maxDenials access denials of the last
// denialWindow.
const (
	maxDenials   = 3
	denialWindow = 14 * 24 * time.Hour
)

// recentDenials returns the reasons why the cloud denied access to the last failed plans and
// applies of an environment, newest first, each after the work item, the failed job and its
// age.
func (a *Agent) recentDenials(env string) ([]string, error) {
	now := a.Clock.Now()
	events, err := a.Audit.Query(audit.Filter{Env: env, Types: []string{"plan.failed",
		"apply.failed"}, From: store.FormatTime(now.Add(-denialWindow)), Descending: true,
		Limit: 20})
	if err != nil {
		return nil, err
	}
	reasons := []string{}
	for _, event := range events {
		age := now.Sub(store.ParseTime(event.TS)).Round(time.Minute)
		listed, _ := event.Data["denials"].([]any)
		for _, reason := range listed {
			if text, ok := reason.(string); ok && len(reasons) < maxDenials {
				reasons = append(reasons, fmt.Sprintf("%s %s, %s ago: %s", event.WorkItem,
					event.Summary, age, text))
			}
		}
	}
	return reasons, nil
}

// mitigationParams are the parameters of the runbook that the Investigator proposes.
func mitigationParams(d diagnosis) map[string]string {
	return map[string]string{runbook.MitigationInput: d.Component}
}

// checkMitigation checks the proposal of the Investigator against the definition of the
// runbook in the runbooks repository. The model proposes; the definition decides: the
// runbook must exist, it must be marked as a mitigation for an incident, and the
// component must be one of the values of its input. It returns the definition.
func (a *Agent) checkMitigation(d diagnosis) (runbook.Definition, error) {
	definition, err := a.Orch.CheckRunbook(a.App.Name, d.ProposedRunbook, mitigationParams(d))
	if err != nil {
		return runbook.Definition{}, err
	}
	if !definition.IncidentMitigation {
		return runbook.Definition{}, fmt.Errorf("%w: runbook %s is not a mitigation for an "+
			"incident", orchestrator.ErrInvalid, definition.Name)
	}
	return definition, nil
}

// mitigationTitle is the title of the work item of a mitigation: what the runbook does, on
// which component, and for which incident.
func mitigationTitle(definition runbook.Definition, d diagnosis, incident string) string {
	return fmt.Sprintf("%s (%s) to mitigate %s", definition.Title, d.Component, incident)
}

func (a *Agent) recovered(ctx context.Context, env string) (bool, string) {
	deadline := time.Now().Add(90 * time.Second)
	for {
		sample, err := a.Monitor.Probe(ctx, env, 20)
		if err == nil && sample.Total > 0 && sample.OK == sample.Total {
			if recErr := a.Monitor.Record(sample); recErr != nil {
				return false, recErr.Error()
			}
			return true, fmt.Sprintf("%d of %d %s requests succeed", sample.OK,
				sample.Total, a.App.PrimaryCheck().Name)
		}
		if time.Now().After(deadline) {
			return false, "the error rate did not return to zero in 90 s"
		}
		time.Sleep(5 * time.Second)
	}
}

// openIncident creates the work item of an incident and links the finding to it.
func (a *Agent) openIncident(f detect.Finding) (orchestrator.WorkItem, error) {
	wi, err := a.Orch.Create(orchestrator.NewWorkItem{Title: "Incident: " + f.Title,
		Kind: orchestrator.KindIncident, Env: f.Env, Trigger: f.Title, Actor: "detector:health",
		Packs: []string{a.App.Name}})
	if err != nil {
		return orchestrator.WorkItem{}, err
	}
	a.emit(audit.Event{Type: "incident.opened", Actor: "detector:health", Env: f.Env,
		WorkItem: wi.ID, Summary: "Incident opened: " + f.Title, Data: f.Detail})
	if _, err := a.DB.Exec(`UPDATE findings SET work_item = $1, state = 'drafted'
		WHERE key = $2`, wi.ID, f.Key); err != nil {
		return orchestrator.WorkItem{}, fmt.Errorf("link incident finding to %s: %w", wi.ID, err)
	}
	return a.Orch.Transition(wi.ID, orchestrator.StateDrafting, RoleInvestigator,
		"investigating under a debug grant")
}

// escalate hands an incident that no routine runbook can mitigate to a person: the
// incident waits in NeedsHuman until a person resolves it.
func (a *Agent) escalate(wi orchestrator.WorkItem, f detect.Finding, d diagnosis,
	model string) error {
	a.emit(audit.Event{Type: "incident.escalated", Actor: RoleInvestigator, Env: f.Env,
		WorkItem: wi.ID, Summary: "Incident needs a human: " + d.Diagnosis,
		Data: map[string]any{"proposed_runbook": d.ProposedRunbook, "evidence": d.Evidence}})
	explanation := orchestrator.Explanation{Sentence: d.Diagnosis, Why: d.WriteUp,
		UserEffect: f.Title, IfDeferred: "Evidence: " + d.Evidence, Source: model,
		Rollback: "No routine mitigation applies. A human must decide the next step."}
	if err := a.Orch.SetExplanation(wi.ID, explanation); err != nil {
		return err
	}
	_, err := a.Orch.Transition(wi.ID, orchestrator.StateNeedsHuman, RoleInvestigator,
		fmt.Sprintf("no routine runbook mitigates it (the Investigator proposed %q on %q); "+
			"a person decides the next step", d.ProposedRunbook, d.Component))
	return err
}

// HandleIncident runs use case 17: alert, diagnosis under a debug grant, mitigation with a
// tier T1 runbook, and the write-up.
func (a *Agent) HandleIncident(ctx context.Context, f detect.Finding) error {
	opened := a.Clock.Now()
	wi, err := a.openIncident(f)
	if err != nil {
		return err
	}
	transcript, err := a.Orch.DebugSession(ctx, wi, RoleInvestigator, f.Title)
	if err != nil {
		return a.handOver(wi, f, attempt{tried: "a read-only debug session", cause: err})
	}
	d, model, err := a.diagnose(ctx, wi, f, transcript)
	if err != nil {
		return a.handOver(wi, f, attempt{tried: "a diagnosis of the debug session", cause: err})
	}
	a.emit(audit.Event{Type: "incident.diagnosed", Actor: RoleInvestigator, Env: f.Env,
		WorkItem: wi.ID, Summary: "Diagnosis: " + d.Diagnosis,
		Data: map[string]any{"evidence": d.Evidence, "proposed_runbook": d.ProposedRunbook,
			"component": d.Component, "model": model}})
	return a.mitigate(ctx, wi, f, incidentEnd{diagnosis: d, model: model, opened: opened})
}

// mitigate runs the mitigation that the diagnosis proposes and writes the incident up when
// the environment recovers. A mitigation that is not a routine runbook goes to a person, and
// so does one that fails or does not help, and each one of a model that may not act alone.
func (a *Agent) mitigate(ctx context.Context, wi orchestrator.WorkItem, f detect.Finding,
	end incidentEnd) error {
	d := end.diagnosis
	tried := attempt{tried: fmt.Sprintf("the mitigation runbook %s on %s", d.ProposedRunbook,
		d.Component), diagnosis: d, model: end.model}
	definition, err := a.checkMitigation(d)
	switch {
	case errors.Is(err, orchestrator.ErrInvalid):
		return a.escalate(wi, f, d, end.model)
	case err != nil:
		tried.cause = err
		return a.handOver(wi, f, tried)
	case !actsAlone(a.LLM.Mode()):
		return a.proposeMitigation(wi, f, end, definition)
	}
	mitigation, err := a.Orch.RunRunbook(ctx, orchestrator.RunbookRequest{Env: f.Env,
		Pack: a.App.Name, Name: d.ProposedRunbook, Params: mitigationParams(d),
		Actor: RoleInvestigator, Trigger: "Mitigation for " + wi.ID,
		Title: mitigationTitle(definition, d, wi.ID), Incident: wi.ID})
	if err == nil && mitigation.State != orchestrator.StateDone {
		err = a.runbookFailure(mitigation)
	}
	if mitigation.ID != "" {
		tried.tried += " (" + mitigation.ID + ")"
	}
	if err != nil {
		tried.cause = err
		return a.handOver(wi, f, tried)
	}
	end.runbook, end.mitigation, end.tried = definition.Name, mitigation.ID, tried
	return a.resolve(ctx, wi, f, end)
}

// actsAlone says whether the verdict of the models of a mode may start an action without a
// person: the mitigation of an incident under the standing approval of its runbook is the
// one such action. Gemini on Vertex AI may not: the owner gives it no approval power until
// the owner decides (#388).
func actsAlone(mode string) bool { return mode != ModeVertex }

// proposeMitigation hands an incident to a person with the routine runbook that the
// Investigator proposes, for a model that may not start it (actsAlone). The person starts
// the runbook on the incident page, under its standing approval, or decides another step.
func (a *Agent) proposeMitigation(wi orchestrator.WorkItem, f detect.Finding, end incidentEnd,
	definition runbook.Definition) error {
	d := end.diagnosis
	proposal := fmt.Sprintf("the routine runbook %s on %s", definition.Name, d.Component)
	a.emit(audit.Event{Type: "incident.escalated", Actor: RoleInvestigator, Env: f.Env,
		WorkItem: wi.ID, Summary: "Incident needs a human: the Investigator proposes " +
			proposal,
		Data: map[string]any{"proposed_runbook": definition.Name, "component": d.Component,
			"evidence": d.Evidence, "mode": a.LLM.Mode()}})
	explanation := orchestrator.Explanation{Sentence: d.Diagnosis, Why: d.WriteUp,
		UserEffect: f.Title, IfDeferred: "Evidence: " + d.Evidence, Source: end.model,
		Rollback: "The Investigator proposes " + proposal + ". Its model starts no action " +
			"without a person: start the runbook on this incident, or decide another step."}
	if err := a.Orch.SetExplanation(wi.ID, explanation); err != nil {
		return err
	}
	_, err := a.Orch.Transition(wi.ID, orchestrator.StateNeedsHuman, RoleInvestigator,
		fmt.Sprintf("the Investigator proposes %s; a model of the mode %s starts no action "+
			"without a person, so a person decides the next step", proposal, a.LLM.Mode()))
	return err
}

// incidentEnd is what the write-up of a mitigated incident needs.
type incidentEnd struct {
	diagnosis diagnosis
	model     string
	// runbook is the name of the runbook that ran, and mitigation is its work item.
	runbook    string
	mitigation string
	opened     time.Time
	// tried is the mitigation, for the hand-over to a person when it did not help.
	tried attempt
}

// resolve waits for the recovery after a mitigation and writes the incident up.
func (a *Agent) resolve(ctx context.Context, wi orchestrator.WorkItem, f detect.Finding,
	end incidentEnd) error {
	ok, check := a.recovered(ctx, f.Env)
	if !ok {
		end.tried.cause = errors.New(check)
		return a.handOver(wi, f, end.tried)
	}
	minutes := int(a.Clock.Now().Sub(end.opened).Minutes()) + 1
	// The debug session of this incident read the targets a moment ago.
	targets, err := a.Orch.PackTargets(f.Env, a.App.Name)
	if err != nil {
		return a.handOver(wi, f, attempt{tried: "the write-up after the recovery (" + check +
			")", cause: err, diagnosis: end.diagnosis, model: end.model})
	}
	explanation := orchestrator.Explanation{
		Sentence: end.diagnosis.Diagnosis,
		Why:      end.diagnosis.WriteUp,
		Downtime: fmt.Sprintf("About %d minutes of failed %s requests", minutes,
			a.App.PrimaryCheck().Name),
		UserEffect: f.Title,
		PreChecks: []string{"Debug session recorded: read-only, namespace " +
			targets.Namespace},
		Rollback: "The mitigation is the routine runbook " + end.runbook +
			"; no configuration changed",
		Verification: check,
		Backup:       "Not needed; no data changed",
		Duration:     fmt.Sprintf("%d minutes from alert to recovery", minutes),
		CostChange:   "None",
		IfDeferred:   "Mitigation: " + end.mitigation + ". Evidence: " + end.diagnosis.Evidence,
		Source:       end.model,
	}
	if err := a.Orch.SetExplanation(wi.ID, explanation); err != nil {
		return err
	}
	a.emit(audit.Event{Type: "incident.resolved", Actor: RoleInvestigator, Env: f.Env,
		WorkItem: wi.ID, Summary: "Incident resolved: " + check,
		Data: map[string]any{"mitigation": end.mitigation, "minutes": minutes}})
	_, err = a.Orch.Transition(wi.ID, orchestrator.StateDone, RoleInvestigator,
		"mitigated and verified")
	return err
}

// attempt is what the Investigator tried for an incident and why it did not help.
type attempt struct {
	// tried names the step, such as "the mitigation runbook restart-component on api".
	tried string
	cause error
	// diagnosis is the diagnosis when the step came after one, and model the model of it.
	diagnosis diagnosis
	model     string
}

// runbookFailure says why the work item of a mitigation runbook did not end Done.
func (a *Agent) runbookFailure(run orchestrator.WorkItem) error {
	outcome, err := a.Orch.Outcome(run)
	if err != nil {
		return err
	}
	return fmt.Errorf("%s ended %s: %s", run.ID, run.State, outcome.Reason)
}

// handOver hands an incident that the Investigator could not end to a person, as escalate
// does: it records incident.escalated with what it tried and why that did not help, and the
// incident waits in NeedsHuman. The incident page says both. The failure belongs to the
// incident, so the agent reports no error of its own.
func (a *Agent) handOver(wi orchestrator.WorkItem, f detect.Finding, step attempt) error {
	why := step.cause.Error()
	a.emit(audit.Event{Type: "incident.escalated", Actor: RoleInvestigator, Env: f.Env,
		WorkItem: wi.ID, Summary: fmt.Sprintf("Incident needs a human: tried %s; it did not "+
			"help: %s", step.tried, why),
		Data: map[string]any{"tried": step.tried, "reason": why}})
	sentence, source := step.diagnosis.Diagnosis, step.model
	if sentence == "" {
		sentence, source = fmt.Sprintf("The Investigator tried %s, and it did not help.",
			step.tried), "template"
	}
	explanation := orchestrator.Explanation{Sentence: sentence, Why: step.diagnosis.WriteUp,
		UserEffect: f.Title, Source: source,
		Rollback: "What the Investigator tried did not help. A human must decide the next step."}
	if step.diagnosis.Evidence != "" {
		explanation.IfDeferred = "Evidence: " + step.diagnosis.Evidence
	}
	if err := a.Orch.SetExplanation(wi.ID, explanation); err != nil {
		return err
	}
	_, err := a.Orch.Transition(wi.ID, orchestrator.StateNeedsHuman, RoleInvestigator,
		fmt.Sprintf("tried %s; it did not help: %s. A person decides the next step",
			step.tried, why))
	return err
}

// incidentChangeFinding is what the Author gets for an incident that a person handed to it:
// the alert, the diagnosis and the note of the person, under a key of its own, so that the
// change is a new work item of kind change and the finding of the incident stays linked to
// the incident.
func incidentChangeFinding(incident orchestrator.WorkItem, request audit.Event) detect.Finding {
	note, _ := request.Data["note"].(string)
	title := fmt.Sprintf("Change for incident %s: %s", incident.ID, incident.Trigger)
	if note != "" {
		title = fmt.Sprintf("Change for incident %s: %s", incident.ID, note)
	}
	return detect.Finding{Detector: "incident", Env: incident.Env,
		Key:   fmt.Sprintf("change-for-%s-%d", strings.ToLower(incident.ID), request.Seq),
		Title: title,
		Detail: map[string]any{"kind": "change", "incident": incident.ID,
			"alert": incident.Trigger, "diagnosis": incident.Explanation.Sentence,
			"evidence": incident.Explanation.IfDeferred, "request": note}}
}

// ProposeChange hands an incident that needs a human to the Author, after a person asked
// for it (the event incident.change_requested). The Author drafts a pull request, which
// becomes a work item that needs approval like every change. The incident records
// incident.change_proposed with that work item, or agent.failed with the reason when the
// Author opened no pull request. The incident stays in NeedsHuman either way.
func (a *Agent) ProposeChange(ctx context.Context, incident orchestrator.WorkItem,
	request audit.Event) error {
	change, err := a.Draft(ctx, incidentChangeFinding(incident, request))
	if change.ID == "" {
		if err == nil {
			err = errors.New("the Author returned no work item")
		}
		a.emit(audit.Event{Type: "agent.failed", Actor: RoleAuthor, Env: incident.Env,
			WorkItem: incident.ID, Summary: "The Author proposed no change: " + err.Error(),
			Data: map[string]any{"request": request.Seq, "error": err.Error()}})
		return err
	}
	a.emit(audit.Event{Type: "incident.change_proposed", Actor: RoleAuthor, Env: incident.Env,
		WorkItem: incident.ID, Summary: fmt.Sprintf("The Author proposed %s with pull "+
			"request #%d", change.ID, change.PRID),
		Data: map[string]any{"change": change.ID, "pr": change.PRID, "request": request.Seq}})
	return err
}
