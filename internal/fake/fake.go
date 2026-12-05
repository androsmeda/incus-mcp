// Package fake is a small in-memory Incus REST server for tests. It speaks the same response
// format as Incus (sync, async operations, errors, ETags), so the real client library is used
// against it unchanged.
package fake

import (
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

// Incus holds the fake server's state. Tests change it directly.
type Incus struct {
	mu sync.Mutex

	Auth       string // "trusted" unless a test says otherwise
	Clustered  bool
	Instances  map[string]*api.InstanceFull // key: project/name
	Profiles   map[string]*api.Profile
	Networks   map[string]*api.Network
	Leases     map[string][]api.NetworkLease
	Pools      map[string]*api.StoragePool
	Volumes    map[string][]api.StorageVolume
	Images     []api.Image
	Projects   []api.Project
	Warnings   []api.Warning
	Logs       map[string]map[string]string // instance -> file -> content
	Console    map[string]string            // instance -> console log
	Files      map[string]*File             // "instance:path" -> file, for GET and POST .../files
	Metrics    string                       // GET /1.0/metrics, as text
	Extra      map[string]any               // path -> metadata for a GET the fake does not otherwise know
	Events     []map[string]any             // sent to each /1.0/events listener, filtered by type
	Requests   []string                     // "METHOD /path?query", in order
	Operations map[string]*api.Operation

	// Exec decides what a command does in the fake. The default: "echo a b" prints "a b" and a
	// newline; "false" exits 1; "fail" prints "boom" on stderr and exits 2.
	Exec func(cmd []string) (stdout, stderr string, code int)
	// Execs records every command run, in order.
	Execs [][]string

	opsMu sync.Mutex
	ops   map[string]*operation

	srv *httptest.Server
}

// New starts a fake with one running container "web" and one stopped VM "db" in project default.
func New(t *testing.T) *Incus {
	t.Helper()
	f := &Incus{
		Auth:       "trusted",
		Instances:  map[string]*api.InstanceFull{},
		Profiles:   map[string]*api.Profile{},
		Networks:   map[string]*api.Network{},
		Leases:     map[string][]api.NetworkLease{},
		Pools:      map[string]*api.StoragePool{},
		Volumes:    map[string][]api.StorageVolume{},
		Logs:       map[string]map[string]string{},
		Console:    map[string]string{},
		Files:      map[string]*File{},
		Extra:      map[string]any{},
		Metrics:    "# HELP incus_cpu_seconds_total CPU time used.\nincus_cpu_seconds_total{name=\"web\",project=\"default\"} 1.5\n",
		Operations: map[string]*api.Operation{},
		Projects:   []api.Project{{Name: "default"}},
	}
	created := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	f.Instances["default/web"] = &api.InstanceFull{
		Instance: api.Instance{
			Name: "web", Project: "default", Type: "container", Status: "Running", Location: "none", CreatedAt: created,
			InstancePut: api.InstancePut{
				Profiles: []string{"default"},
				Config:   api.ConfigMap{"limits.cpu": "2", "environment.DB_PASSWORD": "s3cret", "user.note": "hello"},
			},
			ExpandedConfig: api.ConfigMap{"limits.cpu": "2", "image.description": "Debian 13", "environment.DB_PASSWORD": "s3cret"},
		},
		State: &api.InstanceState{
			Status: "Running", Processes: 12,
			Memory: api.InstanceStateMemory{Usage: 64 << 20},
			CPU:    api.InstanceStateCPU{Usage: 3_000_000_000},
			Network: map[string]api.InstanceStateNetwork{
				"lo":   {Addresses: []api.InstanceStateNetworkAddress{{Family: "inet", Address: "127.0.0.1", Scope: "local"}}},
				"eth0": {Addresses: []api.InstanceStateNetworkAddress{{Family: "inet", Address: "10.123.45.10", Scope: "global"}}},
			},
		},
		Snapshots: []api.InstanceSnapshot{{Name: "before-upgrade", CreatedAt: created}},
	}
	f.Instances["default/db"] = &api.InstanceFull{
		Instance: api.Instance{
			Name: "db", Project: "default", Type: "virtual-machine", Status: "Stopped", CreatedAt: created,
			InstancePut: api.InstancePut{Profiles: []string{"default"}, Config: api.ConfigMap{}},
		},
		State: &api.InstanceState{Status: "Stopped"},
	}
	f.Profiles["default"] = &api.Profile{Name: "default", UsedBy: []string{"/1.0/instances/web", "/1.0/instances/db"},
		ProfilePut: api.ProfilePut{Devices: api.DevicesMap{"root": {"type": "disk", "path": "/", "pool": "default"}}}}
	f.Networks["incusbr0"] = &api.Network{Name: "incusbr0", Type: "bridge", Managed: true, Status: "Created",
		NetworkPut: api.NetworkPut{Config: api.ConfigMap{"ipv4.address": "10.123.45.1/24"}}}
	f.Leases["incusbr0"] = []api.NetworkLease{{Hostname: "web", Address: "10.123.45.10", Type: "dynamic"}}
	f.Pools["default"] = &api.StoragePool{Name: "default", Driver: "btrfs", Status: "Created"}
	f.Volumes["default"] = []api.StorageVolume{{Name: "data", Type: "custom", ContentType: "filesystem"}}
	f.Logs["web"] = map[string]string{"lxc.log": strings.Repeat("x", 100) + "END"}

	f.ops = map[string]*operation{}
	f.Exec = defaultExec

	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// URL is the fake's https:// address.
func (f *Incus) URL() string { return f.srv.URL }

// CertPEM is the fake's server certificate, for pinning.
func (f *Incus) CertPEM() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.srv.Certificate().Raw}))
}

