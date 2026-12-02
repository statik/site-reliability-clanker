package api

import (
	"net/http"

	"github.com/statik/site-reliability-clanker/internal/release"
)

// versionAnswer is the version of the control plane, and for an admin the newer release.
type versionAnswer struct {
	// Version is the release of the program of the control plane, or "dev".
	Version string `json:"version"`
	// NewerRelease is a release newer than Version. Only an admin gets it, and only when
	// the last daily check found one.
	NewerRelease *release.Notice `json:"newer_release,omitempty"`
}

// getVersion answers the version of the control plane. It never asks GitHub: the
// checker of the core does that once a day, and this reads its last answer.
func (s *Server) getVersion(r *http.Request) (any, error) {
	user, err := s.currentUser(r)
	if err != nil {
		return nil, err
	}
	answer := versionAnswer{Version: s.Version}
	if user.Role == "admin" && s.Releases != nil {
		answer.NewerRelease = s.Releases.Notice()
	}
	return answer, nil
}
