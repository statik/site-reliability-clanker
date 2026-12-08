package scrub

import (
	"regexp"
	"unicode/utf8"
)

// cutMark ends a text that Cut made shorter.
const cutMark = "..."

// replacement matches a replacement of the scrubber, such as [REDACTED] or
// [REDACTED-TOKEN].
var replacement = regexp.MustCompile(`\[REDACTED(?:-[A-Z]+)*\]`)

// Cut returns s scrubbed by Text and cut to at most limit bytes, with "..." after a cut.
// The scrub goes first: a cut of the raw text can split a secret, and then no rule reads
// the part that stays, for example the start of a private key without its end line. The
// cut does not split a character or a replacement: when the limit falls inside a
// replacement, the cut goes before it.
func Cut(s string, limit int) string {
	s = Text(s)
	if len(s) <= limit {
		return s
	}
	end := limit
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	for _, span := range replacement.FindAllStringIndex(s, -1) {
		if span[0] < end && end < span[1] {
			end = span[0]
			break
		}
	}
	return s[:end] + cutMark
}
