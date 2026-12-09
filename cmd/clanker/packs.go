package main

import (
	"database/sql"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/applayer"
	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/packinputs"
	"github.com/statik/site-reliability-clanker/internal/packstore"
	"github.com/statik/site-reliability-clanker/internal/setup"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// packFlags collects --pack DIR, in the order of the flags.
type packFlags []string

func (p *packFlags) String() string { return strings.Join(*p, ",") }

func (p *packFlags) Set(dir string) error {
	*p = append(*p, dir)
	return nil
}

// catalogPack is a pack that this start can install, with where it came from. disk is its
// directory on this machine, or "" for the core on a cloud, which has no disk.
type catalogPack struct {
	pack   pack.Pack
	origin packstore.Origin
	disk   string
}

// packsRoot is the directory of the source files that holds the pack of a start with no
// --pack.
const packsRoot = "apps"

// locatePacks reads the catalog of this start: each pack of the source files
// (pack.CatalogRoots) and each pack of --pack. A --pack directory that the source files
// have is a pack of the catalog; any other is a pack on this machine, for example one that
// `clanker pack import` put in the data directory, and it takes the place of a pack of the
// source files with its name. The packs of --pack, or else the one pack in apps, are those
// that a new environment starts with.
func locatePacks(o *options) error {
	o.catalog = builtInPacks(o)
	dirs := []string(o.packDirs)
	if len(dirs) == 0 {
		found, err := pack.Discover(o.source, packsRoot)
		if err != nil {
			return err
		}
		dirs = []string{found}
	}
	o.starting = nil
	for _, dir := range dirs {
		entry, err := locatePack(o, dir)
		if err != nil {
			return err
		}
		o.addToCatalog(entry)
		o.starting = append(o.starting, entry.pack.Name)
	}
	o.app = o.catalogPack(o.starting[0]).pack
	return nil
}

// builtInPacks returns the packs of the source files. A pack that does not load, or that has
// the name of a pack before it, is left out, and the log says why: the core can still start
// with the others.
func builtInPacks(o *options) []catalogPack {
	packs, problems := pack.Catalog(o.source)
	for _, problem := range problems {
		slog.Warn("a pack of the source files is not in the catalog", "error", problem)
	}
	entries := []catalogPack{}
	for _, p := range packs {
		if slices.ContainsFunc(entries, func(e catalogPack) bool { return e.pack.Name == p.Name }) {
			slog.Warn("a pack of the source files has the name of another one and is not in "+
				"the catalog", "pack", p.Name, "dir", p.Dir())
			continue
		}
		entry, err := builtIn(o, p)
		if err != nil {
			slog.Warn("a pack of the source files is not in the catalog", "pack", p.Name,
				"error", err)
			continue
		}
		entries = append(entries, entry)
	}
	return entries
}

// builtIn returns a pack of the source files with its origin.
func builtIn(o *options, p pack.Pack) (catalogPack, error) {
	hash, err := pack.Hash(p.Files())
	if err != nil {
		return catalogPack{}, err
	}
	entry := catalogPack{pack: p, origin: packstore.Origin{Source: packstore.BuiltIn,
		SHA256: hash}}
	if o.sourceDir != "" {
		entry.disk = filepath.Join(o.sourceDir, filepath.FromSlash(p.Dir()))
	}
	return entry, nil
}

// locatePack reads the pack of one --pack directory.
func locatePack(o *options, dir string) (catalogPack, error) {
	if fs.ValidPath(dir) {
		if _, err := fs.Stat(o.source, path.Join(dir, pack.ManifestName)); err == nil {
			loaded, err := pack.Load(o.source, dir)
			if err != nil {
				return catalogPack{}, err
			}
			return builtIn(o, loaded)
		}
	}
	loaded, origin, err := packstore.Open(dir)
	if err != nil {
		return catalogPack{}, err
	}
	disk, err := filepath.Abs(dir)
	return catalogPack{pack: loaded, origin: origin, disk: disk}, err
}

// addToCatalog puts a pack into the catalog, in the place of a pack with the same name.
func (o *options) addToCatalog(entry catalogPack) {
	for i, existing := range o.catalog {
		if existing.pack.Name == entry.pack.Name {
			o.catalog[i] = entry
			return
		}
	}
	o.catalog = append(o.catalog, entry)
}

// catalogPack returns the pack of the catalog with the name, or the zero value.
func (o options) catalogPack(name string) catalogPack {
	for _, entry := range o.catalog {
		if entry.pack.Name == name {
			return entry
		}
	}
	return catalogPack{}
}

// catalogPacks returns the catalog by the names of the packs, as the orchestrator reads it.
func (o options) catalogPacks() map[string]orchestrator.CatalogPack {
	packs := map[string]orchestrator.CatalogPack{}
	for _, entry := range o.catalog {
		packs[entry.pack.Name] = orchestrator.CatalogPack{Pack: entry.pack,
			Origin: entry.origin.Source, SHA256: entry.origin.SHA256}
	}
	return packs
}

// environmentPacks returns the installed packs of the environment of this start. An
// environment with none gets the packs of the start: a new environment, or one from before
// several packs, whose one pack becomes its first installed pack (docs/PACKS.md C.9).
func environmentPacks(orch *orchestrator.Orchestrator, o options) ([]applayer.Installed,
	error) {
	installed, err := orch.InstalledPacks(o.env)
	if err != nil {
		return nil, err
	}
	if len(installed) == 0 {
		if installed, err = installStarting(orch, o); err != nil {
			return nil, err
		}
	}
	return orchestrator.Placed(installed, o.catalogPacks())
}

// installStarting records the packs of the start as the packs of the environment, with the
// routes of applayer.Place. They must fit beside each other.
func installStarting(orch *orchestrator.Orchestrator, o options) (
	[]orchestrator.InstalledPack, error) {
	manifests := []pack.Pack{}
	cloud := orch.Envs[o.env].Cloud
	for _, name := range o.starting {
		candidate := o.catalogPack(name).pack
		if candidate.IsHost() && cloud != applayer.HostCloud {
			return nil, fmt.Errorf("the pack %s runs on a machine of its own, which only the "+
				"layers of the target %s make; the environment %s is on the target %s",
				name, applayer.HostCloud, o.env, cloud)
		}
		if err := pack.Fits(manifests, candidate); err != nil {
			return nil, err
		}
		manifests = append(manifests, candidate)
	}
	for _, placed := range applayer.Place(manifests) {
		entry := o.catalogPack(placed.Pack.Name)
		if err := orch.AddInstalledPack(orchestrator.InstalledPack{Env: o.env,
			Name: placed.Pack.Name, Version: placed.Pack.Version, SHA256: entry.origin.SHA256,
			Origin: entry.origin.Source, Hostname: placed.Hostname}); err != nil {
			return nil, err
		}
	}
	return orch.InstalledPacks(o.env)
}

// packChoices returns the packs that the wizard offers for the first installation: the
// packs of the start first, then the others of the catalog.
func packChoices(o options) []setup.PackChoice {
	choices := []setup.PackChoice{}
	add := func(p pack.Pack) {
		if !slices.ContainsFunc(choices, func(c setup.PackChoice) bool { return c.Name == p.Name }) {
			choices = append(choices, setup.PackChoice{Name: p.Name, Title: p.Title,
				Description: p.Description})
		}
	}
	for _, name := range o.starting {
		add(o.catalogPack(name).pack)
	}
	for _, entry := range o.catalog {
		add(entry.pack)
	}
	return choices
}

// startWith makes the packs of the catalog with the names the packs that a new environment
// starts with. No name keeps the packs of the start. A pack whose inputs have no setting is
// refused here, before the core starts: the start of the core would stop on it.
func startWith(o *options, names []string) error {
	if len(names) == 0 {
		return nil
	}
	starting := []string{}
	for _, name := range names {
		chosen := o.catalogPack(name).pack
		if chosen.Name == "" {
			return fmt.Errorf("the catalog has no application pack %s", name)
		}
		if _, err := packinputs.Given(chosen, os.Getenv); err != nil {
			return err
		}
		starting = append(starting, name)
	}
	o.starting, o.app = starting, o.catalogPack(starting[0]).pack
	return nil
}

// catalogPlaced returns the packs of the catalog, with no route.
func (o options) catalogPlaced() []applayer.Installed {
	placed := []applayer.Installed{}
	for _, entry := range o.catalog {
		placed = append(placed, applayer.Installed{Pack: entry.pack})
	}
	return placed
}

// manifests returns the manifests of placed packs.
func manifests(placed []applayer.Installed) []pack.Pack {
	packs := []pack.Pack{}
	for _, p := range placed {
		packs = append(packs, p.Pack)
	}
	return packs
}

// claimHealth gives the health samples of an environment from before several packs, which
// name no pack, the name of its first pack.
func claimHealth(db *sql.DB, env, first string) error {
	if _, err := db.Exec(`UPDATE health SET app = $1 WHERE env = $2 AND app = ''`, first,
		env); err != nil {
		return fmt.Errorf("give the health samples of %s the pack %s: %w", env, first, err)
	}
	return nil
}

// packLoadedKey holds, after a dot and the name of a pack, the pack that the last start
// recorded in the audit log.
const packLoadedKey = "pack.loaded"

// recordPacks writes one audit event for each installed pack that the audit log does not
// have yet: a first start, a new version, or other files.
func recordPacks(db *sql.DB, log *audit.Log, o options, packs []applayer.Installed) error {
	for _, p := range packs {
		if err := recordPack(db, log, o.env, o.catalogPack(p.Pack.Name)); err != nil {
			return err
		}
	}
	return nil
}

// recordPack writes the event of one pack when the audit log does not have it yet.
func recordPack(db *sql.DB, log *audit.Log, env string, entry catalogPack) error {
	app, origin := entry.pack, entry.origin
	key := packLoadedKey + "." + app.Name
	now := strings.Join([]string{app.Name, app.Version, origin.Source, origin.Tag,
		origin.Commit, origin.SHA256}, " ")
	last, err := store.GetKV(db, key)
	if err != nil {
		return fmt.Errorf("read the recorded application pack %s: %w", app.Name, err)
	}
	if last == now {
		return nil
	}
	from := origin.Source
	if origin.Tag != "" {
		from = fmt.Sprintf("%s tag %s", origin.Source, origin.Tag)
	}
	if _, err := log.Append(audit.Event{Type: packLoadedKey, Actor: "clanker", Env: env,
		Summary: fmt.Sprintf("Application pack %s %s, from %s", app.Name, app.Version, from),
		Data: map[string]any{"name": app.Name, "version": app.Version,
			"source": origin.Source, "tag": origin.Tag, "commit": origin.Commit,
			"sha256": origin.SHA256}}); err != nil {
		return fmt.Errorf("record the application pack %s: %w", app.Name, err)
	}
	return store.SetKV(db, key, now)
}
