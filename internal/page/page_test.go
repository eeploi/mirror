package page

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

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
	if err := Write(context.Background(), m, run, []Report{held, behind, current}); err != nil {
		t.Fatal(err)
	}
	var got manifest
	if err := json.Unmarshal(m.Data("manifest.json"), &got); err != nil || len(got.Sources) != 3 || got.Run != "2026-12-01T10:00:00Z" {
		t.Fatalf("manifest: %v %+v", err, got)
	}
	html := string(m.Data("index.html"))
	if !strings.Contains(html, "held until 2027-01-15 because &lt;b&gt;breaks&lt;/b&gt;") || strings.Contains(html, "<script") {
		t.Errorf("page:\n%s", html)
	}
	if m.Objs["index.html"].CacheControl != store.CacheNone || m.Objs["manifest.json"].CacheControl != store.CacheNone {
		t.Error("the page must not be cached")
	}
}
