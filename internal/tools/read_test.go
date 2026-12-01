package tools_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/androsmeda/incus-mcp/internal/config"
	"github.com/androsmeda/incus-mcp/internal/connect"
	"github.com/androsmeda/incus-mcp/internal/fake"
	"github.com/androsmeda/incus-mcp/internal/tools"
)

// session connects an in-memory MCP client to a server backed by the fake.
func session(t *testing.T, f *fake.Incus, cfg *config.Config) *mcp.ClientSession {
	t.Helper()
	if cfg == nil {
		cfg = &config.Config{Project: "default", Tools: config.ToolsRead}
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "incus-mcp", Version: "test"}, nil)
	tools.Register(s, &tools.Deps{Srv: f.Client(t), Cfg: cfg})

	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := s.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	c := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil)
	cs, err := c.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// call runs a tool and decodes its structured result. It fails the test on a tool error unless
// wantErr is set, in which case it returns the error text under "error".
func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any, wantErr bool) map[string]any {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if res.IsError != wantErr {
		t.Fatalf("%s: IsError=%v, want %v: %s", name, res.IsError, wantErr, text(res))
	}
	if wantErr {
		return map[string]any{"error": text(res)}
	}
	var out map[string]any
	b, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("%s: structured content: %v", name, err)
	}
	return out
}

func text(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func TestReadToolsAreAnnotatedReadOnlyAndClosedWorld(t *testing.T) {
	cs := session(t, fake.New(t), nil)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tools) < 12 {
		t.Fatalf("got %d tools, want at least 12", len(res.Tools))
	}
	for _, tool := range res.Tools {
		a := tool.Annotations
		if a == nil || !a.ReadOnlyHint || a.OpenWorldHint == nil || *a.OpenWorldHint {
			t.Errorf("%s: want readOnlyHint=true and openWorldHint=false, got %+v", tool.Name, a)
		}
		if !strings.HasPrefix(tool.Name, "incus_") {
			t.Errorf("%s: want the incus_ prefix", tool.Name)
		}
	}
}

func TestServerHidesSecretConfig(t *testing.T) {
	cs := session(t, fake.New(t), nil)
	out := call(t, cs, "incus_server", nil, false)
	if out["version"] != "6.0.4" || out["auth"] != "trusted" {
		t.Fatalf("unexpected server info: %v", out)
	}
	cfg := out["config"].(map[string]any)
	if cfg["loki.auth.password"] != "<hidden>" || cfg["network.ovn.client_key"] != "<hidden>" || cfg["core.https_address"] != "10.123.45.1:8443" {
		t.Fatalf("config masking wrong: %v", cfg)
	}
}

func TestInstancesListAndFilter(t *testing.T) {
	cs := session(t, fake.New(t), nil)
	out := call(t, cs, "incus_instances", nil, false)
	if out["count"].(float64) != 2 {
		t.Fatalf("want 2 instances, got %v", out)
	}
	out = call(t, cs, "incus_instances", map[string]any{"status": "running"}, false)
	rows := out["instances"].([]any)
	if len(rows) != 1 {
		t.Fatalf("status filter: want 1, got %v", rows)
	}
	web := rows[0].(map[string]any)
	if web["name"] != "web" || web["ipv4"].([]any)[0] != "10.123.45.10 (eth0)" || web["cpu_seconds"].(float64) != 3 {
		t.Fatalf("row wrong: %v", web)
	}
	if web["limits"] != "limits.cpu=2" || web["image"] != "Debian 13" {
		t.Fatalf("limits or image wrong: %v", web)
	}
	call(t, cs, "incus_instances", map[string]any{"type": "bogus"}, true)
}

