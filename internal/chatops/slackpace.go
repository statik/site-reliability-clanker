package chatops

import (
	"context"
	"sync"
	"time"
)

// Slack lets an app post about one message per second in a channel, with short bursts
// over it, and answers 429 with Retry-After after that
// (https://docs.slack.dev/apis/web-api/rate-limits, read on 2026-12-10). The app keeps to
// one message per second in each channel: the posts of a channel wait in the order in which
// they came. A 429 still waits as Retry-After asks (send in slack.go).

// slackPostEvery is the time between two posts of the app in one channel.
const slackPostEvery = time.Second

// pacer gives the posts of each channel their turn.
type pacer struct {
	every time.Duration
	mu    sync.Mutex
	// next is the first moment at which the next post of a channel may go.
	next map[string]time.Time
}

func newPacer(every time.Duration) *pacer {
	return &pacer{every: every, next: map[string]time.Time{}}
}

// wait takes the next turn of a channel and waits for it, or less when ctx ends. It
// returns the error of ctx when the wait did not end.
func (p *pacer) wait(ctx context.Context, channel string) error {
	p.mu.Lock()
	now := time.Now()
	turn := p.next[channel]
	if turn.Before(now) {
		turn = now
	}
	p.next[channel] = turn.Add(p.every)
	p.mu.Unlock()
	if !turn.After(now) {
		return nil
	}
	if !pause(ctx, turn.Sub(now)) {
		return ctx.Err()
	}
	return nil
}
