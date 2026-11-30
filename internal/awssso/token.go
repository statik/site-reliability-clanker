package awssso

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sso"
	ssotypes "github.com/aws/aws-sdk-go-v2/service/sso/types"
	"github.com/aws/aws-sdk-go-v2/service/ssooidc"
	oidctypes "github.com/aws/aws-sdk-go-v2/service/ssooidc/types"
)

// renewBefore is how long before its end a token is renewed.
const renewBefore = time.Minute

// Token is a sign-in of a person at IAM Identity Center. It lives in memory. No text form
// shows its values.
type Token struct {
	portal  Portal
	clients Clients
	client  registration

	mu      sync.Mutex
	access  string
	refresh string
	expires time.Time
}

// String names the token without its values.
func (t *Token) String() string { return "a sign-in at " + t.portal.StartURL }

// GoString names the token without its values.
func (t *Token) GoString() string { return t.String() }

// Portal is the portal of the sign-in.
func (t *Token) Portal() Portal { return t.portal }

// take keeps the token of an answer of CreateToken. The caller holds the lock, or the token
// is new.
func (t *Token) take(created *ssooidc.CreateTokenOutput) {
	t.access = aws.ToString(created.AccessToken)
	if refresh := aws.ToString(created.RefreshToken); refresh != "" {
		t.refresh = refresh
	}
	t.expires = t.clients.now().Add(time.Duration(created.ExpiresIn) * time.Second)
}

// bearer returns the access token, renewed with the refresh token when it ends soon.
func (t *Token) bearer(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.clients.now().Add(renewBefore).Before(t.expires) {
		return t.access, nil
	}
	if err := t.renew(ctx); err != nil {
		return "", err
	}
	return t.access, nil
}

// expire makes the next bearer renew the token: the portal refused it.
func (t *Token) expire() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.expires = time.Time{}
}

// renew gets a new access token with the refresh token. The caller holds the lock. Without
// a refresh token, or when IAM Identity Center refuses it, the sign-in has ended.
func (t *Token) renew(ctx context.Context) error {
	registrationEnded := !t.client.expires.IsZero() && !t.clients.now().Before(t.client.expires)
	if t.refresh == "" || registrationEnded {
		return ErrSignInEnded
	}
	created, err := t.clients.OIDC.CreateToken(ctx, &ssooidc.CreateTokenInput{
		ClientId: aws.String(t.client.id), ClientSecret: aws.String(t.client.secret),
		GrantType: aws.String("refresh_token"), RefreshToken: aws.String(t.refresh)})
	var refused *oidctypes.InvalidGrantException
	var expired *oidctypes.ExpiredTokenException
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &refused) || errors.As(err, &expired):
		return ErrSignInEnded
	case err != nil:
		return fmt.Errorf("%w: the refresh failed: %v", ErrSignInEnded, err)
	}
	t.take(created)
	return nil
}

// call runs one call of the portal with the access token. When the portal refuses the
// token, it renews the token once and calls again.
func (t *Token) call(ctx context.Context, do func(access string) error) error {
	for try := 0; ; try++ {
		access, err := t.bearer(ctx)
		if err != nil {
			return err
		}
		err = do(access)
		var refused *ssotypes.UnauthorizedException
		if !errors.As(err, &refused) {
			return err
		}
		if try > 0 {
			return fmt.Errorf("%w (%v)", ErrSignInEnded, err)
		}
		t.expire()
	}
}

// Account is an AWS account that the person can sign in to. The email address of the
// account is left out.
type Account struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Accounts lists the accounts that the person can sign in to.
func (t *Token) Accounts(ctx context.Context) ([]Account, error) {
	accounts := []Account{}
	var next *string
	for {
		var page *sso.ListAccountsOutput
		err := t.call(ctx, func(access string) error {
			var err error
			page, err = t.clients.Portal.ListAccounts(ctx, &sso.ListAccountsInput{
				AccessToken: aws.String(access), NextToken: next})
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("list the accounts of the sign-in: %w", err)
		}
		for _, account := range page.AccountList {
			accounts = append(accounts, Account{ID: aws.ToString(account.AccountId),
				Name: aws.ToString(account.AccountName)})
		}
		if next = page.NextToken; aws.ToString(next) == "" {
			return accounts, nil
		}
	}
}

// Roles lists the roles that the person can use in an account.
func (t *Token) Roles(ctx context.Context, account string) ([]string, error) {
	roles := []string{}
	var next *string
	for {
		var page *sso.ListAccountRolesOutput
		err := t.call(ctx, func(access string) error {
			var err error
			page, err = t.clients.Portal.ListAccountRoles(ctx, &sso.ListAccountRolesInput{
				AccessToken: aws.String(access), AccountId: aws.String(account), NextToken: next})
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("list the roles of the account %s: %w", account, err)
		}
		for _, role := range page.RoleList {
			roles = append(roles, aws.ToString(role.RoleName))
		}
		if next = page.NextToken; aws.ToString(next) == "" {
			return roles, nil
		}
	}
}

// credentials gets new credentials of a role.
func (t *Token) credentials(ctx context.Context, account, role string) (aws.Credentials,
	error) {
	var answer *sso.GetRoleCredentialsOutput
	err := t.call(ctx, func(access string) error {
		var err error
		answer, err = t.clients.Portal.GetRoleCredentials(ctx, &sso.GetRoleCredentialsInput{
			AccessToken: aws.String(access), AccountId: aws.String(account),
			RoleName: aws.String(role)})
		return err
	})
	if err != nil {
		return aws.Credentials{}, fmt.Errorf("get the credentials of the role %s in the "+
			"account %s: %w", role, account, err)
	}
	keys := answer.RoleCredentials
	if keys == nil || aws.ToString(keys.AccessKeyId) == "" {
		return aws.Credentials{}, fmt.Errorf("the portal gave no credentials for the role %s "+
			"in the account %s", role, account)
	}
	// The portal gives the end of the credentials in milliseconds since 1970.
	return aws.Credentials{AccessKeyID: aws.ToString(keys.AccessKeyId),
		SecretAccessKey: aws.ToString(keys.SecretAccessKey),
		SessionToken:    aws.ToString(keys.SessionToken), CanExpire: true,
		Expires: time.UnixMilli(keys.Expiration).UTC(), Source: "IAM Identity Center",
		AccountID: account}, nil
}
