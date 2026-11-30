package awssso

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sso"
	ssotypes "github.com/aws/aws-sdk-go-v2/service/sso/types"
	"github.com/aws/aws-sdk-go-v2/service/ssooidc"
	oidctypes "github.com/aws/aws-sdk-go-v2/service/ssooidc/types"
)

// The values of the fake portal. No text form of a sign-in may show the secret ones.
const (
	fakeStartURL     = "https://example.awsapps.com/start"
	fakeClientSecret = "fake-client-secret-0000"
	fakeDeviceCode   = "fake-device-code-0000"
	fakeRefresh      = "fake-refresh-token-0000"
)

var fakeStart = time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

// fakeIdentityCenter stands in for the OIDC API and the portal API of IAM Identity Center.
// polls holds the answers of CreateToken for a device code in order; after the last one it
// gives a token. The portal accepts only the last access token that it gave.
type fakeIdentityCenter struct {
	now      time.Time
	sleeps   []time.Duration
	register *ssooidc.RegisterClientInput
	started  *ssooidc.StartDeviceAuthorizationInput
	polls    []error
	issued   int
	refresh  string
	// refuseRefresh makes the refresh grant fail.
	refuseRefresh bool
	refreshes     int
	// accounts are the pages of ListAccounts, roles those of ListAccountRoles.
	accounts [][]ssotypes.AccountInfo
	roles    [][]ssotypes.RoleInfo
	// lifetime is how long the role credentials last; credentials counts them.
	lifetime    time.Duration
	credentials int
	// revoked makes the portal refuse every token, as after the end of the session.
	revoked bool
}

func newFakeIdentityCenter() *fakeIdentityCenter {
	return &fakeIdentityCenter{now: fakeStart, refresh: fakeRefresh, lifetime: time.Hour}
}

func (f *fakeIdentityCenter) clients() Clients {
	return Clients{OIDC: f, Portal: f, Now: func() time.Time { return f.now },
		Sleep: func(_ context.Context, pause time.Duration) error {
			f.sleeps = append(f.sleeps, pause)
			f.now = f.now.Add(pause)
			return nil
		}}
}

func (f *fakeIdentityCenter) RegisterClient(_ context.Context, in *ssooidc.RegisterClientInput,
	_ ...func(*ssooidc.Options)) (*ssooidc.RegisterClientOutput, error) {
	f.register = in
	return &ssooidc.RegisterClientOutput{ClientId: aws.String("fake-client"),
		ClientSecret:          aws.String(fakeClientSecret),
		ClientSecretExpiresAt: fakeStart.Add(90 * 24 * time.Hour).Unix()}, nil
}

func (f *fakeIdentityCenter) StartDeviceAuthorization(_ context.Context,
	in *ssooidc.StartDeviceAuthorizationInput, _ ...func(*ssooidc.Options)) (
	*ssooidc.StartDeviceAuthorizationOutput, error) {
	f.started = in
	return &ssooidc.StartDeviceAuthorizationOutput{DeviceCode: aws.String(fakeDeviceCode),
		UserCode: aws.String("ABCD-EFGH"), ExpiresIn: 600, Interval: 5,
		VerificationUri: aws.String("https://example.awsapps.com/start/#/device"),
		VerificationUriComplete: aws.String(
			"https://example.awsapps.com/start/#/device?user_code=ABCD-EFGH")}, nil
}

func (f *fakeIdentityCenter) CreateToken(_ context.Context, in *ssooidc.CreateTokenInput,
	_ ...func(*ssooidc.Options)) (*ssooidc.CreateTokenOutput, error) {
	switch aws.ToString(in.GrantType) {
	case "refresh_token":
		f.refreshes++
		if f.refuseRefresh || aws.ToString(in.RefreshToken) != f.refresh {
			return nil, &oidctypes.InvalidGrantException{Message: aws.String("refused")}
		}
	case deviceGrant:
		if aws.ToString(in.DeviceCode) != fakeDeviceCode {
			return nil, &oidctypes.InvalidGrantException{Message: aws.String("unknown code")}
		}
		if len(f.polls) > 0 {
			err := f.polls[0]
			f.polls = f.polls[1:]
			return nil, err
		}
	default:
		return nil, &oidctypes.UnsupportedGrantTypeException{}
	}
	f.issued++
	f.revoked = false
	return &ssooidc.CreateTokenOutput{AccessToken: aws.String(f.access()), ExpiresIn: 8 * 3600,
		RefreshToken: aws.String(f.refresh)}, nil
}

