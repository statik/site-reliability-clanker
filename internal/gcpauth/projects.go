package gcpauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"

	"golang.org/x/oauth2"
)

// maxProjectPages bounds the pages of the list of projects.
const maxProjectPages = 50

// Project is a Google Cloud project that the person can see.
type Project struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Client returns an HTTP client that calls the Google APIs with the sign-in of source.
func (g *Google) Client(source oauth2.TokenSource) *http.Client {
	return &http.Client{Transport: &oauth2.Transport{Source: source, Base: g.HTTP.Transport},
		Timeout: g.HTTP.Timeout}
}

// Projects lists the active projects that the person can see, by ID, with the method
// projects.search of Cloud Resource Manager v3.
func (g *Google) Projects(ctx context.Context, source oauth2.TokenSource) ([]Project, error) {
	client := g.Client(source)
	projects := []Project{}
	next := ""
	for range maxProjectPages {
		query := url.Values{"query": {"state:ACTIVE"}}
		if next != "" {
			query.Set("pageToken", next)
		}
		var page struct {
			Projects []struct {
				ProjectID   string `json:"projectId"`
				DisplayName string `json:"displayName"`
			} `json:"projects"`
			NextPageToken string `json:"nextPageToken"`
		}
		address := g.Endpoints.ResourceManager + "/v3/projects:search?" + query.Encode()
		if err := getJSON(ctx, client, address, &page); err != nil {
			return nil, fmt.Errorf("list the Google Cloud projects: %w", err)
		}
		for _, project := range page.Projects {
			projects = append(projects, Project{ID: project.ProjectID, Name: project.DisplayName})
		}
		if next = page.NextPageToken; next == "" {
			sort.Slice(projects, func(i, j int) bool { return projects[i].ID < projects[j].ID })
			return projects, nil
		}
	}
	return nil, fmt.Errorf("list the Google Cloud projects: more than %d pages", maxProjectPages)
}

// getJSON reads one answer of a Google API.
func getJSON(ctx context.Context, client *http.Client, address string, into any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return apiError(response.StatusCode, body)
	}
	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("decode the answer: %w", err)
	}
	return nil
}

// apiError describes an error answer of a Google API: its status and its message. An
// answer 401 means that Google refused the sign-in.
func apiError(status int, body []byte) error {
	var answer struct {
		Error struct {
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &answer)
	if status == http.StatusUnauthorized {
		return fmt.Errorf("%w (HTTP 401 %s)", ErrSignInEnded, answer.Error.Message)
	}
	if answer.Error.Message == "" {
		return fmt.Errorf("HTTP %d", status)
	}
	return fmt.Errorf("HTTP %d %s: %s", status, answer.Error.Status, answer.Error.Message)
}
