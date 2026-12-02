package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	elb "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	elbtypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/servicequotas"
	quotatypes "github.com/aws/aws-sdk-go-v2/service/servicequotas/types"
)

// Preflight is what the installer checks in the account before it creates anything: the
// free addresses of the chosen subnets, the quotas that the run uses with their current
// usage, and the names that the run creates. The review shows it, and Create refuses to
// start while Blocked is not empty. Every call that makes it only reads.
type Preflight struct {
	Subnets []SubnetRoom `json:"subnets"`
	// NeedEach is the number of free addresses that each chosen subnet needs, and
	// NeedTotal the number that the chosen subnets need together. Uses is the estimate.
	NeedEach  int          `json:"need_each"`
	NeedTotal int          `json:"need_total"`
	FreeTotal int          `json:"free_total"`
	Uses      []AddressUse `json:"uses"`
	Quotas    []QuotaRoom  `json:"quotas"`
	Names     []NameCheck  `json:"names"`
	Notes     []string     `json:"notes"`
	// Skipped says why the addresses and the quotas were not checked.
	Skipped string   `json:"skipped,omitempty"`
	Blocked []string `json:"blocked"`
}

// SubnetRoom is one chosen subnet with its free addresses.
type SubnetRoom struct {
	ID   string `json:"id"`
	Zone string `json:"zone"`
	Free int    `json:"free"`
}

// AddressUse is one line of the estimate of the addresses: a part of the run, the
// addresses it takes in each chosen subnet, and the addresses it takes in one of them.
type AddressUse struct {
	What       string `json:"what"`
	EachSubnet int    `json:"each_subnet"`
	Anywhere   int    `json:"anywhere"`
}

// QuotaRoom is one service quota of the region with its usage and what the run adds.
type QuotaRoom struct {
	Name    string  `json:"name"`
	Service string  `json:"service"`
	Code    string  `json:"code"`
	Limit   float64 `json:"limit"`
	Used    float64 `json:"used"`
	Need    float64 `json:"need"`
}

// NameCheck is a name that the run creates. State is free, ours (this environment made
// it, so a run after a failure finds it) or taken.
type NameCheck struct {
	What  string `json:"what"`
	Name  string `json:"name"`
	State string `json:"state"`
}

const (
	nameFree  = "free"
	nameOurs  = "ours"
	nameTaken = "taken"
)

// addressUses is the estimate of the addresses that the run takes in the private subnets.
// The numbers come from the AWS documentation of each part and from the sizes of the
// stacks: two t4g.medium nodes in 20-cluster, one task of 1 vCPU for Keycloak and for each
// runner.
var addressUses = []AddressUse{
	{What: "The internal Application Load Balancer: AWS asks for 8 free addresses in each " +
		"of its subnets, so that it can scale", EachSubnet: 8},
	{What: "The EKS cluster: AWS asks for 6 free addresses in each of its subnets for the " +
		"2 to 4 network interfaces of the control plane", EachSubnet: 6},
	{What: "The Network Load Balancer of 40-platform: one address in each subnet",
		EachSubnet: 1},
	{What: "The shared file system of 30-data: one mount target in each subnet",
		EachSubnet: 1},
	{What: "The core: one t4g.small", Anywhere: 1},
	{What: "Two PostgreSQL databases: the one of the core and the one of 30-data",
		Anywhere: 2},
	{What: "Keycloak: one Fargate task", Anywhere: 1},
	{What: "Runner tasks on Fargate: 4 at a time. S.R.C. sets no limit; a plan or an apply " +
		"runs one layer at a time, and runbooks and debug sessions add tasks", Anywhere: 4},
	{What: "Two EKS nodes (t4g.medium) with the VPC CNI: each takes up to 3 network " +
		"interfaces of 6 addresses, for itself and its pods", Anywhere: 2 * 3 * 6},
}

// runnerTasksAtOnce is the number of runner tasks that the estimate assumes at one time.
const runnerTasksAtOnce = 4

// quotaNeed is a service quota that the run uses and what the run adds to it.
type quotaNeed struct {
	name, service, code string
	need                float64
}

