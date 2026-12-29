package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Two test keys, made once: the pinned one and another.
var keys struct {
	gpg, gpgv   string
	pinned      string // GNUPGHOME
	other       string
	pinnedArmor []byte
}

func TestMain(m *testing.M) {
	os.Exit(func() int {
		var err error
		if keys.gpg, err = exec.LookPath("gpg"); err == nil {
			keys.gpgv, err = exec.LookPath("gpgv")
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "the tests need gpg and gpgv:", err)
			return 1
		}
		for _, home := range []*string{&keys.pinned, &keys.other} {
			if *home, err = os.MkdirTemp("", "mg"); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			defer os.RemoveAll(*home)
			defer exec.Command("gpgconf", "--homedir", *home, "--kill", "gpg-agent").Run()
			if out, err := gpg(*home, "--quick-gen-key", "mirror test", "ed25519", "sign", "never"); err != nil {
				fmt.Fprintln(os.Stderr, "gpg --quick-gen-key:", err, string(out))
				return 1
			}
		}
		if keys.pinnedArmor, err = gpg(keys.pinned, "--armor", "--export"); err != nil {
			fmt.Fprintln(os.Stderr, "gpg --export:", err)
			return 1
		}
		return m.Run()
	}())
}

func gpg(home string, args ...string) ([]byte, error) {
	cmd := exec.Command(keys.gpg, append([]string{"--batch", "--homedir", home, "--pinentry-mode", "loopback", "--passphrase", ""}, args...)...)
	return cmd.CombinedOutput()
}

// fakeRepo is a publisher: an HTTP server over a folder.
type fakeRepo struct {
	t    *testing.T
	root string
	srv  *httptest.Server
}

func newFakeRepo(t *testing.T) *fakeRepo {
	root := t.TempDir()
	srv := httptest.NewServer(http.FileServer(http.Dir(root)))
	t.Cleanup(srv.Close)
	return &fakeRepo{t: t, root: root, srv: srv}
}

func (f *fakeRepo) path(p string) string { return filepath.Join(f.root, "repo", filepath.FromSlash(p)) }

func (f *fakeRepo) write(p string, data []byte) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.path(p)), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.path(p), data, 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeRepo) read(p string) []byte {
	f.t.Helper()
	data, err := os.ReadFile(f.path(p))
	if err != nil {
		f.t.Fatal(err)
	}
	return data
}

type fakePkg struct{ name, version, arch string }

func (p fakePkg) filename() string {
	return fmt.Sprintf("pool/main/%c/%s/%s_%s_%s.deb", p.name[0], p.name, p.name, p.version, p.arch)
}

func (p fakePkg) body() []byte {
	return []byte("deb " + p.name + " " + p.version + " " + p.arch + "\n")
}

// publish writes the packages, their indexes and an InRelease signed with home's key, and returns
// the InRelease. The Release also lists an .xz it doesn't serve and a component the source skips.
func (f *fakeRepo) publish(date time.Time, home string, pkgs ...fakePkg) []byte {
	f.t.Helper()
	indexes := map[string]*bytes.Buffer{}
	cpus := []string{"amd64", "arm64", "all"}
	for _, c := range cpus {
		indexes[c] = &bytes.Buffer{}
	}
	for _, p := range pkgs {
		body := p.body()
		f.write(p.filename(), body)
		in := []string{p.arch}
		if p.arch == "all" {
			in = cpus
		}
		for _, c := range in {
			fmt.Fprintf(indexes[c], "Package: %s\nVersion: %s\nArchitecture: %s\nFilename: %s\nSize: %d\nMD5sum: %x\nSHA256: %x\nDescription: test\n a second line\n\n",
				p.name, p.version, p.arch, p.filename(), len(body), md5.Sum(body), sha256.Sum256(body))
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
		f.write("dists/resolute/"+p, indexes[c].Bytes())
		f.write("dists/resolute/"+p+".gz", gz.Bytes())
		list(p, indexes[c].Bytes())
		list(p+".gz", gz.Bytes())
		list(p+".xz", []byte("not served"))
	}
	list("contrib/binary-amd64/Packages", []byte("not served"))
	release := "Origin: test\nSuite: stable\nCodename: resolute\nDate: " + date.UTC().Format(time.RFC1123) +
		"\nArchitectures: amd64 arm64\nComponents: main contrib\nSHA256:\n" + listing.String()
	f.write("dists/resolute/Release", []byte(release))
	if out, err := gpg(home, "--yes", "--clearsign", "--output", f.path("dists/resolute/InRelease"), f.path("dists/resolute/Release")); err != nil {
		f.t.Fatalf("gpg --clearsign: %v %s", err, out)
	}
	return f.read("dists/resolute/InRelease")
}

// memStore is a bucket in memory that remembers the order of writes.
type memStore struct {
	mu     sync.Mutex
	objs   map[string]memObj
	writes []string
}

type memObj struct {
	data                      []byte
	contentType, cacheControl string
}

func newMemStore() *memStore { return &memStore{objs: map[string]memObj{}} }

func (m *memStore) Put(_ context.Context, key string, body io.ReadSeeker, size int64, contentType, cacheControl string) error {
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if int64(len(data)) != size {
		return fmt.Errorf("put %s: %d bytes, said %d", key, len(data), size)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objs[key] = memObj{data, contentType, cacheControl}
	m.writes = append(m.writes, key)
	return nil
}

func (m *memStore) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[key]
	if !ok {
		return nil, errNotFound
	}
	return o.data, nil
}

func (m *memStore) List(_ context.Context, prefix string) (map[string]Object, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]Object{}
	for k, o := range m.objs {
		if strings.HasPrefix(k, prefix) {
			out[k] = Object{Size: int64(len(o.data)), ETag: fmt.Sprintf("%x", md5.Sum(o.data))}
		}
	}
	return out, nil
}

