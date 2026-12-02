package setup

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// releaseWizard is a wizard of the version running whose GitHub stand-in answers with the
// status and the tag latest. It counts the requests to the stand-in.
func releaseWizard(t *testing.T, running, latest string, status int) (*Server, http.Handler,
	*atomic.Int32) {
	t.Helper()
	requests := &atomic.Int32{}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"tag_name": "` + latest + `"}`))
	}))
	t.Cleanup(github.Close)
	server, err := New(context.Background(), Config{DataDir: t.TempDir(), Version: running,
		DashboardURL: "http://127.0.0.1:1", ReleaseAPI: github.URL})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.Handler("127.0.0.1:7069")
	if err != nil {
		t.Fatal(err)
	}
	return server, handler, requests
}

func TestTheWizardSaysWhenANewerReleaseIsOut(t *testing.T) {
	server, handler, requests := releaseWizard(t, "v0.4.0", "v0.5.0", http.StatusOK)
	for range 3 {
		code, answer := request(t, handler, server.Token(), http.MethodGet, "/api/release", "")
		notice, _ := answer["notice"].(map[string]any)
		if code != http.StatusOK || notice["latest"] != "v0.5.0" ||
			notice["running"] != "v0.4.0" || notice["url"] !=
			"https://github.com/statik/site-reliability-clanker/releases/tag/v0.5.0" {
			t.Fatalf("GET /api/release = %d %v", code, answer)
		}
	}
	if n := requests.Load(); n != 1 {
		t.Errorf("the wizard asked GitHub %d times in one start, want once", n)
	}
}

func TestTheWizardSaysNothingWithoutANewerRelease(t *testing.T) {
	cases := []struct {
		name, running, latest string
		status                int
		requests              int32
	}{
		{"the same release", "v0.5.0", "v0.5.0", http.StatusOK, 1},
		{"a build after the release", "v0.5.0-2-gabc1234", "v0.5.0", http.StatusOK, 1},
		{"no release", "v0.4.0", "", http.StatusNotFound, 1},
		{"a rate limit", "v0.4.0", "v0.5.0", http.StatusForbidden, 1},
		{"a dev build", "dev", "v0.5.0", http.StatusOK, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			server, handler, requests := releaseWizard(t, c.running, c.latest, c.status)
			code, answer := request(t, handler, server.Token(), http.MethodGet, "/api/release",
				"")
			if code != http.StatusOK || answer["notice"] != nil {
				t.Errorf("GET /api/release = %d %v, want 200 and no notice", code, answer)
			}
			if n := requests.Load(); n != c.requests {
				t.Errorf("%d requests to GitHub, want %d", n, c.requests)
			}
		})
	}
}
