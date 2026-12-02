package scrub

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MinKnownLength is the length in bytes from which ReplaceValues replaces a value wherever
// it is, also inside a word. A shorter value such as "dev" or "5432" is also a part of
// ordinary words and numbers, so ReplaceValues replaces it only where it stands as a whole
// token. In a word, its replacement would damage the text, and the place of each
// replacement would tell the value.
const MinKnownLength = 8

// ReplaceValues returns text with each occurrence of the values replaced by replacement. It
// is the rule of the control plane and of the installer:
//   - a value of MinKnownLength bytes or more is replaced wherever it is;
//   - a shorter value is replaced only as a whole token, where no word goes on from either
//     end of it. Letters, digits and _ make a word. A - or a . between two of them joins
//     them, so "agent-identities" and "dev.tfvars" are each one word, and a . at the end of
//     a sentence is not part of the word before it;
//   - a shorter value with no letter and no digit, such as "/" or "{}", is not replaced:
//     it has no word to stand apart from, so each "/" or "{}" of the text would go.
//
// It also finds each value in its JSON form, which escapes a quote, a backslash, <, > and &.
// An escape such as \n or \u003c before a value does not join the value to a word. Two
// occurrences that overlap become one replacement, so no part of either value stays. An
// empty value is ignored.
func ReplaceValues(text string, values []string, replacement string) string {
	spans := [][2]int{}
	for _, value := range values {
		whole := len(value) < MinKnownLength
		if whole && !strings.ContainsFunc(value, letterOrDigit) {
			continue
		}
		for _, form := range forms(value) {
			spans = appendSpans(spans, text, form, whole)
		}
	}
	return replaceSpans(text, spans, replacement)
}

// forms returns a value and, when it differs, the value as it is inside a JSON string.
func forms(value string) []string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return []string{value}
	}
	if inner := string(encoded[1 : len(encoded)-1]); inner != value {
		return []string{value, inner}
	}
	return []string{value}
}

// appendSpans appends the place of each occurrence of form in text. With whole, it takes
// only an occurrence that is a whole token.
func appendSpans(spans [][2]int, text, form string, whole bool) [][2]int {
	for from := 0; ; {
		at := strings.Index(text[from:], form)
		if at < 0 {
			return spans
		}
		start, end := from+at, from+at+len(form)
		if !whole || !joinsBefore(text, start) && !joinsAfter(text, end) {
			spans = append(spans, [2]int{start, end})
		}
		from = start + 1
	}
}

// replaceSpans replaces each span of text. Spans that overlap become one replacement.
func replaceSpans(text string, spans [][2]int, replacement string) string {
	if len(spans) == 0 {
		return text
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })
	var out strings.Builder
	end := 0
	for _, span := range spans {
		if span[0] >= end {
			out.WriteString(text[end:span[0]])
			out.WriteString(replacement)
		}
		end = max(end, span[1])
	}
	out.WriteString(text[end:])
	return out.String()
}

// joinsBefore reports whether a word in text goes on to the left of the token that starts
// at start.
func joinsBefore(text string, start int) bool {
	first, _ := utf8.DecodeRuneInString(text[start:])
	if start == 0 || !inWord(first) {
		return false
	}
	before, size := utf8.DecodeLastRuneInString(text[:start])
	if wordRune(before) {
		return !escapeEnds(text[:start])
	}
	if joiner(before) {
		further, _ := utf8.DecodeLastRuneInString(text[:start-size])
		return wordRune(further)
	}
	return false
}

// joinsAfter reports whether a word in text goes on to the right of the token that ends
// at end.
func joinsAfter(text string, end int) bool {
	last, _ := utf8.DecodeLastRuneInString(text[:end])
	if end == len(text) || !inWord(last) {
		return false
	}
	after, size := utf8.DecodeRuneInString(text[end:])
	if wordRune(after) {
		return true
	}
	if joiner(after) {
		further, _ := utf8.DecodeRuneInString(text[end+size:])
		return wordRune(further)
	}
	return false
}

// escapeEnds reports whether text ends with an escape of JSON or Go, such as \n or \u003c,
// whose last character is a letter or a digit.
func escapeEnds(text string) bool {
	n := len(text)
	if n >= 2 && text[n-2] == '\\' && strings.IndexByte("bfnrt", text[n-1]) >= 0 {
		return true
	}
	return n >= 6 && text[n-6:n-4] == `\u` && strings.Trim(text[n-4:], hexDigits) == ""
}

const hexDigits = "0123456789abcdefABCDEF"

func letterOrDigit(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func wordRune(r rune) bool {
	return r == '_' || letterOrDigit(r)
}

func joiner(r rune) bool {
	return r == '-' || r == '.'
}

// inWord reports whether r can be a part of a word, at its end or between two parts.
func inWord(r rune) bool {
	return wordRune(r) || joiner(r)
}
