// Package api is the HTTP interface of the control plane. The dashboard uses nothing else.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/statik/site-reliability-clanker/internal/agent"
	"github.com/statik/site-reliability-clanker/internal/audit"
	"github.com/statik/site-reliability-clanker/internal/broker"
	"github.com/statik/site-reliability-clanker/internal/chatops"
	"github.com/statik/site-reliability-clanker/internal/detect"
	"github.com/statik/site-reliability-clanker/internal/forge"
	"github.com/statik/site-reliability-clanker/internal/monitor"
	"github.com/statik/site-reliability-clanker/internal/notify"
	"github.com/statik/site-reliability-clanker/internal/ollama"
	"github.com/statik/site-reliability-clanker/internal/orchestrator"
	"github.com/statik/site-reliability-clanker/internal/pack"
	"github.com/statik/site-reliability-clanker/internal/release"
	"github.com/statik/site-reliability-clanker/internal/sim"
	"github.com/statik/site-reliability-clanker/internal/store"
)

// Server holds the components that the handlers call.
type Server struct {
	// App is the application pack of the environments.
	App      pack.Pack
	Orch     *orchestrator.Orchestrator
	Audit    *audit.Log
	Forge    *forge.Forge
	Broker   *broker.Broker
	Monitor  *monitor.Monitor
	Notifier *notify.Notifier
	Agent    *agent.Agent
	Detector *detect.Detector
	Sim      *sim.Simulator
	Clock    *sim.Clock
	// Web is the built dashboard. Nil serves the API only.
	Web fs.FS
	// Runners serves the runners of the jobs, below /runner/v1/. Each request carries the
	// token of one job. The user header means nothing there.
	Runners http.Handler
	// DefaultUser is the user of the person who set up a control plane with no sign-in.
	// The dashboard starts as this user, and a request that names a user who does not
	// exist acts as this user: a browser can still hold the name of a demo user from
	// another environment. Empty means that such a request is refused.
	DefaultUser string
	// Identify returns the user behind a request, or ErrNotSignedIn. When it is set, every
	// route needs a user except the health path, the sign-in and the runner path. Nil is
	// the demo: the dashboard names its user in a header, which is not authentication.
	Identify func(r *http.Request) (orchestrator.User, error)
	// SignIn serves the sign-in below /auth/. It is set together with Identify.
	SignIn http.Handler
	// Tokens makes, lists and revokes the tokens of programs. It is set together with
	// Identify; nil answers that there are no tokens.
	Tokens TokenStore
	// Teams is the endpoint where Microsoft Teams sends the clicks of people. No user is
	// signed in there: the handler accepts only a request that the platform signed. Nil
	// leaves the endpoint out. Slack has no endpoint: its clicks come over the Socket Mode
	// connection that the core opens.
	Teams http.Handler
	// Slack runs the Slack app and changes it while the control plane runs. It is set
	// together with Identify; nil answers that there is no Slack app.
	Slack *chatops.SlackControl
	// LocalModel starts and stops the model server on the machine of the control plane.
	// Nil on a target that cannot start a program: the settings then say that the local
	// inference is not available.
	LocalModel *ollama.Control
	// Version is the release of this program, or "dev".
	Version string
	// Releases knows whether a newer release of S.R.C. is out. Nil never says so.
	Releases *release.Checker
	// PublicURL is the address of the dashboard as a person opens it, with no slash at the
	// end. The answer to a push links the work item with it. Empty links nothing.
	PublicURL string
	// Generated returns the value of a generated input of a pack, which the core makes from
	// the signing key of its broker (internal/packinputs). Nil gives no value.
	Generated func(name, input string) (string, error)

	// tasks are the tasks that requests started in the background.
	tasks sync.WaitGroup
}

// ErrNotSignedIn means that a request carries no valid sign-in.
var ErrNotSignedIn = errors.New("not signed in")

// statusError carries an HTTP status with an error.
type statusError struct {
	status int
	err    error
}

func (e statusError) Error() string { return e.err.Error() }

func badRequest(format string, args ...any) error {
	return statusError{http.StatusBadRequest, fmt.Errorf(format, args...)}
}

func notFound(err error) error { return statusError{http.StatusNotFound, err} }

func forbidden(err error) error { return statusError{http.StatusForbidden, err} }

// Forbidden marks err as the answer to a person who is known and may not do this.
func Forbidden(err error) error { return forbidden(err) }

type handler func(r *http.Request) (any, error)

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		// The client went away. Nothing more can be sent.
		return
	}
}

