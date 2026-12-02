package awstest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/bedrock"
	bedrocktypes "github.com/aws/aws-sdk-go-v2/service/bedrock/types"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	runtimetypes "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	elb "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/servicequotas"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/smithy-go"
)

func code(err error) string {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		return apiErr.ErrorCode()
	}
	return ""
}

func status(err error) int {
	var response *awshttp.ResponseError
	if errors.As(err, &response) {
		return response.HTTPStatusCode()
	}
	return 0
}

func TestTheSDKReadsZonesAndRecordsPageByPage(t *testing.T) {
	Start(t, &Account{Zones: []Zone{{ID: "Z1", Name: "example.com.",
		NameServers: []string{"ns-1.example.net"},
		Records:     []string{"a.example.com.", "b.example.com.", "c.example.com."}},
		{ID: "Z2", Name: "example.org."}, {ID: "Z3", Name: "inside.", Private: true}}})
	client := route53.NewFromConfig(config("us-east-1"), func(o *route53.Options) {
		o.BaseEndpoint = endpoint()
	})
	ctx := context.Background()
	zones := []string{}
	pages := route53.NewListHostedZonesPaginator(client, &route53.ListHostedZonesInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, zone := range page.HostedZones {
			zones = append(zones, aws.ToString(zone.Id))
		}
	}
	if !slices.Equal(zones, []string{"/hostedzone/Z1", "/hostedzone/Z2", "/hostedzone/Z3"}) {
		t.Fatalf("zones = %v", zones)
	}
	zone, err := client.GetHostedZone(ctx, &route53.GetHostedZoneInput{Id: aws.String("Z1")})
	if err != nil || zone.DelegationSet.NameServers[0] != "ns-1.example.net" ||
		zone.HostedZone.Config.PrivateZone {
		t.Fatalf("zone = %+v, %v", zone, err)
	}
	records := []string{}
	recordPages := route53.NewListResourceRecordSetsPaginator(client,
		&route53.ListResourceRecordSetsInput{HostedZoneId: aws.String("Z1")})
	for recordPages.HasMorePages() {
		page, err := recordPages.NextPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range page.ResourceRecordSets {
			records = append(records, aws.ToString(record.Name))
		}
	}
	if len(records) != 3 {
		t.Fatalf("records = %v", records)
	}
	_, err = client.GetHostedZone(ctx, &route53.GetHostedZoneInput{Id: aws.String("ZNONE")})
	if code(err) != "NoSuchHostedZone" {
		t.Fatalf("err = %v", err)
	}
}

func TestTheSDKHeadsBucketsAndReadsTheirTags(t *testing.T) {
	Start(t, &Account{Buckets: []Bucket{
		{Name: "own", Region: "us-west-2", Tags: map[string]string{"clanker_env": "prod"}},
		{Name: "bare", Region: "us-west-2"}, {Name: "far", Region: "eu-west-1"},
		{Name: "theirs", Foreign: true}}})
	client := s3.NewFromConfig(config("us-west-2"), func(o *s3.Options) {
		o.BaseEndpoint, o.UsePathStyle = endpoint(), true
	})
	ctx := context.Background()
	for bucket, want := range map[string]int{"own": 0, "none": 404, "theirs": 403, "far": 301} {
		_, err := client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(bucket)})
		if status(err) != want {
			t.Errorf("%s: status = %d, want %d: %v", bucket, status(err), want, err)
		}
		var response *awshttp.ResponseError
		if want == 301 && (!errors.As(err, &response) ||
			response.Response.Header.Get("X-Amz-Bucket-Region") != "eu-west-1") {
			t.Errorf("far: the answer does not name the region of the bucket: %v", err)
		}
	}
	tags, err := client.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{
		Bucket: aws.String("own")})
	if err != nil || aws.ToString(tags.TagSet[0].Value) != "prod" {
		t.Fatalf("tags = %+v, %v", tags, err)
	}
	_, err = client.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{Bucket: aws.String("bare")})
	if code(err) != "NoSuchTagSet" {
		t.Fatalf("err = %v, want NoSuchTagSet", err)
	}
}

