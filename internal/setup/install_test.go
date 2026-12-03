package setup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/awsdenial/denialtest"
	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

// The private values of the stand-in account. No output of the installer may show them.
const (
	fixtureTagValue = "owner@example.com"
	fixtureModelKey = "sk-or-v1-fixture-model-key-0000000000"
)

// fakeLayers stands in for bootstrap and destroy of the layers. It records what the
// installer asked, and which markers of the stand-ins existed at that time. Like layer
// 00-bootstrap, the bootstrap makes the state bucket of the fixture account, and the
// destroy removes it.
type fakeLayers struct {
	state     string
	source    fs.FS
	boots     []LayerRequest
	destroys  []LayerRequest
	failBoot  bool
	atDestroy []string
	// denied makes the next bootstrap fail as OpenTofu fails when AWS denies a call: the
	// denial early in its output, and only the end of the output in its error.
	denied bool
}

func (f *fakeLayers) Bootstrap(_ context.Context, request LayerRequest) error {
	f.boots = append(f.boots, request)
	if f.failBoot {
		f.failBoot = false
		return errors.New("the fake bootstrap fails once")
	}
	if f.denied {
		f.denied = false
		fmt.Fprintf(request.Log, "│ %s\n%s", denialtest.TagRoleError,
			strings.Repeat("aws_iam_role.other: Still creating...\n", 200))
		return errors.New("tofu apply in 00-bootstrap: exit status 1: Still creating...")
	}
	return os.WriteFile(filepath.Join(f.state, "buckets"), nil, 0o600)
}

func (f *fakeLayers) Source() fs.FS { return f.source }

func (f *fakeLayers) Destroy(_ context.Context, request LayerRequest) error {
	f.destroys = append(f.destroys, request)
	for _, marker := range []string{"core-stopped", "tasks-stopped", "home-applied"} {
		if _, err := os.Stat(filepath.Join(f.state, marker)); err == nil {
			f.atDestroy = append(f.atDestroy, marker)
		}
	}
	return os.RemoveAll(filepath.Join(f.state, "buckets"))
}

// installStage is a machine with the stand-ins of web/scripts/fixtures/aws-account first in
// PATH, no AWS credential, an empty home and a dashboard that answers.
type installStage struct {
	t       *testing.T
	root    string
	state   string
	layers  *fakeLayers
	lines   []string
	steps   []string
	repo    string
	awsLog  string
	healthz *httptest.Server
	// coreVersion is the release that the stand-in of the core names on /healthz, or none.
	coreVersion atomic.Value
	// clients stand in for the AWS SDK, and denials for its IAM toolbox and the decode of
	// STS.
	clients *fakeClients
	denials *denialtest.Server
	// account stands in for the services of the account that the SDK calls.
	account *awstest.Account
}

func newInstallStage(t *testing.T) *installStage {
	t.Helper()
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	s := &installStage{t: t, root: t.TempDir(), state: t.TempDir(), repo: repo,
		clients: &fakeClients{identity: `{"Account":"111122223333",` +
			`"Arn":"arn:aws:sts::111122223333:assumed-role/Operator/fixture"}`}}
	s.denials = denialtest.New(t)
	// The fixture account refuses a launch with this encoded message.
	s.denials.Decoded["ENCODED-FIXTURE-MESSAGE-"+strings.Repeat("0", 900)] =
		denialtest.DecodedMessage
	s.clients.denials = s.denials
	s.awsLog = filepath.Join(s.state, "aws.log")
	s.layers = &fakeLayers{state: s.state, source: os.DirFS(repo)}
	fixtures := filepath.Join(repo, "web", "scripts", "fixtures", "aws-account")
	t.Setenv("PATH", fixtures+string(os.PathListSeparator)+"/usr/bin"+
		string(os.PathListSeparator)+"/bin")
	t.Setenv("HOME", t.TempDir())
	for _, name := range []string{"AWS_PROFILE", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY",
		"AWS_SESSION_TOKEN", "AWS_REGION", "AWS_DEFAULT_REGION", "TF_DATA_DIR",
		"SRC_FIXTURE_FAIL", "SRC_FIXTURE_EXPIRE", "SRC_FIXTURE_SHARED", "AWS_ENDPOINT_URL_SSO",
		"AWS_ENDPOINT_URL_SSO_OIDC"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	t.Setenv("SRC_FIXTURE_STATE", s.state)
	t.Setenv("SRC_FIXTURE_LOG", s.awsLog)
	s.account = awstest.Start(t, awstest.Fixture())
	// The stand-in of the load balancer: the core answers /healthz, and Keycloak its
	// discovery document.
	s.healthz = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			if version, _ := s.coreVersion.Load().(string); version != "" {
				w.Header().Set("X-Clanker-Version", version)
			}
		case "/realms/clanker/.well-known/openid-configuration":
			fmt.Fprintf(w, `{"issuer":"http://%s/realms/clanker"}`, r.Host)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.healthz.Close)
	t.Setenv("SRC_FIXTURE_CORE_URL", s.healthz.URL)
	t.Setenv("SRC_FIXTURE_IDP_URL", s.healthz.URL)
	t.Setenv("SRC_FIXTURE_NAME_SERVERS", "ns-1.fixture.example.net")
	lookup := LookupNS
	LookupNS = func(_ context.Context, name string) ([]*net.NS, error) {
		if name != "example.com" {
			return nil, errors.New("no such host")
		}
		return []*net.NS{{Host: "ns-1.fixture.example.net."}}, nil
	}
	t.Cleanup(func() { LookupNS = lookup })
	return s
}

func (s *installStage) installer() *Installer {
	return &Installer{Layers: s.layers, Root: s.root, Version: "dev", Wait: time.Millisecond,
		SDK: NewSDK(s.clients)}
}

func (s *installStage) input() InstallInput {
	return InstallInput{Env: "fixture", Profile: "fixture-operator", Region: "us-west-2",
		Network: awstest.FixtureVPC, Subnets: []string{"subnet-0a", "subnet-0b"},
		RouterGroup: "sg-0f1c7e02", ZoneID: "Z0F1C7E1",
		Tags:     map[string]string{"example:owner": fixtureTagValue},
		ModelKey: fixtureModelKey, Source: s.repo}
}

