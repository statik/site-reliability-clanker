package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// terminateHolder ends the session that holds the writer lock of the database at url from
// the server, as a restart of the database does.
func terminateHolder(t *testing.T, url string) {
	t.Helper()
	admin, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var ended int
	err = admin.QueryRow(`SELECT count(pg_terminate_backend(pid)) FROM pg_locks
		WHERE locktype = 'advisory' AND granted AND objid = $1
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`,
		store.WriterLock).Scan(&ended)
	if err != nil || ended != 1 {
		t.Fatalf("end the session of the lock: ended %d sessions, error %v", ended, err)
	}
}

// waitLost waits until the writer finds that its session ended.
func waitLost(t *testing.T, writer *store.Writer) {
	t.Helper()
	select {
	case <-writer.Lost():
	case <-time.After(30 * time.Second):
		t.Fatal("the writer did not find in 30 s that its session ended")
	}
}

// The pool of a writer has only the session of the lock. After that session ended, no
// statement of the writer runs, also not while another writer holds the lock.
func TestAWriterThatLostItsSessionNeverWritesAgain(t *testing.T) {
	url := storetest.Database(t)
	first, err := store.HoldWriter(context.Background(), url, func(store.Holder) {})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if err := store.SetKV(first.DB(), "writer", "first"); err != nil {
		t.Fatal(err)
	}
	terminateHolder(t, url)
	waitLost(t, first)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	second, err := store.HoldWriter(ctx, url, func(store.Holder) {})
	if err != nil {
		t.Fatalf("a new writer did not get the lock after the session of the first ended: %v",
			err)
	}
	defer second.Close()
	err = store.SetKV(first.DB(), "writer", "first again")
	if !errors.Is(err, store.ErrWriterLost) {
		t.Errorf("a write of the first writer while the second holds the lock: %v, want %v",
			err, store.ErrWriterLost)
	}
	if err := store.SetKV(second.DB(), "writer", "second"); err != nil {
		t.Fatal(err)
	}
	if got, err := store.GetKV(second.DB(), "writer"); err != nil || got != "second" {
		t.Errorf("value = %q, %v; want the value of the second writer", got, err)
	}
}

