package scrub

import (
	"regexp"
	"strings"
	"testing"
)

// Cut keeps a replacement whole only when the pattern replacement knows its form.
func TestCutKnowsEachReplacementOfTheRules(t *testing.T) {
	group := regexp.MustCompile(`\$\d`)
	texts := []string{knownReplacement}
	for _, r := range rules {
		texts = append(texts, group.ReplaceAllString(r.replacement, ""))
	}
	for _, text := range texts {
		open, end := strings.IndexByte(text, '['), strings.IndexByte(text, ']')
		if open < 0 || end < open {
			t.Errorf("the replacement %q has no part in brackets", text)
			continue
		}
		if found := replacement.FindString(text); found != text[open:end+1] {
			t.Errorf("Cut does not know the replacement %q: it finds %q", text, found)
		}
	}
}