func (s *installStage) report() Report {
	return Report{Step: func(_ int, title string) { s.steps = append(s.steps, title) },
		Line: func(text string) { s.lines = append(s.lines, text) }}
}

func (s *installStage) install(in InstallInput) (InstallResult, error) {
	s.steps = nil
	return s.installer().Install(context.Background(), in, s.report())
}

func (s *installStage) uninstall() error {
	s.steps = nil
	in := InstallInput{Env: "fixture", Profile: "fixture-operator"}
	return s.installer().Uninstall(context.Background(), in, s.report())
}

// calls returns the calls of the stand-ins tofu, docker, ops and make that start with text.
func (s *installStage) calls(text string) []string {
	s.t.Helper()
	data, err := os.ReadFile(filepath.Join(s.state, "calls"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		s.t.Fatal(err)
	}
	found := []string{}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, text) {
			found = append(found, line)
		}
	}
	return found
}

// plans returns the plans of the home stack that are not a removal, as the stand-in of tofu
// recorded them.
func (s *installStage) plans() []string {
	s.t.Helper()
	found := []string{}
	for _, call := range s.calls("tofu stack plan") {
		if !strings.Contains(call, " -destroy") {
			found = append(found, call)
		}
	}
	return found
}

func (s *installStage) file(path string) string {
	s.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		s.t.Fatal(err)
	}
	return string(data)
}

func (s *installStage) dir() string { return filepath.Join(s.root, "fixture") }

// checkPrivate fails when a private value is in the output, an error or the record.
func (s *installStage) checkPrivate(err error) {
	s.t.Helper()
	texts := append(slices.Clone(s.lines), s.file(filepath.Join(s.dir(), "install.json")))
	if err != nil {
		texts = append(texts, err.Error())
	}
	for _, text := range texts {
		for _, private := range []string{fixtureTagValue, fixtureModelKey,
			"fixture-admin-password", "fixture-approver-password", "fixture-registry-token"} {
			if strings.Contains(text, private) {
				s.t.Errorf("a private value is in %q", text)
			}
		}
	}
}

func TestInstallRunsEveryStepAndShowsNoPrivateValue(t *testing.T) {
	s := newInstallStage(t)
	result, err := s.install(s.input())
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	if !slices.Equal(s.steps, InstallSteps) {
		t.Errorf("steps = %q", s.steps)
	}
	s.checkPrivate(nil)
	if !slices.ContainsFunc(s.lines, func(line string) bool {
		return strings.Contains(line, `"example:owner" = "(hidden)"`)
	}) {
		t.Error("the plan output of the tags is not in the log with its value hidden")
	}
	if result.DashboardURL != s.healthz.URL || result.AdminEmail != "admin@src-fixture-idp.example.com" ||
		result.ApproverEmail != "approver@src-fixture-idp.example.com" {
		t.Errorf("result = %+v", result)
	}
	signIn := s.lines[slices.IndexFunc(s.lines, func(line string) bool {
		return strings.HasPrefix(line, "Open the dashboard: it sends you to the sign-in. ")
	})]
	if !strings.Contains(signIn, "clanker password --env fixture --user admin") ||
		!strings.Contains(signIn, "Username admin@src-fixture-idp.example.com, or "+
			"approver@src-fixture-idp.example.com for the approver") ||
		strings.Contains(signIn, "tofu") {
		t.Errorf("the line of the sign-in is %q", signIn)
	}
	if password, err := s.installer().Password("fixture", "approver"); err != nil ||
		password != "fixture-approver-password" {
		t.Errorf("the password of the approver after the installation is %q, %v", password, err)
	}
	for _, path := range []string{"home.tfvars", "install.json"} {
		info, err := os.Stat(filepath.Join(s.dir(), path))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v, %v; want 0600", path, info.Mode(), err)
		}
	}
	vars, _, err := ReadHomeVars(filepath.Join(s.dir(), "home.tfvars"))
	if err != nil || vars.Tags["example:owner"] != fixtureTagValue || vars.ModelKey != fixtureModelKey {
		t.Errorf("home.tfvars = %+v, %v", vars, err)
	}
	checkPhases(t, s)
	checkImagesWerePushed(t, s)
}

// checkPhases checks the two applies of the home stack and the bootstrap between them.
func checkPhases(t *testing.T, s *installStage) {
	t.Helper()
	applies := s.plans()
	if len(applies) != 2 || strings.Contains(applies[0], "-var=") ||
		!strings.Contains(applies[1], "-var=runner_image_digest=sha256:") ||
		!strings.Contains(applies[1], "-var=core_image_id=ami-0f1c7e") {
		t.Errorf("applies of the home stack = %q", applies)
	}
	if len(s.layers.boots) != 1 {
		t.Fatalf("bootstraps = %+v", s.layers.boots)
	}
	boot := s.layers.boots[0]
	if boot.BrokerPrincipal != "arn:aws:iam::111122223333:role/clanker-fixture-core" ||
		boot.ParameterPath != "/src/fixture" || !strings.HasPrefix(boot.KMSKey, "arn:aws:kms:") ||
		boot.DataDir != filepath.Join(s.dir(), "layers") {
		t.Errorf("bootstrap = %+v", boot)
	}
	// 00-bootstrap gets only the zone and the domain of the record of the packs, the host
	// name of the dashboard (TestTheRecordOfThePacksNeedsTheZoneAndTheDashboard). The
	// dashboard of the stand-in account answers at an address, which is no domain: no record.
	if len(boot.Variables) != 0 {
		t.Errorf("the variables of the bootstrap = %v, want none", boot.Variables)
	}
	record, err := readRecord(filepath.Join(s.dir(), "install.json"))
	if err != nil || !record.Installed || record.Applied.CoreImage == "" ||
		len(record.Images) != 1 || record.Images[0].Nanos != DefaultNanos {
		t.Errorf("record = %+v, %v", record, err)
	}
}

