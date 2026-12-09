package release

import (
	"cmp"
	"regexp"
	"strconv"
	"strings"
)

// version is a release tag such as v0.5.0 or v0.5.0-rc.1, or a build after one, as
// `git describe --tags --dirty` names it: v0.4.0-73-g5035aa1 is 73 commits after v0.4.0,
// and v0.4.0-dirty has changes that are not committed.
type version struct {
	core [3]int
	// pre are the identifiers of a prerelease, such as rc and 1. Empty for a release.
	pre []string
	// after says that the build comes after the tag.
	after bool
	// commits is the number of commits after the tag, and commit the abbreviated hash of
	// the last one. Both are empty for a tag and for a tag with changes alone.
	commits int
	commit  string
	// dirty says that the build has changes that are not committed.
	dirty bool
}

var (
	tagPattern = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)` +
		`(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?$`)
	describeSuffix = regexp.MustCompile(`-([0-9]+)-g([0-9a-f]+)$`)
)

// parseVersion reads a tag or the name of a build after a tag. "dev", a commit hash and a
// tag that is not a version, such as site-video, are not versions.
func parseVersion(text string) (version, bool) {
	var v version
	if rest, found := strings.CutSuffix(text, "-dirty"); found {
		text, v.after, v.dirty = rest, true, true
	}
	if match := describeSuffix.FindStringSubmatch(text); match != nil {
		commits, err := strconv.Atoi(match[1])
		if err != nil {
			return version{}, false
		}
		text = strings.TrimSuffix(text, match[0])
		v.after, v.commits, v.commit = true, commits, match[2]
	}
	match := tagPattern.FindStringSubmatch(text)
	if match == nil {
		return version{}, false
	}
	for i := range v.core {
		number, err := strconv.Atoi(match[i+1])
		if err != nil {
			return version{}, false
		}
		v.core[i] = number
	}
	if match[4] != "" {
		v.pre = strings.Split(match[4], ".")
	}
	return v, true
}

// Compare orders two versions: -1 when a is older than b, 0 when they are the same release
// or build, and 1 when a is newer. The second result is false when one of them is not a
// version, such as "dev", or when their order is not known; then the first result is 0.
//
// A prerelease is older than its release, by the rules of Semantic Versioning. A build
// after a tag (v0.4.0-73-g5035aa1, v0.4.0-dirty) is newer than the tag and older than the
// next release: v0.4.0 < v0.4.0-73-g5035aa1 < v0.4.1. Of two builds after the same tag, the
// one with more commits after it is newer: v0.4.0-76-gb108597 < v0.4.0-93-g15b4430. Two
// builds after the same tag have no known order when one has changes that are not
// committed, or when both have the same number of commits and another commit.
func Compare(a, b string) (int, bool) {
	left, ok := parseVersion(a)
	if !ok {
		return 0, false
	}
	right, ok := parseVersion(b)
	if !ok {
		return 0, false
	}
	return left.compare(right)
}

func (v version) compare(other version) (int, bool) {
	for i := range v.core {
		if c := cmp.Compare(v.core[i], other.core[i]); c != 0 {
			return c, true
		}
	}
	if c := comparePre(v.pre, other.pre); c != 0 {
		return c, true
	}
	if v.after != other.after {
		return compareBool(v.after, other.after), true
	}
	if !v.after {
		return 0, true
	}
	return v.compareBuilds(other)
}

// compareBuilds orders two builds after the same tag by the number of commits after it.
// git describe can shorten the hash of one commit to more or fewer digits, so a hash that
// starts the other names the same commit.
func (v version) compareBuilds(other version) (int, bool) {
	switch {
	case v.dirty || other.dirty:
		return 0, false
	case v.commits != other.commits:
		return cmp.Compare(v.commits, other.commits), true
	case strings.HasPrefix(v.commit, other.commit) || strings.HasPrefix(other.commit, v.commit):
		return 0, true
	}
	return 0, false
}

// comparePre orders two lists of prerelease identifiers. No list is a release, which is
// newer than any prerelease. Numbers are older than words, numbers compare as numbers and
// words as text, and of two lists with the same start the shorter is older.
func comparePre(a, b []string) int {
	switch {
	case len(a) == 0 && len(b) == 0:
		return 0
	case len(a) == 0:
		return 1
	case len(b) == 0:
		return -1
	}
	for i := range min(len(a), len(b)) {
		if c := compareIdentifier(a[i], b[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(a), len(b))
}

func compareIdentifier(a, b string) int {
	left, numberA := number(a)
	right, numberB := number(b)
	switch {
	case numberA && numberB:
		return cmp.Compare(left, right)
	case numberA:
		return -1
	case numberB:
		return 1
	}
	return strings.Compare(a, b)
}

// number reads an identifier of digits only. "-1" and "+1" are words.
func number(identifier string) (int, bool) {
	if strings.Trim(identifier, "0123456789") != "" {
		return 0, false
	}
	value, err := strconv.Atoi(identifier)
	return value, err == nil
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}
