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
)

// The actions of the lines of the review. A first installation adds each part; Continue
// says that an earlier run stopped. A run on an installation that exists builds the images
// of a new release, replaces the instance of the core when its image changes, changes the
// inputs that differ from those of the last run and keeps the rest.
const (
	actionAdd      = "Add"
	actionContinue = "Continue"
	actionBuild    = "Build"
	actionReplace  = "Replace"
	actionChange   = "Change"
	actionKeep     = "Keep"
)

// runFacts is what the review knows of a run on AWS from this machine alone: the record of
// the installer, the release of the checkout, the release of the kernel, whether the pack
// builds its images, and the inputs of home.tfvars against the inputs that the run writes.
type runFacts struct {
	record   installRecord
	release  string
	nanos    string
	appBuild bool
	saved    HomeVars
	chosen   HomeVars
}

// finished reports whether the record shows an installation that ended with every step
// and that a removal did not start to destroy.
func (record installRecord) finished() bool {
	return record.Installed && record.Applied.CoreImage != ""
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
	changes, touched := imageChanges(facts)
	changes = append(changes, inputChanges(facts.saved, facts.chosen)...)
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
// installer do: a step builds an image that the record lacks, and phase 2 replaces what
// runs when its image differs from the last apply. It returns the lines and the parts of
// the plan that they cover.
func imageChanges(facts runFacts) ([]Change, []string) {
	record, release := facts.record, facts.release
	changes, touched := []Change{}, []string{}
	runner := record.Runner
	runnerNow := ""
	if runner.Digest == record.Applied.RunnerDigest {
		runnerNow = runner.Release
	}
	switch {
	case runner.Release != release || runner.Digest == "":
		changes = append(changes, Change{actionBuild, "The runner image of " + release +
			now(runnerNow) + ". New runner tasks use it.", TargetAWS})
		touched = append(touched, partImages, partRunners)
	case runner.Digest != record.Applied.RunnerDigest:
		changes = append(changes, Change{actionChange, "The runners: new tasks use the " +
			"runner image of " + release + ", which the last run pushed.", TargetAWS})
		touched = append(touched, partRunners)
	}
	if facts.appBuild && record.Application != release {
		changes = append(changes, Change{actionBuild, "The images of the application of " +
			release + now(record.Application), TargetAWS})
		touched = append(touched, partImages)
	}
	target, built := recordedImageOf(record.Images, release, facts.nanos)
	if !built {
		running := ""
		if image, found := recordedImageWithID(record.Images, record.Applied.CoreImage); found {
			running = image.Release + " with Nanos " + image.Nanos
		}
		changes = append(changes, Change{actionBuild, "The machine image of the core of " +
			release + " with Nanos " + facts.nanos + now(running), TargetAWS})
		touched = append(touched, partMachineImage)
	}
	if !built || target.ID != record.Applied.CoreImage {
		changes = append(changes, Change{actionReplace, "The instance of the core, which " +
			"starts from the image of " + release + ". The dashboard is away for a few " +
			"minutes.", TargetAWS})
		touched = append(touched, partCore)
	}
	return changes, touched
}

// now names what runs now, when it is known.
func now(what string) string {
	if what == "" {
		return ""
	}
	return " (now " + what + ")"
}

// recordedImageOf returns the recorded image of the core for a release and a kernel, as
// currentImage of the installer does.
func recordedImageOf(images []recordedImage, release, nanos string) (recordedImage, bool) {
	for _, image := range images {
		if image.Release == release && image.Nanos == nanos {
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
// last run. A line names a tag by its key and never shows a value of a tag or the model
// key.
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

// runFacts reads what the review compares for an installation that exists: the release of
// the checkout, its pack, home.tfvars and the inputs of this run. It reads only this
// machine.
func (s *Server) runFacts(ctx context.Context, state State, home awsHome,
	record installRecord) (runFacts, error) {
	source, err := openCheckout(state.Source)
	if err != nil {
		return runFacts{}, invalid("%v", err)
	}
	release, err := source.release(ctx, program{out: io.Discard})
	if err != nil {
		return runFacts{}, err
	}
	app, err := source.pack()
	if err != nil {
		return runFacts{}, err
	}
	saved, _, err := ReadHomeVars(home.vars())
	if err != nil {
		return runFacts{}, err
	}
	chosen := merge(s.installInput(), saved)
	chosen.Application = app.Name
	return runFacts{record: record, release: release, nanos: cmp.Or(state.Nanos, DefaultNanos),
		appBuild: app.Deploy.Build != "", saved: saved, chosen: chosen}, nil
}
