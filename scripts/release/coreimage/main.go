// Command coreimage builds the disk image of the core of a release. `ops build` makes the
// Nanos image of the binary of the core with the kernel of release.Nanos and the
// configuration of setup.ReleaseImageConfig, which a build from a checkout gets too. The
// command compresses the image with gzip into the asset release.CoreImageAsset and writes a
// JSON file with its SHA-256, its sizes and its kernel, which scripts/release/manifest puts
// into the release manifest. The image holds no setting of an installation: the core reads
// those from the user data of its instance.
//
// ops keeps its files below WORK/.ops (OPS_HOME=WORK): the kernel that it downloads and the
// image, so the build does not use ~/.ops.
//
// Usage:
//
//	go run ./scripts/release/coreimage -ops PROGRAM -work DIR -binary FILE -out FILE -info FILE
package main

import (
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

	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/setup"
)

// imageName is the name of the image that ops writes into WORK/.ops/images.
const imageName = "clanker-core"

// paths are the inputs and the outputs of the command.
type paths struct {
	ops, work, binary, out, info string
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
	if err := setup.CheckARM64(p.binary); err != nil {
		return err
	}
	image, err := buildImage(ctx, p)
	if err != nil {
		return err
	}
	disk, err := compress(image, p.out)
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
	flags.StringVar(&p.ops, "ops", "ops", "the ops program")
	flags.StringVar(&p.work, "work", "", "the directory of the build, with the files of ops")
	flags.StringVar(&p.binary, "binary", "", "the linux/arm64 binary of the core")
	flags.StringVar(&p.out, "out", "", "the asset to write, "+release.CoreImageAsset)
	flags.StringVar(&p.info, "info", "", "the JSON file to write for scripts/release/manifest")
	if err := flags.Parse(args); err != nil {
		return paths{}, err
	}
	if p.work == "" || p.binary == "" || p.out == "" || p.info == "" || flags.NArg() > 0 {
		return paths{}, errors.New("give -work DIR, -binary FILE, -out FILE and -info FILE")
	}
	return p, nil
}

// buildImage runs `ops build` with the configuration of the image of a release and returns
// the path of the raw disk image.
func buildImage(ctx context.Context, p paths) (string, error) {
	work, configPath, image, err := prepare(p.work)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, p.ops, "build", p.binary, "-c", configPath, "-i", imageName,
		"--arch", "arm64", "--nanos-version", release.Nanos)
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

// prepare creates the directory of the build with the configuration of ops in it, and
// removes the image of an earlier build. It returns the directory, the configuration and
// the path where ops writes the image.
func prepare(dir string) (work, configPath, image string, err error) {
	if work, err = filepath.Abs(dir); err != nil {
		return "", "", "", fmt.Errorf("resolve %s: %w", dir, err)
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		return "", "", "", fmt.Errorf("create %s: %w", work, err)
	}
	config, err := setup.ReleaseImageConfig()
	if err != nil {
		return "", "", "", err
	}
	configPath = filepath.Join(work, "core.ops.json")
	if err := os.WriteFile(configPath, config, 0o644); err != nil {
		return "", "", "", fmt.Errorf("write %s: %w", configPath, err)
	}
	image = filepath.Join(work, ".ops", "images", imageName)
	if err := os.Remove(image); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", "", "", fmt.Errorf("remove the image of an earlier build: %w", err)
	}
	return work, configPath, image, nil
}

// compress writes the image as gzip to out, through a partial file that a failure removes,
// and returns the SHA-256 and the size of out and the size of the image.
func compress(image, out string) (disk release.CoreImage, err error) {
	source, err := os.Open(image)
	if err != nil {
		return disk, fmt.Errorf("open %s: %w", image, err)
	}
	defer source.Close()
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
	compressed, err := gzip.NewWriterLevel(io.MultiWriter(target, hash, counter),
		gzip.BestCompression)
	if err != nil {
		return disk, errors.Join(err, target.Close())
	}
	disk.DiskSize, err = io.Copy(compressed, source)
	err = errors.Join(err, compressed.Close(), target.Close())
	if err != nil {
		return disk, fmt.Errorf("compress %s into %s: %w", image, out, err)
	}
	disk.SHA256, disk.Size = hex.EncodeToString(hash.Sum(nil)), counter.written
	return disk, os.Rename(partial, out)
}

// countingWriter counts the bytes that it gets.
type countingWriter struct{ written int64 }

func (c *countingWriter) Write(p []byte) (int, error) {
	c.written += int64(len(p))
	return len(p), nil
}
