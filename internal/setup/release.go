package setup

import (
	"net/http"

	"github.com/statik/site-reliability-clanker/internal/release"
)

// getRelease says whether a newer release of S.R.C. is out than this program. The wizard
// asks GitHub once for each start, at the first call; a later call reads that answer. The
// page calls it once, apart from the state, so that a slow GitHub delays nothing. A failed
// check answers no notice, never an error.
func (s *Server) getRelease(*http.Request) (any, error) {
	// The context of the wizard, not of the request: a reload of the page during the
	// request must not end the one check of this start.
	return map[string]*release.Notice{"notice": s.release.Check(s.baseCtx)}, nil
}
