package setup

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/release"
)

// The actions of the lines of the review. A first installation adds each part; Continue
// says that an earlier run stopped. A run on an installation that exists builds the images
// of a new release, replaces the instance of the core when its image changes, changes the
// inputs that differ from those of the last run and keeps the rest.
const (
	actionAdd      = "Add"
	actionContinue = "Continue"
	actionBuild    = "Build"
	actionCopy     = "Copy"
	actionReplace  = "Replace"
	actionChange   = "Change"
	actionKeep     = "Keep"
	// The first line of a run that changes the release of the core.
	actionUpgrade   = "Upgrade"
	actionDowngrade = "Downgrade"
)

// runFacts is what the review knows of a run on AWS from this machine alone: the record of
// the installer, the release that the run deploys, the release of the kernel, whether the
// pack builds its images, and the inputs of home.tfvars against the inputs that the run
// writes. For the release of this binary, runnerDigest and coreSum are the digest of its
// runner image and the SHA-256 of its core, which the record must show; both are empty for
// a build from a checkout. bootstrapCode is the SHA-256 of the code of 00-bootstrap that
// the run applies, and settings the SHA-256 of each setting that its phase 2 writes from
// the inputs, as the record keeps them.
type runFacts struct {
	record        installRecord
	release       string
	runnerDigest  string
	coreSum       string
	nanos         string
	appBuild      bool
	saved         HomeVars
	chosen        HomeVars
	bootstrapCode string
	settings      map[string]string
	// databaseCode is the SHA-256 of the settings of the database in the home stack that the
	// run applies.
	databaseCode string
}

// fromRelease reports whether the run deploys the release of this binary.
func (facts runFacts) fromRelease() bool { return facts.coreSum != "" }

// imageAction is the action of a line for an image that the run puts into the account: a
// copy of the image of the release, or a build from the checkout.
func (facts runFacts) imageAction() string {
	if facts.fromRelease() {
		return actionCopy
	}
	return actionBuild
}

// origin says that the images of the run come from the release. A build from a checkout
// says nothing more.
func (facts runFacts) origin() string {
	if facts.fromRelease() {
		return ", from the release by its digest"
	}
	return ""
}

// finished reports whether the record shows an installation that ended with every step
// and that a removal did not start to destroy.
func (record installRecord) finished() bool {
	return record.Installed && record.Applied.CoreImage != ""
}

// runningRelease returns the release of the core that the last phase 2 of a finished
// installation started, or "" when the record does not show one.
func (record installRecord) runningRelease() string {
	if !record.finished() {
		return ""
	}
	image, _ := recordedImageWithID(record.Images, record.Applied.CoreImage)
	return image.Release
}

// downgradeRisk says what can break when the core of an older release replaces a newer one.
// The schema of the database only adds tables and columns with defaults (internal/store),
// so an older core can open the database of a newer one.
const downgradeRisk = "The database keeps what the newer control plane wrote. Its schema " +
	"only adds tables and columns, so the older control plane can open it, but no test ran " +
	"an older control plane on a newer database. The state of the layers can hold what newer " +
	"providers wrote, which the older runner can refuse to read."

// versionChange says how the release of the core changes: an upgrade, a downgrade, or a
// change between two releases that have no known order, such as dev. It says nothing when
// the release stays or the record does not show the release that runs.
func versionChange(facts runFacts) []Change {
	running := facts.record.runningRelease()
	if running == "" || running == facts.release {
		return nil
	}
	order, known := release.Compare(facts.release, running)
	switch {
	case known && order > 0:
		return []Change{{actionUpgrade, "Upgrade from " + running + " to " + facts.release,
			TargetAWS}}
	case known && order < 0:
		return []Change{{actionDowngrade, "Downgrade from " + running + " to " + facts.release +
			": this release is older than the control plane that runs. " + downgradeRisk +
			" The run starts only when you confirm the downgrade.", TargetAWS}}
	}
	return []Change{{actionChange, "The release of the control plane: " + facts.release +
		" (now " + running + "). The order of the two is not known.", TargetAWS}}
}

// downgrades reports whether a review replaces the core with one of an older release.
func downgrades(review []Change) bool {
	for _, change := range review {
		if change.Action == actionDowngrade {
			return true
		}
	}
	return false
}

