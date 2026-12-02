package setup

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/tofu"
)

// pinnedRelease serves a stand-in for the pinned release of OpenTofu. Its program records
// each call with its plugin cache and runs the stand-in of web/scripts/fixtures/aws-account.
type pinnedRelease struct {
	server   *httptest.Server
	requests atomic.Int32
	pin      tofu.Pin
	// ran is the file of the calls of the program of the release.
	ran string
}

func newPinnedRelease(t *testing.T, repo string) *pinnedRelease {
	t.Helper()
	ran := filepath.Join(t.TempDir(), "ran")
	fixture := filepath.Join(repo, "web", "scripts", "fixtures", "aws-account", "tofu")
	program := "#!/bin/sh\necho \"cache=$TF_PLUGIN_CACHE_DIR $*\" >>'" + ran + "'\n" +
		"exec '" + fixture + "' \"$@\"\n"
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	file, err := writer.Create("tofu")
	if err == nil {
		_, err = file.Write([]byte(program))
	}
	if err == nil {
		err = writer.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive.Bytes())
	p := &pinnedRelease{ran: ran, pin: tofu.Pin{Version: "9.8.7",
		Sums: map[string]string{tofu.Platform(): hex.EncodeToString(sum[:])}}}
	path := "/v9.8.7/tofu_9.8.7_" + tofu.Platform() + ".zip"
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,
		r *http.Request) {
		p.requests.Add(1)
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(archive.Bytes())
	}))
	t.Cleanup(p.server.Close)
	return p
}

// finder is the finder of a release build outside the app, with dataDir.
func (p *pinnedRelease) finder(dataDir string) tofu.Finder {
	return tofu.Finder{Release: true, DataDir: dataDir, Downloads: p.server.URL,
		HTTP: p.server.Client(), Pin: p.pin, Executable: "/usr/local/bin/clanker"}
}

