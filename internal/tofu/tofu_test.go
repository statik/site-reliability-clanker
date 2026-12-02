package tofu

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestThePinHasEachPlatformOfARelease(t *testing.T) {
	pin := Pinned()
	if !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`).MatchString(pin.Version) {
		t.Errorf("the pinned version is %q", pin.Version)
	}
	for _, platform := range []string{"darwin_amd64", "darwin_arm64", "linux_amd64",
		"linux_arm64"} {
		if len(pin.Sums[platform]) != 64 {
			t.Errorf("the pin has no SHA-256 for %s: %v", platform, pin.Sums)
		}
	}
}

// TestCIAndTheRunnerImageRunThePinnedRelease keeps one release of OpenTofu in the repository:
// the stacks are tested in CI and applied by the runner image with the release that the
// installer runs.
func TestCIAndTheRunnerImageRunThePinnedRelease(t *testing.T) {
	version := Pinned().Version
	for file, pattern := range map[string]string{
		"../../.github/workflows/ci.yaml": `tofu_version: (\S+)`,
		"../../build/runner/Dockerfile":   `ARG TOFU_VERSION=(\S+)`,
	} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		found := regexp.MustCompile(pattern).FindAllStringSubmatch(string(data), -1)
		if len(found) == 0 {
			t.Errorf("%s does not name a release of OpenTofu with %s", file, pattern)
		}
		for _, match := range found {
			if match[1] != version {
				t.Errorf("%s runs OpenTofu %s, and internal/tofu/opentofu.sums pins %s",
					file, match[1], version)
			}
		}
	}
}

func TestParsePinRefusesWhatIsNotOnePinnedRelease(t *testing.T) {
	sum := strings.Repeat("a", 64)
	arm := sum + "  tofu_1.0.0_darwin_arm64.zip\n"
	for name, text := range map[string]string{
		"empty":         "# only a comment\n",
		"two releases":  arm + sum + "  tofu_1.0.1_linux_amd64.zip\n",
		"two lines":     arm + arm,
		"short sum":     "abc  tofu_1.0.0_darwin_arm64.zip\n",
		"not a zip":     sum + "  tofu_1.0.0_darwin_arm64.tar.gz\n",
		"one space":     sum + " tofu_1.0.0_darwin_arm64.zip\n",
		"other program": sum + "  terraform_1.0.0_darwin_arm64.zip\n",
	} {
		if _, err := ParsePin(text); err == nil {
			t.Errorf("%s: ParsePin accepted %q", name, text)
		}
	}
}

// release is a stand-in for a release of OpenTofu: a server with the zip of this platform,
// and a pin with its SHA-256.
type release struct {
	pin      Pin
	server   *httptest.Server
	requests atomic.Int32
	body     []byte
}

func newRelease(t *testing.T, files map[string]string) *release {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for name, text := range files {
		file, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(file, text); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buffer.Bytes())
	r := &release{body: buffer.Bytes(), pin: Pin{Version: "9.8.7",
		Sums: map[string]string{Platform(): hex.EncodeToString(sum[:])}}}
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,
		req *http.Request) {
		r.requests.Add(1)
		if req.URL.Path != "/v9.8.7/tofu_9.8.7_"+Platform()+".zip" ||
			req.Header.Get("User-Agent") != userAgent {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(r.body)
	}))
	t.Cleanup(r.server.Close)
	return r
}

func (r *release) finder(dataDir string) Finder {
	return Finder{Release: true, DataDir: dataDir, Downloads: r.server.URL,
		HTTP: r.server.Client(), Pin: r.pin, Executable: "/usr/local/bin/clanker",
		LookPath: func(string) (string, error) { return "/opt/homebrew/bin/tofu", nil }}
}

var programFiles = map[string]string{"tofu": "#!/bin/sh\necho 9.8.7\n",
	"LICENSE": "Mozilla Public License Version 2.0\n", "README.md": "not kept\n"}

// entries lists what a directory holds, or nothing when it does not exist.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	found, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, entry := range found {
		names = append(names, entry.Name())
	}
	return names
}

func TestAReleaseBuildDownloadsThePinnedReleaseOnce(t *testing.T) {
	r := newRelease(t, programFiles)
	data := t.TempDir()
	finder := r.finder(data)
	want := Program{Path: filepath.Join(data, "tools", "tofu", "9.8.7", "tofu"),
		Version: "9.8.7", Origin: FromDownload,
		Download:    r.server.URL + "/v9.8.7/tofu_9.8.7_" + Platform() + ".zip",
		PluginCache: filepath.Join(data, "plugin-cache")}
	if located, err := finder.Locate(); err != nil || located != want {
		t.Fatalf("Locate = %+v, %v; want %+v", located, err, want)
	}
	var log bytes.Buffer
	program, err := finder.Find(context.Background(), &log)
	want.Download = ""
	if err != nil || program != want {
		t.Fatalf("Find = %+v, %v; want %+v", program, err, want)
	}
	checkInstalled(t, want.Path)
	if !strings.Contains(log.String(), "Downloading OpenTofu 9.8.7 from "+r.server.URL) ||
		!strings.Contains(log.String(), "OpenTofu 9.8.7, downloaded: "+want.Path) {
		t.Errorf("the log is %q", log.String())
	}
	if _, err := finder.Find(context.Background(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := r.requests.Load(); got != 1 {
		t.Errorf("the release was downloaded %d times, want once", got)
	}
}

// checkInstalled checks that the directory of a release holds the program, executable, and
// its licence, and nothing else.
func checkInstalled(t *testing.T, program string) {
	t.Helper()
	info, err := os.Stat(program)
	if err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("the program is %v, %v; want an executable file", info, err)
	}
	got := entries(t, filepath.Dir(program))
	if !slices.Equal(got, []string{"LICENSE", "tofu"}) {
		t.Errorf("the directory of the release holds %v, want LICENSE and tofu", got)
	}
}

// assertNothingInstalled checks that a failed download left no file in the directory of
// the tools.
func assertNothingInstalled(t *testing.T, data string) {
	t.Helper()
	if got := entries(t, filepath.Join(data, "tools", "tofu")); len(got) != 0 {
		t.Errorf("a failed download left %v", got)
	}
}

func TestADownloadWithAnotherChecksumInstallsNothing(t *testing.T) {
	r := newRelease(t, programFiles)
	r.pin.Sums[Platform()] = strings.Repeat("0", 64)
	data := t.TempDir()
	_, err := r.finder(data).Find(context.Background(), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "this program expects "+
		strings.Repeat("0", 64)) || !strings.Contains(err.Error(), "nothing was installed") {
		t.Fatalf("Find = %v, want a refusal of the checksum", err)
	}
	assertNothingInstalled(t, data)
}

func TestADownloadWithoutTheInternetSaysSoAndInstallsNothing(t *testing.T) {
	r := newRelease(t, programFiles)
	r.server.Close()
	data := t.TempDir()
	_, err := r.finder(data).Find(context.Background(), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "download OpenTofu 9.8.7 from "+
		r.server.URL) || !strings.Contains(err.Error(), "connect this machine to the internet") {
		t.Fatalf("Find = %v, want an error that names the download", err)
	}
	assertNothingInstalled(t, data)
}

func TestADownloadThatTheServerRefusesInstallsNothing(t *testing.T) {
	r := newRelease(t, programFiles)
	r.pin.Version = "9.9.9"
	data := t.TempDir()
	_, err := r.finder(data).Find(context.Background(), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "404 Not Found") {
		t.Fatalf("Find = %v, want the answer of the server", err)
	}
	assertNothingInstalled(t, data)
}

func TestAZipWithoutTheProgramInstallsNothing(t *testing.T) {
	r := newRelease(t, map[string]string{"LICENSE": "only a licence\n"})
	data := t.TempDir()
	_, err := r.finder(data).Find(context.Background(), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "the zip has no program tofu") {
		t.Fatalf("Find = %v", err)
	}
	assertNothingInstalled(t, data)
}

func TestAPlatformWithoutAPinIsAnError(t *testing.T) {
	err := Pinned().Fetch(context.Background(), http.DefaultClient, "http://127.0.0.1:1",
		"plan9_386", filepath.Join(t.TempDir(), "tofu"))
	if err == nil || !strings.Contains(err.Error(), "is not pinned for plan9_386") {
		t.Errorf("Fetch = %v", err)
	}
}

// app makes the bundle of the macOS app with clanker and, when bundled, tofu in
// Contents/MacOS. It returns the path of clanker.
func app(t *testing.T, bundled bool) string {
	t.Helper()
	macOS := filepath.Join(t.TempDir(), "Site Reliability Clanker.app", "Contents", "MacOS")
	if err := os.MkdirAll(macOS, 0o755); err != nil {
		t.Fatal(err)
	}
	names := []string{"clanker"}
	if bundled {
		names = append(names, "tofu")
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(macOS, name), []byte("#!/bin/sh\n"),
			0o755); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(macOS, "clanker")
}

func TestTheAppRunsItsOwnCopyInEachBuild(t *testing.T) {
	executable := app(t, true)
	want, err := filepath.EvalSymlinks(filepath.Join(filepath.Dir(executable), "tofu"))
	if err != nil {
		t.Fatal(err)
	}
	for _, isRelease := range []bool{true, false} {
		finder := Finder{Release: isRelease, Executable: executable, DataDir: t.TempDir()}
		program, err := finder.Find(context.Background(), io.Discard)
		if err != nil || program.Path != want || program.Origin != FromApp ||
			program.Version != Pinned().Version {
			t.Errorf("release %v: Find = %+v, %v; want %s", isRelease, program, err, want)
		}
	}
}

func TestATofuNextToAProgramOutsideAnAppIsNotTheRelease(t *testing.T) {
	r := newRelease(t, programFiles)
	bin := t.TempDir()
	for _, name := range []string{"clanker", "tofu"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	finder := r.finder(t.TempDir())
	finder.Executable = filepath.Join(bin, "clanker")
	program, err := finder.Locate()
	if err != nil || program.Origin != FromDownload {
		t.Errorf("Locate = %+v, %v; want the download of the pinned release", program, err)
	}
	finder.Executable = app(t, false)
	if program, err := finder.Locate(); err != nil || program.Origin != FromDownload {
		t.Errorf("an app without tofu: Locate = %+v, %v; want the download", program, err)
	}
}

func TestADevelopmentBuildRunsTheTofuOnPath(t *testing.T) {
	data := t.TempDir()
	finder := Finder{DataDir: data, Executable: "/usr/local/bin/clanker",
		LookPath: func(name string) (string, error) { return "/opt/homebrew/bin/" + name, nil }}
	var log bytes.Buffer
	program, err := finder.Find(context.Background(), &log)
	if err != nil || program.Path != "/opt/homebrew/bin/tofu" || program.Origin != FromPath ||
		program.Version != "" {
		t.Fatalf("Find = %+v, %v", program, err)
	}
	if !strings.Contains(log.String(), "OpenTofu on PATH: /opt/homebrew/bin/tofu") {
		t.Errorf("the log is %q", log.String())
	}
	finder.LookPath = func(string) (string, error) { return "", errors.New("not found") }
	if _, err := finder.Find(context.Background(), io.Discard); err == nil ||
		!strings.Contains(err.Error(), "brew install opentofu") {
		t.Errorf("Find without tofu = %v", err)
	}
}

func TestProvidersGoToThePluginCacheOfTheDataDirectory(t *testing.T) {
	data := t.TempDir()
	finder := Finder{DataDir: data, Executable: app(t, true)}
	program, err := finder.Find(context.Background(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(data, "plugin-cache")
	if !slices.Equal(program.Env(), []string{"TF_PLUGIN_CACHE_DIR=" + cache}) {
		t.Errorf("Env = %q", program.Env())
	}
	if info, err := os.Stat(cache); err != nil || !info.IsDir() {
		t.Errorf("the plugin cache is %v, %v; want a directory", info, err)
	}
	if env := (Program{Path: "tofu"}).Env(); env != nil {
		t.Errorf("a program without a cache has the environment %q", env)
	}
}

func TestAReleaseBuildWithoutADataDirectoryCannotDownload(t *testing.T) {
	r := newRelease(t, programFiles)
	if _, err := r.finder("").Locate(); err == nil || !strings.Contains(err.Error(), "--data") {
		t.Errorf("Locate = %v", err)
	}
}
