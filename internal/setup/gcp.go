package setup

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/gcpauth"
	"github.com/statik/site-reliability-clanker/internal/gcpsurvey"
)

// Google Cloud sign-in statuses.
const (
	gcpWaiting  = "waiting"
	gcpApproved = "approved"
	gcpFailed   = "failed"
)

// errNoGCPInstall refuses the review and the Create of an environment in Google Cloud.
var errNoGCPInstall = userError{"the wizard cannot create the control plane in Google Cloud " +
	"yet: it signs in and chooses the project only"}

// gcpProjectPattern is the form of the ID of a Google Cloud project, with the domain of an
// older project in front.
var gcpProjectPattern = regexp.MustCompile(`^([a-z0-9.-]+:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

// gcpSignIn is a sign-in with Google in this start of the wizard. Its tokens go into the
// store of the sign-in of this machine, not into the state of the wizard.
type gcpSignIn struct {
	login  *gcpauth.Login
	status string
	failed string
}

// GCPView is what the page sees of the Google Cloud sign-in. Email names the person of the
// sign-in that this machine holds, also from an earlier start or from `clanker gcp login`.
type GCPView struct {
	Status string `json:"status,omitempty"`
	// URL is the page of Google where the person signs in, while the sign-in waits.
	URL   string `json:"url,omitempty"`
	Email string `json:"email,omitempty"`
	// Where says where the refresh token is.
	Where string `json:"where"`
	Error string `json:"error,omitempty"`
}

// gcpView returns the view of the Google Cloud sign-in. It reads account.json, never the
// tokens.
func (s *Server) gcpView() GCPView {
	s.mu.Lock()
	current := s.gcp
	view := GCPView{Where: s.google.Secrets.Name()}
	if current != nil {
		view.Status, view.Error = current.status, current.failed
		if current.status == gcpWaiting {
			view.URL = current.login.URL
		}
	}
	s.mu.Unlock()
	if account, err := s.google.Account(); err == nil {
		view.Email = account.Email
	}
	return view
}

// postGCPSignIn starts a sign-in with Google: the page of Google in the browser of the
// person, and a wait for the answer at a loopback address in the background. A new sign-in
// ends one that still waits.
func (s *Server) postGCPSignIn(*http.Request) (any, error) {
	if s.busy() {
		return nil, errBusy
	}
	login, err := s.google.StartLogin(s.baseCtx)
	if err != nil {
		return nil, invalid("%v", err)
	}
	current := &gcpSignIn{login: login, status: gcpWaiting}
	s.mu.Lock()
	if s.gcp != nil && s.gcp.status == gcpWaiting {
		s.gcp.login.Stop()
	}
	s.gcp = current
	s.mu.Unlock()
	if s.cfg.OpenURL != nil {
		s.cfg.OpenURL(login.URL)
	}
	go s.awaitGCP(current)
	return s.gcpView(), nil
}

// awaitGCP waits until the person signs in, refuses, or the sign-in ends.
func (s *Server) awaitGCP(current *gcpSignIn) {
	_, err := current.login.Wait(s.baseCtx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gcp != current {
		return
	}
	if err != nil {
		current.status, current.failed = gcpFailed, err.Error()
		return
	}
	current.status = gcpApproved
}

// getGCPProjects lists the active projects that the person of the sign-in can see.
func (s *Server) getGCPProjects(r *http.Request) (any, error) {
	projects, err := s.gcpProjects(r)
	if err != nil {
		return nil, err
	}
	return map[string]any{"projects": projects}, nil
}

func (s *Server) gcpProjects(r *http.Request) ([]gcpauth.Project, error) {
	source, err := s.google.TokenSource(r.Context())
	if err != nil {
		return nil, gcpError(err)
	}
	projects, err := s.google.Projects(r.Context(), source)
	if err != nil {
		return nil, gcpError(err)
	}
	return projects, nil
}

// gcpError marks a missing or ended sign-in as a need to sign in again.
func gcpError(err error) error {
	if errors.Is(err, gcpauth.ErrNotSignedIn) || errors.Is(err, gcpauth.ErrSignInEnded) {
		return fmt.Errorf("%w: %v", ErrNeedsLogin, err)
	}
	return err
}

// postGCPProject chooses the Google Cloud project of the environment. It must be one that
// the person can see.
func (s *Server) postGCPProject(r *http.Request) (any, error) {
	var body struct{ Project string }
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	project := strings.TrimSpace(body.Project)
	if !gcpProjectPattern.MatchString(project) {
		return nil, invalid("%q is not the ID of a Google Cloud project", project)
	}
	projects, err := s.gcpProjects(r)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(projects, func(p gcpauth.Project) bool { return p.ID == project }) {
		return nil, invalid("you cannot see the project %s with this sign-in: choose one of "+
			"the list", project)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Target != TargetGCP {
		return nil, invalid("choose Google Cloud in the step Where to run first")
	}
	s.state.GCPProject = project
	return s.state, s.save()
}

// keepInstalledAWS refuses Google Cloud while the wizard holds an installation on AWS: the
// wizard keeps one environment, and the AWS one must stay reachable from Done. The caller
// holds the lock.
func (s *Server) keepInstalledAWS(target string) error {
	if target != TargetGCP || s.state.Target != TargetAWS || !s.state.Installed {
		return nil
	}
	return invalid("S.R.C. is installed in the AWS environment %s, and the wizard keeps one "+
		"environment. For Google Cloud, use `clanker gcp login`, or start the wizard with "+
		"another data directory: clanker setup --data DIR", s.state.Env)
}

// gcpClientCheck checks that the OAuth client of S.R.C. is on this machine: the sign-in
// needs it.
func (s *Server) gcpClientCheck() Check {
	check := Check{Name: "OAuth client of S.R.C.", Why: "lets you sign in to Google Cloud"}
	if _, err := s.google.LoadClient(); err != nil {
		check.Detail, check.Fix = "missing or not usable", err.Error()
		return check
	}
	check.OK, check.Detail = true, s.google.ClientPath()
	return check
}

// postGCPSurvey reads the chosen project in a region and returns the report of the survey.
// It changes nothing in the project. With check_model it calls a Claude model on Vertex AI
// once, with one token.
func (s *Server) postGCPSurvey(r *http.Request) (any, error) {
	var body struct {
		Region     string
		CheckModel bool `json:"check_model"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	s.mu.Lock()
	target, project := s.state.Target, s.state.GCPProject
	s.mu.Unlock()
	if target != TargetGCP || project == "" {
		return nil, invalid("choose a Google Cloud project first")
	}
	request := gcpsurvey.Request{Project: project, Region: strings.TrimSpace(body.Region)}
	if body.CheckModel {
		request.Model = gcpsurvey.DefaultModel
	}
	if err := request.Check(); err != nil {
		return nil, invalid("%v", err)
	}
	report, err := s.surveyGCP(r, request)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.GCPRegion = request.Region
	return report, s.save()
}

// surveyGCP runs the survey with the Google Cloud sign-in of this machine.
func (s *Server) surveyGCP(r *http.Request, request gcpsurvey.Request) (gcpsurvey.Report,
	error) {
	source, err := s.google.TokenSource(r.Context())
	if err != nil {
		return gcpsurvey.Report{}, gcpError(err)
	}
	services, err := gcpsurvey.NewServices(r.Context(), source, s.google.Client(source),
		request.Project, s.google.Endpoints.APIs)
	if err != nil {
		return gcpsurvey.Report{}, err
	}
	return gcpsurvey.Survey(r.Context(), services, request)
}
