package setup

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	compute "google.golang.org/api/compute/v1"
	sqladmin "google.golang.org/api/sqladmin/v1"

	"github.com/statik/site-reliability-clanker/internal/gcptest"
	"github.com/statik/site-reliability-clanker/internal/iaptunnel/iaptunneltest"
	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/setup/stack"
)

// imageOf is the name of the image of the core of a disk image of a development build.
func imageOf(want release.CoreImage) string {
	return "clanker-test-core-dev-" + want.SHA256[:12]
}

// The first installation imports the x86-64 image, applies phase 2 with it while the watch
// shows the serial port of the new VM, waits until the group reports the core healthy,
// reaches the dashboard and takes no backup: there is no core to upgrade.
func TestTheGCPInstallerStartsTheCoreInPhaseTwo(t *testing.T) {
	s := newGCPStage(t)
	result, err := s.install(s.input())
	if err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	name := imageOf(s.core.want)
	image := s.project.Images[name]
	if image == nil || image.Architecture != "X86_64" || len(image.GuestOsFeatures) != 0 ||
		image.Labels["clanker_env"] != "test" {
		t.Fatalf("image %s = %+v", name, image)
	}
	if objects := len(s.project.Objects); objects != 0 {
		t.Errorf("the upload left %d objects", objects)
	}
	calls := s.calls()
	if !strings.Contains(calls, "-var=core_image=projects/fixture-project/global/images/"+
		name) || strings.Contains(calls, "core_update_type") {
		t.Errorf("tofu calls:\n%s", calls)
	}
	record := s.record()
	if record.CoreImage != "projects/fixture-project/global/images/"+name ||
		!slices.Equal(record.CheckedImages, []string{name}) || record.UpgradeBackup != "" ||
		len(s.project.BackupRuns) != 0 {
		t.Errorf("record = %+v, backups %+v", record, s.project.BackupRuns)
	}
	for _, line := range []string{
		"The core is the disk image " + s.core.asset + " of a development build",
		"The group launched the VM " + stageCore + " of the core.",
		"serial port " + stageCore + ": time=2026-12-04T09:30:05Z level=INFO " +
			`msg="control plane listens"`,
		"The group reports the VM " + stageCore + " of the core healthy on /livez.",
		"it takes no backup of the database",
		"This machine reached the dashboard through the network: " +
			"https://src-test.gcp.example.com/healthz answers 200.",
		"The images " + name + " stay"} {
		if !strings.Contains(s.log(), line) {
			t.Errorf("the log lacks %q:\n%s", line, s.log())
		}
	}
	if result.Group != stageGroup || result.Zone != "us-central1-a" ||
		result.Access != AccessNetwork {
		t.Errorf("result = %+v", result)
	}
}

// upgrade runs the installation again with another disk image, while the group replaces
// its VM with a new one.
func (s *gcpStage) upgrade(content string, id uint64) release.CoreImage {
	s.t.Helper()
	var want release.CoreImage
	s.core.asset, s.core.info, want = diskImage(s.t, s.t.TempDir(), content)
	s.installer.CoreImage, s.installer.CoreImageInfo = s.core.asset, s.core.info
	old := coreVM(stageCore, id-1, "RUNNING", "HEALTHY")
	vm := "clanker-test-core-u" + string(rune('a'+id))
	s.project.Update(func(p *gcptest.Project) {
		p.ManagedInstances[stageGroup] = [][]*compute.ManagedInstance{{old},
			{coreVM(vm, id, "RUNNING", "UNKNOWN")}, {coreVM(vm, id, "RUNNING", "HEALTHY")}}
		p.Serial[vm] = coreLines
	})
	if _, err := s.install(s.input()); err != nil {
		s.t.Fatalf("the upgrade to %q: %v\n%s", content, err, s.log())
	}
	return want
}

