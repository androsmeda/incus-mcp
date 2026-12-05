package tools

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func registerEvents(s *mcp.Server, d *Deps) {
	addRead(s, "incus_events", "Events",
		"Listens on the Incus event stream (/1.0/events) for a few seconds and returns the events seen: lifecycle (instance started, profile updated...), operation and logging events. Secret-looking values are hidden. Logging events can carry text from inside instances. It only listens; to follow an operation use incus_operations.",
		d.events)
}

type eventsIn struct {
	Types       []string `json:"types,omitempty" jsonschema:"Event types: lifecycle, operation, logging (and others the server knows). Default: all"`
	Seconds     int      `json:"seconds,omitempty" jsonschema:"How long to listen. Default 5, at most 60"`
	MaxEvents   int      `json:"max_events,omitempty" jsonschema:"Stop after this many events. Default 200, at most 1000"`
	Project     string   `json:"project,omitempty" jsonschema:"Incus project. Default: the server's configured project"`
	AllProjects bool     `json:"all_projects,omitempty" jsonschema:"Events from every project"`
}

var eventType = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

func (d *Deps) events(ctx context.Context, in eventsIn) (any, error) {
	secs := in.Seconds
	if secs <= 0 {
		secs = 5
	}
	if secs > 60 {
		return nil, errors.New("seconds is at most 60")
	}
	maxEvents := in.MaxEvents
	if maxEvents <= 0 {
		maxEvents = 200
	}
	maxEvents = min(maxEvents, 1000)
	q := url.Values{}
	if in.AllProjects {
		q.Set("all-projects", "true")
	} else {
		p := strings.TrimSpace(in.Project)
		if p == "" {
			p = d.Cfg.Project
		}
		q.Set("project", p)
	}
	for _, t := range in.Types {
		if !eventType.MatchString(t) {
			return nil, fmt.Errorf("event type %q is not a plain name like lifecycle", t)
		}
	}
	if len(in.Types) > 0 {
		q.Set("type", strings.Join(in.Types, ","))
	}

	conn, err := d.Srv.RawWebsocket("/events?" + q.Encode())
	if err != nil {
		return nil, fail("listen to events", err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	_ = conn.SetReadDeadline(time.Now().Add(time.Duration(secs) * time.Second))
	events := []any{}
	full := false
	for {
		var ev map[string]any
		err := conn.ReadJSON(&ev)
		if err != nil {
			var ne net.Error
			if (errors.As(err, &ne) && ne.Timeout()) || ctx.Err() != nil {
				break
			}
			if len(events) > 0 {
				break // the stream ended; return what came
			}
			return nil, fmt.Errorf("event stream: %w", err)
		}
		events = append(events, maskAny(ev))
		if len(events) >= maxEvents {
			full = true
			break
		}
	}
	return map[string]any{"events": events, "count": len(events), "listened_s": secs, "stopped_at_max": full}, ctx.Err()
}
