package permtable_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"

	"github.com/statik/site-reliability-clanker/internal/permtable"
	"github.com/statik/site-reliability-clanker/internal/permtable/permtabletest"
)

var applyStart = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

func TestTheCallsOfASessionComeFromEachPageAndAThrottledPageIsAskedAgain(t *testing.T) {
	trail := &permtabletest.CloudTrail{Events: []types.Event{
		permtabletest.Event("ec2.amazonaws.com", "CreateVpc", "", ""),
		permtabletest.Event("eks.amazonaws.com", "CreateCluster", "", ""),
		permtabletest.Event("iam.amazonaws.com", "PassRole", "eks.amazonaws.com", ""),
		permtabletest.Event("monitoring.amazonaws.com", "PutMetricAlarm", "", "AccessDenied"),
	}, PageSize: 3, Throttle: 1}
	var pauses []time.Duration
	calls, err := permtable.Trail{CloudTrail: trail,
		Pause: func(_ context.Context, wait time.Duration) error {
			pauses = append(pauses, wait)
			return nil
		}}.Calls(context.Background(), "WI-0001-G-1", applyStart, applyStart.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, call := range calls {
		actions = append(actions, call.Action)
	}
	want := []string{"ec2:CreateVpc", "eks:CreateCluster", "iam:PassRole",
		"cloudwatch:PutMetricAlarm"}
	if !reflect.DeepEqual(actions, want) || !reflect.DeepEqual(pauses,
		[]time.Duration{time.Second}) {
		t.Fatalf("actions %v, pauses %v; want %v after one pause", actions, pauses, want)
	}
	if calls[2].InvokedBy != "eks.amazonaws.com" || calls[3].ErrorCode != "AccessDenied" {
		t.Errorf("calls %+v; want the service of a forward access and the error", calls)
	}
	wantLookups(t, trail.Inputs(), "WI-0001-G-1")
}

// wantLookups checks that each lookup asks for the session by its name, in the time of the
// apply, and that the second one goes on from the first page.
func wantLookups(t *testing.T, inputs []*cloudtrail.LookupEventsInput, session string) {
	t.Helper()
	// The throttled first page is asked twice.
	if len(inputs) != 3 || aws.ToString(inputs[2].NextToken) == "" {
		t.Fatalf("%d lookups; want the first page twice and the second page", len(inputs))
	}
	for _, input := range inputs {
		attribute := input.LookupAttributes[0]
		if attribute.AttributeKey != types.LookupAttributeKeyUsername ||
			aws.ToString(attribute.AttributeValue) != session ||
			!aws.ToTime(input.StartTime).Equal(applyStart) {
			t.Errorf("lookup %+v; want the user name %s from the start", input, session)
		}
	}
}

func TestABrokenRecordIsAnError(t *testing.T) {
	broken := permtabletest.Event("ec2.amazonaws.com", "CreateVpc", "", "")
	broken.CloudTrailEvent = aws.String("{not json")
	_, err := permtable.Trail{CloudTrail: &permtabletest.CloudTrail{
		Events: []types.Event{broken}}}.Calls(context.Background(), "s", applyStart, applyStart)
	if err == nil || !strings.Contains(err.Error(), "read the CloudTrail event") {
		t.Fatalf("error %v, want the record named", err)
	}
}

func TestTheGlobalServicesAreInTheRegionOfTheirPartition(t *testing.T) {
	for region, want := range map[string]string{"eu-west-1": "us-east-1",
		"us-east-1": "us-east-1", "us-gov-east-1": "us-gov-west-1",
		"cn-northwest-1": "cn-north-1"} {
		if got := permtable.GlobalRegion(region); got != want {
			t.Errorf("%s: %s, want %s", region, got, want)
		}
	}
}

const gapTable = `
entries:
  - layer: 20-cluster
    roles: [applier]
    resource: aws_eks_cluster
    phases: [create, read]
    actions: [eks:CreateCluster, ec2:Describe*]
    arn: "*"
    source: [test]
  - layer: 20-cluster
    roles: [planner]
    resource: aws_eks_cluster
    phases: [read]
    actions: [eks:DescribeCluster]
    arn: "*"
    source: [test]
  - layer: 30-data
    roles: [applier]
    resource: aws_db_instance
    phases: [create]
    actions: [iam:PassRole]
    arn: "*"
    source: [test]
`

func call(action, invokedBy string) permtable.Call {
	return permtable.Call{Action: action, InvokedBy: invokedBy, EventName: action}
}

func TestAnActionThatNoTableListsForTheApplierIsAGap(t *testing.T) {
	table, err := permtable.Parse([]byte(gapTable), "test")
	if err != nil {
		t.Fatal(err)
	}
	newer, err := permtable.Parse([]byte(strings.Replace(gapTable,
		"[eks:CreateCluster, ec2:Describe*]", "[eks:CreateCluster, ec2:Describe*, eks:TagResource]",
		1)), "test")
	if err != nil {
		t.Fatal(err)
	}
	calls := []permtable.Call{call("eks:CreateCluster", ""), call("EC2:DescribeSubnets", ""),
		call("eks:DescribeCluster", ""), call("iam:PassRole", "eks.amazonaws.com"),
		call("sts:GetCallerIdentity", ""), call("eks:TagResource", ""),
		call("iam:PassRole", "eks.amazonaws.com")}
	gaps := permtable.Unlisted("20-cluster", calls, table, newer)
	var got []string
	for _, gap := range gaps {
		got = append(got, gap.Action)
	}
	// DescribeCluster is the planner's, PassRole the applier of another layer's.
	if !reflect.DeepEqual(got, []string{"eks:DescribeCluster", "iam:PassRole"}) ||
		len(gaps[1].Calls) != 2 {
		t.Fatalf("gaps %+v; want DescribeCluster and the two PassRole calls", gaps)
	}
	encoded, err := json.Marshal(gaps[1].Calls[0])
	if err != nil || !strings.Contains(string(encoded), `"invoked_by":"eks.amazonaws.com"`) {
		t.Errorf("call %s, %v; want the service in the JSON", encoded, err)
	}
}

// Some event names of S3 are not the names of their actions; the table lists the actions.
func TestAnEventOfS3GetsTheNameOfItsAction(t *testing.T) {
	for event, want := range map[string]string{
		"PutBucketEncryption": "s3:PutEncryptionConfiguration",
		"GetBucketEncryption": "s3:GetEncryptionConfiguration",
		"GetBucketLifecycle":  "s3:GetLifecycleConfiguration",
		"HeadBucket":          "s3:ListBucket",
		"PutBucketPolicy":     "s3:PutBucketPolicy",
	} {
		if got := permtable.ActionOf("s3.amazonaws.com", event); got != want {
			t.Errorf("%s: %s, want %s", event, got, want)
		}
	}
	if got := permtable.ActionOf("monitoring.amazonaws.com", "PutMetricAlarm"); got !=
		"cloudwatch:PutMetricAlarm" {
		t.Errorf("monitoring: %s, want the prefix cloudwatch", got)
	}
}