// An upgrade keeps the core in phase 1, takes an on-demand backup of the database before
// phase 2, keeps the newest three backups of upgrades and the current and the previous
// image of the core.
func TestTheGCPInstallerUpgradesTheCoreWithABackupAndPrunesImages(t *testing.T) {
	s := newGCPStage(t)
	first := s.core.want
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	s.project.Update(func(p *gcptest.Project) {
		for index, description := range []string{"older 1", "older 2", "older 3"} {
			p.BackupRuns = append(p.BackupRuns, &sqladmin.BackupRun{Id: int64(900 + index),
				Instance: "clanker-test-core", Type: "ON_DEMAND", Status: "SUCCESSFUL",
				Description: upgradeBackupPrefix + description,
				EndTime:     "2026-12-01T10:00:0" + string(rune('0'+index)) + "Z"})
		}
		p.BackupRuns = append(p.BackupRuns, &sqladmin.BackupRun{Id: 7,
			Instance: "clanker-test-core", Type: "AUTOMATED", Status: "SUCCESSFUL",
			EndTime: "2026-11-01T10:00:00Z"})
	})
	second := s.upgrade("disk image 2", 2)
	calls := s.calls()
	kept := "-var=core_image=projects/fixture-project/global/images/" + imageOf(first) +
		" -var=core_update_type=OPPORTUNISTIC"
	if !strings.Contains(calls, kept) || !strings.Contains(calls,
		"-var=core_image=projects/fixture-project/global/images/"+imageOf(second)) {
		t.Errorf("tofu calls:\n%s", calls)
	}
	description := upgradeBackupPrefix + imageOf(first) + " to " + imageOf(second)
	descriptions := []string{}
	for _, run := range s.project.BackupRuns {
		descriptions = append(descriptions, run.Description)
	}
	want := []string{upgradeBackupPrefix + "older 2", upgradeBackupPrefix + "older 3", "",
		description}
	if !slices.Equal(descriptions, want) || s.record().UpgradeBackup != description {
		t.Errorf("backups = %q, want %q", descriptions, want)
	}
	if len(s.project.Images) != 2 {
		t.Errorf("images = %v, want the first and the second", s.project.Images)
	}
	third := s.upgrade("disk image 3", 3)
	if _, found := s.project.Images[imageOf(first)]; found || len(s.project.Images) != 2 {
		t.Errorf("images = %v, want the second and the third", s.project.Images)
	}
	record := s.record()
	if !slices.Equal(record.CheckedImages, []string{imageOf(second), imageOf(third)}) ||
		len(record.Images) != 2 {
		t.Errorf("record = %+v", record)
	}
	if !strings.Contains(s.log(), "Removed the old image "+imageOf(first)+".") {
		t.Errorf("log:\n%s", s.log())
	}
}

// failsToStart runs the installation with a core whose group or serial port shows a fault,
// and returns the error of phase 2.
func failsToStart(t *testing.T, change func(*gcpStage)) (*gcpStage, error) {
	t.Helper()
	s := newGCPStage(t)
	change(s)
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "step 12 of 14 (Start the core (phase 2))") {
		t.Fatalf("err = %v\n%s", err, s.log())
	}
	if record := s.record(); record.CoreImage != "" || record.RunnerDigest != "" {
		t.Errorf("the record keeps the images of a core that did not start: %+v", record)
	}
	return s, err
}

func TestTheGCPWatchStopsPhaseTwoWithWhatTheCoreShows(t *testing.T) {
	cases := map[string]struct {
		change func(*gcpStage)
		want   []string
	}{
		"a crash": {func(s *gcpStage) {
			s.project.Serial[stageCore] = coreLines + "panic: runtime error: nil map\r\n" +
				"goroutine 1 [running]:\r\n"
		}, []string{"crashed: its serial port shows that the program of the core crashed",
			"  panic: runtime error: nil map"}},
		"a failed start": {func(s *gcpStage) {
			s.project.Serial[stageCore] = coreLines + "clanker: the control plane for gcp " +
				"needs a database\r\nclanker: the control plane waits 2m0s before it stops, so " +
				"that the console keeps this error\r\n"
		}, []string{"shows on its serial port that the start of the core failed",
			"  clanker: the control plane for gcp needs a database"}},
		"settings that it cannot read": {func(s *gcpStage) {
			s.project.Serial[stageCore] = "time=2026 level=ERROR msg=\"the core cannot read " +
				"its settings\" error=\"there is no secret named clanker-test-<NAME>\"\r\n"
		}, []string{"stands by: its serial port shows that the core cannot start the control " +
			"plane", "there is no secret named clanker-test-<NAME>"}},
		"a VM that stops": {func(s *gcpStage) {
			s.project.ManagedInstances[stageGroup] = [][]*compute.ManagedInstance{nil,
				{coreVM(stageCore, 1, "RUNNING", "UNKNOWN")},
				{coreVM(stageCore, 1, "TERMINATED", "UNKNOWN")}}
		}, []string{"started and stopped: Compute Engine reports it as TERMINATED"}},
		"a VM that the group recreates": {func(s *gcpStage) {
			s.project.ManagedInstances[stageGroup] = [][]*compute.ManagedInstance{nil,
				{coreVM(stageCore, 1, "RUNNING", "UNHEALTHY")},
				{coreVM(stageCore, 2, "RUNNING", "UNKNOWN")}}
		}, []string{"was recreated by the group"}},
		"a group without a VM": {func(s *gcpStage) {
			s.project.ManagedInstances[stageGroup] = [][]*compute.ManagedInstance{nil}
		}, []string{"the group clanker-test-core has no healthy VM of the core"}},
		"a VM that is never healthy": {func(s *gcpStage) {
			s.project.ManagedInstances[stageGroup] = [][]*compute.ManagedInstance{nil,
				{coreVM(stageCore, 1, "RUNNING", "UNHEALTHY")}}
		}, []string{"is UNHEALTHY on /livez"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := failsToStart(t, c.change)
			for _, want := range c.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want %q", err, want)
				}
			}
		})
	}
}

