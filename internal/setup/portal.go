package setup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/statik/site-reliability-clanker/internal/awssso"
)

// The ways to sign in to AWS in the wizard.
const (
	// SignInProfile uses a profile of the AWS configuration on this machine.
	SignInProfile = "profile"
	// SignInPortal is a sign-in with IAM Identity Center in the wizard. Its token and
	// credentials stay in memory.
	SignInPortal = "portal"
	// SignInEnvironment uses the keys in the environment of the wizard.
	SignInEnvironment = "environment"
)

// Portal sign-in statuses.
const (
	portalWaiting  = "waiting"
	portalApproved = "approved"
	portalFailed   = "failed"
)

// portalWait is how long a job waits for the person to sign in again.
const portalWait = 30 * time.Minute

var startURLPattern = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._~/#-]*)?$`)

// portalSignIn is a sign-in with IAM Identity Center in this start of the wizard. Only the
// code, the address of the page that approves it and the status leave the server.
type portalSignIn struct {
	portal        awssso.Portal
	authorization *awssso.Authorization
	token         *awssso.Token
	status        string
	failed        string
}

// PortalView is what the page sees of a sign-in with IAM Identity Center.
type PortalView struct {
	StartURL string `json:"start_url"`
	Region   string `json:"region"`
	Status   string `json:"status"`
	UserCode string `json:"user_code,omitempty"`
	// Verify is the page of the portal that approves the code, with the code in it.
	Verify  string    `json:"verify,omitempty"`
	Expires time.Time `json:"expires"`
	Error   string    `json:"error,omitempty"`
}

func (p *portalSignIn) view() *PortalView {
	if p == nil {
		return nil
	}
	view := &PortalView{StartURL: p.portal.StartURL, Region: p.portal.Region,
		Status: p.status, Error: p.failed}
	if p.status == portalWaiting {
		view.UserCode = p.authorization.UserCode
		view.Verify = p.authorization.VerificationURIComplete
		view.Expires = p.authorization.Expires
	}
	return view
}

// checkStartURL checks the start URL of an access portal before it goes to AWS.
func checkStartURL(text string) error {
	if !startURLPattern.MatchString(text) {
		return invalid("the start URL %q is not the address of an AWS access portal: give "+
			"one such as https://example.awsapps.com/start", text)
	}
	return nil
}

// verifyPage checks the address of the page that approves the code before the wizard opens
// it: an HTTPS page, or a page of this machine for a stand-in of IAM Identity Center.
func verifyPage(address string) error {
	parsed, err := url.Parse(address)
	if err != nil {
		return fmt.Errorf("IAM Identity Center gave the page %q, which is not an address", address)
	}
	local := parsed.Scheme == "http" && (parsed.Hostname() == "127.0.0.1" ||
		parsed.Hostname() == "localhost")
	if (parsed.Scheme != "https" && !local) || parsed.Host == "" {
		return fmt.Errorf("IAM Identity Center gave the page %q, which is not an HTTPS page", address)
	}
	return nil
}

// portals returns the access portals that the AWS configuration of this machine names.
func portals() []awssso.Portal {
	path, err := awssso.ConfigPath()
	if err != nil {
		return []awssso.Portal{}
	}
	found, err := awssso.Configured(path)
	if err != nil {
		return []awssso.Portal{}
	}
	return found
}

// localProfiles returns the profiles of the AWS configuration and credentials files.
func localProfiles() ([]string, error) {
	configPath, err := awssso.ConfigPath()
	if err != nil {
		return nil, err
	}
	credentialsPath, err := awssso.CredentialsPath()
	if err != nil {
		return nil, err
	}
	return awssso.Profiles(configPath, credentialsPath)
}

