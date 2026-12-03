package gcptest

import (
	"net/http"
	"path"

	compute "google.golang.org/api/compute/v1"
)

// instanceRoutes adds the methods of the instances of Compute Engine to mux.
func (p *Project) instanceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /compute/v1/projects/{project}/zones/{zone}/instances",
		p.answer("compute.instances.list", p.listInstances))
}

// listInstances answers the instances of Project.Instances in the zone of the path. The
// Zone of an instance is the URL of its zone, as Compute Engine gives it, or its name.
func (p *Project) listInstances(r *http.Request, _ []byte) (any, error) {
	list := compute.InstanceList{Kind: "compute#instanceList", Items: []*compute.Instance{}}
	for _, instance := range p.Instances {
		if path.Base(instance.Zone) == r.PathValue("zone") {
			list.Items = append(list.Items, instance)
		}
	}
	return list, nil
}
