// Package ssotest stands in for IAM Identity Center in tests: the OIDC API and the access
// portal, in the wire format of the AWS SDK. A test that uses it never reaches AWS.
package ssotest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// The secrets of the stand-in. No page, state or log of a test may show them.
const (
	AccessToken  = "fixture-portal-access-token"
	RefreshToken = "fixture-portal-refresh-token"
	ClientSecret = "fixture-client-secret"
	DeviceCode   = "fixture-device-code"
	SecretKey    = "fixture-role-secret-key"
	SessionToken = "fixture-role-session-token"
	KeyID        = "ASIAFIXTUREROLE00001"
	UserCode     = "FXTR-CODE"
	// AccountEmail is the email address of the account, which no page may show.
	AccountEmail = "aws-fixture@example.com"
)

// Server answers the calls of the AWS SDK to IAM Identity Center. The person approves the
// code when a test requests the page /device of the server. It has one account,
// 111122223333, with the roles Operator and ReadOnly.
type Server struct {
	URL string

	mu sync.Mutex
	// Approved says that the person approved the code; Denied that they denied it.
	Approved bool
	Denied   bool
	// Revoked makes the portal refuse the access token, and RefuseRefresh the refresh.
	Revoked       bool
	RefuseRefresh bool
	// Credentials counts the role credentials that the portal gave.
	Credentials int
}

// New starts the stand-in and points the AWS SDK of the test at it with
// AWS_ENDPOINT_URL_SSO_OIDC and AWS_ENDPOINT_URL_SSO.
func New(t *testing.T) *Server {
	t.Helper()
	s := &Server{}
	server := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(server.Close)
	s.URL = server.URL
	t.Setenv("AWS_ENDPOINT_URL_SSO_OIDC", server.URL)
	t.Setenv("AWS_ENDPOINT_URL_SSO", server.URL)
	return s
}

// Change changes the stand-in under its lock.
func (s *Server) Change(change func(s *Server)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.URL.Path {
	case "/client/register":
		answer(w, http.StatusOK, map[string]any{"clientId": "fixture-client",
			"clientSecret": ClientSecret, "clientIdIssuedAt": time.Now().Unix(),
			"clientSecretExpiresAt": time.Now().Add(90 * 24 * time.Hour).Unix()})
	case "/device_authorization":
		answer(w, http.StatusOK, map[string]any{"deviceCode": DeviceCode,
			"userCode": UserCode, "expiresIn": 600, "interval": 1,
			"verificationUri":         s.URL + "/device",
			"verificationUriComplete": s.URL + "/device?user_code=" + UserCode})
	case "/device":
		s.Approved = true
		fmt.Fprint(w, "approved")
	case "/token":
		s.token(w, r)
	case "/assignment/accounts":
		if s.authorized(w, r) {
			answer(w, http.StatusOK, map[string]any{"accountList": []map[string]string{
				{"accountId": "111122223333", "accountName": "Fixture",
					"emailAddress": AccountEmail}}})
		}
	case "/assignment/roles":
		if s.authorized(w, r) {
			account := r.URL.Query().Get("account_id")
			answer(w, http.StatusOK, map[string]any{"roleList": []map[string]string{
				{"roleName": "Operator", "accountId": account},
				{"roleName": "ReadOnly", "accountId": account}}})
		}
	case "/federation/credentials":
		if s.authorized(w, r) {
			s.Credentials++
			answer(w, http.StatusOK, map[string]any{"roleCredentials": map[string]any{
				"accessKeyId": KeyID, "secretAccessKey": SecretKey, "sessionToken": SessionToken,
				"expiration": time.Now().Add(time.Hour).UnixMilli()}})
		}
	default:
		http.NotFound(w, r)
	}
}

// token answers CreateToken: pending until the person approves the code, then a token.
func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	var body struct{ GrantType, RefreshToken string }
	_ = json.NewDecoder(r.Body).Decode(&body)
	refresh := body.GrantType == "refresh_token"
	switch {
	case refresh && (s.RefuseRefresh || body.RefreshToken != RefreshToken):
		failure(w, http.StatusBadRequest, "InvalidGrantException")
		return
	case refresh:
	case s.Denied:
		failure(w, http.StatusBadRequest, "AccessDeniedException")
		return
	case !s.Approved:
		failure(w, http.StatusBadRequest, "AuthorizationPendingException")
		return
	}
	s.Revoked = false
	answer(w, http.StatusOK, map[string]any{"accessToken": AccessToken, "expiresIn": 28800,
		"refreshToken": RefreshToken, "tokenType": "Bearer"})
}

func (s *Server) authorized(w http.ResponseWriter, r *http.Request) bool {
	if s.Revoked || r.Header.Get("X-Amz-Sso_bearer_token") != AccessToken {
		failure(w, http.StatusUnauthorized, "UnauthorizedException")
		return false
	}
	return true
}

func answer(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// failure answers with an error of the AWS API, as AWS names its type.
func failure(w http.ResponseWriter, status int, kind string) {
	w.Header().Set("X-Amzn-ErrorType", kind)
	answer(w, status, map[string]string{"__type": kind, "message": kind})
}
