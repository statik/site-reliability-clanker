package store_test

import (
	"database/sql"
	"net/url"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// oldWorkItems is the table of work items before the column retry_of.
const oldWorkItems = `CREATE TABLE work_items (
  id TEXT PRIMARY KEY, title TEXT NOT NULL, kind TEXT NOT NULL, env TEXT NOT NULL,
  layers TEXT NOT NULL DEFAULT '[]', state TEXT NOT NULL,
  tier TEXT NOT NULL DEFAULT '', tier_rule TEXT NOT NULL DEFAULT '',
  trigger TEXT NOT NULL DEFAULT '', pr_id BIGINT NOT NULL DEFAULT 0,
  commit_sha TEXT NOT NULL DEFAULT '', base_commit TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '', explanation TEXT NOT NULL DEFAULT '{}',
  scheduled_for TEXT NOT NULL DEFAULT '', rollback_of TEXT NOT NULL DEFAULT '',
  maintenance_window TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`

// oldDatabase returns the address of a schema of its own where the statements made the
// tables of an older release.
func oldDatabase(t *testing.T, schema, statements string) string {
	t.Helper()
	admin, err := sql.Open("pgx", storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	if _, err := admin.Exec(`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); err != nil {
			t.Errorf("remove the schema of the test: %v", err)
		}
	})
	if _, err := admin.Exec(`SET search_path TO ` + schema + `; ` + statements); err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// open opens the database at the address as the control plane opens it at each start.
func open(t *testing.T, address string) *sql.DB {
	t.Helper()
	db, err := store.Open(address)
	if err != nil {
		t.Fatalf("open a database of an older release: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestADatabaseFromBeforeTheRunAgainLinkGetsTheColumn(t *testing.T) {
	db := open(t, oldDatabase(t, "t_before_retry_of", oldWorkItems+`;
		INSERT INTO work_items (id, title, kind, env, state, created_at, updated_at)
		VALUES ('WI-0001', 'Blank slate', 'blank-slate', 'local', 'Failed', 'then', 'then')`))
	var retryOf string
	if err := db.QueryRow(`SELECT retry_of FROM work_items WHERE id = 'WI-0001'`).
		Scan(&retryOf); err != nil || retryOf != "" {
		t.Errorf("retry_of of the old work item = %q, %v; want an empty text", retryOf, err)
	}
}

// oldTokens is the table of tokens before the column scope, with a personal token and one
// of clanker login.
const oldTokens = `CREATE TABLE tokens (
  id TEXT PRIMARY KEY, email TEXT NOT NULL, expires TEXT NOT NULL, created_at TEXT NOT NULL,
  number BIGINT GENERATED ALWAYS AS IDENTITY, name TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT 'device');
INSERT INTO tokens (id, email, expires, created_at, name, kind) VALUES
  ('hash-1', 'alice@example.com', '2099-01-01', 'then', 'laptop', 'personal'),
  ('hash-2', 'alice@example.com', '2099-01-01', 'then', 'clanker login', 'device')`

func TestTheTokensOfADatabaseFromBeforeTheScopeKeepWorkingOnTheAPI(t *testing.T) {
	address := oldDatabase(t, "t_before_token_scope", oldTokens)
	open(t, address)
	// The next start applies the schema again to the database that has the column.
	db := open(t, address)
	rows, err := db.Query(`SELECT name, scope FROM tokens ORDER BY number`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	scopes := map[string]string{}
	for rows.Next() {
		var name, scope string
		if err := rows.Scan(&name, &scope); err != nil {
			t.Fatal(err)
		}
		scopes[name] = scope
	}
	if err := rows.Err(); err != nil || len(scopes) != 2 || scopes["laptop"] != "api" ||
		scopes["clanker login"] != "api" {
		t.Fatalf("the scopes of the old tokens: %v, %v; want api for each", scopes, err)
	}
	// The column takes only the two scopes, also on a database that got it in an upgrade.
	for _, scope := range []string{"mcp", "api"} {
		if _, err := db.Exec(`INSERT INTO tokens (id, email, expires, created_at, scope)
			VALUES ($1, 'bob@example.com', '2099-01-01', 'now', $2)`, "hash-"+scope,
			scope); err != nil {
			t.Errorf("a token of scope %s: %v", scope, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO tokens (id, email, expires, created_at, scope)
		VALUES ('hash-admin', 'bob@example.com', '2099-01-01', 'now', 'admin')`); err == nil {
		t.Error("the database took a token of the scope admin")
	}
}
