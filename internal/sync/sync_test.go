package sync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eeploi/mirror/internal/apt"
	"github.com/eeploi/mirror/internal/config"
	"github.com/eeploi/mirror/internal/fake"
	"github.com/eeploi/mirror/internal/store"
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

// fixture is a source after its first sync.
type fixture struct {
	repo  *fake.Repo
	store *fake.Store
	s     *Syncer
	src   config.Source
	state State
	first []byte // the first InRelease
}

var (
	day1 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	day2 = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	id1  = "20261201T100000Z"
	id2  = "20261202T100000Z"
	live = "test/dists/resolute/InRelease"

	pkgs1 = []fake.Pkg{
		pkg("nginx", "1.30.0-1~resolute", "amd64"), pkg("nginx", "1.30.0-1~resolute", "arm64"),
		pkg("nginx", "1.30.1-1~resolute", "amd64"), pkg("nginx", "1.30.1-1~resolute", "arm64"),
		pkg("nginx-doc", "1.30.1-1", "all"),
	}
	pkgs2 = append(slices.Clone(pkgs1), pkg("nginx", "1.30.2-1~resolute", "amd64"), pkg("nginx", "1.30.2-1~resolute", "arm64"))
)

func pkg(name, version, arch string) fake.Pkg {
	return fake.Pkg{Name: name, Version: version, Arch: arch}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	repo := fake.NewRepo(t)
	keyring, err := apt.Dearmor(fake.Keys.PinnedArmor)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{
		repo:  repo,
		store: fake.NewStore(),
		src: config.Source{Name: "test", URL: repo.Srv.URL + "/repo/", Suite: "resolute", Components: []string{"main"},
			CPUs: []string{"amd64", "arm64"}, Package: "nginx", Keyring: keyring},
	}
	f.s = &Syncer{Store: f.store, Client: repo.Srv.Client(), GPGV: fake.Keys.GPGV, Workers: 4, Wait: time.Millisecond, Logf: t.Logf}
	f.first = repo.Publish(day1, fake.Keys.Pinned, pkgs1...)
	r := f.sync(nil)
	if r.Err != nil {
		t.Fatalf("first sync: %v", r.Err)
	}
	f.state = r.State
	return f
}

func (f *fixture) sync(hold *config.Hold) Result {
	return f.s.Source(context.Background(), f.src, f.state, hold)
}

// liveUnchanged checks a failed sync left live, the state and the snapshots as they were.
func (f *fixture) liveUnchanged(t *testing.T, r Result) {
	t.Helper()
	if !bytes.Equal(f.store.Data(live), f.first) {
		t.Error("live InRelease changed")
	}
	if r.State != f.state {
		t.Errorf("state changed: %+v", r.State)
	}
	if f.store.Data(snapshotPrefix(f.src, id2)+"InRelease") != nil {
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
		o := f.store.Objs["test/"+p.Filename()]
		if !bytes.Equal(o.Data, p.Body()) || o.CacheControl != store.CacheImmutable {
			t.Errorf("%s: %q %q", p.Filename(), o.Data, o.CacheControl)
		}
	}
	if o := f.store.Objs[live]; !bytes.Equal(o.Data, f.first) || o.CacheControl != store.CacheNone {
		t.Errorf("live InRelease: %q", o.CacheControl)
	}
	if o := f.store.Objs["test/dists/resolute/main/binary-amd64/Packages.gz"]; o.Data == nil || o.CacheControl != store.CacheNone {
		t.Error("live Packages.gz missing or cached")
	}
	for k := range f.store.Objs {
		if strings.Contains(k, "contrib") || strings.HasSuffix(k, ".xz") {
			t.Errorf("%s: should not be copied", k)
		}
	}
}

func TestInReleaseWrittenLast(t *testing.T) {
	f := newFixture(t)
	w := f.store.Writes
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
	n := len(f.store.Writes)
	r := f.sync(nil)
	if r.Err != nil || r.State != f.state || len(f.store.Writes) != n {
		t.Fatalf("err %v, state %+v, %d new writes", r.Err, r.State, len(f.store.Writes)-n)
	}
}

func TestBadSignature(t *testing.T) {
	cases := map[string]func(f *fixture){
		"tampered": func(f *fixture) {
			f.repo.Publish(day2, fake.Keys.Pinned, pkgs2...)
			f.repo.Write("dists/resolute/InRelease", bytes.Replace(f.repo.Read("dists/resolute/InRelease"), []byte("Origin: test"), []byte("Origin: evil"), 1))
		},
		"other key": func(f *fixture) { f.repo.Publish(day2, fake.Keys.Other, pkgs2...) },
		"unsigned": func(f *fixture) {
			f.repo.Publish(day2, fake.Keys.Pinned, pkgs2...)
			f.repo.Write("dists/resolute/InRelease", f.repo.Read("dists/resolute/Release"))
		},
		"text after the signature": func(f *fixture) {
			signed := f.repo.Publish(day2, fake.Keys.Pinned, pkgs2...)
			f.repo.Write("dists/resolute/InRelease", append(signed, []byte("Date: Fri, 01 Jan 2027 00:00:00 UTC\n")...))
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			change(f)
			r := f.sync(nil)
			if r.Err == nil || !strings.Contains(r.Err.Error(), "InRelease") {
				t.Fatalf("err %v, want a signature error", r.Err)
			}
			f.liveUnchanged(t, r)
		})
	}
}

