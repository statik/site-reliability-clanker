package forge

import (
	"bufio"
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/go-git/go-git/v5/plumbing/format/pktline"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/capability"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/sideband"
	"github.com/go-git/go-git/v5/storage"
)

// A push comes to the forge as one request of the smart HTTP protocol: the references to
// change and a pack with the new objects. The forge decides on each push with a Receiver,
// then writes the objects and moves the references itself. It answers with report-status,
// so that git shows a refusal as "! [remote rejected] <branch> (<reason>)": git does not
// show the body of an HTTP error to the person who pushed. With the side band it sends
// messages too, which git shows as "remote: <message>".

// RefUpdate is one reference that a push creates, moves or removes. Old and New are the
// commits in hex; the zero hash means that the reference does not exist before or after.
type RefUpdate struct {
	Ref      string
	Old, New string
}

// Branch returns the branch of the reference, and false for a reference that is not a
// branch, such as a tag.
func (u RefUpdate) Branch() (string, bool) {
	return strings.CutPrefix(u.Ref, "refs/heads/")
}

// Creates reports whether the update makes a new reference.
func (u RefUpdate) Creates() bool { return plumbing.NewHash(u.Old).IsZero() }

// Deletes reports whether the update removes the reference.
func (u RefUpdate) Deletes() bool { return plumbing.NewHash(u.New).IsZero() }

// Push is a push as a Receiver sees it.
type Push struct {
	Repo    string
	Updates []RefUpdate
}

// PushResult is what a Receiver decided on a push.
type PushResult struct {
	// Refused, when it is not empty, refuses every update of the push with this reason.
	Refused string
	// Messages go to the client as lines "remote: …".
	Messages []string
}

// Receiver decides on a push. When it accepts the push it calls store, which writes the
// objects and moves each reference only from the commit that the client saw. An error of
// store is the refusal of the push. A Receiver must not call store when it refuses.
type Receiver func(r *http.Request, push Push, store func() error) PushResult

// ErrPushStale means that a reference of a push moved after the client read it.
var ErrPushStale = errors.New("the branch moved after git read it: fetch, then push again")

// ProtectedRefs is the Receiver of a forge with no sign-in: it refuses a push that changes
// main, upstream or a branch of a release, and stores the others.
func ProtectedRefs(_ *http.Request, push Push, store func() error) PushResult {
	if reason := protectedBranch(push.Updates); reason != "" {
		return PushResult{Refused: reason}
	}
	if err := store(); err != nil {
		return PushResult{Refused: err.Error()}
	}
	return PushResult{}
}

// updates returns the references that the request changes.
func updates(request *packp.ReferenceUpdateRequest) []RefUpdate {
	list := make([]RefUpdate, 0, len(request.Commands))
	for _, command := range request.Commands {
		list = append(list, RefUpdate{Ref: command.Name.String(), Old: command.Old.String(),
			New: command.New.String()})
	}
	return list
}

// unpack writes the objects of the pack of a push. A push that only removes references
// has no pack, and neither has one whose commits the forge has: then the body ends.
func unpack(s *sqlStorage, pack io.Reader, list []RefUpdate) error {
	needed := false
	for _, update := range list {
		needed = needed || !update.Deletes()
	}
	buffered := bufio.NewReader(pack)
	if _, err := buffered.Peek(1); !needed || errors.Is(err, io.EOF) {
		return nil
	}
	if err := packfile.UpdateObjectStorage(s, buffered); err != nil {
		return fmt.Errorf("unpack the objects of the push: %w", err)
	}
	return nil
}

