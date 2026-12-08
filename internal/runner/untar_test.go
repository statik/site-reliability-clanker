package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

// buildArchive returns a gzip-compressed tar with the given headers and contents.
func buildArchive(t *testing.T, entries []tar.Header, contents []string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zipped := gzip.NewWriter(&buf)
	writer := tar.NewWriter(zipped)
	for i, header := range entries {
		header.Size = int64(len(contents[i]))
		if err := writer.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(contents[i])); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestUntarExtractsFilesModesAndLinks(t *testing.T) {
	archive := buildArchive(t, []tar.Header{
		{Name: "dir/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "dir/plain.txt", Typeflag: tar.TypeReg, Mode: 0o600},
		{Name: "./dir/run.sh", Typeflag: tar.TypeReg, Mode: 0o700},
		{Name: "dir/link", Typeflag: tar.TypeSymlink, Linkname: "plain.txt"},
	}, []string{"", "plain", "#!/bin/sh", ""})
	dir := filepath.Join(t.TempDir(), "out")
	if err := untar(archive, dir); err != nil {
		t.Fatal(err)
	}
	plain, err := os.Stat(filepath.Join(dir, "dir", "plain.txt"))
	if err != nil || plain.Mode().Perm() != 0o644 {
		t.Fatalf("plain.txt = %v, %v, want mode 0644", plain, err)
	}
	script, err := os.Stat(filepath.Join(dir, "dir", "run.sh"))
	if err != nil || script.Mode().Perm() != 0o755 {
		t.Fatalf("run.sh = %v, %v, want mode 0755", script, err)
	}
	target, err := os.Readlink(filepath.Join(dir, "dir", "link"))
	if err != nil || target != "plain.txt" {
		t.Fatalf("link = %q, %v", target, err)
	}
}

func TestUntarCreatesTheDirectoryOfAnEmptyArchive(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "out")
	if err := untar(buildArchive(t, nil, nil), dir); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("dir = %v, %v", info, err)
	}
}

func TestUntarRefusesAnEntryOutsideTheDirectoryBeforeWritingIt(t *testing.T) {
	for _, name := range []string{"../evil", "a/../../evil", "/abs/evil", ".."} {
		root := t.TempDir()
		dir := filepath.Join(root, "out")
		archive := buildArchive(t, []tar.Header{
			{Name: "ok.txt", Typeflag: tar.TypeReg, Mode: 0o644},
			{Name: name, Typeflag: tar.TypeReg, Mode: 0o644},
		}, []string{"ok", "evil"})
		if err := untar(archive, dir); err == nil {
			t.Errorf("%q: no error", name)
		}
		if _, err := os.Stat(filepath.Join(root, "evil")); err == nil {
			t.Errorf("%q: the file was written outside the directory", name)
		}
	}
}

func TestUntarRejectsInputThatIsNotAnArchive(t *testing.T) {
	if err := untar([]byte("not gzip"), t.TempDir()); err == nil {
		t.Error("no error for input that is not gzip")
	}
	var buf bytes.Buffer
	zipped := gzip.NewWriter(&buf)
	_, _ = zipped.Write([]byte("not a tar archive, not a tar archive"))
	_ = zipped.Close()
	if err := untar(buf.Bytes(), t.TempDir()); err == nil {
		t.Error("no error for gzip that is not a tar archive")
	}
}
