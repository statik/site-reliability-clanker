package chatops

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/statik/site-reliability-clanker/internal/agent"
	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/scrub"
)

// A person asks S.R.C. about the work item of a request, in the thread of the request. The
// answer comes from the Ask of the page of the work item (agent.AskAbout), from the records
// of that work item only, because everybody in the channel reads it. Only a linked account
// can ask, and each person can ask AskLimit questions in askWindow. The model calls of the
// answers count against the same daily limits as the Ask of the dashboard.

const (
	// AskLimit is how many questions a person can ask in chat in askWindow.
	AskLimit  = 10
	askWindow = time.Hour
	// questionLimit is the longest question that chat takes.
	questionLimit = 2000
)

// The ways of a question in chat.
const (
	viaForm    = "form"
	viaMention = "mention"
)

// Asker answers a question about one work item. agent.Agent implements it.
type Asker interface {
	AskAbout(ctx context.Context, user, workItem, question string) (agent.ChatEntry, error)
}

// Question is one question in chat about the work item of a request.
type Question struct {
	Account  Account
	WorkItem string
	Text     string
	// Via is viaForm for the form of Ask, or viaMention for a mention of the app.
	Via string
}

// asks keeps the times of the questions of each person in the last askWindow.
type asks struct {
	mu    sync.Mutex
	times map[string][]time.Time
}

// recent returns the times of the questions of a person in the window before now. The
// caller holds mu.
func (a *asks) recent(user string, now time.Time) []time.Time {
	kept := []time.Time{}
	for _, at := range a.times[user] {
		if now.Sub(at) < askWindow {
			kept = append(kept, at)
		}
	}
	return kept
}

// wait returns how long a person must wait before the next question, or 0.
func (a *asks) wait(user string, now time.Time, limit int) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	kept := a.recent(user, now)
	if len(kept) < limit {
		return 0
	}
	return kept[len(kept)-limit].Add(askWindow).Sub(now)
}

// take counts a question of a person at now, or returns how long the person must wait.
func (a *asks) take(user string, now time.Time, limit int) time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	kept := a.recent(user, now)
	if len(kept) >= limit {
		return kept[len(kept)-limit].Add(askWindow).Sub(now)
	}
	if a.times == nil {
		a.times = map[string][]time.Time{}
	}
	a.times[user] = append(kept, now)
	return 0
}

// askLimitOf is the number of questions of a person in askWindow: AsksPerHour, or AskLimit.
func (s *Service) askLimitOf() int {
	if s.AsksPerHour > 0 {
		return s.AsksPerHour
	}
	return AskLimit
}

// waitText tells a person when the next question can come.
func waitText(limit int, wait time.Duration) string {
	minutes := int(math.Ceil(wait.Minutes()))
	unit := "minutes"
	if minutes == 1 {
		unit = "minute"
	}
	return fmt.Sprintf("You asked %d questions in the last hour, the most that S.R.C. answers. "+
		"Ask again in %d %s.", limit, minutes, unit)
}

// refuseQuestion records that a question in chat was refused before it reached the agent,
// and returns the answer for the person who asked.
func (s *Service) refuseQuestion(q Question, actor, reason string) Answer {
	data := map[string]any{"via": q.Via, "reason": reason, "origin": q.Account.origin()}
	if err := s.emit(audit.Event{Type: "chat.refused", Actor: actor, WorkItem: q.WorkItem,
		Summary: "Question in chat refused: " + reason, Data: data}); err != nil {
		slog.Error("chat question", "error", err)
	}
	return Answer{Text: reason, URL: s.workLink(q.WorkItem), URLTitle: "Open in S.R.C."}
}

// asker returns the user of an account that may ask about a work item now, or the answer
// that refuses the question: the account has no link, the person has no role, the work item
// does not exist, or the person asked too many questions.
func (s *Service) asker(ctx context.Context, q Question) (orchestrator.User, Answer, bool) {
	email, err := s.linkedEmail(ctx, q.Account)
	if errors.Is(err, sql.ErrNoRows) {
		return orchestrator.User{}, s.askToLink(ctx, q.Account, "S.R.C. answers the questions "+
			"of a linked account only.", "Then ask again."), false
	}
	if err != nil {
		slog.Error("chat question: read the link", "error", err)
		return orchestrator.User{}, Answer{Text: "The control plane could not read the link " +
			"of this account. Try again."}, false
	}
	user, err := s.orch.GetUserByEmail(email)
	if err != nil {
		return user, s.refuseQuestion(q, email, email+" has no role in this control plane: "+
			"an admin must add this email address."), false
	}
	if _, err := s.orch.Get(q.WorkItem); err != nil {
		return user, Answer{Text: "Work item " + q.WorkItem + " does not exist."}, false
	}
	if wait := s.asks.wait(user.Name, s.now(), s.askLimitOf()); wait > 0 {
		return user, Answer{Text: waitText(s.askLimitOf(), wait)}, false
	}
	return user, Answer{}, true
}

// accept counts a question that asker let through and records chat.asked: the person, the
// work item, the way and the length of the question. The event holds neither the question
// nor the answer. It returns the answer that refuses the question when the person asked too
// many questions in the meantime.
func (s *Service) accept(q Question, user orchestrator.User) (Answer, bool) {
	if wait := s.asks.take(user.Name, s.now(), s.askLimitOf()); wait > 0 {
		return Answer{Text: waitText(s.askLimitOf(), wait)}, false
	}
	data := map[string]any{"question_length": len([]rune(q.Text)), "via": q.Via,
		"origin": q.Account.origin()}
	if err := s.emit(audit.Event{Type: "chat.asked", Actor: user.Name, WorkItem: q.WorkItem,
		Summary: fmt.Sprintf("%s asked about %s in %s", user.Display, q.WorkItem,
			labels[q.Account.Platform]), Data: data}); err != nil {
		slog.Error("chat question", "error", err)
	}
	return Answer{}, true
}

// answer asks the agent and returns the text for the thread: the scrubbed answer, or what
// stopped it.
func (s *Service) answer(ctx context.Context, q Question, user orchestrator.User) string {
	if s.Asker == nil {
		return "This control plane has no agent to answer. Ask on the page of the work item."
	}
	// The answer is stored even when the control plane stops, as on the dashboard.
	entry, err := s.Asker.AskAbout(context.WithoutCancel(ctx), user.Name, q.WorkItem, q.Text)
	var budget *agent.BudgetError
	switch {
	case errors.As(err, &budget):
		return "S.R.C. cannot answer now: " + budget.Error() + ". Ask again tomorrow."
	case err != nil:
		slog.Error("chat question: the agent did not answer", "work_item", q.WorkItem,
			"error", err)
		return "S.R.C. could not answer. The log of the control plane has the reason."
	}
	return scrub.Text(entry.Body)
}

// requestIn returns the work item of the request whose message starts a thread on a
// platform, or sql.ErrNoRows when the message is not a request.
func (s *Service) requestIn(ctx context.Context, platform string, thread Posted) (string,
	error) {
	var workItem string
	err := s.db.QueryRowContext(ctx, `SELECT work_item FROM chat_messages WHERE platform = $1
		AND place = $2 AND message = $3 ORDER BY id DESC LIMIT 1`, platform, thread.Place,
		thread.Message).Scan(&workItem)
	return workItem, err
}
