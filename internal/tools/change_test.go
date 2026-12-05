package tools_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lxc/incus/v7/shared/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/androsmeda/incus-mcp/internal/audit"
	"github.com/androsmeda/incus-mcp/internal/config"
	"github.com/androsmeda/incus-mcp/internal/fake"
	"github.com/androsmeda/incus-mcp/internal/tools"
)

// changeSession is a session with every tool and the given switches.
func changeSession(t *testing.T, f *fake.Incus, write, del, exec bool) (*mcp.ClientSession, string) {
	t.Helper()
	dir := t.TempDir()
	log, err := audit.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Project: "default", Tools: config.ToolsAll, Write: write, Delete: del, Exec: exec, StateDir: dir}
	s := mcp.NewServer(&mcp.Implementation{Name: "incus-mcp", Version: "test"}, nil)
	tools.Register(s, &tools.Deps{Srv: f.Client(t), Cfg: cfg, Audit: log})
	st, ct := mcp.NewInMemoryTransports()
	ss, err := s.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, filepath.Join(dir, "audit.jsonl")
}

// planOps, planErr and apply use the critical pair, which accepts every op; tiers_test.go checks
// what incus_plan refuses.
func planOps(t *testing.T, cs *mcp.ClientSession, ops ...map[string]any) map[string]any {
	t.Helper()
	list := make([]any, len(ops))
	for i, o := range ops {
		list[i] = o
	}
	return call(t, cs, "incus_plan_critical", map[string]any{"ops": list}, false)
}

func planErr(t *testing.T, cs *mcp.ClientSession, ops ...map[string]any) string {
	t.Helper()
	list := make([]any, len(ops))
	for i, o := range ops {
		list[i] = o
	}
	return call(t, cs, "incus_plan_critical", map[string]any{"ops": list}, true)["error"].(string)
}

func apply(t *testing.T, cs *mcp.ClientSession, p map[string]any) map[string]any {
	t.Helper()
	return call(t, cs, "incus_apply_critical", map[string]any{"plan_id": p["plan_id"], "expect": p["expect"]}, false)
}

func TestChangeToolsOnlyInAllMode(t *testing.T) {
	f := fake.New(t)
	names := func(cs *mcp.ClientSession) map[string]*mcp.Tool {
		res, err := cs.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]*mcp.Tool{}
		for _, tl := range res.Tools {
			m[tl.Name] = tl
		}
		return m
	}
	read := names(session(t, f, nil))
	if read["incus_plan"] != nil || read["incus_apply"] != nil {
		t.Fatal("read mode must not serve plan or apply")
	}
	cs, _ := changeSession(t, f, true, true, true)
	all := names(cs)
	p, a := all["incus_plan"], all["incus_apply"]
	if p == nil || a == nil {
		t.Fatal("all mode must serve plan and apply")
	}
	if !p.Annotations.ReadOnlyHint || a.Annotations.ReadOnlyHint || a.Annotations.DestructiveHint == nil || !*a.Annotations.DestructiveHint {
		t.Fatalf("annotations: plan %+v apply %+v", p.Annotations, a.Annotations)
	}
	if !strings.Contains(p.Description, "instance-create") || !strings.Contains(p.Description, "exec:") {
		t.Fatalf("plan description lacks the op list: %s", p.Description)
	}
}

