package chatops

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/notify"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/scrub"
)

// The facts of a request for approval come from the work item, as on its page of the
// dashboard: the environment, the layers of the current plans, the tier, what the plans
// destroy or replace, the approvals that cover the plans of the request out of the
// approvers that the tier needs, and the author and the branch of a proposal. Below them
// are the commit, the binding and the time of the request. Each value is scrubbed, as the
// facts of a notification are.

const (
	// maxDestroysNamed is the most destroyed or replaced resources that a request names, in
	// maxDestroysText characters at most. The page of the work item lists them all.
	maxDestroysNamed = 10
	maxDestroysText  = 1500
	// approvalsLabel is the label of the fact that counts the approvals.
	approvalsLabel = "Approvals"
	// destroysLabel is the label of the fact of the destroyed or replaced resources, as in a
	// notification.
	destroysLabel = "Destroys or replaces"
)

// newRequest returns the request for approval of a work item that waits for approval. m is
// the notification of approval.requested: it gives the title, the sentence and the warnings.
func (s *Service) newRequest(wi orchestrator.WorkItem, m notify.Message) (Request, error) {
	plans, err := s.orch.Plans(wi.ID, false)
	if err != nil {
		return Request{}, err
	}
	binding, err := s.orch.Binding(wi)
	if err != nil {
		return Request{}, err
	}
	destroys := orchestrator.DestructiveLines(plans)
	for i := range destroys {
		destroys[i] = scrub.Text(destroys[i])
	}
	facts, err := s.facts(wi, plans, destroys)
	if err != nil {
		return Request{}, err
	}
	// The warnings of the notification are scrubbed already.
	for _, fact := range m.Facts {
		if fact[0] == "Warning" {
			facts = append(facts, fact)
		}
	}
	return Request{WorkItem: wi.ID, Binding: binding, Title: m.Title, Sentence: m.Sentence,
		Facts: facts, Link: s.workLink(wi.ID), Decide: slices.Contains(chatTiers, wi.Tier),
		Destroys: destroys[:min(len(destroys), maxDestroysNamed)], DestroyCount: len(destroys),
		Commit: wi.Commit, At: s.now().UTC().Format("2006-01-02 15:04 UTC")}, nil
}

// facts returns the scrubbed facts of a request, with the destroyed or replaced resources of
// its plans.
func (s *Service) facts(wi orchestrator.WorkItem, plans []orchestrator.Plan,
	destroys []string) ([][2]string, error) {
	approvals, err := s.approvals(wi)
	if err != nil {
		return nil, err
	}
	facts := [][2]string{{"Environment", wi.Env}, {"Layer", layersOf(wi, plans)},
		{"Tier", wi.Tier}, {destroysLabel, destroysText(destroys, len(destroys),
			maxDestroysText)}, {approvalsLabel, approvals}}
	author, branch := s.orch.Proposer(wi)
	if author != "" {
		facts = append(facts, [2]string{"Proposed by", author})
	}
	if branch != "" {
		facts = append(facts, [2]string{"Branch", branch})
	}
	for i := range facts {
		facts[i][1] = scrub.Text(facts[i][1])
	}
	return facts, nil
}

// approvals counts the approvers whose approval covers the current plans of a work item out
// of the approvers that it needs, such as "1 of 2", as the page of the work item does.
func (s *Service) approvals(wi orchestrator.WorkItem) (string, error) {
	approvers, err := s.orch.ValidApprovers(wi)
	if err != nil {
		return "", err
	}
	need, err := s.orch.ApproversNeeded(wi)
	if err != nil {
		return "", fmt.Errorf("count the approvals of %s: %w", wi.ID, err)
	}
	return fmt.Sprintf("%d of %d", min(len(approvers), need), need), nil
}

// destroysText returns the number of the destroyed or replaced resources and the first of
// their names, in limit characters at most with the note on the others, or "Nothing".
// names are the first names, and count is the number of them all.
func destroysText(names []string, count, limit int) string {
	if count == 0 {
		return "Nothing"
	}
	text := fmt.Sprintf("%d:", count)
	shown := 0
	for _, name := range names {
		if shown == maxDestroysNamed || len(text)+len(name)+2+len(moreNote(count)) > limit {
			break
		}
		if shown > 0 {
			text += ";"
		}
		text += " " + name
		shown++
	}
	if shown == 0 {
		return fmt.Sprintf("%d, named on the page of the work item", count)
	}
	if more := count - shown; more > 0 {
		text += moreNote(more)
	}
	return text
}

// moreNote says how many resources a text does not name.
func moreNote(more int) string {
	return fmt.Sprintf(" (%d more on the page of the work item)", more)
}

// layersOf names the layers of the current plans, or of the work item before it has plans.
func layersOf(wi orchestrator.WorkItem, plans []orchestrator.Plan) string {
	layers := []string{}
	for _, plan := range plans {
		if !slices.Contains(layers, plan.Layer) {
			layers = append(layers, plan.Layer)
		}
	}
	if len(layers) == 0 {
		layers = wi.Layers
	}
	if len(layers) == 0 {
		return "None"
	}
	return strings.Join(layers, ", ")
}

// newest returns where the newest request of a work item is on a platform, for any plan.
func (s *Service) newest(ctx context.Context, platform, workItem string) (Posted, error) {
	var p Posted
	err := s.db.QueryRowContext(ctx, `SELECT place, message FROM chat_messages
		WHERE platform = $1 AND work_item = $2 ORDER BY id DESC LIMIT 1`, platform,
		workItem).Scan(&p.Place, &p.Message)
	return p, err
}

// posted returns where the newest request of a work item for a plan is on a platform.
func (s *Service) posted(ctx context.Context, platform, workItem, binding string) (Posted,
	error) {
	var p Posted
	err := s.db.QueryRowContext(ctx, `SELECT place, message FROM chat_messages
		WHERE platform = $1 AND work_item = $2 AND binding = $3 ORDER BY id DESC LIMIT 1`,
		platform, workItem, binding).Scan(&p.Place, &p.Message)
	if err != nil {
		return Posted{}, fmt.Errorf("find the request of %s in %s: %w", workItem,
			labels[platform], err)
	}
	return p, nil
}
