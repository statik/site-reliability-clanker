package gcpsecrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"google.golang.org/api/googleapi"
	secretmanager "google.golang.org/api/secretmanager/v1"
)

// readerRole lets the reader of a setting read the versions of its secret.
const readerRole = "roles/secretmanager.secretAccessor"

// Setting is one setting of an environment in Secret Manager, as the home stack on Google
// Cloud keeps the settings of the core: the secret clanker-<env>-<NAME>, with one replica in
// the region of the environment, which only its reader can read.
type Setting struct {
	Project string
	Region  string
	Env     string
	// Name is the name of the setting, such as CLANKER_GCP_BOOTSTRAP.
	Name string
	// Reader is the only member that reads the secret, such as the service account of the
	// core as serviceAccount:<email>.
	Reader string
	// Labels go on the secret when Write makes it.
	Labels map[string]string
}

// ID returns the ID of the secret of the setting, such as clanker-prod-CLANKER_GCP_BOOTSTRAP.
func (s Setting) ID() string { return Prefix(s.Env) + s.Name }

func (s Setting) path() string { return "projects/" + s.Project + "/secrets/" + s.ID() }

// check refuses a setting that Load would not read as a setting of the environment.
func (s Setting) check() error {
	if !envPattern.MatchString(s.Env) {
		return fmt.Errorf("the environment name %q is not valid: use 3 to 13 lowercase "+
			"letters, digits or hyphens, starting with a letter", s.Env)
	}
	if !settingShaped.MatchString(s.Name) || !allowed(s.Name) {
		return fmt.Errorf("%q is not the name of a setting of the control plane: a name "+
			"starts with %s", s.Name, strings.Join(allowedPrefixes, " or "))
	}
	if s.Project == "" {
		return fmt.Errorf("the setting %s names no project", s.Name)
	}
	return nil
}

// checkWrite refuses a setting that check refuses, and one with no region for the replica
// or no reader.
func (s Setting) checkWrite() error {
	if err := s.check(); err != nil {
		return err
	}
	if s.Region == "" || s.Reader == "" {
		return fmt.Errorf("the setting %s names no region or no reader", s.Name)
	}
	return nil
}

// Write makes the secret of the setting when it does not exist, makes its reader the only
// member of the policy of the secret, and adds value as a new version when the latest
// version holds another value. It reports whether it added a version. It checks the setting
// before any call.
func Write(ctx context.Context, service *secretmanager.Service, s Setting,
	value []byte) (bool, error) {
	if err := s.checkWrite(); err != nil {
		return false, err
	}
	if err := create(ctx, service, s); err != nil {
		return false, err
	}
	if err := setReader(ctx, service, s); err != nil {
		return false, err
	}
	same, err := holds(ctx, service, s, value)
	if err != nil || same {
		return false, err
	}
	payload := &secretmanager.SecretPayload{Data: base64.StdEncoding.EncodeToString(value)}
	_, err = service.Projects.Secrets.AddVersion(s.path(),
		&secretmanager.AddSecretVersionRequest{Payload: payload}).Context(ctx).Do()
	if err != nil {
		return false, fmt.Errorf("add a version to the secret %s: %w", s.ID(), err)
	}
	return true, nil
}

// setReader makes the reader of the setting the only member of the policy of its secret.
func setReader(ctx context.Context, service *secretmanager.Service, s Setting) error {
	policy := &secretmanager.Policy{Bindings: []*secretmanager.Binding{
		{Role: readerRole, Members: []string{s.Reader}}}}
	_, err := service.Projects.Secrets.SetIamPolicy(s.path(),
		&secretmanager.SetIamPolicyRequest{Policy: policy}).Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("make %s the only reader of the secret %s: %w", s.Reader, s.ID(),
			err)
	}
	return nil
}

// create makes the secret of the setting with no version. A secret that exists stays as it
// is.
func create(ctx context.Context, service *secretmanager.Service, s Setting) error {
	secret := &secretmanager.Secret{Labels: s.Labels, Replication: &secretmanager.Replication{
		UserManaged: &secretmanager.UserManaged{Replicas: []*secretmanager.Replica{
			{Location: s.Region}}}}}
	_, err := service.Projects.Secrets.Create("projects/"+s.Project, secret).
		SecretId(s.ID()).Context(ctx).Do()
	if err == nil || status(err) == http.StatusConflict {
		return nil
	}
	return fmt.Errorf("make the secret %s in the project %s: %w", s.ID(), s.Project, err)
}

// holds reports whether the latest version of the secret holds value. A secret whose latest
// version is missing, disabled or destroyed holds nothing.
func holds(ctx context.Context, service *secretmanager.Service, s Setting,
	value []byte) (bool, error) {
	answer, err := service.Projects.Secrets.Versions.Access(s.path() + "/versions/latest").
		Context(ctx).Do()
	if code := status(err); code == http.StatusNotFound || code == http.StatusBadRequest {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the latest version of the secret %s: %w", s.ID(), err)
	}
	if answer.Payload == nil {
		return false, nil
	}
	data, err := base64.StdEncoding.DecodeString(answer.Payload.Data)
	if err != nil {
		return false, fmt.Errorf("the payload of the secret %s is not base64: %w", s.ID(), err)
	}
	return bytes.Equal(data, value), nil
}

// Delete deletes the secret of the setting with its versions, and reports whether it did. A
// secret that does not exist is not an error.
func Delete(ctx context.Context, service *secretmanager.Service, s Setting) (bool, error) {
	if err := s.check(); err != nil {
		return false, err
	}
	_, err := service.Projects.Secrets.Delete(s.path()).Context(ctx).Do()
	if status(err) == http.StatusNotFound {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("delete the secret %s in the project %s: %w", s.ID(),
			s.Project, err)
	}
	return true, nil
}

// status returns the HTTP status of a refusal of Google, or 0.
func status(err error) int {
	var answer *googleapi.Error
	if errors.As(err, &answer) {
		return answer.Code
	}
	return 0
}
