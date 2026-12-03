package orchestrator

import (
	"fmt"

	"github.com/statik/site-reliability-clanker/internal/applayer"
	"github.com/statik/site-reliability-clanker/internal/pack"
)

// InstalledPack is an application pack of an environment (docs/PACKS.md C.1). The files of
// the pack are on main of the platform repository from the time of AddedAt.
type InstalledPack struct {
	Env  string `json:"env"`
	Name string `json:"name"`
	// Position is the place of the pack in the order of installation, from 1.
	Position int `json:"position"`
	// Version and SHA256 are those of the pack when it was installed, and Origin says where
	// it came from: built in, a directory, or the address of its repository.
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Origin  string `json:"origin"`
	// Hostname says that the core gave the pack a host name of its own although its
	// manifest asks for none (docs/PACKS.md C.3).
	Hostname bool   `json:"hostname"`
	WorkItem string `json:"work_item"`
	AddedAt  string `json:"added_at"`
}

// InstalledPacks returns the packs of an environment in the order of their installation.
func (o *Orchestrator) InstalledPacks(env string) ([]InstalledPack, error) {
	rows, err := o.DB.Query(`SELECT env, name, position, version, sha256, origin, hostname,
		work_item, added_at FROM env_packs WHERE env = $1 ORDER BY position`, env)
	if err != nil {
		return nil, fmt.Errorf("read the packs of %s: %w", env, err)
	}
	defer rows.Close()
	packs := []InstalledPack{}
	for rows.Next() {
		var p InstalledPack
		if err := rows.Scan(&p.Env, &p.Name, &p.Position, &p.Version, &p.SHA256, &p.Origin,
			&p.Hostname, &p.WorkItem, &p.AddedAt); err != nil {
			return nil, fmt.Errorf("read the packs of %s: %w", env, err)
		}
		packs = append(packs, p)
	}
	return packs, rows.Err()
}

// AddInstalledPack records a pack of an environment after the packs that it has.
func (o *Orchestrator) AddInstalledPack(p InstalledPack) error {
	if p.AddedAt == "" {
		p.AddedAt = o.now()
	}
	_, err := o.DB.Exec(`INSERT INTO env_packs (env, name, position, version, sha256, origin,
		hostname, work_item, added_at)
		SELECT $1, $2, COALESCE(MAX(position), 0) + 1, $3, $4, $5, $6, $7, $8
		FROM env_packs WHERE env = $1`, p.Env, p.Name, p.Version, p.SHA256, p.Origin,
		p.Hostname, p.WorkItem, p.AddedAt)
	if err != nil {
		return fmt.Errorf("record the pack %s of %s: %w", p.Name, p.Env, err)
	}
	return nil
}

// RemoveInstalledPack deletes the record of a pack of an environment.
func (o *Orchestrator) RemoveInstalledPack(env, name string) error {
	if _, err := o.DB.Exec(`DELETE FROM env_packs WHERE env = $1 AND name = $2`, env,
		name); err != nil {
		return fmt.Errorf("remove the record of the pack %s of %s: %w", name, env, err)
	}
	return nil
}

// packOf returns the pack of a work item that changes one pack, such as the incident of a
// pack or its upgrade, or the first pack.
func (o *Orchestrator) packOf(wi WorkItem) pack.Pack {
	if len(wi.Packs) == 1 {
		if entry, ok := o.Catalog[wi.Packs[0]]; ok {
			return entry.Pack
		}
	}
	return o.App
}

// Placed returns the installed packs of an environment with their manifests from the
// catalog, as the layers deploy them. A pack of the environment that the catalog does not
// have is an error: the core cannot deploy or check it.
func Placed(installed []InstalledPack, catalog map[string]CatalogPack) (
	[]applayer.Installed, error) {
	placed := []applayer.Installed{}
	for _, p := range installed {
		entry, ok := catalog[p.Name]
		if !ok {
			return nil, fmt.Errorf("environment %s has the pack %s, and this control plane "+
				"does not carry it; start it with --pack and the directory of the pack",
				p.Env, p.Name)
		}
		placed = append(placed, applayer.Installed{Pack: entry.Pack, Hostname: p.Hostname})
	}
	return placed, nil
}
