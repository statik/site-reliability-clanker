package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/agent"
	"github.com/statik/site-reliability-clanker/internal/gcemetadata"
)

func TestVertexSettings(t *testing.T) {
	token := func(context.Context) (string, error) { return "tok", nil }
	llm, models, err := chooseLLM(environment(map[string]string{
		"CLANKER_LLM_PROVIDER": "vertex", "GOOGLE_CLOUD_PROJECT": "from-adc",
		"CLANKER_LLM_PROJECT": "a-project", "CLANKER_LLM_MODEL_AUTHOR": "gemini-3.7-flash",
		"CLANKER_LLM_REGION": "us-central1"}), noBedrock(t), token)
	if err != nil {
		t.Fatal(err)
	}
	chat, isChat := llm.(*agent.Chat)
	if !isChat || chat.Mode() != "vertex" || chat.Project != "a-project" ||
		chat.Location != "us-central1" {
		t.Fatalf("client %#v", llm)
	}
	want := agent.DefaultVertexModels()
	want["author"] = "gemini-3.7-flash"
	for role, model := range want {
		if models[role] != model {
			t.Errorf("model of %s = %q, want %q", role, models[role], model)
		}
	}
	llm, _, err = chooseLLM(environment(map[string]string{"CLANKER_LLM_PROVIDER": "vertex",
		"GOOGLE_CLOUD_PROJECT": "from-adc"}), noBedrock(t), token)
	if err != nil || llm.(*agent.Chat).Project != "from-adc" ||
		llm.(*agent.Chat).Location != "global" {
		t.Errorf("defaults: %v, %#v", err, llm)
	}
}

func TestVertexSettingErrors(t *testing.T) {
	_, _, err := chooseLLM(environment(map[string]string{"CLANKER_LLM_PROVIDER": "vertex"}),
		noBedrock(t), nil)
	if err == nil || !strings.Contains(err.Error(), "CLANKER_LLM_PROJECT") {
		t.Errorf("no project: %v", err)
	}
	_, _, err = chooseLLM(environment(map[string]string{"CLANKER_LLM_PROVIDER": "vertex",
		"CLANKER_LLM_PROJECT": "p", "CLANKER_LLM_BASE_URL": "http://127.0.0.1:1/v1"}),
		noBedrock(t), nil)
	if err == nil || !strings.Contains(err.Error(), "unset one") {
		t.Errorf("project and endpoint: %v", err)
	}
}

func TestTheTokenSourceReadsTheMetadataServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/instance/service-accounts/default/token" ||
			r.Header.Get("Metadata-Flavor") != "Google" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Metadata-Flavor", "Google")
		_, _ = w.Write([]byte(`{"access_token":"ya29.fake","expires_in":3599}`))
	}))
	defer server.Close()
	reader := gcemetadata.Reader{URL: server.URL + "/", Client: server.Client(), Attempts: 1}
	token, err := gceToken(reader)(context.Background())
	if err != nil || token != "ya29.fake" {
		t.Errorf("token %q, %v", token, err)
	}
	reader.URL = server.URL + "/other/"
	if _, err := gceToken(reader)(context.Background()); err == nil {
		t.Error("a missing token path gave no error")
	}
}
