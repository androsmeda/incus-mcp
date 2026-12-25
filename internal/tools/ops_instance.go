package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

func init() {
	addOp("instance-create", "create an instance from image (images:<alias> or a local alias or fingerprint), with type, profiles, config, devices, description; start=true starts it. Needs name and image.", buildCreate)
	addOp("instance-update", "change an instance's config (config to set, unset to remove), devices (devices to add or replace, remove_devices), profiles (replaces the list) or description. Shows each key's before and after.", buildUpdate)
	addOp("instance-state", "start, stop, restart, freeze or unfreeze an instance (action; force and timeout for stop and restart).", buildState)
	addOp("instance-rename", "rename a stopped instance to new_name.", buildRename)
	addOp("instance-delete", "delete an instance with its snapshots. A running instance needs force=true, which stops it first. Counts as a delete.", buildDelete)
	addOp("snapshot-create", "snapshot an instance (snapshot name optional, stateful, expires).", buildSnapshotCreate)
	addOp("snapshot-restore", "restore an instance to a snapshot. Its current disk is overwritten, so this counts as a delete.", buildSnapshotRestore)
	addOp("snapshot-delete", "delete one snapshot of an instance.", buildSnapshotDelete)
	addOp("exec", "run a command inside a running instance (command, env, cwd, user, timeout). Returns exit code, stdout and stderr (each capped at 64 KiB; longer output is saved in full to a file on this server's machine and full_output gives its path, size and sha256). Counts as exec.", buildExec)
}

func notFound(err error) bool {
	_, ok := api.StatusErrorMatch(err, http.StatusNotFound)
	return ok
}

// getInstance reads an instance with its ETag, with a clear error when it is missing.
func getInstance(srv incus.InstanceServer, name string) (*api.Instance, string, error) {
	if err := needName(name); err != nil {
		return nil, "", err
	}
	inst, etag, err := srv.GetInstance(name)
	if notFound(err) {
		return nil, "", fmt.Errorf("instance %q does not exist in this project", name)
	}
	if err != nil {
		return nil, "", fail("get instance "+name, err)
	}
	return inst, etag, nil
}

// instance-create

var fingerprintRE = regexp.MustCompile(`^[0-9a-f]{12,64}$`)

func imageSource(image string) (api.InstanceSource, error) {
	image = strings.TrimSpace(image)
	switch {
	case image == "":
		return api.InstanceSource{}, errors.New("image is required, e.g. images:debian/13")
	case strings.HasPrefix(image, "images:"):
		return api.InstanceSource{Type: "image", Mode: "pull", Server: "https://images.linuxcontainers.org",
			Protocol: "simplestreams", Alias: strings.TrimPrefix(image, "images:")}, nil
	case strings.Contains(image, ":"):
		return api.InstanceSource{}, fmt.Errorf("image %q: only the images: remote is known; use images:<alias> or a local alias or fingerprint", image)
	case fingerprintRE.MatchString(image):
		return api.InstanceSource{Type: "image", Fingerprint: image}, nil
	}
	return api.InstanceSource{Type: "image", Alias: image}, nil
}

