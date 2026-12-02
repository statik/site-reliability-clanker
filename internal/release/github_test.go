package release

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// github answers like the API of GitHub with the status and the body.
func github(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server
}

func TestLatestSendsOnlyTheVersion(t *testing.T) {
	var seen *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		_, _ = w.Write([]byte(`{"tag_name": "v0.5.0", "name": "v0.5.0", "body": "notes"}`))
	}))
	defer server.Close()
	tag, err := Client{API: server.URL, Version: "v0.4.0"}.Latest(context.Background())
	if err != nil || tag != "v0.5.0" {
		t.Fatalf("Latest() = %q, %v; want v0.5.0", tag, err)
	}
	if seen.Method != http.MethodGet || seen.URL.Path != "/repos/"+Repo+"/releases/latest" ||
		seen.URL.RawQuery != "" {
		t.Errorf("the request is %s %s", seen.Method, seen.URL)
	}
	if got := seen.UserAgent(); got != "site-reliability-clanker/v0.4.0" {
		t.Errorf("User-Agent = %q", got)
	}
	for _, name := range []string{"Authorization", "Cookie"} {
		if value := seen.Header.Get(name); value != "" {
			t.Errorf("the request has the header %s: %q", name, value)
		}
	}
}

func TestLatestSaysWhyThereIsNoTag(t *testing.T) {
	cases := []struct {
		name, body, want string
		status           int
	}{
		{"no release", `{"message": "Not Found"}`, "knows no release", http.StatusNotFound},
		{"rate limit", `{"message": "API rate limit exceeded"}`, "limit of requests",
			http.StatusForbidden},
		{"too many requests", `{}`, "limit of requests", http.StatusTooManyRequests},
		{"server error", `{}`, "GitHub answered 500", http.StatusInternalServerError},
		{"not JSON", `<html>`, "decode the answer", http.StatusOK},
		{"no tag", `{"name": "v0.5.0"}`, "no tag_name", http.StatusOK},
		{"too large", `{"tag_name": "v0.5.0", "body": "` + strings.Repeat("x", maxBody) + `"}`,
			"larger than", http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			server := github(t, c.status, c.body)
			tag, err := Client{API: server.URL, Version: "v0.4.0"}.Latest(context.Background())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Latest() = %q, %v; want an error with %q", tag, err, c.want)
			}
		})
	}
	server := github(t, http.StatusNotFound, `{}`)
	if _, err := (Client{API: server.URL}).Latest(context.Background()); !errors.Is(err,
		ErrNoRelease) {
		t.Errorf("a 404 gives %v, not ErrNoRelease", err)
	}
}

func TestLatestStopsAtTheTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(release)
	client := Client{API: server.URL, HTTP: &http.Client{Timeout: 50 * time.Millisecond}}
	started := time.Now()
	if _, err := client.Latest(context.Background()); err == nil {
		t.Fatal("Latest() did not fail at the timeout")
	}
	if waited := time.Since(started); waited > 5*time.Second {
		t.Errorf("Latest() waited %s", waited)
	}
}

func TestLatestFailsWithoutAServer(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	address := server.URL
	server.Close()
	if _, err := (Client{API: address}).Latest(context.Background()); err == nil {
		t.Fatal("Latest() did not fail without a server")
	}
}

func TestNotesURL(t *testing.T) {
	want := "https://github.com/statik/site-reliability-clanker/releases/tag/v0.5.0"
	if got := NotesURL("v0.5.0"); got != want {
		t.Errorf("NotesURL() = %q, want %q", got, want)
	}
}
