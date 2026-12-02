package awstest

import (
	"encoding/xml"
	"net/http"
	"slices"
)

// DBInstance is an RDS DB instance. ParameterGroup is the name of its parameter group, and
// ApplyStatus how far RDS applied it: in-sync, pending-reboot or applying. Status is the
// status of the instance, such as available or rebooting.
type DBInstance struct {
	Region         string
	ID             string
	Status         string
	ParameterGroup string
	ApplyStatus    string
}

func init() {
	register("rds", map[string]handler{
		"DescribeDBInstances": (*Account).describeDBInstances,
		"RebootDBInstance":    (*Account).rebootDBInstance,
	})
}

type dbParameterGroup struct {
	Name        string `xml:"DBParameterGroupName"`
	ApplyStatus string `xml:"ParameterApplyStatus"`
}

type dbInstance struct {
	ID              string             `xml:"DBInstanceIdentifier"`
	Status          string             `xml:"DBInstanceStatus"`
	ParameterGroups []dbParameterGroup `xml:"DBParameterGroups>DBParameterGroup"`
}

func (one DBInstance) answer() dbInstance {
	return dbInstance{ID: one.ID, Status: one.Status, ParameterGroups: []dbParameterGroup{
		{Name: one.ParameterGroup, ApplyStatus: one.ApplyStatus}}}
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
// reboot ends at the read after it: the instance is then available, and its parameter
// group in sync.
func (a *Account) describeDBInstances(req *request) (any, error) {
	found := []dbInstance{}
	id := req.Params.Get("DBInstanceIdentifier")
	for index, one := range a.DBInstances {
		if !inRegion(one.Region, req.Region) || (id != "" && one.ID != id) {
			continue
		}
		found = append(found, one.answer())
		if one.Status == "rebooting" {
			a.DBInstances[index].Status, a.DBInstances[index].ApplyStatus = "available",
				"in-sync"
		}
	}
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
	index, err := a.dbInstanceIndex(req.Params.Get("DBInstanceIdentifier"), req.Region)
	if err != nil {
		return nil, err
	}
	if a.DBInstances[index].Status != "available" {
		return nil, &Error{Code: "InvalidDBInstanceState",
			Message: "DB instance is not in available state."}
	}
	a.DBInstances[index].Status = "rebooting"
	return struct {
		XMLName  xml.Name   `xml:"RebootDBInstanceResponse"`
		Instance dbInstance `xml:"RebootDBInstanceResult>DBInstance"`
	}{Instance: a.DBInstances[index].answer()}, nil
}
