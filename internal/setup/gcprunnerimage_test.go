package setup

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// stageRunners is the repository of the runner image in the image registry of the stage.
const stageRunners = "fixture-project/clanker-test-core/runner"

// personToken is the Authorization header of a write of the installer to the registry of
// the stage: the access token of the person, as Artifact Registry takes it.
var personToken = "Basic " + base64.StdEncoding.EncodeToString(
	[]byte("oauth2accesstoken:fixture-token"))

// installedRunner is a stage whose installation ran, and the digest and the tag of its runner
// image.
func installedRunner(t *testing.T) (*gcpStage, string, string) {
	t.Helper()
	s := newGCPStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	digest := s.core.runner.Digest
	return s, digest, "dev-" + strings.TrimPrefix(digest, "sha256:")[:12]
}

// The installer copies the runner index of a development build into the image registry of
// the home with the token of the person, after the steps that reach Keycloak and check the
// models, and phase 2 gives its digest to the jobs of the runners.
func TestTheGCPInstallerCopiesTheRunnerImageForPhaseTwo(t *testing.T) {
	s, digest, tag := installedRunner(t)
	keycloak := slices.Index(s.steps, "Reach Keycloak through the load balancer")
	if keycloak < 0 || slices.Index(s.steps, "Copy the runner image") != keycloak+2 {
		t.Errorf("steps = %v", s.steps)
	}
	if got := s.core.registry.digestOf(t, stageRunners, tag); got != digest {
		t.Errorf("%s:%s names %s, want the index %s", stageRunners, tag, got, digest)
	}
	checkList(t, "the Authorization headers of the writes", s.core.runnerWriters(),
		[]string{personToken})
	want := gcpRunnerImage{Tag: tag, Digest: digest, From: s.core.runner.Reference()}
	if record := s.record(); record.Runner != want || record.RunnerDigest != digest {
		t.Errorf("record = %+v", record)
	}
	applied, err := os.ReadFile(filepath.Join(s.state, "runner_image_digest"))
	if err != nil || strings.TrimSpace(string(applied)) != digest {
		t.Errorf("phase 2 applied the runner digest %q (%v), want %s", applied, err, digest)
	}
	checkText(t, "the log", s.log(), "Phase 2 gives the jobs of the runners "+
		s.core.registry.host+"/"+stageRunners+"@"+digest+".")
}

// A second run keeps the jobs of the runners in phase 1 and writes nothing to the registry.
func TestASecondGCPInstallationKeepsTheRunnerJobs(t *testing.T) {
	s, digest, _ := installedRunner(t)
	if err := os.Remove(filepath.Join(s.state, "calls")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("a second run: %v\n%s", err, s.log())
	}
	plans := []string{}
	for _, call := range strings.Split(s.calls(), "\n") {
		if strings.Contains(call, " plan ") {
			plans = append(plans, call)
		}
	}
	if len(plans) != 2 {
		t.Fatalf("plans of the second run:\n%s", s.calls())
	}
	checkText(t, "phase 1 of the second run", plans[0], "-var=core_image=",
		"-var=core_update_type=OPPORTUNISTIC -var=runner_image_digest="+digest)
	checkList(t, "the Authorization headers of the writes", s.core.runnerWriters(),
		[]string{personToken})
	checkText(t, "the log", s.log(), "holds "+digest+" of the release.")
}

// Cloud Run runs only linux/amd64: the copy refuses an index without it before it writes,
// and phase 2 does not run.
func TestTheGCPInstallerRefusesARunnerImageWithoutAMD64(t *testing.T) {
	s := newGCPStage(t)
	arm64, _ := s.core.registry.pushPlatformIndex(t, "dev/runner", "arm64", "arm64")
	s.installer.RunnerImage = arm64.Reference()
	s.core.forgetWriters()
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "step 8 of 14 (Copy the runner image)") ||
		!strings.Contains(err.Error(), "which Cloud Run runs as linux/amd64") ||
		!strings.Contains(err.Error(), "is for linux/arm64 and not for linux/amd64") {
		t.Fatalf("err = %v\n%s", err, s.log())
	}
	if writers := s.core.runnerWriters(); len(writers) != 0 {
		t.Errorf("the refused copy wrote to the registry with %q", writers)
	}
	if strings.Contains(s.calls(), "runner_image_digest") {
		t.Errorf("a plan has the digest of a refused image:\n%s", s.calls())
	}
	if record := s.record(); record.Runner != (gcpRunnerImage{}) {
		t.Errorf("the record keeps the refused image: %+v", record.Runner)
	}
}

// A development build names its runner image by its digest; a tag can move.
func TestTheGCPInstallerNeedsARunnerImageByItsDigest(t *testing.T) {
	cases := map[string]string{
		"":                          "give the runner image with --runner-image REPOSITORY@",
		"ghcr.io/example/runner:v1": "is not an image by its digest",
	}
	for image, want := range cases {
		s := newGCPStage(t)
		s.installer.RunnerImage = image
		_, err := s.install(s.input())
		if err == nil || !strings.Contains(err.Error(), "step 1 of 14") ||
			!strings.Contains(err.Error(), want) {
			t.Errorf("--runner-image %q: %v, want %q", image, err, want)
		}
	}
}