// access is the access token that the portal accepts now.
func (f *fakeIdentityCenter) access() string { return "fake-access-" + strconv.Itoa(f.issued) }

func (f *fakeIdentityCenter) check(access *string) error {
	if f.revoked || aws.ToString(access) != f.access() {
		return &ssotypes.UnauthorizedException{Message: aws.String("Session token not found")}
	}
	return nil
}

func (f *fakeIdentityCenter) ListAccounts(_ context.Context, in *sso.ListAccountsInput,
	_ ...func(*sso.Options)) (*sso.ListAccountsOutput, error) {
	if err := f.check(in.AccessToken); err != nil {
		return nil, err
	}
	page, next := pageOf(len(f.accounts), in.NextToken)
	return &sso.ListAccountsOutput{AccountList: f.accounts[page], NextToken: next}, nil
}

func (f *fakeIdentityCenter) ListAccountRoles(_ context.Context, in *sso.ListAccountRolesInput,
	_ ...func(*sso.Options)) (*sso.ListAccountRolesOutput, error) {
	if err := f.check(in.AccessToken); err != nil {
		return nil, err
	}
	page, next := pageOf(len(f.roles), in.NextToken)
	return &sso.ListAccountRolesOutput{RoleList: f.roles[page], NextToken: next}, nil
}

// pageOf returns the index of the page that a next token asks for, and the next token
// after it.
func pageOf(pages int, token *string) (int, *string) {
	page, _ := strconv.Atoi(aws.ToString(token))
	if page+1 < pages {
		return page, aws.String(strconv.Itoa(page + 1))
	}
	return page, nil
}

func (f *fakeIdentityCenter) GetRoleCredentials(_ context.Context, in *sso.GetRoleCredentialsInput,
	_ ...func(*sso.Options)) (*sso.GetRoleCredentialsOutput, error) {
	if err := f.check(in.AccessToken); err != nil {
		return nil, err
	}
	f.credentials++
	number := strconv.Itoa(f.credentials)
	return &sso.GetRoleCredentialsOutput{RoleCredentials: &ssotypes.RoleCredentials{
		AccessKeyId:     aws.String("ASIAFAKE" + number),
		SecretAccessKey: aws.String("fake-secret-key-" + number),
		SessionToken:    aws.String("fake-session-token-" + number),
		Expiration:      f.now.Add(f.lifetime).UnixMilli()}}, nil
}

var portal = Portal{StartURL: fakeStartURL, Region: "us-east-1"}