// checkImagesWerePushed checks the runner image and the four releases of the application.
func checkImagesWerePushed(t *testing.T, s *installStage) {
	t.Helper()
	registry := "111122223333.dkr.ecr.us-west-2.amazonaws.com/clanker-fixture"
	if pushes := s.calls("docker push " + registry + "/runner:"); len(pushes) != 1 {
		t.Errorf("runner pushes = %q", pushes)
	}
	builds := s.calls("docker build --platform linux/arm64")
	pushes := s.calls("docker push " + registry + "/paperboat:")
	if len(builds) != 4 || len(pushes) != 4 {
		t.Errorf("application builds %q, pushes %q", builds, pushes)
	}
	if core := s.calls("docker buildx build --platform linux/arm64"); len(core) != 2 ||
		!strings.Contains(core[1], "--target core") {
		t.Errorf("builds of the runner and the core = %q", core)
	}
}

func TestInstallGoesOnFromTheStepThatFailed(t *testing.T) {
	s := newInstallStage(t)
	t.Setenv("SRC_FIXTURE_FAIL", "ops image create")
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "step 7 of 13") {
		t.Fatalf("the first run ended with %v, want a failure at step 7", err)
	}
	s.checkPrivate(err)
	s.layers.failBoot = true
	if _, err := s.install(s.input()); err == nil || !strings.Contains(err.Error(), "step 8 of 13") {
		t.Fatalf("the second run ended with %v, want a failure at step 8", err)
	}
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("the third run: %v", err)
	}
	if bundles := s.calls("make bundle"); len(bundles) != 1 {
		t.Errorf("the runner image was built %d times, want once", len(bundles))
	}
	if paperboat := s.calls("docker build --platform"); len(paperboat) != 4 {
		t.Errorf("the application was built %d times, want once for each of 4", len(paperboat))
	}
	if images := s.calls("ops image create"); len(images) != 2 {
		t.Errorf("ops ran %d times, want the failed run and one more", len(images))
	}
	for _, apply := range s.plans()[:3] {
		if strings.Contains(apply, "-var=") {
			t.Errorf("an apply of phase 1 before phase 2 had inputs of phase 2: %s", apply)
		}
	}
}

func TestInstallAfterAFailedPhaseTwoRemovesItsCoreFirst(t *testing.T) {
	s := newInstallStage(t)
	t.Setenv("SRC_FIXTURE_FAIL", "tofu stack apply -no-color -input=false "+
		"-var-file="+filepath.Join(s.dir(), "home.tfvars")+" -var=runner_image_digest=")
	if _, err := s.install(s.input()); err == nil || !strings.Contains(err.Error(), "step 11 of 13") {
		t.Fatalf("the first run ended with %v, want a failure of phase 2", err)
	}
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	applies := s.plans()
	if len(applies) != 4 || strings.Contains(applies[2], "-var=") ||
		!strings.Contains(applies[3], "-var=core_image_id=") {
		t.Errorf("after a failed phase 2 the run must apply phase 1 without the core, then "+
			"phase 2: %q", applies)
	}
}

// A core whose kernel faults in early boot stops phase 2 as soon as the watch reads its
// console: OpenTofu gets one interrupt, and the error quotes the console. The run after it,
// with a kernel that boots, removes that core in phase 1 and installs.
func TestInstallStopsPhaseTwoWhenTheCoreDoesNotBoot(t *testing.T) {
	s := newInstallStage(t)
	t.Setenv("SRC_FIXTURE_CORE_CRASH", "1")
	installer := s.installer()
	installer.Watch = 20 * time.Millisecond
	views := []CoreView{}
	report := s.report()
	report.Core = func(view CoreView) { views = append(views, view) }
	started := time.Now()
	_, err := installer.Install(context.Background(), s.input(), report)
	if err == nil {
		t.Fatalf("the run passed with a core that does not boot\n%s", strings.Join(s.lines, "\n"))
	}
	if took := time.Since(started); took > 25*time.Second {
		t.Errorf("the run took %s: the stand-in of OpenTofu waited for its own timeout", took)
	}
	checkStoppedPhaseTwo(t, s, err, views)
	t.Setenv("SRC_FIXTURE_CORE_CRASH", "")
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("the run after the fault: %v\n%s", err, strings.Join(s.lines, "\n"))
	}
	if applies := s.plans(); len(applies) != 4 || strings.Contains(applies[2], "-var=") {
		t.Errorf("the run after the fault must apply phase 1 without the core first: %q",
			applies)
	}
}

// checkStoppedPhaseTwo checks a run that the watch of the core stopped in phase 2.
func checkStoppedPhaseTwo(t *testing.T, s *installStage, err error, views []CoreView) {
	t.Helper()
	checkText(t, "the error", err.Error(),
		"step 11 of 13 (Start the control plane (phase 2)) failed",
		"the instance i-0f1c7e0000000001 crashed", "  "+bootFault+"\n",
		"unhealthy (Target.Timeout: Request timed out)", "--nanos", "needs ops on this machine")
	if interrupts := s.calls("tofu stack apply interrupted"); len(interrupts) != 1 {
		t.Errorf("OpenTofu got %d interrupts, want 1", len(interrupts))
	}
	log := strings.Join(s.lines, "\n")
	checkText(t, "the step output", log, "console i-0f1c7e0000000001: "+bootFault)
	if strings.Contains(log, "The installer could not read") || len(views) == 0 ||
		views[len(views)-1].Instance != "i-0f1c7e0000000001" {
		t.Errorf("a read of the watch failed, or the wizard got no view: %+v\n%s", views, log)
	}
	s.checkPrivate(err)
}

func TestInstallAgainKeepsPhaseTwo(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	applies := s.plans()
	if len(applies) != 4 || !strings.Contains(applies[2], "-var=core_image_id=") {
		t.Errorf("a run after an installation must apply phase 1 with the image: %q", applies)
	}
	if images := s.calls("ops image create"); len(images) != 1 {
		t.Errorf("ops ran %d times, want once", len(images))
	}
}

