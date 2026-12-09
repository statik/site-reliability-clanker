package setup

import (
	"context"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
	"github.com/statik/site-reliability-clanker/internal/setup/stack"
)

const (
	bootBanner = "UEFI firmware (fixture)"
	bootFault  = "Synchronous Exception at 0x00000000BF7A1C24"
	// exitLine is the last line of a core that cannot reach Parameter Store.
	exitLine = "clanker: read the parameters below /src/example: operation error SSM: " +
		"GetParametersByPath, https response error StatusCode: 0, RequestID: , request send " +
		"failed: dial tcp: lookup ssm.us-west-2.amazonaws.com on 8.8.8.8:53: read udp " +
		"10.0.0.10:41234->8.8.8.8:53: i/o timeout"
	// startErrorLine and startWaitLine are the last lines of a core whose start failed with
	// --exit-delay, as Nanos 0.1.55 printed them without instance metadata.
	startErrorLine = "clanker: read the parameters below /src/test: operation error SSM: " +
		"GetParametersByPath, get identity: get credentials: failed to refresh cached " +
		"credentials, no EC2 IMDS role found, operation error ec2imds: GetMetadata, request " +
		"canceled, context deadline exceeded. No answer came from Parameter Store: check that " +
		"the instance resolves names and reaches the HTTPS endpoint of Systems Manager in its " +
		"region"
	startWaitLine = "clanker: the control plane waits 2m0s before it stops, so that the " +
		"console keeps this error"
)

// checkText fails the test when text lacks one of wants.
func checkText(t *testing.T, what, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("%s lacks %q:\n%s", what, want, text)
		}
	}
}

// checkFault fails the test when the watch found no failure, or one without wants.
func checkFault(t *testing.T, fault *coreFault, wants ...string) {
	t.Helper()
	if fault == nil {
		t.Fatal("the watch found no failure")
	}
	checkText(t, "the failure", fault.Error(), wants...)
}

// watchTargets is the target group of the core in the tests of the watch.
const watchTargets = "arn:aws:elasticloadbalancing:us-west-2:111122223333:targetgroup/core-1/1"

// fakeGroup answers the reads of the watch of the core with an account of awstest. A test
// changes its answers between two looks.
type fakeGroup struct {
	account  *awstest.Account
	members  []awstest.GroupInstance
	states   []awstest.Instance
	targets  []awstest.Target
	consoles map[string]string
	// fail holds an error for the calls of one operation, such as "ec2 GetConsoleOutput".
	// failures counts down the calls that fail; a negative count fails each call.
	fail     map[string]awstest.Error
	failures map[string]int
	// onCall runs before each call is answered.
	onCall func(awstest.Call)
	// version is the version of the launch template of the group.
	version string
}

func newFakeGroup(t *testing.T) *fakeGroup {
	f := &fakeGroup{consoles: map[string]string{}, fail: map[string]awstest.Error{},
		failures: map[string]int{}}
	f.account = &awstest.Account{OnCall: f.answer}
	awstest.Start(t, f.account)
	return f
}

// answer gives the account the answers of the test before each call, or fails the call.
func (f *fakeGroup) answer(call awstest.Call) error {
	if f.onCall != nil {
		f.onCall(call)
	}
	if err, found := f.fail[call.Operation]; found && f.failures[call.Operation] != 0 {
		f.failures[call.Operation]--
		return &err
	}
	f.account.Groups = []awstest.Group{{Name: "clanker-fixture-core", Instances: f.members,
		Version: f.version}}
	f.account.Instances = f.states
	f.account.TargetGroups = map[string][]awstest.Target{watchTargets: f.targets}
	f.account.Consoles = f.consoles
	return nil
}

// failing makes the calls of an operation fail count times, or each time when count < 0.
func (f *fakeGroup) failing(operation string, count int, err awstest.Error) {
	f.fail[operation], f.failures[operation] = err, count
}