func (m *memStore) Copy(_ context.Context, from, to, contentType, cacheControl string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[from]
	if !ok {
		return errNotFound
	}
	m.objs[to] = memObj{o.data, contentType, cacheControl}
	m.writes = append(m.writes, to)
	return nil
}

func (m *memStore) data(key string) []byte {
	b, _ := m.Get(context.Background(), key)
	return b
}

// fixture is a source after its first sync.
type fixture struct {
	repo  *fakeRepo
	store *memStore
	s     *syncer
	src   Source
	state State
	first []byte // the first InRelease
}

var (
	day1 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	day2 = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	id1  = "20261201T100000Z"
	id2  = "20261202T100000Z"
	live = "test/dists/resolute/InRelease"

	pkgs1 = []fakePkg{
		{"nginx", "1.30.0-1~resolute", "amd64"}, {"nginx", "1.30.0-1~resolute", "arm64"},
		{"nginx", "1.30.1-1~resolute", "amd64"}, {"nginx", "1.30.1-1~resolute", "arm64"},
		{"nginx-doc", "1.30.1-1", "all"},
	}
	pkgs2 = append(slices.Clone(pkgs1), fakePkg{"nginx", "1.30.2-1~resolute", "amd64"}, fakePkg{"nginx", "1.30.2-1~resolute", "arm64"})
)

func newFixture(t *testing.T) *fixture {
	t.Helper()
	repo := newFakeRepo(t)
	keyring, err := dearmor(keys.pinnedArmor)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{
		repo:  repo,
		store: newMemStore(),
		src: Source{Name: "test", URL: repo.srv.URL + "/repo/", Suite: "resolute", Components: []string{"main"},
			CPUs: []string{"amd64", "arm64"}, Package: "nginx", keyring: keyring},
	}
	f.s = &syncer{store: f.store, client: repo.srv.Client(), gpgv: keys.gpgv, workers: 4, wait: time.Millisecond, logf: t.Logf}
	f.first = repo.publish(day1, keys.pinned, pkgs1...)
	r := f.sync(nil)
	if r.err != nil {
		t.Fatalf("first sync: %v", r.err)
	}
	f.state = r.state
	return f
}

func (f *fixture) sync(hold *Hold) result {
	return f.s.source(context.Background(), f.src, f.state, hold)
}

// liveUnchanged checks a failed sync left live, the state and the snapshots as they were.
func (f *fixture) liveUnchanged(t *testing.T, r result) {
	t.Helper()
	if !bytes.Equal(f.store.data(live), f.first) {
		t.Error("live InRelease changed")
	}
	if r.state != f.state {
		t.Errorf("state changed: %+v", r.state)
	}
	if f.store.data(snapshotPrefix(f.src, id2)+"InRelease") != nil {
		t.Error("a snapshot was written")
	}
}