// quotaNeeds are the quotas of the region that the run uses. AWS has no quota of security
// groups for each VPC; L-E79EC296 counts them in the region. The run uses no Elastic IP
// address: the network exists, and both load balancers are internal.
var quotaNeeds = []quotaNeed{
	{"Application Load Balancers per Region", "elasticloadbalancing", "L-53DA6B97", 1},
	{"Network Load Balancers per Region", "elasticloadbalancing", "L-69A177A2", 1},
	{"EKS clusters", "eks", "L-1194D53C", 1},
	// Keycloak and the runner tasks have 1 vCPU each.
	{"Fargate On-Demand vCPUs", "fargate", "L-3032A538", 1 + runnerTasksAtOnce},
	// Five of the home stack, the cluster security group that EKS makes, and one each for
	// the database and the file system of 30-data.
	{"VPC security groups per Region", "vpc", "L-E79EC296", 5 + 1 + 2},
}

// roleSuffixes are the names of the IAM roles of an environment after clanker-<env>-: the
// home stack (internal/setup/stack/aws/iam.tf), the agent roles of 00-bootstrap
// (platform/modules/aws/agent-identities) and the roles of 20-cluster
// (platform/modules/aws/cluster).
var roleSuffixes = []string{"core", "runner-execution", "keycloak-execution", "observer",
	"planner", "applier-10-network", "applier-20-cluster", "applier-30-data",
	"applier-40-platform", "applier-50-app", "debugger", "runbook", "cluster", "node",
	"efs-csi"}

// preflightInput is what the preflight needs to know of the choices.
type preflightInput struct {
	env, account     string
	subnets          []string
	zoneID, zoneName string
	// state is the state file of the home stack on this machine.
	state string
}

// preflight checks the account for the run. Before the first apply of the home stack it
// checks the addresses, the quotas and the names. After it, what the home stack holds is
// in the usage of the account already, so only the names are checked, and the names that
// this environment made count as its own.
func (a AWS) preflight(ctx context.Context, in preflightInput) (Preflight, error) {
	found := Preflight{Subnets: []SubnetRoom{}, Uses: addressUses, Quotas: []QuotaRoom{},
		Names: []NameCheck{}, Blocked: []string{}, Notes: []string{"The run uses no " +
			"Elastic IP address: the network exists, and both load balancers are internal."}}
	held, err := readHomeState(in.state)
	if err != nil {
		return found, err
	}
	if held.exists {
		found.Skipped = "The home stack of " + in.env + " exists: the addresses and the " +
			"quotas were checked before its first apply, and what it holds counts in the " +
			"usage of the account now."
	} else {
		if err := a.checkAddresses(ctx, in.subnets, &found); err != nil {
			return found, err
		}
		if err := a.checkQuotas(ctx, &found); err != nil {
			return found, err
		}
	}
	if err := a.checkRunNames(ctx, in, held, &found); err != nil {
		return found, err
	}
	return found, nil
}

// checkAddresses reads the free addresses of the chosen subnets and compares them with
// the estimate.
func (a AWS) checkAddresses(ctx context.Context, subnets []string, found *Preflight) error {
	described, err := a.describeSubnets(ctx, subnets)
	if err != nil {
		return fmt.Errorf("read the free addresses of the subnets: %w", err)
	}
	for _, subnet := range described {
		found.Subnets = append(found.Subnets, SubnetRoom{ID: aws.ToString(subnet.SubnetId),
			Zone: aws.ToString(subnet.AvailabilityZone),
			Free: int(aws.ToInt32(subnet.AvailableIpAddressCount))})
	}
	anywhere := 0
	for _, use := range found.Uses {
		found.NeedEach += use.EachSubnet
		anywhere += use.Anywhere
	}
	found.NeedTotal = found.NeedEach*len(found.Subnets) + anywhere
	for _, subnet := range found.Subnets {
		found.FreeTotal += subnet.Free
		if subnet.Free < found.NeedEach {
			found.Blocked = append(found.Blocked, fmt.Sprintf("the subnet %s has %d free "+
				"addresses, and each chosen subnet needs %d", subnet.ID, subnet.Free,
				found.NeedEach))
		}
	}
	if found.FreeTotal < found.NeedTotal {
		found.Blocked = append(found.Blocked, fmt.Sprintf("the chosen subnets have %d free "+
			"addresses together, and the run needs %d", found.FreeTotal, found.NeedTotal))
	}
	return nil
}

// checkQuotas reads each quota and its usage in the region.
func (a AWS) checkQuotas(ctx context.Context, found *Preflight) error {
	used, err := a.quotaUsage(ctx)
	if err != nil {
		return err
	}
	for _, quota := range quotaNeeds {
		limit, err := a.quotaValue(ctx, quota.service, quota.code)
		if err != nil {
			return err
		}
		room := QuotaRoom{Name: quota.name, Service: quota.service, Code: quota.code,
			Limit: limit, Used: used[quota.code], Need: quota.need}
		found.Quotas = append(found.Quotas, room)
		if room.Used+room.Need > room.Limit {
			found.Blocked = append(found.Blocked, fmt.Sprintf("the quota %s (%s) is %g and "+
				"%g are in use, and the run needs %g more", room.Name, room.Code, room.Limit,
				room.Used, room.Need))
		}
	}
	return nil
}

