package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	crm "google.golang.org/api/cloudresourcemanager/v3"
	"google.golang.org/api/iam/v1"
	run "google.golang.org/api/run/v2"

	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

// fakeGCPLayers stands in for the layers of cmd/clanker on the project of the stage: the
// bootstrap makes the buckets of 00-bootstrap, and the destroy removes them but the buckets
// of left. It records each call, and errs fails the call of its name.
type fakeGCPLayers struct {
	project  *gcptest.Project
	calls    []string
	requests []GCPLayerRequest
	errs     map[string]error
	left     []string
	// before runs at the start of each call, with its name.
	before func(call string)
}

func (f *fakeGCPLayers) call(name string, request GCPLayerRequest) error {
	f.calls = append(f.calls, name)
	f.requests = append(f.requests, request)
	if f.before != nil {
		f.before(name)
	}
	fmt.Fprintf(request.Log, "The layers of %s: %s.\n", request.Env, name)
	return f.errs[name]
}

func (f *fakeGCPLayers) Bootstrap(_ context.Context, request GCPLayerRequest) error {
	if err := f.call("bootstrap", request); err != nil {
		return err
	}
	f.project.Update(func(p *gcptest.Project) {
		for _, bucket := range gcpBootstrapBuckets(request.Project, request.Env) {
			if !slices.Contains(p.Buckets, bucket) {
				p.Buckets = append(p.Buckets, bucket)
			}
		}
	})
	return nil
}

func (f *fakeGCPLayers) Check(_ context.Context, request GCPLayerRequest) error {
	return f.call("check", request)
}

func (f *fakeGCPLayers) Destroy(_ context.Context, request GCPLayerRequest) error {
	if err := f.call("destroy", request); err != nil {
		return err
	}
	f.project.Update(func(p *gcptest.Project) {
		p.Buckets = slices.DeleteFunc(p.Buckets, func(bucket string) bool {
			return slices.Contains(gcpBootstrapBuckets(request.Project, request.Env), bucket) &&
				!slices.Contains(f.left, bucket)
		})
	})
	return nil
}

// The installation applies 00-bootstrap after the image of the core and before phase 2,
// with the sign-in, the OpenTofu and the deny guard of the run, so that the core reads
// CLANKER_GCP_BOOTSTRAP at its first start.
func TestTheGCPInstallerAppliesTheBootstrapBeforeThePhaseTwo(t *testing.T) {
	s := newGCPStage(t)
	phaseTwoBefore := true
	s.layers.before = func(string) {
		phaseTwoBefore = slices.Contains(s.steps, "Start the core (phase 2)")
	}
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	if !slices.Equal(s.layers.calls, []string{"bootstrap"}) || phaseTwoBefore {
		t.Fatalf("calls %v, phase 2 before the bootstrap: %t", s.layers.calls, phaseTwoBefore)
	}
	checkBootstrapRequest(t, s, s.layers.requests[0])
	if !strings.Contains(s.log(), "== Step 10 of 14: Apply layer 00-bootstrap\n"+
		"The layers of test: bootstrap.") {
		t.Errorf("the log lacks the step:\n%s", s.log())
	}
	if !slices.Contains(s.project.Buckets, "fixture-project-test-state") {
		t.Errorf("buckets = %v", s.project.Buckets)
	}
}

// checkBootstrapRequest checks that the bootstrap got the environment, the sign-in, the
// OpenTofu and the layer directory of the run, with the deny guard.
func checkBootstrapRequest(t *testing.T, s *gcpStage, request GCPLayerRequest) {
	t.Helper()
	got := []string{request.Env, request.Project, request.Region, request.APIs, request.DataDir}
	want := []string{"test", "fixture-project", "us-central1", s.project.URL(),
		filepath.Join(s.installer.Root, "test", "layers")}
	if !slices.Equal(got, want) || request.WithoutDenyGuard || request.Tofu.Path == "" {
		t.Errorf("request = %+v", request)
	}
	if token, err := request.Tokens.Token(); err != nil || token.AccessToken != "fixture-token" {
		t.Errorf("the bootstrap has the token %v, %v", token, err)
	}
}

// A second run applies the layer again: with its state in the bucket, it changes nothing,
// and a failure of it stops the run before phase 2, which the next run continues.
func TestASecondGCPInstallationAppliesTheBootstrapAgainAndStopsAtItsFailure(t *testing.T) {
	s := newGCPStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	s.layers.errs = map[string]error{"bootstrap": errors.New("the plan of 00-bootstrap failed")}
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "step 10 of 14 (Apply layer 00-bootstrap) "+
		"failed: the plan of 00-bootstrap failed. Run it again") {
		t.Fatalf("err = %v", err)
	}
	if slices.Contains(s.steps, "Start the core (phase 2)") {
		t.Errorf("phase 2 ran after the failed bootstrap: %v", s.steps)
	}
	s.layers.errs = nil
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	if !slices.Equal(s.layers.calls, []string{"bootstrap", "bootstrap", "bootstrap"}) {
		t.Errorf("calls = %v", s.layers.calls)
	}
}

