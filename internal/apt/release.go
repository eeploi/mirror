// Package apt reads InRelease, Release and Packages files, and checks an InRelease signature.
package apt

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Release is the signed part of an InRelease.
type Release struct {
	Date     string
	Suite    string
	Codename string
	Files    []IndexFile
}

// IndexFile is one line of a Release's SHA256 field.
type IndexFile struct {
	Path   string
	Size   int64
	SHA256 string
}

// Snapshot is the snapshot name for a Release: its Date in UTC, such as 20261229T170000Z.
func (r *Release) Snapshot() (string, error) {
	for _, layout := range []string{time.RFC1123, time.RFC1123Z, "Mon, _2 Jan 2006 15:04:05 MST", "Mon, _2 Jan 2006 15:04:05 -0700"} {
		if t, err := time.Parse(layout, r.Date); err == nil {
			return t.UTC().Format("20060102T150405Z"), nil
		}
	}
	return "", fmt.Errorf("InRelease has no Date I can read: %q", r.Date)
}

// checkClearsigned allows one clearsigned message and nothing around it, as apt does. Lines may
// end in CRLF, as nginx.org's do.
func checkClearsigned(raw []byte) error {
	raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	const begin, sig, end = "-----BEGIN PGP SIGNED MESSAGE-----\n", "\n-----BEGIN PGP SIGNATURE-----\n", "\n-----END PGP SIGNATURE-----"
	i := bytes.Index(raw, []byte(end))
	if !bytes.HasPrefix(raw, []byte(begin)) || bytes.Count(raw, []byte("-----BEGIN PGP ")) != 2 ||
		bytes.Count(raw, []byte(sig)) != 1 || i < 0 || len(bytes.TrimSpace(raw[i+len(end):])) != 0 {
		return errors.New("InRelease is not one clearsigned message")
	}
	return nil
}

// Verify checks an InRelease with gpgv and the pinned key, and returns the text gpgv verified.
// gpgv runs with an absolute path, its own empty home and only LC_ALL in its environment.
func Verify(ctx context.Context, gpgv string, keyring, raw []byte) ([]byte, error) {
	if err := checkClearsigned(raw); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "mirror-gpgv-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	key, in := filepath.Join(dir, "key.gpg"), filepath.Join(dir, "InRelease")
	if err := os.WriteFile(key, keyring, 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(in, raw, 0o600); err != nil {
		return nil, err
	}
	statusR, statusW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer statusR.Close()
	cmd := exec.CommandContext(ctx, gpgv, "--homedir", dir, "--keyring", key, "--status-fd", "3", "--output", "-", in)
	cmd.Env = []string{"LC_ALL=C"}
	cmd.ExtraFiles = []*os.File{statusW}
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err = cmd.Start()
	statusW.Close()
	if err != nil {
		return nil, err
	}
	status, _ := io.ReadAll(statusR)
	if err := cmd.Wait(); err != nil && !errors.As(err, new(*exec.ExitError)) {
		return nil, err
	}
	if err := goodSignature(status); err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out.Bytes(), nil
}

// goodSignature reads gpgv's status lines as apt does: at least one valid signature with a strong
// hash, and no bad, expired or revoked one.
func goodSignature(status []byte) error {
	valid := false
	sc := bufio.NewScanner(bytes.NewReader(status))
	for sc.Scan() {
		f := strings.Fields(strings.TrimPrefix(sc.Text(), "[GNUPG:] "))
		if len(f) == 0 {
			continue
		}
		switch f[0] {
		case "BADSIG", "EXPSIG", "EXPKEYSIG", "REVKEYSIG":
			return fmt.Errorf("InRelease signature: %s", f[0])
		case "VALIDSIG":
			// VALIDSIG fpr date timestamp expires version reserved pubkey-algo hash-algo ...
			if len(f) < 9 {
				return errors.New("InRelease signature: short VALIDSIG")
			}
			switch f[8] {
			case "1", "2", "3": // MD5, SHA-1, RIPEMD-160
				return fmt.Errorf("InRelease signature: weak hash algorithm %s", f[8])
			}
			valid = true
		}
	}
	if !valid {
		return errors.New("InRelease has no valid signature from the pinned key")
	}
	return nil
}

// Dearmor turns an ASCII-armored key file into the binary keyring gpgv reads, checking each
// block's CRC.
func Dearmor(armored []byte) ([]byte, error) {
	var out []byte
	sc := bufio.NewScanner(bytes.NewReader(armored))
	blocks := 0
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) != "-----BEGIN PGP PUBLIC KEY BLOCK-----" {
			continue
		}
		for sc.Scan() && strings.TrimSpace(sc.Text()) != "" { // armor headers
		}
		var b64, crc string
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if strings.HasPrefix(line, "-----END PGP PUBLIC KEY BLOCK-----") {
				break
			}
			if strings.HasPrefix(line, "=") {
				crc = line[1:]
				continue
			}
			b64 += line
		}
		data, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, fmt.Errorf("key: %w", err)
		}
		if crc != "" {
			want, err := base64.StdEncoding.DecodeString(crc)
			if err != nil || len(want) != 3 || crc24(data) != uint32(want[0])<<16|uint32(want[1])<<8|uint32(want[2]) {
				return nil, errors.New("key: bad armor checksum")
			}
		}
		out = append(out, data...)
		blocks++
	}
	if blocks == 0 {
		return nil, errors.New("key: no public key block")
	}
	return out, sc.Err()
}

// crc24 is OpenPGP's armor checksum (RFC 4880, 6.1).
func crc24(data []byte) uint32 {
	crc := uint32(0xB704CE)
	for _, b := range data {
		crc ^= uint32(b) << 16
		for i := 0; i < 8; i++ {
			crc <<= 1
			if crc&0x1000000 != 0 {
				crc ^= 0x1864CFB
			}
		}
	}
	return crc & 0xFFFFFF
}

// ParseRelease reads the fields the sync needs from a Release text.
func ParseRelease(text []byte) (*Release, error) {
	r := &Release{}
	field := ""
	sc := bufio.NewScanner(bytes.NewReader(text))
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if field != "SHA256" {
				continue
			}
			f := strings.Fields(line)
			if len(f) != 3 {
				return nil, fmt.Errorf("InRelease: bad SHA256 line %q", line)
			}
			size, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil || len(f[0]) != 64 || !cleanPath(f[2]) {
				return nil, fmt.Errorf("InRelease: bad SHA256 line %q", line)
			}
			r.Files = append(r.Files, IndexFile{Path: f[2], Size: size, SHA256: strings.ToLower(f[0])})
			continue
		}
		name, value, _ := strings.Cut(line, ":")
		field, value = name, strings.TrimSpace(value)
		switch name {
		case "Date":
			r.Date = value
		case "Suite":
			r.Suite = value
		case "Codename":
			r.Codename = value
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(r.Files) == 0 {
		return nil, errors.New("InRelease lists no SHA256 files")
	}
	return r, nil
}
