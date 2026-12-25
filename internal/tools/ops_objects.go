package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"strings"
)

// object describes an Incus object type that has config and a description, and is created by
// POST to a collection and changed by PUT with an ETag.
type object struct {
	kind       string // profile, network, volume, project
	devices    bool   // has a devices map (profiles)
	collection func(in opIn) (string, error)
}

func poolPath(in opIn) (string, error) {
	if strings.TrimSpace(in.Pool) == "" {
		return "", errors.New("pool is required")
	}
	return "/1.0/storage-pools/" + url.PathEscape(in.Pool) + "/volumes/custom", nil
}

var objects = []object{
	{kind: "profile", devices: true, collection: func(opIn) (string, error) { return "/1.0/profiles", nil }},
	{kind: "network", collection: func(opIn) (string, error) { return "/1.0/networks", nil }},
	{kind: "volume", collection: poolPath},
	{kind: "project", collection: func(opIn) (string, error) { return "/1.0/projects", nil }},
}

func init() {
	docs := map[string]string{
		"profile": "a profile (config, devices, description)",
		"network": "a managed network (type for create, default bridge; config, description)",
		"volume":  "a custom storage volume in pool (type for create: filesystem or block; config such as size, description)",
		"project": "a project (config such as features.* and limits.*, description)",
	}
	for _, o := range objects {
		fields := "config to set, unset to remove"
		if o.devices {
			fields += ", devices to add or replace, remove_devices"
		}
		addOp(o.kind+"-create", "create "+docs[o.kind]+".", o.create)
		addOp(o.kind+"-update", "change "+docs[o.kind]+": "+fields+", description.", o.update)
		addOp(o.kind+"-delete", "delete "+docs[o.kind]+". Refused while anything uses it.", o.delete)
	}
}

func (o object) item(in opIn) (string, error) {
	col, err := o.collection(in)
	if err != nil {
		return "", err
	}
	if err := needName(in.Name); err != nil {
		return "", err
	}
	return col + "/" + url.PathEscape(in.Name), nil
}

// get reads an object as JSON with its ETag; found is false on 404.
func (o object) get(d *Deps, path, project string) (map[string]any, string, bool, error) {
	p, err := withProject(path, project, d.Cfg.Project)
	if err != nil {
		return nil, "", false, err
	}
	resp, etag, err := d.Srv.RawQuery("GET", p, nil, "")
	if notFound(err) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, fail("get "+o.kind, err)
	}
	var m map[string]any
	if err := json.Unmarshal(resp.Metadata, &m); err != nil {
		return nil, "", false, err
	}
	return m, etag, true, nil
}

func (o object) create(d *Deps, in opIn) (*step, error) {
	if o.kind != "volume" {
		if err := validName(o.kind+" name", in.Name); err != nil {
			return nil, err
		}
	}
	item, err := o.item(in)
	if err != nil {
		return nil, err
	}
	if _, _, found, err := o.get(d, item, in.Project); err != nil {
		return nil, err
	} else if found {
		return nil, fmt.Errorf("%s %q already exists", o.kind, in.Name)
	}
	if len(in.Unset) > 0 || len(in.Remove) > 0 {
		return nil, errors.New("unset and remove_devices are for updates")
	}
	body := map[string]any{"name": in.Name, "config": orEmpty(in.Config)}
	if in.Description != nil {
		body["description"] = *in.Description
	}
	if o.devices {
		body["devices"] = in.Devices
	} else if len(in.Devices) > 0 {
		return nil, fmt.Errorf("a %s has no devices", o.kind)
	}
	switch o.kind {
	case "network":
		body["type"] = orDefault(in.Type, "bridge")
	case "volume":
		body["type"] = "custom"
		body["content_type"] = orDefault(in.Type, "filesystem")
	}
	col, _ := o.collection(in)
	path, err := withProject(col, in.Project, d.Cfg.Project)
	if err != nil {
		return nil, err
	}
	srv := d.Srv
	return &step{
		Target: in.Name, Kind: kindCreate, Summary: "create " + o.kind + " " + in.Name, Host: hostAccess(in.Config, in.Devices),
		Changes: map[string]any{"body": maskAny(toAny(body))},
		run: func(ctx context.Context) (map[string]any, error) {
			return rawWrite(ctx, srv, "POST", path, body, "", nil)
		},
	}, nil
}

