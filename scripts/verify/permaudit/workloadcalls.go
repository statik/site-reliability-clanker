package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"
	"github.com/statik/site-reliability-clanker/internal/permtable"
)

// The calls of the roles of 20-cluster (#356). AWS and the controllers in the cluster use
// these roles, and a Deny that misses one of their calls stops the cluster, so the scope of
// the roles needs the calls of a live cluster first. The event history of CloudTrail keeps
// the management events of 90 days. The collection finds each STS session of a role in the
// events that name the role (AssumeRole of EC2, EKS and EKS Pod Identity), and then reads the
// calls of each session by its name.

// lookupInterval paces the calls of LookupEvents in one region: CloudTrail answers two
// calls a second for each account and region.
const lookupInterval = 600 * time.Millisecond

// pacedTrail makes at most one LookupEvents call each interval.
type pacedTrail struct {
	api      permtable.TrailAPI
	interval time.Duration
	pause    permtable.Pause
	now      func() time.Time
	last     time.Time
}

func (p *pacedTrail) LookupEvents(ctx context.Context, input *cloudtrail.LookupEventsInput,
	optFns ...func(*cloudtrail.Options)) (*cloudtrail.LookupEventsOutput, error) {
	if !p.last.IsZero() {
		if wait := p.interval - p.now().Sub(p.last); wait > 0 {
			if err := p.pause(ctx, wait); err != nil {
				return nil, err
			}
		}
	}
	p.last = p.now()
	return p.api.LookupEvents(ctx, input, optFns...)
}

// regionTrail is the event history of one region.
type regionTrail struct {
	region string
	trail  permtable.Trail
}

// trailRecord is the part of a CloudTrail record that the collection reads.
type trailRecord struct {
	EventSource  string `json:"eventSource"`
	EventName    string `json:"eventName"`
	ErrorCode    string `json:"errorCode"`
	UserIdentity struct {
		Type           string `json:"type"`
		InvokedBy      string `json:"invokedBy"`
		SessionContext struct {
			SessionIssuer struct {
				ARN string `json:"arn"`
			} `json:"sessionIssuer"`
		} `json:"sessionContext"`
	} `json:"userIdentity"`
	RequestParameters json.RawMessage `json:"requestParameters"`
}

// assumedRole returns the role and the session name of an AssumeRole call, or false.
func (r trailRecord) assumedRole() (string, string, bool) {
	if r.EventSource != "sts.amazonaws.com" || !strings.HasPrefix(r.EventName, "AssumeRole") {
		return "", "", false
	}
	var request struct {
		RoleARN     string `json:"roleArn"`
		SessionName string `json:"roleSessionName"`
	}
	if json.Unmarshal(r.RequestParameters, &request) != nil || request.SessionName == "" {
		return "", "", false
	}
	return request.RoleARN, request.SessionName, true
}

// caller names who made a call: the AWS service of a forward access session or of an
// AssumeRole call, or the type of the identity.
func (r trailRecord) caller() string {
	if r.UserIdentity.InvokedBy != "" {
		return r.UserIdentity.InvokedBy
	}
	return r.UserIdentity.Type
}

// callGroup is the calls of one action by one caller, in a summary.
type callGroup struct {
	Action        string         `json:"action"`
	InvokedBy     string         `json:"invoked_by,omitempty"`
	Calls         int            `json:"calls"`
	Errors        map[string]int `json:"errors,omitempty"`
	ResourceTypes map[string]int `json:"resource_types,omitempty"`
	// RequestTagKeys are the keys of the tags in the requests: the tags of a create or of a
	// tag call.
	RequestTagKeys []string `json:"request_tag_keys,omitempty"`
}

// roleCalls is what the collection found for one role.
type roleCalls struct {
	Role      string         `json:"role"`
	ARN       string         `json:"arn"`
	Sessions  int            `json:"sessions"`
	AssumedBy map[string]int `json:"assumed_by"`
	Calls     []*callGroup   `json:"calls"`
	// ids are the network interfaces and security groups that the calls name.
	ids map[string]bool
}

var resourceID = regexp.MustCompile(`\b(?:eni|sg)-[0-9a-f]{8,17}\b`)

// workloadCollector reads the calls of the roles of 20-cluster from the event history.
type workloadCollector struct {
	// trails are the region of the environment and the region of the global services.
	trails   []regionTrail
	from, to time.Time
	dir      string
	progress io.Writer
}

// collectRole writes the AssumeRole events and the calls of the sessions of one role to the
// directory, and returns their summary.
func (c workloadCollector) collectRole(ctx context.Context, role, arn string) (*roleCalls,
	error) {
	found := &roleCalls{Role: role, ARN: arn, AssumedBy: map[string]int{}, ids: map[string]bool{}}
	var sessions []string
	err := c.write(role+"-assume.jsonl", func(out io.Writer) error {
		var err error
		sessions, err = c.sessions(ctx, arn, out, found)
		return err
	})
	if err != nil {
		return nil, err
	}
	found.Sessions = len(sessions)
	fmt.Fprintf(c.progress, "%s: %d sessions; reading their calls\n", role, len(sessions))
	groups := map[string]*callGroup{}
	err = c.write(role+"-calls.jsonl", func(out io.Writer) error {
		seen := map[string]bool{}
		for _, session := range sessions {
			for _, region := range c.trails {
				events, err := region.trail.Events(ctx, types.LookupAttributeKeyUsername,
					session, c.from, c.to)
				if err != nil {
					return err
				}
				if err := addCalls(events, arn, seen, out, groups, found); err != nil {
					return err
				}
			}
		}
		return nil
	})
	found.Calls = sortedGroups(groups)
	return found, err
}

