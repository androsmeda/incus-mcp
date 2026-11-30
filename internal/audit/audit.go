// Package audit appends one JSON line per plan and per applied step to audit.jsonl in the state
// directory. Callers pass values that are already masked.
package audit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Log is an append-only JSON-lines file.
type Log struct {
	mu   sync.Mutex
	path string
}

// Open creates the state directory (0700) if needed.
func Open(dir string) (*Log, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("state dir %s: %w", dir, err)
	}
	return &Log{path: filepath.Join(dir, "audit.jsonl")}, nil
}

// Path is where the log lives.
func (l *Log) Path() string { return l.path }

// Write appends one entry with a UTC timestamp. An audit failure is returned, so an apply can
// refuse to go on without its record.
func (l *Log) Write(event string, fields map[string]any) error {
	entry := map[string]any{"time": time.Now().UTC().Format(time.RFC3339Nano), "event": event}
	for k, v := range fields {
		entry[k] = v
	}
	b, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("audit log: %w", err)
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("audit log: %w", err)
	}
	return nil
}
