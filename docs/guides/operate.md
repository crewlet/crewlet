# Operating an Engine Through Its Operate Grant

Whatever runs an engine for a company (an orchestrator, a Kubernetes operator, a script on a schedule) has to watch it, back it up and stop it. It has no need to read the company's work. The **operate grant** is one credential for exactly that job: it opens the `/operate/` routes and nothing else, and no other credential opens them. An engine run this way needs no admin token in the hands of whatever runs it, and with its first person [seeded](../concepts/identity-and-access.md#or-seeded-by-whatever-runs-the-engine) it needs no Tier A token at all.

## Setting it up

1. Make a credential of at least 26 characters, as random as an [`api.auth.tokens`](../getting-started/configuration.md#tier-a) value (`crewlet secrets keygen` prints one), and keep it where the caller reads it.
2. Put its SHA-256, never the credential, in the node's Tier A, with the directory an operate backup is written under:

   ```bash
   printf '%s' "$CREDENTIAL" | sha256sum    # the 64 hex characters
   ```

   ```yaml
   # crewlet.yaml (Tier A)
   operate:
     credential_sha256: "${CREWLET_OPERATE_CREDENTIAL_SHA256}"
     allowed_sources: [10.0.0.0/8]   # where whatever runs the engine calls from
     backup_dir: /var/lib/crewlet/operate-backups
     backup_limit: 3                 # the default
   ```

3. Restart the node, and present the credential as `Authorization: Bearer <credential>` on every operate request.

The digest opens nothing, so a rendered Tier A file, its backups and a log of it hold no credential. A credential under the 26-character floor is never admitted, even where its digest is set, and one that is also an `api.auth.tokens` value is refused at start. The routes answer only the address blocks `allowed_sources` lists, judged on the client address as the rest of the API judges it (through `api.trusted_proxies`); every other caller meets an unserved path. To rotate, set the new digest and restart: the old credential stops working at that restart. With no `operate` block, no `/operate/` route exists and each answers `404 no_route`.

## Versions and the capabilities document

The routes are versioned by path, `/operate/v1/...`. An engine serves its current version and at most the one before it, so one caller runs engines of two releases at once. Within a version, fields are only added to an answer.

`GET /operate/capabilities` sits outside every version, so a caller learns what this engine serves before choosing:

```json
{
  "schema": 1,
  "version": "v0.2.0",
  "operate": ["v1"],
  "features": ["operate.health", "operate.revision", "operate.fleet", "operate.integrations",
               "operate.usage", "operate.members", "operate.schedule", "operate.backup",
               "operate.drain", "operate.stop_boxes", "operate.limits", "operate.usage_totals",
               "operate.storage_limit", "operate.notices", "operate.gauges", "operate.hold",
               "operate.export"]
}
```

Switch a behaviour on by its feature, never by `version`. The document's own `schema` only gains fields, so a reader of schema 1 reads every later one.

## What version 1 serves

Every route below needs the grant. What it reads is how the company runs; what it writes runs the deployment or bounds it. It never reads a work item, page, message, transcript, credential, or a person's name, address or login, and never writes the company document, the secret store or the identity directory.

| Route | Answers |
|---|---|
| `GET /operate/v1/health` | `health`, the body `/health` answers ([the health envelope](../reference/api-endpoints.md#the-health-envelope)), and `readiness`, the body `/ready` answers, read together. |
| `GET /operate/v1/revision` | The active revision: `revision_id`, `parent_revision_id`, `created_at`, `activated_at`, and `document_sha256`, the SHA-256 of its document as `GET /config` answers it, which moves exactly when the document does. Never the document, which holds the company's people, accounts and words. `503 no_active_revision` before the first. |
| `GET /operate/v1/fleet` | The answer [`GET /fleet`](../reference/api-endpoints.md#get-fleet) gives an administrator, whole: every live node, its roles, posture, drain and the revision it runs, and which node holds each seat. |
| `GET /operate/v1/integrations` | `integrations`: each integration tool's `key`, `state` (`connected`; `attention`, a person has to act; `not_connected`, not working yet with nobody to act; `not_in_use`) and `label`, the state in words. No ids, addresses or vendor wording. |
| `GET /operate/v1/usage` | Model usage per company day, every seat and person summed: `since`, `until`, and `days`, each `day` with its tokens, cache share, calls and reported cost. The window is `days=N` (1 to 90) or `since` and `until` (two company dates, both inclusive), as the spend questions take it; without one, today. A day with no usage is absent. |
| `GET /operate/v1/usage/totals` | The company's cumulative usage: `source`, `epoch`, `observed_at`, `meters`, each `{"name", "total"}`, and `agents`, each `{"agent_id", "busy_seconds"}` (see [Usage totals](#usage-totals)). |
| `GET /operate/v1/gauges` | What the company holds and does now: `observed_at`, `running_turns`, `agent_seats` and `people` (see [Gauges](#gauges)). |
| `GET /operate/v1/members` | One page of the company's people: `members`, each `id`, `role` (`admin` or `member`), `state` (`invited`, `enrolling`, `active`, `suspended`, `retired`) and `updated_at`, and `next`, the `?after=` of the following page, absent at the end. `?limit=` is 50 by default and at most 200. Service accounts are not members and are left out. |
| `GET /operate/v1/schedule` | `next_fire_at`: the soonest any schedule fires next, absent when none will. |
| `POST /operate/v1/backup` | A backup, as [`POST /backup`](../reference/api-endpoints.md#post-backup) takes one, into a new directory under `operate.backup_dir` named for its UTC start (`20261201T083000.000000000Z`). The caller names no path. With `operate.backup_limit` such directories already there, it is refused `409 backup_limit` and writes nothing: move one away or remove it first. A `backup_dir` that cannot take a backup is `500 backup_failed` with a fixed hint, its path in this node's log alone. Otherwise it answers and refuses as `POST /backup` does, and is recorded in the same audit with the caller's address. |
| `POST /operate/v1/drain` | `202 {"draining": true}` at once, and the node begins the drain SIGTERM begins: it takes no new work, lets running turns finish and hands its seats back, while it keeps serving. One way: only a restart ends it. `/ready` and the health read say how far it has got. Asked again, it answers the same. |
| `GET /operate/v1/limits` | The company's [limits](#limits): `max_people`, `max_agent_seats`, `max_storage_bytes` (each `null` where none is set), `storage_counts_backups`, `notices` (every [notice](#notices) the record holds, ended ones included), `hold` (the company's [hold](#holding-the-company), `null` where none is set), `version` (0 before any is set) and `set_at`; and `storage`, the last count of what the company stores (`bytes`, `backup_bytes`, `counted_at`), absent before the first count or where it cannot be read. |
| `PUT /operate/v1/limits` | Replaces the limits: `{"max_people": n or null, "max_agent_seats": n or null, "max_storage_bytes": n or null, "storage_counts_backups": true or false, "notices": [...], "hold": {"reason": "..."} or null, "version": v}`, at the `version` last read. `max_storage_bytes` and `storage_counts_backups` left out keep what the record holds, so a caller written before them never lifts the storage limit; `notices` left out keeps the notices the record holds, and `[]` or `null` clears them; `hold` left out keeps the hold, and `null` lifts it; `storage` is never written. A write that read an older version is `409 stale_version` naming the one that holds; a `max_people` below 1, a people or seat limit past 1,000,000, a `max_storage_bytes` below 0 or past 2^50 (a pebibyte), a notice no member could be shown, or a hold whose `reason` is not a notice kind, is `400 invalid`. Answers the limits as stored, and is recorded on the runtime audit as `set_limits`, each notice by its `id`. |
| `POST /operate/v1/exports` | `{"mail_to": "<address>"}`: an [export](#exporting-the-company) of the company, its link mailed to the administrator that address names in the company's identity directory (matched as sign-in matches an address: case and a `+tag` ignored), at the address the directory holds for them when the link is mailed; any other, unknown, a member's, a removed person's or one not yet active, is `422 export_recipient_not_admin` and starts nothing. One no longer an active administrator when the archive is ready fails the export as `recipient_not_admin`, and nothing is mailed. `202` with the export as `GET` answers it. `409 export_running` (naming the export) while one builds; `409 exports_unavailable`, saying why, where this node makes none (no `api.external_url` or no [`platform_mail`](platform-mail.md)) or none may start yet. |
| `GET /operate/v1/exports` | `exports`: every export the company keeps, oldest first. |
| `GET /operate/v1/exports/{id}` | One export: `id`, `state` (`building`, `ready`, `failed`, or `expired` once past `expires_at`), `failure` (why one failed), `requested_at`, `ended_at`, `expires_at` and `size_bytes`. Never its link. |
| `POST /operate/v1/stop-boxes` | Ends every running executor box of the seats this node holds: `seats`, the seats stopped, and `failed`, those it could not stop yet (ask again). It pauses no seat, so a seat's next turn may start a box again; after a drain, none does. A seat held by another node is that node's to stop. |

A write is recorded as `operate`, of kind `operator`: a name no login can take, so nothing a person, token or service account did is ever filed under it. A drain, a stop of every box, a limits write and an export each leave an `operator_acted` record on the runtime audit (transport `operate`, the caller's `remote` address, for a stop the `count` of seats, and for an export the `recipient`, the administrator's person id, never the address), and a backup its `backup_requested` record.

## Usage totals

`GET /operate/v1/usage/totals` answers what the company has used since its totals began, every data node, seat and person summed, and each agent's busy seconds, for a caller that copies the figures somewhere and must never see one fall:

```json
{
  "source": "0f8e2c4a-6a52-4f8e-9d1b-3c7a9e5b2d10",
  "epoch": "019a3f5e-7c41-7b2a-9e6d-2f4c8a1b0e93",
  "observed_at": "2026-12-01T08:30:00Z",
  "meters": [{"name": "agent_runs", "total": 1840},
             {"name": "box_cpu_above_default_millicore_seconds", "total": 26400000},
             {"name": "box_memory_above_default_mib_seconds", "total": 51200000},
             {"name": "box_seconds", "total": 96120}, {"name": "busy_seconds", "total": 1730415},
             {"name": "compute_seconds", "total": 512330},
             {"name": "llm_input_tokens", "total": 98213004}, {"name": "llm_output_tokens", "total": 4120577},
             {"name": "tool_calls", "total": 22918}],
  "agents": [{"agent_id": "3f1c9a52-7d0e-5b8a-8f47-2a6d1e9b7c40", "busy_seconds": 1204410},
             {"agent_id": "8a0e4b11-2c3d-5e6f-9a1b-4c7d2e8f0a63", "busy_seconds": 526005}],
  "agents_elided": 0
}
```

| Meter | Counts |
|---|---|
| `agent_runs` | Every agent turn that ended, failed ones included: the turns a seat's day counts. |
| `box_cpu_above_default_millicore_seconds` | The CPU the [kubernetes boxes](../concepts/code-sandbox.md#counting-what-the-boxes-use) used above their default size, in millicore-seconds, from the cluster's resource metrics. |
| `box_memory_above_default_mib_seconds` | The memory the kubernetes boxes held above their default size, in MiB-seconds. |
| `box_seconds` | The time the kubernetes boxes' pods ran, from each pod's own record. |
| `busy_seconds` | The time agent turns were in progress, from each turn's start to its end, less the time its run waited on a person's answer, in whole seconds: the time it held a seat and the time it was parked on its run, its executor running in its box or waiting on another run or its own calls, counted as it passes. The sum of `agents`' figures ([ADR-0207](../../adr/0207-busy-seconds-are-a-turns-wall-time-less-its-wait-on-a-person-counted-per-agent.md)). |
| `compute_seconds` | The time agent turns held a seat, in whole seconds, rounded down, counted as it passes: a running turn's seconds appear at each publish, and once a turn ends its seconds equal its duration. The time a turn waits while its executor runs in its box, or on a person, is not counted (the box's own time is `box_seconds`). |
| `llm_input_tokens` | Every model call's input tokens, seats and people alike. The cached prefix is already part of it. |
| `llm_output_tokens` | Every model call's output tokens. |
| `tool_calls` | Every MCP tool call a turn made, however many tools a seat called that day. |

- **Every meter is always listed**, at 0 before any use, sorted by name. A later engine may add meters; ignore names and members you do not know.
- **`agents`** is each agent's `busy_seconds` since the epoch began, sorted by `agent_id`, the agent's seat's id: derived from the organisation's name and the seat's handle ([ADR-0013](../../adr/0013-a-seats-identity-is-derived.md)), never a display name or a person, and the same across revisions. An agent is listed once it has worked; a seat removed from the company keeps its total, frozen, and a seat given a new handle, or a renamed organisation, starts a new id while the old one keeps its total. Each agent's figure is rounded down on its own, so the agents sum to `busy_seconds` exactly while `agents_elided` is 0.
- **What each agent holds**: `agent_id` is 1 to 36 bytes, a UUID; `busy_seconds` a whole number of at least 0. At most 4,096 agents are listed, which keeps the largest answered totals the coordination store holds for them under 256 KiB, read on every answer; an estate that has counted more lists the 4,096 with the largest totals and says in `agents_elided` how many it left out, whose seconds stay in `busy_seconds`.
- **What each member holds**: `source` is 1 to 253 bytes; `epoch` is 1 to 63 characters, each a letter, a digit, `.`, `_` or `-`; a meter's `name` matches `^[a-z][a-z0-9_]{0,62}$`, unique, at most 32 of them; a `total` is a whole number of at least 0. `observed_at` is the answering node's clock when it answered, never a point the totals are current to.
- **Within one `source` and `epoch` no total ever decreases**, whichever node answers. Each data node's day is [replicated](replication.md#two-compacted-domains-the-embeddings-and-each-data-nodes-day) and kept past the 181-day history the other usage rows keep, so a restart, a drain, a node leaving or the sweep lowers nothing, and each unit is counted once, on the node that kept it. A node publishes its day every 15 seconds. The epoch also keeps the largest totals any node has answered under it, in the coordination store, and every answer is the larger, meter by meter, of what the answering node's copy holds and those, raised first where the copy holds more: a node whose copy is behind answers the largest totals already answered. The box meters are the fleet's one [box meter](../concepts/code-sandbox.md#counting-what-the-boxes-use), read from the coordination store after those, so every node answers the same.
- **`source`** names the company's estate: minted by the first read of the totals and kept from then on, it survives restarts, upgrades and changes of nodes. **`epoch`** changes only when the totals go back: a [restore](backup.md#restoring) mints a new one, since the totals return to the backup's (by hand, purge the epoch as [Restoring by hand](backup.md#restoring-by-hand) says), and so does a node whose copy has applied the usage log, on the same generation, at least as far as the copy that last raised the largest totals yet holds less, which proves they went back, and so does a box meter holding less than those totals; it logs `operate_usage_totals_went_back`. Treat a new epoch as a new series that begins at its first answer.
- **No agent's total ever decreases either**, under the same rules: each data node's day keeps each agent's working time past the 181-day history, and the epoch keeps each agent's largest answered total beside the meters'. A copy that has applied the usage log as far as the one that last raised them yet holds less of an agent begins a new epoch, as for a meter.
- **A total counted too high stays**: the engine never lowers one within an epoch. A day a node publishes above what it keeps ([Replication](replication.md#two-compacted-domains-the-embeddings-and-each-data-nodes-day)) keeps that figure, so whoever copies the totals corrects an over-count on its own side.
- **Busy time lands on the days and publishes it passed in** ([ADR-0202](../../adr/0202-busy-time-is-counted-a-segment-at-a-time-as-it-passes.md)): a turn running across midnight counts on each day, so differences of `compute_seconds` between two reads are the seat time that passed between them, give or take one publish. A turn running on a node without `data` counts when it parks or ends, on the days its seconds fell on. A running segment counts to its measured end until its record is stored, so a turn's days settle at its duration. A node that stops mid-turn keeps the seconds it published, and its day's later busy time fills them before it adds more.
- **Busy seconds land as they pass too** ([ADR-0207](../../adr/0207-busy-seconds-are-a-turns-wall-time-less-its-wait-on-a-person-counted-per-agent.md)): a turn parked on its run counts on the node holding its seat, from its park to that node's last listing of the fleet's runs, at most one listing pass (15 seconds) behind, and the segment that resumes or closes it states the park on its record. A seat that moves to another node counts its parks from the move; what the node it left counted stays. A run that fails without its turn resuming keeps the park counted as it passed.
- **On an estate that ran an earlier engine**, the totals begin with the days each data node publishes once it runs this one. A node [restored under another node id](backup.md#restoring) derives the days its event log holds again under the new id, beside the backup's rows under the old one, so those days count twice ([#2325](https://github.com/crewlet/crewlet/issues/2325)); restore under the node's own id where the totals matter. While data nodes run engines from before and after busy time was counted a segment at a time, a turn whose segments ran on both can count twice: a node of the earlier engine counts the whole turn on the day it ends, and one of this engine counts each segment it keeps. A day published before the upgrade keeps the busy time it was published with, since this engine reads no span off the segments recorded before it.
- A node that cannot read the totals, their series, the largest totals answered under it or the box meter answers `503 unavailable`, never part of the body.

## Gauges

`GET /operate/v1/gauges` answers what the company holds and does now, the whole fleet's whichever node answers, for a caller that reads it beside the [usage totals](#usage-totals) (`operate.gauges` in the capabilities document says this engine serves it):

```json
{"observed_at": "2026-12-01T08:30:00Z", "running_turns": 2, "agent_seats": 9, "people": 4}
```

| Gauge | Counts |
|---|---|
| `running_turns` | The agent turns running now, on every node: a turn from its executor's launch until its run's ending is decided, while the executor works in its box, while it waits on its own calls and while the engine resumes it, but not while it waits on a person's answer or on another run (which counts itself). Read from the executors' run records in the coordination store, so it does not see a turn's first moments before its executor launches (a seat's first-turn onboarding pass), and a run on a node that stopped is counted until its seat's next holder takes it over. |
| `agent_seats` | The agent seats the active revision declares, in `roles:` and in every unit, as [`max_agent_seats`](#limits) counts them; human seats are not agent seats. 0 before the first revision. |
| `people` | Every person in the directory but a retired one: invited, enrolling, active and suspended, the members [`GET /operate/v1/members`](#what-version-1-serves) lists less those who left. Not a service account, which is a credential, and not an open invitation, which is nobody until it is redeemed; so not what `max_people` counts, which keeps a retired person's place and counts open invitations. |

- **Counts only**: no turn, seat or person is named. A later engine may add gauges; ignore members you do not know.
- **`observed_at`** is the answering node's clock when it answered.
- **Every node answers the same** for the turns and the seats, which come from the coordination store and the fleet's active revision. The people come from the answering node's copy of the directory, counted only where that copy holds every change the identity log held when asked.
- A node that cannot read a gauge answers `503 unavailable`, never part of the body: the run records or the active revision unreadable, or a directory copy behind the identity log or absent (a node without the `data` role holds none).

## Limits

Whatever runs the engine can bound what the company adds to itself. The limits are one record the whole company agrees on, written through `PUT /operate/v1/limits` and nowhere else; no person, token or the company document changes them. Each holds where it is written:

- **`max_people`**: the most people the company holds, counting its persons at every stage (a retired person keeps their place, since reinstating them is a stage change nothing counts) and its open invitations together. An invitation or a create past it is refused `409 limit_reached` (`limit: "max_people"`), on the dashboard and every surface that writes the directory; redeeming an invitation adds nobody it did not already count, and removing a person frees their place. Every add is a record on the directory's one subject, so adds racing for the last place are decided one after the other and the limit holds exactly.
- **`max_agent_seats`**: the most agent seats the company document declares. Any write that adds agent seats past it is refused `400` with one problem at `roles`: a save, a check, a revert to an older revision and a reload alike. A company already past a lowered limit still saves every other change, and removes seats, but adds none. Over an active revision this node cannot read, a write is held to the limit itself, since its seats cannot be counted.
- **`max_storage_bytes`**: the most bytes the company's files take in the object store, counted from the rows that name them (each node's newest backup too, with `storage_counts_backups`). A put past it is refused the way a full store is refused, on every surface that stores a file, and nothing is stored. A company already past a lowered limit keeps every file and adds none until files are deleted or the limit is raised, and Gitlet's maintenance still runs, so deleted code frees its bytes. The count is taken every minute, so the limit can be passed by what other nodes store between two counts; [The company's storage limit](../concepts/object-store.md#the-companys-storage-limit) has the rest.

A limit this node cannot read refuses the write rather than lets it past. Lowering a limit removes nobody and no seat, and an invitation already open stays redeemable: withdraw open invitations to enforce a lowered people limit.

### Notices

The limits record also carries what whatever runs the engine tells the company's members: a maintenance window, a limit reached, a billing problem. Each notice is one member of `notices` (`operate.notices` in the capabilities document says this engine takes them):

```json
{"id": "maint-2026-12-09", "kind": "maintenance", "severity": "warning",
 "title": "Maintenance on Wednesday", "body": "Expect a pause of a few minutes from 22:00 UTC.",
 "ends_at": "2026-12-09T23:00:00Z"}
```

- **`id`**: 1 to 64 of `a-z`, `0-9`, `_` and `-`, once per record.
- **`kind`**: `maintenance`, `limit`, `billing` or `general`. **`severity`**: `info`, `warning` or `critical`, which sets how strongly it is drawn.
- **`title`**: one line, at most 200 bytes as stored; **`body`**: optional, at most 1,000. A byte JSON escapes (`<`, `>`, `&`, a control byte) takes six.
- **`ends_at`**: optional; from that instant the notice is no longer shown. It stays on the record until a write removes it.
- At most 6 notices at once.

Every member sees each open notice as a banner across the dashboard, the most severe first, and reads them at [`GET /operator-notices`](../reference/api-endpoints.md). Nobody in the company can dismiss or answer one: it ends when its `ends_at` passes or a write removes it. These are not the [advisor's notices](../reference/api-endpoints.md), which the engine raises for administrators off a condition it detects ([ADR-0198](../../adr/0198-a-deployments-notice-to-the-members-is-written-on-the-limits-record.md)).

### Holding the company

The limits record also carries the company's **hold**: whatever runs the engine stops new work across the company, and lets the work already running finish (a declined card, a spending limit reached, maintenance). `operate.hold` in the capabilities document says this engine takes it.

```json
{"hold": {"reason": "billing"}, "version": 7}
```

- **`reason`**: `maintenance`, `limit`, `billing` or `general`, the notice kinds. The engine names it in its refusals; what the members read is a [notice](#notices) written beside the hold, in the same write.
- **`since`**: when the company was first held, answered by `GET` and kept by every write that keeps the hold, whatever its reason becomes. A write never names it.

While the company is held, every node:

- **starts no new turn on any seat.** A seat's mail waits on its inbox, in order, and is delivered once the hold is lifted, as a [paused seat's](../concepts/agent-runtime.md#pausing-a-seat) is. A turn already running finishes, with its executor's box, and an executor that finishes in its box is collected and reviewed as usual. So does a run parked on `wait_for_run` or on its own calls: the engine's answer carries it on, as behind a person's pause, since it is running work.
- **resumes no turn waiting on a person's answer.** The answer is recorded and the turn resumes once the hold is lifted.
- **sends no scheduled run.** A fire that comes due is recorded `skipped_held`, so the lift does not replay a run for every day held, and it never counts as a paused seat's skip. A person asking to run a schedule now is answered `held` for every seat it wakes.
- **answers no new Dashboard Assistant question,** nor the command palette's answer from the company's knowledge: a person is refused `409 company_held`, naming the hold's `reason`, before any model call. A decision on an assistant turn parked on an approval is recorded, and the turn resumes once the hold is lifted, on the node that took the decision, if that comes before its proposals expire (15 minutes after each was made); past that, or if that node stops, it ends expired. Every node keeps such a turn open for 30 seconds after it sees the lift, so a node that hears the lift first does not end a turn the deciding node is about to resume. Over `/operator/act`, the palette's answer and a schedule run now refused on the hold answer `409 company_held`, never `conflict`.

Lifting the hold (`"hold": null`) resumes admission on every node at once. A node that has not yet read the record waits on it, as it waits to read which seats are paused, and never runs past it: an assistant question asked meanwhile is answered `503 unavailable` with a `Retry-After`. [ADR-0205](../../adr/0205-the-company-hold-is-written-on-the-limits-record-and-every-node-starts-no-new-turn.md) holds the decision.

Where the limits do not reach:

- **A node of an earlier build** enforces none of them; in a fleet mid-upgrade, only nodes running this build refuse.
- **Writes outside the API**: an offline `crewlet config import` and the company a node boots with are not held to the seat limit.
- **A restore** brings back the limits the backup held: set them again after restoring.

## Exporting the company

An export is one zip archive of the company, for the person who asked to take its data out. Whatever runs the engine starts one with `POST /operate/v1/exports`, naming that person's address, which must be an active administrator's: the archive holds the company's work, which the operate grant never reads, so its link goes only to a person who may. Once the archive is built, the engine mails its link through the [platform mail hook](platform-mail.md#templates) (`export_ready`). The link opens the archive and nothing else, and no operate answer carries it.

| Path | Holds |
|---|---|
| `manifest.json` | Written last: `format` (1), `company`, `created_at`, `engine_version`, each section's `path`, `files` and `bytes`, and `left_out`, what the archive never holds and why. |
| `company/company.yaml` | The company document as `crewlet config export -redact` writes it: every credential masked. |
| `agents/<handle>/agent.yaml`, `instructions.md` | Each agent seat's block of the document, masked, and what reaches its prompt (goal, backstory, responsibilities, guidelines). |
| `pages/<container>/<id>.md` | Every live page, its title as the heading. |
| `files/<project>/<path>` | Every project's files, each checked against its recorded SHA-256 as it is copied. |
| `work/<project>/<key>/item.json`, `comments.jsonl`, `history.jsonl`, `flow.jsonl` | Every live work item with its links, and all of its comments, changes and flow records, each newest first. An item whose key another claimed first is under its id. |
| `chat/<room>/room.json`, `messages.jsonl` | Each room every seat may read (public and unit rooms) and its messages, oldest first. A room or message a newer build of the engine wrote is left out and counted in `left_out`. |
| `history/<handle>/turns.jsonl` | Each agent seat's turns, every phase's record whole (prompts, responses, tool calls), newest first, as far back as the event logs keep them (30 days). Read by each seat's handle today: a removed seat's turns, and a seat's under an earlier handle, are not exported. A node that did not answer is named in `left_out`. |
| `artifacts/<id>/artifact.json`, `files/<path>`, `assets/<asset id>`, `data/<collection>.csv` | Every live artifact's head version and its files, its assets (`artifact.json` names each), and each datastore collection but a private one, as its CSV export writes it. |

**Never in an archive:** the secret store and every credential, the keyring, people's passwords, factors and sessions, private rooms and direct conversations, each person's Ask Crewlet conversations, an artifact's private datastore collections, the harnesses' session transcripts, and git repositories (clone them, or use `crewlet gitlet export`). An agent's turns hold what it read and wrote, in the private rooms, groups and direct conversations it took part in too, as an administrator already reads them in its turns.

- **One at a time, three kept.** A start while one builds is `409 export_running`. Past three, the oldest that ended expires at once: its link stops working, a download already under way finishes, and it is forgotten as any expired export is.
- **Built on a data node, served by any.** The archive is cut into parts of at most 1 GiB in the [object store](../concepts/object-store.md#named-by-a-jobs-record), at most 64. A node that stops mid-build hands it back, and one that dies loses its claim within two minutes; another node with `workers` then builds it again from the start, three builds that died at most, then the export fails as `node_lost`. A build not ended twelve hours after the ask fails as `timed_out`. A failed export keeps none of its parts: the object collector frees what it stored at its next pass.
- **Room.** An export never counts against the [storage limit](#limits). On the `nats` object store, an archive whose bytes would take the bucket past four fifths of its reservation fails as `no_room`, counted as it is stored; past 64 GiB it fails as `too_large`.
- **A week.** A link works for seven days after its archive is ready; then it answers `410` and the export is forgotten: at once where nobody began downloading it, else once the last download begun can have read every part at the slowest pace the engine accepts (a minute a part and a minute a mebibyte, and two hours for nodes' clocks apart), so a download under way always finishes and no archive is kept for one nobody began. A [move to a bucket](../concepts/object-store.md#moving-the-files-to-a-bucket) leaves the parts behind: the link then fails the export as `lost`.
- **During a rolling upgrade** no export starts (`409 exports_unavailable`) until the object collector's last pass ran on a build that keeps an export's parts (it runs hourly); an older build's collector would delete them a day after they were stored. Only that last pass is judged: an upgrade rolled back so the collector runs on an older build again can still delete a ready archive's parts, and its link then fails the export as `lost`.

The link is `<api.external_url>/dashboard#/export/<id>.<secret>`. Its screen reads the export with the secret in a header and downloads the archive as a form post, so no URL ever holds the secret; [`/export/{id}`](../concepts/architecture.md) serves both.

## Refusals

Every refusal is the [one envelope](../reference/api-endpoints.md#every-refusal-is-one-envelope).

- **`404 no_route`** for a caller outside `allowed_sources`, whatever it presents, logged as `operate_refused_source`.
- **`401 invalid_token`** for anything but the grant: no credential, a wrong one, an `api.auth.tokens` token, a person's or a service account's access token, or a signed-in session. A credential refused here counts as a failed attempt on the audit trail's per-source failure row, as one the guard refuses does; a request that presented nothing does not. Which operate routes exist is the grant's to learn, so an unknown one is the same `401` without it, and `404 no_route` with it.
- **The grant opens nothing else.** Presented on any other route it is a bearer the engine does not know: `401`.
- **No answer is stored.** Every response under `/operate/` carries `Cache-Control: no-store`, refusals included.
- **During a drain** the operate routes are all served, writes included: a backup after the drain is the copy to roll back to, and the stop of every box ends what the drain does not wait for (see [During a drain](../reference/api-endpoints.md#during-a-drain)).
- **Never on the public listener.** `/operate/` is served on `api.port` only; keep that port off the internet, reachable by whatever runs the engine.
