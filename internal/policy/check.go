package policy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/rego"
)

// The rules decide from their input alone. The builtins that reach the network or read the
// process, such as the environment of the core with its secrets, are not part of the
// language of the rules: a rule file that calls one does not compile, and no evaluation
// can call one.
var impureBuiltins = []string{"http.send", "net.lookup_ip_addr", "opa.runtime"}

// ruleCapabilities returns the builtins of the OPA library without the impure ones.
func ruleCapabilities() *ast.Capabilities {
	capabilities := ast.CapabilitiesForThisVersion()
	capabilities.Builtins = slices.DeleteFunc(slices.Clone(capabilities.Builtins),
		func(builtin *ast.Builtin) bool { return slices.Contains(impureBuiltins, builtin.Name) })
	return capabilities
}

// requiredRules are the rules that the core queries. Each must exist.
var requiredRules = []string{"data.clanker.tier.decision", "data.clanker.tier.create_only",
	"data.clanker.guard.refusals"}

// Check compiles the Rego files of a policy directory together in strict mode, as `opa
// check --strict` does, with the builtins that a rule may use. The tests compile too. It
// fails when a file does not compile, or when a rule that the core queries is missing. It
// runs no rule.
func Check(modules map[string]string) error {
	capabilities := ruleCapabilities()
	parsed, err := parseModules(modules, capabilities)
	if err != nil {
		return err
	}
	compiler := ast.NewCompiler().WithStrict(true).WithCapabilities(capabilities).
		WithDefaultRegoVersion(ast.RegoV1)
	if compiler.Compile(parsed); compiler.Failed() {
		return fmt.Errorf("the rules do not compile: %w", compiler.Errors)
	}
	missing := []string{}
	for _, name := range requiredRules {
		if len(compiler.GetRulesExact(ast.MustParseRef(name))) == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the rules have no %s, which the core queries",
			strings.Join(missing, " and no "))
	}
	return nil
}

// parseModules parses the Rego files of a policy directory, tests too.
func parseModules(modules map[string]string, capabilities *ast.Capabilities) (
	map[string]*ast.Module, error) {
	parsed := map[string]*ast.Module{}
	for name, source := range modules {
		if !strings.HasSuffix(name, ".rego") {
			continue
		}
		module, err := ast.ParseModuleWithOpts(name, source,
			ast.ParserOptions{RegoVersion: ast.RegoV1, Capabilities: capabilities})
		if err != nil {
			return nil, fmt.Errorf("the rules do not parse: %w", err)
		}
		parsed[name] = module
	}
	if len(parsed) == 0 {
		return nil, errors.New("the policy has no Rego file")
	}
	return parsed, nil
}

// Classify runs the tier rules (data.clanker.tier.decision) over an input that is not a
// plan, such as a change of the runbooks repository or of the approval settings. The
// modules are the Rego files of the policy: name to source. Tests are left out.
func Classify(ctx context.Context, modules map[string]string, input map[string]any) (
	Decision, error) {
	options := ruleModules(modules)
	if len(options) == 0 {
		return Decision{}, errors.New("the policy has no Rego file")
	}
	options = append(options, rego.Query("data.clanker.tier.decision"), rego.Input(input),
		rego.Capabilities(ruleCapabilities()))
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	results, err := rego.New(options...).Eval(ctx)
	if err != nil {
		return Decision{}, fmt.Errorf("evaluate the tier rules for %v: %w", input["kind"], err)
	}
	if len(results) == 0 || len(results[0].Expressions) == 0 {
		return Decision{}, fmt.Errorf("the tier rules gave no decision for %v", input["kind"])
	}
	raw, err := json.Marshal(results[0].Expressions[0].Value)
	if err != nil {
		return Decision{}, fmt.Errorf("encode the decision for %v: %w", input["kind"], err)
	}
	var decision Decision
	if err := json.Unmarshal(raw, &decision); err != nil {
		return Decision{}, fmt.Errorf("decode the decision for %v: %w", input["kind"], err)
	}
	if !slices.Contains([]string{"T0", "T1", "T2", "T3"}, decision.Tier) {
		return Decision{}, fmt.Errorf("the tier rules gave the tier %q for %v", decision.Tier,
			input["kind"])
	}
	sort.Strings(decision.Reasons)
	return decision, nil
}
