package setup

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/agent"
	"github.com/statik/site-reliability-clanker/internal/gcpsurvey"
)

// vertexAPI is the API through which the core calls Gemini. Phase 1 of the home stack
// enables it.
const vertexAPI = "aiplatform.googleapis.com"

// vertexModelID is the form of the ID of a Gemini model without the prefix google/ of the
// route, as the variable vertex_models of the home stack checks it.
var vertexModelID = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)

// checkVertexModels refuses a model for a role that the core does not have, and a model
// that is not the ID of a Gemini model.
func checkVertexModels(models map[string]string) error {
	roles := agent.DefaultVertexModels()
	for _, role := range slices.Sorted(maps.Keys(models)) {
		if _, known := roles[role]; !known {
			return fmt.Errorf("the core has no role %q: give --vertex-model ROLE=ID with "+
				"one of the roles %s", role, strings.Join(slices.Sorted(maps.Keys(roles)), ", "))
		}
		if !vertexModelID.MatchString(models[role]) {
			return fmt.Errorf("the model %q of the role %s is not the ID of a Gemini model: "+
				"give the ID without google/, such as %s", models[role], role,
				gcpsurvey.DefaultModel)
		}
	}
	return nil
}

// vertexChoice is the model of each role that the installation chose: the saved one,
// replaced by the input. A role that has none uses the default of the core.
func vertexChoice(chosen, saved map[string]string) map[string]string {
	models := map[string]string{}
	maps.Copy(models, saved)
	maps.Copy(models, chosen)
	if len(models) == 0 {
		return nil
	}
	return models
}

// coreModels is the model that the core calls for each role: the choice, else the default
// of the core (agent.DefaultVertexModels).
func coreModels(chosen map[string]string) map[string]string {
	models := agent.DefaultVertexModels()
	maps.Copy(models, chosen)
	return models
}

// checkVertex checks with the sign-in of the person that the core can call its models, once
// phase 1 has enabled Vertex AI: the API is enabled in the project, and each model answers
// one short call on the global endpoint, the route of the core. It changes nothing; each
// call costs a fraction of a cent.
func (r *gcpRun) checkVertex(ctx context.Context) error {
	services, err := gcpsurvey.NewServices(ctx, r.Tokens, gcpsurvey.VertexClient(r.Tokens),
		r.vars.Project, r.APIs)
	if err != nil {
		return err
	}
	enabled, err := gcpsurvey.EnabledAPIs(ctx, services.ServiceUsage, r.vars.Project)
	if err != nil {
		return fmt.Errorf("list the enabled APIs of the project %s: %w", r.vars.Project, err)
	}
	if !enabled[vertexAPI] {
		return fmt.Errorf("the API %s is not enabled in the project %s, and the core calls "+
			"Gemini through it. Phase 1 enables it: run the installation again, and if it "+
			"stays off, enable the Vertex AI API in the project", vertexAPI, r.vars.Project)
	}
	models := coreModels(r.vars.VertexModels)
	for _, id := range slices.Sorted(maps.Keys(distinct(models))) {
		roles := rolesOf(models, id)
		model := gcpsurvey.CheckModel(ctx, services.Vertex, services.VertexURL,
			r.vars.Project, id)
		if model.Answers != gcpsurvey.Yes {
			return modelRefusal(model, roles, r.vars.Project)
		}
		r.log("Gemini %s answered on the global endpoint of Vertex AI. The core calls it "+
			"for %s.", id, roles)
	}
	r.log("The service account of the core calls these models with the permission " +
		"aiplatform.endpoints.predict on the project, its only right in Vertex AI. Vertex AI " +
		"bills each token to the project.")
	return nil
}

// modelRefusal says why a model of the core did not answer, and what to do.
func modelRefusal(model gcpsurvey.Model, roles, project string) error {
	err := fmt.Errorf("Gemini %s did not answer on the global endpoint of Vertex AI in the "+
		"project %s, and the core calls it for %s: %s", model.Model, project, roles,
		model.Detail)
	if model.Status == http.StatusNotFound {
		return fmt.Errorf("%w. Give each of these roles another model with clanker install "+
			"--cloud gcp --vertex-model ROLE=ID", err)
	}
	return err
}

// rolesOf names the roles that call a model, in order.
func rolesOf(models map[string]string, id string) string {
	roles := []string{}
	for _, role := range slices.Sorted(maps.Keys(models)) {
		if models[role] == id {
			roles = append(roles, role)
		}
	}
	return strings.Join(roles, ", ")
}
