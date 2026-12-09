package detect

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/permtable"
	"github.com/statik/site-reliability-clanker/internal/permtable/permtabletest"
	"github.com/statik/site-reliability-clanker/internal/store"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// movingClock is a clock that a test moves.
type movingClock struct{ now time.Time }

func (c *movingClock) Now() time.Time { return c.now }

var applyEnded = time.Date(2026, 12, 2, 10, 30, 0, 0, time.UTC)

// trailTable lists the calls of the applier of 20-cluster that the tests expect.
const trailTable = `
entries:
  - layer: 20-cluster
    roles: [applier]
    resource: aws_eks_cluster
    phases: [create]
    actions: [eks:CreateCluster, eks:Describe*]
    arn: "*"
    source: [test]
`

// trailFixture is a detector whose hook reads the fake CloudTrail, with one apply of
// 20-cluster of WI-0007 that ended at applyEnded.
type trailFixture struct {
	detector *Detector
	clock    *movingClock
	trail    *permtabletest.CloudTrail
	queries  []TrailQuery
}

func newTrailFixture(t *testing.T, events ...types.Event) *trailFixture {
	t.Helper()
	db := storetest.Open(t)
	f := forge.New(db)
	code := fstest.MapFS{permtable.Path: {Data: []byte(trailTable)}}
	if err := f.Seed(orchestrator.PlatformRepo, map[string]fs.FS{".": code},
		"Seed platform"); err != nil {
		t.Fatal(err)
	}
	commit, err := f.Head(orchestrator.PlatformRepo, "main")
	if err != nil {
		t.Fatal(err)
	}
	fixture := &trailFixture{clock: &movingClock{now: applyEnded},
		trail: &permtabletest.CloudTrail{Events: events}}
	fixture.detector = &Detector{DB: db, Audit: audit.New(db, fixture.clock), Forge: f,
		Clock: fixture.clock, Trail: fixture.read}
	if _, err := db.Exec(`INSERT INTO trail_checks (job, work_item, env, layer, grant_id,
		commit_sha, started_at, ended_at, due_at, state) VALUES (12, 'WI-0007', 'sandbox',
		'20-cluster', 'G-1', $1, $2, $3, $4, 'waiting')`, commit,
		store.FormatTime(applyEnded.Add(-20*time.Minute)), store.FormatTime(applyEnded),
		store.FormatTime(applyEnded.Add(orchestrator.TrailDelay))); err != nil {
		t.Fatal(err)
	}
	return fixture
}

// read is the hook Trail: it reads the fake CloudTrail for the session of the grant.
func (f *trailFixture) read(ctx context.Context, q TrailQuery) ([]permtable.Call, error) {
	f.queries = append(f.queries, q)
	return permtable.Trail{CloudTrail: f.trail,
		Pause: func(context.Context, time.Duration) error { return nil }}.Calls(ctx,
		q.WorkItem+"-"+q.Grant, q.From, q.To)
}