func TestTheSDKReadsQuotasAndTheirUsage(t *testing.T) {
	Start(t, &Account{Quotas: map[string]float64{"L-1": 50},
		DefaultQuotas: map[string]float64{"L-2": 6},
		LoadBalancers: []LoadBalancer{{Name: "a", Type: "application"},
			{Name: "n", Type: "network"}, {Name: "b", Type: "application"}},
		EKSClusters: []string{"one", "two", "three"},
		Maximums:    map[string][]float64{"ResourceCount": {1, 4}},
		Parameters:  map[string]string{"/aws/image": "ami-0123"}})
	ctx := context.Background()
	quotas := servicequotas.NewFromConfig(config("us-west-2"),
		func(o *servicequotas.Options) { o.BaseEndpoint = endpoint() })
	found, err := quotas.GetServiceQuota(ctx, &servicequotas.GetServiceQuotaInput{
		ServiceCode: aws.String("vpc"), QuotaCode: aws.String("L-1")})
	if err != nil || aws.ToFloat64(found.Quota.Value) != 50 {
		t.Fatalf("quota = %+v, %v", found, err)
	}
	_, err = quotas.GetServiceQuota(ctx, &servicequotas.GetServiceQuotaInput{
		ServiceCode: aws.String("fargate"), QuotaCode: aws.String("L-2")})
	if code(err) != "NoSuchResourceException" {
		t.Fatalf("err = %v", err)
	}
	balancers := 0
	pages := elb.NewDescribeLoadBalancersPaginator(elb.NewFromConfig(config("us-west-2"),
		func(o *elb.Options) { o.BaseEndpoint = endpoint() }), &elb.DescribeLoadBalancersInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		balancers += len(page.LoadBalancers)
	}
	clusters := 0
	clusterPages := eks.NewListClustersPaginator(eks.NewFromConfig(config("us-west-2"),
		func(o *eks.Options) { o.BaseEndpoint = endpoint() }), &eks.ListClustersInput{})
	for clusterPages.HasMorePages() {
		page, err := clusterPages.NextPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		clusters += len(page.Clusters)
	}
	if balancers != 3 || clusters != 3 {
		t.Fatalf("balancers = %d, clusters = %d", balancers, clusters)
	}
	metric, err := cloudwatch.NewFromConfig(config("us-west-2"),
		func(o *cloudwatch.Options) { o.BaseEndpoint = endpoint() }).GetMetricStatistics(ctx,
		&cloudwatch.GetMetricStatisticsInput{Namespace: aws.String("AWS/Usage"),
			MetricName: aws.String("ResourceCount"), StartTime: aws.Time(time.Now()),
			EndTime: aws.Time(time.Now()), Period: aws.Int32(300),
			Statistics: []cwtypes.Statistic{cwtypes.StatisticMaximum}})
	if err != nil || len(metric.Datapoints) != 2 ||
		aws.ToFloat64(metric.Datapoints[1].Maximum) != 4 {
		t.Fatalf("metric = %+v, %v", metric, err)
	}
	parameter, err := ssm.NewFromConfig(config("us-west-2"), func(o *ssm.Options) {
		o.BaseEndpoint = endpoint()
	}).GetParameter(ctx, &ssm.GetParameterInput{Name: aws.String("/aws/image")})
	if err != nil || aws.ToString(parameter.Parameter.Value) != "ami-0123" {
		t.Fatalf("parameter = %+v, %v", parameter, err)
	}
}

