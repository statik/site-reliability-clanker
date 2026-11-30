package awssso

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssooidc"
	"github.com/aws/aws-sdk-go-v2/service/ssooidc/types"
)

const (
	// clientName is the name of this program at IAM Identity Center. It names no person
	// and no machine.
	clientName = "clanker-setup"
	// accountScope lets the token list the accounts and roles of the person and get role
	// credentials. With a scope, IAM Identity Center also gives a refresh token.
	accountScope = "sso:account:access"
	// deviceGrant is the grant type of a device code (RFC 8628).
	deviceGrant = "urn:ietf:params:oauth:grant-type:device_code"
	// defaultInterval is the pause between two polls when the portal names none, and
	// slowDown what a slow_down answer adds to it (RFC 8628, section 3.5).
	defaultInterval = 5 * time.Second
	slowDown        = 5 * time.Second
)

// registration is this program as a client of IAM Identity Center.
type registration struct {
	id      string
	secret  string
	expires time.Time
}

// Authorization is a sign-in that waits until the person approves it on the portal. The
// person opens VerificationURIComplete, which carries UserCode, and checks that the page
// shows the same code.
type Authorization struct {
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	Expires                 time.Time

	portal   Portal
	clients  Clients
	client   registration
	device   string
	interval time.Duration
}

// String names the authorization without its code.
func (a *Authorization) String() string { return "a sign-in at " + a.portal.StartURL }

// GoString names the authorization without its code.
func (a *Authorization) GoString() string { return a.String() }

// Begin registers this program with IAM Identity Center and starts a device authorization
// for the portal.
func Begin(ctx context.Context, clients Clients, portal Portal) (*Authorization, error) {
	registered, err := clients.OIDC.RegisterClient(ctx, &ssooidc.RegisterClientInput{
		ClientName: aws.String(clientName), ClientType: aws.String("public"),
		Scopes: []string{accountScope}})
	if err != nil {
		return nil, fmt.Errorf("register with IAM Identity Center in %s: %w", portal.Region,
			err)
	}
	client := registration{id: aws.ToString(registered.ClientId),
		secret: aws.ToString(registered.ClientSecret)}
	if registered.ClientSecretExpiresAt > 0 {
		client.expires = time.Unix(registered.ClientSecretExpiresAt, 0)
	}
	started, err := clients.OIDC.StartDeviceAuthorization(ctx,
		&ssooidc.StartDeviceAuthorizationInput{ClientId: aws.String(client.id),
			ClientSecret: aws.String(client.secret), StartUrl: aws.String(portal.StartURL)})
	if err != nil {
		return nil, fmt.Errorf("start the sign-in at %s: %w. Check the start URL and the "+
			"region of the portal", portal.StartURL, err)
	}
	interval := time.Duration(started.Interval) * time.Second
	if interval <= 0 {
		interval = defaultInterval
	}
	return &Authorization{UserCode: aws.ToString(started.UserCode),
		VerificationURI:         aws.ToString(started.VerificationUri),
		VerificationURIComplete: aws.ToString(started.VerificationUriComplete),
		Expires:                 clients.now().Add(time.Duration(started.ExpiresIn) * time.Second),
		portal:                  portal, clients: clients, client: client,
		device: aws.ToString(started.DeviceCode), interval: interval}, nil
}

// Wait asks IAM Identity Center for the token until the person approves the sign-in, denies
// it, or the code expires.
func (a *Authorization) Wait(ctx context.Context) (*Token, error) {
	interval := a.interval
	for {
		if !a.clients.now().Before(a.Expires) {
			return nil, ErrCodeExpired
		}
		token, err := a.poll(ctx)
		var pending *types.AuthorizationPendingException
		var slow *types.SlowDownException
		switch {
		case err == nil:
			return token, nil
		case errors.As(err, &slow):
			interval += slowDown
		case !errors.As(err, &pending):
			return nil, err
		}
		if err := a.clients.sleep(ctx, interval); err != nil {
			return nil, err
		}
	}
}

// poll asks once for the token.
func (a *Authorization) poll(ctx context.Context) (*Token, error) {
	created, err := a.clients.OIDC.CreateToken(ctx, &ssooidc.CreateTokenInput{
		ClientId: aws.String(a.client.id), ClientSecret: aws.String(a.client.secret),
		GrantType: aws.String(deviceGrant), DeviceCode: aws.String(a.device)})
	var denied *types.AccessDeniedException
	var expired *types.ExpiredTokenException
	switch {
	case errors.As(err, &denied):
		return nil, ErrDenied
	case errors.As(err, &expired):
		return nil, ErrCodeExpired
	case err != nil:
		return nil, fmt.Errorf("ask IAM Identity Center for the token: %w", err)
	}
	token := &Token{portal: a.portal, clients: a.clients, client: a.client}
	token.take(created)
	return token, nil
}