// calls returns the calls of the watch, each as its operation and its parameters.
func (f *fakeGroup) calls() []string {
	calls := []string{}
	for _, call := range f.account.Calls() {
		calls = append(calls, call.Operation+" "+call.Params.Encode())
	}
	return calls
}

// consoleReads counts the reads of the console of an instance.
func (f *fakeGroup) consoleReads(id string) int {
	count := 0
	for _, call := range f.account.Calls("ec2 GetConsoleOutput") {
		if call.Params.Get("InstanceId") == id {
			count++
		}
	}
	return count
}

func member(id, lifecycle, health string) awstest.GroupInstance {
	return awstest.GroupInstance{ID: id, Lifecycle: lifecycle, Health: health}
}

func state(id, name, reason, message string) awstest.Instance {
	return awstest.Instance{ID: id, State: name, Reason: reason, Message: message}
}

func target(id, state, reason, description string) awstest.Target {
	return awstest.Target{ID: id, State: state, Reason: reason, Description: description}
}

func console(lines ...string) string {
	return strings.Join(lines, "\r\n") + "\r\n"
}

// watchStage is a watch of the group of the core with a fake AWS and a clock that the test
// moves.
type watchStage struct {
	t     *testing.T
	fake  *fakeGroup
	watch *coreWatch
	lines []string
	views []CoreView
	clock time.Time
}

