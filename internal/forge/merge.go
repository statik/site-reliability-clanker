package forge

import (
	"fmt"
	"sort"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// The git library merges only by fast-forward. This file has the three-way merge that the
// forge needs: first by path, then by line for a file that both sides changed.

// file is one path of a tree: its mode and the hash of its content.
type file struct {
	Mode filemode.FileMode
	Hash plumbing.Hash
}

// ConflictError names the paths that both sides changed in ways that do not combine.
type ConflictError struct{ Paths []string }

func (e *ConflictError) Error() string {
	return "both sides changed " + strings.Join(e.Paths, ", ") + " in ways that conflict"
}

// versions is one path as each side has it. A side that does not have the path has false
// in its in-field.
type versions struct {
	base, ours, theirs       file
	inBase, inOurs, inTheirs bool
}

// outcome says how far the rules by path got with one path.
type outcome int

const (
	resolved     outcome = iota // the rules have the answer
	needsContent                // both sides changed the file: merge its content
	conflicting                 // the changes do not combine
)

// versionsOf returns the three versions of a path.
func versionsOf(path string, base, ours, theirs map[string]file) versions {
	var v versions
	v.base, v.inBase = base[path]
	v.ours, v.inOurs = ours[path]
	v.theirs, v.inTheirs = theirs[path]
	return v
}

// mergePaths returns every path that one of the three sets has.
func mergePaths(base, ours, theirs map[string]file) map[string]bool {
	paths := map[string]bool{}
	for _, side := range []map[string]file{base, ours, theirs} {
		for path := range side {
			paths[path] = true
		}
	}
	return paths
}

// same reports if two versions of a path are equal: both are absent, or both are the same
// file.
func same(inA bool, a file, inB bool, b file) bool { return inA == inB && a == b }

// resolve applies the rules by path. The file and keep say what the merged set has for the
// path: the file of the path when keep is true. For a conflict they are the version of ours.
func resolve(v versions) (merged file, keep bool, result outcome) {
	switch {
	case same(v.inOurs, v.ours, v.inTheirs, v.theirs):
		// Both sides agree, also when both deleted the file.
		return v.ours, v.inOurs, resolved
	case same(v.inOurs, v.ours, v.inBase, v.base):
		// Only their side changed the file.
		return v.theirs, v.inTheirs, resolved
	case same(v.inTheirs, v.theirs, v.inBase, v.base):
		// Only our side changed the file.
		return v.ours, v.inOurs, resolved
	case v.inBase && v.inOurs && v.inTheirs:
		return file{}, false, needsContent
	default:
		// One side deleted or added the file and the other side changed it.
		return v.ours, v.inOurs, conflicting
	}
}

// mergeFiles combines two sets of files that come from the same base. mergeContent merges
// the content of one file that both sides changed. A path that both sides changed in ways
// that do not combine keeps the version of ours, and is in the sorted list of conflicts.
func mergeFiles(base, ours, theirs map[string]file,
	mergeContent func(base, ours, theirs file) (file, bool, error)) (map[string]file, []string,
	error) {
	merged := map[string]file{}
	conflicts := []string{}
	for path := range mergePaths(base, ours, theirs) {
		v := versionsOf(path, base, ours, theirs)
		result, keep, state := resolve(v)
		if state == needsContent {
			content, clean, err := mergeContent(v.base, v.ours, v.theirs)
			if err != nil {
				return nil, nil, fmt.Errorf("merge %s: %w", path, err)
			}
			result, keep = content, true
			if !clean {
				result, state = v.ours, conflicting
			}
		}
		if state == conflicting {
			conflicts = append(conflicts, path)
		}
		if keep {
			merged[path] = result
		}
	}
	sort.Strings(conflicts)
	return merged, conflicts, nil
}

// mergeFile merges one file that both sides changed. As in git, the mode and the content
// merge apart: a side that changed only the executable bit and a side that changed only the
// content combine. Content that both sides changed merges by line.
func (s *sqlStorage) mergeFile(b, o, t file) (file, bool, error) {
	mode, clean := mergeMode(b.Mode, o.Mode, t.Mode)
	switch {
	case !clean:
		return file{}, false, nil
	case o.Hash == t.Hash, t.Hash == b.Hash:
		return file{Mode: mode, Hash: o.Hash}, true, nil
	case o.Hash == b.Hash:
		return file{Mode: mode, Hash: t.Hash}, true, nil
	case !mode.IsFile():
		return file{}, false, nil
	}
	texts := make([]string, 0, 3)
	for _, side := range []file{b, o, t} {
		content, err := s.readBlob(side.Hash)
		if err != nil {
			return file{}, false, err
		}
		texts = append(texts, string(content))
	}
	merged, clean := mergeLines(texts[0], texts[1], texts[2])
	if !clean {
		return file{}, false, nil
	}
	hash, err := s.writeBlob([]byte(merged))
	return file{Mode: mode, Hash: hash}, err == nil, err
}

// mergeMode merges the mode of a file that both sides changed. Only the executable bit
// merges: a change between a file and a link or a module is a conflict.
func mergeMode(b, o, t filemode.FileMode) (filemode.FileMode, bool) {
	plain := func(m filemode.FileMode) bool {
		return m == filemode.Regular || m == filemode.Executable
	}
	switch {
	case o == t:
		return o, true
	case !plain(b) || !plain(o) || !plain(t):
		return o, false
	case o == b:
		return t, true
	default:
		return o, true
	}
}

// lineLimit bounds the work of the line merge. A larger file that both sides changed is a
// conflict.
const lineLimit = 20_000_000

// matches returns, for each line of base, the index of the line of other that it matches
// in a longest common subsequence, or -1.
func matches(base, other []string) []int {
	rows, cols := len(base), len(other)
	lengths := make([][]int32, rows+1)
	for i := range lengths {
		lengths[i] = make([]int32, cols+1)
	}
	for i := rows - 1; i >= 0; i-- {
		for j := cols - 1; j >= 0; j-- {
			if base[i] == other[j] {
				lengths[i][j] = lengths[i+1][j+1] + 1
			} else {
				lengths[i][j] = max(lengths[i+1][j], lengths[i][j+1])
			}
		}
	}
	match := make([]int, rows)
	for i := range match {
		match[i] = -1
	}
	for i, j := 0, 0; i < rows && j < cols; {
		switch {
		case base[i] == other[j]:
			match[i] = j
			i++
			j++
		case lengths[i+1][j] >= lengths[i][j+1]:
			i++
		default:
			j++
		}
	}
	return match
}

func equalLines(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// lineMerge is the three versions of a text as lines, with the match of each base line in
// the lines of ours and of theirs.
type lineMerge struct {
	base, ours, theirs []string
	inOurs, inTheirs   []int
}

// stable reports if the next line of all three versions is the same base line.
func (m *lineMerge) stable(b, o, t int) bool {
	return b < len(m.base) && m.inOurs[b] == o && m.inTheirs[b] == t
}

// regionEnd returns where the region that is not stable ends: at the next base line that
// both sides kept, or at the end of each version.
func (m *lineMerge) regionEnd(b, o, t int) (endBase, endOurs, endTheirs int) {
	for i := b; i < len(m.base); i++ {
		if m.inOurs[i] >= o && m.inTheirs[i] >= t {
			return i, m.inOurs[i], m.inTheirs[i]
		}
	}
	return len(m.base), len(m.ours), len(m.theirs)
}

// pickRegion returns the lines of the side that changed a region, and false when both sides
// changed it in different ways.
func pickRegion(baseRegion, oursRegion, theirsRegion []string) ([]string, bool) {
	switch {
	case equalLines(oursRegion, baseRegion):
		return theirsRegion, true
	case equalLines(theirsRegion, baseRegion), equalLines(oursRegion, theirsRegion):
		return oursRegion, true
	default:
		return nil, false
	}
}

// mergeLines is a diff3 merge of three versions of a text. It returns false when both
// sides changed the same region in different ways.
func mergeLines(baseText, oursText, theirsText string) (string, bool) {
	base := strings.SplitAfter(baseText, "\n")
	ours := strings.SplitAfter(oursText, "\n")
	theirs := strings.SplitAfter(theirsText, "\n")
	if len(base)*len(ours) > lineLimit || len(base)*len(theirs) > lineLimit {
		return "", false
	}
	m := &lineMerge{base: base, ours: ours, theirs: theirs,
		inOurs: matches(base, ours), inTheirs: matches(base, theirs)}
	var merged []string
	b, o, t := 0, 0, 0
	for b < len(base) || o < len(ours) || t < len(theirs) {
		// A stable line is the next line of all three versions.
		if m.stable(b, o, t) {
			merged = append(merged, base[b])
			b, o, t = b+1, o+1, t+1
			continue
		}
		endBase, endOurs, endTheirs := m.regionEnd(b, o, t)
		region, ok := pickRegion(base[b:endBase], ours[o:endOurs], theirs[t:endTheirs])
		if !ok {
			return "", false
		}
		merged = append(merged, region...)
		b, o, t = endBase, endOurs, endTheirs
	}
	return strings.Join(merged, ""), true
}

// flatten returns every file of the tree with its full path.
func flatten(tree *object.Tree) (map[string]file, error) {
	files := map[string]file{}
	walker := object.NewTreeWalker(tree, true, nil)
	defer walker.Close()
	for {
		name, entry, err := walker.Next()
		if err != nil {
			break
		}
		if entry.Mode != filemode.Dir {
			files[name] = file{Mode: entry.Mode, Hash: entry.Hash}
		}
	}
	return files, nil
}

// writeTree stores the tree objects for a set of files and returns the hash of the root.
func (s *sqlStorage) writeTree(files map[string]file) (plumbing.Hash, error) {
	here := []object.TreeEntry{}
	below := map[string]map[string]file{}
	for path, f := range files {
		name, rest, nested := strings.Cut(path, "/")
		if !nested {
			here = append(here, object.TreeEntry{Name: name, Mode: f.Mode, Hash: f.Hash})
			continue
		}
		if below[name] == nil {
			below[name] = map[string]file{}
		}
		below[name][rest] = f
	}
	for name, children := range below {
		hash, err := s.writeTree(children)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		here = append(here, object.TreeEntry{Name: name, Mode: filemode.Dir, Hash: hash})
	}
	sort.Sort(object.TreeEntrySorter(here))
	encoded := s.NewEncodedObject()
	if err := (&object.Tree{Entries: here}).Encode(encoded); err != nil {
		return plumbing.ZeroHash, fmt.Errorf("encode tree: %w", err)
	}
	return s.SetEncodedObject(encoded)
}