// The choice to run without the deny guard goes to 00-bootstrap.
func TestTheGCPBootstrapRunsWithoutTheDenyGuardAsTheRecordSays(t *testing.T) {
	s := newGCPStage(t)
	in := s.input()
	in.WithoutDenyGuard = true
	if _, err := s.install(in); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	if len(s.layers.requests) != 1 || !s.layers.requests[0].WithoutDenyGuard {
		t.Errorf("requests = %+v", s.layers.requests)
	}
}

// A sign-in that lacks a permission of the installation stops the run in its check of the
// inputs, before the home stack is planned.
func TestTheGCPInstallerChecksThePermissionsBeforeItChangesAnything(t *testing.T) {
	s := newGCPStage(t)
	s.project.Survey.Lacking = []string{"iam.roles.create", "run.executions.cancel"}
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "step 2 of 14 (Check the inputs) failed: "+
		"the sign-in lacks 1 permissions on the project fixture-project that the run needs: "+
		"iam.roles.create.") {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(s.state, "calls")); statErr == nil &&
		strings.Contains(s.calls(), "apply") {
		t.Errorf("the run applied:\n%s", s.calls())
	}
	if len(s.layers.calls) != 0 {
		t.Errorf("layer calls = %v", s.layers.calls)
	}
}

// bucketPermissions are the permissions of a bucket that Google answered No for on the
// project to an owner of the project, who gets them from the policy of each bucket.
var bucketPermissions = []string{"storage.buckets.get", "storage.buckets.setIamPolicy",
	"storage.objects.create", "storage.objects.delete"}

// The first installation, which has no state bucket yet, does not test the permissions of a
// bucket and says why. The next one tests them on the state bucket, and stops in its check
// of the inputs when the person lacks one there.
func TestTheGCPInstallerTestsTheBucketPermissionsOnTheStateBucket(t *testing.T) {
	s := newGCPStage(t)
	s.project.Survey.Lacking = slices.Clone(bucketPermissions)
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	if !strings.Contains(s.log(), "Not tested: storage.buckets.get, "+
		"storage.buckets.setIamPolicy, storage.objects.create. The state bucket "+
		"fixture-project-test-state does not exist yet. An owner or an editor of the project "+
		"gets them") {
		t.Errorf("the log does not say why:\n%s", s.log())
	}
	s.project.Survey.BucketLacking = []string{"storage.objects.create"}
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "step 2 of 14 (Check the inputs) failed: "+
		"the sign-in lacks 1 permissions on the project fixture-project that the run needs: "+
		"storage.objects.create.") {
		t.Fatalf("err = %v", err)
	}
	if !slices.Equal(s.layers.calls, []string{"bootstrap"}) {
		t.Errorf("layer calls = %v", s.layers.calls)
	}
}

// The removal tests the permissions of a bucket on the state bucket of its environment.
func TestTheGCPRemovalTestsTheBucketPermissionsOnTheStateBucket(t *testing.T) {
	s := installed(t)
	s.project.Survey.BucketLacking = []string{"storage.objects.delete"}
	err := s.uninstall(GCPInstallInput{Env: "test"})
	if err == nil || !strings.Contains(err.Error(), "step 1 of 10 (Check this machine and the "+
		"Google Cloud sign-in) failed: the sign-in lacks 1 permissions on the project "+
		"fixture-project that the run needs: storage.objects.delete.") {
		t.Fatalf("err = %v", err)
	}
	if calls := s.project.Calls("compute.instanceGroupManagers.resize"); len(calls) != 0 {
		t.Errorf("the core was stopped: %+v", calls)
	}
}

// runningExecution is an execution of a runner job of the stage that has not ended.
func runningExecution(job, id string) *run.GoogleCloudRunV2Execution {
	return &run.GoogleCloudRunV2Execution{Name: "projects/fixture-project/locations/" +
		"us-central1/jobs/" + job + "/executions/" + id}
}