// quotaValue reads the quota that applies to the account, or its default when the
// account has no value of its own.
func (a AWS) quotaValue(ctx context.Context, service, code string) (float64, error) {
	client, err := sdkClient(ctx, a, "", newServiceQuotas)
	if err != nil {
		return 0, err
	}
	var quota *quotatypes.ServiceQuota
	answer, err := client.GetServiceQuota(ctx, &servicequotas.GetServiceQuotaInput{
		ServiceCode: aws.String(service), QuotaCode: aws.String(code)})
	if err == nil {
		quota = answer.Quota
	} else if apiCode(err) == "NoSuchResourceException" {
		var fallback *servicequotas.GetAWSDefaultServiceQuotaOutput
		fallback, err = client.GetAWSDefaultServiceQuota(ctx,
			&servicequotas.GetAWSDefaultServiceQuotaInput{ServiceCode: aws.String(service),
				QuotaCode: aws.String(code)})
		if err == nil {
			quota = fallback.Quota
		}
	}
	if err != nil {
		return 0, fmt.Errorf("read the quota %s of %s: %w", code, service, a.sdkFailure(err))
	}
	if quota == nil {
		return 0, fmt.Errorf("read the quota %s of %s: Service Quotas gave no value", code,
			service)
	}
	return aws.ToFloat64(quota.Value), nil
}

// quotaUsage counts what the region holds for each quota of quotaNeeds.
func (a AWS) quotaUsage(ctx context.Context) (map[string]float64, error) {
	used := map[string]float64{}
	types, err := a.loadBalancerTypes(ctx)
	if err != nil {
		return nil, fmt.Errorf("count the load balancers: %w", err)
	}
	for _, kind := range types {
		switch kind {
		case elbtypes.LoadBalancerTypeEnumApplication:
			used["L-53DA6B97"]++
		case elbtypes.LoadBalancerTypeEnumNetwork:
			used["L-69A177A2"]++
		}
	}
	clusters, err := a.countEKSClusters(ctx)
	if err != nil {
		return nil, fmt.Errorf("count for the quota L-1194D53C: %w", err)
	}
	used["L-1194D53C"] = clusters
	groups, err := a.countSecurityGroups(ctx)
	if err != nil {
		return nil, fmt.Errorf("count for the quota L-E79EC296: %w", err)
	}
	used["L-E79EC296"] = groups
	vcpus, err := a.fargateUsage(ctx)
	if err != nil {
		return nil, err
	}
	used["L-3032A538"] = vcpus
	return used, nil
}

// loadBalancerTypes returns the type of each load balancer of the region.
func (a AWS) loadBalancerTypes(ctx context.Context) ([]elbtypes.LoadBalancerTypeEnum, error) {
	client, err := sdkClient(ctx, a, "", newELB)
	if err != nil {
		return nil, err
	}
	types := []elbtypes.LoadBalancerTypeEnum{}
	pages := elb.NewDescribeLoadBalancersPaginator(client, &elb.DescribeLoadBalancersInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, balancer := range page.LoadBalancers {
			types = append(types, balancer.Type)
		}
	}
	return types, nil
}

// countEKSClusters counts the EKS clusters of the region.
func (a AWS) countEKSClusters(ctx context.Context) (float64, error) {
	client, err := sdkClient(ctx, a, "", newEKS)
	if err != nil {
		return 0, err
	}
	count := 0
	pages := eks.NewListClustersPaginator(client, &eks.ListClustersInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return 0, a.sdkFailure(err)
		}
		count += len(page.Clusters)
	}
	return float64(count), nil
}

// countSecurityGroups counts the security groups of the region.
func (a AWS) countSecurityGroups(ctx context.Context) (float64, error) {
	client, err := sdkClient(ctx, a, "", newEC2)
	if err != nil {
		return 0, err
	}
	count := 0
	pages := ec2.NewDescribeSecurityGroupsPaginator(client, &ec2.DescribeSecurityGroupsInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return 0, a.sdkFailure(err)
		}
		count += len(page.SecurityGroups)
	}
	return float64(count), nil
}

