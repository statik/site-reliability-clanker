package gcptest

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// IAM Credentials is below /iamcredentials/. The method is
// "iamcredentials.serviceAccounts.generateAccessToken": it gives the access token in
// AccessTokens of a service account, which expires its lifetime after MintTime. The body
// of each call is in Call.Body, and its bearer token in Call.Token.
//
// Like Google, the stand-in needs the project wildcard "-" in the path and a scope, and
// refuses a lifetime over one hour. It refuses a call for an account that is not in
// AccessTokens with 403, as Google refuses a caller that does not have
// roles/iam.serviceAccountTokenCreator on the account, and it refuses each delegate: no
// account of the stand-in delegates to another.

// MethodGenerateAccessToken is the method of IAM Credentials that mints an access token.
const MethodGenerateAccessToken = "iamcredentials.serviceAccounts.generateAccessToken"

// maxTokenLifetime is the longest lifetime that IAM Credentials gives without the
// organization policy constraints/iam.allowServiceAccountCredentialLifetimeExtension.
const maxTokenLifetime = 3600

// wholeSeconds is a lifetime in whole seconds, as the issuer of the core asks for it.
var wholeSeconds = regexp.MustCompile(`^[0-9]+s$`)

// tokenRequest is the body of generateAccessToken.
type tokenRequest struct {
	Delegates []string `json:"delegates"`
	Scope     []string `json:"scope"`
	Lifetime  string   `json:"lifetime"`
}

// iamCredentialsRoutes adds the method of IAM Credentials to mux. The account and the method
// are one segment of the path: <email>:generateAccessToken.
func (p *Project) iamCredentialsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /iamcredentials/v1/projects/{wildcard}/serviceAccounts/{call}",
		p.answer(MethodGenerateAccessToken, p.generateAccessToken))
}

func (p *Project) generateAccessToken(r *http.Request, body []byte) (any, error) {
	if r.PathValue("wildcard") != "-" {
		return nil, Error{Reason: "badRequest", Message: "The `-` wildcard character is " +
			"required in the project of the path; got " + r.PathValue("wildcard")}
	}
	account, isToken := strings.CutSuffix(r.PathValue("call"), ":generateAccessToken")
	if !isToken {
		return nil, notFound("serviceAccounts/" + r.PathValue("call"))
	}
	asked, err := decodeTokenRequest(body)
	if err != nil {
		return nil, err
	}
	seconds, err := tokenLifetime(asked.Lifetime)
	if err != nil {
		return nil, err
	}
	token, found := p.AccessTokens[account]
	if !found {
		return nil, Error{Status: http.StatusForbidden, Reason: "forbidden",
			Message: "Permission 'iam.serviceAccounts.getAccessToken' denied on resource " +
				"(or it may not exist)."}
	}
	minted := p.MintTime
	if minted.IsZero() {
		minted = time.Now()
	}
	expires := minted.Add(time.Duration(seconds) * time.Second).UTC()
	return map[string]string{"accessToken": token,
		"expireTime": expires.Format(time.RFC3339Nano)}, nil
}

// decodeTokenRequest reads the body of a call. It refuses a field that Google does not know,
// a call with no scope and a call with a delegate.
func decodeTokenRequest(body []byte) (tokenRequest, error) {
	var asked tokenRequest
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&asked); err != nil {
		return tokenRequest{}, Error{Reason: "badRequest",
			Message: "Invalid JSON payload received: " + err.Error()}
	}
	if len(asked.Scope) == 0 {
		return tokenRequest{}, Error{Reason: "badRequest", Message: "Scope required."}
	}
	if len(asked.Delegates) != 0 {
		return tokenRequest{}, Error{Status: http.StatusForbidden, Reason: "forbidden",
			Message: "gcptest: the call names the delegates " +
				strings.Join(asked.Delegates, ", ") + ", and no account of the stand-in " +
				"delegates to another"}
	}
	return asked, nil
}

// tokenLifetime returns the lifetime of a call in seconds: one hour when the call names
// none, as Google gives.
func tokenLifetime(lifetime string) (int, error) {
	if lifetime == "" {
		return maxTokenLifetime, nil
	}
	if !wholeSeconds.MatchString(lifetime) {
		return 0, Error{Reason: "badRequest", Message: "gcptest: the lifetime " +
			strconv.Quote(lifetime) + " is not a whole number of seconds such as \"900s\""}
	}
	seconds, err := strconv.Atoi(strings.TrimSuffix(lifetime, "s"))
	if err != nil || seconds < 1 || seconds > maxTokenLifetime {
		return 0, Error{Reason: "badRequest", Message: "The lifetime " + lifetime +
			" is not valid: it must be between 1s and 3600s"}
	}
	return seconds, nil
}
