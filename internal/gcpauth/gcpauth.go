// Package gcpauth signs a person in to Google Cloud with no gcloud command line: OAuth 2.0
// for installed apps, with a redirect to a loopback address, PKCE and a state check. It keeps
// the sign-in on this machine and gives the rest of the program an oauth2.TokenSource, and
// OpenTofu the variable GOOGLE_OAUTH_ACCESS_TOKEN.
//
// The sign-in has two parts in the directory ~/.clanker/gcp: account.json, which names the
// person and holds no token, and the refresh token, in the macOS keychain or, on another
// system, in the file token.json with mode 0600. The keychain is only read when account.json
// exists. The access tokens stay in the memory of each program.
package gcpauth

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/oauth2/endpoints"
)

// ScopeCloudPlatform is the scope that lets S.R.C. call the APIs of Google Cloud as the
// person.
const ScopeCloudPlatform = "https://www.googleapis.com/auth/cloud-platform"

// Scopes are the scopes of the sign-in: the email address of the person and Google Cloud.
var Scopes = []string{"openid", "email", ScopeCloudPlatform}

// TestEndpointEnv is a setting of the checks only: it sends the sign-in and the calls of the
// Google APIs to a stand-in on the loopback interface, and keeps the refresh token in token.json
// under HOME, never in the keychain.
const TestEndpointEnv = "CLANKER_TEST_GOOGLE_ENDPOINT"

// userAgent names the program in each request to Google. It carries nothing about the
// person or the installation.
const userAgent = "clanker"

// loginWait is how long a sign-in waits for the person in the browser.
const loginWait = 5 * time.Minute

var (
	// ErrNotSignedIn says that this machine holds no sign-in to Google Cloud.
	ErrNotSignedIn = errors.New("not signed in to Google Cloud: run `clanker gcp login`, " +
		"or sign in with Google in the wizard")
	// ErrSignInEnded says that Google refused the stored sign-in: it was revoked, or a
	// policy of the organization ended it.
	ErrSignInEnded = errors.New("the Google Cloud sign-in ended or was revoked: run " +
		"`clanker gcp login` again, or sign in with Google in the wizard")
)

// Endpoints are the addresses that the sign-in and its calls use.
type Endpoints struct {
	Auth   string
	Token  string
	Revoke string
	// Issuer is the issuer that the ID token of the sign-in must name.
	Issuer string
	// ResourceManager is the base address of the Cloud Resource Manager API.
	ResourceManager string
	// APIs is the address of a stand-in for the other Google APIs, or "" for Google.
	APIs string
}

// GoogleEndpoints are the endpoints of Google.
func GoogleEndpoints() Endpoints {
	return Endpoints{Auth: endpoints.Google.AuthURL, Token: endpoints.Google.TokenURL,
		Revoke: "https://oauth2.googleapis.com/revoke", Issuer: "https://accounts.google.com",
		ResourceManager: "https://cloudresourcemanager.googleapis.com"}
}

// StandIn returns the endpoints of a stand-in for Google at base, such as the one of the
// package gcpauthtest.
func StandIn(base string) Endpoints {
	base = strings.TrimSuffix(base, "/")
	return Endpoints{Auth: base + "/o/oauth2/auth", Token: base + "/token",
		Revoke: base + "/revoke", Issuer: base, ResourceManager: base, APIs: base}
}

// Google is the sign-in to Google Cloud of this machine.
type Google struct {
	// Dir holds the OAuth client and account.json: ~/.clanker/gcp.
	Dir       string
	Endpoints Endpoints
	// Secrets keeps the refresh token.
	Secrets Secrets
	// HTTP sends the requests to Google. It sets no token: the sign-in adds it.
	HTTP *http.Client
	// Wait is how long a sign-in waits for the person. Zero means five minutes.
	Wait time.Duration
}

// New returns the sign-in of the home directory home. With TestEndpointEnv it uses the
// stand-in at that address and the file store; otherwise Google, and the keychain on macOS.
func New(home string) (*Google, error) {
	dir := filepath.Join(home, ".clanker", "gcp")
	g := &Google{Dir: dir, Endpoints: GoogleEndpoints(), HTTP: NewHTTPClient(nil)}
	if base := os.Getenv(TestEndpointEnv); base != "" {
		if err := checkLoopback(base); err != nil {
			return nil, fmt.Errorf("%s: %w", TestEndpointEnv, err)
		}
		g.Endpoints, g.Secrets = StandIn(base), FileSecrets{Path: filepath.Join(dir, "token.json")}
		return g, nil
	}
	if runtime.GOOS == "darwin" {
		g.Secrets = Keychain{Service: KeychainService, Account: KeychainAccount}
	} else {
		g.Secrets = FileSecrets{Path: filepath.Join(dir, "token.json")}
	}
	return g, nil
}

// Default returns the sign-in of the home directory of this user.
func Default() (*Google, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("find the home directory for the Google Cloud sign-in: %w", err)
	}
	return New(home)
}

// NewHTTPClient returns a client for the requests to Google with the User-Agent of S.R.C.
// over base, or over the default transport when base is nil.
func NewHTTPClient(base http.RoundTripper) *http.Client {
	if base == nil {
		base = http.DefaultTransport
	}
	return &http.Client{Transport: namedTransport{base: base}, Timeout: 30 * time.Second}
}

// namedTransport sets the User-Agent of S.R.C. on each request.
type namedTransport struct{ base http.RoundTripper }

func (t namedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("User-Agent", userAgent)
	return t.base.RoundTrip(request)
}

// checkLoopback refuses an address that is not http or https on the loopback interface.
func checkLoopback(endpoint string) error {
	address, err := url.Parse(endpoint)
	if err != nil || (address.Scheme != "http" && address.Scheme != "https") {
		return fmt.Errorf("%q is not an http or https URL", endpoint)
	}
	host := address.Hostname()
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("%q is not on the loopback interface: the stand-in for Google runs "+
			"on this machine", endpoint)
	}
	return nil
}

func (g *Google) wait() time.Duration {
	if g.Wait == 0 {
		return loginWait
	}
	return g.Wait
}
