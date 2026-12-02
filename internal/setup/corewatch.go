package setup

import (
	"context"
	"encoding/base64"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	scalingtypes "github.com/aws/aws-sdk-go-v2/service/autoscaling/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	elb "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
)

// coreGrace is health_check_grace_period of the group of the core in stack/aws/core.tf:
// the time that a new instance has to answer /healthz behind the load balancer.
const coreGrace = 300 * time.Second

// watchEvery is the pause between two looks at the core while phase 2 runs.
const watchEvery = 15 * time.Second

// fastEvery is the pause between two looks while an instance is young or stops. A kernel
// that faults does it within about a minute, and a core that exits does it within seconds;
// its console then shows its last lines only for a few seconds of the stop.
const fastEvery = 2 * time.Second

// fastFor is how long after the watch first sees an instance it looks every fastEvery.
const fastFor = 2 * time.Minute

// watchFailures is how many looks in a row may fail to read the group before the watch
// stops. The apply goes on without the watch: a watch that cannot see stops nothing.
const watchFailures = 4

// consoleTail is how many lines of a console the wizard shows and a failure quotes.
const consoleTail = 12

// consoleWidth is the longest line of a console that the step output shows. An error of
// the core names its cause at the end of a long line.
const consoleWidth = 1000

// faultKind is what a line of a console shows about the core. The zero value means that the
// console shows nothing: the watch found the failure another way.
type faultKind int

const (
	noConsoleFault faultKind = iota
	// kernelFault: the firmware or the kernel faulted, so the image does not boot.
	kernelFault
	// coreCrash: the program of the core crashed.
	coreCrash
	// startFailed: the core stopped its start with an error, which it printed on the lines
	// before, and waits before it stops (`clanker up --exit-delay`).
	startFailed
)

// consoleFault is a line of a console that shows that the core does not start.
type consoleFault struct {
	pattern *regexp.Regexp
	kind    faultKind
}

// consoleFaults are the lines of a console that show that the core does not start. This is
// the one list of them.
var consoleFaults = []consoleFault{
	// The firmware of an arm64 instance, after a fault of the kernel in early boot.
	{regexp.MustCompile(`Synchronous Exception at 0x`), kernelFault},
	// The firmware of an x86 instance.
	{regexp.MustCompile(`X64 Exception Type`), kernelFault},
	// Nanos.
	{regexp.MustCompile(`\bpage fault\b`), kernelFault},
	{regexp.MustCompile(`kernel instruction fault`), kernelFault},
	{regexp.MustCompile(`no fault handler for`), kernelFault},
	{regexp.MustCompile(`invalid opcode fault`), kernelFault},
	{regexp.MustCompile(`serror exception caught`), kernelFault},
	{regexp.MustCompile(`unhandled demand page failure`), kernelFault},
	{regexp.MustCompile(`Unhandled SIGSEGV`), kernelFault},
	{regexp.MustCompile(`bootstrap heap overflow`), kernelFault},
	{regexp.MustCompile(`^frame trace:`), kernelFault},
	{regexp.MustCompile(`^assertion .+ failed at `), kernelFault},
	// A kernel of Linux.
	{regexp.MustCompile(`Kernel panic`), kernelFault},
	// The runtime of Go: the core crashed.
	{regexp.MustCompile(`^panic: `), coreCrash},
	{regexp.MustCompile(`^fatal error: `), coreCrash},
	// The core after a failed start, with --exit-delay (holdError in
	// cmd/clanker/startfailure.go prints this line). A core of an image without the delay
	// prints no such line; the watch finds that it exited when the instance stops.
	{regexp.MustCompile(`^clanker: the control plane waits \S+ before it stops`), startFailed},
}

var escapePattern = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// faultAt returns the index of the first line that shows that the core does not start, or
// -1, and what the line shows.
func faultAt(lines []string) (int, faultKind) {
	for index, line := range lines {
		for _, fault := range consoleFaults {
			if fault.pattern.MatchString(line) {
				return index, fault.kind
			}
		}
	}
	return -1, noConsoleFault
}

