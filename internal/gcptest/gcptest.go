// Package gcptest stands in for the Google Cloud APIs that S.R.C. calls through the REST
// clients of google.golang.org/api, in their wire format: JSON over HTTP, with the error
// body of Google APIs. A test starts a Project, and Compute and Storage return clients that
// reach it through option.WithEndpoint, so the test never reaches Google.
//
// Each service has its own path prefix: Compute Engine below /compute/v1/, Cloud Storage
// below /storage/v1/ and its uploads below /upload/storage/v1/. A service whose real base
// path is the root of its host gets a prefix of its own: the survey of a project reads Cloud
// Resource Manager below /cloudresourcemanager/, Org Policy below /orgpolicy/, Service Usage
// below /serviceusage/ and Vertex AI below /aiplatform/, the permission audit reads IAM
// below /iam/ and Policy Troubleshooter below /policytroubleshooter/, and the broker mints
// access tokens with IAM Credentials below /iamcredentials/.
//
// A Project answers from its fields: Cloud Storage keeps the objects of its buckets, and
// Compute Engine makes images from those objects in operations that end after Pending
// looks. core.go has the parts of the core: its group, its serial port, its images and the
// backups of its database.
package gcptest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"google.golang.org/api/certificatemanager/v1"
	"google.golang.org/api/cloudasset/v1"
	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/option"
	run "google.golang.org/api/run/v2"
	sqladmin "google.golang.org/api/sqladmin/v1"
	storage "google.golang.org/api/storage/v1"
)

// DefaultID is the ID of a project that names none.
const DefaultID = "fixture-project"

// Project is one Google Cloud project as the API clients see it.
type Project struct {
	// ID is the ID of the project, DefaultID when empty.
	ID string
	// Token is the access token that each call must carry. Empty admits any token.
	Token string
	// Buckets are the names of the buckets of Cloud Storage.
	Buckets []string
	// Objects are the contents of the objects of Cloud Storage by "<bucket>/<name>".
	Objects map[string][]byte
	// Images are the images of Compute Engine by name.
	Images map[string]*compute.Image
	// Instances are the instances of Compute Engine in each zone of their Zone.
	Instances []*compute.Instance
	// Pending is how many waits for a new operation answer RUNNING before the operation is
	// DONE.
	Pending int
	// OperationError, when its Reason is set, ends each new operation with that error, as
	// Compute Engine ends an import of a disk that it cannot read.
	OperationError Error
	// Survey is what the read-only survey of the project reads, or nil for nothing.
	Survey *Survey
	// Audit is what the permission audit reads and changes, or nil for nothing.
	Audit *Audit
	// Secrets are the latest values of the secrets of Secret Manager by secret ID. A nil
	// value is a secret with no version.
	Secrets map[string][]byte
	// Resources are the resources of Compute Engine by their collection below the project,
	// such as "regions/us-central1/subnetworks" (home.go).
	Resources map[string][]any
	// Certificates are the answers of Certificate Manager for each certificate by its full
	// name, in order; the last one repeats.
	Certificates map[string][]*certificatemanager.Certificate
	// Assets are the answers of Cloud Asset Inventory, in order; the last one repeats
	// (removal.go).
	Assets [][]*cloudasset.ResourceSearchResult
	// Jobs are the names of the Cloud Run jobs of the project, and Repositories the packages
	// of each repository of Artifact Registry by the ID of the repository (removal.go).
	Jobs         []string
	Repositories map[string][]string
	// Executions are the executions of each Cloud Run job by the name of the job. An
	// execution without a completion time runs (removal.go).
	Executions map[string][]*run.GoogleCloudRunV2Execution
	// SQLInstances are the instances of Cloud SQL, and Backups their backups.
	SQLInstances []*sqladmin.DatabaseInstance
	Backups      []*sqladmin.Backup
	// BackupRuns are the backup runs of the instances of Cloud SQL (core.go).
	BackupRuns []*sqladmin.BackupRun
	// ManagedInstances are the answers of the list of the VMs of each managed instance group
	// by its name, in order; the last one repeats (core.go).
	ManagedInstances map[string][][]*compute.ManagedInstance
	// KeepVMs are the groups whose VMs a resize to 0 does not stop (core.go).
	KeepVMs []string
	// Serial is the output of the serial port of each instance by its name.
	Serial map[string]string
	// AccessTokens are the access tokens that IAM Credentials gives for each service account
	// by its email, and MintTime is the time at which it gives them, the time of the call
	// when zero (iamcredentials.go).
	AccessTokens map[string]string
	MintTime     time.Time

	mu         sync.Mutex
	server     *httptest.Server
	calls      []Call
	failures   []failure
	operations map[string]*operation
	uploads    map[string]*upload
	serial     int
	// latest is the number of the latest version of each secret that a call added, and
	// destroyed the names of the versions that a call destroyed.
	latest    map[string]int
	destroyed map[string][]string
}

