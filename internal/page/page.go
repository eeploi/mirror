// Package page writes the overview page: index.html and manifest.json.
package page

import (
	"bytes"
	"context"
	"encoding/json"
	"html/template"
	"net/url"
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

// The page's only script is Tailwind's browser build, pinned to one version and its hash.
var page = template.Must(template.New("page").Funcs(template.FuncMap{"domain": domain, "when": when}).Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>mirror.eeloo.org</title>
<script src="https://cdn.jsdelivr.net/npm/@tailwindcss/browser@4.3.5/dist/index.global.js" integrity="sha384-t+qLIxS5zM/KF99/doWY+dxTsavdvgayaZt8A9ntLsUjEkiXzYl5M3Ij8zVFPL9j" crossorigin="anonymous"></script>
</head>
<body class="mx-auto max-w-7xl px-4 py-10 text-neutral-800 antialiased">
<header class="border-b border-neutral-200 pb-6">
<h1 class="text-3xl font-semibold tracking-tight text-neutral-900">mirror.eeloo.org</h1>
<p class="mt-2 text-lg text-neutral-600">Copies of {{len .Sources}} apt sources, with each publisher's signatures unchanged.</p>
<p class="mt-4 flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-neutral-500">
<span>Last run <time class="font-mono text-neutral-700" datetime="{{.Run}}">{{when .Run}}</time> UTC</span>
<span aria-hidden="true">·</span>
<a class="underline decoration-neutral-300 underline-offset-2 hover:text-neutral-800 hover:decoration-neutral-500" href="https://github.com/eeploi/mirror">github.com/eeploi/mirror</a>
<span aria-hidden="true">·</span>
<a class="underline decoration-neutral-300 underline-offset-2 hover:text-neutral-800 hover:decoration-neutral-500" href="manifest.json">manifest.json</a>
</p>
</header>
<p class="mt-6 text-sm text-neutral-500">Each date is when the publisher released that update, in UTC. <span class="text-emerald-700">✓ same</span>: this mirror serves the publisher's newest.</p>
<div class="mt-3 overflow-x-auto">
<table class="w-full text-left text-sm">
<thead class="border-b border-neutral-300 text-neutral-500">
<tr class="*:whitespace-nowrap *:px-3 *:py-2 *:font-medium"><th>Source</th><th>Publisher</th><th>Served here</th><th>Publisher's newest</th><th>Status</th><th>Version</th></tr>
</thead>
<tbody class="divide-y divide-neutral-200">
{{range .Sources}}<tr class="align-top *:px-3 *:py-2.5">
<td class="whitespace-nowrap"><code>{{.Name}}</code></td>
<td><a class="underline decoration-neutral-300 underline-offset-2 hover:decoration-neutral-500" href="{{.URL}}">{{domain .URL}}</a> <code class="text-neutral-500">{{.Suite}}</code></td>
<td class="whitespace-nowrap"><code title="{{.Live}}">{{when .Live}}</code></td>
<td class="whitespace-nowrap">{{if and .Live (eq .Publisher .Live)}}<span class="text-emerald-700">✓ same</span>{{else}}<code title="{{.Publisher}}">{{when .Publisher}}</code>{{end}}</td>
<td class="min-w-48 {{if eq .Status "behind"}}text-red-700{{else if eq .Status "held"}}text-amber-700{{end}}">{{if .Hold}}held until {{.Hold.Until}} because {{.Hold.Reason}}{{else}}{{.Status}}{{end}}{{if .Error}}<br><span class="text-red-700">last run failed: {{.Error}}</span>{{end}}</td>
<td class="whitespace-nowrap"><code>{{.Package}}</code><br><code>{{.Version}}</code></td>
</tr>
{{end}}</tbody>
</table>
</div>
</body>
</html>
`))

// when shows a snapshot, such as 20261210T205629Z, or a run time as 2026-12-10 20:56.
func when(s string) string {
	for _, layout := range []string{"20060102T150405Z", time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().Format("2006-01-02 15:04")
		}
	}
	return s
}

// domain is the URL's host, the publisher's name on the page.
func domain(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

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
