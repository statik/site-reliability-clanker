package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/statik/site-reliability-clanker/internal/permtable"
)

const (
	testAccount = "000000000000"
	nodeARN     = "arn:aws:iam::000000000000:role/clanker-workload/test-env/clanker-test-env-node"
	otherARN    = "arn:aws:iam::000000000000:role/other/other-node"
)

// lookupTrail answers LookupEvents with the events of the attribute of the lookup, one event
// to a page, and records each lookup as key=value.
type lookupTrail struct {
	events  map[string][]types.Event
	lookups []string
}

func (f *lookupTrail) LookupEvents(_ context.Context, input *cloudtrail.LookupEventsInput,
	_ ...func(*cloudtrail.Options)) (*cloudtrail.LookupEventsOutput, error) {
	attribute := input.LookupAttributes[0]
	key := string(attribute.AttributeKey) + "=" + aws.ToString(attribute.AttributeValue)
	f.lookups = append(f.lookups, key)
	events := f.events[key]
	if len(events) == 0 {
		return &cloudtrail.LookupEventsOutput{}, nil
	}
	page := 0
	if token := aws.ToString(input.NextToken); token != "" {
		page = len(token)
	}
	output := &cloudtrail.LookupEventsOutput{Events: events[page : page+1]}
	if page+1 < len(events) {
		output.NextToken = aws.String(strings.Repeat("x", page+1))
	}
	return output, nil
}

// trailEvent is an event of the event history with its record and resources.
func trailEvent(t *testing.T, id string, record map[string]any,
	resources ...string) types.Event {
	t.Helper()
	text, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	event := types.Event{EventId: aws.String(id), CloudTrailEvent: aws.String(string(text))}
	for i := 0; i+1 < len(resources); i += 2 {
		event.Resources = append(event.Resources, types.Resource{
			ResourceType: aws.String(resources[i]), ResourceName: aws.String(resources[i+1])})
	}
	return event
}

func assumeRole(t *testing.T, id, role, session string) types.Event {
	return trailEvent(t, id, map[string]any{"eventSource": "sts.amazonaws.com",
		"eventName": "AssumeRole", "userIdentity": map[string]any{"type": "AWSService",
			"invokedBy": "ec2.amazonaws.com"},
		"requestParameters": map[string]any{"roleArn": role, "roleSessionName": session}},
		"AWS::IAM::Role", role)
}

func sessionCall(t *testing.T, id, issuer, name, errorCode string,
	request map[string]any) types.Event {
	record := map[string]any{"eventSource": "ec2.amazonaws.com", "eventName": name,
		"userIdentity": map[string]any{"type": "AssumedRole", "sessionContext": map[string]any{
			"sessionIssuer": map[string]any{"arn": issuer}}},
		"requestParameters": request}
	if errorCode != "" {
		record["errorCode"] = errorCode
	}
	return trailEvent(t, id, record, "AWS::EC2::NetworkInterface", "eni-0123456789abcdef0")
}

func nodeTrail(t *testing.T) *lookupTrail {
	create := map[string]any{"subnetId": "subnet-0000000a", "groupSet": map[string]any{
		"items": []any{map[string]any{"groupId": "sg-0000000000000000a"}}},
		"tagSpecificationSet": map[string]any{"items": []any{map[string]any{
			"resourceType": "network-interface", "tags": []any{
				map[string]any{"key": "cluster.k8s.amazonaws.com/name",
					"value": "clanker-test-env"},
				map[string]any{"key": "node.k8s.amazonaws.com/instance_id", "value": "i-1"},
			}}}}}
	return &lookupTrail{events: map[string][]types.Event{
		"ResourceName=" + nodeARN: {
			assumeRole(t, "a1", nodeARN, "i-1"),
			assumeRole(t, "a2", otherARN, "i-other"),
			trailEvent(t, "a3", map[string]any{"eventSource": "iam.amazonaws.com",
				"eventName": "AttachRolePolicy", "requestParameters": map[string]any{
					"roleName": "clanker-test-env-node"}}),
			assumeRole(t, "a4", nodeARN, "i-1"),
		},
		"Username=i-1": {
			sessionCall(t, "c1", nodeARN, "CreateNetworkInterface", "", create),
			sessionCall(t, "c2", otherARN, "DeleteNetworkInterface", "", nil),
			sessionCall(t, "c3", nodeARN, "CreateNetworkInterface", "UnauthorizedOperation", nil),
			sessionCall(t, "c1", nodeARN, "CreateNetworkInterface", "", create),
		},
	}}
}

