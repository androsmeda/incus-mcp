package connect_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/androsmeda/incus-mcp/internal/config"
	"github.com/androsmeda/incus-mcp/internal/connect"
	"github.com/androsmeda/incus-mcp/internal/fake"
)

// pinned writes the fake's certificate to a file, as INCUS_MCP_SERVER_CERT expects.
func pinned(t *testing.T, f *fake.Incus) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server.crt")
	if err := os.WriteFile(path, []byte(f.CertPEM()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOpenByURLWithPinnedCert(t *testing.T) {
	f := fake.New(t)
	srv, where, err := connect.Open(&config.Config{URL: f.URL(), ServerCert: pinned(t, f)})
	if err != nil {
		t.Fatal(err)
	}
	if where != f.URL() || srv == nil {
		t.Fatalf("where %q, srv %v", where, srv)
	}
}

func TestOpenRefusesUntrustedClient(t *testing.T) {
	f := fake.New(t)
	f.Auth = "untrusted"
	_, _, err := connect.Open(&config.Config{URL: f.URL(), ServerCert: pinned(t, f)})
	if err == nil || !strings.Contains(err.Error(), "does not trust this client") || !strings.Contains(err.Error(), "trust add-certificate") {
		t.Fatalf("want a refusal that says how to fix it, got %v", err)
	}
}

func TestCheck(t *testing.T) {
	f := fake.New(t)
	if err := connect.Check(f.Client(t), "fake"); err != nil {
		t.Fatalf("trusted: %v", err)
	}
	f.Auth = "untrusted"
	if err := connect.Check(f.Client(t), "fake"); err == nil {
		t.Fatal("untrusted client accepted")
	}
}

func TestOpenNamesTheMissingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope.crt")
	cases := map[string]*config.Config{
		"INCUS_MCP_SERVER_CERT": {URL: "https://192.0.2.1:8443", ServerCert: missing},
		"INCUS_MCP_CLIENT_CERT": {URL: "https://192.0.2.1:8443", ClientCert: missing, ClientKey: missing},
	}
	for name, c := range cases {
		_, _, err := connect.Open(c)
		if err == nil || !strings.HasPrefix(err.Error(), name+":") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestOpenUnknownRemote(t *testing.T) {
	t.Setenv("INCUS_CONF", t.TempDir()) // an empty CLI config: only the built-in remotes
	_, _, err := connect.Open(&config.Config{Remote: "server1"})
	if err == nil || !strings.Contains(err.Error(), `remote "server1" is not in the incus CLI config`) {
		t.Fatalf("got %v", err)
	}
}
