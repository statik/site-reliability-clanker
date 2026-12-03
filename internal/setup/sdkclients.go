package setup

import (
	"context"
	"errors"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	"github.com/aws/aws-sdk-go-v2/service/bedrock"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	logs "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ebs"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	elb "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/organizations"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	tagging "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/servicequotas"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/smithy-go"
)

// serviceEndpoint returns the endpoint that the environment gives a service of the AWS SDK,
// by the ID of the service as the AWS SDKs name its variable: AWS_ENDPOINT_URL_<ID>, with
// the spaces of the ID as underscores, or AWS_ENDPOINT_URL. Nil keeps the endpoint of AWS.
func serviceEndpoint(serviceID string) *string {
	name := strings.ToUpper(strings.ReplaceAll(serviceID, " ", "_"))
	if endpoint := endpointOf(name); endpoint != "" {
		return aws.String(endpoint)
	}
	return nil
}

// newEC2 returns a client of EC2 with a configuration of the session.
func newEC2(cfg aws.Config) *ec2.Client {
	return ec2.NewFromConfig(cfg, func(o *ec2.Options) {
		if endpoint := serviceEndpoint(ec2.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newEBS returns a client of the EBS direct APIs with a configuration of the session.
func newEBS(cfg aws.Config) *ebs.Client {
	return ebs.NewFromConfig(cfg, func(o *ebs.Options) {
		if endpoint := serviceEndpoint(ebs.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newECS returns a client of ECS with a configuration of the session.
func newECS(cfg aws.Config) *ecs.Client {
	return ecs.NewFromConfig(cfg, func(o *ecs.Options) {
		if endpoint := serviceEndpoint(ecs.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newIAM returns a client of IAM with a configuration of the session.
func newIAM(cfg aws.Config) *iam.Client {
	return iam.NewFromConfig(cfg, func(o *iam.Options) {
		if endpoint := serviceEndpoint(iam.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newRoute53 returns a client of Route 53 with a configuration of the session.
func newRoute53(cfg aws.Config) *route53.Client {
	return route53.NewFromConfig(cfg, func(o *route53.Options) {
		if endpoint := serviceEndpoint(route53.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newS3 returns a client of S3 with a configuration of the session. At an endpoint of the
// environment it names the bucket in the path, as a stand-in on this machine needs.
func newS3(cfg aws.Config) *s3.Client {
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		if endpoint := serviceEndpoint(s3.ServiceID); endpoint != nil {
			o.BaseEndpoint, o.UsePathStyle = endpoint, true
		}
	})
}

// newSSM returns a client of Systems Manager with a configuration of the session.
func newSSM(cfg aws.Config) *ssm.Client {
	return ssm.NewFromConfig(cfg, func(o *ssm.Options) {
		if endpoint := serviceEndpoint(ssm.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newServiceQuotas returns a client of Service Quotas with a configuration of the session.
func newServiceQuotas(cfg aws.Config) *servicequotas.Client {
	return servicequotas.NewFromConfig(cfg, func(o *servicequotas.Options) {
		if endpoint := serviceEndpoint(servicequotas.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newELB returns a client of Elastic Load Balancing with a configuration of the session.
func newELB(cfg aws.Config) *elb.Client {
	return elb.NewFromConfig(cfg, func(o *elb.Options) {
		if endpoint := serviceEndpoint(elb.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newEKS returns a client of EKS with a configuration of the session.
func newEKS(cfg aws.Config) *eks.Client {
	return eks.NewFromConfig(cfg, func(o *eks.Options) {
		if endpoint := serviceEndpoint(eks.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newCloudWatch returns a client of CloudWatch with a configuration of the session.
func newCloudWatch(cfg aws.Config) *cloudwatch.Client {
	return cloudwatch.NewFromConfig(cfg, func(o *cloudwatch.Options) {
		if endpoint := serviceEndpoint(cloudwatch.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newBedrock returns a client of Amazon Bedrock with a configuration of the session.
func newBedrock(cfg aws.Config) *bedrock.Client {
	return bedrock.NewFromConfig(cfg, func(o *bedrock.Options) {
		if endpoint := serviceEndpoint(bedrock.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newBedrockRuntime returns a client of the runtime of Amazon Bedrock with a configuration
// of the session.
func newBedrockRuntime(cfg aws.Config) *bedrockruntime.Client {
	return bedrockruntime.NewFromConfig(cfg, func(o *bedrockruntime.Options) {
		if endpoint := serviceEndpoint(bedrockruntime.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newAutoScaling returns a client of EC2 Auto Scaling with a configuration of the session.
func newAutoScaling(cfg aws.Config) *autoscaling.Client {
	return autoscaling.NewFromConfig(cfg, func(o *autoscaling.Options) {
		if endpoint := serviceEndpoint(autoscaling.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newECR returns a client of ECR with a configuration of the session.
func newECR(cfg aws.Config) *ecr.Client {
	return ecr.NewFromConfig(cfg, func(o *ecr.Options) {
		if endpoint := serviceEndpoint(ecr.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newLogs returns a client of CloudWatch Logs with a configuration of the session.
func newLogs(cfg aws.Config) *logs.Client {
	return logs.NewFromConfig(cfg, func(o *logs.Options) {
		if endpoint := serviceEndpoint(logs.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newRDS returns a client of RDS with a configuration of the session.
func newRDS(cfg aws.Config) *rds.Client {
	return rds.NewFromConfig(cfg, func(o *rds.Options) {
		if endpoint := serviceEndpoint(rds.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newKMS returns a client of KMS with a configuration of the session.
func newKMS(cfg aws.Config) *kms.Client {
	return kms.NewFromConfig(cfg, func(o *kms.Options) {
		if endpoint := serviceEndpoint(kms.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newOrganizations returns a client of AWS Organizations with a configuration of the session.
// The SDK sends its calls to the endpoint of the partition, us-east-1 for AWS, from any
// region.
func newOrganizations(cfg aws.Config) *organizations.Client {
	return organizations.NewFromConfig(cfg, func(o *organizations.Options) {
		if endpoint := serviceEndpoint(organizations.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// newTagging returns a client of the Resource Groups Tagging API with a configuration of the
// session.
func newTagging(cfg aws.Config) *tagging.Client {
	return tagging.NewFromConfig(cfg, func(o *tagging.Options) {
		if endpoint := serviceEndpoint(tagging.ServiceID); endpoint != nil {
			o.BaseEndpoint = endpoint
		}
	})
}

// sdkClient returns a client of the AWS SDK with the sign-in of the session in a region, or
// in the region of the session when region is "". build is one of the new functions of this
// file.
func sdkClient[C any](ctx context.Context, a AWS, region string,
	build func(aws.Config) C) (C, error) {
	if region == "" {
		region = a.Region
	}
	cfg, err := a.config(ctx, region)
	if err != nil {
		var none C
		return none, a.sdkFailure(err)
	}
	return build(cfg), nil
}

// sdkFailure marks the error of a call of the AWS SDK as the end of the sign-in when AWS
// refused the credentials or the SDK could not get them, so that a step of the installer
// waits for a new sign-in and runs again. For a profile it drops the loaded configuration,
// so that the next call loads the profile again.
func (a AWS) sdkFailure(err error) error {
	if err == nil {
		return nil
	}
	err = signInFailure(err)
	if errors.Is(err, ErrNeedsLogin) && !a.usesKeys() && a.SDK != nil {
		a.SDK.forget(a.Profile)
	}
	return err
}

// apiCode returns the code of the error of AWS in a failed call, such as
// InvalidSubnetID.NotFound, or "".
func apiCode(err error) string {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		return apiErr.ErrorCode()
	}
	return ""
}

// httpStatus returns the HTTP status of the answer of AWS to a failed call, or 0 without
// an answer. An answer to HEAD has no body, so its status is all that it says.
func httpStatus(err error) int {
	var response *awshttp.ResponseError
	if errors.As(err, &response) {
		return response.HTTPStatusCode()
	}
	return 0
}

// bucketRegion returns the region that S3 names in its answer to a call in another region
// than the one of the bucket, or "". The AWS command line follows that answer; the SDK
// does not.
func bucketRegion(err error) string {
	var response *awshttp.ResponseError
	if errors.As(err, &response) && response.Response != nil &&
		response.HTTPStatusCode() == 301 {
		return response.Response.Header.Get("X-Amz-Bucket-Region")
	}
	return ""
}
