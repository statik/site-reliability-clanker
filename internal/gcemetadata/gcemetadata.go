// Package gcemetadata reads the metadata server of Compute Engine: the identity of the
// instance (project, zone, name, service account), the access token of its service account
// and the ID tokens of that account. The core on Google Cloud uses the token to read its
// settings from Secret Manager. A Cloud Run task has the same metadata server, and a runner
// there proves its account to the core with an ID token.
package gcemetadata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// DefaultURL is the metadata server at its address, so that a read does not need DNS.
const DefaultURL = "http://169.254.169.254/computeMetadata/v1/"

// ErrNotFound means that the metadata server has no such value, such as an attribute that
// nobody set, or a token for an instance with no service account.
var ErrNotFound = errors.New("the metadata server has no such value")

// maxAnswer is the largest answer that a read takes.
const maxAnswer = 64 << 10

// Reader reads the metadata server.
type Reader struct {
	// URL is the root of the metadata server, DefaultURL.
	URL string
	// Client makes each call. Its Timeout limits one call.
	Client *http.Client
	// Attempts is how many times a read calls the server when the call fails for a reason
	// that can pass: no answer, a timeout, or a status of 429 or 5xx. Wait is the time before
	// the second call, doubled before each further one.
	Attempts int
	Wait     time.Duration
}

// New returns a Reader of the metadata server of Compute Engine.
func New() Reader {
	return Reader{URL: DefaultURL, Client: &http.Client{Timeout: 5 * time.Second},
		Attempts: 4, Wait: 500 * time.Millisecond}
}

// Instance is the identity of the instance that the core runs on.
type Instance struct {
	Project string
	Zone    string
	Name    string
	// ServiceAccount is the email of the default service account, or "" when the instance
	// has none.
	ServiceAccount string
}

// Instance reads the project, the zone, the name and the service account of the instance.
func (r Reader) Instance(ctx context.Context) (Instance, error) {
	var found Instance
	for _, read := range []struct {
		key  string
		into *string
	}{{"project/project-id", &found.Project}, {"instance/zone", &found.Zone},
		{"instance/name", &found.Name}} {
		value, err := r.Get(ctx, read.key)
		if err != nil {
			return Instance{}, err
		}
		*read.into = value
	}
	// The zone is a path such as projects/123/zones/us-central1-a.
	found.Zone = path.Base(found.Zone)
	email, err := r.Get(ctx, "instance/service-accounts/default/email")
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Instance{}, err
	}
	found.ServiceAccount = email
	return found, nil
}

// Get reads one value. The server answers only a request with the header Metadata-Flavor,
// and names itself with the same header: an answer without it is not the metadata server.
func (r Reader) Get(ctx context.Context, key string) (string, error) {
	wait := r.Wait
	var err error
	for attempt := 1; ; attempt++ {
		var value string
		var transient bool
		if value, transient, err = r.get(ctx, key); err == nil || !transient ||
			attempt >= r.Attempts {
			return value, err
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("%w (last answer: %w)", ctx.Err(), err)
		case <-time.After(wait):
		}
		wait *= 2
	}
}

// get makes one call. It says whether a new call can give another answer.
func (r Reader) get(ctx context.Context, key string) (value string, transient bool, err error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.URL+key, nil)
	if err != nil {
		return "", false, err
	}
	request.Header.Set("Metadata-Flavor", "Google")
	response, err := r.Client.Do(request)
	if err != nil {
		return "", ctx.Err() == nil, fmt.Errorf("read %s from the metadata server: %w", key, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer))
	if err != nil {
		return "", ctx.Err() == nil, fmt.Errorf("read %s: %w", key, err)
	}
	switch {
	case response.StatusCode == http.StatusNotFound &&
		response.Header.Get("Metadata-Flavor") == "Google":
		return "", false, fmt.Errorf("%s: %w", key, ErrNotFound)
	case response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500:
		return "", true, fmt.Errorf("%s answered %s", key, response.Status)
	case response.Header.Get("Metadata-Flavor") != "Google":
		return "", false, fmt.Errorf("%s answered %s without the header Metadata-Flavor: "+
			"Google: this is not the metadata server of Compute Engine", key, response.Status)
	case response.StatusCode != http.StatusOK:
		return "", false, fmt.Errorf("the metadata server answered %s for %s", response.Status,
			key)
	}
	return strings.TrimSpace(string(body)), false, nil
}

// tokenKey is the access token of the default service account of the instance.
const tokenKey = "instance/service-accounts/default/token"

// Token reads an access token of the default service account.
func (r Reader) Token(ctx context.Context) (*oauth2.Token, error) {
	text, err := r.Get(ctx, tokenKey)
	if errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("the instance has no service account, so the metadata "+
			"server gives no access token: %w", err)
	}
	if err != nil {
		return nil, fmt.Errorf("read the access token of the instance: %w", err)
	}
	var answer struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		TokenType   string `json:"token_type"`
	}
	if err := json.Unmarshal([]byte(text), &answer); err != nil {
		return nil, fmt.Errorf("the access token of the metadata server is not JSON: %w", err)
	}
	if answer.AccessToken == "" {
		return nil, errors.New("the metadata server gave an answer with no access token")
	}
	return &oauth2.Token{AccessToken: answer.AccessToken, TokenType: answer.TokenType,
		Expiry: time.Now().Add(time.Duration(answer.ExpiresIn) * time.Second)}, nil
}

// identityKey is the ID token of the default service account of the instance.
const identityKey = "instance/service-accounts/default/identity"

// Identity reads a Google ID token of the default service account whose audience is
// audience, exactly as given: the aud claim of the token is this text, and a reader that
// compares it with its own URL refuses a token with a slash more or less. The token has the
// full format, with every claim that the server gives. On a Cloud Run task the default
// service account is the account of the task. No error holds the token.
func (r Reader) Identity(ctx context.Context, audience string) (string, error) {
	if audience == "" {
		return "", errors.New("an ID token needs an audience: the metadata server gives none " +
			"without one")
	}
	query := url.Values{"audience": {audience}, "format": {"full"}}
	text, err := r.Get(ctx, identityKey+"?"+query.Encode())
	if errors.Is(err, ErrNotFound) {
		return "", fmt.Errorf("the instance has no service account, so the metadata "+
			"server gives no ID token: %w", err)
	}
	if err != nil {
		return "", fmt.Errorf("read an ID token for the audience %s: %w", audience, err)
	}
	if parts := strings.Split(text, "."); len(parts) != 3 || slices.Contains(parts, "") {
		return "", fmt.Errorf("the metadata server gave an ID token for the audience %s "+
			"that is not a JSON Web Token of three parts", audience)
	}
	return text, nil
}

// TokenSource returns the access tokens of the default service account. It reads a new token
// shortly before the old one ends.
func (r Reader) TokenSource(ctx context.Context) oauth2.TokenSource {
	return oauth2.ReuseTokenSource(nil, tokenSource{ctx: ctx, reader: r})
}

type tokenSource struct {
	ctx    context.Context
	reader Reader
}

func (s tokenSource) Token() (*oauth2.Token, error) { return s.reader.Token(s.ctx) }
