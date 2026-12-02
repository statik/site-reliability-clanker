package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// versionServer is a demo control plane of v0.4.0 with an admin and an approver. Its
// checker asks a stand-in for GitHub, whose newest release is latest.
func versionServer(t *testing.T, latest string, check bool) http.Handler {
	t.Helper()
	db := storetest.Open(t)
	if _, err := db.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('carol', 'Carol Reyes', 'admin', 'carol@example.com'),
		('alice', 'Alice Ng', 'approver', 'alice@example.com')`); err != nil {
		t.Fatal(err)
	}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"tag_name": "` + latest + `"}`))
	}))
	t.Cleanup(github.Close)
	releases := &release.Checker{Client: release.Client{API: github.URL, Version: "v0.4.0"}}
	if check {
		releases.Check(context.Background())
	}
	server := &Server{Orch: &orchestrator.Orchestrator{DB: db}, Version: "v0.4.0",
		Releases: releases}
	handler, err := server.Handler()
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func getVersionAs(t *testing.T, handler http.Handler, user string) map[string]any {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/version", nil)
	request.Header.Set("X-Clanker-User", user)
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	if answer.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/version as %s: %d %s", user, answer.Code, answer.Body)
	}
	var parsed map[string]any
	if err := json.Unmarshal(answer.Body.Bytes(), &parsed); err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestAnAdminSeesANewerRelease(t *testing.T) {
	handler := versionServer(t, "v0.5.0", true)
	got := getVersionAs(t, handler, "carol")
	if got["version"] != "v0.4.0" {
		t.Errorf("version = %v", got["version"])
	}
	newer, _ := got["newer_release"].(map[string]any)
	want := map[string]any{"latest": "v0.5.0", "running": "v0.4.0",
		"url": "https://github.com/statik/site-reliability-clanker/releases/tag/v0.5.0"}
	for key, value := range want {
		if newer[key] != value {
			t.Errorf("newer_release.%s = %v, want %v", key, newer[key], value)
		}
	}
}

func TestOnlyAnAdminSeesTheNewerRelease(t *testing.T) {
	got := getVersionAs(t, versionServer(t, "v0.5.0", true), "alice")
	if got["version"] != "v0.4.0" {
		t.Errorf("an approver does not see the version: %v", got)
	}
	if _, found := got["newer_release"]; found {
		t.Errorf("an approver sees the newer release: %v", got)
	}
}

func TestNoNewerReleaseWithoutOne(t *testing.T) {
	cases := map[string]http.Handler{
		"the same release":         versionServer(t, "v0.4.0", true),
		"an older release":         versionServer(t, "v0.3.0", true),
		"a tag that is no version": versionServer(t, "site-video", true),
		"no check yet":             versionServer(t, "v0.5.0", false),
	}
	for name, handler := range cases {
		if got := getVersionAs(t, handler, "carol"); got["newer_release"] != nil {
			t.Errorf("%s: newer_release = %v", name, got["newer_release"])
		}
	}
}
