package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// mcpTool describes a tool: its name, what it does for the model, the route of the API that
// it calls and what it changes.
type mcpTool struct {
	name, title, description string
	// route is the pattern of the route that the tool calls, as the route table names it.
	route string
	// readOnly is set for a tool that changes nothing. destructive is set for a tool whose
	// work can remove something after a person approves it.
	readOnly, destructive bool
	// secret names the arguments whose values no record holds. A record keeps their keys.
	secret []string
}

func (t mcpTool) annotations() *mcp.ToolAnnotations {
	closedWorld := false
	a := &mcp.ToolAnnotations{Title: t.title, ReadOnlyHint: t.readOnly,
		IdempotentHint: t.readOnly, OpenWorldHint: &closedWorld}
	if !t.readOnly {
		destructive := t.destructive
		a.DestructiveHint = &destructive
	}
	return a
}

// addTool adds a tool whose arguments have the type In. request maps the arguments to the
// call of the route. answer, when it is set, cuts the answer of the route down to what the
// arguments ask for.
func addTool[In any](m *mcpServer, server *mcp.Server, t mcpTool,
	request func(In) (mcpCall, error), answer func(In, any) (any, error)) {
	m.tools = append(m.tools, t)
	tool := &mcp.Tool{Name: t.name, Title: t.title, Description: t.description,
		Annotations: t.annotations()}
	mcp.AddTool(server, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (
		*mcp.CallToolResult, any, error) {
		c, err := m.caller(req.Extra, req.ClientInfo())
		if err != nil {
			return mcpText("", err), nil, nil
		}
		text := ""
		call, err := request(in)
		if err == nil {
			text, err = m.run(ctx, c, t.route, call, func(value any) (any, error) {
				if answer == nil {
					return value, nil
				}
				return answer(in, value)
			})
		}
		m.record(c, mcpRecord{eventType: "mcp.tool_called", field: "tool", name: t.name,
			arguments: mcpArguments(in, t.secret), err: err})
		return mcpText(text, err), nil, nil
	})
}

// run calls a route and returns the text of the result: its answer, cut down by cut, as
// data.
func (m *mcpServer) run(ctx context.Context, c mcpCaller, route string, call mcpCall,
	cut func(any) (any, error)) (string, error) {
	value, err := m.invoke(ctx, c, route, call)
	if err != nil {
		return "", err
	}
	if value, err = cut(value); err != nil {
		return "", err
	}
	return mcpData(value)
}

// noCall is the call of a route that takes nothing.
func noCall[In any](In) (mcpCall, error) { return mcpCall{}, nil }

// limit returns a limit that a person gives, or the default for zero. A limit outside 1 to
// most is refused.
func limit(given, fallback, most int) (int, error) {
	if given == 0 {
		return fallback, nil
	}
	if given < 1 || given > most {
		return 0, badRequest("the limit is %d; give 1 to %d", given, most)
	}
	return given, nil
}

// mcpNone is the arguments of a tool that takes none.
type mcpNone struct{}

type mcpWorkItemsArgs struct {
	State string `json:"state,omitempty" jsonschema:"only this state, such as Failed or NeedsHuman"`
	Env   string `json:"env,omitempty" jsonschema:"only this environment"`
	Kind  string `json:"kind,omitempty" jsonschema:"only this kind, such as incident or change"`
	Limit int    `json:"limit,omitempty" jsonschema:"the most work items: 1 to 200 (default 20)"`
}

type mcpWorkItemArgs struct {
	ID string `json:"id" jsonschema:"the ID of the work item, such as WI-0012"`
}

type mcpPlanArgs struct {
	WorkItem string `json:"work_item" jsonschema:"the ID of the work item, such as WI-0012"`
	Layer    string `json:"layer" jsonschema:"the layer of the plan, such as 50-app"`
}

type mcpJobLogArgs struct {
	Job   int64 `json:"job" jsonschema:"the number of the job, from get_work_item"`
	Lines int   `json:"lines,omitempty" jsonschema:"the last lines only: 1 to 5000 (default 400)"`
}