// A writer whose session ends while it waits for the lock says so with ErrWaitEnded, so that
// the control plane connects again instead of stopping.
func TestAWaitThatLosesItsSessionEndsWithErrWaitEnded(t *testing.T) {
	url := storetest.Database(t)
	first, err := store.HoldWriter(context.Background(), url, func(store.Holder) {})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	waiting := make(chan struct{})
	var once sync.Once
	held := make(chan error, 1)
	go func() {
		second, err := store.HoldWriter(ctx, url, func(store.Holder) {
			once.Do(func() { close(waiting) })
		})
		if err == nil {
			second.Close()
		}
		held <- err
	}()
	<-waiting
	admin, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		WHERE datname = current_database() AND pid <> pg_backend_pid()
			AND pid NOT IN (SELECT pid FROM pg_locks WHERE locktype = 'advisory' AND granted
				AND objid = $1)`, store.WriterLock); err != nil {
		t.Fatal(err)
	}
	if err := <-held; !errors.Is(err, store.ErrWaitEnded) {
		t.Errorf("the wait after its session ended: %v, want %v", err, store.ErrWaitEnded)
	}
}

// A request whose client left ends its statement, not the session of the lock: pgx sends a
// cancel request instead of closing the connection.
func TestARequestThatEndsKeepsTheSessionOfTheLock(t *testing.T) {
	url := storetest.Database(t)
	writer, err := store.HoldWriter(context.Background(), url, func(store.Holder) {})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	_, err = writer.DB().ExecContext(ctx, `SELECT pg_sleep(5)`)
	cancel()
	if err == nil {
		t.Fatal("a statement of 5 s ended without an error in 200 ms")
	}
	if err := store.SetKV(writer.DB(), "after", "a request that ended"); err != nil {
		t.Fatalf("a write after a request that ended: %v", err)
	}
	select {
	case <-writer.Lost():
		t.Fatal("the writer lost its session after a request that ended")
	case <-time.After(3 * time.Second):
	}
	wait, cancelWait := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancelWait()
	if _, err := store.HoldWriter(wait, url, func(store.Holder) {}); err == nil {
		t.Fatal("another writer got the lock after a request of the holder ended")
	}
}

// A write that must not fail stops the process while the database answers, and only the
// work that made it when the session of the lock ended.
func TestUnwritablePanicsWhileTheDatabaseAnswers(t *testing.T) {
	db := storetest.Open(t)
	var recovered any
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { recovered = recover() }()
		store.Unwritable(db, "kv table", errors.New("a constraint failed"))
	}()
	<-done
	if text := fmt.Sprint(recovered); !strings.Contains(text,
		"kv table is not writable, stopping: a constraint failed") {
		t.Errorf("panic = %q, want the table and the error", text)
	}
}

func TestUnwritableEndsOnlyTheWorkWhenTheSessionEnded(t *testing.T) {
	url := storetest.Database(t)
	writer, err := store.HoldWriter(context.Background(), url, func(store.Holder) {})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	terminateHolder(t, url)
	done := make(chan struct{})
	wentOn := false
	go func() {
		defer close(done)
		err := store.SetKV(writer.DB(), "after", "the end of the session")
		if err == nil {
			t.Error("a write after the end of the session worked")
			return
		}
		store.Unwritable(writer.DB(), "kv table", err)
		wentOn = true
	}()
	<-done
	if wentOn {
		t.Error("the work went on after a write that found the database gone")
	}
	waitLost(t, writer)
}

// A restart of the database ends the session of the lock: the writer finds it, its writes
// fail, and a new writer takes the lock once the database answers again and finds the data.
// The server listens on a fixed port of this machine and keeps its data in a volume, so that
// it comes back after the restart at the same address with the same data.
func TestAWriterFindsARestartOfTheDatabaseAndANewWriterGoesOn(t *testing.T) {
	if testing.Short() {
		t.Skip("restarts a PostgreSQL container")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skipf("needs Docker to restart a database: %v", err)
	}
	t.Parallel()
	server, url := startRestartableServer(t)
	first, err := store.HoldWriter(context.Background(), url, func(store.Holder) {})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if err := store.SetKV(first.DB(), "written", "before the restart"); err != nil {
		t.Fatal(err)
	}
	docker(t, "restart", server)
	waitLost(t, first)
	if err := store.SetKV(first.DB(), "written", "by the old writer"); err == nil {
		t.Error("the writer wrote after the restart of the database")
	}
	second := holdWhenBack(t, url)
	defer second.Close()
	got, err := store.GetKV(second.DB(), "written")
	if err != nil || got != "before the restart" {
		t.Errorf("after the restart the value is %q, %v; want the one from before it", got, err)
	}
	if err := store.SetKV(second.DB(), "written", "after the restart"); err != nil {
		t.Errorf("the new writer: %v", err)
	}
}

// startRestartableServer starts PostgreSQL on a free port of this machine and returns its
// container and its address. The container and its volume are removed when the test ends.
func startRestartableServer(t *testing.T) (string, string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	server := fmt.Sprintf("clanker-restart-%x", time.Now().UnixNano())
	docker(t, "run", "-d", "--name", server, "-p", address+":5432",
		"-e", "POSTGRES_PASSWORD=test", store.PostgresImage)
	t.Cleanup(func() { dockerCleanup(t, "rm", "-f", "-v", server) })
	url := "postgres://postgres:test@" + address + "/postgres?sslmode=disable"
	waitFor(t, url, `SELECT true`)
	return server, url
}

// holdWhenBack takes the writer lock of the database at url as soon as the database answers
// again, within a minute.
func holdWhenBack(t *testing.T, url string) *store.Writer {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		writer, err := store.HoldWriter(ctx, url, func(store.Holder) {})
		cancel()
		if err == nil {
			return writer
		}
		if time.Now().After(deadline) {
			t.Fatalf("no writer got the lock in a minute after the restart: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}
