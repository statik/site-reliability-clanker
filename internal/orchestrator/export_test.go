package orchestrator

// LayersForPaths returns the layers that the paths touch by their place, in apply order,
// with the refusal of layer 00-bootstrap on a cloud. It is for the tests of the package
// orchestrator_test.
func LayersForPaths(cloud string, paths []string) ([]string, error) {
	return refuseBootstrap(cloud, pathLayers(cloud, paths))
}
