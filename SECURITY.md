# Security

## Reporting a vulnerability

Report it privately on GitHub: in this repository's Security tab, choose "Report a vulnerability" ([direct link](https://github.com/androsmeda/incus-mcp/security/advisories/new)). Please don't open a public issue for it.

Fixes go into the latest release.

## What the server guards

incus-mcp holds an Incus client certificate, and a model drives it. These are the boundaries it has to keep, and a way around any of them is a vulnerability:

- An apply runs only the steps its plan showed, and only with that plan's `plan_id` and unchanged expect text.
- A step needs its switch (`INCUS_MCP_WRITE`, `INCUS_MCP_DELETE` or `INCUS_MCP_EXEC`) at plan time and again at apply time. Raw `api` ops are classified the same way.
- A raw call (`incus_get` or the `api` op) reaches only a method and path listed in the bundled Incus REST spec.
- Config values that look like secrets are masked in every answer and in the audit log.
- No apply step runs without a line in the audit log.
- In HTTP mode, every request needs the bearer token and a Host header from the allow-list.

Out of scope:

- What an operator turns on deliberately. With `INCUS_MCP_EXEC=1` the model can run commands in instances; that is what the switch is for.
- Bugs in Incus itself. Report those to [lxc/incus](https://github.com/lxc/incus/security).
- Instructions a guest writes into a log or command output. The README's section "Text from inside instances" explains why such text cannot make a change on its own.

## Limiting what the server can reach

The switches limit what the server will do. To limit what its certificate can do whatever the server does, trust it as a restricted client: `incus config trust add-certificate --restricted --projects=<projects> incus-mcp.crt`. Incus then refuses anything outside those projects.

## Local files pushed into instances

`files-push` with `source` only reads files inside `INCUS_MCP_SOURCE_DIR` (default: `files/` in the state directory), after resolving symlinks. Keep the client key, certificates and anything secret out of that directory.
