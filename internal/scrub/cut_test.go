package scrub_test

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/statik/site-reliability-clanker/internal/scrub"
)

// cutTexts hold secrets that a cut of the raw text would split: a known value, a private
// key, which the rule finds only with its end line, a password in a URL and a named value.
var cutTexts = map[string]string{
	"known value": "relay | 587 | cnry-cut-7719-qk | done",
	"private key": "key:\n-----BEGIN RSA PRIVATE KEY-----\nMIIEowcutBODY\n" +
		"-----END RSA PRIVATE KEY-----\nok",
	"URL password": "dsn postgres://app:cnry-url-5521@db:5432/x é and the rest",
	"named value":  "the log has ADMIN_TOKEN=cnry-adm-4410-zu then ü more text",
}

var cutSecrets = map[string]string{
	"known value":  "cnry-cut-7719-qk",
	"private key":  "MIIEowcutBODY",
	"URL password": "cnry-url-5521",
	"named value":  "cnry-adm-4410-zu",
}

// partOf reports whether text holds six or more bytes in a row of secret.
func partOf(text, secret string) bool {
	for start := 0; start+6 <= len(secret); start++ {
		if strings.Contains(text, secret[start:start+6]) {
			return true
		}
	}
	return false
}

// TestCutAtEveryLimitShowsNoPartOfASecret cuts each text at every limit. The output is a
// prefix of the scrubbed text and "...", it is valid UTF-8 within the limit, it has each
// replacement whole or not at all, and it holds no part of the secret.
func TestCutAtEveryLimitShowsNoPartOfASecret(t *testing.T) {
	scrub.Add(cutSecrets["known value"])
	t.Cleanup(scrub.Forget)
	for name, text := range cutTexts {
		scrubbed := scrub.Text(text)
		spans := regexp.MustCompile(`\[REDACTED[^\]]*\]`).FindAllStringIndex(scrubbed, -1)
		if len(spans) == 0 {
			t.Fatalf("%s: the scrubber left the secret: %q", name, scrubbed)
		}
		for limit := 0; limit <= len(text)+1; limit++ {
			got := scrub.Cut(text, limit)
			kept := strings.TrimSuffix(got, "...")
			if len(scrubbed) <= limit && got != scrubbed {
				t.Errorf("%s, limit %d: got %q, want the whole scrubbed text", name, limit, got)
			}
			if len(scrubbed) > limit && (kept == got || len(kept) > limit ||
				!strings.HasPrefix(scrubbed, kept)) {
				t.Errorf("%s, limit %d: %q is not a prefix of %q within the limit and ...",
					name, limit, got, scrubbed)
			}
			if !utf8.ValidString(got) {
				t.Errorf("%s, limit %d: %q splits a character", name, limit, got)
			}
			for _, span := range spans {
				if span[0] < len(kept) && len(kept) < span[1] {
					t.Errorf("%s, limit %d: %q splits a replacement", name, limit, got)
				}
			}
			if partOf(got, cutSecrets[name]) {
				t.Errorf("%s, limit %d: %q holds a part of the secret", name, limit, got)
			}
		}
	}
}
