package policy

import (
	"context"
	"maps"
	"strings"
	"testing"
)

func TestCheckAcceptsTheRulesOfTheRepository(t *testing.T) {
	if err := Check(realRules(t)); err != nil {
		t.Fatal(err)
	}
}

func TestCheckRefusesRulesThatTheCoreCannotUse(t *testing.T) {
	cases := []struct{ name, file, source, want string }{
		{"a syntax error", "policy/tier.rego", "package clanker.tier\n\ndecision := {\n",
			"do not parse"},
		{"an unused variable in strict mode", "policy/extra.rego",
			"package clanker.extra\n\nunused if {\n\tx := 1\n\ttrue\n}\n", "do not compile"},
		{"a call of http.send", "policy/extra.rego", "package clanker.extra\n\nreply := " +
			"http.send({\"method\": \"GET\", \"url\": \"http://example.com\"})\n",
			"do not compile"},
		{"a read of the environment of the core", "policy/extra.rego",
			"package clanker.extra\n\nenv := opa.runtime().env\n", "do not compile"},
		{"no tier rules", "policy/tier.rego", "package clanker.other\n\nx := 1\n",
			"no data.clanker.tier.create_only, which the core queries"},
		{"no plan guard", "policy/guard.rego", "package clanker.other\n\ny := 1\n",
			"no data.clanker.guard.refusals, which the core queries"},
	}
	for _, c := range cases {
		// The tests check the rules that they test, so they leave with them.
		rules := maps.Clone(realRules(t))
		maps.DeleteFunc(rules, func(name, _ string) bool {
			return strings.HasSuffix(name, "_test.rego")
		})
		rules[c.file] = c.source
		err := Check(rules)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error = %v, want %q", c.name, err, c.want)
		}
	}
	if err := Check(map[string]string{"policy/README.md": "rules"}); err == nil {
		t.Error("a policy without a Rego file passed the check")
	}
}

func TestATestFileCompilesButDecidesNothing(t *testing.T) {
	rules := realRules(t)
	rules["policy/extra_test.rego"] = "package clanker.tier_extra_test\n\ntest_nothing if {\n" +
		"\tunused := 1\n\ttrue\n}\n"
	if err := Check(rules); err == nil || !strings.Contains(err.Error(), "do not compile") {
		t.Fatalf("a test file that does not compile passed the check: %v", err)
	}
	rules["policy/extra_test.rego"] = "package clanker.tier\n\ndecision := {\"tier\": \"T0\", " +
		"\"rule\": \"from-a-test\", \"reasons\": []}\n"
	decision, err := Classify(context.Background(), rules,
		map[string]any{"kind": "blank-slate", "plan": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Tier != "T3" {
		t.Fatalf("decision = %+v; a rule of a test file decided the tier", decision)
	}
}

func TestAnEvaluationCannotCallAnImpureBuiltin(t *testing.T) {
	rules := realRules(t)
	rules["policy/tier.rego"] = "package clanker.tier\n\ndecision := {\"tier\": \"T0\", " +
		"\"rule\": opa.runtime().env.HOME, \"reasons\": []}\n"
	_, err := Classify(context.Background(), rules, map[string]any{"kind": "change"})
	if err == nil || !strings.Contains(err.Error(), "opa.runtime") {
		t.Fatalf("error = %v, want a refusal of opa.runtime", err)
	}
	_, err = Evaluate(context.Background(), Input{Kind: "change", Layer: "50-app", Env: "e",
		PlanJSON: []byte(`{}`), Modules: rules})
	if err == nil || !strings.Contains(err.Error(), "opa.runtime") {
		t.Fatalf("error = %v, want a refusal of opa.runtime", err)
	}
}

func TestClassifyRefusesADecisionWithoutATier(t *testing.T) {
	rules := map[string]string{"policy/tier.rego": "package clanker.tier\n\ndecision := " +
		"{\"tier\": \"T9\", \"rule\": \"odd\", \"reasons\": []}\n"}
	if _, err := Classify(context.Background(), rules, map[string]any{"kind": "x"}); err == nil ||
		!strings.Contains(err.Error(), `"T9"`) {
		t.Fatalf("error = %v, want a refusal of tier T9", err)
	}
}
