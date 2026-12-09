// Package gcptarget issues the credentials of grants on Google Cloud. A credential is one
// OAuth access token of the agent account of the identity of the grant, which IAM
// Credentials mints for the service account of the core. The package starts no program, so
// the core of the control plane can use it.
package gcptarget

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// DefaultEndpoint is the root of IAM Credentials.
const DefaultEndpoint = "https://iamcredentials.googleapis.com/"

const (
	// cloudPlatform is the scope of each token. The roles of the agent account limit it.
	cloudPlatform = "https://www.googleapis.com/auth/cloud-platform"
	// tokenCreator is the role that the core needs on each agent account. Layer 00-bootstrap
	// gives it to the broker_principal only.
	tokenCreator = "roles/iam.serviceAccountTokenCreator"
	// maxLifetime is the longest token that IAM Credentials gives without the organization
	// policy constraints/iam.allowServiceAccountCredentialLifetimeExtension.
	maxLifetime = time.Hour
	// minLifetime is the shortest token that the issuer asks for. The broker exchanges a
	// grant just before its job starts, with 15 minutes or one hour left, so a grant with less
	// time left was held up. The token lives no longer than the grant, and a token that ends
	// during a job stops tofu where it is: an apply can leave its layer half changed and the
	// lock of its state taken. So the issuer refuses such a grant rather than give a token
	// that ends before the job does, and it never asks Google for a lifetime of 0 s.
	minLifetime = 5 * time.Minute
	// maxAnswer is the largest answer of IAM Credentials that the issuer reads.
	maxAnswer = 64 << 10
	// callTimeout limits one call of the client of New.
	callTimeout = 30 * time.Second
	// attempts is how many times the issuer asks IAM Credentials for one token while Google
	// answers 429 Too Many Requests or a status of 500 or more, which can pass: three in all,
	// as the standard retryer of the AWS SDK asks STS on AWS. Another answer of 400 or more
	// is a refusal that a new call does not change.
	attempts = 3
)

// retryWait is the wait before the second call of a token, doubled before the third: 1 and
// 2 seconds. Tests shorten it.
var retryWait = time.Second

// Credentials issues the credentials of grants on Google Cloud.
type Credentials struct {
	// Endpoint is the root of IAM Credentials: DefaultEndpoint, or the address of a
	// stand-in.
	Endpoint string
	// Client makes each call. Its Timeout limits one call.
	Client *http.Client
	// Core gives the access tokens of the service account of the core: on its VM, the
	// metadata server. That account must be the broker_principal of layer 00-bootstrap.
	Core oauth2.TokenSource
	// Project is the project of the environment: Bootstrap.Project. Each agent account is
	// in it.
	Project string
	// Accounts gives the email of the agent account of each identity: Bootstrap.Accounts.
	Accounts map[string]string
	// Record appends an event to the audit log.
	Record func(audit.Event) error
}

// New returns the issuer for the environment of b. It mints tokens with the tokens of core,
// and records each with record. It makes no call.
func New(core oauth2.TokenSource, b Bootstrap, record func(audit.Event) error) Credentials {
	return Credentials{Endpoint: DefaultEndpoint, Client: &http.Client{Timeout: callTimeout},
		Core: core, Project: b.Project, Accounts: b.Accounts, Record: record}
}

// accountID returns the account ID of the agent account of an identity of an environment,
// as platform/modules/gcp/agent-identities names it: clanker-<env>-<suffix>. The suffix of
// applier-<NN>-<name> is apply-<NN>; the suffix of another identity is the identity.
func accountID(env, identity string) string {
	suffix := identity
	if layer, isApplier := strings.CutPrefix(identity, "applier-"); isApplier {
		number, _, _ := strings.Cut(layer, "-")
		suffix = "apply-" + number
	}
	return "clanker-" + env + "-" + suffix
}

// accountDomain is the part after the @ of the email of each service account of a project.
func accountDomain(project string) string { return project + ".iam.gserviceaccount.com" }

// accountEmail is the email of a service account of a project.
func accountEmail(accountID, project string) string {
	return accountID + "@" + accountDomain(project)
}

// account returns the agent account of the identity of a grant. It refuses an identity with
// no account, and an account that is not the account of that identity in the environment of
// the grant and the project of the issuer: a wrong setting then gives no token of another
// environment, project or identity.
func (c Credentials) account(g broker.Grant) (string, error) {
	account, found := c.Accounts[g.Identity]
	if !found {
		return "", fmt.Errorf("grant %s: layer 00-bootstrap gives no agent account for the "+
			"identity %s on Google Cloud", g.ID, g.Identity)
	}
	want := accountEmail(accountID(g.Env, g.Identity), c.Project)
	if _, domain, _ := strings.Cut(account, "@"); domain != accountDomain(c.Project) {
		return "", fmt.Errorf("grant %s: the agent account of the identity %s is %s, which is "+
			"not in the project %q of the issuer. Give the core the outputs of layer "+
			"00-bootstrap of the environment %s, whose account is %s", g.ID, g.Identity, account,
			c.Project, g.Env, want)
	}
	if account != want {
		return "", fmt.Errorf("grant %s: the agent account of the identity %s is %s, which is "+
			"not the account of that identity in the environment %s: want %s. Give the core the "+
			"outputs of layer 00-bootstrap of that environment", g.ID, g.Identity, account, g.Env,
			want)
	}
	return account, nil
}

