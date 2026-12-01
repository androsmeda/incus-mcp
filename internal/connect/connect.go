// Package connect opens the Incus connection: through the incus CLI config by default, or an
// explicit address from INCUS_MCP_URL.
package connect

import (
	"fmt"
	"os"
	"strings"

	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/cliconfig"

	"github.com/androsmeda/incus-mcp/internal/config"
)

const userAgent = "incus-mcp"

// Open connects and checks that this client is trusted. Incus answers GET /1.0 to untrusted
// clients too, so a successful connection alone proves nothing.
func Open(c *config.Config) (incus.InstanceServer, string, error) {
	srv, where, err := open(c)
	if err != nil {
		return nil, "", err
	}
	if err := Check(srv, where); err != nil {
		return nil, "", err
	}
	return srv, where, nil
}

// Check makes sure the server trusts this client.
func Check(srv incus.InstanceServer, where string) error {
	info, _, err := srv.GetServer()
	if err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	if info.Auth != "trusted" {
		return fmt.Errorf("%s answers, but does not trust this client (auth=%q). Add its certificate with `incus config trust add-certificate`", where, info.Auth)
	}
	return nil
}

func open(c *config.Config) (incus.InstanceServer, string, error) {
	args := &incus.ConnectionArgs{UserAgent: userAgent, SkipGetEvents: true}

	switch {
	case strings.HasPrefix(c.URL, "unix://"):
		path := strings.TrimPrefix(c.URL, "unix://")
		srv, err := incus.ConnectIncusUnix(path, args)
		return srv, c.URL, err

	case strings.HasPrefix(c.URL, "https://"):
		var err error
		if c.ClientCert != "" {
			if args.TLSClientCert, err = readFile(c.ClientCert, "INCUS_MCP_CLIENT_CERT"); err != nil {
				return nil, "", err
			}
			if args.TLSClientKey, err = readFile(c.ClientKey, "INCUS_MCP_CLIENT_KEY"); err != nil {
				return nil, "", err
			}
		}
		if c.ServerCert != "" {
			if args.TLSServerCert, err = readFile(c.ServerCert, "INCUS_MCP_SERVER_CERT"); err != nil {
				return nil, "", err
			}
		}
		srv, err := incus.ConnectIncus(c.URL, args)
		return srv, c.URL, err
	}

	conf, err := cliconfig.LoadConfig("")
	if err != nil {
		return nil, "", fmt.Errorf("incus CLI config: %w", err)
	}
	name := c.Remote
	if name == "" {
		name = conf.DefaultRemote
	}
	if _, ok := conf.Remotes[name]; !ok {
		return nil, "", fmt.Errorf("remote %q is not in the incus CLI config (%s)", name, conf.ConfigDir)
	}
	srv, err := conf.GetInstanceServer(name)
	return srv, "remote " + name, err
}

func readFile(path, name string) (string, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: the operator names these certificate files in the environment
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return string(b), nil
}
