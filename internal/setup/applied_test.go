package setup

import (
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/statik/site-reliability-clanker/internal/setup/stack"
)

// codeOf returns the SHA-256 of the code of 00-bootstrap in the files.
func codeOf(t *testing.T, files fs.FS) string {
	t.Helper()
	code, err := (&Installer{Layers: &fakeLayers{source: files}}).bootstrapCode()
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func TestTheCodeOf00BootstrapIsItsStackAndTheModulesThatItUses(t *testing.T) {
	dirs, err := codeDirs(os.DirFS(repoRoot(t)), bootstrapStack)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"platform/modules/aws/agent-identities", "platform/modules/aws/bucket",
		bootstrapStack}
	if !slices.Equal(dirs, want) {
		t.Errorf("the directories of the code of 00-bootstrap are %q, want %q", dirs, want)
	}
}

// mapFile is a file of a tree in memory.
func mapFile(text string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(text)} }

// bootstrapFiles is a small tree of 00-bootstrap with one module.
func bootstrapFiles() fstest.MapFS {
	const bucket, other = "platform/modules/aws/bucket/", "platform/stacks/aws/10-network/"
	return fstest.MapFS{
		bootstrapStack + "/main.tf": mapFile("module \"bucket\" {\n  source = " +
			"\"../../../modules/aws/bucket\"\n}\n"),
		bootstrapStack + "/terraform.tfvars":       mapFile("ttl_hours = 168\n"),
		bootstrapStack + "/.terraform.lock.hcl":    mapFile("provider \"aws\" {}\n"),
		bootstrapStack + "/tests/scope.tftest.hcl": mapFile("run \"a\" {}\n"),
		bucket + "main.tf":                         mapFile("resource \"x\" \"y\" {}\n"),
		bucket + "tests/bucket.tftest.hcl":         mapFile("run \"b\" {}\n"),
		"platform/modules/aws/network/main.tf":     mapFile("resource \"n\" \"m\" {}\n"),
		other + "main.tf":                          mapFile("module \"n\" {}\n"),
	}
}

// The digest changes with each file that OpenTofu reads for 00-bootstrap, and with no
// other file: a checkout and the files of a release of one commit give the same digest.
func TestTheCodeOf00BootstrapChangesWithWhatOpenTofuReads(t *testing.T) {
	base := codeOf(t, bootstrapFiles())
	changes := map[string]func(fstest.MapFS){
		"the stack": func(files fstest.MapFS) {
			files[bootstrapStack+"/variables.tf"] = mapFile("# new\n")
		},
		"the inputs of the stack": func(files fstest.MapFS) {
			files[bootstrapStack+"/terraform.tfvars"] = mapFile("ttl_hours = 1\n")
		},
		"the lock of the providers": func(files fstest.MapFS) {
			files[bootstrapStack+"/.terraform.lock.hcl"] = mapFile("")
		},
		"a module that it uses": func(files fstest.MapFS) {
			files["platform/modules/aws/bucket/main.tf"] = mapFile("# new\n")
		},
		"the name of a file": func(files fstest.MapFS) {
			moved := files["platform/modules/aws/bucket/main.tf"]
			delete(files, "platform/modules/aws/bucket/main.tf")
			files["platform/modules/aws/bucket/other.tf"] = moved
		},
	}
	for name, change := range changes {
		files := bootstrapFiles()
		change(files)
		if codeOf(t, files) == base {
			t.Errorf("a change of %s keeps the digest", name)
		}
	}
	same := map[string]func(fstest.MapFS){
		"a test": func(files fstest.MapFS) {
			files[bootstrapStack+"/tests/scope.tftest.hcl"] = mapFile("")
		},
		"a module that it does not use": func(files fstest.MapFS) {
			files["platform/modules/aws/network/main.tf"] = mapFile("")
		},
		"another layer": func(files fstest.MapFS) {
			files["platform/stacks/aws/10-network/main.tf"] = mapFile("")
		},
		"the working data of a run in a checkout": func(files fstest.MapFS) {
			for _, name := range []string{".terraform/modules/modules.json", "terraform.tfstate",
				"terraform.tfstate.backup", "home.tfplan", ".DS_Store"} {
				files[bootstrapStack+"/"+name] = mapFile("x")
			}
		},
	}
	for name, change := range same {
		files := bootstrapFiles()
		change(files)
		if codeOf(t, files) != base {
			t.Errorf("a change of %s changes the digest", name)
		}
	}
}