func newWatchStage(t *testing.T) *watchStage {
	t.Helper()
	s := &watchStage{t: t, fake: newFakeGroup(t),
		clock: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	s.watch = &coreWatch{aws: AWS{Profile: "fixture-operator", Region: "us-west-2",
		Env: "fixture", SDK: NewSDK(&fakeClients{})}, group: "clanker-fixture-core",
		targets: watchTargets,
		every:   time.Millisecond, now: s.tick,
		say:    func(line string) { s.lines = append(s.lines, line) },
		show:   func(view CoreView) { s.views = append(s.views, view) },
		warned: map[string]string{}}
	return s
}

// tick is the clock of the watch: each reading moves it by a millisecond.
func (s *watchStage) tick() time.Time {
	s.clock = s.clock.Add(time.Millisecond)
	return s.clock
}

// look makes one look and returns its failure; it fails the test when the watch ends
// without one.
func (s *watchStage) look() *coreFault {
	s.t.Helper()
	fault, done := s.watch.look(context.Background())
	if done && fault == nil {
		s.t.Fatalf("the watch ended without a failure\n%s", strings.Join(s.lines, "\n"))
	}
	return fault
}

func (s *watchStage) logged(text string) bool {
	return slices.ContainsFunc(s.lines, func(line string) bool {
		return strings.Contains(line, text)
	})
}

// calm makes one look and fails the test when it finds a failure.
func (s *watchStage) calm() {
	s.t.Helper()
	if fault := s.look(); fault != nil {
		s.t.Fatalf("the watch failed: %v", fault)
	}
}

// launch makes the first look with an empty group, then lets the group launch i-new.
func (s *watchStage) launch(lifecycle, health string) {
	s.t.Helper()
	if fault := s.look(); fault != nil {
		s.t.Fatalf("the first look failed: %v", fault)
	}
	s.fake.members = []awstest.GroupInstance{member("i-new", lifecycle, health)}
}

func TestCoreWatchStopsAtAFaultOfTheKernel(t *testing.T) {
	s := newWatchStage(t)
	s.launch("InService", "Healthy")
	s.fake.targets = []awstest.Target{target("i-new", "initial", "Elb.RegistrationInProgress",
		"Target registration is in progress")}
	s.fake.consoles["i-new"] = console(bootBanner, bootFault)
	checkFault(t, s.look(), "the instance i-new crashed", "fault of the kernel",
		"  "+bootBanner+"\n  "+bootFault+"\n",
		"initial (Elb.RegistrationInProgress: Target registration is in progress)",
		"choose another release of the Nanos kernel", "--nanos", "needs ops on this machine",
		"OpenTofu saved its state")
	checkText(t, "the step output", strings.Join(s.lines, "\n"), "console i-new: "+bootFault,
		"The group launched the instance i-new")
	view := s.views[len(s.views)-1]
	if view.Instance != "i-new" || !slices.Equal(view.Console, []string{bootBanner, bootFault}) ||
		!strings.HasPrefix(view.Target, "initial") {
		t.Errorf("the wizard got %+v", view)
	}
}

func TestCoreWatchTellsACrashOfTheCoreFromAFaultOfTheKernel(t *testing.T) {
	s := newWatchStage(t)
	s.launch("InService", "Healthy")
	s.fake.consoles["i-new"] = console("en1: assigned 10.2.0.10",
		"panic: read the settings: ParameterNotFound", "goroutine 1 [running]:")
	fault := s.look()
	if fault == nil || fault.kind != coreCrash ||
		!strings.Contains(fault.Error(), "program of the core crashed") ||
		strings.Contains(fault.Error(), "Nanos") ||
		!strings.Contains(fault.Error(), "panic: read the settings") {
		t.Fatalf("fault = %v, want a crash of the core without the advice on the kernel", fault)
	}
}

// Nanos powers the instance off when the program of the core ends. The console is empty
// while the core runs and after the stop, and holds the last lines of the core for a few
// seconds while the instance stops: the watch looks faster then, keeps the longest console,
// and quotes it when the instance stopped.
func TestCoreWatchStopsWhenTheCoreExits(t *testing.T) {
	s := newWatchStage(t)
	s.watch.every = watchEvery
	s.launch("InService", "Healthy")
	s.fake.states = []awstest.Instance{state("i-new", "running", "", "")}
	s.fake.consoles["i-new"] = ""
	s.calm()
	stopping := []awstest.Instance{state("i-new", "stopping", shutDown,
		"Client.InstanceInitiatedShutdown: Instance initiated shutdown")}
	s.fake.states = stopping
	s.calm()
	if s.watch.pause() != fastEvery {
		t.Errorf("the pause while the instance stops is %s, want %s", s.watch.pause(), fastEvery)
	}
	s.fake.consoles["i-new"] = console(bootBanner, exitLine)
	s.calm()
	s.fake.consoles["i-new"] = ""
	s.calm()
	stopping[0].State = "stopped"
	s.fake.states = stopping
	fault := s.look()
	checkFault(t, fault, "the instance i-new started and exited",
		"stopped (Client.InstanceInitiatedShutdown)", "  "+exitLine+"\n", "fix that cause")
	if fault.kind != noConsoleFault || s.fake.consoleReads("i-new") != 4 {
		t.Errorf("kind %v; the console was read %d times, want 4: not after the stop",
			fault.kind, s.fake.consoleReads("i-new"))
	}
	checkText(t, "the step output", strings.Join(s.lines, "\n"), "console i-new: "+exitLine,
		"EC2 reports the instance i-new as stopped (Client.InstanceInitiatedShutdown).")
}

// A core whose start failed prints its error, then a line that it waits before it stops.
// The watch stops at that line, while the instance still runs, and quotes the error.
func TestCoreWatchStopsAtOnceWhenTheStartOfTheCoreFails(t *testing.T) {
	s := newWatchStage(t)
	s.launch("InService", "Healthy")
	s.fake.states = []awstest.Instance{state("i-new", "running", "", "")}
	s.fake.consoles["i-new"] = console("[0.001529] en1: assigned 10.0.2.15", startErrorLine,
		startWaitLine)
	fault := s.look()
	checkFault(t, fault, "the instance i-new shows on its console that the start of the "+
		"core failed. Its console:\n  "+startErrorLine+"\nThe load balancer", "fix that cause")
	if fault.kind != startFailed || !slices.Equal(fault.excerpt, []string{startErrorLine}) {
		t.Errorf("kind %v, excerpt %q; want the failed start with its error", fault.kind,
			fault.excerpt)
	}
	if text := fault.Error(); strings.Contains(text, "Nanos") ||
		strings.Contains(text, "exited") {
		t.Errorf("the failure of a start gives the advice of another failure:\n%s", text)
	}
}

// The core logs lines that start with "clanker: " too, and an image without the delay
// prints its error and stops: only the wait line stops the watch.
func TestCoreWatchGoesOnAtAnErrorOfTheCoreWithoutTheWaitLine(t *testing.T) {
	s := newWatchStage(t)
	s.launch("InService", "Healthy")
	s.fake.states = []awstest.Instance{state("i-new", "running", "", "")}
	s.fake.consoles["i-new"] = console("[0.001529] en1: assigned 10.0.2.15", startErrorLine)
	s.calm()
	s.calm()
	if !s.logged("console i-new: " + startErrorLine) {
		t.Errorf("the step output lacks the error line:\n%s", strings.Join(s.lines, "\n"))
	}
}

func TestStartErrorQuotesTheErrorBeforeTheWaitLine(t *testing.T) {
	boot, log := "[0.001529] en1: assigned 10.0.2.15", "time=2026-11-30 level=INFO msg=\"start\""
	many := []string{startErrorLine}
	for index := range consoleTail + 2 {
		many = append(many, fmt.Sprintf("  part %d of the error", index))
	}
	for _, test := range []struct {
		name  string
		lines []string
		want  []string
	}{
		{"one line", []string{boot, log, startErrorLine, startWaitLine}, []string{startErrorLine}},
		{"several lines", []string{boot, "clanker: this machine is not ready:", "  tofu: missing",
			startWaitLine}, []string{"clanker: this machine is not ready:", "  tofu: missing"}},
		{"no error line", []string{boot, log, startWaitLine}, []string{boot, log}},
		{"only the wait line", []string{startWaitLine}, []string{startWaitLine}},
		{"a long error", append(slices.Clone(many), startWaitLine), many[:consoleTail]},
		{"a lost error line", append(slices.Clone(many[1:]), startWaitLine),
			many[len(many)-consoleTail:]},
	} {
		at, _ := faultAt(test.lines)
		if got := startError(test.lines, at); !slices.Equal(got, test.want) {
			t.Errorf("%s: startError = %q, want %q", test.name, got, test.want)
		}
	}
}

// The watch looks every 2 seconds at a young instance and at one that stops, and reads only
// its state and its console between two full looks.
func TestCoreWatchLooksFastAtAYoungOrStoppingInstance(t *testing.T) {
	s := newWatchStage(t)
	s.watch.every = watchEvery
	s.launch("Pending", "Healthy")
	s.calm()
	if s.watch.pause() != fastEvery {
		t.Errorf("the pause after a launch is %s, want %s", s.watch.pause(), fastEvery)
	}
	before := len(s.fake.calls())
	s.calm()
	glance := s.fake.calls()[before:]
	if len(glance) != 2 || !strings.HasPrefix(glance[0], "ec2 DescribeInstances") ||
		!strings.HasPrefix(glance[1], "ec2 GetConsoleOutput") {
		t.Errorf("a fast look made the calls %q, want the state and the console", glance)
	}
	s.clock = s.clock.Add(fastFor)
	s.fake.states = []awstest.Instance{state("i-new", "running", "", "")}
	s.calm()
	if s.watch.pause() != watchEvery {
		t.Errorf("the pause at a running instance after %s is %s, want %s", fastFor,
			s.watch.pause(), watchEvery)
	}
	s.fake.states = []awstest.Instance{state("i-new", "stopping", shutDown, "")}
	s.calm()
	if s.watch.pause() != fastEvery {
		t.Errorf("the pause while the instance stops is %s, want %s", s.watch.pause(), fastEvery)
	}
}

func TestCoreWatchStopsWhenTheGroupReplacesTheCore(t *testing.T) {
	for _, test := range []struct {
		name    string
		members []awstest.GroupInstance
		want    string
	}{
		{"terminating", []awstest.GroupInstance{member("i-new", "Terminating", "Unhealthy")},
			"is Terminating and Unhealthy in the group: the group replaces it"},
		{"unhealthy", []awstest.GroupInstance{member("i-new", "InService", "Unhealthy")},
			"is InService and Unhealthy in the group"},
		{"left the group", []awstest.GroupInstance{member("i-next", "Pending", "Healthy")},
			"left the group: the group replaced it"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := newWatchStage(t)
			s.launch("Pending", "Healthy")
			s.fake.consoles["i-new"] = console(bootBanner, "en1: assigned 10.2.0.10")
			if fault := s.look(); fault != nil {
				t.Fatalf("the watch stopped at a new instance: %v", fault)
			}
			s.fake.members = test.members
			fault := s.look()
			if fault == nil || fault.kind != noConsoleFault ||
				!strings.Contains(fault.Error(), test.want) ||
				!strings.Contains(fault.Error(), "  en1: assigned 10.2.0.10\n") ||
				!strings.Contains(fault.Error(), "fix that cause") {
				t.Fatalf("fault = %v, want %q with the console", fault, test.want)
			}
		})
	}
}

