package setup

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	compute "google.golang.org/api/compute/v1"
)

// gcpCoreGrace is how long a new VM of the core may be not healthy on /livez before the watch
// stops phase 2: the initial delay of the group (300 seconds in stack/gcp/core.tf), three
// failed checks 15 seconds apart, and a margin for the boot.
const gcpCoreGrace = 6 * time.Minute

// gcpWatchFailures is how many looks in a row may fail to read the group before the watch
// gives up. A watch that cannot see stops nothing: the apply goes on, and the step that
// reaches the dashboard checks the core.
const gcpWatchFailures = 4

// gcpConsoleFaults are the lines of the serial port with which the core on Google Cloud says
// that it stands by instead of starting the control plane: it answers /livez, so the group
// would keep it, but it serves nothing.
var gcpConsoleFaults = []*regexp.Regexp{
	regexp.MustCompile(`msg="the core cannot read its settings"`),
	regexp.MustCompile(`msg="the metadata server does not answer"`),
}

// gcpWatchedCore is a VM of the group of the core that phase 2 launched.
type gcpWatchedCore struct {
	name string
	id   uint64
	// since is when the watch first saw it.
	since time.Time
	// status, action and health are what the group reports of it.
	status, action, health string
	// ran means that its status was RUNNING once.
	ran bool
	// next is the byte of the serial port that the next read starts at, output the text
	// read, and console its lines.
	next    int64
	output  string
	console []string
	// recreated is why the group recreated or removed it, or "".
	recreated string
}

// gcpWatch looks at the group of the core while phase 2 runs: the state and the health of
// each new VM, and its serial port, whose lines it shows.
type gcpWatch struct {
	run     *gcpRun
	service *compute.Service
	group   string
	zone    string
	grace   time.Duration
	// known holds the VMs at the first look that read the group, nil until then. They are of
	// an apply before this one.
	known  map[string]bool
	cores  []*gcpWatchedCore
	failed int
	warned map[string]string
	// appliedAt is when the apply ended, zero before. A group whose VMs are all known and
	// healthy then runs its core, as a phase 2 that changes nothing leaves it.
	appliedAt time.Time
}

// coreWatch returns the watch of the group of the core of this environment.
func (r *gcpRun) coreWatch(ctx context.Context) (*gcpWatch, error) {
	service, err := r.compute(ctx)
	if err != nil {
		return nil, err
	}
	zone := r.record.Outputs.CoreZone
	if zone == "" {
		return nil, fmt.Errorf("the record has no zone of the core: run the installation " +
			"from its first step")
	}
	return &gcpWatch{run: r, service: service, group: r.homePrefix(), zone: zone,
			grace: cmp.Or(r.GCPInstaller.coreGrace, gcpCoreGrace), warned: map[string]string{}},
		nil
}

// during runs the apply while the watch looks at the group. When the watch finds that the
// core does not start, it interrupts the apply, which saves its state, and returns why.
// After an apply that passed it waits until a new core is healthy, or it fails.
func (w *gcpWatch) during(ctx context.Context, apply func(context.Context) error) error {
	applyCtx, stopApply := context.WithCancel(ctx)
	defer stopApply()
	watchCtx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	ended := make(chan struct{})
	found := make(chan error, 1)
	go func() {
		fault := w.watch(watchCtx, ended)
		if fault != nil && watchCtx.Err() == nil {
			w.log("The watch found that %v The installer interrupts the apply of phase 2; "+
				"OpenTofu saves its state and stops.", firstLine(fault))
			stopApply()
		}
		found <- fault
	}()
	err := apply(applyCtx)
	if err != nil {
		stopWatch()
		if fault := <-found; fault != nil && ctx.Err() == nil {
			return fault
		}
		return err
	}
	close(ended)
	return <-found
}

// firstLine is the first line of the text of an error.
func firstLine(err error) string {
	text, _, _ := strings.Cut(err.Error(), "\n")
	return text
}

func (w *gcpWatch) log(format string, args ...any) {
	w.run.out.line(fmt.Sprintf(format, args...))
}

// watch looks at the group every pause until a new core is healthy, a core fails, the
// watch cannot read the group, or ctx ends. ended closes when the apply passed.
func (w *gcpWatch) watch(ctx context.Context, ended <-chan struct{}) error {
	for {
		done, err := w.look(ctx)
		if err != nil || done {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ended:
			w.appliedAt, ended = time.Now(), nil
		case <-time.After(w.run.wait()):
		}
	}
}

