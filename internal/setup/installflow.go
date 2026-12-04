package setup

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/setup/stack"
)

var (
	networkIDPattern = regexp.MustCompile(`^vpc-[0-9a-f]+$`)
	subnetIDPattern  = regexp.MustCompile(`^subnet-[0-9a-f]+$`)
	groupIDPattern   = regexp.MustCompile(`^sg-[0-9a-f]+$`)
)

// installRun is one run of the installer or of the removal.
type installRun struct {
	*Installer
	in      InstallInput
	vars    HomeVars
	home    stackHome
	aws     AWS
	record  installRecord
	out     *lineWriter
	redact  redactor
	stack   homeStack
	program program
	// release is the version that the run deploys: of the release of this binary, or of
	// the checkout. manifest is the manifest of that release, or nil for a build from a
	// checkout. zone is the availability zone of the first subnet, where ops writes the
	// snapshot.
	release  string
	manifest *release.Manifest
	zone     string
	account  string
	// app is the application pack of the release or of the checkout.
	app pack.Pack
	// showCore gets what the watch of phase 2 sees of the core.
	showCore func(CoreView)
	// output keeps the end of what the step that runs printed.
	output *stepOutput
}

// complete gives a report that lacks a function one that does nothing.
func (report *Report) complete() {
	if report.Step == nil {
		report.Step = func(int, string) {}
	}
	if report.Line == nil {
		report.Line = func(string) {}
	}
	if report.Plan == nil {
		report.Plan = func(PlanSummary) {}
	}
	if report.Core == nil {
		report.Core = func(CoreView) {}
	}
}

func (i *Installer) begin(in InstallInput, report *Report) (*installRun, error) {
	report.complete()
	home, err := i.home(in.Env)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(home.dir, 0o700); err != nil {
		return nil, fmt.Errorf("create the directory of the environment %s: %w", home.dir, err)
	}
	if err := os.Chmod(home.dir, 0o700); err != nil {
		return nil, fmt.Errorf("make %s readable only by you: %w", home.dir, err)
	}
	saved, _, err := ReadHomeVars(home.vars())
	if err != nil {
		return nil, err
	}
	record, err := readRecord(home.record())
	if err != nil {
		return nil, err
	}
	vars := merge(in, saved)
	r := &installRun{Installer: i, in: in, vars: vars, home: home, record: record,
		redact: secretsOf(vars), showCore: report.Core}
	r.record.Env = in.Env
	r.output = &stepOutput{}
	r.out = &lineWriter{redact: r.redact, send: func(line string) {
		r.output.add(line)
		report.Line(line)
	}}
	r.aws = AWS{Profile: in.Profile, Region: vars.Region, Env: in.Env, SDK: i.SDK}
	if in.Keys != nil {
		r.aws.Keys = watchedKeys{Keys: in.Keys, live: r.redact.live}
	}
	r.stack = homeStack{home: home, env: in.Env, session: r.aws, files: stack.AWS,
		varsFile: home.vars(), guard: guardPlan, out: r.out, redact: r.redact,
		planned: report.Plan}
	r.program = program{out: r.out, redact: r.redact}
	return r, nil
}

func (r *installRun) log(format string, args ...any) {
	fmt.Fprintf(r.out, format+"\n", args...)
}

func (r *installRun) save() error { return writeRecord(r.home.record(), r.record) }

// steps runs the steps in order and stops at the first that fails. A step that a run
// before finished checks that its result still exists and then does nothing again.
func (r *installRun) steps(ctx context.Context, report Report, titles []string,
	steps []func(context.Context) error) error {
	defer r.out.Flush()
	for index, step := range steps {
		report.Step(index, titles[index])
		r.output.reset()
		r.log("== Step %d of %d: %s", index+1, len(steps), titles[index])
		if err := r.runStep(ctx, report, step); err != nil {
			r.explainDenials(ctx, err)
			r.out.Flush()
			return r.redact.err(fmt.Errorf("step %d of %d (%s) failed: %w. Run it again to "+
				"continue from this step", index+1, len(steps), titles[index], err))
		}
	}
	return nil
}

