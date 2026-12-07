package gcptest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// How an execution of CloudRun ends.
const (
	ExecutionSucceeded = "SUCCEEDED"
	ExecutionFailed    = "FAILED"
	ExecutionCancelled = "CANCELLED"
	// ExecutionRunning never ends by itself: only a cancel ends it.
	ExecutionRunning = "RUNNING"
)

// CloudRun stands in for the Cloud Run Admin API v2, below /v2/, for the jobs of the runners:
// jobs.run with overrides, which answers an operation whose metadata is the new execution,
// executions.get and executions.cancel. It answers with the error body of Google APIs.
type CloudRun struct {
	// Project and Region name the jobs: DefaultID and us-central1 when empty.
	Project, Region string
	// Jobs are the names of the Cloud Run jobs that exist.
	Jobs []string
	// Token is the access token that each call must carry. Empty admits any token.
	Token string
	// Pending is how many gets of a new execution answer it as running before it ends.
	Pending int
	// Outcome is how each new execution ends: ExecutionSucceeded when empty.
	Outcome string
	// FailedMessage is the message of the condition Completed of a failed execution.
	FailedMessage string
	// Unnamed makes the operation of each run name no execution.
	Unnamed bool

	mu         sync.Mutex
	server     *httptest.Server
	calls      []Call
	failures   []failure
	executions []*Execution
}

// Execution is one execution that CloudRun started.
type Execution struct {
	// Job is the name of the job, and Name the full name of the execution.
	Job, Name string
	// Env are the variables of the overrides of the container, by name.
	Env map[string]string
	// Container is the name of the container of the overrides.
	Container string
	TaskCount int
	// Timeout is the timeout of the overrides, such as "4200s".
	Timeout   string
	Cancelled bool

	gets int
}

// ID is the last part of the name of the execution, which a task reads from the variable
// CLOUD_RUN_EXECUTION.
func (e Execution) ID() string { return e.Name[strings.LastIndex(e.Name, "/")+1:] }

// StartCloudRun serves c for the time of the test and returns the root of the API, to give
// to a client as its URL.
func StartCloudRun(t testing.TB, c *CloudRun) string {
	t.Helper()
	if c.Project == "" {
		c.Project = DefaultID
	}
	if c.Region == "" {
		c.Region = "us-central1"
	}
	mux := http.NewServeMux()
	jobs := "/v2/projects/{project}/locations/{location}/jobs/"
	mux.HandleFunc("POST "+jobs+"{action}", c.answer("run.jobs.run", c.run))
	mux.HandleFunc("GET "+jobs+"{job}/executions/{execution}",
		c.answer("run.executions.get", c.get))
	mux.HandleFunc("POST "+jobs+"{job}/executions/{action}",
		c.answer("run.executions.cancel", c.cancel))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, Error{Status: http.StatusNotImplemented, Reason: "notImplemented",
			Message: "gcptest does not answer " + r.Method + " " + r.URL.Path})
	})
	c.server = httptest.NewServer(mux)
	t.Cleanup(c.server.Close)
	return c.server.URL + "/v2/"
}

// Fail makes each call of a method fail with err.
func (c *CloudRun) Fail(method string, err Error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failures = append(c.failures, failure{method: method, err: err})
}

// FailOnce makes the next call of a method fail with err.
func (c *CloudRun) FailOnce(method string, err Error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failures = append(c.failures, failure{method: method, err: err, once: true})
}

// Calls returns the calls of a method, or every call for "".
func (c *CloudRun) Calls(method string) []Call {
	c.mu.Lock()
	defer c.mu.Unlock()
	calls := []Call{}
	for _, call := range c.calls {
		if method == "" || call.Method == method {
			calls = append(calls, call)
		}
	}
	return calls
}

// Executions returns a copy of each execution that was started, in order.
func (c *CloudRun) Executions() []Execution {
	c.mu.Lock()
	defer c.mu.Unlock()
	copies := []Execution{}
	for _, execution := range c.executions {
		copies = append(copies, *execution)
	}
	return copies
}

// answer records a call of a method, checks its token, its project and location and the
// failures of the method, and answers it with h while c is locked.
func (c *CloudRun) answer(method string, h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := readBody(r)
		if err != nil {
			writeError(w, Error{Reason: "badRequest", Message: err.Error()})
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if refusal := c.admit(method, r, body); refusal != nil {
			writeError(w, *refusal)
			return
		}
		answer, err := h(r, body)
		if err != nil {
			writeError(w, asError(err))
			return
		}
		writeJSON(w, http.StatusOK, answer)
	}
}

// admit records a call and returns the refusal of its token, of its place or of a failure
// of its method. c must be locked.
func (c *CloudRun) admit(method string, r *http.Request, body []byte) *Error {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	c.calls = append(c.calls, Call{Method: method, Token: token, Body: body,
		Path: r.URL.RequestURI()})
	if c.Token != "" && token != c.Token {
		return &Error{Status: http.StatusUnauthorized, Reason: "UNAUTHENTICATED",
			Message: "Request had invalid authentication credentials."}
	}
	if r.PathValue("project") != c.Project || r.PathValue("location") != c.Region {
		return &Error{Status: http.StatusNotFound, Reason: "NOT_FOUND",
			Message: fmt.Sprintf("Location %s of project %s has no such resource",
				r.PathValue("location"), r.PathValue("project"))}
	}
	for index, f := range c.failures {
		if f.method != method {
			continue
		}
		if f.once {
			c.failures = append(c.failures[:index], c.failures[index+1:]...)
		}
		return &f.err
	}
	return nil
}

