package setup

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

	"github.com/statik/site-reliability-clanker/internal/setup/stack"
)

// Every EBS volume that S.R.C. makes on AWS is gp3, and the code says so (#398): a type
// that comes from the default of an image, of AWS or of a provider can be gp2. These
// checks read the AWS layers and their modules, the home stack and the Go code that
// registers the image of the core.

// volumeChecks are the resource types that make an EBS volume, with the check of each. A
// check returns why a resource does not name gp3, or nothing.
var volumeChecks = map[string]func(*hclsyntax.Body) []string{
	"aws_ebs_volume":      func(body *hclsyntax.Body) []string { return gp3In(body, "type") },
	"aws_db_instance":     func(body *hclsyntax.Body) []string { return gp3In(body, "storage_type") },
	"aws_instance":        instanceVolumes,
	"aws_launch_template": templateVolumes,
	"aws_ami":             imageVolumes,
	"aws_eks_node_group":  nodeGroupVolumes,
}

// uncheckedVolumeTypes make EBS volumes too, and no check above knows them yet.
var uncheckedVolumeTypes = []string{"aws_ami_copy", "aws_ami_from_instance",
	"aws_ec2_fleet", "aws_launch_configuration", "aws_spot_fleet_request",
	"aws_spot_instance_request"}

// ebsLiterals are the types of the AWS SDK for Go whose literal makes an EBS volume or a
// mapping of one, and so must name its type.
var ebsLiterals = []string{"CreateVolumeInput", "EbsBlockDevice",
	"LaunchTemplateEbsBlockDeviceRequest"}

// imageCallLiterals are the types of the AWS SDK for Go whose literal makes an image from
// somewhere else than a snapshot that RegisterImageInput names. The root volume of such an
// image takes the type of its source, which can be gp2, and no check knows them yet.
var imageCallLiterals = []string{"CopyImageInput", "CreateImageInput", "ImportImageInput",
	"ImportSnapshotInput"}

// namesField tells whether a literal sets the field.
func namesField(literal *ast.CompositeLit, field string) bool {
	for _, element := range literal.Elts {
		pair, isPair := element.(*ast.KeyValueExpr)
		if !isPair {
			continue
		}
		if key, isKey := pair.Key.(*ast.Ident); isKey && key.Name == field {
			return true
		}
	}
	return false
}

// blocksOf returns the bodies of the blocks of a type, with the content of each dynamic
// block of that type.
func blocksOf(body *hclsyntax.Body, kind string) []*hclsyntax.Body {
	found := []*hclsyntax.Body{}
	for _, block := range body.Blocks {
		switch {
		case block.Type == kind:
			found = append(found, block.Body)
		case block.Type == "dynamic" && slices.Equal(block.Labels, []string{kind}):
			found = append(found, blocksOf(block.Body, "content")...)
		}
	}
	return found
}

// gp3In says why an attribute is not the literal "gp3".
func gp3In(body *hclsyntax.Body, name string) []string {
	attribute, found := body.Attributes[name]
	if !found {
		return []string{name + " is not set, so a default decides the volume type"}
	}
	value, diags := attribute.Expr.Value(nil)
	if diags.HasErrors() || !value.Type().Equals(cty.String) || value.IsNull() ||
		value.AsString() != "gp3" {
		return []string{name + ` is not the literal "gp3"`}
	}
	return nil
}

// gp3InEach checks the attribute in each block of a type. required says that the resource
// needs one block or more.
func gp3InEach(body *hclsyntax.Body, kind, name string, required bool) []string {
	blocks := blocksOf(body, kind)
	if required && len(blocks) == 0 {
		return []string{"it has no " + kind + ", so the image decides the volume type"}
	}
	problems := []string{}
	for _, block := range blocks {
		problems = append(problems, gp3In(block, name)...)
	}
	return problems
}

func instanceVolumes(body *hclsyntax.Body) []string {
	return append(gp3InEach(body, "root_block_device", "volume_type", true),
		gp3InEach(body, "ebs_block_device", "volume_type", false)...)
}

func imageVolumes(body *hclsyntax.Body) []string {
	return gp3InEach(body, "ebs_block_device", "volume_type", true)
}