func buildCreate(d *Deps, in opIn) (*step, error) {
	if err := validName("instance name", in.Name); err != nil {
		return nil, err
	}
	src, err := imageSource(in.Image)
	if err != nil {
		return nil, err
	}
	t, err := instanceType(in.Type)
	if err != nil {
		return nil, err
	}
	if t == api.InstanceTypeAny {
		t = api.InstanceTypeContainer
	}
	srv := d.project(in.Project)
	if _, _, err := srv.GetInstance(in.Name); err == nil {
		return nil, fmt.Errorf("instance %q already exists", in.Name)
	} else if !notFound(err) {
		return nil, fail("check instance "+in.Name, err)
	}
	attached := in.Profiles
	if attached == nil {
		attached = []string{"default"} // what Incus attaches when none are named
	}
	host, err := profileAccess(srv, attached, nil)
	if err != nil {
		return nil, err
	}
	if h := hostAccess(in.Config, in.Devices); h != "" {
		host = h
	}
	req := api.InstancesPost{Name: in.Name, Type: t, Source: src, InstancePut: api.InstancePut{
		Config: in.Config, Devices: in.Devices, Profiles: in.Profiles,
	}}
	if in.Description != nil {
		req.Description = *in.Description
	}
	summary := fmt.Sprintf("create %s %s from %s", t, in.Name, in.Image)
	if in.Start {
		summary += ", then start it"
	}
	return &step{
		Target: in.Name, Kind: kindCreate, Summary: summary, Host: host,
		Changes: map[string]any{"config": maskedDiff(nil, in.Config), "devices": maskDevices(in.Devices), "profiles": in.Profiles},
		run: func(ctx context.Context) (map[string]any, error) {
			op, err := srv.CreateInstance(req)
			if err != nil {
				return nil, fail("create "+in.Name, err)
			}
			if err := wait(ctx, op, 15*time.Minute); err != nil {
				return nil, fail("create "+in.Name, err)
			}
			if in.Start {
				op, err := srv.UpdateInstanceState(in.Name, api.InstanceStatePut{Action: "start", Timeout: -1}, "")
				if err == nil {
					err = wait(ctx, op, 5*time.Minute)
				}
				if err != nil {
					return nil, fmt.Errorf("created %s, but starting it failed: %w", in.Name, err)
				}
			}
			inst, _, err := srv.GetInstance(in.Name)
			if err != nil {
				return nil, fmt.Errorf("created %s, but reading it back failed: %w", in.Name, err)
			}
			if err := checkKept(inst, in.Config, nil, in.Devices, nil); err != nil {
				return nil, err
			}
			return map[string]any{"name": inst.Name, "status": inst.Status, "type": inst.Type, "location": inst.Location}, nil
		},
	}, nil
}

// instance-update

func buildUpdate(d *Deps, in opIn) (*step, error) {
	srv := d.project(in.Project)
	inst, etag, err := getInstance(srv, in.Name)
	if err != nil {
		return nil, err
	}
	put := inst.Writable()
	// Empty maps, not nil, on both sides: an instance without own devices must not look changed.
	if put.Config == nil {
		put.Config = api.ConfigMap{}
	}
	if put.Devices == nil {
		put.Devices = api.DevicesMap{}
	}
	before := api.InstancePut{
		Config: maps.Clone(put.Config), Devices: cloneDevices(put.Devices),
		Profiles: slices.Clone(put.Profiles), Description: put.Description,
	}
	for k, v := range in.Config {
		put.Config[k] = v
	}
	for _, k := range in.Unset {
		if _, ok := put.Config[k]; !ok {
			return nil, fmt.Errorf("unset: %q is not set on the instance itself (it may come from a profile; see expanded_config)", k)
		}
		delete(put.Config, k)
	}
	for name, dev := range in.Devices {
		put.Devices[name] = dev
	}
	for _, name := range in.Remove {
		if _, ok := put.Devices[name]; !ok {
			return nil, fmt.Errorf("remove_devices: %q is not a device of the instance itself (it may come from a profile)", name)
		}
		delete(put.Devices, name)
	}
	host := hostAccess(in.Config, in.Devices)
	if in.Profiles != nil {
		h, err := profileAccess(srv, in.Profiles, before.Profiles)
		if err != nil {
			return nil, err
		}
		if host == "" {
			host = h
		}
		put.Profiles = in.Profiles
	}
	if in.Description != nil {
		put.Description = *in.Description
	}

	changes := map[string]any{}
	if diff := maskedDiff(before.Config, put.Config); len(diff) > 0 {
		changes["config"] = diff
	}
	if !jsonEqual(before.Devices, put.Devices) {
		changes["devices"] = map[string]any{"from": maskDevices(before.Devices), "to": maskDevices(put.Devices)}
	}
	if !jsonEqual(before.Profiles, put.Profiles) {
		changes["profiles"] = map[string]any{"from": before.Profiles, "to": put.Profiles}
	}
	if before.Description != put.Description {
		changes["description"] = map[string]any{"from": before.Description, "to": put.Description}
	}
	if len(changes) == 0 {
		return nil, errors.New("nothing to change: the instance already has these values")
	}
	st := &step{
		Target: in.Name, Kind: kindChange, Changes: changes, Host: host,
		Summary: fmt.Sprintf("update %s: %s", in.Name, strings.Join(sortedKeys(changes), ", ")),
		run: func(ctx context.Context) (map[string]any, error) {
			op, err := srv.UpdateInstance(in.Name, put, etag)
			if err == nil {
				err = wait(ctx, op, 5*time.Minute)
			}
			if err != nil {
				return nil, fail("update "+in.Name, err)
			}
			after, _, err := srv.GetInstance(in.Name)
			if err != nil {
				return nil, fmt.Errorf("updated %s, but reading it back failed: %w", in.Name, err)
			}
			if err := checkKept(after, in.Config, in.Unset, in.Devices, in.Remove); err != nil {
				return nil, err
			}
			return map[string]any{"name": in.Name, "status": after.Status, "changed": sortedKeys(changes)}, nil
		},
	}
	if inst.Status == "Running" && touchesBootKeys(in) {
		st.Warning = "some of these keys only take effect after a restart"
	}
	return st, nil
}

