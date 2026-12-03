package setup

import (
	"net/http"
	"slices"
)

// UsedPlace is the network of an environment whose home stack exists, from its home.tfvars:
// the region, the network, the subnets and the access ranges of the load balancer.
type UsedPlace struct {
	Region      string   `json:"region"`
	Network     string   `json:"network"`
	Subnets     []string `json:"subnets"`
	AccessCIDRs []string `json:"access_cidrs"`
}

// usedPlace returns the network of the environment of the state when the state of its home
// stack holds resources, or nil. The wizard knows it after a new start and after a sign-in
// that cleared the choices: the network of an existing environment does not change.
func (s *Server) usedPlace(state State) (*UsedPlace, error) {
	if state.Target != TargetAWS || state.Env == "" {
		return nil, nil
	}
	home, err := s.installer.home(state.Env)
	if err != nil {
		return nil, err
	}
	held, err := readHomeState(home.state())
	if err != nil || !held.exists {
		return nil, err
	}
	vars, _, err := ReadHomeVars(home.vars())
	if err != nil || vars.Network == "" {
		return nil, err
	}
	return &UsedPlace{Region: vars.Region, Network: vars.Network, Subnets: vars.Subnets,
		AccessCIDRs: vars.AccessCIDRs}, nil
}

// keepUsedPlace refuses another network than the one where the home stack of the
// environment exists, and a new network: the run would replace the core, the database and
// the load balancer. For that network it keeps the subnets of home.tfvars. The caller holds
// the lock.
func (s *Server) keepUsedPlace(placed State, region string) (State, error) {
	used, err := s.usedPlace(s.state)
	if err != nil || used == nil {
		return placed, err
	}
	if placed.PlaceMode != PlaceExisting || placed.Network != used.Network ||
		region != used.Region {
		return State{}, invalid("the home stack of the environment %s is in the network %s "+
			"of %s. Another network would replace the core, the database and the load "+
			"balancer, so the wizard keeps %s. To move the environment, remove it first "+
			"(Remove… in the wizard, or clanker uninstall --cloud aws --env %s), then create "+
			"it again", s.state.Env, used.Network, used.Region, used.Network, s.state.Env)
	}
	placed.Subnets = used.Subnets
	return placed, nil
}

// clearPlacement forgets where the control plane goes. The caller holds the lock.
func (s *Server) clearPlacement() {
	s.state.PlaceMode, s.state.Network, s.state.Subnets = "", "", nil
	s.state.NetworkCIDR, s.state.Access, s.state.RouterGroup = "", "", ""
	s.state.AccessCIDRs, s.state.Reach = nil, nil
}

// postDiscover surveys the account of a profile and proposes where the control plane goes.
// It only reads. Without a profile it uses the profile of the sign-in. Without a region it
// surveys the region that is used most.
func (s *Server) postDiscover(r *http.Request) (any, error) {
	var body struct{ Profile, Region string }
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	s.mu.Lock()
	account := s.aws()
	s.mu.Unlock()
	account.Region = ""
	if body.Profile != "" {
		account.Profile, account.Keys = body.Profile, nil
	}
	if err := account.checkNames(body.Region); err != nil {
		return nil, invalid("%v", err)
	}
	found, err := account.Discover(r.Context(), startRegion, body.Region)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.found, s.probes = &found, nil
	s.mu.Unlock()
	// The page needs the account, and the role at most: the session name can name the person.
	answer := found
	answer.Identity.Arn = RoleOf(found.Identity.Arn)
	return answer, nil
}

// networkOf returns a network of the survey that fits, or why it is not a choice.
func networkOf(found Discovery, id string) (Network, error) {
	for _, network := range found.Networks {
		if network.ID != id {
			continue
		}
		if reason := unfit(network); reason != "" {
			return Network{}, invalid("the control plane cannot go into %s: %s", label(network),
				reason)
		}
		return network, nil
	}
	return Network{}, invalid("the network %q is not in the survey of %s", id, found.Region)
}

// placeIn returns the state fields for a network of the survey, or why it does not fit. A
// router that the survey found in the network is a hint: the load balancer admits it too.
func placeIn(found Discovery, id string) (State, error) {
	network, err := networkOf(found, id)
	if err != nil {
		return State{}, err
	}
	placed := State{PlaceMode: PlaceExisting, Network: network.ID,
		Subnets: subnetsFor(network), Access: AccessNone}
	if covered(network) {
		placed.Access = AccessTailscale
	}
	if network.Router != nil {
		placed.RouterGroup = network.Router.SecurityGroup
	}
	return placed, nil
}

// postProbe tests the path from this machine to a network of the survey: a short TCP
// connection to port 443 of an address that already exists in it. It only reads the
// account. Its result is a fact for the person, never a block.
func (s *Server) postProbe(r *http.Request) (any, error) {
	var body struct{ Network string }
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	s.mu.Lock()
	found := s.found
	account := s.aws()
	s.mu.Unlock()
	if found == nil {
		return nil, invalid("survey the account before you test a network")
	}
	network, err := networkOf(*found, body.Network)
	if err != nil {
		return nil, err
	}
	account.Region = found.Region
	reach := account.probeNetwork(r.Context(), s.cfg.Dial, network.ID, subnetsFor(network))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.found == found {
		if s.probes == nil {
			s.probes = map[string]Reach{}
		}
		s.probes[network.ID] = reach
	}
	return reach, nil
}

// placement returns the state fields of a choice of the last survey, with the test of the
// network from this machine when the person ran one. The caller holds the lock.
func (s *Server) placement(mode, network string) (State, error) {
	switch mode {
	case PlaceExisting:
		placed, err := placeIn(*s.found, network)
		if err != nil {
			return State{}, err
		}
		if reach, tested := s.probes[placed.Network]; tested {
			placed.Reach = &reach
		}
		return placed, nil
	case PlaceNew:
		if s.found.NewNetworkCIDR == "" {
			return State{}, invalid("no address range is free for a new network in %s",
				s.found.Region)
		}
		return State{PlaceMode: PlaceNew, NetworkCIDR: s.found.NewNetworkCIDR,
			Access: AccessNone}, nil
	default:
		return State{}, invalid("the mode %q does not exist: use %s or %s", mode,
			PlaceExisting, PlaceNew)
	}
}

// postPlace records where the control plane goes: a network of the last survey, or a new
// network with the address range that the survey found free, and the address ranges
// outside the network that the load balancer admits. An environment whose home stack
// exists keeps its network. It creates nothing.
func (s *Server) postPlace(r *http.Request) (any, error) {
	var body struct {
		Mode, Network string
		AccessCIDRs   []string `json:"access_cidrs"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	ranges := slices.Compact(slices.Sorted(slices.Values(body.AccessCIDRs)))
	if err := checkAccessCIDRs(ranges); err != nil {
		return nil, invalid("%v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.found == nil {
		return nil, invalid("survey the account before you choose a network")
	}
	placed, err := s.placement(body.Mode, body.Network)
	if err != nil {
		return nil, err
	}
	if placed, err = s.keepUsedPlace(placed, s.found.Region); err != nil {
		return nil, err
	}
	if s.state.Region != s.found.Region {
		s.clearBedrock()
	}
	s.state.Region = s.found.Region
	s.state.PlaceMode, s.state.Network = placed.PlaceMode, placed.Network
	s.state.Subnets = placed.Subnets
	s.state.NetworkCIDR, s.state.Access = placed.NetworkCIDR, placed.Access
	s.state.RouterGroup, s.state.Reach = placed.RouterGroup, placed.Reach
	s.state.AccessCIDRs = ranges
	s.review = nil
	return s.state, s.save()
}
