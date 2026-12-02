package setup

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	oldRunner = "sha256:" + "aa00000000000000000000000000000000000000000000000000000000000000"
	newRunner = "sha256:" + "bb00000000000000000000000000000000000000000000000000000000000000"
)

// reviewLines returns each line of a review as "Action: part".
func reviewLines(review []Change) []string {
	lines := []string{}
	for _, change := range review {
		lines = append(lines, change.Action+": "+change.ID)
	}
	return lines
}

// keptParts returns the lines Keep of the parts of the plan, without some.
func keptParts(plan *AWSPlan, without ...string) []string {
	lines := []string{}
	for _, item := range plan.Creates {
		if !slices.Contains(without, item.What) {
			lines = append(lines, "Keep: "+item.What)
		}
	}
	return lines
}

// finishedRecord is the record of an installation of v1.0.0 with Nanos 0.1.56 that ended
// with every step.
func finishedRecord() installRecord {
	record := installRecord{Env: "test-env", Application: "v1.0.0", Installed: true,
		Images: []recordedImage{{Image: Image{Name: "clanker-test-env-core-v1.0.0",
			ID: "ami-0aaa1"}, Release: "v1.0.0", Nanos: DefaultNanos}},
		Applied: phaseVars{RunnerDigest: oldRunner, CoreImage: "ami-0aaa1"}}
	record.Outputs.CoreRole = "arn:aws:iam::000000000000:role/clanker-test-env-core"
	record.Runner.Release, record.Runner.Digest = "v1.0.0", oldRunner
	return record
}

// savedInputs are the inputs of the last run in home.tfvars.
func savedInputs() HomeVars {
	return HomeVars{Env: "test-env", Region: "us-west-2", Network: "vpc-1",
		Subnets: []string{"subnet-a", "subnet-b"}, ZoneID: "ZEXAMPLE",
		Tags:     map[string]string{"example:owner": "owner@example.com"},
		ModelKey: "sk-or-v1-0123456789abcdef0123456789", Application: "paperboat",
		T3Approvers: 1}
}

