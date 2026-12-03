package pack

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
)

// CatalogRoots are the directories of the source files whose subdirectories with a manifest
// are the packs that a core can install (docs/PACKS.md C.1).
var CatalogRoots = []string{"apps", "packs"}

// ErrDoesNotFit means that a pack cannot be installed beside the packs of an environment.
var ErrDoesNotFit = errors.New("the pack does not fit beside the installed packs")

// Catalog loads each pack below the catalog roots of the source files, in the order of the
// roots and of the names. A pack that does not load is not in the catalog: its error is in
// the second result, and the other packs still load. A root that does not exist has no
// pack.
func Catalog(source fs.FS) ([]Pack, []error) {
	packs, problems := []Pack{}, []error{}
	for _, root := range CatalogRoots {
		entries, err := fs.ReadDir(source, root)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("list the packs in %s: %w", root, err))
			continue
		}
		for _, entry := range entries {
			dir := path.Join(root, entry.Name())
			if _, err := fs.Stat(source, path.Join(dir, ManifestName)); err != nil {
				continue
			}
			loaded, err := Load(source, dir)
			if err != nil {
				problems = append(problems, err)
				continue
			}
			packs = append(packs, loaded)
		}
	}
	return packs, problems
}

// Fits returns nil when the pack can be installed beside the installed packs of an
// environment: it shares with none of them its name, a namespace, a variable or an output
// of the layer, or the repository of its releases. Otherwise it returns an error that
// names the pack that has the same name.
func Fits(installed []Pack, candidate Pack) error {
	mine := candidate.sharedNames()
	for _, other := range installed {
		theirs := other.sharedNames()
		for _, kind := range sharedKinds {
			for _, name := range mine[kind] {
				if slices.Contains(theirs[kind], name) {
					return fmt.Errorf("%w: %s %s has the %s %s, and so has %s", ErrDoesNotFit,
						candidate.Title, candidate.Version, kind, name, other.Title)
				}
			}
		}
	}
	return nil
}

// sharedKinds are the kinds of the names of sharedNames, in the order that Fits checks them.
var sharedKinds = []string{"namespace", "variable", "output", "releases repository"}

// sharedNames returns the names of the pack that must be unique in one environment, by
// their kind.
func (p Pack) sharedNames() map[string][]string {
	namespaces := []string{p.Name}
	if p.Deploy.WorkloadsNamespace {
		namespaces = append(namespaces, p.Name+"-workloads")
	}
	variables := []string{p.VersionVariable}
	for _, s := range p.Deploy.Settings {
		variables = append(variables, s.Variable)
	}
	return map[string][]string{"namespace": namespaces, "variable": variables,
		"output":              {p.URLOutput, p.VersionVariable},
		"releases repository": {p.Releases.Repository}}
}
