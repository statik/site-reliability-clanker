package audit_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// writerLock is the key of the writer lock of internal/store.
const writerLock = 7070002

// mustAppend runs MustAppend in a goroutine of its own, as the work of the control plane
// does. It returns what that goroutine panicked with, and whether it went on after the call.
func mustAppend(log *audit.Log, event audit.Event) (recovered any, wentOn bool) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { recovered = recover() }()
		log.MustAppend(event)
		wentOn = true
	}()
	<-done
	return recovered, wentOn
}

func TestMustAppendStopsTheProcessWhileTheDatabaseAnswers(t *testing.T) {
	log, _ := newLog(t)
	recovered, wentOn := mustAppend(log, audit.Event{Summary: "an event without a type"})
	if wentOn || !strings.Contains(fmt.Sprint(recovered), "audit log is not writable") {
		t.Errorf("panic %v, went on %t; want a panic about the audit log", recovered, wentOn)
	}
}

// The work of a control plane whose session of the writer lock ended stops at its next
// record, and the process goes on.
func TestMustAppendStopsOnlyTheWorkAfterTheSessionEnded(t *testing.T) {
	url := storetest.Database(t)
	writer, err := store.HoldWriter(context.Background(), url, func(store.Holder) {})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	log := audit.New(writer.DB(), fixedClock{time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)})
	admin, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var ended int
	err = admin.QueryRow(`SELECT count(pg_terminate_backend(pid)) FROM pg_locks
		WHERE locktype = 'advisory' AND granted AND objid = $1
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`,
		writerLock).Scan(&ended)
	if err != nil || ended != 1 {
		t.Fatalf("end the session of the lock: ended %d sessions, error %v", ended, err)
	}
	recovered, wentOn := mustAppend(log, audit.Event{Type: "test.event", Actor: "tester",
		Summary: "after the end of the session"})
	if recovered != nil || wentOn {
		t.Errorf("panic %v, went on %t; want the goroutine of the work to end quietly",
			recovered, wentOn)
	}
	select {
	case <-writer.Lost():
	case <-time.After(10 * time.Second):
		t.Error("the writer did not end after the work found the database gone")
	}
}