// templateVolumes checks a launch template: without a mapping of the root device, the
// volume takes the type of the mapping of the image.
func templateVolumes(body *hclsyntax.Body) []string {
	mappings := blocksOf(body, "block_device_mappings")
	if len(mappings) == 0 {
		return []string{"it has no block_device_mappings, so the image decides the volume " +
			"type of the root device"}
	}
	problems := []string{}
	for _, mapping := range mappings {
		problems = append(problems, gp3InEach(mapping, "ebs", "volume_type", true)...)
	}
	return problems
}

// nodeGroupVolumes checks a node group: without a launch template, EKS chooses the type of
// the disk of each node.
func nodeGroupVolumes(body *hclsyntax.Body) []string {
	if len(blocksOf(body, "launch_template")) == 0 {
		return []string{"it has no launch_template, so EKS decides the volume type"}
	}
	return nil
}

// volumeProblems reads one file of OpenTofu and returns why a resource of it makes an EBS
// volume that is not gp3.
func volumeProblems(name string, text []byte) ([]string, error) {
	parsed, diags := hclparse.NewParser().ParseHCL(text, name)
	if diags.HasErrors() {
		return nil, fmt.Errorf("parse %s: %s", name, diags)
	}
	body, ok := parsed.Body.(*hclsyntax.Body)
	if !ok {
		return nil, fmt.Errorf("%s is not in the native syntax of HCL", name)
	}
	problems := []string{}
	for _, block := range body.Blocks {
		if block.Type != "resource" || len(block.Labels) != 2 {
			continue
		}
		address := name + ": " + block.Labels[0] + "." + block.Labels[1]
		if slices.Contains(uncheckedVolumeTypes, block.Labels[0]) {
			problems = append(problems, address+" makes EBS volumes, and no check of "+
				"volumetype_test.go knows its type: add one that requires gp3")
			continue
		}
		check, found := volumeChecks[block.Labels[0]]
		if !found {
			continue
		}
		for _, problem := range check(block.Body) {
			problems = append(problems, address+": "+problem)
		}
	}
	return problems, nil
}

// tofuVolumeProblems checks each .tf file of a tree.
func tofuVolumeProblems(t *testing.T, files fs.FS, root, label string) []string {
	t.Helper()
	problems := []string{}
	err := fs.WalkDir(files, root, func(name string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case entry.IsDir() && entry.Name() == ".terraform":
			return fs.SkipDir
		case entry.IsDir() || path.Ext(name) != ".tf":
			return nil
		}
		text, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		found, err := volumeProblems(path.Join(label, name), text)
		problems = append(problems, found...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return problems
}

func TestEveryEBSVolumeOfTheAWSLayersAndTheHomeStackIsGP3(t *testing.T) {
	platform := os.DirFS(filepath.Join("..", "..", "platform"))
	problems := append(tofuVolumeProblems(t, platform, "stacks/aws", "platform"),
		tofuVolumeProblems(t, platform, "modules/aws", "platform")...)
	home, err := stack.AWS()
	if err != nil {
		t.Fatal(err)
	}
	problems = append(problems, tofuVolumeProblems(t, home, ".", "internal/setup/stack/aws")...)
	for _, problem := range problems {
		t.Error(problem)
	}
}

// literalName returns the name of the type of a composite literal: EbsBlockDevice for
// ec2types.EbsBlockDevice{...}.
func literalName(literal *ast.CompositeLit) string {
	switch kind := literal.Type.(type) {
	case *ast.SelectorExpr:
		return kind.Sel.Name
	case *ast.Ident:
		return kind.Name
	}
	return ""
}

// namesGP3 tells whether a literal sets VolumeType to the constant VolumeTypeGp3.
func namesGP3(literal *ast.CompositeLit) bool {
	for _, element := range literal.Elts {
		pair, isPair := element.(*ast.KeyValueExpr)
		if !isPair {
			continue
		}
		if key, isKey := pair.Key.(*ast.Ident); !isKey || key.Name != "VolumeType" {
			continue
		}
		value, isSelector := pair.Value.(*ast.SelectorExpr)
		return isSelector && value.Sel.Name == "VolumeTypeGp3"
	}
	return false
}

// literalProblems returns why a composite literal makes an EBS volume or an image whose root
// volume is not gp3.
func literalProblems(files *token.FileSet, node *ast.CompositeLit) []string {
	name, position := literalName(node), files.Position(node.Pos())
	switch {
	case slices.Contains(ebsLiterals, name) && !namesGP3(node):
		return []string{fmt.Sprintf("%s: %s{...} does not set VolumeType to VolumeTypeGp3",
			position, name)}
	case name == "RegisterImageInput" && !namesField(node, "BlockDeviceMappings"):
		return []string{fmt.Sprintf("%s: RegisterImageInput{...} has no BlockDeviceMappings, "+
			"so the root volume takes the default of AWS, which can be gp2", position)}
	case slices.Contains(imageCallLiterals, name):
		return []string{fmt.Sprintf("%s: %s{...} makes an image or a snapshot, and no check of "+
			"volumetype_test.go knows its volume type: add one that requires gp3", position, name)}
	}
	return nil
}

// goVolumeProblems returns each literal of a Go file that makes an EBS volume without
// gp3, and each other volume type that the file names.
func goVolumeProblems(name string, text []byte) ([]string, error) {
	files := token.NewFileSet()
	parsed, err := parser.ParseFile(files, name, text, 0)
	if err != nil {
		return nil, err
	}
	problems := []string{}
	ast.Inspect(parsed, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CompositeLit:
			problems = append(problems, literalProblems(files, node)...)
		case *ast.SelectorExpr:
			if strings.HasPrefix(node.Sel.Name, "VolumeType") && node.Sel.Name != "VolumeType" &&
				node.Sel.Name != "VolumeTypeGp3" {
				problems = append(problems, fmt.Sprintf("%s: %s is not gp3",
					files.Position(node.Pos()), node.Sel.Name))
			}
		}
		return true
	})
	return problems, nil
}

