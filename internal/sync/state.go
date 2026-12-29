package sync

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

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

// ReadState reads a source's state file. A missing file is an empty state.
func ReadState(dir, name string) (State, error) {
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

// WriteState writes the state file only when it changed.
func WriteState(dir, name string, old, st State) error {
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
