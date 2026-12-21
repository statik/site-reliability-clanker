package setup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// bootstrapStack is the directory of layer 00-bootstrap on AWS in the files of the
// repository.
const bootstrapStack = "platform/stacks/aws/00-bootstrap"

// moduleSource matches a module of the same files: source = "../../../modules/aws/bucket".
var moduleSource = regexp.MustCompile(`(?m)^\s*source\s*=\s*"(\.\.?/[^"]*)"`)

// bootstrapCode returns the SHA-256 of the code of layer 00-bootstrap that Layers applies:
// the files of its stack and of the modules that it uses, with their paths. Only the files
// at the top of each directory count, as OpenTofu reads them: not the tests, not a
// .terraform directory, not a state that a run in a checkout left.
func (i *Installer) bootstrapCode() (string, error) {
	if i.Layers == nil {
		return "", errors.New("this program has no layers to apply 00-bootstrap with")
	}
	files := i.Layers.Source()
	if files == nil {
		return "", errors.New("the layers have no files to apply 00-bootstrap from")
	}
	dirs, err := codeDirs(files, bootstrapStack)
	if err != nil {
		return "", fmt.Errorf("read the code of 00-bootstrap: %w", err)
	}
	sum, err := codeSum(files, dirs)
	if err != nil {
		return "", fmt.Errorf("read the code of 00-bootstrap: %w", err)
	}
	return sum, nil
}

// codeDirs returns the directory of a stack and of each module that it uses, directly or
// through another module, sorted.
func codeDirs(files fs.FS, stack string) ([]string, error) {
	found := map[string]bool{}
	next := []string{stack}
	for len(next) > 0 {
		dir := next[0]
		next = next[1:]
		if found[dir] {
			continue
		}
		found[dir] = true
		modules, err := modulesOf(files, dir)
		if err != nil {
			return nil, err
		}
		next = append(next, modules...)
	}
	return slices.Sorted(maps.Keys(found)), nil
}

// modulesOf returns the directories of the modules that the OpenTofu files of a directory
// name by a relative path.
func modulesOf(files fs.FS, dir string) ([]string, error) {
	names, err := codeFiles(files, dir)
	if err != nil {
		return nil, err
	}
	modules := []string{}
	for _, name := range names {
		if !strings.HasSuffix(name, ".tf") {
			continue
		}
		text, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, err
		}
		for _, match := range moduleSource.FindAllSubmatch(text, -1) {
			module := path.Join(dir, string(match[1]))
			if !fs.ValidPath(module) {
				return nil, fmt.Errorf("%s uses the module %s, which is outside the files",
					name, match[1])
			}
			modules = append(modules, module)
		}
	}
	return modules, nil
}

// codeFiles returns the paths of the files at the top of a directory that count in the
// code, sorted.
func codeFiles(files fs.FS, dir string) ([]string, error) {
	entries, err := fs.ReadDir(files, dir)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, entry := range entries {
		if entry.Type().IsRegular() && countsInCode(entry.Name()) {
			names = append(names, path.Join(dir, entry.Name()))
		}
	}
	return names, nil
}

// countsInCode reports whether a file counts in the code: the lock of the providers, and
// each file that is not hidden, such as .DS_Store, and that is not a state or a plan.
func countsInCode(name string) bool {
	if name == ".terraform.lock.hcl" {
		return true
	}
	return !strings.HasPrefix(name, ".") && !strings.Contains(name, ".tfstate") &&
		!strings.HasSuffix(name, ".tfplan")
}

// codeSum returns the SHA-256 of the path, the length and the content of each file of the
// directories, in the order of the paths.
func codeSum(files fs.FS, dirs []string) (string, error) {
	sum := sha256.New()
	for _, dir := range dirs {
		names, err := codeFiles(files, dir)
		if err != nil {
			return "", err
		}
		for _, name := range names {
			content, err := fs.ReadFile(files, name)
			if err != nil {
				return "", err
			}
			sum.Write([]byte(name + "\x00" + strconv.Itoa(len(content)) + "\x00"))
			sum.Write(content)
		}
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// operatorVariable is the input of the layers that names the role of the person who
// applies the home stack.
const operatorVariable = "operator_principal_arn"

// installerSettings are the settings of the core that phase 2 writes from the inputs of
// the installer, as settings.tf of the home stack makes them: the model, the licence key of
// Connect, the number of approvers of a T3 change and the inputs of the layers. The other
// settings come from the resources of the stack or are random, and no input changes them.
// The inputs of the layers leave out the role of the person, which the review cannot know
// without AWS.
func installerSettings(vars HomeVars, outputs HomeOutputs) (map[string]string, error) {
	settings := modelSettings(vars)
	if vars.ModelKey != "" {
		settings["OPENROUTER_API_KEY"] = vars.ModelKey
	}
	if vars.ConnectLicenseKey != "" {
		settings["CLANKER_PACK_CONNECT_LICENSE_KEY"] = vars.ConnectLicenseKey
		settings["CLANKER_PACK_CONNECT_VM_LICENSE_KEY"] = vars.ConnectLicenseKey
	}
	if vars.T3Approvers != 0 {
		settings["CLANKER_T3_APPROVERS"] = strconv.Itoa(vars.T3Approvers)
	}
	// No subnets and no tags are the same input as an empty list and an empty map.
	vars.Subnets = append([]string{}, vars.Subnets...)
	if vars.Tags == nil {
		vars.Tags = map[string]string{}
	}
	layers, err := layerVariables(vars, outputs, "")
	if err != nil {
		return nil, err
	}
	delete(layers, operatorVariable)
	encoded, err := json.Marshal(layers)
	if err != nil {
		return nil, err
	}
	settings["CLANKER_AWS_LAYER_VARIABLES"] = string(encoded)
	return settings, nil
}

// modelSettings are the settings of a model on Amazon Bedrock: the provider and the
// inference profile of each role.
func modelSettings(vars HomeVars) map[string]string {
	settings := map[string]string{}
	if len(vars.BedrockModels) == 0 {
		return settings
	}
	settings["CLANKER_LLM_PROVIDER"] = "bedrock"
	for role, model := range vars.BedrockModels {
		settings["CLANKER_LLM_MODEL_"+strings.ToUpper(role)] = model
	}
	return settings
}

// settingDigests returns the SHA-256 of the name and the value of each setting that phase
// 2 writes from the inputs, by its name. The record keeps them, and never a value.
func settingDigests(vars HomeVars, outputs HomeOutputs) (map[string]string, error) {
	settings, err := installerSettings(vars, outputs)
	if err != nil {
		return nil, fmt.Errorf("make the settings of the core: %w", err)
	}
	digests := make(map[string]string, len(settings))
	for name, value := range settings {
		sum := sha256.Sum256([]byte(name + "\x00" + value))
		digests[name] = hex.EncodeToString(sum[:])
	}
	return digests, nil
}