func TestTheCollectionReadsTheCallsOfEachSessionOfARole(t *testing.T) {
	dir := t.TempDir()
	trail := nodeTrail(t)
	var progress strings.Builder
	collector := workloadCollector{trails: []regionTrail{{region: "us-east-1",
		trail: permtable.Trail{CloudTrail: trail}}}, dir: dir, progress: &progress}
	found, err := collector.collectRole(context.Background(), "node", nodeARN)
	if err != nil {
		t.Fatal(err)
	}
	if found.Sessions != 1 || !reflect.DeepEqual(found.AssumedBy,
		map[string]int{"ec2.amazonaws.com": 2}) {
		t.Errorf("sessions %d, assumed by %v; want the one session of the role, assumed twice",
			found.Sessions, found.AssumedBy)
	}
	want := []string{"ResourceName=" + nodeARN, "Username=i-1"}
	if got := slices.Compact(slices.Clone(trail.lookups)); !slices.Equal(got, want) {
		t.Errorf("lookups %v; want %v", got, want)
	}
	if len(found.Calls) != 1 {
		t.Fatalf("calls %+v; want one group for the calls of the role", found.Calls)
	}
	group := found.Calls[0]
	wantGroup := callGroup{Action: "ec2:CreateNetworkInterface", Calls: 2,
		Errors:        map[string]int{"UnauthorizedOperation": 1},
		ResourceTypes: map[string]int{"AWS::EC2::NetworkInterface": 2},
		RequestTagKeys: []string{"cluster.k8s.amazonaws.com/name",
			"node.k8s.amazonaws.com/instance_id"}}
	if !reflect.DeepEqual(*group, wantGroup) {
		t.Errorf("group %+v; want %+v (the other role and the repeated event left out)", *group,
			wantGroup)
	}
	if !found.ids["eni-0123456789abcdef0"] || !found.ids["sg-0000000000000000a"] {
		t.Errorf("ids %v; want the interface and the group of the calls", found.ids)
	}
	wantLines(t, filepath.Join(dir, "node-assume.jsonl"), 2)
	wantLines(t, filepath.Join(dir, "node-calls.jsonl"), 2)
}

// wantLines checks that a file of events has the lines and that only its owner can read it.
func wantLines(t *testing.T, path string, lines int) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("%s has mode %s, want 0600", path, info.Mode())
	}
	count := 0
	for scanner := bufio.NewScanner(file); scanner.Scan(); count++ {
		var stored storedEvent
		if err := json.Unmarshal(scanner.Bytes(), &stored); err != nil || len(stored.Record) == 0 {
			t.Errorf("%s line %d is not an event: %v", path, count+1, err)
		}
	}
	if count != lines {
		t.Errorf("%s has %d events, want %d", path, count, lines)
	}
}

