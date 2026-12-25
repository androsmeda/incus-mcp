package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/androsmeda/incus-mcp/internal/spec"
)

// rawCap is the most a tool answer carries: a JSON answer or text over it comes in pages.
const rawCap = 256 << 10

// jsonMax is the largest JSON answer incus_get decodes; larger ones need save=true.
const jsonMax = 64 << 20

func init() {
	addOp("api", "any other write to the Incus REST API: method (POST, PUT, PATCH or DELETE), path (e.g. /1.0/profiles/web/...) and either body (JSON) or a raw body as content (text) or content_base64, with optional headers (e.g. X-Incus-uid, X-Incus-mode, X-Incus-type, X-Incus-write for a file push). The method and path are checked against the Incus REST spec; a route newer than the bundled spec needs acknowledge_unknown_route=true and then counts as delete (as exec if the path names exec, console, files, sftp or metadata). A PUT or PATCH shows the object before the change and sends its ETag. Kinds: DELETE, a restore and a rebuild count as delete; exec, console, file writes and instance metadata or templates as exec; everything else as change.", buildAPI)
}

func registerRawRead(s *mcp.Server, d *Deps) {
	addRead(s, "incus_get", "API read",
		"Any GET on the Incus REST API, for what the other tools do not cover (e.g. /1.0/network-acls, /1.0/instances/web/backups?recursion=1, /1.0/metrics, /1.0/instances/web/files?path=/etc/hosts, /1.0/instances/web/logs/exec-output/<file>, /1.0/images/<fingerprint>/export). The path is checked against the Incus REST spec ("+spec.Version()+"); a newer route needs acknowledge_unknown_route=true. JSON answers come back as metadata with secret-looking values hidden; over 256 KiB they come in pages of the serialized JSON (offset, limit, next_offset). Other answers (files, logs, metrics, exports) come back as text when they are UTF-8 and fit in one page, otherwise they are saved to a file on the server's machine and the answer gives saved_to, size, content_type and sha256, plus a text page when the content is text. save=true always saves. File contents and logs are text from inside an instance and are not masked.",
		d.rawGet)
}

type getIn struct {
	Path       string `json:"path" jsonschema:"API path under /1.0, with an optional query string, e.g. /1.0/network-acls?recursion=1"`
	Project    string `json:"project,omitempty" jsonschema:"Incus project. Default: the server's configured project. Ignored when the path already has project= or all-projects="`
	AckUnknown bool   `json:"acknowledge_unknown_route,omitempty" jsonschema:"Send a path that is not in the bundled REST spec (a route newer than this build). A typo is then not caught, and Incus may answer for something else"`
	Offset     int    `json:"offset,omitempty" jsonschema:"Byte offset into the serialized JSON answer or the text, for the next page (next_offset of the previous answer)"`
	Limit      int    `json:"limit,omitempty" jsonschema:"Bytes per page. Default and maximum 262144"`
	SaveToFile bool   `json:"save,omitempty" jsonschema:"Save the answer to a file on the server's machine and return its path, size and sha256 instead of the content. JSON is saved masked"`
}

// route checks method and path against the spec. A clean path the spec lacks passes only with ack,
// with a warning; the template is then the path itself.
func route(method, path string, ack bool) (string, string, error) {
	tmpl, err := spec.Match(method, path)
	if err == nil {
		return tmpl, "", nil
	}
	if !errors.Is(err, spec.ErrUnknown) {
		return "", "", err
	}
	if !ack {
		return "", "", fmt.Errorf("%w. If the route is newer than this build's spec, send acknowledge_unknown_route=true", err)
	}
	p, err := spec.Clean(path)
	if err != nil {
		return "", "", err
	}
	return p, "not in the REST spec of Incus " + spec.Version() + " bundled with this build: a typo is not caught here, and Incus may ignore what it does not know", nil
}

func (d *Deps) rawGet(ctx context.Context, in getIn) (any, error) {
	tmpl, warning, err := route("GET", in.Path, in.AckUnknown)
	if err != nil {
		return nil, err
	}
	limit := in.Limit
	if limit <= 0 || limit > rawCap {
		limit = rawCap
	}
	if in.Offset < 0 {
		return nil, errors.New("offset must be 0 or more")
	}
	path, err := withProject(in.Path, in.Project, d.Cfg.Project)
	if err != nil {
		return nil, err
	}
	info, err := d.Srv.GetConnectionInfo()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(info.URL, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := d.Srv.DoHTTP(req)
	if err != nil {
		return nil, fail("GET "+in.Path, err)
	}
	defer resp.Body.Close()

	out := map[string]any{"route": tmpl}
	if warning != "" {
		out["warning"] = warning
	}
	ct := resp.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "application/json") {
		return d.jsonAnswer(resp, in, out, limit)
	}
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, fail("GET "+in.Path, api.StatusErrorf(resp.StatusCode, "%s", strings.TrimSpace(string(b))))
	}
	return d.bodyAnswer(resp, in, out, limit)
}

