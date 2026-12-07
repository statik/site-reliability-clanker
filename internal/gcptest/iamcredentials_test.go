package gcptest

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const fixtureAccount = "clanker-sandbox-planner@fixture-project.iam.gserviceaccount.com"

// askToken posts body to generateAccessToken at path below /iamcredentials/v1/ with the
// bearer token, and returns the status and the answer.
func askToken(t *testing.T, project *Project, path, token, body string) (int, map[string]any) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		project.URL()+"/iamcredentials/v1/"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	text, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	answer := map[string]any{}
	if err := json.Unmarshal(text, &answer); err != nil {
		t.Fatalf("answer %s: %v", text, err)
	}
	return response.StatusCode, answer
}

func tokenProject(t *testing.T) *Project {
	t.Helper()
	return Start(t, &Project{Token: "fixture-token",
		MintTime:     time.Date(2026, 12, 7, 21, 0, 0, 0, time.UTC),
		AccessTokens: map[string]string{fixtureAccount: "ya29.fixture-planner"}})
}

const accountPath = "projects/-/serviceAccounts/" + fixtureAccount + ":generateAccessToken"

// IAM Credentials gives the token of the account, which expires its lifetime after the
// time of the call, one hour when the call names none.
func TestGenerateAccessTokenGivesTheTokenOfTheAccountForItsLifetime(t *testing.T) {
	project := tokenProject(t)
	cases := []struct{ body, expires string }{
		{`{"scope": ["https://www.googleapis.com/auth/cloud-platform"], "lifetime": "900s", ` +
			`"delegates": []}`, "2026-12-07T21:15:00Z"},
		{`{"scope": ["https://www.googleapis.com/auth/cloud-platform"]}`, "2026-12-07T22:00:00Z"},
	}
	for _, c := range cases {
		status, answer := askToken(t, project, accountPath, "fixture-token", c.body)
		if status != http.StatusOK || answer["accessToken"] != "ya29.fixture-planner" ||
			answer["expireTime"] != c.expires {
			t.Errorf("%s: %d %v, want the token until %s", c.body, status, answer, c.expires)
		}
	}
	calls := project.Calls(MethodGenerateAccessToken)
	if len(calls) != 2 || calls[0].Token != "fixture-token" ||
		!strings.Contains(string(calls[0].Body), `"900s"`) {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestGenerateAccessTokenRefusesWhatGoogleRefuses(t *testing.T) {
	project := tokenProject(t)
	scope := `"scope": ["https://www.googleapis.com/auth/cloud-platform"]`
	cases := []struct {
		name, path, token, body string
		status                  int
		message                 string
	}{
		{"another token", accountPath, "other-token", "{" + scope + "}", http.StatusUnauthorized,
			"invalid authentication credentials"},
		{"a project for the wildcard", "projects/fixture-project/serviceAccounts/" +
			fixtureAccount + ":generateAccessToken", "fixture-token", "{" + scope + "}",
			http.StatusBadRequest, "The `-` wildcard character is required"},
		{"another method", "projects/-/serviceAccounts/" + fixtureAccount + ":signJwt",
			"fixture-token", "{" + scope + "}", http.StatusNotFound, "was not found"},
		{"no scope", accountPath, "fixture-token", `{"lifetime": "900s"}`,
			http.StatusBadRequest, "Scope required."},
		{"a field that Google does not know", accountPath, "fixture-token",
			`{` + scope + `, "audience": "x"}`, http.StatusBadRequest, "Invalid JSON payload"},
		{"a delegate", accountPath, "fixture-token", `{` + scope + `, "delegates": ` +
			`["projects/-/serviceAccounts/other@fixture-project.iam.gserviceaccount.com"]}`,
			http.StatusForbidden, "no account of the stand-in delegates"},
		{"more than one hour", accountPath, "fixture-token", `{` + scope +
			`, "lifetime": "3601s"}`, http.StatusBadRequest, "between 1s and 3600s"},
		{"no time", accountPath, "fixture-token", `{` + scope + `, "lifetime": "0s"}`,
			http.StatusBadRequest, "between 1s and 3600s"},
		{"a part of a second", accountPath, "fixture-token", `{` + scope +
			`, "lifetime": "900.5s"}`, http.StatusBadRequest, "not a whole number of seconds"},
		{"an account without the role", "projects/-/serviceAccounts/clanker-sandbox-apply-10@" +
			"fixture-project.iam.gserviceaccount.com:generateAccessToken", "fixture-token",
			"{" + scope + "}", http.StatusForbidden,
			"Permission 'iam.serviceAccounts.getAccessToken' denied"},
	}
	for _, c := range cases {
		status, answer := askToken(t, project, c.path, c.token, c.body)
		failure, _ := answer["error"].(map[string]any)
		message, _ := failure["message"].(string)
		if status != c.status || !strings.Contains(message, c.message) {
			t.Errorf("%s: %d %q, want %d %q", c.name, status, message, c.status, c.message)
		}
		if _, minted := answer["accessToken"]; minted {
			t.Errorf("%s: the answer has a token", c.name)
		}
	}
}