// errorPrefix starts each line of the core that names why its start failed.
const errorPrefix = "clanker: "

// startError returns the error that the core printed before the line at, where it says
// that it waits: the lines from the last one that starts with errorPrefix, the first
// consoleTail of them, because the first line names what failed. When the console lost
// that line, it returns the last consoleTail lines before at, or the line at when there are
// none.
func startError(lines []string, at int) []string {
	for index := at - 1; index >= 0; index-- {
		if strings.HasPrefix(lines[index], errorPrefix) {
			return slices.Clone(lines[index:min(at, index+consoleTail)])
		}
	}
	if at == 0 {
		return slices.Clone(lines[:1])
	}
	return slices.Clone(lines[max(0, at-consoleTail):at])
}

// consoleLines splits the output of a console into lines that are not empty, without
// escape sequences and control characters.
func consoleLines(output string) []string {
	output = escapePattern.ReplaceAllString(output, "")
	lines := []string{}
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(strings.Map(func(r rune) rune {
			if r == '\t' {
				return ' '
			}
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, line))
		if runes := []rune(line); len(runes) > consoleWidth {
			line = string(runes[:consoleWidth]) + "…"
		}
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// newLines returns the lines of now that before lacks. A console grows at its end; when it
// does not start with before, its start was cut, and its last lines are new enough.
func newLines(before, now []string) []string {
	if len(before) <= len(now) && slices.Equal(before, now[:len(before)]) {
		return now[len(before):]
	}
	return tail(now, consoleTail)
}

// size is the length of the text of lines.
func size(lines []string) int {
	total := 0
	for _, line := range lines {
		total += len(line) + 1
	}
	return total
}

// tail returns a copy of the last count lines.
func tail(lines []string, count int) []string {
	return slices.Clone(lines[max(0, len(lines)-count):])
}

// groupMember is an instance of the group of the core, as the group reports it, with the
// version of the launch template that it started from.
type groupMember struct {
	ID        string
	Lifecycle string
	Health    string
	Version   string
}

// targetHealth is the health of one target of the target group of the core.
type targetHealth struct {
	ID          string
	State       string
	Reason      string
	Description string
}

func (t targetHealth) String() string {
	if t.State == "" {
		return "not registered"
	}
	why := strings.Trim(t.Reason+": "+t.Description, ": ")
	if why == "" {
		return t.State
	}
	return t.State + " (" + why + ")"
}

// instanceState is the state of an instance in EC2, with the reason of its last change.
type instanceState struct {
	ID      string
	State   string
	Reason  string
	Message string
}

func (s instanceState) String() string {
	if s.State == "" {
		return "not known"
	}
	if s.Reason == "" {
		return s.State
	}
	return s.State + " (" + s.Reason + ")"
}

// shutDown is the reason of a stop that the instance made itself. Nanos powers the instance
// off when the program of the core ends.
const shutDown = "Client.InstanceInitiatedShutdown"

// stops means that the instance is on its way to stopped or terminated.
func (s instanceState) stops() bool {
	return s.State == "stopping" || s.State == "shutting-down"
}

// exited means that the instance shut itself down and stopped: the program of the core
// ended.
func (s instanceState) exited() bool {
	return s.Reason == shutDown && (s.State == "stopped" || s.State == "terminated")
}

// writes means that a read of the console of the instance can give new lines: while it
// starts, runs, and stops. A stopped instance has an empty console.
func (s instanceState) writes() bool {
	return s.State == "" || s.State == "pending" || s.State == "running" || s.stops()
}

// watchedCore is an instance that the group launched after the first look of the watch.
type watchedCore struct {
	id     string
	since  time.Time
	member groupMember
	// gone means that the instance left the group.
	gone   bool
	state  instanceState
	target targetHealth
	// console holds the longest console that a read gave while the instance ran: a stopped
	// instance has an empty console.
	console []string
}

// CoreView is what the installer last saw of the core while phase 2 runs: the instance
// that the group launched, its state in the group, its target in the load balancer and the
// last lines of its console. The wizard shows it.
type CoreView struct {
	Group     string    `json:"group"`
	Instance  string    `json:"instance"`
	Lifecycle string    `json:"lifecycle"`
	Health    string    `json:"health"`
	State     string    `json:"state"`
	Target    string    `json:"target"`
	Console   []string  `json:"console"`
	Checked   time.Time `json:"checked"`
}

// coreFault is why the core does not start, with what the watch saw of it. kind is what
// the console showed, if it showed the failure.
type coreFault struct {
	core    watchedCore
	cause   string
	kind    faultKind
	excerpt []string
}

// summary is the first sentence of the failure.
func (f *coreFault) summary() string {
	return fmt.Sprintf("the core does not start: the instance %s %s", f.core.id, f.cause)
}

func (f *coreFault) Error() string {
	var text strings.Builder
	text.WriteString(f.summary())
	if len(f.excerpt) == 0 {
		text.WriteString(". Its console is empty.\n")
	} else {
		text.WriteString(". Its console:\n")
		for _, line := range f.excerpt {
			fmt.Fprintf(&text, "  %s\n", line)
		}
	}
	fmt.Fprintf(&text, "The load balancer reports its target as %s. The installer stopped the "+
		"apply of phase 2 with an interrupt, so that OpenTofu saved its state. ", f.core.target)
	switch {
	case f.kind == kernelFault:
		text.WriteString("The kernel of the image does not boot: choose another release of " +
			"the Nanos kernel, on Names and tags in the wizard or with --nanos. A kernel " +
			"other than the one of the release needs ops on this machine. ")
	case len(f.excerpt) > 0:
		text.WriteString("The console shows why the core stopped or did not answer /healthz: " +
			"fix that cause. ")
	default:
		text.WriteString("The console holds no line that names the cause. ")
	}
	text.WriteString("The next run first returns the home stack to its last apply that passed, " +
		"which removes this core")
	return text.String()
}

// coreWatch looks at the instances that the group of the core launches while phase 2 runs:
// their state in the group, their target in the load balancer and their console.
type coreWatch struct {
	aws AWS
	// group is the auto scaling group of the core, and targets its target group.
	group   string
	targets string
	every   time.Duration
	now     func() time.Time
	// say gets each line of the watch for the step output, whole.
	say  func(line string)
	show func(CoreView)
	// known holds the instances of the group at the first look: an apply before this one
	// launched them, and an instance refresh can replace them. It is nil until a look
	// reads the group.
	known map[string]bool
	cores []*watchedCore
	// failed counts the looks in a row that could not read the group. warned holds the
	// last error of each read that the step output shows.
	failed int
	warned map[string]string
	// targetsRead means that the last read of the targets passed. read is the time of the
	// last look that read the group.
	targetsRead bool
	read        time.Time
	// version is the version of the launch template of the group at the last look. left
	// holds the instances of an older version that the watch left out.
	version string
	left    map[string]bool
}

func (w *coreWatch) log(format string, args ...any) {
	w.say(fmt.Sprintf(format, args...))
}

// warn shows the error of a read once, until the read passes or fails another way.
func (w *coreWatch) warn(read string, err error) {
	text := fmt.Sprintf("The installer could not read %s: %v", read, err)
	if w.warned[read] != text {
		w.warned[read] = text
		w.log("%s", text)
	}
}

// run looks at the group until an instance that the apply launched is healthy, the core
// fails, the reads of the group fail too often, or ctx ends. It returns the failure.
func (w *coreWatch) run(ctx context.Context) *coreFault {
	for {
		fault, done := w.look(ctx)
		if fault != nil || done {
			return fault
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(w.pause()):
		}
	}
}

// fast means that an instance in the group can crash or exit soon: it is young, or it
// stops.
func (w *coreWatch) fast() bool {
	for _, core := range w.cores {
		if !core.gone && (core.state.stops() || w.now().Sub(core.since) < fastFor) {
			return true
		}
	}
	return false
}

// pause is the time until the next look.
func (w *coreWatch) pause() time.Duration {
	if w.fast() {
		return min(w.every, fastEvery)
	}
	return w.every
}

// look reads what can change and judges it. done means that the watch ends. Between two
// full looks, a fast look reads only the state and the console of the instances.
func (w *coreWatch) look(ctx context.Context) (*coreFault, bool) {
	if w.fast() && w.now().Sub(w.read) < w.every {
		return w.glance(ctx)
	}
	return w.fullLook(ctx)
}

// glance reads the state and the console of the instances, and judges them.
func (w *coreWatch) glance(ctx context.Context) (*coreFault, bool) {
	w.readStates(ctx)
	w.readConsoles(ctx)
	if ctx.Err() != nil {
		return nil, true
	}
	w.publish()
	return w.judge()
}

// fullLook reads the group, the states, the targets and the consoles, and judges what it
// read.
func (w *coreWatch) fullLook(ctx context.Context) (*coreFault, bool) {
	w.read = w.now()
	members, err := w.members(ctx)
	if ctx.Err() != nil {
		return nil, true
	}
	if err != nil {
		return nil, w.lookFailed(err)
	}
	w.failed = 0
	delete(w.warned, "the group")
	if w.known == nil {
		w.remember(members)
	}
	w.track(members)
	if len(w.cores) > 0 {
		w.readStates(ctx)
		w.readTargets(ctx)
		w.readConsoles(ctx)
	}
	if ctx.Err() != nil {
		return nil, true
	}
	w.publish()
	return w.judge()
}

// lookFailed shows why a read of the group failed, and ends the watch when too many
// failed in a row.
func (w *coreWatch) lookFailed(err error) bool {
	w.failed++
	w.warn("the group", err)
	if w.failed < watchFailures {
		return false
	}
	w.log("The installer stops watching the core after %d failed reads of the group in a "+
		"row. OpenTofu waits up to 15 minutes for the core.", w.failed)
	return true
}

// remember holds the instances that the group has at the first look. An apply before this
// one launched them, and an instance refresh of this apply can replace them.
func (w *coreWatch) remember(members []groupMember) {
	w.known = map[string]bool{}
	ids := []string{}
	for _, member := range members {
		w.known[member.ID] = true
		ids = append(ids, member.ID)
	}
	w.log("The installer watches the group %s: it stops the apply when an instance that "+
		"the group launches crashes, exits, is replaced, or is not healthy after %s.", w.group,
		coreGrace)
	if len(ids) > 0 {
		w.log("The group holds %s of an earlier apply, which the watch leaves out.",
			strings.Join(ids, ", "))
	}
}

func (w *coreWatch) members(ctx context.Context) ([]groupMember, error) {
	groups, err := w.aws.scalingGroups(ctx, w.group)
	if err != nil {
		return nil, err
	}
	members := []groupMember{}
	for _, group := range groups {
		w.version = templateVersion(group.LaunchTemplate)
		for _, instance := range group.Instances {
			members = append(members, groupMember{ID: aws.ToString(instance.InstanceId),
				Lifecycle: string(instance.LifecycleState),
				Health:    aws.ToString(instance.HealthStatus),
				Version:   templateVersion(instance.LaunchTemplate)})
		}
	}
	return members, nil
}

// older reports whether an instance started from an older version of the launch template
// than the group has now. Before phase 2 changes the template, the group can start an
// instance from the version that it ran, for example after a restart of the database
// stopped the core. The refresh of phase 2 then replaces that instance, which is no fault
// of the core of this apply. A version that is not a number, such as $Latest, decides
// nothing.
func (w *coreWatch) older(core *watchedCore) bool {
	_, err := strconv.Atoi(w.version)
	if err != nil || core.member.Version == "" || core.member.Version == w.version {
		return false
	}
	if w.left == nil {
		w.left = map[string]bool{}
	}
	if !w.left[core.id] {
		w.left[core.id] = true
		w.log("The instance %s started from version %s of the launch template, and the "+
			"group now has version %s: the watch leaves it out.", core.id,
			core.member.Version, w.version)
	}
	return true
}

// scalingGroups reads Auto Scaling groups by their names.
func (a AWS) scalingGroups(ctx context.Context, names ...string) (
	[]scalingtypes.AutoScalingGroup, error) {
	client, err := sdkClient(ctx, a, "", newAutoScaling)
	if err != nil {
		return nil, err
	}
	found := []scalingtypes.AutoScalingGroup{}
	pages := autoscaling.NewDescribeAutoScalingGroupsPaginator(client,
		&autoscaling.DescribeAutoScalingGroupsInput{AutoScalingGroupNames: names})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		found = append(found, page.AutoScalingGroups...)
	}
	return found, nil
}

// track watches the instances that the group launched since the first look, and marks
// those that left it.
func (w *coreWatch) track(members []groupMember) {
	present := map[string]groupMember{}
	for _, member := range members {
		present[member.ID] = member
	}
	for _, core := range w.cores {
		member, found := present[core.id]
		if !found {
			core.gone = true
			continue
		}
		if member != core.member {
			w.log("The group reports the instance %s as %s, %s.", core.id, member.Lifecycle,
				member.Health)
		}
		core.member = member
	}
	for _, member := range members {
		watched := slices.ContainsFunc(w.cores, func(core *watchedCore) bool {
			return core.id == member.ID
		})
		if w.known[member.ID] || watched {
			continue
		}
		w.cores = append(w.cores, &watchedCore{id: member.ID, since: w.now(), member: member})
		w.log("The group launched the instance %s of the core: %s, %s.", member.ID,
			member.Lifecycle, member.Health)
	}
}

// readStates reads the state of each watched instance from EC2. A stopped instance can
// leave the group before the next look, so the watch reads the instances that left too.
func (w *coreWatch) readStates(ctx context.Context) {
	read := "the state of the core in EC2"
	ids := []string{}
	for _, core := range w.cores {
		ids = append(ids, core.id)
	}
	states, err := w.aws.instanceStates(ctx, ids)
	if err != nil {
		if ctx.Err() == nil {
			w.warn(read, err)
		}
		return
	}
	delete(w.warned, read)
	for _, core := range w.cores {
		for _, state := range states {
			if state.ID != core.id || state == core.state {
				continue
			}
			w.log("EC2 reports the instance %s as %s.", core.id, state)
			core.state = state
		}
	}
}

// instanceStates reads the state of instances from EC2, with the reason of the state.
func (a AWS) instanceStates(ctx context.Context, ids []string) ([]instanceState, error) {
	client, err := sdkClient(ctx, a, "", newEC2)
	if err != nil {
		return nil, err
	}
	states := []instanceState{}
	pages := ec2.NewDescribeInstancesPaginator(client, &ec2.DescribeInstancesInput{
		InstanceIds: ids})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, reservation := range page.Reservations {
			for _, instance := range reservation.Instances {
				states = append(states, instanceStateOf(instance))
			}
		}
	}
	return states, nil
}

