package gcptest

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// Signer stands in for the keys with which Google signs ID tokens: it serves its public keys
// as a JSON Web Key Set, as https://www.googleapis.com/oauth2/v3/certs does, and signs ID
// tokens with the claims that a test chooses, as the metadata server gives them to a Cloud
// Run task.
type Signer struct {
	mu      sync.Mutex
	server  *httptest.Server
	keys    []signingKey
	fetches int
	status  int
}

// signingKey is one RSA key of the signer and its key ID.
type signingKey struct {
	id      string
	private *rsa.PrivateKey
}

// StartSigner serves a signer with one published key for the time of the test.
func StartSigner(t testing.TB) *Signer {
	t.Helper()
	s := &Signer{}
	s.keys = append(s.keys, newSigningKey(t, "key-1"))
	s.server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.server.Close)
	return s
}

func newSigningKey(t testing.TB, id string) signingKey {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return signingKey{id: id, private: private}
}

// URL is the address of the key set.
func (s *Signer) URL() string { return s.server.URL + "/oauth2/v3/certs" }

// Fetches is how many times the key set was read.
func (s *Signer) Fetches() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fetches
}

// SetStatus makes each read of the key set answer status with no keys, or answer the keys
// again when status is 0.
func (s *Signer) SetStatus(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
}

// Rotate publishes a new key, with which the signer signs from now on. The old keys stay
// published.
func (s *Signer) Rotate(t testing.TB) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = append(s.keys, newSigningKey(t, fmt.Sprintf("key-%d", len(s.keys)+1)))
}

// Sign returns an ID token with claims, signed with RS256 by the newest published key.
func (s *Signer) Sign(t testing.TB, claims map[string]any) string {
	t.Helper()
	s.mu.Lock()
	key := s.keys[len(s.keys)-1]
	s.mu.Unlock()
	return sign(t, key, claims)
}

// SignUnpublished returns an ID token with claims, signed by a key that the key set does not
// hold, with a key ID that it does not hold either.
func (s *Signer) SignUnpublished(t testing.TB, claims map[string]any) string {
	t.Helper()
	return sign(t, newSigningKey(t, "key-unpublished"), claims)
}

// Forge returns an ID token with claims, signed by another key than the newest published
// key, but with the key ID of that key: its signature is not valid.
func (s *Signer) Forge(t testing.TB, claims map[string]any) string {
	t.Helper()
	s.mu.Lock()
	id := s.keys[len(s.keys)-1].id
	s.mu.Unlock()
	return sign(t, newSigningKey(t, id), claims)
}

func sign(t testing.TB, key signingKey, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256,
		Key: jose.JSONWebKey{Key: key.private, KeyID: key.id}},
		(&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	token, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (s *Signer) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Method != http.MethodGet || r.URL.Path != "/oauth2/v3/certs" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	s.fetches++
	if s.status != 0 {
		http.Error(w, "backend error", s.status)
		return
	}
	set := jose.JSONWebKeySet{}
	for _, key := range s.keys {
		set.Keys = append(set.Keys, jose.JSONWebKey{Key: &key.private.PublicKey,
			KeyID: key.id, Algorithm: string(jose.RS256), Use: "sig"})
	}
	data, err := json.Marshal(set)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}
