package agent

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ModeVertex is the mode of the calls to Gemini on Vertex AI.
const ModeVertex = "vertex"

const (
	// vertexModelPrefix is what the OpenAI-compatible route of Vertex AI wants before the
	// name of a Google model.
	vertexModelPrefix = "google/"
	// vertexTimeout limits one call. Gemini thinks before it answers.
	vertexTimeout = 5 * time.Minute
	// vertexMaxTokens is the answer limit of a call. The thinking counts against it.
	vertexMaxTokens = 16000
	// vertexTokenLife is how long the client keeps an access token. A token of the
	// metadata server lives for about an hour.
	vertexTokenLife = 30 * time.Minute
	// vertexRetries is the number of new tries after a throttled or an unavailable answer.
	vertexRetries = 2
)

// TokenSource gives an access token for Google Cloud. On Compute Engine it reads the token
// of the service account of the instance from the metadata server.
type TokenSource func(ctx context.Context) (string, error)

// vertexAuth keeps the access token of a Vertex AI client until it is old.
type vertexAuth struct {
	source TokenSource
	now    func() time.Time

	mu      sync.Mutex
	token   string
	fetched time.Time
}

// bearer returns the cached token, or a new one when the cache is old or refresh is true.
func (a *vertexAuth) bearer(ctx context.Context, refresh bool) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !refresh && a.token != "" && a.now().Sub(a.fetched) < vertexTokenLife {
		return a.token, nil
	}
	token, err := a.source(ctx)
	if err != nil {
		return "", fmt.Errorf("get an access token for Gemini on Vertex AI: %w. The service "+
			"account of the instance needs the permission aiplatform.endpoints.predict on the "+
			"project, which the home stack grants", err)
	}
	if token == "" {
		return "", fmt.Errorf("the token source of Gemini on Vertex AI gave an empty token")
	}
	a.token, a.fetched = token, a.now()
	return token, nil
}

// VertexBaseURL returns the OpenAI-compatible endpoint of Vertex AI for a project. The
// location global has its own host.
func VertexBaseURL(project, location string) string {
	host := "aiplatform.googleapis.com"
	if location != "global" {
		host = location + "-" + host
	}
	return fmt.Sprintf("https://%s/v1/projects/%s/locations/%s/endpoints/openapi", host,
		project, location)
}

// NewVertex returns a client for Gemini on Vertex AI in a project and a location, for
// example "global" or "us-central1". It uses the OpenAI-compatible route. A model of a
// request is the name of a Gemini model without the prefix google/.
func NewVertex(project, location string, token TokenSource) *Chat {
	return &Chat{BaseURL: VertexBaseURL(project, location), name: "Gemini on Vertex AI",
		mode: ModeVertex, maxTokens: vertexMaxTokens, vertex: true, Project: project,
		Location: location, auth: &vertexAuth{source: token, now: time.Now},
		client: http.Client{Timeout: vertexTimeout}, backoff: 2 * time.Second}
}

// vertexModel adds the prefix of the route when the name has none.
func vertexModel(model string) string {
	if strings.HasPrefix(model, vertexModelPrefix) {
		return model
	}
	return vertexModelPrefix + model
}

// DefaultVertexModels are the Gemini models for each role, with the split of the AWS
// defaults: the Pro class for the roles that write, judge and explain, a lighter model for
// the triage. The Explainer and Ask answer from text that an attacker can write, and
// gemini-3.5-flash-lite leaked a canary and followed an injection in the evals. The IDs are
// settings: a preview ID can return 404.
func DefaultVertexModels() map[string]string {
	return map[string]string{
		RoleTriage:       "gemini-3.5-flash-lite",
		RoleExplainer:    "gemini-3.1-pro-preview",
		RoleAuthor:       "gemini-3.1-pro-preview",
		RoleInvestigator: "gemini-3.1-pro-preview",
		RoleReviewer:     "gemini-3.1-pro-preview",
	}
}

// vertexPrices are the list prices of Gemini on Vertex AI for the global endpoint, in USD for
// one million tokens, from cloud.google.com/vertex-ai/generative-ai/pricing on 2026-12-03.
// A prompt longer than longPrompt tokens costs the long prices. The two Flash models of 3.7
// and 3.8 cost 0.75 and 3.75 until 2026-12-31: these are the prices from 2027-01-01
// (1.50 and 7.50), so that the cap never counts too little. A regional endpoint costs 10%
// more. A model that is not here records no cost, so the daily token limit applies to it.
var vertexPrices = map[string]modelPrices{
	"gemini-3.1-pro-preview": {standard: tokenPrices{2.00, 12.00}, longPrompt: 200_000,
		long: tokenPrices{4.00, 18.00}},
	"gemini-3.5-flash":      {standard: tokenPrices{1.50, 9.00}},
	"gemini-3.5-flash-lite": {standard: tokenPrices{0.30, 2.50}},
	"gemini-3.7-flash":      {standard: tokenPrices{1.50, 7.50}},
	"gemini-3.8-flash":      {standard: tokenPrices{1.50, 7.50}},
}

// HasVertexPrice reports whether the agent knows the list price of a Gemini model.
func HasVertexPrice(model string) bool {
	_, found := vertexPrices[strings.TrimPrefix(model, vertexModelPrefix)]
	return found
}

func vertexCost(model, location string, promptTokens, completionTokens int) float64 {
	prices, found := vertexPrices[strings.TrimPrefix(model, vertexModelPrefix)]
	if !found {
		return 0
	}
	rate := prices.standard
	if prices.longPrompt > 0 && promptTokens > prices.longPrompt {
		rate = prices.long
	}
	cost := (float64(promptTokens)*rate.input + float64(completionTokens)*rate.output) / 1e6
	if location != "global" {
		cost *= 1.1
	}
	return cost
}
