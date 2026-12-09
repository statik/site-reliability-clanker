// Package scrub removes secret values from text before the text leaves the control plane,
// to a model or to a notification channel. It knows a secret in two ways: by its value,
// when the control plane registered the value with Add, and by its shape.
package scrub

import (
	"maps"
	"regexp"
	"slices"
	"sync"
)

// knownReplacement stands for a known value. It has no quote and no backslash, so it
// leaves a JSON string valid.
const knownReplacement = "[REDACTED]"

var (
	knownLock sync.RWMutex
	// known holds the registered values.
	known = map[string]struct{}{}
)

// Add registers secret values that the control plane knows. Text replaces them by the rule
// of ReplaceValues: a value of MinKnownLength bytes or more wherever it is, a shorter value
// only where it stands as a whole token. Add ignores an empty value. It is safe for
// concurrent use.
func Add(values ...string) {
	knownLock.Lock()
	defer knownLock.Unlock()
	for _, value := range values {
		if value != "" {
			known[value] = struct{}{}
		}
	}
}

// replaceKnown replaces the registered values. The input of a model is JSON, so
// ReplaceValues also finds the JSON form of each value.
func replaceKnown(s string) string {
	knownLock.RLock()
	values := slices.Collect(maps.Keys(known))
	knownLock.RUnlock()
	return ReplaceValues(s, values, knownReplacement)
}

type rule struct {
	pattern     *regexp.Regexp
	replacement string
}

var rules = []rule{
	// A password inside a URL. The password can contain a slash.
	{regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^:/\s@]*):[^@\s]+@`), "$1:[REDACTED]@"},
	{regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`),
		"[REDACTED-TOKEN]"},
	{regexp.MustCompile(`\b(AKIA|ASIA)[A-Z0-9]{16}\b`), "[REDACTED-AWS-KEY]"},
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}\b`), "[REDACTED-API-KEY]"},
	{regexp.MustCompile(`\b(ghp|gho|ghu|ghs|ghr|github_pat)_[A-Za-z0-9_]{20,}`),
		"[REDACTED-TOKEN]"},
	// A Slack token: xoxb- of a bot, xoxp- of a user, xoxa-, xoxr- and xoxe- of the tokens
	// that rotate, and xapp- of an app-level token.
	{regexp.MustCompile(`\b(?:xox[abpre]|xapp)-[A-Za-z0-9-]{10,}`), "[REDACTED-SLACK-TOKEN]"},
	{regexp.MustCompile(`(?i)((?:bearer|basic)\s+)[A-Za-z0-9._~+/=-]{8,}`), "$1[REDACTED]"},
	// Any URL with "webhook" or "hooks" in it. The path of a webhook URL is the secret.
	{regexp.MustCompile(`(?i)https?://[^\s"']*(webhook|hooks)[^\s"']*`), "[REDACTED-WEBHOOK]"},
	// A name that says it holds a secret, then = or :, then the value. The name can have a
	// prefix or suffix (ADMIN_TOKEN, SMTP_PASS, PGPASSWORD, ADMIN_KEY, Pwd) and JSON quotes.
	// The quotes can have backslashes before them: JSON inside a JSON string, once or more.
	// The value takes a backslash before another character, and it stops before the
	// backslashes of an escaped quote (\" or \\\"), so the JSON around it stays correct.
	// An escaped backslash at the end of the value goes with the value: \\ before a quote,
	// a space or the end, and \\\\ before \" in a JSON string. $2 and $3 keep what follows.
	{regexp.MustCompile(`(?i)([a-z0-9_.-]*(?:password|passwd|_pass|pwd|secret|token|api[_-]?key` +
		`|_key)[a-z0-9_.-]*(?:\\*")?\s*[=:]\s*(?:\\*")?)(?:\\+[^"\s\\]|[^\s",}\\])+` +
		`(?:(?:\\\\)+(["\s]|$)|(?:\\\\\\\\)+(\\"))?`),
		"$1[REDACTED]$2$3"},
	// The four rules below read a value as the rule above does. A quote before the value can
	// have backslashes before it, and the value stops before an escaped quote, so a quoted
	// value in a JSON log line goes and the escaped quote after it stays.
	//
	// A long flag of a command line that names a secret, then a space, then the value. The
	// rule above reads the form with =. A value that starts with - is the next flag.
	{regexp.MustCompile(`(?i)(--[a-z0-9-]*(?:password|passwd|token|secret|api-?key) +(?:\\*")?)` +
		`(?:\\+[^"\s\\]|[^\s",}\\-])(?:\\+[^"\s\\]|[^\s",}\\])*` +
		`(?:(?:\\\\)+(["\s]|$)|(?:\\\\\\\\)+(\\"))?`), "$1[REDACTED]$2$3"},
	// The password flag -a of redis-cli. The rule names the program, because -a is an
	// ordinary flag of grep, tar and cp. The command ends at a pipe, a separator or a
	// backslash that is not before a quote: \n is a line end in a JSON string.
	{regexp.MustCompile(`(\bredis-cli\b(?:[^\n|;&\\]|\\+")*?\s(?:-a|--pass)[ =](?:\\*")?)` +
		`(?:\\+[^"\s\\]|[^\s",}\\])+(?:(?:\\\\)+(["\s]|$)|(?:\\\\\\\\)+(\\"))?`),
		"$1[REDACTED]$2$3"},
	// The password flag -p of the programs that take a password there. The rule names the
	// programs, because -p is a port or a process for ssh, ps and mkdir. It reads the case
	// of the flag: -P is the port of mysql. The command ends as for redis-cli.
	{regexp.MustCompile(`(\b(?:sshpass|mysql|mysqldump|mysqladmin|mariadb|mongosh|mongodump)\b` +
		`(?:[^\n|;&\\]|\\+")*?\s-p ?(?:\\*")?)` +
		`(?:\\+[^"\s\\]|[^\s",}\\])+(?:(?:\\\\)+(["\s]|$)|(?:\\\\\\\\)+(\\"))?`),
		"$1[REDACTED]$2$3"},
	// A sentence that tells a secret: "the password is X", "the credential was X". The
	// value must have a letter and a digit, so "the password is required" and "the token
	// is 5 minutes old" stay. A value of only letters or only digits passes this rule.
	{regexp.MustCompile(`(?i)((?:password|passwd|passphrase|credential|secret|token|api[ _-]?key)` +
		`s?\s+(?:is|was)\s+(?:now\s+)?(?:\\*")?)(?:\\+[^"\s\\]|[^\s",}\\])*` +
		`(?:[a-z](?:\\+[^"\s\\]|[^\s",}\\])*[0-9]|[0-9](?:\\+[^"\s\\]|[^\s",}\\])*[a-z])` +
		`(?:\\+[^"\s\\]|[^\s",}\\])*(?:(?:\\\\)+(["\s]|$)|(?:\\\\\\\\)+(\\"))?`),
		"$1[REDACTED]$2$3"},
	{regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`),
		"[REDACTED-PRIVATE-KEY]"},
}

// Text returns s with every registered value and every secret pattern replaced. The
// values go first: a pattern that matches a part of a value must not leave the rest.
func Text(s string) string {
	s = replaceKnown(s)
	for _, r := range rules {
		s = r.pattern.ReplaceAllString(s, r.replacement)
	}
	return s
}
