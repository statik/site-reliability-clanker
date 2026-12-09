// Package gcpsecrets reads the settings of the control plane from Secret Manager, so that the
// machine image carries no secret. It is the counterpart of internal/awsparams: one secret
// holds one setting, and its name is clanker-<env>-<NAME>, such as
// clanker-prod-CLANKER_ADMIN_EMAIL.
package gcpsecrets

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/oauth2"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	secretmanager "google.golang.org/api/secretmanager/v1"
)

// allowedPrefixes are the names of the settings that a secret can give. A secret with
// another setting-like name is an error, so that nobody sets a variable such as PATH from
// the store.
var allowedPrefixes = []string{"CLANKER_", "OPENROUTER_"}

var (
	// envPattern is an environment name: the service accounts of the environment are
	// clanker-<env>-<role>, which Google Cloud limits to 30 characters.
	envPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,11}[a-z0-9]$`)
	// settingShaped is what is left of a secret name after clanker-<env>-, when the secret
	// could be a setting. A name with a lowercase letter or a hyphen, such as
	// postgres-admin or the rest of the name of another environment, is not a setting.
	settingShaped = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
)

// userAgent names the program in each request. It carries nothing about the person.
const userAgent = "clanker"

// NewService returns Secret Manager with the access tokens of source. endpoint is the
// address of a stand-in, or "" for Google.
func NewService(ctx context.Context, source oauth2.TokenSource,
	endpoint string) (*secretmanager.Service, error) {
	options := []option.ClientOption{option.WithTokenSource(source),
		option.WithUserAgent(userAgent)}
	if endpoint != "" {
		options = append(options, option.WithEndpoint(endpoint))
	}
	service, err := secretmanager.NewService(ctx, options...)
	if err != nil {
		return nil, fmt.Errorf("make the client of Secret Manager: %w", err)
	}
	return service, nil
}

// Prefix is the start of the name of each secret of an environment.
func Prefix(env string) string { return "clanker-" + env + "-" }

// Load returns the settings of an environment: for the secret clanker-prod-CLANKER_ADMIN_EMAIL
// and the environment prod, the setting CLANKER_ADMIN_EMAIL. It reads the latest version of
// each such secret, and no other secret. A secret whose latest version is missing, disabled
// or destroyed gives no setting: the home stack makes the secret of CLANKER_GCP_BOOTSTRAP
// with no version, and the bootstrap of the layers adds it. The core then starts without
// the setting, as when the secret does not exist, and logs the name of the secret.
func Load(ctx context.Context, service *secretmanager.Service, project,
	env string) (map[string]string, error) {
	if !envPattern.MatchString(env) {
		return nil, fmt.Errorf("the environment name %q is not valid: use 3 to 13 lowercase "+
			"letters, digits or hyphens, starting with a letter", env)
	}
	names, err := settingNames(ctx, service, project, env)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("there is no secret named %s<NAME> in the project %s",
			Prefix(env), project)
	}
	settings := map[string]string{}
	for _, name := range names {
		value, found, err := read(ctx, service, project, Prefix(env)+name)
		if err != nil {
			return nil, err
		}
		if !found {
			slog.Warn("the secret has no enabled version, so the core does not have the setting",
				"secret", Prefix(env)+name, "setting", name)
			continue
		}
		settings[name] = value
	}
	return settings, nil
}

// settingNames lists the secrets of the environment and returns the setting name of each,
// sorted. It skips a secret that is not named like a setting, such as the database password
// of the home stack or a secret of another environment.
func settingNames(ctx context.Context, service *secretmanager.Service, project,
	env string) ([]string, error) {
	prefix := Prefix(env)
	var names []string
	var invalid error
	call := service.Projects.Secrets.List("projects/" + project).Filter("name:" + prefix).
		PageSize(100).Context(ctx)
	err := call.Pages(ctx, func(page *secretmanager.ListSecretsResponse) error {
		for _, secret := range page.Secrets {
			name, found := strings.CutPrefix(path.Base(secret.Name), prefix)
			if !found || !settingShaped.MatchString(name) {
				continue
			}
			if !allowed(name) {
				invalid = fmt.Errorf("the secret %s is not a setting of the control plane: a "+
					"name starts with %s", path.Base(secret.Name),
					strings.Join(allowedPrefixes, " or "))
				return invalid
			}
			names = append(names, name)
		}
		return nil
	})
	if invalid != nil {
		return nil, invalid
	}
	if err != nil {
		return nil, fmt.Errorf("read the secrets named %s* in the project %s: %w. %s",
			prefix, project, err, advice(err, prefix))
	}
	slices.Sort(names)
	return names, nil
}

func allowed(name string) bool {
	for _, prefix := range allowedPrefixes {
		if strings.HasPrefix(name, prefix) && len(name) > len(prefix) {
			return true
		}
	}
	return false
}

// read returns the latest version of a secret of the project, and whether the secret has
// one that is enabled.
func read(ctx context.Context, service *secretmanager.Service, project,
	id string) (string, bool, error) {
	name := "projects/" + project + "/secrets/" + id + "/versions/latest"
	answer, err := service.Projects.Secrets.Versions.Access(name).Context(ctx).Do()
	if noEnabledVersion(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read the secret %s in the project %s: %w. %s", id,
			project, err, advice(err, id))
	}
	if answer.Payload == nil {
		return "", false, fmt.Errorf("the secret %s in the project %s has no payload", id,
			project)
	}
	data, err := base64.StdEncoding.DecodeString(answer.Payload.Data)
	if err != nil {
		if data, err = base64.URLEncoding.DecodeString(answer.Payload.Data); err != nil {
			return "", false, fmt.Errorf("the payload of the secret %s is not base64: %w", id,
				err)
		}
	}
	return string(data), true, nil
}

// noEnabledVersion reports whether Secret Manager refused a read of the latest version of a
// secret because the secret has no enabled version: it answers 404 for a secret with no
// version, and 400 (FAILED_PRECONDITION) when the latest version is disabled or destroyed.
func noEnabledVersion(err error) bool {
	code := status(err)
	return code == http.StatusNotFound || code == http.StatusBadRequest
}

// advice says what to check after a failed read: the permissions when Secret Manager
// answered with an error, and the network when no answer came.
func advice(err error, what string) string {
	var answer *googleapi.Error
	if errors.As(err, &answer) {
		return "The service account of the instance needs secretmanager.secrets.list on the " +
			"project and secretmanager.versions.access on the secrets named " + what +
			", and the API secretmanager.googleapis.com must be enabled"
	}
	return "No answer came from Secret Manager: check that the instance resolves names and " +
		"reaches secretmanager.googleapis.com"
}
