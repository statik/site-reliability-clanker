package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/signin/fakeidp"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// writerLockKey is the key of the writer lock of internal/store. A test that names another
// key finds no session of the core to end.
const writerLockKey = 7070002

// The core loses the session of its writer lock, as at a restart of the database. While the
// database lets no session in, the core answers 503 and refuses writes; /livez answers 200
// throughout. Meanwhile another
// control plane takes the lock, and the core waits for it. When the lock is free, the same
// process holds it again, records the reconnection and writes again.
func TestTheCoreRidesOutTheLossOfItsDatabase(t *testing.T) {
	database := storetest.Database(t)
	base := runCore(t, database)
	admin := openDatabase(t, database)
	sum := sha256.Sum256([]byte(testToken))
	if _, err := admin.Exec(`INSERT INTO tokens (id, email, expires, created_at)
		VALUES ($1, $2, '2999-01-01T00:00:00.000Z', '2026-12-02T00:00:00.000Z')`,
		hex.EncodeToString(sum[:]), testAdmin); err != nil {
		t.Fatal(err)
	}
	checkRequest(t, base, http.MethodPost, "/api/v1/me/seen", "before the outage",
		http.StatusOK, `{"ok":true}`)
	checkRequest(t, base, http.MethodGet, livePath, "before the outage", http.StatusOK, "ok")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// The sessions of the test exist before the database keeps new ones out.
	other, err := admin.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	server, err := admin.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	allowConnections(t, database, false)
	otherHolds := make(chan error, 1)
	go func() {
		_, err := other.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, writerLockKey)
		otherHolds <- err
	}()
	endCoreSession(t, server)
	if err := <-otherHolds; err != nil {
		t.Fatalf("the other control plane did not take the lock: %v", err)
	}
	waitForAnswer(ctx, t, base, lostReason)
	checkRequest(t, base, http.MethodGet, livePath, "during the outage", http.StatusOK, "ok")
	checkRequest(t, base, http.MethodPost, "/api/v1/me/seen", "during the outage",
		http.StatusServiceUnavailable, lostReason)
	checkRequest(t, base, http.MethodGet, "/api/v1/users", "a read during the outage",
		http.StatusServiceUnavailable, lostReason)
	allowConnections(t, database, true)
	waitForAnswer(ctx, t, base, "waiting for the writer lock; held by a session since ")
	checkRequest(t, base, http.MethodPost, "/api/v1/me/seen",
		"while the other control plane holds the lock", http.StatusServiceUnavailable,
		"waiting for the writer lock")
	checkRequest(t, base, http.MethodGet, livePath,
		"while the other control plane holds the lock", http.StatusOK, "ok")
	if _, err := other.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`,
		writerLockKey); err != nil {
		t.Fatal(err)
	}
	waitForAnswer(ctx, t, base, "ok")
	checkRequest(t, base, http.MethodPost, "/api/v1/me/seen", "after the reconnection",
		http.StatusOK, `{"ok":true}`)
	checkReconnected(t, base)
}

// The admin of the core of the test, and the token of a program that acts for the admin.
const (
	testAdmin = "admin@example.com"
	testToken = "token-of-the-test"
)

// runCore starts `up` on AWS, where it stands by, on the database at url, with the sign-in
// of a fake provider, and waits until it answers. The core stops when the test ends.
func runCore(t *testing.T, database string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	setCoreSettings(t, database, "http://"+addr)
	o, err := parse("up", []string{"--cloud", "aws", "--env", "fixture", "--source", "../..",
		"--addr", addr, "--demo=false"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- up(ctx, o) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Errorf("up: %v", err)
		}
	})
	base := "http://" + addr
	wait, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	waitForAnswer(wait, t, base, "ok")
	return base
}

// setCoreSettings sets the settings of a core on AWS with the database at url and the
// sign-in of a fake provider.
func setCoreSettings(t *testing.T, database, publicURL string) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	idpMux := http.NewServeMux()
	idp := httptest.NewServer(idpMux)
	t.Cleanup(idp.Close)
	provider, err := fakeidp.New(idp.URL)
	if err != nil {
		t.Fatal(err)
	}
	idpMux.Handle("/", provider.Handler())
	for name, value := range map[string]string{store.URLEnv: database,
		signingKeyEnv: base64.StdEncoding.EncodeToString(key), bootstrapEnv: "",
		layerVariablesEnv: "", awsRunnerEnv: "", "CLANKER_AGENT_MODE": "replay",
		issuerEnv: idp.URL, clientIDEnv: "clanker", clientSecretEnv: "secret",
		publicURLEnv: publicURL, adminEmailEnv: testAdmin, approverEmailsEnv: ""} {
		t.Setenv(name, value)
	}
}

// openDatabase opens the database at url for the test, apart from the core.
func openDatabase(t *testing.T, database string) *sql.DB {
	t.Helper()
	db, err := sql.Open("pgx", database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// allowConnections lets new sessions into the database at url, or keeps them out as while
// a database restarts. The sessions that exist stay.
func allowConnections(t *testing.T, database string, allow bool) {
	t.Helper()
	parsed, err := url.Parse(database)
	if err != nil {
		t.Fatal(err)
	}
	name := strings.TrimPrefix(parsed.Path, "/")
	server := openDatabase(t, storetest.URL(t))
	statement := `ALTER DATABASE ` + name + ` ALLOW_CONNECTIONS false`
	if allow {
		statement = `ALTER DATABASE ` + name + ` ALLOW_CONNECTIONS true`
	}
	if _, err := server.Exec(statement); err != nil {
		t.Fatal(err)
	}
}

// endCoreSession ends the session that holds the writer lock from the server.
func endCoreSession(t *testing.T, server *sql.Conn) {
	t.Helper()
	var ended int
	err := server.QueryRowContext(context.Background(), `SELECT
		count(pg_terminate_backend(pid)) FROM pg_locks WHERE locktype = 'advisory' AND granted AND objid = $1
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`,
		writerLockKey).Scan(&ended)
	if err != nil || ended != 1 {
		t.Fatalf("end the session of the core: ended %d sessions, error %v", ended, err)
	}
}

// request sends a request with the token of the admin and returns the status and the body.
func request(t *testing.T, base, method, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, strings.TrimSpace(string(body))
}

// checkRequest checks the status of a request and that its body holds want.
func checkRequest(t *testing.T, base, method, path, when string, status int, want string) {
	t.Helper()
	if gotStatus, body := request(t, base, method, path); gotStatus != status ||
		!strings.Contains(body, want) {
		t.Errorf("%s %s %s = %d %q, want %d with %q", when, method, path, gotStatus, body,
			status, want)
	}
}

// waitForAnswer waits until /healthz answers with a body that starts with prefix.
// A core that does not listen yet is not an answer.
func waitForAnswer(ctx context.Context, t *testing.T, base, prefix string) {
	t.Helper()
	answer := ""
	for {
		if response, err := http.Get(base + "/healthz"); err != nil {
			answer = err.Error()
		} else {
			body, readErr := io.ReadAll(response.Body)
			response.Body.Close()
			answer = strings.TrimSpace(string(body))
			if readErr == nil && strings.HasPrefix(answer, prefix) {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("/healthz answers %q, want %q at its start", answer, prefix)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// checkReconnected checks that the audit log has one reconnection, with the outage.
func checkReconnected(t *testing.T, base string) {
	t.Helper()
	status, body := request(t, base, http.MethodGet,
		"/api/v1/events?types=core.database_reconnected")
	var events []audit.Event
	if err := json.Unmarshal([]byte(body), &events); status != http.StatusOK || err != nil {
		t.Fatalf("events: %d %q: %v", status, body, err)
	}
	if len(events) != 1 {
		t.Fatalf("events of the reconnection: %d, want 1", len(events))
	}
	outage, _ := events[0].Data["outage_seconds"].(float64)
	if outage <= 0 || events[0].Data["lost_at"] == "" ||
		!strings.Contains(events[0].Summary, "holds the writer lock again after") {
		t.Errorf("reconnection event %+v, want the outage and the time of the loss", events[0])
	}
}