// fargateUsage reads the highest number of Fargate On-Demand vCPUs of the last 15 minutes
// from the usage metric of CloudWatch. No data point means none run.
func (a AWS) fargateUsage(ctx context.Context) (float64, error) {
	client, err := sdkClient(ctx, a, "", newCloudWatch)
	if err != nil {
		return 0, err
	}
	end := time.Now().UTC()
	dimension := func(name, value string) cwtypes.Dimension {
		return cwtypes.Dimension{Name: aws.String(name), Value: aws.String(value)}
	}
	answer, err := client.GetMetricStatistics(ctx, &cloudwatch.GetMetricStatisticsInput{
		Namespace: aws.String("AWS/Usage"), MetricName: aws.String("ResourceCount"),
		Dimensions: []cwtypes.Dimension{dimension("Service", "Fargate"),
			dimension("Type", "Resource"), dimension("Resource", "vCPU"),
			dimension("Class", "Standard/OnDemand")},
		StartTime: aws.Time(end.Add(-15 * time.Minute)), EndTime: aws.Time(end),
		Period: aws.Int32(300), Statistics: []cwtypes.Statistic{cwtypes.StatisticMaximum}})
	if err != nil {
		return 0, fmt.Errorf("read the Fargate vCPUs in use: %w", a.sdkFailure(err))
	}
	maximum := 0.0
	for _, point := range answer.Datapoints {
		maximum = max(maximum, aws.ToFloat64(point.Maximum))
	}
	return maximum, nil
}

// homeState is what the preflight reads of the state file of the home stack.
type homeState struct {
	exists bool
	// records are the DNS names that the home stack holds, without the final dot.
	records []string
}

