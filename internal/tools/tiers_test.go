package tools_test

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/androsmeda/incus-mcp/internal/fake"
)

// incus_plan refuses every delete and exec step and acknowledge_unknown_route; incus_plan_critical
// takes them; each apply tool applies only plans of its own tier.
func TestPlanRefusesHardStops(t *testing.T) {
	f := fake.New(t)
	cs, _ := changeSession(t, f, true, true, true)
	for _, op := range []map[string]any{
		{"op": "instance-delete", "name": "db"},
		{"op": "exec", "name": "web", "command": []any{"uptime"}},
		{"op": "instance-update", "name": "web", "config": map[string]any{"security.privileged": "true"}},
		{"op": "api", "method": "DELETE", "path": "/1.0/profiles/web"},
		{"op": "api", "method": "POST", "path": "/1.0/brand-new-route", "acknowledge_unknown_route": true},
	} {
		e := call(t, cs, "incus_plan", map[string]any{"ops": []any{op}}, true)["error"].(string)
		if !strings.Contains(e, "hard stop: use incus_plan_critical") {
			t.Fatalf("%v: %s", op, e)
		}
	}
	if p := planOps(t, cs, map[string]any{"op": "instance-delete", "name": "db"}); p["expect"] != "0 create, 0 change, 1 delete, 0 exec" {
		t.Fatalf("incus_plan_critical: %v", p)
	}
}

func TestApplyTiersAreSeparate(t *testing.T) {
	f := fake.New(t)
	cs, _ := changeSession(t, f, true, true, true)
	upd := map[string]any{"op": "instance-update", "name": "web", "config": map[string]any{"limits.cpu": "4"}}
	normal := call(t, cs, "incus_plan", map[string]any{"ops": []any{upd}}, false)
	critical := planOps(t, cs, upd)
	args := func(p map[string]any) map[string]any {
		return map[string]any{"plan_id": p["plan_id"], "expect": p["expect"]}
	}
	if e := call(t, cs, "incus_apply", args(critical), true)["error"].(string); !strings.Contains(e, "incus_apply_critical") {
		t.Fatalf("incus_apply took a critical plan: %s", e)
	}
	if e := call(t, cs, "incus_apply_critical", args(normal), true)["error"].(string); !strings.Contains(e, "apply it with incus_apply") {
		t.Fatalf("incus_apply_critical took a normal plan: %s", e)
	}
	call(t, cs, "incus_apply", args(normal), false) // a refusal by the wrong tier leaves the plan usable
	apply(t, cs, critical)
}

func TestCriticalToolsAreDestructiveAndOnlyInAllMode(t *testing.T) {
	f := fake.New(t)
	list := func(cs *mcp.ClientSession) map[string]*mcp.Tool {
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
	read := list(session(t, f, nil))
	if read["incus_plan_critical"] != nil || read["incus_apply_critical"] != nil {
		t.Fatal("read mode must not serve the critical tools")
	}
	cs, _ := changeSession(t, f, true, true, true)
	all := list(cs)
	for _, name := range []string{"incus_plan_critical", "incus_apply_critical"} {
		a := all[name].Annotations
		if a.ReadOnlyHint || a.DestructiveHint == nil || !*a.DestructiveHint {
			t.Fatalf("%s annotations: %+v", name, a)
		}
	}
	if d := all["incus_plan_critical"].Description; strings.Contains(d, "incus_apply is called") || strings.Contains(d, "refused here") {
		t.Fatalf("incus_plan_critical describes incus_plan: %s", d)
	}
}
