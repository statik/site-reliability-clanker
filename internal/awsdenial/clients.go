package awsdenial

import (
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/ec2rolecreds"
	"github.com/aws/aws-sdk-go-v2/service/iamtoolbox"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// NewToolbox returns a client of the IAM toolbox in a region with the credentials of the
// role of this instance, as the core has them.
func NewToolbox(region string) ToolboxAPI {
	return iamtoolbox.New(iamtoolbox.Options{Region: region,
		Credentials: aws.NewCredentialsCache(ec2rolecreds.New())})
}

// NewSTS returns a client of STS in a region with the credentials of the role of this
// instance.
func NewSTS(region string) STSAPI {
	return sts.New(sts.Options{Region: region,
		Credentials: aws.NewCredentialsCache(ec2rolecreds.New())})
}