type mcpEventsArgs struct {
	WorkItem   string   `json:"work_item,omitempty" jsonschema:"only this work item"`
	Env        string   `json:"env,omitempty" jsonschema:"only this environment"`
	Types      []string `json:"types,omitempty" jsonschema:"only these types, such as pr.merged"`
	TypePrefix string   `json:"type_prefix,omitempty" jsonschema:"only types with this start"`
	Text       string   `json:"text,omitempty" jsonschema:"only events with this text"`
	From       string   `json:"from,omitempty" jsonschema:"only at or after this RFC 3339 time"`
	To         string   `json:"to,omitempty" jsonschema:"only before this RFC 3339 time"`
	Limit      int      `json:"limit,omitempty" jsonschema:"the most events: 1 to 500 (default 50)"`
}

type mcpEnvArgs struct {
	Env string `json:"env" jsonschema:"the name of the environment, from get_overview"`
}

type mcpCatalogArgs struct {
	Env string `json:"env,omitempty" jsonschema:"the environment (default: the first)"`
}

// workItemCall is the call of a route of one work item.
func workItemCall(a mcpWorkItemArgs) (mcpCall, error) {
	return mcpCall{path: map[string]string{"id": a.ID}}, nil
}

// addReadTools adds the tools that read. Each needs a signed-in person of any role, as the
// dashboard does, and changes nothing.
func (m *mcpServer) addReadTools(server *mcp.Server) {
	addTool(m, server, mcpTool{name: "get_overview", title: "Overview", readOnly: true,
		route: "GET /api/v1/overview",
		description: "The environments with their health and versions, the work items " +
			"that wait for a decision of a person, the counts of the catch-up and the state " +
			"of the audit chain. Start here."}, noCall[mcpNone], nil)
	addTool(m, server, mcpTool{name: "list_work_items", title: "Work items", readOnly: true,
		route: "GET /api/v1/work-items",
		description: "The work items, newest first: changes, incidents, runbook runs and " +
			"the other work of the control plane, each with its state and risk tier. " +
			"Filter by state, environment or kind."}, noCall[mcpWorkItemsArgs], filterWorkItems)
	addTool(m, server, mcpTool{name: "get_work_item", title: "Work item", readOnly: true,
		route: "GET /api/v1/work-items/{id}",
		description: "One work item with its plans (the facts, the policy tier and the " +
			"permission rehearsal of each), the explanation, the approvals and who may " +
			"still approve, the jobs, the grants, the pull request with its diff, and its " +
			"events."}, workItemCall, nil)
	addTool(m, server, mcpTool{name: "get_plan", title: "Plan", readOnly: true,
		route: "GET /api/v1/work-items/{id}/plans/{layer}",
		description: "The OpenTofu plan of one layer of a work item, as JSON without the " +
			"values of the state, and its SHA-256."}, planCall, nil)
	addTool(m, server, mcpTool{name: "get_job_log", title: "Job log", readOnly: true,
		route: "GET /api/v1/jobs/{id}/log",
		description: "The log of a plan, apply, runbook or debug job, with its last lines " +
			"only."}, jobLogCall, tailJobLog)
	addTool(m, server, mcpTool{name: "list_events", title: "Audit events", readOnly: true,
		route: "GET /api/v1/events",
		description: "The events of the audit log, newest first: who did what, when, on " +
			"which work item."}, eventsCall, nil)
	m.addCatalogTools(server)
}

// addCatalogTools adds the tools that read the audit chain, the findings, the runbooks and
// the packs.
func (m *mcpServer) addCatalogTools(server *mcp.Server) {
	addTool(m, server, mcpTool{name: "verify_audit_chain", title: "Verify the audit chain",
		readOnly: true, route: "GET /api/v1/audit/verify",
		description: "Checks the hash chain of the audit log and says whether it is " +
			"intact."}, noCall[mcpNone], nil)
	addTool(m, server, mcpTool{name: "list_findings", title: "Findings", readOnly: true,
		route: "GET /api/v1/findings",
		description: "The findings of the detectors, such as a missing permission or a " +
			"pack that runs without a licence."}, noCall[mcpNone], nil)
	addTool(m, server, mcpTool{name: "list_runbooks", title: "Runbooks", readOnly: true,
		route: "GET /api/v1/runbooks",
		description: "The runbooks of each pack with their tier, inputs and outputs, and " +
			"who signed the standing approval of each. A tier T1 runbook with a standing " +
			"approval runs at once."}, noCall[mcpNone], nil)
	addTool(m, server, mcpTool{name: "list_packs", title: "Pack catalog", readOnly: true,
		route: "GET /api/v1/packs",
		description: "The catalog of application packs, with what each needs and why it " +
			"cannot be added now."}, catalogCall, nil)
	addTool(m, server, mcpTool{name: "list_installed_packs", title: "Installed packs",
		readOnly: true, route: "GET /api/v1/environments/{env}/packs",
		description: "The packs installed in one environment, with their version, address, " +
			"health and licence state. It holds no secret value."}, envCall, nil)
}