func wrap(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		value, err := h(r)
		if err != nil {
			writeJSON(w, errorStatus(err), map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, value)
	}
}

// errorStatus returns the HTTP status of the error of a handler. A statement after the end
// of the session of the writer lock gets 503: the control plane takes the lock again.
func errorStatus(err error) int {
	var se statusError
	switch {
	case errors.As(err, &se):
		return se.status
	case errors.Is(err, ErrNotSignedIn):
		return http.StatusUnauthorized
	case errors.Is(err, orchestrator.ErrForbidden):
		return http.StatusForbidden
	case errors.Is(err, orchestrator.ErrConflict):
		return http.StatusConflict
	case errors.Is(err, orchestrator.ErrInvalid):
		return http.StatusBadRequest
	case errors.Is(err, store.ErrWriterLost):
		return http.StatusServiceUnavailable
	case strings.Contains(err.Error(), "does not exist"):
		return http.StatusNotFound
	}
	return http.StatusInternalServerError
}

func decodeBody(r *http.Request, into any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return badRequest("decode request body: %v", err)
	}
	return nil
}

func intParam(r *http.Request, name string, fallback int) int {
	value, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil {
		return fallback
	}
	return value
}

// currentUser names the user behind a request. With a sign-in it is the signed-in person,
// and the X-Clanker-User header means nothing. In the demo it is the user that the
// dashboard names in that header from its user switcher, which is not authentication.
func (s *Server) currentUser(r *http.Request) (orchestrator.User, error) {
	if s.Identify != nil {
		return s.Identify(r)
	}
	name := r.Header.Get("X-Clanker-User")
	if name == "" {
		name = "dave"
	}
	user, err := s.Orch.GetUser(name)
	if err != nil && s.DefaultUser != "" {
		user, err = s.Orch.GetUser(s.DefaultUser)
	}
	if err != nil {
		return orchestrator.User{}, forbidden(err)
	}
	return user, nil
}