// runStep runs one step with a sign-in that works. Before the step it renews the keys of
// the sign-in, or checks the profile. When the credentials ended during the step, it renews
// them and runs the step again. When only the person can renew the sign-in, before or
// during the step, it waits for a new sign-in first.
func (r *installRun) runStep(ctx context.Context, report Report,
	step func(context.Context) error) error {
	if err := r.workingSignIn(ctx, report); err != nil {
		return err
	}
	err := step(ctx)
	if err == nil || !signInEnded(err) {
		return err
	}
	r.log("AWS refused the credentials of the step: %v. The step runs again with new ones.", err)
	if keys, ok := r.aws.Keys.(renewable); ok {
		keys.Invalidate()
	}
	if err := r.workingSignIn(ctx, report); err != nil {
		return err
	}
	return step(ctx)
}

// workingSignIn checks the sign-in, and waits for a new one when it has ended.
func (r *installRun) workingSignIn(ctx context.Context, report Report) error {
	err := r.checkSignIn(ctx)
	if errors.Is(err, ErrNeedsLogin) {
		return r.signInAgain(ctx, report, err)
	}
	return err
}

// checkSignIn checks that the sign-in works: keys that last for one more program, or a
// profile whose session answers.
func (r *installRun) checkSignIn(ctx context.Context) error {
	if r.aws.usesKeys() {
		_, err := r.aws.retrieve(ctx)
		return err
	}
	_, err := r.aws.WhoAmI(ctx)
	return err
}

// signInAgain waits until the person signed in again, and checks the new sign-in. ended is
// the error that showed the end of the old one.
func (r *installRun) signInAgain(ctx context.Context, report Report, ended error) error {
	if report.SignIn == nil {
		return fmt.Errorf("%w: %v. %s", ErrNeedsLogin, ended, r.signInAdvice())
	}
	r.log("The AWS sign-in ended: %v. Sign in again; the step goes on after it.", ended)
	if err := report.SignIn(ctx); err != nil {
		return err
	}
	if err := r.checkSignIn(ctx); err != nil {
		return err
	}
	r.log("Signed in again. The step goes on.")
	return nil
}

// signInAdvice says how to sign in again before the next run.
func (r *installRun) signInAdvice() string {
	if r.aws.usesKeys() {
		return "Sign in again, then run the installation again: it goes on from this step"
	}
	return fmt.Sprintf("Sign in to the profile %s again, with Sign in of the wizard or with "+
		"the tool that gives the profile its credentials, and run it again", r.aws.Profile)
}

// expiredSignIn matches the errors of AWS and of the programs that call it when the
// credentials of a sign-in have ended. A narrow list: another failure stops the step.
var expiredSignIn = regexp.MustCompile(`ExpiredToken|security token included in the ` +
	`request is expired|SSO session associated with this profile has expired|Token has ` +
	`expired and refresh failed|` + regexp.QuoteMeta(ErrNeedsLogin.Error()))

// signInEnded reports whether a step failed because the sign-in ended.
func signInEnded(err error) bool {
	return errors.Is(err, ErrNeedsLogin) || expiredSignIn.MatchString(err.Error())
}

// Install creates the home of the control plane on AWS and starts the control plane. Each
// step can run again: a run after a failure continues where the last one stopped.
func (i *Installer) Install(ctx context.Context, in InstallInput, report Report) (
	InstallResult, error) {
	r, err := i.begin(in, &report)
	if err != nil {
		return InstallResult{}, err
	}
	// A new installation makes a new database: the final snapshot of a removal before it
	// stays in RDS, and the record no longer names it.
	r.record.FinalSnapshot = ""
	err = r.steps(ctx, report, InstallSteps, []func(context.Context) error{r.preflight,
		r.checkInputs, r.phaseOne, r.checkIdentity, r.pushRunner, r.pushApplication,
		r.buildCore, r.bootstrap, r.snapshotBeforeUpgrade, r.applyDatabaseParameters,
		r.phaseTwo, r.checkHealth, r.pruneImages})
	if err != nil {
		return InstallResult{}, err
	}
	r.record.Installed, r.record.UpgradeSnapshot = true, ""
	if err := r.save(); err != nil {
		return InstallResult{}, err
	}
	result := r.result()
	r.log("The control plane runs at %s.", result.DashboardURL)
	r.log("Open the dashboard: it sends you to the sign-in. Username %s, or %s for the "+
		"approver. To copy the password of the admin: %s", result.AdminEmail,
		result.ApproverEmail, passwordCommand(r.in.Env, "admin"))
	r.log("It costs about %.2f USD each week until you remove it.", result.WeeklyUSD)
	r.out.Flush()
	return result, nil
}

