// Package page writes the overview page: index.html and manifest.json.
package page

import (
	"bytes"
	"context"
	"encoding/json"
	"html/template"
	"time"

	"github.com/eeploi/mirror/internal/config"
	"github.com/eeploi/mirror/internal/store"
	"github.com/eeploi/mirror/internal/sync"
)

// Report is one source on the page and in manifest.json.
type Report struct {
	Name      string      `json:"name"`
	URL       string      `json:"url"`
	Suite     string      `json:"suite"`
	Live      string      `json:"live"`      // the live snapshot
	Newest    string      `json:"newest"`    // our newest snapshot
	Publisher string      `json:"publisher"` // the publisher's newest, as this run saw it
	Status    string      `json:"status"`    // current, held or behind
	Hold      *holdReport `json:"hold,omitempty"`
	Package   string      `json:"package"`
	Version   string      `json:"version"` // in the live snapshot
	Error     string      `json:"error,omitempty"`
}

type holdReport struct {
	Snapshot string `json:"snapshot"`
	Until    string `json:"until"`
	Reason   string `json:"reason"`
}

type manifest struct {
	Run     string   `json:"run"` // when the last run started
	Sources []Report `json:"sources"`
}

// NewReport is a source as one run left it.
func NewReport(src config.Source, r sync.Result, hold *config.Hold) Report {
	rep := Report{
		Name: src.Name, URL: src.URL, Suite: src.Suite,
		Live: r.State.Live.Snapshot, Newest: r.State.Newest.Snapshot, Publisher: r.Publisher,
		Package: src.Package, Version: r.State.Live.Version, Status: "current",
	}
	switch {
	case hold != nil:
		rep.Status = "held"
		rep.Hold = &holdReport{Snapshot: hold.Snapshot, Until: hold.Until, Reason: hold.Reason}
	case rep.Live == "" || rep.Publisher > rep.Live:
		rep.Status = "behind"
	}
	if r.Err != nil {
		rep.Error = r.Err.Error()
	}
	return rep
}

var page = template.Must(template.New("page").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>mirror.eeloo.org</title>
<style>
body { font: 15px/1.5 system-ui, sans-serif; margin: 2rem auto; max-width: 70rem; padding: 0 1rem; color: #222; }
table { border-collapse: collapse; width: 100%; }
th, td { text-align: left; padding: .4rem .6rem; border-bottom: 1px solid #ddd; vertical-align: top; }
code { font-size: 13px; }
.behind, .error { color: #b00020; }
.held { color: #8a5a00; }
</style>
</head>
<body>
<h1>mirror.eeloo.org</h1>
<p>Copies of {{len .Sources}} apt sources, with each publisher's signatures unchanged. Last run: {{.Run}}.
Source: <a href="https://github.com/eeploi/mirror">github.com/eeploi/mirror</a>,
also as <a href="manifest.json">manifest.json</a>.</p>
<table>
<tr><th>Source</th><th>Publisher</th><th>Live snapshot</th><th>Newest at the publisher</th><th>Status</th><th>Version</th></tr>
{{range .Sources}}<tr>
<td><code>{{.Name}}</code></td>
<td><a href="{{.URL}}">{{.URL}}</a> <code>{{.Suite}}</code></td>
<td><code>{{.Live}}</code></td>
<td><code>{{.Publisher}}</code></td>
<td class="{{.Status}}">{{if .Hold}}held until {{.Hold.Until}} because {{.Hold.Reason}}{{else}}{{.Status}}{{end}}{{if .Error}}<br><span class="error">last run failed: {{.Error}}</span>{{end}}</td>
<td><code>{{.Package}} {{.Version}}</code></td>
</tr>
{{end}}</table>
</body>
</html>
`))

// Write writes manifest.json, then index.html, to the bucket's root.
func Write(ctx context.Context, st store.Store, run time.Time, reports []Report) error {
	m := manifest{Run: run.Format(time.RFC3339), Sources: reports}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := store.PutBytes(ctx, st, "manifest.json", append(data, '\n'), "application/json", store.CacheNone); err != nil {
		return err
	}
	var html bytes.Buffer
	if err := page.Execute(&html, m); err != nil {
		return err
	}
	return store.PutBytes(ctx, st, "index.html", html.Bytes(), "text/html; charset=utf-8", store.CacheNone)
}
