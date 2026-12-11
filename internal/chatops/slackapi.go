package chatops

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"sort"
)

// The methods of the Web API that the Slack settings call, as the Slack documentation
// describes them:
//   - https://docs.slack.dev/reference/methods/auth.test
//   - https://docs.slack.dev/reference/methods/conversations.list
//   - https://docs.slack.dev/reference/methods/conversations.info
//   - https://docs.slack.dev/reference/methods/conversations.join
//   - https://docs.slack.dev/reference/methods/auth.revoke
//
// They get form arguments: conversations.info names only that content type, and the page
// of the Web API promises JSON only for most methods that write.

const (
	// slackChannelPage is the size of a page of conversations.list, as its page advises,
	// and slackChannelPages the most pages that the picker reads.
	slackChannelPage  = "200"
	slackChannelPages = 10
)

// slackChannelID is the form of the ID of a public (C) or private (G) channel.
var slackChannelID = regexp.MustCompile(`^[CG][A-Z0-9]{2,20}$`)

// slackIdentity is the answer of auth.test for the bot token. The reference page shows team,
// team_id, user, user_id, bot_id and url. app_id and is_enterprise_install are in the type
// AuthTestResponse of the Node SDK of Slack (slackapi/node-slack-sdk).
type slackIdentity struct {
	Team    string `json:"team"`
	TeamID  string `json:"team_id"`
	BotName string `json:"user"`
	BotUser string `json:"user_id"`
	App     string `json:"app_id"`
	OrgWide bool   `json:"is_enterprise_install"`
}

// identity asks Slack who the bot token is, and keeps the workspace and the bot user of the
// answer.
func (s *Slack) identity(ctx context.Context) (slackIdentity, error) {
	var answer slackIdentity
	err := s.read(ctx, s.config.BotToken, "auth.test", url.Values{}, &answer)
	if err == nil && answer.TeamID != "" {
		s.setTeam(answer.TeamID)
	}
	if err == nil && answer.BotUser != "" {
		s.mu.Lock()
		s.bot = answer.BotUser
		s.mu.Unlock()
	}
	return answer, err
}

// slackConversation is the part of a conversation object that the app reads.
type slackConversation struct {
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

// SlackChannel is a channel as the picker of the Slack settings shows it.
type SlackChannel struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Private bool   `json:"private"`
	// Member says whether the app is a member of the channel. It posts only there.
	Member  bool `json:"member"`
	Members int  `json:"members"`
	// Shared says that the channel is shared with another workspace or organization
	// (Slack Connect). The settings refuse such a channel.
	Shared   bool `json:"shared"`
	Archived bool `json:"archived"`
}

func (c slackConversation) channel() SlackChannel {
	return SlackChannel{ID: c.ID, Name: c.Name, Private: c.Private, Member: c.Member,
		Members: c.Members, Shared: c.Shared || c.ExtShared || c.PendingShared,
		Archived: c.Archived}
}

// channels lists the public channels and the private channels of the app that are not
// archived, sorted by name. more says that the workspace has more than the pages that the
// app reads.
func (s *Slack) channels(ctx context.Context) (found []SlackChannel, more bool, err error) {
	form := url.Values{"types": {"public_channel,private_channel"},
		"exclude_archived": {"true"}, "limit": {slackChannelPage}}
	found = []SlackChannel{}
	for range slackChannelPages {
		var answer struct {
			Channels []slackConversation `json:"channels"`
			Meta     struct {
				Next string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := s.read(ctx, s.config.BotToken, "conversations.list", form, &answer); err != nil {
			return nil, false, err
		}
		for _, c := range answer.Channels {
			found = append(found, c.channel())
		}
		more = answer.Meta.Next != ""
		if !more {
			break
		}
		form.Set("cursor", answer.Meta.Next)
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Name < found[j].Name })
	return found, more, nil
}

// conversation reads one channel with its number of members.
func (s *Slack) conversation(ctx context.Context, id string) (SlackChannel, error) {
	var answer struct {
		Channel slackConversation `json:"channel"`
	}
	err := s.read(ctx, s.config.BotToken, "conversations.info",
		url.Values{"channel": {id}, "include_num_members": {"true"}}, &answer)
	return answer.Channel.channel(), err
}

// join makes the app a member of a public channel.
func (s *Slack) join(ctx context.Context, id string) error {
	var answer struct{}
	return s.read(ctx, s.config.BotToken, "conversations.join", url.Values{"channel": {id}},
		&answer)
}

// revoke revokes the bot token. The page of auth.revoke says that this deactivates the bot
// user and removes its memberships, and does not uninstall the app. The page names no
// app-level token, so the app-level token stays until a person deletes it.
func (s *Slack) revoke(ctx context.Context) error {
	var answer struct {
		Revoked bool `json:"revoked"`
	}
	if err := s.read(ctx, s.config.BotToken, "auth.revoke", url.Values{}, &answer); err != nil {
		return err
	}
	if !answer.Revoked {
		return errors.New("Slack answered auth.revoke with revoked false")
	}
	return nil
}

// postTest posts a test message with the button Confirm, whose value is the ID of the test.
func (s *Slack) postTest(ctx context.Context, channel, test string) error {
	_, err := s.call(ctx, s.config.BotToken, "chat.postMessage", map[string]any{
		"channel": channel, "text": "Test of S.R.C.: click Confirm",
		"blocks": []map[string]any{
			slackSection("This is a test of the Slack app of S.R.C. Click Confirm, and the " +
				"Slack settings of S.R.C. show that the click came."),
			{"type": "actions", "elements": []map[string]any{
				slackButton("Confirm", slackConfirm, "primary", test)}}}})
	return err
}

// slackCode returns the code of a refusal of Slack, or "".
func slackCode(err error) string {
	var refused *slackError
	if errors.As(err, &refused) {
		return refused.code
	}
	return ""
}