// The removal stops the core, cancels the runner executions that run, destroys the layers,
// and only then destroys the home.
func TestTheGCPRemovalStopsTheCoreAndTheRunnersBeforeItDestroysTheLayers(t *testing.T) {
	s := installed(t)
	job := "clanker-test-core-planner"
	s.project.Jobs = []string{job, "other-job"}
	ended := runningExecution(job, "done")
	ended.CompletionTime = "2026-12-04T09:00:00Z"
	other := runningExecution("other-job", "x")
	s.project.Executions = map[string][]*run.GoogleCloudRunV2Execution{
		job: {runningExecution(job, "live"), ended}, "other-job": {other}}
	var vms int
	var homeDestroyed bool
	s.layers.before = func(call string) {
		if call != "destroy" {
			return
		}
		vms = len(s.project.ManagedInstances["clanker-test-core"][0])
		homeDestroyed = strings.Contains(s.calls(), "-destroy")
		// The destroy of the home removes the jobs; the tofu stand-in does not.
		s.project.Jobs = []string{"other-job"}
	}
	if err := s.uninstall(GCPInstallInput{Env: "test"}); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	if !slices.Equal(s.layers.calls, []string{"bootstrap", "check", "destroy"}) ||
		vms != 0 || homeDestroyed {
		t.Fatalf("calls %v; at the destroy of the layers the core had %d VMs, the home "+
			"was destroyed: %t", s.layers.calls, vms, homeDestroyed)
	}
	checkStopCalls(t, s, job, other)
}

// checkStopCalls checks that the removal resized the group of the core once and cancelled
// only the execution of the home that ran, and logged both.
func checkStopCalls(t *testing.T, s *gcpStage, job string, other *run.GoogleCloudRunV2Execution) {
	t.Helper()
	resizes := s.project.Calls("compute.instanceGroupManagers.resize")
	if len(resizes) != 1 || !strings.Contains(resizes[0].Path,
		"/zones/us-central1-a/instanceGroupManagers/clanker-test-core/resize?") {
		t.Errorf("resizes = %+v", resizes)
	}
	cancels := s.project.Calls("run.executions.cancel")
	if len(cancels) != 1 || !strings.Contains(cancels[0].Path, "/jobs/"+job+
		"/executions/live:cancel") || other.CompletionTime != "" {
		t.Errorf("cancels = %+v", cancels)
	}
	for _, line := range []string{"The core is stopped: the group clanker-test-core has no VM.",
		"Cancelled the runner execution live.",
		"No runner execution runs: 1 jobs, 1 executions cancelled.",
		"The layers of test: destroy."} {
		if !strings.Contains(s.log(), line) {
			t.Errorf("the log lacks %q:\n%s", line, s.log())
		}
	}
}

// What the destroy of the layers refuses, such as a cluster with resources, stops the
// removal in its first step, before the core stops.
func TestTheGCPRemovalStopsAtTheRefusalOfTheLayersBeforeTheCoreStops(t *testing.T) {
	s := installed(t)
	s.layers.errs = map[string]error{"check": errors.New("layer 20-cluster of test has 4 " +
		"resources: the removal does not run the steps in a GKE cluster yet. Nothing was " +
		"destroyed")}
	err := s.uninstall(GCPInstallInput{Env: "test"})
	if err == nil || !strings.Contains(err.Error(), "step 1 of 10 (Check this machine and the "+
		"Google Cloud sign-in) failed: layer 20-cluster of test has 4 resources") {
		t.Fatalf("err = %v", err)
	}
	if calls := s.project.Calls("compute.instanceGroupManagers.resize"); len(calls) != 0 {
		t.Errorf("the core was stopped: %+v", calls)
	}
	if slices.Contains(s.layers.calls, "destroy") || strings.Contains(s.calls(), "-destroy") {
		t.Errorf("something was destroyed: %v\n%s", s.layers.calls, s.calls())
	}
}

// A sign-in that lacks a permission of the removal stops it in its first step, before the
// core stops; a permission that only the installation needs does not.
func TestTheGCPRemovalChecksThePermissionsBeforeTheCoreStops(t *testing.T) {
	s := installed(t)
	s.project.Survey.Lacking = []string{"iam.roles.create", "run.executions.cancel"}
	err := s.uninstall(GCPInstallInput{Env: "test"})
	if err == nil || !strings.Contains(err.Error(), "step 1 of 10 (Check this machine and the "+
		"Google Cloud sign-in) failed: the sign-in lacks 1 permissions on the project "+
		"fixture-project that the run needs: run.executions.cancel.") {
		t.Fatalf("err = %v", err)
	}
	if calls := s.project.Calls("compute.instanceGroupManagers.resize"); len(calls) != 0 {
		t.Errorf("the core was stopped: %+v", calls)
	}
}

