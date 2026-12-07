package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/dispatch"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/sim"
	"github.com/statik/site-reliability-clanker/internal/store/storetest"
)

// refusingVerifier starts no runner and refuses the proof of each first fetch, as the
// launcher on Google Cloud refuses an ID token of another runner account.
type refusingVerifier struct{ tokenLauncher }

func (refusingVerifier) Verify(context.Context, string, *http.Request) error {
	return errors.New("the ID token names another runner account")
}

func TestAFetchThatTheVerifierRefusesIsInTheAuditLogWithoutTheIDToken(t *testing.T) {
	db := storetest.Open(t)
	clock, err := sim.NewClock(db)
	if err != nil {
		t.Fatal(err)
	}
	log := audit.New(db, clock)
	launcher := refusingVerifier{make(tokenLauncher, 1)}
	d := dispatch.New(launcher)
	d.Refused = recordRefusal(log)
	server := httptest.NewServer(d.Handler())
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_, _ = d.Run(ctx, jobspec.Job{Spec: jobspec.Spec{Kind: jobspec.KindApply,
			Env: "example", Cloud: "gcp", Layer: "30-data", CheckoutID: "WI-0009/abc"}})
	}()
	token := <-launcher.tokenLauncher
	request, err := http.NewRequest(http.MethodGet, server.URL+"/runner/v1/job", nil)
	if err != nil {
		t.Fatal(err)
	}
	const idToken = "eyJhbGciOiJSUzI1NiJ9.id-token-of-the-planner.signature"
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set(jobspec.RunnerIdentityHeader, idToken)
	request.Header.Set(jobspec.RunnerExecutionHeader, "applier-30-x2k9p")
	request.Header.Set("X-Forwarded-For", "10.20.0.7, 10.128.0.10")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden ||
		response.Header.Get(jobspec.RunnerKeyHeader) != "" {
		t.Fatalf("a refused first fetch got status %d and a runner key: %t, want 403 and none",
			response.StatusCode, response.Header.Get(jobspec.RunnerKeyHeader) != "")
	}
	events, err := log.Query(audit.Filter{Types: []string{"runner.refused"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("the audit log has %d refusals, want 1: %+v", len(events), events)
	}
	event := events[0]
	remote, _ := event.Data["remote"].(string)
	if event.Layer != "30-data" || event.Data["request"] != "GET /runner/v1/job" ||
		event.Data["reason"] != "the first fetch of the job does not come from the runner "+
			"that the core started: the ID token names another runner account" ||
		!strings.HasSuffix(remote, " (X-Forwarded-For: 10.20.0.7, 10.128.0.10)") {
		t.Errorf("event = %+v", event)
	}
	text := event.Summary + fmt.Sprint(event.Data)
	if strings.Contains(text, token) || strings.Contains(text, "id-token-of-the-planner") {
		t.Errorf("the event holds the job token or the ID token: %+v", event)
	}
}