func TestTheReviewSaysWhatTheRunDoes(t *testing.T) {
	plan := awsPlan(State{Target: TargetAWS, Env: "test-env", PlaceMode: PlaceExisting,
		Network: "vpc-1", ZoneID: "ZEXAMPLE", ZoneName: "example.com", Source: "/src",
		KeyChoice: ModelHosted}, "")
	adds := []string{}
	for _, item := range plan.Creates {
		adds = append(adds, "Add: "+item.What)
	}
	upgraded := finishedRecord()
	upgraded.Runner.Release, upgraded.Runner.Digest = "v1.1.0", newRunner
	upgraded.Application = "v1.1.0"
	upgraded.Images = append(upgraded.Images, recordedImage{Image: Image{
		Name: "clanker-test-env-core-v1.1.0", ID: "ami-0bbb2"}, Release: "v1.1.0",
		Nanos: DefaultNanos})
	stopped := installRecord{Env: "test-env"}
	stopped.Outputs.CoreRole = "arn:aws:iam::000000000000:role/clanker-test-env-core"
	stopped.Runner.Release, stopped.Runner.Digest = "v1.1.0", newRunner
	removing := finishedRecord()
	removing.Applied = phaseVars{}
	replace := "Replace: The instance of the core, which starts from the image of v1.1.0. " +
		"The dashboard is away for a few minutes."
	cases := []struct {
		name    string
		record  installRecord
		release string
		nanos   string
		want    []string
		upgrade bool
	}{
		{name: "no record", release: "v1.1.0", want: adds},
		{name: "a first run that stopped", record: stopped, release: "v1.1.0",
			want: append([]string{"Continue: The last run stopped before the end. The record " +
				"shows the home stack of phase 1, the runner image of v1.1.0. Each step runs " +
				"again: a step whose work exists checks it and goes on."}, adds...)},
		{name: "a removal that started", record: removing, release: "v1.1.0",
			want: append([]string{"Continue: The last run stopped before the end. The record " +
				"shows the home stack of phase 1, the runner image of v1.0.0, the images of " +
				"the application of v1.0.0, the machine image of v1.0.0 with Nanos 0.1.56. " +
				"Each step runs again: a step whose work exists checks it and goes on."},
				adds...)},
		{name: "an unknown release", record: finishedRecord(), want: adds},
		{name: "the same release", record: finishedRecord(), release: "v1.0.0", upgrade: true,
			want: []string{"Keep: Everything. The images of v1.0.0 with Nanos 0.1.56 run, and " +
				"the inputs are those of the last run: the run changes nothing."}},
		{name: "an older release", record: finishedRecord(), release: "v1.1.0", upgrade: true,
			want: append([]string{"Upgrade: Upgrade from v1.0.0 to v1.1.0",
				"Build: The runner image of v1.1.0 (now v1.0.0). New runner tasks use it.",
				"Build: The images of the application of v1.1.0 (now v1.0.0)",
				"Build: The machine image of the core of v1.1.0 with Nanos 0.1.56 (now v1.0.0 " +
					"with Nanos 0.1.56)", replace},
				keptParts(plan, partCore, partMachineImage, partRunners, partImages)...)},
		{name: "an upgrade that stopped before phase 2", record: upgraded, release: "v1.1.0",
			upgrade: true, want: append([]string{"Upgrade: Upgrade from v1.0.0 to v1.1.0",
				"Change: The runners: new tasks use the runner image of v1.1.0, which the last " +
					"run pushed.", replace},
				keptParts(plan, partCore, partRunners)...)},
		{name: "another kernel", record: finishedRecord(), release: "v1.0.0", nanos: "0.1.55",
			upgrade: true, want: append([]string{"Build: The machine image of the core of " +
				"v1.0.0 with Nanos 0.1.55 (now v1.0.0 with Nanos 0.1.56)", "Replace: The " +
				"instance of the core, which starts from the image of v1.0.0. The dashboard " +
				"is away for a few minutes."}, keptParts(plan, partCore, partMachineImage)...)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			facts := runFacts{record: c.record, release: c.release, nanos: DefaultNanos,
				appBuild: true, saved: savedInputs(), chosen: savedInputs()}
			if c.nanos != "" {
				facts.nanos = c.nanos
			}
			review := awsReview(plan, facts)
			if got := reviewLines(review); !slices.Equal(got, c.want) {
				t.Errorf("review =\n%s\nwant\n%s", strings.Join(got, "\n"),
					strings.Join(c.want, "\n"))
			}
			if upgrades(review) != c.upgrade {
				t.Errorf("upgrade = %v, want %v", upgrades(review), c.upgrade)
			}
		})
	}
}

