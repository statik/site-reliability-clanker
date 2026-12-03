package gcpimage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	compute "google.golang.org/api/compute/v1"
)

// The variables that name the credentials of TokenSource. AccessTokenEnv holds an access
// token, such as one of `gcloud auth print-access-token`. credentialsEnv names a file of
// application-default credentials. gcloudConfigEnv is the configuration directory of
// gcloud, which holds the file of `gcloud auth application-default login`.
const (
	AccessTokenEnv  = "GOOGLE_OAUTH_ACCESS_TOKEN"
	credentialsEnv  = "GOOGLE_APPLICATION_CREDENTIALS"
	gcloudConfigEnv = "CLOUDSDK_CONFIG"
	adcFile         = "application_default_credentials.json"
)

// TokenSource returns the credentials of an import from the environment and from gcloud: the
// access token of GOOGLE_OAUTH_ACCESS_TOKEN, else the file of application-default
// credentials of a user or of a service account. It reads the file of
// GOOGLE_APPLICATION_CREDENTIALS, else the file of gcloud in CLOUDSDK_CONFIG or in
// <home>/.config/gcloud. It makes no call: the first token of a file comes with the first
// call of the importer. It never asks the metadata server of an instance.
func TokenSource(ctx context.Context, getenv func(string) string, home string) (
	oauth2.TokenSource, error) {
	if token := getenv(AccessTokenEnv); token != "" {
		return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token,
			TokenType: "Bearer"}), nil
	}
	path := getenv(credentialsEnv)
	if path == "" {
		dir := getenv(gcloudConfigEnv)
		if dir == "" {
			dir = filepath.Join(home, ".config", "gcloud")
		}
		path = filepath.Join(dir, adcFile)
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no Google credentials: set %s, for example to the output of "+
			"`gcloud auth print-access-token`, or run `gcloud auth application-default "+
			"login`, which writes %s", AccessTokenEnv, path)
	}
	if err != nil {
		return nil, fmt.Errorf("read the Google credentials %s: %w", path, err)
	}
	return fileTokenSource(ctx, path, data)
}

// fileTokenSource reads a file of application-default credentials of a user or of a service
// account. Another type, such as an external account, could run a program or reach another
// address, so it is refused.
func fileTokenSource(ctx context.Context, path string, data []byte) (oauth2.TokenSource,
	error) {
	var file struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("the Google credentials %s are not JSON: %w", path, err)
	}
	kind := google.CredentialsType(file.Type)
	if kind != google.AuthorizedUser && kind != google.ServiceAccount {
		return nil, fmt.Errorf("the Google credentials %s have the type %q: use the "+
			"credentials of a user (%s) or of a service account (%s)", path, file.Type,
			google.AuthorizedUser, google.ServiceAccount)
	}
	credentials, err := google.CredentialsFromJSONWithType(ctx, data, kind,
		compute.CloudPlatformScope)
	if err != nil {
		return nil, fmt.Errorf("read the Google credentials %s: %w", path, err)
	}
	return credentials.TokenSource, nil
}