func TestFirstSync(t *testing.T) {
	f := newFixture(t)
	want := State{Newest: Snap{id1, "1.30.1-1~resolute"}, Live: Snap{id1, "1.30.1-1~resolute"}, Date: f.state.Date, SHA256: sha256hex(f.first)}
	if f.state != want {
		t.Fatalf("state %+v, want %+v", f.state, want)
	}
	for _, p := range pkgs1 {
		o := f.store.objs["test/"+p.filename()]
		if !bytes.Equal(o.data, p.body()) || o.cacheControl != cacheImmutable {
			t.Errorf("%s: %q %q", p.filename(), o.data, o.cacheControl)
		}
	}
	if o := f.store.objs[live]; !bytes.Equal(o.data, f.first) || o.cacheControl != cacheNone {
		t.Errorf("live InRelease: %q", o.cacheControl)
	}
	if o := f.store.objs["test/dists/resolute/main/binary-amd64/Packages.gz"]; o.data == nil || o.cacheControl != cacheNone {
		t.Error("live Packages.gz missing or cached")
	}
	for k := range f.store.objs {
		if strings.Contains(k, "contrib") || strings.HasSuffix(k, ".xz") {
			t.Errorf("%s: should not be copied", k)
		}
	}
}

func TestInReleaseWrittenLast(t *testing.T) {
	f := newFixture(t)
	w := f.store.writes
	snapInRelease := snapshotPrefix(f.src, id1) + "InRelease"
	if w[len(w)-1] != live {
		t.Errorf("last write is %s, want the live InRelease", w[len(w)-1])
	}
	firstSnap, lastPool := -1, -1
	for i, k := range w {
		switch {
		case strings.HasPrefix(k, "snapshots/") && firstSnap < 0:
			firstSnap = i
		case strings.HasPrefix(k, "test/pool/"):
			lastPool = i
		}
	}
	at := slices.Index(w, snapInRelease)
	if lastPool > firstSnap || at < 0 || !strings.HasPrefix(w[at+1], "test/dists/") {
		t.Errorf("order: packages, then the snapshot with its InRelease last, then live: %q", w)
	}
	for _, k := range w[at+1 : len(w)-1] {
		if strings.HasPrefix(k, "snapshots/") || strings.HasSuffix(k, "InRelease") {
			t.Errorf("%s written after the snapshot's InRelease", k)
		}
	}
}

func TestUnchangedInRelease(t *testing.T) {
	f := newFixture(t)
	n := len(f.store.writes)
	r := f.sync(nil)
	if r.err != nil || r.state != f.state || len(f.store.writes) != n {
		t.Fatalf("err %v, state %+v, %d new writes", r.err, r.state, len(f.store.writes)-n)
	}
}

func TestBadSignature(t *testing.T) {
	cases := map[string]func(f *fixture){
		"tampered": func(f *fixture) {
			f.repo.publish(day2, keys.pinned, pkgs2...)
			f.repo.write("dists/resolute/InRelease", bytes.Replace(f.repo.read("dists/resolute/InRelease"), []byte("Origin: test"), []byte("Origin: evil"), 1))
		},
		"other key": func(f *fixture) { f.repo.publish(day2, keys.other, pkgs2...) },
		"unsigned": func(f *fixture) {
			f.repo.publish(day2, keys.pinned, pkgs2...)
			f.repo.write("dists/resolute/InRelease", f.repo.read("dists/resolute/Release"))
		},
		"text after the signature": func(f *fixture) {
			signed := f.repo.publish(day2, keys.pinned, pkgs2...)
			f.repo.write("dists/resolute/InRelease", append(signed, []byte("Date: Fri, 01 Jan 2027 00:00:00 UTC\n")...))
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			change(f)
			r := f.sync(nil)
			if r.err == nil || !strings.Contains(r.err.Error(), "InRelease") {
				t.Fatalf("err %v, want a signature error", r.err)
			}
			f.liveUnchanged(t, r)
		})
	}
}

func TestBadIndexHash(t *testing.T) {
	f := newFixture(t)
	f.repo.publish(day2, keys.pinned, pkgs2...)
	p := "dists/resolute/main/binary-amd64/Packages"
	f.repo.write(p, append(f.repo.read(p), "Package: extra\n"...))
	r := f.sync(nil)
	if r.err == nil || !strings.Contains(r.err.Error(), "does not match InRelease") {
		t.Fatalf("err %v", r.err)
	}
	f.liveUnchanged(t, r)
}