// A run records the code of 00-bootstrap that it applied and the digests of the settings
// that its phase 2 wrote. The review of the next run with the same inputs finds both the
// same, and with another value of a tag finds the setting that changes.
func TestInstallRecordsWhatTheReviewOfTheNextRunCompares(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	s.checkPrivate(nil)
	record, err := readRecord(filepath.Join(s.dir(), "install.json"))
	if err != nil {
		t.Fatal(err)
	}
	code := codeOf(t, os.DirFS(s.repo))
	if record.BootstrapCode != code {
		t.Errorf("the record has the code %q of 00-bootstrap, want %q", record.BootstrapCode,
			code)
	}
	if names := slices.Sorted(maps.Keys(record.Settings)); !slices.Equal(names, []string{
		"CLANKER_AWS_LAYER_VARIABLES", "CLANKER_T3_APPROVERS", "OPENROUTER_API_KEY"}) {
		t.Errorf("the record has the settings %q", names)
	}
	saved, _, err := ReadHomeVars(filepath.Join(s.dir(), "home.tfvars"))
	if err != nil {
		t.Fatal(err)
	}
	review := func(in InstallInput) []string {
		facts := runFacts{record: record, release: "v1.0.0", bootstrapCode: code,
			settings: digestsOf(merge(in, saved), record.Outputs)}
		changes, _ := appliedChanges(facts)
		return reviewLines(changes)
	}
	if lines := review(s.input()); len(lines) != 0 {
		t.Errorf("the review of a run with the same inputs has %q", lines)
	}
	other := s.input()
	other.Tags = map[string]string{"example:owner": "another-owner@example.com"}
	if lines := review(other); !slices.Equal(lines, []string{
		"Change: Parameters (1 setting changes: CLANKER_AWS_LAYER_VARIABLES)"}) {
		t.Errorf("the review of a run with another value of a tag has %q", lines)
	}
}

func TestInstallBuildsAnotherKernelUnderTheSameName(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	in := s.input()
	in.Nanos = "0.1.56"
	if _, err := s.install(in); err != nil {
		t.Fatal(err)
	}
	record, err := readRecord(filepath.Join(s.dir(), "install.json"))
	if err != nil || len(record.Images) != 1 || record.Images[0].Nanos != "0.1.56" ||
		!strings.HasSuffix(record.Images[0].ID, "2") {
		t.Errorf("record = %+v, %v; want only the second image", record.Images, err)
	}
	if !strings.Contains(s.file(filepath.Join(s.state, "count-image")), "2") ||
		strings.Contains(s.file(filepath.Join(s.state, "images")), "00000001") {
		t.Error("the image of the first kernel was not removed")
	}
}

// An upgrade with a new image of the core ends phase 2 at once, while the group replaces
// the instance with an instance refresh. The step waits for the refresh, and the check of
// the health passes only for the instance of the new launch template version.
func TestInstallWaitsForTheNewCoreOfAnUpgrade(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	if log := strings.Join(s.lines, "\n"); strings.Contains(log, "instance refresh") ||
		!strings.Contains(log, "of version 1 of the launch template") {
		t.Errorf("a first install waited for a refresh, or checked no version:\n%s", log)
	}
	s.lines = nil
	in := s.input()
	in.Nanos = "0.1.56"
	if _, err := s.install(in); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	wants := []string{"The group clanker-fixture-core replaces the instance of the core with " +
		"the instance refresh 0f1c7e00-0000-4000-8000-000000000001. The dashboard is away " +
		"while the one instance is replaced.",
		"the instance refresh is InProgress, 0% complete: Waiting for instances to warm up",
		"The instance refresh ended after 2m31s: the group replaced the instance of the core.",
		"The load balancer reports the core healthy: the instance i-0f1c7e0000000001, of " +
			"version 2 of the launch template, the version of the group."}
	at := 0
	for _, want := range wants {
		found := slices.IndexFunc(s.lines[at:], func(line string) bool {
			return strings.Contains(line, want)
		})
		if found < 0 {
			t.Fatalf("the log lacks %q after line %d:\n%s", want, at,
				strings.Join(s.lines, "\n"))
		}
		at += found + 1
	}
}