func planCall(a mcpPlanArgs) (mcpCall, error) {
	return mcpCall{path: map[string]string{"id": a.WorkItem, "layer": a.Layer}}, nil
}

func jobLogCall(a mcpJobLogArgs) (mcpCall, error) {
	if _, err := limit(a.Lines, 400, 5000); err != nil {
		return mcpCall{}, err
	}
	return mcpCall{path: map[string]string{"id": strconv.FormatInt(a.Job, 10)}}, nil
}

func envCall(a mcpEnvArgs) (mcpCall, error) {
	return mcpCall{path: map[string]string{"env": a.Env}}, nil
}

func catalogCall(a mcpCatalogArgs) (mcpCall, error) {
	query := url.Values{}
	if a.Env != "" {
		query.Set("env", a.Env)
	}
	return mcpCall{query: query}, nil
}

func eventsCall(a mcpEventsArgs) (mcpCall, error) {
	most, err := limit(a.Limit, 50, 500)
	if err != nil {
		return mcpCall{}, err
	}
	query := url.Values{"limit": {strconv.Itoa(most)}}
	for name, value := range map[string]string{"work_item": a.WorkItem, "env": a.Env,
		"type_prefix": a.TypePrefix, "q": a.Text, "from": a.From, "to": a.To,
		"types": strings.Join(a.Types, ",")} {
		if value != "" {
			query.Set(name, value)
		}
	}
	return mcpCall{query: query}, nil
}

// filterWorkItems keeps the work items that the arguments ask for, newest first.
func filterWorkItems(a mcpWorkItemsArgs, value any) (any, error) {
	most, err := limit(a.Limit, 20, 200)
	if err != nil {
		return nil, err
	}
	items, ok := value.([]orchestrator.WorkItem)
	if !ok {
		return nil, fmt.Errorf("the list of work items is a %T", value)
	}
	kept := []orchestrator.WorkItem{}
	for _, wi := range items {
		if len(kept) == most {
			break
		}
		if a.wants(wi) {
			kept = append(kept, wi)
		}
	}
	return map[string]any{"work_items": kept, "count": len(kept),
		"more": len(kept) == most}, nil
}

// wants reports whether a work item passes each filter that the arguments set.
func (a mcpWorkItemsArgs) wants(wi orchestrator.WorkItem) bool {
	return (a.State == "" || wi.State == a.State) && (a.Env == "" || wi.Env == a.Env) &&
		(a.Kind == "" || wi.Kind == a.Kind)
}

// tailJobLog keeps the last lines of the log of a job.
func tailJobLog(a mcpJobLogArgs, value any) (any, error) {
	lines, err := limit(a.Lines, 400, 5000)
	if err != nil {
		return nil, err
	}
	answer, ok := value.(map[string]any)
	text, isText := answer["log"].(string)
	if !ok || !isText {
		return nil, fmt.Errorf("the log of job %d has no text", a.Job)
	}
	all := strings.Split(text, "\n")
	if left := len(all) - lines; left > 0 {
		answer["log"] = strings.Join(all[left:], "\n")
		answer["lines_left_out"] = left
	}
	return answer, nil
}

