package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iamtoolbox"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/statik/site-reliability-clanker/internal/agent"
	"github.com/statik/site-reliability-clanker/internal/awsdenial"
	"github.com/statik/site-reliability-clanker/internal/awsparams"
	"github.com/statik/site-reliability-clanker/internal/awsrunner"
	"github.com/statik/site-reliability-clanker/internal/awstarget"
	"github.com/statik/site-reliability-clanker/internal/dispatch"
	"github.com/statik/site-reliability-clanker/internal/permtable"
)

// The settings of the checks in scripts/verify that run the core against a stand-in for AWS
// on this machine: fakeaws (aws-core-check.sh) or AWS Emulator (aws-emulator-check.sh). The
// core uses them only when it starts with the flag --fake-aws, and only addresses on the
// loopback interface. Parameter Store cannot give them.
const (
	// testEndpointEnv sends every call of the core to Parameter Store, STS, ECS, Bedrock,
	// the IAM toolbox, IAM and CloudTrail to the stand-in at this address, http or https.
	testEndpointEnv = "CLANKER_TEST_AWS_ENDPOINT"
	// testCAEnv names a PEM file with the certificate of a stand-in that serves https. The
	// core then trusts only that certificate.
	testCAEnv = "CLANKER_TEST_AWS_CA_BUNDLE"
	// testSettingPrefix starts the name of each setting of the checks.
	testSettingPrefix = "CLANKER_TEST_"
)

// testServices are the services that a setting CLANKER_TEST_AWS_ENDPOINT_<SERVICE> sends to
// another stand-in than the one of testEndpointEnv, for example ECS to the stand-in that runs
// the runner tasks with Docker.
var testServices = []string{"SSM", "STS", "ECS", "BEDROCK", "IAM_TOOLBOX", "IAM",
	"CLOUDTRAIL"}

// awsAPIs make the clients of the AWS services that the core calls.
type awsAPIs struct {
	parameters func(region string) awsparams.Store
	// writer writes the inputs of the host packs into the parameters of their hosts.
	writer   func(region string) awsparams.Writer
	sts      func(region string) awstarget.STS
	ecs      func(region string) awsrunner.ECS
	metadata func() awsrunner.Metadata
	userData func() instanceUserData
	bedrock  func(region string) agent.ConverseAPI
	// toolbox and decode read the reasons of the access denials of a failed job.
	toolbox func(region string) awsdenial.ToolboxAPI
	decode  func(region string) awsdenial.STSAPI
	// iam rehearses the calls of the apply of a plan with the IAM simulator.
	iam func(region string) permtable.IAM
	// cloudtrail reads the calls of an apply from the event history of CloudTrail.
	cloudtrail func(region string) permtable.TrailAPI
}

// realAWS are the clients of AWS, with the credentials of the role of the instance.
var realAWS = awsAPIs{parameters: awsparams.NewStore, writer: awsparams.NewWriter,
	sts: awstarget.NewSTS,
	ecs: awsrunner.NewECS, metadata: awsrunner.NewMetadata, userData: newUserData,
	bedrock: agent.NewBedrockRuntime,
	toolbox: awsdenial.NewToolbox, decode: awsdenial.NewSTS, iam: newIAM,
	cloudtrail: newCloudTrail}

// chooseAWSAPIs returns the clients of AWS, or with --fake-aws the clients of the
// stand-ins that the settings of the checks name. A setting of the checks without the flag,
// or the flag without CLANKER_TEST_AWS_ENDPOINT, stops the start, so that a setting of a
// check cannot reach a real account.
func chooseAWSAPIs(fakeAWS bool, getenv func(string) string) (awsAPIs, error) {
	set := testSettingsSet(getenv)
	switch {
	case !fakeAWS && set == "":
		return realAWS, nil
	case !fakeAWS:
		return awsAPIs{}, fmt.Errorf("%s is set, and it is for the checks only: unset it. A "+
			"check that uses a stand-in for AWS also starts the core with --fake-aws", set)
	case getenv(testEndpointEnv) == "":
		return awsAPIs{}, fmt.Errorf("--fake-aws is for the checks only and needs %s, the "+
			"address of the stand-in for AWS on this machine", testEndpointEnv)
	}
	endpoints := map[string]string{}
	for _, service := range testServices {
		name := testEndpointEnv + "_" + service
		endpoint := getenv(name)
		if endpoint == "" {
			name, endpoint = testEndpointEnv, getenv(testEndpointEnv)
		}
		if err := checkLoopback(endpoint); err != nil {
			return awsAPIs{}, fmt.Errorf("%s: %w", name, err)
		}
		endpoints[service] = endpoint
	}
	client, err := testHTTPClient(getenv(testCAEnv))
	if err != nil {
		return awsAPIs{}, fmt.Errorf("%s: %w", testCAEnv, err)
	}
	return fakeAWSAPIs(endpoints, testKeys(getenv), client), nil
}