// The dashboard must answer /healthz with 200; its last answer is in the error.
func TestTheGCPInstallerReportsADashboardThatDoesNotAnswer(t *testing.T) {
	s := newGCPStage(t)
	s.core.health.Store(http.StatusServiceUnavailable)
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "step 13 of 14") ||
		!strings.Contains(err.Error(), "HTTP 503 the core is waiting for the writer lock") {
		t.Fatalf("err = %v", err)
	}
	if !s.record().Installed && s.record().CoreImage == "" {
		t.Error("the record lost the core that phase 2 started")
	}
}

// Just after phase 2, some proxies of the load balancer answer 503 while others reach the
// core. One answer of 200 is not enough: the step waits until the answers are steady.
func TestTheGCPInstallerWaitsForSteadyAnswersOfTheDashboard(t *testing.T) {
	s := newGCPStage(t)
	s.installer.reachTime = time.Second
	s.core.flaky.Store(20)
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	log := s.log()
	unsteady := strings.Index(log, "The dashboard answered 200 through")
	reached := strings.Index(log, "reached the dashboard through")
	if unsteady < 0 || reached < unsteady || !strings.Contains(log, "no healthy upstream") {
		t.Errorf("log:\n%s", log)
	}
	if left := s.core.flaky.Load(); left > -steadyAnswers {
		t.Errorf("the step stopped asking with %d flaky answers left", left)
	}
}

// A load balancer whose answers never become steady stops the step with its last answer.
func TestTheGCPInstallerReportsADashboardThatNeverAnswersSteadily(t *testing.T) {
	s := newGCPStage(t)
	s.core.flaky.Store(1 << 30)
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "step 13 of 14") ||
		!strings.Contains(err.Error(), "HTTP 503 no healthy upstream") {
		t.Fatalf("err = %v\n%s", err, s.log())
	}
}

