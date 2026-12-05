package tools_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/androsmeda/incus-mcp/internal/config"
	"github.com/androsmeda/incus-mcp/internal/fake"
)

// stateSession is a read session with a state directory, for answers saved to files.
func stateSession(t *testing.T, f *fake.Incus) (*mcp.ClientSession, string) {
	t.Helper()
	dir := t.TempDir()
	return session(t, f, &config.Config{Project: "default", Tools: config.ToolsRead, StateDir: dir}), dir
}

func checkSaved(t *testing.T, dir string, file any, want []byte) {
	t.Helper()
	sv := file.(map[string]any)
	p := sv["saved_to"].(string)
	if filepath.Dir(p) != filepath.Join(dir, "files") {
		t.Fatalf("saved outside the files dir: %s", p)
	}
	b, err := os.ReadFile(p)
	if err != nil || string(b) != string(want) || sv["size"].(float64) != float64(len(want)) {
		t.Fatalf("saved file: %v, %d bytes, %v", err, len(b), sv)
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != sv["sha256"] {
		t.Fatalf("hash: %v", sv)
	}
}

func TestRawGetPagesLargeJSON(t *testing.T) {
	f := fake.New(t)
	cs := session(t, f, nil)
	acls := []any{}
	for i := range 3000 {
		acls = append(acls, map[string]any{"name": "acl" + strings.Repeat("x", 100), "n": i, "config": map[string]any{"user.api_key": "k3y"}})
	}
	f.Extra["/1.0/network-acls"] = acls

	var joined strings.Builder
	offset := 0
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("too many pages")
		}
		out := call(t, cs, "incus_get", map[string]any{"path": "/1.0/network-acls?recursion=1", "offset": offset}, false)
		if out["metadata"] != nil {
			t.Fatalf("a large answer must come in pages: %v", out["total_bytes"])
		}
		joined.WriteString(out["metadata_page"].(string))
		next, ok := out["next_offset"].(float64)
		if !ok {
			break
		}
		offset = int(next)
	}
	var got []map[string]any
	if err := json.Unmarshal([]byte(joined.String()), &got); err != nil || len(got) != 3000 {
		t.Fatalf("pages do not join into the answer: %v, %d", err, len(got))
	}
	if got[5]["config"].(map[string]any)["user.api_key"] != "<hidden>" {
		t.Fatalf("masking in pages: %v", got[5])
	}
	if e := call(t, cs, "incus_get", map[string]any{"path": "/1.0/network-acls", "offset": 1 << 30}, true)["error"].(string); !strings.Contains(e, "past the end") {
		t.Fatalf("offset past the end: %s", e)
	}

	// save=true writes the masked JSON to a file instead.
	cs2, dir := stateSession(t, f)
	out := call(t, cs2, "incus_get", map[string]any{"path": "/1.0/network-acls", "save": true}, false)
	sv := out["file"].(map[string]any)
	b, _ := os.ReadFile(sv["saved_to"].(string))
	if strings.Contains(string(b), "k3y") || !strings.Contains(string(b), "<hidden>") {
		t.Fatal("saved JSON is not masked")
	}
	checkSaved(t, dir, sv, b)
}

func TestRawGetUnknownRoute(t *testing.T) {
	f := fake.New(t)
	cs := session(t, f, nil)
	f.Extra["/1.0/brand-new"] = map[string]any{"a": 1, "password": "pw"}

	if e := call(t, cs, "incus_get", map[string]any{"path": "/1.0/brand-new"}, true)["error"].(string); !strings.Contains(e, "no route") || !strings.Contains(e, "acknowledge_unknown_route") {
		t.Fatalf("unknown route without acknowledging: %s", e)
	}
	out := call(t, cs, "incus_get", map[string]any{"path": "/1.0/brand-new", "acknowledge_unknown_route": true}, false)
	meta := out["metadata"].(map[string]any)
	if meta["a"].(float64) != 1 || meta["password"] != "<hidden>" || !strings.Contains(out["warning"].(string), "not in the REST spec") {
		t.Fatalf("acknowledged unknown route: %v", out)
	}
	// Acknowledging does not let a bad path through.
	if e := call(t, cs, "incus_get", map[string]any{"path": "/1.0/../brand-new", "acknowledge_unknown_route": true}, true)["error"].(string); !strings.Contains(e, "relative") {
		t.Fatalf("bad path with acknowledge: %s", e)
	}
}

