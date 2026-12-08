package setup

import (
	"context"
	"net/http"
	"strings"
)

// GCPPlace is what the person chooses on the step Network of Google Cloud: the network,
// the subnet, the delegated domain of the names and how people reach the load balancer.
type GCPPlace struct {
	Network    string `json:"network"`
	Subnet     string `json:"subnet"`
	Domain     string `json:"dns_domain"`
	ProxyRange string `json:"proxy_subnet_range,omitempty"`
	Access     string `json:"access"`
	// WithoutDenyGuard is the choice to run without the IAM deny policy of the guard.
	WithoutDenyGuard bool   `json:"without_deny_guard"`
	DatabaseTier     string `json:"database_tier,omitempty"`
}

// check checks the forms of the choice in a region.
func (p GCPPlace) check(region string) error {
	subnet := gcpSubnet.FindStringSubmatch(p.Subnet)
	switch {
	case !gcpNetwork.MatchString(p.Network):
		return invalid("give the network as projects/<project>/global/networks/<name>")
	case subnet == nil:
		return invalid("give the subnet as projects/<project>/regions/<region>/" +
			"subnetworks/<name>")
	case subnet[2] != region:
		return invalid("the subnet is in %s, and the survey was of %s: choose a subnet of %s",
			subnet[2], region, region)
	case !dnsDomain.MatchString(p.Domain):
		return invalid("give the delegated domain of the names, such as gcp.example.com")
	case accessWords[p.Access] == "":
		return invalid("choose how people reach the load balancer: %s or %s", AccessNetwork,
			AccessTunnel)
	case p.DatabaseTier != "" && p.DatabaseTier != DefaultDatabaseTier &&
		p.DatabaseTier != ProductionDatabaseTier:
		return invalid("the database is %s or %s", DefaultDatabaseTier, ProductionDatabaseTier)
	}
	if p.ProxyRange != "" {
		if _, err := proxyRange(p.ProxyRange); err != nil {
			return invalid("%v", err)
		}
	}
	return nil
}

// postGCPPlace keeps the choice of the step Network of Google Cloud.
func (s *Server) postGCPPlace(r *http.Request) (any, error) {
	var place GCPPlace
	if err := decode(r, &place); err != nil {
		return nil, err
	}
	place.Network, place.Subnet = strings.TrimSpace(place.Network),
		strings.TrimSpace(place.Subnet)
	place.Domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(place.Domain), "."))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Target != TargetGCP || s.state.GCPProject == "" || s.state.GCPRegion == "" {
		return nil, invalid("choose the project and survey a region first")
	}
	if err := place.check(s.state.GCPRegion); err != nil {
		return nil, err
	}
	s.state.GCPPlace = &place
	return s.state, s.save()
}

// gcpInput is the input of the installer on Google Cloud from the choices of the wizard.
func gcpInput(state State) GCPInstallInput {
	place := *state.GCPPlace
	return GCPInstallInput{Env: state.Env, Project: state.GCPProject, Region: state.GCPRegion,
		Network: place.Network, Subnet: place.Subnet, Domain: place.Domain,
		ProxyRange: place.ProxyRange, Access: place.Access,
		WithoutDenyGuard: place.WithoutDenyGuard, T3Approvers: state.T3Approvers,
		DatabaseTier: place.DatabaseTier}
}