// signIn runs a whole sign-in with the fake: Begin, then Wait.
func signIn(t *testing.T, fake *fakeIdentityCenter) *Token {
	t.Helper()
	authorization, err := Begin(context.Background(), fake.clients(), portal)
	if err != nil {
		t.Fatal(err)
	}
	token, err := authorization.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestBeginRegistersAPublicClientThatGetsARefreshToken(t *testing.T) {
	fake := newFakeIdentityCenter()
	authorization, err := Begin(context.Background(), fake.clients(), portal)
	if err != nil {
		t.Fatal(err)
	}
	in := fake.register
	if aws.ToString(in.ClientName) != "clanker-setup" || aws.ToString(in.ClientType) != "public" ||
		len(in.Scopes) != 1 || in.Scopes[0] != "sso:account:access" || len(in.GrantTypes) != 0 {
		t.Errorf("RegisterClient got %+v, want a public client named clanker-setup with "+
			"the scope sso:account:access, as the AWS command line registers", in)
	}
	if aws.ToString(fake.started.StartUrl) != fakeStartURL {
		t.Errorf("the device authorization is for %q", aws.ToString(fake.started.StartUrl))
	}
	complete := "https://example.awsapps.com/start/#/device?user_code=ABCD-EFGH"
	if authorization.UserCode != "ABCD-EFGH" || authorization.VerificationURIComplete != complete ||
		!authorization.Expires.Equal(fakeStart.Add(10*time.Minute)) {
		t.Errorf("the authorization is %+v", *authorization)
	}
}

func TestWaitPollsWhileTheSignInIsPendingAndSlowsDownWhenAsked(t *testing.T) {
	fake := newFakeIdentityCenter()
	fake.polls = []error{&oidctypes.AuthorizationPendingException{},
		&oidctypes.SlowDownException{}, &oidctypes.AuthorizationPendingException{}}
	token := signIn(t, fake)
	want := []time.Duration{5 * time.Second, 10 * time.Second, 10 * time.Second}
	if fmt.Sprint(fake.sleeps) != fmt.Sprint(want) {
		t.Errorf("the pauses are %v, want %v", fake.sleeps, want)
	}
	if token.access != "fake-access-1" || token.refresh != fakeRefresh {
		t.Errorf("the token is not the answer of CreateToken")
	}
}

func TestWaitEndsWhenThePersonDeniesOrTheCodeExpires(t *testing.T) {
	for name, test := range map[string]struct {
		polls []error
		want  error
	}{
		"denied":       {[]error{&oidctypes.AccessDeniedException{}}, ErrDenied},
		"code expired": {[]error{&oidctypes.ExpiredTokenException{}}, ErrCodeExpired},
		// IAM Identity Center keeps the code pending past its end: the deadline stops it.
		"no answer": {func() []error {
			pending := make([]error, 200)
			for index := range pending {
				pending[index] = &oidctypes.AuthorizationPendingException{}
			}
			return pending
		}(), ErrCodeExpired},
		"other failure": {[]error{&oidctypes.InvalidClientException{}}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newFakeIdentityCenter()
			fake.polls = test.polls
			authorization, err := Begin(context.Background(), fake.clients(), portal)
			if err != nil {
				t.Fatal(err)
			}
			token, err := authorization.Wait(context.Background())
			if token != nil || err == nil {
				t.Fatalf("Wait gave a token for %s", name)
			}
			if test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
			if fake.now.After(authorization.Expires.Add(10 * time.Second)) {
				t.Errorf("Wait went on %s after the end of the code", fake.now.Sub(authorization.Expires))
			}
		})
	}
}

func TestWaitStopsWithItsContext(t *testing.T) {
	fake := newFakeIdentityCenter()
	fake.polls = []error{&oidctypes.AuthorizationPendingException{}}
	clients := fake.clients()
	clients.Sleep = nil
	authorization, err := Begin(context.Background(), clients, portal)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := authorization.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the end of the context", err)
	}
}

func TestAccountsAndRolesFollowEveryPageAndLeaveOutTheEmailAddress(t *testing.T) {
	fake := newFakeIdentityCenter()
	fake.accounts = [][]ssotypes.AccountInfo{
		{{AccountId: aws.String("111122223333"), AccountName: aws.String("Sandbox"),
			EmailAddress: aws.String("aws-sandbox@example.com")}},
		{{AccountId: aws.String("444455556666"), AccountName: aws.String("Platform")}}}
	fake.roles = [][]ssotypes.RoleInfo{{{RoleName: aws.String("ReadOnly")}},
		{{RoleName: aws.String("Operator")}}, {{RoleName: aws.String("Admin")}}}
	token := signIn(t, fake)
	accounts, err := token.Accounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []Account{{ID: "111122223333", Name: "Sandbox"}, {ID: "444455556666", Name: "Platform"}}
	if fmt.Sprint(accounts) != fmt.Sprint(want) {
		t.Errorf("accounts = %v, want %v", accounts, want)
	}
	roles, err := token.Roles(context.Background(), "111122223333")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(roles) != "[ReadOnly Operator Admin]" {
		t.Errorf("roles = %v, want the three roles of three pages", roles)
	}
}

