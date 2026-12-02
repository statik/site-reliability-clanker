package awstest

import (
	"encoding/base64"
	"encoding/xml"
	"net/http"
	"slices"
	"strconv"
)

// Group is an Auto Scaling group.
type Group struct {
	Name string
	// Version is the version of the launch template of the group.
	Version   string
	Instances []GroupInstance
	// Refreshes are the instance refreshes of the group, the newest first.
	Refreshes []Refresh
	// Min and Desired are the sizes of the group.
	Min, Desired int
}

// GroupInstance is an instance of an Auto Scaling group.
type GroupInstance struct {
	ID        string
	Lifecycle string
	Health    string
	// Version is the version of the launch template of the instance.
	Version string
}

// Refresh is an instance refresh of an Auto Scaling group. Start and End are RFC 3339
// times; an empty End is a refresh that runs.
type Refresh struct {
	ID      string
	Status  string
	Reason  string
	Percent int
	Start   string
	End     string
}

// Target is a target of a target group of Elastic Load Balancing.
type Target struct {
	ID          string
	State       string
	Reason      string
	Description string
}

func init() {
	register("autoscaling", map[string]handler{
		"DescribeAutoScalingGroups": (*Account).describeAutoScalingGroups,
		"DescribeInstanceRefreshes": (*Account).describeInstanceRefreshes,
		"UpdateAutoScalingGroup":    (*Account).updateAutoScalingGroup,
	})
	register("elasticloadbalancing", map[string]handler{
		"DescribeTargetHealth": (*Account).describeTargetHealth,
	})
	register("ec2", map[string]handler{"GetConsoleOutput": (*Account).getConsoleOutput})
}

type launchTemplate struct {
	ID      string `xml:"LaunchTemplateId"`
	Version string `xml:"Version"`
}

func (a *Account) describeAutoScalingGroups(req *request) (any, error) {
	names := list(req.Params, "AutoScalingGroupNames.member")
	type instance struct {
		ID        string         `xml:"InstanceId"`
		Lifecycle string         `xml:"LifecycleState"`
		Health    string         `xml:"HealthStatus"`
		Template  launchTemplate `xml:"LaunchTemplate"`
	}
	type group struct {
		Name      string         `xml:"AutoScalingGroupName"`
		Template  launchTemplate `xml:"LaunchTemplate"`
		Instances []instance     `xml:"Instances>member"`
		Min       int            `xml:"MinSize"`
		Max       int            `xml:"MaxSize"`
		Desired   int            `xml:"DesiredCapacity"`
	}
	found := []group{}
	for _, one := range a.Groups {
		if len(names) > 0 && !slices.Contains(names, one.Name) {
			continue
		}
		item := group{Name: one.Name, Min: one.Min, Max: 1, Desired: one.Desired,
			Template: launchTemplate{ID: "lt-f1c7e0", Version: one.Version}}
		for _, member := range one.Instances {
			item.Instances = append(item.Instances, instance{ID: member.ID,
				Lifecycle: member.Lifecycle, Health: member.Health,
				Template: launchTemplate{ID: "lt-f1c7e0", Version: member.Version}})
		}
		found = append(found, item)
	}
	items, next, err := page(found, req.Params.Get("NextToken"), a.pageSize())
	return struct {
		XMLName xml.Name `xml:"DescribeAutoScalingGroupsResponse"`
		Groups  []group  `xml:"DescribeAutoScalingGroupsResult>AutoScalingGroups>member"`
		Next    string   `xml:"DescribeAutoScalingGroupsResult>NextToken,omitempty"`
	}{Groups: items, Next: next}, err
}

func (a *Account) group(name string) (Group, bool) {
	index := slices.IndexFunc(a.Groups, func(group Group) bool { return group.Name == name })
	if index < 0 {
		return Group{}, false
	}
	return a.Groups[index], true
}

