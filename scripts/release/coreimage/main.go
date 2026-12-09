// Command coreimage builds a disk image of the core of a release for a cloud. `ops build`
// makes the Nanos image of the binary of the core with the kernel of release.Nanos and the
// configuration of setup.ReleaseImageConfig for the cloud. For aws, a build from a checkout
// gets the same configuration. The command then writes the asset of the cloud:
//
//   - aws: the image compressed with gzip, release.CoreImageAsset. The installer writes it
//     into an EBS snapshot.
//   - gcp: a tar file compressed with gzip whose only member is disk.raw, the image padded
//     with zeros to whole GiB, release.CoreImageGCPAsset. Compute Engine imports that form.
//
// It also writes a JSON file with the SHA-256 of the asset, its sizes and its kernel, which
// scripts/release/manifest puts into the release manifest. The image holds no setting of an
// installation.
//
// -arch amd64 builds an x86-64 image for gcp, release.CoreImageGCPAMD64Asset, which the
// installer on Google Cloud uses: the gVNIC driver of Nanos does not bring up the network
// on Arm (nanovms/nanos#2209). It takes a linux/amd64 binary, and the image boots without
// UEFI, as ops makes it for Compute Engine, and talks to virtio-net.
//
// ops keeps its files below WORK/.ops (OPS_HOME=WORK): the kernel that it downloads and the
// images, so the build does not use ~/.ops. The builds for both clouds can share WORK.
//
// Usage:
//
//	go run ./scripts/release/coreimage -cloud aws|gcp [-arch arm64|amd64] -ops PROGRAM \
//	    -work DIR -binary FILE -out FILE -info FILE
package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/setup"
)

// gcpDiskName is the name of the raw disk in an archive that Compute Engine imports.
const gcpDiskName = "disk.raw"

// paths are the inputs and the outputs of the command.
type paths struct {
	cloud, arch, ops, work, binary, out, info string
}

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "coreimage:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	p, err := parse(args)
	if err != nil {
		return err
	}
	if err := setup.CheckBinary(p.binary, p.arch); err != nil {
		return err
	}
	image, err := buildImage(ctx, p)
	if err != nil {
		return err
	}
	pack := compress
	if p.cloud == "gcp" {
		pack = archive
	}
	disk, err := writeAsset(p.out, func(w io.Writer) (int64, error) { return pack(image, w) })
	if err != nil {
		return err
	}
	disk.Nanos = release.Nanos
	data, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the disk image: %w", err)
	}
	if err := os.WriteFile(p.info, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", p.info, err)
	}
	fmt.Printf("coreimage: %s has %d bytes, the SHA-256 %s and a disk of %d bytes with Nanos "+
		"%s\n", p.out, disk.Size, disk.SHA256, disk.DiskSize, disk.Nanos)
	return nil
}

// parse reads the flags of the command.
func parse(args []string) (paths, error) {
	var p paths
	flags := flag.NewFlagSet("coreimage", flag.ContinueOnError)
	flags.StringVar(&p.cloud, "cloud", "", "the cloud of the image, aws or gcp")
	flags.StringVar(&p.arch, "arch", "arm64", "the architecture of the image, arm64, or amd64 "+
		"for gcp only")
	flags.StringVar(&p.ops, "ops", "ops", "the ops program")
	flags.StringVar(&p.work, "work", "", "the directory of the build, with the files of ops")
	flags.StringVar(&p.binary, "binary", "", "the linux binary of the core, for -arch")
	flags.StringVar(&p.out, "out", "", "the asset to write: "+release.CoreImageAsset+", "+
		release.CoreImageGCPAsset+" or "+release.CoreImageGCPAMD64Asset)
	flags.StringVar(&p.info, "info", "", "the JSON file to write for scripts/release/manifest")
	if err := flags.Parse(args); err != nil {
		return paths{}, err
	}
	if slices.Contains([]string{p.work, p.binary, p.out, p.info}, "") || flags.NArg() > 0 {
		return paths{}, errors.New("give -cloud aws|gcp, -work DIR, -binary FILE, -out FILE " +
			"and -info FILE")
	}
	if p.cloud != "aws" && p.cloud != "gcp" {
		return paths{}, fmt.Errorf("-cloud is %q: give aws or gcp", p.cloud)
	}
	if p.arch != "arm64" && p.arch != "amd64" {
		return paths{}, fmt.Errorf("-arch is %q: give arm64 or amd64", p.arch)
	}
	if p.arch == "amd64" && p.cloud != "gcp" {
		return paths{}, errors.New("-arch amd64 is for -cloud gcp only")
	}
	return p, nil
}