// awsReview makes the lines of the review. When the record shows a finished installation
// and the release of the checkout is known, they say what the run builds, replaces,
// changes and keeps. Otherwise they list what a first installation adds. Without a
// checkout the review cannot compare the images, and the plan blocks the run.
func awsReview(plan *AWSPlan, facts runFacts) []Change {
	switch {
	case facts.record.finished() && facts.release != "":
		return upgradeReview(plan, facts)
	case facts.record.finished():
		return firstReview(plan, nil)
	default:
		return firstReview(plan, finishedWork(facts.record))
	}
}

// upgrades reports whether a review is the review of a run on an installation that exists.
func upgrades(review []Change) bool {
	for _, change := range review {
		if change.Action != actionAdd && change.Action != actionContinue {
			return true
		}
	}
	return false
}

// firstReview lists each part of the plan as a part to add. After a run that stopped, the
// first line says what the record shows as done: each step runs again, and a step whose
// work exists checks it and goes on.
func firstReview(plan *AWSPlan, done []string) []Change {
	review := []Change{}
	if len(done) > 0 {
		review = append(review, Change{actionContinue, "The last run stopped before the end. " +
			"The record shows " + strings.Join(done, ", ") + ". Each step runs again: a step " +
			"whose work exists checks it and goes on.", TargetAWS})
	}
	for _, item := range plan.Creates {
		review = append(review, Change{actionAdd, item.What, TargetAWS})
	}
	return review
}

// finishedWork names the work of an earlier run that the record shows.
func finishedWork(record installRecord) []string {
	done := []string{}
	if record.Outputs.CoreRole != "" {
		done = append(done, "the home stack of phase 1")
	}
	if record.Runner.Digest != "" {
		done = append(done, "the runner image of "+record.Runner.Release)
	}
	if record.Application != "" {
		done = append(done, "the images of the application of "+record.Application)
	}
	for _, image := range record.Images {
		done = append(done, fmt.Sprintf("the machine image of %s with Nanos %s", image.Release,
			image.Nanos))
	}
	return done
}

// upgradeReview says what a run on a finished installation does. Each part of the plan
// that the run does not build or replace gets a line Keep, except the access to Amazon
// Bedrock when the last run used another model: the run adds it. When nothing differs, one
// line says that the run changes nothing.
func upgradeReview(plan *AWSPlan, facts runFacts) []Change {
	images, touched := imageChanges(facts)
	changes := append(versionChange(facts), images...)
	changes = append(changes, inputChanges(facts.saved, facts.chosen)...)
	applied, parts := appliedChanges(facts)
	changes, touched = append(changes, applied...), append(touched, parts...)
	database, parts := databaseChanges(facts)
	changes, touched = append(changes, database...), append(touched, parts...)
	if len(changes) == 0 {
		return []Change{{actionKeep, fmt.Sprintf("Everything. The images of %s with Nanos "+
			"%s run, and the inputs are those of the last run: the run changes nothing.",
			facts.release, facts.nanos), TargetAWS}}
	}
	for _, item := range plan.Creates {
		switch {
		case slices.Contains(touched, item.What):
		case item.What == partBedrock && len(facts.saved.BedrockModels) == 0:
			changes = append(changes, Change{actionAdd, item.What, TargetAWS})
		default:
			changes = append(changes, Change{actionKeep, item.What, TargetAWS})
		}
	}
	return changes
}

// imageChanges compares the images of the run with the record, as the steps of the
// installer do: a step puts an image into the account that the record lacks, and phase 2
// replaces what runs when its image differs from the last apply. It returns the lines and
// the parts of the plan that they cover.
func imageChanges(facts runFacts) ([]Change, []string) {
	changes, touched := runnerChanges(facts)
	record, version := facts.record, facts.release
	if facts.appBuild && record.Application != version {
		changes = append(changes, Change{facts.imageAction(), "The images of the " +
			"application of " + version + facts.origin() + now(record.Application),
			TargetAWS})
		touched = append(touched, partImages)
	}
	target, built := recordedImageOf(record.Images, version, facts.nanos, facts.coreSum)
	if !built {
		running := ""
		if image, found := recordedImageWithID(record.Images, record.Applied.CoreImage); found {
			running = image.Release + " with Nanos " + image.Nanos
		}
		changes = append(changes, Change{actionBuild, "The machine image of the core of " +
			version + " with Nanos " + facts.nanos + now(running), TargetAWS})
		touched = append(touched, partMachineImage)
	}
	if !built || target.ID != record.Applied.CoreImage {
		changes = append(changes, Change{actionReplace, "The instance of the core, which " +
			"starts from the image of " + version + ". The dashboard is away for a few " +
			"minutes.", TargetAWS})
		touched = append(touched, partCore)
	}
	return changes, touched
}

