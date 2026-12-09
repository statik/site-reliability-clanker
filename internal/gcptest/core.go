package gcptest

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	compute "google.golang.org/api/compute/v1"
	sqladmin "google.golang.org/api/sqladmin/v1"
)

// The core on Google Cloud: what the installer reads and changes of a project in phase 2 and
// in an upgrade.
//
// Compute Engine answers "compute.instanceGroupManagers.listManagedInstances" from
// Project.ManagedInstances by the name of the group, one answer after the other, the last one
// repeating, as a group whose VM starts. A nil answer, or no answer, is a group that is not
// there: 404. "compute.instanceGroupManagers.resize" to 0, in an operation that is done,
// gives the next answer and then a group with no VM, as VMs that stop take a while; a group
// of KeepVMs keeps its VMs. Another size is refused.
// "compute.instances.getSerialPortOutput" answers Project.Serial by the name of the instance,
// from the byte of the query start. "compute.images.list" answers Project.Images, with the
// filter labels.<key>=<value>, and "compute.images.delete" deletes one.
//
// Cloud SQL answers "sqladmin.backupRuns.insert", "sqladmin.backupRuns.list" and
// "sqladmin.backupRuns.delete" on Project.BackupRuns, and "sqladmin.operations.get" with an
// operation that is done: a backup run is SUCCESSFUL at once.

// coreRoutes adds the methods of the core to mux.
func (p *Project) coreRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /compute/v1/projects/{project}/zones/{zone}/instanceGroupManagers/"+
		"{group}/listManagedInstances", p.answer("compute.instanceGroupManagers."+
		"listManagedInstances", p.listManagedInstances))
	mux.HandleFunc("POST /compute/v1/projects/{project}/zones/{zone}/instanceGroupManagers/"+
		"{group}/resize", p.answer("compute.instanceGroupManagers.resize", p.resizeGroup))
	mux.HandleFunc("GET /compute/v1/projects/{project}/zones/{zone}/instances/{instance}/"+
		"serialPort", p.answer("compute.instances.getSerialPortOutput", p.serialPort))
	mux.HandleFunc("GET /compute/v1/projects/{project}/global/images",
		p.answer("compute.images.list", p.listImages))
	mux.HandleFunc("DELETE /compute/v1/projects/{project}/global/images/{image}",
		p.answer("compute.images.delete", p.deleteImage))
	runs := "/sqladmin/v1/projects/{project}/instances/{instance}/backupRuns"
	mux.HandleFunc("POST "+runs, p.answer("sqladmin.backupRuns.insert", p.insertBackupRun))
	mux.HandleFunc("GET "+runs, p.answer("sqladmin.backupRuns.list", p.listBackupRuns))
	mux.HandleFunc("DELETE "+runs+"/{id}", p.answer("sqladmin.backupRuns.delete",
		p.deleteBackupRun))
	mux.HandleFunc("GET /sqladmin/v1/projects/{project}/operations/{operation}",
		p.answer("sqladmin.operations.get", p.sqlOperation))
}

func (p *Project) listManagedInstances(r *http.Request, _ []byte) (any, error) {
	group := r.PathValue("group")
	answers := p.ManagedInstances[group]
	if len(answers) > 1 {
		p.ManagedInstances[group] = answers[1:]
	}
	if len(answers) == 0 || answers[0] == nil {
		return nil, notFound("projects/" + p.ID + "/zones/" + r.PathValue("zone") +
			"/instanceGroupManagers/" + group)
	}
	return compute.InstanceGroupManagersListManagedInstancesResponse{
		ManagedInstances: answers[0]}, nil
}

func (p *Project) resizeGroup(r *http.Request, _ []byte) (any, error) {
	group := r.PathValue("group")
	answers := p.ManagedInstances[group]
	if len(answers) == 0 || answers[0] == nil {
		return nil, notFound("projects/" + p.ID + "/zones/" + r.PathValue("zone") +
			"/instanceGroupManagers/" + group)
	}
	if r.URL.Query().Get("size") != "0" {
		return nil, Error{Reason: "invalid", Message: "gcptest resizes a group only to 0"}
	}
	if !slices.Contains(p.KeepVMs, group) {
		p.ManagedInstances[group] = [][]*compute.ManagedInstance{answers[0], {}}
	}
	return compute.Operation{Name: "resize-" + group, Status: "DONE",
		OperationType: "compute.instanceGroupManagers.resize"}, nil
}

