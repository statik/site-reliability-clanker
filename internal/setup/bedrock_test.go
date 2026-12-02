package setup

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

// bedrockModels is a choice of the step Language model for every role.
const bedrockModels = `{"triage":"us.anthropic.claude-haiku-5-5",` +
	`"explainer":"us.anthropic.claude-haiku-5-5","author":"us.anthropic.claude-sonnet-5-5",` +
	`"investigator":"us.anthropic.claude-sonnet-5-5","reviewer":"us.anthropic.claude-sonnet-5-5"}`

// bedrockAccount is the account of the survey with system inference profiles in its region,
// one of them legacy.
func bedrockAccount() *awstest.Account {
	account := surveyAccount()
	account.InferenceProfiles = []awstest.InferenceProfile{
		{ID: "us.moonshotai.kimi-k3.1", Name: "US Moonshot AI Kimi K3.1"},
		{ID: "us.anthropic.claude-sonnet-5-5", Name: "US Sonnet"},
		{ID: "us.anthropic.claude-haiku-5-5", Name: "US Haiku"},
		{ID: "us.anthropic.claude-old", Name: "Old", Status: "LEGACY"}}
	return account
}

func TestTheWizardChecksEachBedrockModelBeforeItKeepsTheChoice(t *testing.T) {
	server, handler, _ := placedServer(t)
	stand := awstest.Start(t, bedrockAccount())
	code, listed := request(t, handler, server.Token(), http.MethodGet, "/api/aws/bedrock", "")
	ids := []string{}
	for _, profile := range listed["profiles"].([]any) {
		ids = append(ids, profile.(map[string]any)["id"].(string))
	}
	if code != http.StatusOK || listed["region"] != "eu-west-1" || strings.Join(ids, " ") !=
		"us.anthropic.claude-haiku-5-5 us.anthropic.claude-sonnet-5-5 us.moonshotai.kimi-k3.1" {
		t.Fatalf("status %d, region %v, profiles %v", code, listed["region"], ids)
	}
	defaults := listed["defaults"].(map[string]any)
	if defaults["author"] != "us.anthropic.claude-sonnet-5-5" ||
		defaults["triage"] != "us.anthropic.claude-haiku-5-5" ||
		len(listed["priced"].([]any)) != 2 {
		t.Errorf("defaults %v, priced %v", defaults, listed["priced"])
	}
	code, answer := post(t, server, handler, "/api/model",
		`{"choice":"bedrock","models":{"author":"us.anthropic.claude-sonnet-5-5"}}`)
	if code != http.StatusBadRequest || !strings.Contains(answer["error"].(string), "has no model") {
		t.Fatalf("a choice without every role: status %d, %v", code, answer)
	}
	code, answer = post(t, server, handler, "/api/model", `{"choice":"bedrock","models":`+
		bedrockModels+`}`)
	if code != http.StatusOK || answer["started"] != true {
		t.Fatalf("status %d, %v", code, answer)
	}
	if job := waitJob(t, server); job.Status != "done" {
		t.Fatalf("job = %+v", job)
	}
	converse := []string{}
	for _, call := range stand.Calls("bedrock-runtime Converse") {
		converse = append(converse, call.Params.Get("ModelId")+" "+call.Region+" "+call.Key)
	}
	if strings.Join(converse, ", ") != "us.anthropic.claude-haiku-5-5 eu-west-1 "+
		fakeProfileKey+", us.anthropic.claude-sonnet-5-5 eu-west-1 "+fakeProfileKey {
		t.Errorf("converse calls = %q, want one for each model with the sign-in", converse)
	}
	in := server.installInput()
	if server.state.KeyChoice != ModelBedrock || in.ModelProvider != ProviderBedrock ||
		in.ModelKey != "" || in.BedrockModels["reviewer"] != "us.anthropic.claude-sonnet-5-5" {
		t.Errorf("state %q, input %+v", server.state.KeyChoice, in)
	}
	plan := server.awsPlan(server.state)
	if !strings.Contains(plan.Model, "us.anthropic.claude-sonnet-5-5 for the Author") ||
		!strings.Contains(plan.Model, "Bedrock bills each token") ||
		!slices.ContainsFunc(plan.NotPriced, func(item string) bool {
			return strings.Contains(item, "Amazon Bedrock bills")
		}) {
		t.Errorf("plan = %q, not priced %q", plan.Model, plan.NotPriced)
	}
	if err := server.checkAWSModel(server.state); err != nil {
		t.Errorf("Create refuses the choice: %v", err)
	}
	awstest.Start(t, &awstest.Account{})
	post(t, server, handler, "/api/aws/discover", `{"profile":"team/operator","region":"us-east-2"}`)
	post(t, server, handler, "/api/aws/place", `{"mode":"new"}`)
	if server.state.KeyChoice != "" || server.state.BedrockModels != nil {
		t.Errorf("a new region keeps the choice: %q %v", server.state.KeyChoice,
			server.state.BedrockModels)
	}
}