// routeTable returns the routes of the API that answer JSON, by their patterns. The tools
// of the MCP server call these handlers too.
func (s *Server) routeTable() map[string]handler {
	return map[string]handler{
		"GET /api/v1/auth":                            s.getAuth,
		"GET /api/v1/me":                              s.getMe,
		"POST /api/v1/me/seen":                        s.postSeen,
		"GET /api/v1/users":                           s.getUsers,
		"GET /api/v1/overview":                        s.getOverview,
		"GET /api/v1/work-items":                      s.getWorkItems,
		"GET /api/v1/work-items/{id}":                 s.getWorkItem,
		"POST /api/v1/work-items/{id}/decision":       s.postDecision,
		"POST /api/v1/work-items/{id}/run-again":      s.postRunAgain,
		"POST /api/v1/work-items/{id}/verify-again":   s.postVerifyAgain,
		"POST /api/v1/work-items/{id}/resolve":        s.postResolveIncident,
		"POST /api/v1/work-items/{id}/runbook":        s.postIncidentRunbook,
		"POST /api/v1/work-items/{id}/debug-session":  s.postIncidentDebugSession,
		"POST /api/v1/work-items/{id}/propose-change": s.postIncidentChange,
		"GET /api/v1/work-items/{id}/plans/{layer}":   s.getPlanJSON,
		"GET /api/v1/jobs/{id}/log":                   s.getJobLog,
		"GET /api/v1/events":                          s.getEvents,
		"GET /api/v1/audit/verify":                    s.getAuditVerify,
		"GET /api/v1/audit/evidence":                  s.getEvidence,
		"GET /api/v1/timeline":                        s.getTimeline,
		"GET /api/v1/topology":                        s.getTopology,
		"GET /api/v1/posture":                         s.getPosture,
		"GET /api/v1/health":                          s.getHealth,
		"GET /api/v1/observation":                     s.getObservation,
		"POST " + CollectorPath:                       s.postMetrics,
		"GET /api/v1/access":                          s.getAccess,
		"GET /api/v1/findings":                        s.getFindings,
		"GET /api/v1/notifications":                   s.getNotifications,
		"GET /api/v1/forge/repos":                     s.getRepos,
		"GET /api/v1/forge/repos/{repo}/tree":         s.getTree,
		"GET /api/v1/forge/repos/{repo}/blob":         s.getBlob,
		"GET /api/v1/forge/repos/{repo}/log":          s.getLog,
		"GET /api/v1/forge/pulls":                     s.getPulls,
		"GET /api/v1/forge/pulls/{id}":                s.getPull,
		"POST /api/v1/forge/pulls":                    s.postPull,
		"GET /api/v1/chat":                            s.getChat,
		"POST /api/v1/chat":                           s.postChat,
		"GET /api/v1/agent/calls":                     s.getAgentCalls,
		"GET /api/v1/sim":                             s.getSim,
		"POST /api/v1/sim/advance":                    s.postSimAdvance,
		"POST /api/v1/sim/scenes/{name}":              s.postSimScene,
		"POST /api/v1/debug-sessions":                 s.postDebugSession,
		"GET /api/v1/runbooks":                        s.getRunbooks,
		"POST /api/v1/runbooks/{pack}/{name}":         s.postRunbook,
		"POST /api/v1/notifications/digest":           s.postDigest,
		"POST /api/v1/environments/{env}/blank-slate": s.postBlankSlate,
		"POST /api/v1/environments/{env}/teardown":    s.postTeardown,
		"GET /api/v1/packs":                           s.getPacks,
		"GET /api/v1/environments/{env}/packs":        s.getEnvironmentPacks,
		"POST /api/v1/environments/{env}/packs":       s.postEnvironmentPack,

		"DELETE /api/v1/environments/{env}/packs/{name}":           s.deleteEnvironmentPack,
		"POST /api/v1/environments/{env}/packs/{name}/credentials": s.postPackCredentials,
		"POST /api/v1/environments/{env}/packs/{name}/inputs":      s.postPackInputs,
		"GET /api/v1/settings/model":                               s.getModelSettings,
		"GET /api/v1/settings/approvals":                           s.getApprovalSettings,
		"GET /api/v1/version":                                      s.getVersion,
		"POST /api/v1/settings/model/local/start":                  s.postLocalModelStart,
		"POST /api/v1/settings/model/local/stop":                   s.postLocalModelStop,

		"POST /api/v1/environments/{env}/drift-check":                     s.postDriftCheck,
		"GET /api/v1/environments/{env}/drift":                            s.getDrift,
		"POST /api/v1/environments/{env}/drift/keep":                      s.postDriftKeep,
		"POST /api/v1/environments/{env}/drift/delegations":               s.postDelegation,
		"DELETE /api/v1/environments/{env}/drift/delegations/{work_item}": s.deleteDelegation,

		"POST /api/v1/runbooks/{pack}/{name}/standing-approval":   s.postStandingApproval,
		"DELETE /api/v1/runbooks/{pack}/{name}/standing-approval": s.deleteStandingApproval,

		"GET /api/v1/tokens":         s.getTokens,
		"POST /api/v1/tokens":        s.postToken,
		"DELETE /api/v1/tokens/{id}": s.deleteToken,

		"GET /api/v1/settings/slack":             s.getSlack,
		"GET /api/v1/settings/slack/manifest":    s.getSlackManifest,
		"POST /api/v1/settings/slack/check":      s.postSlackCheck,
		"POST /api/v1/settings/slack/channels":   s.postSlackChannels,
		"POST /api/v1/settings/slack/join":       s.postSlackJoin,
		"POST /api/v1/settings/slack/test":       s.postSlackTest,
		"POST /api/v1/settings/slack/save":       s.postSlackSave,
		"POST /api/v1/settings/slack/channel":    s.postSlackChannel,
		"POST /api/v1/settings/slack/disconnect": s.postSlackDisconnect,
	}
}

// Handler returns the routes of the control plane.
func (s *Server) Handler() (http.Handler, error) {
	mux := http.NewServeMux()
	routes := s.routeTable()
	for pattern, h := range routes {
		mux.HandleFunc(pattern, wrap(h))
	}
	mux.Handle(MCPPath, s.mcpHandler(routes))
	mux.HandleFunc("GET /api/v1/events/stream", s.streamEvents)
	gitHandler, err := s.Forge.HTTPHandler("/git/", s.receiver())
	if err != nil {
		return nil, err
	}
	mux.Handle("/git/", gitHandler)
	if s.Runners != nil {
		mux.Handle("/runner/v1/", s.Runners)
	}
	s.chatRoutes(mux)
	if s.Web != nil {
		mux.Handle("/", spaHandler(s.Web))
	}
	// A load balancer asks this path whether the control plane is up. The header names the
	// release of the program, so that the installer sees which core answers.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if s.Version != "" {
			w.Header().Set(release.VersionHeader, s.Version)
		}
		fmt.Fprintln(w, "ok")
	})
	if s.Identify == nil {
		return mux, nil
	}
	if s.SignIn == nil {
		return nil, errors.New("the API has a way to identify a user and no sign-in")
	}
	mux.Handle("/auth/", s.SignIn)
	return s.gate(mux), nil
}

