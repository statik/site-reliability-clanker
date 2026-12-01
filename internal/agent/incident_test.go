package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/detect"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/runbook"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// scaleDown takes a component as its input, as a mitigation does, and is not marked as a
// mitigation for an incident.
var scaleDown = fstest.MapFS{
	"scale-down.json": {Data: []byte(`{"description":"Scale a component to zero.","tier":"T1",
		"inputs":{"component":{"type":"string","description":"The component.",
		"values":["api"]}}}`)},
}

func agentWithRunbooks(t *testing.T) *Agent {
	t.Helper()
	db := storetest.Open(t)
	f := forge.New(db)
	if err := f.Seed(orchestrator.RunbooksRepo, packtest.Runbooks(t, scaleDown),
		"Seed runbooks"); err != nil {
		t.Fatal(err)
	}
	return &Agent{App: packtest.Example(t), Orch: &orchestrator.Orchestrator{DB: db, Forge: f}}
}

func TestTheDefinitionDecidesWhichMitigationRuns(t *testing.T) {
	a := agentWithRunbooks(t)
	for _, component := range a.App.Components {
		definition, err := a.checkMitigation(diagnosis{ProposedRunbook: a.App.Incident.Runbook,
			Component: component.Name})
		if err != nil || definition.Name != a.App.Incident.Runbook {
			t.Errorf("mitigation of %s: definition %q, %v", component.Name, definition.Name, err)
		}
	}
	refused := map[string]diagnosis{
		"no mitigation": {ProposedRunbook: "none"},
		"no answer":     {},
		"a component outside the set": {ProposedRunbook: "restart-component",
			Component: "postgres"},
		"the deployment of a component, not its name": {ProposedRunbook: "restart-component",
			Component: "paperboat-api"},
		"no component": {ProposedRunbook: "restart-component"},
		"a runbook that does not exist": {ProposedRunbook: "db-drop-and-restore",
			Component: "api"},
		"a runbook that is not a mitigation": {ProposedRunbook: "db-backup"},
		"a runbook with the same input that is not a mitigation": {
			ProposedRunbook: "scale-down", Component: "api"},
		"text that is not a name": {ProposedRunbook: "restart-component; db-backup",
			Component: "api"},
	}
	for label, d := range refused {
		if _, err := a.checkMitigation(d); !errors.Is(err, orchestrator.ErrInvalid) {
			t.Errorf("%s: error = %v, want a refusal that sends the incident to a human", label,
				err)
		}
	}
}

// With no answer of a model, the incident proposes the mitigation that the pack names. A
// pack with none proposes nothing, so the incident goes to a person.
func TestWithNoModelThePackDecidesTheMitigation(t *testing.T) {
	a := agentWithRunbooks(t)
	d := a.templateDiagnosis()
	if d.ProposedRunbook != "restart-component" || d.Component != "api" {
		t.Errorf("the diagnosis proposes %q on %q", d.ProposedRunbook, d.Component)
	}
	if _, err := a.checkMitigation(d); err != nil {
		t.Errorf("the mitigation of the pack is refused: %v", err)
	}
	a.App.Incident = nil
	d = a.templateDiagnosis()
	if _, err := a.checkMitigation(d); !errors.Is(err, orchestrator.ErrInvalid) {
		t.Errorf("a pack with no incident mitigation proposes %q: %v", d.ProposedRunbook, err)
	}
}

// The title of the work item of a mitigation has the title of the runbook, which the
// definition gives, and the component.
func TestTheWorkItemOfAMitigationHasTheTitleOfTheRunbook(t *testing.T) {
	a := agentWithRunbooks(t)
	d := diagnosis{ProposedRunbook: "restart-component", Component: "worker"}
	definition, err := a.checkMitigation(d)
	if err != nil {
		t.Fatal(err)
	}
	want := "Restart a component (worker) to mitigate WI-0007"
	if got := mitigationTitle(definition, d, "WI-0007"); got != want {
		t.Errorf("title = %q, want %q", got, want)
	}
}

// The recorded answer of the Investigator must still pass the check of the definition.
func TestTheRecordedDiagnosisProposesAMitigationThatExists(t *testing.T) {
	a := agentWithRunbooks(t)
	raw, err := os.ReadFile(filepath.Join("replay", a.App.Name+"_investigate_incident.json"))
	if err != nil {
		t.Fatal(err)
	}
	var recorded []struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &recorded); err != nil || len(recorded) == 0 {
		t.Fatalf("the recording has %d answers: %v", len(recorded), err)
	}
	var d diagnosis
	if err := json.Unmarshal([]byte(recorded[0].Content), &d); err != nil {
		t.Fatal(err)
	}
	if d.Component != "api" {
		t.Errorf("the recorded diagnosis names the component %q", d.Component)
	}
	if _, err := a.checkMitigation(d); err != nil {
		t.Errorf("the recorded mitigation is refused: %v", err)
	}
}

