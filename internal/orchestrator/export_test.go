package orchestrator

import "github.com/statik/site-reliability-clanker/internal/pack"

// LayersForPaths returns the layers that the paths touch by their place, in apply order,
// with the refusal of layer 00-bootstrap on a cloud. It is for the tests of the package
// orchestrator_test.
func LayersForPaths(cloud string, app pack.Pack, paths []string) ([]string, error) {
	return refuseBootstrap(cloud, pathLayers(cloud, app, paths))
}
