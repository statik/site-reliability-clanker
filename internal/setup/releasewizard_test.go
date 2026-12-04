package setup

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/release"
)

const (
	releaseRunner = "sha256:" + "bb00000000000000000000000000000000000000000000000000000000000000"
	releaseCore   = "cc00000000000000000000000000000000000000000000000000000000000000"
)

func testRelease() *release.Manifest {
	return &release.Manifest{Version: "v0.5.0", Commit: strings.Repeat("c", 40),
		Runner: release.Image{Repository: "ghcr.io/statik/site-reliability-clanker/runner",
			Tag: "v0.5.0", Digest: releaseRunner},
		Binaries: map[string]string{release.CoreAsset: releaseCore},
		CoreImage: release.CoreImage{SHA256: releaseCore, Size: 40 << 20, DiskSize: 120 << 20,
			Nanos: release.Nanos},
		CoreImageGCP: release.CoreImage{SHA256: releaseCore, Size: 41 << 20,
			DiskSize: release.GCPDiskUnit, Nanos: release.Nanos},
		CoreImageGCPAMD64: release.CoreImage{SHA256: releaseCore, Size: 42 << 20,
			DiskSize: release.GCPDiskUnit, Nanos: release.Nanos}}
}

// releaseServer is a wizard of a release build after the choice of the network.
func releaseServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	server, handler, _ := placedServer(t)
	server.cfg.Release, server.installer.Release = testRelease(), testRelease()
	server.installer.Files = os.DirFS(repoRoot(t))
	return server, handler
}

// stubCheckoutTools makes the programs of a build from a checkout present, except those of
// missing.
func stubCheckoutTools(t *testing.T, missing ...string) {
	t.Helper()
	lookPath, builds := LookPath, DockerBuilds
	LookPath = func(name string) (string, error) {
		if slices.Contains(missing, name) {
			return "", errors.New("not found")
		}
		return "/usr/local/bin/" + name, nil
	}
	DockerBuilds = func() bool { return true }
	t.Cleanup(func() { LookPath, DockerBuilds = lookPath, builds })
}

func TestAReleaseBuildChecksNoDockerAndDeploysItsRelease(t *testing.T) {
	server, handler := releaseServer(t)
	_, checks := request(t, handler, server.Token(), http.MethodGet, "/api/checks?target=aws", "")
	names := []string{}
	for _, check := range checks["checks"].([]any) {
		names = append(names, check.(map[string]any)["name"].(string))
	}
	if !slices.Equal(names, []string{"tofu"}) {
		t.Errorf("a release build checks %v, want tofu: it calls AWS with the AWS SDK and "+
			"makes the image of the core without ops", names)
	}
	_, read := request(t, handler, server.Token(), http.MethodGet, "/api/aws/details", "")
	if read["release"] != "v0.5.0" || read["from_checkout"] != false {
		t.Errorf("details = %v", read)
	}
	if code, answer := post(t, server, handler, "/api/aws/details",
		`{"zone_id":"ZLIVE","tags":{}}`); code != http.StatusOK {
		t.Fatalf("details without a checkout: status = %d, body = %v", code, answer)
	}
	plan := server.awsPlan(server.state)
	if len(plan.Blocked) != 0 || !strings.Contains(details(plan), "of the release v0.5.0, "+
		"copied by their digests") || !strings.Contains(details(plan), "the disk image of "+
		"the release v0.5.0, written into a snapshot") {
		t.Errorf("blocked = %v, plan = %s", plan.Blocked, details(plan))
	}
	if in := server.installInput(); in.Source != "" {
		t.Errorf("the installer gets the checkout %q, want the release", in.Source)
	}
}

