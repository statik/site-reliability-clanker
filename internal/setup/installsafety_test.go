package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

func TestInstallShowsEachPlanBeforeItAppliesIt(t *testing.T) {
	s := newInstallStage(t)
	summaries := []PlanSummary{}
	report := s.report()
	report.Plan = func(summary PlanSummary) { summaries = append(summaries, summary) }
	if _, err := s.installer().Install(context.Background(), s.input(), report); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	want := []PlanSummary{{Title: "phase 1", Add: 1}, {Title: "phase 2", Add: 1}}
	if !slices.Equal(summaries, want) {
		t.Errorf("summaries = %+v, want %+v", summaries, want)
	}
	shown := slices.Index(s.lines, "The plan of the home stack (phase 1): 1 to add, 0 to "+
		"change, 0 to destroy.")
	applied := slices.IndexFunc(s.lines, func(line string) bool {
		return strings.HasPrefix(line, "$ tofu apply -no-color -input=false "+
			filepath.Join(s.dir(), "home.tfplan"))
	})
	if shown < 0 || applied < shown {
		t.Errorf("the summary of phase 1 is at line %d and its apply at %d:\n%s", shown,
			applied, strings.Join(s.lines, "\n"))
	}
	if _, err := os.Stat(filepath.Join(s.dir(), "home.tfplan")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the plan file stayed after the apply: %v", err)
	}
}

func TestInstallRefusesAPlanThatChangesAResourceOfAnotherOwner(t *testing.T) {
	s := newInstallStage(t)
	t.Setenv("SRC_FIXTURE_FOREIGN", "aws_security_group.shared")
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "step 3 of 13") ||
		!strings.Contains(err.Error(), "it would update aws_security_group.shared "+
			"(sg-0f1c7e99), which does not carry the tag clanker_env") {
		t.Fatalf("err = %v, want the refusal of the plan of phase 1", err)
	}
	if applies := s.calls("tofu stack apply"); len(applies) != 0 {
		t.Errorf("a refused plan was applied: %q", applies)
	}
	if !slices.Contains(s.lines, "The plan of the home stack (phase 1): 1 to add, 1 to "+
		"change, 0 to destroy.") {
		t.Errorf("the summary of the refused plan is not in the log:\n%s",
			strings.Join(s.lines, "\n"))
	}
}

func TestUninstallRefusesToDestroyAResourceOfAnotherOwner(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SRC_FIXTURE_FOREIGN", "aws_security_group.shared")
	err := s.uninstall()
	if err == nil || !strings.Contains(err.Error(), "step 7 of 10") ||
		!strings.Contains(err.Error(), "the plan of the home stack (removal)") ||
		!strings.Contains(err.Error(), "aws_security_group.shared (sg-0f1c7e99)") {
		t.Fatalf("err = %v, want the refusal of the removal", err)
	}
	if _, err := os.Stat(filepath.Join(s.state, "home-applied")); err != nil {
		t.Errorf("the home stack was destroyed after the refusal: %v", err)
	}
	os.Unsetenv("SRC_FIXTURE_FOREIGN")
	if err := s.uninstall(); err != nil {
		t.Fatalf("the removal after the refusal: %v\n%s", err, strings.Join(s.lines, "\n"))
	}
}

// The removal needs the private API server of the cluster (#398). A machine that does not
// reach it stops in the first step, before the core stops.
func TestUninstallStopsBeforeTheCoreWhenThisMachineDoesNotReachTheAPIServer(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	s.account.EKSEndpoints = []awstest.EKSEndpoint{{Name: "clanker-fixture",
		Endpoint: "https://" + testAPIServer, VPC: awstest.FixtureVPC}}
	withResolver(t, map[string][]string{testAPIServer: {"10.9.0.5"}})
	dial, dialed := fakeDial(map[string]error{"10.9.0.5:443": timedOut()})
	installer := s.installer()
	installer.Dial = dial
	err := installer.Uninstall(context.Background(), InstallInput{Env: "fixture",
		Profile: "fixture-operator"}, s.report())
	if err == nil || !strings.Contains(err.Error(), "step 1 of 10") ||
		!strings.Contains(err.Error(), "cannot reach the private API server of the EKS "+
			"cluster clanker-fixture") {
		t.Fatalf("err = %v, want the stop of step 1", err)
	}
	if !slices.Equal(*dialed, []string{"tcp 10.9.0.5:443"}) {
		t.Errorf("dialed = %v", *dialed)
	}
	if s.account.Called("autoscaling UpdateAutoScalingGroup") {
		t.Error("the removal stopped the core before it stopped")
	}
}

