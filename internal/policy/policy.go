// Package policy turns a saved plan into a risk tier and the refusals of the plan guard.
// The rules are Rego files in the runbooks repository. This package evaluates them with the
// OPA library, in this process, so the control plane starts no program for a policy
// decision.
package policy

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/open-policy-agent/opa/v1/rego"
)

// Decision is the result of the policy for one plan.
type Decision struct {
	Tier       string   `json:"tier"`
	Rule       string   `json:"rule"`
	Reasons    []string `json:"reasons"`
	CreateOnly bool     `json:"create_only"`
	// Refusals are the parts of the plan that reach outside its environment. The core does
	// not apply a plan with a refusal, and no approval covers it.
	Refusals []Refusal `json:"refusals,omitempty"`
}

// Refusal is one finding of the plan guard (data.clanker.guard.refusals).
type Refusal struct {
	Rule    string `json:"rule"`
	Address string `json:"address"`
	Text    string `json:"text"`
}

// Refused reports whether the plan guard refused the plan.
func (d Decision) Refused() bool { return len(d.Refusals) > 0 }

// RefusalTexts returns the text of each refusal.
func (d Decision) RefusalTexts() []string {
	texts := make([]string, 0, len(d.Refusals))
	for _, refusal := range d.Refusals {
		texts = append(texts, refusal.Text)
	}
	return texts
}

// Input identifies the plan to evaluate.
type Input struct {
	Kind  string
	Layer string
	// Env is the name of the environment. The plan guard compares it with the tag
	// clanker_env of the resources that the plan changes.
	Env string
	// PlanJSON is the JSON form of the plan.
	PlanJSON []byte
	// Modules are the Rego files of the runbooks repository: name to source.
	Modules map[string]string
}

const query = `{"decision": data.clanker.tier.decision, ` +
	`"create_only": data.clanker.tier.create_only, "refusals": data.clanker.guard.refusals}`

// Evaluate runs the tier policy and the plan guard over the plan JSON.
func Evaluate(ctx context.Context, in Input) (Decision, error) {
	if in.Env == "" {
		return Decision{}, fmt.Errorf("the policy for layer %s has no environment name: the "+
			"plan guard needs it", in.Layer)
	}
	var plan any
	if err := json.Unmarshal(in.PlanJSON, &plan); err != nil {
		return Decision{}, fmt.Errorf("decode plan JSON of layer %s for policy: %w", in.Layer, err)
	}
	options := ruleModules(in.Modules)
	if len(options) == 0 {
		return Decision{}, fmt.Errorf("the policy for layer %s has no Rego file", in.Layer)
	}
	options = append(options, rego.Query(query), rego.Capabilities(ruleCapabilities()),
		rego.Input(map[string]any{"kind": in.Kind, "layer": in.Layer, "env": in.Env,
			"plan": plan}))

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	results, err := rego.New(options...).Eval(ctx)
	if err != nil {
		return Decision{}, fmt.Errorf("evaluate the policies for layer %s: %w", in.Layer, err)
	}
	if len(results) == 0 || len(results[0].Expressions) == 0 {
		return Decision{}, fmt.Errorf("the policy gave no decision for layer %s: the runbooks "+
			"repository needs the tier rules (package clanker.tier) and the plan guard "+
			"(package clanker.guard). A data directory from before the plan guard has no "+
			"guard; start the control plane with a new data directory", in.Layer)
	}
	// The value is generic JSON. A round trip through JSON gives the typed decision.
	raw, err := json.Marshal(results[0].Expressions[0].Value)
	if err != nil {
		return Decision{}, fmt.Errorf("encode the policy result: %w", err)
	}
	var value struct {
		Decision   Decision  `json:"decision"`
		CreateOnly bool      `json:"create_only"`
		Refusals   []Refusal `json:"refusals"`
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return Decision{}, fmt.Errorf("decode the policy result: %w", err)
	}
	decision := value.Decision
	decision.CreateOnly, decision.Refusals = value.CreateOnly, value.Refusals
	if decision.Tier == "" {
		return Decision{}, fmt.Errorf("the policy decision for layer %s has no tier", in.Layer)
	}
	return decision, nil
}

// ruleModules returns the Rego files of the policy as options of an evaluation. Test files
// are not rules.
func ruleModules(modules map[string]string) []func(*rego.Rego) {
	options := []func(*rego.Rego){}
	for name, source := range modules {
		if strings.HasSuffix(name, "_test.rego") || !strings.HasSuffix(name, ".rego") {
			continue
		}
		options = append(options, rego.Module(name, source))
	}
	return options
}

// MaxTier returns the higher of two tiers. Tiers order as T0 < T1 < T2 < T3.
func MaxTier(a, b string) string {
	if a > b {
		return a
	}
	return b
}
