package tools

import (
	"strings"
	"testing"
	"time"
)

func TestPlansExpireAndAreSingleUse(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	p := newPlans()
	p.now = func() time.Time { return now }

	pl := p.put([]*step{{Kind: kindChange}, {Kind: kindDelete}}, false)
	if pl.Expect != "0 create, 1 change, 1 delete, 0 exec" {
		t.Fatalf("expect: %s", pl.Expect)
	}
	if _, err := p.take(pl.ID, "wrong", false); err == nil {
		t.Fatal("wrong expect accepted")
	}
	if _, err := p.take(pl.ID, " "+pl.Expect+" ", false); err != nil {
		t.Fatalf("take: %v", err)
	}
	if _, err := p.take(pl.ID, pl.Expect, false); err == nil {
		t.Fatal("a plan was used twice")
	}

	old := p.put([]*step{{Kind: kindExec}}, false)
	now = now.Add(planTTL + time.Second)
	if _, err := p.take(old.ID, old.Expect, false); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired plan: %v", err)
	}
}