func TestRawGetNonJSON(t *testing.T) {
	f := fake.New(t)
	cs, dir := stateSession(t, f)

	// Small text comes back inline and leaves no file.
	out := call(t, cs, "incus_get", map[string]any{"path": "/1.0/metrics"}, false)
	if !strings.Contains(out["text"].(string), "incus_cpu_seconds_total") || out["file"] != nil || !strings.HasPrefix(out["content_type"].(string), "text/plain") {
		t.Fatalf("metrics: %v", out)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "files")); len(entries) != 0 {
		t.Fatalf("an inline answer left %d files", len(entries))
	}

	// File pull: content plus the ownership headers.
	f.Files["web:/etc/hosts"] = &fake.File{Content: []byte("127.0.0.1 localhost\n"), UID: "0", GID: "0", Mode: "0644", Type: "file"}
	out = call(t, cs, "incus_get", map[string]any{"path": "/1.0/instances/web/files?path=/etc/hosts"}, false)
	if out["text"] != "127.0.0.1 localhost\n" || out["headers"].(map[string]any)["X-Incus-Mode"] != "0644" {
		t.Fatalf("file pull: %v", out)
	}

	// Binary content is saved, never inlined.
	bin := []byte{0x7f, 'E', 'L', 'F', 0, 1, 2, 0xff}
	f.Files["web:/bin/tool"] = &fake.File{Content: bin, Type: "file"}
	out = call(t, cs, "incus_get", map[string]any{"path": "/1.0/instances/web/files?path=/bin/tool"}, false)
	if out["text"] != nil {
		t.Fatalf("binary inlined: %v", out)
	}
	checkSaved(t, dir, out["file"], bin)
	if !strings.HasSuffix(out["file"].(map[string]any)["saved_to"].(string), "-tool") {
		t.Fatalf("file name: %v", out["file"])
	}

	// Long text is saved and comes in pages.
	long := strings.Repeat("line of log text\n", 20000) // 340 000 bytes
	f.Files["web:/var/log/big.log"] = &fake.File{Content: []byte(long), Type: "file"}
	out = call(t, cs, "incus_get", map[string]any{"path": "/1.0/instances/web/files?path=/var/log/big.log"}, false)
	checkSaved(t, dir, out["file"], []byte(long))
	first := out["text"].(string)
	next := int(out["next_offset"].(float64))
	if len(first) != 256<<10 || next != 256<<10 {
		t.Fatalf("first page: %d bytes, next %d", len(first), next)
	}
	out = call(t, cs, "incus_get", map[string]any{"path": "/1.0/instances/web/files?path=/var/log/big.log", "offset": next}, false)
	if first+out["text"].(string) != long || out["next_offset"] != nil {
		t.Fatalf("second page: %d bytes, next %v", len(out["text"].(string)), out["next_offset"])
	}

	// An error from Incus keeps its message.
	if e := call(t, cs, "incus_get", map[string]any{"path": "/1.0/instances/web/files?path=/nope"}, true)["error"].(string); !strings.Contains(e, "No such file") {
		t.Fatalf("missing file: %s", e)
	}

	// Without a state directory, small text still works.
	plain := session(t, f, nil)
	if out := call(t, plain, "incus_get", map[string]any{"path": "/1.0/metrics"}, false); out["text"] == nil {
		t.Fatalf("metrics without a state dir: %v", out)
	}
}

func TestConsoleLog(t *testing.T) {
	f := fake.New(t)
	cs := session(t, f, nil)
	f.Console["web"] = "boot\n" + strings.Repeat("c", 50) + "login:"
	out := call(t, cs, "incus_instance_log", map[string]any{"name": "web", "console": true, "max_bytes": 10}, false)
	if out["text"] != "cccclogin:" {
		t.Fatalf("console tail: %q", out["text"])
	}
	if out["truncated"] != true || out["size_bytes"].(float64) != float64(len(f.Console["web"])) {
		t.Fatalf("console: %v", out)
	}
}

func TestEvents(t *testing.T) {
	f := fake.New(t)
	cs := session(t, f, nil)
	f.Events = []map[string]any{
		{"type": "lifecycle", "metadata": map[string]any{"action": "instance-started", "source": "/1.0/instances/web"}},
		{"type": "logging", "metadata": map[string]any{"message": "hello", "context": map[string]any{"token": "abc"}}},
		{"type": "lifecycle", "metadata": map[string]any{"action": "profile-updated", "context": map[string]any{"password": "pw"}}},
	}
	out := call(t, cs, "incus_events", map[string]any{"types": []any{"lifecycle"}, "seconds": 1}, false)
	evs := out["events"].([]any)
	if len(evs) != 2 || out["stopped_at_max"] != false {
		t.Fatalf("lifecycle events: %v", out)
	}
	if evs[1].(map[string]any)["metadata"].(map[string]any)["context"].(map[string]any)["password"] != "<hidden>" {
		t.Fatalf("event masking: %v", evs[1])
	}
	if !strings.Contains(f.Requests[len(f.Requests)-1], "project=default") {
		t.Fatalf("project not sent: %s", f.Requests[len(f.Requests)-1])
	}

	out = call(t, cs, "incus_events", map[string]any{"max_events": 1, "seconds": 30}, false)
	if out["count"].(float64) != 1 || out["stopped_at_max"] != true {
		t.Fatalf("max_events: %v", out)
	}
	if e := call(t, cs, "incus_events", map[string]any{"types": []any{"lifecycle&x=1"}}, true)["error"].(string); !strings.Contains(e, "plain name") {
		t.Fatalf("bad type: %s", e)
	}
	if e := call(t, cs, "incus_events", map[string]any{"seconds": 61}, true)["error"].(string); !strings.Contains(e, "at most 60") {
		t.Fatalf("too long: %s", e)
	}
}

