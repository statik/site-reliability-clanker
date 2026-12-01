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

func TestADatabaseFromBeforeTheRunAgainLinkGetsTheColumn(t *testing.T) {
	admin, err := sql.Open("pgx", storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	const schema = "t_before_retry_of"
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
	_, err = admin.Exec(`SET search_path TO ` + schema + `; ` + oldWorkItems + `;
		INSERT INTO work_items (id, title, kind, env, state, created_at, updated_at)
		VALUES ('WI-0001', 'Blank slate', 'blank-slate', 'local', 'Failed', 'then', 'then')`)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	db, err := store.Open(parsed.String())
	if err != nil {
		t.Fatalf("open a database from before the column: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	var retryOf string
	if err := db.QueryRow(`SELECT retry_of FROM work_items WHERE id = 'WI-0001'`).
		Scan(&retryOf); err != nil || retryOf != "" {
		t.Errorf("retry_of of the old work item = %q, %v; want an empty text", retryOf, err)
	}
}
