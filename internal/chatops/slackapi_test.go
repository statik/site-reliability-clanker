package chatops

import (
	"encoding/json"
	"testing"
)

func TestAChannelSharedInAnyWayIsMarkedShared(t *testing.T) {
	cases := map[string]bool{
		`{"id": "C1"}`:                                false,
		`{"id": "C1", "is_shared": true}`:             true,
		`{"id": "C1", "is_ext_shared": true}`:         true,
		`{"id": "C1", "is_pending_ext_shared": true}`: true,
	}
	for raw, want := range cases {
		var conversation slackConversation
		if err := json.Unmarshal([]byte(raw), &conversation); err != nil {
			t.Fatal(err)
		}
		if got := conversation.channel().Shared; got != want {
			t.Errorf("%s: shared %v, want %v", raw, got, want)
		}
	}
}