func TestEachLookupWaitsForTheIntervalAfterThePreviousOne(t *testing.T) {
	clock := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	var waits []time.Duration
	paced := &pacedTrail{api: &lookupTrail{}, interval: 600 * time.Millisecond,
		now: func() time.Time { return clock },
		pause: func(_ context.Context, wait time.Duration) error {
			waits = append(waits, wait)
			clock = clock.Add(wait)
			return nil
		}}
	input := &cloudtrail.LookupEventsInput{LookupAttributes: []types.LookupAttribute{{
		AttributeKey: types.LookupAttributeKeyUsername, AttributeValue: aws.String("s")}}}
	for range 2 {
		if _, err := paced.LookupEvents(context.Background(), input); err != nil {
			t.Fatal(err)
		}
	}
	clock = clock.Add(time.Second)
	if _, err := paced.LookupEvents(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(waits, []time.Duration{600 * time.Millisecond}) {
		t.Fatalf("waits %v; want one wait between the first two lookups only", waits)
	}
}

func TestTheTagKeysOfARequestComeFromEachFormOfTags(t *testing.T) {
	cases := map[string]string{
		"CreateTags of EC2": `{"resourcesSet":{"items":[{"resourceId":"eni-1"}]},` +
			`"tagSet":{"items":[{"key":"a","value":"1"}]}}`,
		"CreateAccessPoint of EFS":   `{"fileSystemId":"fs-1","tags":[{"key":"a","value":"1"}]}`,
		"a key outside of the tags":  `{"key":"not-a-tag","tags":[{"key":"a","value":"1"}]}`,
		"no parameters":              `null`,
		"parameters that are broken": `{`,
	}
	for name, parameters := range cases {
		got := requestTagKeys(json.RawMessage(parameters))
		want := []string{"a"}
		if strings.HasPrefix(name, "no") || strings.Contains(name, "broken") {
			want = nil
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: tag keys %v, want %v", name, got, want)
		}
	}
}

func TestWhatTheCollectionPrintsHasNoAccountID(t *testing.T) {
	var out strings.Builder
	masked := maskedWriter{w: &out, account: "123456789012"}
	text := "arn:aws:iam::123456789012:role/x and 210987654321\n"
	if _, err := masked.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "arn:aws:iam::<account>:role/x and <account>\n" {
		t.Fatalf("printed %q; want each account ID masked", got)
	}
}

// fakeEC2 answers the describe calls with the resources that exist.
type fakeEC2 struct {
	interfaces []ec2types.NetworkInterface
	groups     []ec2types.SecurityGroup
}

func (f fakeEC2) DescribeNetworkInterfaces(_ context.Context,
	input *ec2.DescribeNetworkInterfacesInput, _ ...func(*ec2.Options)) (
	*ec2.DescribeNetworkInterfacesOutput, error) {
	var found []ec2types.NetworkInterface
	for _, eni := range f.interfaces {
		if slices.Contains(input.Filters[0].Values, aws.ToString(eni.NetworkInterfaceId)) {
			found = append(found, eni)
		}
	}
	return &ec2.DescribeNetworkInterfacesOutput{NetworkInterfaces: found}, nil
}

func (f fakeEC2) DescribeSecurityGroups(_ context.Context,
	input *ec2.DescribeSecurityGroupsInput, _ ...func(*ec2.Options)) (
	*ec2.DescribeSecurityGroupsOutput, error) {
	var found []ec2types.SecurityGroup
	for _, group := range f.groups {
		if slices.Contains(input.Filters[0].Values, aws.ToString(group.GroupId)) {
			found = append(found, group)
		}
	}
	return &ec2.DescribeSecurityGroupsOutput{SecurityGroups: found}, nil
}

func TestTheTagsOfTheResourcesAreThoseThatExistNow(t *testing.T) {
	client := fakeEC2{
		interfaces: []ec2types.NetworkInterface{{NetworkInterfaceId: aws.String("eni-1"),
			TagSet: []ec2types.Tag{{Key: aws.String("cluster.k8s.amazonaws.com/name"),
				Value: aws.String("clanker-test-env")}}}},
		groups: []ec2types.SecurityGroup{{GroupId: aws.String("sg-1"),
			Tags: []ec2types.Tag{{Key: aws.String("aws:eks:cluster-name"),
				Value: aws.String("clanker-test-env")}}}},
	}
	tags, err := resourceTags(context.Background(), client, []string{"eni-1", "eni-gone", "sg-1"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]string{
		"eni-1": {"cluster.k8s.amazonaws.com/name": "clanker-test-env"},
		"sg-1":  {"aws:eks:cluster-name": "clanker-test-env"},
	}
	if !reflect.DeepEqual(tags, want) {
		t.Fatalf("tags %v; want %v without the deleted interface", tags, want)
	}
	var out strings.Builder
	printTagKeys(&out, tags)
	if !strings.Contains(out.String(), "1 eni-* that the calls name and that exist now: "+
		"cluster.k8s.amazonaws.com/name (1)") {
		t.Errorf("printed %q; want the tag keys of the interfaces", out.String())
	}
}

func TestTheEventsGoToADirectoryThatOnlyItsOwnerCanOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "events")
	if got, err := privateDir(dir); err != nil || got == "" {
		t.Fatalf("a new directory: %q, %v", got, err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the new directory has mode %v (%v), want 0700", info.Mode(), err)
	}
	open := t.TempDir()
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := privateDir(open); err == nil || !strings.Contains(err.Error(), "chmod 700") {
		t.Errorf("a directory that others can open: %v; want it refused", err)
	}
	if _, err := privateDir("."); err == nil {
		t.Error("a directory in the git checkout must be refused")
	}
}

func TestTheCollectionNeedsAnEnvironmentARegionAndAHistoryOfAtMost90Days(t *testing.T) {
	out := filepath.Join(t.TempDir(), "events")
	for name, args := range map[string][]string{
		"no environment": {"-region", "us-east-1", "-out", out},
		"no region":      {"-env", "e", "-out", out},
		"no directory":   {"-env", "e", "-region", "us-east-1"},
		"91 days":        {"-env", "e", "-region", "us-east-1", "-out", out, "-days", "91"},
		"0 days":         {"-env", "e", "-region", "us-east-1", "-out", out, "-days", "0"},
	} {
		if _, err := parseWorkloadCalls(args); err == nil {
			t.Errorf("%s: the options must be refused", name)
		}
	}
	opts, err := parseWorkloadCalls([]string{"-env", "e", "-region", "us-east-1", "-out", out})
	if err != nil || opts.days != maxHistoryDays {
		t.Fatalf("options %+v, %v; want 90 days by default", opts, err)
	}
	if got := workloadRoleARN("aws", testAccount, "e", "efs-csi"); got !=
		"arn:aws:iam::000000000000:role/clanker-workload/e/clanker-e-efs-csi" {
		t.Errorf("role ARN %s; want the path and the name that 20-cluster gives", got)
	}
}