func TestFilesPush(t *testing.T) {
	f := fake.New(t)
	writeOnly, _ := changeSession(t, f, true, false, false)
	if e := planErr(t, writeOnly, map[string]any{"op": "files-push", "name": "web", "path": "/tmp/a", "content": "x"}); !strings.Contains(e, "INCUS_MCP_EXEC") {
		t.Fatalf("files-push without exec: %s", e)
	}
	cs, auditLog := changeSession(t, f, false, false, true)
	srcDir := filepath.Join(filepath.Dir(auditLog), "files")
	if err := os.MkdirAll(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		op   map[string]any
		want string
	}{
		{map[string]any{"op": "files-push", "name": "web", "path": "tmp/a", "content": "x"}, "absolute"},
		{map[string]any{"op": "files-push", "name": "nope", "path": "/tmp/a", "content": "x"}, "does not exist"},
		{map[string]any{"op": "files-push", "name": "web", "path": "/tmp/a", "content": "x", "mode": "rw"}, "octal"},
		{map[string]any{"op": "files-push", "name": "web", "path": "/tmp/a", "content": "x", "content_base64": "eA=="}, "not both"},
		{map[string]any{"op": "files-push", "name": "web", "path": "/tmp/a", "content": "x", "source": "/etc/hosts"}, "only one"},
		{map[string]any{"op": "files-push", "name": "web", "path": "/tmp/d", "type": "directory", "content": "x"}, "no content"},
		{map[string]any{"op": "files-push", "name": "web", "path": "/tmp/l", "type": "symlink"}, "target"},
		{map[string]any{"op": "files-push", "name": "web", "path": "/tmp/a", "type": "fifo"}, "file, directory or symlink"},
	} {
		if e := planErr(t, cs, c.op); !strings.Contains(e, c.want) {
			t.Errorf("%v: %s", c.op, e)
		}
	}

	p := planOps(t, cs,
		map[string]any{"op": "files-push", "name": "web", "path": "/etc/app.conf", "content": "key=value\n", "uid": 1000, "gid": 1000, "mode": "0640"},
		map[string]any{"op": "files-push", "name": "web", "path": "/opt/bin", "content_base64": base64.StdEncoding.EncodeToString([]byte{0, 1, 2})},
		map[string]any{"op": "files-push", "name": "web", "path": "/opt/dir", "type": "directory", "mode": "0755"},
		map[string]any{"op": "files-push", "name": "web", "path": "/etc/app.conf", "content": "more\n", "append": true},
	)
	if p["expect"] != "0 create, 0 change, 0 delete, 4 exec" {
		t.Fatalf("expect: %v", p["expect"])
	}
	st := p["steps"].([]any)[0].(map[string]any)["changes"].(map[string]any)
	if st["content"].(map[string]any)["bytes"].(float64) != 10 || st["mode"] != "0640" {
		t.Fatalf("plan shows: %v", st)
	}
	if len(f.Files) != 0 {
		t.Fatal("plan must not write")
	}
	if out := apply(t, cs, p); out["ok"] != true {
		t.Fatalf("apply: %v", out)
	}
	conf := f.Files["web:/etc/app.conf"]
	if string(conf.Content) != "key=value\nmore\n" || conf.UID != "1000" || conf.GID != "1000" || conf.Mode != "0640" {
		t.Fatalf("pushed: %+v", conf)
	}
	if string(f.Files["web:/opt/bin"].Content) != "\x00\x01\x02" || f.Files["web:/opt/dir"].Type != "directory" || f.Files["web:/opt/dir"].Mode != "0755" {
		t.Fatalf("binary or directory: %+v %+v", f.Files["web:/opt/bin"], f.Files["web:/opt/dir"])
	}

	// A local source is pinned by its hash at plan time.
	src := filepath.Join(srcDir, "payload.sh")
	if err := os.WriteFile(src, []byte("#!/bin/sh\necho hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p = planOps(t, cs, map[string]any{"op": "files-push", "name": "web", "path": "/usr/local/bin/hi", "source": src, "mode": "0755"})
	if out := apply(t, cs, p); out["ok"] != true || string(f.Files["web:/usr/local/bin/hi"].Content) != "#!/bin/sh\necho hi\n" {
		t.Fatalf("source push: %v", out)
	}
	p = planOps(t, cs, map[string]any{"op": "files-push", "name": "web", "path": "/usr/local/bin/hi", "source": src})
	if err := os.WriteFile(src, []byte("#!/bin/sh\nrm -rf /\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := apply(t, cs, p)
	if out["ok"] != false || !strings.Contains(out["failed"].(map[string]any)["error"].(string), "changed after the plan") {
		t.Fatalf("changed source: %v", out)
	}
	// Files outside the source directory, and links out of it, are refused.
	key := filepath.Join(t.TempDir(), "client.key")
	if err := os.WriteFile(key, []byte("not a real key"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(srcDir, "link")
	if err := os.Symlink(key, link); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{key, link} {
		if e := planErr(t, cs, map[string]any{"op": "files-push", "name": "web", "path": "/x", "source": s}); !strings.Contains(e, "must be inside") {
			t.Fatalf("source %s: %s", s, e)
		}
	}
	if e := planErr(t, cs, map[string]any{"op": "files-push", "name": "web", "path": "/x", "source": filepath.Dir(src)}); !strings.Contains(e, "not a regular file") {
		t.Fatalf("directory as source: %s", e)
	}
}

func TestAPIRawBodyHeadersAndUnknownRoutes(t *testing.T) {
	f := fake.New(t)
	cs, _ := changeSession(t, f, false, false, true)

	p := planOps(t, cs, map[string]any{"op": "api", "method": "POST", "path": "/1.0/instances/web/files?path=/root/key",
		"content_base64": base64.StdEncoding.EncodeToString([]byte("bin\x00ary")),
		"headers":        map[string]any{"X-Incus-mode": "0600", "X-Incus-uid": "0", "X-Secret-Token": "s"}})
	st := p["steps"].([]any)[0].(map[string]any)
	ch := st["changes"].(map[string]any)
	if st["kind"] != "exec" || ch["content"].(map[string]any)["bytes"].(float64) != 7 || ch["headers"].(map[string]any)["X-Secret-Token"] != "<hidden>" {
		t.Fatalf("raw body plan: %v", st)
	}
	if out := apply(t, cs, p); out["ok"] != true {
		t.Fatalf("raw body apply: %v", out)
	}
	file := f.Files["web:/root/key"]
	if string(file.Content) != "bin\x00ary" || file.Mode != "0600" || file.ContentType != "application/octet-stream" {
		t.Fatalf("raw body sent: %+v", file)
	}

	for _, c := range []struct {
		op   map[string]any
		want string
	}{
		{map[string]any{"op": "api", "method": "POST", "path": "/1.0/instances/web/files?path=/x", "headers": map[string]any{"Authorization": "x"}}, "set by the server"},
		{map[string]any{"op": "api", "method": "POST", "path": "/1.0/instances/web/files?path=/x", "headers": map[string]any{"If-Match": "x"}}, "set by the server"},
		{map[string]any{"op": "api", "method": "POST", "path": "/1.0/instances/web/files?path=/x", "headers": map[string]any{"X-A": "a\r\nB: c"}}, "not a valid header"},
		{map[string]any{"op": "api", "method": "POST", "path": "/1.0/instances/web/files?path=/x", "content": "a", "body": map[string]any{}}, "not both"},
		{map[string]any{"op": "api", "method": "POST", "path": "/1.0/brand-new"}, "acknowledge_unknown_route"},
	} {
		if e := planErr(t, cs, c.op); !strings.Contains(e, c.want) {
			t.Errorf("%v: %s", c.op, e)
		}
	}

	// An acknowledged unknown route counts as exec if it names something inside an instance...
	p = planOps(t, cs, map[string]any{"op": "api", "method": "POST", "path": "/1.0/instances/web/sftp", "acknowledge_unknown_route": true})
	st = p["steps"].([]any)[0].(map[string]any)
	if st["kind"] != "exec" || !strings.Contains(st["warning"].(string), "not in the REST spec") {
		t.Fatalf("unknown instance route: %v", st)
	}
	// ...and otherwise as delete, the stricter switch.
	writeOnly, _ := changeSession(t, f, true, false, false)
	if e := planErr(t, writeOnly, map[string]any{"op": "api", "method": "POST", "path": "/1.0/brand-new", "acknowledge_unknown_route": true}); !strings.Contains(e, "INCUS_MCP_DELETE") {
		t.Fatalf("unknown route needs delete: %s", e)
	}
	all, _ := changeSession(t, f, true, true, false)
	p = planOps(t, all, map[string]any{"op": "api", "method": "POST", "path": "/1.0/brand-new", "acknowledge_unknown_route": true, "body": map[string]any{"name": "x"}})
	if p["expect"] != "0 create, 0 change, 1 delete, 0 exec" {
		t.Fatalf("unknown route kind: %v", p["expect"])
	}
}
