package agent

import (
	"fmt"
	"strings"
	"time"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/scrub"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// approvalEventTypes are the events that tell who decided on a work item, and the run that
// a standing approval covered.
var approvalEventTypes = []string{"approval.recorded", "approval.refused", "runbook.requested"}

const (
	// maxApprovalText is the length of a comment, a reason or a refusal in the grounding.
	maxApprovalText = 400
	// maxUnapproved is the number of work items in the list of work without an approval.
	maxUnapproved = 10
	// unapprovedDays is how far back the list of work without an approval looks.
	unapprovedDays = 7
)

func (a *Agent) gatherApproval(workItem string) (grounding, error) {
	if workItem == "" {
		return a.gatherUnapproved()
	}
	var g grounding
	wi, err := a.Orch.Get(workItem)
	if err != nil {
		return g, err
	}
	g.add(fmt.Sprintf("%s %s is in state %s, tier %s by rule %s.", wi.ID, wi.Title, wi.State,
		orNone(wi.Tier), orNone(wi.TierRule)), cite(wi))
	if err := a.addApprovalNeed(&g, wi); err != nil {
		return g, err
	}
	if err := a.addDecisions(&g, wi); err != nil {
		return g, err
	}
	return g, a.addPolicyReasons(&g, wi)
}

func orNone(text string) string {
	if text == "" {
		return "(none)"
	}
	return text
}

// addApprovalNeed says how many approvals the tier needs, who may give them and which of
// them count now.
func (a *Agent) addApprovalNeed(g *grounding, wi orchestrator.WorkItem) error {
	need, err := a.Orch.ApproversNeeded(wi)
	if err != nil {
		return err
	}
	if need == 0 {
		g.add(fmt.Sprintf("Tier %s needs no approval: the work runs without a person to "+
			"approve it.", orNone(wi.Tier)))
		return nil
	}
	valid, err := a.Orch.ValidApprovers(wi)
	if err != nil {
		return err
	}
	counted := "none"
	if len(valid) > 0 {
		counted = fmt.Sprintf("%d, by %s", len(valid), strings.Join(valid, ", "))
	}
	g.add(fmt.Sprintf("Tier %s needs %d approval(s) from different people. A person with "+
		"role approver or admin may approve. Approvals that count now: %s.", wi.Tier, need,
		counted))
	return nil
}

// addDecisions adds each decision and each refused decision on the work item, then how the
// work item ran when no approval covers it. A comment passes the scrubber.
func (a *Agent) addDecisions(g *grounding, wi orchestrator.WorkItem) error {
	events, err := a.Audit.Query(audit.Filter{WorkItem: wi.ID, Types: approvalEventTypes})
	if err != nil {
		return err
	}
	signer := ""
	decided := 0
	for _, e := range events {
		if e.Type == "runbook.requested" {
			signer, _ = e.Data["standing_approver"].(string)
			continue
		}
		decided++
		g.add(decisionLine(e), Citation{Type: "event", ID: fmt.Sprint(e.Seq),
			Label: scrub.Cut(e.Summary, 120)})
	}
	if decided == 0 {
		g.add("No decision of a person is on record for " + wi.ID + ".")
	}
	g.add(ranUnder(wi, signer))
	return nil
}

// decisionLine describes one decision event: when, who, what and the comment.
func decisionLine(e audit.Event) string {
	decision, _ := e.Data["decision"].(string)
	if e.Type == "approval.refused" {
		reason, _ := e.Data["reason"].(string)
		return fmt.Sprintf("%s, %s tried to %s, and the decision was refused: %s", e.TS,
			e.Actor, decision, scrub.Cut(reason, maxApprovalText))
	}
	line := fmt.Sprintf("%s, %s gave the decision %s", e.TS, e.Actor, decision)
	if comment, _ := e.Data["comment"].(string); comment != "" {
		line += ", comment: " + scrub.Cut(comment, maxApprovalText)
	}
	return line
}

// ranUnder says what covered the run of a work item that no decision covers.
func ranUnder(wi orchestrator.WorkItem, signer string) string {
	switch {
	case wi.RollbackOf != "":
		return fmt.Sprintf("%s is a rollback of %s. It runs under the approval of that change.",
			wi.ID, wi.RollbackOf)
	case wi.TierRule == "standing-approval" && signer != "":
		return fmt.Sprintf("%s ran under the standing approval that %s signed.", wi.ID, signer)
	case wi.TierRule == "standing-approval":
		return wi.ID + " ran under a standing approval."
	}
	return wi.ID + " does not run under a standing approval or as a rollback."
}

// addPolicyReasons adds what the policy said about each plan of the work item.
func (a *Agent) addPolicyReasons(g *grounding, wi orchestrator.WorkItem) error {
	plans, err := a.Orch.Plans(wi.ID, false)
	if err != nil {
		return err
	}
	for _, p := range plans {
		reasons := scrub.Cut(strings.Join(p.Policy.Reasons, "; "), maxApprovalText)
		if reasons == "" {
			continue
		}
		g.add(fmt.Sprintf("Policy on the plan of layer %s: tier %s by rule %s. %s", p.Layer,
			p.Policy.Tier, p.Policy.Rule, reasons))
	}
	return nil
}

// unapproved reports whether a work item ended Done after since with no approval.
func (a *Agent) unapproved(wi orchestrator.WorkItem, since string) (bool, error) {
	if wi.State != orchestrator.StateDone || wi.UpdatedAt < since {
		return false, nil
	}
	approvals, err := a.Orch.Approvals(wi.ID)
	return len(approvals) == 0, err
}

// gatherUnapproved lists the work items of the last days that ended Done with no approval.
func (a *Agent) gatherUnapproved() (grounding, error) {
	var g grounding
	items, err := a.Orch.List()
	if err != nil {
		return g, err
	}
	since := store.FormatTime(a.Clock.Now().Add(-unapprovedDays * 24 * time.Hour))
	for _, wi := range items {
		found, err := a.unapproved(wi, since)
		if err != nil {
			return g, err
		}
		if !found {
			continue
		}
		if len(g.lines) == maxUnapproved {
			g.add("More work items ended Done with no approval. Ask on the page of one.")
			break
		}
		g.add(fmt.Sprintf("%s %s ended Done on %s with no approval, tier %s by rule %s.",
			wi.ID, wi.Title, wi.UpdatedAt[:10], orNone(wi.Tier), orNone(wi.TierRule)), cite(wi))
	}
	if len(g.lines) == 0 {
		g.add("No work item ended Done with no approval in the last 7 days.")
	}
	return g, nil
}
