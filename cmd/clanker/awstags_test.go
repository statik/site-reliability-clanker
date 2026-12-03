package main

import (
	"path"
	"path/filepath"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

	"github.com/statik/site-reliability-clanker/internal/orchestrator"
)

// awsLayerBlocks reads the top-level blocks of the .tf files of one layer on AWS.
func awsLayerBlocks(t *testing.T, layer string) []*hclsyntax.Block {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "platform", "stacks", "aws", layer,
		"*.tf"))
	if err != nil {
		t.Fatal(err)
	}
	parser := hclparse.NewParser()
	var blocks []*hclsyntax.Block
	for _, file := range files {
		parsed, diags := parser.ParseHCLFile(file)
		if diags.HasErrors() {
			t.Fatalf("parse %s: %s", file, diags)
		}
		blocks = append(blocks, parsed.Body.(*hclsyntax.Body).Blocks...)
	}
	return blocks
}

// defaultTagsOf returns what the default_tags block of an aws provider block names, as
// local.default_tags, or "" when it has no such block.
func defaultTagsOf(provider *hclsyntax.Block) string {
	for _, block := range provider.Body.Blocks {
		if block.Type != "default_tags" {
			continue
		}
		attribute, found := block.Body.Attributes["tags"]
		if !found {
			return ""
		}
		traversal, diags := hcl.AbsTraversalForExpr(attribute.Expr)
		if diags.HasErrors() || len(traversal) != 2 {
			return ""
		}
		attr, isAttr := traversal[1].(hcl.TraverseAttr)
		if !isAttr {
			return ""
		}
		return traversal.RootName() + "." + attr.Name
	}
	return ""
}

// layerTags counts the aws provider blocks of a layer, checks that each names
// local.default_tags in its default_tags, and tells whether the layer declares
// required_tags.
func layerTags(t *testing.T, layer string) (int, bool) {
	t.Helper()
	providers, declared := 0, false
	for _, block := range awsLayerBlocks(t, layer) {
		switch {
		case block.Type == "variable" && block.Labels[0] == "required_tags":
			declared = true
		case block.Type == "provider" && block.Labels[0] == "aws":
			providers++
			if got := defaultTagsOf(block); got != "local.default_tags" {
				t.Errorf("%s: the default_tags of provider aws name %q, want "+
					"local.default_tags", path.Join("aws", layer), got)
			}
		}
	}
	return providers, declared
}

// The core gives required_tags to the job of every layer. Each layer with an AWS provider
// must declare the variable and name local.default_tags in the default_tags of the
// provider: the tofu tests of the layers check that local, and a mocked provider does not
// read the provider block.
func TestEachAWSLayerPutsTheRequiredTagsOnWhatItCreates(t *testing.T) {
	withProvider := 0
	for _, layer := range orchestrator.Layers[1:] {
		providers, declared := layerTags(t, layer)
		if providers == 0 {
			continue
		}
		withProvider++
		if !declared {
			t.Errorf("%s has an AWS provider and does not declare required_tags", layer)
		}
	}
	if withProvider < 4 {
		t.Errorf("%d layers have an AWS provider, want 10-network to 40-platform", withProvider)
	}
}

// The API server of the cluster has no public endpoint (#398): 20-cluster gives the module
// the literal false.
func TestTheAPIServerOfTheClusterIsPrivate(t *testing.T) {
	found := false
	for _, block := range awsLayerBlocks(t, "20-cluster") {
		if block.Type != "module" || block.Labels[0] != "cluster" {
			continue
		}
		found = true
		attribute, given := block.Body.Attributes["endpoint_public_access"]
		if !given {
			t.Fatal("module cluster of 20-cluster gets no endpoint_public_access")
		}
		value, diags := attribute.Expr.Value(nil)
		if diags.HasErrors() || !value.Type().Equals(cty.Bool) || value.True() {
			t.Errorf("module cluster of 20-cluster gets endpoint_public_access at %s, want "+
				"the literal false", attribute.SrcRange)
		}
	}
	if !found {
		t.Fatal("20-cluster has no module cluster")
	}
}
