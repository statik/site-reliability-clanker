package setup

import (
	"context"
	"errors"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ebs"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/smithy-go"
)

// newEC2 returns a client of EC2. AWS_ENDPOINT_URL_EC2 or AWS_ENDPOINT_URL replaces its
// endpoint, as for the AWS SDKs.
func newEC2(cfg aws.Config) *ec2.Client {
	return ec2.NewFromConfig(cfg, func(o *ec2.Options) {
		if endpoint := endpointOf("EC2"); endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
	})
}

// newEBS returns a client of the EBS direct APIs. AWS_ENDPOINT_URL_EBS or AWS_ENDPOINT_URL
// replaces its endpoint.
func newEBS(cfg aws.Config) *ebs.Client {
	return ebs.NewFromConfig(cfg, func(o *ebs.Options) {
		if endpoint := endpointOf("EBS"); endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
	})
}

// sdkClient returns a client of the AWS SDK with the sign-in of the session in a region. ""
// means the region of the session.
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

// sdkFailure marks the error of a call of the SDK as the end of the sign-in when AWS
// refused the credentials or the SDK could not get them, so that the step waits for a new
// sign-in and runs again. It drops the configuration of the profile then.
func (a AWS) sdkFailure(err error) error {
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
