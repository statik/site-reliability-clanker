package permtable

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"
)

// TrailAPI is the call of CloudTrail that the learning makes.
type TrailAPI interface {
	LookupEvents(ctx context.Context, input *cloudtrail.LookupEventsInput,
		optFns ...func(*cloudtrail.Options)) (*cloudtrail.LookupEventsOutput, error)
}

// Call is one call of an STS session that CloudTrail recorded.
type Call struct {
	// Action is the IAM action of the call, such as ec2:CreateVpc.
	Action      string    `json:"action"`
	EventSource string    `json:"event_source"`
	EventName   string    `json:"event_name"`
	EventID     string    `json:"event_id"`
	Time        time.Time `json:"time"`
	Region      string    `json:"region"`
	// InvokedBy is the AWS service that made the call with the rights of the session, as
	// EKS does with a forward access session. It is empty for a call of the session itself.
	InvokedBy string `json:"invoked_by,omitempty"`
	// ErrorCode is the error of a call that failed, such as AccessDenied.
	ErrorCode string `json:"error_code,omitempty"`
}

// Trail reads the calls of an STS session from the event history of CloudTrail in one
// region. The event history keeps the management events of 90 days, not the data events:
// the reads and writes of the state in S3 are not in it.
type Trail struct {
	CloudTrail TrailAPI
	// Pause waits before the next attempt of a page that CloudTrail throttled. LookupEvents
	// answers two calls a second for each account and region. Nil is Sleep.
	Pause Pause
}

// lookupPage is the largest page of LookupEvents.
const lookupPage = 50

// Calls returns the calls of the session between from and to, page by page.
func (t Trail) Calls(ctx context.Context, session string, from, to time.Time) ([]Call, error) {
	events, err := t.Events(ctx, types.LookupAttributeKeyUsername, session, from, to)
	if err != nil {
		return nil, err
	}
	calls := make([]Call, 0, len(events))
	for _, event := range events {
		call, err := callOf(event)
		if err != nil {
			return nil, err
		}
		calls = append(calls, call)
	}
	return calls, nil
}

// Events returns the events whose attribute has the value between from and to, page by page:
// for the user name, the calls of an STS session.
func (t Trail) Events(ctx context.Context, key types.LookupAttributeKey, value string, from,
	to time.Time) ([]types.Event, error) {
	input := &cloudtrail.LookupEventsInput{
		LookupAttributes: []types.LookupAttribute{{AttributeKey: key,
			AttributeValue: aws.String(value)}},
		StartTime: aws.Time(from), EndTime: aws.Time(to), MaxResults: aws.Int32(lookupPage)}
	var events []types.Event
	for {
		output, err := retryThrottled(ctx, t.Pause,
			func() (*cloudtrail.LookupEventsOutput, error) {
				return t.CloudTrail.LookupEvents(ctx, input)
			})
		if err != nil {
			return nil, fmt.Errorf("look up the events of %s %s in CloudTrail: %w", key, value,
				err)
		}
		events = append(events, output.Events...)
		if aws.ToString(output.NextToken) == "" {
			return events, nil
		}
		input.NextToken = output.NextToken
	}
}

// record is the part of a CloudTrail record that the learning reads.
type record struct {
	EventSource  string `json:"eventSource"`
	EventName    string `json:"eventName"`
	AWSRegion    string `json:"awsRegion"`
	ErrorCode    string `json:"errorCode"`
	UserIdentity struct {
		InvokedBy string `json:"invokedBy"`
	} `json:"userIdentity"`
}

func callOf(event types.Event) (Call, error) {
	id := aws.ToString(event.EventId)
	var r record
	if err := json.Unmarshal([]byte(aws.ToString(event.CloudTrailEvent)), &r); err != nil {
		return Call{}, fmt.Errorf("read the CloudTrail event %s: %w", id, err)
	}
	source := firstOf(r.EventSource, aws.ToString(event.EventSource))
	name := firstOf(r.EventName, aws.ToString(event.EventName))
	return Call{Action: ActionOf(source, name), EventSource: source, EventName: name,
		EventID: id, Time: aws.ToTime(event.EventTime), Region: r.AWSRegion,
		InvokedBy: r.UserIdentity.InvokedBy, ErrorCode: r.ErrorCode}, nil
}

