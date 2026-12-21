package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/applayer"
	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/drift"
	"github.com/statik/site-reliability-clanker/internal/monitor"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// The application packs of the catalog and of each environment (docs/PACKS.md C.10).

// catalogEntry is a pack of the catalog as the dashboard offers it to an environment.
type catalogEntry struct {
	Name         string   `json:"name"`
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	Version      string   `json:"version"`
	FirstRelease string   `json:"first_release"`
	Origin       string   `json:"origin"`
	Needs        []string `json:"needs"`
	Installed    bool     `json:"installed"`
	// Blocked says why the pack cannot be added to the environment now. It is empty when it
	// can, and for an installed pack.
	Blocked string `json:"blocked,omitempty"`
	// LicenceInputs are the inputs of the licence of a host pack, which a person can give
	// with the addition or later (docs/PACKS.md E.12). Empty for another pack.
	LicenceInputs []orchestrator.LicenceInput `json:"licence_inputs"`
}

// installedEntry is an installed pack of an environment as the Overview shows it.
type installedEntry struct {
	orchestrator.InstalledPack
	Title string `json:"title"`
	// URL is the address of the application, the URL output of the layer, or empty while
	// the layer has not applied the pack.
	URL string `json:"url"`
	// Release is the version of the application that the layer declares.
	Release string `json:"release"`
	// Health is the newest health sample of the pack, or nil.
	Health *monitor.Sample `json:"health"`
	// RoutesByHost says that the address of the pack is its host name.
	RoutesByHost bool `json:"routes_by_host"`
	// Credentials are the generated inputs of the pack, without their values: an admin
	// reads a value with postPackCredentials.
	Credentials []credentialName `json:"credentials"`
	// Description is the description of the pack, which can name where a person gets its
	// licence.
	Description string `json:"description"`
	// Licence is the state of the licence of a host pack whose inputs are a licence, or nil
	// (docs/PACKS.md E.12).
	Licence *orchestrator.Licence `json:"licence"`
}

// credentialName is a generated input of a pack without its value.
type credentialName struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

// getPacks lists the catalog for the environment of the query, or for the first
// environment.
func (s *Server) getPacks(r *http.Request) (any, error) {
	env, err := s.packEnv(r.URL.Query().Get("env"))
	if err != nil {
		return nil, err
	}
	installed, err := s.Orch.Packs(env)
	if err != nil {
		return nil, err
	}
	rules, err := s.Orch.RulesOrNone(env)
	if err != nil {
		return nil, err
	}
	entries := []catalogEntry{}
	for name, entry := range s.Orch.Catalog {
		at := slices.IndexFunc(installed, func(i applayer.Installed) bool {
			return i.Pack.Name == name
		})
		route := applayer.Next(installed, entry.Pack)
		if at >= 0 {
			route = installed[at]
		}
		item := catalogEntry{Name: name, Title: entry.Pack.Title,
			Description: entry.Pack.Description, Version: entry.Pack.Version,
			FirstRelease: entry.Pack.Releases.First, Origin: entry.Origin,
			Needs: suppliedNeeds(packNeeds(route), rules, name), Installed: at >= 0,
			LicenceInputs: orchestrator.LicenceInputs(entry.Pack)}
		if !item.Installed {
			if item.Blocked, err = s.Orch.AddCheck(env, name); err != nil {
				return nil, err
			}
		}
		entries = append(entries, item)
	}
	slices.SortFunc(entries, func(a, b catalogEntry) int { return cmp.Compare(a.Title, b.Title) })
	return map[string]any{"env": env, "packs": entries}, nil
}