// A restart of the database before phase 2 stops the core that runs, and the group starts
// it again from the version of the launch template that it ran. Phase 2 then changes the
// template, and its refresh replaces that instance: no fault of the core of this apply.
func TestCoreWatchLeavesOutAnInstanceOfAnOlderTemplate(t *testing.T) {
	s := newWatchStage(t)
	s.fake.version = "4"
	s.fake.members = []awstest.GroupInstance{{ID: "i-old", Lifecycle: "Terminating",
		Health: "Unhealthy", Version: "4"}}
	s.calm()
	again := awstest.GroupInstance{ID: "i-again", Lifecycle: "Pending", Health: "Healthy",
		Version: "4"}
	s.fake.members = []awstest.GroupInstance{again}
	s.calm()
	s.fake.version = "5"
	again.Lifecycle, again.Health = "Terminating", "Unhealthy"
	s.fake.members = []awstest.GroupInstance{again, {ID: "i-new", Lifecycle: "Pending",
		Health: "Healthy", Version: "5"}}
	s.calm()
	s.fake.members = []awstest.GroupInstance{{ID: "i-new", Lifecycle: "InService",
		Health: "Healthy", Version: "5"}}
	s.fake.targets = []awstest.Target{target("i-new", "healthy", "", "")}
	if fault, done := s.watch.look(context.Background()); fault != nil || !done {
		t.Fatalf("the watch ended with %v, %v; want the healthy new core", fault, done)
	}
	checkText(t, "the step output", strings.Join(s.lines, "\n"), "The instance i-again "+
		"started from version 4 of the launch template, and the group now has version 5: "+
		"the watch leaves it out.", "The load balancer reports the instance i-new of the "+
		"core healthy.")
}

