package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/androsmeda/incus-mcp/internal/spec"
)

const rawCap = 256 << 10

func init() {
	addOp("api", "any other write to the Incus REST API: method (POST, PUT, PATCH or DELETE), path (e.g. /1.0/profiles/web/...) and body. The method and path are checked against the Incus REST spec. A PUT or PATCH shows the object before the change and sends its ETag. Kinds: DELETE, a restore and a rebuild count as delete; exec, console, file writes and instance metadata or templates as exec; everything else as change.", buildAPI)
}

func registerRawRead(s *mcp.Server, d *Deps) {
	addRead(s, "incus_get", "API read",
		"Any GET on the Incus REST API, for what the other tools do not cover (e.g. /1.0/network-acls, /1.0/instances/web/backups?recursion=1, /1.0/storage-pools/default/volumes/custom/data/snapshots). The path is checked against the Incus REST spec ("+spec.Version()+"). Secret-looking values are hidden; answers over 256 KiB are refused, so narrow them with recursion=0 or a filter.",
		d.rawGet)
}

type getIn struct {
	Path    string `json:"path" jsonschema:"API path under /1.0, with an optional query string, e.g. /1.0/network-acls?recursion=1"`
	Project string `json:"project,omitempty" jsonschema:"Incus project. Default: the server's configured project. Ignored when the path already has project= or all-projects="`
}

func (d *Deps) rawGet(_ context.Context, in getIn) (any, error) {
	tmpl, err := spec.Match("GET", in.Path)
	if err != nil {
		return nil, err
	}
	path, err := withProject(in.Path, in.Project, d.Cfg.Project)
	if err != nil {
		return nil, err
	}
	resp, etag, err := d.Srv.RawQuery("GET", path, nil, "")
	if err != nil {
		return nil, fail("GET "+in.Path, err)
	}
	var meta any
	if len(resp.Metadata) > 0 {
		if err := json.Unmarshal(resp.Metadata, &meta); err != nil {
			return nil, fmt.Errorf("GET %s: %w", in.Path, err)
		}
	}
	meta = maskAny(meta)
	if b, _ := json.Marshal(meta); len(b) > rawCap {
		return nil, fmt.Errorf("the answer is %d KiB, over the 256 KiB limit; ask for less (recursion=0, a filter, or a narrower path)", len(b)>>10)
	}
	return map[string]any{"route": tmpl, "etag": etag, "metadata": meta}, nil
}

