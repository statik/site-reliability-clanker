package api

import (
	"net/http"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/policy"
)

// approvalSettings is what a person sees of the approval settings: the file of the runbooks
// repository that holds them, and their values at the head of main.
type approvalSettings struct {
	Repository string `json:"repository"`
	File       string `json:"file"`
	// T3Approvers is the number of different people who approve a change of tier T3.
	T3Approvers int `json:"t3_approvers"`
	// OnePersonAlone is true when one person approves alone: one approver for tier T3.
	OnePersonAlone bool `json:"one_person_alone"`
	// MCPApproveTiers are the tiers that a person may approve through the MCP server.
	MCPApproveTiers []string `json:"mcp_approve_tiers"`
}

// getApprovalSettings answers the approval settings that the core reads now. A settings
// file that is not valid is an error, and the reason names the file.
func (s *Server) getApprovalSettings(*http.Request) (any, error) {
	settings, err := orchestrator.ApprovalSettings(s.Orch.Forge)
	if err != nil {
		return nil, err
	}
	return approvalSettings{Repository: orchestrator.RunbooksRepo, File: policy.ApprovalsPath,
		T3Approvers: settings.Required("T3"), OnePersonAlone: settings.OnePersonAlone(),
		MCPApproveTiers: settings.MCPTiers()}, nil
}
