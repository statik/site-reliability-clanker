package gcpsurvey

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

// checkModel calls the model of the stand-in as the installer does.
func checkModel(t *testing.T, services Services, model string) Model {
	t.Helper()
	return CheckModel(context.Background(), services.Vertex, services.VertexURL,
		"alpha-project", model)
}

// A model that does not answer says what the person must do: enable the API, link a billing
// account, get the permission, choose another model or wait for the quota.
func TestAModelThatDoesNotAnswerSaysWhatToDo(t *testing.T) {
	cases := []struct {
		name   string
		refuse gcptest.Error
		want   string
	}{
		{"the API is disabled", gcptest.Error{Status: 403, Reason: "forbidden",
			Message: "Vertex AI API has not been used", Info: "SERVICE_DISABLED"},
			"the Vertex AI API (aiplatform.googleapis.com) is not enabled in the project: " +
				"enable it"},
		{"no billing", gcptest.Error{Status: 403, Reason: "forbidden",
			Message: "Billing is disabled", Info: "BILLING_DISABLED"},
			"the project has no active billing account"},
		{"no permission", gcptest.Error{Status: 403, Reason: "forbidden",
			Message: "Permission 'aiplatform.endpoints.predict' denied"},
			"the sign-in needs the permission aiplatform.endpoints.predict on the project"},
		{"no model", gcptest.Error{Status: 404, Reason: "notFound",
			Message: "Publisher Model was not found"},
			"this model is not available in this project; set another model for the role. " +
				"The core calls the global endpoint"},
		{"no quota", gcptest.Error{Status: 429, Reason: "rateLimitExceeded",
			Message: "Resource exhausted"}, "the project has no quota left for this model"},
		{"the sign-in ended", gcptest.Error{Status: 401, Reason: "authError",
			Message: "invalid credentials"}, "sign in again with `clanker gcp login`"},
	}
	for _, c := range cases {
		project, services := standIn(t, nil)
		project.Fail("aiplatform.endpoints.predict", c.refuse)
		model := checkModel(t, services, DefaultModel)
		if model.Answers != No || model.Status != c.refuse.Status ||
			!strings.Contains(model.Detail, c.refuse.Message) ||
			!strings.Contains(model.Detail, c.want) {
			t.Errorf("%s: model %+v, want %q", c.name, model, c.want)
		}
	}
}

func TestAProjectWithoutTheAPIRefusesTheModel(t *testing.T) {
	_, services := standIn(t, func(s *gcptest.Survey) {
		s.Enabled = slices.DeleteFunc(s.Enabled, func(api string) bool {
			return api == "aiplatform.googleapis.com"
		})
	})
	model := checkModel(t, services, DefaultModel)
	if model.Status != http.StatusForbidden ||
		!strings.Contains(model.Detail, "is not enabled in the project: enable it") {
		t.Fatalf("model %+v", model)
	}
	enabled, err := EnabledAPIs(context.Background(), services.ServiceUsage, "alpha-project")
	if err != nil || enabled["aiplatform.googleapis.com"] || !enabled["compute.googleapis.com"] {
		t.Fatalf("enabled %v, error %v", enabled, err)
	}
}

func TestTheModelThatAnswersHasStatus200(t *testing.T) {
	_, services := standIn(t, nil)
	if model := checkModel(t, services, DefaultModel); model.Answers != Yes ||
		model.Status != http.StatusOK {
		t.Fatalf("model %+v", model)
	}
}

// The OpenAI-compatible route can send the error body of Google as a list of one.
func TestTheErrorOfTheModelIsReadAsAnObjectOrAList(t *testing.T) {
	body := `{"error":{"code":403,"message":"off","details":[{"reason":"SERVICE_DISABLED"}]}}`
	for _, answer := range []string{body, "[" + body + "]"} {
		if text := modelError(403, []byte(answer)); !strings.HasPrefix(text, "HTTP 403 off: ") ||
			!strings.Contains(text, "is not enabled in the project") {
			t.Errorf("%s: %q", answer, text)
		}
	}
	if text := modelError(500, []byte("<html>")); text != "HTTP 500" {
		t.Errorf("a body that is not JSON: %q", text)
	}
}