// runnerChanges compares the runner image of the run with the record. For the release of
// this binary the recorded digest must be the digest of the release: an image of the same
// version that was built from a checkout is replaced.
func runnerChanges(facts runFacts) ([]Change, []string) {
	record, version := facts.record, facts.release
	runner := record.Runner
	runnerNow := ""
	if runner.Digest == record.Applied.RunnerDigest {
		runnerNow = runner.Release
	}
	stale := runner.Release != version || runner.Digest == "" ||
		(facts.runnerDigest != "" && runner.Digest != facts.runnerDigest)
	switch {
	case stale:
		return []Change{{facts.imageAction(), "The runner image of " + version +
				facts.origin() + now(runnerNow) + ". New runner tasks use it.", TargetAWS}},
			[]string{partImages, partRunners}
	case runner.Digest != record.Applied.RunnerDigest:
		return []Change{{actionChange, "The runners: new tasks use the runner image of " +
				version + ", which the last run pushed.", TargetAWS}},
			[]string{partRunners}
	}
	return []Change{}, []string{}
}

// appliedChanges compares 00-bootstrap and the settings that the run applies with what the
// record shows of the last run. The installer applies 00-bootstrap on each run: the line
// says Change when its code differs. It returns the lines and the parts of the plan that
// they cover.
func appliedChanges(facts runFacts) ([]Change, []string) {
	changes, touched := []Change{}, []string{}
	code := partBootstrap + ", from the code of " + facts.release
	switch facts.record.BootstrapCode {
	case "":
		changes = append(changes, Change{actionChange, code + " (the last apply is not " +
			"recorded)", TargetAWS})
		touched = append(touched, partBootstrap)
	case facts.bootstrapCode:
	default:
		changes = append(changes, Change{actionChange, code, TargetAWS})
		touched = append(touched, partBootstrap)
	}
	if line, changed := settingChange(facts.record.Settings, facts.settings); changed {
		changes = append(changes, Change{actionChange, line, TargetAWS})
		touched = append(touched, partParameters)
	}
	return changes, touched
}

// firstDatabaseSettings is the line of the settings of the database when the record does
// not show them: the run gives an earlier database its own parameter group, which RDS
// applies only at a restart, backups for the chosen days and deletion protection.
func firstDatabaseSettings(days int) string {
	return fmt.Sprintf("The settings of the database (the last apply is not recorded): its "+
		"own parameter group, with TCP keepalives that end a dead session within a minute, "+
		"an end to a transaction that waits for a minute, and a log of lock waits; a limit "+
		"of 5 minutes for each statement of the control plane; storage that grows by itself "+
		"up to 100 GiB; automatic backups for %d days, with point-in-time restore; deletion "+
		"protection, which only the removal turns off; and four alarms in CloudWatch. RDS "+
		"applies a new parameter group only at a restart, so the database restarts once "+
		"before phase 2, for about a minute. The control plane that runs loses its database "+
		"for that time, the auto scaling group can replace it once, and phase 2 then "+
		"replaces it.", days)
}

// databaseChanges compares the database of the run with the last run: its class, its
// standby in a second zone and the days of its backups, which are inputs, and its settings
// in the code of the home stack.
// A run that changes the release takes a snapshot before phase 2. It returns the lines and
// the part of the plan that they cover.
func databaseChanges(facts runFacts) ([]Change, []string) {
	changes, touched := []Change{}, []string{}
	from := cmp.Or(facts.saved.DatabaseClass, DefaultDatabaseClass)
	to := cmp.Or(facts.chosen.DatabaseClass, DefaultDatabaseClass)
	if to != from {
		changes = append(changes, Change{actionChange, "The class of the database: " + to +
			" (the last run: " + from + "). RDS changes it in place in phase 1: the " +
			"database and the dashboard are away for a few minutes.", TargetAWS})
	}
	if facts.chosen.MultiAZ != facts.saved.MultiAZ {
		changes = append(changes, Change{actionChange, multiAZChange(facts.chosen.MultiAZ),
			TargetAWS})
	}
	days := cmp.Or(facts.chosen.BackupDays, DefaultBackupDays)
	if last := cmp.Or(facts.saved.BackupDays, DefaultBackupDays); days != last {
		changes = append(changes, Change{actionChange, fmt.Sprintf("The days of the "+
			"automatic backups of the database: %d (the last run: %d). RDS changes them "+
			"online.", days, last), TargetAWS})
	}
	switch facts.record.DatabaseCode {
	case facts.databaseCode:
	case "":
		changes = append(changes, Change{actionChange, firstDatabaseSettings(days), TargetAWS})
	default:
		changes = append(changes, Change{actionChange, "The settings of the database, from " +
			"the code of " + facts.release + ". A new value of a parameter applies without a " +
			"restart; the database restarts before phase 2 only when RDS asks for it.",
			TargetAWS})
	}
	if len(changes) > 0 {
		touched = append(touched, partDatabase)
	}
	return append(changes, upgradeSnapshotChange(facts)...), touched
}

