package awstest

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The core of the fixture account, which the tofu stand-in launches in phase 2.
const (
	fixtureCore = "i-0f1c7e0000000001"
	// FixtureTargetGroup is the target group of the core in the outputs of the tofu
	// stand-in.
	FixtureTargetGroup = "arn:aws:elasticloadbalancing:us-west-2:111122223333:" +
		"targetgroup/core-1/1"
)

// core sets the group of the core, its instance, its target and its console, as the tofu
// stand-in marks them in the state directory: phase2 after phase 2, core-launched while a
// core that crashes runs (SRC_FIXTURE_CORE_CRASH=1), core-stopped after the removal
// stopped the core, and count-refresh for each instance refresh that an apply started. A
// test marks core-unhealthy for a core that fails the check of the load balancer until a
// refresh replaces it.
func (a *Account) core(state, env string) {
	a.Groups, a.TargetGroups, a.Consoles = nil, map[string][]Target{FixtureTargetGroup: {}},
		map[string]string{}
	launched := exists(filepath.Join(state, "core-launched"))
	phase2 := exists(filepath.Join(state, "phase2"))
	if !launched && !phase2 {
		return
	}
	version := strconv.Itoa(counter(state, "refresh") + 1)
	group := Group{Name: "clanker-" + env + "-core", Version: version, Min: 1, Desired: 1,
		Refreshes: refreshes(state)}
	if launched || !exists(filepath.Join(state, "core-stopped")) {
		group.Instances = []GroupInstance{{ID: fixtureCore, Lifecycle: "InService",
			Health: "Healthy", Version: version}}
	}
	a.Groups = []Group{group}
	a.Instances = append(a.Instances, Instance{Region: fixtureRegion, ID: fixtureCore,
		VPC: FixtureVPC, State: "running"})
	a.Consoles[fixtureCore] = "en1: assigned 10.2.0.10\r\nThe core listens on :8080\r\n"
	a.TargetGroups[FixtureTargetGroup] = []Target{{ID: fixtureCore, State: "healthy"}}
	if exists(filepath.Join(state, "core-unhealthy")) {
		a.TargetGroups[FixtureTargetGroup] = []Target{{ID: fixtureCore, State: "unhealthy",
			Reason:      "Target.ResponseCodeMismatch",
			Description: "Health checks failed with these codes: [503]"}}
	}
	if launched {
		a.Consoles[fixtureCore] = "UEFI firmware (fixture)\r\n" +
			"Synchronous Exception at 0x00000000BF7A1C24\r\n"
		a.TargetGroups[FixtureTargetGroup] = []Target{{ID: fixtureCore, State: "unhealthy",
			Reason: "Target.Timeout", Description: "Request timed out"}}
	}
}

// refreshes returns the instance refresh of the last apply that started one: in progress
// at its first read, and successful after.
func refreshes(state string) []Refresh {
	number := counter(state, "refresh")
	if number == 0 {
		return nil
	}
	refresh := Refresh{ID: fmt.Sprintf("0f1c7e00-0000-4000-8000-%012d", number),
		Status: "Successful", Reason: "Waiting for instances to warm up before continuing.",
		Percent: 100, Start: "2026-11-30T12:00:00Z", End: "2026-11-30T12:02:31Z"}
	if counter(state, "refresh-reads") <= 1 {
		refresh.Status, refresh.Percent, refresh.End = "InProgress", 0, ""
	}
	return []Refresh{refresh}
}

// counter reads a counter of the state directory, as count of fixture-lib.sh writes it.
func counter(state, name string) int {
	data, err := os.ReadFile(filepath.Join(state, "count-"+name))
	if err != nil {
		return 0
	}
	value, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return value
}

// increment adds one to a counter of the state directory.
func increment(state, name string) {
	value := counter(state, name) + 1
	_ = os.WriteFile(filepath.Join(state, "count-"+name), []byte(strconv.Itoa(value)+"\n"),
		0o600)
}

// repositories sets the images that the docker stand-in pushed: state/ecr holds a
// directory for each repository, with "/" as "_", and a file with the digest for each tag.
// Each repository exists while the home stack holds resources, as it makes them.
func (a *Account) repositories(state string) {
	a.RegistryToken, a.AllRepositories = "fixture-registry-token", true
	a.Repositories = map[string][]RepositoryImage{}
	if !exists(filepath.Join(state, "home-applied")) {
		return
	}
	dirs, _ := os.ReadDir(filepath.Join(state, "ecr"))
	for _, dir := range dirs {
		name := strings.ReplaceAll(dir.Name(), "_", "/")
		tags, _ := os.ReadDir(filepath.Join(state, "ecr", dir.Name()))
		for _, tag := range tags {
			digest, err := os.ReadFile(filepath.Join(state, "ecr", dir.Name(), tag.Name()))
			if err == nil {
				a.Repositories[name] = append(a.Repositories[name], RepositoryImage{
					Tag: tag.Name(), Digest: strings.TrimSpace(string(digest))})
			}
		}
	}
}

// watched marks what the reads of the core tell the stand-ins: the tofu stand-in launches a
// core that crashes once the watch of the installer read the group without an instance
// (core-group-read), and each read of the refreshes counts.
func (a *Account) watched(call Call, state string) {
	switch call.Operation {
	case "autoscaling DescribeAutoScalingGroups":
		if len(a.Groups) == 0 || len(a.Groups[0].Instances) == 0 {
			mark(state, "core-group-read")
		}
	case "autoscaling DescribeInstanceRefreshes":
		increment(state, "refresh-reads")
		for index := range a.Groups {
			a.Groups[index].Refreshes = refreshes(state)
		}
	}
}
