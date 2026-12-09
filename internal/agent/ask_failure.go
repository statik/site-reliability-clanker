package agent

import (
	"fmt"
	"slices"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/scrub"
)

// failureEventTypes are the events that tell why a job of a work item stopped.
var failureEventTypes = []string{"plan.failed", "plan.refused", "apply.error", "apply.failed",
	"apply.refused", "rollback.failed", "rollback.refused"}

const (
	// maxFailureEvents is the number of error events that go to the model.
	maxFailureEvents = 8
	// maxFailureText is the length of the text of one error event.
	maxFailureText = 600
)

// failureEvents returns the newest error events of a work item, oldest first.
func (a *Agent) failureEvents(workItem string) ([]audit.Event, error) {
	events, err := a.Audit.Query(audit.Filter{WorkItem: workItem, Types: failureEventTypes,
		Descending: true, Limit: maxFailureEvents})
	if err != nil {
		return nil, err
	}
	slices.Reverse(events)
	return events, nil
}

// failureLine describes one error event: when, where and what. The summary of an event can
// hold only the start of the error, so the error of the data is added. The text passes the
// scrubber before the cut, because a tool prints secrets in its errors.
func failureLine(e audit.Event) string {
	where := "no layer"
	if e.Layer != "" {
		where = "layer " + e.Layer
	}
	text := e.Summary
	if detail, ok := e.Data["error"].(string); ok && detail != "" {
		text += ": " + detail
	}
	return fmt.Sprintf("%s, %s, %s: %s", e.TS, e.Type, where, scrub.Cut(text, maxFailureText))
}

func failureCitation(e audit.Event) Citation {
	return Citation{Type: "event", ID: fmt.Sprint(e.Seq), Label: scrub.Cut(e.Summary, 120)}
}

func (a *Agent) gatherFailure(workItem string) (grounding, error) {
	var g grounding
	if workItem == "" {
		g.add("Ask this question on the page of a work item to see the errors of its jobs.")
		return g, nil
	}
	wi, err := a.Orch.Get(workItem)
	if err != nil {
		return g, err
	}
	g.add(fmt.Sprintf("%s %s is in state %s, tier %s.", wi.ID, wi.Title, wi.State, wi.Tier),
		cite(wi))
	events, err := a.failureEvents(workItem)
	if err != nil {
		return g, err
	}
	for _, e := range events {
		g.add(failureLine(e), failureCitation(e))
	}
	if len(events) == 0 {
		g.add("No plan, apply or rollback of " + workItem + " has an error on record.")
	}
	return g, nil
}

// addLatestFailure adds the newest error of a failed work item, so that a question about
// the work item can be answered with the cause.
func (a *Agent) addLatestFailure(g *grounding, wi orchestrator.WorkItem) error {
	if wi.State != orchestrator.StateFailed && wi.State != orchestrator.StateNeedsHuman {
		return nil
	}
	events, err := a.failureEvents(wi.ID)
	if err != nil || len(events) == 0 {
		return err
	}
	latest := events[len(events)-1]
	g.add("Latest error: "+failureLine(latest), failureCitation(latest))
	return nil
}