func TestEveryEBSVolumeThatTheGoCodeMakesIsGP3(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, dir := range []string{"cmd", "internal", "scripts"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(name string, entry fs.DirEntry,
			err error) error {
			switch {
			case err != nil:
				return err
			case entry.IsDir() && entry.Name() == "testdata":
				return filepath.SkipDir
			case entry.IsDir() || !strings.HasSuffix(name, ".go") ||
				strings.HasSuffix(name, "_test.go"):
				return nil
			}
			text, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			problems, err := goVolumeProblems(name, text)
			for _, problem := range problems {
				t.Error(problem)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Each check fires: on a missing block, on a type that is not gp3, on a variable in place
// of the literal and on a Go literal without gp3.
func TestTheVolumeChecksRefuseWhatIsNotGP3(t *testing.T) {
	refused := map[string]string{
		"template without mappings": `resource "aws_launch_template" "a" {}`,
		"template with gp2": `resource "aws_launch_template" "a" {
  block_device_mappings {
    ebs { volume_type = "gp2" }
  }
}`,
		"dynamic mapping without ebs": `resource "aws_launch_template" "a" {
  dynamic "block_device_mappings" {
    for_each = [1]
    content {}
  }
}`,
		"volume from a variable":      `resource "aws_ebs_volume" "a" { type = var.kind }`,
		"instance without root":       `resource "aws_instance" "a" {}`,
		"node group without template": `resource "aws_eks_node_group" "a" {}`,
		"database without type":       `resource "aws_db_instance" "a" {}`,
		"copy of an image":            `resource "aws_ami_copy" "a" {}`,
	}
	for name, text := range refused {
		problems, err := volumeProblems(name+".tf", []byte(text))
		if err != nil || len(problems) == 0 {
			t.Errorf("%s: problems %q, error %v, want a problem", name, problems, err)
		}
	}
	accepted := `resource "aws_launch_template" "a" {
  block_device_mappings {
    ebs { volume_type = "gp3" }
  }
}`
	if problems, err := volumeProblems("gp3.tf", []byte(accepted)); err != nil ||
		len(problems) != 0 {
		t.Errorf("a gp3 template gave %q, %v", problems, err)
	}
	for _, code := range []string{"x := ec2types.EbsBlockDevice{SnapshotId: id}",
		"x := ec2types.EbsBlockDevice{VolumeType: ec2types.VolumeTypeGp2}",
		"x := ec2types.VolumeTypeIo2",
		"x := ec2.RegisterImageInput{Name: n}",
		"x := ec2.CopyImageInput{SourceImageId: id}"} {
		problems, err := goVolumeProblems("a.go", []byte("package a\nfunc f() {\n"+code+
			"\n_ = x\n}\n"))
		if err != nil || len(problems) == 0 {
			t.Errorf("%s: problems %q, error %v, want a problem", code, problems, err)
		}
	}
}