// An instance of the version that the group has now is judged as before.
func TestCoreWatchJudgesAnInstanceOfTheTemplateOfTheGroup(t *testing.T) {
	s := newWatchStage(t)
	s.fake.version = "5"
	s.calm()
	s.fake.members = []awstest.GroupInstance{{ID: "i-new", Lifecycle: "Terminating",
		Health: "Unhealthy", Version: "5"}}
	fault := s.look()
	if fault == nil || !strings.Contains(fault.Error(), "the instance i-new is Terminating "+
		"and Unhealthy in the group") {
		t.Fatalf("fault = %v, want the replacement of the new core", fault)
	}
}

func TestCoreWatchStopsWhenTheTargetStaysUnhealthyPastTheGrace(t *testing.T) {
	s := newWatchStage(t)
	s.launch("InService", "Healthy")
	s.fake.targets = []awstest.Target{target("i-new", "unhealthy", "Target.Timeout",
		"Request timed out")}
	s.fake.consoles["i-new"] = console(bootBanner, "en1: assigned 10.2.0.10")
	if fault := s.look(); fault != nil {
		t.Fatalf("the watch stopped at once: %v", fault)
	}
	s.clock = s.clock.Add(coreGrace - time.Second)
	if fault := s.look(); fault != nil {
		t.Fatalf("the watch stopped within the grace period: %v", fault)
	}
	// Past the grace period, a look that cannot read the targets judges nothing on them.
	s.clock = s.clock.Add(2 * time.Second)
	s.fake.failing("elasticloadbalancing DescribeTargetHealth", 1,
		awstest.Error{Code: "InvalidParameter", Message: "the targets cannot be read now"})
	if fault := s.look(); fault != nil {
		t.Fatalf("the watch stopped on targets that it could not read: %v", fault)
	}
	fault := s.look()
	if fault == nil {
		t.Fatal("the watch did not stop past the grace period")
	}
	for _, want := range []string{"is not healthy behind the load balancer 5m1s after",
		"unhealthy (Target.Timeout: Request timed out)", "  en1: assigned 10.2.0.10\n"} {
		if !strings.Contains(fault.Error(), want) {
			t.Errorf("the failure lacks %q:\n%s", want, fault)
		}
	}
}