// An upgrade of an installation whose record predates the pruning: the image of its
// finished installation is the image before, for a rollback. After the health check the
// run removes the two older images of the environment with their snapshots, and keeps an
// image with the name of the environment and without its tag.
func TestAnUpgradeRemovesTheOlderImagesOfTheCore(t *testing.T) {
	s := newInstallStage(t)
	old := func(n int) recordedImage {
		return recordedImage{Image: Image{Name: fmt.Sprintf("clanker-fixture-v0-%d-0", n),
			ID: fmt.Sprintf("ami-0a1d%08d", n), SnapshotID: fmt.Sprintf("snap-0a1d%08d", n)},
			Release: fmt.Sprintf("v0.%d.0", n), Nanos: DefaultNanos}
	}
	images, snapshots := "", ""
	for n := 1; n <= 3; n++ {
		image := old(n)
		images += image.ID + " " + image.SnapshotID + " " + image.Name + " tagged\n"
		snapshots += image.SnapshotID + " " + image.Name + " tagged\n"
	}
	images += "ami-0b1d00000009 snap-0b1d00000009 clanker-fixture-team untagged\n"
	snapshots += "snap-0b1d00000009 clanker-fixture-team untagged\n"
	write(t, filepath.Join(s.state, "images"), images, 0o600)
	write(t, filepath.Join(s.state, "snapshots"), snapshots, 0o600)
	record := installRecord{Env: "fixture", Installed: true,
		Images: []recordedImage{old(1), old(2), old(3)}, Applied: phaseVars{
			RunnerDigest: "sha256:" + strings.Repeat("3", 64), CoreImage: old(3).ID}}
	record.Runner.Release, record.Runner.Digest = "v0.3.0", record.Applied.RunnerDigest
	if err := os.MkdirAll(s.dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeRecord(filepath.Join(s.dir(), "install.json"), record); err != nil {
		t.Fatal(err)
	}
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	saved, err := readRecord(filepath.Join(s.dir(), "install.json"))
	if err != nil || len(saved.CheckedImages) != 2 || saved.CheckedImages[1] != old(3).ID {
		t.Fatalf("checked images = %q, %v; want the new image and %s", saved.CheckedImages,
			err, old(3).ID)
	}
	held := s.file(filepath.Join(s.state, "images")) + s.file(filepath.Join(s.state,
		"snapshots"))
	for _, want := range []string{saved.CheckedImages[0], old(3).ID, old(3).SnapshotID,
		"ami-0b1d00000009", "snap-0b1d00000009"} {
		checkText(t, "the images and the snapshots of the account", held, want)
	}
	for n := 1; n <= 2; n++ {
		if strings.Contains(held, old(n).ID) || strings.Contains(held, old(n).SnapshotID) {
			t.Errorf("the image %s or its snapshot is left:\n%s", old(n).ID, held)
		}
		checkText(t, "the log", strings.Join(s.lines, "\n"), "Removed the image "+old(n).ID)
	}
	checkText(t, "the log", strings.Join(s.lines, "\n"), "Removed 2 older images of the "+
		"core of fixture with their snapshots; 0 failed.")
	if len(saved.Images) != 2 || saved.Images[0].ID != old(3).ID {
		t.Errorf("recorded images = %+v, want %s and the new image", saved.Images, old(3).ID)
	}
	// The record of an earlier version names the tag of the runner image that runs only in
	// its runner: phase 1 keeps that image, and phase 2 keeps the new one.
	checkText(t, "the apply of phase 1", s.plans()[0], "-var=runner_image_tag=v0.3.0 ")
	checkText(t, "the apply of phase 2", s.plans()[1], "-var=runner_image_tag="+
		saved.Runner.Release+" ")
}

// The stack of a new release can change the launch template of the core, such as its user
// data or its tags. Phase 1 of the upgrade keeps the group on the version of the launch
// template that it runs, so that only phase 2 replaces the core: once, with the new image
// and the new launch template together.
func TestAnUpgradeReplacesTheCoreOnce(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SRC_FIXTURE_TEMPLATE_CHANGE", "1")
	s.lines = nil
	in := s.input()
	in.Nanos = "0.1.56"
	if _, err := s.install(in); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	checkKeptTemplate(t, s.plans())
	refreshes := strings.TrimSpace(s.file(filepath.Join(s.state, "count-refresh")))
	if refreshes != "1" {
		t.Errorf("the upgrade replaced the core %s times, want once", refreshes)
	}
	checkText(t, "the step output", strings.Join(s.lines, "\n"), "Phase 1 keeps the core as "+
		"it runs: the group clanker-fixture-core stays on version 1 of the launch template.")
}

// A core that the load balancer does not report healthy, such as after a phase 2 that
// failed, is not kept: phase 1 returns the group to the image of the last phase 2 that
// passed, as it did before.
func TestPhaseOneDoesNotKeepACoreThatIsNotHealthy(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.state, "core-unhealthy"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.lines = nil
	in := s.input()
	in.Nanos = "0.1.56"
	if _, err := s.install(in); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	if applies := s.plans(); len(applies) != 4 ||
		strings.Contains(applies[2], "core_launch_template_version") {
		t.Errorf("phase 1 kept the version of a core that is not healthy: %q", applies)
	}
	checkText(t, "the step output", strings.Join(s.lines, "\n"), "The load balancer reports "+
		"no healthy core of version 1 of the launch template of the group "+
		"clanker-fixture-core, so phase 1 does not keep that version.")
}

// checkKeptTemplate checks the applies of an installation and an upgrade: phase 1 of the
// upgrade keeps version 1 of the group with the image that runs, and phase 2 gives the new
// image to the latest version.
func checkKeptTemplate(t *testing.T, applies []string) {
	t.Helper()
	if len(applies) != 4 {
		t.Fatalf("applies of the home stack = %q, want two for each run", applies)
	}
	image := func(apply string) string {
		_, after, _ := strings.Cut(apply, "-var=core_image_id=")
		return strings.Fields(after + " ")[0]
	}
	phaseOne, phaseTwo := applies[2], applies[3]
	if !strings.Contains(phaseOne, "-var=core_launch_template_version=1") ||
		strings.Contains(phaseTwo, "core_launch_template_version") ||
		image(phaseOne) == "" || image(phaseOne) == image(phaseTwo) {
		t.Errorf("phase 1 must keep version 1 of the group with the image that runs, and "+
			"phase 2 must give the new image to the latest version: %q", applies[2:])
	}
}

func TestInstallRefusesAZoneThatTheParentDoesNotDelegate(t *testing.T) {
	s := newInstallStage(t)
	in := s.input()
	in.ZoneID = "Z0F1C7E2"
	_, err := s.install(in)
	if err == nil || !strings.Contains(err.Error(), "other name servers") {
		t.Fatalf("err = %v, want the refusal of an orphaned zone", err)
	}
	if applies := s.calls("tofu"); len(applies) != 0 {
		t.Errorf("tofu ran: %q", applies)
	}
}

func TestInstallNeedsTheTagsThatTheOrganizationRequires(t *testing.T) {
	s := newInstallStage(t)
	in := s.input()
	in.Tags = map[string]string{"example:team": "platform-team"}
	_, err := s.install(in)
	if err == nil || !strings.Contains(err.Error(), "requires the tags example:owner") {
		t.Fatalf("err = %v, want the tag that the decoded message names", err)
	}
	log := strings.Join(s.lines, "\n")
	if !strings.Contains(log, "Why AWS denied access:\nAWS refused ec2:RunInstances (encoded "+
		"message, decoded by STS):") || !strings.Contains(log, "with conditions on "+
		"aws:RequestTag/example:owner") || strings.Contains(log, "AWS gave no authorization") {
		t.Errorf("the log lacks the decoded reason of the dry run, once:\n%s", log)
	}
}

// A value that the tag policy of the organization refuses stops the run before the home
// stack creates anything. Neither the error nor the log shows the value.
func TestInstallRefusesATagThatTheTagPolicyRefuses(t *testing.T) {
	s := newInstallStage(t)
	s.account.Update(func(a *awstest.Account) {
		a.TagPolicy = `{"tags":{"example:owner":{"tag_value":["*@example.org"],` +
			`"enforced_for":["kms:ALL_SUPPORTED"]}}}`
	})
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "the value of the tag example:owner") ||
		!strings.Contains(err.Error(), "*@example.org") ||
		!strings.Contains(err.Error(), "AWS refuses it on kms:ALL_SUPPORTED") {
		t.Fatalf("err = %v, want the refusal of the tag policy", err)
	}
	if applies := s.calls("tofu"); len(applies) != 0 {
		t.Errorf("tofu ran: %q", applies)
	}
	if text := err.Error() + strings.Join(s.lines, "\n"); strings.Contains(text,
		fixtureTagValue) {
		t.Errorf("the error or the log shows the value of the tag:\n%s", text)
	}
}