func TestBadIndexHash(t *testing.T) {
	f := newFixture(t)
	f.repo.Publish(day2, fake.Keys.Pinned, pkgs2...)
	p := "dists/resolute/main/binary-amd64/Packages"
	f.repo.Write(p, append(f.repo.Read(p), "Package: extra\n"...))
	r := f.sync(nil)
	if r.Err == nil || !strings.Contains(r.Err.Error(), "does not match InRelease") {
		t.Fatalf("err %v", r.Err)
	}
	f.liveUnchanged(t, r)
}

func TestBadPackageHash(t *testing.T) {
	f := newFixture(t)
	f.repo.Publish(day2, fake.Keys.Pinned, pkgs2...)
	bad := pkgs2[len(pkgs2)-1]
	body := bytes.ToUpper(bad.Body()) // same size, other bytes
	f.repo.Write(bad.Filename(), body)
	r := f.sync(nil)
	if r.Err == nil || !strings.Contains(r.Err.Error(), "does not match the index") {
		t.Fatalf("err %v", r.Err)
	}
	if _, ok := f.store.Objs["test/"+bad.Filename()]; ok {
		t.Error("the bad package was uploaded")
	}
	f.liveUnchanged(t, r)
}

func TestHold(t *testing.T) {
	f := newFixture(t)
	second := f.repo.Publish(day2, fake.Keys.Pinned, pkgs2...)

	// A hold keeps live on its snapshot, while the new one is written.
	r := f.sync(&config.Hold{Snapshot: id1, Until: "2027-01-01", Reason: "test"})
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if r.State.Newest != (Snap{id2, "1.30.2-1~resolute"}) || r.State.Live != f.state.Live || !bytes.Equal(f.store.Data(live), f.first) {
		t.Fatalf("held: state %+v", r.State)
	}
	if !bytes.Equal(f.store.Data(snapshotPrefix(f.src, id2)+"InRelease"), second) {
		t.Fatal("the new snapshot is missing")
	}

	// Removed, the newest goes live, with no new InRelease.
	f.state = r.State
	r = f.sync(nil)
	if r.Err != nil || r.State.Live != r.State.Newest || !bytes.Equal(f.store.Data(live), second) {
		t.Fatalf("released: err %v, state %+v", r.Err, r.State)
	}

	// A hold added later takes live back to its snapshot.
	f.state = r.State
	r = f.sync(&config.Hold{Snapshot: id1, Until: "2027-01-01", Reason: "test"})
	if r.Err != nil || r.State.Live != (Snap{id1, "1.30.1-1~resolute"}) || !bytes.Equal(f.store.Data(live), f.first) {
		t.Fatalf("held again: err %v, state %+v", r.Err, r.State)
	}

	// A hold on a snapshot that doesn't exist fails and changes nothing.
	f.state = r.State
	r = f.sync(&config.Hold{Snapshot: "20260101T000000Z", Until: "2027-01-01", Reason: "test"})
	if r.Err == nil || r.State != f.state || !bytes.Equal(f.store.Data(live), f.first) {
		t.Fatalf("missing snapshot: err %v, state %+v", r.Err, r.State)
	}
}

func TestOlderPublisher(t *testing.T) {
	f := newFixture(t)
	f.repo.Publish(day1.Add(-time.Hour), fake.Keys.Pinned, pkgs1...)
	r := f.sync(nil)
	if r.Err != nil || r.State != f.state || !bytes.Equal(f.store.Data(live), f.first) {
		t.Fatalf("err %v, state %+v", r.Err, r.State)
	}
}

func TestPublisherDown(t *testing.T) {
	f := newFixture(t)
	f.repo.Srv.Close()
	r := f.sync(nil)
	if r.Err == nil || r.State != f.state || r.Publisher != id1 {
		t.Fatalf("err %v, state %+v", r.Err, r.State)
	}
	if errors.Is(r.Err, store.ErrNotFound) {
		t.Fatal("a closed server is not a missing file")
	}
}

func TestPoolNeverOverwritten(t *testing.T) {
	f := newFixture(t)
	key := "test/" + pkgs1[0].Filename()
	f.store.Objs[key] = fake.Obj{Data: []byte("other"), CacheControl: store.CacheImmutable}
	f.repo.Publish(day2, fake.Keys.Pinned, pkgs2...)
	r := f.sync(nil)
	if r.Err == nil || !strings.Contains(r.Err.Error(), "the bucket has") || string(f.store.Data(key)) != "other" {
		t.Fatalf("err %v", r.Err)
	}
	f.liveUnchanged(t, r)
}

// nginx.org's InRelease has CRLF line ends. A clearsignature is over the text with CRLF, so it
// stays valid.
func TestCRLFInRelease(t *testing.T) {
	f := newFixture(t)
	signed := f.repo.Publish(day2, fake.Keys.Pinned, pkgs2...)
	f.repo.Write("dists/resolute/InRelease", bytes.ReplaceAll(signed, []byte("\n"), []byte("\r\n")))
	r := f.sync(nil)
	if r.Err != nil || r.State.Live.Snapshot != id2 {
		t.Fatalf("err %v, state %+v", r.Err, r.State)
	}
}

// Version reads the main package from a signed source and writes nothing.
func TestVersion(t *testing.T) {
	f := newFixture(t)
	writes := len(f.store.Writes)
	if v, err := f.s.Version(context.Background(), f.src); err != nil || v != "1.30.1-1~resolute" {
		t.Fatalf("%q %v", v, err)
	}
	src := f.src
	src.Package = "none"
	if _, err := f.s.Version(context.Background(), src); err == nil {
		t.Error("a missing package: no error")
	}
	f.repo.Publish(day2, fake.Keys.Other, pkgs2...)
	if _, err := f.s.Version(context.Background(), f.src); err == nil {
		t.Error("another key: no error")
	}
	if len(f.store.Writes) != writes {
		t.Error("Version wrote to the bucket")
	}
}
