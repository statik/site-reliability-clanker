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

// destroyedState is the state of a version of a secret whose payload Secret Manager deleted.
const destroyedState = "DESTROYED"

// Setting is one setting of an environment in Secret Manager whose secret the home stack on
// Google Cloud makes with no version, and whose value a person adds: the secret
// clanker-<env>-<NAME>, which only the core reads.
type Setting struct {
	Project string
	Env     string
	// Name is the name of the setting, such as CLANKER_GCP_BOOTSTRAP.
	Name string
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

// Write adds value as a new version of the secret of the setting when the latest version
// holds another value, and reports whether it added one. The secret must exist: the home
// stack makes it, with the core as its only reader, so a person needs only
// secretmanager.versions.access and secretmanager.versions.add on it. It checks the setting
// before any call.
func Write(ctx context.Context, service *secretmanager.Service, s Setting,
	value []byte) (bool, error) {
	if err := s.check(); err != nil {
		return false, err
	}
	same, err := holds(ctx, service, s, value)
	if err != nil || same {
		return false, err
	}
	payload := &secretmanager.SecretPayload{Data: base64.StdEncoding.EncodeToString(value)}
	_, err = service.Projects.Secrets.AddVersion(s.path(),
		&secretmanager.AddSecretVersionRequest{Payload: payload}).Context(ctx).Do()
	if status(err) == http.StatusNotFound {
		return false, fmt.Errorf("the secret %s does not exist in the project %s: the home "+
			"stack makes it. Install the home first with `clanker install --cloud gcp`, then "+
			"run the command again", s.ID(), s.Project)
	}
	if err != nil {
		return false, fmt.Errorf("add a version to the secret %s: %w", s.ID(), err)
	}
	return true, nil
}

// holds reports whether the latest version of the secret holds value. A secret whose latest
// version is missing, disabled or destroyed holds nothing, and so does a secret that does
// not exist: AddVersion says so.
func holds(ctx context.Context, service *secretmanager.Service, s Setting,
	value []byte) (bool, error) {
	answer, err := service.Projects.Secrets.Versions.Access(s.path() + "/versions/latest").
		Context(ctx).Do()
	if noEnabledVersion(err) {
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

// DestroyVersions destroys each version of the secret of the setting that is not destroyed,
// so that the secret holds no value and the core starts without the setting. It returns how
// many it destroyed. The secret stays for the destroy of the home stack, which made it; a
// secret that does not exist has no version.
func DestroyVersions(ctx context.Context, service *secretmanager.Service,
	s Setting) (int, error) {
	if err := s.check(); err != nil {
		return 0, err
	}
	var names []string
	err := service.Projects.Secrets.Versions.List(s.path()).Context(ctx).Pages(ctx,
		func(page *secretmanager.ListSecretVersionsResponse) error {
			for _, version := range page.Versions {
				if version.State != destroyedState {
					names = append(names, version.Name)
				}
			}
			return nil
		})
	if status(err) == http.StatusNotFound {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("list the versions of the secret %s in the project %s: %w",
			s.ID(), s.Project, err)
	}
	for _, name := range names {
		_, err := service.Projects.Secrets.Versions.Destroy(name,
			&secretmanager.DestroySecretVersionRequest{}).Context(ctx).Do()
		if err != nil {
			return 0, fmt.Errorf("destroy the version %s of the secret %s: %w", name, s.ID(),
				err)
		}
	}
	return len(names), nil
}

// status returns the HTTP status of a refusal of Google, or 0.
func status(err error) int {
	var answer *googleapi.Error
	if errors.As(err, &answer) {
		return answer.Code
	}
	return 0
}
