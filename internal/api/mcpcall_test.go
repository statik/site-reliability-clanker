package api

import (
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// seenCall is what a route of a test saw of a call.
type seenCall struct {
	route  string
	path   map[string]string
	query  string
	body   string
	header http.Header
}

// fakeRoutes are routes that record each call and answer with the answer of their route.
type fakeRoutes struct {
	mu      sync.Mutex
	seen    []seenCall
	answers map[string]any
}

// table returns a route table where each route of the API records its call.
func (f *fakeRoutes) table() map[string]handler {
	routes := map[string]handler{}
	for pattern := range (&Server{}).routeTable() {
		names := []string{}
		for _, part := range strings.Split(pattern, "/") {
			if strings.HasPrefix(part, "{") {
				names = append(names, strings.Trim(part, "{}"))
			}
		}
		routes[pattern] = func(r *http.Request) (any, error) {
			body := make([]byte, 1<<16)
			n, _ := r.Body.Read(body)
			values := map[string]string{}
			for _, name := range names {
				values[name] = r.PathValue(name)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			f.seen = append(f.seen, seenCall{route: pattern, path: values,
				query: r.URL.RawQuery, body: string(body[:n]), header: r.Header})
			if answer, ok := f.answers[pattern]; ok {
				return answer, nil
			}
			return map[string]any{"route": pattern}, nil
		}
	}
	return routes
}

func (f *fakeRoutes) last(t *testing.T) seenCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.seen) == 0 {
		t.Fatal("no route was called")
	}
	return f.seen[len(f.seen)-1]
}

// expect fails the test unless the last call went to the route of want with its path and
// query, and with the credentials of alice only.
func (f *fakeRoutes) expect(t *testing.T, tool string, want seenCall) {
	t.Helper()
	seen := f.last(t)
	if seen.route != want.route || !reflect.DeepEqual(seen.path, want.path) ||
		seen.query != want.query {
		t.Errorf("%s called %s %v %q, want %s %v %q", tool, seen.route, seen.path, seen.query,
			want.route, want.path, want.query)
	}
	if seen.header.Get("X-Clanker-User") != "alice" || seen.header.Get("Cookie") != "" {
		t.Errorf("%s: the route got the credentials %v", tool, seen.header)
	}
}

// withFakeRoutes serves the MCP server of a demo whose routes are fakes, and returns its
// address. The user alice exists.
func withFakeRoutes(t *testing.T, fake *fakeRoutes) string {
	t.Helper()
	db := storetest.Open(t)
	if _, err := db.Exec(`INSERT INTO users (name, display, role, email) VALUES
		('alice', 'Alice Ng', 'approver', 'alice@example.com')`); err != nil {
		t.Fatal(err)
	}
	s := &Server{Orch: &orchestrator.Orchestrator{DB: db},
		Audit: audit.New(db, fixedClock{runbooksNow})}
	mux := http.NewServeMux()
	mux.Handle(MCPPath, s.mcpHandler(fake.table()))
	return httptestServer(t, mux)
}

