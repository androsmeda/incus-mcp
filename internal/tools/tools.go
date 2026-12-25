// Package tools defines the MCP tools. Reads are separate tools with typed inputs; every change
// goes through incus_plan and incus_apply.
package tools

import (
	"context"
	"regexp"
	"sort"
	"strings"

	incus "github.com/lxc/incus/v7/client"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/androsmeda/incus-mcp/internal/audit"
	"github.com/androsmeda/incus-mcp/internal/config"
)

// Deps is what the tools need.
type Deps struct {
	Srv   incus.InstanceServer
	Cfg   *config.Config
	Audit *audit.Log

	plans *plans
}

// Register adds the tools the configured mode allows: reads always, incus_plan and incus_apply
// only with INCUS_MCP_TOOLS=all.
func Register(s *mcp.Server, d *Deps) {
	registerReads(s, d)
	registerRawRead(s, d)
	registerEvents(s, d)
	if d.Cfg.Tools == config.ToolsAll {
		if d.Audit == nil {
			panic("tools: INCUS_MCP_TOOLS=all needs an audit log")
		}
		d.plans = newPlans()
		registerChanges(s, d)
	}
}

func ptr[T any](v T) *T { return &v }

// addRead registers a read-only tool. Reads touch only the Incus server, so they are closed-world.
func addRead[In any](s *mcp.Server, name, title, desc string, h func(context.Context, In) (any, error)) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        name,
		Description: desc,
		Annotations: &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, OpenWorldHint: ptr(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		out, err := h(ctx, in)
		if err != nil {
			return nil, nil, err
		}
		return nil, out, nil
	})
}

// project returns a client for the given project, or the configured default.
func (d *Deps) project(p string) incus.InstanceServer {
	if p = strings.TrimSpace(p); p == "" {
		p = d.Cfg.Project
	}
	return d.Srv.UseProject(p)
}

// secretKey matches config keys whose values are credentials. Their values are replaced in every
// answer; the key stays, so a model can still see that it is set.
// The provider environment of ACME and cloud-init's user and vendor data hold credentials as free
// text, so they are hidden whole.
var secretKey = regexp.MustCompile(`(?i)(password|passwd|passphrase|secret|token|systemd\.credential|cookie|webhook|hmac|(^|[._-])(pass|pwd|psk|dsn)$|[._-]key$|private[._-]?key|client[._-]?key|api[._-]?key|provider\.environment|(user|vendor)-data)`)

// urlCreds is the password in scheme://user:password@host, in any value.
var urlCreds = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://[^\s:/@]*:)[^\s/@]+@`)

const hidden = "<hidden>"

// maskValue hides the value of a secret-looking key, and a URL's password in any other value.
func maskValue(k, v string) string {
	if v != "" && secretKey.MatchString(k) {
		return hidden
	}
	return urlCreds.ReplaceAllString(v, "${1}"+hidden+"@")
}

func maskConfig(c map[string]string) map[string]string {
	if c == nil {
		return nil
	}
	out := make(map[string]string, len(c))
	for k, v := range c {
		out[k] = maskValue(k, v)
	}
	return out
}

func maskDevices(devs map[string]map[string]string) map[string]map[string]string {
	if devs == nil {
		return nil
	}
	out := make(map[string]map[string]string, len(devs))
	for name, d := range devs {
		out[name] = maskConfig(d)
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
