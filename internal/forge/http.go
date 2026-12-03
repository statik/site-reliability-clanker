package forge

import (
	"compress/gzip"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-git/go-git/v5/plumbing/format/pktline"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/capability"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/server"
)

const (
	uploadPack  = "git-upload-pack"
	receivePack = "git-receive-pack"
)

// loader gives the git library the storage of the repository that a request names.
type loader struct{ forge *Forge }

func (l loader) Load(endpoint *transport.Endpoint) (storer.Storer, error) {
	s, err := l.forge.storage(strings.Trim(endpoint.Path, "/"))
	if err != nil {
		return nil, transport.ErrRepositoryNotFound
	}
	return s, nil
}

// HTTPHandler serves clone, fetch and push over the smart HTTP protocol of git, so that a
// git client can use a repository of the forge. Mount it at prefix, for example "/git/".
// The address of a repository is <prefix><name>.git. receive decides on each push; nil
// uses ProtectedRefs.
func (f *Forge) HTTPHandler(prefix string, receive Receiver) (http.Handler, error) {
	if receive == nil {
		receive = ProtectedRefs
	}
	gitServer := server.NewServer(loader{forge: f})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, prefix)
		name, action, found := strings.Cut(rest, ".git/")
		if !found || name == "" || strings.Contains(name, "/") || !f.Exists(name) {
			http.NotFound(w, r)
			return
		}
		endpoint, err := transport.NewEndpoint("/" + name)
		if err != nil {
			http.Error(w, "the repository name is not valid", http.StatusBadRequest)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		switch {
		case action == "info/refs" && r.Method == http.MethodGet:
			advertise(w, r, gitServer, endpoint)
		case action == uploadPack && r.Method == http.MethodPost:
			serveUploadPack(w, r, gitServer, endpoint)
		case action == receivePack && r.Method == http.MethodPost:
			f.serveReceivePack(w, r, name, receive)
		default:
			http.NotFound(w, r)
		}
	}), nil
}

// fail answers a request that the git library could not serve. The client shows the text.
func fail(w http.ResponseWriter, what string, err error) {
	slog.Error("git over HTTP", "step", what, "error", err)
	http.Error(w, what+": "+err.Error(), http.StatusInternalServerError)
}

// advertise answers the first request of a client: the references of the repository.
func advertise(w http.ResponseWriter, r *http.Request, gitServer transport.Transport,
	endpoint *transport.Endpoint) {
	service := r.URL.Query().Get("service")
	var references *packp.AdvRefs
	switch service {
	case uploadPack:
		session, err := gitServer.NewUploadPackSession(endpoint, nil)
		if err != nil {
			fail(w, "open the repository", err)
			return
		}
		defer session.Close()
		if references, err = session.AdvertisedReferencesContext(r.Context()); err != nil {
			fail(w, "list the references", err)
			return
		}
	case receivePack:
		session, err := gitServer.NewReceivePackSession(endpoint, nil)
		if err != nil {
			fail(w, "open the repository", err)
			return
		}
		defer session.Close()
		if references, err = session.AdvertisedReferencesContext(r.Context()); err != nil {
			fail(w, "list the references", err)
			return
		}
		// The forge answers a push itself, with messages on the side band.
		if err := references.Capabilities.Add(capability.Sideband64k); err != nil {
			fail(w, "list the capabilities", err)
			return
		}
	default:
		http.Error(w, "the forge serves only the smart HTTP protocol of git", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/x-"+service+"-advertisement")
	encoder := pktline.NewEncoder(w)
	if err := encoder.Encodef("# service=%s\n", service); err != nil {
		return
	}
	if err := encoder.Flush(); err != nil {
		return
	}
	if err := references.Encode(w); err != nil {
		slog.Error("git over HTTP", "step", "send the references", "error", err)
	}
}

// body returns the request body, unpacked when the client compressed it.
func body(r *http.Request) (io.ReadCloser, error) {
	if r.Header.Get("Content-Encoding") != "gzip" {
		return r.Body, nil
	}
	unpacked, err := gzip.NewReader(r.Body)
	if err != nil {
		return nil, fmt.Errorf("unpack the request: %w", err)
	}
	return unpacked, nil
}

func serveUploadPack(w http.ResponseWriter, r *http.Request, gitServer transport.Transport,
	endpoint *transport.Endpoint) {
	input, err := body(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer input.Close()
	request := packp.NewUploadPackRequest()
	if err := request.Decode(input); err != nil {
		http.Error(w, "read the fetch request: "+err.Error(), http.StatusBadRequest)
		return
	}
	session, err := gitServer.NewUploadPackSession(endpoint, nil)
	if err != nil {
		fail(w, "open the repository", err)
		return
	}
	defer session.Close()
	response, err := session.UploadPack(r.Context(), request)
	if err != nil {
		fail(w, "make the pack", err)
		return
	}
	defer response.Close()
	w.Header().Set("Content-Type", "application/x-"+uploadPack+"-result")
	if err := response.Encode(w); err != nil {
		slog.Error("git over HTTP", "step", "send the pack", "error", err)
	}
}

// protectedBranch says why a push must not create, move or remove a branch that the push
// names, or is empty when the push may. The main branch is what the control plane plans
// and applies, and it holds the policy rules: it changes only when the forge merges a pull
// request after the approvals. The branch upstream and the branches of the pull requests
// of a release change only when the core imports a release: a push to upstream would
// change the base of the next merge, and a push to the branch of such a pull request would
// bring other code under the title of the release.
func protectedBranch(list []RefUpdate) string {
	for _, update := range list {
		branch, _ := update.Branch()
		switch {
		case update.Ref == branchRef(mainBranch).String():
			return "the branch main changes only through a pull request: push another " +
				"branch and open a pull request"
		case update.Ref == branchRef(UpstreamBranch).String(),
			strings.HasPrefix(update.Ref, branchRef(ReleaseBranchPrefix).String()):
			return fmt.Sprintf("the branch %s changes only when the core imports a release: "+
				"push another branch and open a pull request", branch)
		}
	}
	return ""
}

// serveReceivePack answers a push. The Receiver decides; the forge writes the objects and
// moves the references, and reports the result per reference.
func (f *Forge) serveReceivePack(w http.ResponseWriter, r *http.Request, repo string,
	receive Receiver) {
	input, err := body(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer input.Close()
	request := packp.NewReferenceUpdateRequest()
	if err := request.Decode(input); err != nil {
		http.Error(w, "read the push request: "+err.Error(), http.StatusBadRequest)
		return
	}
	list := updates(request)
	result := receive(r, Push{Repo: repo, Updates: list}, func() error {
		return f.storePush(repo, request.Packfile, list)
	})
	if result.Refused != "" {
		// git sends the whole pack before it reads the answer.
		if _, err := io.Copy(io.Discard, request.Packfile); err != nil {
			slog.Warn("git over HTTP", "step", "read the refused push", "error", err)
		}
		slog.Info("git over HTTP: push refused", "repo", repo, "reason", result.Refused)
	}
	w.Header().Set("Content-Type", "application/x-"+receivePack+"-result")
	if err := report(w, request.Capabilities, list, result); err != nil {
		slog.Error("git over HTTP", "step", "send the push status", "error", err)
	}
}
