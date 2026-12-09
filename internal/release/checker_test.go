package release

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// fakeGitHub answers each request with the status and the tag of the moment, and counts
// the requests.
type fakeGitHub struct {
	server   *httptest.Server
	requests atomic.Int32
	status   atomic.Int32
	tag      atomic.Value
}

func newFakeGitHub(t *testing.T, tag string) *fakeGitHub {
	t.Helper()
	fake := &fakeGitHub{}
	fake.status.Store(http.StatusOK)
	fake.tag.Store(tag)
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fake.requests.Add(1)
		w.WriteHeader(int(fake.status.Load()))
		_, _ = w.Write([]byte(`{"tag_name": "` + fake.tag.Load().(string) + `"}`))
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

// clock is a wall clock that a test moves.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func (c *clock) advance(d time.Duration) { c.now = c.now.Add(d) }

func checker(fake *fakeGitHub, running string, every time.Duration, at *clock) *Checker {
	return &Checker{Client: Client{API: fake.server.URL, Version: running}, Every: every,
		Now: at.Now}
}

func TestCheckGivesANoticeOnlyForANewerRelease(t *testing.T) {
	cases := []struct {
		running, latest string
		notice          bool
	}{
		{"v0.4.0", "v0.5.0", true},
		{"v0.4.0-73-g5035aa1", "v0.5.0", true},
		{"v0.5.0-rc.1", "v0.5.0", true},
		{"v0.5.0", "v0.5.0", false},
		{"v0.6.0", "v0.5.0", false},
		{"v0.5.0-3-gabc1234-dirty", "v0.5.0", false},
		{"v0.5.0-3-gabc1234-dirty", "v0.6.0", true},
		{"v0.5.0-dirty", "v0.6.0", true},
		{"v0.5.0-93-g15b4430", "v0.5.0", false},
		{"v0.5.0-93-g15b4430", "v0.5.1", true},
		{"v0.4.0", "site-video", false},
		{"v0.4.0", "", false},
	}
	for _, c := range cases {
		fake := newFakeGitHub(t, c.latest)
		got := checker(fake, c.running, 0, &clock{}).Check(context.Background())
		if (got != nil) != c.notice {
			t.Errorf("running %s, latest %q: notice %+v, want a notice: %v", c.running,
				c.latest, got, c.notice)
		}
	}
	fake := newFakeGitHub(t, "v0.5.0")
	got := checker(fake, "v0.4.0", 0, &clock{}).Check(context.Background())
	want := Notice{Latest: "v0.5.0", Running: "v0.4.0",
		URL: "https://github.com/statik/site-reliability-clanker/releases/tag/v0.5.0"}
	if got == nil || *got != want {
		t.Errorf("Check() = %+v, want %+v", got, want)
	}
}

// A build that is not a release asks nothing: the request would only say that it runs.
func TestCheckDoesNotAskForADevBuild(t *testing.T) {
	for _, running := range []string{"dev", "", "5035aa1"} {
		fake := newFakeGitHub(t, "v0.5.0")
		if got := checker(fake, running, 0, &clock{}).Check(context.Background()); got != nil {
			t.Errorf("running %q: notice %+v", running, got)
		}
		if n := fake.requests.Load(); n != 0 {
			t.Errorf("running %q: %d requests to GitHub, want none", running, n)
		}
	}
}

// The core asks once a day. The answer stays between two requests, also a failed one.
func TestCheckAsksOncePerPeriod(t *testing.T) {
	fake := newFakeGitHub(t, "v0.5.0")
	at := &clock{now: time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)}
	daily := checker(fake, "v0.4.0", 24*time.Hour, at)
	ctx := context.Background()
	if daily.Check(ctx) == nil || fake.requests.Load() != 1 {
		t.Fatalf("the first check: %d requests", fake.requests.Load())
	}
	at.advance(23 * time.Hour)
	fake.tag.Store("v0.6.0")
	if got := daily.Check(ctx); got == nil || got.Latest != "v0.5.0" || fake.requests.Load() != 1 {
		t.Fatalf("a check within the day asked GitHub again or lost the answer: %+v, %d "+
			"requests", got, fake.requests.Load())
	}
	at.advance(time.Hour)
	if got := daily.Check(ctx); got == nil || got.Latest != "v0.6.0" || fake.requests.Load() != 2 {
		t.Fatalf("a check after a day: %+v, %d requests", got, fake.requests.Load())
	}
	fake.status.Store(http.StatusForbidden)
	at.advance(24 * time.Hour)
	if got := daily.Check(ctx); got != nil || daily.Notice() != nil {
		t.Fatalf("a failed check kept the notice %+v", got)
	}
	fake.status.Store(http.StatusOK)
	at.advance(time.Hour)
	if got := daily.Check(ctx); got != nil || fake.requests.Load() != 3 {
		t.Fatalf("a check an hour after a failure: %+v, %d requests; want no request",
			got, fake.requests.Load())
	}
}

// The wizard asks once for each start.
func TestCheckWithoutAPeriodAsksOnce(t *testing.T) {
	fake := newFakeGitHub(t, "v0.5.0")
	at := &clock{}
	once := checker(fake, "v0.4.0", 0, at)
	for range 3 {
		if once.Check(context.Background()) == nil {
			t.Fatal("no notice")
		}
		at.advance(48 * time.Hour)
	}
	if n := fake.requests.Load(); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

// The dashboard reads the notice while a request waits for GitHub.
func TestNoticeDoesNotWaitForARequest(t *testing.T) {
	started, answer := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-answer
		_, _ = w.Write([]byte(`{"tag_name": "v0.5.0"}`))
	}))
	defer server.Close()
	slow := &Checker{Client: Client{API: server.URL, Version: "v0.4.0"}}
	done := make(chan *Notice)
	go func() { done <- slow.Check(context.Background()) }()
	read := make(chan *Notice)
	go func() {
		<-started
		read <- slow.Notice()
	}()
	select {
	case got := <-read:
		if got != nil {
			t.Errorf("Notice() during the first request = %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Notice() waited for the request")
	}
	close(answer)
	if got := <-done; got == nil || slow.Notice() == nil {
		t.Errorf("Check() = %+v after the answer", got)
	}
}

func TestWatchChecksAtOnceAndStopsWithTheContext(t *testing.T) {
	fake := newFakeGitHub(t, "v0.5.0")
	watched := checker(fake, "v0.4.0", 24*time.Hour, &clock{})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		watched.Watch(ctx)
		close(stopped)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for watched.Notice() == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if watched.Notice() == nil {
		t.Fatal("Watch did not check at once")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Watch did not stop with its context")
	}
}
