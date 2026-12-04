package setup

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// localCreates lists what the local target adds to this machine.
func (s *Server) localCreates() []Change {
	return []Change{
		{"Add", "PostgreSQL for the control plane, in Docker", "container"},
		{"Add", "A Kubernetes cluster in Docker", "kind"},
		{"Add", "An image registry in Docker", "registry"},
		{"Add", "PostgreSQL in the cluster", "CloudNativePG"},
		{"Add", "A shared file system in the cluster", "NFS provisioner"},
		{"Add", "A gateway on localhost:8088", "Envoy Gateway"},
		{"Add", "The applications " + strings.Join(s.packTitles(), ", "), "Helm releases"},
	}
}

// packTitles returns the titles of the packs that the local target starts with.
func (s *Server) packTitles() []string {
	titles := []string{}
	for _, name := range s.chosenPacks() {
		for _, choice := range s.cfg.Packs {
			if choice.Name == name {
				titles = append(titles, choice.Title)
			}
		}
	}
	return titles
}

// chosenPacks returns the packs that the person chose, or the first pack of the catalog.
func (s *Server) chosenPacks() []string {
	if len(s.state.Packs) > 0 || len(s.cfg.Packs) == 0 {
		return s.state.Packs
	}
	return []string{s.cfg.Packs[0].Name}
}

// packsFor checks the packs that a person chose for the local target: one or more of the
// catalog, each once. None chosen is the first pack of the catalog.
func (s *Server) packsFor(chosen []string) ([]string, error) {
	if len(chosen) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	for _, name := range chosen {
		known := slices.ContainsFunc(s.cfg.Packs, func(c PackChoice) bool { return c.Name == name })
		if !known || seen[name] {
			return nil, invalid("the application %q is not one that this wizard offers, or it "+
				"is chosen twice", name)
		}
		seen[name] = true
	}
	return chosen, nil
}

// getState returns the state of the wizard. review holds the lines of the last review, each
// with an action: Add and Continue for a first installation; Build, Replace, Change, Keep
// and Add for a run on an installation on AWS that exists, which the record of the
// installer shows. upgrade says that the review is of such a run: the page names its
// button Apply changes, not Create.
//
// dashboard_url and dashboard_up describe the control plane of the target. For AWS they
// describe the control plane that the installer made, once the installation ended: its
// address, and whether its /healthz answers from this machine through the private path
// into the network, with no AWS sign-in. dashboard_version is then the release that it
// names on /healthz, or "", and dashboard_error says why it does not answer. The wizard
// keeps the answer for a few seconds; ?fresh=1 checks again. Before the installation
// ends, the URL is empty. For any other target they describe the control plane on this
// machine. final_snapshot is the price of the final snapshot of the database that Remove
// offers.
func (s *Server) getState(r *http.Request) (any, error) {
	s.mu.Lock()
	state, review, current, preflight := s.state, s.review, s.job, s.preflight
	keyHeld, signedIn, portal := s.key != "", s.signedIn(), s.portal.view()
	s.mu.Unlock()
	dashboard := s.dashboard(r.Context(), state, r.URL.Query().Get("fresh") == "1")
	// A file that cannot be read gives no network here: the choice of the network reads it
	// again and reports the error.
	used, _ := s.usedPlace(state)
	return map[string]any{
		"version":           s.cfg.Version,
		"packs":             s.cfg.Packs,
		"release_build":     s.cfg.Release != nil,
		"core_version":      s.runningCore(state),
		"state":             state,
		"review":            review,
		"upgrade":           upgrades(review),
		"job":               current.view(),
		"key_held":          keyHeld,
		"dashboard_url":     dashboard.URL,
		"dashboard_up":      dashboard.Up,
		"dashboard_version": dashboard.Version,
		"dashboard_error":   dashboard.Error,
		"aws_plan":          s.awsPlan(state),
		"preflight":         preflight,
		"install_steps":     InstallSteps,
		"in_app":            s.cfg.InApp,
		"default_region":    cmp.Or(s.cfg.Region, state.Region),
		"signed_in":         signedIn,
		"portal":            portal,
		"final_snapshot":    finalSnapshotPrice(),
		"used_place":        used,
		"gcp":               s.gcpView(),
	}, nil
}

