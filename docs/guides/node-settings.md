# A Node's Settings

A node reads its settings from a file when its engine starts, `crewlet.yaml` or what `-config`
names, and holds to them until the next start. The [Configuration
Reference](../getting-started/configuration.md#tier-a) lists every one. This page is for whoever
changes one: how, which the whole fleet has one value of, and which take more than a restart.

What the company is made of (its agents, models and integrations) isn't in this file. It is
[the company's configuration](../concepts/configuration.md), and changing that restarts nothing.

## Changing a setting

In the dashboard, open the node under **Settings › Nodes** and press **Settings**. Put your changes
together there and press **Review changes**: the node says what they come to, and nothing is changed
before you confirm.

Or ask [Ask Crewlet](../concepts/assistant.md) for it in your own words. It prepares the change, and
its card shows what the node says that comes to before you approve it.

Or by command, from any machine that reaches one of the nodes:

```sh
crewlet fleet set node-b node.max_concurrent=4 logging.level=debug -wait
```

The node changes that in its file, leaves the rest as it was written, comments too, and
[restarts](fleet.md#restarting-or-draining-a-node): what holds a restart up holds up a change too.
It refuses what it wouldn't start with.

**It keeps the change once it is at work with it.** If it isn't within 10 minutes, or can't run
its engine, it goes back to the file it had. The node's page tells you which of the two it was, with
what went wrong, and so do `-wait` and, later, [`crewlet fleet
settings`](#seeing-what-a-node-runs-with).

With the command:

- **To see what a change would do**, add `-check`. Nothing is changed.
- **To take a setting out of the file**, give it `null`: `logging.level=null` puts it back at
  its default.
- **A list is given whole, as JSON**: `'node.roles=["seats"]'`. A map takes one key at a time,
  `node.labels.zone=eu`, or JSON where a key has a dot in it: `'node.labels={"example.com/zone": "eu"}'`.
- **A credential is given as the `${VAR}` that holds it**, never itself: single-quote it, or the
  shell fills it in.

**A node whose engine is down takes a change too**, through another node or at its own address
(`-api`). One that [can't run its engine](fleet.md#a-node-whose-engine-cant-run) starts it with the
change at once, which is how you put right a setting that it fails at. One that was
[stopped](fleet.md#stopping-a-node-and-starting-it-again) stays so, and tries the change once you
start it.

**A change of who gets in, or where, may need your word as well.** Where it moves `api.auth`,
`api.external_url`, `api.host`, `api.port` or `api.trusted_proxies` and no other node is known to
take requests, the node can't tell whether it shut everybody out. So 10 minutes after it is at work
with the change it goes back to the file it had, unless somebody who gets in has it keep that, with
**Keep them** on its page or by command:

```sh
crewlet fleet set node-b -keep
```

`-wait` does so for you once it gets in, which takes its token alone. To try a changed sign-in in
the browser first, leave it out.

It goes back by a [restart](fleet.md#restarting-or-draining-a-node), and what holds one up holds
this one up for 10 more minutes at most. Three things hold it for as long as they last: a start that
would fail, another node's [copy that lacks messages](deployment.md#a-member-whose-copy-is-short)
which this node's own copy holds and no third one's does, and copies of its own that it no longer writes and that are [known
to be the last whole ones](deployment.md#where-the-stopped-copies-may-be-the-last-whole-ones). A node
that has just come back from a crash holds it until it can be told whether its copies lack any, for
two minutes at most. Another crash holds it anew, but no longer than 4 minutes past those 10. Where
the copies can't be compared it goes then, and its log says that messages may be lost.

**An administrator may change most settings.** Who gets in to the node and at what address, what
the engine trusts, and where credentials or the company's data go take one who is signed in as
themselves, or a [token of the node's own file](../getting-started/configuration.md#tier-a): never
a person's machine token, or Ask Crewlet.

**The whole fleet should have some settings alike**: `api.external_url`,
`api.public.external_url`, `api.artifacts.external_url`, `api.auth.tokens`, `api.auth.oidc`,
`api.auth.limits.max_issuer_grace`, `artifacts.limits`, `platform_mail`,
`stream.tracker_retention.min_age`, `stream.tracker_retention.backup_max_age` and
`stream.tracker_retention.backup_floor`. Change one node, wait until it keeps the change, then
change the next. After a change of who gets in, sign in at the first one before that: nothing takes
back what shuts you out of every node.

### In the file itself

1. **Edit the file on the node** and check it: `crewlet validate crewlet.yaml`.
2. **Restart that node**, on its page in the dashboard or with
   `crewlet fleet restart node-b -wait`. One that couldn't start with the file [doesn't go
   down](fleet.md#restarting-or-draining-a-node).
3. **See what changed.** The start puts it in the event log as `node_changed` events, a
   credential masked.

Nothing puts the old file back here, so keep a copy.

**A `${VAR}` in the file is read from the environment `crewlet run` was started in**, which a
restart from the dashboard or by command keeps. After you add or change a variable, start
`crewlet run` itself again.

### Files beside it

While a change is tried, what the file held before lies beside it, in
`.crewlet.yaml@node-b.before-tried`. Leave it there: the node puts it back or takes it away.
`.crewlet.yaml@node-b.change` says what the last change was, and holds no setting's value.

The changed file is a new one, with the old one's owner, group and mode, and on Linux its access
list. A link to the file stays a link.

## Seeing what a node runs with

In the dashboard, open the node under **Settings › Nodes** and press **Settings**. Or by command, from
any machine that reaches one of the nodes:

```sh
crewlet fleet settings node-b
```

Both list every setting that somebody gave, its value, and whether the file, a flag or the
environment gives it. A flag wins over the file: for a setting that one gives, a change in the
file does nothing. **All settings** on the page, and `-all`, list what is at its default too.
Credentials are masked.

Both say what would keep Crewlet from changing the file, where something does:

- another tool writes it, or other nodes read it (below);
- the engine can't put another file in its place: the folder it is in is read only or isn't
  the engine's to write to, the file is another user's, or it is mounted into a container by
  itself and not with its folder;
- somebody edited it since the node started, so nobody knows yet whether a node starts with it.

A node whose engine is stopped or can't run answers too, with what its next start would run with.

## When another tool writes the file

Ansible or a Kubernetes operator writes the file anew the next time it runs, and what was
changed in between is gone. Have it write its own name into the file:

```yaml
node:
  managed_by: ansible
```

Crewlet then changes nothing in the file. It tells whoever asks for a change to make it there, and
writes out what to put in the file.

On Kubernetes, crewlet-operator writes it. Its [Engine
Settings](https://github.com/crewlet/crewlet-operator/blob/main/docs/reference/engine-settings.md)
says where each setting is given there.

## When nodes share a file

Nodes on one machine [may read one file](deployment.md#separate-processes-a-split-deployment). A
change in it is a change for all of them, so Crewlet makes none. They find each other by a small
file each keeps beside it, `.crewlet.yaml@node-b.lock`. It stays when the node is gone: leave it
there, and out of git.

## Settings of the whole fleet

Some settings have one value for all nodes, since they are about what the nodes keep together: the
streams, and the company's files. Changing one restarts nothing. In the dashboard they are under **Settings › Nodes**, on **Settings for
all nodes**. Or by command:

```sh
crewlet fleet set stream.replicas=3 -wait
```

| Setting | What it is |
|---|---|
| `stream.replicas` | In how many copies the broker keeps each stream, 1 to 5, at most one on each of its servers |
| `stream.event_retention_hours` | How long events are kept, 0.25 to 87,600 hours (ten years). Each node's [event log](../concepts/event-system.md) keeps its own 30 days whatever this says |
| `stream.tracker_log_max_bytes` and every other `stream.*_log_max_bytes` | How large [each log](retention.md#changing-a-logs-ceiling) may get |
| `store.objects.nats_max_bytes` | How large [the files' bucket](../concepts/object-store.md#its-byte-reservation) may get, for a company whose files are in the fleet's own store |
| `store.objects.backend`, and every setting under `store.objects.s3` | [Where the company's files are](../concepts/object-store.md#moving-the-files-to-a-bucket). They say it together, in one change, and it takes [a person who is there](#changing-a-setting) |

The fleet keeps the value, and a node with [`workers`](fleet.md#node-roles) brings the streams to it
while the company works: the copies of one stream after another, the smallest first. A stream that
something else changed is brought back. It [moves the files](../concepts/object-store.md#moving-the-files-to-a-bucket)
as well. `crewlet fleet settings` says what each setting is to be, what the streams have, where the files
are, and what they wait for, such as a node that is away. `null` takes the fleet's value back, and the
streams and the files stay as they are.

- **More copies than the broker has servers** are made once there are that many. A stream gets all of
  its copies or none. A node that is away gets its own once it is back, and holds up nobody else's.
- **After a server is gone for good, its streams go on with as many copies as there are others**, since
  the broker makes no new reader, such as the mailbox of an agent you hire, for a stream that asks for
  more. They get their copies back with the next server. Where nobody had set `stream.replicas`, Crewlet
  first sets it, in its own name, to what the streams had. For a fleet that stays smaller, set it to as
  many as it has.
- **A copy waits for room.** Each server that could get it has to keep a tenth of [what its broker may
  store](deployment.md#the-room-the-streams-volume-needs) free with it.
- **No copy is given up that may be the last whole one.** The broker keeps some without comparing
  them. So a stream keeps all of its copies until each one that could stay is known to hold
  everything, and no node with a copy finds it short. A node that is away holds this up only
  where nobody had compared its copy before. After its start, after two minutes cut off from another
  one, or once a copy that may be short has led, a node vouches for no copy of a mailbox until
  [its own was compared with the others](deployment.md#a-member-whose-copy-is-short), which takes
  half a minute at least. So a stream may keep its copies that much longer after a rolling restart,
  and for as long as one of a mailbox's copies is short.
- **No stream changes while one of its servers may store less than its streams may take**, as one may
  that started on a fuller volume. It would refuse the change for its own copy, and not open that copy
  at its next start. `crewlet fleet settings` names it: give it a larger volume, or more
  `stream.store_max_bytes` where you set that, and restart it.
- **Fewer copies than a node needs are refused.** One whose [`stream.sync`](deployment.md#what-an-acknowledged-publish-has-reached)
  is a time needs three, since a write may not be on its own disk yet.
- **A shorter time for events deletes the older ones at once**, dead letters among them, and nothing
  brings them back.
- **A size never deletes anything.** It is written with its unit, as `16GiB`. A larger one waits until
  each server with a copy has that much more room, and a smaller one until the log or bucket holds
  less than its alarm would be raised at.

`-check` says what a change would do, and changes nothing.

A node's own file says only what streams are made with, and where the files go, while nobody has set that
for the fleet, as at a company's first start. [A restore](backup.md#restoring) goes by it for the
store of the files and for a number of copies above one, and takes what says otherwise out of the fleet's
settings. A log or bucket is always made with the size in the file,
and gets the fleet's right after. A node whose file asks for more copies than the streams have, for
another time or size, or for another store of the files raises
[`fleet_setting_not_set`](../reference/alarms.md#every-alarm) with the command that sets it for the fleet.

## Settings that take more than a restart

Files have to move with them, every node has to change at once, or they were settled when a
stream or a bucket was made. A node that finds one changed alone refuses to start, starts empty,
or goes on as before.

| Setting | How it is changed |
|---|---|
| `store.path`, `store.replicated_path`, `stream.store_dir` | [Moving a node's files](#moving-a-nodes-files) |
| `node.id` | [Giving a node another id](#giving-a-node-another-id) |
| `node.roles`, where it gives the node `data` or takes it; `store.scratch` | [Nodes that hold no data](fleet.md#nodes-that-hold-no-data) |
| `stream.type`, `stream.url` | [An external NATS server](deployment.md#an-external-nats-server), and [From one node to several](fleet.md#from-one-node-to-several) for a company on the embedded one |
| `stream.cluster` | [Every node embeds a member of one cluster](deployment.md#every-node-embeds-a-member-of-one-cluster). A node that ran alone [refuses to start with it](fleet.md#from-one-node-to-several) |
| `stream.leaf` | [The broker: members and leaves](fleet.md#the-broker-members-and-leaves) |
| `coordination.type` | [What a fleet needs](fleet.md#what-a-fleet-needs) |
| `coordination.lease_ttl_seconds`, except on a node with `coordination.type: local` | [The lease TTL](../concepts/coordination.md#the-lease-ttl-bounds-seats-and-presence-only) |
| `secrets.keys`, `secrets.active_key_id` | [Changing the key in the file](../concepts/secret-store.md#changing-the-key-in-the-file) |
| `secrets.vault` | [Keeping the keyring in Vault](../concepts/secret-store.md#keeping-the-keyring-in-vault) |

## Moving a node's files

1. **End its `crewlet run`**, with SIGTERM or Ctrl+C, and wait until it is gone. `crewlet fleet
   stop` isn't enough: what answers for a stopped node still holds the store.
2. **Move the files**, all of them from this one stop:
   - the store, `store.path`, with every file whose name begins with its name (`-wal`,
     `.engine-id`, `.start` and others);
   - on a data node the replicated store, likewise: `store.replicated_path`, or
     `crewlet-replicated.db` beside the store;
   - on a member of the broker, the whole directory `stream.store_dir`.

   Snapshots, backups and caches lie in folders beside the store unless a setting places them,
   so moving the whole folder brings those too.
3. **Change the settings and start it.** Look first that every file is in its new place: a node
   that finds no store there starts with an empty one.

## Giving a node another id

What it takes depends on the broker, whose copies are placed by their members' ids.

- **A node that is a member of an embedded cluster** is another node under another id. [Remove the
  old one](fleet.md#removing-a-node), then start it under the new id
  with an empty store and an empty `stream.store_dir`: it copies what the others hold.
- **Any other node** keeps its files. End its `crewlet run`, change `node.id` and start it. Then,
  if it holds data, [evict](retention.md#eviction) the old id, which the logs would otherwise wait
  for. A seat [pinned to the node](fleet.md#placement) by its old id has to name the new one.
