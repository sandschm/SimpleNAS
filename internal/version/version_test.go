package version

import "testing"

func TestParse(t *testing.T) {
	cases := []struct {
		in   string
		want Version
		str  string
	}{
		{"v1.2.3", Version{Major: 1, Minor: 2, Patch: 3}, "v1.2.3"},
		{"1.2.3", Version{Major: 1, Minor: 2, Patch: 3}, "v1.2.3"},
		{"v1.2.3-rc.1", Version{Major: 1, Minor: 2, Patch: 3, Pre: "rc.1"}, "v1.2.3-rc.1"},
		{"v0.2.0-4-gabcdef0", Version{Minor: 2, Commits: 4, Hash: "abcdef0"}, "v0.2.0-4-gabcdef0"},
		{"v0.2.0-4-gabcdef0-dirty", Version{Minor: 2, Commits: 4, Hash: "abcdef0", Dirty: true}, "v0.2.0-4-gabcdef0-dirty"},
		{"v1.0.0-beta.2-7-g1234abc", Version{Major: 1, Pre: "beta.2", Commits: 7, Hash: "1234abc"}, "v1.0.0-beta.2-7-g1234abc"},
		{"v1.2.3-dirty", Version{Major: 1, Minor: 2, Patch: 3, Dirty: true}, "v1.2.3-dirty"},
		{"dev", Version{Dev: true}, "dev"},
		{"", Version{Dev: true}, "dev"},
		{"5f77f0f", Version{Dev: true, Hash: "5f77f0f"}, "5f77f0f"},
		{"5f77f0f-dirty", Version{Dev: true, Hash: "5f77f0f", Dirty: true}, "5f77f0f-dirty"},
	}
	for _, c := range cases {
		got, err := Parse(c.in)
		if err != nil {
			t.Fatalf("%q: %v", c.in, err)
		}
		got.raw = ""
		if got != c.want {
			t.Errorf("%q: got %+v want %+v", c.in, got, c.want)
		}
		if got.String() != c.str {
			t.Errorf("%q: String()=%q want %q", c.in, got.String(), c.str)
		}
	}
	for _, bad := range []string{"1.2", "v1", "banana", "v1.2.3-", "v1.2.3-rc!1", "1.2.3.4"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestCompare(t *testing.T) {
	order := []string{
		"dev",
		"v0.1.0-rc.1",
		"v0.1.0-rc.2",
		"v0.1.0-rc.10",
		"v0.1.0-rc.2-3-gaaaaaaa", // after rc.2, before rc.10? no: rc.2 commits < rc.10 — see explicit pairs below
	}
	_ = order
	pairs := []struct {
		a, b string
		want int
	}{
		{"dev", "v0.0.1", -1},
		{"5f77f0f", "dev", 0},
		{"v0.1.0", "v0.1.0", 0},
		{"1.0.0", "v1.0.0", 0},
		{"v0.1.0", "v0.1.1", -1},
		{"v0.9.9", "v1.0.0", -1},
		{"v1.0.0-rc.1", "v1.0.0", -1},
		{"v1.0.0-rc.1", "v1.0.0-rc.2", -1},
		{"v1.0.0-rc.2", "v1.0.0-rc.10", -1},
		{"v1.0.0-alpha", "v1.0.0-beta", -1},
		{"v1.0.0-1", "v1.0.0-alpha", -1}, // numeric < alphanumeric
		{"v1.0.0-rc.1", "v1.0.0-rc.1.1", -1},
		{"v0.2.0", "v0.2.0-4-gabcdef0", -1}, // commits after the tag are newer
		{"v0.2.0-4-gabcdef0", "v0.2.1", -1}, // but older than the next patch
		{"v0.2.0-4-gabcdef0", "v0.2.0-5-g1111111", -1},
		{"v0.2.0-4-gabcdef0-dirty", "v0.2.0-4-gabcdef0", 0},
		{"v1.0.0-rc.1-4-gabcdef0", "v1.0.0", -1},
		{"v1.0.0-rc.1", "v1.0.0-rc.1-4-gabcdef0", -1},
	}
	for _, p := range pairs {
		a, b := MustParse(p.a), MustParse(p.b)
		if got := Compare(a, b); got != p.want {
			t.Errorf("Compare(%s,%s)=%d want %d", p.a, p.b, got, p.want)
		}
		if got := Compare(b, a); got != -p.want {
			t.Errorf("Compare(%s,%s)=%d want %d", p.b, p.a, got, -p.want)
		}
	}
	if !MustParse("v1.2.3").IsRelease() || MustParse("v1.2.3-rc.1").IsRelease() || MustParse("v1.2.3-1-gabcdef0").IsRelease() || MustParse("dev").IsRelease() || MustParse("v1.2.3-dirty").IsRelease() {
		t.Error("IsRelease wrong")
	}
}

func TestConstraint(t *testing.T) {
	cases := []struct {
		c    string
		v    string
		want bool
	}{
		{"", "v0.0.1", true},
		{"*", "v9.9.9", true},
		{">=0.3.0", "v0.3.0", true},
		{">=0.3.0", "v0.2.9", false},
		{">=0.3.0", "v0.3.0-rc.1", false},
		{">0.3.0", "v0.3.0", false},
		{">0.3.0", "v0.3.0-1-gabcdef0", true},
		{"<1.0.0", "v0.9.9", true},
		{"<1.0.0", "v1.0.0", false},
		{"<=1.0.0", "v1.0.0", true},
		{"=1.2.3", "v1.2.3", true},
		{"1.2.3", "v1.2.3", true},
		{"=1.2.3", "v1.2.4", false},
		{">=0.3.0 <1.0.0", "v0.5.0", true},
		{">=0.3.0 <1.0.0", "v1.0.0", false},
		{"^0.3.0", "v0.3.9", true},
		{"^0.3.0", "v0.4.0", false},
		{"^1.2.0", "v1.9.0", true},
		{"^1.2.0", "v2.0.0", false},
		{"~1.2.0", "v1.2.9", true},
		{"~1.2.0", "v1.3.0", false},
		{">=0.3.0", "dev", true},
		{">=0.3.0", "5f77f0f", true},
	}
	for _, c := range cases {
		con, err := ParseConstraint(c.c)
		if err != nil {
			t.Fatalf("%q: %v", c.c, err)
		}
		if got := con.Satisfies(MustParse(c.v)); got != c.want {
			t.Errorf("%q satisfies %q = %v, want %v", c.v, c.c, got, c.want)
		}
	}
	for _, bad := range []string{">=banana", ">=dev", "~", "^1.2"} {
		if _, err := ParseConstraint(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}
