package awstest

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The ARN prefix of the resources of the fixture account in its region.
const fixtureARN = "arn:aws:ecs:" + fixtureRegion + ":" + DefaultID + ":"

// held sets what the home stack holds in the fixture account while it holds resources
// (home-applied), with the names that the bash stand-in gave them: the parts that the
// removal finds by name, the cluster and its runner task, and a tagged database. The task
// stops when the removal stops it (tasks-stopped).
func (a *Account) held(state, env string) {
	a.Policies, a.InstanceProfiles, a.LogGroups, a.Aliases = nil, nil, nil, nil
	a.Clusters, a.Tasks, a.Tagged = nil, nil, map[string]map[string]string{}
	if !exists(filepath.Join(state, "home-applied")) {
		return
	}
	a.Policies = []Policy{{Name: "clanker-fixture-boundary"}}
	a.InstanceProfiles = []string{"clanker-fixture-core"}
	a.LogGroups = []string{"/clanker/fixture/runner"}
	a.Aliases = []string{"alias/clanker-fixture-settings"}
	a.Parameters["/src/fixture/CLANKER_DATABASE_URL"] = "postgres://fixture"
	a.Tagged["arn:aws:rds:"+fixtureRegion+":"+DefaultID+":db:clanker"] =
		map[string]string{"clanker_env": env}
	cluster := fixtureARN + "cluster/clanker-" + env
	task := Task{Cluster: cluster, ARN: fixtureARN + "task/clanker-" + env + "/0f1c7e",
		Family: "clanker-" + env + "-runner", LastStatus: "RUNNING", Desired: "RUNNING"}
	if exists(filepath.Join(state, "tasks-stopped")) {
		task.LastStatus, task.Desired = "STOPPED", "STOPPED"
	}
	a.Clusters, a.Tasks = []string{cluster}, []Task{task}
}

// stored sets what the stand-ins keep in files of the state directory: the task
// definitions that the destroy of the tofu stand-in deregistered (taskdefs, "ARN STATUS"),
// the images and snapshots that ops made (images, "image snapshot name tagged|untagged";
// snapshots, "snapshot name tagged|untagged"), and the state files that the tofu stand-in
// keeps in the state bucket (s3/, with "/" as "_").
func (a *Account) stored(state, env string) {
	for _, line := range fields(filepath.Join(state, "taskdefs")) {
		if len(line) == 2 {
			a.TaskDefinitions = append(a.TaskDefinitions, TaskDefinition{ARN: line[0],
				Status: line[1]})
		}
	}
	a.Images, a.Snapshots = nil, nil
	for _, line := range fields(filepath.Join(state, "images")) {
		if len(line) == 4 {
			a.Images = append(a.Images, Image{Region: fixtureRegion, ID: line[0],
				SnapshotID: line[1], Name: line[2], Tags: madeTags(line[2], line[3], env)})
		}
	}
	for _, line := range fields(filepath.Join(state, "snapshots")) {
		if len(line) == 3 {
			a.Snapshots = append(a.Snapshots, Snapshot{Region: fixtureRegion, ID: line[0],
				Tags: madeTags(line[1], line[2], env)})
		}
	}
	files, _ := os.ReadDir(filepath.Join(state, "s3"))
	for index := range a.Buckets {
		if !strings.Contains(a.Buckets[index].Name, "-state-") {
			continue
		}
		for _, file := range files {
			a.Buckets[index].Objects = append(a.Buckets[index].Objects,
				strings.ReplaceAll(file.Name(), "_", "/"))
		}
	}
}

// madeTags are the tags of an image or a snapshot that ops made: Name and CreatedBy, and
// the tag of the environment once the installer tagged it.
func madeTags(name, tagged, env string) map[string]string {
	tags := map[string]string{"Name": name, "CreatedBy": "ops"}
	if tagged == "tagged" {
		tags["clanker_env"] = env
	}
	return tags
}

// fields returns the fields of each line of a file, or nothing without the file.
func fields(path string) [][]string {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	lines := [][]string{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		lines = append(lines, strings.Fields(scanner.Text()))
	}
	return lines
}

// removed marks what a call of the removal changed, as the bash stand-in did: the stop of
// the core (core-stopped), the stop of the runner task (tasks-stopped) and the deletion of
// task definitions (taskdefs).
func removed(call Call, state string) {
	switch call.Operation {
	case "autoscaling UpdateAutoScalingGroup":
		mark(state, "core-stopped")
	case "ecs StopTask":
		mark(state, "tasks-stopped")
	case "ecs DeleteTaskDefinitions":
		deleted := call.Params["taskDefinitions"]
		kept := []string{}
		for _, line := range fields(filepath.Join(state, "taskdefs")) {
			if len(line) > 0 && !slices.Contains(deleted, line[0]) {
				kept = append(kept, strings.Join(line, " "))
			}
		}
		text := strings.Join(kept, "\n")
		if text != "" {
			text += "\n"
		}
		_ = os.WriteFile(filepath.Join(state, "taskdefs"), []byte(text), 0o600)
	}
}
