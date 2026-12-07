package gcptest

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	secretmanager "google.golang.org/api/secretmanager/v1"
)

// Secret Manager is below /secretmanager/. The project keeps the latest value of each secret
// in Secrets, by secret ID. A secret with a nil value has no version.
//
// The methods are "secretmanager.secrets.list", "secretmanager.secrets.versions.access",
// "secretmanager.secrets.create", "secretmanager.secrets.addVersion",
// "secretmanager.secrets.setIamPolicy" and "secretmanager.secrets.delete". Fail makes each
// of them fail, and the path and the body of each call are in Call. The project keeps no
// labels, replication or IAM policy of a secret: a test reads them in the body of the call.

// secretRoutes adds the methods of Secret Manager to mux.
func (p *Project) secretRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /secretmanager/v1/projects/{project}/secrets",
		p.answer("secretmanager.secrets.list", p.listSecrets))
	mux.HandleFunc("GET /secretmanager/v1/projects/{project}/secrets/{secret}/versions/{version}",
		p.answer("secretmanager.secrets.versions.access", p.accessSecret))
	mux.HandleFunc("POST /secretmanager/v1/projects/{project}/secrets",
		p.answer("secretmanager.secrets.create", p.createSecret))
	mux.HandleFunc("POST /secretmanager/v1/projects/{project}/secrets/{call}", p.secretCall)
	mux.HandleFunc("DELETE /secretmanager/v1/projects/{project}/secrets/{secret}",
		p.answer("secretmanager.secrets.delete", p.deleteSecret))
}

// Secret returns the latest value of a secret and whether the secret exists.
func (p *Project) Secret(id string) ([]byte, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	value, found := p.Secrets[id]
	return value, found
}

// secretCall answers a method of one secret: addVersion or setIamPolicy.
func (p *Project) secretCall(w http.ResponseWriter, r *http.Request) {
	call := r.PathValue("call")
	switch {
	case strings.HasSuffix(call, ":addVersion"):
		p.answer("secretmanager.secrets.addVersion", p.addSecretVersion)(w, r)
	case strings.HasSuffix(call, ":setIamPolicy"):
		p.answer("secretmanager.secrets.setIamPolicy", p.setSecretPolicy)(w, r)
	default:
		writeError(w, Error{Status: http.StatusNotFound, Reason: "notFound",
			Message: "gcptest has no method " + call + " of a secret"})
	}
}

// createSecret makes a secret with no version. A secret that exists gives 409.
func (p *Project) createSecret(r *http.Request, body []byte) (any, error) {
	id := r.URL.Query().Get("secretId")
	var asked secretmanager.Secret
	if err := json.Unmarshal(body, &asked); err != nil || id == "" {
		return nil, Error{Reason: "badRequest", Message: "a secret needs a secretId and a body"}
	}
	if _, found := p.Secrets[id]; found {
		return nil, Error{Status: http.StatusConflict, Reason: "alreadyExists",
			Message: "Secret [projects/" + number + "/secrets/" + id + "] already exists."}
	}
	if p.Secrets == nil {
		p.Secrets = map[string][]byte{}
	}
	p.Secrets[id] = nil
	asked.Name = "projects/" + number + "/secrets/" + id
	return asked, nil
}

// addSecretVersion keeps the payload as the latest value of a secret that exists.
func (p *Project) addSecretVersion(r *http.Request, body []byte) (any, error) {
	id, err := verb(r, "addVersion")
	if err != nil {
		return nil, err
	}
	if _, found := p.Secrets[id]; !found {
		return nil, notFound("projects/" + p.ID + "/secrets/" + id)
	}
	var asked secretmanager.AddSecretVersionRequest
	if err := json.Unmarshal(body, &asked); err != nil || asked.Payload == nil {
		return nil, Error{Reason: "badRequest", Message: "a version needs a payload"}
	}
	value, err := base64.StdEncoding.DecodeString(asked.Payload.Data)
	if err != nil {
		return nil, Error{Reason: "badRequest", Message: "the payload is not base64"}
	}
	p.Secrets[id] = value
	p.serial++
	return secretmanager.SecretVersion{State: "ENABLED", Name: "projects/" + number +
		"/secrets/" + id + "/versions/" + strconv.Itoa(p.serial)}, nil
}

// setSecretPolicy answers the policy of a secret that exists as it was given.
func (p *Project) setSecretPolicy(r *http.Request, body []byte) (any, error) {
	id, err := verb(r, "setIamPolicy")
	if err != nil {
		return nil, err
	}
	if _, found := p.Secrets[id]; !found {
		return nil, notFound("projects/" + p.ID + "/secrets/" + id)
	}
	var asked secretmanager.SetIamPolicyRequest
	if err := json.Unmarshal(body, &asked); err != nil || asked.Policy == nil {
		return nil, Error{Reason: "badRequest", Message: "no policy"}
	}
	return asked.Policy, nil
}

// deleteSecret deletes a secret with its versions.
func (p *Project) deleteSecret(r *http.Request, _ []byte) (any, error) {
	id := r.PathValue("secret")
	if _, found := p.Secrets[id]; !found {
		return nil, notFound("projects/" + p.ID + "/secrets/" + id)
	}
	delete(p.Secrets, id)
	return struct{}{}, nil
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