// multiAZChange says how the standby database in a second zone changes. RDS adds or
// removes it online.
func multiAZChange(on bool) string {
	if on {
		return "A standby database in a second zone (Multi-AZ): on (the last run: off). RDS " +
			"adds it online, without a restart, in phase 1, which then takes 10 to 30 minutes " +
			"more. The database costs about twice as much."
	}
	return "A standby database in a second zone (Multi-AZ): off (the last run: on). RDS " +
		"removes it online, without a restart."
}

// upgradeSnapshotChange says that a run that changes the release of the core takes a
// snapshot of the database before phase 2.
func upgradeSnapshotChange(facts runFacts) []Change {
	running := facts.record.runningRelease()
	if running == "" || running == facts.release {
		return nil
	}
	return []Change{{actionAdd, "A snapshot of the database before phase 2, " +
		snapshotPrefix(facts.record.Env, upgradeKind) + identifierPart(running) + "-to-" +
		identifierPart(facts.release) + "-<time>. The installer keeps the newest " +
		strconv.Itoa(upgradeSnapshotsKept) + " snapshots of upgrades.", TargetAWS}}
}

// settingChange compares the digests of the settings that the run writes with those of
// the last run, by name. The line names the settings that change and never shows a value.
func settingChange(recorded, next map[string]string) (string, bool) {
	if recorded == nil {
		return partParameters + " (the settings of the last run are not recorded)", true
	}
	changed := changedSettings(recorded, next)
	switch len(changed) {
	case 0:
		return "", false
	case 1:
		return partParameters + " (1 setting changes: " + changed[0] + ")", true
	}
	return fmt.Sprintf("%s (%d settings change: %s)", partParameters, len(changed),
		strings.Join(changed, ", ")), true
}

