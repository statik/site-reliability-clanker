package api

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/statik/site-reliability-clanker/internal/audit"
)

// The approval rule of the MCP server: no approval through MCP. A client can reject a work
// item or request changes, with a comment, through the route of the dashboard. It cannot
// approve at any tier: an AI client must never approve without the person, and the client
// of a person can act without that person. A T0 change needs no approval, and a T1 run
// waits only because nobody signed its standing approval. A person approves in the
// dashboard, or in a chat app for tier T2 and lower, where the person clicks.

// decisionRoute is the route of a decision on a work item.
const decisionRoute = "POST /api/v1/work-items/{id}/decision"

type mcpDecisionArgs struct {
	WorkItem string `json:"work_item" jsonschema:"the ID of a work item that waits for a decision"`
	Decision string `json:"decision" jsonschema:"reject or request_changes; approve is refused"`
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
	origin := map[string]string{"platform": "mcp", "client": "unknown"}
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

// addDecisionTool adds the tool that rejects a work item or requests changes.
func (m *mcpServer) addDecisionTool(server *mcp.Server) {
	t := mcpTool{name: "decide_work_item", title: "Reject or request changes",
		route: decisionRoute, destructive: true,
		description: "Reject a work item that waits for a decision, or request changes, " +
			"with a comment. Needs the role approver or admin. Approvals are not given " +
			"through this server: the decision approve is refused at every tier, and the " +
			"refusal names the page of the dashboard where a person approves."}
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

// decide refuses an approval and gives another decision to the route of the dashboard,
// which checks the role, the state, the comment and the author rule.
func (m *mcpServer) decide(ctx context.Context, c mcpCaller, a mcpDecisionArgs) (string,
	error) {
	// Any spelling of approve is refused here, before the route sees it.
	if strings.EqualFold(strings.TrimSpace(a.Decision), "approve") {
		return "", m.refuseApproval(c, a.WorkItem)
	}
	call := mcpCall{path: map[string]string{"id": a.WorkItem},
		body: map[string]any{"decision": a.Decision, "comment": a.Comment}}
	return m.run(ctx, c, decisionRoute, call, func(value any) (any, error) {
		return value, nil
	})
}

// refuseApproval refuses an approval through MCP. The refusal is an event of the work item,
// so its page shows that a client tried, and it says where the person approves.
func (m *mcpServer) refuseApproval(c mcpCaller, id string) error {
	if err := checkPathValue("work_item", id); err != nil {
		return err
	}
	wi, err := m.api.Orch.Get(id)
	if err != nil {
		return notFound(err)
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
	reason := fmt.Sprintf("approvals are not given through MCP, so that an AI client cannot "+
		"approve a change without you. %s has %s and %d of the %d approvals that it needs. "+
		"Approve it %s", wi.ID, tier, len(valid), required, where)
	m.api.Audit.MustAppend(audit.Event{Type: "approval.refused", Actor: c.user.Name,
		Env: wi.Env, WorkItem: wi.ID, Summary: "Decision refused: " + reason,
		Data: map[string]any{"decision": "approve", "reason": reason, "origin": c.origin()}})
	return forbidden(errors.New(reason))
}