// sessions returns the names of the STS sessions of the role, from the AssumeRole events
// that name it in each region, and writes those events.
func (c workloadCollector) sessions(ctx context.Context, arn string, out io.Writer,
	found *roleCalls) ([]string, error) {
	names := map[string]bool{}
	for _, region := range c.trails {
		events, err := region.trail.Events(ctx, types.LookupAttributeKeyResourceName, arn,
			c.from, c.to)
		if err != nil {
			return nil, err
		}
		for _, event := range events {
			record, err := parseRecord(event)
			if err != nil {
				return nil, err
			}
			assumed, session, ok := record.assumedRole()
			if !ok || assumed != arn {
				continue
			}
			names[session] = true
			found.AssumedBy[record.caller()]++
			if err := writeEvent(out, event); err != nil {
				return nil, err
			}
		}
	}
	return slices.Sorted(maps.Keys(names)), nil
}

// addCalls writes and counts each event of a session of the role that was not seen yet.
func addCalls(events []types.Event, arn string, seen map[string]bool, out io.Writer,
	groups map[string]*callGroup, found *roleCalls) error {
	for _, event := range events {
		record, err := parseRecord(event)
		if err != nil {
			return err
		}
		id := aws.ToString(event.EventId)
		if record.UserIdentity.SessionContext.SessionIssuer.ARN != arn || seen[id] {
			continue
		}
		seen[id] = true
		if err := writeEvent(out, event); err != nil {
			return err
		}
		countCall(groups, record, event)
		addResourceIDs(found.ids, event)
	}
	return nil
}

// addResourceIDs adds the network interfaces and security groups that an event names, in
// its record or in the resources that CloudTrail found in it.
func addResourceIDs(ids map[string]bool, event types.Event) {
	texts := []string{aws.ToString(event.CloudTrailEvent)}
	for _, resource := range event.Resources {
		texts = append(texts, aws.ToString(resource.ResourceName))
	}
	for _, text := range texts {
		for _, id := range resourceID.FindAllString(text, -1) {
			ids[id] = true
		}
	}
}

func countCall(groups map[string]*callGroup, record trailRecord, event types.Event) {
	action := permtable.ActionOf(record.EventSource, record.EventName)
	key := action + " " + record.UserIdentity.InvokedBy
	group, found := groups[key]
	if !found {
		group = &callGroup{Action: action, InvokedBy: record.UserIdentity.InvokedBy,
			Errors: map[string]int{}, ResourceTypes: map[string]int{}}
		groups[key] = group
	}
	group.Calls++
	if record.ErrorCode != "" {
		group.Errors[record.ErrorCode]++
	}
	for _, resource := range event.Resources {
		group.ResourceTypes[aws.ToString(resource.ResourceType)]++
	}
	for _, tagKey := range requestTagKeys(record.RequestParameters) {
		if !slices.Contains(group.RequestTagKeys, tagKey) {
			group.RequestTagKeys = append(group.RequestTagKeys, tagKey)
		}
	}
	slices.Sort(group.RequestTagKeys)
}

func sortedGroups(groups map[string]*callGroup) []*callGroup {
	sorted := make([]*callGroup, 0, len(groups))
	for _, key := range slices.Sorted(maps.Keys(groups)) {
		sorted = append(sorted, groups[key])
	}
	return sorted
}

// requestTagKeys returns the keys of the tags in the parameters of a request: each "key" of
// an object below a field whose name has "tag" in it, as the tag specifications of EC2, the
// tag set of CreateTags and the tags of EFS and Elastic Load Balancing give them.
func requestTagKeys(parameters json.RawMessage) []string {
	var value any
	if json.Unmarshal(parameters, &value) != nil {
		return nil
	}
	var keys []string
	collectTagKeys(value, false, &keys)
	return keys
}

func collectTagKeys(value any, underTags bool, keys *[]string) {
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			collectTagKeys(item, underTags, keys)
		}
	case map[string]any:
		if key, isText := typed["key"].(string); isText && underTags {
			*keys = append(*keys, key)
		}
		for name, item := range typed {
			collectTagKeys(item, underTags || strings.Contains(strings.ToLower(name), "tag"),
				keys)
		}
	}
}

func parseRecord(event types.Event) (trailRecord, error) {
	var record trailRecord
	if err := json.Unmarshal([]byte(aws.ToString(event.CloudTrailEvent)), &record); err != nil {
		return trailRecord{}, fmt.Errorf("read the CloudTrail event %s: %w",
			aws.ToString(event.EventId), err)
	}
	return record, nil
}

// storedEvent is one line of a file of events: the resources that CloudTrail found in the
// event, and the record.
type storedEvent struct {
	Resources []storedResource `json:"resources,omitempty"`
	Record    json.RawMessage  `json:"record"`
}

type storedResource struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

func writeEvent(out io.Writer, event types.Event) error {
	stored := storedEvent{Record: json.RawMessage(aws.ToString(event.CloudTrailEvent))}
	for _, resource := range event.Resources {
		stored.Resources = append(stored.Resources, storedResource{
			Type: aws.ToString(resource.ResourceType), Name: aws.ToString(resource.ResourceName)})
	}
	line, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("write the CloudTrail event %s: %w", aws.ToString(event.EventId), err)
	}
	_, err = out.Write(append(line, '\n'))
	return err
}

// write makes a file of the directory that only its owner can read, and writes it.
func (c workloadCollector) write(name string, fill func(out io.Writer) error) error {
	path := filepath.Join(c.dir, name)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	err = fill(file)
	if closeErr := file.Close(); closeErr != nil && err == nil {
		err = fmt.Errorf("write %s: %w", path, closeErr)
	}
	return err
}