func TestAReleaseBuildBuildsFromACheckoutOnlyWhenChosen(t *testing.T) {
	server, handler := releaseServer(t)
	stubCheckoutTools(t, "pnpm")
	checkout := `"checkout":"` + repoRoot(t) + `"`
	cases := map[string]string{
		`{"zone_id":"ZLIVE","tags":{},"from_checkout":true,"checkout":"/nonexistent"}`: "not a checkout",
		`{"zone_id":"ZLIVE","tags":{},"from_checkout":true,` + checkout + `}`: "a build from a " +
			"checkout needs pnpm on this machine",
	}
	for body, want := range cases {
		code, answer := post(t, server, handler, "/api/aws/details", body)
		message, _ := answer["error"].(string)
		if code != http.StatusBadRequest || !strings.Contains(message, want) {
			t.Errorf("%s: status = %d, error = %q, want %q", body, code, message, want)
		}
	}
	stubCheckoutTools(t)
	body := `{"zone_id":"ZLIVE","tags":{},"from_checkout":true,` + checkout + `}`
	if code, answer := post(t, server, handler, "/api/aws/details", body); code != http.StatusOK {
		t.Fatalf("details with a checkout: status = %d, body = %v", code, answer)
	}
	if in := server.installInput(); in.Source != repoRoot(t) || !server.state.FromCheckout {
		t.Errorf("the installer gets %q, want the checkout", in.Source)
	}
	if text := details(server.awsPlan(server.state)); !strings.Contains(text, "from the checkout") {
		t.Errorf("the plan does not say that the images come from the checkout: %s", text)
	}
	code, _ := post(t, server, handler, "/api/aws/details", `{"zone_id":"ZLIVE","tags":{}}`)
	if code != http.StatusOK || server.state.FromCheckout || server.state.Source != repoRoot(t) {
		t.Errorf("without the option the state is %+v, want the release and the saved checkout",
			server.state)
	}
}

func TestAReleaseBuildNeedsOpsOnlyForAnotherKernel(t *testing.T) {
	server, handler := releaseServer(t)
	t.Setenv("HOME", t.TempDir())
	stubCheckoutTools(t, "ops")
	for _, nanos := range []string{"", release.Nanos} {
		body := `{"zone_id":"ZLIVE","tags":{},"nanos":"` + nanos + `"}`
		code, answer := post(t, server, handler, "/api/aws/details", body)
		if code != http.StatusOK {
			t.Fatalf("the kernel %q of the release: status = %d, body = %v", nanos, code, answer)
		}
		if server.state.Nanos != "" {
			t.Errorf("the state keeps the kernel %q, want \"\" for the kernel of the release",
				server.state.Nanos)
		}
	}
	body := `{"zone_id":"ZLIVE","tags":{},"nanos":"0.1.56"}`
	code, answer := post(t, server, handler, "/api/aws/details", body)
	message, _ := answer["error"].(string)
	if code != http.StatusBadRequest || !strings.Contains(message, "needs ops on this machine") {
		t.Errorf("another kernel without ops: status = %d, error = %q", code, message)
	}
	stubCheckoutTools(t)
	if code, answer := post(t, server, handler, "/api/aws/details", body); code != http.StatusOK ||
		server.state.Nanos != "0.1.56" {
		t.Errorf("another kernel with ops: status = %d, body = %v, state %q", code, answer,
			server.state.Nanos)
	}
	if text := details(server.awsPlan(server.state)); !strings.Contains(text,
		"with the ops tool and Nanos 0.1.56 from the core of the release v0.5.0") {
		t.Errorf("the plan does not say that ops makes the image: %s", text)
	}
}

// oldRecord is install.json of an installation from a checkout, written before the record
// had the SHA-256 of the core and the source of the runner image.
const oldRecord = `{
  "env": "test-env",
  "outputs": {"core_role_arn": "arn:aws:iam::000000000000:role/clanker-test-env-core"},
  "runner": {"release": "v0.4.0-73-g5035aa1", "digest": "` + oldRunner + `"},
  "application_release": "v0.4.0-73-g5035aa1",
  "images": [{"name": "clanker-test-env-v0-4-0-73-g5035aa1", "id": "ami-0aaa1",
    "snapshot_id": "snap-0aaa1", "release": "v0.4.0-73-g5035aa1", "nanos": "0.1.56"}],
  "applied": {"runner_digest": "` + oldRunner + `", "core_image": "ami-0aaa1"},
  "installed": true
}`