// postPortal starts a sign-in with IAM Identity Center: the device authorization, the page
// of the portal in the browser, and a wait for the approval in the background.
func (s *Server) postPortal(r *http.Request) (any, error) {
	var body struct {
		StartURL string `json:"start_url"`
		Region   string `json:"region"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	portal := awssso.Portal{StartURL: strings.TrimSpace(body.StartURL),
		Region: strings.TrimSpace(body.Region)}
	if err := checkStartURL(portal.StartURL); err != nil {
		return nil, err
	}
	if !regionPattern.MatchString(portal.Region) {
		return nil, invalid("the region %q of IAM Identity Center is not valid: use a name "+
			"such as us-east-1", portal.Region)
	}
	for _, known := range portals() {
		if known.StartURL == portal.StartURL && known.Region == portal.Region {
			portal.Session = known.Session
		}
	}
	if s.busy() {
		return nil, errBusy
	}
	authorization, err := awssso.Begin(r.Context(), s.portalClients(portal.Region), portal)
	if err != nil {
		return nil, err
	}
	if err := verifyPage(authorization.VerificationURIComplete); err != nil {
		return nil, err
	}
	current := &portalSignIn{portal: portal, authorization: authorization,
		status: portalWaiting}
	s.mu.Lock()
	s.portal = current
	s.mu.Unlock()
	if s.cfg.OpenURL != nil {
		s.cfg.OpenURL(authorization.VerificationURIComplete)
	}
	go s.awaitPortal(current)
	return current.view(), nil
}

// awaitPortal waits until the person approves the sign-in, denies it, or its code ends.
func (s *Server) awaitPortal(current *portalSignIn) {
	token, err := current.authorization.Wait(s.baseCtx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.portal != current {
		return
	}
	if err != nil {
		current.status, current.failed = portalFailed, err.Error()
		return
	}
	current.status, current.token = portalApproved, token
}

// approvedToken returns the token of the sign-in with IAM Identity Center, or why there is
// none.
func (s *Server) approvedToken() (*awssso.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.portal == nil || s.portal.token == nil {
		return nil, invalid("sign in with IAM Identity Center first")
	}
	return s.portal.token, nil
}

// getPortalAccounts lists the accounts of the sign-in with IAM Identity Center.
func (s *Server) getPortalAccounts(r *http.Request) (any, error) {
	token, err := s.approvedToken()
	if err != nil {
		return nil, err
	}
	accounts, err := token.Accounts(r.Context())
	if err != nil {
		return nil, portalError(err)
	}
	return map[string]any{"accounts": accounts}, nil
}

// getPortalRoles lists the roles of an account of the sign-in with IAM Identity Center.
func (s *Server) getPortalRoles(r *http.Request) (any, error) {
	account := r.URL.Query().Get("account")
	if !accountPattern.MatchString(account) {
		return nil, invalid("%q is not the ID of an AWS account", account)
	}
	token, err := s.approvedToken()
	if err != nil {
		return nil, err
	}
	roles, err := token.Roles(r.Context(), account)
	if err != nil {
		return nil, portalError(err)
	}
	return map[string]any{"roles": roles}, nil
}

// portalError marks an ended sign-in as a need to sign in again.
func portalError(err error) error {
	if errors.Is(err, awssso.ErrSignInEnded) {
		return fmt.Errorf("%w: %v", ErrNeedsLogin, err)
	}
	return err
}

// postPortalRole chooses a role of the sign-in with IAM Identity Center: the wizard gets
// its credentials, checks them and works with them from now on. With cache, it also writes
// the token into the cache of the AWS command line.
func (s *Server) postPortalRole(r *http.Request) (any, error) {
	var body struct {
		Account, Role, Region string
		Cache                 bool
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	if !accountPattern.MatchString(body.Account) || strings.TrimSpace(body.Role) == "" {
		return nil, invalid("choose an account and a role")
	}
	token, err := s.approvedToken()
	if err != nil {
		return nil, err
	}
	role, err := s.roleFor(token, body.Account, body.Role)
	if err != nil {
		return nil, err
	}
	if s.busy() {
		return nil, errBusy
	}
	candidate := s.candidate(role, body.Region)
	if err := candidate.Validate(); err != nil {
		return nil, invalid("%v", err)
	}
	identity, err := candidate.WhoAmI(r.Context())
	if err != nil {
		return nil, portalError(err)
	}
	if identity.Account != body.Account {
		return nil, fmt.Errorf("the role %s gave the account %s, not %s", body.Role,
			identity.Account, body.Account)
	}
	if body.Cache {
		if err := s.saveToken(token); err != nil {
			return nil, err
		}
	}
	portal := token.Portal()
	return s.signedInWith(signIn{kind: SignInPortal, keys: role, portal: &portal,
		role: body.Role, region: body.Region}, identity)
}

// cmpRegion returns the region of a sign-in, or the region that answers for the list of the
// regions when the person chose none.
func cmpRegion(region string) string {
	if region == "" {
		return startRegion
	}
	return region
}

// roleFor returns the role of the sign-in. A job that waits for a new sign-in goes on with
// the same role in the same account only.
func (s *Server) roleFor(token *awssso.Token, account, name string) (*awssso.Role, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resume == nil {
		return token.Role(account, name), nil
	}
	held, ok := s.keys.(*awssso.Role)
	if !ok || held.Account != account || held.Name != name {
		return nil, invalid("the installation waits for the role %s in the account %s: "+
			"choose them to go on with it", s.state.Role, s.state.Account)
	}
	held.Use(token)
	return held, nil
}

// saveToken writes the token into the cache of the AWS command line.
func (s *Server) saveToken(token *awssso.Token) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("find the home directory: %w", err)
	}
	_, err = token.Save(home)
	return err
}

// signIn is a sign-in with keys that the person chose.
type signIn struct {
	kind   string
	keys   Keys
	portal *awssso.Portal
	role   string
	region string
}

// signedInWith keeps a sign-in with keys and saves who it is. A job that waits for a new
// sign-in goes on with it instead.
func (s *Server) signedInWith(chosen signIn, identity Identity) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resume != nil {
		close(s.resume)
		s.resume = nil
		return s.state, nil
	}
	// The same account and region after a new start of the wizard keep the choices of the
	// steps after the sign-in: the keys were only gone from memory.
	same := s.state.SignIn == chosen.kind && s.state.Account == identity.Account &&
		s.state.Region == chosen.region
	s.keys = chosen.keys
	s.state.SignIn, s.state.Profile, s.state.Region = chosen.kind, "", chosen.region
	s.state.Portal, s.state.Role = chosen.portal, chosen.role
	s.state.Account, s.state.Principal = identity.Account, RoleOf(identity.Arn)
	if !same {
		s.review, s.found = nil, nil
		s.clearPlacement()
		s.clearBedrock()
	}
	return s.state, s.save()
}

// errSignInLost says that the wizard knows the account but holds no sign-in for it: the
// keys of a sign-in with IAM Identity Center or of the environment are gone after a new
// start of the wizard.
var errSignInLost = fmt.Errorf("%w: sign in to AWS again in the step Sign in. The wizard "+
	"keeps a sign-in with IAM Identity Center or with keys in memory only", ErrNeedsLogin)

// signInLost reports whether the wizard knows the account but holds no sign-in for it. The
// caller holds the lock.
func (s *Server) signInLost() bool {
	return s.state.Account != "" && !s.signedIn()
}

// signInWithEnvironment signs in with the keys of the environment of the wizard.
func (s *Server) signInWithEnvironment(ctx context.Context, region string) (any, error) {
	keys, found := KeysFromEnvironment()
	if !found {
		return nil, invalid("the environment of the wizard has no AWS keys: start it with " +
			"AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, or choose another way to sign in")
	}
	candidate := s.candidate(keys, region)
	if err := candidate.Validate(); err != nil {
		return nil, invalid("%v", err)
	}
	identity, err := candidate.WhoAmI(ctx)
	if err != nil {
		return nil, err
	}
	return s.signedInWith(signIn{kind: SignInEnvironment, keys: keys, region: region}, identity)
}

// candidate returns the session of a sign-in with keys that the wizard checks before it
// keeps it.
func (s *Server) candidate(keys Keys, region string) AWS {
	s.mu.Lock()
	defer s.mu.Unlock()
	return AWS{Keys: keys, Region: cmpRegion(region), Env: s.state.Env, Run: s.cfg.CLI,
		SDK: s.sdk}
}

// waiting reports whether a job waits for a new sign-in.
func (s *Server) waiting() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resume != nil
}

// busy reports whether a job runs that does not wait for a new sign-in: the sign-in cannot
// change under it.
func (s *Server) busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.job != nil && s.job.view().Status == "running" && s.resume == nil
}

// portalClients returns the clients of IAM Identity Center in a region.
func (s *Server) portalClients(region string) awssso.Clients {
	if s.cfg.Portal != nil {
		return s.cfg.Portal(region)
	}
	return awssso.NewClients(region)
}

// signedIn reports whether the wizard holds a sign-in that works: a profile, or keys in
// memory. The keys of IAM Identity Center are gone after a new start of the wizard.
func (s *Server) signedIn() bool {
	if s.state.Account == "" {
		return false
	}
	if s.state.SignIn == "" || s.state.SignIn == SignInProfile {
		return s.state.Profile != ""
	}
	return s.keys != nil
}

// waitForSignIn returns the function of a job that waits until the person signs in again,
// for the report of the installer. The keys of the environment cannot be renewed here.
func (s *Server) waitForSignIn(current *job) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		s.mu.Lock()
		kind := s.state.SignIn
		if kind == "" {
			kind = SignInProfile
		}
		if kind == SignInEnvironment {
			s.mu.Unlock()
			return fmt.Errorf("%w: the keys of the environment of the wizard ended. Start "+
				"the wizard again with new keys, then choose Create again", ErrNeedsLogin)
		}
		ready := make(chan struct{})
		s.resume = ready
		s.mu.Unlock()
		current.waitFor(kind)
		defer current.waitFor("")
		defer s.stopWaiting(ready)
		select {
		case <-ready:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(portalWait):
			return fmt.Errorf("%w: nobody signed in again in %s", ErrNeedsLogin, portalWait)
		}
	}
}

// stopWaiting forgets the wait of a job that ended without a new sign-in.
func (s *Server) stopWaiting(ready chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resume == ready {
		s.resume = nil
	}
}

// postResume goes on with a job that waits for a new sign-in of a profile, once the
// profile works again: the person signed in with the tool of the profile.
func (s *Server) postResume(r *http.Request) (any, error) {
	s.mu.Lock()
	session, waiting := s.aws(), s.resume != nil
	s.mu.Unlock()
	if !waiting {
		return nil, invalid("no step waits for a sign-in")
	}
	if _, err := session.WhoAmI(r.Context()); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resume != nil {
		close(s.resume)
		s.resume = nil
	}
	return map[string]bool{"resumed": true}, nil
}
