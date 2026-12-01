package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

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
	var image string
	if err := a.query(ctx, a.Region, &image, "ssm", "get-parameter", "--name", dryRunImage,
		"--query", "Parameter.Value"); err != nil {
		return LaunchCheck{}, fmt.Errorf("find a public image for the dry run: %w", err)
	}
	placement, err := a.launchPlacement(ctx, account, subnet)
	if err != nil {
		return LaunchCheck{}, err
	}
	args := append([]string{"ec2", "run-instances", "--dry-run", "--image-id", image,
		"--instance-type", coreFlavor}, placement...)
	if len(tags) > 0 {
		specification, err := tagSpecifications(tags)
		if err != nil {
			return LaunchCheck{}, err
		}
		args = append(args, "--tag-specifications", specification)
	}
	_, err = a.cli(ctx, args...)
	return a.launchAnswer(ctx, err, len(placement) > 0, subnet)
}

// launchAnswer reads the answer of a dry run. placed says that the dry run named the
// subnet.
func (a AWS) launchAnswer(ctx context.Context, err error, placed bool, subnet string) (
	LaunchCheck, error) {
	if err == nil {
		return LaunchCheck{}, errors.New("the dry run of ec2 run-instances started an " +
			"instance or gave no answer: look for an instance in " + a.Region)
	}
	answer := stderrOf(err)
	switch {
	case strings.Contains(answer, "DryRunOperation"):
		return LaunchCheck{Allowed: true}, nil
	case strings.Contains(answer, "UnauthorizedOperation"):
		return a.refusal(ctx, answer)
	case !placed && strings.Contains(answer, "VPCIdNotSpecified"):
		return LaunchCheck{}, fmt.Errorf("this account owns no security group in the network "+
			"of %s and has no default network in %s, so the dry run has nowhere to place "+
			"the instance: %w", subnet, a.Region, err)
	default:
		return LaunchCheck{}, fmt.Errorf("the dry run of a launch failed: %w", err)
	}
}

// launchPlacement returns where the dry run places the instance. A launch in a subnet
// without a security group uses the default group of the network, which an account cannot
// use in a network that another account shares with it. So the dry run names a group that
// this account owns in the network, the default group first. Without one it names no
// subnet and runs in the default network: a rule that names tags applies to the instance
// and its volume wherever they start.
func (a AWS) launchPlacement(ctx context.Context, account, subnet string) ([]string, error) {
	var networks []struct {
		VPC string `json:"vpc"`
	}
	if err := a.query(ctx, a.Region, &networks, "ec2", "describe-subnets", "--subnet-ids",
		subnet, "--query", "Subnets[].{vpc:VpcId}"); err != nil {
		return nil, fmt.Errorf("read the network of the subnet %s: %w", subnet, err)
	}
	if len(networks) == 0 || networks[0].VPC == "" {
		return nil, fmt.Errorf("the subnet %s is not in a network that this account sees", subnet)
	}
	var groups []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := a.query(ctx, a.Region, &groups, "ec2", "describe-security-groups", "--filters",
		"Name=vpc-id,Values="+networks[0].VPC, "Name=owner-id,Values="+account, "--query",
		"SecurityGroups[].{id:GroupId,name:GroupName}"); err != nil {
		return nil, fmt.Errorf("find a security group of this account in %s: %w",
			networks[0].VPC, err)
	}
	if len(groups) == 0 {
		return nil, nil
	}
	sort.SliceStable(groups, func(i, j int) bool {
		if (groups[i].Name == "default") != (groups[j].Name == "default") {
			return groups[i].Name == "default"
		}
		return groups[i].ID < groups[j].ID
	})
	return []string{"--subnet-id", subnet, "--security-group-ids", groups[0].ID}, nil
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

// tagSpecifications returns the tags of the instance and of its volume as the JSON that
// the aws program takes.
func tagSpecifications(tags map[string]string) (string, error) {
	type tag struct {
		Key   string `json:"Key"`
		Value string `json:"Value"`
	}
	list := []tag{}
	for _, key := range slices.Sorted(maps.Keys(tags)) {
		list = append(list, tag{Key: key, Value: tags[key]})
	}
	specification := []map[string]any{
		{"ResourceType": "instance", "Tags": list},
		{"ResourceType": "volume", "Tags": list},
	}
	text, err := json.Marshal(specification)
	if err != nil {
		return "", fmt.Errorf("encode the tags of the dry run: %w", err)
	}
	return string(text), nil
}
