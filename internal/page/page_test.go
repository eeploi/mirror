package page

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/eeploi/mirror/internal/builds"
	"github.com/eeploi/mirror/internal/config"
	"github.com/eeploi/mirror/internal/fake"
	"github.com/eeploi/mirror/internal/store"
	"github.com/eeploi/mirror/internal/sync"
)

func TestPage(t *testing.T) {
	src := config.Source{Name: "nginx", URL: "https://nginx.org/packages/ubuntu/", Suite: "resolute", Package: "nginx"}
	st := sync.State{
		Newest: sync.Snap{Snapshot: "20261202T000000Z", Version: "1.30.2-1"},
		Live:   sync.Snap{Snapshot: "20261201T000000Z", Version: "1.30.1-1"},
	}
	hold := &config.Hold{Snapshot: "20261201T000000Z", Until: "2027-01-15", Reason: "<b>breaks</b>"}
	held := NewReport(src, sync.Result{State: st, Publisher: "20261202T000000Z"}, hold)
	behind := NewReport(src, sync.Result{State: st, Publisher: "20261202T000000Z", Err: errors.New("boom")}, nil)
	st.Live = st.Newest
	current := NewReport(src, sync.Result{State: st, Publisher: "20261202T000000Z"}, nil)
	if held.Status != "held" || behind.Status != "behind" || current.Status != "current" || behind.Error != "boom" {
		t.Fatalf("%s %s %s", held.Status, behind.Status, current.Status)
	}
	m := fake.NewStore()
	run := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := Write(context.Background(), m, run, []Report{held, behind, current}, nil); err != nil {
		t.Fatal(err)
	}
	var got manifest
	if err := json.Unmarshal(m.Data("manifest.json"), &got); err != nil || len(got.Sources) != 3 || got.Run != "2026-12-01T10:00:00Z" {
		t.Fatalf("manifest: %v %+v", err, got)
	}
	html := string(m.Data("index.html"))
	if !strings.Contains(html, "held until 2027-01-15 because &lt;b&gt;breaks&lt;/b&gt;") ||
		!strings.Contains(html, `href="https://nginx.org/packages/ubuntu/">nginx.org</a>`) ||
		!strings.Contains(html, `<code title="20261201T000000Z">2026-12-01 00:00</code>`) ||
		!strings.Contains(html, `<code title="20261202T000000Z">2026-12-02 00:00</code>`) ||
		strings.Count(html, "✓ same") != 1 ||
		!strings.Contains(html, `Last run <time class="font-mono text-neutral-700" datetime="2026-12-01T10:00:00Z">2026-12-01 10:00</time> UTC`) {
		t.Errorf("page:\n%s", html)
	}
	if !strings.Contains(html, `text-amber-700">held until`) || !strings.Contains(html, `text-red-700">behind`) ||
		!strings.Contains(html, `<span class="text-red-700">last run failed: boom`) {
		t.Errorf("held must be amber, behind and errors red:\n%s", html)
	}
	if m.Objs["index.html"].CacheControl != store.CacheNone || m.Objs["manifest.json"].CacheControl != store.CacheNone {
		t.Error("the page must not be cached")
	}
}

// Tailwind is pinned to one version and its hash. A new version needs both changed here and in the page.
func TestTailwindPinned(t *testing.T) {
	var b strings.Builder
	if err := page.Execute(&b, manifest{}); err != nil {
		t.Fatal(err)
	}
	const script = `<script src="https://cdn.jsdelivr.net/npm/@tailwindcss/browser@4.3.5/dist/index.global.js" ` +
		`integrity="sha384-t+qLIxS5zM/KF99/doWY+dxTsavdvgayaZt8A9ntLsUjEkiXzYl5M3Ij8zVFPL9j" crossorigin="anonymous"></script>`
	if html := b.String(); strings.Count(html, "<script") != 1 || !strings.Contains(html, script) {
		t.Errorf("want only the pinned Tailwind script:\n%s", html)
	}
}

func TestBuilds(t *testing.T) {
	b := builds.ImageMagick
	current := NewBuildReport(b, builds.Result{Ours: "8:7.1.2.39-0eeloo1", Upstream: "7.1.2-39", Ubuntu: "8:7.1.2.18+dfsg1-1"})
	behind := NewBuildReport(b, builds.Result{Ours: "8:7.1.2.38-0eeloo1", Upstream: "7.1.2-39"})
	failed := NewBuildReport(b, builds.Result{Err: errors.New("InRelease signature: BADSIG")})
	if current.Status != "current" || behind.Status != "behind" || failed.Status != "unknown" {
		t.Fatalf("%s %s %s", current.Status, behind.Status, failed.Status)
	}
	m := fake.NewStore()
	if err := Write(context.Background(), m, time.Now(), nil, []BuildReport{current, behind, failed}); err != nil {
		t.Fatal(err)
	}
	var got manifest
	if err := json.Unmarshal(m.Data("manifest.json"), &got); err != nil || len(got.Builds) != 3 || got.Builds[0] != current {
		t.Fatalf("manifest: %v %+v", err, got.Builds)
	}
	html := string(m.Data("index.html"))
	for _, want := range []string{
		`<h2 class="mt-12 text-xl font-semibold tracking-tight text-neutral-900">Our own builds</h2>`,
		`<code title="8:7.1.2.39-0eeloo1">7.1.2-39</code>`,
		`<code>7.1.2-39</code>`,
		`<code title="8:7.1.2.18&#43;dfsg1-1">7.1.2-18</code>`,
		`<code>https://mirror.eeloo.org/eeloo/ubuntu/</code>`,
		`href="https://github.com/eeploi/imagick"`,
		`text-red-700">behind`,
		`text-amber-700">unknown<br><span class="text-red-700">last run failed: InRelease signature: BADSIG`,
		`<code title="">unknown</code>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page lacks %s", want)
		}
	}
}