func TestEachReadToolCallsItsRouteWithTheValuesOfItsArguments(t *testing.T) {
	log := strings.Repeat("line\n", 9) + "last"
	fake := &fakeRoutes{answers: map[string]any{
		"GET /api/v1/jobs/{id}/log": map[string]any{"job": 7, "log": log}}}
	session := connect(t, withFakeRoutes(t, fake), http.Header{"X-Clanker-User": {"alice"}},
		mcpVersions[0])
	for _, tc := range []struct {
		tool      string
		arguments map[string]any
		route     string
		path      map[string]string
		query     string
	}{
		{"get_overview", nil, "GET /api/v1/overview", map[string]string{}, ""},
		{"list_work_items", map[string]any{"state": "Failed"}, "GET /api/v1/work-items",
			map[string]string{}, ""},
		{"get_work_item", map[string]any{"id": "WI-0012"}, "GET /api/v1/work-items/{id}",
			map[string]string{"id": "WI-0012"}, ""},
		{"get_plan", map[string]any{"work_item": "WI-0012", "layer": "50-app"},
			"GET /api/v1/work-items/{id}/plans/{layer}",
			map[string]string{"id": "WI-0012", "layer": "50-app"}, ""},
		{"get_job_log", map[string]any{"job": 7, "lines": 2}, "GET /api/v1/jobs/{id}/log",
			map[string]string{"id": "7"}, ""},
		{"list_events", map[string]any{"work_item": "WI-0012", "types": []string{"a.b", "c.d"},
			"text": "x y"}, "GET /api/v1/events", map[string]string{},
			"limit=50&q=x+y&types=a.b%2Cc.d&work_item=WI-0012"},
		{"list_events", map[string]any{"env": "local", "type_prefix": "incident.",
			"from": "2026-11-01T00:00:00Z", "to": "2026-11-02T00:00:00Z", "limit": 500},
			"GET /api/v1/events", map[string]string{}, "env=local&from=2026-11-01T00%3A00%3A00Z" +
				"&limit=500&to=2026-11-02T00%3A00%3A00Z&type_prefix=incident."},
		{"verify_audit_chain", nil, "GET /api/v1/audit/verify", map[string]string{}, ""},
		{"list_findings", nil, "GET /api/v1/findings", map[string]string{}, ""},
		{"list_runbooks", nil, "GET /api/v1/runbooks", map[string]string{}, ""},
		{"list_packs", map[string]any{"env": "local"}, "GET /api/v1/packs",
			map[string]string{}, "env=local"},
		{"list_packs", nil, "GET /api/v1/packs", map[string]string{}, ""},
		{"list_installed_packs", map[string]any{"env": "local"},
			"GET /api/v1/environments/{env}/packs", map[string]string{"env": "local"}, ""},
	} {
		callTool(t, session, tc.tool, tc.arguments)
		fake.expect(t, tc.tool, seenCall{route: tc.route, path: tc.path, query: tc.query})
	}
	answer := toolData(t, session, "get_job_log", map[string]any{"job": 7, "lines": 2})
	if got := answer.(map[string]any); got["log"] != "line\nlast" ||
		got["lines_left_out"] != float64(8) {
		t.Errorf("the last two lines of the log: %v", got)
	}
}

func TestListWorkItemsKeepsTheNewestThatTheFiltersAsk(t *testing.T) {
	items := []orchestrator.WorkItem{
		{ID: "WI-0004", State: "Failed", Env: "local", Kind: "change"},
		{ID: "WI-0003", State: "Done", Env: "local", Kind: "change"},
		{ID: "WI-0002", State: "Failed", Env: "prod", Kind: "incident"},
		{ID: "WI-0001", State: "Failed", Env: "local", Kind: "incident"},
	}
	ids := func(a mcpWorkItemsArgs) []string {
		t.Helper()
		value, err := filterWorkItems(a, items)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, wi := range value.(map[string]any)["work_items"].([]orchestrator.WorkItem) {
			got = append(got, wi.ID)
		}
		return got
	}
	for _, tc := range []struct {
		args mcpWorkItemsArgs
		want []string
	}{
		{mcpWorkItemsArgs{}, []string{"WI-0004", "WI-0003", "WI-0002", "WI-0001"}},
		{mcpWorkItemsArgs{State: "Failed"}, []string{"WI-0004", "WI-0002", "WI-0001"}},
		{mcpWorkItemsArgs{State: "Failed", Env: "local"}, []string{"WI-0004", "WI-0001"}},
		{mcpWorkItemsArgs{Kind: "incident", Limit: 1}, []string{"WI-0002"}},
		{mcpWorkItemsArgs{Env: "nowhere"}, []string{}},
	} {
		if got := ids(tc.args); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%+v: %v, want %v", tc.args, got, tc.want)
		}
	}
}

