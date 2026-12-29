package apt

import (
	"strings"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"1.0", "1.0", 0},
		{"1.0", "1.1", -1},
		{"1.10", "1.9", 1},
		{"1.0~rc1", "1.0", -1},
		{"1:1.0", "2.0", 1},
		{"6:8.4.0-1rl1~resolute1", "6:8.2.3-1rl1~resolute1", 1},
		{"1.30.1-1~resolute", "1.30.1-1", -1},
		{"8.5.1-1+ubuntu26.04.1+deb.sury.org+1", "8.5.1-1+ubuntu26.04.1+deb.sury.org+2", -1},
		{"1.0-1", "1.0-1a", -1},
		{"1.0a", "1.0+", -1},
		{"24.13.0-1nodesource1", "24.9.0-1nodesource1", 1},
	} {
		got := CompareVersions(c.a, c.b)
		if (got < 0) != (c.want < 0) || (got > 0) != (c.want > 0) {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestCleanPath(t *testing.T) {
	for p, want := range map[string]bool{
		"pool/main/n/nginx/nginx_1.30.1-1~resolute_amd64.deb":            true,
		"pool/main/p/php8.5/php8.5-fpm_8.5.1-1+deb.sury.org+1_amd64.deb": true,
		"../other/pool/x.deb":        false,
		"pool/../../x.deb":           false,
		"/etc/passwd":                false,
		"./pool/x.deb":               false,
		"pool//x.deb":                false,
		"pool/x.deb\n":               false,
		"":                           false,
		"main/binary-amd64/Packages": true,
	} {
		if cleanPath(p) != want {
			t.Errorf("cleanPath(%q) = %v", p, !want)
		}
	}
	if _, err := ParsePackages([]byte("Package: x\nFilename: dists/resolute/InRelease\nSize: 1\nSHA256: " + strings.Repeat("0", 64) + "\n")); err == nil {
		t.Error("a package may not land in dists/")
	}
}
