// Command opentofu downloads the pinned release of OpenTofu for the macOS app: the zip of
// each processor type, checked against the SHA-256 in internal/tofu/opentofu.sums before
// it is unpacked into OUT/<platform>, with the program tofu and its LICENSE. It prints the
// version, and nothing else, on standard output.
//
// Usage: go run ./scripts/macos/opentofu -out build/macos/opentofu
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/statik/site-reliability-clanker/internal/tofu"
)

// appPlatforms are the processor types of the app.
var appPlatforms = []string{"darwin_arm64", "darwin_amd64"}

// fetchAll downloads the zip of each platform into out/<platform>. out must not exist, so
// that no file of an earlier download is taken unchecked.
func fetchAll(ctx context.Context, pin tofu.Pin, client *http.Client, downloads,
	out string) error {
	if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s exists: remove it first, so that each file comes from a "+
			"checked download", out)
	}
	for _, platform := range appPlatforms {
		if err := pin.Fetch(ctx, client, downloads, platform,
			filepath.Join(out, platform)); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	out := flag.String("out", "", "directory for the unpacked releases; must not exist")
	flag.Parse()
	if *out == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: go run ./scripts/macos/opentofu -out DIR")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	pin := tofu.Pinned()
	client := &http.Client{Timeout: 10 * time.Minute}
	if err := fetchAll(ctx, pin, client, tofu.DefaultDownloads, *out); err != nil {
		fmt.Fprintln(os.Stderr, "opentofu:", err)
		os.Exit(1)
	}
	fmt.Println(pin.Version)
}