// firstOf returns the first text that is not empty.
func firstOf(first, second string) string {
	if first != "" {
		return first
	}
	return second
}

// actionPrefixes are the IAM service prefixes of the event sources whose prefix is not the
// first part of their name.
var actionPrefixes = map[string]string{
	"monitoring.amazonaws.com": "cloudwatch",
	"email.amazonaws.com":      "ses",
}

// eventActions are the IAM actions of the events whose name is not the name of their action,
// as the Service Authorization Reference of Amazon S3 gives them for the bucket calls of
// the provider.
var eventActions = map[string]string{
	"s3.amazonaws.com/PutBucketEncryption":              "s3:PutEncryptionConfiguration",
	"s3.amazonaws.com/GetBucketEncryption":              "s3:GetEncryptionConfiguration",
	"s3.amazonaws.com/DeleteBucketEncryption":           "s3:PutEncryptionConfiguration",
	"s3.amazonaws.com/GetBucketLifecycle":               "s3:GetLifecycleConfiguration",
	"s3.amazonaws.com/GetBucketLifecycleConfiguration":  "s3:GetLifecycleConfiguration",
	"s3.amazonaws.com/PutBucketLifecycle":               "s3:PutLifecycleConfiguration",
	"s3.amazonaws.com/PutBucketLifecycleConfiguration":  "s3:PutLifecycleConfiguration",
	"s3.amazonaws.com/DeleteBucketLifecycle":            "s3:PutLifecycleConfiguration",
	"s3.amazonaws.com/GetBucketReplication":             "s3:GetReplicationConfiguration",
	"s3.amazonaws.com/GetObjectLockConfiguration":       "s3:GetBucketObjectLockConfiguration",
	"s3.amazonaws.com/GetBucketAccelerateConfiguration": "s3:GetAccelerateConfiguration",
	"s3.amazonaws.com/HeadBucket":                       "s3:ListBucket",
}

// ActionOf returns the IAM action of an event: for most services the prefix of the service
// of its event source and the name of the event.
func ActionOf(source, name string) string {
	if action, found := eventActions[source+"/"+name]; found {
		return action
	}
	service, found := actionPrefixes[source]
	if !found {
		service = strings.TrimSuffix(source, ".amazonaws.com")
	}
	return service + ":" + name
}

// GlobalRegion returns the region where CloudTrail records the calls of the global
// services, such as IAM, for the partition of a region.
func GlobalRegion(region string) string {
	switch {
	case strings.HasPrefix(region, "us-gov-"):
		return "us-gov-west-1"
	case strings.HasPrefix(region, "cn-"):
		return "cn-north-1"
	}
	return "us-east-1"
}

// notInTable are the actions that the table leaves out on purpose: they need no permission.
var notInTable = []string{"sts:GetCallerIdentity"}

// Gap is an action that the applier of a layer called and that no table lists, with the
// calls of that action.
type Gap struct {
	Action string `json:"action"`
	Calls  []Call `json:"calls"`
}

// Unlisted returns the actions of the calls that no entry of the applier of the layer lists
// in any of the tables, in the order of the calls. An entry action can end in *, as
// ec2:Describe* does.
func Unlisted(layer string, calls []Call, tables ...Table) []Gap {
	var gaps []Gap
	for _, call := range calls {
		if slices.Contains(notInTable, call.Action) || listed(layer, call.Action, tables) {
			continue
		}
		index := slices.IndexFunc(gaps, func(g Gap) bool { return g.Action == call.Action })
		if index < 0 {
			gaps = append(gaps, Gap{Action: call.Action})
			index = len(gaps) - 1
		}
		gaps[index].Calls = append(gaps[index].Calls, call)
	}
	return gaps
}

// listed tells whether an entry of the applier of the layer in one of the tables lists the
// action. IAM actions do not depend on case.
func listed(layer, action string, tables []Table) bool {
	action = strings.ToLower(action)
	for _, table := range tables {
		for _, entry := range table.Entries {
			if !entry.ofApplier(layer) {
				continue
			}
			for _, pattern := range entry.Actions {
				if matched, _ := path.Match(strings.ToLower(pattern), action); matched {
					return true
				}
			}
		}
	}
	return false
}
