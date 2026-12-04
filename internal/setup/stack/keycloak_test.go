package stack

import (
	"io/fs"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	realmVariable = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	// mapKey matches the name of an attribute of a block that is written as NAME = value.
	mapKey = regexp.MustCompile(`(?m)^\s*([A-Z][A-Z0-9_]*)\s*=`)
	// secretNames matches the list of the names of the secrets of Keycloak.
	secretNames = regexp.MustCompile(`(?s)idp_setting_names\s*=\s*toset\(\[(.*?)\]\)`)
	quotedName  = regexp.MustCompile(`"([A-Z][A-Z0-9_]*)"`)
)

// block returns the text of the local value `name = {` up to its closing brace.
func block(t *testing.T, tf, name string) string {
	t.Helper()
	pattern := regexp.MustCompile(`(?ms)^\s*` + name + `\s*=\s*\{\n(.*?)^\s*\}\n`)
	match := pattern.FindStringSubmatch(tf)
	if match == nil {
		t.Fatalf("no local value %q in the .tf files of the stack", name)
	}
	return match[1]
}

func keysOf(t *testing.T, tf, name string) []string {
	t.Helper()
	var names []string
	for _, match := range mapKey.FindAllStringSubmatch(block(t, tf, name), -1) {
		names = append(names, match[1])
	}
	return names
}

func allTofuFiles(t *testing.T, files fs.FS) string {
	t.Helper()
	paths, err := fs.Glob(files, "*.tf")
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, path := range paths {
		text, err := fs.ReadFile(files, path)
		if err != nil {
			t.Fatal(err)
		}
		all.Write(text)
		all.WriteByte('\n')
	}
	return all.String()
}

// TestEachStackGivesKeycloakEveryVariableOfTheRealm fails when the realm reads a ${NAME}
// that the stack does not give to the container of Keycloak, which then exits at start. The
// container gets the values of realm_values and the secrets of idp_settings.
func TestEachStackGivesKeycloakEveryVariableOfTheRealm(t *testing.T) {
	var read []string
	for _, match := range realmVariable.FindAllStringSubmatch(KeycloakRealm(), -1) {
		read = append(read, match[1])
	}
	if len(read) == 0 {
		t.Fatal("the realm reads no variable: the pattern of this test is wrong")
	}
	for _, home := range stacks {
		files, err := home.files()
		if err != nil {
			t.Fatal(err)
		}
		tf := allTofuFiles(t, files)
		values := keysOf(t, tf, "realm_values")
		settings := keysOf(t, tf, "idp_settings")
		for _, name := range read {
			if !slices.Contains(values, name) && !slices.Contains(settings, name) {
				t.Errorf("%s: the realm reads ${%s}, which the stack gives neither in "+
					"realm_values nor in idp_settings", home.dir, name)
			}
		}
		listed := quotedName.FindAllStringSubmatch(secretNames.FindString(tf), -1)
		for _, name := range settings {
			if !slices.ContainsFunc(listed, func(m []string) bool { return m[1] == name }) {
				t.Errorf("%s: idp_settings has %s, which idp_setting_names lacks, so no "+
					"secret carries it", home.dir, name)
			}
		}
	}
}

// TestTheVMReadsTheLastLineOfAnAttribute runs the helper of keycloak-vm.sh on a value that,
// as OpenTofu writes it, has no newline after its last line. The VM lost the last
// environment variable and the last secret of Keycloak when it read them with read alone.
func TestTheVMReadsTheLastLineOfAnAttribute(t *testing.T) {
	script := `source keycloak-vm.sh
attribute() { printf 'A=1\nB=2\nC=3'; }
while IFS= read -r line; do echo "got ${line}"; done < <(attribute_lines x)
attribute() { :; }
while IFS= read -r line; do echo "empty ${line}"; done < <(attribute_lines x)`
	command := exec.Command("bash", "-c", script)
	command.Dir = "gcp"
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := "got A=1\ngot B=2\ngot C=3\n"
	if string(out) != want {
		t.Fatalf("lines read = %q, want %q", out, want)
	}
}
