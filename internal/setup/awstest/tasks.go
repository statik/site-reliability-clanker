package awstest

import (
	"cmp"
	"slices"
	"strings"
)

// Task is a task of an ECS cluster.
type Task struct {
	// Cluster is the ARN of the cluster of the task.
	Cluster string
	ARN     string
	Family  string
	// LastStatus and Desired are RUNNING, or STOPPED after StopTask.
	LastStatus string
	Desired    string
}

func init() {
	register("ecs", map[string]handler{
		"DescribeClusters":      (*Account).describeClusters,
		"ListTasks":             (*Account).listTasks,
		"StopTask":              (*Account).stopTask,
		"DescribeTasks":         (*Account).describeTasks,
		"ListTaskDefinitions":   (*Account).listTaskDefinitions,
		"DeleteTaskDefinitions": (*Account).deleteTaskDefinitions,
	})
}

// cluster finds a cluster of a region by its name or its ARN.
func (a *Account) cluster(region, nameOrARN string) (string, bool) {
	for _, arn := range a.clusters(region) {
		if nameOf(arn) == nameOf(nameOrARN) {
			return arn, true
		}
	}
	return "", false
}

// describeClusters answers the clusters that a call names, with their status. ECS answers a
// cluster that it does not know as a failure, not as an error.
func (a *Account) describeClusters(req *request) (any, error) {
	clusters, failures := []map[string]any{}, []map[string]any{}
	for _, name := range req.strs("clusters") {
		arn, found := a.cluster(req.Region, name)
		if !found {
			failures = append(failures, map[string]any{"arn": name, "reason": "MISSING"})
			continue
		}
		clusters = append(clusters, map[string]any{"clusterArn": arn,
			"clusterName": nameOf(arn), "status": cmp.Or(a.ClusterStatus[arn], "ACTIVE")})
	}
	return map[string]any{"clusters": clusters, "failures": failures}, nil
}

// tasksOf returns the tasks of a cluster.
func (a *Account) tasksOf(region, cluster string) []Task {
	found := []Task{}
	arn, known := a.cluster(region, cluster)
	for _, task := range a.Tasks {
		if known && task.Cluster == arn {
			found = append(found, task)
		}
	}
	return found
}

// listTasks lists the tasks of a cluster of a family with a desired status, RUNNING when the
// call names none.
func (a *Account) listTasks(req *request) (any, error) {
	desired := cmp.Or(req.str("desiredStatus"), "RUNNING")
	arns := []string{}
	for _, task := range a.tasksOf(req.Region, req.str("cluster")) {
		family := req.str("family")
		if (family == "" || task.Family == family) && cmp.Or(task.Desired, "RUNNING") == desired {
			arns = append(arns, task.ARN)
		}
	}
	items, next, err := page(arns, req.str("nextToken"), a.pageSize())
	return map[string]any{"taskArns": items, "nextToken": optional(next)}, err
}

func (a *Account) stopTask(req *request) (any, error) {
	for index, task := range a.Tasks {
		if task.ARN == req.str("task") {
			a.Tasks[index].LastStatus, a.Tasks[index].Desired = "STOPPED", "STOPPED"
			return map[string]any{"task": map[string]any{"taskArn": task.ARN,
				"lastStatus": "RUNNING", "desiredStatus": "STOPPED"}}, nil
		}
	}
	return nil, &Error{Code: "InvalidParameterException", Message: "The referenced task " +
		"was not found."}
}

func (a *Account) describeTasks(req *request) (any, error) {
	names := req.strs("tasks")
	tasks := []map[string]any{}
	for _, task := range a.tasksOf(req.Region, req.str("cluster")) {
		if slices.Contains(names, task.ARN) {
			tasks = append(tasks, map[string]any{"taskArn": task.ARN,
				"lastStatus":    cmp.Or(task.LastStatus, "RUNNING"),
				"desiredStatus": cmp.Or(task.Desired, "RUNNING")})
		}
	}
	return map[string]any{"tasks": tasks, "failures": []any{}}, nil
}

// familyOf returns the family of the ARN of a task definition.
func familyOf(arn string) string {
	family, _, _ := strings.Cut(nameOf(arn), ":")
	return family
}

func (a *Account) listTaskDefinitions(req *request) (any, error) {
	status := cmp.Or(req.str("status"), "ACTIVE")
	arns := []string{}
	for _, definition := range a.TaskDefinitions {
		if strings.HasPrefix(familyOf(definition.ARN), req.str("familyPrefix")) &&
			cmp.Or(definition.Status, "ACTIVE") == status {
			arns = append(arns, definition.ARN)
		}
	}
	items, next, err := page(arns, req.str("nextToken"), a.pageSize())
	return map[string]any{"taskDefinitionArns": items, "nextToken": optional(next)}, err
}

// deleteTaskDefinitions deletes inactive revisions, 10 or fewer at a time.
func (a *Account) deleteTaskDefinitions(req *request) (any, error) {
	names := req.strs("taskDefinitions")
	if len(names) > 10 {
		return nil, &Error{Code: "InvalidParameterException",
			Message: "a call deletes 10 task definitions or fewer"}
	}
	deleted := []map[string]any{}
	a.TaskDefinitions = slices.DeleteFunc(a.TaskDefinitions, func(d TaskDefinition) bool {
		if slices.Contains(names, d.ARN) && d.Status == "INACTIVE" {
			deleted = append(deleted, map[string]any{"taskDefinitionArn": d.ARN,
				"status": "DELETE_IN_PROGRESS"})
			return true
		}
		return false
	})
	return map[string]any{"taskDefinitions": deleted, "failures": []any{}}, nil
}
