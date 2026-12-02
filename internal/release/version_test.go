package release

import "testing"

func TestCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		// Releases.
		{"v0.4.0", "v0.4.0", 0},
		{"v0.4.0", "v0.5.0", -1},
		{"v0.5.0", "v0.4.0", 1},
		{"v0.4.10", "v0.4.9", 1},
		{"v1.0.0", "v0.99.99", 1},
		{"0.4.0", "v0.4.0", 0},
		// Prereleases, by the rules of Semantic Versioning.
		{"v0.5.0-rc.1", "v0.5.0", -1},
		{"v0.5.0-rc.1", "v0.4.0", 1},
		{"v0.5.0-rc.1", "v0.5.0-rc.2", -1},
		{"v0.5.0-rc.2", "v0.5.0-rc.10", -1},
		{"v0.5.0-alpha", "v0.5.0-beta", -1},
		{"v0.5.0-1", "v0.5.0-alpha", -1},
		{"v0.5.0-rc", "v0.5.0-rc.1", -1},
		{"v0.5.0-x-1", "v0.5.0-x-2", -1},
		// Builds after a tag, as git describe names them.
		{"v0.4.0-73-g5035aa1", "v0.4.0", 1},
		{"v0.4.0-73-g5035aa1", "v0.4.1", -1},
		{"v0.4.0-73-g5035aa1", "v0.5.0", -1},
		{"v0.4.0-73-g5035aa1-dirty", "v0.4.0", 1},
		{"v0.4.0-dirty", "v0.4.0", 1},
		{"v0.4.0-dirty", "v0.4.1", -1},
		{"v0.4.0-3-gabc1234", "v0.4.0-73-g5035aa1", 0},
		{"v0.5.0-rc.1-3-gabc1234", "v0.5.0-rc.1", 1},
		{"v0.5.0-rc.1-3-gabc1234", "v0.5.0", -1},
	}
	for _, c := range cases {
		got, ok := Compare(c.a, c.b)
		if !ok || got != c.want {
			t.Errorf("Compare(%q, %q) = %d, %v; want %d, true", c.a, c.b, got, ok, c.want)
		}
		back, ok := Compare(c.b, c.a)
		if !ok || back != -c.want {
			t.Errorf("Compare(%q, %q) = %d, %v; want %d, true", c.b, c.a, back, ok, -c.want)
		}
	}
}

// A program that is not a release or a build after one never claims to be older or newer
// than a release.
func TestCompareRefusesWhatIsNotAVersion(t *testing.T) {
	for _, text := range []string{"", "dev", "5035aa1", "site-video", "v0.4", "v0.4.0.1",
		"v01.4.0", "v0.4.0+build.1", "v0.4.0-", "v0.4.0-rc..1", "latest", "vv0.4.0",
		"v99999999999999999999.0.0"} {
		for _, pair := range [][2]string{{text, "v0.4.0"}, {"v0.4.0", text}} {
			if got, ok := Compare(pair[0], pair[1]); ok {
				t.Errorf("Compare(%q, %q) = %d, true; want false", pair[0], pair[1], got)
			}
		}
	}
}
