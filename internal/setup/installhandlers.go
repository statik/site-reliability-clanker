package setup

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
)

// AWSDetails is what the step "Names and tags" shows: the zones of the account, what a dry
// run of a launch says about the required tags, the effective tag policy of the account,
// and the values of home.tfvars that are not private.
type AWSDetails struct {
	Zones       []Zone      `json:"zones"`
	ZonesError  string      `json:"zones_error,omitempty"`
	Launch      LaunchCheck `json:"launch"`
	LaunchError string      `json:"launch_error,omitempty"`
	TagPolicy   TagPolicy   `json:"tag_policy"`
	// SavedZone, SavedTagKeys and SavedModelKey come from home.tfvars. The values of the
	// tags and the key stay in the file.
	SavedZone     string   `json:"saved_zone"`
	SavedTagKeys  []string `json:"saved_tag_keys"`
	SavedModelKey bool     `json:"saved_model_key"`
	// Release is the release of this binary, which a run deploys unless FromCheckout, or
	// "" for a development build, which builds from Checkout.
	Release      string `json:"release"`
	FromCheckout bool   `json:"from_checkout"`
	Checkout     string `json:"checkout"`
	Nanos        string `json:"nanos"`
	Directory    string `json:"directory"`
	// DatabaseClasses are the classes of the database with their prices, and
	// SavedDatabaseClass the class of home.tfvars, or "". DatabaseStorage is the storage of
	// the database and the limit of its growth, with their prices.
	DatabaseClasses    []DatabaseClass `json:"database_classes"`
	SavedDatabaseClass string          `json:"saved_database_class"`
	DatabaseStorage    DatabaseStorage `json:"database_storage"`
	// SavedBackupDays is the number of days of backups of home.tfvars, or 0, and
	// SavedMultiAZ its choice of a standby in a second zone, or nil without home.tfvars.
	SavedBackupDays int   `json:"saved_backup_days"`
	SavedMultiAZ    *bool `json:"saved_multi_az"`
}

// checkoutOf returns the checkout that a run of the state builds from, or "" when the run
// deploys the release of this binary. A development build always builds from the checkout.
func (s *Server) checkoutOf(state State) string {
	if s.cfg.Release != nil && !state.FromCheckout {
		return ""
	}
	return state.Source
}

// programRelease returns the release of this binary, or "" for a development build.
func (s *Server) programRelease() string {
	if s.cfg.Release == nil {
		return ""
	}
	return s.cfg.Release.Version
}

// deploysRelease returns the release of this binary when a run of the state deploys it,
// or "" for a build from a checkout.
func (s *Server) deploysRelease(state State) string {
	if state.FromCheckout {
		return ""
	}
	return s.programRelease()
}

// knowsRun reports whether the review knows what a run of the state deploys: the release
// of this binary, or a checkout.
func (s *Server) knowsRun(state State) bool {
	return s.checkoutOf(state) != "" || s.deploysRelease(state) != ""
}

// awsPlan returns the plan for the choices of the state and what the run deploys. Without
// a chosen class, days of backups or standby of the database it shows those of home.tfvars,
// which the run keeps. A
// home.tfvars that cannot be read shows the default here; the review reads it again and
// reports the error.
func (s *Server) awsPlan(state State) *AWSPlan {
	if (state.DatabaseClass == "" || state.BackupDays == 0 || state.MultiAZ == nil) &&
		state.Env != "" {
		if saved, _, err := s.installer.Defaults(state.Env); err == nil {
			state.DatabaseClass = cmp.Or(state.DatabaseClass, saved.DatabaseClass)
			state.BackupDays = cmp.Or(state.BackupDays, saved.BackupDays)
			state.MultiAZ = cmp.Or(state.MultiAZ, &saved.MultiAZ)
		}
	}
	return awsPlan(state, s.deploysRelease(state))
}

// placedAccount returns the session of the state, or why the step cannot run yet.
func (s *Server) placedAccount() (AWS, State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.state
	if state.Target != TargetAWS || state.Account == "" {
		return AWS{}, state, invalid("sign in to AWS first")
	}
	if s.signInLost() {
		return AWS{}, state, errSignInLost
	}
	if state.PlaceMode != PlaceExisting || len(state.Subnets) == 0 {
		return AWS{}, state, invalid("choose a network that exists first: the installer " +
			"does not create a network")
	}
	return s.aws(), state, nil
}