// A run in an account whose tag policy allows the tags says so, and goes on.
func TestInstallChecksTheTagsWithTheTagPolicy(t *testing.T) {
	s := newInstallStage(t)
	s.account.Update(func(a *awstest.Account) {
		a.TagPolicy = `{"tags":{"example:owner":{"tag_value":["*@example.com"],` +
			`"enforced_for":["kms:ALL_SUPPORTED"]}}}`
	})
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	log := strings.Join(s.lines, "\n")
	if !strings.Contains(log, "The tag policy of the organization allows the required tags.") {
		t.Errorf("the log does not say that the tag policy allows the tags:\n%s", log)
	}
}

// A step that AWS denied ends with the reason of the denial, which names the statement and
// the tags, and hides the values of the required tags.
func TestAFailedStepExplainsWhyAWSDeniedAccess(t *testing.T) {
	s := newInstallStage(t)
	s.denials.Change(func(d *denialtest.Server) {
		d.Details[denialtest.TagRoleID] = strings.Replace(d.Details[denialtest.TagRoleID],
			`"aws:RequestTag/clanker_ttl": "168"`,
			`"aws:RequestTag/example:owner": "`+fixtureTagValue+`"`, 1)
	})
	s.layers.denied = true
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "step 8 of 13") ||
		!strings.Contains(err.Error(), "Still creating") {
		t.Fatalf("err = %v, want the raw failure of the bootstrap", err)
	}
	log := strings.Join(s.lines, "\n")
	for _, want := range []string{"Why AWS denied access:",
		"AWS refused iam:TagRole (authorization " + denialtest.TagRoleID + " in us-east-1):",
		"  allowed: iam:CreateRole on ", "  explicit deny: iam:TagRole on ",
		"denied by statement TheTagOfTheEnvironmentStaysOnRoles of the identity-based policy " +
			"clanker-test-env-scope", "example:owner=(hidden)"} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %q:\n%s", want, log[max(0, len(log)-3000):])
		}
	}
	if strings.Index(log, "Why AWS denied access:") < strings.Index(log, "Still creating") {
		t.Error("the reason is not after the output of the step")
	}
	s.checkPrivate(err)
	if calls := s.denials.Recorded(); len(calls) == 0 || calls[len(calls)-1] !=
		"details "+denialtest.TagRoleID+" us-east-1" {
		t.Errorf("calls %q, want the details of the denial", calls)
	}
}

func TestInstallTakesTheValuesOfHomeTfvars(t *testing.T) {
	s := newInstallStage(t)
	first := s.input()
	first.T3Approvers = 2
	if _, err := s.install(first); err != nil {
		t.Fatal(err)
	}
	in := InstallInput{Env: "fixture", Profile: "fixture-operator", Source: s.repo,
		Tags: map[string]string{"example:owner": ""}}
	if _, err := s.install(in); err != nil {
		t.Fatalf("a run with the values of home.tfvars: %v", err)
	}
	vars, _, err := ReadHomeVars(filepath.Join(s.dir(), "home.tfvars"))
	if err != nil || vars.Tags["example:owner"] != fixtureTagValue || vars.Region != "us-west-2" ||
		vars.ModelKey != fixtureModelKey || vars.T3Approvers != 2 {
		t.Errorf("home.tfvars after the run = %+v, %v", vars, err)
	}
}

func TestInstallWritesOneT3ApproverWithoutAChoice(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(filepath.Join(s.dir(), "home.tfvars"))
	if err != nil || !strings.Contains(string(text), "\nt3_approvers = 1\n") {
		t.Errorf("home.tfvars = %s, %v; want t3_approvers = 1", text, err)
	}
}

func TestInstallWithBedrockChecksEachModelAndKeepsNoKey(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	in := s.input()
	in.ModelKey, in.ModelProvider = "", ProviderBedrock
	in.BedrockModels = map[string]string{"reviewer": "global.anthropic.claude-sonnet-5-5"}
	if _, err := s.install(in); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	vars, _, err := ReadHomeVars(filepath.Join(s.dir(), "home.tfvars"))
	want := map[string]string{"triage": "us.anthropic.claude-haiku-5-5",
		"explainer": "us.anthropic.claude-haiku-5-5", "author": "us.anthropic.claude-sonnet-5-5",
		"investigator": "us.anthropic.claude-sonnet-5-5",
		"reviewer":     "global.anthropic.claude-sonnet-5-5"}
	if err != nil || vars.ModelKey != "" || !maps.Equal(vars.BedrockModels, want) {
		t.Errorf("home.tfvars = key %q, models %v, %v", vars.ModelKey, vars.BedrockModels, err)
	}
	log := s.file(s.awsLog)
	for _, id := range []string{"global.anthropic.claude-sonnet-5-5",
		"us.anthropic.claude-haiku-5-5", "us.anthropic.claude-sonnet-5-5"} {
		for _, call := range []string{"bedrock GetInferenceProfile", "bedrock-runtime Converse"} {
			count := 0
			for _, made := range s.account.Calls(call) {
				if made.Params.Get("Id") == id || made.Params.Get("ModelId") == id {
					count++
				}
			}
			if count != 1 {
				t.Errorf("the installer called %s for %s %d times, want once: %s", call, id,
					count, log)
			}
		}
		if !slices.Contains(s.lines, "Amazon Bedrock in us-west-2 answered with "+id+
			": 3 tokens.") {
			t.Errorf("the log does not say that %s answered", id)
		}
	}
	if !slices.ContainsFunc(s.lines, func(line string) bool {
		return strings.Contains(line, "Bedrock bills each token to this account")
	}) {
		t.Error("the log does not say who bills the tokens")
	}
	s.checkPrivate(nil)
}