// packNeeds says what a pack needs with its route in the environment: what the platform
// makes for it, and the values that a person gives, such as a licence (deploy.inputs).
func packNeeds(route applayer.Installed) []string {
	p := route.Pack
	place := "its own namespace, database and shared volume"
	if p.IsHost() {
		place = fmt.Sprintf("a machine of its own on AWS (%s) with a data volume of %d GiB, "+
			"and its own database", p.Deploy.Host.InstanceType, p.Deploy.Host.Data.SizeGB)
	}
	needs := []string{place, routeNeed(route)}
	if p.Deploy.WorkloadsNamespace {
		needs = append(needs, fmt.Sprintf("the namespace %s-workloads for the pods that it "+
			"starts", p.Name))
	}
	if n := len(p.Deploy.Secrets) + len(credentialNames(p)); n > 0 {
		needs = append(needs, counted(n, "generated secret", "generated secrets"))
	}
	for _, alternatives := range p.Deploy.InputNeeds() {
		names := []string{}
		for _, input := range alternatives {
			names = append(names, inputName(p, input))
		}
		needs = append(needs, "a value that a person gives: "+strings.Join(names, " or "))
	}
	for _, group := range p.Deploy.OptionalGroups {
		needs = append(needs, optionalNeed(p, group))
	}
	return needs
}

// suppliedNeeds replaces the values that a person gives with the Secret of another tool,
// when the rules of drift say that the tool supplies the Secret <name>-inputs of the pack.
func suppliedNeeds(needs []string, rules drift.Rules, name string) []string {
	owner, supplied := rules.InputsOwner(name)
	if !supplied {
		return needs
	}
	needs = slices.DeleteFunc(needs, func(need string) bool {
		return strings.HasPrefix(need, "a value that a person gives")
	})
	return append(needs, fmt.Sprintf("the Secret %s-inputs, which %s supplies", name,
		owner.Owner))
}

// inputName names an input that a person gives, with the setting that holds it. The input
// of a host pack has no setting: the person gives it with the pack or later on the Overview.
func inputName(p pack.Pack, input pack.Input) string {
	if p.IsHost() {
		return input.Title
	}
	return fmt.Sprintf("%s (the setting %s)", input.Title, input.Setting(p.Name))
}

// optionalNeed says which values a person can give for an optional group of inputs, and
// the choice without a value, such as a licence that a person gives later (docs/PACKS.md
// E.12).
func optionalNeed(p pack.Pack, group pack.OptionalGroup) string {
	names := []string{}
	for _, input := range p.Deploy.Inputs {
		if input.Group == group.Group {
			names = append(names, inputName(p, input))
		}
	}
	if p.IsHost() {
		return fmt.Sprintf("a value that a person gives: %s, with the pack or later with "+
			"\"Give a licence\" on the Overview (%s)", strings.Join(names, " or "),
			group.Title)
	}
	return fmt.Sprintf("a value that a person gives: %s; or none for now: %s",
		strings.Join(names, " or "), group.Title)
}

// routeNeed says where a pack answers: at a host name, at a host name and each name below
// it, or at the address of the gateway.
func routeNeed(route applayer.Installed) string {
	p := route.Pack
	switch {
	case p.Deploy.Route != nil && p.Deploy.Route.Wildcard:
		return fmt.Sprintf("the host name %s and each name below it", p.Name)
	case route.Hostname || p.Deploy.Route != nil && p.Deploy.Route.Hostname:
		return fmt.Sprintf("the host name %s", p.Name)
	}
	return "the address of the gateway"
}

// getEnvironmentPacks lists the installed packs of an environment with their address,
// release and health.
func (s *Server) getEnvironmentPacks(r *http.Request) (any, error) {
	env, err := s.packEnv(r.PathValue("env"))
	if err != nil {
		return nil, err
	}
	return s.environmentPacks(env)
}

