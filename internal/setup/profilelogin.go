package setup

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/statik/site-reliability-clanker/internal/awssso"
)

// loginTimeout is how long the sign-in of a profile waits for the approval on the portal.
const loginTimeout = 5 * time.Minute

// loginProfile signs a profile of IAM Identity Center in, as `aws sso login --profile`
// does: a device authorization on the access portal of the profile, which the person
// approves in the browser, and the token in the cache of the AWS command line and the AWS
// SDKs, where the profile finds it.
func (s *Server) loginProfile(ctx context.Context, profile string, log func(string)) error {
	ctx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	configPath, err := awssso.ConfigPath()
	if err != nil {
		return err
	}
	portal, found, err := awssso.ProfilePortal(configPath, profile)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the profile %s does not sign in with IAM Identity Center. If it "+
			"gets its credentials from another tool, sign in with that tool and choose "+
			"\"Sign in\" again", profile)
	}
	authorization, err := awssso.Begin(ctx, s.portalClients(portal.Region), portal)
	if err != nil {
		return fmt.Errorf("start the sign-in of the profile %s: %w", profile, err)
	}
	log(fmt.Sprintf("Approve the sign-in at %s with the code %s.",
		authorization.VerificationURI, authorization.UserCode))
	if s.cfg.OpenURL != nil {
		s.cfg.OpenURL(authorization.VerificationURIComplete)
	}
	token, err := authorization.Wait(ctx)
	if err != nil {
		return fmt.Errorf("the sign-in of the profile %s: %w", profile, err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("find the home directory: %w", err)
	}
	if _, err := token.Save(home); err != nil {
		return err
	}
	s.sdk.forget(profile)
	return nil
}

// loginWhileWaiting signs the profile of the session in again while a step of Create or
// Remove waits for a new sign-in. It is no job of its own: the code to approve goes into
// the log of the waiting step, and the step goes on when the person presses Continue.
func (s *Server) loginWhileWaiting(current *job, profile string) (any, error) {
	s.mu.Lock()
	session := s.state.Profile
	s.mu.Unlock()
	if profile != session {
		return nil, invalid("the step waits for a new sign-in of the profile %q, not of %q",
			session, profile)
	}
	go func() {
		if err := s.loginProfile(s.baseCtx, profile, current.log); err != nil {
			current.log(fmt.Sprintf("The sign-in of the profile %s failed: %v", profile, err))
			return
		}
		current.log(fmt.Sprintf("The profile %s is signed in. Press Continue.", profile))
	}()
	return map[string]bool{"started": true}, nil
}