// instanceStateOf returns the state of an instance and the reason of the state.
func instanceStateOf(instance ec2types.Instance) instanceState {
	state := instanceState{ID: aws.ToString(instance.InstanceId)}
	if instance.State != nil {
		state.State = string(instance.State.Name)
	}
	if instance.StateReason != nil {
		state.Reason = aws.ToString(instance.StateReason.Code)
		state.Message = aws.ToString(instance.StateReason.Message)
	}
	return state
}

// targetHealth reads the health of each target of a target group.
func (a AWS) targetHealth(ctx context.Context, targetGroup string) ([]targetHealth, error) {
	client, err := sdkClient(ctx, a, "", newELB)
	if err != nil {
		return nil, err
	}
	answer, err := client.DescribeTargetHealth(ctx, &elb.DescribeTargetHealthInput{
		TargetGroupArn: aws.String(targetGroup)})
	if err != nil {
		return nil, a.sdkFailure(err)
	}
	targets := []targetHealth{}
	for _, one := range answer.TargetHealthDescriptions {
		target := targetHealth{}
		if one.Target != nil {
			target.ID = aws.ToString(one.Target.Id)
		}
		if one.TargetHealth != nil {
			target.State = string(one.TargetHealth.State)
			target.Reason = string(one.TargetHealth.Reason)
			target.Description = aws.ToString(one.TargetHealth.Description)
		}
		targets = append(targets, target)
	}
	return targets, nil
}