// Without the state bucket and the local state of 00-bootstrap no layer exists: the removal
// neither checks nor destroys a layer.
func TestTheGCPRemovalWithoutAStateBucketDestroysNoLayer(t *testing.T) {
	s := installed(t)
	s.project.Buckets = nil
	if err := s.uninstall(GCPInstallInput{Env: "test"}); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	if !slices.Equal(s.layers.calls, []string{"bootstrap"}) {
		t.Errorf("calls = %v", s.layers.calls)
	}
	if !strings.Contains(s.log(), "No layer exists: the state bucket fixture-project-test-state "+
		"does not exist") {
		t.Errorf("the log lacks the reason:\n%s", s.log())
	}
}

// The local state of 00-bootstrap, from a bootstrap that stopped before the move into the
// bucket, is a layer to destroy.
func TestTheGCPRemovalDestroysTheLayersOfALocalBootstrapState(t *testing.T) {
	s := installed(t)
	s.project.Buckets = nil
	local := filepath.Join(s.installer.Root, "test", "layers", "state", "test",
		"00-bootstrap.tfstate")
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.uninstall(GCPInstallInput{Env: "test"}); err != nil {
		t.Fatalf("%v\n%s", err, s.log())
	}
	if !slices.Equal(s.layers.calls, []string{"bootstrap", "check", "destroy"}) {
		t.Errorf("calls = %v", s.layers.calls)
	}
}

// A group of the core that keeps its VM after the resize stops the removal before the
// runners and the layers.
func TestTheGCPRemovalWaitsForTheCoreToStop(t *testing.T) {
	s := installed(t)
	s.project.KeepVMs = []string{"clanker-test-core"}
	err := s.uninstall(GCPInstallInput{Env: "test"})
	if err == nil || !strings.Contains(err.Error(), "step 2 of 10 (Stop the control plane) "+
		"failed: the group clanker-test-core of the core still has 1 VMs") {
		t.Fatalf("err = %v", err)
	}
	if slices.Contains(s.layers.calls, "destroy") || strings.Contains(s.calls(), "-destroy") {
		t.Errorf("something was destroyed: %v\n%s", s.layers.calls, s.calls())
	}
}

// A runner execution that does not end after its cancel stops the removal before the layers.
func TestTheGCPRemovalWaitsForTheRunnersToEnd(t *testing.T) {
	s := installed(t)
	job := "clanker-test-core-planner"
	s.project.Jobs = []string{job}
	s.project.Executions = map[string][]*run.GoogleCloudRunV2Execution{
		job: {runningExecution(job, "live")}}
	s.project.Fail("run.executions.cancel", gcptest.Error{Status: 404, Reason: "notFound",
		Message: "gone"})
	err := s.uninstall(GCPInstallInput{Env: "test"})
	if err == nil || !strings.Contains(err.Error(), "step 3 of 10 (Stop the runner jobs) "+
		"failed: 1 runner executions still run") {
		t.Fatalf("err = %v", err)
	}
	if slices.Contains(s.layers.calls, "destroy") {
		t.Errorf("the layers were destroyed: %v", s.layers.calls)
	}
}

// The proof names a bucket of 00-bootstrap, an agent account and its member of the project
// policy that are left.
func TestTheGCPRemovalProvesThatNothingOfTheBootstrapIsLeft(t *testing.T) {
	s := installed(t)
	s.layers.left = []string{"fixture-project-test-evidence"}
	planner := "clanker-test-planner@fixture-project.iam.gserviceaccount.com"
	s.project.Audit.Accounts[planner] = &iam.ServiceAccount{Email: planner}
	s.project.Audit.Accounts["clanker-test-planner-x@fixture-project.iam.gserviceaccount.com"] =
		&iam.ServiceAccount{Email: "clanker-test-planner-x@fixture-project.iam.gserviceaccount.com"}
	s.project.Audit.Policy.Bindings = []*crm.Binding{{Role: "roles/viewer",
		Members: []string{"deleted:serviceAccount:" + planner + "?uid=1",
			"serviceAccount:clanker-test-2-planner@fixture-project.iam.gserviceaccount.com"}}}
	err := s.uninstall(GCPInstallInput{Env: "test"})
	if err == nil {
		t.Fatalf("the proof passed\n%s", s.log())
	}
	for _, want := range []string{"buckets of 00-bootstrap fixture-project-test-evidence",
		"service accounts " + planner,
		"members of the IAM policy of the project roles/viewer deleted:serviceAccount:" +
			planner} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error lacks %q: %v", want, err)
		}
	}
	for _, other := range []string{"clanker-test-planner-x", "clanker-test-2-planner"} {
		if strings.Contains(err.Error(), other) {
			t.Errorf("the error names %s of another owner: %v", other, err)
		}
	}
}
