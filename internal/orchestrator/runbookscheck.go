package orchestrator

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/notify"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/policy"
	"github.com/statik/site-reliability-clanker/internal/runbook"
)

// The checks of the files of the runbooks repository, before a merge and after it. The core
// starts no program, so they run in its process with the parsers that read the files later:
// the OPA library compiles the rules as `opa check --strict` does, and the parsers of the
// approval settings, the maintenance windows, the notification routes and the runbooks read
// the other files. The parser of the approval settings is their schema.

// RoutesPath is the path of the notification routes in the runbooks repository.
const RoutesPath = "notifications/routes.json"

// settingsFile is a file of settings of the runbooks repository and its parser.
type settingsFile struct {
	path string
	// required is true when the core needs the file. A missing optional file has defaults.
	required bool
	parse    func([]byte) error
}

// settingsFiles are the files of settings that the core reads from the runbooks repository.
var settingsFiles = []settingsFile{
	{path: policy.ApprovalsPath, parse: func(source []byte) error {
		_, err := policy.ParseApprovals(source)
		return err
	}},
	{path: policy.WindowsPath, parse: func(source []byte) error {
		_, err := policy.ParseWindows(source)
		return err
	}},
	{path: RoutesPath, required: true, parse: func(source []byte) error {
		_, err := notify.ParseRules(source)
		return err
	}},
}

// CheckRunbooksFiles checks the files of the runbooks repository at a commit as the core
// reads them: the rules compile, and the settings and each runbook parse. It returns each
// problem that it finds, joined.
func (o *Orchestrator) CheckRunbooksFiles(commit string) error {
	problems := []error{}
	modules, err := o.policyModulesAt(commit)
	if err == nil {
		err = policy.Check(modules)
	}
	if err != nil {
		problems = append(problems, fmt.Errorf("policy/: %w", err))
	}
	for _, file := range settingsFiles {
		if err := o.checkSettings(commit, file); err != nil {
			problems = append(problems, err)
		}
	}
	if err := o.checkJobs(commit); err != nil {
		problems = append(problems, err)
	}
	return errors.Join(problems...)
}

// checkSettings parses one file of settings at a commit.
func (o *Orchestrator) checkSettings(commit string, file settingsFile) error {
	source, err := o.Forge.ReadFile(RunbooksRepo, commit, file.path)
	switch {
	case errors.Is(err, forge.ErrFileNotFound) && !file.required:
		return nil
	case errors.Is(err, forge.ErrFileNotFound):
		return fmt.Errorf("%s is missing, and the core reads it", file.path)
	case err != nil:
		return fmt.Errorf("read %s: %w", file.path, err)
	}
	if err := file.parse([]byte(source)); err != nil {
		return fmt.Errorf("%s: %w", file.path, err)
	}
	return nil
}

// checkJobs checks the runbooks at a commit: jobs/ has one directory for each pack, and the
// directory of a pack has a definition <name>.json and a script <name>.sh for each runbook,
// and nothing else. Each definition must parse.
func (o *Orchestrator) checkJobs(commit string) error {
	tree, err := o.Forge.Files(RunbooksRepo, commit, RunbookJobsDir)
	if err != nil {
		return fmt.Errorf("read %s/: %w", RunbookJobsDir, err)
	}
	entries, err := fs.ReadDir(tree, RunbookJobsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list %s/: %w", RunbookJobsDir, err)
	}
	problems := []error{}
	for _, entry := range entries {
		dir := path.Join(RunbookJobsDir, entry.Name())
		if !entry.IsDir() || !pack.ValidName(entry.Name()) {
			problems = append(problems, fmt.Errorf("%s: %s/ holds one directory for each pack, "+
				"with the name of the pack", dir, RunbookJobsDir))
			continue
		}
		problems = append(problems, checkPackJobs(tree, dir)...)
	}
	return errors.Join(problems...)
}

// checkPackJobs checks the runbooks in the directory of one pack.
func checkPackJobs(tree fs.FS, dir string) []error {
	entries, err := fs.ReadDir(tree, dir)
	if err != nil {
		return []error{fmt.Errorf("list %s: %w", dir, err)}
	}
	files := map[string]bool{}
	for _, entry := range entries {
		files[entry.Name()] = !entry.IsDir()
	}
	problems := []error{}
	for _, entry := range entries {
		if err := checkJobFile(tree, dir, entry.Name(), files); err != nil {
			problems = append(problems, err)
		}
	}
	return problems
}

// checkJobFile checks one file of the directory of a pack. files are the names in that
// directory, true for a file.
func checkJobFile(tree fs.FS, dir, file string, files map[string]bool) error {
	where := path.Join(dir, file)
	name, extension, _ := strings.Cut(file, ".")
	if !files[file] || !runbook.ValidName(name) || (extension != "json" && extension != "sh") {
		return fmt.Errorf("%s: a runbook is a definition <name>.json and a script <name>.sh, "+
			"with a name of lower-case letters, digits and -", where)
	}
	partner := map[string]string{"json": "script", "sh": "definition"}[extension]
	other := name + map[string]string{"json": ".sh", "sh": ".json"}[extension]
	if !files[other] {
		return fmt.Errorf("%s: the runbook has no %s %s", where, partner, other)
	}
	if extension == "sh" {
		return nil
	}
	return checkDefinition(tree, where, name)
}

// checkDefinition parses the definition of the runbook name at where.
func checkDefinition(tree fs.FS, where, name string) error {
	raw, err := fs.ReadFile(tree, where)
	if err != nil {
		return fmt.Errorf("read %s: %w", where, err)
	}
	if _, err := runbook.Parse(name, raw); err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	return nil
}
