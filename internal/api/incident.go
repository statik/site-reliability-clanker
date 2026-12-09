package api

import (
	"context"
	"net/http"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/runbook"
)

// incidentOffer says whether a person can act on an incident now, which roles may, and the
// routine runbooks that can run for it.
type incidentOffer struct {
	orchestrator.ActionCheck
	Roles []string `json:"roles"`
	// Runbooks are the runbooks of tier T1 with a standing approval. It is empty when no
	// action is possible.
	Runbooks []runbook.Definition `json:"runbooks"`
}

// addIncident adds what the page of an incident needs for its actions. A work item of
// another kind adds nothing.
func (s *Server) addIncident(detail map[string]any, wi orchestrator.WorkItem) error {
	if wi.Kind != orchestrator.KindIncident {
		return nil
	}
	offer := incidentOffer{ActionCheck: orchestrator.CheckIncident(wi),
		Roles: orchestrator.IncidentRoles, Runbooks: []runbook.Definition{}}
	if offer.Possible {
		routine, err := s.Orch.RoutineRunbooks(s.Orch.IncidentPack(wi))
		if err != nil {
			return err
		}
		offer.Runbooks = routine
	}
	detail["incident"] = offer
	return nil
}

// postResolveIncident ends an incident that needs a human as Done, with the note of the
// person.
func (s *Server) postResolveIncident(r *http.Request) (any, error) {
	user, err := s.currentUser(r)
	if err != nil {
		return nil, err
	}
	var body struct {
		Note string `json:"note"`
	}
	if err := decodeBody(r, &body); err != nil {
		return nil, err
	}
	return s.Orch.ResolveIncident(r.PathValue("id"), user, body.Note)
}

// postIncidentRunbook starts a routine runbook for an incident that needs a human, on the
// environment of the incident and under the standing approval of the runbook. The runbook
// runs in the background as its own work item, and the answer is the incident at once.
func (s *Server) postIncidentRunbook(r *http.Request) (any, error) {
	user, err := s.currentUser(r)
	if err != nil {
		return nil, err
	}
	var body struct {
		Runbook string            `json:"runbook"`
		Params  map[string]string `json:"params"`
	}
	if err := decodeBody(r, &body); err != nil {
		return nil, err
	}
	incident, err := s.Orch.CheckIncidentRunbook(r.PathValue("id"), user, body.Runbook,
		body.Params)
	if err != nil {
		return nil, err
	}
	req := s.Orch.IncidentRunbookRequest(incident, user, body.Runbook, body.Params)
	s.background("runbook "+body.Runbook+" for "+incident.ID,
		func(ctx context.Context) error {
			_, err := s.Orch.RunRunbook(ctx, req)
			return err
		})
	return incident, nil
}

// postIncidentDebugSession opens a read-only debug session for an incident that needs a
// human, and answers with the work item of the session at once.
func (s *Server) postIncidentDebugSession(r *http.Request) (any, error) {
	user, err := s.currentUser(r)
	if err != nil {
		return nil, err
	}
	session, err := s.Orch.OpenIncidentDebugSession(r.PathValue("id"), user)
	if err != nil {
		return nil, err
	}
	s.runDebugSession(session, user, "why "+r.PathValue("id")+" needs a human")
	return session, nil
}

// postIncidentChange hands an incident that needs a human to the Author, which drafts a pull
// request in the background. The answer is the incident at once; the incident records the
// change, or why the Author proposed none.
func (s *Server) postIncidentChange(r *http.Request) (any, error) {
	user, err := s.currentUser(r)
	if err != nil {
		return nil, err
	}
	var body struct {
		Note string `json:"note"`
	}
	if err := decodeBody(r, &body); err != nil {
		return nil, err
	}
	incident, request, err := s.Orch.RequestIncidentChange(r.PathValue("id"), user, body.Note)
	if err != nil {
		return nil, err
	}
	via := orchestrator.RequestedViaOf(r.Context())
	s.background("propose a change for "+incident.ID, func(ctx context.Context) error {
		// The change records that the person asked for it through the MCP server.
		if via != nil {
			ctx = orchestrator.WithRequestedVia(ctx, *via)
		}
		// ProposeChange records its failure on the incident as agent.failed.
		_ = s.Agent.ProposeChange(ctx, incident, request)
		return nil
	})
	return incident, nil
}
