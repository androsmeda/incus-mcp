# incus-mcp

An MCP server for [Incus](https://linuxcontainers.org/incus/). It lets an MCP client such as Claude Code read an Incus server or cluster (instances, snapshots, profiles, networks, storage, images, projects, operations and warnings) and change it in two steps: a plan that shows what would change, then one apply.

It uses the official Incus Go client, connects the way the `incus` CLI does, and runs over stdio or over HTTP behind a gateway.

## Tools

Reads are always on. Each is annotated read-only and closed-world.

| Tool | What it returns |
| --- | --- |
| `incus_server` | Version, API extensions, storage, kernel, clustering, whether this client is trusted; with `resources=true` the host's CPU, memory, disks and GPUs |
| `incus_instances` | Containers and VMs with status, addresses, CPU and memory use, limits, profiles. Filters: `type`, `status`, `project`, `all_projects` |
| `incus_instance` | One instance: own and expanded config and devices, live state, snapshots, backups |
| `incus_instance_log` | Lists an instance's log files, or returns the end of one; with `console=true`, the end of its console log |
| `incus_profiles`, `incus_networks`, `incus_storage` | Profiles; networks with state and DHCP leases; pools with space used and their volumes |
| `incus_images`, `incus_projects`, `incus_cluster` | Local images; projects; cluster members |
| `incus_operations`, `incus_warnings` | Background operations; server warnings |
| `incus_events` | Listens on the event stream for up to 60 seconds and returns what came: lifecycle, operation and logging events |
| `incus_get` | Any other GET on the REST API, with the path checked against the Incus REST spec. Large JSON comes in pages; files, logs, metrics and exports come back as text or are saved to a file (see below) |

Config values whose key looks like a secret (password, secret, token, a key ending in `_key` and the like) come back as `<hidden>` in every answer, the audit log included. So do cloud-init user and vendor data, the password in a URL, and the secrets of websocket operations.

With `INCUS_MCP_TOOLS=all` four more tools appear:

- `incus_plan` takes a list of ops and writes nothing. It checks each op against the live server and returns the steps, what each would change (config keys before and after), and an expect text such as `0 create, 1 change, 0 delete, 0 exec`.
- `incus_apply(plan_id, expect)` runs the plan once.
- `incus_plan_critical` and `incus_apply_critical` do the same for the hard stops, which `incus_plan` refuses: every step that counts as delete or exec (deletes, snapshot restore, rebuild, exec, console, file writes, and changes that give root on the host) and `acknowledge_unknown_route`. Each apply tool runs only plans made by its own plan tool. Behind a gateway, give the critical pair only to the clients that may make those changes: a gateway picks tools, not arguments. The switches below still apply to both pairs.

The ops:

| Op | Does |
| --- | --- |
| `instance-create` | From `images:<alias>` (the public image server) or a local alias or fingerprint, with type, profiles, config, devices; `start=true` starts it |
| `instance-update` | Sets or unsets config keys, adds, replaces or removes devices, replaces profiles, changes the description |
| `instance-state` | start, stop, restart, freeze, unfreeze |
| `instance-rename`, `instance-delete` | Rename a stopped instance; delete one with its snapshots (a running one only with `force=true`) |
| `snapshot-create`, `snapshot-restore`, `snapshot-delete` | Snapshots, with optional expiry |
| `exec` | Runs a command in a running instance and returns exit code, stdout and stderr (64 KiB each; longer output is saved in full to a file) |
| `files-push` | Writes a file, directory or symlink inside an instance, with optional owner, mode and append. The content is text, base64, or a file on the server's machine |
| `profile-*`, `network-*`, `volume-*`, `project-*` | create, update, delete |
| `api` | Any other POST, PUT, PATCH or DELETE on the REST API, checked against the REST spec. The body is JSON, or raw bytes (`content` or `content_base64`) with extra headers |

## How changes stay safe

Three switches decide what an apply may do. `INCUS_MCP_WRITE=1` allows creates and changes. `INCUS_MCP_DELETE=1` also allows deletes, snapshot restores and rebuilds, since a restore or a rebuild overwrites the disk. `INCUS_MCP_EXEC=1` allows running commands. A plan that needs a switch the server lacks is refused when it is made, and the switch is checked again on apply. Raw `api` calls are counted the same way: a rebuild, or a copy that refreshes an existing instance or volume, needs `INCUS_MCP_DELETE`, and an exec, a file write or a template change inside an instance needs `INCUS_MCP_EXEC`. So does `files-push`.

Some changes give root on the host, and those need `INCUS_MCP_WRITE=1` and `INCUS_MCP_EXEC=1` together: a `raw.*` key (a `raw.lxc` hook or `raw.dnsmasq`, for example), `linux.kernel_modules`, a privileged container, a host device (unix, GPU, USB, PCI, proxy) or a disk from a host path, a profile that carries one of these, a copy of an instance or snapshot that has one, importing an instance backup, and trusting a certificate or a new cluster member. The plan shows such a step with `host_access` and counts it as exec. The list follows what Incus blocks in a restricted project. For Incus itself to refuse them too, trust the server's certificate with `--restricted --projects=...` and set `restricted=true` on those projects.

Before anything runs, an op is refused if its object is missing, already in the wanted state, still in use (for deletes) or badly named. An instance-update that would change nothing is refused too.

Each change sends the ETag Incus gave at plan time. If the object changed in between, Incus refuses the write and the apply stops at that step. The answer lists the steps that ran, the one that failed and the ones that did not run. Deletes and state changes carry no ETag, because Incus takes none there; an instance delete counts the snapshots again instead and stops if the number changed.

Incus ignores config keys it does not know and still reports success, so after a write the server reads the object back and reports any key that did not stick.

A plan is used once and expires after 15 minutes. It lives only in the running process, so a restart drops it. The expect text has to come back unchanged, which means the count a person approved is the count that runs.

Every plan and every applied step is appended to `audit.jsonl` in the state directory. If the log cannot be written, the apply stops.

`incus_get` and the `api` op check the method and path against the Incus REST spec bundled with the build. Incus ignores what it does not know and still answers, so a mistyped path is refused here and never reaches the server. A route newer than the bundled spec goes through only with `acknowledge_unknown_route=true`. The answer or plan then carries a warning, and an `api` call on such a route counts as a delete, or as exec when its path names `exec`, `console`, `files`, `sftp` or `metadata`. A path that leaves `/1.0` or has `..` in it is refused either way.

A push from a local file (`source`) records the file's size and SHA-256 in the plan, and the apply refuses to send it if the file changed since. `source` must resolve (symlinks followed) inside `INCUS_MCP_SOURCE_DIR`, which defaults to `files/` in the state directory, so the client key and other local files cannot be pushed.

## Text from inside instances

Some answers carry text that whoever controls an instance can write: `incus_instance_log` (the console log too), the output of `exec`, logging events from `incus_events`, and what `incus_get` reads from inside an instance, such as files and exec logs. The model reads it like any other tool result, so a guest can plant instructions in it. Such text cannot change anything on its own, because every write still needs a plan, its expect text and an apply. Keep a person in front of `incus_apply` (Claude Code asks before each call unless you allow the tool), and when a model works with instances you don't trust, run the server without `INCUS_MCP_EXEC`, which also refuses the changes that give root on the host (see above).

## Large answers and files

A tool result holds at most 256 KiB. When the JSON from `incus_get` is larger, the answer carries one page of the serialized JSON (`metadata_page`) with `total_bytes` and `next_offset`. Ask again with `offset` set to `next_offset` until an answer has no `next_offset`. Secret-looking values are hidden before the JSON is cut into pages. The object can change between two calls, so a long read is not a snapshot.

Answers that are not JSON, such as a file from `/1.0/instances/<name>/files?path=...`, an exec log from `/1.0/instances/<name>/logs/exec-output/<file>`, `/1.0/metrics`, or an image or backup export, come back as text if they are UTF-8 and fit in one page. Anything larger, or binary, is saved to `files/` in the state directory, and the answer gives `saved_to`, `size`, `content_type` and `sha256`, plus the first page when it is text (`offset` pages through the rest). `save=true` always saves; for JSON it saves the masked metadata. File answers also carry Incus's `X-Incus-uid`, `X-Incus-gid`, `X-Incus-mode` and `X-Incus-type` headers. File contents are not masked.

`exec` keeps 64 KiB of stdout and of stderr in its answer. When a command prints more, the whole stream goes to a file in the same folder, and `full_output` gives its path, size and SHA-256.

Saved files stay in the state directory's `files/` folder until you delete them. They are written with mode 0600.

## What it does not do

The console, `sftp` and an operation's own websocket (`/1.0/operations/<id>/websocket`) are interactive sessions, and an MCP tool call is a single request and answer, so this server does not open them. Use `exec` to run commands, `files-push` and `incus_get` on `.../files` to move files, `incus_instance_log` with `console=true` to read what the console printed, and `incus_events` for the event stream.

## Install

```sh
go install github.com/androsmeda/incus-mcp@latest
```

Each tagged release has binaries for Linux, macOS and Windows (amd64 and arm64) with checksums and SBOMs on the [Releases](https://github.com/androsmeda/incus-mcp/releases) page, and the image `ghcr.io/androsmeda/incus-mcp:vX.Y.Z` (also `:latest`) for amd64 and arm64: a static binary on distroless, non-root, HTTP mode on. GitHub attests the build provenance of both, so `gh attestation verify <file> --repo androsmeda/incus-mcp` or `gh attestation verify oci://ghcr.io/androsmeda/incus-mcp:vX.Y.Z --repo androsmeda/incus-mcp` checks where a binary or image came from. Every commit on `main` also gets an amd64 image tagged with its commit SHA.

Each release is also listed in the [MCP Registry](https://registry.modelcontextprotocol.io) as `io.github.androsmeda/incus-mcp`. The entry runs the image over stdio, with your certificate directory mounted read-only at `/certs` and every switch off by default.

## Connecting to Incus

By default it uses the `incus` CLI's config (`~/.config/incus/config.yml`, or `$INCUS_CONF`): if `incus list` works for you, this works too, with the same remote and certificate. `INCUS_MCP_REMOTE` picks a remote other than the default.

Without a CLI config, for example in a container, give the address directly:

- `INCUS_MCP_URL=unix:///var/lib/incus/unix.socket` for the local socket
- `INCUS_MCP_URL=https://host:8443` with `INCUS_MCP_CLIENT_CERT` and `INCUS_MCP_CLIENT_KEY` (file paths), and `INCUS_MCP_SERVER_CERT` to pin the server's certificate

A new client certificate:

```sh
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:secp384r1 -sha384 -nodes -days 3650 \
  -subj "/CN=incus-mcp" -keyout incus-mcp.key -out incus-mcp.crt
incus config trust add-certificate incus-mcp.crt
```

At start it checks that Incus trusts it. Incus answers untrusted clients too, so without this check a missing trust would only show up at the first tool call. A certificate added with `--restricted --projects=...` limits the server to those projects.

## Configuration

| Variable | Default | Meaning |
| --- | --- | --- |
| `INCUS_MCP_REMOTE` | the CLI's default remote | Remote from the CLI config |
| `INCUS_MCP_URL`, `INCUS_MCP_CLIENT_CERT`, `INCUS_MCP_CLIENT_KEY`, `INCUS_MCP_SERVER_CERT` | | Direct connection, see above |
| `INCUS_MCP_PROJECT` | `default` | Project for tools called without one |
| `INCUS_MCP_TOOLS` | `read` | `read`, or `all` for plan and apply |
| `INCUS_MCP_WRITE`, `INCUS_MCP_DELETE`, `INCUS_MCP_EXEC` | off | What an apply may do, see above |
| `INCUS_MCP_SOURCE_DIR` | `<state dir>/files` | Directory a `files-push` `source` must be inside (symlinks resolved) |
| `INCUS_MCP_STATE_DIR` | user config dir `/incus-mcp` | Where `audit.jsonl` goes, and saved answers and exec output (`files/`) |
| `INCUS_MCP_TRANSPORT` | `stdio` | `stdio` or `http` |
| `INCUS_MCP_HTTP_ADDR` | `127.0.0.1:8000` | HTTP listen address |
| `INCUS_MCP_HTTP_TOKEN` | | Required for HTTP: at least 32 printable characters |
| `INCUS_MCP_HTTP_ALLOWED_HOSTS` | `127.0.0.1:<port>,localhost:<port>,[::1]:<port>` | Host headers to accept, comma separated |

## Claude Code

```sh
claude mcp add incus -- incus-mcp
claude mcp add incus -e INCUS_MCP_TOOLS=all -e INCUS_MCP_WRITE=1 -- incus-mcp
```

The first is read-only. The second adds plan and apply, with creates and changes allowed. Unless you have allowed the tool in your settings, Claude Code asks before each call to `incus_apply` or `incus_apply_critical`.

## Over HTTP, behind a gateway

`INCUS_MCP_TRANSPORT=http` serves streamable HTTP at `/mcp` (stateless, JSON responses). Each request needs exactly one `Authorization: Bearer <INCUS_MCP_HTTP_TOKEN>` header and a Host header from the allow-list; anything else gets 401 or 403. It speaks plain HTTP, so keep the port on a private network or localhost.

```sh
docker run -d --name incus-mcp \
  -e INCUS_MCP_HTTP_TOKEN=... -e INCUS_MCP_HTTP_ALLOWED_HOSTS=incus-mcp:8000 \
  -e INCUS_MCP_URL=https://incus.lan:8443 \
  -e INCUS_MCP_CLIENT_CERT=/certs/client.crt -e INCUS_MCP_CLIENT_KEY=/certs/client.key \
  -e INCUS_MCP_SERVER_CERT=/certs/server.crt \
  -v /path/to/certs:/certs:ro -v incus-mcp-state:/state \
  ghcr.io/androsmeda/incus-mcp:<sha>
```

## Development

```sh
go test ./...
go test -race ./...   # needs cgo; CI runs it on Linux
```

The tests run the real Incus client library against a fake Incus server (`internal/fake`) over HTTPS with a pinned certificate, including async operations, ETags and exec over websockets.

`internal/spec/routes.txt` is generated from `doc/rest-api.yaml` in the Incus repository. The server never fetches the spec; it is part of the build. To refresh it, change the version in the `go:generate` line in `internal/spec/spec.go` and run:

```sh
go generate ./internal/spec
```

That downloads `rest-api.yaml` for that release from GitHub. From a local copy instead:

```sh
go run ./internal/spec/gen path/to/rest-api.yaml v7.7.0 > internal/spec/routes.txt
```

## License

MIT
