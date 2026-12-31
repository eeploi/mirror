// Package sync copies an apt source to the bucket, with snapshots and holds.
package sync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eeploi/mirror/internal/apt"
	"github.com/eeploi/mirror/internal/config"
	"github.com/eeploi/mirror/internal/store"
)

const userAgent = "mirror-sync (+https://github.com/eeploi/mirror)"

// Syncer syncs sources to a bucket.
type Syncer struct {
	Store   store.Store
	Client  *http.Client
	GPGV    string
	Workers int
	Wait    time.Duration // before another try; 5 s when zero
	Logf    func(format string, args ...any)
}

// Result is what one source's sync did.
type Result struct {
	State     State
	Publisher string // the publisher's newest snapshot, as far as this run knows
	Err       error
}

// Source syncs one source: a new InRelease becomes a snapshot, then live unless held. The state it
// returns holds every step that succeeded, also when a later one failed.
func (s *Syncer) Source(ctx context.Context, src config.Source, st State, hold *config.Hold) Result {
	r := Result{State: st, Publisher: st.Newest.Snapshot}
	r.Err = s.update(ctx, src, &r, hold)
	return r
}

func (s *Syncer) update(ctx context.Context, src config.Source, r *Result, hold *config.Hold) error {
	raw, base, err := s.fetchInRelease(ctx, src)
	if err != nil {
		return err
	}
	sum := sha256hex(raw)
	if sum == r.State.SHA256 {
		s.Logf("%s: InRelease unchanged", src.Name)
		return s.applyLive(ctx, src, r, hold)
	}
	text, err := apt.Verify(ctx, s.GPGV, src.Keyring, raw)
	if err != nil {
		return err
	}
	rel, err := apt.ParseRelease(text)
	if err != nil {
		return err
	}
	if rel.Suite != src.Suite && rel.Codename != src.Suite {
		return fmt.Errorf("InRelease is for %s (%s), not %s", rel.Codename, rel.Suite, src.Suite)
	}
	id, err := rel.Snapshot()
	if err != nil {
		return err
	}
	r.Publisher = id
	switch {
	case id <= r.State.Newest.Snapshot:
		// A publisher's mirror can lag behind another: never go back.
		s.Logf("%s: the publisher's InRelease (%s) is not newer than ours (%s); kept ours", src.Name, id, r.State.Newest.Snapshot)
	default:
		s.Logf("%s: new InRelease %s", src.Name, id)
		files, err := s.fetchIndexes(ctx, src, base, rel)
		if err != nil {
			return err
		}
		pkgs, err := readPackages(src, files)
		if err != nil {
			return err
		}
		if err := s.copyPackages(ctx, src, base, pkgs); err != nil {
			return err
		}
		if err := s.writeSnapshot(ctx, src, id, files, raw); err != nil {
			return err
		}
		r.State.Date, r.State.SHA256 = rel.Date, sum
		r.State.Newest = Snap{Snapshot: id, Version: mainVersion(pkgs, src.Package)}
	}
	return s.applyLive(ctx, src, r, hold)
}

// Version reads the main package's version from a source's signed indexes. It copies nothing.
func (s *Syncer) Version(ctx context.Context, src config.Source) (string, error) {
	raw, base, err := s.fetchInRelease(ctx, src)
	if err != nil {
		return "", err
	}
	text, err := apt.Verify(ctx, s.GPGV, src.Keyring, raw)
	if err != nil {
		return "", err
	}
	rel, err := apt.ParseRelease(text)
	if err != nil {
		return "", err
	}
	if rel.Suite != src.Suite && rel.Codename != src.Suite {
		return "", fmt.Errorf("InRelease is for %s (%s), not %s", rel.Codename, rel.Suite, src.Suite)
	}
	files, err := s.fetchIndexes(ctx, src, base, rel)
	if err != nil {
		return "", err
	}
	pkgs, err := readPackages(src, files)
	if err != nil {
		return "", err
	}
	v := mainVersion(pkgs, src.Package)
	if v == "" {
		return "", fmt.Errorf("%s is not in the index", src.Package)
	}
	return v, nil
}

