// Package spec checks raw API calls against Incus's own REST spec. Incus ignores what it does not
// know, so a mistyped path or method must be refused here rather than reach the server. A route
// newer than the bundled spec fails with ErrUnknown, which a caller may let through when told to.
package spec

//go:generate go run ./gen https://raw.githubusercontent.com/lxc/incus/v7.7.0/doc/rest-api.yaml v7.7.0 routes.txt

import (
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

//go:embed routes.txt
var routesTxt string

type route struct {
	method string
	segs   []string // "{x}" matches any one segment
	text   string
}

var routes = parse(routesTxt)

// ErrUnknown is matched (errors.Is) by the error Match returns for a clean path whose method and
// path are not in the bundled spec: a typo, or a route newer than this build.
var ErrUnknown = errors.New("route not in the bundled REST spec")

type unknownError struct{ msg string }

func (e *unknownError) Error() string        { return e.msg }
func (e *unknownError) Is(target error) bool { return target == ErrUnknown }

func parse(txt string) []route {
	var out []route
	for _, line := range strings.Split(txt, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		method, path, _ := strings.Cut(line, " ")
		out = append(out, route{method: method, segs: strings.Split(strings.Trim(path, "/"), "/"), text: path})
	}
	return out
}

// Version is the Incus release the routes come from.
func Version() string {
	first, _, _ := strings.Cut(routesTxt, "\n")
	if _, rest, ok := strings.Cut(first, " at "); ok {
		v, _, _ := strings.Cut(rest, ". ")
		return v
	}
	return "unknown"
}

// Clean checks that a path (with or without a query string) is a plain, clean API path under
// /1.0 and returns the path without its query.
func Clean(rawPath string) (string, error) {
	u, err := url.Parse(rawPath)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return "", fmt.Errorf("path %q must be a plain API path like /1.0/instances/web", rawPath)
	}
	p := u.Path
	if p != "/1.0" && !strings.HasPrefix(p, "/1.0/") {
		return "", fmt.Errorf("path %q must start with /1.0", rawPath)
	}
	for _, s := range strings.Split(strings.Trim(p, "/"), "/") {
		if s == "" || s == "." || s == ".." {
			return "", fmt.Errorf("path %q has an empty or relative segment", rawPath)
		}
	}
	return p, nil
}

// Match checks method and path (with or without a query string) and returns the route
// template, e.g. "/1.0/instances/{name}". The path must be clean and under /1.0. A clean path
// that is not in the spec gives an error that matches ErrUnknown.
func Match(method, rawPath string) (string, error) {
	p, err := Clean(rawPath)
	if err != nil {
		return "", err
	}
	segs := strings.Split(strings.Trim(p, "/"), "/")
	method = strings.ToUpper(method)
	pathKnown := false
	for _, r := range routes {
		if !segsMatch(r.segs, segs) {
			continue
		}
		pathKnown = true
		if r.method == method {
			return r.text, nil
		}
	}
	if pathKnown {
		return "", &unknownError{fmt.Sprintf("no %s on %s in the REST spec of Incus %s", method, p, Version())}
	}
	return "", &unknownError{fmt.Sprintf("no route %s in the REST spec of Incus %s; check the path against https://linuxcontainers.org/incus/docs/main/rest-api-spec/", p, Version())}
}

func segsMatch(tmpl, segs []string) bool {
	if len(tmpl) != len(segs) {
		return false
	}
	for i, t := range tmpl {
		if strings.HasPrefix(t, "{") && strings.HasSuffix(t, "}") {
			continue
		}
		if t != segs[i] {
			return false
		}
	}
	return true
}