func TestTheCodeOf00BootstrapNeedsItsFiles(t *testing.T) {
	outside := bootstrapFiles()
	outside[bootstrapStack+"/main.tf"] = mapFile("module \"m\" {\n  source = " +
		"\"../../../../../elsewhere\"\n}\n")
	missing := bootstrapFiles()
	delete(missing, "platform/modules/aws/bucket/main.tf")
	delete(missing, "platform/modules/aws/bucket/tests/bucket.tftest.hcl")
	for name, installer := range map[string]*Installer{
		"no layers":             {},
		"layers without files":  {Layers: &fakeLayers{}},
		"a module outside":      {Layers: &fakeLayers{source: outside}},
		"a module that is gone": {Layers: &fakeLayers{source: missing}},
		"no 00-bootstrap":       {Layers: &fakeLayers{source: fstest.MapFS{}}},
	} {
		if code, err := installer.bootstrapCode(); err == nil {
			t.Errorf("%s: the code is %s, want an error", name, code)
		}
	}
}

// The settings that the installer models are those that settings.tf of the home stack
// writes, with the same names: a setting or an input of the layers that one of them
// renames, as instance_tags became required_tags, fails here.
func TestTheSettingsOfTheInstallerAreThoseOfTheHomeStack(t *testing.T) {
	files, err := stack.AWS()
	if err != nil {
		t.Fatal(err)
	}
	text, err := fs.ReadFile(files, "settings.tf")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)layer_variables = jsonencode\(\{(.*?)\}\)`).FindSubmatch(text)
	if block == nil {
		t.Fatal("settings.tf has no layer_variables = jsonencode({...})")
	}
	stackNames := []string{}
	key := regexp.MustCompile(`(?m)^\s*([a-z_]+)\s*=`)
	for _, match := range key.FindAllSubmatch(block[1], -1) {
		stackNames = append(stackNames, string(match[1]))
	}
	slices.Sort(stackNames)
	variables, err := layerVariables(savedInputs(),
		HomeOutputs{CoreURL: "https://src-test.example.com"}, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if goNames := slices.Sorted(maps.Keys(variables)); !slices.Equal(goNames, stackNames) {
		t.Errorf("the inputs of the layers are %q in Go and %q in settings.tf", goNames,
			stackNames)
	}
	vars := savedInputs()
	vars.BedrockModels = map[string]string{"author": "global.model-a"}
	settings, err := installerSettings(vars, HomeOutputs{})
	if err != nil {
		t.Fatal(err)
	}
	for name := range settings {
		if strings.HasPrefix(name, "CLANKER_LLM_MODEL_") {
			name = `"CLANKER_LLM_MODEL_${upper(role)}"`
		}
		if !regexp.MustCompile(`(^|[^A-Z_])` + regexp.QuoteMeta(name) + `\s*=`).Match(text) {
			t.Errorf("settings.tf writes no setting %s", name)
		}
	}
}

func TestTheSettingsDoNotTellNoInputFromAnEmptyOne(t *testing.T) {
	empty := savedInputs()
	empty.Subnets, empty.Tags = []string{}, map[string]string{}
	none := savedInputs()
	none.Subnets, none.Tags = nil, nil
	if !maps.Equal(digestsOf(empty, HomeOutputs{}), digestsOf(none, HomeOutputs{})) {
		t.Error("no subnets and no tags give other digests than empty ones")
	}
	digests := digestsOf(savedInputs(), HomeOutputs{})
	for name, digest := range digests {
		if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(digest) {
			t.Errorf("the digest of %s is %q", name, digest)
		}
	}
	if names := slices.Sorted(maps.Keys(digests)); !slices.Equal(names, []string{
		"CLANKER_AWS_LAYER_VARIABLES", "CLANKER_T3_APPROVERS", "OPENROUTER_API_KEY"}) {
		t.Errorf("the settings of the inputs are %q", names)
	}
}

// The record of the packs gets the zone and the host name of the dashboard, in lowercase,
// or nothing when one of them is missing, as in a record from before the home stack applied.
func TestTheRecordOfThePacksNeedsTheZoneAndTheDashboard(t *testing.T) {
	vars := savedInputs()
	got := recordVariables(vars, HomeOutputs{CoreURL: "https://SRC-test.Example.com"})
	if !maps.Equal(got, map[string]string{"dns_zone_id": "ZEXAMPLE",
		"app_domain": "src-test.example.com"}) {
		t.Errorf("record variables %v", got)
	}
	for _, core := range []string{"", "http://127.0.0.1:7070"} {
		if got := recordVariables(vars, HomeOutputs{CoreURL: core}); len(got) != 0 {
			t.Errorf("with the core at %q: %v", core, got)
		}
	}
	vars.ZoneID = ""
	if got := recordVariables(vars, HomeOutputs{CoreURL: "https://src-test.example.com"}); len(got) != 0 {
		t.Errorf("without the zone: %v", got)
	}
}
