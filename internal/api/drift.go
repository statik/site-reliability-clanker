package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/statik/site-reliability-clanker/internal/drift"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// The drift of an environment (docs/PLAN.md section 5.8, docs/API.md): run a drift check
// now, read the rules of drift, keep a difference in the code, and delegate keys or Secrets
// to another tool or take them back. Each change of the rules is a work item with a pull
// request; an approver or an admin asks for it.

// ruleEntry is an entry of the rules of drift with the people who approved it: the
// approvers of the work item that added it.
type ruleEntry struct {
	Kind      string   `json:"kind"`
	Entry     any      `json:"entry"`
	Approvers []string `json:"approvers"`
}

// postDriftCheck starts a drift check of the environment now and answers with its work
// item. The plans run in the background.
func (s *Server) postDriftCheck(r *http.Request) (any, error) {
	user, err := s.requireRole(r, "approver", "admin")
	if err != nil {
		return nil, err
	}
	env, err := s.packEnv(r.PathValue("env"))
	if err != nil {
		return nil, err
	}
	wi, err := s.Detector.NewDriftCheck(env, user.Name, user.Display+" ran the drift check")
	if err != nil {
		return nil, badRequest("%v", err)
	}
	s.background("drift check "+wi.ID, func(ctx context.Context) error {
		_, err := s.Detector.RunDriftCheck(ctx, wi)
		return err
	})
	return map[string]any{"work_item": wi.ID}, nil
}

// getDrift returns the rules of drift of the environment on main, each entry with its
// approvers.
func (s *Server) getDrift(r *http.Request) (any, error) {
	env, err := s.packEnv(r.PathValue("env"))
	if err != nil {
		return nil, err
	}
	rules, err := s.Orch.Rules(env, "main")
	if err != nil {
		return nil, err
	}
	entries := []ruleEntry{}
	for _, k := range rules.Keep {
		approvers, err := s.Orch.WorkItemApprovers(k.WorkItem)
		if err != nil {
			return nil, err
		}
		entries = append(entries, ruleEntry{Kind: "keep", Entry: k, Approvers: approvers})
	}
	for _, d := range rules.Delegate {
		approvers, err := s.Orch.WorkItemApprovers(d.WorkItem)
		if err != nil {
			return nil, err
		}
		entries = append(entries, ruleEntry{Kind: "delegate", Entry: d, Approvers: approvers})
	}
	return map[string]any{"env": env, "file": drift.Path(env), "rules": entries}, nil
}

// keepRequest asks to keep differences of a drift check in the code.
type keepRequest struct {
	WorkItem    string   `json:"work_item"`
	Differences []string `json:"differences"`
	Reason      string   `json:"reason"`
}

func (s *Server) postDriftKeep(r *http.Request) (any, error) {
	user, err := s.requireRole(r, "approver", "admin")
	if err != nil {
		return nil, err
	}
	env, err := s.packEnv(r.PathValue("env"))
	if err != nil {
		return nil, err
	}
	var req keepRequest
	if err := decodeBody(r, &req); err != nil {
		return nil, err
	}
	wi, err := s.Orch.KeepDrift(r.Context(), env, req.WorkItem, user.Name, req.Reason,
		req.Differences)
	if err != nil {
		return nil, err
	}
	return map[string]any{"work_item": wi.ID, "pr": wi.PRID}, nil
}

func (s *Server) postDelegation(r *http.Request) (any, error) {
	user, err := s.requireRole(r, "approver", "admin")
	if err != nil {
		return nil, err
	}
	env, err := s.packEnv(r.PathValue("env"))
	if err != nil {
		return nil, err
	}
	var req orchestrator.DelegationRequest
	if err := decodeBody(r, &req); err != nil {
		return nil, err
	}
	wi, err := s.Orch.Delegate(r.Context(), env, user.Name, req)
	if err != nil {
		return nil, err
	}
	return map[string]any{"work_item": wi.ID, "pr": wi.PRID}, nil
}

// removeRequest gives the reason to take back a delegation.
type removeRequest struct {
	Reason string `json:"reason"`
}

func (s *Server) deleteDelegation(r *http.Request) (any, error) {
	user, err := s.requireRole(r, "approver", "admin")
	if err != nil {
		return nil, err
	}
	env, err := s.packEnv(r.PathValue("env"))
	if err != nil {
		return nil, err
	}
	var req removeRequest
	if err := decodeBody(r, &req); err != nil {
		return nil, err
	}
	wi, err := s.Orch.RemoveDelegation(r.Context(), env, user.Name, r.PathValue("work_item"),
		req.Reason)
	if err != nil {
		return nil, err
	}
	return map[string]any{"work_item": wi.ID, "pr": wi.PRID}, nil
}

// addDrift adds the drift report of a drift check to the page of its work item, with the
// approvers of each delegation that it names.
func (s *Server) addDrift(detail map[string]any, wi orchestrator.WorkItem) error {
	if wi.Kind != orchestrator.KindDrift {
		return nil
	}
	report, found, err := s.Orch.DriftReport(wi.ID)
	if err != nil || !found {
		return err
	}
	approvers := map[string][]string{}
	for _, d := range report.Delegated {
		if _, known := approvers[d.WorkItem]; known || d.WorkItem == "" {
			continue
		}
		if approvers[d.WorkItem], err = s.Orch.WorkItemApprovers(d.WorkItem); err != nil {
			return err
		}
	}
	detail["drift"] = map[string]any{"report": report, "approvers": approvers,
		"keepable": slices.ContainsFunc(report.Unexpected, func(d drift.Difference) bool {
			return d.Keepable
		})}
	return nil
}
