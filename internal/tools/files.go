package tools

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// Answers too large or not text enough for a tool result are saved under <state dir>/files and
// returned as a path, size and hash. Nothing cleans that folder up; it is the operator's.

// filesDir returns <state dir>/files, creating it (0700).
func (d *Deps) filesDir() (string, error) {
	if d.Cfg.StateDir == "" {
		return "", errors.New("no state directory to save files in (set INCUS_MCP_STATE_DIR)")
	}
	dir := filepath.Join(d.Cfg.StateDir, "files")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("files dir %s: %w", dir, err)
	}
	return dir, nil
}

// newFile creates a fresh file in dir named <UTC time>-<random>-<hint>.
func newFile(dir, hint string) (*os.File, error) {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	name := time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b) + "-" + safeName(hint)
	return os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // G304: name is built here from a sanitized hint
}

// safeName keeps letters, digits, dot, dash and underscore of a name, at most 60 of them.
func safeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= 60 {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.TrimLeft(b.String(), ".")
	if out == "" {
		return "data"
	}
	return out
}

// saved is what a tool returns for a file it saved.
type saved struct {
	Path   string `json:"saved_to"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// saveStream copies r into a new file under the files dir.
func (d *Deps) saveStream(r io.Reader, hint string) (saved, error) {
	dir, err := d.filesDir()
	if err != nil {
		return saved{}, err
	}
	f, err := newFile(dir, hint)
	if err != nil {
		return saved{}, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return saved{}, err
	}
	return saved{Path: f.Name(), Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// looksText reports whether b reads as UTF-8 text: valid (a rune cut at the end is fine) and no
// NUL bytes.
func looksText(b []byte) bool {
	if strings.IndexByte(string(b), 0) >= 0 {
		return false
	}
	for i := 0; i < 4 && len(b) > 0 && !utf8.Valid(b); i++ {
		b = b[:len(b)-1]
	}
	return utf8.Valid(b)
}

// page cuts b[offset:offset+limit] at rune boundaries and says where the next page starts
// (-1 at the end).
func page(b []byte, offset, limit int) (string, int) {
	end := min(offset+limit, len(b))
	for end < len(b) && end > offset && !utf8.RuneStart(b[end]) {
		end--
	}
	for offset < end && !utf8.RuneStart(b[offset]) {
		offset++
	}
	next := end
	if end >= len(b) {
		next = -1
	}
	return string(b[offset:end]), next
}

// hashFile returns the size and SHA-256 of a file.
func hashFile(path string) (int64, string, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the path the plan names; the plan shows it and the apply re-checks its hash
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	return hashReader(f)
}

func hashReader(r io.Reader) (int64, string, error) {
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}