func TestCoreWatchEndsQuietlyWhenTheCoreIsHealthy(t *testing.T) {
	s := newWatchStage(t)
	s.fake.members = []awstest.GroupInstance{member("i-new", "InService", "Healthy")}
	s.fake.targets = []awstest.Target{target("i-new", "healthy", "", "")}
	s.fake.consoles["i-new"] = console(bootBanner, "The core listens on :8080")
	// The first look finds the group empty; the group launches the core after it.
	members, first := s.fake.members, true
	s.fake.onCall = func(call awstest.Call) {
		if call.Operation != "autoscaling DescribeAutoScalingGroups" {
			return
		}
		s.fake.members = members
		if first {
			first, s.fake.members = false, nil
		}
	}
	if fault := s.watch.run(context.Background()); fault != nil {
		t.Fatalf("the watch failed a healthy core: %v", fault)
	}
	if !s.logged("The load balancer reports the instance i-new of the core healthy.") {
		t.Errorf("the step output does not say that the core is healthy:\n%s",
			strings.Join(s.lines, "\n"))
	}
}

func TestCoreWatchWaitsWhileTheConsoleIsEmpty(t *testing.T) {
	s := newWatchStage(t)
	s.launch("Pending", "Healthy")
	s.fake.targets = []awstest.Target{target("i-new", "initial", "Elb.RegistrationInProgress", "")}
	for range 5 {
		s.clock = s.clock.Add(watchEvery)
		if fault := s.look(); fault != nil {
			t.Fatalf("the watch stopped while the console is empty: %v", fault)
		}
	}
	s.fake.consoles["i-new"] = ""
	if fault := s.look(); fault != nil {
		t.Fatalf("the watch stopped at an empty console: %v", fault)
	}
	if view := s.views[len(s.views)-1]; len(view.Console) != 0 || view.Instance != "i-new" {
		t.Errorf("the wizard got %+v", view)
	}
}

func TestCoreWatchLeavesOutTheInstancesOfAnEarlierApply(t *testing.T) {
	s := newWatchStage(t)
	// An instance refresh replaces the core of the last apply, whose console shows a fault.
	s.fake.members = []awstest.GroupInstance{member("i-old", "InService", "Healthy")}
	s.fake.consoles["i-old"] = console(bootBanner, bootFault)
	if fault := s.look(); fault != nil {
		t.Fatalf("the first look failed: %v", fault)
	}
	s.fake.members = []awstest.GroupInstance{member("i-old", "Terminating", "Healthy"),
		member("i-new", "Pending", "Healthy")}
	s.fake.targets = []awstest.Target{target("i-old", "draining",
		"Target.DeregistrationInProgress", "")}
	if fault := s.look(); fault != nil {
		t.Fatalf("the watch judged the instance of an earlier apply: %v", fault)
	}
	if !s.logged("The group holds i-old of an earlier apply") ||
		s.fake.consoleReads("i-old") != 0 {
		t.Errorf("the watch read the instance of an earlier apply:\n%s",
			strings.Join(s.fake.calls(), "\n"))
	}
}