func TestRetrieveGivesCredentialsThatLastForOneMoreProgram(t *testing.T) {
	fake := newFakeIdentityCenter()
	role := signIn(t, fake).Role("111122223333", "Operator")
	first, err := role.Retrieve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first.AccessKeyID != "ASIAFAKE1" || !first.Expires.Equal(fakeStart.Add(time.Hour)) ||
		first.AccountID != "111122223333" {
		t.Fatalf("the credentials are %s, until %s", first.AccessKeyID, first.Expires)
	}
	fake.now = fakeStart.Add(10 * time.Minute)
	if again, _ := role.Retrieve(context.Background()); again.AccessKeyID != "ASIAFAKE1" {
		t.Errorf("credentials with 50 minutes left were replaced by %s", again.AccessKeyID)
	}
	fake.now = fakeStart.Add(20 * time.Minute)
	if renewed, _ := role.Retrieve(context.Background()); renewed.AccessKeyID != "ASIAFAKE2" {
		t.Errorf("credentials with 40 minutes left were kept: %s", renewed.AccessKeyID)
	}
}

func TestAnEndedTokenIsRenewedWithTheRefreshToken(t *testing.T) {
	fake := newFakeIdentityCenter()
	role := signIn(t, fake).Role("111122223333", "Operator")
	fake.now = fakeStart.Add(9 * time.Hour)
	keys, err := role.Retrieve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if fake.refreshes != 1 || keys.AccessKeyID != "ASIAFAKE1" {
		t.Errorf("refreshes = %d, keys %s; want one refresh before the credentials",
			fake.refreshes, keys.AccessKeyID)
	}
}

func TestARefusedTokenIsRenewedOnceBeforeTheSignInEnds(t *testing.T) {
	fake := newFakeIdentityCenter()
	role := signIn(t, fake).Role("111122223333", "Operator")
	fake.revoked = true
	if _, err := role.Retrieve(context.Background()); err != nil {
		t.Fatalf("the portal refused the token once, and the refresh did not help: %v", err)
	}
	if fake.refreshes != 1 {
		t.Errorf("refreshes = %d, want 1", fake.refreshes)
	}
	fake.revoked, fake.refuseRefresh = true, true
	fake.now = fakeStart.Add(2 * time.Hour)
	_, err := role.Retrieve(context.Background())
	if !errors.Is(err, ErrSignInEnded) {
		t.Fatalf("error = %v, want the end of the sign-in", err)
	}
}

func TestATokenWithoutARefreshTokenEndsWithTheSignIn(t *testing.T) {
	fake := newFakeIdentityCenter()
	fake.refresh = ""
	token := signIn(t, fake)
	fake.now = fakeStart.Add(9 * time.Hour)
	if _, err := token.Accounts(context.Background()); !errors.Is(err, ErrSignInEnded) {
		t.Fatalf("error = %v, want the end of the sign-in", err)
	}
	if fake.refreshes != 0 {
		t.Errorf("a token without a refresh token was refreshed")
	}
}

func TestAnEndedRoleGoesOnWithANewSignIn(t *testing.T) {
	fake := newFakeIdentityCenter()
	role := signIn(t, fake).Role("111122223333", "Operator")
	if _, err := role.Retrieve(context.Background()); err != nil {
		t.Fatal(err)
	}
	fake.refuseRefresh = true
	fake.now = fakeStart.Add(9 * time.Hour)
	if _, err := role.Retrieve(context.Background()); !errors.Is(err, ErrSignInEnded) {
		t.Fatalf("error = %v, want the end of the sign-in", err)
	}
	role.Use(signIn(t, fake))
	keys, err := role.Retrieve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if keys.AccessKeyID != "ASIAFAKE2" || !keys.Expires.Equal(fake.now.Add(time.Hour)) {
		t.Errorf("the credentials after a new sign-in are %s until %s", keys.AccessKeyID,
			keys.Expires)
	}
}

func TestNoTextFormShowsTheTokenOrTheCredentials(t *testing.T) {
	fake := newFakeIdentityCenter()
	authorization, err := Begin(context.Background(), fake.clients(), portal)
	if err != nil {
		t.Fatal(err)
	}
	token, err := authorization.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	role := token.Role("111122223333", "Operator")
	if _, err := role.Retrieve(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		for _, value := range []any{authorization, token, role} {
			text := fmt.Sprintf(format, value)
			for _, secret := range []string{fakeClientSecret, fakeDeviceCode, fakeRefresh,
				"fake-access-", "fake-secret-key-", "fake-session-token-", "ABCD-EFGH"} {
				if strings.Contains(text, secret) {
					t.Errorf("%s of %T shows %s: %s", format, value, secret, text)
				}
			}
		}
	}
}
