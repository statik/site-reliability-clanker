// Package setup is the first-run wizard: a small web application on the loopback address
// that checks the machine and chooses the language model. On this machine it starts the
// control plane and hands over to it. On AWS it signs in, surveys the account, shows what
// the control plane needs there and its price, and creates it when the person presses
// Create: with the Installer of this package, which `clanker install --cloud aws` runs too.
package setup

import (
	"fmt"
	"os/exec"
	"path/filepath"

	"github.com/statik/site-reliability-clanker/internal/tofu"
)

// Targets that the wizard can set up.
const (
	TargetLocal = "local"
	TargetAWS   = "aws"
	// TargetGCP signs in to Google Cloud and chooses a project. The wizard does not create
	// the control plane there yet.
	TargetGCP = "gcp"
)

// Check is the result of one requirement on this machine.
type Check struct {
	Name   string `json:"name"`
	Why    string `json:"why"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Fix    string `json:"fix"`
}

type tool struct {
	name string
	why  string
	fix  string
}

var localTools = []tool{
	{"docker", "runs the local cluster", "Install Docker Desktop, then start it."},
	{"tofu", "plans and applies the infrastructure", "brew install opentofu"},
	{"kubectl", "talks to the cluster", "brew install kubectl"},
	{"helm", "installs the application chart", "brew install helm"},
	{"kind", "creates the local cluster", "brew install kind"},
}

// LookPath finds a program. Tests replace it.
var LookPath = exec.LookPath

// DockerAnswers reports whether the Docker daemon answers. Tests replace it.
var DockerAnswers = func() bool { return exec.Command("docker", "info").Run() == nil }

// Checks returns the requirements of a target and whether this machine meets each one.
func Checks(target string) ([]Check, error) {
	var tools []tool
	switch target {
	case TargetLocal:
		tools = localTools
	case TargetAWS, TargetGCP:
		// The wizard and the installer call the cloud with the Go code of this program.
	default:
		return nil, fmt.Errorf("target %q does not exist: use %s, %s or %s", target,
			TargetLocal, TargetAWS, TargetGCP)
	}
	checks := make([]Check, 0, len(tools)+1)
	for _, t := range tools {
		check := Check{Name: t.name, Why: t.why}
		if path, err := LookPath(t.name); err == nil {
			check.OK, check.Detail = true, path
		} else {
			check.Detail, check.Fix = "not installed", t.fix
		}
		checks = append(checks, check)
	}
	if target == TargetLocal {
		daemon := Check{Name: "Docker daemon", Why: "must run before the cluster can start"}
		if DockerAnswers() {
			daemon.OK, daemon.Detail = true, "answers"
		} else {
			daemon.Detail, daemon.Fix = "does not answer", "Start Docker Desktop, then check again."
		}
		checks = append(checks, daemon)
	}
	return checks, nil
}

// Missing returns the names of the checks that failed.
func Missing(checks []Check) []string {
	missing := []string{}
	for _, c := range checks {
		if !c.OK {
			missing = append(missing, c.Name)
		}
	}
	return missing
}

// checkoutTools are the programs that a build from a checkout needs besides those of
// InstallChecks. A release brings its images, and its installer needs none of them.
var checkoutTools = []tool{
	{"docker", "builds the runner image, the core and the application images",
		"Install Docker Desktop, then start it."},
	{"make", "builds the files that the core carries", "xcode-select --install"},
	{"git", "names the release of the checkout", "xcode-select --install"},
	{"pnpm", "builds the dashboard that the core carries", "brew install pnpm"},
}

// DockerBuilds reports whether Docker answers and has buildx, which builds for linux/arm64.
// Tests replace it.
var DockerBuilds = func() bool {
	return exec.Command("docker", "buildx", "version").Run() == nil && DockerAnswers()
}

// TofuCheck reports the OpenTofu that the installer on AWS runs. A release build needs none
// on this machine: the app brings the pinned release, or the installer downloads it once.
// A development build needs tofu on PATH.
func TofuCheck(opentofu tofu.Finder) Check {
	check := Check{Name: "tofu", Why: "plans and applies the home stack and layer " +
		"00-bootstrap from this machine"}
	program, err := opentofu.Locate()
	switch {
	case err != nil && !opentofu.Release:
		check.Detail, check.Fix = "not installed", "brew install opentofu"
	case err != nil:
		check.Detail = err.Error()
	case program.Origin == tofu.FromPath:
		check.OK, check.Detail = true, program.Path
	case program.Download != "":
		check.OK, check.Detail = true, fmt.Sprintf("OpenTofu %s of the release: the "+
			"installer downloads it once into %s", program.Version, filepath.Dir(program.Path))
	default:
		check.OK, check.Detail = true, program.Describe()
	}
	return check
}

// InstallChecks returns the requirements of the installer on AWS and whether this machine
// meets each one: OpenTofu, and with checkout the programs of a build from a checkout. The
// installer calls AWS with the AWS SDK, and a release makes the machine image of the core
// from its disk image, so it needs neither the AWS command line nor ops.
func InstallChecks(checkout bool, opentofu tofu.Finder) []Check {
	checks := []Check{TofuCheck(opentofu)}
	if checkout {
		checks = append(checks, CheckoutChecks()...)
	}
	return checks
}

// opsCheck checks ops, which makes the machine image of the core for a build from a
// checkout, or for another kernel than the one of the release.
func opsCheck() Check {
	ops := Check{Name: "ops", Why: "makes the machine image of the core"}
	if path, err := findOps(); err == nil {
		ops.OK, ops.Detail = true, path
	} else {
		ops.Detail, ops.Fix = "not installed", "Install it from https://ops.city."
	}
	return ops
}

// CheckoutChecks returns the requirements of a build of the images from a checkout, for
// development, and whether this machine meets each one: ops and the programs of
// checkoutTools.
func CheckoutChecks() []Check {
	checks := []Check{opsCheck()}
	for _, t := range checkoutTools {
		check := Check{Name: t.name, Why: t.why}
		if path, err := LookPath(t.name); err == nil {
			check.OK, check.Detail = true, path
		} else {
			check.Detail, check.Fix = "not installed", t.fix
		}
		checks = append(checks, check)
	}
	daemon := Check{Name: "Docker buildx", Why: "builds the images for linux/arm64"}
	if DockerBuilds() {
		daemon.OK, daemon.Detail = true, "answers"
	} else {
		daemon.Detail, daemon.Fix = "does not answer", "Start Docker Desktop, then check again."
	}
	return append(checks, daemon)
}