// getDetails reads the zones and makes a dry run of a launch. It changes nothing.
func (s *Server) getDetails(r *http.Request) (any, error) {
	account, state, err := s.placedAccount()
	if err != nil {
		return nil, err
	}
	details := AWSDetails{Zones: []Zone{}, Checkout: state.Source, Nanos: state.Nanos,
		SavedTagKeys: []string{}, Release: s.programRelease(), FromCheckout: state.FromCheckout,
		DatabaseClasses: DatabaseClasses(), DatabaseStorage: databaseStorage()}
	if details.Checkout == "" {
		details.Checkout = s.cfg.Checkout
	}
	if details.Nanos == "" {
		details.Nanos = releaseNanos(s.cfg.Release)
	}
	if details.Zones, err = account.Zones(r.Context()); err != nil {
		details.ZonesError = err.Error()
	}
	if details.Launch, err = account.CheckLaunch(r.Context(), state.Account,
		state.Subnets[0], nil); err != nil {
		details.LaunchError = err.Error()
	}
	if details.Launch.RequiredTags == nil {
		details.Launch.RequiredTags = []string{}
	}
	details.TagPolicy = account.TagPolicy(r.Context())
	saved, exists, err := s.installer.Defaults(state.Env)
	if err != nil {
		return nil, err
	}
	details.SavedZone, details.SavedModelKey = saved.ZoneID, saved.ModelKey != ""
	details.SavedDatabaseClass, details.SavedBackupDays = saved.DatabaseClass, saved.BackupDays
	if exists {
		details.SavedMultiAZ = &saved.MultiAZ
	}
	details.SavedTagKeys = append(details.SavedTagKeys, slices.Sorted(maps.Keys(saved.Tags))...)
	details.Directory, err = s.installer.Directory(state.Env)
	return details, err
}