func TestTheReviewOfAReleaseCopiesWhatTheRecordLacks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "install.json")
	if err := os.WriteFile(path, []byte(oldRecord), 0o600); err != nil {
		t.Fatal(err)
	}
	record, err := readRecord(path)
	if err != nil || !record.finished() {
		t.Fatalf("an old record: %+v, %v", record, err)
	}
	plan := awsPlan(State{Target: TargetAWS, Env: "test-env", PlaceMode: PlaceExisting,
		Network: "vpc-1", ZoneID: "ZEXAMPLE", ZoneName: "example.com", KeyChoice: ModelHosted},
		"v0.5.0")
	facts := runFacts{record: record, release: "v0.5.0", runnerDigest: releaseRunner,
		coreSum: releaseCore, nanos: DefaultNanos, appBuild: true, saved: savedInputs(),
		chosen: savedInputs()}
	got := reviewLines(awsReview(plan, withApplied(facts)))
	want := append([]string{"Upgrade: Upgrade from v0.4.0-73-g5035aa1 to v0.5.0",
		"Copy: The runner image of v0.5.0, from the release by its digest (now " +
			"v0.4.0-73-g5035aa1). New runner tasks use it.",
		"Copy: The images of the application of v0.5.0, from the release by its digest (now " +
			"v0.4.0-73-g5035aa1)",
		"Build: The machine image of the core of v0.5.0 with Nanos 0.1.55 (now " +
			"v0.4.0-73-g5035aa1 with Nanos 0.1.56)",
		"Replace: The instance of the core, which starts from the image of v0.5.0. The " +
			"dashboard is away for a few minutes.",
		"Change: Layer 00-bootstrap, from the code of v0.5.0 (the last apply is not recorded)",
		"Change: Parameters (the settings of the last run are not recorded)",
		"Change: " + firstDatabaseSettings(7), snapshotLine("v0-4-0-73-g5035aa1", "v0-5-0")},
		keptParts(plan, partImages, partRunners, partMachineImage, partCore, partBootstrap,
			partParameters, partDatabase)...)
	if !slices.Equal(got, want) {
		t.Errorf("review =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestTheReviewOfAReleaseReplacesAnImageOfTheSameVersionFromACheckout(t *testing.T) {
	record := finishedRecord()
	record.Runner.Release, record.Application = "v0.5.0", "v0.5.0"
	record.Images[0].Release = "v0.5.0"
	facts := withApplied(runFacts{record: record, release: "v0.5.0", runnerDigest: releaseRunner,
		coreSum: releaseCore, nanos: DefaultNanos, appBuild: true, saved: savedInputs(),
		chosen: savedInputs()})
	got := strings.Join(reviewLines(awsReview(awsPlan(State{Target: TargetAWS,
		PlaceMode: PlaceExisting}, "v0.5.0"), facts)), "\n")
	for _, want := range []string{"Copy: The runner image of v0.5.0", "Build: The machine " +
		"image of the core of v0.5.0", "Replace: The instance of the core"} {
		if !strings.Contains(got, want) {
			t.Errorf("the review lacks %q:\n%s", want, got)
		}
	}
	record.Runner.Digest, record.Applied.RunnerDigest = releaseRunner, releaseRunner
	record.Images[0].Binary = releaseCore
	facts.record = record
	got = strings.Join(reviewLines(awsReview(awsPlan(State{Target: TargetAWS,
		PlaceMode: PlaceExisting}, "v0.5.0"), facts)), "\n")
	if !strings.HasPrefix(got, "Keep: Everything. The images of v0.5.0") {
		t.Errorf("the review of the installed release =\n%s", got)
	}
}