func TestInstanceDetailMasksSecrets(t *testing.T) {
	cs := session(t, fake.New(t), nil)
	out := call(t, cs, "incus_instance", map[string]any{"name": "web"}, false)
	cfg := out["config"].(map[string]any)
	if cfg["environment.DB_PASSWORD"] != "<hidden>" || cfg["user.note"] != "hello" {
		t.Fatalf("masking wrong: %v", cfg)
	}
	if out["expanded_config"].(map[string]any)["environment.DB_PASSWORD"] != "<hidden>" {
		t.Fatal("expanded config not masked")
	}
	if len(out["snapshots"].([]any)) != 1 {
		t.Fatalf("snapshots: %v", out["snapshots"])
	}

	e := call(t, cs, "incus_instance", map[string]any{"name": "nope"}, true)
	if !strings.Contains(e["error"].(string), "not found") {
		t.Fatalf("want a not-found hint, got %v", e)
	}
	call(t, cs, "incus_instance", map[string]any{"name": " "}, true)
}

func TestInstanceLog(t *testing.T) {
	cs := session(t, fake.New(t), nil)
	files := call(t, cs, "incus_instance_log", map[string]any{"name": "web"}, false)
	if len(files["files"].([]any)) != 1 {
		t.Fatalf("files: %v", files)
	}
	out := call(t, cs, "incus_instance_log", map[string]any{"name": "web", "file": "lxc.log", "max_bytes": 10}, false)
	if out["text"] != "xxxxxxxEND" || out["truncated"] != true || out["size_bytes"].(float64) != 103 {
		t.Fatalf("tail wrong: %v", out)
	}
	call(t, cs, "incus_instance_log", map[string]any{"name": "web", "file": "../etc/passwd"}, true)
}

func TestOtherReads(t *testing.T) {
	f := fake.New(t)
	cs := session(t, f, nil)

	if out := call(t, cs, "incus_profiles", map[string]any{"name": "default"}, false); out["count"].(float64) != 1 {
		t.Fatalf("profiles: %v", out)
	}
	net := call(t, cs, "incus_networks", map[string]any{"name": "incusbr0"}, false)
	if len(net["leases"].([]any)) != 1 || net["state"] == nil {
		t.Fatalf("network detail: %v", net)
	}
	pool := call(t, cs, "incus_storage", map[string]any{"pool": "default"}, false)
	if pool["space_total_bytes"].(float64) != 66<<30 || len(pool["volumes"].([]any)) != 1 {
		t.Fatalf("pool: %v", pool)
	}
	if out := call(t, cs, "incus_cluster", nil, false); out["clustered"] != false {
		t.Fatalf("cluster: %v", out)
	}
	f.Clustered = true
	cs2 := session(t, f, nil)
	out := call(t, cs2, "incus_cluster", nil, false)
	member := out["members"].([]any)[0].(map[string]any)["config"].(map[string]any)
	if out["clustered"] != true || member["user.backup_token"] != "<hidden>" || member["scheduler.instance"] != "all" {
		t.Fatalf("cluster: %v", out)
	}
	for _, name := range []string{"incus_images", "incus_projects", "incus_operations", "incus_warnings"} {
		call(t, cs, name, nil, false)
	}
}

func TestProjectIsPassedToIncus(t *testing.T) {
	f := fake.New(t)
	cs := session(t, f, &config.Config{Project: "lab", Tools: config.ToolsRead})
	call(t, cs, "incus_instances", nil, false)
	call(t, cs, "incus_instances", map[string]any{"project": "other"}, false)
	call(t, cs, "incus_instances", map[string]any{"all_projects": true}, false)

	var got []string
	for _, r := range f.Requests {
		if strings.HasPrefix(r, "GET /1.0/instances") {
			got = append(got, r)
		}
	}
	want := []string{"project=lab", "project=other", "all-projects=true"}
	if len(got) != 3 {
		t.Fatalf("requests: %v", got)
	}
	for i, w := range want {
		if !strings.Contains(got[i], w) {
			t.Errorf("request %d = %q, want it to contain %q", i, got[i], w)
		}
	}
}

func TestUntrustedClientIsRefused(t *testing.T) {
	f := fake.New(t)
	f.Auth = "untrusted"
	err := connect.Check(f.Client(t), "fake")
	if err == nil || !strings.Contains(err.Error(), "trust add-certificate") {
		t.Fatalf("want a trust hint, got %v", err)
	}
	f.Auth = "trusted"
	if err := connect.Check(f.Client(t), "fake"); err != nil {
		t.Fatal(err)
	}
}
