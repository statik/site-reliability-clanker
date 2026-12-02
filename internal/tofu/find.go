package tofu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// Where a program comes from, for the log and for "Check this machine".
const (
	FromApp      = "bundled with the app"
	FromDownload = "downloaded"
	FromPath     = "on PATH"
)

// Program is the OpenTofu that a run uses.
type Program struct {
	Path string
	// Version is the pinned release, or "" for a development build, which runs any tofu.
	Version string
	// Origin is FromApp, FromDownload or FromPath.
	Origin string
	// Download is the address of the zip when a release build must still download the
	// program into Path. Find downloads it; Locate only reports it.
	Download string
	// PluginCache is the directory where OpenTofu keeps the providers that it downloads,
	// or "" for none.
	PluginCache string
}

// Env returns the environment variables of the program: the plugin cache.
func (p Program) Env() []string {
	if p.PluginCache == "" {
		return nil
	}
	return []string{"TF_PLUGIN_CACHE_DIR=" + p.PluginCache}
}

// Describe names the program in one line of a log.
func (p Program) Describe() string {
	if p.Version == "" {
		return fmt.Sprintf("OpenTofu %s: %s (a development build runs any version; a "+
			"release runs %s)", p.Origin, p.Path, Pinned().Version)
	}
	return fmt.Sprintf("OpenTofu %s, %s: %s", p.Version, p.Origin, p.Path)
}

// Finder chooses the OpenTofu of a run on this machine. One rule decides:
//   - the tofu next to this program in Contents/MacOS of the macOS app, which the package
//     script put there and signed with the app;
//   - else, in a release build, the pinned release in DataDir/tools/tofu/<version>,
//     downloaded once and checked against the SHA-256 of the pin;
//   - else, in a development build, the tofu on PATH.
type Finder struct {
	// Release says that this program is a release build: it carries a release manifest.
	Release bool
	// DataDir is the data directory. It holds the downloaded release and the plugin cache
	// (DataDir/plugin-cache). Empty: no plugin cache, and a release build cannot download.
	DataDir string
	// Executable is the path of this program. Empty means os.Executable.
	Executable string
	// Downloads is the address of the releases of OpenTofu. Empty means DefaultDownloads.
	Downloads string
	// HTTP downloads the release. Nil means a client with a timeout.
	HTTP *http.Client
	// LookPath finds tofu on PATH for a development build. Nil means exec.LookPath.
	LookPath func(file string) (string, error)
	// Pin is the release that a release build runs. The zero value means Pinned().
	Pin Pin
}

func (f Finder) pin() Pin {
	if f.Pin.Version == "" {
		return Pinned()
	}
	return f.Pin
}

// Platform is the platform of this program, as the names of the zips of OpenTofu have it.
func Platform() string { return runtime.GOOS + "_" + runtime.GOARCH }

// Locate returns the OpenTofu that Find would choose, without a download. When a release
// build has not downloaded it yet, Download holds the address of the zip.
func (f Finder) Locate() (Program, error) {
	program := Program{}
	if f.DataDir != "" {
		program.PluginCache = filepath.Join(f.DataDir, "plugin-cache")
	}
	if path, found := f.bundled(); found {
		program.Path, program.Version, program.Origin = path, f.pin().Version, FromApp
		return program, nil
	}
	if !f.Release {
		return f.onPath(program)
	}
	if f.DataDir == "" {
		return Program{}, errors.New("this release build has no data directory to download " +
			"OpenTofu into: set --data")
	}
	pin := f.pin()
	dir := filepath.Join(f.DataDir, "tools", "tofu", pin.Version)
	program.Path, program.Version, program.Origin = filepath.Join(dir, "tofu"), pin.Version,
		FromDownload
	if _, err := os.Stat(program.Path); err != nil {
		program.Download = f.downloads() + "/v" + pin.Version + "/" + pin.Archive(Platform())
	}
	return program, nil
}

// onPath fills in the tofu on PATH, for a development build.
func (f Finder) onPath(program Program) (Program, error) {
	lookPath := f.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	path, err := lookPath("tofu")
	if err != nil {
		return Program{}, errors.New("tofu is not on PATH. A development build runs the " +
			"OpenTofu of this machine: brew install opentofu")
	}
	program.Path, program.Origin = path, FromPath
	return program, nil
}

// Find returns the OpenTofu of a run: what Locate returns, after the download when the
// release build needs one. It creates the plugin cache and writes one line about the
// program to log.
func (f Finder) Find(ctx context.Context, log io.Writer) (Program, error) {
	program, err := f.Locate()
	if err != nil {
		return Program{}, err
	}
	if program.Download != "" {
		fmt.Fprintf(log, "Downloading OpenTofu %s from %s, once, into %s.\n", program.Version,
			program.Download, filepath.Dir(program.Path))
		if err := f.pin().Fetch(ctx, f.client(), f.downloads(), Platform(),
			filepath.Dir(program.Path)); err != nil {
			return Program{}, err
		}
		program.Download = ""
	}
	if program.PluginCache != "" {
		if err := os.MkdirAll(program.PluginCache, 0o755); err != nil {
			return Program{}, fmt.Errorf("create the plugin cache of OpenTofu: %w", err)
		}
	}
	fmt.Fprintln(log, program.Describe())
	return program, nil
}

// bundled returns the tofu next to this program when this program is in Contents/MacOS of
// an app. Elsewhere, such as /usr/local/bin, a tofu next to the program is not the one of
// the release.
func (f Finder) bundled() (string, bool) {
	executable := f.Executable
	if executable == "" {
		found, err := os.Executable()
		if err != nil {
			return "", false
		}
		executable = found
	}
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	macOS := filepath.Dir(executable)
	contents := filepath.Dir(macOS)
	if filepath.Base(macOS) != "MacOS" || filepath.Base(contents) != "Contents" ||
		filepath.Ext(filepath.Dir(contents)) != ".app" {
		return "", false
	}
	path := filepath.Join(macOS, "tofu")
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return path, true
}

func (f Finder) downloads() string {
	if f.Downloads == "" {
		return DefaultDownloads
	}
	return f.Downloads
}

func (f Finder) client() *http.Client {
	if f.HTTP == nil {
		return &http.Client{Timeout: 10 * time.Minute}
	}
	return f.HTTP
}