// changedSettings names the settings whose digest differs, that the run adds, or that it
// no longer writes, sorted.
func changedSettings(recorded, next map[string]string) []string {
	changed := []string{}
	for name := range next {
		if recorded[name] != next[name] {
			changed = append(changed, name)
		}
	}
	for name := range recorded {
		if _, kept := next[name]; !kept {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	return changed
}

// now names what runs now, when it is known.
func now(what string) string {
	if what == "" {
		return ""
	}
	return " (now " + what + ")"
}

// recordedImageOf returns the recorded image of the core for a release and a kernel, as
// currentImage of the installer does. A binary that is not empty is the SHA-256 that the
// binary of the core in the image must have.
func recordedImageOf(images []recordedImage, release, nanos, binary string) (recordedImage,
	bool) {
	for _, image := range images {
		if image.Release == release && image.Nanos == nanos &&
			(binary == "" || image.Binary == binary) {
			return image, true
		}
	}
	return recordedImage{}, false
}

// recordedImageWithID returns the recorded image with an ID.
func recordedImageWithID(images []recordedImage, id string) (recordedImage, bool) {
	for _, image := range images {
		if image.ID == id {
			return image, true
		}
	}
	return recordedImage{}, false
}

// inputChanges compares the inputs that the run writes to home.tfvars with those of the
// last run. A line names a tag by its key and never shows a value of a tag, the model
// key or the licence key.
func inputChanges(saved, chosen HomeVars) []Change {
	changes := []Change{}
	add := func(what, to, from string) {
		if to != from {
			changes = append(changes, Change{actionChange, what + ": " + cmp.Or(to, "none") +
				" (the last run: " + cmp.Or(from, "none") + ")", TargetAWS})
		}
	}
	add("The region", chosen.Region, saved.Region)
	add("The network", chosen.Network, saved.Network)
	add("The subnets", strings.Join(chosen.Subnets, ", "), strings.Join(saved.Subnets, ", "))
	add("The security group of the router", chosen.RouterGroup, saved.RouterGroup)
	add("The access ranges", strings.Join(chosen.AccessCIDRs, ", "),
		strings.Join(saved.AccessCIDRs, ", "))
	add("The zone of the names", chosen.ZoneID, saved.ZoneID)
	add("The required tags", tagKeys(chosen.Tags), tagKeys(saved.Tags))
	for _, key := range slices.Sorted(maps.Keys(chosen.Tags)) {
		if value, kept := saved.Tags[key]; kept && value != chosen.Tags[key] {
			changes = append(changes, Change{actionChange, "The value of the tag " + key +
				" (values not shown)", TargetAWS})
		}
	}
	add("The language model", modelOf(chosen), modelOf(saved))
	if len(chosen.BedrockModels) == 0 && len(saved.BedrockModels) == 0 &&
		chosen.ModelKey != saved.ModelKey {
		changes = append(changes, Change{actionChange, "The model key (not shown)", TargetAWS})
	}
	if chosen.ConnectLicenseKey != saved.ConnectLicenseKey {
		changes = append(changes, Change{actionChange, "The licence key of Connect (not shown)",
			TargetAWS})
	}
	add("The application", chosen.Application, saved.Application)
	add("The people who must approve a high-risk (T3) change", approversOf(chosen),
		approversOf(saved))
	return changes
}

func tagKeys(tags map[string]string) string {
	return strings.Join(slices.Sorted(maps.Keys(tags)), ", ")
}

// modelOf names the language model of the inputs: the models of Amazon Bedrock, or
// OpenRouter with a key.
func modelOf(vars HomeVars) string {
	switch {
	case len(vars.BedrockModels) > 0:
		return "Amazon Bedrock, " + modelSummary(vars.BedrockModels)
	case vars.ModelKey != "":
		return "OpenRouter"
	default:
		return ""
	}
}

func approversOf(vars HomeVars) string {
	if vars.T3Approvers == 0 {
		return ""
	}
	return strconv.Itoa(vars.T3Approvers)
}

// runFacts reads what the review compares for an installation that exists: the release
// that the run deploys and its pack, home.tfvars and the inputs of this run. It reads only
// this machine.
func (s *Server) runFacts(ctx context.Context, state State, home stackHome, record installRecord) (runFacts, error) {
	facts, app, err := s.deployed(ctx, state)
	if err != nil {
		return runFacts{}, err
	}
	saved, _, err := ReadHomeVars(home.vars())
	if err != nil {
		return runFacts{}, err
	}
	chosen := merge(s.installInput(), saved)
	chosen.Application = app.Name
	facts.record, facts.nanos = record, cmp.Or(state.Nanos, releaseNanos(s.cfg.Release))
	facts.appBuild, facts.saved, facts.chosen = app.Deploy.Build != "", saved, chosen
	if facts.bootstrapCode, err = s.installer.bootstrapCode(); err != nil {
		return runFacts{}, err
	}
	if facts.databaseCode, err = databaseCode(); err != nil {
		return runFacts{}, err
	}
	facts.settings, err = settingDigests(chosen, record.Outputs)
	return facts, err
}

// deployed reads the release that a run of the state deploys and its pack: the release of
// this binary, or the release of the checkout.
func (s *Server) deployed(ctx context.Context, state State) (runFacts, pack.Pack, error) {
	if dir := s.checkoutOf(state); dir != "" {
		source, err := openCheckout(dir)
		if err != nil {
			return runFacts{}, pack.Pack{}, invalid("%v", err)
		}
		version, err := source.release(ctx, program{out: io.Discard})
		if err != nil {
			return runFacts{}, pack.Pack{}, err
		}
		app, err := source.pack()
		return runFacts{release: version}, app, err
	}
	manifest := s.cfg.Release
	if manifest == nil {
		return runFacts{}, pack.Pack{}, invalid("choose the checkout in the step Names and tags")
	}
	files, err := s.installer.files()
	if err != nil {
		return runFacts{}, pack.Pack{}, err
	}
	app, err := packOf(files)
	return runFacts{release: manifest.Version, runnerDigest: manifest.Runner.Digest,
		coreSum: manifest.Binaries[release.CoreAsset]}, app, err
}