// Call is one call that the project answered.
type Call struct {
	// Method is the ID of the method of the API, such as "compute.images.insert".
	Method string
	// Token is the bearer token of the call.
	Token string
	// Body is the body of the call, or the metadata part of an upload.
	Body []byte
	// Path is the path and the query of the request, such as the secret that a call reads.
	Path string
}

// Error is an answer of Google that refuses a call: an HTTP status with the error body of
// Google APIs, or the error of an operation.
type Error struct {
	// Status is the HTTP status, 400 when it is 0.
	Status int
	// Reason is the reason of the error, such as "forbidden" or "notFound".
	Reason  string
	Message string
	// Info is the reason of the ErrorInfo detail of the answer, such as SERVICE_DISABLED for
	// an API that the project has not enabled, or "" for no detail.
	Info string
}

func (e Error) status() int {
	if e.Status == 0 {
		return http.StatusBadRequest
	}
	return e.Status
}

// failure fails the calls of a method, once or always.
type failure struct {
	method string
	err    Error
	once   bool
}

// Start serves the project on a loopback address for the time of the test.
func Start(t testing.TB, p *Project) *Project {
	t.Helper()
	p.server = httptest.NewServer(p.Handler())
	t.Cleanup(p.server.Close)
	return p
}

// Handler prepares the project and returns the handler of its methods, for a stand-in that
// is not a test, such as scripts/verify/fakegoogle.
func (p *Project) Handler() http.Handler {
	if p.ID == "" {
		p.ID = DefaultID
	}
	p.Objects = orEmpty(p.Objects)
	if p.Images == nil {
		p.Images = map[string]*compute.Image{}
	}
	p.operations, p.uploads = map[string]*operation{}, map[string]*upload{}
	return p.routes()
}

// URL is the address of a project that Start serves.
func (p *Project) URL() string { return p.server.URL }

func orEmpty(objects map[string][]byte) map[string][]byte {
	if objects == nil {
		return map[string][]byte{}
	}
	return objects
}

// Compute returns a client of Compute Engine that reaches the project with the tokens of ts.
func (p *Project) Compute(t testing.TB, ts oauth2.TokenSource) *compute.Service {
	t.Helper()
	service, err := compute.NewService(t.Context(), p.options(ts, "/compute/v1/")...)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

// Storage returns a client of Cloud Storage that reaches the project with the tokens of ts.
func (p *Project) Storage(t testing.TB, ts oauth2.TokenSource) *storage.Service {
	t.Helper()
	service, err := storage.NewService(t.Context(), p.options(ts, "/storage/v1/")...)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func (p *Project) options(ts oauth2.TokenSource, prefix string) []option.ClientOption {
	return []option.ClientOption{option.WithEndpoint(p.server.URL + prefix),
		option.WithTokenSource(ts)}
}

// Update changes the fields of the project while it serves.
func (p *Project) Update(change func(*Project)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change(p)
}

// Fail makes each call of a method fail with err.
func (p *Project) Fail(method string, err Error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failures = append(p.failures, failure{method: method, err: err})
}

// FailOnce makes the next call of a method fail with err.
func (p *Project) FailOnce(method string, err Error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failures = append(p.failures, failure{method: method, err: err, once: true})
}

// Calls returns the calls of a method, or every call for "".
func (p *Project) Calls(method string) []Call {
	p.mu.Lock()
	defer p.mu.Unlock()
	calls := []Call{}
	for _, call := range p.calls {
		if method == "" || call.Method == method {
			calls = append(calls, call)
		}
	}
	return calls
}

// Object returns the content of an object and whether it exists.
func (p *Project) Object(bucket, name string) ([]byte, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	data, found := p.Objects[bucket+"/"+name]
	return data, found
}

// routes are the methods that the project answers.
func (p *Project) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /upload/storage/v1/b/{bucket}/o", p.upload)
	mux.HandleFunc("DELETE /storage/v1/b/{bucket}/o/{object}",
		p.answer("storage.objects.delete", p.deleteObject))
	mux.HandleFunc("GET /storage/v1/b/{bucket}/o/{object}",
		p.answer("storage.objects.get", p.getObject))
	mux.HandleFunc("GET /storage/v1/b/{bucket}", p.answer("storage.buckets.get", p.getBucket))
	mux.HandleFunc("POST /compute/v1/projects/{project}/global/images",
		p.answer("compute.images.insert", p.insertImage))
	mux.HandleFunc("GET /compute/v1/projects/{project}/global/images/{image}",
		p.answer("compute.images.get", p.getImage))
	mux.HandleFunc("POST /compute/v1/projects/{project}/global/operations/{operation}/wait",
		p.answer("compute.globalOperations.wait", p.waitOperation))
	p.surveyRoutes(mux)
	p.auditRoutes(mux)
	p.secretRoutes(mux)
	p.instanceRoutes(mux)
	p.homeRoutes(mux)
	p.removalRoutes(mux)
	p.coreRoutes(mux)
	p.iamCredentialsRoutes(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, Error{Status: http.StatusNotImplemented, Reason: "notImplemented",
			Message: "gcptest does not answer " + r.Method + " " + r.URL.Path})
	})
	return mux
}

