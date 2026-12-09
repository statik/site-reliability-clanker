package gcptest

import (
	"encoding/json"
	"net/http"
	"path"
	"strings"

	"google.golang.org/api/certificatemanager/v1"
)

// The home stack on Google Cloud: what its installer reads of a project, and what the proof
// of its removal lists.
//
// Compute Engine answers the lists and the gets of Project.Resources, whose key is the
// collection below the project, such as "regions/us-central1/subnetworks" or
// "global/firewalls". Its methods are "compute.<collection>.list" and
// "compute.<collection>.get", such as "compute.subnetworks.list".
//
// An aggregated list, such as "compute.instanceGroups.aggregatedList", answers the items of
// Project.Resources["aggregated/instanceGroups"] in the scope "zones/us-central1-a", below
// the key of their kind.
//
// Certificate Manager is below /certificatemanager/. Its method
// "certificatemanager.certificates.get" answers the certificates of Project.Certificates by
// their full name, one answer of the list after the other; the last one repeats.

// homeRoutes adds the methods of the home stack to mux.
func (p *Project) homeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /compute/v1/projects/{project}/global/{kind}", p.computeList("global"))
	mux.HandleFunc("GET /compute/v1/projects/{project}/global/{kind}/{name}",
		p.computeGet("global"))
	mux.HandleFunc("GET /compute/v1/projects/{project}/regions/{region}/{kind}",
		p.computeList("regions"))
	mux.HandleFunc("GET /compute/v1/projects/{project}/regions/{region}/{kind}/{name}",
		p.computeGet("regions"))
	mux.HandleFunc("GET /compute/v1/projects/{project}/aggregated/{kind}", p.aggregatedList)
	mux.HandleFunc("GET /certificatemanager/v1/projects/{project}/locations/{location}/"+
		"certificates/{certificate}",
		p.answer("certificatemanager.certificates.get", p.getCertificate))
}

// collection returns the key of Project.Resources of a request.
func collection(scope string, r *http.Request) string {
	if scope == "global" {
		return "global/" + r.PathValue("kind")
	}
	return "regions/" + r.PathValue("region") + "/" + r.PathValue("kind")
}

func (p *Project) computeList(scope string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p.answer("compute."+r.PathValue("kind")+".list", func(r *http.Request, _ []byte) (any,
			error) {
			items := p.Resources[collection(scope, r)]
			if items == nil {
				items = []any{}
			}
			return map[string]any{"kind": "compute#list", "items": items}, nil
		})(w, r)
	}
}

func (p *Project) aggregatedList(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	p.answer("compute."+kind+".aggregatedList", func(*http.Request, []byte) (any, error) {
		items := map[string]any{}
		if found := p.Resources["aggregated/"+kind]; len(found) > 0 {
			items["zones/us-central1-a"] = map[string]any{kind: found}
		}
		return map[string]any{"kind": "compute#aggregatedList", "items": items}, nil
	})(w, r)
}

func (p *Project) computeGet(scope string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p.answer("compute."+r.PathValue("kind")+".get", func(r *http.Request, _ []byte) (any,
			error) {
			key := collection(scope, r)
			for _, item := range p.Resources[key] {
				if nameOf(item) == r.PathValue("name") {
					return item, nil
				}
			}
			return nil, notFound("projects/" + p.ID + "/" + key + "/" + r.PathValue("name"))
		})(w, r)
	}
}

// nameOf returns the field name of a resource of Compute Engine.
func nameOf(item any) string {
	data, err := json.Marshal(item)
	if err != nil {
		return ""
	}
	var named struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(data, &named); err != nil {
		return ""
	}
	return named.Name
}

func (p *Project) getCertificate(r *http.Request, _ []byte) (any, error) {
	name := strings.TrimPrefix(r.URL.Path, "/certificatemanager/v1/")
	answers := p.Certificates[name]
	if len(answers) == 0 {
		return nil, notFound(name)
	}
	answer := answers[0]
	if len(answers) > 1 {
		p.Certificates[name] = answers[1:]
	}
	return answer, nil
}

// CertificateName is the full name of a regional certificate of the project.
func (p *Project) CertificateName(location, certificate string) string {
	return path.Join("projects", p.ID, "locations", location, "certificates", certificate)
}

// ManagedCertificate is a Google-managed certificate of Certificate Manager in a state, such
// as PROVISIONING or ACTIVE.
func ManagedCertificate(name, state string) *certificatemanager.Certificate {
	return &certificatemanager.Certificate{Name: name,
		Managed: &certificatemanager.ManagedCertificate{State: state}}
}
