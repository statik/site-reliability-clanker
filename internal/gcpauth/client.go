package gcpauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// ClientFile is the name of the OAuth client of S.R.C. in the directory of the sign-in.
const ClientFile = "oauth-client.json"

// ErrNoClient says that the OAuth client of S.R.C. is not on this machine. Without it the
// sign-in cannot start or renew, and a program can use other credentials.
var ErrNoClient = errors.New("the OAuth client of S.R.C. is not on this machine")

// Client is the OAuth client of S.R.C. at Google: a client of the type Desktop app. Google
// does not treat the secret of such a client as confidential, but the ID names the project
// that holds the client, so neither is in the repository.
type Client struct {
	ID     string
	Secret string
}

// ClientPath is where the OAuth client of S.R.C. is on this machine.
func (g *Google) ClientPath() string { return filepath.Join(g.Dir, ClientFile) }

// LoadClient reads the OAuth client of S.R.C.: the JSON file that the Google Cloud console
// gives for a client of the type Desktop app. The addresses in the file are not used; the
// sign-in always goes to the endpoints of g. A release build will give its own client here.
func (g *Google) LoadClient() (Client, error) {
	path := g.ClientPath()
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Client{}, fmt.Errorf("%w: download the JSON of its Desktop app client from "+
			"the Google Cloud console (APIs & Services, Credentials) and save it at %s with "+
			"mode 0600", ErrNoClient, path)
	case err != nil:
		return Client{}, fmt.Errorf("read the OAuth client of S.R.C.: %w", err)
	case info.Mode().Perm()&0o077 != 0:
		return Client{}, fmt.Errorf("the OAuth client %s can be read by other users: run "+
			"chmod 600 %s", path, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Client{}, fmt.Errorf("read the OAuth client of S.R.C.: %w", err)
	}
	var file struct {
		Installed *struct {
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
		} `json:"installed"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return Client{}, fmt.Errorf("%s is not the JSON of an OAuth client: %w", path, err)
	}
	if file.Installed == nil || file.Installed.ClientID == "" {
		return Client{}, fmt.Errorf("%s is not the JSON of a Desktop app client: create the "+
			"client with the application type Desktop app and download its JSON again", path)
	}
	return Client{ID: file.Installed.ClientID, Secret: file.Installed.ClientSecret}, nil
}
