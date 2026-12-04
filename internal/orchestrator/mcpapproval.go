package orchestrator

import (
	"context"
	"fmt"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/policy"
)

// An approval through the MCP server (docs/MCP.md) is the approval of the person of the
// token, under the rules of an approval in the dashboard. Two rules come first. The
// approval settings must name the tier of the work item in mcp_approve_tiers. And the
// person must not have asked for the work item through MCP: else the AI client of a person
// who approves alone could start work through MCP and approve it there. The name of the
// client does not count for this rule, because the client gives it.

// MCPPlatform is the platform in the origin of a decision through the MCP server, and in the
// requested_via of a work item that a person asked for through it.
const MCPPlatform = "mcp"

// RequestedVia says that a person asked for a work item through the MCP server, and with
// which client. The event workitem.created of the work item records it as requested_via.
type RequestedVia struct {
	Platform string `json:"platform"`
	Client   string `json:"client"`
	Person   string `json:"person"`
}

// requestedViaKey keys the RequestedVia of a request in its context.
type requestedViaKey struct{}

// WithRequestedVia returns a context in which the work that a request starts records that
// the person asked for it through the MCP server.
func WithRequestedVia(ctx context.Context, via RequestedVia) context.Context {
	return context.WithValue(ctx, requestedViaKey{}, via)
}

// RequestedViaOf returns the RequestedVia of a context, or nil for a request of the
// dashboard or of the core itself.
func RequestedViaOf(ctx context.Context) *RequestedVia {
	via, ok := ctx.Value(requestedViaKey{}).(RequestedVia)
	if !ok {
		return nil
	}
	return &via
}

// record returns the value of requested_via in the event workitem.created.
func (v RequestedVia) record() map[string]any {
	return map[string]any{"platform": v.Platform, "client": v.Client, "person": v.Person}
}

// requestedThroughMCPBy reports whether the person asked for the work item through the MCP
// server, as its event workitem.created records it.
func (o *Orchestrator) requestedThroughMCPBy(id, person string) (bool, error) {
	events, err := o.Audit.Query(audit.Filter{WorkItem: id, Types: []string{"workitem.created"},
		Limit: 1})
	if err != nil {
		return false, fmt.Errorf("read how %s was asked for: %w", id, err)
	}
	if len(events) == 0 {
		return false, nil
	}
	via, _ := events[0].Data["requested_via"].(map[string]any)
	return via["platform"] == MCPPlatform && via["person"] == person, nil
}

// MCPApprovalRefusal says why a person may not approve a work item through the MCP server,
// or is "" when the person may: the approval settings name the tier of the work item in
// mcp_approve_tiers, and the person did not ask for it through MCP. The other rules of an
// approval apply after it, as in the dashboard.
func (o *Orchestrator) MCPApprovalRefusal(wi WorkItem, person string) (string, error) {
	settings, err := ApprovalSettings(o.Forge)
	if err != nil {
		return "", err
	}
	if !settings.MCPApproves(wi.Tier) {
		return mcpTierRefusal(settings.MCPTiers(), wi.Tier), nil
	}
	asked, err := o.requestedThroughMCPBy(wi.ID, person)
	if err != nil {
		return "", err
	}
	if asked {
		return fmt.Sprintf("you asked for %s through MCP, so its approval is not given "+
			"through MCP: an AI client must not approve the work that it started", wi.ID), nil
	}
	return "", nil
}

// mcpTierRefusal says that the approval settings do not let a person approve the tier
// through MCP.
func mcpTierRefusal(allowed []string, tier string) string {
	if len(allowed) == 0 {
		return "approvals are not given through MCP, so that an AI client cannot approve a " +
			"change without you"
	}
	what := "a work item with no tier yet"
	if tier != "" {
		what = "tier " + tier
	}
	return fmt.Sprintf("approvals of %s are not given through MCP: the approval settings "+
		"(%s) allow only %s", what, policy.ApprovalsPath, strings.Join(allowed, ", "))
}

// checkMCPDecision refuses an approval through the MCP server that MCPApprovalRefusal
// refuses. The MCP server checks the same rule before it calls the route, to name the page
// where the person approves; this check holds under the lock of the decisions.
func (o *Orchestrator) checkMCPDecision(wi WorkItem, user User, d Decision) error {
	if d.Decision != "approve" || d.Origin["platform"] != MCPPlatform {
		return nil
	}
	reason, err := o.MCPApprovalRefusal(wi, user.Name)
	if err != nil {
		return fmt.Errorf("%w: who may approve %s through MCP is not known: %v", ErrConflict,
			wi.ID, err)
	}
	if reason != "" {
		return fmt.Errorf("%w: %s", ErrForbidden, reason)
	}
	return nil
}
