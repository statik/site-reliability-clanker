// Package ownsettings writes the settings that the core may change itself: the three
// settings of the Slack app, which an admin gives on the dashboard (issue #499). Each target
// keeps them where the core reads its other settings when it starts: Parameter Store on
// AWS, Secret Manager on Google Cloud, and secrets.env of the data directory on the local
// target. A writer refuses any other name, and no error of a writer holds a value.
package ownsettings

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The settings that the core may write.
const (
	SlackBotToken = "CLANKER_SLACK_BOT_TOKEN"
	SlackAppToken = "CLANKER_SLACK_APP_TOKEN"
	SlackChannel  = "CLANKER_SLACK_CHANNEL"
)

// Placeholder is the value of a parameter of the home stack on AWS that holds no setting
// yet: a parameter cannot be empty. Clear on AWS writes it back.
const Placeholder = "not set: the core writes this setting"

// maxValue is the limit of the value of a standard parameter of Parameter Store, in bytes.
// It also keeps each line of secrets.env short for the reader of the core.
const maxValue = 4096

// valueChars are the characters of a value: those of the Slack tokens and of a channel ID.
// A store keeps such a value as it is, and secrets.env needs no quotes for it.
var valueChars = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// Writer writes the settings of the core in the store of its target. The core reads the
// new value when it starts.
type Writer interface {
	// Put stores value as the setting name.
	Put(ctx context.Context, name, value string) error
	// Clear removes the value of the setting name, so that the core starts without it.
	Clear(ctx context.Context, name string) error
}

// Names returns the settings that a writer accepts, sorted.
func Names() []string {
	return []string{SlackAppToken, SlackBotToken, SlackChannel}
}

// NotSet reports whether a value that the core reads for the setting name when it starts
// means that the setting is not set: for a setting of Names, an empty value or the
// placeholder. It is false for every other setting.
func NotSet(name, value string) bool {
	return slices.Contains(Names(), name) &&
		(strings.TrimSpace(value) == "" || value == Placeholder)
}

// checkName refuses a name that is not one of Names.
func checkName(name string) error {
	if !slices.Contains(Names(), name) {
		return fmt.Errorf("the core cannot write the setting %q: it writes only %s", name,
			strings.Join(Names(), ", "))
	}
	return nil
}

// checkValue refuses a name that is not one of Names and a value that a store would not
// give back as it is. The errors never hold the value.
func checkValue(name, value string) error {
	if err := checkName(name); err != nil {
		return err
	}
	switch {
	case value == "":
		return fmt.Errorf("the value of %s is empty: clear the setting to remove it", name)
	case len(value) > maxValue:
		return fmt.Errorf("the value of %s has %d bytes, and a setting has %d at most", name,
			len(value), maxValue)
	case !valueChars.MatchString(value):
		return fmt.Errorf("the value of %s has a character that is not a letter, a digit, "+
			"'.', '_' or '-'", name)
	}
	return nil
}

// hidden is an error of a store, whose text has the value of the write replaced.
type hidden struct {
	err   error
	value string
}

func (h hidden) Error() string {
	return strings.ReplaceAll(h.err.Error(), h.value, "[the value]")
}

func (h hidden) Unwrap() error { return h.err }

// hide returns err with each copy of value removed from its text, so that no answer of a
// store puts the value into a log line.
func hide(err error, value string) error {
	if err == nil || value == "" {
		return err
	}
	return hidden{err: err, value: value}
}