// Fetch gets a file of at most limit bytes, with a few tries.
func (s *Syncer) Fetch(ctx context.Context, u string, limit int64) ([]byte, error) {
	data, _, err := s.get(ctx, u, limit)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s: larger than %d bytes", u, limit)
	}
	return data, nil
}

// fetchInRelease returns the InRelease and the base URL for the rest of this run: after a
// redirect, every file comes from where the InRelease came from.
func (s *Syncer) fetchInRelease(ctx context.Context, src config.Source) ([]byte, string, error) {
	suffix := "dists/" + src.Suite + "/InRelease"
	raw, final, err := s.get(ctx, src.URL+suffix, 16<<20)
	if err != nil {
		return nil, "", err
	}
	if len(raw) > 16<<20 {
		return nil, "", errors.New("InRelease is larger than 16 MB")
	}
	base := src.URL
	if strings.HasSuffix(final, "/"+suffix) && final != src.URL+suffix {
		base = strings.TrimSuffix(final, suffix)
		s.Logf("%s: files from %s", src.Name, base)
	}
	return raw, base, nil
}

// fetchIndexes fetches and checks each index file InRelease lists for the source's components. A
// listed variant the publisher doesn't serve is skipped, as long as one variant of each is there.
func (s *Syncer) fetchIndexes(ctx context.Context, src config.Source, base string, rel *apt.Release) (map[string][]byte, error) {
	files := map[string][]byte{}
	served := map[string]bool{}
	var groups []string
	for _, f := range rel.Files {
		if !inComponents(src, f.Path) {
			continue
		}
		g := apt.IndexGroup(f.Path)
		if _, ok := served[g]; !ok {
			served[g] = false
			groups = append(groups, g)
		}
		data, _, err := s.get(ctx, base+"dists/"+src.Suite+"/"+f.Path, f.Size)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if int64(len(data)) != f.Size || sha256hex(data) != f.SHA256 {
			return nil, fmt.Errorf("%s: size or SHA-256 does not match InRelease", f.Path)
		}
		files[f.Path] = data
		served[g] = true
	}
	for _, g := range groups {
		if !served[g] {
			return nil, fmt.Errorf("%s: InRelease lists it, but the publisher serves no variant", g)
		}
	}
	return files, nil
}

func inComponents(src config.Source, p string) bool {
	for _, c := range src.Components {
		if strings.HasPrefix(p, c+"/") {
			return true
		}
	}
	return false
}

