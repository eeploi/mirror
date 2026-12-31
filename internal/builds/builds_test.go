package builds

import (
	"context"
	"crypto/sha1"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eeploi/mirror/internal/apt"
	"github.com/eeploi/mirror/internal/config"
	"github.com/eeploi/mirror/internal/fake"
	"github.com/eeploi/mirror/internal/sync"
)

func TestMain(m *testing.M) {
	os.Exit(func() int {
		cleanup, err := fake.MakeKeys()
		defer cleanup()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return m.Run()
	}())
}

const listing = `<a href="ImageMagick-7.1.2-9.tar.xz">x</a> <a href="ImageMagick-7.1.2-9.tar.xz.asc">x</a>
<a href="ImageMagick-7.1.2-39.tar.xz">x</a> <a href="ImageMagick-7.1.2-39.tar.xz.asc">x</a>
<a href="ImageMagick-7.1.2-40.tar.xz">no signature yet</a> <a href="ImageMagick-7.1.3-0.tar.xz.asc">no tarball</a>
<a href="ImageMagick-6.9.13-30.tar.xz">x</a> <a href="ImageMagick-6.9.13-30.tar.xz.asc">x</a>`

const launchpad = `{"total_size": 3, "entries": [
{"source_package_version": "8:7.1.2.18+dfsg1-1", "pocket": "Release"},
{"source_package_version": "8:7.1.2.18+dfsg1-1ubuntu0.1", "pocket": "Security"},
{"source_package_version": "8:7.1.2.30+dfsg1-1", "pocket": "Proposed"}]}`

func TestNewestUpstream(t *testing.T) {
	if v, err := newestUpstream([]byte(listing)); err != nil || v != "7.1.2-39" {
		t.Errorf("%q %v", v, err)
	}
	if _, err := newestUpstream([]byte(`<a href="ImageMagick-7.1.2-40.tar.xz">`)); err == nil {
		t.Error("an unsigned release counted")
	}
}