// mcpResources are the resources that the server offers: a work item, the plan of one of
// its layers, and a runbook. Each reads the route of the tool of the same thing.
var mcpResources = []struct {
	template    mcp.ResourceTemplate
	route, form string
}{
	{mcp.ResourceTemplate{URITemplate: "clanker://work-items/{id}", Name: "work-item",
		Title: "Work item", Description: "A work item as get_work_item gives it."},
		"GET /api/v1/work-items/{id}", "work-items/{id}"},
	{mcp.ResourceTemplate{URITemplate: "clanker://work-items/{id}/plans/{layer}",
		Name: "plan", Title: "Plan", Description: "The plan of one layer of a work item, as " +
			"get_plan gives it."},
		"GET /api/v1/work-items/{id}/plans/{layer}", "work-items/{id}/plans/{layer}"},
	{mcp.ResourceTemplate{URITemplate: "clanker://runbooks/{pack}/{name}", Name: "runbook",
		Title: "Runbook", Description: "The definition of a runbook of a pack, with its " +
			"standing approval."},
		"GET /api/v1/runbooks", "runbooks/{pack}/{name}"},
}

// addResources adds the templates of the resources.
func (m *mcpServer) addResources(server *mcp.Server) {
	for _, r := range mcpResources {
		template := r.template
		template.MIMEType = "text/plain"
		route, form := r.route, r.form
		server.AddResourceTemplate(&template, func(ctx context.Context,
			req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return m.readResource(ctx, req, route, form)
		})
	}
}

// readResource reads one resource through the route of its template, and records the read.
func (m *mcpServer) readResource(ctx context.Context, req *mcp.ReadResourceRequest, route,
	form string) (*mcp.ReadResourceResult, error) {
	uri := req.Params.URI
	c, err := m.caller(req.Extra, req.ClientInfo())
	if err != nil {
		return nil, errors.New(mcpRefusal(err))
	}
	values, err := resourceValues(form, uri)
	text := ""
	if err == nil {
		text, err = m.run(ctx, c, route, mcpCall{path: values}, func(value any) (any, error) {
			return pickRunbook(route, values, value)
		})
	}
	m.record(c, mcpRecord{eventType: "mcp.resource_read", field: "uri", name: uri, err: err})
	if err != nil && errorStatus(err) == http.StatusNotFound {
		return nil, mcp.ResourceNotFoundError(uri)
	}
	if err != nil {
		return nil, errors.New(mcpRefusal(err))
	}
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri,
		MIMEType: "text/plain", Text: text}}}, nil
}

// resourceValues reads the values of a URI of the form, such as work-items/{id}, after the
// scheme clanker://.
func resourceValues(form, uri string) (map[string]string, error) {
	rest, ok := strings.CutPrefix(uri, "clanker://")
	parts, names := strings.Split(rest, "/"), strings.Split(form, "/")
	if !ok || len(parts) != len(names) {
		return nil, notFound(fmt.Errorf("no resource has the URI %q", uri))
	}
	values := map[string]string{}
	for i, name := range names {
		value, err := url.PathUnescape(parts[i])
		switch {
		case err != nil:
			return nil, notFound(fmt.Errorf("the URI %q is not valid: %v", uri, err))
		case strings.HasPrefix(name, "{"):
			values[strings.Trim(name, "{}")] = value
		case value != name:
			return nil, notFound(fmt.Errorf("no resource has the URI %q", uri))
		}
	}
	return values, nil
}

// pickRunbook keeps the runbook that a URI names from the list of the runbooks. The answer
// of another route stays as it is.
func pickRunbook(route string, values map[string]string, value any) (any, error) {
	if route != "GET /api/v1/runbooks" {
		return value, nil
	}
	rows, err := toRows(value)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row["pack"] == values["pack"] && row["name"] == values["name"] {
			return row, nil
		}
	}
	return nil, notFound(fmt.Errorf("the pack %s has no runbook %s", values["pack"],
		values["name"]))
}

// toRows turns the answer of a list into rows of fields, as JSON names them.
func toRows(value any) ([]map[string]any, error) {
	data, err := jsonRoundTrip(value)
	if err != nil {
		return nil, err
	}
	rows, ok := data.([]any)
	if !ok {
		return nil, fmt.Errorf("the list is a %T", data)
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if fields, ok := row.(map[string]any); ok {
			out = append(out, fields)
		}
	}
	return out, nil
}
