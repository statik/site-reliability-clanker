package slacktest

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
)

// The channels of the fake workspace. The app is a member of Channel and of Private. A bot
// sees a private channel only as a member, so Hidden is not listed.
const (
	General = "C0GENERAL"
	Shared  = "C0PARTNERS"
	Private = "G0PRIVATE"
	Hidden  = "G0HIDDEN"
)

// Conversation is a channel of the fake workspace, with the fields of a conversation object
// that the app reads.
type Conversation struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Private       bool   `json:"is_private"`
	Member        bool   `json:"is_member"`
	Members       int    `json:"num_members"`
	Archived      bool   `json:"is_archived"`
	Shared        bool   `json:"is_shared"`
	ExtShared     bool   `json:"is_ext_shared"`
	PendingShared bool   `json:"is_pending_ext_shared"`
}

func workspace() map[string]*Conversation {
	channels := map[string]*Conversation{}
	for _, c := range []Conversation{
		{ID: Channel, Name: "changes", Member: true, Members: 4},
		{ID: General, Name: "general", Members: 12},
		{ID: Shared, Name: "partners", Members: 30, Shared: true, ExtShared: true},
		{ID: Private, Name: "ops-private", Private: true, Member: true, Members: 3},
		{ID: Hidden, Name: "secret-plans", Private: true, Members: 2},
	} {
		channels[c.ID] = &c
	}
	return channels
}

// channel returns a copy of the channel of an ID.
func (s *Server) channel(id string) (Conversation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.channels[id]
	if !ok {
		return Conversation{}, false
	}
	return *c, true
}

// visible reports whether the bot sees a channel: a public one, or a private one where it is
// a member.
func visible(c Conversation) bool { return !c.Private || c.Member }

// AddChannels adds n public channels, so that conversations.list needs pages.
func (s *Server) AddChannels(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range n {
		id := fmt.Sprintf("C1%06d", i)
		s.channels[id] = &Conversation{ID: id, Name: fmt.Sprintf("room-%06d", i), Members: 2}
	}
}

// Invite makes the app a member of a channel, as /invite in Slack does.
func (s *Server) Invite(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.channels[id]; ok {
		c.Member = true
	}
}

// conversations serves auth.test, auth.revoke and the methods conversations.*, whose
// arguments are in the form of call.
func (s *Server) conversations(w http.ResponseWriter, call Call) {
	switch call.Method {
	case "auth.test":
		a, _ := s.appOf(call.Token, false)
		s.mu.Lock()
		orgWide := s.orgWide
		s.mu.Unlock()
		answer(w, map[string]any{"ok": true, "url": "https://acme.slack.com/", "team": "Acme",
			"user": "src", "team_id": Team, "user_id": a.user, "bot_id": "B" + a.user,
			"app_id": a.id, "is_enterprise_install": orgWide})
	case "auth.revoke":
		s.mu.Lock()
		s.revoked[call.Token] = true
		s.mu.Unlock()
		answer(w, map[string]any{"ok": true, "revoked": true})
	case "conversations.list":
		s.list(w, call)
	case "conversations.info":
		id, _ := call.Body["channel"].(string)
		if c, ok := s.channel(id); ok && visible(c) {
			answer(w, map[string]any{"ok": true, "channel": c})
			return
		}
		refusal(w, "channel_not_found")
	default:
		s.join(w, call)
	}
}

// list serves conversations.list, a page of limit channels after cursor, which is the
// number of channels before the page.
func (s *Server) list(w http.ResponseWriter, call Call) {
	s.mu.Lock()
	all := []Conversation{}
	for _, c := range s.channels {
		if visible(*c) {
			all = append(all, *c)
		}
	}
	s.mu.Unlock()
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	limit, err := strconv.Atoi(value(call, "limit"))
	if err != nil || limit <= 0 {
		limit = 100
	}
	start, _ := strconv.Atoi(value(call, "cursor")) // no cursor is the first page
	start = min(start, len(all))
	end := min(start+limit, len(all))
	next := ""
	if end < len(all) {
		next = strconv.Itoa(end)
	}
	answer(w, map[string]any{"ok": true, "channels": all[start:end],
		"response_metadata": map[string]any{"next_cursor": next}})
}

func value(call Call, name string) string {
	text, _ := call.Body[name].(string)
	return text
}

// join serves conversations.join: a public channel takes the app as a member.
func (s *Server) join(w http.ResponseWriter, call Call) {
	id := value(call, "channel")
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.channels[id]
	switch {
	case !ok || !visible(*c):
		refusal(w, "channel_not_found")
	case c.Private:
		refusal(w, "method_not_supported_for_channel_type")
	default:
		c.Member = true
		answer(w, map[string]any{"ok": true, "channel": *c})
	}
}

// Event returns the payload of an events_api envelope of the app with an event of this
// type, such as tokens_revoked or app_uninstalled. tokens_revoked names the bot user.
func Event(eventType string) map[string]any {
	event := map[string]any{"type": eventType}
	if eventType == "tokens_revoked" {
		event["tokens"] = map[string]any{"oauth": []string{}, "bot": []string{BotUser}}
	}
	return map[string]any{"token": "fake-verification-token", "team_id": Team,
		"api_app_id": App, "event": event, "type": "event_callback", "event_id": randomID(),
		"event_time": 1700000000}
}
