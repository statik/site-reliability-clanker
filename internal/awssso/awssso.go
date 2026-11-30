// Package awssso signs a person in to AWS through IAM Identity Center with a device code,
// as `aws sso login --use-device-code` does, but with the AWS SDK and without the AWS command
// line or a profile. The person approves the sign-in on the access portal of the
// organization in a browser; the program then lists the accounts and roles of the person
// and gets the credentials of one role.
//
// The token of the sign-in and the credentials stay in memory. No text form of a Token or
// a Role shows them, and the cache of the AWS command line gets the token only when the
// person asks for it (Token.Save).
package awssso

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sso"
	"github.com/aws/aws-sdk-go-v2/service/ssooidc"
)

// OIDCAPI is the part of the OIDC API of IAM Identity Center that a sign-in uses.
type OIDCAPI interface {
	RegisterClient(ctx context.Context, params *ssooidc.RegisterClientInput,
		optFns ...func(*ssooidc.Options)) (*ssooidc.RegisterClientOutput, error)
	StartDeviceAuthorization(ctx context.Context, params *ssooidc.StartDeviceAuthorizationInput,
		optFns ...func(*ssooidc.Options)) (*ssooidc.StartDeviceAuthorizationOutput, error)
	CreateToken(ctx context.Context, params *ssooidc.CreateTokenInput,
		optFns ...func(*ssooidc.Options)) (*ssooidc.CreateTokenOutput, error)
}

// PortalAPI is the part of the API of the AWS access portal that a sign-in uses.
type PortalAPI interface {
	ListAccounts(ctx context.Context, params *sso.ListAccountsInput,
		optFns ...func(*sso.Options)) (*sso.ListAccountsOutput, error)
	ListAccountRoles(ctx context.Context, params *sso.ListAccountRolesInput,
		optFns ...func(*sso.Options)) (*sso.ListAccountRolesOutput, error)
	GetRoleCredentials(ctx context.Context, params *sso.GetRoleCredentialsInput,
		optFns ...func(*sso.Options)) (*sso.GetRoleCredentialsOutput, error)
}

// Clients reach IAM Identity Center in the region of a portal. Now and Sleep are the
// clock of the sign-in; nil means the real clock. Tests replace all four.
type Clients struct {
	OIDC   OIDCAPI
	Portal PortalAPI
	Now    func() time.Time
	Sleep  func(ctx context.Context, pause time.Duration) error
}

// NewClients returns the clients of IAM Identity Center in a region. They sign no request
// and read no profile: the device code and the token are their only credentials. As for the
// AWS SDKs, AWS_ENDPOINT_URL_SSO_OIDC and AWS_ENDPOINT_URL_SSO replace their endpoints.
func NewClients(region string) Clients {
	oidc := ssooidc.New(ssooidc.Options{Region: region}, func(o *ssooidc.Options) {
		if endpoint := os.Getenv("AWS_ENDPOINT_URL_SSO_OIDC"); endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
	})
	portal := sso.New(sso.Options{Region: region}, func(o *sso.Options) {
		if endpoint := os.Getenv("AWS_ENDPOINT_URL_SSO"); endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
	})
	return Clients{OIDC: oidc, Portal: portal}
}

func (c Clients) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c Clients) sleep(ctx context.Context, pause time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, pause)
	}
	timer := time.NewTimer(pause)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Portal is an AWS access portal: its start URL and the region of its IAM Identity Center.
// Session is the name of the [sso-session] section of the AWS configuration that names it,
// or "".
type Portal struct {
	StartURL string `json:"start_url"`
	Region   string `json:"region"`
	Session  string `json:"session,omitempty"`
}

var (
	// ErrDenied means that the person denied the sign-in in the browser.
	ErrDenied = errors.New("the sign-in was denied in the browser")
	// ErrCodeExpired means that the code expired before the person approved the sign-in.
	ErrCodeExpired = errors.New("the code expired before the sign-in was approved: " +
		"sign in again for a new code")
	// ErrSignInEnded means that the sign-in has ended and cannot be renewed without the
	// person: the portal must approve a new one.
	ErrSignInEnded = errors.New("the IAM Identity Center sign-in has ended: sign in again")
)
