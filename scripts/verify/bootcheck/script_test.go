// Package bootcheck tests scripts/verify/gcp-core-boot-check.sh with stand-ins for gcloud, go
// and curl. No test calls Google Cloud: the stand-ins are the only programs on PATH besides
// the system ones, and the environment holds no credential.
package bootcheck

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const script = "../gcp-core-boot-check.sh"

// fakeGcloud logs its arguments, gives a token, and reports that the instance and the image
// are not there, as gcloud does after the importer or an earlier run deleted them.
const fakeGcloud = `#!/bin/sh
echo "gcloud $*" >>"$LOG"
case "$*" in
"auth print-access-token") echo fixture-token ;;
*delete*) echo "ERROR: The resource was not found" >&2; exit 1 ;;
esac
`

// fakeGo writes a stand-in for the program of the product at the -o of `go build`. The
// stand-in logs its arguments and fails, so the check ends at the import and cleans up.
const fakeGo = `#!/bin/sh
echo "go $*" >>"$LOG"
previous=""
for option in "$@"; do
  if [ "$previous" = -o ]; then
    printf '#!/bin/sh\necho "clanker $*" >>"$LOG"\nexit 1\n' >"$option"
    chmod +x "$option"
  fi
  previous="$option"
done
`

// fakeCurl answers the Storage API with the status of CURL_GET for a look at the object and
// the status of CURL_DELETE for its deletion, and logs the request.
const fakeCurl = `#!/bin/sh
method=GET
previous=""
for option in "$@"; do
  if [ "$previous" = -X ]; then method="$option"; fi
  previous="$option"
done
echo "curl $method $*" >>"$LOG"
if [ "$method" = DELETE ]; then printf '%s' "${CURL_DELETE:-204}"; else
  printf '%s' "${CURL_GET:-404}"; fi
`

type result struct {
	code   int
	output string
	log    string
}

// run runs the script with the stand-ins and the given environment variables.
func run(t *testing.T, env []string, args ...string) result {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"gcloud": fakeGcloud, "go": fakeGo,
		"curl": fakeCurl} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	logPath := filepath.Join(dir, "log")
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + dir, "TMPDIR=" + dir,
		"LOG=" + logPath}, env...)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	err := cmd.Run()
	var exit *exec.ExitError
	code := 0
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(logPath)
	return result{code: code, output: output.String(), log: string(log)}
}

// required is the part of the command line that every run has.
var required = []string{"--project", "fixture-project", "--zone", "us-central1-a", "--bucket",
	"fixture-bucket"}

func with(extra ...string) []string {
	return append(append([]string{}, required...), extra...)
}

func TestTheScriptRefusesBadArgumentsBeforeItCallsGoogle(t *testing.T) {
	asset := []string{"--asset", "disk.tar.gz", "--info", "gcp.json"}
	tests := map[string]struct {
		args []string
		want string
	}{
		"no arguments":       {nil, "Usage:"},
		"no bucket":          {[]string{"--project", "p", "--zone", "z", "--yes-create"}, "Usage:"},
		"an unknown option":  {with("--yes-create", "--colour", "red"), "Usage:"},
		"an option no value": {with("--yes-create", "--arch"), "Usage:"},
		"an unknown arch":    {with("--yes-create", "--arch", "riscv64"), "Usage:"},
		"an unknown nic":     {with("--yes-create", "--nic", "e1000"), "Usage:"},
		"arm64 with virtio":  {with("--yes-create", "--nic", "virtio"), "no virtio-net"},
		"asset alone":        {with("--yes-create", "--asset", "disk.tar.gz"), "Usage:"},
		"info alone":         {with("--yes-create", "--info", "gcp.json"), "Usage:"},
		"a bad timeout":      {with("--yes-create", "--timeout", "0"), "Usage:"},
		"no confirmation":    {with(append([]string{"--arch", "amd64"}, asset...)...), "--yes-create"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			got := run(t, nil, test.args...)
			if got.code != 2 || !strings.Contains(got.output, test.want) {
				t.Errorf("exit %d with %q, want exit 2 with %q", got.code, got.output, test.want)
			}
			if got.log != "" {
				t.Errorf("the script called a program:\n%s", got.log)
			}
		})
	}
}

func TestTheUsageNamesTheArchitectureAndTheDriver(t *testing.T) {
	got := run(t, nil)
	for _, text := range []string{"--arch arm64|amd64", "--nic virtio|gvnic", "e2-small"} {
		if !strings.Contains(got.output, text) {
			t.Errorf("the usage lacks %q:\n%s", text, got.output)
		}
	}
}

