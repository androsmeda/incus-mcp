package config_test

import (
	"strings"
	"testing"

	"github.com/androsmeda/incus-mcp/internal/config"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// A dummy value with the length the server requires; not a credential.
var goodToken = strings.Repeat("g", 32)

func TestDefaults(t *testing.T) {
	c, err := config.FromEnv(env(map[string]string{"INCUS_MCP_STATE_DIR": "/tmp/x"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Tools != config.ToolsRead || c.Write || c.Delete || c.Exec || c.HTTP || c.Project != "default" {
		t.Fatalf("defaults wrong: %+v", c)
	}
}

func TestHTTPNeedsGoodToken(t *testing.T) {
	base := map[string]string{"INCUS_MCP_TRANSPORT": "http", "INCUS_MCP_STATE_DIR": "/tmp/x"}
	for _, tok := range []string{"", "short", strings.Repeat("a", 31), goodToken[:16] + " " + goodToken[:16]} {
		base["INCUS_MCP_HTTP_TOKEN"] = tok
		if _, err := config.FromEnv(env(base)); err == nil {
			t.Errorf("token %q accepted", tok)
		}
	}
	base["INCUS_MCP_HTTP_TOKEN"] = goodToken
	c, err := config.FromEnv(env(base))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.AllowedHosts, ",") != "127.0.0.1:8000,localhost:8000,[::1]:8000" {
		t.Fatalf("default hosts: %v", c.AllowedHosts)
	}
	base["INCUS_MCP_HTTP_ALLOWED_HOSTS"] = " Incus-MCP:8000 , other:1 "
	c, _ = config.FromEnv(env(base))
	if strings.Join(c.AllowedHosts, ",") != "incus-mcp:8000,other:1" {
		t.Fatalf("hosts: %v", c.AllowedHosts)
	}
}

func TestHTTPAddr(t *testing.T) {
	base := map[string]string{"INCUS_MCP_TRANSPORT": "http", "INCUS_MCP_STATE_DIR": "/tmp/x", "INCUS_MCP_HTTP_TOKEN": goodToken}
	base["INCUS_MCP_HTTP_ADDR"] = "[::1]:9000"
	c, err := config.FromEnv(env(base))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.AllowedHosts, ",") != "127.0.0.1:9000,localhost:9000,[::1]:9000" {
		t.Fatalf("default hosts for an IPv6 address: %v", c.AllowedHosts)
	}
	for _, addr := range []string{"8000", "localhost", "localhost:"} {
		base["INCUS_MCP_HTTP_ADDR"] = addr
		if _, err := config.FromEnv(env(base)); err == nil {
			t.Errorf("address %q accepted", addr)
		}
	}
}

func TestRejectsBadValues(t *testing.T) {
	bad := []map[string]string{
		{"INCUS_MCP_TOOLS": "write"},
		{"INCUS_MCP_WRITE": "yes"},
		{"INCUS_MCP_TRANSPORT": "sse"},
		{"INCUS_MCP_URL": "http://192.0.2.1:8443"},
		{"INCUS_MCP_URL": "https://h:8443", "INCUS_MCP_REMOTE": "r"},
		{"INCUS_MCP_URL": "https://h:8443", "INCUS_MCP_CLIENT_CERT": "/c"},
	}
	for _, m := range bad {
		m["INCUS_MCP_STATE_DIR"] = "/tmp/x"
		if _, err := config.FromEnv(env(m)); err == nil {
			t.Errorf("accepted %v", m)
		}
	}
}

func TestSwitches(t *testing.T) {
	c, err := config.FromEnv(env(map[string]string{
		"INCUS_MCP_TOOLS": "all", "INCUS_MCP_WRITE": "1", "INCUS_MCP_DELETE": "true", "INCUS_MCP_EXEC": "0", "INCUS_MCP_STATE_DIR": "/tmp/x",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Tools != config.ToolsAll || !c.Write || !c.Delete || c.Exec {
		t.Fatalf("switches wrong: %+v", c)
	}
}
