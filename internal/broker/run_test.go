package broker_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/policy"
)

// runRequest is the grant of a run of a runbook that carol asked for.
func runRequest(tier string, approvers ...string) broker.Request {
	return broker.Request{WorkItem: "WI-0001", Env: "local", Layer: "runbook",
		Kind: broker.KindRunbook, Commit: "9f3c1e7", Tier: tier, Approvers: approvers,
		Requester: "carol", Duration: 15 * time.Minute}
}

func TestTheGrantOfARunNeedsAStandingApprovalOrEnoughApprovers(t *testing.T) {
	cases := []struct {
		name      string
		approvals func() (policy.Approvals, error)
		request   broker.Request
		wantErr   string
	}{
		{"a standing approval", nil, runRequest("T1", "standing:alice"), ""},
		{"a standing approval and an approver", nil,
			runRequest("T1", "standing:alice", "bob"), "together with other approvers"},
		{"a decided run of tier T1 with no approver", nil, runRequest("T1"),
			`needs 1 approvers besides "carol"`},
		{"the person who asked alone", nil, runRequest("T1", "carol"),
			`needs 1 approvers besides "carol", who asked for it; got 0`},
		{"another approver", nil, runRequest("T1", "alice"), ""},
		{"tier T3, the person who asked and one other", settings(t, `{"t3_approvers": 2}`),
			runRequest("T3", "carol", "alice"), `needs 2 approvers besides "carol"`},
		{"tier T3, two others", settings(t, `{"t3_approvers": 2}`),
			runRequest("T3", "alice", "bob"), ""},
		{"one person alone, the person who asked", settings(t, `{"t3_approvers": 1}`),
			runRequest("T1", "carol"), ""},
		{"one person alone, no approver", settings(t, `{"t3_approvers": 1}`),
			runRequest("T3"), "needs 1 approvers, got 0"},
		{"settings that cannot be read", func() (policy.Approvals, error) {
			return policy.Approvals{}, errors.New("the file is not valid")
		}, runRequest("T1", "alice"), "is not known"},
	}
	for _, tc := range cases {
		b, _ := newBrokerWithApprovals(t, nil, tc.approvals)
		_, err := b.Issue(tc.request)
		if tc.wantErr == "" && err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%s: want an error with %q, got %v", tc.name, tc.wantErr, err)
		}
	}
}
