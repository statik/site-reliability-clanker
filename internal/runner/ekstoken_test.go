package runner

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"

	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

// variableTofu stands in for tofu. For each call it appends the value of the variable
// NAME of its environment to $FAKE_TOFU_CALLS, or "unset".
const variableTofu = `#!/bin/sh
echo "${NAME-unset}" >> "$FAKE_TOFU_CALLS"
if [ "$1" = output ]; then echo '{}'; fi
`

// tokenCommands applies a plan of layer 10-network on the cloud, as the core does, and
// destroys the layer, as the installer does. It returns the value of
// TF_VAR_eks_token_command in each call of tofu.
func tokenCommands(t *testing.T, r *Runner, cloud string, backend map[string]string) []string {
	t.Helper()
	return variableInCalls(t, r, cloud, backend, "TF_VAR_eks_token_command")
}

// variableInCalls applies and destroys as tokenCommands does, and returns the value of the
// variable name in each call of tofu.
func variableInCalls(t *testing.T, r *Runner, cloud string, backend map[string]string,
	name string) []string {
	t.Helper()
	checkout, calls := withFakeTofu(t, cloud)
	r.Tofu = filepath.Join(t.TempDir(), "tofu")
	script := strings.ReplaceAll(variableTofu, "NAME", name)
	if err := os.WriteFile(r.Tofu, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	job := Job{Env: "prod", Cloud: cloud, Layer: "10-network", Checkout: Checkout{Dir: checkout},
		Backend: backend, Log: &bytes.Buffer{}}
	plan := []byte("the approved plan")
	if _, err := r.Apply(context.Background(), job, plan, jobspec.SHA256(plan)); err != nil {
		t.Fatal(err)
	}
	if err := r.Destroy(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	recorded := readCalls(t, calls)
	if len(recorded) < 2 {
		t.Fatalf("tofu was called %d times, want an apply and a destroy", len(recorded))
	}
	return recorded
}

func TestALayerOnAWSGetsThisProgramForTheTokenOfTheCluster(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TF_VAR_eks_token_command", "from-the-machine")
	r := newRunner(t)
	r.ExtraEnv = []string{"TF_VAR_eks_token_command=from-the-job"}
	for _, call := range tokenCommands(t, r, "aws", s3Backend()) {
		if call != self {
			t.Errorf("a call of tofu got the token command %q, want this program %q", call, self)
		}
	}
	r.Clanker = "/opt/clanker/clanker"
	for _, call := range tokenCommands(t, r, "aws", s3Backend()) {
		if call != r.Clanker {
			t.Errorf("a call of tofu got the token command %q, want %q", call, r.Clanker)
		}
	}
}

// The destroy-time step of the claim of a pack runs this program on every target.
func TestEachLayerGetsThisProgramAsClankerProgram(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLANKER_PROGRAM", "from-the-machine")
	for cloud, backend := range map[string]map[string]string{"local": nil, "aws": s3Backend()} {
		r := newRunner(t)
		for _, call := range variableInCalls(t, r, cloud, backend, "CLANKER_PROGRAM") {
			if call != self {
				t.Errorf("a call of tofu on %s got CLANKER_PROGRAM %q, want this program %q",
					cloud, call, self)
			}
		}
	}
}

func TestALayerOfTheLocalTargetGetsNoTokenCommand(t *testing.T) {
	t.Setenv("TF_VAR_eks_token_command", "")
	os.Unsetenv("TF_VAR_eks_token_command")
	for _, call := range tokenCommands(t, newRunner(t), "local", nil) {
		if call != "unset" {
			t.Errorf("a call of tofu on the local target got the token command %q", call)
		}
	}
}

// tokenCommandVariable is the variable through which the runner gives the layers on AWS
// the clanker program.
const tokenCommandVariable = "var.eks_token_command"

// reference returns the reference that an expression is, such as var.name. A missing
// expression or a value that is not a reference gives a text that says so.
func reference(expr hcl.Expression) string {
	if expr == nil {
		return "no command"
	}
	traversal, diags := hcl.AbsTraversalForExpr(expr)
	if diags.HasErrors() {
		return "a value that is not a reference"
	}
	parts := []string{traversal.RootName()}
	for _, step := range traversal[1:] {
		if attribute, ok := step.(hcl.TraverseAttr); ok {
			parts = append(parts, attribute.Name)
		}
	}
	return strings.Join(parts, ".")
}

// objectItem returns the value of a key of an object constructor, or nil.
func objectItem(expr hclsyntax.Expression, key string) hclsyntax.Expression {
	object, ok := expr.(*hclsyntax.ObjectConsExpr)
	if !ok {
		return nil
	}
	for _, item := range object.Items {
		if hcl.ExprAsKeyword(item.KeyExpr) == key {
			return item.ValueExpr
		}
	}
	return nil
}

// providerExecs returns the command of each exec of the kubernetes and helm providers in a
// file of a layer.
func providerExecs(t *testing.T, file string) []string {
	t.Helper()
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	parsed, diags := hclsyntax.ParseConfig(src, file, hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatalf("%s: %s", file, diags.Error())
	}
	commands := []string{}
	for _, block := range parsed.Body.(*hclsyntax.Body).Blocks {
		if block.Type != "provider" || len(block.Labels) != 1 {
			continue
		}
		switch block.Labels[0] {
		case "kubernetes":
			for _, exec := range block.Body.Blocks {
				if exec.Type != "exec" {
					continue
				}
				var command hcl.Expression
				if attribute, found := exec.Body.Attributes["command"]; found {
					command = attribute.Expr
				}
				commands = append(commands, reference(command))
			}
		case "helm":
			kubernetes, found := block.Body.Attributes["kubernetes"]
			if !found {
				t.Fatalf("%s: the helm provider has no kubernetes", file)
			}
			exec := objectItem(kubernetes.Expr, "exec")
			if exec == nil {
				t.Fatalf("%s: the helm provider has no kubernetes.exec", file)
			}
			commands = append(commands, reference(objectItem(exec, "command")))
		}
	}
	return commands
}

func TestTheLayersOnAWSRunTheTokenCommandOfTheRunner(t *testing.T) {
	stacks, err := filepath.Glob("../../platform/stacks/aws/*/main.tf")
	if err != nil || len(stacks) == 0 {
		t.Fatalf("no layer on AWS: %v", err)
	}
	execs := map[string]int{}
	for _, file := range stacks {
		for _, command := range providerExecs(t, file) {
			execs[filepath.Base(filepath.Dir(file))]++
			if command != tokenCommandVariable {
				t.Errorf("%s: a provider runs %s for its token, want %s", file, command,
					tokenCommandVariable)
			}
		}
	}
	want := map[string]int{"30-data": 1, "40-platform": 2, "50-app": 1}
	for layer, count := range want {
		if execs[layer] != count {
			t.Errorf("layer %s has %d providers with an exec, want %d", layer, execs[layer], count)
		}
	}
}

// awsCommand finds a run of the aws program in a file of the platform: an exec command
// of OpenTofu or of kubectl, or `aws eks get-token`.
var awsCommand = regexp.MustCompile(`command\s*=\s*"aws"|--exec-command[ =]aws\b|` +
	`"command":\s*"aws"|eks,get-token|"get-token"|aws eks get-token`)

func TestNoFileOfThePlatformOnAWSRunsTheAWSCommandLine(t *testing.T) {
	checked := 0
	for _, root := range []string{"../../platform/stacks/aws", "../../platform/modules/aws"} {
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || strings.HasSuffix(path, ".md") {
				return err
			}
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			checked++
			if match := awsCommand.Find(content); match != nil {
				t.Errorf("%s runs the AWS command line: %s", path, match)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if checked == 0 {
		t.Fatal("no file was checked")
	}
}
