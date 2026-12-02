package setup

import (
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAStandbyInASecondZoneSurvivesAWriteAndKeepsItsChoice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home.tfvars")
	for _, on := range []bool{true, false} {
		vars := HomeVars{Env: "e", Region: "r", Network: "vpc-1", Subnets: []string{"a", "b"},
			ZoneID: "z", Tags: map[string]string{}, MultiAZ: on}
		if err := WriteHomeVars(path, vars); err != nil {
			t.Fatal(err)
		}
		read, _, err := ReadHomeVars(path)
		if err != nil || read.MultiAZ != on {
			t.Errorf("wrote %v, read %v, %v", on, read.MultiAZ, err)
		}
	}
	for text, want := range map[string]bool{"database_multi_az = true\n": true,
		"database_multi_az = false # one zone\n": false} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if read, _, err := ReadHomeVars(path); err != nil || read.MultiAZ != want {
			t.Errorf("%q: %v, %v; want %v", text, read.MultiAZ, err, want)
		}
	}
	for _, text := range []string{"database_multi_az = \"yes\"\n", "database_multi_az = 1\n",
		"database_multi_az = truest\n"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ReadHomeVars(path); err == nil {
			t.Errorf("%q passed", text)
		}
	}
	on, off := true, false
	for _, c := range []struct {
		in         *bool
		saved      bool
		want       bool
		explaining string
	}{{nil, true, true, "no choice keeps home.tfvars"}, {nil, false, false, "one zone"},
		{&off, true, false, "a choice wins"}, {&on, false, true, "a choice wins"}} {
		merged := merge(InstallInput{Env: "e", MultiAZ: c.in}, HomeVars{MultiAZ: c.saved})
		if merged.MultiAZ != c.want {
			t.Errorf("%s: %v, want %v", c.explaining, merged.MultiAZ, c.want)
		}
	}
}

func TestAStandbyAboutDoublesThePriceOfTheDatabase(t *testing.T) {
	classes := DatabaseClasses()
	storage := (0.23 - 0.115) / 730 * 20 * 168
	for class, instance := range map[string]float64{"db.t4g.micro": 0.016, "db.t4g.small": 0.033} {
		index := slices.IndexFunc(classes, func(c DatabaseClass) bool { return c.Class == class })
		if index < 0 {
			t.Fatalf("no class %s", class)
		}
		if got := classes[index].MultiAZExtraWeekly; math.Abs(got-(instance*168+storage)) > 1e-9 {
			t.Errorf("%s: a standby adds %.4f a week, want %.4f", class, got, instance*168+storage)
		}
	}
	one := weeklyPrice(HomeVars{DatabaseClass: "db.t4g.small"})
	two := weeklyPrice(HomeVars{DatabaseClass: "db.t4g.small", MultiAZ: true})
	if math.Abs(two-one-(0.033*168+storage)) > 1e-9 {
		t.Errorf("Multi-AZ costs %.4f a week more, want %.4f", two-one, 0.033*168+storage)
	}
	lines := homeStackPrices(databaseShape{class: "db.t4g.small", multiAZ: true})
	if lines[1].Size != "db.t4g.small Multi-AZ" || lines[1].Hourly != 0.065 ||
		lines[2].Size != "20 GiB gp3, Multi-AZ" {
		t.Errorf("lines = %+v, want the class and the storage of Multi-AZ", lines[:3])
	}
}

func TestThePlanNamesTheZonesOfTheDatabase(t *testing.T) {
	on := true
	for multiAZ, want := range map[*bool]string{nil: "the class for production in one zone",
		&on: "the class for production, with a standby in a second zone that takes over when " +
			"the first fails (Multi-AZ)"} {
		plan := awsPlan(State{Target: TargetAWS, Env: "prod-1", PlaceMode: PlaceExisting,
			Network: "vpc-1", DatabaseClass: "db.t4g.small", MultiAZ: multiAZ}, "")
		if text := details(plan); !strings.Contains(text, want) {
			t.Errorf("the plan lacks %q: %s", want, text)
		}
	}
}

func TestTheReviewSaysThatAStandbyChangesOnline(t *testing.T) {
	plan := awsPlan(State{Target: TargetAWS, Env: "test-env", PlaceMode: PlaceExisting,
		Network: "vpc-1", ZoneID: "ZEXAMPLE", ZoneName: "example.com", Source: "/src",
		KeyChoice: ModelHosted}, "")
	standby := savedInputs()
	standby.MultiAZ = true
	for _, c := range []struct {
		saved, chosen HomeVars
		want          string
	}{
		{savedInputs(), standby, "Change: A standby database in a second zone (Multi-AZ): on " +
			"(the last run: off). RDS adds it online, without a restart, in phase 1, which then " +
			"takes 10 to 30 minutes more. The database costs about twice as much."},
		{standby, savedInputs(), "Change: A standby database in a second zone (Multi-AZ): off " +
			"(the last run: on). RDS removes it online, without a restart."},
	} {
		facts := withApplied(runFacts{record: finishedRecord(), release: "v1.0.0",
			nanos: DefaultNanos, appBuild: true, saved: c.saved, chosen: c.chosen})
		got := reviewLines(awsReview(plan, facts))
		want := append([]string{c.want}, keptParts(plan, partDatabase)...)
		if !slices.Equal(got, want) {
			t.Errorf("review =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

func TestDetailsChooseAStandbyInASecondZone(t *testing.T) {
	server, handler, _ := placedServer(t)
	body := `{"zone_id":"ZLIVE","tags":{},"database_class":"db.t4g.small","multi_az":true,` +
		`"checkout":"` + repoRoot(t) + `"}`
	if code, answer := post(t, server, handler, "/api/aws/details", body); code != http.StatusOK {
		t.Fatalf("status = %d, body = %v", code, answer)
	}
	in := server.installInput()
	if in.MultiAZ == nil || !*in.MultiAZ {
		t.Errorf("input = %+v, want a standby", in)
	}
	if text := details(server.awsPlan(server.state)); !strings.Contains(text, "(Multi-AZ)") {
		t.Errorf("the plan does not name the standby: %s", text)
	}
	body = `{"zone_id":"ZLIVE","tags":{},"checkout":"` + repoRoot(t) + `"}`
	if code, answer := post(t, server, handler, "/api/aws/details", body); code != http.StatusOK {
		t.Fatalf("status = %d, body = %v", code, answer)
	}
	if in := server.installInput(); in.MultiAZ != nil {
		t.Errorf("no choice of the step gives %v, want the choice of home.tfvars", *in.MultiAZ)
	}
}
