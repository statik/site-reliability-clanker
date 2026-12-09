package api

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// The approval rule of the MCP server: a client approves through the route of the
// dashboard, as the person of its token, only a work item whose tier the approval settings
// name in mcp_approve_tiers (by default T1, T2 and T3), and never a work item that the same
// person asked for through MCP. Then the rules of the dashboard hold: the role, the state,
// the rule of the person who asked for a run, the rule of the author and the number of
// approvers of the tier. A client can also reject a work item or request changes, with a
// comment. A refused approval names the page of the dashboard where the person approves.

// decisionRoute is the route of a decision on a work item.
const decisionRoute = "POST /api/v1/work-items/{id}/decision"

type mcpDecisionArgs struct {
	WorkItem string `json:"work_item" jsonschema:"the ID of a work item that waits for a decision"`
	Decision string `json:"decision" jsonschema:"approve, reject or request_changes"`
	Comment  string `json:"comment,omitempty" jsonschema:"why; a reject needs one"`
}

// mcpOriginKey keys the origin of a call of a route in its context. Only the MCP server
// sets it: a request from outside the core cannot.
type mcpOriginKey struct{}

// callOrigin returns the origin of a call of a route by the MCP server, or nil for a
// request of the dashboard or another program.
func callOrigin(ctx context.Context) map[string]string {
	origin, _ := ctx.Value(mcpOriginKey{}).(map[string]string)
	return origin
}

// origin says where a call comes from, for the audit event of a decision.
func (c mcpCaller) origin() map[string]string {
	origin := map[string]string{"platform": orchestrator.MCPPlatform, "client": "unknown"}
	if c.client != nil {
		origin["client"], origin["client_version"] = cleanName(c.client.Name),
			cleanName(c.client.Version)
	}
	if c.token != nil {
		origin["credential"], origin["credential_name"] = strconv.FormatInt(c.token.Number,
			10), c.token.Name
	}
	return origin
}

// addDecisionTool adds the tool that approves or rejects a work item, or requests changes.
func (m *mcpServer) addDecisionTool(server *mcp.Server) {
	t := mcpTool{name: "decide_work_item", title: "Decide on a work item",
		route: decisionRoute, destructive: true,
		description: "Approve a work item that waits for a decision, reject it, or request " +
			"changes, with a comment. Needs the role approver or admin. An approval counts " +
			"as yours. It is refused for a tier that the approval settings do not allow " +
			"through MCP, and for a work item that you asked for through MCP; the refusal " +
			"names the page of the dashboard where you approve."}
	m.tools = append(m.tools, t)
	tool := &mcp.Tool{Name: t.name, Title: t.title, Description: t.description,
		Annotations: t.annotations()}
	mcp.AddTool(server, tool, func(ctx context.Context, req *mcp.CallToolRequest,
		in mcpDecisionArgs) (*mcp.CallToolResult, any, error) {
		c, err := m.caller(req.Extra, req.ClientInfo())
		if err != nil {
			return mcpText("", err), nil, nil
		}
		text, err := m.decide(ctx, c, in)
		m.record(c, "mcp.tool_called", mcpRecord{field: "tool", name: t.name,
			arguments: mcpArguments(in, nil), err: err})
		return mcpText(text, err), nil, nil
	})
}

// decide gives a decision to the route of the dashboard, which checks the role, the state,
// the comment and the rules of the approvers. An approval that the MCP rules refuse does not
// reach the route.
func (m *mcpServer) decide(ctx context.Context, c mcpCaller, a mcpDecisionArgs) (string,
	error) {
	// Each spelling of approve is checked here; the route accepts only "approve".
	if strings.EqualFold(strings.TrimSpace(a.Decision), "approve") {
		if err := m.checkApproval(c, a.WorkItem); err != nil {
			return "", err
		}
	}
	call := mcpCall{path: map[string]string{"id": a.WorkItem},
		body: map[string]any{"decision": a.Decision, "comment": a.Comment}}
	return m.run(ctx, c, decisionRoute, call, func(value any) (any, error) {
		return value, nil
	})
}

// checkApproval refuses an approval through MCP that the approval settings do not allow,
// or of a work item that the person asked for through MCP. The refusal is an event of the
// work item, so its page shows that a client tried, and it says where the person approves.
func (m *mcpServer) checkApproval(c mcpCaller, id string) error {
	if err := checkPathValue("work_item", id); err != nil {
		return err
	}
	wi, err := m.api.Orch.Get(id)
	if err != nil {
		return notFound(err)
	}
	refusal, err := m.api.Orch.MCPApprovalRefusal(wi, c.user.Name)
	if err != nil || refusal == "" {
		return err
	}
	valid, required, err := m.api.approvalProgress(wi)
	if err != nil {
		return err
	}
	tier := "no tier yet"
	if wi.Tier != "" {
		tier = "tier " + wi.Tier
	}
	where := "on its page in the dashboard"
	if m.api.PublicURL != "" {
		where = "in the dashboard: " + m.api.PublicURL + "/work/" + wi.ID
	}
	reason := fmt.Sprintf("%s. %s has %s and %d of the %d approvals that it needs. Approve "+
		"it %s", refusal, wi.ID, tier, len(valid), required, where)
	origin := c.origin()
	m.api.Audit.MustAppend(audit.Event{Type: "approval.refused", Actor: c.user.Name,
		Env: wi.Env, WorkItem: wi.ID, Summary: "Decision refused: " + reason,
		Data: map[string]any{"decision": "approve", "reason": reason, "origin": origin,
			"via": orchestrator.MCPPlatform, "client": origin["client"]}})
	return forbidden(errors.New(reason))
}