// The tunnel fails with a clear reason when the person lacks the role, the API of IAP is
// off, or the firewall rule of the relay is missing or wrong.
func TestTheGCPInstallerExplainsATunnelThatDoesNotOpen(t *testing.T) {
	var refusing *iaptunneltest.Relay
	cases := map[string]struct {
		change func(*gcpStage)
		want   string
	}{
		"no role": {func(s *gcpStage) {
			refusing = s.tunnel()
			refusing.Refuse = 4033
		}, "You need the role roles/iap.tunnelResourceAccessor (IAP-secured Tunnel User)"},
		"no IAP API": {func(s *gcpStage) {
			s.tunnel()
			s.project.Survey.Enabled = []string{vertexAPI}
		}, "the API of IAP (iap.googleapis.com) is not enabled"},
		"no firewall rule": {func(s *gcpStage) {
			s.tunnel()
			delete(s.project.Resources, "global/firewalls")
		}, "the firewall rule clanker-test-core-iap-relay, which admits IAP to the relay port " +
			"8443 of the core, is missing"},
		"a rule of another port": {func(s *gcpStage) {
			s.tunnel()
			rule := relayRule("clanker-test-core-iap-relay")
			rule.Allowed[0].Ports = []string{"22"}
			s.project.Resources["global/firewalls"] = []any{rule}
		}, "does not admit 35.235.240.0/20 to TCP 8443"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := newGCPStage(t)
			s.installer.HTTP = s.networkClient(noRoute)
			c.change(s)
			in := s.input()
			in.Access = AccessTunnel
			_, err := s.install(in)
			if err == nil || !strings.Contains(err.Error(), c.want) ||
				!strings.Contains(err.Error(), "step 13 of 14") {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	// A missing role is not a wait: the step stops at the first refusal.
	if handshakes := refusing.Handshakes(); len(handshakes) != 1 {
		t.Errorf("%d handshakes after a refusal of the role, want 1", len(handshakes))
	}
}

// A release build imports the x86-64 disk image of its release, which it downloads once, and
// copies its runner image with the version as the tag. A development build needs a disk
// image, and a release refuses one and a runner image.
func TestTheGCPInstallerTakesTheDiskImageOfTheRelease(t *testing.T) {
	s := newGCPStage(t)
	content := []byte("disk image 1")
	downloads := 0
	assets := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v0.5.0/"+release.CoreImageGCPAMD64Asset ||
			r.Header.Get("User-Agent") != "site-reliability-clanker/v0.5.0" {
			http.NotFound(w, r)
			return
		}
		downloads++
		_, _ = w.Write(content)
	}))
	t.Cleanup(assets.Close)
	s.installer.Downloads = assets.URL
	s.installer.Release = &release.Manifest{Version: "v0.5.0", CoreImageGCPAMD64: s.core.want,
		Runner: release.Image{Repository: s.core.runner.Repository, Tag: "v0.5.0",
			Digest: s.core.runner.Digest}}
	if _, err := s.install(s.input()); err == nil ||
		!strings.Contains(err.Error(), "--core-image and --core-image-info are for a "+
			"development build") {
		t.Fatalf("a release with --core-image: %v", err)
	}
	s.installer.CoreImage, s.installer.CoreImageInfo = "", ""
	if _, err := s.install(s.input()); err == nil ||
		!strings.Contains(err.Error(), "--runner-image is for a development build") {
		t.Fatalf("a release with --runner-image: %v", err)
	}
	s.installer.RunnerImage = ""
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	name := "clanker-test-core-v0-5-0-" + s.core.want.SHA256[:12]
	if s.project.Images[name] == nil || downloads != 1 {
		t.Errorf("images %v, %d downloads", s.project.Images, downloads)
	}
	if got := s.core.registry.digestOf(t, "fixture-project/clanker-test-core/runner",
		"v0.5.0"); got != s.core.runner.Digest || s.record().Runner.Tag != "v0.5.0" {
		t.Errorf("the runner tag v0.5.0 names %s, want %s; record %+v", got,
			s.core.runner.Digest, s.record().Runner)
	}
	s.project.Update(func(p *gcptest.Project) {
		p.ManagedInstances[stageGroup] = [][]*compute.ManagedInstance{
			{coreVM(stageCore, 1, "RUNNING", "HEALTHY")}}
	})
	if _, err := s.install(s.input()); err != nil || downloads != 1 {
		t.Fatalf("a second run: %v, %d downloads\n%s", err, downloads, s.log())
	}
	if !strings.Contains(s.log(), "The image "+name+" of this disk image is there already.") ||
		!strings.Contains(s.log(), "The apply launched no VM, and the group reports its core "+
			"healthy") {
		t.Errorf("log:\n%s", s.log())
	}
	s.installer.Release = nil
	if _, err := s.install(s.input()); err == nil ||
		!strings.Contains(err.Error(), "give the disk image of the core with --core-image") {
		t.Fatalf("a development build without a disk image: %v", err)
	}
}

// A disk image that is not the one of its description uploads nothing.
func TestTheGCPInstallerRefusesADiskImageThatIsNotItsDescription(t *testing.T) {
	s := newGCPStage(t)
	_, info, _ := diskImage(t, t.TempDir(), "another disk image")
	s.installer.CoreImageInfo = info
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "so nothing was uploaded") ||
		!strings.Contains(err.Error(), "step 9 of 14") {
		t.Fatalf("err = %v", err)
	}
	if len(s.project.Calls("storage.objects.insert")) != 0 {
		t.Error("the run uploaded the disk image")
	}
	s.installer.CoreImageInfo = s.core.asset
	if _, err := s.install(s.input()); err == nil ||
		!strings.Contains(err.Error(), "is not the JSON file of scripts/release/coreimage") {
		t.Fatalf("a description that is not JSON: %v", errors.Unwrap(err))
	}
}

// The image of the core boots without UEFI. Compute Engine refuses an instance template with a
// shielded_instance_config for such an image, even when each option of the block is off.
func TestTheCoreTemplateHasNoShieldedVMConfig(t *testing.T) {
	files, err := stack.GCP()
	if err != nil {
		t.Fatal(err)
	}
	core, err := fs.ReadFile(files, "core.tf")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(core), `resource "google_compute_region_instance_template" "core"`) {
		t.Fatal("core.tf has no instance template of the core")
	}
	if regexp.MustCompile(`(?m)^\s*shielded_instance_config\s*\{`).Match(core) {
		t.Error("the template of the core sets shielded_instance_config, which Compute Engine " +
			"refuses for the image of the core")
	}
}