func (r *installRun) result() InstallResult {
	outputs := r.record.Outputs
	return InstallResult{DashboardURL: outputs.CoreURL, KeycloakURL: outputs.IDPURL,
		AdminEmail: outputs.AdminEmail, ApproverEmail: outputs.ApproverEmail,
		Directory: r.home.dir, WeeklyUSD: weeklyPrice(r.vars)}
}

// session checks the names, the sign-in and the account. The log names the role of the
// sign-in, not the person.
func (r *installRun) session(ctx context.Context) error {
	if err := r.aws.Validate(); err != nil {
		return err
	}
	identity, err := r.aws.WhoAmI(ctx)
	if errors.Is(err, ErrNeedsLogin) {
		return fmt.Errorf("%w. %s", err, r.signInAdvice())
	}
	if err != nil {
		return err
	}
	if !accountPattern.MatchString(identity.Account) {
		return fmt.Errorf("%s gave the account %q, which is not an AWS account ID",
			r.aws.SignInName(), identity.Account)
	}
	r.account = identity.Account
	r.log("Signed in to the account %s as %s, in %s.", identity.Account, RoleOf(identity.Arn),
		r.aws.Region)
	return nil
}

var accountPattern = regexp.MustCompile(`^[0-9]{12}$`)

// preflight checks the session, the tools and what the run deploys: the release of this
// binary, or a checkout that the person gave for development.
func (r *installRun) preflight(ctx context.Context) error {
	if err := r.session(ctx); err != nil {
		return err
	}
	var err error
	if r.in.Source == "" {
		err = r.preflightRelease()
	} else {
		err = r.preflightCheckout(ctx)
	}
	if err != nil {
		return err
	}
	if err := r.chooseTofu(ctx); err != nil {
		return err
	}
	return r.checkDowngrade()
}

// chooseTofu chooses the OpenTofu of the run, downloads it when a release build needs it,
// and names it in the log.
func (r *installRun) chooseTofu(ctx context.Context) error {
	program, err := r.opentofu().Find(ctx, r.out)
	if err != nil {
		return err
	}
	r.stack.opentofu = program
	return nil
}

// checkDowngrade refuses to replace the core that runs with the core of an older release,
// unless the person confirmed it. Two releases without a known order, such as dev builds,
// pass.
func (r *installRun) checkDowngrade() error {
	running := r.record.runningRelease()
	order, known := release.Compare(r.release, running)
	if !known || order >= 0 {
		return nil
	}
	if !r.in.Downgrade {
		return fmt.Errorf("this run deploys %s, which is older than %s, the control plane "+
			"that runs. %s To go back to %s anyway, confirm the downgrade: --allow-downgrade, "+
			"or the box on the review of the wizard. Otherwise use the app or the program "+
			"of %s or newer", r.release, running, downgradeRisk, r.release, running)
	}
	r.log("The run goes back from %s to %s, as you confirmed. %s", running, r.release,
		downgradeRisk)
	return nil
}

// preflightCheckout checks the tools of a build from a checkout and reads its release and
// its pack.
func (r *installRun) preflightCheckout(ctx context.Context) error {
	if missing := Missing(InstallChecks(true, r.opentofu())); len(missing) > 0 {
		return fmt.Errorf("this machine lacks %s: `clanker setup` shows how to install each",
			strings.Join(missing, ", "))
	}
	source, err := openCheckout(r.in.Source)
	if err != nil {
		return err
	}
	if r.release, err = source.release(ctx, r.program); err != nil {
		return err
	}
	if r.app, err = source.pack(); err != nil {
		return err
	}
	r.vars.Application = r.app.Name
	if r.Version != "dev" && r.Version != "" && r.Version != r.release {
		return fmt.Errorf("the checkout %s is at %s, and this program is %s: the home stack "+
			"of this program must match the control plane that the checkout builds. Check "+
			"out %s, or run the program of %s", source.dir, r.release, r.Version, r.Version,
			r.release)
	}
	r.log("The checkout %s is at %s. The runner, the core and the application are built "+
		"from it, an option for development.", source.dir, r.release)
	return nil
}