// readPackages reads every package of the source's components and CPUs, and of "all", from a set
// of index files. A file listed twice must be the same file.
func readPackages(src config.Source, files map[string][]byte) ([]apt.Package, error) {
	var out []apt.Package
	seen := map[string]apt.Package{}
	for _, c := range src.Components {
		for _, cpu := range append(slices.Clone(src.CPUs), "all") {
			group := c + "/binary-" + cpu + "/Packages"
			data, ok, err := apt.ReadIndex(files, group)
			if err != nil {
				return nil, err
			}
			if !ok {
				if cpu == "all" {
					continue
				}
				return nil, fmt.Errorf("%s: not in InRelease", group)
			}
			pkgs, err := apt.ParsePackages(data)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", group, err)
			}
			for _, p := range pkgs {
				if old, ok := seen[p.Filename]; ok {
					if old.Size != p.Size || old.SHA256 != p.SHA256 {
						return nil, fmt.Errorf("%s: two indexes give it another size or SHA-256", p.Filename)
					}
					continue
				}
				seen[p.Filename] = p
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// mainVersion is the highest version of a package.
func mainVersion(pkgs []apt.Package, name string) string {
	best := ""
	for _, p := range pkgs {
		if p.Name == name && (best == "" || apt.CompareVersions(p.Version, best) > 0) {
			best = p.Version
		}
	}
	return best
}

// copyPackages copies each package the bucket doesn't have yet. One already there must have the
// size (and, when the bucket gives it, the MD5) the index lists; the pool is never overwritten.
func (s *Syncer) copyPackages(ctx context.Context, src config.Source, base string, pkgs []apt.Package) error {
	have, err := s.Store.List(ctx, src.Name+"/")
	if err != nil {
		return err
	}
	var todo []apt.Package
	var size int64
	for _, p := range pkgs {
		o, ok := have[src.Name+"/"+p.Filename]
		if !ok {
			todo = append(todo, p)
			size += p.Size
			continue
		}
		if o.Size != p.Size {
			return fmt.Errorf("%s: the bucket has %d bytes, the index says %d", p.Filename, o.Size, p.Size)
		}
		if p.MD5 != "" && len(o.ETag) == 32 && o.ETag != p.MD5 {
			return fmt.Errorf("%s: the bucket's copy has another MD5 than the index", p.Filename)
		}
	}
	s.Logf("%s: %d packages, %d new (%.1f MB)", src.Name, len(pkgs), len(todo), float64(size)/1e6)

	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
		done  atomic.Int64
		jobs  = make(chan apt.Package)
	)
	for range max(1, s.Workers) {
		wg.Go(func() {
			for p := range jobs {
				if err := s.copyPackage(ctx, src, base, p); err != nil {
					once.Do(func() { first = err; cancel() })
					continue
				}
				if n := done.Add(1); n%500 == 0 {
					s.Logf("%s: %d of %d new packages copied", src.Name, n, len(todo))
				}
			}
		})
	}
feed:
	for _, p := range todo {
		select {
		case jobs <- p:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	if first != nil {
		return first
	}
	return parent.Err()
}

// copyPackage downloads a package to a temporary file, checks its size and SHA-256, and uploads it.
func (s *Syncer) copyPackage(ctx context.Context, src config.Source, base string, p apt.Package) error {
	f, err := os.CreateTemp("", "mirror-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	u := base + (&url.URL{Path: p.Filename}).EscapedPath()
	h := sha256.New()
	var n int64
	err = s.retry(ctx, u, func() error {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if err := f.Truncate(0); err != nil {
			return err
		}
		h.Reset()
		resp, err := s.open(ctx, u)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		n, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, p.Size+1))
		return err
	})
	if err != nil {
		return err
	}
	if n != p.Size || hex.EncodeToString(h.Sum(nil)) != p.SHA256 {
		return fmt.Errorf("%s: size or SHA-256 does not match the index", p.Filename)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return s.Store.Put(ctx, src.Name+"/"+p.Filename, f, n, contentType(p.Filename), store.CacheImmutable)
}

func snapshotPrefix(src config.Source, id string) string {
	return "snapshots/" + src.Name + "/" + id + "/dists/" + src.Suite + "/"
}

// writeSnapshot writes the index files, then the InRelease. A snapshot already there with the same
// InRelease is complete: a run that failed after writing it.
func (s *Syncer) writeSnapshot(ctx context.Context, src config.Source, id string, files map[string][]byte, raw []byte) error {
	prefix := snapshotPrefix(src, id)
	old, err := s.Store.Get(ctx, prefix+"InRelease")
	switch {
	case err == nil && bytes.Equal(old, raw):
		s.Logf("%s: snapshot %s was already written", src.Name, id)
		return nil
	case err == nil:
		return fmt.Errorf("snapshot %s exists with another InRelease", id)
	case !errors.Is(err, store.ErrNotFound):
		return err
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		if err := store.PutBytes(ctx, s.Store, prefix+p, files[p], contentType(p), store.CacheNone); err != nil {
			return err
		}
	}
	if err := store.PutBytes(ctx, s.Store, prefix+"InRelease", raw, contentType("InRelease"), store.CacheNone); err != nil {
		return err
	}
	s.Logf("%s: snapshot %s written", src.Name, id)
	return nil
}

// applyLive makes the newest snapshot live, or the held one.
func (s *Syncer) applyLive(ctx context.Context, src config.Source, r *Result, hold *config.Hold) error {
	want := r.State.Newest
	if hold != nil {
		switch hold.Snapshot {
		case r.State.Live.Snapshot:
			want = r.State.Live
		case r.State.Newest.Snapshot:
			want = r.State.Newest
		default:
			v, err := s.snapshotVersion(ctx, src, hold.Snapshot)
			if err != nil {
				return fmt.Errorf("hold: %w", err)
			}
			want = Snap{Snapshot: hold.Snapshot, Version: v}
		}
	}
	if want.Snapshot == "" || want.Snapshot == r.State.Live.Snapshot {
		return nil
	}
	if err := s.goLive(ctx, src, want.Snapshot); err != nil {
		return err
	}
	r.State.Live = want
	s.Logf("%s: live is now %s", src.Name, want.Snapshot)
	return nil
}

// goLive copies a snapshot's files to the live dists/, InRelease last.
func (s *Syncer) goLive(ctx context.Context, src config.Source, id string) error {
	from, to := snapshotPrefix(src, id), src.Name+"/dists/"+src.Suite+"/"
	objs, err := s.Store.List(ctx, from)
	if err != nil {
		return err
	}
	if _, ok := objs[from+"InRelease"]; !ok {
		return fmt.Errorf("snapshot %s not found", id)
	}
	var keys []string
	for k := range objs {
		if k != from+"InRelease" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range append(keys, from+"InRelease") {
		rel := strings.TrimPrefix(k, from)
		if err := s.Store.Copy(ctx, k, to+rel, contentType(rel), store.CacheNone); err != nil {
			return err
		}
	}
	return nil
}

// snapshotVersion reads a snapshot's main package version from the bucket.
func (s *Syncer) snapshotVersion(ctx context.Context, src config.Source, id string) (string, error) {
	prefix := snapshotPrefix(src, id)
	objs, err := s.Store.List(ctx, prefix)
	if err != nil {
		return "", err
	}
	if _, ok := objs[prefix+"InRelease"]; !ok {
		return "", fmt.Errorf("snapshot %s not found", id)
	}
	files := map[string][]byte{}
	for _, c := range src.Components {
		for _, cpu := range append(slices.Clone(src.CPUs), "all") {
			for _, v := range apt.Variants[:3] {
				p := c + "/binary-" + cpu + "/Packages" + v
				if _, ok := objs[prefix+p]; !ok {
					continue
				}
				if files[p], err = s.Store.Get(ctx, prefix+p); err != nil {
					return "", err
				}
				break
			}
		}
	}
	pkgs, err := readPackages(src, files)
	if err != nil {
		return "", err
	}
	return mainVersion(pkgs, src.Package), nil
}

// get fetches a file, with a few tries, and returns the URL it came from after any redirect. It
// reads at most limit+1 bytes: the caller checks the size.
func (s *Syncer) get(ctx context.Context, u string, limit int64) ([]byte, string, error) {
	var data []byte
	var final string
	err := s.retry(ctx, u, func() error {
		resp, err := s.open(ctx, u)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if data, err = io.ReadAll(io.LimitReader(resp.Body, limit+1)); err != nil {
			return err
		}
		final = resp.Request.URL.String()
		return nil
	})
	return data, final, err
}

// open starts a download. A 403, 404 or 410 is store.ErrNotFound: some publishers answer 403
// for a file they don't have.
func (s *Syncer) open(ctx context.Context, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return resp, nil
	case http.StatusForbidden, http.StatusNotFound, http.StatusGone:
		resp.Body.Close()
		return nil, fmt.Errorf("%s: %w", u, store.ErrNotFound)
	}
	resp.Body.Close()
	return nil, fmt.Errorf("GET %s: %s", u, resp.Status)
}

// retry runs f up to three times; a missing file is not tried again.
func (s *Syncer) retry(ctx context.Context, what string, f func() error) error {
	wait := s.Wait
	if wait == 0 {
		wait = 5 * time.Second
	}
	var err error
	for try := 1; ; try++ {
		if err = f(); err == nil || errors.Is(err, store.ErrNotFound) || ctx.Err() != nil || try == 3 {
			return err
		}
		s.Logf("%s: %v; trying again", what, err)
		select {
		case <-time.After(time.Duration(try) * wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func contentType(name string) string {
	for _, ext := range []string{".deb", ".udeb", ".ddeb"} {
		if strings.HasSuffix(name, ext) {
			return "application/vnd.debian.binary-package"
		}
	}
	return "application/octet-stream"
}

func sha256hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