// runRequest is the body of jobs.run.
type runRequest struct {
	Overrides struct {
		ContainerOverrides []struct {
			Name string `json:"name"`
			Env  []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"env"`
		} `json:"containerOverrides"`
		TaskCount int    `json:"taskCount"`
		Timeout   string `json:"timeout"`
	} `json:"overrides"`
}

// run starts an execution of a job and answers the operation of the run.
func (c *CloudRun) run(r *http.Request, body []byte) (any, error) {
	job, isRun := strings.CutSuffix(r.PathValue("action"), ":run")
	if !isRun {
		return nil, Error{Status: http.StatusNotFound, Reason: "NOT_FOUND",
			Message: "no such method " + r.PathValue("action")}
	}
	if !c.hasJob(job) {
		return nil, Error{Status: http.StatusNotFound, Reason: "NOT_FOUND",
			Message: "Resource 'jobs/" + job + "' was not found"}
	}
	var request runRequest
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, Error{Reason: "INVALID_ARGUMENT", Message: "the body is not a RunJobRequest"}
	}
	execution := &Execution{Job: job, Env: map[string]string{},
		TaskCount: request.Overrides.TaskCount, Timeout: request.Overrides.Timeout}
	for _, container := range request.Overrides.ContainerOverrides {
		execution.Container = container.Name
		for _, variable := range container.Env {
			execution.Env[variable.Name] = variable.Value
		}
	}
	parent := "projects/" + c.Project + "/locations/" + c.Region
	execution.Name = fmt.Sprintf("%s/jobs/%s/executions/%s-%05d", parent, job, job,
		len(c.executions)+1)
	c.executions = append(c.executions, execution)
	metadata := map[string]any{"@type": "type.googleapis.com/google.cloud.run.v2.Execution",
		"name": execution.Name, "job": job, "taskCount": execution.TaskCount}
	if c.Unnamed {
		delete(metadata, "name")
	}
	return map[string]any{"name": fmt.Sprintf("%s/operations/run-%d", parent,
		len(c.executions)), "metadata": metadata}, nil
}

func (c *CloudRun) hasJob(job string) bool {
	for _, name := range c.Jobs {
		if name == job {
			return true
		}
	}
	return false
}

// find returns the execution of a request, or the error of a missing one.
func (c *CloudRun) find(r *http.Request, id string) (*Execution, error) {
	for _, execution := range c.executions {
		if execution.Job == r.PathValue("job") && execution.ID() == id {
			return execution, nil
		}
	}
	return nil, Error{Status: http.StatusNotFound, Reason: "NOT_FOUND",
		Message: "Resource 'executions/" + id + "' was not found"}
}

// get answers an execution: running for its first Pending gets, then ended with Outcome. A
// cancelled execution has ended.
func (c *CloudRun) get(r *http.Request, _ []byte) (any, error) {
	execution, err := c.find(r, r.PathValue("execution"))
	if err != nil {
		return nil, err
	}
	execution.gets++
	answer := map[string]any{"name": execution.Name, "job": execution.Job,
		"taskCount": execution.TaskCount, "runningCount": 1}
	outcome := c.Outcome
	if outcome == "" {
		outcome = ExecutionSucceeded
	}
	if execution.Cancelled {
		outcome = ExecutionCancelled
	} else if execution.gets <= c.Pending || outcome == ExecutionRunning {
		return answer, nil
	}
	answer["runningCount"] = 0
	answer["completionTime"] = "2026-12-07T12:00:00Z"
	completed := map[string]any{"type": "Completed", "state": "CONDITION_SUCCEEDED",
		"message": "Execution completed successfully in 2m3s."}
	switch outcome {
	case ExecutionFailed:
		answer["failedCount"] = 1
		completed["state"], completed["message"] = "CONDITION_FAILED", c.FailedMessage
		completed["executionReason"] = "NON_ZERO_EXIT_CODE"
	case ExecutionCancelled:
		answer["cancelledCount"] = 1
		completed["state"], completed["message"] = "CONDITION_FAILED", "The execution was "+
			"cancelled."
		completed["executionReason"] = "CANCELLED"
	default:
		answer["succeededCount"] = 1
	}
	answer["conditions"] = []map[string]any{completed}
	return answer, nil
}

// cancel marks an execution as cancelled and answers the operation of the cancel.
func (c *CloudRun) cancel(r *http.Request, _ []byte) (any, error) {
	id, isCancel := strings.CutSuffix(r.PathValue("action"), ":cancel")
	if !isCancel {
		return nil, Error{Status: http.StatusNotFound, Reason: "NOT_FOUND",
			Message: "no such method " + r.PathValue("action")}
	}
	execution, err := c.find(r, id)
	if err != nil {
		return nil, err
	}
	execution.Cancelled = true
	return map[string]any{"name": execution.Name + "/operations/cancel",
		"metadata": map[string]any{"name": execution.Name}}, nil
}
