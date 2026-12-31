package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadHolds(t *testing.T) {
	sources := []Source{{Name: "nginx"}, {Name: "pgdg"}}
	write := func(text string) string {
		p := filepath.Join(t.TempDir(), "holds")
		os.WriteFile(p, []byte(text), 0o644)
		return p
	}
	h, err := ReadHolds(write("# comment\nnginx 20261210T205629Z 2027-01-15 1.30.2 breaks reloads\n"), sources)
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
		if _, err := ReadHolds(write(bad), sources); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	if h, err := ReadHolds(filepath.Join(t.TempDir(), "none"), sources); err != nil || len(h) != 0 {
		t.Errorf("missing file: %v %v", h, err)
	}
}

// The repo's own sources file and keys read, and each key dearmors with a good checksum.
func TestRepoSources(t *testing.T) {
	sources, err := ReadSources(filepath.Join("..", "..", "sources"))
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 7 {
		t.Fatalf("%d sources", len(sources))
	}
	for _, s := range sources {
		if len(s.Keyring) == 0 || s.Keyring[0]&0x80 == 0 {
			t.Errorf("%s: no binary key", s.Name)
		}
	}
	if _, err := ReadHolds(filepath.Join("..", "..", "holds"), sources); err != nil {
		t.Fatal(err)
	}
}

// No source may be named eeloo: that folder holds our own builds.
func TestNoSourceNamedEeloo(t *testing.T) {
	dir := t.TempDir()
	key, err := os.ReadFile(filepath.Join("..", "..", "keys", "nginx.asc"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "k.asc"), key, 0o644)
	for name, ok := range map[string]bool{"eeloo": false, "snapshots": false, "nginx": true} {
		p := filepath.Join(dir, "sources")
		os.WriteFile(p, []byte(name+" https://example.org/apt resolute main amd64 k.asc nginx\n"), 0o644)
		if _, err := ReadSources(p); (err == nil) != ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