func TestUpdatePlanApplyOnce(t *testing.T) {
	f := fake.New(t)
	cs, auditPath := changeSession(t, f, true, false, false)

	p := planOps(t, cs, map[string]any{"op": "instance-update", "name": "web",
		"config": map[string]any{"limits.cpu": "4", "environment.DB_PASSWORD": "hunter2"}, "unset": []any{"user.note"}})
	if p["expect"] != "0 create, 1 change, 0 delete, 0 exec" {
		t.Fatalf("expect: %v", p["expect"])
	}
	diff := p["steps"].([]any)[0].(map[string]any)["changes"].(map[string]any)["config"].(map[string]any)
	if diff["limits.cpu"].(map[string]any)["to"] != "4" || diff["environment.DB_PASSWORD"].(map[string]any)["to"] != "<hidden>" {
		t.Fatalf("diff: %v", diff)
	}
	if diff["user.note"].(map[string]any)["unset"] != "hello" {
		t.Fatalf("unset not shown: %v", diff)
	}
	if f.Instances["default/web"].Config["limits.cpu"] != "2" {
		t.Fatal("plan must not write")
	}

	bad := call(t, cs, "incus_apply_critical", map[string]any{"plan_id": p["plan_id"], "expect": "0 create, 2 change, 0 delete, 0 exec"}, true)
	if !strings.Contains(bad["error"].(string), "does not match") {
		t.Fatalf("wrong expect: %v", bad)
	}

	out := apply(t, cs, p)
	if out["ok"] != true {
		t.Fatalf("apply: %v", out)
	}
	cfg := f.Instances["default/web"].Config
	if cfg["limits.cpu"] != "4" || cfg["environment.DB_PASSWORD"] != "hunter2" {
		t.Fatalf("not written: %v", cfg)
	}
	if _, ok := cfg["user.note"]; ok {
		t.Fatal("unset key still there")
	}

	again := call(t, cs, "incus_apply_critical", map[string]any{"plan_id": p["plan_id"], "expect": p["expect"]}, true)
	if !strings.Contains(again["error"].(string), "unknown, already applied") {
		t.Fatalf("second apply: %v", again)
	}

	log, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(log), "hunter2") {
		t.Fatal("the audit log holds a secret value")
	}
	if strings.Count(string(log), `"event":"plan"`) != 1 || strings.Count(string(log), `"event":"apply"`) != 1 {
		t.Fatalf("audit entries: %s", log)
	}
}

func TestStaleObjectStopsApply(t *testing.T) {
	f := fake.New(t)
	cs, _ := changeSession(t, f, true, false, false)
	p := planOps(t, cs,
		map[string]any{"op": "instance-update", "name": "web", "config": map[string]any{"limits.cpu": "4"}},
		map[string]any{"op": "instance-update", "name": "db", "config": map[string]any{"limits.cpu": "1"}},
		map[string]any{"op": "instance-state", "name": "db", "action": "start"},
	)
	f.Instances["default/db"].Config["user.changed"] = "by someone else" // db changes after the plan

	out := apply(t, cs, p)
	if out["ok"] != false {
		t.Fatalf("want a stopped apply: %v", out)
	}
	failed := out["failed"].(map[string]any)
	if failed["step"].(float64) != 2 || !strings.Contains(failed["error"].(string), "changed after the plan") {
		t.Fatalf("failed: %v", failed)
	}
	if nr := out["not_run"].([]any); len(nr) != 1 || nr[0] != "instance-state db" {
		t.Fatalf("not_run: %v", nr)
	}
	if f.Instances["default/web"].Config["limits.cpu"] != "4" || f.Instances["default/db"].Status != "Stopped" {
		t.Fatal("step 1 should be applied and step 3 not")
	}
}

