package tools

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Inputs shared by several tools.
type projectIn struct {
	Project string `json:"project,omitempty" jsonschema:"Incus project. Default: the server's configured project (usually 'default')"`
}

type listIn struct {
	Project     string `json:"project,omitempty" jsonschema:"Incus project. Default: the server's configured project (usually 'default')"`
	AllProjects bool   `json:"all_projects,omitempty" jsonschema:"List across every project; each row then names its project"`
}

func registerReads(s *mcp.Server, d *Deps) {
	addRead(s, "incus_server", "Server",
		"The Incus server: version, API extensions count, storage and kernel, whether it is clustered, and whether this client is trusted. With resources=true also CPU, memory, disks and GPUs of the host.",
		d.server)
	addRead(s, "incus_instances", "Instances",
		"Lists containers and virtual machines with status, type, addresses, CPU and memory use, location and profiles. Filter by type or status.",
		d.instances)
	addRead(s, "incus_instance", "Instance",
		"One instance in full: its own and expanded config and devices, profiles, live state (addresses, disks, memory, CPU, processes), snapshots and backups. Secret-looking config values are hidden.",
		d.instance)
	addRead(s, "incus_instance_log", "Instance log",
		"Reads an instance's log file (for example 'qemu.log' for a VM or 'lxc.log' for a container), or with console=true its console log (what the console printed). Without a file name it lists the available files. Long files return their last max_bytes. The text comes from inside the instance.",
		d.instanceLog)
	addRead(s, "incus_profiles", "Profiles",
		"Profiles with their config, devices and what uses them. Give name for one profile.",
		d.profiles)
	addRead(s, "incus_networks", "Networks",
		"Networks with type, config, status and users. Give name for one network with its live state and DHCP leases.",
		d.networks)
	addRead(s, "incus_storage", "Storage",
		"Storage pools with driver, config and space used. Give pool for its volumes (custom, image, container and VM volumes).",
		d.storage)
	addRead(s, "incus_images", "Images",
		"Local images with fingerprint, aliases, type, architecture, size, OS properties and their update source.",
		d.images)
	addRead(s, "incus_projects", "Projects",
		"Projects with their config (features, limits, restrictions) and what uses them.",
		d.projects)
	addRead(s, "incus_cluster", "Cluster",
		"Whether the server is clustered and, if so, every member with its status, roles, architecture and failure domain.",
		d.cluster)
	addRead(s, "incus_operations", "Operations",
		"Background operations (running, pending, recently finished) with their resources and errors.",
		d.operations)
	addRead(s, "incus_warnings", "Warnings",
		"Server warnings with severity, count, first and last seen, and the entity they concern.",
		d.warnings)
}

// incus_server

type serverIn struct {
	Resources bool `json:"resources,omitempty" jsonschema:"Also return the host's CPU, memory, disks and GPUs"`
}

func (d *Deps) server(_ context.Context, in serverIn) (any, error) {
	info, _, err := d.Srv.GetServer()
	if err != nil {
		return nil, fail("get server", err)
	}
	env := info.Environment
	out := map[string]any{
		"server_name":      env.ServerName,
		"version":          env.ServerVersion,
		"api_version":      info.APIVersion,
		"api_extensions":   len(info.APIExtensions),
		"auth":             info.Auth,
		"auth_user":        info.AuthUserName,
		"clustered":        env.ServerClustered,
		"os":               strings.TrimSpace(env.OSName + " " + env.OSVersion),
		"kernel":           env.KernelVersion,
		"architectures":    env.Architectures,
		"storage":          env.Storage,
		"storage_version":  env.StorageVersion,
		"instance_drivers": env.Driver,
		"firewall":         env.Firewall,
		"addresses":        env.Addresses,
		"config":           maskConfig(map[string]string(info.Config)),
	}
	if in.Resources {
		res, err := d.Srv.GetServerResources()
		if err != nil {
			return nil, fail("get server resources", err)
		}
		out["resources"] = res
	}
	return out, nil
}

// incus_instances

type instancesIn struct {
	Project     string `json:"project,omitempty" jsonschema:"Incus project. Default: the server's configured project (usually 'default')"`
	AllProjects bool   `json:"all_projects,omitempty" jsonschema:"List across every project"`
	Type        string `json:"type,omitempty" jsonschema:"container or virtual-machine. Default: both"`
	Status      string `json:"status,omitempty" jsonschema:"Only instances with this status, e.g. Running, Stopped, Frozen, Error"`
}

