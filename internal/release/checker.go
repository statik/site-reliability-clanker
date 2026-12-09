package release

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Notice says that a release newer than the running program is out.
type Notice struct {
	// Latest is the tag of the newest release, such as v0.5.0.
	Latest string `json:"latest"`
	// Running is the version of the running program.
	Running string `json:"running"`
	// URL is the page of the newest release: its notes and its downloads.
	URL string `json:"url"`
}

// Checker asks GitHub for the newest release at most once in each period and keeps the
// answer. A failed check counts as an answer without a notice: it is logged, and nobody
// sees an error. A program whose version is not a release or a build after one, such as
// "dev", never asks.
type Checker struct {
	// Client asks GitHub. Its Version is the version of the running program.
	Client Client
	// Every is the period between two requests. Zero asks once for the life of the checker.
	Every time.Duration
	// Now is the wall clock. Nil means time.Now. It is never the clock of the simulator.
	Now func() time.Time

	// asking lets one request run at a time, without holding mu, so that Notice does not
	// wait for GitHub.
	asking sync.Mutex
	mu     sync.Mutex
	asked  time.Time
	done   bool
	notice *Notice
}

// Check asks GitHub when the period since the last request has passed, or when it never
// asked, and returns the notice: nil when no newer release is out, when the version of
// this program cannot be compared, or when the check failed. A call during a request
// waits for its answer.
func (c *Checker) Check(ctx context.Context) *Notice {
	if _, ok := parseVersion(c.Client.Version); !ok {
		return nil
	}
	c.asking.Lock()
	defer c.asking.Unlock()
	now := c.now()
	if !c.due(now) {
		return c.Notice()
	}
	notice := c.ask(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked, c.done, c.notice = now, true, notice
	return notice
}

// Notice returns the answer of the last check, and never asks.
func (c *Checker) Notice() *Notice {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.notice
}

// Watch checks at once and then each hour until ctx ends. With Every at a day, it asks
// GitHub once a day; the hourly look keeps that true across a sleep of the machine.
func (c *Checker) Watch(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		c.Check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *Checker) due(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.done {
		return true
	}
	return c.Every > 0 && now.Sub(c.asked) >= c.Every
}

func (c *Checker) ask(ctx context.Context) *Notice {
	latest, err := c.Client.Latest(ctx)
	if err != nil {
		slog.Info("no notice of a newer release: the check failed", "error", err)
		return nil
	}
	if _, ok := parseVersion(latest); !ok {
		slog.Info("no notice of a newer release: the newest release has a tag that is not "+
			"a version", "tag", latest)
		return nil
	}
	// A release is a tag, so its order against the running program is always known.
	if order, known := Compare(latest, c.Client.Version); !known || order <= 0 {
		return nil
	}
	return &Notice{Latest: latest, Running: c.Client.Version, URL: NotesURL(latest)}
}

func (c *Checker) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}
