// Package builds looks up our own builds: our version next to upstream's and Ubuntu's. It only reads.
package builds

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/eeploi/mirror/internal/apt"
	"github.com/eeploi/mirror/internal/config"
	"github.com/eeploi/mirror/internal/sync"
)

// Build is one of our own builds. Its own repo builds, signs and publishes it under eeloo/.
type Build struct {
	Source    config.Source // our apt source; Keyring is filled in from Key
	Key       string        // the key file, relative to the repo's root
	Repo      string        // where it is built
	Upstream  string        // upstream's release listing
	Launchpad string        // Launchpad's API call for Ubuntu's published versions
}

// ImageMagick is our own ImageMagick build for Ubuntu 26.04.
var ImageMagick = Build{
	Source: config.Source{Name: "imagemagick", URL: "https://mirror.eeloo.org/eeloo/ubuntu/", Suite: "resolute",
		Components: []string{"main"}, CPUs: []string{"amd64", "arm64"}, Package: "libmagickcore-7.q16-10"},
	Key:      "keys/eeloo-archive.asc",
	Repo:     "https://github.com/eeploi/imagick",
	Upstream: "https://download.imagemagick.org/archive/",
	Launchpad: "https://api.launchpad.net/1.0/ubuntu/+archive/primary?ws.op=getPublishedSources" +
		"&source_name=imagemagick&exact_match=true&status=Published" +
		"&distro_series=https%3A%2F%2Fapi.launchpad.net%2F1.0%2Fubuntu%2Fresolute",
}

// Result is what one run found. An empty Upstream or Ubuntu is a lookup that failed.
type Result struct {
	Ours     string // the package version in our source
	Upstream string // upstream's newest signed release, such as 7.1.2-39
	Ubuntu   string // Ubuntu's newest package version
	Err      error  // our source failed: this fails the run
}

// lookupTime bounds each lookup at upstream or Launchpad, tries included. Launchpad's API can take
// 30 seconds to answer.
const lookupTime = 2 * time.Minute

// Check looks up a build. Only our own source can fail it; upstream and Launchpad are only logged.
func Check(ctx context.Context, s *sync.Syncer, b Build) Result {
	var r Result
	r.Ours, r.Err = s.Version(ctx, b.Source)
	look := func(what, u string, parse func([]byte) (string, error)) string {
		ctx, cancel := context.WithTimeout(ctx, lookupTime)
		defer cancel()
		data, err := s.Fetch(ctx, u, 4<<20)
		v := ""
		if err == nil {
			v, err = parse(data)
		}
		if err != nil {
			s.Logf("%s: %s unknown: %v", b.Source.Name, what, err)
		}
		return v
	}
	r.Upstream = look("upstream", b.Upstream, newestUpstream)
	r.Ubuntu = look("Ubuntu", b.Launchpad, newestUbuntu)
	s.Logf("%s: ours %s, upstream %s, Ubuntu %s", b.Source.Name, shown(r.Ours), shown(r.Upstream), shown(r.Ubuntu))
	return r
}

// shown is a version, or "unknown" when there is none.
func shown(v string) string {
	if v == "" {
		return "unknown"
	}
	return v
}

var (
	upstreamRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$`)
	releaseRE  = regexp.MustCompile(`href="ImageMagick-(7\.[0-9]+\.[0-9]+-[0-9]+)\.tar\.xz(\.asc)?"`)
)

// newestUpstream is the newest ImageMagick 7 release in the listing with both its tarball and
// its signature.
func newestUpstream(listing []byte) (string, error) {
	tarball, signed := map[string]bool{}, map[string]bool{}
	for _, m := range releaseRE.FindAllSubmatch(listing, -1) {
		if len(m[2]) == 0 {
			tarball[string(m[1])] = true
		} else {
			signed[string(m[1])] = true
		}
	}
	best := ""
	for v := range signed {
		if tarball[v] && (best == "" || apt.CompareVersions(dotted(v), dotted(best)) > 0) {
			best = v
		}
	}
	if best == "" {
		return "", errors.New("no signed release found")
	}
	return best, nil
}

// newestUbuntu is the newest version Launchpad lists in the release, updates or security pocket.
func newestUbuntu(data []byte) (string, error) {
	var page struct {
		Entries []struct {
			Version string `json:"source_package_version"`
			Pocket  string `json:"pocket"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(data, &page); err != nil {
		return "", fmt.Errorf("Launchpad: %w", err)
	}
	best := ""
	for _, e := range page.Entries {
		switch e.Pocket {
		case "Release", "Updates", "Security":
			if best == "" || apt.CompareVersions(e.Version, best) > 0 {
				best = e.Version
			}
		}
	}
	if best == "" {
		return "", errors.New("Launchpad lists no published version")
	}
	return best, nil
}

// Short is a package version as ImageMagick writes it: 8:7.1.2.39-0eeloo1 becomes 7.1.2-39. An
// upstream version stays as it is.
func Short(v string) string {
	if upstreamRE.MatchString(v) {
		return v
	}
	if _, rest, ok := strings.Cut(v, ":"); ok {
		v = rest
	}
	if i := strings.LastIndexByte(v, '-'); i >= 0 {
		v = v[:i]
	}
	if i := strings.IndexAny(v, "+~"); i >= 0 {
		v = v[:i]
	}
	if strings.Count(v, ".") == 3 {
		i := strings.LastIndexByte(v, '.')
		v = v[:i] + "-" + v[i+1:]
	}
	return v
}

// dotted is ImageMagick's version with dots only, so dpkg's order applies: 7.1.2-39 is 7.1.2.39.
func dotted(v string) string { return strings.ReplaceAll(Short(v), "-", ".") }

// Status is current when ours is upstream's newest, behind when it is older, and unknown when
// either is missing.
func Status(ours, upstream string) string {
	switch {
	case ours == "" || upstream == "":
		return "unknown"
	case apt.CompareVersions(dotted(ours), dotted(upstream)) >= 0:
		return "current"
	}
	return "behind"
}
