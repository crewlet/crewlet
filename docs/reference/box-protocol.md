# Remote Box Protocol

The remote box protocol is the HTTP API through which the engine drives boxes on a **box service** it does not run: a service that makes an isolated box for each executor run, runs commands and detached jobs in it, reads and writes its files, and removes it. Any service that answers every route below is a box backend the engine can drive: a company places runs on it with `run_in: remote` and a `providers.sandbox.remote` block ([Remote sandboxes](../concepts/code-sandbox.md#remote-sandboxes)). The protocol names no runtime or scheduler: how a service isolates, sizes and places a box is its own decision.

This page is for the author of a service. Why the engine drives boxes this way is [ADR-0188](../../adr/0188-a-remote-box-is-driven-over-an-open-protocol-by-the-node-that-launched-it.md); the wire types are `internal/boxproto`, and `internal/sandbox/remotetest` is a complete reference service over the engine's own local backend. The engine's own kubernetes cell serves the same protocol from inside each box pod (`crewlet box-serve`, [ADR-0192](../../adr/0192-an-engine-on-kubernetes-starts-its-boxes-as-pods-itself-and-drives-them-over-the-box-protocol.md)), one box per pod, its routes shared with the reference service (`internal/boxserve`).

## Requests

- **Base URL.** Every route is relative to the service's base URL, which must be `https`, or `http` to a loopback IP address or exactly `localhost` (never a name under it, which nothing guarantees resolves to loopback): every request carries the engine's token, and every box is made with its run's credentials. The engine never follows a redirect: a `3xx` is a refusal.
- **Authentication.** Every request carries `Authorization: Bearer <token>`. A missing or wrong token is `401 unauthorized`; a token the service knows and will not serve is `403 forbidden`. The token names the engine to the service. It is never handed to a box, and it opens nothing of the engine.
- **A box belongs to the account whose token made it.** Every route naming a box answers `404 box_gone` to any other account, and a listing shows that account's boxes alone. To rotate a token, accept a second one for the same account until the engine's configuration carries it, so running boxes stay reachable.
- **Trust.** A box is made with its run's environment, which holds the credential its harness signs in with and others the engine's configuration hands it. Run the service, and keep its logs, as you would keep those credentials.
- **Bodies** are JSON (`Content-Type: application/json`), except a file's bytes, which are raw.
- **Ids** of boxes and jobs, and the turns and checks a listing names, are 1 to 256 bytes of printable ASCII with no space, holding the engine's token in no spelling (as written, quoted, escaped for JSON or a URL in either case, or in base64); the engine refuses any other, and a listed box carrying one is not the node's. They are opaque to the engine, and sent back as one escaped path segment. An id leaves the engine's client only as the opaque handle of its box, job, turn or check, once it passed this rule: on a run's row, in a log line and in the next request.

## Routes

| Method and path | Request | Answer |
|---|---|---|
| `GET /v1/service` | | `200` `{"versions": ["v1"]}`: the protocol versions the service speaks. The engine probes it to say whether the cell is ready. |
| `POST /v1/boxes` | [a box to make](#making-a-box) | `201` [a box](#a-box) |
| `GET /v1/boxes?owner=<name>` | | `200` `{"boxes": [...]}`, every box made with that owner |
| `GET /v1/boxes/{box}` | | `200` [a box](#a-box), without waking or touching it |
| `DELETE /v1/boxes/{box}` | | `204`; the box and its files are gone, running or paused |
| `POST /v1/boxes/{box}/resume` | | `200` [a box](#a-box), resumed where it was paused, and touched |
| `POST /v1/boxes/{box}/pause` | | `204`; its processes are frozen and its files kept. Pausing a paused box answers `204` too, and touches it |
| `POST /v1/boxes/{box}/touch` | | `204`; its lease starts again |
| `POST /v1/boxes/{box}/exec` | [a command](#commands) | `200` `{"exit_code", "stdout", "stderr"}` once it exits, whatever its code |
| `POST /v1/boxes/{box}/jobs` | [a command](#commands) | `201` `{"id", "state": "running"}` once it has started, detached |
| `GET /v1/boxes/{box}/jobs/{job}` | | `200` `{"id", "state"}`: `running`, `ended` or `lost` ([jobs](#jobs)) |
| `POST /v1/boxes/{box}/jobs/{job}/end` | `{"pid": N}` | `204` once SIGUSR1 reached process `N` of the job |
| `POST /v1/boxes/{box}/jobs/{job}/kill` | | `204` once every process of the job is gone |
| `PUT /v1/boxes/{box}/files?path=<abs>` | the file's bytes | `204` once the file is replaced whole |
| `GET /v1/boxes/{box}/files?path=<abs>&...` | | `200` the bytes the [read](#reading-a-file) asks for |

Every route but `GET /v1/service`, `POST /v1/boxes` and the listing names one box, and answers `404 box_gone` where the service holds no such box. Every route that runs something in a box, reads or writes it, or touches it answers `409 box_paused` for a paused box the service cannot serve without waking it; the engine never reads a paused box.

### Making a box

```json
{
  "owner": "node-1",
  "turn": "0f1d4c07-6d2a-4e2b-9a3c-5b8e17d04c21",
  "harness": "claude-code",
  "env": {"ANTHROPIC_API_KEY": "sk-ant-..."},
  "lease_seconds": 900,
  "paused_lease_seconds": 2700
}
```

- **`owner`** is the engine node that made the box and alone drives it, unique among the engines an account serves. A node lists its own boxes by it, and reclaims those no run names any more.
- **`turn`** or **`check`**: exactly one, the run or check attempt the box is made for, kept on the box and listed with it.
- **`harness`** names the coding CLI the box's image is to hold. A service that cannot run it answers `400 invalid`.
- **`env`** is the box's environment: every command and job runs with it, a command's own `env` laid over it. It holds credentials; keep it as a secret.
- **`lease_seconds`** and **`paused_lease_seconds`**: the service removes a running box no request has touched for the first, and a paused one for the second. Every request to a running box touches it, and so do a pause and a resume. They bound what an engine node that left for good leaves behind, and they are the only clock a service keeps on a box: it ends no job on a timer of its own.

A service that cannot make a box now (at its own capacity, or out of room) answers `429 at_capacity`: the engine holds the run and tries again, rather than failing it.

### A box

```json
{"id": "b-123", "state": "running", "home": "/home/user", "owner": "node-1", "turn": "0f1d4c07-..."}
```

`state` is `running` or `paused`. `home` is `/home/user` in every box, the path a container box's home is at, so setup steps and images name one home whichever cell runs them; the engine refuses a box whose home is elsewhere.

`GET /v1/boxes/{box}` may also carry `usage`, what the box has used so far, and only that route: `{"memory_peak_bytes": 3221225472, "cpu_peak_millicores": 1200}`, the most memory the box held at once less its inactive page cache (its working set), or all it held where its cgroup does not account for that cache, as under gVisor, and its busiest minute of CPU, each left out where it was not read. The field is optional and a service without it is answered as before. The engine reads it only from the helper in a `kubernetes` box (`crewlet box-serve`, which reads it from the box's own cgroup files, v2's or else v1's) and ignores it from any other service ([ADR-0194](../../adr/0194-a-kubernetes-box-asks-for-what-its-seats-last-boxes-used.md)).

### Commands

```json
{"command": "git status", "env": {"GIT_PAGER": "cat"}, "cwd": "workspace", "timeout_seconds": 60}
```

`command` runs with `sh -c` as the box's user. `cwd` is absolute or relative to the home; empty is `workspace` under the home. `timeout_seconds` bounds an exec, and the engine always sends one (ten minutes where its caller named none); a job takes none and runs until it ends or is killed. A service clips each of an exec's two output streams to its first 256 KiB.

### Jobs

A job is a detached process tree in its own process group: it outlives the request that started it, and its output goes to files in the box. Its state is:

- **`running`**: still working;
- **`ended`**: seen to end;
- **`lost`**: over with nothing that saw it end, such as after a restart of the service's agent in the box.

A job the box does not know is answered `404 job_gone`, which the engine reads as lost. `end` sends SIGUSR1 to one process of the job, its script, which ends its harness and packs its session; a pid that is no living process of the job is `409 not_job_process`. `kill` sends SIGTERM to the job's group, waits 5 seconds, sends SIGKILL and waits 5 more, keeping the box and its files; a box that knows no group of the job's own is `409 no_job_group`.

### Writing a file

A file's `path` is absolute and under the home; anything else is `400 outside_home`. A write replaces the file whole: the service stages the body under a fresh name beside the path and renames it over the path only once the body arrived whole, so a reader finds the old file or the new one, never a part. A body cut short leaves the file as it was. Anything at the path that is not a regular file is refused `409 not_regular_file` and left as it is.

### Reading a file

Every read answers `200`, two headers, the bytes and a trailer. Both headers are required: the engine refuses an answer without either.

- **`Box-File-Size`** is the file's whole size when it was opened. A missing file is `Box-File-Size: 0` and no bytes.
- **`Box-File-Identity`** names the open: the file's device, inode, size, modification and change times in nanoseconds, and link count, as six dot-separated decimals (`2049.1311.5120.1733650000000000000.1733650000000000000.1`), or `absent` for a missing file.
- **`Box-File-Change`**, declared in the `Trailer` header and sent after the bytes, is what became of the opened file by the end of the read: `unchanged`; `appended`, grown past the size it was opened at; or `changed`, cut, or written within that size.

The engine shows what it reads of a run's box only where the read was of one version of the file. A body that ends without the trailer, or with a value it does not know, is `changed`. To ask what became of the file since, or to read part of it again, the engine reads the same path again: a later answer whose identity names the same device and inode is the same file, compared as the engine compares its own boxes' files. One that names another is a file replaced at the path, which the engine does not read again.

The query picks one of four reads:

| Query | Bytes |
|---|---|
| `max=N` | the whole file, or `413 file_too_large` with the file's `size` where it holds more than `N` bytes |
| `tail=N` | at most the last `N` bytes |
| `offset=O&length=N` | at most `N` bytes from byte `O`; nothing where `O` is at or past the end |
| none | the whole file, streamed |

Each read is of the file as it stood when opened: bytes appended after that are the next read's. A read of something that is not a regular file is `409 not_regular_file`, with `kind` saying what it is, one of `a directory`, `a named pipe`, `a character device`, `a block device`, `a socket` or `a symbolic link` (the engine reads any other as `something other than a file`), and `on_the_way` set where it is a component on the way to the file.

## Refusals

Every refusal is one envelope:

```json
{"error": {"code": "box_gone", "message": "no such box"}}
```

| Code | Status | Meaning |
|---|---|---|
| `unauthorized` | 401 | missing or wrong token |
| `forbidden` | 403 | a token the service will not serve |
| `invalid` | 400 | a request the service will not run as written |
| `outside_home` | 400 | a path outside the box's home |
| `box_gone` | 404 | no such box |
| `job_gone` | 404 | no such job in the box |
| `box_paused` | 409 | a paused box the service cannot serve without waking it |
| `not_regular_file` | 409 | a read or write of something other than a regular file |
| `not_job_process` | 409 | an end sent to no living process of the job |
| `no_job_group` | 409 | a kill of a job whose group the box does not know |
| `file_too_large` | 413 | a whole read past its `max`, with `size` |
| `at_capacity` | 429 | no box can be made now |
| `unavailable` | 503 | a failure on the service's side that a wait may clear |

The engine acts on the code. For a code it does not know, `429` and `5xx` are a service that may answer later, and any other status is a configuration a person has to change. A refusal is read to its first 64 KiB to find its code. **No word a service writes leaves the engine.** An error the engine reports names the route, the HTTP status, and only what the engine names in closed words: the code where it knows it (any other reads as an unknown code), a file's kind as listed above, a box's or a job's state where it knows it, how many versions a service lists, and why a request went unanswered (not in time, not reached, a TLS certificate or handshake refused, a connection that broke off, an answer outside HTTP, an answer that broke off). A refusal's message, any body, header, redirect target and version name are never repeated in an error, a log, the node's status record or the Models page, and an id only as the handle the id rule above admits. Bytes a service sends on a connection no request is waiting on are logged as a fixed sentence, never as sent.

## How long the engine waits

The engine bounds what it waits for, so a service that hangs holds no run: a minute for each route that is bookkeeping (make, get, list, pause, resume, touch, start or end a job), a minute and ten seconds for a job's kill (its SIGTERM, five seconds, SIGKILL and five more), an exec's own timeout and 30 seconds, and 30 seconds without progress on a file transfer: no byte of a write's body taken, or no answer begun once a request is whole. A transfer that keeps moving runs as long as its caller waits. A route cut off by these bounds is a service that did not answer, which the engine waits out like a `503`.

## What a box reaches

A box reaches the engine only at the addresses it is handed in its environment: the tool bridge (`CREWLET_MCP_BRIDGE_URL`), Gitlet (`CREWLET_BOX_GIT_URL`) and the telemetry receiver, each admitting the box by a token minted for its run alone. The service's network must route a box to those addresses; it must not route a box to anything else of the engine's.
