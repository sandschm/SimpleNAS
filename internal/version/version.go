// Package version parses and compares SimpleNAS version strings. It accepts
// semantic versions with or without a leading "v", the output of
// `git describe --tags --always --dirty` (e.g. v1.2.3-4-gabcdef0-dirty) and
// the development markers "dev" and bare commit hashes.
package version

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Version is a parsed version string.
type Version struct {
	Major, Minor, Patch int
	Pre                 string // pre-release identifiers ("rc.1"), empty for releases
	Commits             int    // commits since the tag (git describe), 0 for a tag
	Hash                string // abbreviated commit hash from git describe, if any
	Dirty               bool
	Dev                 bool // "dev" or a bare hash: no release information at all
	raw                 string
}

var (
	semverRe   = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?$`)
	describeRe = regexp.MustCompile(`-(\d+)-g([0-9a-f]{4,40})$`)
	hashRe     = regexp.MustCompile(`^[0-9a-f]{7,40}(-dirty)?$`)
	identRe    = regexp.MustCompile(`^[0-9A-Za-z-]+$`)
)

// ErrInvalid reports an unparsable version string.
var ErrInvalid = errors.New("invalid version")

// Parse parses s. "dev", "" and bare commit hashes yield a Dev version.
func Parse(s string) (Version, error) {
	s = strings.TrimSpace(s)
	v := Version{raw: s}
	if s == "" || s == "dev" || hashRe.MatchString(s) {
		v.Dev = true
		v.Dirty = strings.HasSuffix(s, "-dirty")
		if s != "" && s != "dev" {
			v.Hash = strings.TrimSuffix(s, "-dirty")
		}
		return v, nil
	}
	rest := s
	if strings.HasSuffix(rest, "-dirty") {
		v.Dirty = true
		rest = strings.TrimSuffix(rest, "-dirty")
	}
	// git describe appends "-<commits>-g<hash>" to the nearest tag.
	if d := describeRe.FindStringSubmatch(rest); d != nil {
		v.Commits, _ = strconv.Atoi(d[1])
		v.Hash = d[2]
		rest = rest[:len(rest)-len(d[0])]
	}
	m := semverRe.FindStringSubmatch(rest)
	if m == nil {
		return Version{}, fmt.Errorf("%w: %q", ErrInvalid, s)
	}
	v.Major, _ = strconv.Atoi(m[1])
	v.Minor, _ = strconv.Atoi(m[2])
	v.Patch, _ = strconv.Atoi(m[3])
	v.Pre = m[4]
	if v.Pre != "" {
		for _, id := range strings.Split(v.Pre, ".") {
			if id == "" || !identRe.MatchString(id) {
				return Version{}, fmt.Errorf("%w: pre-release %q", ErrInvalid, s)
			}
		}
	}
	return v, nil
}

// MustParse panics on an invalid version (for tests and constants).
func MustParse(s string) Version {
	v, err := Parse(s)
	if err != nil {
		panic(err)
	}
	return v
}

// String renders the canonical form (always with a leading "v" for releases).
func (v Version) String() string {
	if v.Dev {
		if v.Hash != "" {
			if v.Dirty {
				return v.Hash + "-dirty"
			}
			return v.Hash
		}
		return "dev"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "v%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.Pre != "" {
		b.WriteString("-" + v.Pre)
	}
	if v.Commits > 0 {
		fmt.Fprintf(&b, "-%d-g%s", v.Commits, v.Hash)
	}
	if v.Dirty {
		b.WriteString("-dirty")
	}
	return b.String()
}

// IsRelease reports a tagged, clean release without pre-release suffix.
func (v Version) IsRelease() bool {
	return !v.Dev && v.Pre == "" && v.Commits == 0 && !v.Dirty
}

// Compare orders versions: -1 if v < o, 0 if equal, +1 if v > o. Dev
// versions sort below every release and equal to each other. A pre-release
// is older than its release; commits after a tag are newer than the tag but
// older than the next patch release. Dirty is ignored.
func Compare(v, o Version) int {
	switch {
	case v.Dev && o.Dev:
		return 0
	case v.Dev:
		return -1
	case o.Dev:
		return 1
	}
	if c := cmpInt(v.Major, o.Major); c != 0 {
		return c
	}
	if c := cmpInt(v.Minor, o.Minor); c != 0 {
		return c
	}
	if c := cmpInt(v.Patch, o.Patch); c != 0 {
		return c
	}
	// release (no pre) ranks above pre-release
	if c := cmpInt(preRank(v), preRank(o)); c != 0 {
		return c
	}
	if c := comparePre(v.Pre, o.Pre); c != 0 {
		return c
	}
	return cmpInt(v.Commits, o.Commits)
}

// Less reports v < o.
func Less(v, o Version) bool { return Compare(v, o) < 0 }

func preRank(v Version) int {
	if v.Pre == "" {
		return 1
	}
	return 0
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// comparePre implements semver precedence for pre-release identifiers.
func comparePre(a, b string) int {
	if a == b {
		return 0
	}
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		an, aerr := strconv.Atoi(as[i])
		bn, berr := strconv.Atoi(bs[i])
		switch {
		case aerr == nil && berr == nil:
			if c := cmpInt(an, bn); c != 0 {
				return c
			}
		case aerr == nil:
			return -1 // numeric < alphanumeric
		case berr == nil:
			return 1
		default:
			if c := strings.Compare(as[i], bs[i]); c != 0 {
				return c
			}
		}
	}
	return cmpInt(len(as), len(bs))
}

// Constraint is a parsed version requirement such as ">=0.3.0 <1.0.0".
type Constraint struct {
	terms []term
	raw   string
}

type term struct {
	op   string
	v    Version
	hi   Version // exclusive upper bound for ^ and ~
	hiOK bool
}

// ParseConstraint parses space-separated terms. Operators: >=, >, <=, <, =,
// ^ (same major, or same minor for 0.x), ~ (same minor). "" and "*" match
// everything.
func ParseConstraint(s string) (Constraint, error) {
	c := Constraint{raw: strings.TrimSpace(s)}
	if c.raw == "" || c.raw == "*" {
		return c, nil
	}
	for _, f := range strings.Fields(c.raw) {
		op := ""
		for _, p := range []string{">=", "<=", ">", "<", "=", "^", "~"} {
			if strings.HasPrefix(f, p) {
				op = p
				f = f[len(p):]
				break
			}
		}
		if op == "" {
			op = "="
		}
		v, err := Parse(f)
		if err != nil || v.Dev {
			return Constraint{}, fmt.Errorf("%w: constraint %q", ErrInvalid, s)
		}
		t := term{op: op, v: v}
		switch op {
		case "^":
			if v.Major == 0 {
				t.hi = Version{Major: 0, Minor: v.Minor + 1}
			} else {
				t.hi = Version{Major: v.Major + 1}
			}
			t.hiOK = true
		case "~":
			t.hi = Version{Major: v.Major, Minor: v.Minor + 1}
			t.hiOK = true
		}
		c.terms = append(c.terms, t)
	}
	return c, nil
}

// String returns the constraint source.
func (c Constraint) String() string { return c.raw }

// Satisfies reports whether v meets the constraint. Dev versions satisfy
// every constraint: a development build cannot be compared, and refusing
// every plugin on a dev build would make development impossible.
func (c Constraint) Satisfies(v Version) bool {
	if v.Dev {
		return true
	}
	for _, t := range c.terms {
		cmp := Compare(v, t.v)
		ok := false
		switch t.op {
		case ">=":
			ok = cmp >= 0
		case ">":
			ok = cmp > 0
		case "<=":
			ok = cmp <= 0
		case "<":
			ok = cmp < 0
		case "=":
			ok = cmp == 0
		case "^", "~":
			ok = cmp >= 0 && Compare(v, t.hi) < 0
		}
		if !ok {
			return false
		}
	}
	return true
}