// runningCore returns the release of the core on AWS that the record of the environment
// shows, or "". A record that cannot be read gives "" here: the review reads it again and
// reports the error.
func (s *Server) runningCore(state State) string {
	if state.Target != TargetAWS || state.Env == "" {
		return ""
	}
	home, err := s.installer.home(state.Env)
	if err != nil {
		return ""
	}
	record, err := readRecord(home.record())
	if err != nil {
		return ""
	}
	return record.runningRelease()
}

func (s *Server) getChecks(r *http.Request) (any, error) {
	target := r.URL.Query().Get("target")
	checks, err := Checks(target)
	if err != nil {
		return nil, invalid("%v", err)
	}
	// A release build checks the programs of a build from a checkout only when the person
	// chooses that build, in the step Names and tags.
	switch target {
	case TargetAWS:
		checks = InstallChecks(s.cfg.Release == nil, s.installer.opentofu())
	case TargetGCP:
		checks = append(checks, s.gcpClientCheck())
	}
	return map[string]any{"checks": checks, "ready": len(Missing(checks)) == 0}, nil
}

// targetRequest is the body of a choice of the target.
type targetRequest struct {
	Target, Env, Operator string
	T3Approvers           int      `json:"t3_approvers"`
	Packs                 []string `json:"packs"`
}

// targetChoice is a checked choice of the target: the environment, the person who sets it
// up, the number of people who approve a change of tier T3, and the packs of a new local
// environment.
type targetChoice struct {
	target, env, operator string
	approvers             int
	packs                 []string
}

func (s *Server) postTarget(r *http.Request) (any, error) {
	var body targetRequest
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	choice, err := s.checkTarget(body)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Deployed && (s.state.Target != choice.target || s.state.Env != choice.env) {
		return nil, invalid("the environment %s on %s is already set up. Remove it before "+
			"you set up another", s.state.Env, s.state.Target)
	}
	if err := s.keepInstalledAWS(choice.target); err != nil {
		return nil, err
	}
	s.chooseTarget(choice)
	s.review = nil
	return s.state, s.save()
}

// checkTarget checks a choice of the target. The local target is always the environment
// local.
func (s *Server) checkTarget(body targetRequest) (targetChoice, error) {
	if !slices.Contains([]string{TargetLocal, TargetAWS, TargetGCP}, body.Target) {
		return targetChoice{}, invalid("target %q does not exist: use %s, %s or %s",
			body.Target, TargetLocal, TargetAWS, TargetGCP)
	}
	if body.Target == TargetLocal {
		body.Env = "local"
	}
	if !envNamePattern.MatchString(body.Env) {
		return targetChoice{}, invalid("the environment name %q is not valid: use 3 to 24 "+
			"lowercase letters, digits or hyphens, and start with a letter", body.Env)
	}
	operator, err := operatorFor(body.Target, body.Operator)
	if err != nil {
		return targetChoice{}, err
	}
	approvers, err := t3ApproversFor(body.T3Approvers)
	if err != nil {
		return targetChoice{}, invalid("%v", err)
	}
	packs, err := s.packsFor(body.Packs)
	if err != nil {
		return targetChoice{}, err
	}
	return targetChoice{target: body.Target, env: body.Env, operator: operator,
		approvers: approvers, packs: packs}, nil
}

// chooseTarget records a checked choice of the target. The caller holds the lock. The
// users and the approvals of an environment that exists do not change here: its runbooks
// repository holds the number of approvers since its first start.
func (s *Server) chooseTarget(choice targetChoice) {
	s.state.Target, s.state.Env = choice.target, choice.env
	if s.state.Deployed {
		return
	}
	s.state.Operator = choice.operator
	if choice.target != TargetAWS || !s.state.Installed {
		s.state.T3Approvers = choice.approvers
	}
	// Only the local target starts with the packs of a person. On AWS the core starts with
	// the pack that it carries in apps.
	if choice.target == TargetLocal {
		s.state.Packs = choice.packs
	}
}

// DefaultT3Approvers is the number of people who must approve a change of tier T3 when
// the person who sets up an environment does not choose: one person approves alone.
const DefaultT3Approvers = 1

