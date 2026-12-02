package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// CheckOutputPath refuses a report path inside a git checkout, so that the account details
// in a live report never land in a repository. It resolves symbolic links first and returns
// the resolved path. The directory of the path must exist.
func CheckOutputPath(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("give -out, a path outside any git checkout, for example in " +
			"$TMPDIR")
	}
	resolved, err := resolvePath(path)
	if err != nil {
		return "", fmt.Errorf("resolve the report path %s: %w", path, err)
	}
	if checkout, found := checkoutAbove(resolved); found {
		return "", fmt.Errorf("the report path %s is inside the git checkout %s; the report "+
			"holds account details, so write it outside any checkout", path, checkout)
	}
	return resolved, nil
}

// resolvePath returns the absolute path without symbolic links. A file that does not exist
// yet takes the resolved path of its directory.
func resolvePath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if !errors.Is(err, fs.ErrNotExist) {
		return resolved, err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(absolute))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(absolute)), nil
}

// checkoutAbove returns the nearest directory above path that has a .git directory or a
// .git file (a worktree).
func checkoutAbove(path string) (string, bool) {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir, true
		}
		if dir == filepath.Dir(dir) {
			return "", false
		}
	}
}