// latestConsole reads the latest console output of an instance, decoded: EC2 gives it in
// base64.
func (a AWS) latestConsole(ctx context.Context, id string) (string, error) {
	client, err := sdkClient(ctx, a, "", newEC2)
	if err != nil {
		return "", err
	}
	answer, err := client.GetConsoleOutput(ctx, &ec2.GetConsoleOutputInput{
		InstanceId: aws.String(id), Latest: aws.Bool(true)})
	if err != nil {
		return "", a.sdkFailure(err)
	}
	decoded, err := base64.StdEncoding.DecodeString(aws.ToString(answer.Output))
	if err != nil {
		return "", fmt.Errorf("decode the console of %s: %w", id, err)
	}
	return string(decoded), nil
}

// readTargets reads the health of the targets of the core from the load balancer.
func (w *coreWatch) readTargets(ctx context.Context) {
	targets, err := w.aws.targetHealth(ctx, w.targets)
	w.targetsRead = err == nil
	if err != nil {
		if ctx.Err() == nil {
			w.warn("the health of the core from the load balancer", err)
		}
		return
	}
	delete(w.warned, "the health of the core from the load balancer")
	for _, core := range w.cores {
		target := targetHealth{ID: core.id}
		for _, found := range targets {
			if found.ID == core.id {
				target = found
			}
		}
		if target != core.target {
			w.log("The load balancer reports the instance %s as %s.", core.id, target)
		}
		core.target = target
	}
}