// postDetails records the zone, the required tags, the checkout, the kernel and the class
// of the database. The values of the tags stay in memory until the installer writes them to
// home.tfvars. A release build deploys its release unless the person chooses the build from
// a checkout, for development; a development build always needs the checkout. No class
// keeps the class of home.tfvars.
func (s *Server) postDetails(r *http.Request) (any, error) {
	var body struct {
		ZoneID        string            `json:"zone_id"`
		Tags          map[string]string `json:"tags"`
		FromCheckout  bool              `json:"from_checkout"`
		Checkout      string            `json:"checkout"`
		Nanos         string            `json:"nanos"`
		DatabaseClass string            `json:"database_class"`
		BackupDays    int               `json:"backup_days"`
		MultiAZ       *bool             `json:"multi_az"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	if err := checkDatabaseChoice(body.DatabaseClass, body.BackupDays); err != nil {
		return nil, invalid("%v", err)
	}
	account, state, err := s.placedAccount()
	if err != nil {
		return nil, err
	}
	zone, err := account.PublicZone(r.Context(), body.ZoneID)
	if err != nil {
		return nil, invalid("%v", err)
	}
	if !zone.Delegated {
		return nil, invalid("the zone %s (%s) cannot hold the names: %s", zone.Name, zone.ID,
			zone.Reason)
	}
	tags, err := s.checkTags(r.Context(), account, state.Env, body.Tags)
	if err != nil {
		return nil, err
	}
	source, fromCheckout, err := s.chosenCheckout(state, body.Checkout, body.FromCheckout)
	if err != nil {
		return nil, err
	}
	nanos, err := s.chosenNanos(body.Nanos, fromCheckout)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.ZoneID, s.state.ZoneName = zone.ID, zone.Name
	s.state.TagKeys = slices.Sorted(maps.Keys(tags))
	s.state.Source, s.state.FromCheckout, s.state.Nanos = source, fromCheckout, nanos
	s.state.DatabaseClass, s.state.BackupDays = body.DatabaseClass, body.BackupDays
	s.state.MultiAZ = body.MultiAZ
	s.tags = tags
	s.review = nil
	return s.state, s.save()
}

// chosenCheckout returns the checkout to keep in the state and whether the person chose to
// build from it although this binary is a release. A run that deploys the release keeps
// the saved checkout for the field and checks nothing. A build from a checkout needs a
// checkout, and on a release build the programs of that build, which the step "Check this
// machine" did not check.
func (s *Server) chosenCheckout(state State, dir string, chosen bool) (string, bool, error) {
	version := s.programRelease()
	if version != "" && !chosen {
		return state.Source, false, nil
	}
	source, err := openCheckout(dir)
	if err != nil {
		return "", false, invalid("%v", err)
	}
	if version == "" {
		return source.dir, false, nil
	}
	if missing := Missing(CheckoutChecks()); len(missing) > 0 {
		return "", false, invalid("a build from a checkout needs %s on this machine. Install "+
			"them, or deploy the release %s of this app", strings.Join(missing, ", "), version)
	}
	return source.dir, true, nil
}

// chosenNanos checks the kernel of the form and returns the one to keep in the state: ""
// for the kernel of the release, so that a later release with another kernel takes its own.
// A release build that deploys its release with another kernel makes the image with ops,
// which the step "Check this machine" did not check.
func (s *Server) chosenNanos(nanos string, fromCheckout bool) (string, error) {
	kernel := releaseNanos(s.cfg.Release)
	if nanos == "" || nanos == kernel {
		return "", nil
	}
	if !nanosVersionPattern.MatchString(nanos) {
		return "", invalid("the Nanos version %q is not valid: use the version of a release, "+
			"for example %s", nanos, kernel)
	}
	if s.cfg.Release != nil && !fromCheckout && !opsCheck().OK {
		return "", invalid("the release %s brings its image of the core with Nanos %s. Another "+
			"kernel needs ops on this machine to make the image: install it from "+
			"https://ops.city, or keep Nanos %s", s.cfg.Release.Version, kernel, kernel)
	}
	return nanos, nil
}

// checkTags checks the keys and the values of the required tags, also against the tag
// policy of the organization. An empty value keeps the value of home.tfvars, which must then
// have one, and which the policy checks too.
func (s *Server) checkTags(ctx context.Context, account AWS, env string,
	tags map[string]string) (map[string]string, error) {
	saved, _, err := s.installer.Defaults(env)
	if err != nil {
		return nil, err
	}
	kept, values := map[string]string{}, map[string]string{}
	for key, value := range tags {
		key = strings.TrimSpace(key)
		if key == "" || len(key) > 128 {
			return nil, invalid("a tag has no key, or a key longer than 128 characters")
		}
		if value == "" && saved.Tags[key] == "" {
			return nil, invalid("give a value for the tag %s", key)
		}
		kept[key], values[key] = value, cmp.Or(value, saved.Tags[key])
	}
	if refused, _ := account.TagPolicy(ctx).Check(values); len(refused) > 0 {
		return nil, invalid("%s", strings.Join(refused, "; "))
	}
	return kept, nil
}

// installInput is the input of the installer from the choices of the wizard.
func (s *Server) installInput() InstallInput {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.state
	session := s.aws()
	in := InstallInput{Env: state.Env, Profile: session.Profile, Keys: session.Keys,
		Region: state.Region, Network: state.Network, Subnets: state.Subnets,
		RouterGroup: state.RouterGroup, AccessCIDRs: append([]string{}, state.AccessCIDRs...),
		ZoneID: state.ZoneID, Tags: maps.Clone(s.tags), ModelKey: s.key, Nanos: state.Nanos,
		Source: s.checkoutOf(state), T3Approvers: state.T3Approvers, Downgrade: s.downgrade,
		DatabaseClass: state.DatabaseClass, BackupDays: state.BackupDays, MultiAZ: state.MultiAZ}
	switch state.KeyChoice {
	case ModelBedrock:
		in.ModelProvider, in.BedrockModels = ProviderBedrock, maps.Clone(state.BedrockModels)
	case ModelHosted:
		in.ModelProvider = ProviderOpenRouter
	}
	return in
}

// reviewAWS makes the review of AWS and, once the choices are complete, the preflight of
// the account. For a first installation the review lists what the installer creates. When
// the record of the environment shows a finished installation, it says what the run
// builds, replaces, changes and keeps, from this machine alone. It reads the account
// without the lock, so that the page can poll meanwhile.
func (s *Server) reviewAWS(ctx context.Context, state State) (any, error) {
	if state.Account == "" {
		return nil, invalid("sign in to AWS before the review")
	}
	s.mu.Lock()
	lost := s.signInLost()
	s.mu.Unlock()
	if lost {
		return nil, errSignInLost
	}
	plan := s.awsPlan(state)
	if plan == nil {
		return nil, invalid("choose the network of the control plane before the review")
	}
	home, err := s.installer.home(state.Env)
	if err != nil {
		return nil, err
	}
	record, err := readRecord(home.record())
	if err != nil {
		return nil, err
	}
	facts := runFacts{record: record}
	var preflight *Preflight
	if len(plan.Blocked) == 0 {
		s.mu.Lock()
		account := s.aws()
		s.mu.Unlock()
		found, err := account.preflight(ctx, preflightInput{env: state.Env,
			account: state.Account, subnets: state.Subnets, zoneID: state.ZoneID,
			zoneName: state.ZoneName, state: home.state()})
		if err != nil {
			return nil, err
		}
		preflight = &found
	}
	if record.finished() && s.knowsRun(state) {
		if facts, err = s.runFacts(ctx, state, home, record); err != nil {
			return nil, err
		}
	}
	review := awsReview(plan, facts)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.review, s.preflight, s.downgrade = review, preflight, false
	return map[string]bool{"started": false}, nil
}

// deployAWS starts the installer. The person pressed Create, or Apply changes for an
// installation that exists, on the review.
func (s *Server) deployAWS(state State, reviewed, downgrade bool) error {
	if err := s.confirmReview(reviewed, downgrade); err != nil {
		return err
	}
	plan := s.awsPlan(state)
	if plan == nil {
		return invalid("choose the network of the control plane before you create it")
	}
	if blocked := plan.Blocked; len(blocked) > 0 {
		return invalid("%s", strings.Join(blocked, "; "))
	}
	s.mu.Lock()
	preflight, lost := s.preflight, s.signInLost()
	s.mu.Unlock()
	if lost {
		return errSignInLost
	}
	if preflight == nil {
		return invalid("review again: the review has not checked the account")
	}
	if blocked := preflight.Blocked; len(blocked) > 0 {
		return invalid("the account has no room for the run: %s. Fix it, then check again "+
			"on the review", strings.Join(blocked, "; "))
	}
	if err := s.checkAWSModel(state); err != nil {
		return err
	}
	return s.startJob("install", func(ctx context.Context, current *job) error {
		report := current.report(InstallSteps)
		report.SignIn = s.waitForSignIn(current)
		result, err := s.installer.Install(ctx, s.installInput(), report)
		if err != nil {
			return err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.state.Installed, s.state.Result = true, &result
		s.key, s.modelChosen = "", false
		return s.save()
	})
}

// confirmReview refuses a run without a review, or whose review shows a downgrade of the
// core that the person did not confirm. It keeps the confirmation for the input of the
// installer, which checks it again.
func (s *Server) confirmReview(reviewed, confirmed bool) error {
	if !reviewed {
		return invalid("review what will be created before you create it")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if downgrades(s.review) && !confirmed {
		return invalid("the review shows a downgrade of the control plane: confirm it on " +
			"the review, or use the app of the release that runs or a newer one")
	}
	s.downgrade = confirmed
	return nil
}

// checkAWSModel refuses a choice of the step Language model that the installer cannot use.
func (s *Server) checkAWSModel(state State) error {
	switch state.KeyChoice {
	case ModelBedrock:
		if len(state.BedrockModels) == 0 {
			return invalid("choose the models of Amazon Bedrock again in the step Language model")
		}
		return nil
	case ModelHosted:
	default:
		return invalid("choose Amazon Bedrock or a hosted key in the step Language model: a " +
			"control plane on AWS cannot reach a model on this machine")
	}
	saved, _, err := s.installer.Defaults(state.Env)
	if err != nil {
		return err
	}
	s.mu.Lock()
	keyHeld := s.key != ""
	s.mu.Unlock()
	if !keyHeld && saved.ModelKey == "" {
		return invalid("give the model key again in the step Language model: the wizard " +
			"keeps it in memory until the installer writes it to home.tfvars")
	}
	return nil
}

// postRemove starts the removal of the environment on AWS. The person must type the name
// of the environment.
func (s *Server) postRemove(r *http.Request) (any, error) {
	var body struct {
		Env string
		// FinalSnapshot chooses the final snapshot of the database. Without it the removal
		// takes one.
		FinalSnapshot *bool `json:"final_snapshot"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	s.mu.Lock()
	state, session, lost := s.state, s.aws(), s.signInLost()
	s.mu.Unlock()
	if lost {
		return nil, errSignInLost
	}
	if state.Target != TargetAWS || state.Env == "" {
		return nil, invalid("the wizard removes an environment on AWS only")
	}
	if body.Env != state.Env {
		return nil, invalid("type the name of the environment, %s, to remove it", state.Env)
	}
	input := InstallInput{Env: state.Env, Profile: session.Profile, Keys: session.Keys,
		Region: state.Region, NoFinalSnapshot: body.FinalSnapshot != nil && !*body.FinalSnapshot}
	err := s.startJob("remove", func(ctx context.Context, current *job) error {
		report := current.report(RemoveSteps)
		report.SignIn = s.waitForSignIn(current)
		if err := s.installer.Uninstall(ctx, input, report); err != nil {
			return err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.state.Installed, s.state.Result = false, nil
		return s.save()
	})
	return map[string]bool{"started": err == nil}, err
}