// moveRef changes one reference from the commit that the client saw. A reference that
// moved since then is not changed: ErrPushStale.
func moveRef(s *sqlStorage, update RefUpdate) error {
	name := plumbing.ReferenceName(update.Ref)
	current, err := s.Reference(name)
	switch {
	case errors.Is(err, plumbing.ErrReferenceNotFound):
		current = nil
	case err != nil:
		return err
	}
	if stale(update, current) {
		return ErrPushStale
	}
	if update.Deletes() {
		return removeRef(s, name, update.Old)
	}
	if _, err := s.EncodedObject(plumbing.CommitObject, plumbing.NewHash(update.New)); err != nil {
		return fmt.Errorf("the push has no commit %s for %s: %w", update.New, name.Short(), err)
	}
	err = s.CheckAndSetReference(plumbing.NewHashReference(name, plumbing.NewHash(update.New)),
		current)
	if errors.Is(err, storage.ErrReferenceHasChanged) {
		return ErrPushStale
	}
	return err
}

// stale reports whether a reference is not where the client saw it: it exists for a new
// reference, is missing for one to move, or points at another commit.
func stale(update RefUpdate, current *plumbing.Reference) bool {
	if current == nil {
		return !update.Creates()
	}
	return update.Creates() || current.Hash().String() != update.Old
}

// removeRef removes a reference only while it points at old.
func removeRef(s *sqlStorage, name plumbing.ReferenceName, old string) error {
	result, err := s.db.Exec(`DELETE FROM git_refs WHERE repo = $1 AND name = $2 AND
		target = $3`, s.repo, name.String(), old)
	if err != nil {
		return fmt.Errorf("remove %s of %s: %w", name.Short(), s.repo, err)
	}
	if removed, _ := result.RowsAffected(); removed == 0 {
		return ErrPushStale
	}
	return nil
}

// storePush writes the objects of a push and moves its references. The references move
// in one step of the forge, so that no change of the core runs between two of them.
func (f *Forge) storePush(repo string, pack io.Reader, list []RefUpdate) error {
	s, err := f.storage(repo)
	if err != nil {
		return err
	}
	if err := unpack(s, pack, list); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, update := range list {
		if err := moveRef(s, update); err != nil {
			return err
		}
	}
	return nil
}

// report answers a push: report-status, and the messages on the side band when the client
// asked for it.
func report(w io.Writer, caps *capability.List, list []RefUpdate, result PushResult) error {
	status := packp.NewReportStatus()
	status.UnpackStatus = "ok"
	for _, update := range list {
		line := "ok"
		if result.Refused != "" {
			line = oneLine(result.Refused)
		}
		status.CommandStatuses = append(status.CommandStatuses, &packp.CommandStatus{
			ReferenceName: plumbing.ReferenceName(update.Ref), Status: line})
	}
	var encoded bytes.Buffer
	if err := status.Encode(&encoded); err != nil {
		return fmt.Errorf("encode the report of the push: %w", err)
	}
	band := sidebandOf(caps)
	if band == 0 {
		_, err := w.Write(encoded.Bytes())
		return err
	}
	muxer := sideband.NewMuxer(band, w)
	for _, message := range result.Messages {
		if _, err := muxer.WriteChannel(sideband.ProgressMessage, []byte(message+"\n")); err != nil {
			return err
		}
	}
	if _, err := muxer.Write(encoded.Bytes()); err != nil {
		return err
	}
	return pktline.NewEncoder(w).Flush()
}

// sidebandOf returns the side band that the client asked for, or 0 for none.
func sidebandOf(caps *capability.List) sideband.Type {
	switch {
	case caps.Supports(capability.Sideband64k):
		return sideband.Sideband64k
	case caps.Supports(capability.Sideband):
		return sideband.Sideband
	}
	return 0
}

// oneLine makes a reason fit one line of report-status.
func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// BranchOwner returns the person who made a branch with a push, or "" when no person did.
func (f *Forge) BranchOwner(repo, branch string) (string, error) {
	var owner string
	err := f.db.QueryRow(`SELECT owner FROM git_branch_owners WHERE repo = $1 AND branch = $2`,
		repo, branch).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the owner of branch %s of %s: %w", branch, repo, err)
	}
	return owner, nil
}

