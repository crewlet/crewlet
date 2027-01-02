# Backups & Restore

What durable state a Crewlet deployment holds, where it lives, how to back all of it up so a restore works, and which losses are survivable without one.

**Every data node backs itself up**, with nothing to set up: a verified copy every 6 hours, beside its database, the newest read back once a day as a restore would ([the schedule](#every-data-node-backs-itself-up)). Name a bucket and the node copies each one [there as well](#off-the-node-to-a-bucket); without one, getting a copy off that disk is left to you.

**`crewlet backup` takes one when you ask**, of a running node, without stopping it. It goes through the engine because the store's files are locked to that process and the embedded broker takes no other client. With no `-dir` the copy joins the node's scheduled ones and goes as newer ones come; name a directory for one that is yours to keep. The cold runbook further down remains the fallback.

```bash
crewlet backup -dir /var/backups/crewlet/2026-08-30T18-00
```

```
Backup written to /var/backups/crewlet/2026-08-30T18-00 on node-0 in 1.412s

WHAT                          FILE                                       SIZE       CONTENTS
store (node)                  store.db                                   252.0 KiB  20 migrations
store (replicated)            store-replicated.db                        1.2 MiB    3 migrations
stream CREWLET_AGENT          streams/CREWLET_AGENT.snapshot             1.1 KiB    5 messages
bucket crewlet_token_windows  streams/KV_crewlet_token_windows.snapshot  512 B      3 messages
…
```

**It needs `admin`.** The command authenticates with `CREWLET_API_TOKEN` like every command that talks to a running node, and `POST /backup` refuses a credential without it with `403` naming it: copying the node's whole durable state (every credential and the company's history) to a directory the caller names operates the deployment.

The path is on the **engine's host**, not yours; nothing is downloaded. Any node that serves the API produces one: every node with `ingress`, so a data node (it holds both store files and, on the embedded topology, its own broker). A node that dialled an **external** NATS cluster says so: its copy carries the store estates alone, and the stream half is backed up at the cluster (`nats account backup`) from the same moment.

## What state exists, and where

Durable state lives in six places:

| Estate | Where | What it holds |
|---|---|---|
| **The node's own store file** | `store.path`, with its `-wal` sidecar | Held here **only**: the audit event log (30 days), scheduled-run history, the company-config revision history, the [secret store's](../concepts/secret-store.md) bootstrap rows, and this node's record of any snapshot it has adopted |
| **The replicated estate** | `store.replicated_path`, with its `-wal` sidecar | Everything a state log's applier derives from the fleet's records (Worklet, Doclet's pages, the [identity directory](../concepts/identity-and-access.md), the company's [git repositories](../concepts/gitlet.md), every data node's [daily usage](replication.md#the-compacted-domain-each-data-nodes-day), the artifacts and their datastores, Ask Crewlet's conversations, the engine's own chat, how each of the agents' [emails](../concepts/email.md) stands and the rows naming each seat's executor sessions), plus the checkpoint of how far this node has applied. Derivable by replay **only while the log still holds the records**: past the trim floor, a node with no copy of this file adopts a peer's snapshot |
| **The object store** | `store.objects`: the `OBJ_crewlet_files` stream on the broker's members (`nats`, the default), or an S3-compatible bucket (`s3`) | The bytes of the company's [files](../concepts/object-store.md), one object per upload, of each seat's sealed executor sessions, one per capture, and what each of the agents' emails says, sealed, one per email. **One store the whole fleet shares**, not any node's directory. The rows naming the files are in the replicated estate |
| **The stream estate** | `stream.store_dir` per embedded member, or the external NATS cluster | Agent mailboxes (unacked in-flight work), the shared event and config streams, one ordered **log per state-log domain** (the record of truth the replicated estate is derived from), and every [coordination](../concepts/coordination.md) KV bucket: seat, presence and duty leases and fencing epochs, the activation pointer and the current company document it names, the completion ledger, delivery dedupe, budget counters, scheduled-fire claims, the executors' records, each human seat's chat read state and Home board, the sealed credentials |
| **Tier A, on disk** | `crewlet.yaml` and the environment it reads | The keyring (`CREWLET_SECRET_KEY_*`), the sole root of trust for everything sealed, plus API tokens and any NATS credential/TLS files |
| **LLM harness homes** | Each `providers.llm` entry's state directory on the engine host (`state_dir`, or one per key under `CREWLET_LLM_HARNESS_HOME`), each harness's files under `<state_dir>/<harness>` | The harnesses' logins and per-seat homes (a login is portable via `crewlet llm export`) |

Classify before you size the job:

- **Rebuildable, safe to lose:** every TTL'd coordination bucket. The rate valve, delivery dedupe and node status regenerate; the [rebase records](../concepts/coordination.md#what-the-fleet-shares) re-form at the next attempt (a turn whose work began more than twenty-nine days ago, retried after the loss, writes again what its earlier attempt wrote); the leases and epochs too, *provided the whole fleet cold-starts together*.
- **Kept by the store, as many copies as it keeps:** the object store's objects. On `nats` they are a stream at `stream.replicas` copies, surviving what the logs survive, and the broker catches up a failed member; on `s3` they have the bucket provider's durability. The collector's daily audit raises `objects_missing` for an object lost or changed anyway, naming the file. On `nats` another member may still hold it, and it reads again once a whole member leads the stream (`nats stream cluster step-down OBJ_crewlet_files` moves the lead; see [Unfinished uploads](../concepts/object-store.md#unfinished-uploads)). Otherwise it is gone, and only a backup covers that case.
- **Derived, and rebuildable *only within the replay window*:** everything in the replicated estate. A node that loses that file replays the domain logs from the beginning to exactly the same rows, if the logs still hold them. Past the trim floor it fetches a peer's verified snapshot automatically at boot. That needs a **peer**: a single-node company that loses this file with trimmed logs has lost the trimmed history, which `retention.backup_max_age` exists to prevent.
- **Authoritative, with no other copy:** the event log's history, the config revision history, the sealed credential bucket, the budget counters, and each executor's record (the only record of a run's parked turn, its answer and its stop; a box whose record is gone is reclaimed by its host).

## What `crewlet backup` produces

**The manifest names every state-log domain the build registers**, each at the position its copy holds. A domain whose log nobody has written has no checkpoint in the copy and is named at position zero: a restore replays its log from the first record. The backup is refused rather than written when it cannot place a domain: the copy holds a checkpoint on a log this build does not register, or a log no longer holds the record after the copy's position (the assertion below, answered `log_gap`). So every finished backup covers every registered domain, and its `backup_age` alarm clears with it.

One directory, and the **manifest is the claim**: a directory holding `manifest.json` is a complete backup; one without it is the debris of an unfinished run. That is why the manifest is written last.

```
2026-08-30T18-00/
├── manifest.json                          what was captured, from which node
├── store.db                               the node estate, self-contained
├── store-replicated.db                    the replicated estate, self-contained
├── objects/                               s3 only: every object a live row of that
│   ├── SHA256SUMS                           copy names, and every object a record a
│   └── files/                               restore replays from it names: one file
│       └── 0199a3c2-…                       per object, under its key: the bucket's
│                                            layout under its prefix; SHA256SUMS
│                                            lists each object's digest
└── streams/
    ├── CREWLET_AGENT.snapshot             a mailbox stream
    ├── KV_crewlet_secrets.snapshot        a coordination bucket
    ├── OBJ_crewlet_files.snapshot         nats only: the company's file objects
    └── …                                  one per stream and bucket found
```

- **Each store copy is taken with `VACUUM INTO` and then verified** (reopened, integrity-checked, schema compared against its source, sha256 recorded in the manifest) before it is renamed into place. A copy that will not open fails the backup; the digest tells a copy truncated in transit from one bad when made. Each is self-contained: no `-wal` travels with it.
- **Each store copy is one moment**: every write committed when it began is in it, nothing after is (the engine holds a read transaction open across the copy, since `VACUUM INTO` holds none). While it runs the write-ahead log is not checkpointed past that moment, so the live `-wal` grows by the node's write rate times the copy's run (file size over about 104 MB/s: about seven minutes for the year-five estate of ≈ 44 GB below), and the first checkpoint after the copy folds it back. A node writing 1 MB/s holds back about 420 MB; one writing 2.5 MB/s a gibibyte, where [`wal_large`](../reference/alarms.md) fires. `volume_low` counts the same log in the room it wants beside a second copy. The first copy after the node starts has nothing measured, and a burst past the last copy's rate is not foreseen: `wal_large` and `volume_low` name either while it happens.
- **A backup never fills the disk its node runs on.** Before it copies anything it weighs what it needs, and one that cannot fit is refused (`507 backup_no_room`) with nothing written and no directory left:
  - **The disk it goes to** needs room for each database at its file's size, each object it cannot link from the last backup (`s3`), and each stream at the rate its snapshot in the last backup shrank by. The broker compresses what it sends by a rate only a snapshot shows, so a stream no backup on this host has measured is not counted.
  - **Where that is also a disk the node writes to** (a database's, or its own broker's `stream.store_dir`), it needs room for the write-ahead log the copies hold back too, and **1 GiB stays free**: a node whose disk fills stops committing. What the check could not count is watched as it is written, and a backup that comes to that gibibyte stops.
  - **A database on another disk** needs room there for what the last copy of it held back, scaled to the file as it stands.
  - **A backup that runs out of room part-way removes what it wrote**, whichever disk was full, since that is the room somebody now has to find. It answers the same `507`.
- **`VACUUM INTO` needs a writable temporary directory**: a new directory under `TURSO_TMPDIR`, `SQLITE_TMPDIR` or `TMPDIR` (the first one set, else `/tmp`), and another under `TMPDIR` for sorting a large index. Both are removed when the copy ends; a process killed mid-copy leaves only those. A backup and the [snapshot](retention.md#snapshots) every data node takes for its peers are the only things the store writes there (every other connection keeps temporary storage in memory; see [Deployment](deployment.md#the-store)). A node whose temporary directory is missing or read-only fails every backup and snapshot, and the error names the variable and the directory.
- **A node is two databases, and a backup carries both.** The node estate holds the audit log, config revisions and the secret bootstrap; the replicated estate holds everything a state log's applier writes. They are separate because a snapshot for a joining node copies the second alone and must not carry the donor's audit log or bootstrap half of its secret store. Restoring one without the other gives halves from different moments. Every node with the `data` role **holds** the replicated estate from start, whatever the company runs, and the backup copies what the node holds. An estate it holds that is closed at that instant (an adoption replacing its file, or a failed reopen) **refuses the backup, naming it**; retry once the node reports the estate serving. A node without `data` holds none and is never asked: the route is `ingress`'s, which requires `data`.
- **The objects come from the object store, not this node's disk.** The rows naming them are the declared live references: a Worklet project's files (`tracker_files`), an artifact's objects, assets and brand files (`artifact_objects`, `artifact_assets`, `artifact_brand_files`), the packages of the [modules](../getting-started/configuration.md#modules) the company installed (`module_packages`), the files attached to an Ask Crewlet conversation (`assistant_files`), the pack bundles the company's [git repositories'](../concepts/gitlet.md) pushes stored (`code_packs`), the logs of their checks (`code_check_logs`) and what the agents' emails say (`email_messages`). A repository's other rows (refs, settings) are in the replicated store copy, and its packs ride the backup as these objects.
  - On `nats` they are already a stream, `OBJ_crewlet_files`, and the stream snapshot carries them; no object is copied on its own, and the manifest's `objects.stream` names the stream. After the snapshot, the backup asks the stream's leader about every object a live row of the replicated copy names, **thirty-two at a time** (the collector's audit asks at the same depth), and `objects.objects` and `objects.bytes` count the ones it holds. A key is never reused, so an object the store holds after the snapshot finished is one the snapshot holds too. If the files began to [move to another store](../concepts/object-store.md#moving-the-files-to-a-bucket) before it finished, it may lack one uploaded since, and the backup is refused (`503 objects_moved`): the next one copies each file by itself.
  - On `s3` the backup reads every object a **live** row of the replicated copy names (read from the copy itself, for the position's reason below) from the bucket, **thirty-two at a time**. A first copy is bound by each request's wait for its first byte (S3 answers in about 100 to 200 ms), not the link: thirty-two out keep a 1 Gbit/s link busy (sixteen left it a third idle; the large model's first copy, about 2.1 million objects and 1.15 TB, took about three hours against five), and stay under a twentieth of what S3 serves one prefix, so the company's own downloads keep the rest. Each is streamed to disk and checked against its row's size and SHA-256 as written, and lands under `objects/files/<key>`, first under a temporary name, renamed once it checks out.
  - Either way the copy's rows are read **a page at a time**, in key order across every table, while the previous page's objects are fetched: the backup never holds the company's whole inventory. An object only a [retired, derived or expendable](../concepts/object-store.md#live-retired-derived-and-expendable-references) row names is neither copied nor asked after: a restore brings the row back without it, and nothing is owed it (a retired object was let go; the engine rebuilds a derived one; a sealed box's next turn starts in a new box).
- **The files written while the backup ran come too.** A restore brings the store copy back and replays each log from the copy's position to the last record its snapshot captured (a copy of the stream as it stood when asked for, however much is appended during transfer), so a file uploaded after the copy was taken is in the restored company. Once the streams are snapshotted, the backup reads each log that writes a table of files from the copy's position to that last record, plus the records the copy's applier held back, and carries every object those records name: on `s3` copied like the rest, thirty-two at a time; on `nats` asked after like the rest, since `OBJ_crewlet_files` is snapshotted **after every log**. `objects.replayed` counts the ones only those records name. Refusals:
  - A record this build cannot read that may write a file (a newer build's during a rolling upgrade: a file record, a kind this build has never heard of, or one whose writer said it may touch a whole project) **refuses the backup** (`409 record_unreadable`): take it from a node running the newer build. A newer record whose writer said it touches no file (a task's, say) refuses nothing.
  - A record missing from the log between the copy and the snapshot: `503 log_gap`, take it again.
  - A usage log that starts past the copy while the trim's row on it is [missing or damaged](retention.md#an-unreadable-trim-floor): `503 log_gap_unknown`. A trim may have removed what stood there, or newer records replaced it. Take it again; if that is refused too, once the trim has written the row anew, which it does as its node starts and every 15 minutes.
  - A copy whose position is on an earlier instance of a since-recreated log: `409 log_recreated`, take it once this node has re-keyed to the live log.
  - Every record is read as the appliers read it, its signature checked under [the fleet's own keys](../concepts/secret-store.md#the-files-keys-and-the-fleets-own) first ([ADR-0031](../../adr/0031-every-state-log-record-is-signed.md)). One signed under a key this node can't open refuses the backup (`409 record_unverified`): back up from another node, or give this one the key that its warning `fleet_key_shut` names. One whose signature does not verify refuses it as bytes no node signed (`500 backup_failed`, the reason in this node's log).
- **The fleet's own keys come last of all.** Everything the streams hold is sealed and signed under [them](../concepts/secret-store.md#the-files-keys-and-the-fleets-own), and one that came into use while the backup ran is in it too.
- **A backup takes what its previous one holds** (`s3`). A key is minted for one upload and never names other bytes, so an object this node's previous backup holds is the same object. When that backup's directory is still on this host (the `dir` this node last announced), each object in it is **linked** into the new backup (copied where the filesystem refuses a link, another mount among them) and read back against its row's size and SHA-256 before it counts, so a copy that rotted earlier is fetched again. Only what is new is read from the bucket. Each is a complete file of the new backup, never a reference into the old: shipping or deleting either directory leaves the other whole. The manifest's `objects.reused` and `objects.reused_from` say how many and from where.
- **An object the store has lost is recorded, an object it could not answer for fails the backup.**
  - An object the store *answered* it does not hold, or holds at another size or digest than its file records, is one the backup cannot carry. It carries everything else, lists it in the manifest's `objects.lost` as `{"object", "named_by"}` (the key and what names it, its row's owner joined by `/`: `PROJECT/path` for a project's file, `<seat>/<turn>` for a seat's executor session, which no one replaces: its conversation's next turn starts fresh), logs `backup_objects_lost`, and announces like any other. Refusing would refuse every later backup too, and with them the trim of every log in the fleet, over one lost file. The `objects_missing` alarm sends somebody to bring the file back. Only what a restore names is lost: a file the copy names that a later record replaced or removed, whose old object the collector has since deleted, is owed by nothing the restore brings back, so it is not listed (`backup_objects_removed_since_copy` counts them).
  - An object the store did not *answer* about is **asked again** up to four times, a second, two and four apart, within the time one read is given, since a reset or stall in one of millions of reads is no reason to refuse hours of copying (`backup_objects_retried` counts those that needed it). On `s3` each read already retries a refused request until it cannot begin within a minute, so a bucket that fails one object every time spends about two minutes on a small file on two such reads rather than four.
  - One the store still does not answer for may be intact there, so it **fails the backup** (`POST /backup` answers 503 `objects_unreachable`), naming it: take it again once the store answers. The **first** such object stops the backup with nothing left in flight, so a store that has stopped answering is not sent the rest of the company's files.
  - The manifest's `objects` records `dir` or `stream`, `objects`, `bytes`, `replayed`, `reused`, `reused_from` and `lost`; a backup owing no file has none.
- **One backup at a time per node.** A backup asked for while another runs on the node is refused (`POST /backup` answers `409 backup_running`) and writes nothing, its directory included: the trim hold is keyed on the node, so two at once would share one pin and the first to finish would release the pin the other's replay needs. Schedule them so one finishes before the next starts.
- **Every stream snapshot's SHA-256 is recorded** as the broker sends it, and on `s3` every object's in `objects/SHA256SUMS` as it lands, with that file's own digest in the manifest, so a restore checks every byte it reads against what was written.
- **Streams are enumerated, not listed.** A namespace stream is created on first publish and a coordination bucket's name depends on a configurable prefix, so what is captured is what is there.
- **A stream is copied with its consumers, and one that ends mid-copy costs a retake, not the backup.** The broker copies a stream's consumers (every seat's delivery position) before its messages and abandons the snapshot when one has ended by the time it reads it. A working engine ends consumers constantly (every listing of a coordination bucket is one). When the broker names a consumer it no longer holds, that stream is snapshotted again (`backup_stream_retaken`), five attempts in all; losing all five means something churns that stream's consumers far faster than the engine does, and the backup fails naming the consumer. Every other abandoned snapshot fails the backup at once.
- **Every estate or none.** A failure anywhere leaves the directory without a manifest, and a directory the backup made and wrote nothing into is removed. A backup missing an estate is unrestorable: the store alone loses every lease, ledger and credential; the streams alone lose this node's audit log, scheduled-run history and config revision history.

It is a copy of a **moment**, not an instant: the engine keeps working, and the pieces are separated by the copy's duration. The store is copied **first**, and that order is mandatory.

The store carries a **position**: the replicated rows are derived from an ordered log by an applier that commits its checkpoint in the same transaction as the rows, so a store copy claims what has been applied.

- **Store first** leaves a store at position *P* beside a log that has moved past it. A restore replays the difference: a bounded gap of a few minutes of work applied twice, which is free because the applier's guard is monotone in the position. The replay starts from the restored rows, not the broker's record of what the node read: the node's reader of each log was copied with the streams, *after* the store, and may have acknowledged past *P*. The node rebuilds such a reader at *P* when it boots and logs `jetstream_domain_consumer_rebuilt` (see [Replication](replication.md#a-node-resumes-from-its-rows-never-from-its-reader)).
- **Store last** would leave a store at position *P* beside a log whose newest record is *below* it. Every later record lands at a sequence the store has marked applied, and the version-guarded write drops it **silently**: a permanent hole nothing reports.

**The gap is only replayable while the log still has the records**, and the fleet's trim deletes a record once every counted node has committed past it. A backup is not a counted node, so two things close that window:

- **A trim hold** is taken before the first byte is copied, at the position this node's appliers stand at, and released when the manifest is written. It is *heartbeated*: a pin that outlived its owner would stop the trim for ever, so the fleet's trim reads past a hold it has watched go a minute unrenewed. A node that cannot write the hold refuses the backup.
- **An assertion**: the log's first surviving sequence must be at or below the copy's position plus one, checked per domain after the stream snapshots, from bounds those snapshots captured. It makes "restorable" a *checkable inequality*. A backup that cannot assert it writes **no manifest**.

The manifest records the position **read from the copy itself**, not the live database: the checkpoint commits with the rows, so the position inside a file is the only one describing that file, and the applier ran throughout the copy. The hold and the assertion cover every registered domain, a domain at position zero included.

It also keeps **where every node stood before the first copy** (`positions`), the nodes' rows in the positions register. The register is copied after the logs, so on a fleet that writes, its rows name records that the copied logs don't hold. Restored as they are, they would say that each node had read more than there is: a node would refuse its writes as if its log had lost records, and a [re-anchor](retention.md#re-anchoring-a-recreated-or-restored-log) would ask about a database that nobody replaced. So a restore puts the manifest's rows back, and a question that was open when the backup began is still open after it. A backup fails if the register doesn't answer. A row that can't be read fails nothing: the manifest names its node (`positions_unread`), the command says so, and a restore leaves the row to its node, which writes it again when it starts, unless it leaves that node out.

It names every node id that a log had [evicted](retention.md#eviction) as the backup began or ended (`evicted`), under which nothing is restored.

What else the coordination store says of a log needs nothing in the manifest. A wake feed's mark, a node's backup point and a person's read cursor each say "everything up to here", so a restore brings the ones that name a place past a restored log's end back to that end. Otherwise they would count the records written after the restore: the trim would delete them as backed up, and nobody would see them as unread.

**Every backup somebody asks for is audited.** Once the copy begins, the node writes a `backup_requested` event to its own event store: who asked (the token's name and the person it is bound to), which node, which directory, and whether it finished, a failed run included since it can leave files behind. A directory refused before the copy began (relative, longer than 1,024 bytes, which the fleet's backup register names and holds to a small record, not empty, or one the host cannot create or write because of the path itself) wrote nothing, answers `400`, and is not recorded. Everything else is recorded as a failed backup: one a disk had no room for (`507`), before it began or part-way, a disk that fails while the directory is prepared (`500`), and a refusal once part of the copy is in the directory. Filter the event log on `source=operator` to see it beside every other change a person made through the engine; see [the runtime audit](../reference/api-endpoints.md#the-runtime-audit-sourceoperator).

### From the dashboard

**Settings › Backups & retention** takes one too: **Take a backup** asks the node serving the page (`POST /backup`), and the copy stays on **that node's host** (nothing is downloaded). Leave the directory blank to put it with the node's scheduled backups, or name one; a node with no schedule needs one named, and is offered a fresh directory beside its last copy. The copy can take minutes on a large store; closing the dialog does not stop it, and the outcome arrives as a notice either way.

The same screen shows what the fleet has backed up ([`GET /backups`](../reference/api-endpoints.md#get-backups)):

- **Backup schedule**: for each data node, when it next takes one, when one last passed its test restore, which is the newest in its bucket, how often, how many it keeps, their size and where. A node that owes one it could not take, whose newest failed its test, or whose bucket takes none says why, and what to do about it.
- **Newest per node and log**: each node's newest copy and the operator's newest acknowledgement of each log (directory, size, reach, whether the trim counts it, with every point some log's trim reads marked **newest**).
- **Backup history**: every backup over the event log's 30 days, a schedule's or a person's, and every test restore, each with the host that holds it.

The register keeps only each node's newest point and each log's newest acknowledgement, so the history is where a failed night shows. A node you [evict](retention.md#eviction) loses its point once the eviction has taken effect on every log, so no log is trimmed against it and the screen stops listing it. The directory itself is untouched: keep or delete it.

### One node, or every node?

`crewlet backup` runs against **one** node and copies what that node can reach, which is not what it owns.

The **stream estate is the fleet's**, so any node's copy of it is the whole company's: the mailboxes, leases and epochs, activation pointer and the company document it names, completion ledger, budget counters and sealed credentials. On a clustered embedded stream one member's snapshot carries what its peers hold.

A node is **two** database files, and they answer differently.

The **replicated estate** (listed in the table above, plus the org chart's units and seats) is derived from ordered logs by an applier that runs identically on every data node, so any healthy data node's copy is the company's.

The **node estate** is that node's alone: its audit event log (on a data node, also the events it keeps in [custody](deployment.md#custody-the-rows-of-a-node-without-data) for nodes without `data`), its scheduled-run history, its share of the config revision history. No peer's backup contains them. A node without `data` keeps none: its node estate is scratch, deleted at every boot, and each of its events is in the data node keeping it.

So:

- **For the company's state, one data node is enough.** A restore needs the stream estate and the replicated estate, and a single data node's backup captures both. Every backup is a data node's: `crewlet backup` asks a node's API, only a node with `ingress` serves one, and `ingress` requires `data`.
- **For the complete audit trail, take one per data node**, as each node's own schedule does, and keep them together. The event log is per-node history with no second copy, so a fleet-wide trail is the union of every data node's. A node without `data` has its events kept in exactly one data node's ([custody](deployment.md#custody-the-rows-of-a-node-without-data)), so that node's backup is where they are. A data node without `ingress` serves no API for `crewlet backup`, so its trail is backed up by its own schedule alone.

There is no fleet-wide barrier, deliberately: each node's copy is its own moment, and the stream estate, the one that must be internally consistent, is captured as one set within a single run.

### Every data node backs itself up

A node with `data` takes a backup whenever its newest is older than `backup.interval`, into `<backup.dir>/<node id>/<its start, in UTC>`. The first begins 10 to 30 minutes after the node starts, spread by node id so a fleet started together does not copy together. `backup:` in the node's Tier A sets it, and every field may be left out:

| Field | Unset | Sets |
|---|---|---|
| `enabled` | on, on a node with `data` | `false` leaves the backups to a person, whom [`retention.backup_owner`](retention.md#retentionbackup_owner) then names |
| `dir` | `backups/` beside `store.path` | where they go. Nodes may share one: each writes under its own id |
| `interval` | 6h, or half of `backup_max_age` where that is shorter | how old the newest may be before another is taken |
| `keep_last` | 2 | how many of the newest are kept, whatever their age |
| `keep_daily` | 3 | of how many days (UTC) the last one is kept too, counting only days that have one |

**It does not take the room the node needs.** On a disk the node writes to itself, a scheduled backup leaves a gibibyte, and beside it the larger of what [`volume_low`](../reference/alarms.md) clears at and the 5 GiB a new box wants where the node makes its boxes on that disk. When the disk is shorter than that, the oldest backups are removed, if that is enough, and enough or not once the node is down to its last gibibyte; the newest stays until another has finished. Where there is still no room, none is taken, and the node tries again an hour later.

**The node counts them as free space.** What a start sizes from the disk (the broker's limit, the logs' ceilings, the git cache) comes out the same with the schedule's backups on it, since they make way. A backup you ask for counts as used, and so do the schedule's own once `enabled` is `false`: they stay until you delete them.

**It removes only its own**: directories under its node id that are named for a time, one you asked for without a directory among them. A backup you put in a directory you named is yours to delete.

**It shows that they would restore.** Once a day, and as soon as there is a first one, the node reads its newest backup back as [a restore](#restoring) would: every file against its digest, then each database copied aside beside the backups, opened and checked. That takes the room of the largest database while it runs, on top of what a scheduled backup leaves the node. A backup that begins ends a test, which is run again later.

A backup no restore would take is no backup: the fleet stops counting it, another is taken at once, and that one is tested as soon as it is there. The one that failed stays until a later one has been tested, since what is wrong may be the test. The [Advisor](advisor.md) lists a node where two in a row failed, or none has passed for a day since one was due (`durability.backup_unproven`). A copy you moved off the host is yours to test: [Proving a restore](retention.md#proving-a-restore).

**A backup that was due and is not there says why**, on [the dashboard](#from-the-dashboard) and in the node's log. `backup_schedule_skipped` names the reason once, until it changes: `no_room` (with what it needs and what is free), `busy` (another backup is running), `behind` (the node is catching up with its logs) or `stopping`. `backup_schedule_failed` is every backup that ended in an error, tried again after 5 minutes, then after twice as long each time, up to an hour. A test restore says it too: `backup_test_refused` is a backup no restore would take, and `backup_test_skipped` a test that was due and could not be run, with the same reasons or `failed`. The history holds each backup taken and each test that ended, and the first of a row that failed or had no room. The fleet says it with [`backup_age`](retention.md#a-company-that-never-backs-up-never-trims) once no backup is within `backup_max_age`.

### Off the node, to a bucket

A backup beside what it backs up is lost with it. Name an S3-compatible bucket in each data node's Tier A, and the node copies its backups there too:

```yaml
backup:
  offsite:
    s3:
      region: eu-west-1
      bucket: acme-backups
      prefix: crewlet/
      access_key_id: ${BACKUP_S3_ACCESS_KEY_ID}
      secret_access_key: ${BACKUP_S3_SECRET_ACCESS_KEY}
```

| Field of `offsite` | Unset | Sets |
|---|---|---|
| `s3` | none, and nothing is copied | the bucket, with the fields and the credentials of [`store.objects.s3`](../concepts/object-store.md#an-s3-bucket--s3) |
| `keep_last` | 4 | how many of the node's newest are kept there, whatever their age |
| `keep_daily` | 14 | of how many days (UTC) the last one is kept there too, counting only days that have one |

Each is a full copy of the databases, so the defaults send their size four times a day and keep about sixteen times it there.

**Each node keeps to its own part of it**, `<prefix><node id>/`, so the nodes may share a bucket and a credential need reach no further than one node's part, with the six permissions [the object store's needs](../concepts/object-store.md#an-s3-bucket--s3). In the bucket the company's files are in, their prefix may not start with this one: a node could take the live files for its own copies, and remove them. It refuses such a setting, and copies no backup while the files are there. `backups/` beside the files' `acme/` is fine.

**Give it a bucket and a credential of its own, in another account where you can.** What is there holds every sealed credential the company has, so guard it as you do the secret store, and keep the keyring out of it. Whoever takes over a node can delete that node's copies; the bucket's versioning keeps them from being gone.

**The newest is copied as soon as it is finished**, beside the schedule, which waits for nothing. Where the link is too slow for every one, the node goes on to the newest and leaves out those between. A copy that was cut off goes on from the files already there, and every byte is checked against the backup's own digests on its way. A bucket that takes none is tried again after 5 minutes, then after twice as long each time, up to an hour: `backup_copy_failed` in the node's log and [the dashboard](#from-the-dashboard) carry its answer. The [Advisor](advisor.md) lists a node where one has waited more than a day (`durability.backup_uncopied`), and says once that no node copies its backups anywhere (`durability.backup_not_offsite`).

**Nothing is downloaded until you restore**, so nothing there needs Crewlet to be read:

- `<its start>/` is one backup as the node has it, its `manifest.json` put last. One without it is no backup.
- `objects/files/` holds the company's files, where they are on an `s3` object store: each once, for all the node's copies.
- A file past 64 GiB is in numbered pieces beside each other: `store-replicated.db.part-0001`, and so on.

**It removes what it put there** once `keep_last` and `keep_daily` let it go, and each of the company's files once no copy holds it. So put no expiry rule on that prefix: a rule goes by a file's age, and the oldest file may be in the newest backup. A node that is gone for good leaves its copies there, for you to delete. Two companies with the same bucket, prefix and node ids would write over each other: give a clone a prefix of its own before it starts.

[Restoring from a bucket](#restoring-from-a-bucket) is the way back.

### Where to put it, and how often

A backup on the node's own disk covers a mistake, not the disk: it is not safe until it leaves the host. [Name a bucket](#off-the-node-to-a-bucket), or name another disk in `backup.dir` and ship the directories from there yourself. A directory with a `manifest.json` is finished, and nothing changes it after.

**Every run is a full copy of the databases:**

```
backup storage = copies retained x replicated estate bytes
```

The company's files are not copied again: backups on one disk share them. The four copies the default keeps are what fits beside a node; a disk of their own has room for more. A flat *every 6 hours, retained 14 days* is 56 copies, **≈ 2.4 TB** at a year-five estate of ≈ 44 GB. Two tiers cover the same fortnight:

| Tier | Setting | Covers |
|---|---|---|
| every 6 hours | `keep_last: 8` | the last two days, at the granularity an incident needs |
| daily | `keep_daily: 14` | the fortnight, at the granularity a discovered problem needs |

Twenty copies rather than fifty-six: **≈ 875 GB** at the same estate, for a recovery point worse by nothing anybody has needed. Each run is also a full `VACUUM INTO` on a live node, competing with the applier's commits for the same disk: [`crewlet.backup.duration`](../reference/metrics.md) measures it on your hardware, so start from the table and move it once you have that number.

**How stale is too stale is a separate setting.** `backup_max_age` is what the trim reads, deliberately not derived from the schedule: a company that never backs up never trims, loudly and by design, so the engine must know what "recent enough" means to *you*. `backup.interval` may be at most half of it, so one missed run is no late backup. The age the trim and the `backup_age` alarm read is the **register's**: per log, the newest verified backup your policy counts (the announcement below, or under `backup_floor: operator` your acknowledgement of that log), aged from when the copy started, on the fleet's time (so neither the taker's clock nor the trimmer's moves it; see [the six terms](retention.md#the-six-terms)), because the node holding the trim duty can never see a directory on another host.

[`crewlet.backup.age`](../reference/metrics.md) differs: the node that took the copy publishes it from its newest complete **manifest** on disk. The register records that a copy was announced, the disk that it still exists; so for a copy deleted, a volume never mounted, or a schedule pointing at a path nobody ships from, the register (and so the trim and alarm) still counts the copy while the gauge reports it gone. A node that has never taken one publishes nothing rather than a zero.

**The backup interval IS the recovery point for history below the trim floor.** Above it the log holds every record on R replicas and every data node holds the applied rows. Below it each data node's replicated estate is the only copy of that history (independent, none replicated). A six-hour schedule is a six-hour RPO for it, whatever the replica count. See [Retention](retention.md).

**A finished backup announces itself to the fleet.** When the manifest is written, the taker publishes what the copy reaches (per stream, with the generation, for every domain the manifest names) so the trim's backup term and the `backup_age` alarm can see it from whichever node holds the duty. A failure to announce is logged, and self-correcting: the log keeps a longer window than needed, and the next backup announces again.

The announcement, the trim hold and the manifest's `node_id` are keyed on the node's **resolved** id: `node.id` when the file sets it, else `CREWLET_NODE_ID`, else the default. A node named only through the variable (the container-orchestrator shape) would otherwise share one blank key with every such node.

**A pin that outlives its owner is visible.** `crewlet.backup.holds` is how many trim holds the fleet carries; a count that does not return to zero is a backup that crashed mid-copy. The trim reads past that pin once it has watched it go a minute unrenewed: at its second look, within half an hour of the crash, and a quarter of an hour more after its duty moved. Until then the trim does not advance past it. The pin stays in the register, and the count stays up, until its node replaces or releases it.

**Name the owner where a person owes the backups**: [`retention.backup_owner`](retention.md#retentionbackup_owner).

Two rules carry over from the cold runbook: the directory holds every credential the company has, so treat it as you treat the secret store; and the **keyring must not travel with it**, or the sealing is undone.

### A purge and the backups before it

A backup is never rewritten. When a person purges a repository's unreachable objects (the commit a leaked secret was force-pushed away from, the history a deleted branch left; [Expunge](../concepts/gitlet.md#expunge)), the purge takes them out of the repository, every Gitlet node's cache and, a day later, the object store, but not out of a backup that already holds them:

- **A backup taken before the purge commits holds them, for as long as it is kept**, and so does its copy [in a bucket](#off-the-node-to-a-bucket), which is kept longer. Its replicated copy names the packs that held them as live, and its objects carry those packs: on `s3` in its `objects/`, on `nats` in the bucket's stream snapshot.
- **On `nats`, so does a backup taken after the commit and before the store deletes them** (a day after the commit, then the collector's next hourly pass): its stream snapshot carries every byte the bucket holds, retired packs included, uncounted. On `s3` a backup taken after the commit copies only what a live row names, so it holds none.
- **Restoring a backup taken before the commit brings them back.** Its rows name the packs as the repository's own again, served to every clone. On `s3`, copy the backup's `objects/` into the bucket as [Restoring](#restoring) says even where the bucket otherwise needs nothing (the collector has deleted those packs, and without them the next audit raises `objects_missing`), then purge the repository again once the fleet runs.

So a purge is for tidiness after the credential has been **rotated**, never instead of it: expire the backups taken before it on your own schedule, and treat each as holding the old secret until it goes.
`code_get_repo`'s `expunge.expunged_at` — and `crewlet gitlet status -repo
<name>`'s `expunge:` line — is the instant the purge committed: a backup
whose manifest's `taken_at` is earlier holds the purged objects.

**An agents' email that was erased is the same.** A backup taken before keeps its row and its file, sealed under the company's key, for as long as the backup is kept. Restoring it brings the email back, and the [stop](#restoring) that the restore sets keeps it where it is until an administrator has looked. One taken after brings nothing back, though on `nats` its stream snapshot still carries the sealed file for the day until the store deletes it.
## Moving the files to a bucket

`crewlet fleet set` [moves the company's files](../concepts/object-store.md#moving-the-files-to-a-bucket)
to another store while the company works, and backups go on meanwhile:

- **While files are in more than one store, a backup copies each into `objects/`**, as every
  backup on `s3` does, and leaves `OBJ_crewlet_files` out. One that had begun to take them with
  the streams is refused as the first new file goes elsewhere (`503 objects_moved`): take it
  again. The node's own schedule does, five minutes later.
- **Delete a provider's bucket only after the first backup on the new store** has finished.
  What the files left in the fleet's own is deleted by itself, a day later.
- **A backup from before is restored to where the node's own file says**, like any other
  ([Restoring](#restoring)), and not to where the files went after it.

## The cold backup runbook

The one whose restore exercises no recovery code. Use it for a copy involving
no running engine: before a risky upgrade, or when taking the deployment down
anyway.

1. **Export subscription logins first**, if any seats run on a harness, while
   the fleet is up: `crewlet llm export <key>` packs each into one portable
   bundle. It reads the company's values through the running engine, with one
   of its Tier A tokens in `CREWLET_API_TOKEN`, so do it before the drain: with
   every node stopped, a cluster member is refused ([where a command reads the
   company's values](../reference/cli.md#where-a-command-reads-the-companys-values)).
2. **Drain and stop every node**: SIGTERM or Ctrl+C once, and let the drain
   converge; see [graceful shutdown](../concepts/agent-runtime.md#graceful-shutdown).
3. **Copy, per node:** `store.path` with `<store.path>.engine-id`, by which the
   node [knows its own boxes](deployment.md#where-a-box-writes), and, on a node
   with the `data` role, `store.replicated_path`, each store **with its `-wal`
   sidecar** (`-shm` and `.lock` are transient; leave
   [`<store.path>.start`](#restoring-by-hand) out), and `stream.store_dir` for
   every embedded member, all from one instant so local, replicated and shared
   state tell one story.
   On the default `nats` object store the files are a stream, so
   `stream.store_dir` carries them.
4. **Copy the bucket, on `s3`:** the objects under the configured prefix's
   `files/` with the provider's tool (`aws s3 sync
   s3://acme-files/crewlet/files/ objects/files/`). Without it the backup has
   rows naming files it cannot restore.
5. **Copy Tier A:** `crewlet.yaml` and any NATS credential/TLS files it names,
   and record where the keyring material comes from. **Keep the keyring out of
   the data's backup domain** ([Secret Store § Backups](../concepts/secret-store.md)):
   a backup with both ciphertext and key has undone the sealing.
6. **Start the fleet again.**

A `stream.store_dir` left empty selects an in-memory stream server, which
keeps nothing; the engine refuses to boot without one.

## Restoring

**`crewlet restore` puts a backup back onto a node whose engine is stopped**: a
fresh node, or with `-force` one whose company it replaces. It reads the node's
Tier A like `crewlet migrate` and runs on the node's host, beside its files.

```bash
crewlet restore -from /var/backups/crewlet/2026-08-30T18-00 -dry-run
crewlet restore -from /var/backups/crewlet/2026-08-30T18-00
```

**It verifies the whole backup before it writes anything**, and refuses one
that does not verify:

- **Integrity.** The manifest must be there (a directory without one is an
  unfinished run), and every file it names must be the one the backup wrote:
  each store copy's and stream snapshot's size and SHA-256, and on `s3` every
  object against `objects/SHA256SUMS`, whose own digest the manifest records
  (`sha256sum -c` reads the same file). Every file is read inside the backup
  directory: a path or a link leading out of it, or anything but a regular
  file, is refused. Each store copy is checked again as it is copied into
  place, then opened and integrity-checked; each stream snapshot is hashed as
  it is sent, and its restore is not completed unless it matches. The digests
  catch corruption and truncation, not tampering: whoever can write the backup
  directory can rewrite the manifest too, so keep it as you keep the secret
  store.
- **Version.** A backup holding a manifest field, a store schema version or a
  state log this build does not know is refused, naming the engine version that
  took it: restore it with that build. Any other backup restores, an older
  build's too, and the engine migrates its copies forward when it starts.
- **Fit.** The node's id (`node.id`, else `CREWLET_NODE_ID`) must be the
  backed-up node's (the manifest's `node_id`), and its `secrets.keys` must have
  one of the keys that the backed-up node had in its own: each of them opens
  [the fleet's own keys](../concepts/secret-store.md#the-files-keys-and-the-fleets-own),
  which are in the backup. The manifest's `keys` lists each id with a
  fingerprint (an HMAC of a fixed label under the key, which opens nothing), and
  the node's key under that id must give the same one. Both are checked from the manifest before a byte of the backup is hashed.
  The files that the backup has in `objects/` go wherever the node's own
  `store.objects` says, into its S3 bucket or the one on its broker; those that
  ride the `OBJ_crewlet_files` snapshot go back onto `nats` alone. The broker must
  have [room](#how-much-room-the-broker-needs) for the streams and that bucket.

**How many servers the backup is of doesn't matter.** Each stream is made in as many
copies as `stream.replicas` in the node's file says, or where that says no more than one,
as the backup had, as far as there are servers for them. So a fleet's backup comes back
[onto one server](#restoring-a-fleet-onto-one-server) too. The restore says which number it
is where the backup had another.

**Restoring under another node id** takes `-rename-node`. The node runs under its new id,
and the fleet's records of the old one (its positions, its newest backup) are left out. They
stay only where the backup holds no streams, in what the cluster restored itself:
[remove the old id](fleet.md#removing-a-node) there once the restored node runs. The usage
published under it stays and counts once: what the node does from then on counts under the
new one. **An id that the backup's logs have [evicted](retention.md#eviction) is refused**, as
that of a server which was [removed](fleet.md#removing-a-node): they would drop everything
the node writes.

**Start every data node that still runs or can be started before you evict any.** The
positions register comes back as it was at the backup, so it can lack one. What an
[eviction gives up](retention.md#a-node-a-peer-re-anchored-past) is told by that register.

**It refuses a node that already holds a company**, naming what it holds: a
store file at `store.path` or the replicated path, a [snapshot](retention.md#snapshots)
of its own in `store.snapshot_dir`, a stream it would replace,
or the marker of an unfinished restore. `-force` replaces them. Which streams a
forced restore replaces depends on whose broker it is:

- **The node's own broker** (`stream.store_dir`) holds nothing but the
  replaced company, so every stream in that directory goes before it starts,
  named by the backup or not: nothing of the replaced timeline survives the
  restore. So do those of a server that was one of a fleet, which its broker
  can't open alone, with [what it kept of their last whole
  copies](deployment.md#the-last-whole-copies) beside them.
- **An external broker** (`stream.url`) may carry other things. A forced
  restore replaces the streams the backup names and the streams named as this
  engine names its own (`CREWLET_…`, `KV_crewlet_…`, `OBJ_crewlet_…`), and
  never any other.

The refusal and the dry run list every stream the broker holds that the backup
does not name, saying which `-force` deletes and which it leaves untouched.

**On an external broker** the streams are shared by every node that dials it:
stop every one of them before restoring. The restore is refused while any node
holds a presence lease there or is [away](fleet.md#restarting-or-draining-a-node)
(drained, say, or down for a restart, for which it is waited for up to 10 minutes),
naming it. One that [somebody stopped](fleet.md#stopping-a-node-and-starting-it-again)
is in nobody's way. A backup without streams (taken on such a broker) is refused until the
cluster holds every state log the manifest places, restored there first.
**How many copies it keeps, the broker is asked** with an empty stream,
`CREWLET_COPIES_TRIAL`, made there and deleted again before anything else changes. Servers
that are only starting are waited for, two minutes at most. If it keeps fewer than the
backup had, each stream gets those, and a node makes the others once there are servers for
them. If it keeps fewer than the node's file asks for, the restore is refused and names the
number to set. A dry run makes no stream, so it says that it didn't check this.
**It doesn't say there that every copy is whole**: the restore knows what each stream's
leader holds, and another server may still be fetching its copy. Before one of them stops,
compare what each server counts itself, with the system account:
`nats server request jetstream --all`. A stream has the same messages and last sequence on
every server that keeps it.
**Don't empty or replace one of its servers in the first five minutes after a restore**:
until then one that comes back empty can hand out messages again that were confirmed
before the backup.

**`-dry-run`** verifies the whole backup (every byte is read and hashed) and
that it fits the node, reports what the restore would replace and the streams
the backup does not name, and fails where the restore would. It writes
nothing, opens no bucket and restores no stream; what the node's own broker
holds it reads in `stream.store_dir`, and an external one it dials.

It also refuses while the node's engine runs (the store's and the broker's
locks), and on a node without the `data` role. A member of a cluster takes a
backup only [together with the others](#restoring-onto-a-cluster).

It restores, a line of progress for each step:

1. **The marker** `<store.path>.restore-incomplete` is written once the
   object store and an external broker have been reached, before the first write,
   so a wrong credential or an unreachable broker refuses with the node untouched.
   While it exists the node is partly restored and `crewlet run` refuses to
   start it, naming `crewlet restore -force`. Any failure from here on says the
   node is partly restored; run the restore again with `-force`. An interrupt
   (`Ctrl+C`, `SIGTERM`) stops it at its next read or write, the same way. With
   `-force`, what the node's own broker holds goes right after it.
2. **The objects**: every object in `objects/` is written into the configured
   bucket, on `s3` under its prefix, checked against its digest as it goes, and
   one the bucket already holds at that size is left (a key never names other
   bytes). Into the broker's bucket they go once the streams are in. A backup
   without `objects/` has them in its `OBJ_crewlet_files` snapshot.
3. **The streams**: with `-force`, those named above are deleted on an external
   broker first; then every snapshot goes into the node's broker (its own on
   `stream.store_dir`, or the external cluster `stream.url` dials), each with
   the configuration it recorded but for the number of copies, so every log keeps
   its identity, and each checked to end where its snapshot ended. The number of copies
   that [the whole fleet was set to](node-settings.md#settings-of-the-whole-fleet) stands,
   except on one server and beside a file that says another. If it was set to none and the
   streams have more than the file says, the restore sets it to theirs, since a node makes
   later streams by it. The node's own broker stores the streams
   without an fsync per write, whatever `stream.sync` says, and the whole
   `stream.store_dir` is synced once they are in, before the marker goes.
   nats-server ends a stream restore whose next chunk it has not taken within
   five seconds, and it takes none while it stores the chunks before, so one
   fsync per message would end any stream of more than a few megabytes. An
   external cluster whose servers set `sync_always` can end a restore the
   same way.
4. **Which data nodes there are**: each stands where it stood as the backup began. On
   the company's own broker the ones that the restore isn't onto are left out, since the
   [trim](retention.md) would wait for them for good, and so would an agent that was on
   one and that [no node is signed in for](fleet.md#what-an-agent-needs-of-its-node): the
   restore names them, and [they must not start
   again](#restoring-a-fleet-onto-one-server) as they are. Beside an external broker they
   stay, since they may. None is [away](fleet.md#restarting-or-draining-a-node), whatever
   it was doing as the backup was taken.
5. **The object store's record**: a backup restored into another bucket than
   it was taken from carries the old one's record of where the files are, and
   every node would refuse to boot against the new one. The restore points the
   record at the configured store, and at no other that the backup's may name,
   and says so, whether the record came back with the backup's streams or with
   the cluster's own restore. Where [the whole fleet was told](node-settings.md#settings-of-the-whole-fleet)
   to keep its files in another store, the restore takes that out of its
   settings too, and names it: a company that still keeps its files there would
   lose some to this one. Where none does, set it again once a node runs.
6. **What the coordination store counts of the logs**: a wake feed's mark, a
   node's backup point or a person's read cursor past a log's end goes back to
   that end ([why](#what-crewlet-backup-produces)), also after a cluster's own
   restore.
7. **The usage totals' epoch**: the restored [usage totals](operate.md#usage-totals)
   are the backup's, older than any reported since, so the restore mints them
   a new epoch in the coordination store and says so. Their source stays.
8. **The store files**: each copied beside its destination, checked, opened,
   then renamed into place with no stale `-wal` beside it.
9. **The stop of the agents' [email](../concepts/email.md)**, where the backup
   holds any ([why](../concepts/email.md#stopping-it-at-once)). No node takes,
   checks or sends an email until an administrator has [looked at
   them](#before-email-goes-on) and run `crewlet email resume`. `crewlet email
   status` and the log line `email_stopped` of every node say so. This stop
   takes the place of one that the backup holds, and names whose that was, who
   has to agree as well. It counts for all that was written since the backup, so
   a data node that comes back with newer rows stops email no second time.

Then the node's own snapshots are removed, since they are of the database that
was replaced, and then the marker. Without `-force` the refusal says where the
newest of them reads a log further than the backup does.

A backup taken on a node of an external NATS cluster holds no streams: restore
those at the cluster from the same moment (`nats account restore`) first, then
run `crewlet restore` on a node whose `stream.url` dials it, which restores the
store files and objects and points the record. Restore nothing into a NATS cluster
in the first minute after one of its servers has started: half a minute after its
start each deletes the readers of a stream that is coming in.

Then start the node and, before anybody is told the restore is finished, run
[`crewlet iam invalidate-all`](#the-last-step-is-crewlet-iam-invalidate-all).

#### How much room the broker needs

A stream reserves all that it may hold of its broker's limit
(`stream.store_max_bytes`, or three quarters of the disk). The bucket for files out
of `objects/` reserves what `store.objects.nats_max_bytes` says, else what a node
gives a bucket that it makes, or half as much again as the files take where that
is more. One that is there already keeps its size, unless the files
[had left it](../concepts/object-store.md#moving-the-files-to-a-bucket) and it keeps
no room for them. A restore that the broker would refuse for want of room is
refused before anything is written or fetched, saying how much is missing and what
sets the limit; one onto a limit that the broker doesn't state is tried.

#### Before email goes on

[`crewlet email list`](../reference/cli.md#crewlet-email) shows what goes out once the stop is lifted:

| | Goes out |
|---|---|
| `-state checking,rewrite,waiting` | what your agents had written |
| `-state accepted,handed` | Crewlet's fixed sentence that there is no answer, to whoever wrote one with a line `answer` whose time is over by then, also to one who got an answer after the backup. One who has a finished answer under `waiting` gets that instead |

[`crewlet email erase`](../concepts/email.md#erasing) takes out what must not go, and what has to be erased once more: `-address` one writer with everything to and from them, `-waiting` all that is written, `-all` everything. Without `-address` or `-all` the fixed sentence goes out, since `-waiting` doesn't hold it back.

### Restoring a fleet onto one server

One server takes the backup of several, and the company goes on there. If one of the
fleet's servers still has its disk, that holds more than the backup:
[go on with it](fleet.md#from-one-node-to-several) instead.

1. **See that none of the others starts again on what it holds.** Two of three would run
   the company as it was, beside the restored one and as the same agents. Empty their
   directories before you use the machines again.
2. Give the one server its Tier A: no `stream.cluster` and no `stream.replicas`, no
   `node.roles` either, so that it has every [role](fleet.md#node-roles), a new, empty
   `stream.store_dir` and `store.path`, `secrets.keys` with one of the keys that the
   backed-up node had, and that node's `node.id`.
3. [Restore the backup](#restoring) there. It names the servers that it leaves out.
   One of the fleet's own servers can keep its `stream.store_dir` and `store.path`:
   `-force` replaces what they hold.

An agent that is [pinned to one of those](fleet.md#placement) waits until you change its
placement. To have several servers again, back this one up and restore that [onto all of
them](#restoring-onto-a-cluster).

### Restoring onto a cluster

**A backup goes onto a cluster of embedded members on all of its servers at once**,
whether it was taken on such a cluster or on a single node. A member alone never has a
majority, so one server has the backup and every other one runs its broker for it:

1. Stop every engine. Give each server its finished Tier A, with
   [`stream.cluster`](deployment.md#every-node-embeds-a-member-of-one-cluster), the same
   `stream.replicas`, `secrets.keys` with one of the keys that the backed-up node had, and
   a new, empty `stream.store_dir` and `store.path`. Keep the old ones until the company
   runs again.
2. On every server but one:

   ```bash
   crewlet restore -serve
   ```

3. On the last one, which keeps the backed-up node's `node.id` or takes `-rename-node`:

   ```bash
   crewlet restore -from /var/backups/crewlet/2026-08-30T18-00
   ```

   It says which servers it waits for and writes nothing until all are there. The others
   say that they wait, and once they are ready for the restore. Each
   stream goes in with all of its copies from the start: as many as `stream.replicas` says,
   or where that says no more than one, as the backup had, one a server at most.
   Streams with readers, such as the agents' mailboxes, go in last, and not before the
   servers have run for 35 seconds. The restore says so while it waits, and how many of a
   stream's readers are there.
4. **Start each server's engine once it has said that it is done there.**
   The servers that served copy the company's database from the first; their own
   [history](#what-state-exists-and-where) begins anew.

**No engine starts on half a restore.** From before the first write each server has the
marker `<store.path>.restore-incomplete`, and none starts with it. Where a server goes
away in the middle, the restore stops and names it. It stops too where the copies get no
further for two minutes, and says for each stream which server has how much of it. What
stopped a server is in its own `crewlet restore`'s output. And it stops where for 30
seconds no other reader of a stream turns up, as on a machine with too much else to do: run
it again once that has room. It says why at once, and ends when its broker has stopped,
after five minutes at the latest. Run `crewlet restore -serve` again on the others where it ended, and
the same command with `-force` on the first. Every server starts empty for that, also one
that still waits: nothing is left of the first try, and the backup is untouched.

**Every copy is counted by its own server**, and held to what the restore put in: its last
sequence, its messages, how far each reader had got, and that every message which a reader
hadn't acknowledged is there for it. A server that doesn't answer has none. A backup taken
of an external NATS server before 2.15 doesn't list its messages, and the restore says at
its end where it couldn't check the unread ones. A reader may get again what it had
acknowledged after a message that it hadn't: a cluster's backup says only up to where it had
acknowledged everything.

**A server can lose a reader while its stream comes in.** The restore then says that it
restores that stream again, and does so at most once for each server before it gives up.
It deletes the first one for that, and waits until every server has said that it is gone
there. One that doesn't say so within 30 seconds ends the restore, which names the server
and the stream.

**Once all copies are whole, the cluster itself keeps down that the restore is over**, and
the first server tells the others. Each syncs its streams then and has the note
`<store.path>.restored` in the marker's place. From there on nothing has to be restored
again, whatever goes down:

- **A server didn't hear it**, as it was cut off: start the engines of the others. Its
  command ends by itself once it reaches them. No engine is kept from starting by it.
- **A server went down and kept its marker:** once the engines of the others run, run the
  same command there again, `crewlet restore -from` with `-force` or `crewlet restore
  -serve`. It restores nothing. The server lets go of the streams it had, which may not
  have been written out, and its engine copies them from the others. It waits with that
  until every other server holds all of them, and says which one still lacks what. A new
  restore doesn't count it as there meanwhile: for one, end the command and run it again.
  Until the server has everything again, keep the others running: with one of them away as
  well, the company stands still until that one is back. **Keep its `store.path`**: on the first
  server that holds the company's only databases. **With one copy of each stream** (the
  backup had no more, and `stream.replicas` doesn't say more) no other server has that
  server's streams, and it waits for good. End it, give every server a new, empty
  `stream.store_dir` and `store.path`, keep the old ones, and restore the backup, which
  gives up what was written since.
- **Two or more servers didn't hear it or went down:** start no engine, on any server,
  before each of them has said that it is done there. Without them a stream may have no
  leader: no engine comes up then, and those that wait for the others wait for good. Where
  one doesn't say it, restore the backup again: `crewlet restore -serve` on each of the
  others where it ended, and the restore with `-force` where the backup is. That gives up
  nothing, as no engine has written since.
- **Two or more did, and engines were started all the same:**
  - *An engine came up, on any server:* the company runs, and has written since. Each server
    that kept its marker waits for the others. Give one of them that served a new, empty
    `stream.store_dir` and `store.path`, keep the old ones, and start its engine. The next
    one can end once that one has everything.
  - *None did:* on every server each start ended with an error, as that a stream has no
    leader. A server can't tell that from a company that ran, and may refuse the restore. End
    every engine and every `crewlet restore`, give every server a new, empty
    `stream.store_dir` and `store.path`, and restore the backup. Nothing is lost by that, as
    the company never wrote. Keep every server's old directories until the company is up.
- **An engine says that whether the restore is over can't be read:** too few servers run to
  say so. If the engines have run since the restore, end `crewlet restore -serve` on the
  server that it names, and start them.
- **An engine says that a restore waits, and none was begun:** `crewlet restore -serve` was
  left running on the server that it names. End it there. That server has the marker then,
  and its engine says which file to remove to start without a restore.
- **`crewlet restore -serve` runs once more on a server that is done:** it changes nothing
  unless another restore begins. End it and start the engine, or start the others' engines:
  it ends by itself once they run.

Where the cluster doesn't have it down, the restore isn't over: run it again, with
`-force`, and `crewlet restore -serve` on every other server.

**`-force` never replaces a cluster in use**: once the engine's broker has a majority, the
note says that an engine has run. From then on, as without a marker or a note, a server
with streams refuses. So does one that has only [what a broker keeps beside its
streams](deployment.md#the-last-whole-copies), which may be nowhere else.

A server that refuses for that has the company's streams. To go on with them, end
`crewlet restore -serve` wherever it runs and start the engines. To replace them, which
gives up everything written since the backup, give every server a new, empty
`stream.store_dir` and `store.path`, and keep the old ones.

**How long it takes:** roughly a minute per GB in the logs for backup and restore
together, on a server with two cores. Copying the backup across and starting the engines
come on top. Measured with 5 GB (1.8 million records of 1 KiB to 128 KiB) on one machine
with one disk for all three servers: 42 seconds for the backup, two and a half minutes
until all three copies were whole. The databases and files in a bucket are not in that.
Many agents take time too, whatever they have written, as each has a mailbox with readers
of its own. Measured with three servers sharing four cores, once the 35 seconds were over,
until all copies were whole: 19 to 35 seconds with 200 agents, 38 to 78 with 400, and 105
with 1,000. Servers with much else to do take longer, and a restore can end there without
all of the readers, and say so: give the servers more cores then, or nothing else to do
meanwhile.

**Slow or stuck:** once started, a server still applies the logs, which takes longer on a
small or busy machine. [`crewlet retention status`](replication.md#replication-lag-is-two-positions)
prints how far each server is in each log (`seq`). As long as that grows, wait.

### Restoring from a bucket

A node whose disk is gone is restored from [its bucket](#off-the-node-to-a-bucket) with its configuration file and its keyring:

```bash
crewlet restore -list
crewlet restore -from s3://acme-backups/crewlet/node-0/20261220T060000.000000000Z -dry-run
crewlet restore -from s3://acme-backups/crewlet/node-0/20261220T060000.000000000Z
```

`-list` prints every finished copy in the bucket `backup.offsite.s3` names, with the address `-from` takes. A credential that reaches one node's part alone needs that node named, with `-node`.

**The copy is fetched to `restoring/` beside `store.path`** and restored from there as from any directory. The node's id, its keyring, its object store, a company already on it and the room on its disk and its broker are checked first, from the copy's manifest: a fetch can take hours. What was fetched is removed once the restore completes. After a dry run or a failure it stays, and the next try fetches only what is not there; remove it if there is none.

**Without Crewlet**, the provider's own tool brings one back:

```sh
aws s3 sync s3://acme-backups/crewlet/node-0/20261220T060000.000000000Z/ copy/
aws s3 sync s3://acme-backups/crewlet/node-0/objects/files/ copy/objects/files/   # where the files are on s3
cat copy/store-replicated.db.part-* > copy/store-replicated.db                    # only a file in pieces
crewlet restore -from copy
```

The second line brings the files of every copy there; the restore takes the ones this backup lists.

### Putting back the database alone

A node alone whose replicated database is damaged or gone, and whose broker still has the logs, needs no `crewlet restore`, which would put the logs back to the backup as well. The backup's database gives the rows as they were, and the logs bring what came after.

**Take the newest backup.** The logs still hold all that came after it, since [the trim never goes past the newest backup it counts](retention.md#a-company-that-never-backs-up-never-trims). An older one can be too old.

1. Stop the node.
2. Move the file at `store.replicated_path` (default `crewlet-replicated.db` beside `store.path`) aside, with the `-wal` beside it, and keep both until the node serves again. Leave `store.path` as it is.
3. Copy the backup's `store-replicated.db` there, readable and writable for the user that the engine runs as.
4. Start the node. `crewlet retention status` shows each log as the node reads on.

**Where the backup is too old**, `crewlet retention status` says `below_floor` of each log that was trimmed past it. The node answers nothing from that log, and where it is the tracker's, the knowledge base's or the chat's it takes on no agents. Stop it and put a newer backup's database there. With none, there are two ways on, and each gives something up:

- `crewlet retention reanchor -stream <log>` says which records are missing. With `-force` the node goes on without them and keeps what the log holds after them.
- `crewlet restore -force` puts everything back to the backup, and all that any log took since is gone.

With another data node none of this is needed: started without the file, the node takes that node's copy.

### Restoring by hand

Where `crewlet restore` can't be used, these steps move what `crewlet backup`
produces, against a **stopped** fleet: the hazards are ordering and identity.
The facts below hold for a restore by command too.

**Store half:** put `store.db` at the node's `store.path` and
`store-replicated.db` at its `store.replicated_path` (default
`crewlet-replicated.db` beside `store.path`), with no `-wal` beside either: a
stale sidecar from the old database would corrupt it. **Both, from the same
backup set**, or the audit log and tracker come from different moments. Remove
the `snapshot-*` files in `store.snapshot_dir` too: they are of the old database,
and where one reads further than the backup the node
[asks about it](retention.md#a-log-that-ends-before-what-this-node-had-read).

**Object half:**

- **`nats`:** nothing beyond the streams; the objects are the
  `OBJ_crewlet_files` snapshot. A backup that has them in `objects/` instead goes
  back onto `s3`: by hand nothing puts them into the broker's bucket.
- **`s3`:** usually nothing; the bucket kept its own copies. If it lost data,
  or you restore into a [new bucket](#restoring-into-a-new-bucket), sync the
  backup's `objects/` (laid out as the bucket is, each object at
  `files/<key>`; a key never names two objects) into the bucket under the
  configured prefix, merging into what is there:

```sh
aws s3 sync objects/ s3://acme-files/crewlet/
```

  Bucket and prefix are in `store.objects.s3`; use the provider's tool or
  `--endpoint-url` for a non-Amazon store.
- **Missing objects:** one a live row of the restored copy names and the store
  lacks is reported by the collector's next audit (`objects_missing`);
  `crewlet objects status` lists the files. A backup from before a repository's
  purge restores what the purge removed, and its packs are gone from the
  bucket: copy them back, then purge again ([A purge and the backups before
  it](#a-purge-and-the-backups-before-it)). One only a
  [retired, derived or expendable](../concepts/object-store.md#live-retired-derived-and-expendable-references)
  row names is never reported: a retired row goes once its grace passes, the
  engine rebuilds a derived object, and a sealed box's next turn starts in a
  new box.
- **Derived objects** are Gitlet's [published
  layers](../concepts/gitlet.md#when-a-layer-is-missing). On `s3` a restore
  brings none back; on `nats` the snapshot brings back whatever parts it held.
  A Gitlet node installs a part the store holds once it passes the layer
  checks, and refuses a layer with a missing part as `missing`, serving from
  lower layers or its own index (slower, never wrong) until the repository's
  [maintainer](../concepts/gitlet.md#who-maintains-a-repository) publishes
  again: one walk of the history for a chain lost whole, about half a minute
  per gigabyte of packs (measured), about a quarter of an hour for the largest
  repository the default `repo_max_bytes` admits (extrapolated).
  `crewlet.code.cache.layers{outcome=missing}` counts each refused layer and
  `crewlet.code.cache.chained` climbs back as maintainers publish; nothing
  alarms meanwhile.

**Stream half:** `nats stream restore` per snapshot, onto an external cluster
with at least as many servers as a stream has copies. Restore every snapshot,
except the one a restore into a [new bucket](#restoring-into-a-new-bucket) leaves
out. Embedded members take no snapshot by hand: they get theirs from [`crewlet
restore`](#restoring-onto-a-cluster), or a [cold copy](#the-cold-backup-runbook), the
files of every member. Then:

- **Restore whole estates together, then cold-start the whole fleet.** Fencing
  epochs and the activation pointer must never move backwards while any live
  node remembers newer values: gaps are harmless, resets are not. A KV estate
  restored under a running fleet hands out epochs live leaseholders outrank.
  With every node down, restore store files and stream estate from the *same*
  backup set, then start everything.
- **Renew the usage totals' epoch** before any node starts, since the restored
  [usage totals](operate.md#usage-totals) are the backup's:
  `nats kv purge crewlet_statelog_positions usage_totals.epoch`. The first read
  of the totals mints a new one; their source stays. The purge is required:
  the coordination store comes back from the same backup set, the epoch's
  largest answered totals with it, so nothing detects a purge skipped. The
  engine detects only totals that went back under an epoch whose largest
  answered totals survived, such as a usage log restored on its own beside a
  coordination store that was not: the first node whose usage copy has applied
  that log on the same generation as far as those totals were read at, yet
  holds less, mints a new epoch and logs `operate_usage_totals_went_back`.
  After a [re-anchor](retention.md#re-anchoring-a-recreated-or-restored-log) of
  the usage log the copies are on a new generation and nothing is detected:
  the answers hold at the old largest totals, meter by meter, until the usage
  since passes them.
- **Stop the agents' email** before any node starts, where the company has
  any and also where only the broker, or whole machines, come back from an
  older copy, for the reason [a restore does](#restoring): what went out since
  the backup would go out again. It takes the place of a stop that stands, so ask
  whoever set that one too (`nats kv get` on the same key). An administrator
  lifts it with `crewlet email resume`, once somebody has
  [looked](#before-email-goes-on):

  ```sh
  nats kv put crewlet_statelog_positions email_stop.company "{\"by\":\"restore by hand\",\"by_kind\":\"system\",
    \"reason\":\"Restored by hand. What went out since the backup would go out again, whoever got an answer since would be told that there is none, and what was erased since is back.\",
    \"at\":\"$(date -u +%FT%TZ)\"}"
  ```
- **Put back where every node stood**, before any node starts, with the
  manifest's `positions` ([why](#what-crewlet-backup-produces)). A row
  that nobody wrote since the backup began stays as it is: the time of its
  write says whether a removed node came back. The row of a node that
  `positions` doesn't name goes, since it was first written while the backup
  ran, and so does one of `positions_unread` that can be read now:

  ```sh
  bucket=crewlet_statelog_positions
  jq -c '.positions | to_entries[]' manifest.json | while read -r row; do
    key=$(printf %s "$row" | jq -r .key)
    now=$(nats kv get --raw "$bucket" "$key" </dev/null | jq -r .at)
    [ "$now" = "$(printf %s "$row" | jq -r .value.at)" ] && continue
    printf %s "$row" | jq -c '.value | del(.ack_within)' | nats kv put "$bucket" "$key"
  done
  nats kv ls "$bucket" | grep '^node\.' | while read -r key; do
    jq -e --arg key "$key" '.positions[$key]' manifest.json >/dev/null && continue
    nats kv get --raw "$bucket" "$key" </dev/null | jq -e .node_id >/dev/null 2>&1 &&
      nats kv purge -f "$bucket" "$key" </dev/null
  done
  ```
- **Hold the coordination store to the restored logs**, before any node
  starts. It is copied after them, so a wake feed's mark, a node's backup point
  or a person's read cursor can count records that no restored log holds, and
  would then count the ones written after the restore. Each goes back to its
  log's end:

  ```sh
  jq -c '.domains as $at | [.streams[] | select($at[.name])
    | {(.name): [$at[.name].generation, .state.last_seq]}] | add' manifest.json >ends.json
  held='def held($log): $ends[0][$log] as $end
    | if $end == null or .[0] < $end[0] then . else [$end[0], ([.[1], $end[1]] | min)] end;'
  hold() { # a bucket, its keys, and what to do with each value
    nats kv ls "$1" | grep "$2" | while read -r key; do
      was=$(nats kv get --raw "$1" "$key" </dev/null | jq -c .)
      now=$(printf %s "$was" | jq -c --slurpfile ends ends.json "$held $3")
      [ "$now" = "$was" ] || printf %s "$now" | nats kv put "$1" "$key"
    done
  }
  hold crewlet_statelog_positions '^feedmark\.' '.stream as $log
    | ([.generation, .floor] | held($log)) as $to | .generation = $to[0] | .floor = $to[1]'
  hold crewlet_statelog_positions '^backup\.' '.streams |= with_entries(.key as $log
    | ([.value.generation, .value.seq] | held($log)) as $to
    | .value.generation = $to[0] | .value.seq = $to[1])'
  hold crewlet_chat_reads '^chatread\.' 'def cursor: [(. / 1099511627776 | floor), . % 1099511627776]
    | held("CREWLET_CHAT_LOG") | .[0] * 1099511627776 + .[1];
    (.cursors[]?, .thread_cursors[]?) |= cursor'
  ```
- **Keep the node's identity with its `stream.store_dir`.** An embedded member's
  replicas are placed by server name, the node's resolved id (`node.id`, else
  `CREWLET_NODE_ID`). A directory that starts under a fresh name is a new peer, its
  old replicas are orphaned, and the stream waits for a server that never returns,
  short of quorum. `crewlet restore` makes every copy anew.
- **Keep each stream's configuration as its snapshot recorded it.** A node's
  rows are keyed to each log's creation instant as stamped in the stream's
  configuration (`crewlet.created_at`), not the broker's creation time. The
  restore request hands the recorded configuration back, so the stamp
  survives; each log is then the stream the rows came from, a node restored
  from the same set resumes every log at its copy's position and replays past
  it. A configuration edited on
  the way back (stamp dropped or changed) is a recreated stream: every node
  refuses that log as `wrong_stream` until it is
  [re-anchored](retention.md#re-anchoring-a-recreated-or-restored-log).
  Conversely, a stream deleted and remade outside a restore from a
  configuration still carrying `crewlet.created_at` (the one
  `nats stream info --json` printed, passed to `nats stream add --config`, on
  an embedded fleet through a member's client listener with the [operator
  key](deployment.md#reaching-an-embedded-fleets-broker-with-the-nats-tool))
  is the same stream to every node, judged by where it ends and what it holds
  at each node's checkpoint, and re-anchored as restored (followed from its
  end). To make a deliberate rebuild read as a recreation, remove that metadata
  key from the configuration first.
- **Expect bounded duplicates, not loss.** Mailboxes hold exactly the unacked
  backlog, and a restored completion ledger and dedupe window are older than
  the outside world, so some handled triggers re-run: the at-least-once posture
  after any crash. Avoid the reverse skew: a ledger *newer* than the mailboxes
  it acquits writes off work that never ran, which is why the embedded
  one-directory, one-instant copy is the paved path.
  - A restored log's **duplicate window** (the broker collapsing an operation
    id appended twice; [replication](replication.md)) is rebuilt from its
    records' ids by the restore itself before it is answered (nats-server
    2.15.3, solo restore, measured), and whenever its broker starts on it, so a
    repeated operation collapses from the moment the restore ends.
  - An external cluster's servers older than 2.15.3 rebuild the window only at
    their next start, so a stream restored into one while it runs has none until
    restart. That matters only for a backup restored within the window (two
    minutes) of being taken.
  - On an external NATS cluster, `nats stream backup` / `nats account backup`
    are the equivalent, taken across streams and KV buckets as one session. They
    copy one after the other: where `active_key_id` on `GET /secrets` is another
    one afterwards, take it again, since it may lack that key. Such
    a node snapshots no stream, so its backup has no last record to read the
    logs to and carries only the objects its copy names: copy the bucket
    (`aws s3 sync`) when the cluster's backup is taken, as the cold path does.
- **A restored node's usage counts beside what it published before.** A fleet
  restore puts one node's store beside another node's streams, so the restored event
  log can stop before days the node already published, and a node started with an empty
  store has none of them. Its published days stay as the fleet holds them, and what it
  does from its first start on counts in days of its own, so neither hides the other
  ([a node's usage days follow its
  file](replication.md#a-nodes-usage-days-follow-its-file)). What is lost is what the
  old store held and had not published yet: up to 15 seconds of a node that crashed,
  nothing after an orderly stop. A node can tell a restored store from its own only by
  `<store.path>.start`, which no `crewlet backup` holds. **A copy of the whole data
  directory or volume takes that file along**, so after putting one back delete it before
  the first start. Left there, the node still notices when the usage log holds newer days
  of its own, but not when the broker's directory came back with it. If another node then
  puts a later day back, what this node does on that day is hidden, up to what the day
  held before.
- **Config converges on its own.** The current revision's payload rides the
  coordination store beside the activation pointer, so a node restored with a
  stale store picks up the live revision; `crewlet config export` from any
  running node round-trips the document, sealed or not.
- **A store file lost with the stream estate intact is nearly free.** Lost:
  that node's audit log, scheduled-run history and config revision history.
  Start with an empty store; it migrates fresh. A lost replicated database is re-derived as [above](#what-state-exists-and-where)
  describes, and the node rebuilds each log's reader at the checkpoint its new
  rows hold, so records its old reader acknowledged are delivered again (see
  [Replication](replication.md#a-node-resumes-from-its-rows-never-from-its-reader)).
- **Total loss of the stream estate without a backup is survivable by
  re-provisioning**: secrets resolve store-first-env-second so a new node
  starts from the environment, and every stream, bucket and mailbox is created
  idempotently at boot. The price is the non-rebuildables above: token counters
  lose the current day's, week's and month's spend (every capped window re-arms
  silently, giving a company or seat that spent its ceiling the whole allowance
  until the window turns over), executors' records vanish (a held box stays
  until its host reclaims it), and the completion ledger forgets (bounded duplicate
  turns).

### Restoring into a new bucket

`crewlet restore` does this itself (step 5 above). By hand, where
`store.objects.s3` names another store than the backed-up fleet's (another
endpoint, bucket or prefix), or the backup was taken while its files were being
moved, delete the fleet's record of where the files are once the streams are
restored and before any node starts:
`nats kv del crewlet_statelog_positions object_backends.fleet`. Where [the whole
fleet was told](node-settings.md#settings-of-the-whole-fleet) where they are,
delete its settings too, and set the others again once a node runs:
`nats kv del crewlet_statelog_positions fleet_settings.fleet`.

**Restored, both name the old store.** A fleet that was told of it goes back there
whatever its nodes' own files say, beside a company that may still use it. The
nodes of one that wasn't told refuse to boot against the new store, naming both
(see [One store per fleet](../concepts/object-store.md#one-store-per-fleet)). With
both gone, the first node to boot records the new store. The object collector's
last report describes the old one too: the collector sets it aside, so its first
two passes are a collection and an
[audit](../concepts/object-store.md#collection-and-audit) of the new store, and an
object the sync missed is reported as `objects_missing`.

A restore into the **same** bucket keeps the record. A **cold copy** of an
embedded member's `stream.store_dir` carries it in the broker's own files, so for
a restore into a new bucket use a `crewlet backup` instead.

### The last step is `crewlet iam invalidate-all`

A restore rolls identity backwards too, and one rollback hands somebody a
working credential:

- **A session ended after the artefact was taken comes back alive**: a revoked
  or signed-out bearer validates again.
- **A revocation performed after the artefact was taken is undone**: a
  person's revocation epoch is a number in the restored rows, so a leaver cut
  off yesterday holds an epoch the estate accepts.

The artefact cannot say who, so push the **fleet-wide session generation**
forward:

```bash
crewlet iam invalidate-all -api http://127.0.0.1:8000
```

Every bearer minted before it (cookie, session, machine token) is invalid,
whether it was minted before the artefact was taken or after:
everybody signs in again once, and every pipeline holding a token minted with
`crewlet iam token` needs a new one (a token revoked after the artefact was
taken is live again, and nothing says which). The Tier A tokens in the
configuration file are not in the estate and are untouched; run this command,
and re-mint the pipelines' tokens, with them.

Run it **after** the fleet is up and **before** anybody is told the restore is
finished. It takes `admin`, a person present and a proof of identity inside
`step_up`. A Tier A token holding `admin` (as the break-glass one does)
satisfies this by construction; a machine token never can, whatever it
carries: the authority table refuses it on this row, and the identity domain
refuses the record.

**It brings another [key of the fleet's own](../concepts/secret-store.md#the-files-keys-and-the-fleets-own)
into use first**, since a session from after the artefact may carry a higher
number than the restored rows ever gave out. None counts that an older key
signed, whatever its number. **If it says that some older sessions may still
work, do what it says and run it once more.**

**Before you run it, put back what took access away.** The generation ends
*bearers* only. Every other identity-directory change made after the artefact
was taken is rolled back, and several give somebody a way in no bearer
carries, so signing in again once lets them straight back:

- **Somebody removed or suspended since is enrolled and active again**, with
  the password and second factor held when the artefact was taken; a removal
  comes back whole (row, credentials, name and address sealed under the
  keyring).
- **A credential withdrawn since is back.** A password or second factor
  revoked, a second factor reset and recovery codes regenerated since are as
  they were: a factor reset after a lost phone works again, with the recovery
  codes it replaced, and a password changed because it leaked signs in once
  more. (A reset link the artefact holds is not among them: the generation ends
  it, as it does a machine token.)
- **An invitation cancelled since is open again** until its week runs out:
  cancelling deletes it, so the artefact's copy returns with its link working,
  and whoever holds it (the stranger an address typo sent it to) can redeem it
  and be enrolled with what it carries, on the seat it names. While open it
  holds that seat: nobody else can be invited or created on it until it is
  cancelled again.
- **A permission taken away since is held again** (`admin` counting only on a
  node whose `api.auth.admin` serves it, which is Tier A, not in the artefact),
  and so is a **seat**: a person moved to another seat since is back on the old
  one, and a service account unbound since is bound again.

The restored estate cannot list any of these: its own trail
([`crewlet iam audit`](../reference/cli.md#crewlet-iam)) and every data node's
event log stop when the artefact was taken. Re-apply each from a record kept
**outside** the estate (your off-boarding and access-change records, or the
engine's logs if shipped off the host) with `crewlet iam remove`, `suspend`,
`grant`, `bind` (a person's move to another seat), `unbind` (a service
account's), `revoke-credential`, `reset-mfa` and `cancel-invite`. Removals
first: a removed person is the one the restore handed everything back to.
Anybody whose password changed since needs a new reset link
(`reset-password`), issued **after** `invalidate-all`: the generation ends an
earlier link, so it is `410 reset_spent` when its person opens it.

Somebody removed **before** the artefact was taken stays removed: its rows hold
their tombstone and none of their values, though its stream snapshot still holds
the identity log's records that wrote them if the trim had not passed them, and
the restored log trims them on its ordinary schedule. Somebody removed after it
is the first case above, and the reason a backup is what an erasure has to
outlast: until every backup taken before the trim passed a removed person's
records is deleted, whoever holds the keyring can read, and restore, the
person from it. See [what a
removal reaches](../concepts/identity-and-access.md#removing-somebody-erases-what-is-theirs-from-every-data-nodes-rows).

## What not to do

- **Do not copy the store's files while the engine runs.** A live WAL database
  copied mid-write is torn; there is no safe second opener. `crewlet backup`
  is the supported way to copy a running node: it asks the engine to copy its
  own database.
- **Do not treat a directory without a `manifest.json` as a backup.** It is an
  unfinished attempt, and `crewlet restore` refuses it.
- **Do not point `sqlite3`, Litestream, or any other SQLite tooling at the
  live file.** The format is SQLite's but the live coordination is not, and the
  engine does not support mixed-tool multi-process access. Reading a *cold
  copy* with `sqlite3` is fine; writing one is not a supported path back.
- **Do not restore a KV estate into a running fleet** (the epoch rewind
  above).
- **Do not back the keyring up beside the data it seals.**
- **Do not start a copy of a running company with its `api.auth.oidc`.** The
  backup holds what the issuer is asked again with about each sign-in, and an
  issuer that sees one asked with twice may end it: take the block out of the
  copy's `crewlet.yaml`.
- **Do not let a copy of a running company keep its files where that one does.**
  Each would remove what its own database doesn't name, and so what the other
  has stored since the backup. Once they notice each other [neither removes
  anything](../concepts/object-store.md#another-company-in-the-same-place), which
  a copy can't while the company is stopped. Make the copy with [`crewlet
  restore`](#restoring), under a `store.objects` that names another bucket or
  prefix, or none. One made of the disks or volumes keeps its files where the
  company does, whatever its own `crewlet.yaml` says, once [the whole fleet was
  told](node-settings.md#settings-of-the-whole-fleet) where they are.
- **Do not let a copy of a running company reach its apps.** The backup holds
  what an MCP server's sign-in and [an app's token that works
  once](../getting-started/configuration.md#connecting-an-installed-module) are
  renewed with, and the first of the two companies to renew one ends the
  other's: disconnect both in the copy before it has a network.

## Filesystem snapshots — the other online option

An **atomic** volume or filesystem snapshot (LVM, ZFS, btrfs, EBS) capturing
`store.path`, `store.replicated_path` (each with its `-wal`),
`<store.path>.engine-id` and `stream.store_dir` at one instant is a crash image:
restoring it recovers as after a power loss (WAL replay on the store, unacked
work redelivered from the mailboxes). A non-atomic copy of a live tree is **not**
this and gets no such guarantee.

Delete [`<store.path>.start`](#restoring-by-hand) from what you put back, before
its first start, and `<store.path>.engine-id` too where the copy will run
[beside the original](deployment.md#where-a-box-writes). With the company's files
in a bucket, such a copy [would keep its own there too](#what-not-to-do).

Treat snapshots as defense in depth: restoring one is crash recovery, the
least-proven surface of a pre-1.0 database engine, and the store's vendor
recommends independent backups. `crewlet backup` is the copy to trust
(verified when taken), and the cold runbook's restore exercises no recovery
code at all.
