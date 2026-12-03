// Package kubetest is a Kubernetes API server in memory, for the tests of the teardown. It
// keeps objects by their API path and answers GET, list and DELETE as a cluster does: a
// deleted object goes some requests later, the objects that it controls go with it, and a
// deleted pod whose controller still exists comes back under a new name.
package kubetest

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Grace is the number of requests after a DELETE before the object is gone.
const Grace = 2

// Server is the API server. Each request is one step of the controllers of the cluster.
type Server struct {
	*httptest.Server
	// Token is the bearer token that each request must carry. Empty: none.
	Token string
	// OnDelete is called with the path of each DELETE before it is answered.
	OnDelete func(path string)

	mu             sync.Mutex
	objects        map[string]map[string]any
	deleting       map[string]int
	requests       []string
	authorizations []string
	created        int
}

// Start starts a server with TLS that the test stops.
func Start(t *testing.T) *Server {
	t.Helper()
	s := &Server{objects: map[string]map[string]any{}, deleting: map[string]int{}}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// CAData returns the certificate of the server, PEM in base64, as a kubeconfig has it.
func (s *Server) CAData() string {
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})
	return base64.StdEncoding.EncodeToString(block)
}

// Kubeconfig returns a kubeconfig in JSON for the server, with the token of the server.
func (s *Server) Kubeconfig() []byte {
	config := map[string]any{
		"apiVersion": "v1", "kind": "Config", "current-context": "test",
		"clusters": []any{map[string]any{"name": "test", "cluster": map[string]any{
			"server": s.URL, "certificate-authority-data": s.CAData()}}},
		"users": []any{map[string]any{"name": "test", "user": map[string]any{
			"token": s.Token}}},
		"contexts": []any{map[string]any{"name": "test", "context": map[string]any{
			"cluster": "test", "user": "test"}}},
	}
	data, err := json.Marshal(config)
	if err != nil {
		panic(err)
	}
	return data
}

// Add puts an object at its API path.
func (s *Server) Add(path string, object map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[path] = object
	if field(object, "status", "phase") == "Released" &&
		field(object, "spec", "persistentVolumeReclaimPolicy") == "Delete" &&
		!stuck(object) {
		s.deleting[path] = Grace
	}
}

// Has reports whether an object is at the path.
func (s *Server) Has(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, found := s.objects[path]
	return found
}

// Paths returns the paths of the objects, sorted.
func (s *Server) Paths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	paths := []string{}
	for path := range s.objects {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return paths
}

// Authorizations returns the Authorization header of each request, in order.
func (s *Server) Authorizations() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.authorizations)
}

// Requests returns each request as METHOD and path, in order.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.authorizations = append(s.authorizations, r.Header.Get("Authorization"))
	s.mu.Unlock()
	if s.Token != "" && r.Header.Get("Authorization") != "Bearer "+s.Token {
		answer(w, http.StatusUnauthorized, status("Unauthorized"))
		return
	}
	if r.Method == http.MethodDelete && s.OnDelete != nil {
		s.OnDelete(r.URL.Path)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, r.Method+" "+r.URL.RequestURI())
	s.step()
	switch r.Method {
	case http.MethodGet:
		s.get(w, r)
	case http.MethodDelete:
		s.remove(w, r.URL.Path)
	default:
		answer(w, http.StatusMethodNotAllowed, status("method not allowed"))
	}
}

// step lets the deleted objects go whose time has come.
func (s *Server) step() {
	for path, left := range s.deleting {
		if left > 1 {
			s.deleting[path] = left - 1
			continue
		}
		delete(s.deleting, path)
		delete(s.objects, path)
	}
}

func (s *Server) get(w http.ResponseWriter, r *http.Request) {
	if object, found := s.objects[r.URL.Path]; found {
		answer(w, http.StatusOK, object)
		return
	}
	items := []any{}
	selector := r.URL.Query().Get("labelSelector")
	for _, path := range slices.Sorted(maps.Keys(s.objects)) {
		if inList(r.URL.Path, path) && hasLabel(s.objects[path], selector) {
			items = append(items, s.objects[path])
		}
	}
	if len(items) == 0 && !isList(r.URL.Path) {
		answer(w, http.StatusNotFound, status("not found"))
		return
	}
	answer(w, http.StatusOK, map[string]any{"kind": "List", "items": items})
}

