package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/statik/site-reliability-clanker/internal/permtable"
)

// maxHistoryDays is how long the event history of CloudTrail keeps the management events.
const maxHistoryDays = 90

type workloadCallsOptions struct {
	env, region, partition, out string
	days                        int
}

func parseWorkloadCalls(args []string) (workloadCallsOptions, error) {
	flags := flag.NewFlagSet("workload-calls", flag.ContinueOnError)
	var opts workloadCallsOptions
	flags.StringVar(&opts.env, "env", "", "env_name of the environment")
	flags.StringVar(&opts.region, "region", "", "AWS region of the environment")
	flags.StringVar(&opts.partition, "partition", "aws", "AWS partition")
	flags.StringVar(&opts.out, "out", "", "directory for the events and the summary, outside "+
		"any git checkout; it is made with mode 0700")
	flags.IntVar(&opts.days, "days", maxHistoryDays, "days of event history to read, at most 90")
	if err := flags.Parse(args); err != nil {
		return workloadCallsOptions{}, err
	}
	if opts.env == "" || opts.region == "" {
		return workloadCallsOptions{}, errors.New("workload-calls needs -env and -region")
	}
	if opts.days < 1 || opts.days > maxHistoryDays {
		return workloadCallsOptions{}, fmt.Errorf("-days %d: give 1 to %d", opts.days,
			maxHistoryDays)
	}
	out, err := privateDir(opts.out)
	if err != nil {
		return workloadCallsOptions{}, err
	}
	opts.out = out
	return opts, nil
}

// privateDir makes the directory of the events outside any git checkout, and refuses one
// that others can read: the events name the account and its resources.
func privateDir(path string) (string, error) {
	dir, err := CheckOutputPath(path)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("make the directory of the events: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("read the directory of the events: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s must be a directory that only its owner can open (mode "+
			"0700), not %s: run chmod 700 %s", dir, info.Mode(), dir)
	}
	return dir, nil
}

// workloadRoleARN is the ARN of a role that 20-cluster makes: clanker-<env>-<role> below
// /clanker-workload/<env>/.
func workloadRoleARN(partition, account, env, role string) string {
	return fmt.Sprintf("arn:%s:iam::%s:role/clanker-workload/%s/clanker-%s-%s", partition,
		account, env, env, role)
}

// workloadCalls is what the collection writes to summary.json.
type workloadCalls struct {
	Env          string                       `json:"env"`
	Regions      []string                     `json:"regions"`
	From         time.Time                    `json:"from"`
	To           time.Time                    `json:"to"`
	Roles        []*roleCalls                 `json:"roles"`
	ResourceTags map[string]map[string]string `json:"resource_tags"`
}

func runWorkloadCalls(ctx context.Context, args []string, stdout io.Writer) error {
	opts, err := parseWorkloadCalls(args)
	if err != nil {
		return err
	}
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(opts.region))
	if err != nil {
		return fmt.Errorf("load the AWS credentials: %w", err)
	}
	identity, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return fmt.Errorf("check the AWS credentials with sts:GetCallerIdentity: %w", err)
	}
	account := aws.ToString(identity.Account)
	out := maskedWriter{w: stdout, account: account}
	now := time.Now().UTC()
	collector := workloadCollector{trails: regionTrails(cfg, opts.region),
		from: now.AddDate(0, 0, -opts.days), to: now, dir: opts.out, progress: out}
	result, err := collectWorkload(ctx, collector, ec2.NewFromConfig(cfg), opts, account)
	if err != nil {
		return err
	}
	if err := writeSummary(collector, result); err != nil {
		return err
	}
	printWorkloadCalls(out, result, opts.out)
	return nil
}

// regionTrails are the event histories of the region and of the region of the global
// services, where CloudTrail records the calls of IAM.
func regionTrails(cfg aws.Config, region string) []regionTrail {
	var trails []regionTrail
	for _, name := range slices.Compact([]string{region, permtable.GlobalRegion(region)}) {
		client := cloudtrail.NewFromConfig(cfg, func(o *cloudtrail.Options) { o.Region = name })
		trails = append(trails, regionTrail{region: name, trail: permtable.Trail{
			CloudTrail: &pacedTrail{api: client, interval: lookupInterval,
				pause: permtable.Sleep, now: time.Now}}})
	}
	return trails
}

func collectWorkload(ctx context.Context, collector workloadCollector, client ec2Tags,
	opts workloadCallsOptions, account string) (workloadCalls, error) {
	result := workloadCalls{Env: opts.env, From: collector.from, To: collector.to}
	for _, region := range collector.trails {
		result.Regions = append(result.Regions, region.region)
	}
	ids := map[string]bool{}
	for _, role := range permtable.WorkloadRoles {
		found, err := collector.collectRole(ctx, role,
			workloadRoleARN(opts.partition, account, opts.env, role))
		if err != nil {
			return workloadCalls{}, fmt.Errorf("the calls of the role %s: %w", role, err)
		}
		result.Roles = append(result.Roles, found)
		maps.Copy(ids, found.ids)
	}
	tags, err := resourceTags(ctx, client, slices.Sorted(maps.Keys(ids)))
	if err != nil {
		return workloadCalls{}, err
	}
	result.ResourceTags = tags
	return result, nil
}

func writeSummary(collector workloadCollector, result workloadCalls) error {
	text, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Errorf("write the summary: %w", err)
	}
	return collector.write("summary.json", func(out io.Writer) error {
		_, err := out.Write(append(text, '\n'))
		return err
	})
}