// TestTheInvestigatorPromptOffersOnlyMitigationsThatExist compares the prompt of the
// example pack with the definitions of that pack.
func TestTheInvestigatorPromptOffersOnlyMitigationsThatExist(t *testing.T) {
	a := agentWithRunbooks(t)
	definitions, err := a.Orch.Runbooks()
	if err != nil {
		t.Fatal(err)
	}
	prompt := a.App.Render(investigatorSystem)
	mitigations := 0
	for _, d := range definitions {
		named := strings.Contains(prompt, d.Name)
		if named != d.IncidentMitigation {
			t.Errorf("runbook %s: named in the prompt = %v, mitigation in its definition = %v",
				d.Name, named, d.IncidentMitigation)
		}
		if !d.IncidentMitigation {
			continue
		}
		mitigations++
		for _, value := range d.Inputs[runbook.MitigationInput].Values {
			if !strings.Contains(prompt, value+" (the deployment ") {
				t.Errorf("the prompt does not name the component %s of runbook %s", value, d.Name)
			}
		}
	}
	if mitigations == 0 {
		t.Error("no runbook is a mitigation for an incident")
	}
}

// clockAt is a clock that stands at one time.
type clockAt time.Time

func (c clockAt) Now() time.Time { return time.Time(c) }

// investigatorModel answers with a diagnosis and keeps the input of the Investigator.
type investigatorModel struct{ input string }

func (*investigatorModel) Mode() string { return "test" }

func (m *investigatorModel) Complete(_ context.Context, req Request) (Response, error) {
	m.input = req.Messages[1].Content
	return Response{Model: "test-model", Message: ChatMessage{Role: "assistant",
		Content: `{"diagnosis":"d","evidence":"e","proposed_runbook":"none"}`}}, nil
}

// The Investigator gets the reasons why the cloud denied access to the failed changes of the
// environment, and no such key when no change was denied.
func TestTheInvestigatorGetsTheReasonsOfTheDenialsOfTheCloud(t *testing.T) {
	db := storetest.Open(t)
	log := audit.New(db, fixedClock{})
	model := &investigatorModel{}
	a := &Agent{DB: db, Audit: log, Clock: fixedClock{}, LLM: model, App: packtest.Example(t),
		Models: map[string]string{RoleInvestigator: "test-model"},
		Orch:   &orchestrator.Orchestrator{DB: db}}
	wi := orchestrator.WorkItem{ID: "WI-0003", Env: "aws-sandbox"}
	finding := detect.Finding{Env: "aws-sandbox", Title: "errors"}
	if _, _, err := a.diagnose(context.Background(), wi, finding, "transcript"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(model.input, "cloud_access_denials") {
		t.Errorf("the input names denials when there are none: %s", model.input)
	}
	reason := "AWS refused iam:TagRole (authorization abcdefghijklmnopqrstuvwxy in us-east-1):"
	old := audit.New(db, clockAt(fixedClock{}.Now().Add(-15*24*time.Hour)))
	if _, err := old.Append(audit.Event{Type: "apply.failed", Actor: "runner",
		Env: "aws-sandbox", WorkItem: "WI-0000", Summary: "Apply of 10-network failed",
		Data: map[string]any{"denials": []string{"a denial of 15 days ago"}}}); err != nil {
		t.Fatal(err)
	}
	for _, event := range []audit.Event{
		{Type: "apply.failed", Env: "aws-sandbox", WorkItem: "WI-0001",
			Summary: "Apply of 20-cluster failed", Data: map[string]any{"denials": []string{reason}}},
		{Type: "plan.failed", Env: "aws-sandbox", WorkItem: "WI-0002",
			Summary: "Plan of 30-data failed", Data: map[string]any{"error": "no denial"}},
		{Type: "apply.failed", Env: "other", WorkItem: "WI-0009",
			Summary: "Apply of 10-network failed", Data: map[string]any{"denials": []string{"x"}}},
	} {
		event.Actor = "runner"
		if _, err := log.Append(event); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := a.diagnose(context.Background(), wi, finding, "transcript"); err != nil {
		t.Fatal(err)
	}
	want := `"cloud_access_denials":["WI-0001 Apply of 20-cluster failed, 0s ago: ` + reason +
		`"]`
	if !strings.Contains(model.input, want) || strings.Contains(model.input, "15 days ago") {
		t.Errorf("the input lacks %s, or has the old denial: %s", want, model.input)
	}
}
