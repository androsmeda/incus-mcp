package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Step kinds. Each kind needs its own switch at plan time and again at apply time.
const (
	kindCreate = "create"
	kindChange = "change"
	kindDelete = "delete"
	kindExec   = "exec"
)

// planTTL is how long a plan can be applied.
const planTTL = 15 * time.Minute

// maxSteps keeps plans reviewable.
const maxSteps = 20

// step is one checked action, ready to run. The exported fields are what a plan shows and the
// audit log records; run does the work and, where Incus could silently drop a value, reads back
// what it wrote.
type step struct {
	Op      string         `json:"op"`
	Project string         `json:"project"`
	Target  string         `json:"target"`
	Kind    string         `json:"kind"`
	Summary string         `json:"summary"`
	Changes map[string]any `json:"changes,omitempty"`
	Warning string         `json:"warning,omitempty"`
	Host    string         `json:"host_access,omitempty"` // what in the change gives root on the host; such a step counts as exec

	run func(ctx context.Context) (map[string]any, error)
}

type plan struct {
	ID       string
	Steps    []*step
	Expect   string
	Expires  time.Time
	Critical bool // made by incus_plan_critical; only incus_apply_critical applies it
}

// expectText counts the steps by kind, e.g. "1 create, 2 change, 0 delete, 0 exec". The caller
// has to send it back unchanged with the apply, so the count it approves is the count it gets.
func expectText(steps []*step) string {
	n := map[string]int{}
	for _, s := range steps {
		n[s.Kind]++
	}
	return fmt.Sprintf("%d create, %d change, %d delete, %d exec", n[kindCreate], n[kindChange], n[kindDelete], n[kindExec])
}

// plans holds plans in memory. A plan lives only in the process that made it, and is used once.
type plans struct {
	mu  sync.Mutex
	m   map[string]*plan
	now func() time.Time
}

func newPlans() *plans { return &plans{m: map[string]*plan{}, now: time.Now} }

func (p *plans) put(steps []*step, critical bool) *plan {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	pl := &plan{ID: "p-" + hex.EncodeToString(b), Steps: steps, Expect: expectText(steps), Expires: p.now().Add(planTTL), Critical: critical}
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, old := range p.m {
		if p.now().After(old.Expires) {
			delete(p.m, id)
		}
	}
	p.m[pl.ID] = pl
	return pl
}

// take removes and returns the plan if it exists, has not expired, expect matches and it is of the
// caller's tier. A wrong expect or tier leaves the plan in place.
func (p *plans) take(id, expect string, critical bool) (*plan, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pl, ok := p.m[strings.TrimSpace(id)]
	if !ok {
		return nil, fmt.Errorf("plan %q is unknown, already applied, or from a server process that has restarted. Make a new plan with incus_plan", id)
	}
	if p.now().After(pl.Expires) {
		delete(p.m, pl.ID)
		return nil, fmt.Errorf("plan %s expired at %s. Make a new plan with incus_plan", pl.ID, pl.Expires.UTC().Format(time.RFC3339))
	}
	if pl.Critical != critical {
		if pl.Critical {
			return nil, fmt.Errorf("plan %s was made by incus_plan_critical; apply it with incus_apply_critical", pl.ID)
		}
		return nil, fmt.Errorf("plan %s was made by incus_plan; apply it with incus_apply", pl.ID)
	}
	if strings.TrimSpace(expect) != pl.Expect {
		return nil, fmt.Errorf("expect %q does not match the plan's %q. Send the plan's expect text unchanged", expect, pl.Expect)
	}
	delete(p.m, pl.ID)
	return pl, nil
}
