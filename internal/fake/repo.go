// Package fake is a publisher and a bucket for the tests.
package fake

import (
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Keys are two test keys, made once by MakeKeys: the pinned one and another.
var Keys struct {
	GPG, GPGV   string
	Pinned      string // GNUPGHOME
	Other       string
	PinnedArmor []byte
}

// MakeKeys finds gpg and gpgv and makes both keys. Call cleanup when the tests end, also after an
// error.
func MakeKeys() (cleanup func(), err error) {
	var undo []func()
	cleanup = func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}
	if Keys.GPG, err = exec.LookPath("gpg"); err == nil {
		Keys.GPGV, err = exec.LookPath("gpgv")
	}
	if err != nil {
		return cleanup, fmt.Errorf("the tests need gpg and gpgv: %w", err)
	}
	for _, home := range []*string{&Keys.Pinned, &Keys.Other} {
		if *home, err = os.MkdirTemp("", "mg"); err != nil {
			return cleanup, err
		}
		dir := *home
		undo = append(undo, func() { os.RemoveAll(dir) },
			func() { exec.Command("gpgconf", "--homedir", dir, "--kill", "gpg-agent").Run() })
		if out, err := gpg(dir, "--quick-gen-key", "mirror test", "ed25519", "sign", "never"); err != nil {
			return cleanup, fmt.Errorf("gpg --quick-gen-key: %w %s", err, out)
		}
	}
	if Keys.PinnedArmor, err = gpg(Keys.Pinned, "--armor", "--export"); err != nil {
		return cleanup, fmt.Errorf("gpg --export: %w", err)
	}
	return cleanup, nil
}

func gpg(home string, args ...string) ([]byte, error) {
	cmd := exec.Command(Keys.GPG, append([]string{"--batch", "--homedir", home, "--pinentry-mode", "loopback", "--passphrase", ""}, args...)...)
	return cmd.CombinedOutput()
}

// Repo is a publisher: an HTTP server over a folder. Its files are under Srv.URL + "/repo/".
type Repo struct {
	t    *testing.T
	root string
	Srv  *httptest.Server
}

func NewRepo(t *testing.T) *Repo {
	root := t.TempDir()
	srv := httptest.NewServer(http.FileServer(http.Dir(root)))
	t.Cleanup(srv.Close)
	return &Repo{t: t, root: root, Srv: srv}
}

func (f *Repo) path(p string) string { return filepath.Join(f.root, "repo", filepath.FromSlash(p)) }

func (f *Repo) Write(p string, data []byte) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.path(p)), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.path(p), data, 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *Repo) Read(p string) []byte {
	f.t.Helper()
	data, err := os.ReadFile(f.path(p))
	if err != nil {
		f.t.Fatal(err)
	}
	return data
}

type Pkg struct{ Name, Version, Arch string }

func (p Pkg) Filename() string {
	return fmt.Sprintf("pool/main/%c/%s/%s_%s_%s.deb", p.Name[0], p.Name, p.Name, p.Version, p.Arch)
}

func (p Pkg) Body() []byte {
	return []byte("deb " + p.Name + " " + p.Version + " " + p.Arch + "\n")
}

// Publish writes the packages, their indexes and an InRelease signed with home's key, and returns
// the InRelease. The Release also lists an .xz it doesn't serve and a component the source skips.
func (f *Repo) Publish(date time.Time, home string, pkgs ...Pkg) []byte {
	f.t.Helper()
	indexes := map[string]*bytes.Buffer{}
	cpus := []string{"amd64", "arm64", "all"}
	for _, c := range cpus {
		indexes[c] = &bytes.Buffer{}
	}
	for _, p := range pkgs {
		body := p.Body()
		f.Write(p.Filename(), body)
		in := []string{p.Arch}
		if p.Arch == "all" {
			in = cpus
		}
		for _, c := range in {
			fmt.Fprintf(indexes[c], "Package: %s\nVersion: %s\nArchitecture: %s\nFilename: %s\nSize: %d\nMD5sum: %x\nSHA256: %x\nDescription: test\n a second line\n\n",
				p.Name, p.Version, p.Arch, p.Filename(), len(body), md5.Sum(body), sha256.Sum256(body))
		}
	}
	var listing strings.Builder
	list := func(p string, data []byte) {
		fmt.Fprintf(&listing, " %x %d %s\n", sha256.Sum256(data), len(data), p)
	}
	for _, c := range cpus {
		p := "main/binary-" + c + "/Packages"
		var gz bytes.Buffer
		w := gzip.NewWriter(&gz)
		w.Write(indexes[c].Bytes())
		w.Close()
		f.Write("dists/resolute/"+p, indexes[c].Bytes())
		f.Write("dists/resolute/"+p+".gz", gz.Bytes())
		list(p, indexes[c].Bytes())
		list(p+".gz", gz.Bytes())
		list(p+".xz", []byte("not served"))
	}
	list("contrib/binary-amd64/Packages", []byte("not served"))
	release := "Origin: test\nSuite: stable\nCodename: resolute\nDate: " + date.UTC().Format(time.RFC1123) +
		"\nArchitectures: amd64 arm64\nComponents: main contrib\nSHA256:\n" + listing.String()
	f.Write("dists/resolute/Release", []byte(release))
	if out, err := gpg(home, "--yes", "--clearsign", "--output", f.path("dists/resolute/InRelease"), f.path("dists/resolute/Release")); err != nil {
		f.t.Fatalf("gpg --clearsign: %v %s", err, out)
	}
	return f.Read("dists/resolute/InRelease")
}
