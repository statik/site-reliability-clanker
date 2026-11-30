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
	args := append([]string{"ec2", "describe-subnets", "--subnet-ids"}, subnets...)
	args = append(args, "--query",
		"Subnets[].{id:SubnetId,zone:AvailabilityZone,free:AvailableIpAddressCount}")
	if err := a.query(ctx, a.Region, &found.Subnets, args...); err != nil {
		return fmt.Errorf("read the free addresses of the subnets: %w", err)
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
	var value float64
	args := []string{"--service-code", service, "--quota-code", code, "--query", "Quota.Value"}
	err := a.query(ctx, a.Region, &value, append([]string{"service-quotas",
		"get-service-quota"}, args...)...)
	if err != nil && strings.Contains(stderrOf(err), "NoSuchResourceException") {
		err = a.query(ctx, a.Region, &value, append([]string{"service-quotas",
			"get-aws-default-service-quota"}, args...)...)
	}
	if err != nil {
		return 0, fmt.Errorf("read the quota %s of %s: %w", code, service, err)
	}
	return value, nil
}

// quotaUsage counts what the region holds for each quota of quotaNeeds.
func (a AWS) quotaUsage(ctx context.Context) (map[string]float64, error) {
	used := map[string]float64{}
	var types []string
	if err := a.query(ctx, a.Region, &types, "elbv2", "describe-load-balancers", "--query",
		"LoadBalancers[].Type"); err != nil {
		return nil, fmt.Errorf("count the load balancers: %w", err)
	}
	for _, kind := range types {
		switch kind {
		case "application":
			used["L-53DA6B97"]++
		case "network":
			used["L-69A177A2"]++
		}
	}
	counts := []struct {
		code string
		args []string
	}{
		{"L-1194D53C", []string{"eks", "list-clusters", "--query", "length(clusters)"}},
		{"L-E79EC296", []string{"ec2", "describe-security-groups", "--query",
			"length(SecurityGroups)"}},
	}
	for _, count := range counts {
		var value float64
		if err := a.query(ctx, a.Region, &value, count.args...); err != nil {
			return nil, fmt.Errorf("count for the quota %s: %w", count.code, err)
		}
		used[count.code] = value
	}
	vcpus, err := a.fargateUsage(ctx)
	if err != nil {
		return nil, err
	}
	used["L-3032A538"] = vcpus
	return used, nil
}

// fargateUsage reads the highest number of Fargate On-Demand vCPUs of the last 15 minutes
// from the usage metric of CloudWatch. No data point means none run.
func (a AWS) fargateUsage(ctx context.Context) (float64, error) {
	end := time.Now().UTC()
	var maximum *float64
	if err := a.query(ctx, a.Region, &maximum, "cloudwatch", "get-metric-statistics",
		"--namespace", "AWS/Usage", "--metric-name", "ResourceCount", "--dimensions",
		"Name=Service,Value=Fargate", "Name=Type,Value=Resource", "Name=Resource,Value=vCPU",
		"Name=Class,Value=Standard/OnDemand", "--start-time",
		end.Add(-15*time.Minute).Format(time.RFC3339), "--end-time", end.Format(time.RFC3339),
		"--period", "300", "--statistics", "Maximum", "--query",
		"max(Datapoints[].Maximum)"); err != nil {
		return 0, fmt.Errorf("read the Fargate vCPUs in use: %w", err)
	}
	if maximum == nil {
		return 0, nil
	}
	return *maximum, nil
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
	var existing []string
	if err := a.query(ctx, a.Region, &existing, "route53", "list-resource-record-sets",
		"--hosted-zone-id", in.zoneID, "--query", "ResourceRecordSets[?Name=='"+names[0]+
			".' || Name=='"+names[1]+".'].Name"); err != nil {
		return fmt.Errorf("read the records of the zone %s: %w", in.zoneID, err)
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
	var existing []string
	if err := a.query(ctx, a.Region, &existing, "iam", "list-roles", "--query",
		"Roles[?starts_with(RoleName, '"+prefix+"')].RoleName"); err != nil {
		return fmt.Errorf("list the IAM roles: %w", err)
	}
	free := 0
	for _, suffix := range roleSuffixes {
		name := prefix + suffix
		if !slices.Contains(existing, name) {
			free++
			continue
		}
		var tag *string
		if err := a.query(ctx, a.Region, &tag, "iam", "list-role-tags", "--role-name", name,
			"--query", "Tags[?Key=='"+planTagKey+"'].Value | [0]"); err != nil {
			return fmt.Errorf("read the tags of the IAM role %s: %w", name, err)
		}
		state := nameTaken
		if tag != nil && *tag == env {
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
// answers 404 for a free name and 403 for a bucket of another account.
func (a AWS) bucketState(ctx context.Context, env, name string) (string, error) {
	_, err := a.cli(ctx, "s3api", "head-bucket", "--bucket", name)
	switch {
	case err != nil && strings.Contains(stderrOf(err), "(404)"):
		return nameFree, nil
	case err != nil && strings.Contains(stderrOf(err), "(403)"):
		return nameTaken, nil
	case err != nil:
		return "", fmt.Errorf("check the bucket name %s: %w", name, err)
	}
	return a.bucketOwner(ctx, env, name)
}

// bucketOwner says whether a bucket of this account carries the tag of the environment.
func (a AWS) bucketOwner(ctx context.Context, env, name string) (string, error) {
	var tag *string
	err := a.query(ctx, a.Region, &tag, "s3api", "get-bucket-tagging", "--bucket", name,
		"--query", "TagSet[?Key=='"+planTagKey+"'].Value | [0]")
	switch {
	case err != nil && strings.Contains(stderrOf(err), "NoSuchTagSet"):
		return nameTaken, nil
	case err != nil:
		return "", fmt.Errorf("read the tags of the bucket %s: %w", name, err)
	case tag != nil && *tag == env:
		return nameOurs, nil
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