// Client connects the real Incus client library to the fake over HTTPS, pinning the fake's
// certificate the way the incus CLI pins a remote's.
func (f *Incus) Client(t *testing.T) incus.InstanceServer {
	t.Helper()
	c, err := incus.ConnectIncus(f.URL(), &incus.ConnectionArgs{TLSServerCert: f.CertPEM(), SkipGetEvents: true})
	if err != nil {
		t.Fatalf("connect to fake: %v", err)
	}
	return c
}

// ETag is the fake's ETag for a value: a hash of its JSON, as Incus does.
func ETag(v any) string {
	b, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func (f *Incus) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.Requests = append(f.Requests, r.Method+" "+r.URL.RequestURI())
	f.mu.Unlock()

	// Operations and events block (wait, websockets), so they are served without the state lock.
	if strings.HasPrefix(r.URL.Path, "/1.0/operations/") {
		f.serveOperation(w, r)
		return
	}
	if r.URL.Path == "/1.0/events" {
		f.serveEvents(w, r)
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.serveWrite(w, r) {
		return
	}

	project := r.URL.Query().Get("project")
	if project == "" {
		project = "default"
	}
	allProjects := r.URL.Query().Get("all-projects") == "true"
	path := strings.TrimSuffix(r.URL.Path, "/")
	parts := strings.Split(strings.TrimPrefix(path, "/1.0"), "/")[1:] // "/1.0/instances/web" -> [instances web]

	switch {
	case path == "/1.0" && r.Method == http.MethodGet:
		f.sync(w, f.serverInfo(), "")
	case path == "/1.0/resources":
		f.sync(w, api.Resources{CPU: api.ResourcesCPU{Total: 4}}, "")

	case path == "/1.0/instances" && r.Method == http.MethodGet:
		list := []api.InstanceFull{}
		for _, i := range f.Instances {
			if allProjects || i.Project == project {
				list = append(list, *i)
			}
		}
		f.sync(w, list, "")
	case len(parts) == 2 && parts[0] == "instances" && r.Method == http.MethodGet:
		i, ok := f.Instances[project+"/"+parts[1]]
		if !ok {
			f.fail(w, http.StatusNotFound, "Instance not found")
			return
		}
		f.sync(w, i, ETag(i.Writable()))
	case len(parts) == 3 && parts[0] == "instances" && parts[2] == "logs" && r.Method == http.MethodGet:
		files := []string{}
		for name := range f.Logs[parts[1]] {
			files = append(files, "/1.0/instances/"+parts[1]+"/logs/"+name)
		}
		f.sync(w, files, "")
	case len(parts) == 4 && parts[0] == "instances" && parts[2] == "logs" && r.Method == http.MethodGet:
		content, ok := f.Logs[parts[1]][parts[3]]
		if !ok {
			f.fail(w, http.StatusNotFound, "Log file not found")
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte(content))

	case path == "/1.0/profiles" && r.Method == http.MethodGet:
		list := []api.Profile{}
		for _, p := range f.Profiles {
			list = append(list, *p)
		}
		f.sync(w, list, "")
	case len(parts) == 2 && parts[0] == "profiles" && r.Method == http.MethodGet:
		p, ok := f.Profiles[parts[1]]
		if !ok {
			f.fail(w, http.StatusNotFound, "Profile not found")
			return
		}
		f.sync(w, p, ETag(p.Writable()))

	case path == "/1.0/networks" && r.Method == http.MethodGet:
		list := []api.Network{}
		for _, n := range f.Networks {
			list = append(list, *n)
		}
		f.sync(w, list, "")
	case len(parts) == 2 && parts[0] == "networks" && r.Method == http.MethodGet:
		n, ok := f.Networks[parts[1]]
		if !ok {
			f.fail(w, http.StatusNotFound, "Network not found")
			return
		}
		f.sync(w, n, ETag(n.Writable()))
	case len(parts) == 3 && parts[0] == "networks" && parts[2] == "state":
		f.sync(w, api.NetworkState{State: "up"}, "")
	case len(parts) == 3 && parts[0] == "networks" && parts[2] == "leases":
		f.sync(w, f.Leases[parts[1]], "")

	case path == "/1.0/storage-pools" && r.Method == http.MethodGet:
		list := []api.StoragePool{}
		for _, p := range f.Pools {
			list = append(list, *p)
		}
		f.sync(w, list, "")
	case len(parts) == 2 && parts[0] == "storage-pools" && r.Method == http.MethodGet:
		p, ok := f.Pools[parts[1]]
		if !ok {
			f.fail(w, http.StatusNotFound, "Storage pool not found")
			return
		}
		f.sync(w, p, ETag(p.Writable()))
	case len(parts) == 3 && parts[0] == "storage-pools" && parts[2] == "resources":
		f.sync(w, api.ResourcesStoragePool{Space: api.ResourcesStoragePoolSpace{Used: 10 << 30, Total: 66 << 30}}, "")
	case len(parts) == 3 && parts[0] == "storage-pools" && parts[2] == "volumes":
		f.sync(w, f.Volumes[parts[1]], "")

	case path == "/1.0/images":
		f.sync(w, f.Images, "")
	case path == "/1.0/projects":
		f.sync(w, f.Projects, "")
	case path == "/1.0/cluster/members":
		f.sync(w, []api.ClusterMember{{ServerName: "server1", Status: "Online",
			ClusterMemberPut: api.ClusterMemberPut{Config: api.ConfigMap{"scheduler.instance": "all", "user.backup_token": "t0ken"}}}}, "")
	case path == "/1.0/operations":
		ops := map[string][]api.Operation{"running": {}}
		for _, o := range f.Operations {
			ops["running"] = append(ops["running"], *o)
		}
		f.sync(w, ops, "")
	case path == "/1.0/warnings":
		f.sync(w, f.Warnings, "")
	case path == "/1.0/metrics" && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte(f.Metrics))
	default:
		if v, ok := f.Extra[path]; ok && r.Method == http.MethodGet {
			f.sync(w, v, "")
			return
		}
		f.fail(w, http.StatusNotFound, "not found")
	}
}

func (f *Incus) serverInfo() api.Server {
	return api.Server{
		ServerUntrusted: api.ServerUntrusted{
			APIVersion: "1.0", Auth: f.Auth,
			APIExtensions: allExtensions,
			ServerPut:     api.ServerPut{Config: api.ConfigMap{"core.https_address": "10.123.45.1:8443", "loki.auth.password": "pw", "network.ovn.client_key": "-----BEGIN PRIVATE KEY-----"}}, // ci: ok (fake config for the masking tests, no key)
		},
		Environment: api.ServerEnvironment{
			ServerName: "server1", ServerVersion: "6.0.4", ServerClustered: f.Clustered,
			Storage: "btrfs", Driver: "lxc | qemu", KernelVersion: "6.12.0", OSName: "Debian GNU/Linux", OSVersion: "13",
		},
	}
}

func (f *Incus) sync(w http.ResponseWriter, metadata any, etag string) {
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "sync", "status": "Success", "status_code": 200, "metadata": metadata,
	})
}

func (f *Incus) fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": msg, "error_code": code})
}