// readConsoles reads the latest console of each instance that runs, and shows its new
// lines. An instance that just started has no console yet, and one that stopped has an
// empty console, so each instance keeps the longest console that a read gave.
func (w *coreWatch) readConsoles(ctx context.Context) {
	for _, core := range w.cores {
		if core.gone || !core.state.writes() {
			continue
		}
		read := "the console of " + core.id
		output, err := w.aws.latestConsole(ctx, core.id)
		if err != nil {
			if ctx.Err() == nil {
				w.warn(read, err)
			}
			continue
		}
		delete(w.warned, read)
		lines := consoleLines(output)
		if size(lines) < size(core.console) {
			continue
		}
		for _, line := range newLines(core.console, lines) {
			w.log("console %s: %s", core.id, line)
		}
		core.console = lines
	}
}

// publish gives the wizard what the watch saw of the newest instance.
func (w *coreWatch) publish() {
	view := CoreView{Group: w.group, Console: []string{}, Checked: w.now()}
	if len(w.cores) > 0 {
		core := w.cores[len(w.cores)-1]
		view.Instance, view.Lifecycle = core.id, core.member.Lifecycle
		view.Health, view.Target = core.member.Health, core.target.String()
		view.State = core.state.String()
		if core.gone {
			view.Lifecycle, view.Health = "left the group", ""
		}
		view.Console = tail(core.console, consoleTail)
	}
	w.show(view)
}

