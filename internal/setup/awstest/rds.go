package awstest

import (
	"cmp"
	"encoding/xml"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// DBInstance is an RDS DB instance. ParameterGroup is the name of its parameter group, and
// ApplyStatus how far RDS applied it: in-sync, pending-reboot or applying. Status is the
// status of the instance, such as available or rebooting. Address and Port are its
// endpoint, and Storage its allocated storage in GiB.
type DBInstance struct {
	Region             string
	ID                 string
	Status             string
	ParameterGroup     string
	ApplyStatus        string
	DeletionProtection bool
	Address            string
	Port               int
	Storage            int
	// Groups are the security groups of the instance, and Tags its tags.
	Groups []string
	Tags   map[string]string
}

// DBSnapshot is a snapshot of RDS of a DB instance. Type is manual or automated, Status
// creating or available, and Created the time of its creation in RFC 3339.
type DBSnapshot struct {
	Region   string
	ID       string
	Instance string
	Type     string
	Status   string
	Created  string
	Storage  int
	Tags     map[string]string
}

func init() {
	register("rds", map[string]handler{
		"DescribeDBInstances":             (*Account).describeDBInstances,
		"RebootDBInstance":                (*Account).rebootDBInstance,
		"ModifyDBInstance":                (*Account).modifyDBInstance,
		"DeleteDBInstance":                (*Account).deleteDBInstance,
		"RestoreDBInstanceFromDBSnapshot": (*Account).restoreDBInstance,
		"DescribeDBSnapshots":             (*Account).describeDBSnapshots,
		"CreateDBSnapshot":                (*Account).createDBSnapshot,
		"DeleteDBSnapshot":                (*Account).deleteDBSnapshot,
	})
}

type dbParameterGroup struct {
	Name        string `xml:"DBParameterGroupName"`
	ApplyStatus string `xml:"ParameterApplyStatus"`
}

type dbInstance struct {
	ID                 string             `xml:"DBInstanceIdentifier"`
	Status             string             `xml:"DBInstanceStatus"`
	ParameterGroups    []dbParameterGroup `xml:"DBParameterGroups>DBParameterGroup"`
	DeletionProtection bool               `xml:"DeletionProtection"`
	Address            string             `xml:"Endpoint>Address,omitempty"`
	Port               int                `xml:"Endpoint>Port,omitempty"`
	Storage            int                `xml:"AllocatedStorage"`
}

func (one DBInstance) answer() dbInstance {
	return dbInstance{ID: one.ID, Status: one.Status, ParameterGroups: []dbParameterGroup{
		{Name: one.ParameterGroup, ApplyStatus: one.ApplyStatus}},
		DeletionProtection: one.DeletionProtection, Address: one.Address, Port: one.Port,
		Storage: one.Storage}
}

// dbInstanceIndex returns the index of the DB instance with an ID in a region, or a refusal
// as RDS gives it.
func (a *Account) dbInstanceIndex(id, region string) (int, error) {
	index := slices.IndexFunc(a.DBInstances, func(one DBInstance) bool {
		return one.ID == id && inRegion(one.Region, region)
	})
	if index < 0 {
		return -1, &Error{Status: http.StatusNotFound, Code: "DBInstanceNotFound",
			Message: "DBInstance " + id + " not found."}
	}
	return index, nil
}

// describeDBInstances answers the instances of the region, or the one with the ID. A
// change ends at the read after it: a rebooted, modified or new instance is then
// available, with its parameter group in sync, and a deleted one is gone.
func (a *Account) describeDBInstances(req *request) (any, error) {
	found := []dbInstance{}
	id := req.Params.Get("DBInstanceIdentifier")
	kept := []DBInstance{}
	for _, one := range a.DBInstances {
		if !inRegion(one.Region, req.Region) || (id != "" && one.ID != id) {
			kept = append(kept, one)
			continue
		}
		found = append(found, one.answer())
		switch one.Status {
		case "deleting":
			continue
		case "rebooting", "modifying", "creating":
			one.Status, one.ApplyStatus = "available", "in-sync"
		}
		kept = append(kept, one)
	}
	a.DBInstances = kept
	if id != "" && len(found) == 0 {
		return nil, &Error{Status: http.StatusNotFound, Code: "DBInstanceNotFound",
			Message: "DBInstance " + id + " not found."}
	}
	items, next, err := page(found, req.Params.Get("Marker"), a.pageSize())
	return struct {
		XMLName   xml.Name     `xml:"DescribeDBInstancesResponse"`
		Instances []dbInstance `xml:"DescribeDBInstancesResult>DBInstances>DBInstance"`
		Marker    string       `xml:"DescribeDBInstancesResult>Marker,omitempty"`
	}{Instances: items, Marker: next}, err
}

// rebootDBInstance starts a reboot of an available instance.
func (a *Account) rebootDBInstance(req *request) (any, error) {
	index, err := a.availableInstance(req)
	if err != nil {
		return nil, err
	}
	a.DBInstances[index].Status = "rebooting"
	return struct {
		XMLName  xml.Name   `xml:"RebootDBInstanceResponse"`
		Instance dbInstance `xml:"RebootDBInstanceResult>DBInstance"`
	}{Instance: a.DBInstances[index].answer()}, nil
}

// availableInstance returns the index of the instance of a call, which must be available.
func (a *Account) availableInstance(req *request) (int, error) {
	index, err := a.dbInstanceIndex(req.Params.Get("DBInstanceIdentifier"), req.Region)
	if err != nil {
		return -1, err
	}
	if a.DBInstances[index].Status != "available" {
		return -1, &Error{Code: "InvalidDBInstanceState",
			Message: "DB instance is not in available state."}
	}
	return index, nil
}

// modifyDBInstance changes the deletion protection of an available instance.
func (a *Account) modifyDBInstance(req *request) (any, error) {
	index, err := a.availableInstance(req)
	if err != nil {
		return nil, err
	}
	if value := req.Params.Get("DeletionProtection"); value != "" {
		a.DBInstances[index].DeletionProtection = value == "true"
		a.DBInstances[index].Status = "modifying"
	}
	return struct {
		XMLName  xml.Name   `xml:"ModifyDBInstanceResponse"`
		Instance dbInstance `xml:"ModifyDBInstanceResult>DBInstance"`
	}{Instance: a.DBInstances[index].answer()}, nil
}

// deleteDBInstance starts the deletion of an instance without deletion protection.
func (a *Account) deleteDBInstance(req *request) (any, error) {
	index, err := a.dbInstanceIndex(req.Params.Get("DBInstanceIdentifier"), req.Region)
	if err != nil {
		return nil, err
	}
	if a.DBInstances[index].DeletionProtection {
		return nil, &Error{Code: "InvalidParameterCombination", Message: "Cannot delete " +
			"protected DB Instance, please disable deletion protection and try again."}
	}
	a.DBInstances[index].Status = "deleting"
	return struct {
		XMLName  xml.Name   `xml:"DeleteDBInstanceResponse"`
		Instance dbInstance `xml:"DeleteDBInstanceResult>DBInstance"`
	}{Instance: a.DBInstances[index].answer()}, nil
}

// restoreDBInstance creates an instance from an available snapshot. Its endpoint is the one
// of RestoredAddress and RestoredPort.
func (a *Account) restoreDBInstance(req *request) (any, error) {
	snapshot, err := a.dbSnapshotIndex(req.Params.Get("DBSnapshotIdentifier"), req.Region)
	if err != nil {
		return nil, err
	}
	id := req.Params.Get("DBInstanceIdentifier")
	if _, err := a.dbInstanceIndex(id, req.Region); err == nil {
		return nil, &Error{Code: "DBInstanceAlreadyExists",
			Message: "DB instance already exists"}
	}
	restored := DBInstance{Region: req.Region, ID: id, Status: "creating",
		ParameterGroup: "default.postgres18", ApplyStatus: "in-sync",
		DeletionProtection: req.Params.Get("DeletionProtection") == "true",
		Address:            a.RestoredAddress, Port: a.RestoredPort,
		Storage: a.DBSnapshots[snapshot].Storage, Groups: memberList(req, "VpcSecurityGroupIds"),
		Tags: queryTags(req)}
	a.DBInstances = append(a.DBInstances, restored)
	return struct {
		XMLName  xml.Name   `xml:"RestoreDBInstanceFromDBSnapshotResponse"`
		Instance dbInstance `xml:"RestoreDBInstanceFromDBSnapshotResult>DBInstance"`
	}{Instance: restored.answer()}, nil
}

type dbSnapshot struct {
	ID       string `xml:"DBSnapshotIdentifier"`
	Instance string `xml:"DBInstanceIdentifier"`
	Type     string `xml:"SnapshotType"`
	Status   string `xml:"Status"`
	Created  string `xml:"SnapshotCreateTime,omitempty"`
	Storage  int    `xml:"AllocatedStorage"`
}

func (one DBSnapshot) answer() dbSnapshot {
	return dbSnapshot{ID: one.ID, Instance: one.Instance, Type: one.Type, Status: one.Status,
		Created: one.Created, Storage: one.Storage}
}

// dbSnapshotIndex returns the index of the snapshot with an ID in a region, or a refusal as
// RDS gives it.
func (a *Account) dbSnapshotIndex(id, region string) (int, error) {
	index := slices.IndexFunc(a.DBSnapshots, func(one DBSnapshot) bool {
		return one.ID == id && inRegion(one.Region, region)
	})
	if index < 0 {
		return -1, &Error{Status: http.StatusNotFound, Code: "DBSnapshotNotFound",
			Message: "DBSnapshot " + id + " not found."}
	}
	return index, nil
}

// describeDBSnapshots answers the snapshots of the region by their ID, their instance and
// their type. A snapshot that is created is available at the read after its creation.
func (a *Account) describeDBSnapshots(req *request) (any, error) {
	id, instance := req.Params.Get("DBSnapshotIdentifier"), req.Params.Get("DBInstanceIdentifier")
	kind := req.Params.Get("SnapshotType")
	found := []dbSnapshot{}
	for index, one := range a.DBSnapshots {
		if !inRegion(one.Region, req.Region) || (id != "" && one.ID != id) ||
			(instance != "" && one.Instance != instance) || (kind != "" && one.Type != kind) {
			continue
		}
		found = append(found, one.answer())
		if one.Status == "creating" {
			a.DBSnapshots[index].Status = "available"
		}
	}
	if id != "" && len(found) == 0 {
		return nil, &Error{Status: http.StatusNotFound, Code: "DBSnapshotNotFound",
			Message: "DBSnapshot " + id + " not found."}
	}
	items, next, err := page(found, req.Params.Get("Marker"), a.pageSize())
	return struct {
		XMLName   xml.Name     `xml:"DescribeDBSnapshotsResponse"`
		Snapshots []dbSnapshot `xml:"DescribeDBSnapshotsResult>DBSnapshots>DBSnapshot"`
		Marker    string       `xml:"DescribeDBSnapshotsResult>Marker,omitempty"`
	}{Snapshots: items, Marker: next}, err
}

// createDBSnapshot starts a manual snapshot of an available instance, created at
// SnapshotTime or at a time after the newest snapshot.
func (a *Account) createDBSnapshot(req *request) (any, error) {
	index, err := a.availableInstance(req)
	if err != nil {
		return nil, err
	}
	id := req.Params.Get("DBSnapshotIdentifier")
	if _, err := a.dbSnapshotIndex(id, req.Region); err == nil {
		return nil, &Error{Code: "DBSnapshotAlreadyExists",
			Message: "Cannot create the snapshot because a snapshot with the identifier " +
				id + " already exists."}
	}
	snapshot := DBSnapshot{Region: req.Region, ID: id, Instance: a.DBInstances[index].ID,
		Type: "manual", Status: "creating", Created: a.nextSnapshotTime(),
		Storage: a.DBInstances[index].Storage, Tags: queryTags(req)}
	a.DBSnapshots = append(a.DBSnapshots, snapshot)
	return struct {
		XMLName  xml.Name   `xml:"CreateDBSnapshotResponse"`
		Snapshot dbSnapshot `xml:"CreateDBSnapshotResult>DBSnapshot"`
	}{Snapshot: snapshot.answer()}, nil
}

// nextSnapshotTime returns a time one second after the snapshot that the account created
// before, from 2026-12-02T13:00:00Z on.
func (a *Account) nextSnapshotTime() string {
	a.snapshotsMade++
	return fmt.Sprintf("2026-12-02T13:%02d:%02dZ", a.snapshotsMade/60, a.snapshotsMade%60)
}

// deleteDBSnapshot deletes a manual snapshot.
func (a *Account) deleteDBSnapshot(req *request) (any, error) {
	index, err := a.dbSnapshotIndex(req.Params.Get("DBSnapshotIdentifier"), req.Region)
	if err != nil {
		return nil, err
	}
	deleted := a.DBSnapshots[index]
	a.DBSnapshots = slices.Delete(a.DBSnapshots, index, index+1)
	return struct {
		XMLName  xml.Name   `xml:"DeleteDBSnapshotResponse"`
		Snapshot dbSnapshot `xml:"DeleteDBSnapshotResult>DBSnapshot"`
	}{Snapshot: deleted.answer()}, nil
}

// queryTags returns the tags of a call of the query protocol, as a list of Key and Value
// below Tags.
func queryTags(req *request) map[string]string {
	tags := map[string]string{}
	for name, values := range req.Params {
		if !strings.HasPrefix(name, "Tags.") || !strings.HasSuffix(name, ".Key") {
			continue
		}
		tags[values[0]] = req.Params.Get(strings.TrimSuffix(name, ".Key") + ".Value")
	}
	return tags
}

// memberList returns the items of a list of the query protocol, in their order.
func memberList(req *request, name string) []string {
	items := []string{}
	for index := 1; ; index++ {
		value := cmp.Or(req.Params.Get(name+".member."+strconv.Itoa(index)),
			req.Params.Get(name+".VpcSecurityGroupId."+strconv.Itoa(index)))
		if value == "" {
			return items
		}
		items = append(items, value)
	}
}