func TestNewestUbuntu(t *testing.T) {
	if v, err := newestUbuntu([]byte(launchpad)); err != nil || v != "8:7.1.2.18+dfsg1-1ubuntu0.1" {
		t.Errorf("%q %v", v, err)
	}
	for _, bad := range []string{`{"entries": []}`, `{"entries": [{"source_package_version": "1", "pocket": "Proposed"}]}`, `<html>`} {
		if _, err := newestUbuntu([]byte(bad)); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}

func TestShortAndStatus(t *testing.T) {
	for in, want := range map[string]string{
		"8:7.1.2.39-0eeloo1": "7.1.2-39", "8:7.1.2.18+dfsg1-1": "7.1.2-18", "7.1.2-39": "7.1.2-39", "7.1.2.18": "7.1.2-18",
	} {
		if got := Short(in); got != want {
			t.Errorf("Short(%q) = %q, want %q", in, got, want)
		}
	}
	for _, c := range []struct{ ours, upstream, want string }{
		{"8:7.1.2.39-0eeloo1", "7.1.2-39", "current"},
		{"8:7.1.2.39-0eeloo1", "7.1.2-40", "behind"},
		{"8:7.1.2.9-0eeloo1", "7.1.2-10", "behind"},
		{"8:7.1.2.40-0eeloo1", "7.1.2-39", "current"},
		{"", "7.1.2-39", "unknown"},
		{"8:7.1.2.39-0eeloo1", "", "unknown"},
	} {
		if got := Status(c.ours, c.upstream); got != c.want {
			t.Errorf("Status(%q, %q) = %q, want %q", c.ours, c.upstream, got, c.want)
		}
	}
}

// build is a build whose source is a fake publisher signed with the test key.
func build(t *testing.T) (Build, *fake.Repo, *fake.Store, *sync.Syncer) {
	repo := fake.NewRepo(t)
	keyring, err := apt.Dearmor(fake.Keys.PinnedArmor)
	if err != nil {
		t.Fatal(err)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/archive/":
			fmt.Fprint(w, listing)
		case "/launchpad":
			fmt.Fprint(w, launchpad)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(up.Close)
	b := Build{
		Source: config.Source{Name: "imagemagick", URL: repo.Srv.URL + "/repo/", Suite: "resolute",
			Components: []string{"main"}, CPUs: []string{"amd64", "arm64"}, Package: "libmagickcore-7.q16-10", Keyring: keyring},
		Upstream: up.URL + "/archive/", Launchpad: up.URL + "/launchpad",
	}
	st := fake.NewStore()
	s := &sync.Syncer{Store: st, Client: http.DefaultClient, GPGV: fake.Keys.GPGV, Wait: time.Millisecond, Logf: t.Logf}
	return b, repo, st, s
}

var magick = []fake.Pkg{
	{Name: "libmagickcore-7.q16-10", Version: "8:7.1.2.39-0eeloo1", Arch: "amd64"},
	{Name: "libmagickcore-7.q16-10", Version: "8:7.1.2.39-0eeloo1", Arch: "arm64"},
	{Name: "imagemagick", Version: "8:7.1.2.39-0eeloo1", Arch: "amd64"},
}

func TestCheck(t *testing.T) {
	b, repo, st, s := build(t)
	repo.Publish(time.Now(), fake.Keys.Pinned, magick...)
	r := Check(context.Background(), s, b)
	if r.Err != nil || r.Ours != "8:7.1.2.39-0eeloo1" || r.Upstream != "7.1.2-39" || r.Ubuntu != "8:7.1.2.18+dfsg1-1ubuntu0.1" {
		t.Fatalf("%+v", r)
	}
	if len(st.Writes) != 0 {
		t.Errorf("the check wrote to the bucket: %v", st.Writes)
	}
}

// A failed lookup at upstream or Launchpad is unknown and never an error.
func TestCheckLookupFails(t *testing.T) {
	b, repo, _, s := build(t)
	repo.Publish(time.Now(), fake.Keys.Pinned, magick...)
	b.Upstream, b.Launchpad = b.Upstream+"gone", b.Launchpad+"/gone"
	r := Check(context.Background(), s, b)
	if r.Err != nil || r.Ours == "" || r.Upstream != "" || r.Ubuntu != "" || Status(r.Ours, r.Upstream) != "unknown" {
		t.Fatalf("%+v", r)
	}
}

// Our source signed with another key fails the check.
func TestCheckBadSignature(t *testing.T) {
	b, repo, _, s := build(t)
	repo.Publish(time.Now(), fake.Keys.Other, magick...)
	r := Check(context.Background(), s, b)
	if r.Err == nil || r.Ours != "" || !strings.Contains(r.Err.Error(), "signature") {
		t.Fatalf("%+v", r)
	}
}

// The repo's key file is our archive key: its fingerprint is the one eeploi/imagick publishes.
func TestImageMagickKey(t *testing.T) {
	keyring, err := config.ReadKey(filepath.Join("..", "..", ImageMagick.Key))
	if err != nil {
		t.Fatal(err)
	}
	// The first packet is the public key. Its v4 fingerprint is the SHA-1 of 0x99, its length in
	// two bytes and its body (RFC 4880, 12.2).
	var body []byte
	switch keyring[0] {
	case 0x98: // old format, tag 6, one-byte length
		body = keyring[2 : 2+int(keyring[1])]
	case 0x99: // old format, tag 6, two-byte length
		body = keyring[3 : 3+(int(keyring[1])<<8|int(keyring[2]))]
	default:
		t.Fatalf("unexpected first packet %#x %#x", keyring[0], keyring[1])
	}
	sum := sha1.Sum(append([]byte{0x99, byte(len(body) >> 8), byte(len(body))}, body...))
	if got := fmt.Sprintf("%X", sum); got != "3BADC582125F618053B69999705BA9E904855288" {
		t.Errorf("fingerprint %s", got)
	}
}