// environmentPacks returns the installed packs of env as the Overview shows them.
func (s *Server) environmentPacks(env string) ([]installedEntry, error) {
	installed, err := s.Orch.InstalledPacks(env)
	if err != nil {
		return nil, err
	}
	outputs, err := store.LayerOutputs(s.Orch.DB, env, orchestrator.AppLayer)
	if err != nil {
		return nil, err
	}
	entries := []installedEntry{}
	for _, row := range installed {
		entry := installedEntry{InstalledPack: row, Title: row.Name,
			Credentials: []credentialName{}}
		if catalog, ok := s.Orch.Catalog[row.Name]; ok {
			p := catalog.Pack
			entry.Title, entry.Description = p.Title, p.Description
			entry.Credentials = credentialNames(p)
			entry.URL, _ = outputs[p.URLOutput].(string)
			entry.Release, _ = outputs[p.VersionVariable].(string)
			entry.RoutesByHost = row.Hostname || p.Deploy.Route != nil && p.Deploy.Route.Hostname
			licence, takes, err := orchestrator.HostLicence(s.Orch.DB, env, p)
			if err != nil {
				return nil, err
			}
			if takes {
				entry.Licence = &licence
			}
			if s.Monitor != nil {
				samples, err := s.Monitor.ForPack(p).History(env, "", "", 1)
				if err != nil {
					return nil, err
				}
				if len(samples) > 0 {
					entry.Health = &samples[0]
				}
			}
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// credential is a generated input of a pack with its value, such as the password of the
// first administrator of Posit Connect. User is the user that the value signs in as, when
// the manifest says how the core checks it.
type credential struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	Value string `json:"value"`
	User  string `json:"user,omitempty"`
}

// postPackCredentials answers the generated inputs of an installed pack with their values,
// for an admin. The core makes each value again from the signing key of its broker; the
// answer is the only place that holds it. An input with a sign-in in the manifest is in the
// answer only after the value signs in to the application: a person can change such a
// password there (docs/PACKS.md D.1). The audit log records who read which input, without
// the value.
func (s *Server) postPackCredentials(r *http.Request) (any, error) {
	user, err := s.requireRole(r, "admin")
	if err != nil {
		return nil, err
	}
	env, err := s.packEnv(r.PathValue("env"))
	if err != nil {
		return nil, err
	}
	p, err := s.installedPack(env, r.PathValue("name"))
	if err != nil {
		return nil, err
	}
	owner, err := s.Orch.InputsOwner(env, p.Name)
	if err != nil {
		return nil, err
	}
	if owner != "" {
		return nil, statusError{http.StatusConflict, fmt.Errorf("%s supplies the Secret "+
			"%s-inputs of %s by the rules of drift; read the value where %s keeps it", owner,
			p.Name, p.Title, owner)}
	}
	credentials, err := s.credentials(r.Context(), env, p)
	if err != nil {
		return nil, err
	}
	if len(credentials) > 0 {
		if err := s.recordCredentialsRead(user, env, p, credentials); err != nil {
			return nil, err
		}
	}
	return map[string]any{"env": env, "pack": p.Name, "credentials": credentials}, nil
}

// installedPack returns the manifest of a pack that the environment has installed.
func (s *Server) installedPack(env, name string) (pack.Pack, error) {
	installed, err := s.Orch.InstalledPacks(env)
	if err != nil {
		return pack.Pack{}, err
	}
	entry, inCatalog := s.Orch.Catalog[name]
	if !inCatalog || !slices.ContainsFunc(installed, func(p orchestrator.InstalledPack) bool {
		return p.Name == name
	}) {
		return pack.Pack{}, notFound(fmt.Errorf("the environment %s has no pack %q", env,
			name))
	}
	return entry.Pack, nil
}

// recordCredentialsRead writes the audit event of a read of generated inputs: who read
// which inputs of which pack, without a value.
func (s *Server) recordCredentialsRead(user orchestrator.User, env string, p pack.Pack,
	credentials []credential) error {
	keys, titles := []string{}, []string{}
	for _, c := range credentials {
		keys, titles = append(keys, c.Key), append(titles, c.Title)
	}
	_, err := s.Audit.Append(audit.Event{Type: "pack.credentials_read", Actor: user.Name,
		Env: env, Summary: fmt.Sprintf("%s read the %s of %s", user.Display,
			strings.Join(titles, ", "), p.Title),
		Data: map[string]any{"pack": p.Name, "inputs": keys}})
	return err
}

// credentialNames returns the generated inputs of a pack, without their values.
func credentialNames(p pack.Pack) []credentialName {
	names := []credentialName{}
	for _, input := range p.Deploy.Inputs {
		if input.Kind == pack.InputGenerated {
			names = append(names, credentialName{Key: input.Key, Title: input.Title})
		}
	}
	return names
}

// credentials returns the generated inputs of a pack in env with their values. It checks the
// value of each input with a sign-in against the application first, and fails when one does
// not sign in.
func (s *Server) credentials(ctx context.Context, env string, p pack.Pack) ([]credential,
	error) {
	credentials := []credential{}
	for _, input := range p.Deploy.Inputs {
		if input.Kind != pack.InputGenerated {
			continue
		}
		if s.Generated == nil {
			return nil, fmt.Errorf("this control plane makes no generated inputs")
		}
		value, err := s.Generated(p.Name, input.Key)
		if err != nil {
			return nil, err
		}
		entry := credential{Key: input.Key, Title: input.Title, Value: value}
		if input.SignIn != nil {
			if err := s.checkCredential(ctx, env, p, input, value); err != nil {
				return nil, err
			}
			entry.User = input.SignIn.User
		}
		credentials = append(credentials, entry)
	}
	return credentials, nil
}

// checkCredential checks that the value of a generated input signs in to the pack in env.
func (s *Server) checkCredential(ctx context.Context, env string, p pack.Pack,
	input pack.Input, value string) error {
	base, err := s.packURL(env, p)
	if err != nil {
		return err
	}
	return checkSignIn(ctx, base, p, input, value)
}

// postEnvironmentPack opens the work item that adds a pack of the catalog. The inputs of a
// host pack, such as a licence, can come with it.
func (s *Server) postEnvironmentPack(r *http.Request) (any, error) {
	user, err := s.requireRole(r, "approver", "admin")
	if err != nil {
		return nil, err
	}
	var body struct {
		Name   string            `json:"name"`
		Inputs map[string]string `json:"inputs"`
	}
	if err := decodeBody(r, &body); err != nil {
		return nil, err
	}
	env, err := s.packEnv(r.PathValue("env"))
	if err != nil {
		return nil, err
	}
	return s.Orch.AddPackWith(r.Context(), env, body.Name, user.Name, body.Inputs)
}

// postPackInputs saves the inputs that a person gives to an installed host pack, such as a
// licence file or key after the install, and opens the work item that brings them to its
// host (docs/PACKS.md E.12). The body is {"values": {"<key>": "<value>"}}, a file in
// base64. No answer, log or event holds a value.
func (s *Server) postPackInputs(r *http.Request) (any, error) {
	user, err := s.requireRole(r, "approver", "admin")
	if err != nil {
		return nil, err
	}
	var body struct {
		Values map[string]string `json:"values"`
	}
	if err := decodeBody(r, &body); err != nil {
		return nil, err
	}
	env, err := s.packEnv(r.PathValue("env"))
	if err != nil {
		return nil, err
	}
	return s.Orch.GiveInputs(r.Context(), env, r.PathValue("name"), body.Values, user.Name)
}

// deleteEnvironmentPack opens the work item that removes a pack and its database.
func (s *Server) deleteEnvironmentPack(r *http.Request) (any, error) {
	user, err := s.requireRole(r, "approver", "admin")
	if err != nil {
		return nil, err
	}
	env, err := s.packEnv(r.PathValue("env"))
	if err != nil {
		return nil, err
	}
	return s.Orch.RemovePack(r.Context(), env, r.PathValue("name"), user.Name)
}

// packEnv returns the environment of a request, or the first one when it names none.
func (s *Server) packEnv(env string) (string, error) {
	names := s.envNames()
	if env == "" && len(names) > 0 {
		return names[0], nil
	}
	if !slices.Contains(names, env) {
		return "", notFound(fmt.Errorf("environment %q does not exist", env))
	}
	return env, nil
}