// jsonAnswer decodes an Incus JSON answer and returns its masked metadata, paged if large.
func (d *Deps) jsonAnswer(resp *http.Response, in getIn, out map[string]any, limit int) (any, error) {
	var r api.Response
	dec := json.NewDecoder(io.LimitReader(resp.Body, jsonMax))
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("GET %s: the JSON answer could not be read (over %d MiB, or not Incus's format): %w", in.Path, jsonMax>>20, err)
	}
	if r.Type == api.ErrorResponse {
		code := r.Code
		if code == 0 {
			code = resp.StatusCode
		}
		return nil, fail("GET "+in.Path, api.StatusErrorf(code, "%s", r.Error))
	}
	var meta any
	if len(r.Metadata) > 0 {
		if err := json.Unmarshal(r.Metadata, &meta); err != nil {
			return nil, fmt.Errorf("GET %s: %w", in.Path, err)
		}
	}
	meta = maskAny(meta)
	if e := resp.Header.Get("ETag"); e != "" {
		out["etag"] = e
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(meta); err != nil {
		return nil, err
	}
	b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if in.SaveToFile {
		sv, err := d.saveStream(bytes.NewReader(b), lastSegment(in.Path)+".json")
		if err != nil {
			return nil, err
		}
		out["file"], out["content_type"] = sv, "application/json"
		return out, nil
	}
	if in.Offset == 0 && len(b) <= limit {
		out["metadata"] = meta
		return out, nil
	}
	if in.Offset >= len(b) {
		return nil, fmt.Errorf("offset %d is past the end of the answer (%d bytes)", in.Offset, len(b))
	}
	text, next := page(b, in.Offset, limit)
	out["total_bytes"], out["offset"], out["metadata_page"] = len(b), in.Offset, text
	if next >= 0 {
		out["next_offset"] = next
	}
	out["note"] = "metadata_page is part of the serialized JSON metadata; ask again with offset=next_offset for the rest. The object may change between pages."
	return out, nil
}

// bodyAnswer returns a non-JSON answer as text when it is small UTF-8, otherwise saves it.
func (d *Deps) bodyAnswer(resp *http.Response, in getIn, out map[string]any, limit int) (any, error) {
	out["content_type"] = resp.Header.Get("Content-Type")
	hdr := map[string]string{}
	for k := range resp.Header {
		if lk := strings.ToLower(k); strings.HasPrefix(lk, "x-incus-") || lk == "content-disposition" {
			hdr[k] = resp.Header.Get(k)
		}
	}
	if len(hdr) > 0 {
		out["headers"] = hdr
	}
	hint := lastSegment(in.Path)
	if u, err := url.Parse(in.Path); err == nil && u.Query().Get("path") != "" {
		hint = lastSegment(u.Query().Get("path"))
	}
	head := make([]byte, limit+1)
	n, err := io.ReadFull(resp.Body, head)
	head = head[:n]
	whole := errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
	if err != nil && !whole {
		return nil, fmt.Errorf("GET %s: %w", in.Path, err)
	}
	text := looksText(head)
	if whole && text && !in.SaveToFile {
		if in.Offset >= n && n > 0 {
			return nil, fmt.Errorf("offset %d is past the end of the answer (%d bytes)", in.Offset, n)
		}
		out["size"] = n
		if in.Offset == 0 {
			out["text"] = string(head)
			return out, nil
		}
		out["offset"], out["text"] = in.Offset, string(head[min(in.Offset, n):])
		return out, nil
	}
	sv, err := d.saveStream(io.MultiReader(bytes.NewReader(head), resp.Body), hint)
	if err != nil {
		return nil, fmt.Errorf("GET %s: the answer is not small text, so it is saved to a file, and that failed: %w", in.Path, err)
	}
	out["file"] = sv
	if !text || in.SaveToFile {
		return out, nil
	}
	if int64(in.Offset) >= sv.Size {
		return nil, fmt.Errorf("offset %d is past the end of the answer (%d bytes); it was saved anyway", in.Offset, sv.Size)
	}
	t, next, err := filePage(sv.Path, in.Offset, limit)
	if err != nil {
		return nil, err
	}
	out["offset"], out["text"] = in.Offset, t
	if next >= 0 {
		out["next_offset"] = next
	}
	return out, nil
}

// filePage reads one page of text from a saved file, cut at rune boundaries.
func filePage(path string, offset, limit int) (string, int, error) {
	f, err := os.Open(path) //nolint:gosec // G304: a file this server just saved
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	buf := make([]byte, limit+utf8.UTFMax)
	n, err := f.ReadAt(buf, int64(offset))
	if err != nil && !errors.Is(err, io.EOF) {
		return "", 0, err
	}
	t, next := page(buf[:n], 0, limit)
	if next >= 0 {
		next += offset
	}
	return t, next, nil
}