// t3ApproversFor checks the number of people who must approve a change of tier T3. Zero
// is no choice and gives the default.
func t3ApproversFor(value int) (int, error) {
	switch value {
	case 0:
		return DefaultT3Approvers, nil
	case 1, 2:
		return value, nil
	default:
		return 0, fmt.Errorf("%d people cannot approve a high-risk (T3) change: choose 1 or 2",
			value)
	}
}

// operatorFor returns the name of the person who sets up the target. Only the local
// target needs it: on a cloud a person signs in.
func operatorFor(target, name string) (string, error) {
	if target != TargetLocal {
		return "", nil
	}
	name = strings.Join(strings.Fields(name), " ")
	if utf8.RuneCountInString(name) > 60 || !strings.ContainsFunc(name, unicode.IsLetter) {
		return "", invalid("give your name, in at most 60 characters. The dashboard " +
			"shows it when you approve a change")
	}
	return name, nil
}

// postModel records which language model the control plane uses: a hosted key, the model
// on this machine, or Amazon Bedrock in the account of the AWS target. The model on this
// machine needs a job, which downloads it when Ollama does not hold it. Bedrock needs a
// job, which calls each model once.
func (s *Server) postModel(r *http.Request) (any, error) {
	var body struct {
		Choice, Key string
		Models      map[string]string
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	switch body.Choice {
	case ModelBedrock:
		err := s.chooseBedrock(body.Models)
		return map[string]bool{"started": err == nil}, err
	case ModelHosted:
		key := strings.TrimSpace(body.Key)
		if len(key) < 20 || strings.ContainsAny(key, " \t\r\n\"'") {
			return nil, invalid("this does not look like an API key: paste the key alone, " +
				"with no quotes or spaces")
		}
		return map[string]bool{"started": false}, s.chooseModel(ModelHosted, key)
	case ModelLocal:
		s.mu.Lock()
		target := s.state.Target
		s.mu.Unlock()
		if target != TargetLocal {
			return nil, invalid("a control plane in the cloud cannot reach a model on this " +
				"machine: use a hosted key")
		}
		err := s.start("model", s.prepareLocalModel)
		return map[string]bool{"started": err == nil}, err
	default:
		return nil, invalid("the choice %q does not exist: use %s, %s or %s", body.Choice,
			ModelHosted, ModelLocal, ModelBedrock)
	}
}

// getProfiles lists the ways to sign in: the profiles of the AWS configuration and
// credentials files, the access portals that the AWS configuration names, and whether the
// environment has keys. It needs no AWS command line.
func (s *Server) getProfiles(*http.Request) (any, error) {
	profiles, err := localProfiles()
	if err != nil {
		return nil, err
	}
	_, environment := KeysFromEnvironment()
	return map[string]any{"profiles": profiles, "portals": portals(),
		"environment": environment}, nil
}

// postSignIn signs in with a profile of the AWS configuration, or with the keys of the
// environment of the wizard when the way is SignInEnvironment.
func (s *Server) postSignIn(r *http.Request) (any, error) {
	var body struct{ Profile, Region, Way string }
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	if s.busy() || s.waiting() {
		return nil, errBusy
	}
	if body.Way == SignInEnvironment {
		return s.signInWithEnvironment(r.Context(), body.Region)
	}
	s.mu.Lock()
	candidate := s.aws()
	s.mu.Unlock()
	// Without a region the survey of the next step finds the region that is in use.
	candidate.Profile, candidate.Keys, candidate.Region = body.Profile, nil, cmpRegion(body.Region)
	if err := candidate.Validate(); err != nil {
		return nil, invalid("%v", err)
	}
	identity, err := candidate.WhoAmI(r.Context())
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keepChoicesFor(identity.Account, body.Region)
	s.keys = nil
	s.state.SignIn, s.state.Portal, s.state.Role = SignInProfile, nil, ""
	s.state.Profile, s.state.Region = body.Profile, body.Region
	s.state.Account, s.state.Principal = identity.Account, RoleOf(identity.Arn)
	return s.state, s.save()
}

// keepChoicesFor keeps the choices of the steps after the sign-in when a new sign-in, in any
// way, reaches the account and the region of the saved choices: the network, the model and
// the review belong to the account and the region, not to the way of signing in. A person
// whose session ended signs in again, or in another way, and goes on. Another account or
// region clears them. The caller holds the lock.
func (s *Server) keepChoicesFor(account, region string) {
	if s.state.Account == account && s.state.Region == region {
		return
	}
	s.review, s.found = nil, nil
	s.clearPlacement()
	s.clearBedrock()
}

func (s *Server) postLogin(r *http.Request) (any, error) {
	var body struct{ Profile, Region string }
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	s.mu.Lock()
	candidate, waiting, current := s.aws(), s.resume != nil, s.job
	s.mu.Unlock()
	candidate.Profile, candidate.Region = body.Profile, body.Region
	if body.Region == "" {
		candidate.Region = startRegion
	}
	if err := candidate.Validate(); err != nil {
		return nil, invalid("%v", err)
	}
	if waiting {
		return s.loginWhileWaiting(current, candidate.Profile)
	}
	err := s.start("login", func(ctx context.Context, log func(string)) error {
		return s.loginProfile(ctx, candidate.Profile, log)
	})
	return map[string]bool{"started": err == nil}, err
}

// postReview makes the list of the review. For this machine it is the list of the parts
// that the control plane plans. For AWS the plan is a part of the state, and the review
// checks the account: its free addresses, its quotas and the names of the run.
func (s *Server) postReview(r *http.Request) (any, error) {
	s.mu.Lock()
	state := s.state
	s.mu.Unlock()
	if state.Target == TargetAWS {
		return s.reviewAWS(r.Context(), state)
	}
	if state.Target == TargetGCP {
		return s.reviewGCP(state)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if state.Target != TargetLocal {
		return nil, invalid("choose where to run before the review")
	}
	s.review = s.localCreates()
	return map[string]bool{"started": false}, nil
}

// postDeploy starts the control plane on this machine, or the installer on AWS. The person
// pressed the button of the review.
func (s *Server) postDeploy(r *http.Request) (any, error) {
	var body struct {
		Downgrade bool `json:"downgrade"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &body); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	state, reviewed := s.state, len(s.review) > 0
	s.mu.Unlock()
	if state.Target == TargetAWS {
		err := s.deployAWS(state, reviewed, body.Downgrade)
		return map[string]bool{"started": err == nil}, err
	}
	if state.Target == TargetGCP {
		err := s.deployGCP(state, reviewed)
		return map[string]bool{"started": err == nil}, err
	}
	// A control plane that was set up before is only started again: nothing new is
	// created, so there is nothing to review.
	if !reviewed && !state.Deployed {
		return nil, invalid("review what will be created before you create it")
	}
	if state.KeyChoice == "" {
		return nil, invalid("choose a language model before you start the control plane")
	}
	err := s.start("deploy", s.deployLocal)
	return map[string]bool{"started": err == nil}, err
}

func (s *Server) deployLocal(ctx context.Context, log func(string)) error {
	checks, err := Checks(TargetLocal)
	if err != nil {
		return err
	}
	if missing := Missing(checks); len(missing) > 0 {
		return fmt.Errorf("this machine is not ready: %s", strings.Join(missing, ", "))
	}
	s.mu.Lock()
	key, env, choice, chosen := s.key, s.state.Env, s.state.KeyChoice, s.modelChosen
	operator, approvers, packs := s.state.Operator, s.state.T3Approvers, s.chosenPacks()
	s.mu.Unlock()
	if chosen {
		if err := s.saveModelSettings(choice, key); err != nil {
			return err
		}
		log(modelSaved[choice])
	}
	if s.dashboardUp(ctx) {
		log("The control plane already runs on this machine.")
	} else {
		log("Starting the control plane on this machine.")
		if err := s.cfg.StartLocal(ctx, env, operator, approvers, packs); err != nil {
			return err
		}
		if err := s.waitDashboard(ctx, 2*time.Minute); err != nil {
			return err
		}
	}
	log("The control plane runs. It planned the first deployment and waits for approval.")
	return s.markDeployed()
}

// modelSaved says what the start of the control plane wrote for each choice.
var modelSaved = map[string]string{
	ModelHosted: "The model key is saved on this machine, readable only by you.",
	ModelLocal:  "The control plane is set to use the model on this machine.",
}

func (s *Server) markDeployed() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Deployed = true
	s.key, s.modelChosen = "", false
	return s.save()
}
