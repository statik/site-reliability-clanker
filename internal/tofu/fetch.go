package tofu

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// DefaultDownloads is the address below which each release of OpenTofu has its files.
const DefaultDownloads = "https://github.com/opentofu/opentofu/releases/download"

// userAgent names this program to the server of a download. It holds nothing about the
// person.
const userAgent = "site-reliability-clanker"

// maxArchiveBytes bounds the download of a zip, and maxFileBytes a file in it. The zip of
// OpenTofu has about 30 MB, and its program about 110 MB.
const (
	maxArchiveBytes = 256 << 20
	maxFileBytes    = 512 << 20
)

// keptFiles are the files of the zip that a fetch keeps: the program and its licence.
var keptFiles = map[string]os.FileMode{"tofu": 0o755, "LICENSE": 0o644}

// Fetch downloads the zip of a platform from downloads, checks its SHA-256 against the pin,
// and puts the program tofu and its LICENSE into dir. dir appears complete or not at all:
// after a failure nothing of the download is left.
func (p Pin) Fetch(ctx context.Context, client *http.Client, downloads, platform,
	dir string) error {
	want, found := p.Sums[platform]
	if !found {
		return fmt.Errorf("OpenTofu %s is not pinned for %s: this program has the SHA-256 "+
			"of %s only", p.Version, platform,
			strings.Join(slices.Sorted(maps.Keys(p.Sums)), ", "))
	}
	work, err := workDirectory(dir)
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	address := downloads + "/v" + p.Version + "/" + p.Archive(platform)
	archive := filepath.Join(work, p.Archive(platform))
	if err := p.downloadChecked(ctx, client, address, archive, want); err != nil {
		return err
	}
	return install(archive, filepath.Join(work, "files"), dir)
}

// workDirectory creates a new directory next to dir for a download into dir, so that the
// download moves into dir with a rename.
func workDirectory(dir string) (string, error) {
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", fmt.Errorf("create the directory %s for OpenTofu: %w", parent, err)
	}
	work, err := os.MkdirTemp(parent, ".download-")
	if err != nil {
		return "", fmt.Errorf("create a directory for the download of OpenTofu: %w", err)
	}
	return work, nil
}

// downloadChecked downloads a zip of the release into path and checks its SHA-256.
func (p Pin) downloadChecked(ctx context.Context, client *http.Client, address, path,
	want string) error {
	if err := download(ctx, client, address, path); err != nil {
		return fmt.Errorf("download OpenTofu %s from %s: %w. The installer needs it once: "+
			"connect this machine to the internet and run it again", p.Version, address, err)
	}
	got, err := fileSHA256(path)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("%s has the SHA-256 %s, and this program expects %s: the download "+
			"is not the release of OpenTofu %s, and nothing was installed. Run it again; "+
			"when the error stays, report it", address, got, want, p.Version)
	}
	return nil
}

// install unpacks a checked zip into files and moves files to dir.
func install(archive, files, dir string) error {
	if err := unzip(archive, files); err != nil {
		return fmt.Errorf("unpack %s: %w", filepath.Base(archive), err)
	}
	if err := os.Rename(files, dir); err != nil {
		// Another run can have installed the same release in the meantime.
		if _, statErr := os.Stat(filepath.Join(dir, "tofu")); statErr == nil {
			return nil
		}
		return fmt.Errorf("install OpenTofu into %s: %w", dir, err)
	}
	return nil
}

func download(ctx context.Context, client *http.Client, address, path string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	request.Header.Set("User-Agent", userAgent)
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("the server answered %s", response.Status)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	written, err := io.Copy(file, io.LimitReader(response.Body, maxArchiveBytes+1))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if written > maxArchiveBytes {
		return fmt.Errorf("the file is larger than %d MB", maxArchiveBytes>>20)
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", path, err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// unzip writes the kept files of a zip into a new directory dir.
func unzip(archive, dir string) error {
	reader, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer reader.Close()
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	for _, file := range reader.File {
		mode, kept := keptFiles[file.Name]
		if !kept {
			continue
		}
		if err := extract(file, filepath.Join(dir, file.Name), mode); err != nil {
			return fmt.Errorf("write %s: %w", file.Name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "tofu")); err != nil {
		return errors.New("the zip has no program tofu")
	}
	return nil
}

func extract(file *zip.File, path string, mode os.FileMode) error {
	source, err := file.Open()
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	written, err := io.Copy(target, io.LimitReader(source, maxFileBytes+1))
	if closeErr := target.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if written > maxFileBytes {
		return fmt.Errorf("the file is larger than %d MB", maxFileBytes>>20)
	}
	return nil
}
