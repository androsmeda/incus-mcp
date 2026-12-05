# incus-mcp

MCP server for Incus: read tools, plus changes through plan then apply. See CONTRIBUTING.md (commands, layout, rules) and SECURITY.md (threat model).

## Commands

- `go test -race ./...` (needs cgo; otherwise `go test ./...`)
- `gofmt -l .` must print nothing; `go vet ./...` must pass
- `golangci-lint run` must report 0 issues (v2.15.0 in CI)
- `go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...`

## Rules

- A new read tool goes through `addRead` (read-only, closed-world annotations).
- A new change is an op registered with `addOp`, with the right step kind: create/change need WRITE, delete and data overwrite need DELETE, running code or writing files in an instance needs EXEC. Raw `api` calls are classified by `rawKind`.
- Every change goes plan, then apply with the expect text. Never bypass that.
- Tests run only against `internal/fake`; never connect to a real Incus host.
- Never hand-edit generated `internal/fake/extensions.go` or `internal/spec/routes.txt` (see CONTRIBUTING.md to regenerate).
- Never print, log or commit `INCUS_MCP_*` secrets (HTTP token, client key) or key files.
- Mask config values that look like secrets in anything new that returns config (`maskConfig`).
- Use neutral example names and addresses (`server1`, `192.0.2.x`).
