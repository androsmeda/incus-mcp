package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	incus "github.com/lxc/incus/v7/client"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// opIn is one requested change. Which fields apply depends on op; the descriptions say which.
type opIn struct {
	Op      string `json:"op" jsonschema:"What to do. See the tool description for each op's fields"`
	Name    string `json:"name,omitempty" jsonschema:"The instance (or other object) the op is about. files-push: the instance"`
	Project string `json:"project,omitempty" jsonschema:"Incus project. Default: the server's configured project"`

	Image       string                       `json:"image,omitempty" jsonschema:"instance-create: images:<alias> from the public image server (e.g. images:debian/13), or a local alias or fingerprint"`
	Type        string                       `json:"type,omitempty" jsonschema:"instance-create: container (default) or virtual-machine. files-push: file (default), directory or symlink"`
	Profiles    []string                     `json:"profiles,omitempty" jsonschema:"instance-create: profiles (default: default). instance-update: replaces the profile list"`
	Config      map[string]string            `json:"config,omitempty" jsonschema:"instance-create: config. instance-update: keys to set"`
	Devices     map[string]map[string]string `json:"devices,omitempty" jsonschema:"instance-create: devices. instance-update: devices to add or replace, by device name"`
	Unset       []string                     `json:"unset,omitempty" jsonschema:"instance-update: config keys to remove"`
	Remove      []string                     `json:"remove_devices,omitempty" jsonschema:"instance-update: device names to remove"`
	Description *string                      `json:"description,omitempty" jsonschema:"instance-create, instance-update: description"`
	Start       bool                         `json:"start,omitempty" jsonschema:"instance-create: start it once created"`

	Action  string `json:"action,omitempty" jsonschema:"instance-state: start, stop, restart, freeze or unfreeze"`
	Force   bool   `json:"force,omitempty" jsonschema:"instance-state: force stop or restart. instance-delete: stop a running instance first"`
	Timeout int    `json:"timeout,omitempty" jsonschema:"instance-state: seconds for a clean stop before failing (default 30). exec: seconds before giving up waiting (default 60, at most 600)"`

	NewName string `json:"new_name,omitempty" jsonschema:"instance-rename: the new name (the instance must be stopped)"`

	Snapshot string `json:"snapshot,omitempty" jsonschema:"snapshot-create (optional, default snap-<UTC time>), snapshot-restore, snapshot-delete: the snapshot name"`
	Stateful bool   `json:"stateful,omitempty" jsonschema:"snapshot-create: include the running memory state"`
	Expires  string `json:"expires,omitempty" jsonschema:"snapshot-create: expiry as a Go duration, e.g. 72h"`

	Method     string            `json:"method,omitempty" jsonschema:"api: POST, PUT, PATCH or DELETE"`
	Path       string            `json:"path,omitempty" jsonschema:"api: the API path under /1.0, with an optional query string. files-push: the absolute path inside the instance"`
	Body       any               `json:"body,omitempty" jsonschema:"api: the JSON body, as the Incus REST API documents it"`
	Headers    map[string]string `json:"headers,omitempty" jsonschema:"api: extra request headers, e.g. X-Incus-uid, X-Incus-mode, X-Incus-type, Content-Type"`
	AckUnknown bool              `json:"acknowledge_unknown_route,omitempty" jsonschema:"api: send a path the bundled REST spec does not know (a route newer than this build). It then counts as delete, or as exec for paths naming exec, console, files, sftp or metadata"`
	Pool       string            `json:"pool,omitempty" jsonschema:"volume-*: the storage pool"`

	Content       string `json:"content,omitempty" jsonschema:"api: a raw (non-JSON) body as text. files-push: the file content as text, or a symlink's target"`
	ContentBase64 string `json:"content_base64,omitempty" jsonschema:"api, files-push: like content, base64-encoded, for binary data"`
	Source        string `json:"source,omitempty" jsonschema:"files-push: a file on the machine this server runs on, pushed as the content. The plan records its size and sha256 and the apply refuses it if it changed"`
	UID           *int64 `json:"uid,omitempty" jsonschema:"files-push: owner uid (default: Incus's, 0 for a new file)"`
	GID           *int64 `json:"gid,omitempty" jsonschema:"files-push: owner gid"`
	Mode          string `json:"mode,omitempty" jsonschema:"files-push: octal permissions, e.g. 0644"`
	Append        bool   `json:"append,omitempty" jsonschema:"files-push: append to the file instead of replacing it"`

	Command []string          `json:"command,omitempty" jsonschema:"exec: the command and its arguments, run without a shell (use [\"sh\",\"-c\",\"...\"] for one)"`
	Env     map[string]string `json:"env,omitempty" jsonschema:"exec: extra environment variables"`
	Cwd     string            `json:"cwd,omitempty" jsonschema:"exec: working directory"`
	User    *uint32           `json:"user,omitempty" jsonschema:"exec: uid to run as (default 0)"`
}