// checkInputs checks the network, the zone, the tags and the kernel, and writes
// home.tfvars.
func (r *installRun) checkInputs(ctx context.Context) error {
	if err := r.checkNetwork(ctx); err != nil {
		return err
	}
	zone, err := r.aws.PublicZone(ctx, r.vars.ZoneID)
	if err != nil {
		return err
	}
	if !zone.Delegated {
		return fmt.Errorf("the zone %s (%s) cannot hold the names: %s", zone.Name, zone.ID,
			zone.Reason)
	}
	r.log("The names go into the zone %s: src-%s.%s and src-%s-idp.%s.", zone.Name, r.in.Env,
		zone.Name, r.in.Env, zone.Name)
	if err := r.checkNanos(); err != nil {
		return err
	}
	if err := r.checkTags(ctx); err != nil {
		return err
	}
	if err := r.checkModel(ctx); err != nil {
		return err
	}
	if err := r.checkRoom(ctx, zone); err != nil {
		return err
	}
	if err := WriteHomeVars(r.home.vars(), r.vars); err != nil {
		return err
	}
	r.log("The inputs are in %s, which only you can read.", r.home.vars())
	return nil
}

// checkNetwork checks that the subnets are subnets of the network in two zones or more,
// the security group of a router, when there is one, and the access ranges. Then it tests
// the path from this machine into the network, which never stops the run.
func (r *installRun) checkNetwork(ctx context.Context) error {
	v := r.vars
	if err := checkNetworkIDs(v, r.aws.Profile); err != nil {
		return err
	}
	if err := r.checkSubnets(ctx); err != nil {
		return err
	}
	if err := r.checkRouterGroup(ctx); err != nil {
		return err
	}
	for _, line := range r.aws.probeNetwork(ctx, r.Dial, v.Network, v.Subnets).lines() {
		r.log("%s", line)
	}
	r.logClusterReach(ctx)
	return nil
}

// logClusterReach reports the path from this machine to the API server of the cluster of
// an environment that has one (#398). It never stops the run: a run can be what opens the
// path, with a new access range that the next platform update admits. The removal stops
// instead when it needs the path (CheckClusterReach).
func (r *installRun) logClusterReach(ctx context.Context) {
	result, err := r.aws.probeCluster(ctx, r.Dial, r.in.Env)
	if err != nil {
		r.log("The test from this machine to the API server of the cluster did not run: %v.",
			err)
		return
	}
	if !result.found {
		return
	}
	for _, line := range result.lines() {
		r.log("%s", line)
	}
}

// checkNetworkIDs checks the IDs of the network and of the subnets, and the access ranges,
// before they go into a command line.
func checkNetworkIDs(v HomeVars, profile string) error {
	if !networkIDPattern.MatchString(v.Network) || len(v.Subnets) < zonesNeeded {
		return fmt.Errorf("choose the network: a VPC and %d private subnets or more. "+
			"`clanker discover --profile %s` proposes them", zonesNeeded, profile)
	}
	for _, subnet := range v.Subnets {
		if !subnetIDPattern.MatchString(subnet) {
			return fmt.Errorf("%q is not the ID of a subnet", subnet)
		}
	}
	return checkAccessCIDRs(v.AccessCIDRs)
}