func touchesBootKeys(in opIn) bool {
	for k := range in.Config {
		if strings.HasPrefix(k, "security.") || strings.HasPrefix(k, "raw.") || strings.HasPrefix(k, "boot.") ||
			strings.HasPrefix(k, "linux.kernel_modules") || k == "limits.memory.hugepages" {
			return true
		}
	}
	return len(in.Unset) > 0 || len(in.Remove) > 0
}

// checkKept reads back what an update sent. Incus ignores config keys it does not know, so a
// write can succeed and still not do what it said.
func checkKept(inst *api.Instance, set map[string]string, unset []string, devices map[string]map[string]string, removed []string) error {
	var lost []string
	for k, v := range set {
		if inst.Config[k] != v {
			lost = append(lost, "config "+k)
		}
	}
	for _, k := range unset {
		if _, ok := inst.Config[k]; ok {
			lost = append(lost, "unset "+k)
		}
	}
	for name, dev := range devices {
		if !jsonEqual(map[string]string(inst.Devices[name]), dev) {
			lost = append(lost, "device "+name)
		}
	}
	for _, name := range removed {
		if _, ok := inst.Devices[name]; ok {
			lost = append(lost, "remove device "+name)
		}
	}
	if len(lost) > 0 {
		sort.Strings(lost)
		return fmt.Errorf("the write was accepted, but Incus did not keep: %s. Check the key names against the Incus documentation", strings.Join(lost, ", "))
	}
	return nil
}

func cloneDevices(d api.DevicesMap) api.DevicesMap {
	if d == nil {
		return nil
	}
	out := api.DevicesMap{}
	for k, v := range d {
		out[k] = maps.Clone(v)
	}
	return out
}

// instance-state

var stateNeeds = map[string]struct {
	from []string
	to   string
}{
	"start":    {[]string{"Stopped"}, "Running"},
	"stop":     {[]string{"Running", "Frozen"}, "Stopped"},
	"restart":  {[]string{"Running"}, "Running"},
	"freeze":   {[]string{"Running"}, "Frozen"},
	"unfreeze": {[]string{"Frozen"}, "Running"},
}

func buildState(d *Deps, in opIn) (*step, error) {
	need, ok := stateNeeds[in.Action]
	if !ok {
		return nil, fmt.Errorf("action must be start, stop, restart, freeze or unfreeze, got %q", in.Action)
	}
	srv := d.project(in.Project)
	inst, _, err := getInstance(srv, in.Name)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(need.from, inst.Status) {
		return nil, fmt.Errorf("%s is %s; %s needs it to be %s", in.Name, inst.Status, in.Action, strings.Join(need.from, " or "))
	}
	timeout := in.Timeout
	if timeout <= 0 {
		timeout = 30
	}
	req := api.InstanceStatePut{Action: in.Action, Force: in.Force, Timeout: timeout}
	summary := fmt.Sprintf("%s %s (%s -> %s)", in.Action, in.Name, inst.Status, need.to)
	if in.Force {
		summary += ", forced"
	}
	return &step{
		Target: in.Name, Kind: kindChange, Summary: summary,
		run: func(ctx context.Context) (map[string]any, error) {
			op, err := srv.UpdateInstanceState(in.Name, req, "")
			if err == nil {
				err = wait(ctx, op, time.Duration(timeout+60)*time.Second)
			}
			if err != nil {
				return nil, fail(in.Action+" "+in.Name, err)
			}
			st, _, err := srv.GetInstanceState(in.Name)
			if err != nil {
				return nil, fmt.Errorf("%s %s done, but reading its state failed: %w", in.Action, in.Name, err)
			}
			if st.Status != need.to {
				return nil, fmt.Errorf("%s %s finished, but the instance is %s, not %s", in.Action, in.Name, st.Status, need.to)
			}
			return map[string]any{"name": in.Name, "status": st.Status}, nil
		},
	}, nil
}