type planIn struct {
	Ops []opIn `json:"ops" jsonschema:"The changes, applied in this order. At most 20"`
}

type applyIn struct {
	PlanID string `json:"plan_id" jsonschema:"The plan_id from the matching plan tool: incus_plan for incus_apply, incus_plan_critical for incus_apply_critical"`
	Expect string `json:"expect" jsonschema:"The plan's expect text, unchanged, e.g. '0 create, 1 change, 0 delete, 0 exec'"`
}

// builder checks one op against the live server and returns the step that would do it.
type builder func(d *Deps, in opIn) (*step, error)

var builders = map[string]builder{}

// opNames and opDocs list the ops in registration order, for the input schema and the tool
// description.
var opNames, opDocs []string

func addOp(name, doc string, b builder) {
	builders[name] = b
	opNames = append(opNames, name)
	opDocs = append(opDocs, "- "+name+": "+doc)
}

const planHead = `Plans changes to Incus without making them. Returns a plan_id, every step with what it would change, and an expect text such as "0 create, 1 change, 0 delete, 0 exec". `

const planDesc = planHead + `Nothing is written until incus_apply is called with that plan_id and expect. Hard stops are refused here and need incus_plan_critical: every delete and exec step (deletes, snapshot restore, rebuild, exec, console, file writes, changes that give root on the host) and acknowledge_unknown_route. ` + planBody

const planBody = `Plans expire after 15 minutes and are used once. A step is refused at plan time when its object is missing, already in the wanted state, or needs a switch this server does not have (INCUS_MCP_WRITE for create and change, INCUS_MCP_DELETE for delete and snapshot-restore, INCUS_MCP_EXEC for exec). A change that gives root on the host (raw.* keys, a privileged container, host devices or host-path disks, such a profile, trusting a certificate) shows host_access, counts as exec and needs both INCUS_MCP_WRITE and INCUS_MCP_EXEC.

Ops:
`

const criticalPlanDesc = `HARD STOPS: use only when the owner asked for this exact change. Takes everything incus_plan does, and also every delete and exec step and acknowledge_unknown_route. ` + planHead + `Nothing is written until incus_apply_critical is called with that plan_id and expect; incus_apply refuses these plans. ` + planBody

const criticalApplyDesc = `Applies a plan from incus_plan_critical, the same way incus_apply does; refuses a plan from incus_plan.`

const applyDesc = `Applies a plan from incus_plan. Send its plan_id and its expect text unchanged. Steps run in order; each uses the ETag Incus gave at plan time, so a step whose object changed since the plan is refused by Incus, and the apply stops there. Writes are read back and checked. The answer lists each step's result, and which steps did not run. Every step is written to the audit log.`

func registerChanges(s *mcp.Server, d *Deps) {
	in, err := jsonschema.For[planIn](nil)
	if err != nil {
		panic(err)
	}
	ops := make([]any, len(opNames))
	for i, name := range opNames {
		ops[i] = name
	}
	in.Properties["ops"].Items.Properties["op"].Enum = ops
	in.Properties["ops"].MaxItems = ptr(maxSteps)
	in.Properties["ops"].MinItems = ptr(1)

	// Two tiers: the gateway gives the critical pair only to its own virtual server, because a virtual
	// server picks tools, not arguments.
	for _, t := range []struct {
		critical                       bool
		plan, apply, planDoc, applyDoc string
		planAnn                        *mcp.ToolAnnotations
	}{
		{false, "incus_plan", "incus_apply", planDesc, applyDesc,
			&mcp.ToolAnnotations{Title: "Plan changes", ReadOnlyHint: true, OpenWorldHint: ptr(false)}},
		{true, "incus_plan_critical", "incus_apply_critical", criticalPlanDesc, criticalApplyDesc,
			&mcp.ToolAnnotations{Title: "Plan hard stops", DestructiveHint: ptr(true), OpenWorldHint: ptr(false)}},
	} {
		mcp.AddTool(s, &mcp.Tool{
			Name:        t.plan,
			Description: t.planDoc + strings.Join(opDocs, "\n"),
			InputSchema: in,
			Annotations: t.planAnn,
		}, func(_ context.Context, _ *mcp.CallToolRequest, in planIn) (*mcp.CallToolResult, any, error) {
			out, err := d.plan(in, t.critical)
			return nil, out, err
		})
		mcp.AddTool(s, &mcp.Tool{
			Name:        t.apply,
			Description: t.applyDoc,
			Annotations: &mcp.ToolAnnotations{Title: "Apply a plan", DestructiveHint: ptr(true), OpenWorldHint: ptr(false)},
		}, func(ctx context.Context, _ *mcp.CallToolRequest, in applyIn) (*mcp.CallToolResult, any, error) {
			out, err := d.apply(ctx, in, t.critical)
			return nil, out, err
		})
	}
}