// readHomeState reads the state file of the home stack. No file is a home stack that was
// never applied.
func readHomeState(path string) (homeState, error) {
	var held homeState
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return held, nil
	}
	if err != nil {
		return held, fmt.Errorf("read the state of the home stack: %w", err)
	}
	var state struct {
		Resources []struct {
			Mode      string `json:"mode"`
			Type      string `json:"type"`
			Instances []struct {
				Attributes struct {
					FQDN string `json:"fqdn"`
				} `json:"attributes"`
			} `json:"instances"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return held, fmt.Errorf("read the state of the home stack %s: %w", path, err)
	}
	for _, resource := range state.Resources {
		if resource.Mode != "managed" {
			continue
		}
		held.exists = true
		if resource.Type != "aws_route53_record" {
			continue
		}
		for _, instance := range resource.Instances {
			held.records = append(held.records, strings.ToLower(strings.TrimSuffix(
				instance.Attributes.FQDN, ".")))
		}
	}
	return held, nil
}

// checkRunNames checks the DNS names, the IAM roles and the buckets that the run creates.
func (a AWS) checkRunNames(ctx context.Context, in preflightInput, held homeState,
	found *Preflight) error {
	if err := a.checkRecords(ctx, in, held, found); err != nil {
		return err
	}
	if err := a.checkRoles(ctx, in.env, found); err != nil {
		return err
	}
	for _, kind := range []string{"state", "evidence"} {
		name := "clanker-" + in.env + "-" + kind + "-" + in.account
		state, err := a.bucketState(ctx, in.env, name)
		if err != nil {
			return err
		}
		found.addName("S3 bucket", name, state, "exists in another account or "+
			"in this one without the tag "+planTagKey+"="+in.env)
	}
	return nil
}

// addName records one name and blocks the run when another owner has it.
func (found *Preflight) addName(what, name, state, taken string) {
	found.Names = append(found.Names, NameCheck{What: what, Name: name, State: state})
	if state == nameTaken {
		found.Blocked = append(found.Blocked, fmt.Sprintf("the %s %s %s", what, name, taken))
	}
}

// checkRecords checks the names of the core and of Keycloak in the zone. A record counts
// as this environment's when the state of its home stack holds it.
func (a AWS) checkRecords(ctx context.Context, in preflightInput, held homeState,
	found *Preflight) error {
	names := []string{"src-" + in.env + "." + in.zoneName, "src-" + in.env + "-idp." +
		in.zoneName}
	records, err := a.recordNames(ctx, in.zoneID)
	if err != nil {
		return fmt.Errorf("read the records of the zone %s: %w", in.zoneID, err)
	}
	existing := []string{}
	for _, record := range records {
		if record == names[0]+"." || record == names[1]+"." {
			existing = append(existing, record)
		}
	}
	for _, name := range names {
		state := nameFree
		if slices.Contains(existing, name+".") {
			state = nameTaken
			if slices.Contains(held.records, name) {
				state = nameOurs
			}
		}
		found.addName("DNS name", name, state, "exists in the zone, and the home stack of "+
			in.env+" did not create it")
	}
	return nil
}

// checkRoles checks the names of the IAM roles of the environment. A role counts as this
// environment's when it carries its tag.
func (a AWS) checkRoles(ctx context.Context, env string, found *Preflight) error {
	prefix := "clanker-" + env + "-"
	existing, err := a.roleNames(ctx, prefix)
	if err != nil {
		return fmt.Errorf("list the IAM roles: %w", err)
	}
	free := 0
	for _, suffix := range roleSuffixes {
		name := prefix + suffix
		if !slices.Contains(existing, name) {
			free++
			continue
		}
		tag, err := a.roleTag(ctx, name)
		if err != nil {
			return fmt.Errorf("read the tags of the IAM role %s: %w", name, err)
		}
		state := nameTaken
		if tag == env {
			state = nameOurs
		}
		found.addName("IAM role", name, state, "exists and does not carry the tag "+
			planTagKey+"="+env)
	}
	others := ""
	if free < len(roleSuffixes) {
		others = " other"
	}
	if free > 0 {
		found.Names = append(found.Names, NameCheck{What: "IAM roles", Name: fmt.Sprintf(
			"%d%s names that start with %s", free, others, prefix), State: nameFree})
	}
	return nil
}

// bucketState says whether a bucket name is free, this environment's or taken. HeadBucket
// answers 404 for a free name and 403 for a bucket of another account. A bucket of this
// account in another region is read in its region.
func (a AWS) bucketState(ctx context.Context, env, name string) (string, error) {
	region, err := a.headBucket(ctx, name)
	switch {
	case httpStatus(err) == 404:
		return nameFree, nil
	case httpStatus(err) == 403:
		return nameTaken, nil
	case err != nil:
		return "", fmt.Errorf("check the bucket name %s: %w", name, err)
	}
	return a.bucketOwner(ctx, env, name, region)
}

// headBucket checks that a bucket exists and that this account may use it, and returns its
// region. It follows an answer that names another region once, as the AWS command line
// does.
func (a AWS) headBucket(ctx context.Context, name string) (string, error) {
	region := a.Region
	for range 2 {
		client, err := sdkClient(ctx, a, region, newS3)
		if err != nil {
			return "", err
		}
		_, err = client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(name)})
		other := bucketRegion(err)
		if other == "" || other == region {
			return region, a.sdkFailure(err)
		}
		region = other
	}
	return "", fmt.Errorf("S3 named the region of the bucket %s twice", name)
}

// bucketOwner says whether a bucket of this account carries the tag of the environment.
func (a AWS) bucketOwner(ctx context.Context, env, name, region string) (string, error) {
	client, err := sdkClient(ctx, a, region, newS3)
	if err != nil {
		return "", err
	}
	answer, err := client.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{
		Bucket: aws.String(name)})
	switch {
	case apiCode(err) == "NoSuchTagSet":
		return nameTaken, nil
	case err != nil:
		return "", fmt.Errorf("read the tags of the bucket %s: %w", name, a.sdkFailure(err))
	}
	for _, tag := range answer.TagSet {
		if aws.ToString(tag.Key) == planTagKey && aws.ToString(tag.Value) == env {
			return nameOurs, nil
		}
	}
	return nameTaken, nil
}

// lines are the results of the preflight for the log.
func (found Preflight) lines() []string {
	lines := []string{}
	if found.Skipped != "" {
		lines = append(lines, found.Skipped)
	} else {
		free := []string{}
		for _, subnet := range found.Subnets {
			free = append(free, fmt.Sprintf("%s %d", subnet.ID, subnet.Free))
		}
		lines = append(lines, fmt.Sprintf("Free addresses: %s. Each chosen subnet needs %d, "+
			"and together they need %d; they have %d.", strings.Join(free, ", "),
			found.NeedEach, found.NeedTotal, found.FreeTotal))
		for _, quota := range found.Quotas {
			lines = append(lines, fmt.Sprintf("Quota %s (%s): %g of %g in use; the run "+
				"needs %g.", quota.Name, quota.Code, quota.Used, quota.Limit, quota.Need))
		}
	}
	for _, name := range found.Names {
		lines = append(lines, fmt.Sprintf("%s: %s (%s).", name.What, name.Name, name.State))
	}
	return append(lines, found.Notes...)
}
