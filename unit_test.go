package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
		got := compareVersions(c.a, c.b)
		if (got < 0) != (c.want < 0) || (got > 0) != (c.want > 0) {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestReadHolds(t *testing.T) {
	sources := []Source{{Name: "nginx"}, {Name: "pgdg"}}
	write := func(text string) string {
		p := filepath.Join(t.TempDir(), "holds")
		os.WriteFile(p, []byte(text), 0o644)
		return p
	}
	h, err := readHolds(write("# comment\nnginx 20261210T205629Z 2027-01-15 1.30.2 breaks reloads\n"), sources)
	if err != nil || h["nginx"] != (Hold{"20261210T205629Z", "2027-01-15", "1.30.2 breaks reloads"}) || len(h) != 1 {
		t.Fatalf("%v %+v", err, h)
	}
	for _, bad := range []string{
		"redis 20261210T205629Z 2027-01-15 unknown source\n",
		"nginx 2026-12-10 2027-01-15 bad snapshot\n",
		"nginx 20261210T205629Z 15-01-2027 bad date\n",
		"nginx 20261210T205629Z 2027-01-15\n",
		"nginx 20261210T205629Z 2027-01-15 a\nnginx 20261210T205629Z 2027-01-15 b\n",
	} {
		if _, err := readHolds(write(bad), sources); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	if h, err := readHolds(filepath.Join(t.TempDir(), "none"), sources); err != nil || len(h) != 0 {
		t.Errorf("missing file: %v %v", h, err)
	}
}

// The repo's own sources file and keys read, and each key dearmors with a good checksum.
func TestRepoSources(t *testing.T) {
	sources, err := readSources("sources")
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 7 {
		t.Fatalf("%d sources", len(sources))
	}
	for _, s := range sources {
		if len(s.keyring) == 0 || s.keyring[0]&0x80 == 0 {
			t.Errorf("%s: no binary key", s.Name)
		}
	}
	if _, err := readHolds("holds", sources); err != nil {
		t.Fatal(err)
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
	if _, err := parsePackages([]byte("Package: x\nFilename: dists/resolute/InRelease\nSize: 1\nSHA256: " + strings.Repeat("0", 64) + "\n")); err == nil {
		t.Error("a package may not land in dists/")
	}
}

func TestPage(t *testing.T) {
	src := Source{Name: "nginx", URL: "https://nginx.org/packages/ubuntu/", Suite: "resolute", Package: "nginx"}
	st := State{Newest: Snap{"20261202T000000Z", "1.30.2-1"}, Live: Snap{"20261201T000000Z", "1.30.1-1"}}
	held := newReport(src, result{state: st, publisher: "20261202T000000Z"}, &Hold{"20261201T000000Z", "2027-01-15", "<b>breaks</b>"})
	behind := newReport(src, result{state: st, publisher: "20261202T000000Z", err: errors.New("boom")}, nil)
	st.Live = st.Newest
	current := newReport(src, result{state: st, publisher: "20261202T000000Z"}, nil)
	if held.Status != "held" || behind.Status != "behind" || current.Status != "current" || behind.Error != "boom" {
		t.Fatalf("%s %s %s", held.Status, behind.Status, current.Status)
	}
	m := newMemStore()
	if err := writePage(context.Background(), m, day1, []report{held, behind, current}); err != nil {
		t.Fatal(err)
	}
	var got manifest
	if err := json.Unmarshal(m.data("manifest.json"), &got); err != nil || len(got.Sources) != 3 || got.Run != "2026-12-01T10:00:00Z" {
		t.Fatalf("manifest: %v %+v", err, got)
	}
	html := string(m.data("index.html"))
	if !strings.Contains(html, "held until 2027-01-15 because &lt;b&gt;breaks&lt;/b&gt;") || strings.Contains(html, "<script") {
		t.Errorf("page:\n%s", html)
	}
	if m.objs["index.html"].cacheControl != cacheNone || m.objs["manifest.json"].cacheControl != cacheNone {
		t.Error("the page must not be cached")
	}
}
