package tools_test

import (
	"strings"
	"testing"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/androsmeda/incus-mcp/internal/fake"
)

func TestRawGet(t *testing.T) {
	f := fake.New(t)
	cs := session(t, f, nil)

	out := call(t, cs, "incus_get", map[string]any{"path": "/1.0/instances/web"}, false)
	if out["route"] != "/1.0/instances/{name}" || out["etag"] == "" {
		t.Fatalf("route or etag: %v", out)
	}
	cfg := out["metadata"].(map[string]any)["config"].(map[string]any)
	if cfg["environment.DB_PASSWORD"] != "<hidden>" || cfg["limits.cpu"] != "2" {
		t.Fatalf("masking: %v", cfg)
	}
	last := f.Requests[len(f.Requests)-1]
	if !strings.Contains(last, "project=default") {
		t.Fatalf("project not sent: %s", last)
	}

	for path, want := range map[string]string{
		"/1.0/instancez":       "no route",
		"/1.0/../etc":          "relative",
		"https://x/1.0/images": "plain API path",
	} {
		if e := call(t, cs, "incus_get", map[string]any{"path": path}, true)["error"].(string); !strings.Contains(e, want) {
			t.Errorf("%s: %s", path, e)
		}
	}
}

func TestAPIStepKindsAndETag(t *testing.T) {
	f := fake.New(t)
	cs, _ := changeSession(t, f, true, false, false)

	// exec through the raw API needs the exec switch, like the exec op.
	if e := planErr(t, cs, map[string]any{"op": "api", "method": "POST", "path": "/1.0/instances/web/exec", "body": map[string]any{"command": []any{"id"}}}); !strings.Contains(e, "INCUS_MCP_EXEC") {
		t.Fatalf("raw exec: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "api", "method": "POST", "path": "/1.0/instances/web/files?path=/etc/passwd"}); !strings.Contains(e, "INCUS_MCP_EXEC") {
		t.Fatalf("raw file write: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "api", "method": "PUT", "path": "/1.0/instances/web", "body": map[string]any{"restore": "before-upgrade"}}); !strings.Contains(e, "INCUS_MCP_DELETE") {
		t.Fatalf("raw restore: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "api", "method": "POST", "path": "/1.0/instances/web/rebuild", "body": map[string]any{"source": map[string]any{"type": "none"}}}); !strings.Contains(e, "INCUS_MCP_DELETE") {
		t.Fatalf("raw rebuild: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "api", "method": "POST", "path": "/1.0/storage-pools/default/volumes/custom/data/files?path=/x"}); !strings.Contains(e, "INCUS_MCP_EXEC") {
		t.Fatalf("raw volume file write: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "api", "method": "POST", "path": "/1.0/instances/web/metadata/templates?path=hosts.tpl"}); !strings.Contains(e, "INCUS_MCP_EXEC") {
		t.Fatalf("raw template upload: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "api", "method": "GET", "path": "/1.0/instances"}); !strings.Contains(e, "incus_get") {
		t.Fatalf("raw GET: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "api", "method": "PATCH", "path": "/1.0/instances"}); !strings.Contains(e, "no PATCH") {
		t.Fatalf("unknown method on a path: %s", e)
	}

	p := planOps(t, cs, map[string]any{"op": "api", "method": "PUT", "path": "/1.0/profiles/default",
		"body": map[string]any{"config": map[string]any{"limits.memory": "2GiB"}, "devices": map[string]any{}}})
	st := p["steps"].([]any)[0].(map[string]any)
	if st["kind"] != "change" || st["changes"].(map[string]any)["before"] == nil {
		t.Fatalf("api step: %v", st)
	}
	f.Profiles["default"].Description = "changed by someone"
	out := apply(t, cs, p)
	if out["ok"] != false || !strings.Contains(out["failed"].(map[string]any)["error"].(string), "changed after the plan") {
		t.Fatalf("stale raw PUT: %v", out)
	}
}

// Incus decodes a body more freely than a check on exact names and strings: field names in any
// case, a flag as true instead of "true", and JSON sent as raw content.
func TestRawBodyCannotHideWhatItDoes(t *testing.T) {
	f := fake.New(t)
	cs, _ := changeSession(t, f, true, false, false)
	web := "/1.0/instances/web"
	for _, c := range []struct {
		op   map[string]any
		want string
	}{
		{map[string]any{"method": "PUT", "path": web, "body": map[string]any{"Restore": "before-upgrade"}}, "lower case"},
		{map[string]any{"method": "PUT", "path": web, "body": map[string]any{"re\u017ftore": "before-upgrade"}}, "lower case"},
		{map[string]any{"method": "PATCH", "path": web, "body": map[string]any{"CONFIG": map[string]any{"raw.lxc": "x"}}}, "lower case"},
		{map[string]any{"method": "PATCH", "path": web, "body": map[string]any{"config": map[string]any{"security.privileged": true}}}, "root on the host"},
		{map[string]any{"method": "PATCH", "path": web, "body": map[string]any{"config": map[string]any{"security.privileged": 1}}}, "root on the host"},
		{map[string]any{"method": "PUT", "path": web, "content": ` {"restore": "before-upgrade"} x`}, "send it as body"},
		{map[string]any{"method": "PUT", "path": web, "content_base64": "Cgl7InJlc3RvcmUiOiAic25hcDAifQ=="}, "send it as body"},
		{map[string]any{"method": "POST", "path": "/1.0/instances", "content": "a backup tarball"}, "root on the host"},
	} {
		c.op["op"] = "api"
		if e := planErr(t, cs, c.op); !strings.Contains(e, c.want) {
			t.Errorf("%v: %s", c.op, e)
		}
	}

	ok := planOps(t, cs, map[string]any{"op": "api", "method": "PATCH", "path": web, "body": map[string]any{"config": map[string]any{"security.privileged": false, "limits.cpu": 2}}})
	if ok["expect"] != "0 create, 1 change, 0 delete, 0 exec" {
		t.Fatalf("plain change: %v", ok)
	}
	files, _ := changeSession(t, f, true, false, true)
	planOps(t, files, map[string]any{"op": "api", "method": "POST", "path": web + "/files?path=/x.json", "content": `{"a": 1}`})
}

// A copy with refresh overwrites its target, and a copy takes over the config, devices and profiles
// of its source.
func TestRawCopyIsJudgedByItsSource(t *testing.T) {
	f := fake.New(t)
	f.Profiles["hostdisk"] = &api.Profile{Name: "hostdisk", ProfilePut: api.ProfilePut{Devices: api.DevicesMap{"h": {"type": "disk", "source": "/etc", "path": "/h"}}}}
	f.Instances["default/priv"] = &api.InstanceFull{
		Instance:  api.Instance{Name: "priv", InstancePut: api.InstancePut{Config: api.ConfigMap{"security.privileged": "true"}}},
		Snapshots: []api.InstanceSnapshot{{Name: "s0", Config: api.ConfigMap{"raw.lxc": "x"}}},
	}
	f.Instances["default/prof"] = &api.InstanceFull{Instance: api.Instance{Name: "prof", InstancePut: api.InstancePut{Profiles: []string{"hostdisk"}}}}
	cs, _ := changeSession(t, f, true, false, false)
	post := func(source map[string]any, more map[string]any) map[string]any {
		body := map[string]any{"name": "new", "source": source}
		for k, v := range more {
			body[k] = v
		}
		return map[string]any{"op": "api", "method": "POST", "path": "/1.0/instances", "body": body}
	}
	from := func(name string) map[string]any { return map[string]any{"type": "copy", "source": name} }

	volume := map[string]any{"op": "api", "method": "POST", "path": "/1.0/storage-pools/default/volumes/custom",
		"body": map[string]any{"name": "data", "source": map[string]any{"type": "copy", "name": "other", "pool": "default", "refresh": true}}}
	for _, c := range []struct {
		op   map[string]any
		want string
	}{
		{post(map[string]any{"type": "copy", "source": "web", "refresh": true}, nil), "INCUS_MCP_DELETE"},
		{volume, "INCUS_MCP_DELETE"},
		{post(map[string]any{"type": "copy", "source": "web", "Refresh": true}, nil), "lower case"},
		{post(from("priv"), nil), "security.privileged"},
		{post(from("priv/s0"), nil), "raw.lxc"},
		{post(from("prof"), nil), "hostdisk"},
		{post(from("gone"), nil), "copy source"},
	} {
		if e := planErr(t, cs, c.op); !strings.Contains(e, c.want) {
			t.Errorf("%v: %s", c.op, e)
		}
	}

	for _, op := range []map[string]any{
		post(from("web"), nil),
		post(from("priv"), map[string]any{"config": map[string]any{"security.privileged": "false"}}),
		post(from("prof"), map[string]any{"profiles": []any{"default"}}),
	} {
		if p := planOps(t, cs, op); p["expect"] != "0 create, 1 change, 0 delete, 0 exec" {
			t.Errorf("%v: %v", op, p["expect"])
		}
	}
}

// Incus attaches the default profile when a create names none.
func TestCreateChecksTheDefaultProfile(t *testing.T) {
	f := fake.New(t)
	f.Profiles["default"].Config = api.ConfigMap{"security.privileged": "true"}
	cs, _ := changeSession(t, f, true, false, false)
	raw := map[string]any{"op": "api", "method": "POST", "path": "/1.0/instances", "body": map[string]any{"name": "new", "source": map[string]any{"type": "none"}}}
	for _, op := range []map[string]any{raw, {"op": "instance-create", "name": "new", "image": "images:debian/13"}} {
		if e := planErr(t, cs, op); !strings.Contains(e, "profile default") {
			t.Errorf("%v: %s", op, e)
		}
	}
}

func TestProfileSteps(t *testing.T) {
	f := fake.New(t)
	cs, _ := changeSession(t, f, true, true, false)

	if e := planErr(t, cs, map[string]any{"op": "profile-delete", "name": "default"}); !strings.Contains(e, "default profile cannot be deleted") {
		t.Fatalf("delete the default profile: %s", e)
	}
	f.Profiles["web"] = &api.Profile{Name: "web", UsedBy: []string{"/1.0/instances/web"}}
	if e := planErr(t, cs, map[string]any{"op": "profile-delete", "name": "web"}); !strings.Contains(e, "used by") {
		t.Fatalf("delete a used profile: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "profile-create", "name": "default"}); !strings.Contains(e, "already exists") {
		t.Fatalf("create existing: %s", e)
	}
	p := planOps(t, cs, map[string]any{"op": "profile-create", "name": "small", "config": map[string]any{"limits.cpu": "1"},
		"devices": map[string]any{"eth0": map[string]any{"type": "nic", "network": "incusbr0"}}})
	if out := apply(t, cs, p); out["ok"] != true {
		t.Fatalf("create: %v", out)
	}
	if f.Profiles["small"] == nil || f.Profiles["small"].Config["limits.cpu"] != "1" || f.Profiles["small"].Devices["eth0"]["network"] != "incusbr0" {
		t.Fatalf("created: %+v", f.Profiles["small"])
	}

	p = planOps(t, cs, map[string]any{"op": "profile-update", "name": "small", "config": map[string]any{"limits.cpu": "2"}, "remove_devices": []any{"eth0"}})
	changes := p["steps"].([]any)[0].(map[string]any)["changes"].(map[string]any)
	if changes["config"].(map[string]any)["limits.cpu"].(map[string]any)["from"] != "1" || changes["devices"] == nil {
		t.Fatalf("update diff: %v", changes)
	}
	if out := apply(t, cs, p); out["ok"] != true {
		t.Fatalf("update: %v", out)
	}
	if f.Profiles["small"].Config["limits.cpu"] != "2" || len(f.Profiles["small"].Devices) != 0 {
		t.Fatalf("updated: %+v", f.Profiles["small"])
	}
	if e := planErr(t, cs, map[string]any{"op": "profile-update", "name": "small", "config": map[string]any{"limits.cpu": "2"}}); !strings.Contains(e, "nothing to change") {
		t.Fatalf("no-op: %s", e)
	}

	p = planOps(t, cs, map[string]any{"op": "profile-delete", "name": "small"})
	if out := apply(t, cs, p); out["ok"] != true || f.Profiles["small"] != nil {
		t.Fatalf("delete: %v", out)
	}
	if e := planErr(t, cs, map[string]any{"op": "network-update", "name": "incusbr0", "devices": map[string]any{"x": map[string]any{}}}); !strings.Contains(e, "no devices") {
		t.Fatalf("network devices: %s", e)
	}
	if e := planErr(t, cs, map[string]any{"op": "volume-create", "name": "v"}); !strings.Contains(e, "pool is required") {
		t.Fatalf("volume without pool: %s", e)
	}
}
