package setup

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/statik/site-reliability-clanker/internal/awsdenial"
)

// dryRunImage names a public arm64 image, so that a dry run of a launch needs no image of
// the installer.
const dryRunImage = "/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-arm64"

// requestTag finds the keys of the tags of the request in a decoded authorization message.
var requestTag = regexp.MustCompile(`aws:RequestTag/([^"\\\s]+)`)

// LaunchCheck is the answer of a dry run of ec2:RunInstances in a subnet.
type LaunchCheck struct {
	// Allowed is true when the launch would succeed.
	Allowed bool `json:"allowed"`
	// RequiredTags are the tag keys that a rule names in its refusal. The values of a
	// person's tags are not in it.
	RequiredTags []string `json:"required_tags"`
	// Reason says why the launch would fail, when no rule names a tag.
	Reason string `json:"reason,omitempty"`
	// Denial says why AWS refused the launch, for the log of the installer, which redacts
	// it. It can hold the values of the tags, so the page does not get it.
	Denial []string `json:"-"`
}

// CheckLaunch makes a dry run of a launch of the instance type of the core, with the tags
// on the instance and its volume, in the subnet with a security group that the account
// owns. A refusal of the organization comes as an encoded message; its decoded text names
// the tags that a rule requires. No error and no result holds a value of the tags.
func (a AWS) CheckLaunch(ctx context.Context, account, subnet string,
	tags map[string]string) (LaunchCheck, error) {
	image, err := a.dryRunImage(ctx)
	if err != nil {
		return LaunchCheck{}, fmt.Errorf("find a public image for the dry run: %w", err)
	}
	group, err := a.launchGroup(ctx, account, subnet)
	if err != nil {
		return LaunchCheck{}, err
	}
	launch := &ec2.RunInstancesInput{DryRun: aws.Bool(true), ImageId: aws.String(image),
		InstanceType: coreFlavor, MinCount: aws.Int32(1), MaxCount: aws.Int32(1),
		TagSpecifications: tagSpecifications(tags)}
	if group != "" {
		launch.SubnetId, launch.SecurityGroupIds = aws.String(subnet), []string{group}
	}
	client, err := sdkClient(ctx, a, "", newEC2)
	if err != nil {
		return LaunchCheck{}, err
	}
	_, err = client.RunInstances(ctx, launch)
	return a.launchAnswer(ctx, a.sdkFailure(err), group != "", subnet)
}

// dryRunImage reads the ID of the public image of dryRunImage in the region.
func (a AWS) dryRunImage(ctx context.Context) (string, error) {
	client, err := sdkClient(ctx, a, "", newSSM)
	if err != nil {
		return "", err
	}
	answer, err := client.GetParameter(ctx, &ssm.GetParameterInput{
		Name: aws.String(dryRunImage)})
	if err != nil {
		return "", a.sdkFailure(err)
	}
	if answer.Parameter == nil {
		return "", fmt.Errorf("Parameter Store gave no value of %s", dryRunImage)
	}
	return aws.ToString(answer.Parameter.Value), nil
}

// launchAnswer reads the answer of a dry run. placed says that the dry run named the
// subnet.
func (a AWS) launchAnswer(ctx context.Context, err error, placed bool, subnet string) (
	LaunchCheck, error) {
	if err == nil {
		return LaunchCheck{}, errors.New("the dry run of ec2 run-instances started an " +
			"instance or gave no answer: look for an instance in " + a.Region)
	}
	switch code := apiCode(err); {
	case code == "DryRunOperation":
		return LaunchCheck{Allowed: true}, nil
	case code == "UnauthorizedOperation":
		return a.refusal(ctx, err.Error())
	case !placed && code == "VPCIdNotSpecified":
		return LaunchCheck{}, fmt.Errorf("this account owns no security group in the network "+
			"of %s and has no default network in %s, so the dry run has nowhere to place "+
			"the instance: %w", subnet, a.Region, err)
	default:
		return LaunchCheck{}, fmt.Errorf("the dry run of a launch failed: %w", err)
	}
}

// launchGroup returns the security group with which the dry run places the instance in
// the subnet, or "" to place it in the default network. A launch in a subnet without a
// security group uses the default group of the network, which an account cannot use in a
// network that another account shares with it. So the dry run names a group that this
// account owns in the network, the default group first. Without one it names no subnet
// and runs in the default network: a rule that names tags applies to the instance and its
// volume wherever they start.
func (a AWS) launchGroup(ctx context.Context, account, subnet string) (string, error) {
	subnets, err := a.describeSubnets(ctx, []string{subnet})
	if err != nil {
		return "", fmt.Errorf("read the network of the subnet %s: %w", subnet, err)
	}
	if len(subnets) == 0 || aws.ToString(subnets[0].VpcId) == "" {
		return "", fmt.Errorf("the subnet %s is not in a network that this account sees",
			subnet)
	}
	network := aws.ToString(subnets[0].VpcId)
	groups, err := a.describeGroups(ctx, nil, ec2Filter("vpc-id", network),
		ec2Filter("owner-id", account))
	if err != nil {
		return "", fmt.Errorf("find a security group of this account in %s: %w", network, err)
	}
	if len(groups) == 0 {
		return "", nil
	}
	sort.SliceStable(groups, func(i, j int) bool {
		first, second := aws.ToString(groups[i].GroupName), aws.ToString(groups[j].GroupName)
		if (first == "default") != (second == "default") {
			return first == "default"
		}
		return aws.ToString(groups[i].GroupId) < aws.ToString(groups[j].GroupId)
	})
	return aws.ToString(groups[0].GroupId), nil
}

// refusal decodes the authorization message of a refused dry run and finds the tag keys
// that its rules name.
func (a AWS) refusal(ctx context.Context, answer string) (LaunchCheck, error) {
	check := LaunchCheck{RequiredTags: []string{}}
	decoder := a.decoder(ctx)
	encoded := ""
	for _, ref := range awsdenial.Find(answer) {
		if ref.Encoded != "" {
			encoded = ref.Encoded
			break
		}
	}
	if encoded == "" {
		check.Reason = "the organization refused the launch and gave no encoded message"
		check.Denial = decoder.Explain(ctx, answer)
		return check, nil
	}
	decoded, err := decoder.Decode(ctx, a.Region, encoded)
	if err != nil {
		check.Reason = "the organization refused the launch, and its message could not be " +
			"decoded: " + err.Error()
		return check, nil
	}
	check.Denial = []string{awsdenial.ExplainDecoded(decoded)}
	found := map[string]bool{}
	for _, key := range requestTag.FindAllStringSubmatch(decoded, -1) {
		found[key[1]] = true
	}
	check.RequiredTags = slices.Sorted(maps.Keys(found))
	if len(check.RequiredTags) == 0 {
		check.Reason = "the organization refused the launch for a reason that names no tag"
	}
	return check, nil
}

// tagSpecifications returns the tags of the instance and of its volume, or none without
// tags.
func tagSpecifications(tags map[string]string) []ec2types.TagSpecification {
	if len(tags) == 0 {
		return nil
	}
	list := []ec2types.Tag{}
	for _, key := range slices.Sorted(maps.Keys(tags)) {
		list = append(list, ec2types.Tag{Key: aws.String(key), Value: aws.String(tags[key])})
	}
	return []ec2types.TagSpecification{
		{ResourceType: ec2types.ResourceTypeInstance, Tags: list},
		{ResourceType: ec2types.ResourceTypeVolume, Tags: list},
	}
}