// buildImage runs `ops build` with the configuration of the image of a release and returns
// the path of the raw disk image.
func buildImage(ctx context.Context, p paths) (string, error) {
	work, configPath, image, err := prepare(p.work, p.cloud, p.arch)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, p.ops, "build", p.binary, "-c", configPath, "-i",
		imageName(p.cloud, p.arch), "--arch", p.arch, "--nanos-version", release.Nanos)
	cmd.Env = append(os.Environ(), "OPS_HOME="+work)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("ops build %s: %w", p.binary, err)
	}
	// ops can end with the status 0 after an error, so the image must be there.
	if info, err := os.Stat(image); err != nil || info.Size() == 0 {
		return "", fmt.Errorf("ops ended without the disk image %s", image)
	}
	return image, nil
}

// imageName is the name of the image of a cloud that ops writes into WORK/.ops/images. The
// image of another architecture than arm64 has its own name, so that the builds can share
// WORK.
func imageName(cloud, arch string) string {
	if arch == "arm64" {
		return "clanker-core-" + cloud
	}
	return "clanker-core-" + cloud + "-" + arch
}

// prepare creates the directory of the build with the configuration of ops for the cloud in
// it, and removes the image of an earlier build. It returns the directory, the configuration
// and the path where ops writes the image.
func prepare(dir, cloud, arch string) (work, configPath, image string, err error) {
	if work, err = filepath.Abs(dir); err != nil {
		return "", "", "", fmt.Errorf("resolve %s: %w", dir, err)
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		return "", "", "", fmt.Errorf("create %s: %w", work, err)
	}
	config, err := setup.ReleaseImageConfig(cloud, arch)
	if err != nil {
		return "", "", "", err
	}
	name := strings.TrimPrefix(imageName(cloud, arch), "clanker-")
	configPath = filepath.Join(work, name+".ops.json")
	if err := os.WriteFile(configPath, config, 0o644); err != nil {
		return "", "", "", fmt.Errorf("write %s: %w", configPath, err)
	}
	image = filepath.Join(work, ".ops", "images", imageName(cloud, arch))
	if err := os.Remove(image); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", "", "", fmt.Errorf("remove the image of an earlier build: %w", err)
	}
	return work, configPath, image, nil
}

// writeAsset writes an asset to out through a partial file that a failure removes. fill
// writes the content and returns the size of the raw disk in it. It returns the SHA-256 and
// the size of out and the size of the disk.
func writeAsset(out string, fill func(io.Writer) (int64, error)) (disk release.CoreImage,
	err error) {
	partial := out + ".part"
	target, err := os.Create(partial)
	if err != nil {
		return disk, fmt.Errorf("create %s: %w", partial, err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(partial))
		}
	}()
	hash, counter := sha256.New(), &countingWriter{}
	disk.DiskSize, err = fill(io.MultiWriter(target, hash, counter))
	if err = errors.Join(err, target.Close()); err != nil {
		return disk, fmt.Errorf("write %s: %w", out, err)
	}
	disk.SHA256, disk.Size = hex.EncodeToString(hash.Sum(nil)), counter.written
	return disk, os.Rename(partial, out)
}

// compress writes the image as gzip to w and returns the size of the image.
func compress(image string, w io.Writer) (int64, error) {
	source, err := os.Open(image)
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", image, err)
	}
	defer source.Close()
	compressed, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return 0, err
	}
	size, err := io.Copy(compressed, source)
	return size, errors.Join(err, compressed.Close())
}

// archive writes the image to w as the member disk.raw of a tar file compressed with gzip,
// the form that Compute Engine imports. The tar file has the GNU format (tar --format=oldgnu),
// and disk.raw is padded with zeros to whole GiB, because Compute Engine imports only a raw
// disk of that size. The zeros follow the last partition of the disk, so the image boots as
// before. It returns the size of disk.raw.
func archive(image string, w io.Writer) (int64, error) {
	source, err := os.Open(image)
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", image, err)
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", image, err)
	}
	unit := int64(release.GCPDiskUnit)
	size := (info.Size() + unit - 1) / unit * unit
	compressed, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return 0, err
	}
	members := tar.NewWriter(compressed)
	err = members.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: gcpDiskName,
		Mode: 0o644, Size: size, ModTime: time.Unix(0, 0), Format: tar.FormatGNU})
	if err == nil {
		_, err = io.Copy(members, source)
	}
	if err == nil {
		_, err = io.CopyN(members, zeros{}, size-info.Size())
	}
	return size, errors.Join(err, members.Close(), compressed.Close())
}

// zeros reads as an endless run of zero bytes.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// countingWriter counts the bytes that it gets.
type countingWriter struct{ written int64 }

func (c *countingWriter) Write(p []byte) (int, error) {
	c.written += int64(len(p))
	return len(p), nil
}