// look reads the group, the new VMs and their serial ports once, and judges them.
func (w *gcpWatch) look(ctx context.Context) (bool, error) {
	members, err := w.members(ctx)
	if ctx.Err() != nil {
		return true, nil
	}
	if err != nil {
		w.failed++
		w.warn("the group "+w.group, err)
		if w.failed < gcpWatchFailures {
			return false, nil
		}
		w.log("The installer stops watching the core after %d failed reads of the group %s in "+
			"a row. The apply goes on, and the next step asks the dashboard.", w.failed, w.group)
		return true, nil
	}
	w.failed = 0
	if w.known == nil {
		w.remember(members)
	}
	w.track(members)
	w.readConsoles(ctx)
	w.publish()
	return w.judge(members)
}

// members lists the VMs of the group. A group that the apply has not made yet has none.
func (w *gcpWatch) members(ctx context.Context) ([]*compute.ManagedInstance, error) {
	answer, err := w.service.InstanceGroupManagers.ListManagedInstances(w.run.vars.Project,
		w.zone, w.group).Context(ctx).Do()
	if googleStatus(err) == http.StatusNotFound {
		return []*compute.ManagedInstance{}, nil
	}
	if err != nil {
		return nil, err
	}
	return answer.ManagedInstances, nil
}

// warn shows the error of a read once, until it changes.
func (w *gcpWatch) warn(read string, err error) {
	text := fmt.Sprintf("The installer could not read %s: %v", read, err)
	if w.warned[read] != text {
		w.warned[read] = text
		w.log("%s", text)
	}
}

// remember holds the VMs of the group at the first look: an apply before this one made them.
func (w *gcpWatch) remember(members []*compute.ManagedInstance) {
	w.known = map[string]bool{}
	names := []string{}
	for _, member := range members {
		w.known[member.Name] = true
		names = append(names, member.Name)
	}
	w.log("The installer watches the group %s in %s: it stops the apply when a new VM of the "+
		"core shows a fault on its serial port, stops, is recreated, or is not healthy on "+
		"/livez after %s. VMs of the group before the apply: %s.", w.group, w.zone, w.grace,
		cmp.Or(strings.Join(names, ", "), "none"))
}

// track adds the new VMs and updates what the group reports of each.
func (w *gcpWatch) track(members []*compute.ManagedInstance) {
	seen := map[string]bool{}
	for _, member := range members {
		seen[member.Name] = true
		if w.known[member.Name] {
			continue
		}
		core := w.core(member)
		if core.id != 0 && member.Id != 0 && member.Id != core.id && core.recreated == "" {
			core.recreated = "was recreated by the group"
		}
		core.status, core.action = member.InstanceStatus, member.CurrentAction
		core.health = healthOf(member)
		core.ran = core.ran || core.status == "RUNNING"
	}
	for _, core := range w.cores {
		if !seen[core.name] && core.recreated == "" {
			core.recreated = "left the group: the group deleted it"
		}
	}
}

// core returns the watched VM of a member, which it adds the first time.
func (w *gcpWatch) core(member *compute.ManagedInstance) *gcpWatchedCore {
	for _, core := range w.cores {
		if core.name == member.Name {
			return core
		}
	}
	core := &gcpWatchedCore{name: member.Name, id: member.Id, since: time.Now()}
	w.cores = append(w.cores, core)
	w.log("The group launched the VM %s of the core.", member.Name)
	return core
}

// healthOf is the health of a VM on the health check of the group, UNKNOWN before the first
// check.
func healthOf(member *compute.ManagedInstance) string {
	for _, health := range member.InstanceHealth {
		if health.DetailedHealthState != "" {
			return health.DetailedHealthState
		}
	}
	return "UNKNOWN"
}

// readConsoles reads the new part of the serial port of each new VM and shows its new lines.
func (w *gcpWatch) readConsoles(ctx context.Context) {
	for _, core := range w.cores {
		if core.recreated != "" || !core.ran {
			continue
		}
		read := "the serial port of " + core.name
		output, err := w.service.Instances.GetSerialPortOutput(w.run.vars.Project, w.zone,
			core.name).Start(core.next).Context(ctx).Do()
		if err != nil {
			if ctx.Err() == nil {
				w.warn(read, err)
			}
			continue
		}
		delete(w.warned, read)
		if output.Start < core.next {
			core.output = ""
		}
		core.next = output.Next
		core.output += output.Contents
		lines := consoleLines(core.output)
		for _, line := range newLines(core.console, lines) {
			w.log("serial port %s: %s", core.name, line)
		}
		core.console = lines
	}
}

// publish gives the wizard what the watch saw of the newest VM.
func (w *gcpWatch) publish() {
	view := CoreView{Group: w.group, Console: []string{}, Checked: time.Now()}
	if len(w.cores) > 0 {
		core := w.cores[len(w.cores)-1]
		view.Instance, view.Lifecycle = core.name, core.action
		view.Health, view.State = core.health, core.status
		view.Console = tail(core.console, consoleTail)
		for index, line := range view.Console {
			view.Console[index] = w.run.redact.text(line)
		}
	}
	w.run.showCore(view)
}

