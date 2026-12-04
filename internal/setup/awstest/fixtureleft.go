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
// (home-applied), with the names that the tofu stand-in gives them: the parts that the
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
// the images and snapshots that ops made (images, "image snapshot name tagged|untagged
// [volume type]";
// snapshots, "snapshot name tagged|untagged"), where tagged means that the resource has
// the tag of the environment, and the state files that the tofu stand-in keeps in the
// state bucket (s3/, with "/" as "_").
func (a *Account) stored(state, env string) {
	for _, line := range fields(filepath.Join(state, "taskdefs")) {
		if len(line) == 2 {
			a.TaskDefinitions = append(a.TaskDefinitions, TaskDefinition{ARN: line[0],
				Status: line[1]})
		}
	}
	a.Images, a.Snapshots = nil, nil
	for _, line := range fields(filepath.Join(state, "images")) {
		if len(line) >= 4 {
			one := Image{Region: fixtureRegion, ID: line[0], SnapshotID: line[1],
				Name: line[2], Tags: madeTags(line[2], line[3], env)}
			if len(line) == 5 {
				one.VolumeType = line[4]
			}
			a.Images = append(a.Images, one)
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
// the tag of the environment when ops or the installer gave it.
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

// removed marks in the files of the state what a call of the installer or of the removal
// changed: the stop of the core (core-stopped), the stop of the runner task
// (tasks-stopped), the deletion of task definitions (taskdefs), the tag of an image or a
// snapshot that ops made, the removal of one (images, snapshots), and the end of the
// deletion protection of the database (database-unprotected).
func removed(call Call, state string) {
	switch call.Operation {
	case "autoscaling UpdateAutoScalingGroup":
		mark(state, "core-stopped")
	case "ecs StopTask":
		mark(state, "tasks-stopped")
	case "ecs DeleteTaskDefinitions":
		drop(filepath.Join(state, "taskdefs"), call.Params["taskDefinitions"])
	case "ec2 CreateTags":
		markTagged(state, list(call.Params, "ResourceId"))
	case "ec2 DeregisterImage":
		drop(filepath.Join(state, "images"), call.Params["ImageId"])
	case "ec2 DeleteSnapshot":
		drop(filepath.Join(state, "snapshots"), call.Params["SnapshotId"])
	case "rds ModifyDBInstance":
		if call.Params.Get("DeletionProtection") == "false" {
			mark(state, "database-unprotected")
		}
	}
}

// markTagged marks the images and the snapshots of the state with the IDs as tagged with
// the environment.
func markTagged(state string, ids []string) {
	for _, name := range []string{"images", "snapshots"} {
		rewrite(filepath.Join(state, name), func(line []string) []string {
			if slices.Contains(ids, line[0]) {
				line[len(line)-1] = "tagged"
			}
			return line
		})
	}
}

// drop removes the lines of a file of the state whose first field is one of ids.
func drop(path string, ids []string) {
	rewrite(path, func(line []string) []string {
		if slices.Contains(ids, line[0]) {
			return nil
		}
		return line
	})
}

// rewrite changes each line of a file of the state that has fields: change returns its new
// fields, or none to remove it. Without the file it does nothing.
func rewrite(path string, change func(line []string) []string) {
	lines := fields(path)
	if lines == nil {
		return
	}
	kept := []string{}
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		if line = change(line); len(line) > 0 {
			kept = append(kept, strings.Join(line, " ")+"\n")
		}
	}
	_ = os.WriteFile(path, []byte(strings.Join(kept, "")), 0o600)
}
