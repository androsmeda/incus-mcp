# Contributing

Issues and pull requests are welcome. Before adding a dependency, open an issue: the Incus client already brings in a large tree of modules.

## Commands

- `go test ./...` runs the whole suite. It drives the real Incus client library against the fake Incus server in `internal/fake`, over HTTPS with a pinned certificate.
- `go test -race ./...` needs cgo. Without a C toolchain (on Windows, for example), run it in a container: `docker run --rm -v "$PWD:/src" -w /src golang:1.26 go test -race ./...` (in Git Bash, prefix it with `MSYS_NO_PATHCONV=1`).
- `gofmt -l .` must print nothing and `go vet ./...` must pass.
- `golangci-lint run` must report 0 issues, with the settings in `.golangci.yml` (CI uses golangci-lint v2.15.0).
- `go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...` must find no vulnerabilities.
- CI runs all of these and the race tests on every push and pull request. `main` accepts only commits whose CI check has passed.
- `docker build -t incus-mcp:local .` builds the image: a static binary on distroless, non-root, HTTP mode on.

## Layout

- `main.go`: reads the config, connects, registers the tools, serves.
- `internal/config`: every setting comes from an `INCUS_MCP_*` environment variable, and a bad value stops the start.
- `internal/connect`: uses the incus CLI config by default, or `INCUS_MCP_URL` with certificate files. It refuses to start if Incus does not trust the client.
- `internal/serve`: stdio, or stateless streamable HTTP behind a bearer token and a Host allow-list.
- `internal/tools`:
  - `read.go`: the read tools
  - `plan.go`, `change.go`: the plan store, `incus_plan`, `incus_apply`, their critical pair and the step kinds
  - `ops_instance.go`: instance, snapshot and exec steps
  - `ops_objects.go`: profile, network, volume and project steps
  - `ops_files.go`: the `files-push` step
  - `raw.go`: `incus_get` and the `api` op
  - `events.go`: `incus_events`
  - `files.go`: saving large or binary answers under the state directory
- `internal/spec`: `routes.txt` is generated from Incus's `doc/rest-api.yaml` by `internal/spec/gen`, and `Match` checks raw calls against it.
- `internal/audit`: `audit.jsonl` in the state directory.
- `internal/fake`: the fake Incus server used by the tests. `extensions.go` is generated from the Incus client module; don't edit it by hand.

## Rules the code depends on

- A new read tool goes through `addRead`, so it is annotated read-only and closed-world. Gateways filter tools on those annotations.
- A new change is an op registered with `addOp`. Its builder reads the live object, refuses at plan time (missing, already in the wanted state, in use, bad name) and returns a `step` of the right kind. The kind decides which switch the step needs:
  - create and change need `INCUS_MCP_WRITE`
  - delete, and anything that overwrites data (such as a snapshot restore), needs `INCUS_MCP_DELETE`
  - running code or writing files inside an instance needs `INCUS_MCP_EXEC`
- A raw `api` call is classified the same way (`rawKind`), so it cannot get around a switch.
- A write sends the ETag from plan time. Where Incus can silently drop a field, read the object back and report what did not stick (`checkKept`).
- Config values that look like secrets are masked in answers and in the audit log (`maskConfig`, `maskAny`, `maskedDiff`). Anything new that returns config must keep that.
- Errors keep Incus's own message and add a hint only for the status they explain (`fail`).
- Test against the fake first. If it lacks an endpoint, add the endpoint in Incus's own response format (sync or async operation, ETag, `error_code`) instead of mocking the client.

## Examples and test data

Use neutral names and documentation addresses: `server1`, `10.123.45.x`, `192.0.2.x`. No real hostnames, addresses or node names.

## Incus versions

The client module is `github.com/lxc/incus/v7`. Servers on 6.0 LTS work too, because the client checks API extensions per call. After moving to a new client version, regenerate `internal/spec/routes.txt` (`go generate ./internal/spec` after updating the version in `spec.go`; see the README) and `internal/fake/extensions.go` from the same release.