func (p *Project) serialPort(r *http.Request, _ []byte) (any, error) {
	name := r.PathValue("instance")
	output, found := p.Serial[name]
	if !found {
		return nil, notFound("projects/" + p.ID + "/zones/" + r.PathValue("zone") +
			"/instances/" + name)
	}
	start, err := strconv.Atoi(cmpOr(r.URL.Query().Get("start"), "0"))
	if err != nil || start < 0 {
		return nil, Error{Reason: "invalid", Message: "Invalid value for start"}
	}
	start = min(start, len(output))
	return compute.SerialPortOutput{Contents: output[start:], Start: int64(start),
		Next: int64(len(output))}, nil
}

func cmpOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// listImages answers the images in the order of their names, with a filter of one label.
func (p *Project) listImages(r *http.Request, _ []byte) (any, error) {
	key, value, filtered := strings.Cut(strings.TrimPrefix(r.URL.Query().Get("filter"),
		"labels."), "=")
	key, value = strings.TrimSpace(key), strings.Trim(strings.TrimSpace(value), `"`)
	names := make([]string, 0, len(p.Images))
	for name := range p.Images {
		names = append(names, name)
	}
	slices.Sort(names)
	list := compute.ImageList{Kind: "compute#imageList", Items: []*compute.Image{}}
	for _, name := range names {
		if image := p.Images[name]; !filtered || image.Labels[key] == value {
			list.Items = append(list.Items, image)
		}
	}
	return list, nil
}

// deleteImage deletes an image and answers an operation that is done.
func (p *Project) deleteImage(r *http.Request, _ []byte) (any, error) {
	name := r.PathValue("image")
	if _, found := p.Images[name]; !found {
		return nil, notFound("projects/" + p.ID + "/global/images/" + name)
	}
	delete(p.Images, name)
	p.serial++
	return compute.Operation{Name: "operation-" + strconv.Itoa(p.serial), Status: "DONE",
		OperationType: "delete", TargetLink: "projects/" + p.ID + "/global/images/" + name}, nil
}

func (p *Project) insertBackupRun(r *http.Request, body []byte) (any, error) {
	var run sqladmin.BackupRun
	if err := json.Unmarshal(body, &run); err != nil {
		return nil, Error{Reason: "invalid", Message: "read the backup run: " + err.Error()}
	}
	p.serial++
	run.Id, run.Instance = int64(p.serial), r.PathValue("instance")
	run.Type, run.Status = "ON_DEMAND", "SUCCESSFUL"
	run.EndTime = "2026-12-04T10:00:" + twoDigits(p.serial) + "Z"
	p.BackupRuns = append(p.BackupRuns, &run)
	return sqladmin.Operation{Name: "operation-" + strconv.Itoa(p.serial), Status: "DONE",
		OperationType: "BACKUP_VOLUME"}, nil
}

func twoDigits(n int) string {
	return strconv.Itoa(n/10%6) + strconv.Itoa(n%10)
}

func (p *Project) listBackupRuns(r *http.Request, _ []byte) (any, error) {
	answer := sqladmin.BackupRunsListResponse{Items: []*sqladmin.BackupRun{}}
	for _, run := range p.BackupRuns {
		if run.Instance == r.PathValue("instance") {
			answer.Items = append(answer.Items, run)
		}
	}
	return answer, nil
}

func (p *Project) deleteBackupRun(r *http.Request, _ []byte) (any, error) {
	for index, run := range p.BackupRuns {
		if strconv.FormatInt(run.Id, 10) == r.PathValue("id") &&
			run.Instance == r.PathValue("instance") {
			p.BackupRuns = slices.Delete(p.BackupRuns, index, index+1)
			p.serial++
			return sqladmin.Operation{Name: "operation-" + strconv.Itoa(p.serial),
				Status: "DONE", OperationType: "DELETE_BACKUP"}, nil
		}
	}
	return nil, notFound("backupRuns/" + r.PathValue("id"))
}

func (p *Project) sqlOperation(r *http.Request, _ []byte) (any, error) {
	return sqladmin.Operation{Name: r.PathValue("operation"), Status: "DONE"}, nil
}
