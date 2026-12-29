package main

import (
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
)

// Package is one package an index lists: its file in the pool and how to check it.
type Package struct {
	Name     string
	Version  string
	Filename string
	Size     int64
	SHA256   string
	MD5      string
}

// cleanPath allows a relative path with no "." or ".." parts, so a file never lands outside its
// source.
func cleanPath(p string) bool {
	return p != "" && p[0] != '/' && path.Clean(p) == p && p != ".." && !strings.HasPrefix(p, "../") &&
		!strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == '\\' || r == 0x7f })
}

// variants are the compressions an index can come in. The program reads the first three.
var variants = []string{"", ".gz", ".bz2", ".xz", ".zst", ".lz4", ".lzma"}

// indexGroup is an index file's path without its compression suffix.
func indexGroup(p string) string {
	for _, v := range variants[1:] {
		if strings.HasSuffix(p, v) {
			return strings.TrimSuffix(p, v)
		}
	}
	return p
}

// readIndex returns a Packages index, uncompressed, from the variants fetched.
func readIndex(files map[string][]byte, group string) ([]byte, bool, error) {
	if data, ok := files[group]; ok {
		return data, true, nil
	}
	if data, ok := files[group+".gz"]; ok {
		r, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, true, fmt.Errorf("%s.gz: %w", group, err)
		}
		out, err := io.ReadAll(r)
		return out, true, err
	}
	if data, ok := files[group+".bz2"]; ok {
		out, err := io.ReadAll(bzip2.NewReader(bytes.NewReader(data)))
		return out, true, err
	}
	for _, v := range variants[3:] {
		if _, ok := files[group+v]; ok {
			return nil, true, fmt.Errorf("%s: only %s, which this program can't read", group, v)
		}
	}
	return nil, false, nil
}

// parsePackages reads the packages of one Packages index.
func parsePackages(data []byte) ([]Package, error) {
	var out []Package
	var p Package
	flush := func() error {
		if p == (Package{}) {
			return nil
		}
		if p.Filename == "" || p.SHA256 == "" || p.Size <= 0 || !cleanPath(p.Filename) || strings.HasPrefix(p.Filename, "dists/") {
			return fmt.Errorf("Packages: %s %s: missing or bad Filename, Size or SHA256", p.Name, p.Version)
		}
		out = append(out, p)
		p = Package{}
		return nil
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, 64<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if err := flush(); err != nil {
				return nil, err
			}
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			continue
		}
		name, value, _ := strings.Cut(line, ":")
		value = strings.TrimSpace(value)
		switch name {
		case "Package":
			p.Name = value
		case "Version":
			p.Version = value
		case "Filename":
			p.Filename = value
		case "Size":
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("Packages: %s: bad Size %q", p.Name, value)
			}
			p.Size = n
		case "SHA256":
			p.SHA256 = strings.ToLower(value)
		case "MD5sum":
			p.MD5 = strings.ToLower(value)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return out, nil
}

// compareVersions compares two Debian versions as dpkg does: <0, 0 or >0.
func compareVersions(a, b string) int {
	ea, ua, ra := splitVersion(a)
	eb, ub, rb := splitVersion(b)
	if ea != eb {
		if ea < eb {
			return -1
		}
		return 1
	}
	if c := compareParts(ua, ub); c != 0 {
		return c
	}
	return compareParts(ra, rb)
}

func splitVersion(v string) (epoch int, upstream, revision string) {
	if e, rest, ok := strings.Cut(v, ":"); ok {
		epoch, _ = strconv.Atoi(e)
		v = rest
	}
	if i := strings.LastIndexByte(v, '-'); i >= 0 {
		return epoch, v[:i], v[i+1:]
	}
	return epoch, v, ""
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// order is dpkg's sort order for a character: "~" first, then the end, letters, and the rest.
func order(s string, i int) int {
	if i >= len(s) {
		return 0
	}
	c := s[i]
	switch {
	case isDigit(c):
		return 0
	case c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z':
		return int(c)
	case c == '~':
		return -1
	}
	return int(c) + 256
}

// compareParts is dpkg's verrevcmp.
func compareParts(a, b string) int {
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		for (i < len(a) && !isDigit(a[i])) || (j < len(b) && !isDigit(b[j])) {
			if ac, bc := order(a, i), order(b, j); ac != bc {
				return ac - bc
			}
			i++
			j++
		}
		for i < len(a) && a[i] == '0' {
			i++
		}
		for j < len(b) && b[j] == '0' {
			j++
		}
		first := 0
		for i < len(a) && isDigit(a[i]) && j < len(b) && isDigit(b[j]) {
			if first == 0 {
				first = int(a[i]) - int(b[j])
			}
			i++
			j++
		}
		if i < len(a) && isDigit(a[i]) {
			return 1
		}
		if j < len(b) && isDigit(b[j]) {
			return -1
		}
		if first != 0 {
			return first
		}
	}
	return 0
}
