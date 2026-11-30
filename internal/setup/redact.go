package setup

import (
	"bytes"
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// hidden replaces a private value in the output of the installer.
const hidden = "(hidden)"

// redactor removes private values from text: the values of the required tags, which can
// hold a person's address, the model key, and the keys and tokens of the AWS sign-in.
// OpenTofu prints the tags of each resource in its plan, and an error of a program can
// quote its input or its environment.
type redactor struct {
	values []string
	// live holds the keys of the sign-in, which change while a run renews them.
	live *liveSecrets
}

func newRedactor(values ...string) redactor {
	return redactor{values: sortedValues(values), live: &liveSecrets{}}
}

// sortedValues returns the values that are not empty, a longer value first, so that a value
// inside another one leaves no part of it.
func sortedValues(values []string) []string {
	kept := []string{}
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			kept = append(kept, value)
		}
	}
	slices.SortFunc(kept, func(a, b string) int { return len(b) - len(a) })
	return slices.Compact(kept)
}

// accessKeyPattern matches the ID of an AWS access key. secretPattern matches a secret of a
// sign-in where a program names it: in an environment, a configuration or a JSON answer.
var (
	accessKeyPattern = regexp.MustCompile(`\b(AKIA|ASIA)[A-Z0-9]{16}\b`)
	secretPattern    = regexp.MustCompile(`(?i)((aws_)?(secret_access_key|session_token)|` +
		`"?(SecretAccessKey|SessionToken|accessToken|refreshToken|clientSecret)"?)` +
		`(\s*[:=]\s*"?)[^\s",]+`)
)

func (r redactor) text(text string) string {
	values := r.values
	if r.live != nil {
		values = sortedValues(append(slices.Clone(values), r.live.list()...))
	}
	for _, value := range values {
		text = strings.ReplaceAll(text, value, hidden)
	}
	text = accessKeyPattern.ReplaceAllString(text, hidden)
	return secretPattern.ReplaceAllString(text, "${1}${5}"+hidden)
}

// liveSecrets are the keys that a sign-in gave during a run.
type liveSecrets struct {
	mu     sync.Mutex
	values []string
}

func (l *liveSecrets) add(keys aws.Credentials) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, value := range []string{keys.AccessKeyID, keys.SecretAccessKey, keys.SessionToken} {
		if value != "" && !slices.Contains(l.values, value) {
			l.values = append(l.values, value)
		}
	}
}

func (l *liveSecrets) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.values)
}

// watchedKeys gives the keys of a sign-in and tells the redactor of each one.
type watchedKeys struct {
	Keys
	live *liveSecrets
}

// Invalidate drops the keys that the source holds, when it can.
func (w watchedKeys) Invalidate() {
	if keys, ok := w.Keys.(renewable); ok {
		keys.Invalidate()
	}
}

func (w watchedKeys) Retrieve(ctx context.Context) (aws.Credentials, error) {
	keys, err := w.Keys.Retrieve(ctx)
	if err == nil {
		w.live.add(keys)
	}
	return keys, err
}

// err returns an error with the same text, redacted. It keeps no wrapped error, whose text
// could hold a value.
func (r redactor) err(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(r.text(err.Error()))
}

// lineWriter sends each complete line that is written to it to a function, redacted.
type lineWriter struct {
	mu      sync.Mutex
	pending []byte
	send    func(string)
	redact  redactor
}

func (w *lineWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending = append(w.pending, data...)
	for {
		end := bytes.IndexByte(w.pending, '\n')
		if end < 0 {
			return len(data), nil
		}
		w.send(w.redact.text(strings.TrimRight(string(w.pending[:end]), "\r")))
		w.pending = w.pending[end+1:]
	}
}

// line sends one whole line, redacted. A part of a line that waits for its end stays
// apart.
func (w *lineWriter) line(text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.send(w.redact.text(text))
}

// Flush sends a last line that has no line end.
func (w *lineWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) > 0 {
		w.send(w.redact.text(string(w.pending)))
		w.pending = nil
	}
}