func TestTheDataOfAnAnswerStaysValidJSONWithNoSecret(t *testing.T) {
	answer := map[string]any{"token": 7, "token_name": "laptop", "password": "hunter2xyz",
		"log": "connect with PGPASSWORD=s3cretvalue psql", "seq": int64(1) << 60,
		"keys":   []any{"sk-abcdefghijklmnopqrstuvwxyz", 3, true, nil},
		"nested": map[string]any{"api_key": "abc123def456", "count": 2.5}}
	text, err := mcpData(answer)
	if err != nil {
		t.Fatal(err)
	}
	got := unwrap(t, text).(map[string]any)
	for _, secret := range []string{"hunter2xyz", "s3cretvalue", "sk-abcdefghij", "abc123def"} {
		if strings.Contains(text, secret) {
			t.Errorf("the data shows the secret %s: %s", secret, text)
		}
	}
	if got["token"] != float64(7) || got["seq"] != float64(int64(1)<<60) ||
		got["nested"].(map[string]any)["count"] != 2.5 ||
		!strings.Contains(text, `"seq":1152921504606846976`) {
		t.Errorf("the numbers changed: %s", text)
	}
}

func TestTheDataOfAnAnswerHasNoSecretAndALimit(t *testing.T) {
	text, err := mcpData(map[string]string{"note": "token=abcdefgh12345678 <b>"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "abcdefgh12345678") || strings.Contains(text, "<b>") {
		t.Errorf("the data shows the secret or the tag: %s", text)
	}
	_, err = mcpData(strings.Repeat("x", mcpResultLimit))
	if err == nil || errorStatus(err) != http.StatusRequestEntityTooLarge ||
		!strings.Contains(err.Error(), "ask for less") {
		t.Errorf("an answer over the limit: %v", err)
	}
}

func TestTheRecordOfACallHoldsNoSecretValueAndAShortCleanClientName(t *testing.T) {
	type inputs struct {
		Env    string            `json:"env"`
		Values map[string]string `json:"values"`
		Note   string            `json:"note"`
	}
	got := mcpArguments(inputs{Env: "local", Values: map[string]string{"licence": "KEY-1",
		"admin-email": "x"}, Note: "password=hunter2abc"}, []string{"values"})
	want := map[string]any{"env": "local", "values": []string{"admin-email", "licence"},
		"note": "password=[REDACTED]"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the arguments of the record: %v, want %v", got, want)
	}
	if name := cleanName(" claude\ncode " + strings.Repeat("x", 200)); strings.ContainsAny(name,
		"\n") || len([]rune(name)) != mcpNameLimit || !strings.HasPrefix(name, "claudecode") {
		t.Errorf("the clean name is %q", name)
	}
}

func TestAResourceURIGivesTheValuesOfItsForm(t *testing.T) {
	for _, tc := range []struct {
		form, uri string
		want      map[string]string
	}{
		{"work-items/{id}", "clanker://work-items/WI-0001", map[string]string{"id": "WI-0001"}},
		{"work-items/{id}/plans/{layer}", "clanker://work-items/WI-0001/plans/50-app",
			map[string]string{"id": "WI-0001", "layer": "50-app"}},
		{"runbooks/{pack}/{name}", "clanker://runbooks/paperboat/db-backup",
			map[string]string{"pack": "paperboat", "name": "db-backup"}},
		{"work-items/{id}", "clanker://runbooks/WI-0001", nil},
		{"work-items/{id}", "https://work-items/WI-0001", nil},
		{"work-items/{id}", "clanker://work-items/WI-0001/more", nil},
	} {
		got, err := resourceValues(tc.form, tc.uri)
		if tc.want == nil {
			if err == nil || errorStatus(err) != http.StatusNotFound {
				t.Errorf("%s: %v, %v; want not found", tc.uri, got, err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, %v; want %v", tc.uri, got, err, tc.want)
		}
	}
}
