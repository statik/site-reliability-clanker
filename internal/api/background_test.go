package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// A task that a request starts in the background outlives the request. WaitForBackground
// ends only after the task and its record, so that a test can close its database after it.
func TestWaitForBackgroundEndsAfterTheTaskAndItsRecord(t *testing.T) {
	log := audit.New(storetest.Open(t), fixedClock{runbooksNow})
	server := &Server{Audit: log}
	release := make(chan struct{})
	server.background("held task", func(context.Context) error {
		<-release
		return errors.New("the runner did not answer")
	})
	waited := make(chan struct{})
	go func() {
		server.WaitForBackground()
		close(waited)
	}()
	select {
	case <-waited:
		close(release)
		t.Fatal("the wait ended while the task still ran")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		t.Fatal("the wait did not end after the task ended")
	}
	failed, err := log.Query(audit.Filter{Types: []string{"task.failed"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) != 1 || !strings.Contains(failed[0].Summary, "did not answer") {
		t.Errorf("task.failed events when the wait ended: %+v, want the failure of the task",
			failed)
	}
}
