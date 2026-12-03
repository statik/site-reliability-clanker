package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/credentials/ec2rolecreds"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/iam"

	"github.com/statik/site-reliability-clanker/internal/awstarget"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/detect"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/permtable"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// newIAM returns a client of IAM with the credentials of the role of this instance. IAM has
// one endpoint for each partition; the region chooses the partition.
func newIAM(region string) permtable.IAM {
	return iam.New(iam.Options{Region: region,
		Credentials: aws.NewCredentialsCache(ec2rolecreds.New())})
}

// rehearseHook asks the IAM simulator, with the role of the core, whether the applier role
// of a layer may make the calls of the apply of a plan. The role comes from the output
// identities of layer 00-bootstrap. The calls get the required tags of the layers on each
// create and tag call, and the region of the environment as aws:RequestedRegion. The zone
// and the domain of the record of the applications come from the variables of the layers;
// without them the entries of the record are left out. The local target has no hook.
func rehearseHook(db *sql.DB, o options) func(context.Context, orchestrator.EnvConfig, string,
	permtable.Table, []permtable.Change) permtable.Rehearsal {
	if o.cloud != "aws" {
		return nil
	}
	return func(ctx context.Context, env orchestrator.EnvConfig, layer string,
		table permtable.Table, changes []permtable.Change) permtable.Rehearsal {
		role := "applier-" + layer
		rehearser, err := awsRehearser(db, o, env, role)
		if err != nil {
			return permtable.Rehearsal{Role: role, Error: err.Error()}
		}
		return rehearser.Rehearse(ctx, table, layer, changes)
	}
}

// awsRehearser returns the rehearser of a role of an environment on AWS.
func awsRehearser(db *sql.DB, o options, env orchestrator.EnvConfig, role string) (
	permtable.Rehearser, error) {
	roleARN, err := bootstrapRole(db, env.Name, role)
	if err != nil {
		return permtable.Rehearser{}, err
	}
	parsed, err := arn.Parse(roleARN)
	if err != nil {
		return permtable.Rehearser{}, fmt.Errorf("the role %s of layer 00-bootstrap: %w", role,
			err)
	}
	tags, err := requiredTags(env.Variables)
	if err != nil {
		return permtable.Rehearser{}, err
	}
	return permtable.Rehearser{
		Simulator: permtable.Simulator{IAM: o.aws.iam(env.Region),
			RoleARN: func(string) string { return roleARN }},
		Vars: permtable.Vars{Partition: parsed.Partition, Account: parsed.AccountID,
			Region: env.Region, Env: env.Name, ZoneID: env.Variables["TF_VAR_dns_zone_id"],
			AppDomain: env.Variables["TF_VAR_app_domain"]},
		RequiredTags: tags,
		Context:      map[string]string{"aws:RequestedRegion": env.Region}}, nil
}

// bootstrapRole returns the ARN of the role of an identity from the output identities of
// layer 00-bootstrap, which the core records at its start.
func bootstrapRole(db *sql.DB, env, identity string) (string, error) {
	outputs, err := store.LayerOutputs(db, env, orchestrator.Layers[0])
	if err != nil {
		return "", err
	}
	roles, _ := outputs["identities"].(map[string]any)
	role, _ := roles[identity].(string)
	if role == "" {
		return "", fmt.Errorf("the output identities of layer 00-bootstrap of %s has no role "+
			"for %s", env, identity)
	}
	return role, nil
}

// requiredTags reads the variable required_tags of the layers from the variables of the
// account: a JSON object from the key of a tag to its value. Without it there are none.
func requiredTags(variables map[string]string) (map[string]string, error) {
	text := variables["TF_VAR_required_tags"]
	if text == "" {
		return nil, nil
	}
	tags := map[string]string{}
	if err := json.Unmarshal([]byte(text), &tags); err != nil {
		return nil, fmt.Errorf("the variable required_tags of the layers is not a map of "+
			"strings: %w", err)
	}
	return tags, nil
}

// newCloudTrail returns a client of CloudTrail in a region with the credentials of the role
// of this instance.
func newCloudTrail(region string) permtable.TrailAPI {
	return cloudtrail.New(cloudtrail.Options{Region: region,
		Credentials: aws.NewCredentialsCache(ec2rolecreds.New())})
}

// trailHook reads the calls of the STS session of an apply grant from the event history of
// CloudTrail, in the region of the environment and in the region where CloudTrail records
// the global services, such as IAM. The times of a query are in the time of the core, which
// offset puts ahead of the wall time that CloudTrail records. The local target has no hook.
func trailHook(o options, region string, offset func() time.Duration) func(context.Context,
	detect.TrailQuery) ([]permtable.Call, error) {
	if o.cloud != "aws" {
		return nil
	}
	regions := []string{region}
	if global := permtable.GlobalRegion(region); global != region {
		regions = append(regions, global)
	}
	return func(ctx context.Context, q detect.TrailQuery) ([]permtable.Call, error) {
		session := awstarget.SessionName(broker.Grant{ID: q.Grant, WorkItem: q.WorkItem})
		var calls []permtable.Call
		for _, name := range regions {
			found, err := permtable.Trail{CloudTrail: o.aws.cloudtrail(name)}.Calls(ctx,
				session, q.From.Add(-offset()), q.To.Add(-offset()))
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			calls = append(calls, found...)
		}
		return calls, nil
	}
}