// instance-rename

func buildRename(d *Deps, in opIn) (*step, error) {
	srv := d.project(in.Project)
	inst, _, err := getInstance(srv, in.Name)
	if err != nil {
		return nil, err
	}
	if err := validName("new_name", in.NewName); err != nil {
		return nil, err
	}
	if inst.Status != "Stopped" {
		return nil, fmt.Errorf("%s is %s; stop it first (an instance-state step before this one)", in.Name, inst.Status)
	}
	if _, _, err := srv.GetInstance(in.NewName); err == nil {
		return nil, fmt.Errorf("an instance named %q already exists", in.NewName)
	}
	return &step{
		Target: in.Name, Kind: kindChange, Summary: fmt.Sprintf("rename %s to %s", in.Name, in.NewName),
		run: func(ctx context.Context) (map[string]any, error) {
			op, err := srv.RenameInstance(in.Name, api.InstancePost{Name: in.NewName})
			if err == nil {
				err = wait(ctx, op, 5*time.Minute)
			}
			if err != nil {
				return nil, fail("rename "+in.Name, err)
			}
			return map[string]any{"name": in.NewName}, nil
		},
	}, nil
}

// instance-delete

func buildDelete(d *Deps, in opIn) (*step, error) {
	srv := d.project(in.Project)
	inst, _, err := getInstance(srv, in.Name)
	if err != nil {
		return nil, err
	}
	running := inst.Status != "Stopped"
	if running && !in.Force {
		return nil, fmt.Errorf("%s is %s; stop it first, or set force=true to stop and delete it", in.Name, inst.Status)
	}
	snaps, err := srv.GetInstanceSnapshots(in.Name)
	if err != nil {
		return nil, fail("list snapshots of "+in.Name, err)
	}
	summary := fmt.Sprintf("delete %s %s and its %d snapshot(s)", inst.Type, in.Name, len(snaps))
	if running {
		summary = fmt.Sprintf("force-stop %s, then ", in.Name) + summary
	}
	return &step{
		Target: in.Name, Kind: kindDelete, Summary: summary,
		Warning: "an instance and its snapshots cannot be brought back; a backup or export is the only way back",
		run: func(ctx context.Context) (map[string]any, error) {
			// Incus takes no ETag on a delete, so check that the plan's snapshot count still holds.
			now, err := srv.GetInstanceSnapshots(in.Name)
			if err != nil {
				return nil, fail("list snapshots of "+in.Name, err)
			}
			if len(now) != len(snaps) {
				return nil, fmt.Errorf("%s has %d snapshot(s) now, the plan counted %d; nothing was deleted. Make a new plan", in.Name, len(now), len(snaps))
			}
			if running {
				op, err := srv.UpdateInstanceState(in.Name, api.InstanceStatePut{Action: "stop", Force: true, Timeout: -1}, "")
				if err == nil {
					err = wait(ctx, op, 2*time.Minute)
				}
				if err != nil {
					return nil, fail("stop "+in.Name, err)
				}
			}
			op, err := srv.DeleteInstance(in.Name)
			if err == nil {
				err = wait(ctx, op, 10*time.Minute)
			}
			if err != nil {
				return nil, fail("delete "+in.Name, err)
			}
			return map[string]any{"deleted": in.Name, "snapshots_deleted": len(snaps)}, nil
		},
	}, nil
}

// snapshots

func findSnapshot(srv incus.InstanceServer, inst, snap string) (bool, error) {
	snaps, err := srv.GetInstanceSnapshots(inst)
	if err != nil {
		return false, fail("list snapshots of "+inst, err)
	}
	for _, s := range snaps {
		if s.Name == snap {
			return true, nil
		}
	}
	return false, nil
}