// An installation reports the path to the private endpoint while the public endpoint is
// still on, and goes on when this machine does not reach it.
func TestInstallReportsThePathToThePrivateEndpointAndGoesOn(t *testing.T) {
	s := newInstallStage(t)
	s.account.EKSEndpoints = []awstest.EKSEndpoint{{Name: "clanker-fixture",
		Endpoint: "https://" + testAPIServer, VPC: awstest.FixtureVPC, Public: true}}
	// The fixture sets the interfaces of the network on each call.
	arrange := s.account.OnCall
	s.account.OnCall = func(call awstest.Call) error {
		err := arrange(call)
		s.account.Interfaces = append(s.account.Interfaces, awstest.Interface{
			Region: "us-west-2", VPC: awstest.FixtureVPC, IP: "10.9.0.6", Type: "interface",
			Status: "in-use", Description: "Amazon EKS clanker-fixture"})
		return err
	}
	dial, _ := fakeDial(map[string]error{"10.9.0.6:443": timedOut()})
	installer := s.installer()
	installer.Dial = dial
	if _, err := installer.Install(context.Background(), s.input(), s.report()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	want := "The test from this machine to the API server of the cluster: this machine does " +
		"not reach the private endpoint of the API server of clanker-fixture. The removal " +
		"uses the public endpoint for now; once it is off, the removal needs this path. The " +
		"platform update that turns it off also admits the access ranges and the groups of " +
		"the core, the runners and the router, so a path through one of them answers only " +
		"after that update."
	if !slices.Contains(s.lines, want) {
		t.Errorf("the log lacks %q:\n%s", want, strings.Join(s.lines, "\n"))
	}
}

func TestInstallRefusesASubnetWithoutRoomAndChecksAgainOnTheNextRun(t *testing.T) {
	s := newInstallStage(t)
	t.Setenv("SRC_FIXTURE_SMALL_SUBNET", "subnet-0b")
	_, err := s.install(s.input())
	if err == nil || !strings.Contains(err.Error(), "step 2 of 13") ||
		!strings.Contains(err.Error(), "the subnet subnet-0b has 10 free addresses, and "+
			"each chosen subnet needs 16") {
		t.Fatalf("err = %v, want the refusal of the small subnet", err)
	}
	if calls := s.calls("tofu"); len(calls) != 0 {
		t.Errorf("tofu ran: %q", calls)
	}
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("the run after the subnet has room: %v", err)
	}
	for _, want := range []string{"Free addresses: subnet-0a 200, subnet-0b 180. Each " +
		"chosen subnet needs 16, and together they need 76; they have 380.",
		"Quota Application Load Balancers per Region (L-53DA6B97): 1 of 50 in use; the run " +
			"needs 1.",
		"Quota Fargate On-Demand vCPUs (L-3032A538): 1 of 6 in use; the run needs 5.",
		"DNS name: src-fixture.example.com (free).", "IAM roles: 15 names that start " +
			"with clanker-fixture- (free).",
		"S3 bucket: clanker-fixture-state-111122223333 (free)."} {
		if !slices.Contains(s.lines, want) {
			t.Errorf("the log lacks %q:\n%s", want, strings.Join(s.lines, "\n"))
		}
	}
}

// A run after an installation finds the names of the environment as its own, and does not
// count the addresses again.
func TestInstallAgainFindsItsOwnNames(t *testing.T) {
	s := newInstallStage(t)
	if _, err := s.install(s.input()); err != nil {
		t.Fatal(err)
	}
	s.lines = nil
	if _, err := s.install(s.input()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.lines, "\n"))
	}
	for _, want := range []string{"DNS name: src-fixture.example.com (ours).",
		"IAM role: clanker-fixture-core (ours).",
		"IAM roles: 14 other names that start with clanker-fixture- (free).",
		"S3 bucket: clanker-fixture-state-111122223333 (ours)."} {
		if !slices.Contains(s.lines, want) {
			t.Errorf("the log lacks %q:\n%s", want, strings.Join(s.lines, "\n"))
		}
	}
	if !slices.ContainsFunc(s.lines, func(line string) bool {
		return strings.HasPrefix(line, "The home stack of fixture exists")
	}) || slices.ContainsFunc(s.lines, func(line string) bool {
		return strings.HasPrefix(line, "Free addresses")
	}) {
		t.Errorf("the second run counted the addresses again:\n%s", strings.Join(s.lines, "\n"))
	}
}