// withProject adds ?project= unless the path names a project already.
func withProject(raw, project, def string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	q := u.Query()
	if q.Get("project") == "" && q.Get("all-projects") == "" {
		if project = strings.TrimSpace(project); project == "" {
			project = def
		}
		q.Set("project", project)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// maskAny hides secret-looking string values anywhere in a decoded JSON value.
func maskAny(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if s, ok := val.(string); ok && s != "" && secretKey.MatchString(k) {
				out[k] = hidden
				continue
			}
			out[k] = maskAny(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = maskAny(val)
		}
		return out
	}
	return v
}

// rawKind decides which switch a raw write needs.
func rawKind(method, tmpl string, body any) string {
	switch {
	case method == "DELETE", strings.HasSuffix(tmpl, "/rebuild"): // a rebuild wipes the disk
		return kindDelete
	case strings.HasSuffix(tmpl, "/files"), // instance files, and files in a volume an instance may mount
		strings.HasPrefix(tmpl, "/1.0/instances/{name}/") &&
			(strings.HasSuffix(tmpl, "/exec") || strings.HasSuffix(tmpl, "/console") || strings.Contains(tmpl, "/metadata")):
		// metadata templates are written into the instance's disk when it starts
		return kindExec
	}
	if m, ok := body.(map[string]any); ok {
		if r, ok := m["restore"].(string); ok && r != "" {
			return kindDelete
		}
	}
	return kindChange
}

// rawHost applies hostAccess to a raw write, the way the ops do: config, devices and newly
// attached profiles of instances, profiles and networks, and any change to who Incus trusts.
func rawHost(srv incus.InstanceServer, method, tmpl, path string, body, before any) (string, error) {
	if method == "DELETE" {
		return "", nil
	}
	if strings.HasPrefix(tmpl, "/1.0/certificates") || tmpl == "/1.0/cluster/certificate" || tmpl == "/1.0/cluster/members" {
		return "changes which clients or servers Incus trusts", nil
	}
	m, ok := body.(map[string]any)
	scoped := strings.HasPrefix(tmpl, "/1.0/instances") || strings.HasPrefix(tmpl, "/1.0/profiles") || strings.HasPrefix(tmpl, "/1.0/networks")
	if !ok || !scoped {
		return "", nil
	}
	devices := map[string]map[string]string{}
	if devs, ok := m["devices"].(map[string]any); ok {
		for name, dev := range devs {
			devices[name] = stringMap(dev)
		}
	}
	if h := hostAccess(stringMap(m["config"]), devices); h != "" {
		return h, nil
	}
	if !strings.HasPrefix(tmpl, "/1.0/instances") {
		return "", nil
	}
	var have []string
	if b, ok := before.(map[string]any); ok {
		have = stringList(b["profiles"])
	}
	u, err := url.Parse(path)
	if err != nil {
		return "", err
	}
	if p := u.Query().Get("project"); p != "" {
		srv = srv.UseProject(p)
	}
	return profileAccess(srv, stringList(m["profiles"]), have)
}

func stringList(v any) []string {
	var out []string
	if l, ok := v.([]any); ok {
		for _, x := range l {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func buildAPI(d *Deps, in opIn) (*step, error) {
	method := strings.ToUpper(strings.TrimSpace(in.Method))
	switch method {
	case "POST", "PUT", "PATCH", "DELETE":
	case "GET":
		return nil, errors.New("GET does not change anything; use incus_get")
	default:
		return nil, fmt.Errorf("method must be POST, PUT, PATCH or DELETE, got %q", in.Method)
	}
	tmpl, err := spec.Match(method, in.Path)
	if err != nil {
		return nil, err
	}
	path, err := withProject(in.Path, in.Project, d.Cfg.Project)
	if err != nil {
		return nil, err
	}
	srv := d.Srv
	changes := map[string]any{"method": method, "route": tmpl, "body": maskAny(in.Body)}

	etag := ""
	if method == "PUT" || method == "PATCH" {
		if _, err := spec.Match("GET", in.Path); err == nil {
			resp, e, err := srv.RawQuery("GET", path, nil, "")
			if err != nil {
				return nil, fail("read "+in.Path+" before changing it", err)
			}
			etag = e
			var before any
			_ = json.Unmarshal(resp.Metadata, &before)
			changes["before"] = maskAny(before)
		}
	}
	kind := rawKind(method, tmpl, in.Body)
	host, err := rawHost(srv, method, tmpl, path, in.Body, changes["before"])
	if err != nil {
		return nil, err
	}
	return &step{
		Target: in.Path, Kind: kind, Changes: changes, Host: host,
		Summary: fmt.Sprintf("%s %s", method, in.Path),
		run: func(ctx context.Context) (map[string]any, error) {
			return rawWrite(ctx, srv, method, path, in.Body, etag)
		},
	}, nil
}

// rawWrite sends a write and waits for its operation if Incus runs it in the background.
func rawWrite(ctx context.Context, srv incus.InstanceServer, method, path string, body any, etag string) (map[string]any, error) {
	resp, _, err := srv.RawQuery(method, path, body, etag)
	if err != nil {
		return nil, fail(method+" "+path, err)
	}
	out := map[string]any{"status_code": resp.StatusCode}
	if resp.Type == api.AsyncResponse {
		id := resp.Operation[strings.LastIndex(resp.Operation, "/")+1:]
		op, err := waitOperation(ctx, srv, id, 15*time.Minute)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", method, path, err)
		}
		out["operation"] = map[string]any{"id": op.ID, "status": op.Status, "metadata": maskAny(toAny(op.Metadata))}
		return out, nil
	}
	if len(resp.Metadata) > 0 && string(resp.Metadata) != "{}" && string(resp.Metadata) != "null" {
		var meta any
		_ = json.Unmarshal(resp.Metadata, &meta)
		out["metadata"] = maskAny(meta)
	}
	return out, nil
}

// waitOperation waits in rounds of up to 30 s, so a cancelled context is noticed.
func waitOperation(ctx context.Context, srv incus.InstanceServer, id string, limit time.Duration) (*api.Operation, error) {
	deadline := time.Now().Add(limit)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		op, _, err := srv.GetOperationWait(id, 30)
		if err != nil {
			return nil, err
		}
		switch op.StatusCode {
		case api.Success:
			return op, nil
		case api.Failure, api.Cancelled:
			return nil, fmt.Errorf("operation %s: %s", op.Status, op.Err)
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("operation %s still %s after %s", id, op.Status, limit)
		}
	}
}

func toAny(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}
