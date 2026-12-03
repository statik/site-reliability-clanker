package setup

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// recordRunning returns a finished record whose core runs the release.
func recordRunning(version string) installRecord {
	record := finishedRecord()
	record.Images[0].Release = version
	return record
}

func TestTheReviewNamesTheChangeOfTheRelease(t *testing.T) {
	plan := awsPlan(State{Target: TargetAWS, PlaceMode: PlaceExisting}, "v0.5.0")
	cases := []struct {
		running, want string
	}{
		{"v0.4.0", "Upgrade: Upgrade from v0.4.0 to v0.5.0"},
		{"v0.4.0-73-g5035aa1", "Upgrade: Upgrade from v0.4.0-73-g5035aa1 to v0.5.0"},
		{"v0.6.0", "Downgrade: Downgrade from v0.6.0 to v0.5.0: this release is older than " +
			"the control plane that runs."},
		{"dev", "Change: The release of the control plane: v0.5.0 (now dev). The order of " +
			"the two is not known."},
	}
	for _, c := range cases {
		facts := runFacts{record: recordRunning(c.running), release: "v0.5.0",
			nanos: DefaultNanos, saved: savedInputs(), chosen: savedInputs()}
		review := awsReview(plan, facts)
		if first := reviewLines(review)[0]; !strings.HasPrefix(first, c.want) {
			t.Errorf("running %s: the first line is %q, want %q", c.running, first, c.want)
		}
		if downgrades(review) != (c.running == "v0.6.0") {
			t.Errorf("running %s: downgrades = %v", c.running, downgrades(review))
		}
	}
	same := runFacts{record: recordRunning("v0.5.0"), release: "v0.5.0", nanos: DefaultNanos,
		saved: savedInputs(), chosen: savedInputs()}
	for _, line := range reviewLines(awsReview(plan, same)) {
		if strings.Contains(line, "Upgrade") || strings.Contains(line, "release of the control") {
			t.Errorf("a run of the release that runs has the line %q", line)
		}
	}
}

// Of two builds after the same tag, the one with more commits after it is newer.
func TestTheReviewOrdersTwoBuildsAfterTheSameTag(t *testing.T) {
	const next = "v0.4.0-93-g15b4430"
	plan := awsPlan(State{Target: TargetAWS, PlaceMode: PlaceExisting}, "")
	cases := []struct {
		running, want string
	}{
		{"v0.4.0-76-gb108597", "Upgrade: Upgrade from v0.4.0-76-gb108597 to " + next},
		{"v0.4.0-120-gabc1234", "Downgrade: Downgrade from v0.4.0-120-gabc1234 to " + next},
		{"v0.4.0-93-gb108597", "Change: The release of the control plane: " + next +
			" (now v0.4.0-93-gb108597). The order of the two is not known."},
		{"v0.4.0-76-gb108597-dirty", "Change: The release of the control plane: " + next +
			" (now v0.4.0-76-gb108597-dirty). The order of the two is not known."},
	}
	for _, c := range cases {
		facts := withApplied(runFacts{record: recordRunning(c.running), release: next,
			nanos: DefaultNanos, saved: savedInputs(), chosen: savedInputs()})
		if first := reviewLines(awsReview(plan, facts))[0]; !strings.HasPrefix(first, c.want) {
			t.Errorf("running %s: the first line is %q, want %q", c.running, first, c.want)
		}
	}
}

// The installer refuses to go back from a build to one with fewer commits after the same
// tag without a confirmation, as from a release to an older one.
func TestTheInstallerRefusesABuildWithFewerCommitsAfterTheTag(t *testing.T) {
	run := &installRun{record: recordRunning("v0.4.0-93-g15b4430"), release: "v0.4.0-76-gb108597"}
	err := run.checkDowngrade()
	if err == nil || !strings.Contains(err.Error(), "v0.4.0-76-gb108597, which is older than "+
		"v0.4.0-93-g15b4430") {
		t.Errorf("a run of the older build: %v, want a refusal", err)
	}
	run.release = "v0.4.0-120-gabc1234"
	if err := run.checkDowngrade(); err != nil {
		t.Errorf("a run of a newer build: %v", err)
	}
}

func TestAnOlderReleaseReplacesTheCoreOnlyWhenThePersonConfirms(t *testing.T) {
	s := newReleaseStage(t)
	if err := s.install(); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	path := filepath.Join(s.dir(), "install.json")
	record, err := readRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	// The record now shows a core of a newer release than this program.
	record.Images[0].Release = "v0.6.0"
	if err := writeRecord(path, record); err != nil {
		t.Fatal(err)
	}
	err = s.install()
	if err == nil || !strings.Contains(err.Error(), "step 1 of 13") ||
		!strings.Contains(err.Error(), "v0.5.0, which is older than v0.6.0") ||
		!strings.Contains(err.Error(), "--allow-downgrade") {
		t.Fatalf("the run ended with %v, want a refusal of the downgrade", err)
	}
	in := s.input()
	in.Downgrade = true
	s.steps = nil
	if _, err := s.installer().Install(context.Background(), in, s.report()); err != nil {
		t.Fatalf("the confirmed downgrade: %v\n%s", err, strings.Join(s.lines, "\n"))
	}
	if !slices.ContainsFunc(s.lines, func(line string) bool {
		return strings.Contains(line, "goes back from v0.6.0 to v0.5.0, as you confirmed")
	}) {
		t.Error("the run does not say that it goes back")
	}
}

func TestTheCheckOfTheCoreComparesTheReleaseThatItNames(t *testing.T) {
	s := newReleaseStage(t)
	s.coreVersion.Store("v0.5.0")
	if err := s.install(); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	if !slices.Contains(s.lines, "The core runs v0.5.0.") {
		t.Errorf("the check does not name the release of the core:\n%s",
			strings.Join(s.lines, "\n"))
	}
	s.coreVersion.Store("v0.4.0")
	err := s.install()
	if err == nil || !strings.Contains(err.Error(), "step 12 of 13") ||
		!strings.Contains(err.Error(), "as the core of v0.4.0, not of v0.5.0") {
		t.Fatalf("the run ended with %v, want a refusal of the core of another release", err)
	}
}

func TestTheWizardNeedsAConfirmationOfADowngrade(t *testing.T) {
	server, handler := releaseServer(t)
	home, err := server.installer.home("prod-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeRecord(home.record(), recordRunning("v0.6.0")); err != nil {
		t.Fatal(err)
	}
	_, state := request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
	if state["core_version"] != "v0.6.0" || state["release_build"] != true {
		t.Errorf("state: core_version %v, release_build %v", state["core_version"],
			state["release_build"])
	}
	server.review = []Change{{actionDowngrade, "Downgrade from v0.6.0 to v0.5.0", TargetAWS}}
	code, answer := post(t, server, handler, "/api/deploy", "")
	message, _ := answer["error"].(string)
	if code != http.StatusBadRequest || !strings.Contains(message, "confirm it on the review") {
		t.Fatalf("a deploy without the confirmation: %d %q", code, message)
	}
	_, answer = post(t, server, handler, "/api/deploy", `{"downgrade":true}`)
	message, _ = answer["error"].(string)
	if strings.Contains(message, "downgrade") || !server.installInput().Downgrade {
		t.Errorf("the confirmed deploy: %q, input downgrade %v", message,
			server.installInput().Downgrade)
	}
}
