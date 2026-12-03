package gcpimage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// environment is a set of variables for TokenSource.
type environment map[string]string

func (e environment) get(name string) string { return e[name] }

// userCredentials writes a file of application-default credentials of a user whose token
// endpoint is tokenURL, and returns its path.
func userCredentials(t *testing.T, dir, tokenURL string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, adcFile)
	data := `{"type": "authorized_user", "client_id": "fixture-client", ` +
		`"client_secret": "fixture-secret", "refresh_token": "fixture-refresh", ` +
		`"token_uri": "` + tokenURL + `"}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// tokenEndpoint stands in for the token endpoint of Google: it gives an access token for the
// refresh token of userCredentials.
func tokenEndpoint(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.PostForm.Get("grant_type") != "refresh_token" ||
			r.PostForm.Get("refresh_token") != "fixture-refresh" {
			http.Error(w, `{"error": "invalid_grant"}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token": "from-the-refresh", "token_type": "Bearer", ` +
			`"expires_in": 3600}`))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestTokenSourceTakesTheAccessTokenOfTheEnvironmentFirst(t *testing.T) {
	home := t.TempDir()
	userCredentials(t, filepath.Join(home, ".config", "gcloud"), "http://127.0.0.1:1/token")
	tokens, err := TokenSource(context.Background(),
		environment{AccessTokenEnv: "from-the-environment"}.get, home)
	if err != nil {
		t.Fatal(err)
	}
	token, err := tokens.Token()
	if err != nil || token.AccessToken != "from-the-environment" {
		t.Fatalf("token = %+v, %v", token, err)
	}
}

// The file of application-default credentials comes from GOOGLE_APPLICATION_CREDENTIALS,
// else from CLOUDSDK_CONFIG, else from the configuration of gcloud in the home directory.
func TestTokenSourceReadsTheFileOfApplicationDefaultCredentials(t *testing.T) {
	endpoint := tokenEndpoint(t)
	home := t.TempDir()
	cases := map[string]func() environment{
		"home": func() environment {
			userCredentials(t, filepath.Join(home, ".config", "gcloud"), endpoint)
			return environment{}
		},
		"CLOUDSDK_CONFIG": func() environment {
			dir := filepath.Join(t.TempDir(), "gcloud")
			userCredentials(t, dir, endpoint)
			return environment{gcloudConfigEnv: dir}
		},
		"GOOGLE_APPLICATION_CREDENTIALS": func() environment {
			return environment{credentialsEnv: userCredentials(t, t.TempDir(), endpoint),
				gcloudConfigEnv: t.TempDir()}
		},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			tokens, err := TokenSource(context.Background(), env().get, home)
			if err != nil {
				t.Fatal(err)
			}
			token, err := tokens.Token()
			if err != nil || token.AccessToken != "from-the-refresh" {
				t.Fatalf("token = %+v, %v", token, err)
			}
		})
	}
}

func TestTokenSourceRefusesMissingOrOtherCredentials(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cases := map[string]struct {
		env  environment
		want string
	}{
		"no file": {environment{}, "run `gcloud auth application-default login`"},
		"a named file that is missing": {environment{credentialsEnv: filepath.Join(dir, "gone")},
			"no Google credentials: set GOOGLE_OAUTH_ACCESS_TOKEN"},
		"not JSON": {environment{credentialsEnv: write("text", "token")}, "are not JSON"},
		"an external account": {environment{credentialsEnv: write("external",
			`{"type": "external_account", "audience": "x"}`)}, `the type "external_account"`},
		"a user without a refresh token": {environment{credentialsEnv: write("user",
			`{"type": "authorized_user", "client_id": 7}`)}, "read the Google credentials"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := TokenSource(context.Background(), c.env.get, t.TempDir())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want one with %q", err, c.want)
			}
		})
	}
}