// checkSubnets checks that the subnets are in the network, in two zones or more.
func (r *installRun) checkSubnets(ctx context.Context) error {
	v := r.vars
	subnets, err := r.aws.describeSubnets(ctx, v.Subnets)
	if err != nil {
		return fmt.Errorf("read the subnets: %w", err)
	}
	zones := map[string]bool{}
	for _, subnet := range subnets {
		id, network := aws.ToString(subnet.SubnetId), aws.ToString(subnet.VpcId)
		if network != v.Network {
			return fmt.Errorf("the subnet %s is in %s, not in %s", id, network, v.Network)
		}
		zone := aws.ToString(subnet.AvailabilityZone)
		zones[zone] = true
		if id == v.Subnets[0] {
			r.zone = zone
		}
	}
	if len(subnets) != len(v.Subnets) || len(zones) < zonesNeeded {
		return fmt.Errorf("the subnets are in %d availability zones: the database needs %d",
			len(zones), zonesNeeded)
	}
	r.log("The network %s with the subnets %s in %d zones. The load balancer admits the "+
		"address ranges of the network.", v.Network, strings.Join(v.Subnets, ", "), len(zones))
	if len(v.AccessCIDRs) > 0 {
		r.log("It admits the access ranges %s too.", strings.Join(v.AccessCIDRs, ", "))
	}
	return nil
}

// checkRouterGroup checks that the security group of a router, when one is given, is in
// the network. The control plane does not need a router.
func (r *installRun) checkRouterGroup(ctx context.Context) error {
	v := r.vars
	if v.RouterGroup == "" {
		return nil
	}
	if !groupIDPattern.MatchString(v.RouterGroup) {
		return fmt.Errorf("%q is not the ID of a security group", v.RouterGroup)
	}
	groups, err := r.aws.describeGroups(ctx, []string{v.RouterGroup})
	if err != nil {
		return fmt.Errorf("read the security group of the router: %w", err)
	}
	if len(groups) != 1 || aws.ToString(groups[0].VpcId) != v.Network {
		return fmt.Errorf("the security group %s of the router is not in %s: give the group "+
			"of a router in this network, or none", v.RouterGroup, v.Network)
	}
	r.log("The load balancer admits the security group %s of a router too.", v.RouterGroup)
	return nil
}

// checkAccessCIDRs checks that each access range is an IPv4 range without host bits.
func checkAccessCIDRs(ranges []string) error {
	for _, text := range ranges {
		parsed, err := netip.ParsePrefix(text)
		if err != nil || !parsed.Addr().Is4() || parsed.Masked() != parsed {
			return fmt.Errorf("the access range %q is not an IPv4 address range without host "+
				"bits, such as 10.8.0.0/16", text)
		}
	}
	return nil
}

// checkNanos takes the kernel of the release, or DefaultNanos for a build from a checkout,
// when none is chosen, and checks the version.
func (r *installRun) checkNanos() error {
	if r.in.Nanos == "" {
		r.in.Nanos = releaseNanos(r.manifest)
	}
	if !nanosVersionPattern.MatchString(r.in.Nanos) {
		return fmt.Errorf("the Nanos version %q is not valid: use the version of a release, "+
			"for example %s", r.in.Nanos, DefaultNanos)
	}
	return nil
}

// checkRoom runs the preflight of the account and stops the run when the addresses, a
// quota or a name does not fit.
func (r *installRun) checkRoom(ctx context.Context, zone Zone) error {
	found, err := r.aws.preflight(ctx, preflightInput{env: r.in.Env, account: r.account,
		subnets: r.vars.Subnets, zoneID: zone.ID, zoneName: zone.Name,
		state: r.home.state()})
	if err != nil {
		return err
	}
	for _, line := range found.lines() {
		r.log("%s", line)
	}
	if len(found.Blocked) > 0 {
		return fmt.Errorf("the account has no room for the run: %s",
			strings.Join(found.Blocked, "; "))
	}
	return nil
}

// checkTags checks the required tags before anything is created: each one has a value, the
// tag policy of the organization allows it, and a dry run of a launch with them names no
// tag that the input lacks.
func (r *installRun) checkTags(ctx context.Context) error {
	for key, value := range r.vars.Tags {
		if strings.TrimSpace(key) == "" || value == "" {
			return fmt.Errorf("the required tag %q has no value: give one, or remove the tag", key)
		}
	}
	r.log("The required tags: %s. Their values are not shown.",
		strings.Join(slices.Sorted(maps.Keys(r.vars.Tags)), ", "))
	if err := r.checkTagPolicy(ctx); err != nil {
		return err
	}
	return r.checkLaunchTags(ctx)
}