func buildSnapshotCreate(d *Deps, in opIn) (*step, error) {
	srv := d.project(in.Project)
	inst, _, err := getInstance(srv, in.Name)
	if err != nil {
		return nil, err
	}
	name := in.Snapshot
	if name == "" {
		name = "snap-" + time.Now().UTC().Format("20060102-150405")
	}
	if strings.ContainsAny(name, "/ ") {
		return nil, fmt.Errorf("snapshot name %q may not contain / or spaces", name)
	}
	if exists, err := findSnapshot(srv, in.Name, name); err != nil {
		return nil, err
	} else if exists {
		return nil, fmt.Errorf("%s already has a snapshot named %q", in.Name, name)
	}
	if in.Stateful && inst.Status != "Running" {
		return nil, fmt.Errorf("a stateful snapshot needs a running instance; %s is %s", in.Name, inst.Status)
	}
	var dur time.Duration
	if in.Expires != "" {
		if dur, err = time.ParseDuration(in.Expires); err != nil || dur <= 0 {
			return nil, fmt.Errorf("expires must be a positive duration like 72h, got %q", in.Expires)
		}
	}
	return &step{
		Target: in.Name + "/" + name, Kind: kindCreate,
		Summary: fmt.Sprintf("snapshot %s as %s", in.Name, name),
		run: func(ctx context.Context) (map[string]any, error) {
			req := api.InstanceSnapshotsPost{Name: name, Stateful: in.Stateful}
			if dur > 0 { // counted from the apply, not the plan
				t := time.Now().Add(dur).UTC()
				req.ExpiresAt = &t
			}
			op, err := srv.CreateInstanceSnapshot(in.Name, req)
			if err == nil {
				err = wait(ctx, op, 15*time.Minute)
			}
			if err != nil {
				return nil, fail("snapshot "+in.Name, err)
			}
			return map[string]any{"instance": in.Name, "snapshot": name}, nil
		},
	}, nil
}

func buildSnapshotRestore(d *Deps, in opIn) (*step, error) {
	srv := d.project(in.Project)
	inst, etag, err := getInstance(srv, in.Name)
	if err != nil {
		return nil, err
	}
	if in.Snapshot == "" {
		return nil, errors.New("snapshot is required")
	}
	if exists, err := findSnapshot(srv, in.Name, in.Snapshot); err != nil {
		return nil, err
	} else if !exists {
		return nil, fmt.Errorf("%s has no snapshot named %q", in.Name, in.Snapshot)
	}
	put := inst.Writable()
	put.Restore = in.Snapshot
	return &step{
		Target: in.Name, Kind: kindDelete,
		Summary: fmt.Sprintf("restore %s to snapshot %s", in.Name, in.Snapshot),
		Warning: "everything written to the instance since the snapshot is lost",
		run: func(ctx context.Context) (map[string]any, error) {
			op, err := srv.UpdateInstance(in.Name, put, etag)
			if err == nil {
				err = wait(ctx, op, 15*time.Minute)
			}
			if err != nil {
				return nil, fail("restore "+in.Name, err)
			}
			return map[string]any{"instance": in.Name, "restored": in.Snapshot}, nil
		},
	}, nil
}

func buildSnapshotDelete(d *Deps, in opIn) (*step, error) {
	srv := d.project(in.Project)
	if _, _, err := getInstance(srv, in.Name); err != nil {
		return nil, err
	}
	if in.Snapshot == "" {
		return nil, errors.New("snapshot is required")
	}
	if exists, err := findSnapshot(srv, in.Name, in.Snapshot); err != nil {
		return nil, err
	} else if !exists {
		return nil, fmt.Errorf("%s has no snapshot named %q", in.Name, in.Snapshot)
	}
	return &step{
		Target: in.Name + "/" + in.Snapshot, Kind: kindDelete,
		Summary: fmt.Sprintf("delete snapshot %s of %s", in.Snapshot, in.Name),
		run: func(ctx context.Context) (map[string]any, error) {
			op, err := srv.DeleteInstanceSnapshot(in.Name, in.Snapshot)
			if err == nil {
				err = wait(ctx, op, 10*time.Minute)
			}
			if err != nil {
				return nil, fail("delete snapshot", err)
			}
			return map[string]any{"instance": in.Name, "deleted": in.Snapshot}, nil
		},
	}, nil
}

// exec

const execCap = 64 << 10

// capped keeps the first n bytes written and counts the rest. Once more than n bytes come, the
// whole stream also goes to a file in dir (when dir is set), so nothing is lost.
type capped struct {
	mu      sync.Mutex
	buf     []byte
	n       int
	dropped int
	dir     string
	name    string
	file    *os.File
	size    int64
	hash    hash.Hash
	err     error
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file == nil && c.err == nil && c.dir != "" && len(c.buf)+len(p) > c.n {
		c.spill()
	}
	if c.file != nil && c.err == nil {
		if _, err := c.file.Write(p); err != nil {
			c.err = err
		}
		c.hash.Write(p)
		c.size += int64(len(p))
	}
	room := c.n - len(c.buf)
	if room > 0 {
		take := min(room, len(p))
		c.buf = append(c.buf, p[:take]...)
		c.dropped += len(p) - take
	} else {
		c.dropped += len(p)
	}
	return len(p), nil
}