func (a *Account) describeInstanceRefreshes(req *request) (any, error) {
	type refresh struct {
		ID      string `xml:"InstanceRefreshId"`
		Group   string `xml:"AutoScalingGroupName"`
		Status  string `xml:"Status"`
		Reason  string `xml:"StatusReason,omitempty"`
		Percent int    `xml:"PercentageComplete"`
		Start   string `xml:"StartTime,omitempty"`
		End     string `xml:"EndTime,omitempty"`
	}
	name := req.Params.Get("AutoScalingGroupName")
	group, _ := a.group(name)
	found := []refresh{}
	for _, one := range group.Refreshes {
		found = append(found, refresh{ID: one.ID, Group: name, Status: one.Status,
			Reason: one.Reason, Percent: one.Percent, Start: one.Start, End: one.End})
	}
	items, next, err := page(found, req.Params.Get("NextToken"), a.pageSize())
	return struct {
		XMLName   xml.Name  `xml:"DescribeInstanceRefreshesResponse"`
		Refreshes []refresh `xml:"DescribeInstanceRefreshesResult>InstanceRefreshes>member"`
		Next      string    `xml:"DescribeInstanceRefreshesResult>NextToken,omitempty"`
	}{Refreshes: items, Next: next}, err
}

func (a *Account) describeTargetHealth(req *request) (any, error) {
	group := req.Params.Get("TargetGroupArn")
	targets, found := a.TargetGroups[group]
	if !found {
		return nil, &Error{Status: http.StatusBadRequest, Code: "TargetGroupNotFound",
			Message: "One or more target groups not found"}
	}
	type health struct {
		ID          string `xml:"Target>Id"`
		Port        int    `xml:"Target>Port"`
		State       string `xml:"TargetHealth>State"`
		Reason      string `xml:"TargetHealth>Reason,omitempty"`
		Description string `xml:"TargetHealth>Description,omitempty"`
	}
	answers := []health{}
	for _, target := range targets {
		answers = append(answers, health{ID: target.ID, Port: 8080, State: target.State,
			Reason: target.Reason, Description: target.Description})
	}
	return struct {
		XMLName xml.Name `xml:"DescribeTargetHealthResponse"`
		Targets []health `xml:"DescribeTargetHealthResult>TargetHealthDescriptions>member"`
	}{Targets: answers}, nil
}

// getConsoleOutput answers the console of an instance in base64, as EC2 does. An instance
// without a console has no output.
func (a *Account) getConsoleOutput(req *request) (any, error) {
	id := req.Params.Get("InstanceId")
	answer := struct {
		XMLName xml.Name `xml:"GetConsoleOutputResponse"`
		ID      string   `xml:"instanceId"`
		Output  string   `xml:"output,omitempty"`
		Latest  string   `xml:"latest,omitempty"`
	}{ID: id, Latest: strconv.FormatBool(req.Params.Get("Latest") == "true")}
	if text, found := a.Consoles[id]; found {
		answer.Output = base64.StdEncoding.EncodeToString([]byte(text))
	}
	return answer, nil
}

// updateAutoScalingGroup sets the sizes of a group. A group without a desired instance has
// no instance at once.
func (a *Account) updateAutoScalingGroup(req *request) (any, error) {
	name := req.Params.Get("AutoScalingGroupName")
	index := slices.IndexFunc(a.Groups, func(group Group) bool { return group.Name == name })
	if index < 0 {
		return nil, &Error{Code: "ValidationError",
			Message: "AutoScalingGroup name not found - " + name}
	}
	group := &a.Groups[index]
	if value := req.Params.Get("MinSize"); value != "" {
		group.Min, _ = strconv.Atoi(value)
	}
	if value := req.Params.Get("DesiredCapacity"); value != "" {
		group.Desired, _ = strconv.Atoi(value)
	}
	if group.Desired == 0 {
		group.Instances = nil
	}
	return struct {
		XMLName xml.Name `xml:"UpdateAutoScalingGroupResponse"`
	}{}, nil
}
