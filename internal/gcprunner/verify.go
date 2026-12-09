package gcprunner

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/statik/site-reliability-clanker/internal/dispatch"
	"github.com/statik/site-reliability-clanker/internal/jobspec"
)

const (
	// DefaultKeysURL is where Google publishes the keys that sign its ID tokens.
	DefaultKeysURL = "https://www.googleapis.com/oauth2/v3/certs"
	// keyLife is how long the launcher keeps the keys before it reads them again, even when
	// it knows the key ID of each token.
	keyLife = time.Hour
	// keyPause is the shortest time between two reads of the keys, so that tokens with an
	// unknown key ID do not make the core ask Google at each fetch.
	keyPause = time.Minute
	// clockSkew is how far the clock of the core and the clock of Google can be apart when
	// the core checks the expiry of an ID token. The core and Google both keep their clocks
	// with NTP, so 30 seconds is ample.
	clockSkew = 30 * time.Second
	// issuedBeforeLaunch is how long before the launch of its job an ID token can be issued:
	// the clock difference of the core and Google. An older ID token was not made by the
	// runner of this launch.
	issuedBeforeLaunch = 30 * time.Second
	// maxKeys bounds the answer with the keys of Google.
	maxKeys = 1 << 20
)

// issuers are the two forms of the issuer of a Google ID token.
var issuers = []string{"accounts.google.com", "https://accounts.google.com"}

// keyCache keeps the RSA keys of Google by key ID.
type keyCache struct {
	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time
}

// idClaims are the claims of a Google ID token that the launcher checks. EmailVerified is nil
// when the token has no such claim.
type idClaims struct {
	Issuer        string           `json:"iss"`
	Audience      jwt.Audience     `json:"aud"`
	Expiry        *jwt.NumericDate `json:"exp"`
	IssuedAt      *jwt.NumericDate `json:"iat"`
	Subject       string           `json:"sub"`
	EmailVerified *bool            `json:"email_verified"`
}

// Verify reports whether r, the first fetch of the job of token, comes from the execution
// that Launch started for that job. The runner sends a Google ID token of its runner account
// in jobspec.RunnerIdentityHeader and the ID of its execution in
// jobspec.RunnerExecutionHeader. Verify checks, in order: the RS256 signature with a key of
// Google, the issuer, that the audience is the core URL, the expiry, that the token was not
// issued more than 30 seconds before the launch, that the subject is the unique ID of the
// runner account of the identity of the job, that the email is verified when the token says,
// and that the execution is the one that Cloud Run started for the job.
//
// An error that wraps dispatch.ErrCannotVerify means that the core cannot check now: the
// keys of Google cannot be read, or Cloud Run did not name the execution of the job yet. No
// error holds the ID token or the job token.
func (l *Launcher) Verify(ctx context.Context, token string, r *http.Request) error {
	idToken := r.Header.Get(jobspec.RunnerIdentityHeader)
	execution := r.Header.Get(jobspec.RunnerExecutionHeader)
	if idToken == "" || execution == "" {
		return fmt.Errorf("the fetch carries no ID token in %s or no execution in %s, which a "+
			"runner on Cloud Run sends", jobspec.RunnerIdentityHeader,
			jobspec.RunnerExecutionHeader)
	}
	claims, err := l.claims(ctx, idToken)
	if err != nil {
		return err
	}
	if err := l.checkToken(claims); err != nil {
		return err
	}
	launched, found := l.launchOf(token)
	if !found {
		return fmt.Errorf("%w: the control plane runs no runner for this job: it has not "+
			"recorded its launch yet, or the launch ended", dispatch.ErrCannotVerify)
	}
	if err := checkRunner(claims, launched); err != nil {
		return err
	}
	switch launched.execution {
	case "":
		return fmt.Errorf("%w: Cloud Run has not named the execution of the runner of this "+
			"job yet", dispatch.ErrCannotVerify)
	case execution:
		return nil
	default:
		return fmt.Errorf("the execution in %s is not %s, the execution that the control "+
			"plane started for this job", jobspec.RunnerExecutionHeader, launched.execution)
	}
}