func (o object) update(d *Deps, in opIn) (*step, error) {
	item, err := o.item(in)
	if err != nil {
		return nil, err
	}
	cur, etag, found, err := o.get(d, item, in.Project)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("%s %q does not exist", o.kind, in.Name)
	}
	if !o.devices && (len(in.Devices) > 0 || len(in.Remove) > 0) {
		return nil, fmt.Errorf("a %s has no devices", o.kind)
	}
	before := stringMap(cur["config"])
	after := maps.Clone(before)
	for k, v := range in.Config {
		after[k] = v
	}
	for _, k := range in.Unset {
		if _, ok := after[k]; !ok {
			return nil, fmt.Errorf("unset: %q is not set", k)
		}
		delete(after, k)
	}
	put := map[string]any{"config": after, "description": cur["description"]}
	changes := map[string]any{}
	if diff := maskedDiff(before, after); len(diff) > 0 {
		changes["config"] = diff
	}
	if in.Description != nil && *in.Description != cur["description"] {
		changes["description"] = map[string]any{"from": cur["description"], "to": *in.Description}
		put["description"] = *in.Description
	}
	if o.devices {
		devs := map[string]any{}
		if m, ok := cur["devices"].(map[string]any); ok {
			devs = maps.Clone(m)
		}
		for name, dev := range in.Devices {
			devs[name] = dev
		}
		for _, name := range in.Remove {
			if _, ok := devs[name]; !ok {
				return nil, fmt.Errorf("remove_devices: %q is not a device of this profile", name)
			}
			delete(devs, name)
		}
		if !jsonEqual(cur["devices"], devs) && (cur["devices"] != nil || len(devs) > 0) {
			changes["devices"] = map[string]any{"from": maskAny(cur["devices"]), "to": maskAny(toAny(devs))}
		}
		put["devices"] = devs
	}
	if len(changes) == 0 {
		return nil, errors.New("nothing to change: it already has these values")
	}
	path, err := withProject(item, in.Project, d.Cfg.Project)
	if err != nil {
		return nil, err
	}
	srv := d.Srv
	st := &step{
		Target: in.Name, Kind: kindChange, Changes: changes, Host: hostAccess(in.Config, in.Devices),
		Summary: fmt.Sprintf("update %s %s: %s", o.kind, in.Name, strings.Join(sortedKeys(changes), ", ")),
		run: func(ctx context.Context) (map[string]any, error) {
			out, err := rawWrite(ctx, srv, "PUT", path, put, etag, nil)
			if err != nil {
				return nil, err
			}
			got, _, _, err := o.get(d, item, in.Project)
			if err != nil {
				return nil, fmt.Errorf("updated %s %s, but reading it back failed: %w", o.kind, in.Name, err)
			}
			var lost []string
			kept := stringMap(got["config"])
			for k, v := range in.Config {
				if kept[k] != v {
					lost = append(lost, k)
				}
			}
			if len(lost) > 0 {
				return nil, fmt.Errorf("the write was accepted, but Incus did not keep config %s", strings.Join(lost, ", "))
			}
			return out, nil
		},
	}
	if users, ok := cur["used_by"].([]any); ok && len(users) > 0 {
		st.Warning = fmt.Sprintf("%d object(s) use this %s and take the change too", len(users), o.kind)
	}
	return st, nil
}

func (o object) delete(d *Deps, in opIn) (*step, error) {
	item, err := o.item(in)
	if err != nil {
		return nil, err
	}
	cur, _, found, err := o.get(d, item, in.Project)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("%s %q does not exist", o.kind, in.Name)
	}
	if (o.kind == "profile" || o.kind == "project") && in.Name == "default" {
		return nil, fmt.Errorf("the default %s cannot be deleted", o.kind)
	}
	if users, ok := cur["used_by"].([]any); ok && len(users) > 0 {
		return nil, fmt.Errorf("%s %q is used by %v; detach or delete those first", o.kind, in.Name, users)
	}
	path, err := withProject(item, in.Project, d.Cfg.Project)
	if err != nil {
		return nil, err
	}
	srv := d.Srv
	return &step{
		Target: in.Name, Kind: kindDelete, Summary: "delete " + o.kind + " " + in.Name,
		run: func(ctx context.Context) (map[string]any, error) {
			return rawWrite(ctx, srv, "DELETE", path, nil, "", nil)
		},
	}, nil
}

func stringMap(v any) map[string]string {
	out := map[string]string{}
	if m, ok := v.(map[string]any); ok {
		for k, val := range m {
			switch t := val.(type) {
			case string:
				out[k] = t
			case bool, float64: // Incus takes these in a config and stores them as text
				out[k] = fmt.Sprint(t)
			}
		}
	}
	return out
}

func orEmpty(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func orDefault(v, d string) string {
	if v = strings.TrimSpace(v); v == "" {
		return d
	}
	return v
}