// chatRoutes adds the endpoint of Teams when it is configured.
func (s *Server) chatRoutes(mux *http.ServeMux) {
	if s.Teams != nil {
		mux.Handle(chatops.TeamsPath, s.Teams)
	}
}

// getAuth tells the dashboard whether people sign in or the demo names the user.
func (s *Server) getAuth(*http.Request) (any, error) {
	return map[string]any{"sign_in": s.Identify != nil, "default_user": s.DefaultUser}, nil
}

// open reports whether a path needs no signed-in user: the health path, the sign-in, the
// runner path, where each request carries the token of one job, the endpoint of Teams,
// where each request carries the signature of the platform, the path of the collectors,
// where each request carries the token of one environment, and the MCP path, whose handler
// checks the bearer token of each request itself.
func open(path string) bool {
	return path == "/healthz" || strings.HasPrefix(path, "/auth/") ||
		strings.HasPrefix(path, "/runner/v1/") || path == chatops.TeamsPath ||
		path == CollectorPath || path == MCPPath
}

// gitPush reports whether a request is a part of a push with the git client: the list of
// references for a push, or the objects.
func gitPush(r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/git/") {
		return false
	}
	return strings.HasSuffix(r.URL.Path, "/git-receive-pack") ||
		r.URL.Query().Get("service") == "git-receive-pack"
}

// refusal writes the error of a refused request. git shows the text of an answer in plain
// text to the person, as lines "remote: …"; the dashboard reads JSON.
func refusal(w http.ResponseWriter, r *http.Request, status int, text string) {
	if !strings.HasPrefix(r.URL.Path, "/git/") {
		writeJSON(w, status, map[string]string{"error": text})
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintln(w, text)
}

// refuse answers a request that the gate does not let through.
func refuse(w http.ResponseWriter, r *http.Request, err error) {
	var se statusError
	switch {
	case errors.Is(err, ErrNotSignedIn):
		git := strings.HasPrefix(r.URL.Path, "/git/")
		if r.Method == http.MethodGet && !git && !strings.HasPrefix(r.URL.Path, "/api/") {
			// A browser that opens a page goes to the sign-in.
			http.Redirect(w, r, "/auth/login?return="+url.QueryEscape(r.URL.RequestURI()),
				http.StatusFound)
			return
		}
		text := "not signed in"
		if git {
			// With this header git asks its credential helper for the token.
			w.Header().Set("WWW-Authenticate", `Basic realm="clanker"`)
			text = "not signed in: give a token from Settings in the dashboard, or from " +
				"clanker login, as the password"
		}
		refusal(w, r, http.StatusUnauthorized, text)
	case errors.As(err, &se):
		refusal(w, r, se.status, err.Error())
	default:
		refusal(w, r, http.StatusInternalServerError, err.Error())
	}
}

// gate lets a request through only when a known user is signed in, with a token whose
// scope covers the path when it carries a token. A browser that opens a page goes to the
// sign-in. Every other request gets an error and no content.
func (s *Server) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.outOfScope(w, r) {
			return
		}
		if open(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		user, err := s.Identify(r)
		if err != nil {
			refuse(w, r, err)
			return
		}
		if gitPush(r) && user.Role != "approver" && user.Role != "admin" {
			refusal(w, r, http.StatusForbidden, user.Name+" has role "+user.Role+
				"; a push needs one of: approver, admin")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// spaHandler serves the dashboard files and falls back to index.html for client routes.
func spaHandler(web fs.FS) http.Handler {
	files := http.FileServerFS(web)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		if path == "" {
			path = "index.html"
		}
		if _, err := fs.Stat(web, path); err != nil {
			r = r.Clone(r.Context())
			r.URL.Path = "/"
		}
		files.ServeHTTP(w, r)
	})
}

func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is not supported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	events, stop := s.Audit.Subscribe()
	defer stop()
	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()
	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			fmt.Fprint(w, ": heartbeat\n\n")
			flusher.Flush()
		case e := <-events:
			data, err := json.Marshal(e)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "id: %d\nevent: audit\ndata: %s\n\n", e.Seq, data)
			flusher.Flush()
		}
	}
}
