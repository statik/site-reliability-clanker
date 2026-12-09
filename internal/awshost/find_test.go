package awshost_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/statik/site-reliability-clanker/internal/awshost"
)

const volume = "vol-0fedcba9876543210"

// fakeEC2 answers the reads of Find from its lists, one page each. It checks that each
// read filters by the Name tag and the tag of the environment.
type fakeEC2 struct {
	instances []string
	volumes   []types.Volume
	err       error
	filters   [][]types.Filter
}

func (f *fakeEC2) DescribeInstances(_ context.Context, in *ec2.DescribeInstancesInput,
	_ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	f.filters = append(f.filters, in.Filters)
	if f.err != nil {
		return nil, f.err
	}
	instances := []types.Instance{}
	for _, id := range f.instances {
		instances = append(instances, types.Instance{InstanceId: aws.String(id)})
	}
	return &ec2.DescribeInstancesOutput{Reservations: []types.Reservation{
		{Instances: instances}}}, nil
}

func (f *fakeEC2) DescribeVolumes(_ context.Context, in *ec2.DescribeVolumesInput,
	_ ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error) {
	f.filters = append(f.filters, in.Filters)
	return &ec2.DescribeVolumesOutput{Volumes: f.volumes}, nil
}

func dataVolume(id, instance string, state types.VolumeAttachmentState) types.Volume {
	return types.Volume{VolumeId: aws.String(id), Attachments: []types.VolumeAttachment{
		{InstanceId: aws.String(instance), State: state}}}
}

// filterValues returns the values of a filter by its name.
func filterValues(filters []types.Filter, name string) []string {
	for _, filter := range filters {
		if aws.ToString(filter.Name) == name {
			return filter.Values
		}
	}
	return nil
}

func TestFindReturnsTheHostAndItsDataVolume(t *testing.T) {
	api := &fakeEC2{instances: []string{instance},
		volumes: []types.Volume{dataVolume(volume, instance, types.VolumeAttachmentStateAttached)}}
	host, err := awshost.Find(context.Background(), api, "test-env", "ledger")
	if err != nil {
		t.Fatal(err)
	}
	if host != (awshost.Host{Instance: instance, Volume: volume}) {
		t.Fatalf("host %+v", host)
	}
	wantNames := []string{"clanker-test-env-ledger-host", "clanker-test-env-ledger-data"}
	for i, filters := range api.filters {
		if !slices.Equal(filterValues(filters, "tag:Name"), wantNames[i:i+1]) ||
			!slices.Equal(filterValues(filters, "tag:clanker_env"), []string{"test-env"}) {
			t.Errorf("read %d has the filters %v", i, filters)
		}
	}
	if states := filterValues(api.filters[0], "instance-state-name"); slices.Contains(states,
		"terminated") || !slices.Contains(states, "running") {
		t.Errorf("the instance states %v", states)
	}
}

func TestFindRefusesAHostThatIsNotAsTheLayerMakesIt(t *testing.T) {
	attached := dataVolume(volume, instance, types.VolumeAttachmentStateAttached)
	elsewhere := dataVolume(volume, "i-0aaaaaaaaaaaaaaa1", types.VolumeAttachmentStateAttached)
	attaching := dataVolume(volume, instance, types.VolumeAttachmentStateAttaching)
	cases := map[string]*fakeEC2{
		"no instance":    {volumes: []types.Volume{attached}},
		"two instances":  {instances: []string{instance, "i-0aaaaaaaaaaaaaaa1"}},
		"no volume":      {instances: []string{instance}},
		"two volumes":    {instances: []string{instance}, volumes: []types.Volume{attached, attached}},
		"another host":   {instances: []string{instance}, volumes: []types.Volume{elsewhere}},
		"not yet joined": {instances: []string{instance}, volumes: []types.Volume{attaching}},
	}
	for name, api := range cases {
		if _, err := awshost.Find(context.Background(), api, "test-env", "ledger"); !errors.Is(err,
			awshost.ErrNoHost) {
			t.Errorf("%s: error %v, want ErrNoHost", name, err)
		}
	}
}

func TestFindStopsOnARefusedRead(t *testing.T) {
	refused := errors.New("UnauthorizedOperation")
	_, err := awshost.Find(context.Background(), &fakeEC2{err: refused}, "test-env", "ledger")
	if !errors.Is(err, refused) {
		t.Fatalf("error %v, want the refusal", err)
	}
}