// lifetime returns the lifetime of the token of a grant in whole seconds: the time left in
// the grant, at most one hour. It rounds down, so the lifetime is not longer than the time
// left. It refuses a grant with less than minLifetime left.
func lifetime(g broker.Grant, remaining time.Duration) (int64, error) {
	if remaining < minLifetime {
		return 0, fmt.Errorf("grant %s has %s left, and the issuer gives no token for less than "+
			"%s: the token would end during the job. Run the job again with a new grant", g.ID,
			max(remaining, 0).Round(time.Second), minLifetime)
	}
	return int64(min(remaining, maxLifetime) / time.Second), nil
}

// Issue returns an access token of the agent account of the identity of a grant that the
// broker checked. The token has the scope cloud-platform and lives as long as the grant, at
// most one hour; it has the permissions of the account. The call names no delegate: the
// service account of the core has roles/iam.serviceAccountTokenCreator on the account
// itself.
func (c Credentials) Issue(ctx context.Context, g broker.Grant, remaining time.Duration) (
	broker.Credential, error) {
	account, err := c.account(g)
	if err != nil {
		return broker.Credential{}, err
	}
	seconds, err := lifetime(g, remaining)
	if err != nil {
		return broker.Credential{}, err
	}
	token, err := c.generate(ctx, g, account, seconds)
	if err != nil {
		return broker.Credential{}, err
	}
	expires := token.Expires.Format(time.RFC3339)
	// Without the event nobody can join the token to the grant, so the token is dropped when
	// the audit log does not take it.
	if err := c.Record(audit.Event{Type: "credential.issued", Actor: "broker", Env: g.Env,
		Layer: g.Layer, WorkItem: g.WorkItem,
		Summary: fmt.Sprintf("Google token of %s issued for grant %s", account, g.ID),
		Data: map[string]any{"grant": g.ID, "service_account": account,
			"expires": expires}}); err != nil {
		return broker.Credential{}, fmt.Errorf("record the Google token of grant %s: %w", g.ID,
			err)
	}
	return broker.Credential{GCP: token, Mechanism: fmt.Sprintf("IAM Credentials "+
		"generateAccessToken for the service account %s, scope cloud-platform, expires %s",
		account, expires)}, nil
}

// tokenRequest is the body of generateAccessToken.
type tokenRequest struct {
	Delegates []string `json:"delegates"`
	Scope     []string `json:"scope"`
	Lifetime  string   `json:"lifetime"`
}

// tokenAnswer is the answer of generateAccessToken.
type tokenAnswer struct {
	AccessToken string `json:"accessToken"`
	ExpireTime  string `json:"expireTime"`
}

// googleError is the error body of Google APIs.
type googleError struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// generate calls generateAccessToken for an account with the token of the core.
func (c Credentials) generate(ctx context.Context, g broker.Grant, account string,
	seconds int64) (*jobspec.GCPToken, error) {
	core, err := c.Core.Token()
	if err != nil {
		return nil, fmt.Errorf("grant %s: get the access token of the service account of the "+
			"core: %w", g.ID, err)
	}
	if core.AccessToken == "" {
		return nil, fmt.Errorf("grant %s: the service account of the core got an empty "+
			"access token", g.ID)
	}
	body, err := json.Marshal(tokenRequest{Delegates: []string{}, Scope: []string{cloudPlatform},
		Lifetime: fmt.Sprintf("%ds", seconds)})
	if err != nil {
		return nil, fmt.Errorf("grant %s: encode the request of a token: %w", g.ID, err)
	}
	text, err := c.ask(ctx, g, account, core, body)
	if err != nil {
		return nil, err
	}
	return parseToken(g, account, text)
}

// ask calls generateAccessToken until it answers 200, and returns that answer. While Google
// answers a status that can pass, it calls again after a wait, attempts times in all.
func (c Credentials) ask(ctx context.Context, g broker.Grant, account string,
	core *oauth2.Token, body []byte) ([]byte, error) {
	wait := retryWait
	for attempt := 1; ; attempt++ {
		status, text, err := c.post(ctx, g, account, core, body)
		switch {
		case err != nil:
			return nil, err
		case status == http.StatusOK:
			return text, nil
		case !passing(status):
			return nil, refusal(g, account, status, text)
		case attempt == attempts:
			return nil, fmt.Errorf("%w. The issuer asked %d times", refusal(g, account, status,
				text), attempts)
		}
		slog.Warn("IAM Credentials cannot give a token now, so the issuer asks again",
			"grant", g.ID, "service_account", account, "status", status, "wait", wait)
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("grant %s: %w (last answer: %w)", g.ID, ctx.Err(),
				refusal(g, account, status, text))
		case <-time.After(wait):
		}
		wait *= 2
	}
}