func TestTheReviewNamesTheInputsThatChangeWithoutTheirValues(t *testing.T) {
	plan := awsPlan(State{Target: TargetAWS, Env: "test-env", PlaceMode: PlaceExisting,
		Network: "vpc-1", ZoneID: "ZEXAMPLE", ZoneName: "example.com", Source: "/src",
		KeyChoice: ModelBedrock, BedrockModels: map[string]string{"author": "global.model-a"}}, "")
	chosen := savedInputs()
	chosen.AccessCIDRs = []string{"10.8.0.0/16"}
	chosen.Tags = map[string]string{"example:owner": "team@example.com", "example:cost": "c-1"}
	chosen.ModelKey, chosen.BedrockModels = "", map[string]string{"author": "global.model-a"}
	review := awsReview(plan, runFacts{record: finishedRecord(), release: "v1.0.0",
		nanos: DefaultNanos, appBuild: true, saved: savedInputs(), chosen: chosen})
	want := append([]string{
		"Change: The access ranges: 10.8.0.0/16 (the last run: none)",
		"Change: The required tags: example:cost, example:owner (the last run: example:owner)",
		"Change: The value of the tag example:owner (values not shown)",
		"Change: The language model: Amazon Bedrock, " + modelSummary(chosen.BedrockModels) +
			" (the last run: OpenRouter)"}, keptParts(plan, partBedrock)...)
	want = append(want, "Add: "+partBedrock)
	got := reviewLines(review)
	if !slices.Equal(got, want) {
		t.Errorf("review =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	text := strings.Join(got, "\n")
	for _, private := range []string{"team@example.com", "owner@example.com", "c-1",
		"sk-or-v1"} {
		if strings.Contains(text, private) {
			t.Errorf("the review shows the private value %q", private)
		}
	}
	saved := savedInputs()
	saved.ModelKey = "sk-or-v1-another-key-0000000000000"
	if lines := reviewLines(inputChanges(saved, savedInputs())); !slices.Equal(lines,
		[]string{"Change: The model key (not shown)"}) {
		t.Errorf("a new model key gives %v", lines)
	}
}

// TestTheReviewOfAnInstallationThatExistsOffersApplyChanges runs the review of the wizard
// against a record of a finished installation of an older release in the directory of the
// environment, with the inputs of the run in home.tfvars.
func TestTheReviewOfAnInstallationThatExistsOffersApplyChanges(t *testing.T) {
	server, handler, cli := placedServer(t)
	tags := `{"example:owner":"owner@example.com"}`
	body := `{"zone_id":"ZLIVE","tags":` + tags + `,"checkout":"` + repoRoot(t) + `"}`
	if code, answer := post(t, server, handler, "/api/aws/details", body); code != http.StatusOK {
		t.Fatalf("details: status = %d, body = %v", code, answer)
	}
	room := roomyCLI()
	maps.Copy(cli.answers, room.answers)
	cli.errors = map[string]error{"s3api head-bucket": room.errors["s3api head-bucket"]}
	if code, answer := post(t, server, handler, "/api/review", ""); code != http.StatusOK {
		t.Fatalf("first review: status = %d, body = %v", code, answer)
	}
	_, state := request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
	if state["upgrade"] != false {
		t.Fatalf("a first installation is an upgrade: %v", state["review"])
	}

	source := checkout{dir: repoRoot(t)}
	release, err := source.release(context.Background(), program{out: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	app, err := source.pack()
	if err != nil {
		t.Fatal(err)
	}
	home, err := server.installer.home("prod-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	saved := merge(server.installInput(), HomeVars{})
	saved.Application = app.Name
	if err := WriteHomeVars(home.vars(), saved); err != nil {
		t.Fatal(err)
	}
	record := finishedRecord()
	record.Env, record.Runner.Release = "prod-1", "v0.0.1-old"
	if err := writeRecord(home.record(), record); err != nil {
		t.Fatal(err)
	}
	if code, answer := post(t, server, handler, "/api/review", ""); code != http.StatusOK {
		t.Fatalf("review: status = %d, body = %v", code, answer)
	}
	_, state = request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
	if state["upgrade"] != true {
		t.Fatalf("the review of an installation that exists is no upgrade: %v", state["review"])
	}
	lines := reviewLines(server.review)
	for _, want := range []string{
		"Build: The runner image of " + release + " (now v0.0.1-old). New runner tasks use it.",
		"Build: The machine image of the core of " + release + " with Nanos 0.1.56 (now " +
			"v1.0.0 with Nanos 0.1.56)",
		"Replace: The instance of the core, which starts from the image of " + release +
			". The dashboard is away for a few minutes.",
		"Keep: One PostgreSQL database", "Keep: One internal load balancer"} {
		if !slices.Contains(lines, want) {
			t.Errorf("the review lacks %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	for _, line := range lines {
		// The line of the release of the core depends on the name of the checkout, which is
		// a bare commit hash in a clone without tags.
		if strings.HasPrefix(line, "Change: The release of the control plane") {
			continue
		}
		if strings.HasPrefix(line, "Change:") || strings.HasPrefix(line, "Add:") {
			t.Errorf("the inputs of home.tfvars are those of the run, but the review has %q", line)
		}
	}
	encoded, err := json.Marshal(state)
	if err != nil || strings.Contains(string(encoded), "owner@example.com") {
		t.Errorf("/api/state holds the value of a tag")
	}
	if _, err := os.Stat(filepath.Join(home.dir, "home.tfstate")); err == nil {
		t.Error("the review wrote the state of the home stack")
	}
}
