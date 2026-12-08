package setup

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

// predicted returns the models of the calls of the stand-in to Vertex AI, and fails the test
// when a call does not carry the token of the person.
func (s *gcpStage) predicted() []string {
	s.t.Helper()
	models := []string{}
	for _, call := range s.project.Calls("aiplatform.endpoints.predict") {
		var body struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(call.Body, &body); err != nil {
			s.t.Fatalf("the call %s: %v", call.Body, err)
		}
		if call.Token != "fixture-token" {
			s.t.Errorf("the call of %s carries the token %q", body.Model, call.Token)
		}
		models = append(models, body.Model)
	}
	return models
}

// After phase 1, the installer calls each model of the core once with the sign-in of the
// person, on the route of the core, and names the roles that call it.
func TestTheGCPInstallerChecksTheModelsOfTheCore(t *testing.T) {
	s := newGCPStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	want := []string{"google/gemini-3.1-pro-preview", "google/gemini-3.5-flash-lite"}
	if got := s.predicted(); !slices.Equal(got, want) {
		t.Errorf("the models of the calls = %v, want %v", got, want)
	}
	for _, line := range []string{"Gemini gemini-3.1-pro-preview answered on the global " +
		"endpoint of Vertex AI. The core calls it for author, explainer, investigator, " +
		"reviewer.", "Gemini gemini-3.5-flash-lite answered on the global endpoint of " +
		"Vertex AI. The core calls it for triage.", "its only right in Vertex AI"} {
		if !strings.Contains(s.log(), line) {
			t.Errorf("the log lacks %q:\n%s", line, s.log())
		}
	}
	if s.vars().VertexModels != nil {
		t.Errorf("home.tfvars.json names models: %v", s.vars().VertexModels)
	}
}

// A model that does not answer stops the run before the core exists, with what to do.
func TestTheGCPInstallerStopsAtAModelThatDoesNotAnswer(t *testing.T) {
	cases := map[string]struct {
		change func(*gcpStage)
		want   []string
	}{
		"the model is not in the project": {func(s *gcpStage) {
			s.project.Survey.Models = []string{"gemini-3.1-pro-preview"}
		}, []string{"Gemini gemini-3.5-flash-lite did not answer", "for triage: HTTP 404",
			"this model is not available in this project", "--vertex-model ROLE=ID"}},
		"the sign-in lacks the permission": {func(s *gcpStage) {
			s.project.Fail("aiplatform.endpoints.predict", gcptest.Error{Status: 403,
				Reason: "forbidden", Message: "Permission denied"})
		}, []string{"HTTP 403 Permission denied", "the sign-in needs the permission " +
			"aiplatform.endpoints.predict on the project"}},
		"the API is off": {func(s *gcpStage) {
			s.project.Survey.Enabled = nil
		}, []string{"the API aiplatform.googleapis.com is not enabled in the project " +
			"fixture-project", "Phase 1 enables it"}},
		"the API is off for the model": {func(s *gcpStage) {
			s.project.FailOnce("aiplatform.endpoints.predict", gcptest.Error{Status: 403,
				Reason: "forbidden", Message: "Vertex AI API is disabled",
				Info: "SERVICE_DISABLED"})
		}, []string{"the Vertex AI API (aiplatform.googleapis.com) is not enabled in the " +
			"project: enable it"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := newGCPStage(t)
			c.change(s)
			_, err := s.install(s.input())
			if err == nil {
				t.Fatal("the run passed")
			}
			for _, want := range append(c.want, "step 7 of 14 (Check the models of the core") {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "--vertex-model") != (name ==
				"the model is not in the project") {
				t.Errorf("the advice of another model: %v", err)
			}
			if record := s.record(); record.Runner.Digest != "" || len(record.Images) > 0 {
				t.Errorf("the run went on after the check: %+v", record)
			}
		})
	}
}

// A model of a role goes into home.tfvars.json, which the home stack makes a setting of the
// core, and the check calls it. A later run keeps it.
func TestTheGCPInstallerWritesTheModelsOfTheRoles(t *testing.T) {
	s := newGCPStage(t)
	s.project.Survey.Models = append(s.project.Survey.Models, "gemini-3.8-flash")
	in := s.input()
	in.VertexModels = map[string]string{"triage": "gemini-3.8-flash"}
	if _, err := s.install(in); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	want := map[string]string{"triage": "gemini-3.8-flash"}
	if got := s.vars().VertexModels; !maps.Equal(got, want) {
		t.Errorf("vertex_models = %v, want %v", got, want)
	}
	models := s.predicted()
	if !slices.Contains(models, "google/gemini-3.8-flash") ||
		slices.Contains(models, "google/gemini-3.5-flash-lite") {
		t.Errorf("the models of the calls = %v", models)
	}
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("the second run: %v\n%s", err, s.log())
	}
	if got := s.vars().VertexModels; !maps.Equal(got, want) {
		t.Errorf("the second run left vertex_models = %v, want %v", got, want)
	}
}

// A model for a role that the core does not have, or one with the prefix of the route,
// stops the run at its inputs, before anything is created.
func TestTheGCPInstallerRefusesAModelThatIsNotOfARole(t *testing.T) {
	for models, want := range map[string]string{
		`{"approver": "gemini-3.8-flash"}`: `the core has no role "approver": give ` +
			`--vertex-model ROLE=ID with one of the roles author, explainer, investigator, ` +
			`reviewer, triage`,
		`{"author": "google/gemini-3.8-flash"}`: `the model "google/gemini-3.8-flash" of ` +
			`the role author is not the ID of a Gemini model: give the ID without google/`,
	} {
		s := newGCPStage(t)
		in := s.input()
		if err := json.Unmarshal([]byte(models), &in.VertexModels); err != nil {
			t.Fatal(err)
		}
		_, err := s.install(in)
		if err == nil || !strings.Contains(err.Error(), want) ||
			!strings.Contains(err.Error(), "step 2 of 14 (Check the inputs)") {
			t.Errorf("%s: err = %v, want %q", models, err, want)
		}
	}
}