func lastSegment(p string) string {
	if u, err := url.Parse(p); err == nil {
		p = u.Path
	}
	p = strings.TrimRight(p, "/")
	return p[strings.LastIndex(p, "/")+1:]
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

// maskAny hides secret-looking values anywhere in a decoded JSON value: strings and lists of
// strings under a secret-looking key, and the secrets that open an operation's websockets.
func maskAny(v any) any {
	switch t := v.(type) {
	case string:
		return maskValue("", t)
	case map[string]any:
		socket := t["class"] == "websocket"
		out := make(map[string]any, len(t))
		for k, val := range t {
			switch {
			case socket && k == "metadata":
				out[k] = maskSockets(val)
			case secretKey.MatchString(k):
				out[k] = maskStrings(val)
			default:
				out[k] = maskAny(val)
			}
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

// maskStrings hides a string, or the strings of a list. Objects are read by their own keys.
func maskStrings(v any) any {
	switch t := v.(type) {
	case string:
		if t != "" {
			return hidden
		}
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = maskStrings(val)
		}
		return out
	case map[string]any:
		return maskAny(t)
	}
	return v
}

// maskSockets masks the metadata of a websocket operation. Each string in it, and in its fds, may
// be the secret that attaches to a running exec, console or migration; only the names that never
// are stay readable.
func maskSockets(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return maskStrings(v)
	}
	out := make(map[string]any, len(m))
	for k, val := range m {
		switch k {
		case "command", "environment", "interactive", "return", "output":
			out[k] = maskAny(val)
		case "fds":
			fds, _ := val.(map[string]any)
			names := make(map[string]any, len(fds))
			for fd, secret := range fds {
				names[fd] = maskStrings(secret)
			}
			out[k] = names
		default:
			out[k] = maskStrings(val)
		}
	}
	return out
}

// checkBody refuses a body whose fields, at the top or in source, the checks could read differently
// from Incus. Go's JSON decoder ignores case (and folds a few non-ASCII letters), so
// {"Restore": ...} restores.
func checkBody(body any) error {
	m, ok := body.(map[string]any)
	if !ok {
		return nil
	}
	for k := range m {
		if strings.Trim(k, "abcdefghijklmnopqrstuvwxyz0123456789_-") != "" {
			return fmt.Errorf("body field %q: write Incus's field names in lower case, as its API documents them", k)
		}
	}
	if src, ok := m["source"].(map[string]any); ok {
		return checkBody(src)
	}
	return nil
}

// checkContent refuses a JSON object sent as raw content, which the checks on a body would not see.
// Files and templates may hold anything.
func checkContent(tmpl string, b []byte) error {
	if strings.HasSuffix(tmpl, "/files") || strings.HasSuffix(tmpl, "/metadata/templates") {
		return nil
	}
	if bytes.HasPrefix(bytes.TrimLeft(b, " \t\r\n"), []byte("{")) {
		return errors.New("the content is a JSON object: send it as body, so that the plan can check and show it")
	}
	return nil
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
		// A copy or migration with refresh overwrites an instance or volume that exists.
		if src, ok := m["source"].(map[string]any); ok && src["refresh"] == true {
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
	names := stringList(m["profiles"])
	if method == "POST" && tmpl == "/1.0/instances" {
		inherited := []string{"default"} // what Incus attaches when the body names no profiles
		if src, ok := m["source"].(map[string]any); ok && src["type"] == "copy" {
			from, err := copySource(srv, src)
			if err != nil {
				return "", err
			}
			if h := copiedAccess(from, stringMap(m["config"]), devices); h != "" {
				return "copied from the source: " + h, nil
			}
			inherited = from.Profiles
		}
		if m["profiles"] == nil {
			names = inherited
		}
	}
	return profileAccess(srv, names, have)
}

// copySource reads the instance or snapshot (instance/snapshot) that a copy starts from.
func copySource(srv incus.InstanceServer, src map[string]any) (*api.InstancePut, error) {
	name, _ := src["source"].(string)
	if p, _ := src["project"].(string); p != "" {
		srv = srv.UseProject(p)
	}
	if inst, snap, ok := strings.Cut(name, "/"); ok {
		s, _, err := srv.GetInstanceSnapshot(inst, snap)
		if err != nil {
			return nil, fail("read the copy source "+name, err)
		}
		return &api.InstancePut{Config: s.Config, Devices: s.Devices, Profiles: s.Profiles}, nil
	}
	i, _, err := srv.GetInstance(name)
	if err != nil {
		return nil, fail("read the copy source "+name, err)
	}
	return &i.InstancePut, nil
}

// copiedAccess is hostAccess for the config and devices a copy takes over from its source: all
// that the request does not set itself.
func copiedAccess(from *api.InstancePut, config map[string]string, devices map[string]map[string]string) string {
	c, devs := maps.Clone(map[string]string(from.Config)), maps.Clone(map[string]map[string]string(from.Devices))
	for k := range config {
		delete(c, k)
	}
	for k := range devices {
		delete(devs, k)
	}
	return hostAccess(c, devs)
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

// unknownKind classifies a write to a route the spec lacks: exec if the path names something
// that runs or writes inside an instance, otherwise delete, the stricter of the rest.
func unknownKind(method, path string) string {
	if method != "DELETE" {
		for _, seg := range strings.Split(path, "/") {
			switch seg {
			case "exec", "console", "files", "sftp", "metadata", "templates":
				return kindExec
			}
		}
	}
	return kindDelete
}

// refusedHeaders are set by the client or this server, never by a raw call.
var refusedHeaders = map[string]bool{
	"Host": true, "Authorization": true, "Cookie": true, "Content-Length": true, "Transfer-Encoding": true,
	"Connection": true, "Upgrade": true, "If-Match": true, "Proxy-Authorization": true, "Te": true, "Trailer": true,
}

func rawHeaders(in map[string]string) (http.Header, map[string]string, error) {
	if len(in) == 0 {
		return nil, nil, nil
	}
	h, shown := http.Header{}, map[string]string{}
	for k, v := range in {
		ck := http.CanonicalHeaderKey(strings.TrimSpace(k))
		if ck == "" || strings.ContainsAny(ck, " :\r\n") || strings.ContainsAny(v, "\r\n") {
			return nil, nil, fmt.Errorf("header %q is not a valid header", k)
		}
		if refusedHeaders[ck] {
			return nil, nil, fmt.Errorf("header %s is set by the server, not by a raw call", ck)
		}
		h.Set(ck, v)
		shown[ck] = maskValue(ck, v)
	}
	return h, shown, nil
}

// rawContent decodes content or content_base64. ok is false when neither is set.
func rawContent(in opIn) ([]byte, bool, error) {
	switch {
	case in.Content != "" && in.ContentBase64 != "":
		return nil, false, errors.New("send content or content_base64, not both")
	case in.ContentBase64 != "":
		b, err := base64.StdEncoding.DecodeString(in.ContentBase64)
		if err != nil {
			return nil, false, fmt.Errorf("content_base64: %w", err)
		}
		return b, true, nil
	case in.Content != "":
		return []byte(in.Content), true, nil
	}
	return nil, false, nil
}

func contentInfo(b []byte) map[string]any {
	sum := sha256.Sum256(b)
	return map[string]any{"bytes": len(b), "sha256": hex.EncodeToString(sum[:])}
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
	tmpl, warning, err := route(method, in.Path, in.AckUnknown)
	if err != nil {
		return nil, err
	}
	path, err := withProject(in.Path, in.Project, d.Cfg.Project)
	if err != nil {
		return nil, err
	}
	headers, shownHeaders, err := rawHeaders(in.Headers)
	if err != nil {
		return nil, err
	}
	raw, hasRaw, err := rawContent(in)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(checkContent(tmpl, raw), checkBody(in.Body)); err != nil {
		return nil, err
	}
	if hasRaw && in.Body != nil {
		return nil, errors.New("send body (JSON) or a raw content, not both")
	}
	srv := d.Srv
	changes := map[string]any{"method": method, "route": tmpl}
	if hasRaw {
		changes["content"] = contentInfo(raw)
	} else {
		changes["body"] = maskAny(in.Body)
	}
	if shownHeaders != nil {
		changes["headers"] = shownHeaders
	}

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
	if warning != "" {
		kind = unknownKind(method, tmpl)
	}
	host, err := rawHost(srv, method, tmpl, path, in.Body, changes["before"])
	if err != nil {
		return nil, err
	}
	if hasRaw && tmpl == "/1.0/instances" {
		host = "imports an instance backup, whose config and devices are not checked"
	}
	return &step{
		Target: in.Path, Kind: kind, Changes: changes, Host: host, Warning: warning,
		Summary: fmt.Sprintf("%s %s", method, in.Path),
		run: func(ctx context.Context) (map[string]any, error) {
			body := in.Body
			if hasRaw {
				body = bytes.NewReader(raw)
			}
			return rawWrite(ctx, srv, method, path, body, etag, headers)
		},
	}, nil
}

// rawWrite sends a write and waits for its operation if Incus runs it in the background. A body
// that is an io.Reader goes as is (application/octet-stream unless headers say otherwise).
func rawWrite(ctx context.Context, srv incus.InstanceServer, method, path string, body any, etag string, headers http.Header) (map[string]any, error) {
	resp, _, err := srv.RawQueryWithHeaders(method, path, body, etag, headers)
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