// ec2Tags are the reads of EC2 that give the tags of the network interfaces and the security
// groups that the calls name.
type ec2Tags interface {
	DescribeNetworkInterfaces(ctx context.Context, input *ec2.DescribeNetworkInterfacesInput,
		optFns ...func(*ec2.Options)) (*ec2.DescribeNetworkInterfacesOutput, error)
	DescribeSecurityGroups(ctx context.Context, input *ec2.DescribeSecurityGroupsInput,
		optFns ...func(*ec2.Options)) (*ec2.DescribeSecurityGroupsOutput, error)
}

// describeBatch is the number of IDs in one filter of a describe call.
const describeBatch = 100

// resourceTags returns the tags of each network interface and security group of ids that
// exists now. A deleted one is left out.
func resourceTags(ctx context.Context, client ec2Tags, ids []string) (
	map[string]map[string]string, error) {
	tags := map[string]map[string]string{}
	interfaces := slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		return !strings.HasPrefix(id, "eni-")
	})
	groups := slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		return !strings.HasPrefix(id, "sg-")
	})
	for batch := range slices.Chunk(interfaces, describeBatch) {
		if err := interfaceTags(ctx, client, batch, tags); err != nil {
			return nil, err
		}
	}
	for batch := range slices.Chunk(groups, describeBatch) {
		if err := groupTags(ctx, client, batch, tags); err != nil {
			return nil, err
		}
	}
	return tags, nil
}

func interfaceTags(ctx context.Context, client ec2Tags, ids []string,
	tags map[string]map[string]string) error {
	input := &ec2.DescribeNetworkInterfacesInput{Filters: []ec2types.Filter{
		{Name: aws.String("network-interface-id"), Values: ids}}}
	for {
		output, err := client.DescribeNetworkInterfaces(ctx, input)
		if err != nil {
			return fmt.Errorf("read the tags of the network interfaces: %w", err)
		}
		for _, eni := range output.NetworkInterfaces {
			tags[aws.ToString(eni.NetworkInterfaceId)] = tagMap(eni.TagSet)
		}
		if aws.ToString(output.NextToken) == "" {
			return nil
		}
		input.NextToken = output.NextToken
	}
}

func groupTags(ctx context.Context, client ec2Tags, ids []string,
	tags map[string]map[string]string) error {
	input := &ec2.DescribeSecurityGroupsInput{Filters: []ec2types.Filter{
		{Name: aws.String("group-id"), Values: ids}}}
	for {
		output, err := client.DescribeSecurityGroups(ctx, input)
		if err != nil {
			return fmt.Errorf("read the tags of the security groups: %w", err)
		}
		for _, group := range output.SecurityGroups {
			tags[aws.ToString(group.GroupId)] = tagMap(group.Tags)
		}
		if aws.ToString(output.NextToken) == "" {
			return nil
		}
		input.NextToken = output.NextToken
	}
}

func tagMap(tags []ec2types.Tag) map[string]string {
	values := map[string]string{}
	for _, tag := range tags {
		values[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
	}
	return values
}

// maskedWriter replaces the account ID, and any other number of twelve digits, with
// <account>: what the collection prints can go into a report.
type maskedWriter struct {
	w       io.Writer
	account string
}

var twelveDigits = regexp.MustCompile(`\b[0-9]{12}\b`)

func (m maskedWriter) Write(p []byte) (int, error) {
	text := string(p)
	if m.account != "" {
		text = strings.ReplaceAll(text, m.account, "<account>")
	}
	if _, err := io.WriteString(m.w, twelveDigits.ReplaceAllString(text, "<account>")); err != nil {
		return 0, err
	}
	return len(p), nil
}

// printWorkloadCalls prints the calls of each role and the tag keys of the resources.
func printWorkloadCalls(w io.Writer, result workloadCalls, dir string) {
	fmt.Fprintf(w, "\nThe calls of the roles of 20-cluster of %s in %s, %s to %s. The events "+
		"and summary.json are in %s.\n", result.Env, strings.Join(result.Regions, " and "),
		result.From.Format(time.DateOnly), result.To.Format(time.DateOnly), dir)
	for _, role := range result.Roles {
		fmt.Fprintf(w, "\n== %s (%s): %d sessions, assumed by %s\n", role.Role, role.ARN,
			role.Sessions, counted(role.AssumedBy))
		for _, group := range role.Calls {
			fmt.Fprintf(w, "%6d  %s", group.Calls, group.Action)
			if group.InvokedBy != "" {
				fmt.Fprintf(w, " (by %s)", group.InvokedBy)
			}
			if len(group.Errors) > 0 {
				fmt.Fprintf(w, "; errors %s", counted(group.Errors))
			}
			if len(group.ResourceTypes) > 0 {
				fmt.Fprintf(w, "; resources %s", counted(group.ResourceTypes))
			}
			if len(group.RequestTagKeys) > 0 {
				fmt.Fprintf(w, "; request tags %s", strings.Join(group.RequestTagKeys, ", "))
			}
			fmt.Fprintln(w)
		}
	}
	printTagKeys(w, result.ResourceTags)
}

func printTagKeys(w io.Writer, tags map[string]map[string]string) {
	for _, prefix := range []string{"eni-", "sg-"} {
		keys := map[string]int{}
		resources := 0
		for id, values := range tags {
			if !strings.HasPrefix(id, prefix) {
				continue
			}
			resources++
			for key := range values {
				keys[key]++
			}
		}
		fmt.Fprintf(w, "\n== the tag keys of the %d %s* that the calls name and that exist now: "+
			"%s\n", resources, prefix, counted(keys))
	}
}

// counted writes the counts of a map as "name (count)", in the order of the names.
func counted(counts map[string]int) string {
	if len(counts) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(counts))
	for _, name := range slices.Sorted(maps.Keys(counts)) {
		parts = append(parts, fmt.Sprintf("%s (%d)", name, counts[name]))
	}
	return strings.Join(parts, ", ")
}