// reviewGCP lists what the installation creates in the project: phase 1, the core and the
// runners. The installer checks the inputs against the project in its second step, before
// the plan.
func (s *Server) reviewGCP(state State) (any, error) {
	if state.GCPPlace == nil {
		return nil, invalid("choose the network of the control plane before the review")
	}
	if err := CheckGCPEnv(state.Env); err != nil {
		return nil, invalid("%v", err)
	}
	name := "clanker-" + state.Env + "-core"
	place := state.GCPPlace
	review := []Change{
		{Action: "Add", ID: name, Type: "Service account of the core"},
		{Action: "Add", ID: name + "-idp", Type: "Service account and VM of Keycloak"},
		{Action: "Add", ID: "clanker-" + state.Env + "-<NAME>", Type: "Secrets of the settings"},
		{Action: "Add", ID: name, Type: "Cloud SQL for PostgreSQL 18, through Private Service Connect"},
		{Action: "Add", ID: name, Type: "Artifact Registry"},
		{Action: "Add", ID: name, Type: "Internal Application Load Balancer"},
		{Action: "Add", ID: place.Domain, Type: "Cloud DNS zone and certificate of " +
			"src-" + state.Env + "." + place.Domain + " and src-" + state.Env + "-idp." + place.Domain},
		{Action: "Add", ID: name + "-iap-relay, " + name + "-lb, " + name + "-idp",
			Type: "Firewall rules to the core and to Keycloak"},
		{Action: "Add", ID: name + "-" + state.GCPProject, Type: "Bucket of the import of " +
			"the image of the core"},
		{Action: "Add", ID: name + "-<release>-<sum>", Type: "Image of the core, x86-64, " +
			"from the disk image of the release"},
		{Action: "Add", ID: name, Type: "Template and managed instance group of the core: " +
			"one e2-small, autohealing on /livez"},
		{Action: "Add", ID: name + "/runner", Type: "Runner image, copied from the release"},
		{Action: "Add", ID: name + "-<identity>", Type: "Cloud Run job of each runner, with " +
			"a service account that has no role"},
		{Action: "Add", ID: name + "-runner-lb, " + name + "-runner-apis, " + name +
			"-runner-deny", Type: "Egress firewall rules of the runners: the load balancer " +
			"and Private Google Access on 443, and nothing else of the network"},
	}
	if place.WithoutDenyGuard {
		review = append(review, Change{Action: "Keep", ID: "deny guard",
			Type: "Off, as you chose: only their allow bindings limit the agent identities"})
	}
	s.mu.Lock()
	s.review = review
	s.mu.Unlock()
	return map[string]bool{"started": false}, nil
}

// gcpInstaller returns the installer on Google Cloud with the sign-in of the wizard.
func (s *Server) gcpInstaller(ctx context.Context) (*GCPInstaller, error) {
	tokens, err := s.google.TokenSource(ctx)
	if err != nil {
		return nil, gcpError(err)
	}
	installer := s.cfg.GCP
	installer.Tokens, installer.APIs, installer.Tofu = tokens, s.google.Endpoints.APIs,
		s.cfg.Tofu
	return &installer, nil
}

// deployGCP starts phase 1 on Google Cloud. The person pressed Create on the review.
func (s *Server) deployGCP(state State, reviewed bool) error {
	if !reviewed {
		return invalid("review what will be created before you create it")
	}
	if state.GCPPlace == nil {
		return invalid("choose the network of the control plane before you create it")
	}
	installer, err := s.gcpInstaller(s.baseCtx)
	if err != nil {
		return err
	}
	return s.startJob("install", func(ctx context.Context, current *job) error {
		result, err := installer.Install(ctx, gcpInput(state), current.report(GCPInstallSteps))
		if err != nil {
			return err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.state.GCPResult = &result
		return s.save()
	})
}

// postGCPRemove removes the environment on Google Cloud. The person typed its name.
func (s *Server) postGCPRemove(r *http.Request) (any, error) {
	var body struct {
		Env string
		// FinalBackup chooses the final backup of the database. Without it the removal
		// keeps one.
		FinalBackup *bool `json:"final_backup"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	s.mu.Lock()
	state := s.state
	s.mu.Unlock()
	if state.Target != TargetGCP || state.GCPPlace == nil {
		return nil, invalid("the wizard holds no environment on Google Cloud")
	}
	if body.Env != state.Env {
		return nil, invalid("type the name of the environment, %s, to remove it", state.Env)
	}
	installer, err := s.gcpInstaller(r.Context())
	if err != nil {
		return nil, err
	}
	input := gcpInput(state)
	input.NoFinalBackup = body.FinalBackup != nil && !*body.FinalBackup
	err = s.startJob("remove", func(ctx context.Context, current *job) error {
		if err := installer.Uninstall(ctx, input, current.report(GCPRemoveSteps)); err != nil {
			return err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.state.GCPResult = nil
		return s.save()
	})
	return map[string]bool{"started": err == nil}, err
}
