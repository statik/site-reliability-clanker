package api

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/applayer"
	"github.com/statik/site-reliability-clanker/internal/monitor"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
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
			Needs: packNeeds(route), Installed: at >= 0}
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
	needs := []string{"its own namespace, database and shared volume", routeNeed(route)}
	if p.Deploy.WorkloadsNamespace {
		needs = append(needs, fmt.Sprintf("the namespace %s-workloads for the pods that it "+
			"starts", p.Name))
	}
	if n := len(p.Deploy.Secrets); n > 0 {
		needs = append(needs, counted(n, "generated secret", "generated secrets"))
	}
	for _, alternatives := range p.Deploy.InputNeeds() {
		names := []string{}
		for _, input := range alternatives {
			names = append(names, fmt.Sprintf("%s (the setting %s)", input.Title,
				input.Setting(p.Name)))
		}
		needs = append(needs, "a value that a person gives: "+strings.Join(names, " or "))
	}
	return needs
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
		entry := installedEntry{InstalledPack: row, Title: row.Name}
		if catalog, ok := s.Orch.Catalog[row.Name]; ok {
			p := catalog.Pack
			entry.Title = p.Title
			entry.URL, _ = outputs[p.URLOutput].(string)
			entry.Release, _ = outputs[p.VersionVariable].(string)
			entry.RoutesByHost = row.Hostname || p.Deploy.Route != nil && p.Deploy.Route.Hostname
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

// postEnvironmentPack opens the work item that adds a pack of the catalog.
func (s *Server) postEnvironmentPack(r *http.Request) (any, error) {
	user, err := s.requireRole(r, "approver", "admin")
	if err != nil {
		return nil, err
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := decodeBody(r, &body); err != nil {
		return nil, err
	}
	env, err := s.packEnv(r.PathValue("env"))
	if err != nil {
		return nil, err
	}
	return s.Orch.AddPack(r.Context(), env, body.Name, user.Name)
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