type instanceRow struct {
	Name       string   `json:"name"`
	Project    string   `json:"project"`
	Type       string   `json:"type"`
	Status     string   `json:"status"`
	Location   string   `json:"location,omitempty"`
	IPv4       []string `json:"ipv4,omitempty"`
	IPv6       []string `json:"ipv6,omitempty"`
	MemoryUsed int64    `json:"memory_used_bytes,omitempty"`
	CPUSeconds float64  `json:"cpu_seconds,omitempty"`
	Processes  int64    `json:"processes,omitempty"`
	Profiles   []string `json:"profiles"`
	Image      string   `json:"image,omitempty"`
	Limits     string   `json:"limits,omitempty"`
	Created    string   `json:"created"`
}

func (d *Deps) instances(_ context.Context, in instancesIn) (any, error) {
	t, err := instanceType(in.Type)
	if err != nil {
		return nil, err
	}
	var list []api.InstanceFull
	if in.AllProjects {
		list, err = d.Srv.GetInstancesFullAllProjects(t)
	} else {
		list, err = d.project(in.Project).GetInstancesFull(t)
	}
	if err != nil {
		return nil, fail("list instances", err)
	}

	rows := []instanceRow{}
	for _, i := range list {
		if in.Status != "" && !strings.EqualFold(i.Status, in.Status) {
			continue
		}
		r := instanceRow{
			Name: i.Name, Project: i.Project, Type: i.Type, Status: i.Status, Location: i.Location,
			Profiles: i.Profiles, Created: i.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"),
			Image: i.ExpandedConfig["image.description"],
		}
		var limits []string
		for _, k := range []string{"limits.cpu", "limits.memory"} {
			if v := i.ExpandedConfig[k]; v != "" {
				limits = append(limits, k+"="+v)
			}
		}
		r.Limits = strings.Join(limits, " ")
		if st := i.State; st != nil {
			r.IPv4, r.IPv6 = addresses(st)
			r.MemoryUsed = st.Memory.Usage
			r.CPUSeconds = float64(st.CPU.Usage) / 1e9
			r.Processes = st.Processes
		}
		rows = append(rows, r)
	}
	return map[string]any{"count": len(rows), "instances": rows}, nil
}

// addresses returns the global addresses of every interface except loopback.
func addresses(st *api.InstanceState) (v4, v6 []string) {
	for _, nic := range sortedKeys(st.Network) {
		if nic == "lo" {
			continue
		}
		for _, a := range st.Network[nic].Addresses {
			if a.Scope != "global" {
				continue
			}
			s := a.Address + " (" + nic + ")"
			if a.Family == "inet" {
				v4 = append(v4, s)
			} else {
				v6 = append(v6, s)
			}
		}
	}
	return v4, v6
}

func instanceType(t string) (api.InstanceType, error) {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "":
		return api.InstanceTypeAny, nil
	case "container":
		return api.InstanceTypeContainer, nil
	case "virtual-machine", "vm":
		return api.InstanceTypeVM, nil
	}
	return "", fmt.Errorf("type must be container or virtual-machine, got %q", t)
}

// incus_instance

type instanceIn struct {
	Name    string `json:"name" jsonschema:"Instance name"`
	Project string `json:"project,omitempty" jsonschema:"Incus project. Default: the server's configured project (usually 'default')"`
}