func TestCoreWatchShowsAFailedReadOfTheGroupAndGoesOn(t *testing.T) {
	s := newWatchStage(t)
	s.fake.failing("autoscaling DescribeAutoScalingGroups", 1, awstest.Error{
		Code: "ValidationError", Message: "the group cannot be read now"})
	if fault, done := s.watch.look(context.Background()); fault != nil || done {
		t.Fatalf("a failed read ended the watch: %v, %v", fault, done)
	}
	checkText(t, "the step output", strings.Join(s.lines, "\n"),
		"The installer could not read the group: operation error Auto Scaling")
	s.launch("InService", "Healthy")
	s.fake.members = []awstest.GroupInstance{member("i-new", "Terminating", "Unhealthy")}
	checkFault(t, s.look(), "is Terminating and Unhealthy")
}

// A console that the profile may not read leaves the other signals, and the step output
// shows the error once.
func TestCoreWatchGoesOnWithoutTheConsole(t *testing.T) {
	s := newWatchStage(t)
	s.launch("InService", "Healthy")
	s.fake.failing("ec2 GetConsoleOutput", -1, awstest.Error{Status: 403,
		Code: "UnauthorizedOperation", Message: "You are not authorized"})
	s.calm()
	s.calm()
	shown := slices.DeleteFunc(slices.Clone(s.lines), func(line string) bool {
		return !strings.Contains(line, "UnauthorizedOperation")
	})
	if len(shown) != 1 {
		t.Errorf("the step output shows the denied console %d times, want once", len(shown))
	}
	s.fake.members = []awstest.GroupInstance{member("i-new", "Terminating", "Unhealthy")}
	checkFault(t, s.look(), "Its console is empty", "holds no line that names the cause")
}

func TestCoreWatchStopsWatchingAfterFailedReadsInARow(t *testing.T) {
	s := newWatchStage(t)
	s.fake.failing("autoscaling DescribeAutoScalingGroups", -1, awstest.Error{
		Code: "ExpiredToken", Message: "The security token included in the request is expired"})
	if fault := s.watch.run(context.Background()); fault != nil {
		t.Fatalf("failed reads stopped the apply: %v", fault)
	}
	if len(s.fake.calls()) != watchFailures || !s.logged("stops watching the core after 4 "+
		"failed reads") {
		t.Errorf("calls = %d, log:\n%s", len(s.fake.calls()), strings.Join(s.lines, "\n"))
	}
}

func TestCoreWatchEndsWithItsContext(t *testing.T) {
	s := newWatchStage(t)
	s.launch("Pending", "Healthy")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if fault := s.watch.run(ctx); fault != nil {
		t.Fatalf("a watch whose context ended failed: %v", fault)
	}
}

