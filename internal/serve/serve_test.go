package serve_test

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/androsmeda/incus-mcp/internal/config"
	"github.com/androsmeda/incus-mcp/internal/serve"
)

// A dummy value with the length the server requires; not a credential.
var token = strings.Repeat("t", 40)

const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

func TestHTTPChecks(t *testing.T) {
	s := mcp.NewServer(&mcp.Implementation{Name: "incus-mcp", Version: "test"}, nil)
	h := serve.Handler(s, &config.Config{HTTPToken: token, AllowedHosts: []string{"incus-mcp:8000"}})

	cases := []struct {
		name   string
		path   string
		host   string
		auth   []string
		status int
	}{
		{"no token", "/mcp", "incus-mcp:8000", nil, http.StatusUnauthorized},
		{"wrong token", "/mcp", "incus-mcp:8000", []string{"Bearer " + strings.Repeat("x", len(token))}, http.StatusUnauthorized},
		{"token prefix only", "/mcp", "incus-mcp:8000", []string{"Bearer " + token[:20]}, http.StatusUnauthorized},
		{"not bearer", "/mcp", "incus-mcp:8000", []string{"Basic " + token}, http.StatusUnauthorized},
		{"two headers", "/mcp", "incus-mcp:8000", []string{"Bearer " + token, "Bearer " + token}, http.StatusUnauthorized},
		{"bad host", "/mcp", "evil.example:8000", []string{"Bearer " + token}, http.StatusForbidden},
		{"other path", "/admin", "incus-mcp:8000", []string{"Bearer " + token}, http.StatusNotFound},
		{"ok", "/mcp", "INCUS-MCP:8000", []string{"Bearer " + token}, http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, c.path, strings.NewReader(initialize))
			r.Host = c.host
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept", "application/json, text/event-stream")
			for _, a := range c.auth {
				r.Header.Add("Authorization", a)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != c.status {
				t.Fatalf("status %d, want %d: %s", w.Code, c.status, w.Body.String())
			}
			if c.status == http.StatusOK && !strings.Contains(w.Body.String(), `"serverInfo"`) {
				t.Fatalf("no initialize result: %s", w.Body.String())
			}
		})
	}
}

func TestHTTPBodyLimit(t *testing.T) {
	s := mcp.NewServer(&mcp.Implementation{Name: "incus-mcp", Version: "test"}, nil)
	h := serve.Handler(s, &config.Config{HTTPToken: token, AllowedHosts: []string{"incus-mcp:8000"}})
	big := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"` + strings.Repeat("x", 1<<20) + `"}}`
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(big))
	r.Host = "incus-mcp:8000"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413: %.200s", w.Code, w.Body.String())
	}
}

// A client that sends headers and then stalls mid-body is cut off by ReadTimeout.
func TestHTTPSlowBodyClosed(t *testing.T) {
	s := mcp.NewServer(&mcp.Implementation{Name: "incus-mcp", Version: "test"}, nil)
	srv := serve.NewServerForTest(s, &config.Config{HTTPToken: token, AllowedHosts: []string{"incus-mcp:8000"}})
	if srv.ReadTimeout != 30*time.Second || srv.WriteTimeout < 5*time.Minute {
		t.Fatalf("timeouts: read %v write %v", srv.ReadTimeout, srv.WriteTimeout)
	}
	srv.ReadTimeout = 300 * time.Millisecond // keep the test fast; the default is checked above

	ts := httptest.NewUnstartedServer(srv.Handler)
	ts.Config = srv
	ts.Start()
	defer ts.Close()

	conn, err := net.Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, err = fmt.Fprintf(conn, "POST /mcp HTTP/1.1\r\nHost: incus-mcp:8000\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{", token)
	if err != nil {
		t.Fatal(err)
	}
	// Never send the rest of the body: the server must give up and close.
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadAll(conn); err != nil {
		t.Fatalf("connection not closed by the server within the timeout: %v", err)
	}
}