func TestAuditFailureStopsApply(t *testing.T) {
	f := fake.New(t)
	cs, auditPath := changeSession(t, f, true, false, false)
	p := planOps(t, cs,
		map[string]any{"op": "instance-update", "name": "web", "config": map[string]any{"limits.cpu": "4"}},
		map[string]any{"op": "instance-update", "name": "db", "config": map[string]any{"limits.cpu": "1"}},
	)
	// A directory where the log file was makes every later audit write fail.
	if err := os.Remove(auditPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(auditPath, 0o700); err != nil {
		t.Fatal(err)
	}

	out := apply(t, cs, p)
	if out["ok"] != false {
		t.Fatalf("want a stopped apply: %v", out)
	}
	failed := out["failed"].(map[string]any)
	if failed["step"].(float64) != 1 || !strings.Contains(failed["error"].(string), "audit log") {
		t.Fatalf("failed: %v", failed)
	}
	if done := out["steps"].([]any); len(done) != 1 {
		t.Fatalf("step 1 ran and should be listed as done: %v", done)
	}
	if nr := out["not_run"].([]any); len(nr) != 1 || nr[0] != "instance-update db" {
		t.Fatalf("not_run: %v", nr)
	}
	if f.Instances["default/db"].Config["limits.cpu"] == "1" {
		t.Fatal("step 2 ran without an audit log")
	}

	// The same failure on the last step used to index past the end of the plan.
	if err := os.Remove(auditPath); err != nil {
		t.Fatal(err)
	}
	p = planOps(t, cs, map[string]any{"op": "instance-update", "name": "db", "config": map[string]any{"limits.cpu": "2"}})
	if err := os.Remove(auditPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(auditPath, 0o700); err != nil {
		t.Fatal(err)
	}
	out = apply(t, cs, p)
	if out["ok"] != false || len(out["not_run"].([]any)) != 0 {
		t.Fatalf("last step: %v", out)
	}
}

func TestSwitchesAreEnforcedAtPlanTime(t *testing.T) {
	f := fake.New(t)
	cs, _ := changeSession(t, f, false, false, false)
	if e := planErr(t, cs, map[string]any{"op": "instance-state", "name": "db", "action": "start"}); !strings.Contains(e, "INCUS_MCP_WRITE") {
		t.Fatalf("write switch: %s", e)
	}
	cs, _ = changeSession(t, f, true, false, false)
	if e := planErr(t, cs, map[string]any{"op": "instance-delete", "name": "db"}); !strings.Contains(e, "INCUS_MCP_DELETE") {
		t.Fatalf("delete switch: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "snapshot-restore", "name": "web", "snapshot": "before-upgrade"}); !strings.Contains(e, "INCUS_MCP_DELETE") {
		t.Fatalf("restore counts as delete: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "exec", "name": "web", "command": []any{"uptime"}}); !strings.Contains(e, "INCUS_MCP_EXEC") {
		t.Fatalf("exec switch: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "bogus"}); !strings.Contains(e, "op") {
		t.Fatalf("unknown op: %s", e)
	}
}

func TestStateAndDelete(t *testing.T) {
	f := fake.New(t)
	cs, _ := changeSession(t, f, true, true, false)

	if e := planErr(t, cs, map[string]any{"op": "instance-state", "name": "web", "action": "start"}); !strings.Contains(e, "is Running") {
		t.Fatalf("start a running instance: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "instance-delete", "name": "web"}); !strings.Contains(e, "force=true") {
		t.Fatalf("delete a running instance: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "instance-rename", "name": "web", "new_name": "www"}); !strings.Contains(e, "stop it first") {
		t.Fatalf("rename a running instance: %s", e)
	}

	p := planOps(t, cs, map[string]any{"op": "instance-delete", "name": "web", "force": true})
	if p["expect"] != "0 create, 0 change, 1 delete, 0 exec" {
		t.Fatalf("expect: %v", p["expect"])
	}
	if out := apply(t, cs, p); out["ok"] != true {
		t.Fatalf("delete: %v", out)
	}
	if _, ok := f.Instances["default/web"]; ok {
		t.Fatal("web still exists")
	}

	p = planOps(t, cs,
		map[string]any{"op": "instance-rename", "name": "db", "new_name": "db2"},
		map[string]any{"op": "instance-state", "name": "db", "action": "start"},
	)
	out := apply(t, cs, p)
	// The second step was planned against "db", which no longer exists after the rename.
	if out["ok"] != false || f.Instances["default/db2"] == nil {
		t.Fatalf("rename then start old name: %v", out)
	}
}

func TestCreateFromImage(t *testing.T) {
	f := fake.New(t)
	cs, _ := changeSession(t, f, true, false, false)

	if e := planErr(t, cs, map[string]any{"op": "instance-create", "name": "web", "image": "images:debian/13"}); !strings.Contains(e, "already exists") {
		t.Fatalf("existing name: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "instance-create", "name": "1bad", "image": "images:debian/13"}); !strings.Contains(e, "not valid") {
		t.Fatalf("bad name: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "instance-create", "name": "x", "image": "docker:nginx"}); !strings.Contains(e, "only the images: remote") {
		t.Fatalf("unknown remote: %s", e)
	}

	p := planOps(t, cs, map[string]any{"op": "instance-create", "name": "app", "image": "images:debian/13", "type": "virtual-machine",
		"config": map[string]any{"limits.cpu": "2"}, "start": true})
	out := apply(t, cs, p)
	if out["ok"] != true {
		t.Fatalf("create: %v", out)
	}
	app := f.Instances["default/app"]
	if app == nil || app.Type != "virtual-machine" || app.Status != "Running" || app.Config["limits.cpu"] != "2" {
		t.Fatalf("created: %+v", app)
	}

	p = planOps(t, cs, map[string]any{"op": "instance-create", "name": "nope", "image": "missing/image"})
	out = apply(t, cs, p)
	if out["ok"] != false || !strings.Contains(out["failed"].(map[string]any)["error"].(string), "Image not found") {
		t.Fatalf("failed create: %v", out)
	}
}

func TestWriteIsVerified(t *testing.T) {
	f := fake.New(t)
	cs, _ := changeSession(t, f, true, false, false)
	p := planOps(t, cs, map[string]any{"op": "instance-update", "name": "web", "config": map[string]any{"user.ignored-by-fake": "x"}})
	out := apply(t, cs, p)
	if out["ok"] != false || !strings.Contains(out["failed"].(map[string]any)["error"].(string), "did not keep: config user.ignored-by-fake") {
		t.Fatalf("verification: %v", out)
	}
}

func TestHostAccessNeedsWriteAndExec(t *testing.T) {
	f := fake.New(t)
	f.Profiles["priv"] = &api.Profile{Name: "priv", ProfilePut: api.ProfilePut{Config: api.ConfigMap{"security.privileged": "true"}}}
	root := []map[string]any{
		{"op": "instance-update", "name": "web", "config": map[string]any{"raw.lxc": "lxc.hook.pre-start = /bin/sh -c id"}},
		{"op": "instance-update", "name": "web", "devices": map[string]any{"host": map[string]any{"type": "disk", "source": "/", "path": "/mnt/host"}}},
		{"op": "instance-update", "name": "web", "profiles": []any{"default", "priv"}},
		{"op": "instance-create", "name": "new1", "image": "images:debian/13", "config": map[string]any{"security.privileged": "true"}},
		{"op": "profile-update", "name": "default", "devices": map[string]any{"sock": map[string]any{"type": "proxy", "listen": "tcp:0.0.0.0:1", "connect": "unix:/var/lib/incus/unix.socket"}}},
		{"op": "network-update", "name": "incusbr0", "config": map[string]any{"raw.dnsmasq": "dhcp-script=/tmp/x"}},
		{"op": "api", "method": "POST", "path": "/1.0/certificates", "body": map[string]any{"type": "client", "certificate": "x"}},
		{"op": "api", "method": "PUT", "path": "/1.0/profiles/default", "body": map[string]any{"config": map[string]any{"linux.kernel_modules": "nbd"}, "devices": map[string]any{}}},
		{"op": "api", "method": "POST", "path": "/1.0/instances", "body": map[string]any{"name": "new2", "profiles": []any{"priv"}, "source": map[string]any{"type": "none"}}},
	}
	write, _ := changeSession(t, f, true, false, false)
	execOnly, _ := changeSession(t, f, false, false, true)
	for _, op := range root {
		for name, cs := range map[string]*mcp.ClientSession{"WRITE only": write, "EXEC only": execOnly} {
			if e := planErr(t, cs, op); !strings.Contains(e, "root on the host") {
				t.Errorf("%s, %v: %s", name, op, e)
			}
		}
	}

	both, _ := changeSession(t, f, true, false, true)
	p := planOps(t, both, root[0])
	st := p["steps"].([]any)[0].(map[string]any)
	if p["expect"] != "0 create, 0 change, 0 delete, 1 exec" || st["host_access"] != "config raw.lxc" {
		t.Fatalf("with both switches: %v", p)
	}
	// Ordinary keys, pool disks, a profile already attached and removing things stay plain changes.
	p = planOps(t, write, map[string]any{"op": "instance-update", "name": "web", "profiles": []any{"default"}, "description": "x",
		"config":  map[string]any{"limits.cpu": "2", "security.privileged": "false", "security.syscalls.intercept.mknod": "true"},
		"devices": map[string]any{"data": map[string]any{"type": "disk", "pool": "default", "source": "data", "path": "/data"}}})
	if p["expect"] != "0 create, 1 change, 0 delete, 0 exec" {
		t.Fatalf("plain change: %v", p)
	}
}

func TestDeleteStopsWhenSnapshotsChanged(t *testing.T) {
	f := fake.New(t)
	cs, _ := changeSession(t, f, true, true, false)
	p := planOps(t, cs, map[string]any{"op": "instance-delete", "name": "web", "force": true})
	web := f.Instances["default/web"]
	web.Snapshots = append(web.Snapshots, api.InstanceSnapshot{Name: "taken-after-plan"})
	out := apply(t, cs, p)
	if out["ok"] != false || !strings.Contains(out["failed"].(map[string]any)["error"].(string), "the plan counted 1") {
		t.Fatalf("delete after a new snapshot: %v", out)
	}
	if f.Instances["default/web"] == nil {
		t.Fatal("web was deleted")
	}
}

func TestSnapshots(t *testing.T) {
	f := fake.New(t)
	cs, _ := changeSession(t, f, true, true, false)

	if e := planErr(t, cs, map[string]any{"op": "snapshot-create", "name": "web", "snapshot": "before-upgrade"}); !strings.Contains(e, "already has") {
		t.Fatalf("duplicate snapshot: %s", e)
	}
	p := planOps(t, cs,
		map[string]any{"op": "snapshot-create", "name": "web", "snapshot": "s2", "expires": "72h"},
		map[string]any{"op": "snapshot-restore", "name": "web", "snapshot": "before-upgrade"},
	)
	if p["expect"] != "1 create, 0 change, 1 delete, 0 exec" {
		t.Fatalf("expect: %v", p["expect"])
	}
	if out := apply(t, cs, p); out["ok"] != true {
		t.Fatalf("apply: %v", out)
	}
	web := f.Instances["default/web"]
	if len(web.Snapshots) != 2 || web.Config["restored-from"] != "before-upgrade" {
		t.Fatalf("snapshots: %+v config %v", web.Snapshots, web.Config)
	}

	p = planOps(t, cs, map[string]any{"op": "snapshot-delete", "name": "web", "snapshot": "s2"})
	if out := apply(t, cs, p); out["ok"] != true || len(f.Instances["default/web"].Snapshots) != 1 {
		t.Fatalf("delete snapshot: %v", out)
	}
	if e := planErr(t, cs, map[string]any{"op": "snapshot-delete", "name": "web", "snapshot": "s2"}); !strings.Contains(e, "no snapshot") {
		t.Fatalf("missing snapshot: %s", e)
	}
}

func TestExec(t *testing.T) {
	f := fake.New(t)
	cs, _ := changeSession(t, f, false, false, true)

	if e := planErr(t, cs, map[string]any{"op": "exec", "name": "db", "command": []any{"uptime"}}); !strings.Contains(e, "running instance") {
		t.Fatalf("exec on a stopped instance: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "exec", "name": "web"}); !strings.Contains(e, "command is required") {
		t.Fatalf("no command: %s", e)
	}

	p := planOps(t, cs,
		map[string]any{"op": "exec", "name": "web", "command": []any{"echo", "hello", "world"}},
		map[string]any{"op": "exec", "name": "web", "command": []any{"fail"}},
	)
	if p["expect"] != "0 create, 0 change, 0 delete, 2 exec" {
		t.Fatalf("expect: %v", p["expect"])
	}
	if len(f.Execs) != 0 {
		t.Fatal("plan must not run anything")
	}
	out := apply(t, cs, p)
	if out["ok"] != true {
		t.Fatalf("exec: %v", out)
	}
	steps := out["steps"].([]any)
	first := steps[0].(map[string]any)["result"].(map[string]any)
	if first["stdout"] != "hello world\n" || first["exit_code"].(float64) != 0 {
		t.Fatalf("echo: %v", first)
	}
	second := steps[1].(map[string]any)["result"].(map[string]any)
	if second["stderr"] != "boom\n" || second["exit_code"].(float64) != 2 {
		t.Fatalf("fail: %v", second)
	}

	f.Exec = func([]string) (string, string, int) { return strings.Repeat("y", 70<<10), "", 0 }
	p = planOps(t, cs, map[string]any{"op": "exec", "name": "web", "command": []any{"yes"}})
	big := apply(t, cs, p)["steps"].([]any)[0].(map[string]any)["result"].(map[string]any)
	if len(big["stdout"].(string)) != 64<<10 || big["truncated_bytes"].(map[string]any)["stdout"].(float64) != 6<<10 {
		t.Fatalf("cap: len %d, %v", len(big["stdout"].(string)), big["truncated_bytes"])
	}
	// The output past the cap is not lost: the whole stream is in a file.
	full := big["full_output"].(map[string]any)["stdout"].(map[string]any)
	b, err := os.ReadFile(full["saved_to"].(string))
	if err != nil || string(b) != strings.Repeat("y", 70<<10) || full["size"].(float64) != 70<<10 {
		t.Fatalf("full output: %v, %d bytes, %v", err, len(b), full)
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != full["sha256"] {
		t.Fatalf("full output hash: %v", full)
	}
}

func TestPlanLimits(t *testing.T) {
	f := fake.New(t)
	cs, _ := changeSession(t, f, true, false, false)
	ops := make([]any, 21)
	for i := range ops {
		ops[i] = map[string]any{"op": "instance-state", "name": "db", "action": "start"}
	}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "incus_plan", Arguments: map[string]any{"ops": ops}})
	if err == nil && !res.IsError {
		t.Fatal("21 ops accepted")
	}
	if e := planErr(t, cs, map[string]any{"op": "instance-update", "name": "web", "config": map[string]any{"limits.cpu": "2"}}); !strings.Contains(e, "nothing to change") {
		t.Fatalf("no-op update: %s", e)
	}
	_ = api.InstanceTypeAny
}