func TestInstallRefusesABedrockModelThatTheRegionDoesNotHave(t *testing.T) {
	s := newInstallStage(t)
	in := s.input()
	in.ModelKey, in.ModelProvider = "", ProviderBedrock
	in.BedrockModels = map[string]string{"author": "us.anthropic.claude-absent-1"}
	_, err := s.install(in)
	if err == nil || !strings.Contains(err.Error(), "step 2 of 13") ||
		!strings.Contains(err.Error(), "us.anthropic.claude-absent-1") ||
		!strings.Contains(err.Error(), "bedrock:GetInferenceProfile") {
		t.Fatalf("err = %v, want the profile at step 2", err)
	}
	if applies := s.calls("tofu stack"); len(applies) != 0 {
		t.Errorf("the home stack was planned or applied: %q", applies)
	}
	in.BedrockModels = map[string]string{"writer": "us.anthropic.claude-sonnet-5-5"}
	if _, err := s.install(in); err == nil || !strings.Contains(err.Error(), `no role "writer"`) {
		t.Errorf("err = %v, want the unknown role", err)
	}
}

// keycloakServer stands in for Keycloak behind the load balancer. It answers each status
// of the list in turn, then 200 with the discovery document.
func keycloakServer(t *testing.T, statuses ...int) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/realms/clanker/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if len(statuses) > 0 {
			w.WriteHeader(statuses[0])
			statuses = statuses[1:]
			return
		}
		fmt.Fprintf(w, `{"issuer":"http://%s/realms/clanker"}`, r.Host)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestInstallFailsWhenThisMachineCannotReachTheDashboard(t *testing.T) {
	s := newInstallStage(t)
	t.Setenv("SRC_FIXTURE_IDP_URL", keycloakServer(t).URL)
	s.healthz.Close()
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "reports the core healthy, but this "+
		"machine cannot reach") || !strings.Contains(err.Error(), "--access-cidr") ||
		strings.Contains(err.Error(), "Tailscale") {
		t.Fatalf("err = %v, want the check from this machine to fail", err)
	}
	record, readErr := readRecord(filepath.Join(s.dir(), "install.json"))
	if readErr != nil || record.Installed {
		t.Errorf("the record says installed: %+v, %v", record, readErr)
	}
}

func TestInstallInASharedNetworkNeedsNoRouter(t *testing.T) {
	s := newInstallStage(t)
	t.Setenv("SRC_FIXTURE_SHARED", "1")
	in := s.input()
	in.RouterGroup, in.AccessCIDRs = "", []string{"192.168.40.0/24"}
	installer := s.installer()
	installer.Dial, _ = fakeDial(map[string]error{"192.0.2.10:443": timedOut()})
	if _, err := installer.Install(context.Background(), in, s.report()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	vars := s.file(filepath.Join(s.dir(), "home.tfvars"))
	if strings.Contains(vars, "router_security_group_id") ||
		!strings.Contains(vars, `access_cidrs = ["192.168.40.0/24"]`) {
		t.Fatalf("home.tfvars = %s", vars)
	}
	log := strings.Join(s.lines, "\n")
	for _, want := range []string{"It admits the access ranges 192.168.40.0/24 too.",
		"The test from this machine to the network: " + unreachableText,
		"192.0.2.10:443 (an interface endpoint): no answer",
		"A dry run of a launch of the core with these tags is allowed."} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %q", want)
		}
	}
	for _, call := range strings.Split(s.file(s.awsLog), "\n") {
		if strings.HasPrefix(call, "ec2 run-instances") && strings.Contains(call, "--subnet-id") {
			t.Errorf("a dry run in the shared network without a group of this account: %s", call)
		}
	}
}

func TestInstallStopsAfterPhaseOneWhenThisMachineCannotReachKeycloak(t *testing.T) {
	s := newInstallStage(t)
	closed := keycloakServer(t)
	closed.Close()
	t.Setenv("SRC_FIXTURE_IDP_URL", closed.URL)
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "step 4 of 13 (Reach Keycloak through "+
		"the load balancer)") || !strings.Contains(err.Error(), "cannot reach the load "+
		"balancer at 127.0.0.1 (127.0.0.1)") || !strings.Contains(err.Error(), "--access-cidr") {
		t.Fatalf("err = %v, want the check of Keycloak to stop the run", err)
	}
	if builds := append(s.calls("docker build "), s.calls("make bundle")...); len(builds) != 0 ||
		len(s.layers.boots) != 0 {
		t.Fatalf("the run went on after the check: builds %q, bootstraps %d", builds,
			len(s.layers.boots))
	}
	record, readErr := readRecord(filepath.Join(s.dir(), "install.json"))
	if readErr != nil || record.Outputs.OIDCIssuer != closed.URL+"/realms/clanker" {
		t.Fatalf("the record lost the outputs of phase 1: %+v, %v", record, readErr)
	}
	t.Setenv("SRC_FIXTURE_IDP_URL", keycloakServer(t, http.StatusServiceUnavailable).URL)
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("the run after a path was made: %v", err)
	}
	if !slices.ContainsFunc(s.lines, func(line string) bool {
		return strings.HasPrefix(line, "This machine reached Keycloak through the load balancer")
	}) {
		t.Error("the log does not say that this machine reached Keycloak")
	}
	if phases := s.plans(); len(phases) != 3 || strings.Contains(phases[1], "-var=") {
		t.Errorf("applies = %q, want phase 1, phase 1 again and phase 2", phases)
	}
}

