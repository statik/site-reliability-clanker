package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/processcreds"
	"github.com/aws/aws-sdk-go-v2/service/iamtoolbox"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	"github.com/statik/site-reliability-clanker/internal/awsdenial"
	"github.com/statik/site-reliability-clanker/internal/awssso"
)

// STSAPI is the part of STS that the wizard and the installer call.
type STSAPI interface {
	GetCallerIdentity(ctx context.Context, params *sts.GetCallerIdentityInput,
		optFns ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error)
	DecodeAuthorizationMessage(ctx context.Context, params *sts.DecodeAuthorizationMessageInput,
		optFns ...func(*sts.Options)) (*sts.DecodeAuthorizationMessageOutput, error)
}

// Clients makes the configuration of a profile and the clients of the AWS SDK. Tests
// replace it, so that no test reads the AWS configuration of the machine or reaches AWS.
type Clients interface {
	// Profile loads the configuration of a profile of the AWS configuration in a region.
	Profile(ctx context.Context, profile, region string) (aws.Config, error)
	// STS returns a client of STS with a configuration.
	STS(cfg aws.Config) STSAPI
	// Toolbox returns a client of the IAM toolbox with a configuration, which reads why AWS
	// denied a call.
	Toolbox(cfg aws.Config) awsdenial.ToolboxAPI
}

// processTimeout is how long the credential process of a profile may run.
const processTimeout = 5 * time.Minute

// RealClients are the clients of the AWS SDK. As for the AWS SDKs, AWS_ENDPOINT_URL_<SERVICE>
// replaces the endpoint of a service, for a sign-in with keys too.
type RealClients struct{}

// Profile loads a profile with the configuration files of the machine. A profile that is
// named here wins over keys in the environment, as --profile does for the AWS command line.
func (RealClients) Profile(ctx context.Context, profile, region string) (aws.Config, error) {
	// The SDK finds its default files when the program starts; these follow HOME,
	// AWS_CONFIG_FILE and AWS_SHARED_CREDENTIALS_FILE now, as the list of the profiles does.
	configPath, err := awssso.ConfigPath()
	if err != nil {
		return aws.Config{}, err
	}
	credentialsPath, err := awssso.CredentialsPath()
	if err != nil {
		return aws.Config{}, err
	}
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region),
		config.WithSharedConfigProfile(profile),
		config.WithSharedConfigFiles([]string{configPath}),
		config.WithSharedCredentialsFiles([]string{credentialsPath}),
		// The tool of a credential process, such as Granted, can wait for a sign-in in the
		// browser; the SDK would stop it after one minute.
		config.WithProcessCredentialOptions(func(o *processcreds.Options) {
			o.Timeout = processTimeout
		}))
	if err != nil {
		return aws.Config{}, fmt.Errorf("load the AWS profile %s: %w", profile, err)
	}
	return cfg, nil
}

// STS returns a client of STS.
func (RealClients) STS(cfg aws.Config) STSAPI {
	return sts.NewFromConfig(cfg, func(o *sts.Options) {
		if endpoint := endpointOf("STS"); endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
	})
}

// Toolbox returns a client of the IAM toolbox.
func (RealClients) Toolbox(cfg aws.Config) awsdenial.ToolboxAPI {
	return iamtoolbox.NewFromConfig(cfg, func(o *iamtoolbox.Options) {
		if endpoint := endpointOf("IAM_TOOLBOX"); endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
	})
}

// endpointOf returns the endpoint that the environment gives a service:
// AWS_ENDPOINT_URL_<SERVICE>, or AWS_ENDPOINT_URL for every service, or "".
func endpointOf(service string) string {
	if endpoint := os.Getenv("AWS_ENDPOINT_URL_" + service); endpoint != "" {
		return endpoint
	}
	return os.Getenv("AWS_ENDPOINT_URL")
}

// SDK holds the clients of the AWS SDK of a wizard or an installer, and the configuration
// of each profile that it loaded, so that the credential process of a profile, such as the
// one of Granted, does not start again for each call.
type SDK struct {
	clients Clients
	mu      sync.Mutex
	loaded  map[string]aws.Config
}

// NewSDK returns the SDK of the clients. Nil means the real clients.
func NewSDK(clients Clients) *SDK {
	if clients == nil {
		clients = RealClients{}
	}
	return &SDK{clients: clients, loaded: map[string]aws.Config{}}
}

// config returns the configuration of the AWS SDK for the sign-in of the session in a
// region. A sign-in with keys gives its keys to the SDK as they are, so that each renewal
// reaches the redactor and Invalidate works.
func (a AWS) config(ctx context.Context, region string) (aws.Config, error) {
	if a.SDK == nil {
		return aws.Config{}, errors.New("the session has no clients of the AWS SDK")
	}
	if err := a.checkSignIn(); err != nil {
		return aws.Config{}, err
	}
	if region == "" {
		region = startRegion
	}
	if a.usesKeys() {
		return aws.Config{Region: region, Credentials: a.Keys}, nil
	}
	return a.SDK.profile(ctx, a.Profile, region)
}

// SDKConfig returns the configuration of the AWS SDK for the sign-in of the session in its
// region, for a caller outside this package such as the token of an EKS cluster.
func (a AWS) SDKConfig(ctx context.Context) (aws.Config, error) {
	return a.config(ctx, a.Region)
}

// profile returns the configuration of a profile, loaded once for each region.
func (s *SDK) profile(ctx context.Context, profile, region string) (aws.Config, error) {
	key := profile + "\x00" + region
	s.mu.Lock()
	defer s.mu.Unlock()
	if cfg, found := s.loaded[key]; found {
		return cfg, nil
	}
	cfg, err := s.clients.Profile(ctx, profile, region)
	if err != nil {
		return aws.Config{}, err
	}
	s.loaded[key] = cfg
	return cfg, nil
}

// forget drops the configuration of a profile whose credentials AWS refused, so that the
// next call loads the profile again: after a new sign-in with the tool of the profile.
func (s *SDK) forget(profile string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.loaded {
		if strings.HasPrefix(key, profile+"\x00") {
			delete(s.loaded, key)
		}
	}
}

// signInFailure marks the error of a call as the end of the sign-in when AWS refused the
// credentials or the SDK could not get them: the person must sign in again.
func signInFailure(err error) error {
	if errors.Is(err, ErrNeedsLogin) {
		return err
	}
	if errors.Is(err, awssso.ErrSignInEnded) {
		return fmt.Errorf("%w: %v", ErrNeedsLogin, err)
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "ExpiredToken", "ExpiredTokenException", "InvalidClientTokenId",
			"UnrecognizedClientException":
			return fmt.Errorf("%w: %v", ErrNeedsLogin, err)
		}
		return err
	}
	if strings.Contains(err.Error(), "credentials") || strings.Contains(err.Error(), "SSO") {
		return fmt.Errorf("%w: %v", ErrNeedsLogin, err)
	}
	return err
}
