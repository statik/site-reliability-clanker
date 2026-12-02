package scrub_test

import (
	"testing"

	"github.com/statik/site-reliability-clanker/internal/scrub"
)

func TestReplaceValuesHidesAShortValueOnlyAsAWholeToken(t *testing.T) {
	cases := []struct {
		name   string
		values []string
		in     string
		want   string
	}{
		{"inside a word with dashes", []string{"agent", "ent", "id"},
			"module.agent-identities.aws_iam_role.this",
			"module.agent-identities.aws_iam_role.this"},
		{"inside a word", []string{"dev"}, "devops abdev devbox dev_tools",
			"devops abdev devbox dev_tools"},
		{"a part of a file name", []string{"dev"}, "envs/dev.tfvars", "envs/dev.tfvars"},
		{"inside a word of other letters", []string{"caf"}, "café", "café"},
		{"inside a version", []string{"3"}, "v1.2.3 and 3.1", "v1.2.3 and 3.1"},
		{"quoted JSON value", []string{"dev"}, `{"team":"dev"}`, `{"team":"X"}`},
		{"after =", []string{"dev"}, "team=dev", "team=X"},
		{"HCL of a plan", []string{"dev"}, `  + "team" = "dev"`, `  + "team" = "X"`},
		{"between spaces", []string{"dev"}, "the dev team", "the X team"},
		{"start and end", []string{"dev"}, "dev\tteam dev", "X\tteam X"},
		{"end of a sentence", []string{"dev"}, "the team is dev.", "the team is X."},
		{"directory of a path", []string{"dev"}, `envs/dev/main.tf C:\dev\x`,
			`envs/X/main.tf C:\X\x`},
		{"list", []string{"dev"}, "[dev, dev; (dev)] {dev}", "[X, X; (X)] {X}"},
		{"a flag", []string{"dev"}, "tool --dev -dev", "tool --X -X"},
		{"value with a dash", []string{"a-b"}, "tag=a-b, xa-b a-bc a-b.", "tag=X, xa-b a-bc X."},
		{"value with a symbol", []string{"@ops"}, "cc @ops and x@ops", "cc X and xX"},
		{"two in a row", []string{"dev"}, "dev dev", "X X"},
		{"long value inside a word", []string{"long-value-01"}, "xlong-value-01y long-value-01",
			"xXy X"},
		{"empty values", []string{"", ""}, "a text", "a text"},
		{"short values with no letter and no digit", []string{"/", "{}", " ", "--", "_"},
			`a/b {} c -- d_e "tags_all":{}`, `a/b {} c -- d_e "tags_all":{}`},
		{"long value with no letter and no digit", []string{"--------"}, "x--------y", "xXy"},
		{"empty and short", []string{"", "dev"}, "a dev", "a X"},
		{"no value", nil, "a dev", "a dev"},
		{"short inside short", []string{"dev", "dev-ops"},
			"team=dev-ops and dev, devs", "team=X and X, devs"},
		{"short inside short, other order", []string{"dev-ops", "dev"},
			"team=dev-ops and dev, devs", "team=X and X, devs"},
		{"short inside long", []string{"dev", "team-dev-value"}, "team-dev-value dev x-dev-y",
			"X X x-dev-y"},
		{"overlap of two long values", []string{"abcdefgh12", "gh12345678"}, "abcdefgh12345678",
			"X"},
	}
	for _, tc := range cases {
		if got := scrub.ReplaceValues(tc.in, tc.values, "X"); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The input of a model is JSON, which escapes a quote, a backslash, <, > and &, and a log
// line can be a JSON string inside another JSON string.
func TestReplaceValuesHidesTheJSONFormOfAShortValue(t *testing.T) {
	cases := []struct {
		name   string
		values []string
		in     string
		want   string
	}{
		{"escaped <", []string{"a<b"}, `{"note":"a\u003cb"}`, `{"note":"X"}`},
		{"escaped < inside a word", []string{"a<b"}, `{"note":"xa\u003cby"}`,
			`{"note":"xa\u003cby"}`},
		{"escaped quote", []string{`"q"`}, `{"note":"\"q\""}`, `{"note":"X"}`},
		{"escaped backslash", []string{`a\b`}, `{"path":"a\\b"}`, `{"path":"X"}`},
		{"after an escaped line end", []string{"dev"}, `"first\ndev\tthen"`, `"first\nX\tthen"`},
		{"after an escaped <", []string{"dev"}, `"\u003cdev\u003e"`, `"\u003cX\u003e"`},
		{"JSON inside a JSON string", []string{"dev"}, `{"log":"{\"team\":\"dev\"}"}`,
			`{"log":"{\"team\":\"X\"}"}`},
		{"a word after an escape", []string{"dev"}, `"x\ndevs"`, `"x\ndevs"`},
	}
	for _, tc := range cases {
		if got := scrub.ReplaceValues(tc.in, tc.values, "X"); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
