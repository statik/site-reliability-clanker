package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAReportPathInsideACheckoutIsRefused(t *testing.T) {
	checkout := t.TempDir()
	if err := os.Mkdir(filepath.Join(checkout, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(checkout, "a", "b")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(checkout, "report.txt"),
		filepath.Join(deep, "report.txt")} {
		if _, err := CheckOutputPath(path); err == nil ||
			!strings.Contains(err.Error(), "git checkout") {
			t.Errorf("%s must be refused: %v", path, err)
		}
	}
}

func TestAWorktreeIsACheckoutToo(t *testing.T) {
	worktree := t.TempDir()
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: x\n"),
		0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckOutputPath(filepath.Join(worktree, "report.txt")); err == nil {
		t.Fatal("a path in a worktree (a .git file) must be refused")
	}
}

func TestALinkIntoACheckoutIsRefused(t *testing.T) {
	checkout := t.TempDir()
	if err := os.Mkdir(filepath.Join(checkout, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	link := filepath.Join(outside, "into-checkout")
	if err := os.Symlink(checkout, link); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckOutputPath(filepath.Join(link, "report.txt")); err == nil {
		t.Fatal("a path through a link into a checkout must be refused")
	}
	file := filepath.Join(outside, "report-link.txt")
	if err := os.Symlink(filepath.Join(checkout, "report.txt"), file); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "report.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckOutputPath(file); err == nil {
		t.Fatal("a link file that points into a checkout must be refused")
	}
}

func TestAReportPathOutsideACheckoutIsTaken(t *testing.T) {
	dir := t.TempDir()
	path, err := CheckOutputPath(filepath.Join(dir, "report.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "report.txt" {
		t.Fatalf("path %s", path)
	}
	if _, err := CheckOutputPath(""); err == nil {
		t.Fatal("an empty path must be refused")
	}
	if _, err := CheckOutputPath(filepath.Join(dir, "missing", "report.txt")); err == nil {
		t.Fatal("a path in a directory that does not exist must be refused")
	}
}
