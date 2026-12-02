package setup

import (
	"context"
	"errors"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ebs"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/iam"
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

// apiCode returns the error code of an answer of AWS, or "".
func apiCode(err error) string {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		return apiErr.ErrorCode()
	}
	return ""
}