func TestConsoleFaults(t *testing.T) {
	for _, test := range []struct {
		line string
		kind faultKind
	}{
		{bootFault, kernelFault},
		{"!!!! X64 Exception Type - 0E(#PF - Page-Fault)  CPU Apic ID - 00000000 !!!!",
			kernelFault},
		{"page fault, vaddr 0x0, vmap 0x0, ctx 0xffff, type 1, pc 0x4000, user 0", kernelFault},
		{"page fault: out of memory, program killed", kernelFault},
		{"kernel: kernel instruction fault", kernelFault},
		{"no fault handler for vaddr 0x10, flags 0x0", kernelFault},
		{"invalid opcode fault in user mode, rip 0x401000", kernelFault},
		{"serror exception caught", kernelFault},
		{"unhandled demand page failure for context type 2", kernelFault},
		{"Unhandled SIGSEGV", kernelFault},
		{"*** bootstrap heap overflow! ***", kernelFault},
		{"frame trace: ", kernelFault},
		{"assertion b->end <= b->length failed at src/runtime/buffer.h:120 (IP 0x7) in x()",
			kernelFault},
		{"Kernel panic - not syncing: VFS: Unable to mount root fs", kernelFault},
		{"panic: runtime error: invalid memory address or nil pointer dereference", coreCrash},
		{"fatal error: out of memory", coreCrash},
		{startWaitLine, startFailed},
		{"clanker: the control plane waits 20s before it stops, so that the console keeps " +
			"this error", startFailed},
	} {
		at, kind := faultAt([]string{bootBanner, test.line})
		if at != 1 || kind != test.kind {
			t.Errorf("faultAt(%q) = %d, %v; want 1, %v", test.line, at, kind, test.kind)
		}
	}
	for _, line := range []string{bootBanner, "en1: assigned 10.2.0.10",
		"Default llq ring entry size is not supported, performing fallback",
		"read CLANKER_MODEL: operation error SSM: GetParameter, AccessDeniedException",
		"the default route goes through 10.2.0.1", "a runbook can inject a fault on purpose",
		"the dashboard reports no panic", "time=2026-11-30 level=INFO msg=\"recovered panic\"",
		"The core listens on :8080", exitLine, startErrorLine,
		"time=2026-11-30 level=INFO msg=\"database answers; this control plane holds the writer " +
			"lock\""} {
		if at, _ := faultAt([]string{line}); at != -1 {
			t.Errorf("faultAt(%q) = %d, want no fault", line, at)
		}
	}
}

// The wizard reads the last view of the core from the job, as a copy.
func TestJobKeepsTheLastViewOfTheCore(t *testing.T) {
	current := &job{name: "install", status: "running"}
	if current.view().Core != nil {
		t.Fatal("a job without a watch has a view of the core")
	}
	report := current.report(InstallSteps)
	report.Core(CoreView{Instance: "i-old", Console: []string{bootBanner}})
	report.Core(CoreView{Instance: "i-new", Console: []string{bootBanner, bootFault}})
	view := current.view()
	if view.Core == nil || view.Core.Instance != "i-new" || len(view.Core.Console) != 2 {
		t.Fatalf("the job shows %+v", view.Core)
	}
	view.Core.Console[1] = "changed"
	if current.view().Core.Console[1] != bootFault {
		t.Error("the view of the job shares the console with the job")
	}
}

func TestConsoleLines(t *testing.T) {
	got := consoleLines("\x1b[2J\x1b[0;32mUEFI firmware\x1b[0m\r\n\r\n\tstarted\x00\x07\r\n" +
		strings.Repeat("x", consoleWidth+10))
	want := []string{"UEFI firmware", "started", strings.Repeat("x", consoleWidth) + "…"}
	if !slices.Equal(got, want) {
		t.Errorf("consoleLines = %q, want %q", got, want)
	}
	if got := newLines([]string{"a", "b"}, []string{"a", "b", "c"}); !slices.Equal(got,
		[]string{"c"}) {
		t.Errorf("newLines of a console that grew = %q", got)
	}
	cut := []string{}
	for index := range consoleTail + 5 {
		cut = append(cut, fmt.Sprint(index))
	}
	if got := newLines([]string{"x", "y"}, cut); !slices.Equal(got, cut[5:]) {
		t.Errorf("newLines of a console whose start was cut = %q", got)
	}
}

// The watch judges the grace period of the group in core.tf.
func TestCoreGraceIsTheGracePeriodOfTheGroup(t *testing.T) {
	files, err := stack.AWS()
	if err != nil {
		t.Fatal(err)
	}
	core, err := fs.ReadFile(files, "core.tf")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`health_check_grace_period\s*=\s*(\d+)`).FindSubmatch(core)
	if found == nil || string(found[1]) != fmt.Sprint(coreGrace.Seconds()) {
		t.Fatalf("core.tf has the grace period %q, the watch %s", found, coreGrace)
	}
}
