package audit_test

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/androsmeda/incus-mcp/internal/audit"
)

func readLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("line %q is not JSON: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWriteAppendsOneLinePerEntry(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state", "nested")
	log, err := audit.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if log.Path() != filepath.Join(dir, "audit.jsonl") {
		t.Fatalf("path: %s", log.Path())
	}
	if err := log.Write("plan", map[string]any{"plan_id": "p-1", "expect": "0 create, 1 change, 0 delete, 0 exec"}); err != nil {
		t.Fatal(err)
	}
	if err := log.Write("apply", map[string]any{"plan_id": "p-1", "step": 1}); err != nil {
		t.Fatal(err)
	}

	lines := readLines(t, log.Path())
	if len(lines) != 2 || lines[0]["event"] != "plan" || lines[1]["event"] != "apply" || lines[1]["step"] != 1.0 {
		t.Fatalf("entries: %v", lines)
	}
	ts, err := time.Parse(time.RFC3339Nano, lines[0]["time"].(string))
	if err != nil || ts.Location() != time.UTC {
		t.Fatalf("time %v is not RFC 3339 UTC: %v", lines[0]["time"], err)
	}

	// A second Open on the same directory appends instead of starting over.
	again, err := audit.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := again.Write("apply", map[string]any{"step": 2}); err != nil {
		t.Fatal(err)
	}
	if n := len(readLines(t, log.Path())); n != 3 {
		t.Fatalf("%d entries after reopening, want 3", n)
	}
}

func TestPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes")
	}
	dir := filepath.Join(t.TempDir(), "state")
	log, err := audit.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Write("plan", nil); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{dir: 0o700, log.Path(): 0o600} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.Mode().Perm(); got&^want != 0 {
			t.Errorf("%s has mode %o, want at most %o", path, got, want)
		}
	}
}

func TestWriteFailureIsReturned(t *testing.T) {
	dir := t.TempDir()
	log, err := audit.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// A directory where the file should be makes the open fail on every platform.
	if err := os.Mkdir(log.Path(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := log.Write("apply", map[string]any{"step": 1}); err == nil {
		t.Fatal("a write that could not reach the log returned no error")
	}
}

func TestUnencodableFieldIsAnError(t *testing.T) {
	log, err := audit.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Write("apply", map[string]any{"bad": make(chan int)}); err == nil {
		t.Fatal("an entry that cannot be encoded was accepted")
	}
	if _, err := os.Stat(log.Path()); !os.IsNotExist(err) {
		t.Fatal("a failed entry left a file behind")
	}
}

func TestConcurrentWritesStayWholeLines(t *testing.T) {
	log, err := audit.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const n = 50
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := log.Write("apply", map[string]any{"step": i, "pad": string(make([]byte, 2048))}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := len(readLines(t, log.Path())); got != n {
		t.Fatalf("%d whole lines, want %d", got, n)
	}
}