// SetBranchOwner records the person who made a branch with a push. A branch that a push
// removes has no owner: owner is "" then.
func (f *Forge) SetBranchOwner(repo, branch, owner, now string) error {
	if owner == "" {
		_, err := f.db.Exec(`DELETE FROM git_branch_owners WHERE repo = $1 AND branch = $2`,
			repo, branch)
		if err != nil {
			return fmt.Errorf("forget the owner of branch %s of %s: %w", branch, repo, err)
		}
		return nil
	}
	_, err := f.db.Exec(`INSERT INTO git_branch_owners (repo, branch, owner, created_at)
		VALUES ($1, $2, $3, $4) ON CONFLICT (repo, branch) DO UPDATE SET owner = excluded.owner,
		created_at = excluded.created_at`, repo, branch, owner, now)
	if err != nil {
		return fmt.Errorf("record the owner of branch %s of %s: %w", branch, repo, err)
	}
	return nil
}

// OpenPullFor returns the newest open pull request of a branch, and false when the branch
// has none.
func (f *Forge) OpenPullFor(repo, branch string) (PullRequest, bool, error) {
	p, err := scanPR(f.db.QueryRow(`SELECT `+prColumns+` FROM prs WHERE repo = $1 AND
		branch = $2 AND state = 'open' ORDER BY id DESC LIMIT 1`, repo, branch))
	if errors.Is(err, sql.ErrNoRows) {
		return PullRequest{}, false, nil
	}
	if err != nil {
		return PullRequest{}, false, fmt.Errorf("find the pull request of %s: %w", branch, err)
	}
	return p, true, nil
}

// UpdatePull brings the branch of a pull request up to date with main and records its new
// head and base. Unlike SyncPull it merges also when main did not move since the pull
// request opened: a person can push a branch that started from an older main. A conflict
// is an error that wraps a *ConflictError.
func (f *Forge) UpdatePull(id int64, author string) (PullRequest, error) {
	p, err := f.Pull(id)
	if err != nil {
		return PullRequest{}, err
	}
	main, err := f.Head(p.Repo, mainBranch)
	if err != nil {
		return PullRequest{}, err
	}
	head, err := f.UpdateBranch(p.Repo, p.Branch, author)
	if err != nil {
		return PullRequest{}, err
	}
	if _, err := f.db.Exec(`UPDATE prs SET head_commit = $1, base_commit = $2 WHERE id = $3`,
		head, main, id); err != nil {
		return PullRequest{}, fmt.Errorf("record the update of pull request %d: %w", id, err)
	}
	p.HeadCommit, p.BaseCommit = head, main
	return p, nil
}

// Conflicts returns the paths that branch and main both changed in ways that do not
// combine, or none when the branch merges with main. It writes nothing.
func (f *Forge) Conflicts(repo, branch string) ([]string, error) {
	s, err := f.storage(repo)
	if err != nil {
		return nil, err
	}
	repository, err := open(s)
	if err != nil {
		return nil, err
	}
	ours, err := commitAt(repository, repo, branch)
	if err != nil {
		return nil, err
	}
	theirs, err := commitAt(repository, repo, mainBranch)
	if err != nil {
		return nil, err
	}
	if contained, err := theirs.IsAncestor(ours); err != nil || contained {
		return nil, err
	}
	_, conflicts, err := mergeTrees(s, ours, theirs)
	return conflicts, err
}

// FastForward reports whether the commit next has the commit old in its history, so that a
// move from old to next loses no commit.
func (f *Forge) FastForward(repo, old, next string) (bool, error) {
	s, err := f.storage(repo)
	if err != nil {
		return false, err
	}
	repository, err := open(s)
	if err != nil {
		return false, err
	}
	before, err := repository.CommitObject(plumbing.NewHash(old))
	if err != nil {
		return false, fmt.Errorf("read commit %s of %s: %w", old, repo, err)
	}
	after, err := repository.CommitObject(plumbing.NewHash(next))
	if err != nil {
		return false, fmt.Errorf("read commit %s of %s: %w", next, repo, err)
	}
	return before.IsAncestor(after)
}
