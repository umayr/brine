// Package imagetags finds, among a repository's tags, the later versions of
// the one deployed. A tag is compared only with tags of its own shape, and one
// that cannot be read as a version is not guessed at.
package imagetags

import (
	"cmp"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	// ErrNotVersion is a tag without a number, such as latest.
	ErrNotVersion = errors.New("the tag is not a version")
	ErrDate       = errors.New("the tag is a date or a build number")
	ErrCommit     = errors.New("the tag names a commit")
	ErrUnclear    = errors.New("the tag cannot be read as a version")
)

// The steps from one version to a later one.
const (
	Patch = "patch"
	Minor = "minor"
	Major = "major"
)

// Newer is a later version and how far it is.
type Newer struct{ Step, Tag string }

var (
	shaped = regexp.MustCompile(`^(v|version-)?([0-9]+(?:\.[0-9]+)*)(-[A-Za-z0-9._-]+)?$`)
	// counted are the parts of a suffix that count up: a package revision, a
	// linuxserver.io build, or the number of an unfinished release.
	counted = regexp.MustCompile(`^(r|ls|rc|beta|alpha)?\.?([0-9]+)$`)
	commit  = regexp.MustCompile(`^g?[0-9a-f]{7,40}$`)
)

type version struct {
	// shape is what two tags must share to be compared.
	shape    string
	numbers  []uint64
	counters []uint64
}

// Parse says why a tag cannot be compared with others, or nil.
func Parse(tag string) error {
	_, err := parse(tag)
	return err
}

func parse(tag string) (version, error) {
	m := shaped.FindStringSubmatch(tag)
	if m == nil {
		if !strings.ContainsAny(tag, "0123456789") {
			return version{}, ErrNotVersion
		}
		if commit.MatchString(strings.TrimPrefix(tag, "sha-")) {
			return version{}, ErrCommit
		}
		return version{}, ErrUnclear
	}
	v := version{}
	parts := strings.Split(m[2], ".")
	for _, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return version{}, ErrUnclear
		}
		v.numbers = append(v.numbers, n)
	}
	suffix := strings.Split(strings.TrimPrefix(m[3], "-"), "-")
	if len(parts[0]) >= 6 || isDate(parts, suffix) {
		return version{}, ErrDate
	}
	for i, s := range suffix {
		if commit.MatchString(s) && strings.ContainsAny(s, "abcdef") && strings.ContainsAny(s, "0123456789") {
			return version{}, ErrCommit
		}
		if c := counted.FindStringSubmatch(s); c != nil {
			n, err := strconv.ParseUint(c[2], 10, 64)
			if err != nil {
				return version{}, ErrUnclear
			}
			v.counters = append(v.counters, n)
			suffix[i] = c[1] + "#"
		}
	}
	// A year is not a later version of 3, nor 3 an earlier one of 2024.
	v.shape = m[1] + " " + strconv.Itoa(len(parts)) + " " + strconv.FormatBool(isYear(v.numbers[0])) + " " + strings.Join(suffix, "-")
	return v, nil
}

func isYear(n uint64) bool { return n >= 1900 && n < 3000 }

// isDate is 2024-01-31 or 2024.01.31. A calendar version such as 2024.1.5 or
// 2024.10.10 is not one.
func isDate(parts, suffix []string) bool {
	year, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil || len(parts[0]) != 4 || !isYear(year) {
		return false
	}
	if len(parts) == 1 {
		return len(suffix) >= 2 && len(suffix[0]) == 2 && len(suffix[1]) == 2
	}
	if len(parts) != 3 || len(parts[1]) != 2 || len(parts[2]) != 2 {
		return false
	}
	return parts[1][0] == '0' || parts[2][0] == '0' || parts[2] > "12"
}

func compare(a, b version) int {
	return cmp.Or(slices.Compare(a.numbers, b.numbers), slices.Compare(a.counters, b.counters))
}

// step is how far b is from the earlier a.
func step(a, b version) string {
	switch {
	case a.numbers[0] != b.numbers[0]:
		return Major
	case len(a.numbers) > 1 && a.numbers[1] != b.numbers[1]:
		return Minor
	}
	return Patch
}

// Steps are the steps that a later version of tag can be away from it: 17.2 has
// no patch, and 17 only a major one. None means the tag is not a version.
func Steps(tag string) []string {
	v, err := parse(tag)
	if err != nil {
		return nil
	}
	var steps []string
	if len(v.numbers) > 2 || len(v.counters) > 0 {
		steps = append(steps, Patch)
	}
	if len(v.numbers) > 1 {
		steps = append(steps, Minor)
	}
	return append(steps, Major)
}

// Early is whether tag is a version below 1.0, of which a minor step may break
// what uses it as a major one does.
func Early(tag string) bool {
	v, err := parse(tag)
	return err == nil && len(v.numbers) > 1 && v.numbers[0] == 0
}

// Since returns the newest patch, minor and major steps past deployed among
// tags, in that order. None means no tag of its shape is later.
func Since(deployed string, tags []string) ([]Newer, error) {
	from, err := parse(deployed)
	if err != nil {
		return nil, err
	}
	best, found := map[string]version{}, map[string]string{}
	for _, tag := range tags {
		v, err := parse(tag)
		if err != nil || v.shape != from.shape || compare(v, from) <= 0 {
			continue
		}
		s := step(from, v)
		// Of two names for one version, the same one is picked every time.
		if c := compare(v, best[s]); found[s] == "" || c > 0 || c == 0 && tag < found[s] {
			best[s], found[s] = v, tag
		}
	}
	var out []Newer
	for _, s := range []string{Patch, Minor, Major} {
		if found[s] != "" {
			out = append(out, Newer{Step: s, Tag: found[s]})
		}
	}
	return out, nil
}
