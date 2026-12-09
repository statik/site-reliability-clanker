package stack

import (
	"io/fs"
	"slices"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"

	"github.com/statik/site-reliability-clanker/internal/ownsettings"
)

// settingsFile parses settings.tf of a home stack.
func settingsFile(t *testing.T, files func() (fs.FS, error)) *hclsyntax.Body {
	t.Helper()
	root, err := files()
	if err != nil {
		t.Fatal(err)
	}
	text, err := fs.ReadFile(root, "settings.tf")
	if err != nil {
		t.Fatal(err)
	}
	file, diags := hclsyntax.ParseConfig(text, "settings.tf", hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatal(diags)
	}
	return file.Body.(*hclsyntax.Body)
}

// local returns the literal value of a local of the file, as text or a list of text.
func local(t *testing.T, body *hclsyntax.Body, name string) []string {
	t.Helper()
	for _, block := range body.Blocks {
		attribute, found := block.Body.Attributes[name]
		if block.Type != "locals" || !found {
			continue
		}
		value, diags := attribute.Expr.Value(nil)
		if diags.HasErrors() {
			t.Fatalf("local.%s is not a literal: %s", name, diags)
		}
		if value.Type().IsPrimitiveType() {
			return []string{value.AsString()}
		}
		texts := []string{}
		for _, item := range value.AsValueSlice() {
			texts = append(texts, item.AsString())
		}
		return texts
	}
	t.Fatalf("settings.tf has no local.%s", name)
	return nil
}

// The settings that the core writes itself are the same in Go and in both home stacks, and
// the placeholder on AWS is the one that the core reads as no setting.
func TestTheHomeStacksMakeTheSettingsThatTheCoreWrites(t *testing.T) {
	for name, files := range map[string]func() (fs.FS, error){"aws": AWS, "gcp": GCP} {
		names := local(t, settingsFile(t, files), "written_setting_names")
		if !slices.Equal(slices.Sorted(slices.Values(names)), ownsettings.Names()) {
			t.Errorf("%s: written_setting_names = %q, want %q", name, names, ownsettings.Names())
		}
	}
	aws := settingsFile(t, AWS)
	if got := local(t, aws, "written_setting_placeholder"); !slices.Equal(got,
		[]string{ownsettings.Placeholder}) {
		t.Errorf("written_setting_placeholder = %q, want %q", got, ownsettings.Placeholder)
	}
	if !ignoresValue(aws, "aws_ssm_parameter", "written") {
		t.Error("aws_ssm_parameter.written must ignore changes of its value: an apply of the " +
			"home stack would replace what the core wrote")
	}
}

// ignoresValue reports whether a resource of the file has lifecycle { ignore_changes =
// [value] }.
func ignoresValue(body *hclsyntax.Body, kind, name string) bool {
	for _, block := range body.Blocks {
		if block.Type == "resource" && slices.Equal(block.Labels, []string{kind, name}) {
			return slices.ContainsFunc(block.Body.Blocks, lifecycleIgnoresValue)
		}
	}
	return false
}

func lifecycleIgnoresValue(block *hclsyntax.Block) bool {
	attribute, found := block.Body.Attributes["ignore_changes"]
	if block.Type != "lifecycle" || !found {
		return false
	}
	return slices.ContainsFunc(attribute.Expr.Variables(), func(reference hcl.Traversal) bool {
		return reference.RootName() == "value"
	})
}