// judge ends the watch when an instance that the apply launched is healthy, and returns
// the failure of the first instance that fails.
func (w *coreWatch) judge() (*coreFault, bool) {
	judged := []*watchedCore{}
	for _, core := range w.cores {
		if !w.older(core) {
			judged = append(judged, core)
		}
	}
	for _, core := range judged {
		if core.target.State == "healthy" {
			w.log("The load balancer reports the instance %s of the core healthy.", core.id)
			return nil, true
		}
	}
	for _, core := range judged {
		if fault := w.failure(core); fault != nil {
			return fault, true
		}
	}
	return nil, false
}

// failure returns why an instance fails, or nil: a crash or a failed start in its console,
// an exit of the core, a replacement by the group, or a target that is not healthy after
// the grace period of the group.
func (w *coreWatch) failure(core *watchedCore) *coreFault {
	if fault := consoleFailure(core); fault != nil {
		return fault
	}
	var cause string
	switch {
	case core.state.exited():
		cause = fmt.Sprintf("started and exited: EC2 reports it as %s, because Nanos powers "+
			"the instance off when the program of the core ends", core.state)
	case core.gone:
		cause = "left the group: the group replaced it"
	case strings.HasPrefix(core.member.Lifecycle, "Terminating") ||
		core.member.Health == "Unhealthy":
		cause = fmt.Sprintf("is %s and %s in the group: the group replaces it",
			core.member.Lifecycle, core.member.Health)
	case w.targetsRead && w.now().Sub(core.since) > coreGrace:
		cause = fmt.Sprintf("is not healthy behind the load balancer %s after the watch "+
			"first saw it, past the grace period of the group",
			w.now().Sub(core.since).Round(time.Second))
	default:
		return nil
	}
	return &coreFault{core: *core, cause: cause, excerpt: tail(core.console, consoleTail)}
}