func TestBadPackageHash(t *testing.T) {
	f := newFixture(t)
	f.repo.publish(day2, keys.pinned, pkgs2...)
	bad := pkgs2[len(pkgs2)-1]
	body := bytes.ToUpper(bad.body()) // same size, other bytes
	f.repo.write(bad.filename(), body)
	r := f.sync(nil)
	if r.err == nil || !strings.Contains(r.err.Error(), "does not match the index") {
		t.Fatalf("err %v", r.err)
	}
	if _, ok := f.store.objs["test/"+bad.filename()]; ok {
		t.Error("the bad package was uploaded")
	}
	f.liveUnchanged(t, r)
}

func TestHold(t *testing.T) {
	f := newFixture(t)
	second := f.repo.publish(day2, keys.pinned, pkgs2...)

	// A hold keeps live on its snapshot, while the new one is written.
	r := f.sync(&Hold{Snapshot: id1, Until: "2027-01-01", Reason: "test"})
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.state.Newest != (Snap{id2, "1.30.2-1~resolute"}) || r.state.Live != f.state.Live || !bytes.Equal(f.store.data(live), f.first) {
		t.Fatalf("held: state %+v", r.state)
	}
	if !bytes.Equal(f.store.data(snapshotPrefix(f.src, id2)+"InRelease"), second) {
		t.Fatal("the new snapshot is missing")
	}

	// Removed, the newest goes live, with no new InRelease.
	f.state = r.state
	r = f.sync(nil)
	if r.err != nil || r.state.Live != r.state.Newest || !bytes.Equal(f.store.data(live), second) {
		t.Fatalf("released: err %v, state %+v", r.err, r.state)
	}

	// A hold added later takes live back to its snapshot.
	f.state = r.state
	r = f.sync(&Hold{Snapshot: id1, Until: "2027-01-01", Reason: "test"})
	if r.err != nil || r.state.Live != (Snap{id1, "1.30.1-1~resolute"}) || !bytes.Equal(f.store.data(live), f.first) {
		t.Fatalf("held again: err %v, state %+v", r.err, r.state)
	}

	// A hold on a snapshot that doesn't exist fails and changes nothing.
	f.state = r.state
	r = f.sync(&Hold{Snapshot: "20260101T000000Z", Until: "2027-01-01", Reason: "test"})
	if r.err == nil || r.state != f.state || !bytes.Equal(f.store.data(live), f.first) {
		t.Fatalf("missing snapshot: err %v, state %+v", r.err, r.state)
	}
}

func TestOlderPublisher(t *testing.T) {
	f := newFixture(t)
	f.repo.publish(day1.Add(-time.Hour), keys.pinned, pkgs1...)
	r := f.sync(nil)
	if r.err != nil || r.state != f.state || !bytes.Equal(f.store.data(live), f.first) {
		t.Fatalf("err %v, state %+v", r.err, r.state)
	}
}

func TestPublisherDown(t *testing.T) {
	f := newFixture(t)
	f.repo.srv.Close()
	r := f.sync(nil)
	if r.err == nil || r.state != f.state || r.publisher != id1 {
		t.Fatalf("err %v, state %+v", r.err, r.state)
	}
	if errors.Is(r.err, errNotFound) {
		t.Fatal("a closed server is not a missing file")
	}
}

func TestPoolNeverOverwritten(t *testing.T) {
	f := newFixture(t)
	key := "test/" + pkgs1[0].filename()
	f.store.objs[key] = memObj{data: []byte("other"), cacheControl: cacheImmutable}
	f.repo.publish(day2, keys.pinned, pkgs2...)
	r := f.sync(nil)
	if r.err == nil || !strings.Contains(r.err.Error(), "the bucket has") || string(f.store.data(key)) != "other" {
		t.Fatalf("err %v", r.err)
	}
	f.liveUnchanged(t, r)
}

// nginx.org's InRelease has CRLF line ends. A clearsignature is over the text with CRLF, so it
// stays valid.
func TestCRLFInRelease(t *testing.T) {
	f := newFixture(t)
	signed := f.repo.publish(day2, keys.pinned, pkgs2...)
	f.repo.write("dists/resolute/InRelease", bytes.ReplaceAll(signed, []byte("\n"), []byte("\r\n")))
	r := f.sync(nil)
	if r.err != nil || r.state.Live.Snapshot != id2 {
		t.Fatalf("err %v, state %+v", r.err, r.state)
	}
}
