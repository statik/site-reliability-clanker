package monitor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack/packtest"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// silentFor is a transport that gives no answer to the first tries requests, as a new load
// balancer does while it checks its targets for the first time, and then passes the
// requests on.
type silentFor struct {
	tries int
	seen  int
}

func (s *silentFor) RoundTrip(r *http.Request) (*http.Response, error) {
	s.seen++
	if s.seen <= s.tries {
		return nil, errors.New("dial tcp: i/o timeout")
	}
	return http.DefaultTransport.RoundTrip(r)
}

// silentDeployment returns a monitor of the second pack whose application is healthy but
// gives no answer to the first tries requests, with short waits.
func silentDeployment(t *testing.T, tries int) (*Monitor, *silentFor) {
	t.Helper()
	m, _ := deployed(t, packtest.Second(t), map[string]int{"/api/healthz": 200,
		"/v2/berths": 200})
	silent := &silentFor{tries: tries}
	m.client = &http.Client{Transport: silent, Timeout: time.Second}
	m.verifyWait, m.verifyPause = 100*time.Millisecond, 5*time.Millisecond
	return m, silent
}

var firstDeployment = orchestrator.WorkItem{Env: "local", Kind: orchestrator.KindBlankSlate}

func TestAFirstDeploymentWaitsForTheFirstAnswerOfTheAddress(t *testing.T) {
	m, silent := silentDeployment(t, 30)
	m.firstAnswerWait = 5 * time.Second
	result, err := m.Verify(context.Background(), firstDeployment)
	if err != nil || !result.OK {
		t.Fatalf("Verify: %+v, %v", result, err)
	}
	if silent.seen <= 30 {
		t.Errorf("%d requests; the address answered only after 30", silent.seen)
	}
	checks := strings.Join(result.Checks, "; ")
	for _, want := range []string{"the address of the application answered after",
		"check ready answers 200", "running version is 3.4.0"} {
		if !strings.Contains(checks, want) {
			t.Errorf("the checks do not have %q: %s", want, checks)
		}
	}
}

func TestAFirstDeploymentWhoseAddressNeverAnswersFailsWithWhatItWaitedFor(t *testing.T) {
	m, _ := silentDeployment(t, 1<<30)
	m.firstAnswerWait = 50 * time.Millisecond
	result, err := m.Verify(context.Background(), firstDeployment)
	want := "the address of the application gave no answer for 0 s; a new load balancer " +
		"can take several minutes"
	if err != nil || result.OK || result.Reason != want {
		t.Errorf("Verify: %+v, %v; want the reason %q", result, err, want)
	}
}

func TestOtherWorkDoesNotWaitForTheFirstAnswer(t *testing.T) {
	m, _ := silentDeployment(t, 1<<30)
	m.firstAnswerWait = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := m.Verify(ctx, orchestrator.WorkItem{Env: "local", Kind: "app-upgrade"})
	if err != nil || result.OK || !strings.Contains(result.Reason, "check ready got no answer") {
		t.Errorf("Verify: %+v, %v; want the failure of the checks within verifyWait",
			result, err)
	}
}

func TestTheWaitForTheFirstAnswerEndsWithItsContext(t *testing.T) {
	m, _ := silentDeployment(t, 1<<30)
	m.firstAnswerWait = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := m.Verify(ctx, firstDeployment)
	if err == nil || !strings.Contains(err.Error(), "stopped while it waited") {
		t.Errorf("Verify after the end of its context: %v", err)
	}
}

func TestARedirectIsAnAnswer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,
		r *http.Request) {
		http.Redirect(w, r, "http://unreachable.invalid/sign-in", http.StatusFound)
	}))
	t.Cleanup(server.Close)
	m := &Monitor{client: &http.Client{Timeout: time.Second}}
	if answered, err := m.answers(context.Background(), server.URL); err != nil || !answered {
		t.Errorf("answers to a redirect: %v, %v", answered, err)
	}
}

func TestAnAddressThatIsNotAURLFailsAtOnce(t *testing.T) {
	m, _ := silentDeployment(t, 0)
	m.firstAnswerWait = time.Hour
	err := store.SetLayerOutputs(m.DB, "local", m.App.Layer, map[string]any{
		m.App.URLOutput: "http://[::1", m.App.VersionVariable: "3.4.0"}, "then")
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Verify(context.Background(), firstDeployment)
	if err == nil || !strings.Contains(err.Error(), "is not a URL") {
		t.Errorf("Verify with an address that is not a URL: %v", err)
	}
}

func TestWaitTextUsesMinutesOnlyForWholeMinutes(t *testing.T) {
	for wait, want := range map[time.Duration]string{10 * time.Minute: "10 minutes",
		90 * time.Second: "90 s", time.Minute: "60 s", 221500 * time.Millisecond: "222 s"} {
		if got := waitText(wait); got != want {
			t.Errorf("waitText(%s) = %q, want %q", wait, got, want)
		}
	}
}
