package gcptest

import (
	"encoding/base64"
	"net/http"
	"slices"
	"strings"

	secretmanager "google.golang.org/api/secretmanager/v1"
)

// Secret Manager is below /secretmanager/. The project keeps the latest value of each secret
// in Secrets, by secret ID. A secret with a nil value has no version.
//
// The methods are "secretmanager.secrets.list" and "secretmanager.secrets.versions.access".
// Fail makes each of them fail, and the path of each call is in Call.Path.

// secretRoutes adds the methods of Secret Manager to mux.
func (p *Project) secretRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /secretmanager/v1/projects/{project}/secrets",
		p.answer("secretmanager.secrets.list", p.listSecrets))
	mux.HandleFunc("GET /secretmanager/v1/projects/{project}/secrets/{secret}/versions/{version}",
		p.answer("secretmanager.secrets.versions.access", p.accessSecret))
}

// number is the project number that Secret Manager puts into the name of a secret.
const number = "1234567890"

func (p *Project) listSecrets(r *http.Request, _ []byte) (any, error) {
	filter := r.URL.Query().Get("filter")
	needle, hasFilter := strings.CutPrefix(filter, "name:")
	if filter != "" && !hasFilter {
		return nil, Error{Reason: "badRequest", Message: "gcptest filters by name: only"}
	}
	var ids []string
	for id := range p.Secrets {
		if strings.Contains("projects/"+number+"/secrets/"+id, needle) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	answer := secretmanager.ListSecretsResponse{}
	for _, id := range ids {
		answer.Secrets = append(answer.Secrets, &secretmanager.Secret{
			Name: "projects/" + number + "/secrets/" + id})
	}
	return answer, nil
}

func (p *Project) accessSecret(r *http.Request, _ []byte) (any, error) {
	id := r.PathValue("secret")
	value, found := p.Secrets[id]
	if !found {
		return nil, notFound("projects/" + p.ID + "/secrets/" + id)
	}
	if r.PathValue("version") != "latest:access" {
		return nil, notFound(r.URL.Path)
	}
	if value == nil {
		return nil, Error{Reason: "failedPrecondition",
			Message: "Secret Version [projects/" + number + "/secrets/" + id +
				"/versions/latest] not found or has no enabled version."}
	}
	return secretmanager.AccessSecretVersionResponse{
		Name: "projects/" + number + "/secrets/" + id + "/versions/1",
		Payload: &secretmanager.SecretPayload{
			Data: base64.StdEncoding.EncodeToString(value)}}, nil
}
