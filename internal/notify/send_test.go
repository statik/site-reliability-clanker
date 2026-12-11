package notify

import (
	"context"
	"errors"
	"testing"
)

// answering is an adapter that answers each send with err and counts the sends.
type answering struct {
	err   error
	sends int
}

func (*answering) Channel() string         { return "slack" }
func (*answering) Targets(string) []string { return nil }
func (a *answering) Send(context.Context, string, Message) error {
	a.sends++
	return a.err
}

func TestAnAdapterWithNowhereToSendGetsOneTryAndAFailingOneThree(t *testing.T) {
	cases := []struct {
		name  string
		err   error
		tries int
	}{
		{"sent", nil, 1},
		{"not configured", ErrNotConfigured, 1},
		{"failed", errors.New("the webhook answered 500"), 3},
	}
	for _, tc := range cases {
		adapter := &answering{err: tc.err}
		tries, err := send(t.Context(), adapter, "approvers", Message{Title: "test"})
		if tries != tc.tries || adapter.sends != tc.tries || !errors.Is(err, tc.err) {
			t.Errorf("%s: %d tries (%d sends), %v; want %d tries", tc.name, tries,
				adapter.sends, err, tc.tries)
		}
	}
}
