package spec

import (
	"errors"
	"strings"
	"testing"
)

func TestMatch(t *testing.T) {
	ok := map[string]string{
		"GET /1.0":                       "/1.0",
		"GET /1.0/instances?recursion=1": "/1.0/instances",
		"PUT /1.0/instances/web":         "/1.0/instances/{name}",
		"put /1.0/instances/web/state":   "/1.0/instances/{name}/state",

		"DELETE /1.0/storage-pools/default/volumes/custom/data": "/1.0/storage-pools/{poolName}/volumes/{type}/{volumeName}",
	}
	for in, want := range ok {
		m, p, _ := strings.Cut(in, " ")
		got, err := Match(m, p)
		if err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %q", in, got, err, want)
		}
	}
	bad := map[string]string{
		"GET /1.0/instancez":          "no route",
		"PATCH /1.0/instances":        "no PATCH",
		"GET /2.0/instances":          "must start with /1.0",
		"GET /1.0/instances/../certs": "relative segment",
		"GET https://evil/1.0":        "plain API path",
		"GET /1.0//instances":         "empty",
	}
	for in, want := range bad {
		m, p, _ := strings.Cut(in, " ")
		if _, err := Match(m, p); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want an error containing %q", in, err, want)
		}
	}
	for in, unknown := range map[string]bool{
		"GET /1.0/instancez":          true,
		"PATCH /1.0/instances":        true,
		"GET /2.0/instances":          false,
		"GET /1.0/instances/../certs": false,
	} {
		m, p, _ := strings.Cut(in, " ")
		if _, err := Match(m, p); errors.Is(err, ErrUnknown) != unknown {
			t.Errorf("%s: ErrUnknown is %v, want %v (%v)", in, !unknown, unknown, err)
		}
	}
	if Version() != "v7.7.0" {
		t.Errorf("version: %q", Version())
	}
}