// consoleFailure returns the failure that the console of an instance shows, or nil. The
// excerpt of a crash ends a few lines after its first line; the excerpt of a failed start is
// the error of the core.
func consoleFailure(core *watchedCore) *coreFault {
	at, kind := faultAt(core.console)
	if at < 0 {
		return nil
	}
	fault := &coreFault{core: *core, kind: kind,
		excerpt: slices.Clone(core.console[max(0, at-consoleTail+4):min(len(core.console), at+4)])}
	switch kind {
	case kernelFault:
		fault.cause = "crashed: its console shows a fault of the kernel"
	case coreCrash:
		fault.cause = "crashed: its console shows that the program of the core crashed"
	case startFailed:
		fault.cause = "shows on its console that the start of the core failed"
		fault.excerpt = startError(core.console, at)
	}
	return fault
}

// coreWatch returns the watch of the core of this environment.
func (r *installRun) coreWatch() *coreWatch {
	group, _, _, _ := r.names()
	every := r.Watch
	if every <= 0 {
		every = watchEvery
	}
	return &coreWatch{aws: r.aws, group: group, targets: r.record.Outputs.TargetGroup,
		every: every, now: time.Now,
		// A whole line at a time, so that a line of the watch never joins a part of a line of
		// OpenTofu.
		say: r.out.line,
		show: func(view CoreView) {
			for index, line := range view.Console {
				view.Console[index] = r.redact.text(line)
			}
			r.showCore(view)
		}, warned: map[string]string{}}
}

// applyPhaseTwo applies phase 2 while a watch looks at the instances that the group of
// the core launches. When the watch finds that the core does not start, it interrupts the
// apply, and the step fails with what the watch saw, in minutes instead of after the 15
// minutes that OpenTofu waits for a healthy core.
func (r *installRun) applyPhaseTwo(ctx context.Context, phase phaseVars) error {
	applyCtx, stopApply := context.WithCancel(ctx)
	defer stopApply()
	watchCtx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	watch := r.coreWatch()
	found := make(chan *coreFault, 1)
	go func() {
		fault := watch.run(watchCtx)
		if fault != nil && watchCtx.Err() == nil {
			watch.log("The watch found that %s. The installer interrupts the apply of phase 2; "+
				"OpenTofu saves its state and stops.", fault.summary())
			stopApply()
		}
		found <- fault
	}()
	err := r.stack.apply(applyCtx, "phase 2", phase)
	stopWatch()
	fault := <-found
	if err != nil && fault != nil && ctx.Err() == nil {
		return fault
	}
	return err
}
