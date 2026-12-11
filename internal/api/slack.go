package api

import (
	"errors"
	"net/http"

	"github.com/statik/site-reliability-clanker/internal/chatops"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// The Slack settings: every signed-in person reads the status, and only the admin role
// changes Slack. The ID of a check of the tokens goes in the body, never in the address,
// because it stands for two tokens for a while.

// errNoSlack answers a request for the Slack settings on a control plane with no sign-in.
var errNoSlack = notFound(errors.New("this control plane has no sign-in, so it has no Slack " +
	"app: a person links a Slack account through the sign-in"))

// slackAdmin returns the admin behind a request that changes Slack.
func (s *Server) slackAdmin(r *http.Request) (orchestrator.User, error) {
	if s.Slack == nil {
		return orchestrator.User{}, errNoSlack
	}
	return s.requireRole(r, "admin")
}

// slackStatus maps a refusal of the Slack settings to the status of the answer.
func slackStatus(err error) error {
	switch {
	case errors.Is(err, chatops.ErrSlackInput):
		return statusError{http.StatusBadRequest, err}
	case errors.Is(err, chatops.ErrSlackDraft):
		return notFound(err)
	case errors.Is(err, chatops.ErrSlackState):
		return statusError{http.StatusConflict, err}
	}
	return err
}

// slackChoice is the body of the requests that name a check of the tokens and a channel.
// An empty draft names the saved app.
type slackChoice struct {
	Draft   string `json:"draft"`
	Channel string `json:"channel"`
}

func (s *Server) getSlack(r *http.Request) (any, error) {
	if s.Slack == nil {
		return nil, errNoSlack
	}
	if _, err := s.currentUser(r); err != nil {
		return nil, err
	}
	return s.Slack.Status(), nil
}

// getSlackManifest returns the manifest of the Slack app and the link that creates the app
// in Slack. It holds no secret, but only the admin sets up Slack.
func (s *Server) getSlackManifest(r *http.Request) (any, error) {
	if _, err := s.slackAdmin(r); err != nil {
		return nil, err
	}
	return s.Slack.Manifest()
}

// postSlackCheck checks two tokens and keeps them in memory under the ID of a draft.
func (s *Server) postSlackCheck(r *http.Request) (any, error) {
	if _, err := s.slackAdmin(r); err != nil {
		return nil, err
	}
	var body struct {
		BotToken string `json:"bot_token"`
		AppToken string `json:"app_token"`
	}
	if err := decodeBody(r, &body); err != nil {
		return nil, err
	}
	draft, err := s.Slack.Check(r.Context(), body.BotToken, body.AppToken)
	return draft, slackStatus(err)
}

// postSlackChannels lists the channels that the app of a draft, or the saved app, sees.
func (s *Server) postSlackChannels(r *http.Request) (any, error) {
	if _, err := s.slackAdmin(r); err != nil {
		return nil, err
	}
	var body struct {
		Draft string `json:"draft"`
	}
	if err := decodeBody(r, &body); err != nil {
		return nil, err
	}
	channels, more, err := s.Slack.Channels(r.Context(), body.Draft)
	if err != nil {
		return nil, slackStatus(err)
	}
	return map[string]any{"channels": channels, "more": more}, nil
}

// slackChoiceOf returns the admin and the body of a request that names a channel.
func (s *Server) slackChoiceOf(r *http.Request) (orchestrator.User, slackChoice, error) {
	user, err := s.slackAdmin(r)
	if err != nil {
		return orchestrator.User{}, slackChoice{}, err
	}
	var body slackChoice
	if err := decodeBody(r, &body); err != nil {
		return orchestrator.User{}, slackChoice{}, err
	}
	return user, body, nil
}

func (s *Server) postSlackJoin(r *http.Request) (any, error) {
	_, body, err := s.slackChoiceOf(r)
	if err != nil {
		return nil, err
	}
	channel, err := s.Slack.Join(r.Context(), body.Draft, body.Channel)
	return channel, slackStatus(err)
}

func (s *Server) postSlackTest(r *http.Request) (any, error) {
	user, body, err := s.slackChoiceOf(r)
	if err != nil {
		return nil, err
	}
	status, err := s.Slack.Test(r.Context(), user, body.Draft, body.Channel)
	return status, slackStatus(err)
}

// postSlackSave saves the tokens of a draft with a channel and turns the app on. With a
// new check of the tokens and the same channel, it replaces the tokens.
func (s *Server) postSlackSave(r *http.Request) (any, error) {
	user, body, err := s.slackChoiceOf(r)
	if err != nil {
		return nil, err
	}
	status, err := s.Slack.Save(r.Context(), user, body.Draft, body.Channel)
	return status, slackStatus(err)
}

func (s *Server) postSlackChannel(r *http.Request) (any, error) {
	user, body, err := s.slackChoiceOf(r)
	if err != nil {
		return nil, err
	}
	if body.Draft != "" {
		return nil, badRequest("Change channel keeps the saved tokens: send no draft")
	}
	status, err := s.Slack.ChangeChannel(r.Context(), user, body.Channel)
	return status, slackStatus(err)
}

func (s *Server) postSlackDisconnect(r *http.Request) (any, error) {
	user, err := s.slackAdmin(r)
	if err != nil {
		return nil, err
	}
	answer, err := s.Slack.Disconnect(r.Context(), user)
	return answer, slackStatus(err)
}