func (d *Deps) instance(_ context.Context, in instanceIn) (any, error) {
	if err := needName(in.Name); err != nil {
		return nil, err
	}
	i, _, err := d.project(in.Project).GetInstanceFull(in.Name)
	if err != nil {
		return nil, fail("get instance "+in.Name, err)
	}
	snaps := make([]map[string]any, 0, len(i.Snapshots))
	for _, s := range i.Snapshots {
		snaps = append(snaps, map[string]any{
			"name": s.Name, "created": s.CreatedAt, "stateful": s.Stateful, "expires": s.ExpiresAt, "size_bytes": s.Size,
		})
	}
	backups := make([]map[string]any, 0, len(i.Backups))
	for _, b := range i.Backups {
		backups = append(backups, map[string]any{"name": b.Name, "created": b.CreatedAt, "expires": b.ExpiresAt})
	}
	out := map[string]any{
		"name":             i.Name,
		"project":          i.Project,
		"type":             i.Type,
		"status":           i.Status,
		"description":      i.Description,
		"architecture":     i.Architecture,
		"location":         i.Location,
		"ephemeral":        i.Ephemeral,
		"stateful":         i.Stateful,
		"profiles":         i.Profiles,
		"created":          i.CreatedAt,
		"last_used":        i.LastUsedAt,
		"config":           maskConfig(map[string]string(i.Config)),
		"devices":          maskDevices(map[string]map[string]string(i.Devices)),
		"expanded_config":  maskConfig(map[string]string(i.ExpandedConfig)),
		"expanded_devices": maskDevices(map[string]map[string]string(i.ExpandedDevices)),
		"snapshots":        snaps,
		"backups":          backups,
	}
	if st := i.State; st != nil {
		v4, v6 := addresses(st)
		out["state"] = map[string]any{
			"status":    st.Status,
			"pid":       st.Pid,
			"processes": st.Processes,
			"started":   st.StartedAt,
			"cpu":       st.CPU,
			"memory":    st.Memory,
			"disk":      st.Disk,
			"ipv4":      v4,
			"ipv6":      v6,
			"network":   st.Network,
			"os":        st.OSInfo,
		}
	}
	return out, nil
}

// incus_instance_log

type logIn struct {
	Name     string `json:"name" jsonschema:"Instance name"`
	File     string `json:"file,omitempty" jsonschema:"Log file name from the list, e.g. qemu.log or lxc.log. Empty lists the files"`
	Console  bool   `json:"console,omitempty" jsonschema:"Return the console log instead of a log file"`
	MaxBytes int    `json:"max_bytes,omitempty" jsonschema:"Return at most this many bytes from the end of the file. Default 20000, at most 200000"`
	Project  string `json:"project,omitempty" jsonschema:"Incus project. Default: the server's configured project (usually 'default')"`
}