// passing reports whether an answer of IAM Credentials can be another one at a new call.
func passing(status int) bool {
	return status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
}

// post makes one call of generateAccessToken for an account and returns the status and the
// answer, which holds the token when the status is 200.
func (c Credentials) post(ctx context.Context, g broker.Grant, account string,
	core *oauth2.Token, body []byte) (int, []byte, error) {
	address := c.Endpoint + "v1/projects/-/serviceAccounts/" + url.PathEscape(account) +
		":generateAccessToken"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address,
		bytes.NewReader(body))
	if err != nil {
		return 0, nil, fmt.Errorf("grant %s: make the request of a token: %w", g.ID, err)
	}
	request.Header.Set("Content-Type", "application/json")
	core.SetAuthHeader(request)
	response, err := c.Client.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("grant %s: ask IAM Credentials for a token of %s: %w", g.ID,
			account, err)
	}
	defer response.Body.Close()
	text, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer))
	if err != nil {
		return 0, nil, fmt.Errorf("grant %s: read the answer of IAM Credentials for %s: %w",
			g.ID, account, err)
	}
	return response.StatusCode, text, nil
}

// parseToken reads the token in an answer of IAM Credentials. An error never holds the
// answer, which holds the token.
func parseToken(g broker.Grant, account string, text []byte) (*jobspec.GCPToken, error) {
	var answer tokenAnswer
	if err := json.Unmarshal(text, &answer); err != nil {
		return nil, fmt.Errorf("grant %s: the answer of IAM Credentials for %s is not the JSON "+
			"of a token", g.ID, account)
	}
	if answer.AccessToken == "" {
		return nil, fmt.Errorf("grant %s: IAM Credentials gave no access token for %s", g.ID,
			account)
	}
	expires, err := time.Parse(time.RFC3339Nano, answer.ExpireTime)
	if err != nil {
		return nil, fmt.Errorf("grant %s: IAM Credentials gave the token of %s the expiry %q, "+
			"which is not a time", g.ID, account, answer.ExpireTime)
	}
	return &jobspec.GCPToken{AccessToken: answer.AccessToken, ServiceAccount: account,
		Expires: expires.UTC()}, nil
}

// refusal is the error of an answer that is not a token. It says what to fix and holds the
// message of Google, which holds no token.
func refusal(g broker.Grant, account string, status int, text []byte) error {
	var answer googleError
	message := http.StatusText(status)
	if json.Unmarshal(text, &answer) == nil && answer.Error.Message != "" {
		message = answer.Error.Message
	}
	switch status {
	case http.StatusForbidden, http.StatusNotFound:
		return fmt.Errorf("grant %s: IAM Credentials refused a token of %s (%d: %s). The "+
			"service account of the core needs %s on that account, which layer 00-bootstrap "+
			"gives to its broker_principal only: the core must run as the broker_principal, and "+
			"layer 00-bootstrap of the environment %s must be applied", g.ID, account, status,
			message, tokenCreator, g.Env)
	case http.StatusUnauthorized:
		return fmt.Errorf("grant %s: IAM Credentials did not take the access token of the "+
			"service account of the core (%d: %s). The VM of the core needs a service account "+
			"and the scope cloud-platform", g.ID, status, message)
	default:
		return fmt.Errorf("grant %s: IAM Credentials answered %d for a token of %s: %s", g.ID,
			status, account, message)
	}
}

// Withdraw records that the grant ended. It makes no call: IAM Credentials cannot revoke an
// access token, so a token of the grant works until its own expiry. Its lifetime was at
// most the time left in the grant, so it ends at about the expiry of the grant, also when
// the grant ends earlier. The event gives that expiry. Withdraw also runs for a grant that
// got no token.
func (c Credentials) Withdraw(_ context.Context, g broker.Grant) error {
	account, refused := c.account(g)
	if refused != nil {
		// Issue refuses the grant before any call, so the grant has no token to record.
		return nil
	}
	expires := store.ParseTime(g.Expires).UTC().Format(time.RFC3339)
	if err := c.Record(audit.Event{Type: "credential.left_to_expire", Actor: "broker",
		Env: g.Env, Layer: g.Layer, WorkItem: g.WorkItem,
		Summary: fmt.Sprintf("Grant %s ended. Google cannot revoke the token of %s: if it was "+
			"issued, it works until it expires at about %s, with the grant", g.ID, account,
			expires),
		Data: map[string]any{"grant": g.ID, "service_account": account,
			"expires": expires}}); err != nil {
		return fmt.Errorf("record the end of the Google token of grant %s: %w", g.ID, err)
	}
	return nil
}