// hardStop is incus_plan's refusal of a step only incus_plan_critical may plan.
func hardStop(why string) error {
	return fmt.Errorf("hard stop: use incus_plan_critical (%s); only the owner decides this", why)
}

func (d *Deps) plan(in planIn, critical bool) (any, error) {
	if len(in.Ops) == 0 {
		return nil, errors.New("ops is empty")
	}
	if len(in.Ops) > maxSteps {
		return nil, fmt.Errorf("at most %d ops per plan, got %d", maxSteps, len(in.Ops))
	}
	steps := make([]*step, 0, len(in.Ops))
	for i, op := range in.Ops {
		b, ok := builders[op.Op]
		if !ok {
			return nil, fmt.Errorf("op %d: unknown op %q", i+1, op.Op)
		}
		if op.AckUnknown && !critical {
			return nil, fmt.Errorf("op %d (%s %s): %w", i+1, op.Op, op.Name, hardStop("acknowledge_unknown_route"))
		}
		if strings.TrimSpace(op.Project) == "" {
			op.Project = d.Cfg.Project
		}
		st, err := b(d, op)
		if err != nil {
			return nil, fmt.Errorf("op %d (%s %s): %w", i+1, op.Op, op.Name, err)
		}
		st.Op, st.Project = op.Op, op.Project
		if st.Host != "" {
			st.Kind = kindExec // counted as exec, so the expect text shows it
		}
		if !critical && (st.Kind == kindDelete || st.Kind == kindExec) {
			return nil, fmt.Errorf("op %d (%s %s): %w", i+1, op.Op, op.Name, hardStop("a "+st.Kind+" step"))
		}
		if err := d.allowed(st); err != nil {
			return nil, fmt.Errorf("op %d (%s %s): %w", i+1, op.Op, op.Name, err)
		}
		steps = append(steps, st)
	}
	pl := d.plans.put(steps, critical)
	if err := d.Audit.Write("plan", map[string]any{"plan_id": pl.ID, "expect": pl.Expect, "critical": critical, "steps": steps}); err != nil {
		return nil, err
	}
	return map[string]any{
		"plan_id": pl.ID,
		"expect":  pl.Expect,
		"expires": pl.Expires.UTC().Format(time.RFC3339),
		"steps":   steps,
		"next":    "Review the steps. To make the changes, call " + map[bool]string{false: "incus_apply", true: "incus_apply_critical"}[critical] + " with this plan_id and expect.",
	}, nil
}

// allowed checks the server's switches for a step. A step that gives root on the host needs both
// WRITE and EXEC.
func (d *Deps) allowed(st *step) error {
	if st.Host != "" && (!d.Cfg.Write || !d.Cfg.Exec) {
		return fmt.Errorf("this change gives root on the host (%s), so it needs INCUS_MCP_WRITE=1 and INCUS_MCP_EXEC=1", st.Host)
	}
	switch st.Kind {
	case kindCreate, kindChange:
		if !d.Cfg.Write {
			return errors.New("this server does not apply changes (INCUS_MCP_WRITE is not set)")
		}
	case kindDelete:
		if !d.Cfg.Write || !d.Cfg.Delete {
			return errors.New("this server does not delete or restore (it needs INCUS_MCP_WRITE=1 and INCUS_MCP_DELETE=1)")
		}
	case kindExec:
		if !d.Cfg.Exec {
			return errors.New("this server does not run commands in instances (INCUS_MCP_EXEC is not set)")
		}
	}
	return nil
}

func (d *Deps) apply(ctx context.Context, in applyIn, critical bool) (any, error) {
	pl, err := d.plans.take(in.PlanID, in.Expect, critical)
	if err != nil {
		return nil, err
	}
	results := make([]map[string]any, 0, len(pl.Steps))
	for i, st := range pl.Steps {
		if err := d.allowed(st); err != nil { // the switches may not change, but check again
			return stopped(pl, results, i, err), nil
		}
		out, err := st.run(ctx)
		entry := map[string]any{"plan_id": pl.ID, "step": i + 1, "op": st.Op, "project": st.Project, "target": st.Target, "kind": st.Kind}
		if err != nil {
			entry["error"] = err.Error()
		} else {
			entry["result"] = out
		}
		aerr := d.Audit.Write("apply", entry)
		if err != nil {
			if aerr != nil {
				err = fmt.Errorf("%w (the audit log could not record this either: %w)", err, aerr)
			}
			return stopped(pl, results, i, err), nil
		}
		results = append(results, map[string]any{"step": i + 1, "op": st.Op, "target": st.Target, "ok": true, "result": out})
		if aerr != nil {
			return stopped(pl, results, i, fmt.Errorf("the step ran, but the audit log could not record it, so the apply stopped: %w", aerr)), nil
		}
	}
	return map[string]any{"plan_id": pl.ID, "ok": true, "steps": results}, nil
}