// checkTagPolicy stops the run when the effective tag policy of the organization refuses a
// key or a value of the required tags on a resource type: AWS would refuse the resource in
// the middle of the home stack. A policy that cannot be read does not stop the run; the dry
// run of a launch checks the tags alone.
func (r *installRun) checkTagPolicy(ctx context.Context) error {
	policy := r.aws.TagPolicy(ctx)
	if !policy.Known {
		r.log("%s.", policy.Note)
		return nil
	}
	refused, reported := policy.Check(r.vars.Tags)
	for _, line := range reported {
		r.log("%s. AWS does not enforce it: it accepts the tag and reports the resources "+
			"as noncompliant.", line)
	}
	if len(refused) > 0 {
		return fmt.Errorf("%s. Change the tags on Names and tags", strings.Join(refused, "; "))
	}
	if len(policy.Rules) == 0 {
		r.log("No tag policy of the organization applies to this account.")
		return nil
	}
	r.log("The tag policy of the organization allows the required tags.")
	return nil
}

// checkLaunchTags checks the required tags with a dry run of a launch. A rule that names a
// tag that the input lacks stops the run. A refusal for another reason does not: the dry
// run uses a public image, which a rule of the organization can refuse by itself.
func (r *installRun) checkLaunchTags(ctx context.Context) error {
	check, err := r.aws.CheckLaunch(ctx, r.account, r.vars.Subnets[0], r.vars.Tags)
	r.logReasons(check.Denial)
	switch {
	case err != nil:
		r.log("The dry run of a launch did not answer, so the tags are not checked: %v", err)
	case check.Allowed:
		r.log("A dry run of a launch of the core with these tags is allowed.")
	default:
		missing := []string{}
		for _, key := range check.RequiredTags {
			if _, given := r.vars.Tags[key]; !given {
				missing = append(missing, key)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("the organization requires the tags %s on a launch: add them "+
				"with their values", strings.Join(missing, ", "))
		}
		r.log("A dry run of a launch was refused, and the tags are not the reason: %s. The "+
			"installation goes on; the start of the core in phase 2 can fail for it.",
			check.Reason)
	}
	return nil
}

// phaseOne applies the home stack with the inputs of phase 2 of the last apply that
// passed, so that a run after an installation keeps the core. After a phase 2 that failed,
// the record has no inputs of phase 2, and this apply removes what that phase 2 made: a
// core that did not start, for example with a kernel that does not boot.
func (r *installRun) phaseOne(ctx context.Context) error {
	if err := r.stack.prepare(ctx); err != nil {
		return err
	}
	phase, err := r.keepCore(ctx)
	if err != nil {
		return err
	}
	phase.RunnerTag = r.appliedRunnerTag(phase)
	if err := r.stack.apply(ctx, "phase 1", phase); err != nil {
		return err
	}
	return r.readOutputs(ctx)
}

// appliedRunnerTag returns the tag of the runner image that the last phase 2 applied, which
// the lifecycle policy of its repository keeps. A record of an earlier version names none:
// the runner of the record has it while its digest is the applied one.
func (r *installRun) appliedRunnerTag(phase phaseVars) string {
	if phase.RunnerTag == "" && phase.RunnerDigest != "" &&
		phase.RunnerDigest == r.record.Runner.Digest {
		return r.record.Runner.Release
	}
	return phase.RunnerTag
}

// keepCore returns the inputs of phase 1. When the record shows a core and the load
// balancer reports it healthy, phase 1 keeps its group on the version of the launch
// template that it runs. The stack of a new release can change the launch template, such as
// its user data or its tags: without this, phase 1 would replace the core with the old image
// and the new template, and phase 2 would replace it again. The old core would also start
// again on settings of the new release that phase 1 wrote, which it may not read. Now phase
// 2 replaces the core once. A core that is not healthy, such as after a phase 2 that failed,
// is not kept: phase 1 returns the group to the image of the last phase 2 that passed.
func (r *installRun) keepCore(ctx context.Context) (phaseVars, error) {
	phase := r.record.Applied
	group := r.record.Outputs.AutoScalingGroup
	if phase.CoreImage == "" || group == "" {
		return phase, nil
	}
	groups, err := r.aws.scalingGroups(ctx, group)
	if err != nil {
		return phase, fmt.Errorf("read the group %s of the core before phase 1: %w", group, err)
	}
	if len(groups) != 1 {
		return phase, nil
	}
	health, err := r.healthOf(ctx, groups[0])
	if err != nil {
		return phase, err
	}
	if health.current() == "" || !templateNumber.MatchString(health.version) {
		r.log("The load balancer reports no healthy core of version %s of the launch template "+
			"of the group %s, so phase 1 does not keep that version.", health.version, group)
		return phase, nil
	}
	phase.KeptTemplate = health.version
	r.log("Phase 1 keeps the core as it runs: the group %s stays on version %s of the "+
		"launch template. Phase 2 replaces the core.", group, health.version)
	return phase, nil
}

// templateNumber matches a version of a launch template by its number, not $Latest or
// $Default.
var templateNumber = regexp.MustCompile(`^[1-9][0-9]*$`)

func (r *installRun) readOutputs(ctx context.Context) error {
	outputs, err := r.stack.outputs(ctx)
	if err != nil {
		return err
	}
	if outputs.CoreRole == "" || outputs.ParameterKey == "" || outputs.RunnerRepository == "" {
		return errors.New("the home stack has no core role, key or runner repository in its " +
			"outputs")
	}
	r.record.Outputs = outputs
	return r.save()
}

// bootstrap applies 00-bootstrap on each run, and records the SHA-256 of the code that it
// applied, which the review of the next run compares. It gets the zone and the domain of the
// record of the applications, so that applier-40-platform may change that record.
func (r *installRun) bootstrap(ctx context.Context) error {
	code, err := r.bootstrapCode()
	if err != nil {
		return err
	}
	outputs := r.record.Outputs
	err = r.Layers.Bootstrap(ctx, LayerRequest{Env: r.in.Env, Profile: r.in.Profile,
		Keys: r.aws.Keys, Region: r.aws.Region, BrokerPrincipal: outputs.CoreRole,
		ParameterPath: outputs.ParameterPath, KMSKey: outputs.ParameterKey,
		DataDir: r.home.layers(), Variables: recordVariables(r.vars, outputs),
		Tofu: r.stack.opentofu, Log: r.out})
	if err != nil {
		return err
	}
	r.record.BootstrapCode = code
	return r.save()
}

// phaseTwo applies the home stack with the runner image and the image of the core. The
// apply ends when the core answers /livez behind the load balancer, or when the watch of
// the core finds that it does not start. When the group of the core already runs an
// instance, a new image starts an instance refresh that ends after the apply: the step
// waits for it. The record keeps the inputs before the wait, so that a run after an
// interrupted wait waits for the same refresh instead of a return to the old image.
func (r *installRun) phaseTwo(ctx context.Context) error {
	image, found := r.currentImage()
	if !found || r.record.Runner.Digest == "" {
		return errors.New("the runner image or the image of the core is missing: run the " +
			"installation from its first step")
	}
	phase := phaseVars{RunnerDigest: r.record.Runner.Digest, RunnerTag: r.record.Runner.Release,
		CoreImage: image.ID}
	settings, err := settingDigests(r.vars, r.record.Outputs)
	if err != nil {
		return err
	}
	before, err := r.refreshBefore(ctx)
	if err != nil {
		return err
	}
	if err := r.applyPhaseTwo(ctx, phase); err != nil {
		return err
	}
	// A record of an earlier version names no image that passed the health check. The image
	// of its finished installation did, and the pruning keeps it as the image before.
	if len(r.record.CheckedImages) == 0 && r.record.finished() {
		r.record.CheckedImages = []string{r.record.Applied.CoreImage}
	}
	r.record.Applied, r.record.Settings = phase, settings
	if err := r.save(); err != nil {
		return err
	}
	if err := r.readOutputs(ctx); err != nil {
		return err
	}
	return r.waitForRefresh(ctx, before, refreshTimeout)
}