// testSettingsSet returns the name of a setting of the checks that is set, or "".
func testSettingsSet(getenv func(string) string) string {
	names := []string{testEndpointEnv, testCAEnv}
	for _, service := range testServices {
		names = append(names, testEndpointEnv+"_"+service)
	}
	for _, name := range names {
		if getenv(name) != "" {
			return name
		}
	}
	return ""
}

// checkLoopback refuses an address that is not http or https on the loopback interface.
func checkLoopback(endpoint string) error {
	address, err := url.Parse(endpoint)
	if err != nil || (address.Scheme != "http" && address.Scheme != "https") {
		return fmt.Errorf("%q is not an http or https URL", endpoint)
	}
	host := address.Hostname()
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("%q is not on the loopback interface: the stand-in for AWS runs "+
			"on this machine", endpoint)
	}
	return nil
}

// testHTTPClient returns the HTTP client of the calls to the stand-ins. With a CA file, it
// trusts only the certificates of that file.
func testHTTPClient(caFile string) (aws.HTTPClient, error) {
	client := awshttp.NewBuildableClient()
	if caFile == "" {
		return client, nil
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%s holds no PEM certificate", caFile)
	}
	return client.WithTransportOptions(func(transport *http.Transport) {
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}), nil
}

// testKeys returns the keys that sign the calls to the stand-ins: the keys in the
// environment of the core, such as a session of the role of the core in AWS Emulator, or
// fixed keys, which fakeaws takes.
func testKeys(getenv func(string) string) aws.CredentialsProvider {
	if id := getenv("AWS_ACCESS_KEY_ID"); id != "" {
		return credentials.NewStaticCredentialsProvider(id, getenv("AWS_SECRET_ACCESS_KEY"),
			getenv("AWS_SESSION_TOKEN"))
	}
	return credentials.NewStaticCredentialsProvider("fake-aws", "fake-aws", "")
}

// fakeAWSAPIs returns clients that send the calls of each service to its stand-in. The
// metadata service of an instance has no stand-in: the check sets CLANKER_CORE_URL, so the
// core does not ask it.
func fakeAWSAPIs(endpoints map[string]string, keys aws.CredentialsProvider,
	client aws.HTTPClient) awsAPIs {
	return awsAPIs{
		parameters: func(region string) awsparams.Store {
			return ssm.New(ssm.Options{Region: region, BaseEndpoint: aws.String(endpoints["SSM"]),
				Credentials: keys, HTTPClient: client})
		},
		writer: func(region string) awsparams.Writer {
			return ssm.New(ssm.Options{Region: region, BaseEndpoint: aws.String(endpoints["SSM"]),
				Credentials: keys, HTTPClient: client})
		},
		sts: func(region string) awstarget.STS {
			return sts.New(sts.Options{Region: region, BaseEndpoint: aws.String(endpoints["STS"]),
				Credentials: keys, HTTPClient: client})
		},
		ecs: func(region string) awsrunner.ECS {
			return ecs.New(ecs.Options{Region: region, BaseEndpoint: aws.String(endpoints["ECS"]),
				Credentials: keys, HTTPClient: client})
		},
		metadata: func() awsrunner.Metadata { return noMetadata{} },
		bedrock: func(region string) agent.ConverseAPI {
			return bedrockruntime.New(bedrockruntime.Options{Region: region,
				BaseEndpoint: aws.String(endpoints["BEDROCK"]), Credentials: keys,
				HTTPClient: client})
		},
		toolbox: func(region string) awsdenial.ToolboxAPI {
			return iamtoolbox.New(iamtoolbox.Options{Region: region,
				BaseEndpoint: aws.String(endpoints["IAM_TOOLBOX"]), Credentials: keys,
				HTTPClient: client})
		},
		decode: func(region string) awsdenial.STSAPI {
			return sts.New(sts.Options{Region: region, BaseEndpoint: aws.String(endpoints["STS"]),
				Credentials: keys, HTTPClient: client})
		},
		iam: func(region string) permtable.IAM {
			return iam.New(iam.Options{Region: region, BaseEndpoint: aws.String(endpoints["IAM"]),
				Credentials: keys, HTTPClient: client})
		},
		cloudtrail: func(region string) permtable.TrailAPI {
			return cloudtrail.New(cloudtrail.Options{Region: region,
				BaseEndpoint: aws.String(endpoints["CLOUDTRAIL"]), Credentials: keys,
				HTTPClient: client})
		},
	}
}

// noMetadata is the metadata service of a machine that is not an instance.
type noMetadata struct{}

func (noMetadata) GetMetadata(context.Context, *imds.GetMetadataInput,
	...func(*imds.Options)) (*imds.GetMetadataOutput, error) {
	return nil, errors.New("the stand-in for AWS has no metadata service: set " +
		dispatch.CoreURLEnv)
}
