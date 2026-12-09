package main

import (
	"fmt"
	"io/fs"
	"log/slog"
	"strconv"

	// MapFS is a complete file system in memory. The standard library has no other one.
	"testing/fstest"

	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/policy"
)

// t3ApproversEnv names the number of people who must approve a change of tier T3 on a new
// control plane: 1 or 2. The first start writes it into policy/approvals.json of the
// runbooks repository in the forge. After that start the file in the forge rules: the
// release tree of the runbooks repository has the file of the setting, so a new value
// reaches the forge only through the pull request of the update of the runbooks, which a
// person approves. Without the setting the first start copies the file of the source
// files, which says 2.
const t3ApproversEnv = "CLANKER_T3_APPROVERS"

// approvalSeed is the number of approvers of tier T3 that a start sets, and the settings
// file that says it. Both are empty when the source files keep their file.
type approvalSeed struct {
	t3Approvers string
	file        []byte
}

// approvalsSetting reads the number of approvers of tier T3: the choice of the wizard,
// else the setting. A value that is not 1 or 2 is an error at each start, also when the
// forge exists.
func approvalsSetting(chosen string, getenv func(string) string) (approvalSeed, error) {
	value, from := chosen, "the choice of the wizard"
	if value == "" {
		value, from = getenv(t3ApproversEnv), t3ApproversEnv
	}
	if value == "" {
		return approvalSeed{}, nil
	}
	file, err := policy.ApprovalsFile(value)
	if err != nil {
		return approvalSeed{}, fmt.Errorf("%s is not valid: %w. Set 1 or 2, or remove %s to "+
			"keep %s of the runbooks directory", from, err, t3ApproversEnv, policy.ApprovalsPath)
	}
	return approvalSeed{t3Approvers: value, file: file}, nil
}

// withFile returns a copy in memory of the files of source, with the file at name set to
// content.
func withFile(source fs.FS, name string, content []byte) (fs.FS, error) {
	files := fstest.MapFS{}
	err := fs.WalkDir(source, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(source, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files[path] = &fstest.MapFile{Data: data, Mode: info.Mode()}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("copy the files for %s: %w", name, err)
	}
	files[name] = &fstest.MapFile{Data: content, Mode: 0o644}
	return files, nil
}

// warnAboutApprovals logs a warning when the settings file of the forge does not say what
// this start sets. That happens when the setting changed after the first start, or when a
// person changed the file.
func warnAboutApprovals(f *forge.Forge, seed approvalSeed) {
	if seed.t3Approvers == "" {
		return
	}
	current, err := orchestrator.ApprovalSettings(f)
	repository := "a file that is not valid"
	if err == nil {
		repository = strconv.Itoa(current.Required("T3"))
	}
	if repository == seed.t3Approvers {
		return
	}
	slog.Warn("the number of approvers of tier T3 comes from the runbooks repository; a "+
		"new value of the setting reaches it only through the pull request of the update of "+
		"the runbooks, which a person approves", "setting", seed.t3Approvers,
		"repository", repository, "file", policy.ApprovalsPath)
}
