// Package config reads incus-mcp's settings from the environment.
//
// Connection: by default the server connects the way the incus CLI does, through its config
// (remotes and client certificates, $INCUS_CONF or ~/.config/incus). INCUS_MCP_REMOTE picks a
// remote other than the default one. INCUS_MCP_URL overrides that with an explicit address, for
// containers that have no CLI config.
package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// Tool modes.
const (
	ToolsRead = "read" // reads only; no plan, no apply
	ToolsAll  = "all"  // every tool; the switches below still decide what an apply may do
)

// Config holds every setting. Secrets (the HTTP token) are never printed.
type Config struct {
	Remote     string // a remote from the incus CLI config; empty means its default remote
	URL        string // explicit https:// or unix:// address; overrides Remote
	ClientCert string // file paths, used with URL
	ClientKey  string
	ServerCert string // pin the server's certificate (as the CLI does on `remote add`)
	Project    string // default project for tools that take one

	Tools  string // read or all
	Write  bool   // apply may change things
	Delete bool   // apply may delete things
	Exec   bool   // apply may run commands inside instances

	StateDir  string // audit log
	SourceDir string // files-push `source` must resolve inside this directory; default <StateDir>/files

	HTTP         bool
	HTTPAddr     string
	HTTPToken    string
	AllowedHosts []string
}

// FromEnv reads the environment. It returns an error for values it cannot use, never a guess.
func FromEnv(getenv func(string) string) (*Config, error) {
	c := &Config{
		Remote:     strings.TrimSpace(getenv("INCUS_MCP_REMOTE")),
		URL:        strings.TrimSpace(getenv("INCUS_MCP_URL")),
		ClientCert: getenv("INCUS_MCP_CLIENT_CERT"),
		ClientKey:  getenv("INCUS_MCP_CLIENT_KEY"),
		ServerCert: getenv("INCUS_MCP_SERVER_CERT"),
		Project:    orDefault(getenv("INCUS_MCP_PROJECT"), "default"),
		Tools:      orDefault(getenv("INCUS_MCP_TOOLS"), ToolsRead),
		StateDir:   getenv("INCUS_MCP_STATE_DIR"),
		SourceDir:  getenv("INCUS_MCP_SOURCE_DIR"),
		HTTPAddr:   orDefault(getenv("INCUS_MCP_HTTP_ADDR"), "127.0.0.1:8000"),
		HTTPToken:  getenv("INCUS_MCP_HTTP_TOKEN"),
	}

	var err error
	if c.Write, err = flag(getenv, "INCUS_MCP_WRITE"); err != nil {
		return nil, err
	}
	if c.Delete, err = flag(getenv, "INCUS_MCP_DELETE"); err != nil {
		return nil, err
	}
	if c.Exec, err = flag(getenv, "INCUS_MCP_EXEC"); err != nil {
		return nil, err
	}

	if c.Tools != ToolsRead && c.Tools != ToolsAll {
		return nil, fmt.Errorf("INCUS_MCP_TOOLS must be %q or %q, got %q", ToolsRead, ToolsAll, c.Tools)
	}

	switch t := orDefault(getenv("INCUS_MCP_TRANSPORT"), "stdio"); t {
	case "stdio":
	case "http":
		c.HTTP = true
	default:
		return nil, fmt.Errorf("INCUS_MCP_TRANSPORT must be stdio or http, got %q", t)
	}

	for _, h := range strings.Split(getenv("INCUS_MCP_HTTP_ALLOWED_HOSTS"), ",") {
		if h = strings.TrimSpace(h); h != "" {
			c.AllowedHosts = append(c.AllowedHosts, strings.ToLower(h))
		}
	}

	if c.URL != "" && !strings.HasPrefix(c.URL, "https://") && !strings.HasPrefix(c.URL, "unix://") {
		return nil, fmt.Errorf("INCUS_MCP_URL must start with https:// or unix://")
	}
	if c.URL != "" && c.Remote != "" {
		return nil, fmt.Errorf("set INCUS_MCP_URL or INCUS_MCP_REMOTE, not both")
	}
	if strings.HasPrefix(c.URL, "https://") && (c.ClientCert == "") != (c.ClientKey == "") {
		return nil, fmt.Errorf("INCUS_MCP_CLIENT_CERT and INCUS_MCP_CLIENT_KEY go together")
	}

	if c.StateDir == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return nil, fmt.Errorf("no INCUS_MCP_STATE_DIR and no user config dir: %w", err)
		}
		c.StateDir = filepath.Join(dir, "incus-mcp")
	}
	if c.SourceDir == "" {
		c.SourceDir = filepath.Join(c.StateDir, "files")
	}

	if c.HTTP {
		if err := checkToken(c.HTTPToken); err != nil {
			return nil, err
		}
		_, port, err := net.SplitHostPort(c.HTTPAddr)
		if err != nil || port == "" {
			return nil, fmt.Errorf("INCUS_MCP_HTTP_ADDR must be host:port, got %q", c.HTTPAddr)
		}
		if len(c.AllowedHosts) == 0 {
			c.AllowedHosts = []string{"127.0.0.1:" + port, "localhost:" + port, "[::1]:" + port}
		}
	}
	return c, nil
}

func checkToken(t string) error {
	if len(t) < 32 {
		return fmt.Errorf("INCUS_MCP_TRANSPORT=http needs INCUS_MCP_HTTP_TOKEN with at least 32 characters")
	}
	for _, r := range t {
		if r <= ' ' || r > '~' {
			return fmt.Errorf("INCUS_MCP_HTTP_TOKEN must be printable ASCII without spaces")
		}
	}
	return nil
}

func flag(getenv func(string) string, name string) (bool, error) {
	switch v := strings.TrimSpace(getenv(name)); v {
	case "", "0", "false":
		return false, nil
	case "1", "true":
		return true, nil
	default:
		return false, fmt.Errorf("%s must be 1 or 0, got %q", name, v)
	}
}

func orDefault(v, d string) string {
	if v = strings.TrimSpace(v); v == "" {
		return d
	}
	return v
}