func TestADryRunOfALaunchAnswersAsEC2(t *testing.T) {
	Start(t, &Account{RequiredTags: []string{"team"}, EncodedRefusal: "ENCODED", NoDefaultVPC: true,
		VPCs:           []VPC{{ID: "vpc-1"}, {ID: "vpc-2", Owner: "444455556666"}},
		Subnets:        []Subnet{{ID: "subnet-1", VPC: "vpc-1"}, {ID: "subnet-2", VPC: "vpc-2"}},
		SecurityGroups: []SecurityGroup{{ID: "sg-1", Name: "default", VPC: "vpc-1"}}})
	client := ec2Client("us-west-2")
	ctx := context.Background()
	launch := func(subnet string, groups []string, tags map[string]string) error {
		in := &ec2.RunInstancesInput{DryRun: aws.Bool(true), ImageId: aws.String("ami-1"),
			MinCount: aws.Int32(1), MaxCount: aws.Int32(1), SecurityGroupIds: groups}
		if subnet != "" {
			in.SubnetId = aws.String(subnet)
		}
		for _, kind := range []ec2types.ResourceType{ec2types.ResourceTypeInstance,
			ec2types.ResourceTypeVolume} {
			spec := ec2types.TagSpecification{ResourceType: kind}
			for key, value := range tags {
				spec.Tags = append(spec.Tags, ec2types.Tag{Key: aws.String(key),
					Value: aws.String(value)})
			}
			in.TagSpecifications = append(in.TagSpecifications, spec)
		}
		_, err := client.RunInstances(ctx, in)
		return err
	}
	for _, c := range []struct {
		subnet string
		groups []string
		tags   map[string]string
		want   string
	}{
		{"subnet-1", []string{"sg-1"}, map[string]string{"team": "a"}, "DryRunOperation"},
		{"subnet-1", []string{"sg-1"}, nil, "UnauthorizedOperation"},
		{"subnet-2", nil, map[string]string{"team": "a"}, "InvalidParameterCombination"},
		{"", nil, map[string]string{"team": "a"}, "VPCIdNotSpecified"},
	} {
		if got := code(launch(c.subnet, c.groups, c.tags)); got != c.want {
			t.Errorf("%+v: code = %q", c, got)
		}
	}
	groups, err := client.DescribeSecurityGroups(ctx, &ec2.DescribeSecurityGroupsInput{
		Filters: append(filter("vpc-id", "vpc-1"), filter("owner-id", DefaultID)...)})
	if err != nil || len(groups.SecurityGroups) != 1 {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
}

func TestTheSDKReadsInferenceProfilesAndConverses(t *testing.T) {
	Start(t, &Account{InferenceProfiles: []InferenceProfile{{ID: "us.anthropic.a",
		Name: "A"}, {ID: "us.anthropic.b", Name: "B"}, {ID: "us.other.c", Status: "LEGACY"}}})
	ctx := context.Background()
	client := bedrock.NewFromConfig(config("us-west-2"), func(o *bedrock.Options) {
		o.BaseEndpoint = endpoint()
	})
	ids := []string{}
	pages := bedrock.NewListInferenceProfilesPaginator(client, &bedrock.ListInferenceProfilesInput{
		TypeEquals: bedrocktypes.InferenceProfileTypeSystemDefined})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, profile := range page.InferenceProfileSummaries {
			ids = append(ids, aws.ToString(profile.InferenceProfileId))
		}
	}
	if len(ids) != 3 {
		t.Fatalf("ids = %v", ids)
	}
	profile, err := client.GetInferenceProfile(ctx, &bedrock.GetInferenceProfileInput{
		InferenceProfileIdentifier: aws.String("us.other.c")})
	if err != nil || profile.Status != "LEGACY" {
		t.Fatalf("profile = %+v, %v", profile, err)
	}
	_, err = client.GetInferenceProfile(ctx, &bedrock.GetInferenceProfileInput{
		InferenceProfileIdentifier: aws.String("us.none.x")})
	if code(err) != "ResourceNotFoundException" {
		t.Fatalf("err = %v", err)
	}
	answer, err := bedrockruntime.NewFromConfig(config("us-west-2"),
		func(o *bedrockruntime.Options) { o.BaseEndpoint = endpoint() }).Converse(ctx,
		&bedrockruntime.ConverseInput{ModelId: aws.String("us.anthropic.a"),
			Messages: []runtimetypes.Message{{Role: runtimetypes.ConversationRoleUser,
				Content: []runtimetypes.ContentBlock{&runtimetypes.ContentBlockMemberText{
					Value: "Reply with the word ready."}}}}})
	if err != nil || aws.ToInt32(answer.Usage.OutputTokens) != 3 {
		t.Fatalf("answer = %+v, %v", answer, err)
	}
}

func TestTheSDKListsRolesAndTheirTags(t *testing.T) {
	Start(t, &Account{Roles: []Role{{Name: "a"}, {Name: "b", Path: "/clanker/"},
		{Name: "c", Tags: map[string]string{"clanker_env": "prod", "x": "1", "y": "2"}}}})
	client := iam.NewFromConfig(config("us-east-1"), func(o *iam.Options) {
		o.BaseEndpoint = endpoint()
	})
	ctx := context.Background()
	names := []string{}
	pages := iam.NewListRolesPaginator(client, &iam.ListRolesInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, role := range page.Roles {
			names = append(names, aws.ToString(role.RoleName))
		}
	}
	tags := map[string]string{}
	tagPages := iam.NewListRoleTagsPaginator(client, &iam.ListRoleTagsInput{
		RoleName: aws.String("c")})
	for tagPages.HasMorePages() {
		page, err := tagPages.NextPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, tag := range page.Tags {
			tags[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
		}
	}
	if len(names) != 3 || len(tags) != 3 || tags["clanker_env"] != "prod" {
		t.Fatalf("names = %v, tags = %v", names, tags)
	}
}
