// Package config reads the sources and holds files.
package config

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/eeploi/mirror/internal/apt"
)

// Source is one line of the sources file.
type Source struct {
	Name       string
	URL        string // ends in a slash
	Suite      string
	Components []string
	CPUs       []string
	Package    string // its version is shown on the page
	Keyring    []byte // the pinned key, dearmored for gpgv
}

// Hold is one line of the holds file: it keeps a source on one snapshot.
type Hold struct {
	Snapshot string
	Until    string // YYYY-MM-DD
	Reason   string
}

var (
	nameRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	snapshotRE = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z$`)
)

// lines returns a file's lines without comments and blank lines, each split into fields.
func lines(path string) ([][]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out [][]string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")
		if f := strings.Fields(line); len(f) > 0 {
			out = append(out, f)
		}
	}
	return out, sc.Err()
}

// ReadSources reads the sources file and each source's key; key paths are relative to the file.
func ReadSources(path string) ([]Source, error) {
	rows, err := lines(path)
	if err != nil {
		return nil, err
	}
	var out []Source
	seen := map[string]bool{}
	for _, f := range rows {
		if len(f) != 7 {
			return nil, fmt.Errorf("%s: want 7 fields, got %q", path, strings.Join(f, " "))
		}
		s := Source{Name: f[0], URL: strings.TrimSuffix(f[1], "/") + "/", Suite: f[2],
			Components: strings.Split(f[3], ","), CPUs: strings.Split(f[4], ","), Package: f[6]}
		// eeloo/ holds our own builds, published by their own repos: a copy never writes there.
		if !nameRE.MatchString(s.Name) || s.Name == "snapshots" || s.Name == "eeloo" || seen[s.Name] {
			return nil, fmt.Errorf("%s: bad or repeated source name %q", path, s.Name)
		}
		seen[s.Name] = true
		if !strings.HasPrefix(s.URL, "https://") {
			return nil, fmt.Errorf("%s: %s: the URL must be https", path, s.Name)
		}
		var err error
		if s.Keyring, err = ReadKey(filepath.Join(filepath.Dir(path), f[5])); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no sources", path)
	}
	return out, nil
}

// ReadKey reads an armored key file and dearmors it for gpgv.
func ReadKey(path string) ([]byte, error) {
	armored, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	keyring, err := apt.Dearmor(armored)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return keyring, nil
}

// ReadHolds reads the holds file. A missing file holds nothing.
func ReadHolds(path string, sources []Source) (map[string]Hold, error) {
	rows, err := lines(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Hold{}, nil
	}
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, s := range sources {
		known[s.Name] = true
	}
	out := map[string]Hold{}
	for _, f := range rows {
		if len(f) < 4 {
			return nil, fmt.Errorf("%s: want source, snapshot, end date and reason: %q", path, strings.Join(f, " "))
		}
		h := Hold{Snapshot: f[1], Until: f[2], Reason: strings.Join(f[3:], " ")}
		if !known[f[0]] {
			return nil, fmt.Errorf("%s: unknown source %q", path, f[0])
		}
		if _, dup := out[f[0]]; dup {
			return nil, fmt.Errorf("%s: %s is held twice", path, f[0])
		}
		if !snapshotRE.MatchString(h.Snapshot) {
			return nil, fmt.Errorf("%s: %s: bad snapshot %q", path, f[0], h.Snapshot)
		}
		if _, err := time.Parse(time.DateOnly, h.Until); err != nil {
			return nil, fmt.Errorf("%s: %s: bad end date %q", path, f[0], h.Until)
		}
		out[f[0]] = h
	}
	return out, nil
}