// stopped reports an apply that stopped at step index failed (0-based) with err. The steps after
// it did not run.
func stopped(pl *plan, done []map[string]any, failed int, err error) map[string]any {
	notRun := []string{}
	for _, st := range pl.Steps[failed+1:] {
		notRun = append(notRun, st.Op+" "+st.Target)
	}
	return map[string]any{
		"plan_id": pl.ID,
		"ok":      false,
		"steps":   done,
		"failed":  map[string]any{"step": failed + 1, "op": pl.Steps[failed].Op, "target": pl.Steps[failed].Target, "error": staleHint(err)},
		"not_run": notRun,
		"note":    "The steps before the failed one were applied and are not undone. Read the current state and make a new plan.",
	}
}

func staleHint(err error) string {
	msg := err.Error()
	if strings.Contains(msg, "ETag") || strings.Contains(msg, "Precondition") {
		return msg + " (the object changed after the plan was made)"
	}
	return msg
}

// waiter is an Incus operation that can be waited on.
type waiter interface {
	WaitContext(ctx context.Context) error
}

// wait waits for an Incus operation for at most limit, and less if ctx ends first.
func wait(ctx context.Context, op waiter, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return op.WaitContext(ctx)
}

var nameRE = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9-]{0,62}$`)

func validName(what, n string) error {
	if !nameRE.MatchString(n) || strings.HasSuffix(n, "-") {
		return fmt.Errorf("%s %q is not valid: letters, digits and hyphens, starting with a letter, at most 63 characters", what, n)
	}
	return nil
}

// allowedIntercept are the syscall intercepts a restricted Incus project allows; any other
// security.syscalls.intercept.* key reaches into the host.
var allowedIntercept = []string{
	"security.syscalls.intercept.bpf", "security.syscalls.intercept.bpf.devices", "security.syscalls.intercept.mknod",
	"security.syscalls.intercept.mount", "security.syscalls.intercept.mount.fuse", "security.syscalls.intercept.setxattr",
	"security.syscalls.intercept.sysinfo",
}

// hostAccess returns the first config key or device that gives root on the host, as Incus's
// restricted projects judge it, or "" when there is none. Only values being set count.
func hostAccess(config map[string]string, devices map[string]map[string]string) string {
	for _, k := range sortedKeys(config) {
		v := strings.ToLower(config[k])
		switch {
		case strings.HasPrefix(k, "raw."), strings.HasPrefix(k, "security.bpffs"),
			k == "linux.kernel_modules", k == "security.idmap.base",
			k == "security.privileged" && slices.Contains([]string{"true", "1", "yes", "on"}, v),
			strings.HasPrefix(k, "security.syscalls.intercept.") && !slices.Contains(allowedIntercept, k):
			return "config " + k
		}
	}
	for _, name := range sortedKeys(devices) {
		dev := devices[name]
		switch dev["type"] {
		case "unix-char", "unix-block", "unix-hotplug", "gpu", "usb", "pci", "infiniband", "proxy":
			return "device " + name + " (" + dev["type"] + ")"
		case "disk":
			if dev["pool"] == "" && dev["source"] != "" && dev["source"] != "cloud-init:config" && dev["source"] != "agent:config" {
				return "device " + name + " (disk from host " + dev["source"] + ")"
			}
		}
	}
	return ""
}

// profileAccess checks that each profile exists and returns the first host access that a profile
// not already attached (have) would bring.
func profileAccess(srv incus.InstanceServer, names, have []string) (string, error) {
	host := ""
	for _, p := range names {
		prof, _, err := srv.GetProfile(p)
		if err != nil {
			return "", fmt.Errorf("profile %q: %w", p, fail("get profile", err))
		}
		if h := hostAccess(prof.Config, prof.Devices); h != "" && host == "" && !slices.Contains(have, p) {
			host = "profile " + p + ": " + h
		}
	}
	return host, nil
}

// maskedDiff returns the keys that differ between two configs, with secret values hidden, for
// plans and the audit log.
func maskedDiff(before, after map[string]string) map[string]any {
	diff := map[string]any{}
	keys := map[string]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	for k := range keys {
		b, inB := before[k]
		a, inA := after[k]
		if inB == inA && b == a {
			continue
		}
		if secretKey.MatchString(k) {
			if inB {
				b = hidden
			}
			if inA {
				a = hidden
			}
		}
		switch {
		case !inB:
			diff[k] = map[string]any{"set": a}
		case !inA:
			diff[k] = map[string]any{"unset": b}
		default:
			diff[k] = map[string]any{"from": b, "to": a}
		}
	}
	return diff
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