// check moves the clock to after the end of the apply and reads the trails that are due.
func (f *trailFixture) check(t *testing.T, after time.Duration) {
	t.Helper()
	f.clock.now = applyEnded.Add(after)
	if err := f.detector.CheckTrails(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// state returns the state, the number of attempts and the error of the trail check.
func (f *trailFixture) state(t *testing.T) (string, int, string) {
	t.Helper()
	var state, reason string
	var attempts int
	if err := f.detector.DB.QueryRow(`SELECT state, attempts, error FROM trail_checks
		WHERE job = 12`).Scan(&state, &attempts, &reason); err != nil {
		t.Fatal(err)
	}
	return state, attempts, reason
}

func TestTheTrailOfAnApplyIsReadOnlyAfterTheDelayOfCloudTrail(t *testing.T) {
	f := newTrailFixture(t, permtabletest.Event("eks.amazonaws.com", "CreateCluster", "", ""))
	f.check(t, orchestrator.TrailDelay-time.Second)
	if len(f.queries) != 0 {
		t.Fatalf("queries %+v before the delay of CloudTrail", f.queries)
	}
	f.check(t, orchestrator.TrailDelay)
	if len(f.queries) != 1 {
		t.Fatalf("%d queries once the delay passed, want 1", len(f.queries))
	}
	wantApplyQuery(t, f.queries[0])
	if state, _, _ := f.state(t); state != "done" {
		t.Errorf("state %s, want done", state)
	}
	f.check(t, 2*orchestrator.TrailDelay)
	if len(f.queries) != 1 {
		t.Errorf("a done check was read again")
	}
}

func TestAnActionThatTheTableDoesNotListBecomesAFindingWithItsEvent(t *testing.T) {
	f := newTrailFixture(t,
		permtabletest.Event("eks.amazonaws.com", "CreateCluster", "", ""),
		permtabletest.Event("eks.amazonaws.com", "DescribeCluster", "", ""),
		permtabletest.Event("iam.amazonaws.com", "PassRole", "eks.amazonaws.com", ""),
		permtabletest.Event("iam.amazonaws.com", "PassRole", "eks.amazonaws.com", ""),
		permtabletest.Event("sts.amazonaws.com", "GetCallerIdentity", "", ""))
	f.check(t, orchestrator.TrailDelay)
	findings, err := f.detector.Findings()
	if err != nil || len(findings) != 1 {
		t.Fatalf("findings %+v, %v; want iam:PassRole only", findings, err)
	}
	wantGapFinding(t, findings[0])
	events, err := f.detector.Audit.Query(audit.Filter{WorkItem: "WI-0007"})
	if err != nil || len(events) == 0 || events[len(events)-1].Type != "trail.checked" {
		t.Fatalf("events %+v, %v; want trail.checked", events, err)
	}
}

// wantApplyQuery checks that a query asks for the session of the grant of the apply, from a
// minute before the apply to a minute after it.
func wantApplyQuery(t *testing.T, q TrailQuery) {
	t.Helper()
	if q.WorkItem != "WI-0007" || q.Grant != "G-1" ||
		!q.From.Equal(applyEnded.Add(-21*time.Minute)) ||
		!q.To.Equal(applyEnded.Add(time.Minute)) {
		t.Errorf("query %+v; want the grant and the time of the apply with a minute around",
			q)
	}
}

// wantGapFinding checks the finding of iam:PassRole that EKS called for the applier.
func wantGapFinding(t *testing.T, finding Finding) {
	t.Helper()
	want := "The apply of 20-cluster for WI-0007 called iam:PassRole, which the permission " +
		"table does not list (eks.amazonaws.com called it with the rights of the applier)"
	if finding.Title != want || finding.Detector != TrailDetector ||
		finding.Key != "permission-table-gap:sandbox:20-cluster:iam:PassRole" {
		t.Errorf("finding %+v; want the title %q", finding, want)
	}
	wantGapDetail(t, finding)
}

// wantGapDetail checks the detail of the finding of iam:PassRole and that it stays open.
func wantGapDetail(t *testing.T, finding Finding) {
	t.Helper()
	event, _ := finding.Detail["event"].(map[string]any)
	if finding.Detail["work_item"] != "WI-0007" || finding.Detail["calls"] != float64(2) ||
		event["invoked_by"] != "eks.amazonaws.com" || event["event_name"] != "PassRole" {
		t.Errorf("detail %v; want the work item, the two calls and the event", finding.Detail)
	}
	// The work item that handles the finding is the change that adds the action to the
	// table, so the finding stays open after the apply.
	if finding.WorkItem != "" || finding.State != "open" {
		t.Errorf("finding of work item %q in state %s; want an open finding without one",
			finding.WorkItem, finding.State)
	}
}

func TestAnActionThatTheTableOnMainListsIsNoGap(t *testing.T) {
	f := newTrailFixture(t, permtabletest.Event("eks.amazonaws.com", "TagResource", "", ""))
	if _, err := f.detector.Forge.Commit(forge.CommitRequest{Repo: orchestrator.PlatformRepo,
		Branch: "main", Author: "test", Message: "List TagResource",
		Files: map[string]string{permtable.Path: strings.Replace(trailTable,
			"eks:Describe*]", "eks:Describe*, eks:TagResource]", 1)}}); err != nil {
		t.Fatal(err)
	}
	f.check(t, orchestrator.TrailDelay)
	if findings, err := f.detector.Findings(); err != nil || len(findings) != 0 {
		t.Fatalf("findings %+v, %v; main lists the action", findings, err)
	}
}

func TestATrailWithoutACallYetIsReadAgainLater(t *testing.T) {
	f := newTrailFixture(t)
	f.check(t, orchestrator.TrailDelay)
	if state, attempts, reason := f.state(t); state != "waiting" || attempts != 1 ||
		!strings.Contains(reason, "no call of the session yet") {
		t.Fatalf("state %s, %d attempts, %q; want another lookup later", state, attempts,
			reason)
	}
	f.check(t, orchestrator.TrailDelay+time.Minute)
	if len(f.queries) != 1 {
		t.Fatalf("%d queries; the next lookup is TrailDelay later", len(f.queries))
	}
	f.trail.Events = []types.Event{permtabletest.Event("eks.amazonaws.com", "Untagged", "", "")}
	f.check(t, 2*orchestrator.TrailDelay)
	if findings, _ := f.detector.Findings(); len(findings) != 1 || len(f.queries) != 2 {
		t.Fatalf("%d queries, findings %+v; want the late call found", len(f.queries), findings)
	}
}

func TestATrailThatCannotBeReadFailsAfterTheLastAttempt(t *testing.T) {
	f := newTrailFixture(t)
	f.trail.Fail = errors.New("AccessDeniedException: no cloudtrail:LookupEvents")
	for attempt := range trailAttempts {
		f.check(t, time.Duration(attempt+1)*orchestrator.TrailDelay)
	}
	state, attempts, reason := f.state(t)
	if state != "failed" || attempts != trailAttempts || !strings.Contains(reason,
		"no cloudtrail:LookupEvents") {
		t.Fatalf("state %s, %d attempts, %q; want failed with the error", state, attempts,
			reason)
	}
	events, _ := f.detector.Audit.Query(audit.Filter{WorkItem: "WI-0007"})
	if len(events) != 1 || events[0].Type != "trail.check_failed" {
		t.Fatalf("events %+v; want one trail.check_failed", events)
	}
}