func TestTheWizardKeepsNoBedrockChoiceThatAModelRefused(t *testing.T) {
	server, handler, _ := placedServer(t)
	stand := awstest.Start(t, bedrockAccount())
	stand.Fail("bedrock-runtime Converse", awstest.Error{Status: 403,
		Code: "AccessDeniedException", Message: "You don't have access to the model"})
	post(t, server, handler, "/api/model", `{"choice":"bedrock","models":`+bedrockModels+`}`)
	job := waitJob(t, server)
	if job.Status != "failed" || !strings.Contains(job.Error, "bedrock:InvokeModel") ||
		!strings.Contains(job.Error, "access to the model") {
		t.Fatalf("job = %+v", job)
	}
	if server.state.KeyChoice != ModelHosted {
		t.Errorf("the choice is %q, want the key of before", server.state.KeyChoice)
	}
}

func TestBedrockIsForTheAWSTarget(t *testing.T) {
	server, handler := newServer(t, &fakeCaller{})
	post(t, server, handler, "/api/target", `{"target":"local","operator":"Sam Lee"}`)
	code, answer := post(t, server, handler, "/api/model", `{"choice":"bedrock","models":`+
		bedrockModels+`}`)
	if code != http.StatusBadRequest || !strings.Contains(answer["error"].(string), "AWS target") {
		t.Fatalf("status %d, %v", code, answer)
	}
}

func TestTheProposedModelsFollowTheProfilesOfTheRegion(t *testing.T) {
	profiles := func(ids ...string) []InferenceProfile {
		list := []InferenceProfile{}
		for _, id := range ids {
			list = append(list, InferenceProfile{ID: id})
		}
		return list
	}
	cases := []struct {
		name          string
		listed        []InferenceProfile
		author, light string
	}{
		{"the defaults", profiles("global.anthropic.claude-fable-5", "us.anthropic.claude-haiku-5-5",
			"us.anthropic.claude-sonnet-5-5"), "us.anthropic.claude-sonnet-5-5",
			"us.anthropic.claude-haiku-5-5"},
		{"another geography before global", profiles("global.anthropic.claude-fable-5",
			"global.anthropic.claude-haiku-5-5", "eu.anthropic.claude-haiku-5-5",
			"global.anthropic.claude-sonnet-5-5"), "global.anthropic.claude-sonnet-5-5",
			"eu.anthropic.claude-haiku-5-5"},
		{"no model of the defaults", profiles("global.anthropic.claude-fable-5",
			"apac.anthropic.claude-opus-5-5"), "", ""},
	}
	for _, tc := range cases {
		proposed := profileDefaults(tc.listed)
		if proposed["author"] != tc.author || proposed["reviewer"] != tc.author ||
			proposed["explainer"] != tc.light || proposed["triage"] != tc.light {
			t.Errorf("%s: proposed %v", tc.name, proposed)
		}
	}
}

func TestTheBudgetTextNamesTheModelsWithNoPrice(t *testing.T) {
	priced := bedrockChoice(nil, nil)
	if text := budgetText(priced); text != "S.R.C. stops the model calls of a day at 5 USD at list price." {
		t.Errorf("priced models: %q", text)
	}
	mixed := bedrockChoice(map[string]string{"author": "us.moonshotai.kimi-k3.1"}, nil)
	if text := budgetText(mixed); !strings.Contains(text, "no price for us.moonshotai.kimi-k3.1,") ||
		!strings.Contains(text, "5 million tokens") {
		t.Errorf("a model with no price: %q", text)
	}
}

func TestAnInferenceProfileThatBedrockDoesNotFindIsRefused(t *testing.T) {
	awstest.Start(t, bedrockAccount())
	session := AWS{Profile: "p", Region: "eu-west-1", SDK: NewSDK(&fakeClients{})}
	err := session.checkProfile(context.Background(), "us.anthropic.claude-none")
	if err == nil || !strings.Contains(err.Error(), "ResourceNotFoundException") ||
		!strings.Contains(err.Error(), "bedrock:GetInferenceProfile") {
		t.Fatalf("err = %v, want the profile that Bedrock does not find", err)
	}
	if err := session.checkProfile(context.Background(), "us.anthropic.claude-old"); err == nil ||
		!strings.Contains(err.Error(), "is LEGACY, not ACTIVE") {
		t.Fatalf("err = %v, want the profile that is not active", err)
	}
}