func TestUninstallRemovesEverythingInTheOrderOfTheTeardown(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	if err := s.uninstall(); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	if !slices.Equal(s.steps, RemoveSteps) {
		t.Errorf("steps = %q", s.steps)
	}
	if !slices.Equal(s.layers.atDestroy, []string{"core-stopped", "tasks-stopped",
		"home-applied"}) {
		t.Errorf("at the destroy of the layers the stand-ins had %q, want the core and the "+
			"tasks stopped and the home stack there", s.layers.atDestroy)
	}
	destroy := s.layers.destroys[0]
	if destroy.Variables["image_registry"] == "" ||
		destroy.Variables["required_tags"] != `{"example:owner":"`+fixtureTagValue+`"}` ||
		destroy.Variables["operator_principal_arn"] != "arn:aws:iam::111122223333:role/Operator" ||
		destroy.Variables["existing_private_subnet_ids"] != `["subnet-0a","subnet-0b"]` {
		t.Errorf("the destroy of the layers got %v", destroy.Variables)
	}
	for _, name := range []string{"images", "snapshots", "taskdefs"} {
		if left := strings.TrimSpace(s.file(filepath.Join(s.state, name))); left != "" {
			t.Errorf("%s left: %s", name, left)
		}
	}
	record, err := readRecord(filepath.Join(s.dir(), "install.json"))
	if err != nil || record.Installed || len(record.Images) > 0 || record.Outputs.CoreRole != "" {
		t.Errorf("record after the removal = %+v, %v", record, err)
	}
	// The stand-in of tofu refuses to destroy a database with deletion protection, so the
	// removal turned it off before the destroy.
	if len(s.account.DBSnapshots) != 1 || s.account.DBSnapshots[0].ID != record.FinalSnapshot ||
		!strings.HasPrefix(record.FinalSnapshot, "clanker-fixture-core-final-") ||
		!s.account.Called("rds ModifyDBInstance") {
		t.Errorf("snapshots %+v, record %q: want the final snapshot in the record",
			s.account.DBSnapshots, record.FinalSnapshot)
	}
	if !slices.ContainsFunc(s.lines, func(line string) bool {
		return strings.Contains(line, "The final snapshot "+record.FinalSnapshot+" stays.")
	}) {
		t.Errorf("the removal does not name the final snapshot that it keeps")
	}
	s.checkPrivate(nil)
}

// Without a final snapshot, the removal deletes the database with its backups. A new
// installation no longer names the final snapshot of a removal before it.
func TestARemovalWithoutAFinalSnapshotKeepsNothing(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	in := InstallInput{Env: "fixture", Profile: "fixture-operator", NoFinalSnapshot: true}
	if err := s.installer().Uninstall(context.Background(), in, s.report()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	record, err := readRecord(filepath.Join(s.dir(), "install.json"))
	if err != nil || record.FinalSnapshot != "" || len(s.account.DBSnapshots) != 0 {
		t.Errorf("record %+v, snapshots %+v, %v: want no final snapshot", record,
			s.account.DBSnapshots, err)
	}
}

func TestASecondRemovalPassesWhenTheFirstDestroyedTheLayers(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	if err := s.uninstall(); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	// A record that still names the role of the core, as after a run that stopped at its
	// last step.
	record, err := readRecord(filepath.Join(s.dir(), "install.json"))
	if err != nil {
		t.Fatal(err)
	}
	record.Outputs.CoreRole = "arn:aws:iam::111122223333:role/clanker-fixture-core"
	if err := writeRecord(filepath.Join(s.dir(), "install.json"), record); err != nil {
		t.Fatal(err)
	}
	s.lines = nil
	if err := s.uninstall(); err != nil {
		t.Fatalf("the second removal: %v\n%s", err, strings.Join(s.lines, "\n"))
	}
	if len(s.layers.destroys) != 1 {
		t.Errorf("the layers were destroyed %d times, want once", len(s.layers.destroys))
	}
	if !slices.ContainsFunc(s.lines, func(line string) bool {
		return strings.Contains(line, "No layer exists: the state bucket "+
			"clanker-fixture-state-")
	}) {
		t.Errorf("the second removal did not say that no layer exists:\n%s",
			strings.Join(s.lines, "\n"))
	}
}

func TestUninstallReportsWhatIsLeft(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	// Without its state the home stack is not destroyed, and its resources stay.
	if err := os.Remove(filepath.Join(s.dir(), "home.tfstate")); err != nil {
		t.Fatal(err)
	}
	err := s.uninstall()
	if err == nil || !strings.Contains(err.Error(), "step 10 of 10") ||
		!strings.Contains(err.Error(), "parts are left: IAM policies: clanker-fixture-boundary") {
		t.Fatalf("err = %v, want the check of step 10 to find what is left", err)
	}
	if slices.ContainsFunc(s.lines, func(line string) bool {
		return strings.Contains(line, "is removed")
	}) {
		t.Error("the removal reported success")
	}
	if !slices.Contains(s.lines, "Left: tagged: arn:aws:rds:us-west-2:111122223333:db:clanker") {
		t.Errorf("the removal did not print each part that is left:\n%s",
			strings.Join(s.lines, "\n"))
	}
}

// The removal deletes the images and the snapshots with the tag of the environment. An
// image with its name and without its tag can be of another team, so the removal leaves it,
// and its proof names the image and its snapshot.
func TestUninstallNamesAnImageAndASnapshotThatAreLeft(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	images := s.file(filepath.Join(s.state, "images"))
	snapshots := s.file(filepath.Join(s.state, "snapshots"))
	write(t, filepath.Join(s.state, "images"), images+
		"ami-0b1d00000009 snap-0b1d00000009 clanker-fixture-v0-0-9 untagged\n", 0o600)
	write(t, filepath.Join(s.state, "snapshots"), snapshots+
		"snap-0b1d00000009 clanker-fixture-v0-0-9 untagged\n", 0o600)
	err := s.uninstall()
	if err == nil || !strings.Contains(err.Error(), "step 10 of 10") {
		t.Fatalf("err = %v, want the check of step 10 to find what is left", err)
	}
	for _, want := range []string{"Left: machine images by name: ami-0b1d00000009",
		"Left: snapshots by name: snap-0b1d00000009"} {
		if !slices.Contains(s.lines, want) {
			t.Errorf("the proof did not print %q:\n%s", want, strings.Join(s.lines, "\n"))
		}
	}
	held := s.file(filepath.Join(s.state, "images"))
	if strings.TrimSpace(held) != "ami-0b1d00000009 snap-0b1d00000009 clanker-fixture-v0-0-9 "+
		"untagged" {
		t.Errorf("images left = %q, want only the image without the tag", held)
	}
}

func TestUninstallWithoutAnInstallationRefuses(t *testing.T) {
	s := newInstallStage(t)
	if err := s.uninstall(); err == nil || !strings.Contains(err.Error(), "home.tfvars") {
		t.Fatalf("err = %v, want the missing inputs", err)
	}
}
