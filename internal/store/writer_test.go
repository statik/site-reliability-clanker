package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

func TestASecondWriterWaitsUntilTheFirstStops(t *testing.T) {
	url := storetest.Database(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	first, err := store.HoldWriter(ctx, url, func(store.Holder) { t.Error("the first writer waited") })
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan struct{})
	held := make(chan *store.Writer)
	go func() {
		second, err := store.HoldWriter(ctx, url, func(store.Holder) { close(waiting) })
		if err != nil {
			t.Errorf("the second writer: %v", err)
		}
		held <- second
	}()
	select {
	case <-waiting:
	case <-held:
		t.Fatal("two writers held the lock at the same time")
	case <-ctx.Done():
		t.Fatal("the second writer did not report that it waits")
	}
	select {
	case <-held:
		t.Fatal("the second writer got the lock while the first held it")
	case <-time.After(300 * time.Millisecond):
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case second := <-held:
		if second != nil {
			if err := second.Close(); err != nil {
				t.Fatal(err)
			}
		}
	case <-ctx.Done():
		t.Fatal("the second writer did not get the lock after the first stopped")
	}
}

func TestAWaitingWriterStopsWithItsContext(t *testing.T) {
	url := storetest.Database(t)
	first, err := store.HoldWriter(context.Background(), url, func(store.Holder) {})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err := store.HoldWriter(ctx, url, func(store.Holder) {}); err == nil {
		t.Fatal("a writer got the lock that another writer holds")
	}
}

func TestTheSessionOfTheLockHasShortKeepalives(t *testing.T) {
	writer, err := store.HoldWriter(context.Background(), storetest.Database(t),
		func(store.Holder) {})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	got := writer.Settings()
	want := store.SessionSettings()
	if len(got) != 4 || len(got) != len(want) {
		t.Fatalf("settings = %+v, want the four keepalives %+v", got, want)
	}
	for index, setting := range got {
		if setting.Name != want[index].Name || setting.Want != want[index].Want ||
			setting.Have != setting.Want {
			t.Errorf("PostgreSQL reports %s = %q for the session of the lock, want %q",
				setting.Name, setting.Have, want[index].Want)
		}
	}
}

