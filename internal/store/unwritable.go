package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"runtime"
)

// Unwritable stops the work that calls it after a write failed that the work must not go on
// without, such as an append to the audit log: the control plane must not act without a
// record. what names the table and db is the database of the write.
//
// When db still answers, the write itself failed: Unwritable panics, and the process stops.
// When db does not answer, the session of the writer lock ended, as at a restart of the
// database, or is in doubt. The control plane then stops all the work of that session and
// builds it again on a new session (see `clanker up`), so Unwritable ends only the goroutine
// that calls it, with runtime.Goexit, which runs its deferred calls. It closes db first, so
// that the Writer of db ends at once.
func Unwritable(db *sql.DB, what string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
	answers := db.PingContext(ctx) == nil
	cancel()
	if answers {
		panic(fmt.Sprintf("%s is not writable, stopping: %v", what, err))
	}
	slog.Error(what+" is not writable and the database does not answer: this work stops "+
		"until the control plane holds the writer lock again", "error", err)
	if closeErr := db.Close(); closeErr != nil {
		slog.Error("close the database that does not answer", "error", closeErr)
	}
	runtime.Goexit()
}
