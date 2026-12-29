package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Source is one line of the sources file.
type Source struct {
	Name       string
	URL        string // ends in a slash
	Suite      string
	Components []string
	CPUs       []string
	Package    string // its version is shown on the page
	keyring    []byte // the pinned key, dearmored for gpgv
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

// readSources reads the sources file and each source's key; key paths are relative to the file.
func readSources(path string) ([]Source, error) {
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
		if !nameRE.MatchString(s.Name) || s.Name == "snapshots" || seen[s.Name] {
			return nil, fmt.Errorf("%s: bad or repeated source name %q", path, s.Name)
		}
		seen[s.Name] = true
		if !strings.HasPrefix(s.URL, "https://") {
			return nil, fmt.Errorf("%s: %s: the URL must be https", path, s.Name)
		}
		armored, err := os.ReadFile(filepath.Join(filepath.Dir(path), f[5]))
		if err != nil {
			return nil, err
		}
		if s.keyring, err = dearmor(armored); err != nil {
			return nil, fmt.Errorf("%s: %w", f[5], err)
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no sources", path)
	}
	return out, nil
}

// readHolds reads the holds file. A missing file holds nothing.
func readHolds(path string, sources []Source) (map[string]Hold, error) {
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

// State is what the sync knows of a source. It changes only when the source does, so a run with
// no change commits nothing.
type State struct {
	Date   string `json:"date,omitempty"`   // the publisher's InRelease Date
	SHA256 string `json:"sha256,omitempty"` // of that InRelease
	Newest Snap   `json:"newest"`
	Live   Snap   `json:"live"`
}

// Snap is a snapshot and its main package's version.
type Snap struct {
	Snapshot string `json:"snapshot,omitempty"`
	Version  string `json:"version,omitempty"`
}

func readState(dir, name string) (State, error) {
	var st State
	data, err := os.ReadFile(filepath.Join(dir, name+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal(data, &st)
}

// writeState writes the state file only when it changed.
func writeState(dir, name string, old, st State) error {
	if old == st {
		return nil
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name+".json"), append(data, '\n'), 0o644)
}
