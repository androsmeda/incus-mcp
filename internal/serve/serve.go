// Package serve runs the MCP server over stdio or streamable HTTP.
//
// HTTP mode is meant to sit behind a gateway or on localhost: every request needs exactly one
// "Authorization: Bearer <INCUS_MCP_HTTP_TOKEN>" header and a Host header from the allow-list
// (which also stops DNS rebinding). It speaks plain HTTP; do not publish the port to a network
// you do not trust.
package serve

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/androsmeda/incus-mcp/internal/config"
)

// Stdio serves one client on stdin and stdout until it disconnects.
func Stdio(ctx context.Context, s *mcp.Server) error {
	return s.Run(ctx, &mcp.StdioTransport{})
}

// HTTP serves streamable HTTP at /mcp until ctx ends.
func HTTP(ctx context.Context, s *mcp.Server, c *config.Config, log *slog.Logger) error {
	srv := newServer(s, c)
	go func() {
		<-ctx.Done()
		// ctx is already done here; WithoutCancel keeps its values but gives Shutdown its own 10 s.
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Info("listening", "addr", c.HTTPAddr, "path", "/mcp", "allowed_hosts", strings.Join(c.AllowedHosts, ","))
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// newServer builds the http.Server. ReadTimeout bounds headers plus body, so a client cannot hold a
// connection open by sending the body slowly. WriteTimeout is 5 minutes, above the longest tool
// call (exec, events).
func newServer(s *mcp.Server, c *config.Config) *http.Server {
	return &http.Server{
		Addr:              c.HTTPAddr,
		Handler:           Handler(s, c),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
	}
}

// maxBody caps a request body. The largest legitimate request is an incus_plan with 20 ops, far
// below this; anything bigger gets 413 from the SDK.
const maxBody = 1 << 20

// Handler is the HTTP handler: the checks, then the SDK's stateless streamable handler.
func Handler(s *mcp.Server, c *config.Config) http.Handler {
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: maxBody})
	token := []byte(c.HTTPToken)
	hosts := map[string]bool{}
	for _, h := range c.AllowedHosts {
		hosts[strings.ToLower(h)] = true
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		if !hosts[strings.ToLower(r.Host)] {
			http.Error(w, "host not allowed", http.StatusForbidden)
			return
		}
		auth := r.Header.Values("Authorization")
		if len(auth) != 1 || !strings.HasPrefix(auth[0], "Bearer ") ||
			subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(auth[0], "Bearer ")), token) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="incus-mcp"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})
}
