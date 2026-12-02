package main

import (
	"context"
	"io"

	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/runner"
	"github.com/statik/site-reliability-clanker/internal/tofu"
)

// releaseBuild reports whether this program carries a release manifest. A manifest that is
// not valid counts too: the commands that read it refuse to run with it. Tests replace it.
var releaseBuild = func() bool {
	_, found, err := release.Embedded()
	return found || err != nil
}

// opentofu returns the finder of the OpenTofu that the commands on AWS run on this machine.
// A release build runs the pinned release: the copy in the macOS app, or one that it
// downloads into the data directory. A development build runs the tofu on PATH. Every
// command decides the same way, also those that read no manifest, such as uninstall.
func opentofu(o options) tofu.Finder {
	return tofu.Finder{Release: releaseBuild(), DataDir: o.dataDir}
}

// jobRunner returns the runner of the layers on AWS, with the OpenTofu that the installer
// chose. A command that runs by itself chooses it as the installer does.
func jobRunner(ctx context.Context, o options, out io.Writer) (*runner.Runner, error) {
	r, err := runner.New(o.dataDir)
	if err != nil {
		return nil, err
	}
	program := o.tofu
	if program.Path == "" {
		if program, err = opentofu(o).Find(ctx, out); err != nil {
			return nil, err
		}
	}
	r.Tofu = program.Path
	if program.PluginCache != "" {
		r.PluginCache = program.PluginCache
	}
	return r, nil
}