var (
	namespaced = regexp.MustCompile(`^(/api/v1|/apis/[^/]+/[^/]+)/namespaces/[^/]+/([^/]+)/[^/]+$`)
	lists      = regexp.MustCompile(`^(/api/v1|/apis/[^/]+/[^/]+)(/namespaces/[^/]+)?/[a-z]+$`)
)

func isList(path string) bool { return lists.MatchString(path) }

// inList reports whether the object at path is in the list at list: a list of a
// namespace, a list of every namespace, or a list of cluster objects.
func inList(list, path string) bool {
	if strings.HasPrefix(path, list+"/") && !strings.Contains(path[len(list)+1:], "/") {
		return true
	}
	match := namespaced.FindStringSubmatch(path)
	return match != nil && list == match[1]+"/"+match[2]
}

func hasLabel(object map[string]any, selector string) bool {
	if selector == "" {
		return true
	}
	key, value, _ := strings.Cut(selector, "=")
	labels, _ := field(object, "metadata", "labels").(map[string]any)
	return labels[key] == value
}

// remove deletes the object at path, the objects that it controls, and starts a new pod for
// a deleted pod whose controller stays.
func (s *Server) remove(w http.ResponseWriter, path string) {
	object, found := s.objects[path]
	if !found {
		answer(w, http.StatusNotFound, status("not found"))
		return
	}
	s.markDeleted(path)
	answer(w, http.StatusOK, object)
}

func (s *Server) markDeleted(path string) {
	object := s.objects[path]
	metadata, _ := object["metadata"].(map[string]any)
	if _, deleting := metadata["deletionTimestamp"]; !deleting {
		metadata["deletionTimestamp"] = time.Now().UTC().Format(time.RFC3339)
	}
	if _, counting := s.deleting[path]; !counting && !stuck(object) {
		s.deleting[path] = Grace
	}
	for _, other := range slices.Sorted(maps.Keys(s.objects)) {
		if other != path && controllerPath(s.objects[other]) == path {
			s.markDeleted(other)
		}
	}
	if s.restarts(path, object) {
		s.startAgain(path, object)
	}
}

// restarts reports whether a deleted object is a pod whose controller lives.
func (s *Server) restarts(path string, object map[string]any) bool {
	owner := controllerPath(object)
	return strings.Contains(path, "/pods/") && owner != "" && s.alive(owner)
}

// alive reports whether an object exists and is not deleted.
func (s *Server) alive(path string) bool {
	object, found := s.objects[path]
	return found && field(object, "metadata", "deletionTimestamp") == nil
}

// startAgain adds a new pod for a deleted pod of a controller, as the controller does.
func (s *Server) startAgain(path string, object map[string]any) {
	s.created++
	var copied map[string]any
	data, _ := json.Marshal(object)
	_ = json.Unmarshal(data, &copied)
	metadata := copied["metadata"].(map[string]any)
	delete(metadata, "deletionTimestamp")
	name := fmt.Sprintf("%s-again-%d", metadata["name"], s.created)
	metadata["name"] = name
	s.objects[path[:strings.LastIndex(path, "/")+1]+name] = copied
}

// controllers are the paths of the collections of the controller kinds in a namespace.
var controllers = map[string]string{
	"ReplicaSet": "/apis/apps/v1/namespaces/%s/replicasets/%s",
	"Deployment": "/apis/apps/v1/namespaces/%s/deployments/%s",
	"Job":        "/apis/batch/v1/namespaces/%s/jobs/%s",
	"CronJob":    "/apis/batch/v1/namespaces/%s/cronjobs/%s",
}

// controllerPath returns the path of the controller of an object, or "".
func controllerPath(object map[string]any) string {
	refs, _ := field(object, "metadata", "ownerReferences").([]any)
	namespace, _ := field(object, "metadata", "namespace").(string)
	for _, ref := range refs {
		owner, _ := ref.(map[string]any)
		format, known := controllers[fmt.Sprint(owner["kind"])]
		if owner["controller"] == true && known {
			return fmt.Sprintf(format, namespace, owner["name"])
		}
	}
	return ""
}

// stuck reports whether a finalizer keeps the object after its deletion.
func stuck(object map[string]any) bool {
	finalizers, _ := field(object, "metadata", "finalizers").([]any)
	return len(finalizers) > 0
}

func field(object map[string]any, keys ...string) any {
	var value any = object
	for _, key := range keys {
		parent, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value = parent[key]
	}
	return value
}

func status(message string) map[string]any {
	return map[string]any{"kind": "Status", "apiVersion": "v1", "message": message}
}

func answer(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}
