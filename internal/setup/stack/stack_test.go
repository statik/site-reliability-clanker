package stack

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"

	"github.com/statik/site-reliability-clanker/internal/runner"
)

// TestTheRunnerTaskGivesTheRunnerItsStopTime ties the stop timeout of the runner task, after
// which ECS kills a stopped task, to the time that the runner needs to end after a stop.
func TestTheRunnerTaskGivesTheRunnerItsStopTime(t *testing.T) {
	files, err := AWS()
	if err != nil {
		t.Fatal(err)
	}
	text, err := fs.ReadFile(files, "runner.tf")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^\s*stopTimeout\s*=\s*(\d+)\s*$`).FindSubmatch(text)
	if match == nil {
		t.Fatal("the runner task definition sets no stopTimeout, so ECS kills a stopped " +
			"runner after 30 seconds")
	}
	seconds, err := strconv.Atoi(string(match[1]))
	if err != nil {
		t.Fatal(err)
	}
	if got := time.Duration(seconds) * time.Second; got != runner.TaskStopTime {
		t.Fatalf("the stop timeout of the runner task is %s, want runner.TaskStopTime, %s",
			got, runner.TaskStopTime)
	}
}

// TestTheRunnerTaskRunsTheArm64ImageOfTheRunnerIndex checks that Fargate gets the arm64 image
// when the runner image is an index of linux/arm64 and linux/amd64: ECS picks the entry of
// the index that matches the architecture of the task definition.
func TestTheRunnerTaskRunsTheArm64ImageOfTheRunnerIndex(t *testing.T) {
	files, err := AWS()
	if err != nil {
		t.Fatal(err)
	}
	text, err := fs.ReadFile(files, "runner.tf")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s*cpu_architecture\s*=\s*"ARM64"\s*$`).Match(text) {
		t.Fatal("the runner task definition does not set cpu_architecture to ARM64, so " +
			"Fargate would not take the arm64 image of the runner index")
	}
}

// stacks are the home stacks that the binary carries, by their directory, with the
// providers of their lock files.
var stacks = []struct {
	dir       string
	files     func() (fs.FS, error)
	providers []string
	// scripts are the files besides the lock file and keycloak-start.sh that the stack carries.
	scripts []string
}{
	{"aws", AWS, []string{"hashicorp/aws", "hashicorp/random", "hashicorp/tls"}, nil},
	{"gcp", GCP, []string{"hashicorp/google", "hashicorp/random", "hashicorp/tls"},
		[]string{"keycloak-vm.sh"}},
}

