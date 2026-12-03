package awshost

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// EC2 is the part of the client of EC2 that Find uses.
type EC2 interface {
	ec2.DescribeInstancesAPIClient
	ec2.DescribeVolumesAPIClient
}

// Host is the instance and the data volume of a host pack.
type Host struct {
	Instance, Volume string
}

// ErrNoHost is the error of a pack whose host or data volume is not as the layer makes it.
var ErrNoHost = errors.New("the host of the pack is not there")

// Names returns the Name tags of the instance and of the data volume of a host pack, as
// platform/modules/aws/host of 40-platform makes them.
func Names(env, pack string) (instance, volume string) {
	prefix := "clanker-" + env + "-" + pack
	return prefix + "-host", prefix + "-data"
}

// DeployDocument returns the name of the deploy document of a host pack, as
// platform/modules/aws/host-app of 50-app makes it.
func DeployDocument(env, pack string) string { return "clanker-" + env + "-deploy-" + pack }

// Find returns the host of a pack: the one instance of the environment with its Name tag
// that is not terminated, and the one data volume with its Name tag, which must be attached
// to that instance. The layer of the steps reads them when it applies, because the plan of
// the addition of a pack is made before 40-platform makes the host.
func Find(ctx context.Context, api EC2, env, pack string) (Host, error) {
	instanceName, volumeName := Names(env, pack)
	instances, err := findInstances(ctx, api, env, instanceName)
	if err != nil {
		return Host{}, err
	}
	if len(instances) != 1 {
		return Host{}, fmt.Errorf("%w: %d instances of %s have the Name %s; the layer "+
			"40-platform makes one", ErrNoHost, len(instances), env, instanceName)
	}
	host := Host{Instance: instances[0]}
	volumes, err := findVolumes(ctx, api, env, volumeName)
	if err != nil {
		return Host{}, err
	}
	if len(volumes) != 1 {
		return Host{}, fmt.Errorf("%w: %d volumes of %s have the Name %s; the layer "+
			"40-platform makes one", ErrNoHost, len(volumes), env, volumeName)
	}
	volume := volumes[0]
	host.Volume = aws.ToString(volume.VolumeId)
	if !attachedTo(volume, host.Instance) {
		return Host{}, fmt.Errorf("%w: the data volume %s is not attached to the host %s",
			ErrNoHost, host.Volume, host.Instance)
	}
	return host, nil
}

// filters returns the filters of a resource of the environment with a Name tag.
func filters(env, name string, more ...types.Filter) []types.Filter {
	return append([]types.Filter{
		{Name: aws.String("tag:Name"), Values: []string{name}},
		{Name: aws.String("tag:clanker_env"), Values: []string{env}},
	}, more...)
}

func findInstances(ctx context.Context, api EC2, env, name string) ([]string, error) {
	found := []string{}
	pages := ec2.NewDescribeInstancesPaginator(api, &ec2.DescribeInstancesInput{
		Filters: filters(env, name, types.Filter{Name: aws.String("instance-state-name"),
			Values: []string{"pending", "running", "stopping", "stopped"}}),
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("find the instance %s: %w", name, err)
		}
		for _, reservation := range page.Reservations {
			for _, instance := range reservation.Instances {
				found = append(found, aws.ToString(instance.InstanceId))
			}
		}
	}
	return found, nil
}

func findVolumes(ctx context.Context, api EC2, env, name string) ([]types.Volume, error) {
	found := []types.Volume{}
	pages := ec2.NewDescribeVolumesPaginator(api,
		&ec2.DescribeVolumesInput{Filters: filters(env, name)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("find the volume %s: %w", name, err)
		}
		found = append(found, page.Volumes...)
	}
	return found, nil
}

// attachedTo reports whether the volume is attached to the instance.
func attachedTo(volume types.Volume, instance string) bool {
	for _, attachment := range volume.Attachments {
		if aws.ToString(attachment.InstanceId) == instance &&
			attachment.State == types.VolumeAttachmentStateAttached {
			return true
		}
	}
	return false
}
