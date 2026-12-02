package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	// Repo is the repository of S.R.C. on GitHub.
	Repo = "statik/site-reliability-clanker"
	// DefaultAPI is the API of GitHub.
	DefaultAPI = "https://api.github.com"

	// requestTimeout bounds the request. The answer takes less than a second.
	requestTimeout = 10 * time.Second
	// maxBody caps the answer. A release is some kilobytes of JSON.
	maxBody = 1 << 20
)

// ErrNoRelease means that the repository has no release, or none that is not a draft or a
// prerelease.
var ErrNoRelease = errors.New("GitHub knows no release of " + Repo)

// NotesURL returns the page of a release on GitHub: its notes and its downloads.
func NotesURL(tag string) string {
	return "https://github.com/" + Repo + "/releases/tag/" + url.PathEscape(tag)
}

// Client asks GitHub for the newest release, without a token.
type Client struct {
	// API is the address of the API. Empty means DefaultAPI. Tests use a local server.
	API string
	// Version is the version of this program. The User-Agent of the request carries it,
	// and it is the only fact about the installation that the request carries.
	Version string
	// HTTP sends the request. Nil means a client with the settings of the environment,
	// such as HTTPS_PROXY.
	HTTP *http.Client
}

// Latest returns the tag of the newest release that is not a draft or a prerelease.
func (c Client) Latest(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	api := c.API
	if api == "" {
		api = DefaultAPI
	}
	address := api + "/repos/" + Repo + "/releases/latest"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", fmt.Errorf("make the request for %s: %w", address, err)
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	request.Header.Set("User-Agent", "site-reliability-clanker/"+c.Version)
	client := c.HTTP
	if client == nil {
		client = &http.Client{}
	}
	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("ask %s: %w", address, err)
	}
	defer func() { _ = response.Body.Close() }()
	if err := statusError(response); err != nil {
		return "", err
	}
	return readTag(response.Body)
}

// statusError says why GitHub did not answer with the release.
func statusError(response *http.Response) error {
	switch response.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		return ErrNoRelease
	case http.StatusForbidden, http.StatusTooManyRequests:
		return fmt.Errorf("GitHub refused the request with %s; the limit of requests "+
			"without a token is probably reached, and the next check asks again",
			response.Status)
	}
	return fmt.Errorf("GitHub answered %s", response.Status)
}

func readTag(body io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxBody+1))
	if err != nil {
		return "", fmt.Errorf("read the answer of GitHub: %w", err)
	}
	if len(data) > maxBody {
		return "", fmt.Errorf("the answer of GitHub is larger than %d bytes, which no "+
			"release is", maxBody)
	}
	var release struct {
		Tag string `json:"tag_name"`
	}
	if err := json.Unmarshal(data, &release); err != nil {
		return "", fmt.Errorf("decode the answer of GitHub: %w", err)
	}
	if release.Tag == "" {
		return "", errors.New("the answer of GitHub has no tag_name")
	}
	return release.Tag, nil
}