func TestAReleaseBuildInstallsAndRemovesWithThePinnedOpenTofu(t *testing.T) {
	s := newInstallStage(t)
	release := newPinnedRelease(t, s.repo)
	data := t.TempDir()
	installer := s.installer()
	installer.Tofu = release.finder(data)
	if _, err := installer.Install(context.Background(), s.input(), s.report()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	program := filepath.Join(data, "tools", "tofu", "9.8.7", "tofu")
	checkPinnedInstall(t, s, release, data)
	s.steps = nil
	removal := InstallInput{Env: "fixture", Profile: "fixture-operator"}
	if err := installer.Uninstall(context.Background(), removal, s.report()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	if destroy := s.layers.destroys[0].Tofu; destroy.Path != program {
		t.Errorf("the destroy of the layers got the OpenTofu %+v", destroy)
	}
	if !strings.Contains(s.file(release.ran), "destroy") {
		t.Errorf("the removal did not run the pinned release: %q", s.file(release.ran))
	}
	if got := release.requests.Load(); got != 1 {
		t.Errorf("the release was downloaded %d times, want once", got)
	}
}

// checkPinnedInstall checks that an installation downloaded the pinned release into data,
// named it in the log, and ran it with the plugin cache of data for the home stack and
// for layer 00-bootstrap.
func checkPinnedInstall(t *testing.T, s *installStage, release *pinnedRelease, data string) {
	t.Helper()
	program := filepath.Join(data, "tools", "tofu", "9.8.7", "tofu")
	cache := filepath.Join(data, "plugin-cache")
	for _, want := range []string{"Downloading OpenTofu 9.8.7 from " + release.server.URL,
		"OpenTofu 9.8.7, downloaded: " + program} {
		if !strings.Contains(strings.Join(s.lines, "\n"), want) {
			t.Errorf("the log has no line %q", want)
		}
	}
	ran := s.file(release.ran)
	if !strings.Contains(ran, "cache="+cache+" apply -no-color -input=false") {
		t.Errorf("the pinned release ran %q, want the applies of the home stack with the "+
			"plugin cache %s", ran, cache)
	}
	if boot := s.layers.boots[0].Tofu; boot.Path != program || boot.PluginCache != cache {
		t.Errorf("layer 00-bootstrap got the OpenTofu %+v", boot)
	}
}

func TestAReleaseBuildThatCannotDownloadOpenTofuStopsInItsFirstStep(t *testing.T) {
	s := newInstallStage(t)
	release := newPinnedRelease(t, s.repo)
	release.server.Close()
	installer := s.installer()
	installer.Tofu = release.finder(t.TempDir())
	_, err := installer.Install(context.Background(), s.input(), s.report())
	if err == nil || !strings.Contains(err.Error(), "step 1 of") ||
		!strings.Contains(err.Error(), "connect this machine to the internet") {
		t.Fatalf("Install = %v", err)
	}
	if calls := s.calls("tofu"); len(calls) != 0 {
		t.Errorf("tofu ran: %q", calls)
	}
}

// bundledApp makes a macOS app with clanker and tofu in Contents/MacOS and returns the path
// of its clanker.
func bundledApp(t *testing.T) string {
	t.Helper()
	macOS := filepath.Join(t.TempDir(), "Site Reliability Clanker.app", "Contents", "MacOS")
	if err := os.MkdirAll(macOS, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"clanker", "tofu"} {
		if err := os.WriteFile(filepath.Join(macOS, name), []byte("#!/bin/sh\n"),
			0o755); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(macOS, "clanker")
}

func TestCheckThisMachineNeedsNoOpenTofuInAReleaseBuild(t *testing.T) {
	missing := func(string) (string, error) { return "", errors.New("not found") }
	found := func(name string) (string, error) { return "/opt/homebrew/bin/" + name, nil }
	data := t.TempDir()
	pinned := tofu.Pinned().Version
	app := bundledApp(t)
	for name, test := range map[string]struct {
		finder tofu.Finder
		ok     bool
		detail string
	}{
		"release": {tofu.Finder{Release: true, DataDir: data, LookPath: missing,
			Executable: "/usr/local/bin/clanker"}, true, "OpenTofu " + pinned + " of the " +
			"release: the installer downloads it once into " +
			filepath.Join(data, "tools", "tofu", pinned)},
		"app": {tofu.Finder{Release: true, DataDir: data, LookPath: missing,
			Executable: app}, true, "OpenTofu " + pinned + ", bundled with the app: "},
		"development": {tofu.Finder{LookPath: found, Executable: "/usr/local/bin/clanker"},
			true, "/opt/homebrew/bin/tofu"},
		"development without tofu": {tofu.Finder{LookPath: missing,
			Executable: "/usr/local/bin/clanker"}, false, "not installed"},
	} {
		check := TofuCheck(test.finder)
		if check.Name != "tofu" || check.OK != test.ok ||
			!strings.HasPrefix(check.Detail, test.detail) {
			t.Errorf("%s: the check is %+v, want ok %v and %q", name, check, test.ok,
				test.detail)
		}
		if !check.OK && check.Fix != "brew install opentofu" {
			t.Errorf("%s: the fix is %q", name, check.Fix)
		}
	}
}

func TestTheWizardOfAReleaseBuildReportsItsOpenTofu(t *testing.T) {
	server, handler := releaseServer(t)
	stubCheckoutTools(t, "tofu")
	data := t.TempDir()
	server.installer.Tofu = tofu.Finder{Release: true, DataDir: data,
		Executable: "/usr/local/bin/clanker"}
	_, answer := request(t, handler, server.Token(), http.MethodGet, "/api/checks?target=aws", "")
	if answer["ready"] != true {
		t.Errorf("a release build without tofu on PATH is not ready: %v", answer)
	}
	for _, check := range answer["checks"].([]any) {
		fields := check.(map[string]any)
		if fields["name"] == "tofu" && !strings.Contains(fields["detail"].(string),
			"OpenTofu "+tofu.Pinned().Version+" of the release") {
			t.Errorf("the check of OpenTofu is %v", fields)
		}
	}
}