func TestAnX86CheckRefusesAnArmMachineType(t *testing.T) {
	got := run(t, nil, with("--yes-create", "--arch", "amd64", "--machine-type", "t2a-standard-1",
		"--asset", "a", "--info", "i")...)
	if got.code != 1 || !strings.Contains(got.output, "is an Arm machine type") {
		t.Errorf("exit %d with %q", got.code, got.output)
	}
}

// assetFiles writes the files that --asset and --info name; the stand-in importer reads
// neither.
func assetFiles(t *testing.T) []string {
	t.Helper()
	dir := t.TempDir()
	asset, info := filepath.Join(dir, "disk.tar.gz"), filepath.Join(dir, "gcp.json")
	for _, path := range []string{asset, info} {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return []string{"--asset", asset, "--info", info}
}

// The default of an x86-64 check is virtio, and the importer is asked for the same.
func TestAnX86CheckImportsAnImageWithVirtioByDefault(t *testing.T) {
	got := run(t, nil, with(append([]string{"--yes-create", "--arch", "amd64"},
		assetFiles(t)...)...)...)
	if got.code != 1 {
		t.Errorf("exit %d, want 1 because the stand-in importer fails:\n%s", got.code,
			got.output)
	}
	if !strings.Contains(got.output, "architecture amd64, machine type e2-small, boot disk "+
		"pd-balanced, nic virtio") {
		t.Errorf("the check did not choose e2-small, pd-balanced and virtio:\n%s", got.output)
	}
	if !strings.Contains(got.log, "gcp import-image --project fixture-project --bucket "+
		"fixture-bucket") || !strings.Contains(got.log, "--arch amd64 --nic virtio") {
		t.Errorf("the importer was not asked for amd64 and virtio:\n%s", got.log)
	}
}

func TestAnX86CheckCanAskForGVNIC(t *testing.T) {
	got := run(t, nil, with(append([]string{"--yes-create", "--arch", "amd64", "--nic", "gvnic"},
		assetFiles(t)...)...)...)
	if !strings.Contains(got.log, "--arch amd64 --nic gvnic") {
		t.Errorf("the importer was not asked for amd64 and gvnic:\n%s", got.log)
	}
}

// The importer deletes the object, so the cleanup finds none and must not name one.
func TestTheCleanupDoesNotNameAnObjectThatIsGone(t *testing.T) {
	got := run(t, []string{"CURL_GET=404"}, with(append([]string{"--yes-create"},
		assetFiles(t)...)...)...)
	if strings.Contains(got.output, "LEFT") || strings.Contains(got.log, "DELETE") ||
		!strings.Contains(got.output, "no object gs://fixture-bucket/clanker-boot-") {
		t.Errorf("the cleanup of an object that is gone:\n%s\n%s", got.output, got.log)
	}
}

func TestTheCleanupDeletesAnObjectThatStaysWithTheStorageAPI(t *testing.T) {
	got := run(t, []string{"CURL_GET=200", "CURL_DELETE=204"}, with(append(
		[]string{"--yes-create"}, assetFiles(t)...)...)...)
	if !strings.Contains(got.output, "removed object gs://fixture-bucket/clanker-boot-") ||
		strings.Contains(got.output, "LEFT") {
		t.Errorf("the cleanup of an object that stays:\n%s", got.output)
	}
	if !strings.Contains(got.log, "curl DELETE") || !strings.Contains(got.log,
		"https://storage.googleapis.com/storage/v1/b/fixture-bucket/o/clanker-boot-") {
		t.Errorf("the object was not deleted with the Storage API:\n%s", got.log)
	}
	if strings.Contains(got.log, "gcloud storage") {
		t.Errorf("the cleanup used gcloud storage, which crashes in gcloud 575:\n%s", got.log)
	}
}

func TestTheCleanupNamesAnObjectThatItCannotDelete(t *testing.T) {
	got := run(t, []string{"CURL_GET=200", "CURL_DELETE=403"}, with(append(
		[]string{"--yes-create"}, assetFiles(t)...)...)...)
	if !strings.Contains(got.output, "LEFT: object gs://fixture-bucket/clanker-boot-") ||
		!strings.Contains(got.output, "answered 403") {
		t.Errorf("the cleanup did not name the object:\n%s", got.output)
	}
}