// TestEachStackCarriesEveryFileThatTofuNeeds compares the embedded files with the
// directory, so that a new .tf file cannot be left out of the binary.
func TestEachStackCarriesEveryFileThatTofuNeeds(t *testing.T) {
	for _, home := range stacks {
		files, err := home.files()
		if err != nil {
			t.Fatal(err)
		}
		embedded := []string{}
		err = fs.WalkDir(files, ".", func(path string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				embedded = append(embedded, path)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		tfFiles, err := filepath.Glob(filepath.Join(home.dir, "*.tf"))
		if err != nil {
			t.Fatal(err)
		}
		want := append([]string{".terraform.lock.hcl", "keycloak-start.sh"}, home.scripts...)
		for _, path := range tfFiles {
			want = append(want, filepath.Base(path))
		}
		slices.Sort(want)
		slices.Sort(embedded)
		if !slices.Equal(embedded, want) {
			t.Fatalf("%s: embedded files = %v, want %v", home.dir, embedded, want)
		}
		for _, name := range []string{"main.tf", "versions.tf", "outputs.tf"} {
			if !slices.Contains(embedded, name) {
				t.Errorf("the stack %s lacks %s", home.dir, name)
			}
		}
	}
}

func TestEachStackHasTheContentOfItsDirectory(t *testing.T) {
	for _, home := range stacks {
		files, err := home.files()
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{".terraform.lock.hcl", "keycloak-start.sh", "versions.tf"} {
			embedded, err := fs.ReadFile(files, name)
			if err != nil {
				t.Fatal(err)
			}
			onDisk, err := os.ReadFile(filepath.Join(home.dir, name))
			if err != nil {
				t.Fatal(err)
			}
			if string(embedded) != string(onDisk) {
				t.Errorf("%s differs from the file in %s/", name, home.dir)
			}
		}
		lock, err := fs.ReadFile(files, ".terraform.lock.hcl")
		if err != nil {
			t.Fatal(err)
		}
		for _, provider := range home.providers {
			if !strings.Contains(string(lock), provider) {
				t.Errorf("the lock file of %s has no entry for %s", home.dir, provider)
			}
		}
	}
}

// Both clouds run the same Keycloak: the image index of one digest, which has linux/arm64
// for Fargate and linux/amd64 for Cloud Run, with the same entry point.
func TestBothStacksRunTheSameKeycloak(t *testing.T) {
	digest := regexp.MustCompile(`(?m)^\s*keycloak_digest\s*=\s*"(sha256:[0-9a-f]{64})"`)
	found := map[string]string{}
	for _, home := range stacks {
		text, err := os.ReadFile(filepath.Join(home.dir, "keycloak.tf"))
		if err != nil {
			t.Fatal(err)
		}
		match := digest.FindSubmatch(text)
		if match == nil {
			t.Fatalf("%s/keycloak.tf pins no keycloak_digest", home.dir)
		}
		found[home.dir] = string(match[1])
	}
	if found["aws"] != found["gcp"] {
		t.Errorf("the stacks pin different images of Keycloak: %v", found)
	}
	aws, err := os.ReadFile(filepath.Join("aws", "keycloak-start.sh"))
	if err != nil {
		t.Fatal(err)
	}
	gcp, err := os.ReadFile(filepath.Join("gcp", "keycloak-start.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if string(aws) != string(gcp) {
		t.Error("gcp/keycloak-start.sh differs from aws/keycloak-start.sh")
	}
}

func TestKeycloakRealmIsTheFileOfThePackage(t *testing.T) {
	onDisk, err := os.ReadFile("keycloak-realm.json")
	if err != nil {
		t.Fatal(err)
	}
	if KeycloakRealm() != string(onDisk) || !strings.Contains(KeycloakRealm(), `"realm"`) {
		t.Error("the embedded realm differs from keycloak-realm.json or has no realm name")
	}
}

// The provider of the home stack on Google Cloud labels each resource that has labels with
// clanker_env and clanker_layer: the guard of the installer and the proof of the removal
// read them. A mock provider does not compute default labels, so this test reads the code.
func TestTheGCPProviderLabelsEachResource(t *testing.T) {
	text, err := os.ReadFile(filepath.Join("gcp", "main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	file, diags := hclsyntax.ParseConfig(text, "main.tf", hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatal(diags)
	}
	var defaults, labels hclsyntax.Expression
	for _, block := range file.Body.(*hclsyntax.Body).Blocks {
		switch {
		case block.Type == "provider" && slices.Equal(block.Labels, []string{"google"}):
			if attribute, found := block.Body.Attributes["default_labels"]; found {
				defaults = attribute.Expr
			}
		case block.Type == "locals":
			if attribute, found := block.Body.Attributes["labels"]; found {
				labels = attribute.Expr
			}
		}
	}
	if got := traversal(defaults); got != "local.labels" {
		t.Fatalf("the google provider has default_labels %q, want local.labels", got)
	}
	object, isObject := labels.(*hclsyntax.ObjectConsExpr)
	if !isObject {
		t.Fatal("local.labels is not an object")
	}
	got := map[string]string{}
	for _, item := range object.Items {
		key := hcl.ExprAsKeyword(item.KeyExpr)
		if value, diags := item.ValueExpr.Value(nil); !diags.HasErrors() {
			got[key] = value.AsString()
			continue
		}
		got[key] = traversal(item.ValueExpr)
	}
	want := map[string]string{"clanker_env": "var.env_name", "clanker_layer": "home"}
	if len(got) != len(want) || got["clanker_env"] != want["clanker_env"] ||
		got["clanker_layer"] != want["clanker_layer"] {
		t.Errorf("local.labels = %v, want %v", got, want)
	}
}

// traversal returns a reference such as local.labels as text, or "" for another expression.
func traversal(expression hclsyntax.Expression) string {
	reference, isReference := expression.(*hclsyntax.ScopeTraversalExpr)
	if !isReference {
		return ""
	}
	parts := []string{reference.Traversal.RootName()}
	for _, step := range reference.Traversal[1:] {
		if attribute, isAttribute := step.(hcl.TraverseAttr); isAttribute {
			parts = append(parts, attribute.Name)
		}
	}
	return strings.Join(parts, ".")
}
