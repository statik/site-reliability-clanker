package permtabletest

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"
	"github.com/aws/smithy-go"
)

// CloudTrail answers LookupEvents with Events, PageSize events to a page (all of them when
// it is 0), and records each call. The first Throttle calls get a throttling error.
type CloudTrail struct {
	Events   []types.Event
	PageSize int
	Throttle int
	// Fail, when set, refuses each call with its error.
	Fail error

	mu     sync.Mutex
	inputs []*cloudtrail.LookupEventsInput
}

// LookupEvents answers one page of the events.
func (f *CloudTrail) LookupEvents(_ context.Context, input *cloudtrail.LookupEventsInput,
	_ ...func(*cloudtrail.Options)) (*cloudtrail.LookupEventsOutput, error) {
	copied := *input
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inputs = append(f.inputs, &copied)
	if f.Fail != nil {
		return nil, f.Fail
	}
	if f.Throttle > 0 {
		f.Throttle--
		return nil, &smithy.GenericAPIError{Code: "ThrottlingException",
			Message: "Rate exceeded"}
	}
	start, _ := strconv.Atoi(aws.ToString(input.NextToken))
	end := len(f.Events)
	if f.PageSize > 0 {
		end = min(start+f.PageSize, end)
	}
	output := &cloudtrail.LookupEventsOutput{Events: f.Events[start:end]}
	if end < len(f.Events) {
		output.NextToken = aws.String(strconv.Itoa(end))
	}
	return output, nil
}

// Inputs returns the calls so far.
func (f *CloudTrail) Inputs() []*cloudtrail.LookupEventsInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*cloudtrail.LookupEventsInput{}, f.inputs...)
}

// Event is an event of the event history: a call of an action of a service. invokedBy names
// the service that made the call with the rights of the session, and errorCode the error of
// a call that failed; either can be empty.
func Event(source, name, invokedBy, errorCode string) types.Event {
	identity := map[string]any{"type": "AssumedRole"}
	if invokedBy != "" {
		identity["invokedBy"] = invokedBy
	}
	record := map[string]any{"eventSource": source, "eventName": name,
		"awsRegion": "eu-west-1", "userIdentity": identity}
	if errorCode != "" {
		record["errorCode"] = errorCode
	}
	text, _ := json.Marshal(record)
	return types.Event{EventId: aws.String(source + "/" + name), EventName: aws.String(name),
		EventSource: aws.String(source), CloudTrailEvent: aws.String(string(text)),
		EventTime: aws.Time(time.Date(2026, 12, 2, 10, 5, 0, 0, time.UTC))}
}