// A waiting writer names the session that holds the lock at once and then again after each
// interval, and a holder that is alive shows a recent last activity: its watch pings it.
func TestAWaitingWriterReportsTheHolderAgainAndAgain(t *testing.T) {
	url := storetest.Database(t)
	first, err := store.HoldWriter(context.Background(), url, func(store.Holder) {})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	holders := []store.Holder{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	held := make(chan error, 1)
	go func() {
		second, err := store.HoldWriterReporting(ctx, url, func(holder store.Holder) {
			mu.Lock()
			holders = append(holders, holder)
			mu.Unlock()
		}, 100*time.Millisecond)
		if err == nil {
			err = second.Close()
		}
		held <- err
	}()
	// The reports come at 0, 2, 4 and 6 seconds; the watch of the first writer pings it every
	// 2 seconds.
	time.Sleep(6500 * time.Millisecond)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-held; err != nil {
		t.Fatalf("the second writer: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(holders) < 2 {
		t.Fatalf("the waiting writer reported the holder %d times in 6.5 s with an interval "+
			"of 100 ms and a try every 2 s, want at least 2", len(holders))
	}
	checkHolder(t, holders[len(holders)-1])
}

// checkHolder checks that a report of 6 seconds after the start of the holder names a
// holder that is alive: its process, its client address, the start of its session, and a
// last activity that its ping after 5 seconds moved on.
func checkHolder(t *testing.T, holder store.Holder) {
	t.Helper()
	if holder.PID == 0 || holder.Client == "" || time.Since(holder.Since) > time.Minute ||
		holder.LastActive.Sub(holder.Since) < 4*time.Second {
		t.Errorf("holder = %+v, want the process, a client address, the start of the session "+
			"and a last activity that the ping of the holder moved on", holder)
	}
}

// A holder whose instance stops does not close its session: PostgreSQL gets no FIN and no
// RST. The test makes that holder: psql in a container takes the lock with the settings of
// the writer, on a Docker network that it shares only with the server, and the test then
// takes that container off the network. The server must see the holder directly: a Docker
// port or a proxy of the test between them would close the connection of the server when
// the holder goes. Then a new writer must get the lock within about TCPUserTimeout, well
// within the grace period of 300 seconds of the group of the core.
func TestAHolderThatStopsWithoutClosingLosesTheLockWithinAMinute(t *testing.T) {
	if testing.Short() {
		t.Skip("waits about a minute for the keepalives of PostgreSQL")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skipf("needs Docker to cut a holder from the network: %v", err)
	}
	t.Parallel()
	network := fmt.Sprintf("clanker-writer-%x", time.Now().UnixNano())
	url := startServer(t, network)
	startHolder(t, network, url)
	docker(t, "network", "disconnect", "--force", network, network+"-holder")
	cut := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*store.TCPUserTimeout)
	defer cancel()
	waited := false
	writer, err := store.HoldWriter(ctx, url, func(store.Holder) { waited = true })
	if err != nil {
		t.Fatalf("a new writer did not get the lock of a holder that stopped %s ago: %v",
			time.Since(cut).Round(time.Second), err)
	}
	took := time.Since(cut)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("the new writer got the lock %s after the holder stopped", took.Round(time.Second))
	if !waited {
		t.Error("the new writer got the lock without a wait: the server saw the holder go, " +
			"so the test did not make a holder that stopped without closing")
	}
	if limit := store.TCPUserTimeout + 15*time.Second; took > limit {
		t.Errorf("the new writer got the lock %s after the holder stopped, want at most %s",
			took.Round(time.Second), limit)
	}
}

// startServer starts PostgreSQL on a new Docker network and returns its address from this
// machine. The network and the server are removed when the test ends.
func startServer(t *testing.T, network string) string {
	t.Helper()
	docker(t, "network", "create", network)
	t.Cleanup(func() { dockerCleanup(t, "network", "rm", network) })
	server := network + "-server"
	docker(t, "run", "-d", "--name", server, "--network", network, "-p", "127.0.0.1::5432",
		"-e", "POSTGRES_PASSWORD=test", "--tmpfs", "/var/lib/postgresql", store.PostgresImage)
	t.Cleanup(func() { dockerCleanup(t, "rm", "-f", "-v", server) })
	port := strings.Fields(docker(t, "port", server, "5432/tcp"))
	if len(port) == 0 {
		t.Fatalf("Docker shows no port of %s", server)
	}
	url := "postgres://postgres:test@" + port[0] + "/postgres?sslmode=disable"
	waitFor(t, url, `SELECT true`)
	return url
}

// startHolder starts a container on network that takes the writer lock of the server with
// the settings of the session of the writer, and keeps its session open. It returns when
// the server shows the lock.
func startHolder(t *testing.T, network, url string) {
	t.Helper()
	script := ""
	for _, setting := range store.SessionSettings() {
		script += fmt.Sprintf("SELECT set_config('%s', '%s', false);\n", setting.Name,
			setting.Want)
	}
	script += fmt.Sprintf("SELECT pg_advisory_lock(%d);\n", store.WriterLock)
	holder := network + "-holder"
	docker(t, "run", "-d", "--name", holder, "--network", network, "-e", "PGPASSWORD=test",
		"-e", "SCRIPT="+script, store.PostgresImage, "sh", "-c",
		`(printf '%s' "$SCRIPT"; sleep 3600) | psql -h `+network+`-server -U postgres `+
			`-v ON_ERROR_STOP=1`)
	t.Cleanup(func() { dockerCleanup(t, "rm", "-f", "-v", holder) })
	waitFor(t, url, fmt.Sprintf(`SELECT count(*) = 1 FROM pg_locks WHERE locktype = 'advisory'
		AND granted AND objid = %d`, store.WriterLock))
}

// waitFor waits up to a minute until query answers true at url.
func waitFor(t *testing.T, url, query string) {
	t.Helper()
	db, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deadline := time.Now().Add(time.Minute)
	var last error
	for time.Now().Before(deadline) {
		var done bool
		last = db.QueryRow(query).Scan(&done)
		if last == nil && done {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("%s did not answer true in a minute at the server of the test: %v", query, last)
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return string(out)
}

func dockerCleanup(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
		t.Errorf("docker %s: %v: %s", strings.Join(args, " "), err,
			strings.TrimSpace(string(out)))
	}
}
