package fake

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lxc/incus/v7/shared/api"
)

// operation is a background task. Writes finish at once; exec finishes when its command ran.
type operation struct {
	mu      sync.Mutex
	op      api.Operation
	done    chan struct{}
	secrets map[string]string // fd name -> secret (exec only)
	conns   map[string]*websocket.Conn
	ready   chan struct{} // closed when every exec websocket is connected
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func defaultExec(cmd []string) (string, string, int) {
	switch {
	case len(cmd) > 0 && cmd[0] == "echo":
		return strings.Join(cmd[1:], " ") + "\n", "", 0
	case len(cmd) > 0 && cmd[0] == "false":
		return "", "", 1
	case len(cmd) > 0 && cmd[0] == "fail":
		return "", "boom\n", 2
	}
	return "", "", 0
}

// serveWrite handles changes and the per-instance reads that the change tools use. It reports
// whether it answered. The caller holds f.mu.
func (f *Incus) serveWrite(w http.ResponseWriter, r *http.Request) bool {
	project := r.URL.Query().Get("project")
	if project == "" {
		project = "default"
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	parts := strings.Split(strings.TrimPrefix(path, "/1.0"), "/")[1:]
	if len(parts) > 0 && parts[0] == "profiles" && r.Method != http.MethodGet {
		return f.serveProfileWrite(w, r, parts)
	}
	if len(parts) == 0 || parts[0] != "instances" {
		return false
	}

	if len(parts) == 1 && r.Method == http.MethodPost {
		var req api.InstancesPost
		if !decode(w, r, &req) {
			return true
		}
		if _, ok := f.Instances[project+"/"+req.Name]; ok {
			f.fail(w, http.StatusConflict, "Instance \""+req.Name+"\" already exists")
			return true
		}
		if req.Source.Type == "image" && req.Source.Alias == "missing/image" {
			f.asyncFail(w, "Failed getting remote image info: Image not found")
			return true
		}
		t := string(req.Type)
		if t == "" {
			t = "container"
		}
		profiles := req.Profiles
		if profiles == nil {
			profiles = []string{"default"}
		}
		f.Instances[project+"/"+req.Name] = &api.InstanceFull{
			Instance: api.Instance{
				Name: req.Name, Project: project, Type: t, Status: "Stopped", CreatedAt: time.Now().UTC(),
				InstancePut:    api.InstancePut{Config: req.Config, Devices: req.Devices, Profiles: profiles, Description: req.Description},
				ExpandedConfig: req.Config,
			},
			State: &api.InstanceState{Status: "Stopped"},
		}
		f.asyncOK(w, nil)
		return true
	}

	if len(parts) < 2 {
		return false
	}
	key := project + "/" + parts[1]
	inst, ok := f.Instances[key]
	if !ok {
		f.fail(w, http.StatusNotFound, "Instance not found")
		return true
	}

	switch {
	case len(parts) == 2 && r.Method == http.MethodPut:
		if m := r.Header.Get("If-Match"); m != "" && m != ETag(inst.Writable()) {
			f.fail(w, http.StatusPreconditionFailed, "ETag doesn't match")
			return true
		}
		var put api.InstancePut
		if !decode(w, r, &put) {
			return true
		}
		if put.Restore != "" {
			found := false
			for _, s := range inst.Snapshots {
				found = found || s.Name == put.Restore
			}
			if !found {
				f.asyncFail(w, "Snapshot not found")
				return true
			}
			inst.Config = api.ConfigMap{"restored-from": put.Restore}
			f.asyncOK(w, nil)
			return true
		}
		inst.Config, inst.Devices, inst.Profiles, inst.Description = put.Config, put.Devices, put.Profiles, put.Description
		expanded := api.ConfigMap{}
		for k, v := range put.Config {
			if k != "user.ignored-by-fake" { // lets a test simulate a key Incus silently drops
				expanded[k] = v
			} else {
				delete(inst.Config, k)
			}
		}
		inst.ExpandedConfig = expanded
		f.asyncOK(w, nil)

	case len(parts) == 2 && r.Method == http.MethodPost:
		var req api.InstancePost
		if !decode(w, r, &req) {
			return true
		}
		if inst.Status == "Running" {
			f.fail(w, http.StatusBadRequest, "Renaming of running instance not allowed")
			return true
		}
		delete(f.Instances, key)
		inst.Name = req.Name
		f.Instances[project+"/"+req.Name] = inst
		f.asyncOK(w, nil)

	case len(parts) == 2 && r.Method == http.MethodDelete:
		if inst.Status == "Running" {
			f.fail(w, http.StatusBadRequest, "Instance is running")
			return true
		}
		delete(f.Instances, key)
		f.asyncOK(w, nil)

	case len(parts) == 3 && parts[2] == "state" && r.Method == http.MethodGet:
		f.sync(w, inst.State, ETag(inst.State))

	case len(parts) == 3 && parts[2] == "state" && r.Method == http.MethodPut:
		var req api.InstanceStatePut
		if !decode(w, r, &req) {
			return true
		}
		next := map[string]string{"start": "Running", "restart": "Running", "unfreeze": "Running", "stop": "Stopped", "freeze": "Frozen"}[req.Action]
		if next == "" {
			f.fail(w, http.StatusBadRequest, "Unknown action")
			return true
		}
		inst.Status, inst.State.Status = next, next
		f.asyncOK(w, nil)

	case len(parts) == 3 && parts[2] == "snapshots" && r.Method == http.MethodGet:
		f.sync(w, inst.Snapshots, "")

	case len(parts) == 3 && parts[2] == "snapshots" && r.Method == http.MethodPost:
		var req api.InstanceSnapshotsPost
		if !decode(w, r, &req) {
			return true
		}
		inst.Snapshots = append(inst.Snapshots, api.InstanceSnapshot{Name: req.Name, Stateful: req.Stateful, CreatedAt: time.Now().UTC()})
		f.asyncOK(w, nil)

	case len(parts) == 4 && parts[2] == "snapshots" && r.Method == http.MethodGet:
		for _, s := range inst.Snapshots {
			if s.Name == parts[3] {
				f.sync(w, s, "")
				return true
			}
		}
		f.fail(w, http.StatusNotFound, "Instance snapshot not found")

	case len(parts) == 4 && parts[2] == "snapshots" && r.Method == http.MethodDelete:
		kept := inst.Snapshots[:0]
		for _, s := range inst.Snapshots {
			if s.Name != parts[3] {
				kept = append(kept, s)
			}
		}
		inst.Snapshots = kept
		f.asyncOK(w, nil)

	case len(parts) == 3 && parts[2] == "console" && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte(f.Console[parts[1]]))

	case len(parts) == 3 && parts[2] == "files" && r.Method == http.MethodGet:
		file, ok := f.Files[parts[1]+":"+r.URL.Query().Get("path")]
		if !ok {
			f.fail(w, http.StatusNotFound, "No such file or directory")
			return true
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Incus-uid", file.UID)
		w.Header().Set("X-Incus-gid", file.GID)
		w.Header().Set("X-Incus-mode", file.Mode)
		w.Header().Set("X-Incus-type", file.Type)
		_, _ = w.Write(file.Content)

	case len(parts) == 3 && parts[2] == "files" && r.Method == http.MethodPost:
		b, err := io.ReadAll(r.Body)
		if err != nil {
			f.fail(w, http.StatusBadRequest, err.Error())
			return true
		}
		key := parts[1] + ":" + r.URL.Query().Get("path")
		file := &File{Content: b, UID: r.Header.Get("X-Incus-uid"), GID: r.Header.Get("X-Incus-gid"),
			Mode: r.Header.Get("X-Incus-mode"), Type: r.Header.Get("X-Incus-type"), ContentType: r.Header.Get("Content-Type")}
		if file.Type == "" {
			file.Type = "file"
		}
		if old, ok := f.Files[key]; ok && r.Header.Get("X-Incus-write") == "append" {
			old.Content = append(old.Content, b...)
			file = old
		}
		f.Files[key] = file
		f.sync(w, map[string]any{}, "")

	case len(parts) == 3 && parts[2] == "exec" && r.Method == http.MethodPost:
		var req api.InstanceExecPost
		if !decode(w, r, &req) {
			return true
		}
		if inst.Status != "Running" {
			f.fail(w, http.StatusBadRequest, "Instance is not running")
			return true
		}
		f.Execs = append(f.Execs, req.Command)
		f.startExec(w, req.Command)

	default:
		return false
	}
	return true
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

// asyncOK answers with a background operation that has already succeeded.
func (f *Incus) asyncOK(w http.ResponseWriter, metadata map[string]any) {
	f.async(w, &operation{op: api.Operation{Class: "task", Status: "Success", StatusCode: api.Success, Metadata: metadata}})
}

// asyncFail answers with a background operation that has already failed.
func (f *Incus) asyncFail(w http.ResponseWriter, msg string) {
	f.async(w, &operation{op: api.Operation{Class: "task", Status: "Failure", StatusCode: api.Failure, Err: msg}})
}

func (f *Incus) async(w http.ResponseWriter, o *operation) {
	o.op.ID = newID()
	o.op.CreatedAt, o.op.UpdatedAt = time.Now().UTC(), time.Now().UTC()
	if o.done == nil {
		o.done = make(chan struct{})
		close(o.done)
	}
	f.opsMu.Lock()
	f.ops[o.op.ID] = o
	f.opsMu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Location", "/1.0/operations/"+o.op.ID)
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "async", "status": "Operation created", "status_code": 100,
		"operation": "/1.0/operations/" + o.op.ID, "metadata": o.op,
	})
}

func (f *Incus) startExec(w http.ResponseWriter, cmd []string) {
	o := &operation{
		op:      api.Operation{Class: "websocket", Status: "Running", StatusCode: api.Running},
		done:    make(chan struct{}),
		ready:   make(chan struct{}),
		secrets: map[string]string{},
		conns:   map[string]*websocket.Conn{},
	}
	fds := map[string]any{}
	for _, fd := range []string{"0", "1", "2", api.SecretNameControl} {
		o.secrets[fd] = newID()
		fds[fd] = o.secrets[fd]
	}
	o.op.Metadata = map[string]any{"fds": fds}
	run := f.Exec

	go func() {
		select {
		case <-o.ready:
		case <-time.After(10 * time.Second):
			o.finish(api.Failure, "websockets never connected", nil)
			return
		}
		stdout, stderr, code := run(cmd)
		send := func(fd, data string) {
			c := o.conns[fd]
			if data != "" {
				_ = c.WriteMessage(websocket.BinaryMessage, []byte(data))
			}
			_ = c.WriteMessage(websocket.TextMessage, []byte{}) // Incus's end-of-stream barrier
		}
		send("1", stdout)
		send("2", stderr)
		o.finish(api.Success, "", map[string]any{"return": float64(code)})
		time.Sleep(50 * time.Millisecond)
		for _, c := range o.conns {
			_ = c.Close()
		}
	}()
	f.async(w, o)
}

func (o *operation) finish(code api.StatusCode, errMsg string, metadata map[string]any) {
	o.mu.Lock()
	o.op.StatusCode, o.op.Status, o.op.Err = code, code.String(), errMsg
	if metadata != nil {
		o.op.Metadata = metadata
	}
	o.op.UpdatedAt = time.Now().UTC()
	o.mu.Unlock()
	close(o.done)
}

var upgrader = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

func (f *Incus) serveOperation(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/1.0/operations/"), "/")
	f.opsMu.Lock()
	o := f.ops[parts[0]]
	f.opsMu.Unlock()
	if o == nil {
		f.fail(w, http.StatusNotFound, "Operation not found")
		return
	}

	switch {
	case len(parts) == 2 && parts[1] == "websocket":
		secret := r.URL.Query().Get("secret")
		fd := ""
		for name, s := range o.secrets {
			if s == secret {
				fd = name
			}
		}
		if fd == "" {
			f.fail(w, http.StatusForbidden, "Wrong secret")
			return
		}
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		o.mu.Lock()
		o.conns[fd] = c
		all := len(o.conns) == len(o.secrets)
		o.mu.Unlock()
		if all {
			close(o.ready)
		}

	case len(parts) == 2 && parts[1] == "wait":
		timeout := 30 * time.Second
		if s, err := strconv.Atoi(r.URL.Query().Get("timeout")); err == nil && s >= 0 {
			timeout = time.Duration(s) * time.Second
		}
		select {
		case <-o.done:
		case <-time.After(timeout):
		case <-r.Context().Done():
			return
		}
		o.mu.Lock()
		op := o.op
		o.mu.Unlock()
		f.sync(w, op, "")

	case len(parts) == 1 && r.Method == http.MethodGet:
		o.mu.Lock()
		op := o.op
		o.mu.Unlock()
		f.sync(w, op, "")

	case len(parts) == 1 && r.Method == http.MethodDelete:
		f.sync(w, nil, "")

	default:
		f.fail(w, http.StatusNotFound, "not found")
	}
}

// serveProfileWrite handles POST, PUT and DELETE on profiles. Profile writes are synchronous in
// Incus, so these answer sync.
func (f *Incus) serveProfileWrite(w http.ResponseWriter, r *http.Request, parts []string) bool {
	switch {
	case len(parts) == 1 && r.Method == http.MethodPost:
		var req api.ProfilesPost
		if !decode(w, r, &req) {
			return true
		}
		if _, ok := f.Profiles[req.Name]; ok {
			f.fail(w, http.StatusConflict, "Profile already exists")
			return true
		}
		f.Profiles[req.Name] = &api.Profile{Name: req.Name, ProfilePut: req.ProfilePut}
		f.sync(w, nil, "")
	case len(parts) == 2:
		p, ok := f.Profiles[parts[1]]
		if !ok {
			f.fail(w, http.StatusNotFound, "Profile not found")
			return true
		}
		switch r.Method {
		case http.MethodPut:
			if m := r.Header.Get("If-Match"); m != "" && m != ETag(p.Writable()) {
				f.fail(w, http.StatusPreconditionFailed, "ETag doesn't match")
				return true
			}
			var put api.ProfilePut
			if !decode(w, r, &put) {
				return true
			}
			p.ProfilePut = put
			f.sync(w, nil, "")
		case http.MethodDelete:
			if len(p.UsedBy) > 0 {
				f.fail(w, http.StatusBadRequest, "Profile is currently in use")
				return true
			}
			delete(f.Profiles, parts[1])
			f.sync(w, nil, "")
		default:
			return false
		}
	default:
		return false
	}
	return true
}

// File is a file inside an instance. The ownership fields hold the X-Incus-* header values.
type File struct {
	Content              []byte
	UID, GID, Mode, Type string
	ContentType          string // of the push that wrote it
}

// serveEvents sends Events (only the types asked for) to a websocket listener, then waits until
// the listener goes away, as Incus keeps the stream open.
func (f *Incus) serveEvents(w http.ResponseWriter, r *http.Request) {
	types := map[string]bool{}
	for _, t := range strings.Split(r.URL.Query().Get("type"), ",") {
		if t != "" {
			types[t] = true
		}
	}
	f.mu.Lock()
	events := f.Events
	f.mu.Unlock()
	c, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer c.Close()
	for _, ev := range events {
		if t, _ := ev["type"].(string); len(types) == 0 || types[t] {
			if err := c.WriteJSON(ev); err != nil {
				return
			}
		}
	}
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			return
		}
	}
}