// judge ends the watch when a new VM is healthy, or after an apply that made none
// (afterApply). It returns the failure of the first new VM that fails.
func (w *gcpWatch) judge(members []*compute.ManagedInstance) (bool, error) {
	for _, core := range w.cores {
		if core.recreated == "" && core.health == "HEALTHY" {
			w.log("The group reports the VM %s of the core healthy on /livez.", core.name)
			return true, nil
		}
	}
	for _, core := range w.cores {
		if fault := w.failure(core); fault != nil {
			return true, fault
		}
	}
	if w.appliedAt.IsZero() || len(w.cores) > 0 {
		return false, nil
	}
	return w.afterApply(members)
}

// afterApply judges a group in which the apply launched no VM: it runs its core when each VM
// is healthy, and fails when it has none healthy after the grace.
func (w *gcpWatch) afterApply(members []*compute.ManagedInstance) (bool, error) {
	if len(members) > 0 && !slices.ContainsFunc(members,
		func(member *compute.ManagedInstance) bool { return healthOf(member) != "HEALTHY" }) {
		w.log("The apply launched no VM, and the group reports its core healthy on /livez.")
		return true, nil
	}
	if waited := time.Since(w.appliedAt); waited > w.grace {
		return true, fmt.Errorf("the group %s has no healthy VM of the core %s after the "+
			"apply: it has %d VMs. Read its VMs in the console of Compute Engine, then run "+
			"the installation again", w.group, waited.Round(time.Second), len(members))
	}
	return false, nil
}

// failure returns why a new VM of the core fails, or nil.
func (w *gcpWatch) failure(core *gcpWatchedCore) error {
	at, kind := faultAt(core.console)
	cause := ""
	switch {
	case at >= 0:
		cause = serialFault(kind)
	case gcpStandsBy(core.console) >= 0:
		at = gcpStandsBy(core.console)
		cause = "stands by: its serial port shows that the core cannot start the control plane"
	case core.recreated != "":
		cause = core.recreated
	case core.ran && slices.Contains([]string{"STOPPING", "STOPPED", "TERMINATED"},
		core.status):
		cause = "started and stopped: Compute Engine reports it as " + core.status +
			", because Nanos powers the VM off when the program of the core ends"
	case time.Now().Sub(core.since) > w.grace:
		cause = fmt.Sprintf("is %s on /livez %s after the watch first saw it", core.health,
			time.Now().Sub(core.since).Round(time.Second))
	default:
		return nil
	}
	return gcpCoreFault{core: *core, cause: cause, kind: kind, at: at}
}

// gcpStandsBy returns the index of the first line with which the core says that it stands
// by, or -1.
func gcpStandsBy(lines []string) int {
	for index, line := range lines {
		for _, pattern := range gcpConsoleFaults {
			if pattern.MatchString(line) {
				return index
			}
		}
	}
	return -1
}

// serialFault says what a fault of the serial port shows.
func serialFault(kind faultKind) string {
	switch kind {
	case kernelFault:
		return "crashed: its serial port shows a fault of the kernel"
	case coreCrash:
		return "crashed: its serial port shows that the program of the core crashed"
	}
	return "shows on its serial port that the start of the core failed"
}

// gcpCoreFault is why the core does not start, with an excerpt of its serial port.
type gcpCoreFault struct {
	core  gcpWatchedCore
	cause string
	kind  faultKind
	// at is the line of the serial port that shows the fault, or -1.
	at int
}

func (f gcpCoreFault) Error() string {
	var text strings.Builder
	fmt.Fprintf(&text, "the core does not start: the VM %s %s.", f.core.name, f.cause)
	excerpt := f.excerpt()
	if len(excerpt) == 0 {
		text.WriteString(" Its serial port is empty.\n")
	} else {
		text.WriteString(" Its serial port:\n")
		for _, line := range excerpt {
			fmt.Fprintf(&text, "  %s\n", line)
		}
	}
	fmt.Fprintf(&text, "The group reports it %s, %s and %s. ", f.core.status,
		cmp.Or(f.core.action, "NONE"), f.core.health)
	if f.kind == kernelFault {
		text.WriteString("The kernel of the image does not boot on this machine type. ")
	}
	text.WriteString("The next run first returns the group to the image of the last phase 2 " +
		"that passed, when there is one")
	return text.String()
}

// excerpt is the part of the serial port that names the fault: the error of a failed start,
// some lines around another fault, or the last lines.
func (f gcpCoreFault) excerpt() []string {
	lines := f.core.console
	switch {
	case f.at < 0:
		return tail(lines, consoleTail)
	case f.kind == startFailed:
		return startError(lines, f.at)
	}
	return slices.Clone(lines[max(0, f.at-consoleTail+4):min(len(lines), f.at+4)])
}
