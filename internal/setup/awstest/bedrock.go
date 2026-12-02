package awstest

import (
	"cmp"
	"net/http"
	"regexp"
	"slices"
)

// InferenceProfile is a system inference profile of Amazon Bedrock.
type InferenceProfile struct {
	ID   string
	Name string
	// Status is ACTIVE when it is empty.
	Status string
}

// bedrockRoutes are the calls of Amazon Bedrock and of its runtime, which sign with the
// same name.
var bedrockRoutes = []route{
	{method: http.MethodGet, path: regexp.MustCompile(`^/inference-profiles$`),
		service: "bedrock", operation: "ListInferenceProfiles"},
	{method: http.MethodGet, path: regexp.MustCompile(`^/inference-profiles/(?P<Id>[^/]+)$`),
		service: "bedrock", operation: "GetInferenceProfile"},
	{method: http.MethodPost, path: regexp.MustCompile(`^/model/(?P<ModelId>[^/]+)/converse$`),
		service: "bedrock-runtime", operation: "Converse"},
}

func init() {
	register("bedrock", map[string]handler{
		"ListInferenceProfiles": (*Account).listInferenceProfiles,
		"GetInferenceProfile":   (*Account).getInferenceProfile,
	})
	register("bedrock-runtime", map[string]handler{"Converse": (*Account).converse})
}

func (p InferenceProfile) answer() map[string]any {
	return map[string]any{"inferenceProfileId": p.ID, "inferenceProfileName": p.Name,
		"status": cmp.Or(p.Status, "ACTIVE"), "type": "SYSTEM_DEFINED",
		"inferenceProfileArn": "arn:aws:bedrock:us-west-2:" + DefaultID +
			":inference-profile/" + p.ID, "models": []any{}}
}

func (a *Account) listInferenceProfiles(req *request) (any, error) {
	if kind := req.Params.Get("type"); kind != "" && kind != "SYSTEM_DEFINED" {
		return map[string]any{"inferenceProfileSummaries": []any{}}, nil
	}
	summaries := []map[string]any{}
	for _, profile := range a.InferenceProfiles {
		summaries = append(summaries, profile.answer())
	}
	items, next, err := page(summaries, req.Params.Get("nextToken"), a.pageSize())
	answer := map[string]any{"inferenceProfileSummaries": items}
	if next != "" {
		answer["nextToken"] = next
	}
	return answer, err
}

func (a *Account) inferenceProfile(id string) (InferenceProfile, error) {
	index := slices.IndexFunc(a.InferenceProfiles, func(p InferenceProfile) bool {
		return p.ID == id
	})
	if index < 0 {
		return InferenceProfile{}, &Error{Status: http.StatusNotFound,
			Code: "ResourceNotFoundException", Message: "The inference profile was not found."}
	}
	return a.InferenceProfiles[index], nil
}

func (a *Account) getInferenceProfile(req *request) (any, error) {
	profile, err := a.inferenceProfile(req.Params.Get("Id"))
	if err != nil {
		return nil, err
	}
	return profile.answer(), nil
}

// converse answers a model of an inference profile of the account with the word ready.
func (a *Account) converse(req *request) (any, error) {
	if _, err := a.inferenceProfile(req.Params.Get("ModelId")); err != nil {
		return nil, &Error{Code: "ValidationException",
			Message: "The provided model identifier is invalid."}
	}
	return map[string]any{"stopReason": "end_turn",
		"usage":   map[string]any{"inputTokens": 12, "outputTokens": 3, "totalTokens": 15},
		"metrics": map[string]any{"latencyMs": 1},
		"output": map[string]any{"message": map[string]any{"role": "assistant",
			"content": []any{map[string]any{"text": "ready"}}}}}, nil
}