// spill opens the file and writes what is buffered so far. The caller holds c.mu.
func (c *capped) spill() {
	f, err := newFile(c.dir, c.name)
	if err != nil {
		c.err = err
		return
	}
	c.file, c.hash = f, sha256.New()
	if _, err := f.Write(c.buf); err != nil {
		c.err = err
	}
	c.hash.Write(c.buf)
	c.size = int64(len(c.buf))
}

func (c *capped) result() (string, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.buf), c.dropped
}

// saved closes the spill file and describes it; nil if nothing spilled.
func (c *capped) saved() (any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file == nil {
		return nil, c.err
	}
	if err := c.file.Close(); err != nil && c.err == nil {
		c.err = err
	}
	if c.err != nil {
		return nil, c.err
	}
	return saved{Path: c.file.Name(), Size: c.size, SHA256: hex.EncodeToString(c.hash.Sum(nil))}, nil
}

func buildExec(d *Deps, in opIn) (*step, error) {
	srv := d.project(in.Project)
	inst, _, err := getInstance(srv, in.Name)
	if err != nil {
		return nil, err
	}
	if len(in.Command) == 0 || strings.TrimSpace(in.Command[0]) == "" {
		return nil, errors.New("command is required, e.g. [\"uptime\"]")
	}
	if inst.Status != "Running" {
		return nil, fmt.Errorf("%s is %s; exec needs a running instance", in.Name, inst.Status)
	}
	timeout := in.Timeout
	if timeout <= 0 {
		timeout = 60
	}
	if timeout > 600 {
		return nil, errors.New("timeout is at most 600 seconds")
	}
	req := api.InstanceExecPost{Command: in.Command, Environment: in.Env, Cwd: in.Cwd, WaitForWS: true, Interactive: false}
	if in.User != nil {
		req.User = *in.User
	}
	shown := strings.Join(in.Command, " ")
	if len(shown) > 200 {
		shown = shown[:200] + "..."
	}
	return &step{
		Target: in.Name, Kind: kindExec, Summary: fmt.Sprintf("run in %s: %s", in.Name, shown),
		Changes: map[string]any{"command": in.Command, "env_keys": sortedKeys(in.Env), "cwd": in.Cwd, "user": req.User, "timeout_s": timeout},
		run: func(ctx context.Context) (map[string]any, error) {
			dir, derr := d.filesDir()
			if derr != nil {
				dir = "" // output past the cap is then dropped, and the answer says why
			}
			stdout := &capped{n: execCap, dir: dir, name: in.Name + "-stdout.txt"}
			stderr := &capped{n: execCap, dir: dir, name: in.Name + "-stderr.txt"}
			dataDone := make(chan bool)
			op, err := srv.ExecInstance(in.Name, req, &incus.InstanceExecArgs{Stdout: stdout, Stderr: stderr, DataDone: dataDone})
			if err != nil {
				return nil, fail("exec in "+in.Name, err)
			}
			if err := wait(ctx, op, time.Duration(timeout)*time.Second); err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					return nil, fmt.Errorf("the command did not finish within %d s; it may still be running in %s", timeout, in.Name)
				}
				return nil, fail("exec in "+in.Name, err)
			}
			select {
			case <-dataDone:
			case <-time.After(10 * time.Second):
			}
			code := -1
			if v, ok := op.Get().Metadata["return"].(float64); ok {
				code = int(v)
			}
			out, outDropped := stdout.result()
			errText, errDropped := stderr.result()
			res := map[string]any{"exit_code": code, "stdout": out, "stderr": errText}
			if outDropped > 0 || errDropped > 0 {
				res["truncated_bytes"] = map[string]int{"stdout": outDropped, "stderr": errDropped}
				full := map[string]any{}
				for name, c := range map[string]*capped{"stdout": stdout, "stderr": stderr} {
					sv, err := c.saved()
					switch {
					case err != nil:
						full[name] = "not saved: " + err.Error()
					case sv != nil:
						full[name] = sv
					}
				}
				if derr != nil {
					full["note"] = "output past 64 KiB was not saved: " + derr.Error()
				}
				res["full_output"] = full
			}
			return res, nil
		},
	}, nil
}