// handler answers one call while the project is locked. It returns the answer, or an Error.
type handler func(r *http.Request, body []byte) (any, error)

// answer records a call of a method, checks its token and the failures of the method, and
// answers it with h.
func (p *Project) answer(method string, h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := readBody(r)
		if err != nil {
			writeError(w, Error{Reason: "badRequest", Message: err.Error()})
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if refusal := p.admit(method, r, body); refusal != nil {
			writeError(w, *refusal)
			return
		}
		answer, err := h(r, body)
		switch {
		case err != nil:
			writeError(w, asError(err))
		case answer == nil:
			w.WriteHeader(http.StatusNoContent)
		default:
			writeJSON(w, http.StatusOK, answer)
		}
	}
}

// admit records a call and returns the refusal of its token or of a failure of its method.
// The project must be locked.
func (p *Project) admit(method string, r *http.Request, body []byte) *Error {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	p.calls = append(p.calls, Call{Method: method, Token: token, Body: body,
		Path: r.URL.RequestURI()})
	if p.Token != "" && token != p.Token {
		return &Error{Status: http.StatusUnauthorized, Reason: "authError",
			Message: "Request had invalid authentication credentials."}
	}
	if r.PathValue("project") != "" && r.PathValue("project") != p.ID {
		return &Error{Status: http.StatusNotFound, Reason: "notFound",
			Message: fmt.Sprintf("The resource 'projects/%s' was not found",
				r.PathValue("project"))}
	}
	for index, f := range p.failures {
		if f.method != method {
			continue
		}
		if f.once {
			p.failures = append(p.failures[:index], p.failures[index+1:]...)
		}
		return &f.err
	}
	return nil
}

func readBody(r *http.Request) ([]byte, error) {
	defer r.Body.Close()
	return io.ReadAll(r.Body)
}

func asError(err error) Error {
	var refusal Error
	if errors.As(err, &refusal) {
		return refusal
	}
	return Error{Status: http.StatusInternalServerError, Reason: "backendError",
		Message: err.Error()}
}

func (e Error) Error() string { return e.Reason + ": " + e.Message }

// writeJSON writes an answer. A failed write fails the call in the client.
func writeJSON(w http.ResponseWriter, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		status, data = http.StatusInternalServerError, []byte(`{"error": {"code": 500, `+
			`"message": "gcptest: encode the answer"}}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// writeError writes the error body of Google APIs, which googleapi.CheckResponse reads.
func writeError(w http.ResponseWriter, e Error) {
	body := map[string]any{"code": e.status(), "message": e.Message,
		"errors": []map[string]string{{"reason": e.Reason, "message": e.Message,
			"domain": "global"}}}
	if e.Info != "" {
		body["details"] = []map[string]string{{
			"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": e.Info,
			"domain": "googleapis.com"}}
	}
	writeJSON(w, e.status(), map[string]any{"error": body})
}