// claims returns the claims of an ID token after it checked its RS256 signature with a key
// of Google.
func (l *Launcher) claims(ctx context.Context, idToken string) (idClaims, error) {
	parsed, err := jwt.ParseSigned(idToken, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil || len(parsed.Headers) != 1 {
		return idClaims{}, errors.New("the ID token is not a JSON Web Token signed with RS256")
	}
	key, err := l.key(ctx, parsed.Headers[0].KeyID)
	if err != nil {
		return idClaims{}, err
	}
	var claims idClaims
	if err := parsed.Claims(key, &claims); err != nil {
		return idClaims{}, errors.New("the signature of the ID token is not valid, or its " +
			"claims cannot be read")
	}
	return claims, nil
}

// checkToken checks the claims that every ID token for this core has: its issuer, its
// audience and its expiry.
func (l *Launcher) checkToken(claims idClaims) error {
	issuer := false
	for _, google := range issuers {
		issuer = issuer || claims.Issuer == google
	}
	switch {
	case !issuer:
		return errors.New("the ID token was not issued by Google")
	case len(claims.Audience) != 1 || claims.Audience[0] != l.Config.CoreURL:
		return fmt.Errorf("the audience of the ID token is not %s, the core URL of the "+
			"runners", l.Config.CoreURL)
	case claims.Expiry == nil:
		return errors.New("the ID token has no expiry")
	case l.Now().After(claims.Expiry.Time().Add(clockSkew)):
		return fmt.Errorf("the ID token expired at %s", claims.Expiry.Time().UTC().Format(
			time.RFC3339))
	}
	return nil
}

// checkRunner checks the claims that tie an ID token to the launch of one job: when it was
// issued and for which account.
func checkRunner(claims idClaims, launched launch) error {
	earliest := launched.started.Add(-issuedBeforeLaunch)
	switch {
	case claims.IssuedAt == nil:
		return errors.New("the ID token has no time of issue")
	case claims.IssuedAt.Time().Before(earliest):
		return fmt.Errorf("the ID token was issued at %s, more than %s before the launch of "+
			"the runner of this job at %s", claims.IssuedAt.Time().UTC().Format(time.RFC3339),
			issuedBeforeLaunch, launched.started.UTC().Format(time.RFC3339))
	case claims.Subject != launched.runner.UniqueID:
		return fmt.Errorf("the ID token is not of %s, the runner account of %s",
			launched.runner.Email, launched.identity)
	case claims.EmailVerified != nil && !*claims.EmailVerified:
		return errors.New("the ID token says that the email of its account is not verified")
	}
	return nil
}

// key returns the key of Google with this ID. It reads the keys again when they are old, or
// when the ID is not known and the last read is older than keyPause. A failed read wraps
// dispatch.ErrCannotVerify.
func (l *Launcher) key(ctx context.Context, id string) (*rsa.PublicKey, error) {
	l.keys.mu.Lock()
	defer l.keys.mu.Unlock()
	age := l.Now().Sub(l.keys.fetched)
	_, known := l.keys.keys[id]
	if l.keys.keys == nil || age > keyLife || (!known && age > keyPause) {
		keys, err := l.fetchKeys(ctx)
		if err != nil {
			return nil, fmt.Errorf("%w: read the keys of Google from %s: %w",
				dispatch.ErrCannotVerify, l.KeysURL, err)
		}
		l.keys.keys, l.keys.fetched = keys, l.Now()
	}
	key, known := l.keys.keys[id]
	if !known {
		return nil, errors.New("the ID token is signed with a key that Google does not publish")
	}
	return key, nil
}

// fetchKeys reads the RSA signing keys of Google by key ID.
func (l *Launcher) fetchKeys(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, l.KeysURL, nil)
	if err != nil {
		return nil, err
	}
	response, err := l.HTTP.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the answer is %s", response.Status)
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maxKeys)).Decode(&set); err != nil {
		return nil, fmt.Errorf("the answer is not a JSON Web Key Set: %w", err)
	}
	keys := signingKeys(set.Keys)
	if len(keys) == 0 {
		return nil, errors.New("the answer holds no RSA signing key")
	}
	return keys, nil
}

// signingKeys returns the RSA signing keys of a JSON Web Key Set by key ID.
func signingKeys(set []json.RawMessage) map[string]*rsa.PublicKey {
	keys := map[string]*rsa.PublicKey{}
	for _, raw := range set {
		var key jose.JSONWebKey
		// A key of a kind that this program does not know is left out.
		if json.Unmarshal(raw, &key) != nil {
			continue
		}
		if public, isSigning := signingKey(key); isSigning {
			keys[key.KeyID] = public
		}
	}
	return keys
}

// signingKey returns the RSA public key of a JSON Web Key, and reports whether the key is
// an RSA key with a key ID that can sign with RS256.
func signingKey(key jose.JSONWebKey) (*rsa.PublicKey, bool) {
	public, isRSA := key.Key.(*rsa.PublicKey)
	return public, isRSA && key.KeyID != "" && (key.Use == "" || key.Use == "sig") &&
		(key.Algorithm == "" || key.Algorithm == string(jose.RS256))
}