func (d *Deps) instanceLog(_ context.Context, in logIn) (any, error) {
	if err := needName(in.Name); err != nil {
		return nil, err
	}
	srv := d.project(in.Project)
	limit := in.MaxBytes
	if limit <= 0 {
		limit = 20000
	}
	limit = min(limit, 200000)
	if in.Console {
		r, err := srv.GetInstanceConsoleLog(in.Name, nil)
		if err != nil {
			return nil, fail("read the console log of "+in.Name, err)
		}
		defer r.Close()
		text, total, err := tail(r, limit)
		if err != nil {
			return nil, fail("read the console log", err)
		}
		return map[string]any{"console": true, "size_bytes": total, "truncated": total > int64(len(text)), "text": text}, nil
	}
	if in.File == "" {
		files, err := srv.GetInstanceLogfiles(in.Name)
		if err != nil {
			return nil, fail("list log files of "+in.Name, err)
		}
		return map[string]any{"files": files}, nil
	}
	if strings.ContainsAny(in.File, `/\`) || strings.HasPrefix(in.File, ".") {
		return nil, fmt.Errorf("file must be a plain file name from the list, got %q", in.File)
	}
	r, err := srv.GetInstanceLogfile(in.Name, in.File)
	if err != nil {
		return nil, fail("read "+in.File+" of "+in.Name, err)
	}
	defer r.Close()
	text, total, err := tail(r, limit)
	if err != nil {
		return nil, fail("read "+in.File, err)
	}
	return map[string]any{"file": in.File, "size_bytes": total, "truncated": total > int64(len(text)), "text": text}, nil
}

// tail reads r to the end and keeps the last limit bytes.
func tail(r io.Reader, limit int) (string, int64, error) {
	buf := make([]byte, 0, limit)
	chunk := make([]byte, 32*1024)
	var total int64
	for {
		n, err := r.Read(chunk)
		if n > 0 {
			total += int64(n)
			buf = append(buf, chunk[:n]...)
			if len(buf) > limit {
				buf = buf[len(buf)-limit:]
			}
		}
		if err == io.EOF {
			return string(buf), total, nil
		}
		if err != nil {
			return "", total, err
		}
	}
}

// incus_profiles

type namedIn struct {
	Name    string `json:"name,omitempty" jsonschema:"One item by name. Empty lists all"`
	Project string `json:"project,omitempty" jsonschema:"Incus project. Default: the server's configured project (usually 'default')"`
}

func (d *Deps) profiles(_ context.Context, in namedIn) (any, error) {
	srv := d.project(in.Project)
	var list []api.Profile
	if in.Name != "" {
		p, _, err := srv.GetProfile(in.Name)
		if err != nil {
			return nil, fail("get profile "+in.Name, err)
		}
		list = []api.Profile{*p}
	} else {
		var err error
		if list, err = srv.GetProfiles(); err != nil {
			return nil, fail("list profiles", err)
		}
	}
	rows := make([]map[string]any, 0, len(list))
	for _, p := range list {
		rows = append(rows, map[string]any{
			"name": p.Name, "description": p.Description, "project": p.Project,
			"config":  maskConfig(map[string]string(p.Config)),
			"devices": maskDevices(map[string]map[string]string(p.Devices)),
			"used_by": p.UsedBy,
		})
	}
	return map[string]any{"count": len(rows), "profiles": rows}, nil
}

// incus_networks

func (d *Deps) networks(_ context.Context, in namedIn) (any, error) {
	srv := d.project(in.Project)
	if in.Name != "" {
		n, _, err := srv.GetNetwork(in.Name)
		if err != nil {
			return nil, fail("get network "+in.Name, err)
		}
		out := networkRow(*n)
		if st, err := srv.GetNetworkState(in.Name); err == nil {
			out["state"] = st
		} else {
			out["state_error"] = err.Error()
		}
		if n.Managed {
			if leases, err := srv.GetNetworkLeases(in.Name); err == nil {
				out["leases"] = leases
			} else {
				out["leases_error"] = err.Error()
			}
		}
		return out, nil
	}
	list, err := srv.GetNetworks()
	if err != nil {
		return nil, fail("list networks", err)
	}
	rows := make([]map[string]any, 0, len(list))
	for _, n := range list {
		rows = append(rows, networkRow(n))
	}
	return map[string]any{"count": len(rows), "networks": rows}, nil
}

func networkRow(n api.Network) map[string]any {
	return map[string]any{
		"name": n.Name, "type": n.Type, "managed": n.Managed, "status": n.Status, "description": n.Description,
		"config": maskConfig(map[string]string(n.Config)), "used_by": n.UsedBy, "locations": n.Locations,
	}
}

// incus_storage

type storageIn struct {
	Pool    string `json:"pool,omitempty" jsonschema:"A pool name: return that pool with its volumes. Empty lists the pools"`
	Project string `json:"project,omitempty" jsonschema:"Incus project, for the volumes. Default: the server's configured project (usually 'default')"`
}

func (d *Deps) storage(_ context.Context, in storageIn) (any, error) {
	srv := d.project(in.Project)
	if in.Pool != "" {
		p, _, err := srv.GetStoragePool(in.Pool)
		if err != nil {
			return nil, fail("get pool "+in.Pool, err)
		}
		out := poolRow(srv, *p)
		vols, err := srv.GetStoragePoolVolumes(in.Pool)
		if err != nil {
			return nil, fail("list volumes in "+in.Pool, err)
		}
		rows := make([]map[string]any, 0, len(vols))
		for _, v := range vols {
			rows = append(rows, map[string]any{
				"name": v.Name, "type": v.Type, "content_type": v.ContentType, "description": v.Description,
				"location": v.Location, "config": maskConfig(map[string]string(v.Config)), "used_by": v.UsedBy, "created": v.CreatedAt,
			})
		}
		out["volumes"] = rows
		return out, nil
	}
	pools, err := srv.GetStoragePools()
	if err != nil {
		return nil, fail("list pools", err)
	}
	rows := make([]map[string]any, 0, len(pools))
	for _, p := range pools {
		rows = append(rows, poolRow(srv, p))
	}
	return map[string]any{"count": len(rows), "pools": rows}, nil
}

func poolRow(srv incus.InstanceServer, p api.StoragePool) map[string]any {
	row := map[string]any{
		"name": p.Name, "driver": p.Driver, "status": p.Status, "description": p.Description,
		"config": maskConfig(map[string]string(p.Config)), "used_by_count": len(p.UsedBy), "locations": p.Locations,
	}
	if res, err := srv.GetStoragePoolResources(p.Name); err == nil {
		row["space_used_bytes"] = res.Space.Used
		row["space_total_bytes"] = res.Space.Total
	}
	return row
}

// incus_images

func (d *Deps) images(_ context.Context, in listIn) (any, error) {
	var list []api.Image
	var err error
	if in.AllProjects {
		list, err = d.Srv.GetImagesAllProjects()
	} else {
		list, err = d.project(in.Project).GetImages()
	}
	if err != nil {
		return nil, fail("list images", err)
	}
	rows := make([]map[string]any, 0, len(list))
	for _, im := range list {
		aliases := make([]string, 0, len(im.Aliases))
		for _, a := range im.Aliases {
			aliases = append(aliases, a.Name)
		}
		row := map[string]any{
			"fingerprint": im.Fingerprint[:min(12, len(im.Fingerprint))], "aliases": aliases, "type": im.Type,
			"architecture": im.Architecture, "size_bytes": im.Size, "public": im.Public, "cached": im.Cached,
			"auto_update": im.AutoUpdate, "properties": im.Properties, "project": im.Project,
			"uploaded": im.UploadedAt, "last_used": im.LastUsedAt,
		}
		if im.UpdateSource != nil {
			row["source"] = im.UpdateSource.Server + " " + im.UpdateSource.Alias
		}
		rows = append(rows, row)
	}
	return map[string]any{"count": len(rows), "images": rows}, nil
}

// incus_projects

func (d *Deps) projects(_ context.Context, _ struct{}) (any, error) {
	list, err := d.Srv.GetProjects()
	if err != nil {
		return nil, fail("list projects", err)
	}
	rows := make([]map[string]any, 0, len(list))
	for _, p := range list {
		rows = append(rows, map[string]any{
			"name": p.Name, "description": p.Description, "config": maskConfig(map[string]string(p.Config)), "used_by_count": len(p.UsedBy),
		})
	}
	return map[string]any{"count": len(rows), "projects": rows}, nil
}

// incus_cluster

func (d *Deps) cluster(_ context.Context, _ struct{}) (any, error) {
	if !d.Srv.IsClustered() {
		return map[string]any{"clustered": false}, nil
	}
	members, err := d.Srv.GetClusterMembers()
	if err != nil {
		return nil, fail("list cluster members", err)
	}
	for i := range members {
		members[i].Config = maskConfig(members[i].Config)
	}
	return map[string]any{"clustered": true, "members": members}, nil
}

// incus_operations

func (d *Deps) operations(_ context.Context, in projectIn) (any, error) {
	ops, err := d.project(in.Project).GetOperations()
	if err != nil {
		return nil, fail("list operations", err)
	}
	rows := make([]map[string]any, 0, len(ops))
	for _, o := range ops {
		rows = append(rows, map[string]any{
			"id": o.ID, "class": o.Class, "description": o.Description, "status": o.Status, "error": o.Err,
			"resources": o.Resources, "created": o.CreatedAt, "updated": o.UpdatedAt, "may_cancel": o.MayCancel, "location": o.Location,
		})
	}
	return map[string]any{"count": len(rows), "operations": rows}, nil
}

// incus_warnings

func (d *Deps) warnings(_ context.Context, _ struct{}) (any, error) {
	list, err := d.Srv.GetWarnings()
	if err != nil {
		return nil, fail("list warnings", err)
	}
	return map[string]any{"count": len(list), "warnings": list}, nil
}

// helpers

func needName(n string) error {
	if strings.TrimSpace(n) == "" {
		return fmt.Errorf("name is required")
	}
	return nil
}

// fail wraps an Incus error with what was being done, so the model can tell which call failed.
// Incus's own message is always kept; a hint is added only for the HTTP status it explains.
func fail(what string, err error) error {
	code, _ := api.StatusErrorMatch(err)
	switch code {
	case http.StatusNotFound:
		return fmt.Errorf("%s: %w. Check the name and the project (all_projects=true on the list tools shows every project)", what, err)
	case http.StatusForbidden:
		return fmt.Errorf("%s: %w (this client's certificate is restricted; see `incus config trust show`)", what, err)
	}
	return fmt.Errorf("%s: %w", what, err)
}
