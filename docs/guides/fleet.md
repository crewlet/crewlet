# Running a Fleet

One `crewlet run` is a whole company. You probably do not need more than one.
A single engine runs many concurrent turns (agent handlers are goroutines);
the ceiling is your model plans' and keys' rate limits and host memory (every
model call is a harness process). **Scale up before you scale out.**

Run a fleet when:

- **A node's failure is not acceptable downtime.** A second node takes over a
  dead one's seats within a lease TTL (45 s); a rolling deploy hands them over
  gracefully.
- **You need to terminate traffic separately from running agents.** An ingress
  node in a DMZ, agents on a private host.
- **Some seats have to run somewhere specific.** A network zone, a filesystem
  or a GPU that only one host has.

It is not a throughput lever: `node.max_concurrent` is per process, so N nodes
is N × that ceiling. Size it per node.

**One thing divides by itself.** Above 10 000 indexed documents a fleet splits
the knowledge search's 64 buckets between its live data nodes, so each scans a
share. Nothing is configured or rebuilt; adding a data node divides the buckets
again on the next search, and an answer a node did not come back for is
labelled partial rather than silently short. See [Search](search.md).

## What a fleet needs

**No coordination service.** The seat leases and the fleet's shared records
(token counter, completion ledger, delivery dedupe, meets, scheduled-fire
claims, executors' records) are in a KV on the **stream's own NATS broker**, on
every topology, over the queue's own connection on an external cluster and over
a second connection to the same server on an embedded one; the node's holds
ride a lease connection of their own on both. Every one of them is watched: the
NATS client closing any for good stops the engine, to be
[started again](../reference/cli.md#when-the-engine-fails).

**One stream every node can reach.** An embedded server that is told of no other
serves its own node alone, so two nodes started side by side are two private
brokers, sharing neither stream nor coordination bucket, and nothing says so.
Either:

- cluster the embedded servers: the same `stream.cluster.name` on every node,
  a `stream.cluster.port` to route on, and the other members' route URLs in
  `stream.cluster.peers`; or
- point all at an external cluster with `stream.type: nats` and `stream.url`.
  Its servers must all set `max_payload: 8MB` (events and node answers may be
  that large; company files cross in 128 KiB messages) and lift
  [the consumer limit](deployment.md#the-consumer-limit-every-server-must-lift).
  Refused at connect, by name: a server at nats-server's 1 MiB
  default, one whose `jetstream { limits { duplicate_window } }` is below the
  events' and dead letters' 15 minutes, and one that authenticates nobody (every node must
  present a credential it checks;
  [An external NATS server](deployment.md#an-external-nats-server)).

It is the same client code either way. The choice is strictly either/or:
`stream.cluster` configures the embedded server's own membership, so writing
one against `stream.type: nats` is refused.

**`stream.replicas: 3` on a clustered fleet.** A publish is then a quorum
commit before it returns: "published" means "survives losing this node".
**It does not cover a lost disk or site while the members share one host**:
replicas on one machine survive its process, not its hardware, and the engine
cannot tell whether your hosts are separate failure domains, so it does not
claim they are. Failure matrix: [Replication](replication.md).

Tier A refuses `replicas` above 1 when no peers are configured. Expect a boot
to pause the first time a cluster forms: a member waits for the metadata group
to elect a leader before provisioning (about eight seconds on a quiet
three-member cluster, up to sixty), because creating a replicated stream
against a leaderless group blocks rather than failing. It waits until that
leader **answers it**, not until the member believes itself caught up, since a
create sent to a leaderless group is dropped, not refused. If the other members have not
arrived, the stream cannot be placed and the node says so
(`jetstream_stream_awaiting_peers`) while it retries inside the per-create
provisioning deadline: **two minutes** on a member with peers, thirty seconds
on a solo node (the two creates differ underneath). A new reader of a stream waits
in the same way for the servers that keep it (`jetstream_consumer_awaiting_peers`). See
[Deployment](deployment.md#a-clustered-node-is-given-longer-to-create-them).

**A member restarts beside a lost one.** Making the fleet's streams takes every
member their copies go to; once they stand, a start needs a majority. A member
that finds one waits five more seconds for the others, then starts without them
and says which it reached (`jetstream_member_unreached`). It waits for each
stream it holds to have a leader too, since its own restart may have taken their
majority away and they elect one again within ten seconds. What waits for the
lost member, or for one in its place, is a start that has a stream to add, as an
upgrade may.

**Credentials go through a node that is running.** The
[secret store](../concepts/secret-store.md#which-store-the-cli-writes) is on
the KV and nowhere else, so `crewlet
secrets set` against a live node reaches every node, through that node's
authenticated API: the coordination broker is inside the engine's process with
no address a command is given, and a second broker on its store directory is
refused. With this node's engine **stopped**, the command reaches the store
itself where it can: a lone member (one whose other nodes are its leaves)
starts its own broker on `stream.store_dir`, with no listener, and stops it
again; a node on an external broker dials it. A **cluster member** cannot
(started alone it never reaches quorum, and beside running peers it would
rejoin the cluster as this node for one command), so it is refused and told to
name a running member with `-api URL`, or to start its engine and re-run. Rotate on a live fleet through a running node: that write is stamped with
the authenticating credential and logged on the node; a direct one records only
the shell's user.
`-secret-store` on `crewlet llm export` follows the same rule, and both take
`-api URL`. The process environment remains the fallback every node resolves
from, so a platform secret projected as env still works.

**A `seats` node runs its seats' models, so it needs their harnesses.**
A [`providers.llm` entry](../concepts/llm-backends.md) is a harness the node
holding the seat starts, and its login lives in a state directory on that
node's own disk. Install a harness on every `seats` node that should run agents
on it, and sign it in there: a node without it [takes none of
them](#what-an-agent-needs-of-its-node). The sign-ins that reach every node at once travel through the secret
store: a headless token (`crewlet llm login <key>
-capture-token` writes it into the store every node reads), an
`auth.mode: api-key` entry's key, or a credential bundle (`crewlet llm export`,
set as `auth.credential_bundle` or `CREWLET_LLM_CLI_<KEY>_CREDENTIALS`), which
each node restores into an empty credential directory when it builds the
company. A plain `crewlet llm login` signs in only the host it ran on. A
`seats` node holds no data, and a cluster member whose engine is stopped cannot
reach the store alone, so `crewlet llm` on either names a running node that
holds data with `-api URL` (stored values are read through it, a captured token
is stored there), with one of Tier A's tokens in `CREWLET_API_TOKEN`. See
[LLM Backends § Authentication](../concepts/llm-backends.md#authentication).

**One address that every node's boxes reach.** Every agent seat's executor is its
harness run in a box, which calls the seat's tools back over the [tool
bridge](../concepts/code-sandbox.md#the-tool-bridge--a-seats-own-tools-from-inside-a-box):
whichever node a call lands on relays it over the broker to the node holding the
seat. A `direct` box dials its own node's listener on loopback wherever that node
binds `api.port`. Every other box dials the fleet's own address,
`api.public.external_url` where the ingress nodes have a public listener, else
`api.external_url`. So give every node the same one, an `ingress` node's or that of a
load balancer in front of several. Each node asks there first, and has one of its
containers try it. Where its boxes don't get there it starts no run in them, says so
(`executor_bridge_unreachable`, and on **Settings › Nodes**), and leaves those agents
to the nodes that can run them. If boxes need another address on some node's network,
name it in that node's `CREWLET_MCP_BRIDGE_URL` ([Local
sandboxes](../concepts/code-sandbox.md#local-sandboxes)).

**One keyring on every node.** Every node holds the same `secrets.keys`: it
opens [the fleet's own keys](../concepts/secret-store.md#the-files-keys-and-the-fleets-own),
which everything is signed and sealed under, and an embedded fleet's broker
admits a route or leaf link only on a key derived from it, so a node on another
keyring is refused by every member it dials
([The broker: members and leaves](#the-broker-members-and-leaves)).

**And one `api.external_url` on every node that serves the API.** A browser
behind a load balancer signs in on whichever node it reaches and presents that
cookie to every other. Each node verifies it under the fleet keyring and
resolves it against its own copy of the identity directory (a node serving the
API holds `data`), which reaches it only through the identity log. So a node
that has not yet applied a sign-in serves that cookie's reads and holds its
first write for up to five seconds while it catches up, and never answers `401`
in between, which a browser would read as "signed out" and discard a good
cookie (the whole table is in
[Identity and Access](../concepts/identity-and-access.md#validation-is-three-valued-twice)).
A sign-out everywhere made on one node is refused on every other from the
moment each applies it. `api.external_url` is the address the load balancer
answers on, the same on every node: it names the cookie and is the only
`Origin` a write or live-socket handshake carrying that cookie is accepted
from.

**One node or three, never two.** Two embedded members have no quorum
without each other, so the fleet stops serving when either restarts, and a
rolling upgrade restarts them one at a time. Tier A refuses a two-member config
by name, counting the **stream's** members: the KV lives on the stream's
broker, so the coordination quorum *is* the stream cluster's.

**`stream.cluster.peers` lists the *other* members**: the members are this node
plus the entries in its list, which is what that rule and the one allowing at
most one copy per member count. Each entry is a route URL with a host and port
(`nats://node-b.internal:6222`); one the embedded server could not dial is
refused. An entry **recognisably this node's own route** is not counted: same host and
port as this node's route listener (`cluster.host` with `cluster.port`, when
bound to one address) or its `cluster.advertise` address (whose bare host keeps
`cluster.port`), scheme ignored, host compared case-insensitively and IPs in
canonical form. An entry repeating one already listed is not counted twice.
`crewlet validate` warns naming every entry it discounted. It **cannot**
recognise another name for this host (a DNS alias, `localhost` for an
advertised `10.0.0.11`, or any entry at all when the route listener binds every
interface and advertises nothing); such an entry is counted as a member it is
not, so a two-node fleet written that way passes as three. Leave this node out
of its own list. A list naming *only* this node is refused: a member that seeds
a cluster lists no peers.

**A distinct, stable id per node.** `node.id` in the Tier A file, or
`CREWLET_NODE_ID` (how an orchestrator injects a pod name without templating
the config). Nodes sharing an id miscount the fleet; on clustered embedded servers
NATS also rejects a route from a server whose name it knows (the id is the
member's server name). The id is *refused* rather than generated when
clustering: JetStream places replicas by server name, so a name minted at boot
makes every restart a new peer, orphaning the old one's replicas.

**The schema, applied first.** [`crewlet migrate`](../reference/cli.md#crewlet-migrate)
before starting any node.

## The broker: members and leaves

A node's **broker kind** is how its broker takes part in the fleet's. It comes
from the node's `stream` block, never from its roles:

| Broker kind | The `stream` block that makes it | What its broker does |
|---|---|---|
| `member` | embedded, with no `stream.leaf.urls` | Runs JetStream in the process, holds stream replicas, votes in the metadata group that places every stream and consumer |
| `leaf` | embedded, with `stream.leaf.urls` | Runs with JetStream off and reaches the members' across a leaf link. Holds nothing, votes in nothing |
| `client` | `stream.type: nats` | A plain client of an external cluster somebody else runs |

Every node advertises its kind on its presence lease, beside roles and labels;
**Settings › Nodes** and `crewlet fleet broker list` show it. A kind this build
does not know (a newer build's) shows as `unknown` and is counted as a member
wherever that is the safe reading.

**The broker is a fixed few members.** Three survive one member lost; five
survive two, and five is recommended for a fleet whose company runs Worklet at
scale. **The logs survive what their copies do, not what the members do**: with
five members and `stream.replicas: 3`, two stopped members can be two of one log's
three, and that log takes no write until one is back. To survive any two lost,
keep five copies (`crewlet fleet set stream.replicas=5 -wait`), which costs five
times each byte in disk. No stream keeps more than five copies (JetStream's
ceiling), so a sixth member holds no copy anybody asked for and only adds a voter
every election and create waits on. `crewlet validate` warns about a peer list
naming more than four other members, and so does every start of such a member, as
`config_advisory`. **Beyond five, grow by adding leaves, not members.**

**A node can start while a stream has no leader, except for a few.** Beside a log
without one it starts too, and serves nothing of that log until it has one again.
Where it has to ask that log's leader something, the start ends (below the table).
Of the other streams, these matter to a start once nobody leads them any more:

| Without a leader | A node that starts |
|---|---|
| `CREWLET_NOTIFICATIONS`, `CREWLET_CUSTODY`, `crewlet_config`, `crewlet_duties`, `crewlet_epochs`, `crewlet_statelog_positions` | ends with an error, within about two minutes. Start it again once the stream has a leader |
| `crewlet_sandbox_runs` | ends with an error after more than five minutes. `/health` answers `503` until then, so a shorter startup probe ends it sooner |
| `crewlet_secrets` | waits, and goes on by itself. Meanwhile `/health` answers `200` and `/ready` `503`, and each try logs `secret_store_unreadable` with `no company is built until the secret store answers` |
| `crewlet_leases` | starts, and takes no seats |

**A log without a leader ends a start that has to ask it what only a leader
answers.** The error names the log. That is so for any log where no member that
keeps it runs, as where `stream.replicas` is 1 and that member is down. For every
log but the usage one it is also so where:

- the node needs a peer's snapshot for any of its logs, as after a trim passed it,
  and has rows of the log without a leader: it first asks whether that log lost
  any of them
- a peer's row in `statelog_positions` can't be read, or stands at a later
  generation of the log than any rows this node has
- the trim's row for the log is [damaged](retention.md#an-unreadable-trim-floor)
- this node's own checkpoint row for the log can't be read

**A member of a fleet persists.** A member that names a cluster, lists peers or
opens a leaf listener holds the fleet's streams for every node reaching it
(every seat's mailbox, every tracker, knowledge-base and chat record, every
coordination bucket), so Tier A requires `stream.store_dir` on it whatever its
roles: in memory it loses all of them at its next restart.

**Which roles pair with which broker.** A node without `data` joins an
embedded fleet as a leaf; a node with `data` is a member (or a client of an
external cluster). Three pairings are **refused**, each refusal naming both
ways out: a data node on a leaf, a broker member that holds no data, and
`ingress`, `mail` or `workers` on a node without `data`. Every data node holds the
whole estate as a broker member; a node without data reaches it through one.

**The broker admits only the fleet's own nodes.** A member's route port and
leaf listener admit only a route or leaf link presenting a key derived from
`secrets.keys` (every key of the keyring accepted, the active one presented).
A node on another keyring is refused, counted in
`crewlet.broker.peer.refusals` and named by key in the members'
`broker_peer_refused` lines; a leaf a member turns away fails its boot naming
the key it presented. Changing the key moves the broker with no step of its
own. Every link between two nodes is encrypted, and made only with a node that
proves it holds the same key
([The fleet's broker admits only its own nodes](deployment.md#the-fleets-broker-admits-only-its-own-nodes)).
A leaf that joins [at the dashboard's address](satellite-nodes.md#1-give-the-satellite-a-tier-a-config)
needs neither port.

### Growing from one node to three

**A company that runs on one node goes down with it. On three, any one of them can be
down and the company works on.** Two are no step on the way: neither can change anything
without the other.

1. [Add two servers](adding-a-server.md). They run agents from then on.
2. Let the three reach each other at TCP port 6222, and nobody else. A server that only
   runs agents needs no open port. One that keeps the data does, since every change is
   copied to the others.
3. See what it comes to. Nothing is done yet:

   ```sh
   crewlet fleet grow node-b node-c
   ```

   The three try every way between them, and the command names each one that is shut, and
   whatever else is in the way. In the dashboard it's **Settings › Nodes › Keep it on three
   servers**, which shows the same before anything is done.
4. Begin, with the node that keeps the data now:

   ```sh
   crewlet fleet grow node-b node-c -confirm node-a
   ```

**The company stands still once, while its data moves**: about a minute for each GB. What
happens, in order:

1. The two new ones finish their agents' work and get ready for the data. The company
   works on.
2. The first node finishes its agents' work and goes down. It takes a last backup, and
   puts that onto all three. Its address says so meanwhile.
3. All three come back, each with everything.

`crewlet fleet growth` says how far it is, and `-stop` calls it off until the first node
goes down. **Settings › Nodes** has both too.

**Where something fails before all the data is there, the company goes on as it was**, on
the one node, and says why. Each server keeps the place that its data was in for a week,
under the old name. A node that is started again on the way, as by a power cut, goes on
where it was.

**What stays as it was:**

- The dashboard and every webhook still arrive at the first node alone. While that is
  away, the agents work on and nobody reaches the dashboard. To change that, give another
  node [the role `ingress`](#node-roles) and put a load balancer before the two.
- A server that only runs agents goes on as it did. It is linked to the first node, and
  waits while that is away.

Each of the three has to run under [`crewlet run`](../reference/cli.md#crewlet-run), and
Crewlet has to be allowed to [change its settings file](node-settings.md#changing-a-setting).
On Kubernetes, [crewlet-operator](https://github.com/crewlet/crewlet-operator) decides how
many pods keep the data.

### From one node to several

This is the way by hand, as for a node that is all that is left of its cluster, or for more
than three. From one node to three, [Crewlet does it](#growing-from-one-node-to-three).

**The embedded broker of a node that ran alone can't become a member of a cluster
with what it holds.** A cluster goes by its own list of streams, which knows none
of them: it would delete them, or make empty ones in their place. So a node that
last ran alone, and has streams in its `stream.store_dir`, doesn't start with
`stream.cluster` set. It says so and changes nothing. Take the block out again,
and it goes on as before.

**A member that ran alone meanwhile doesn't start in its cluster either**: what it
did alone would stand in its copies where the others have something else. **Where it
is all that is left of that cluster**, it has the only copy of the company, and new
servers beside it hold nothing to copy: it goes the way of a company on one node,
below. To have it back while its cluster still runs:

1. While it still runs alone, copy out by hand what somebody needs of what it did
   alone: nothing brings that into the others' logs.
2. Stop it. Give it a new `stream.store_dir` and a new `store.replicated_path`, and
   leave `store.path` as it is: its [own history](backup.md#what-state-exists-and-where)
   is there alone. Keep the old ones, which alone have what it did alone.
3. Start it as a member. It copies what the others hold.
4. If it wrote to a log while it was alone, it remembers records that the others don't
   have, and [asks about each such log](retention.md#a-log-that-ends-before-what-this-node-had-read)
   before it serves it. `crewlet retention status` there names them, and `crewlet
   retention reanchor -stream <log> -discard` answers one. **That gives up for good
   what was written to this log on it alone**: on the tracker's the tasks, on the
   chat's the messages, on the code log the pushes.

A company on one node, or on the last one of a cluster, moves to several by its backup:

1. **On the last one of a cluster only**: start it alone, without `stream.cluster` and
   with `stream.replicas: 1`. Its broker makes each log anew there, so it serves none of
   them at first. `crewlet retention status` names them, and `crewlet retention reanchor
   -stream <log>` [says how each goes on](retention.md#re-anchoring-a-recreated-or-restored-log)
   from what this node had read. Do that for every log before the backup. The tasks and
   the chat are served again then, and the files and the messages that still wait for an
   agent are kept.
2. [Back the node up](backup.md) and stop it right after: what the company does
   later isn't in the backup.
3. [Restore the backup onto all servers of the new cluster](backup.md#restoring-onto-a-cluster)
   at once, on new directories. Each stream has its copies from the start.

The old files stay as they are, and with the old Tier A the node still starts on them.
Never run both: they are the same company twice.

**Onto an external NATS server** instead, once the backup is made:

1. Set up [the server or cluster](deployment.md#an-external-nats-server).
2. In the node's Tier A, point `stream` at the server, take `stream.store_dir` out and
   give the node a new `store.path`. For a cluster, set `stream.replicas: 3` too: each
   stream has its copies from the start.
3. [Restore the backup](backup.md#restoring) on that node and start it.
4. Start the other nodes, each with an id of its own, an empty database and the
   same `secrets.keys` and `stream.replicas`. They take the company from the first.

**Changing `stream.type` alone doesn't move the company either.** The streams stay
in `stream.store_dir`, and the external server has none of them.

A new company that is to run on three embedded members starts with all three.

### A new member counts once the group has taken it in

A new fleet's metadata group doesn't begin with every member in it. The nodes
elect a leader among those that found each other, and it takes the rest in one
by one. Until then a majority is made of the members the group counts, not of
the nodes that run. So a node's start waits until the group's leader counts it,
ten seconds at most, and once every node of a new fleet is ready one of them
may be stopped or restarted.

Where the group hasn't taken a node in by then, the start goes on and the log
says so: `jetstream_member_uncounted`, or `jetstream_member_count_unread` where
no leader answered, which doesn't say that the node isn't counted. Stop no other
node while [`crewlet fleet broker list`](../reference/cli.md#crewlet-fleet-broker-list)
shows one as **NOT COUNTED**. A node that somebody
[took out](#a-member-that-is-gone-for-good) and had back is taken in again about
five minutes after it was taken out.

**A fleet left without a leader this way** has most of its nodes running, and
each start ends saying that the node's embedded server `is not ready to serve`
its streams. Start the stopped node again, with the data it had: the group
counts it, so it has its majority back and takes the others in. Start no other
node in its place, and not this one without its data: in a fleet of three, either
can make a group with the node that was never counted, and the node that ran on
can't join that one with the store it has.

### A member that is gone for good

Two records say who the members are and can disagree: the presence leases, and
the metadata group's own list of voters. A member whose host died loses its
presence within a lease TTL, but the group keeps counting it in every election
and create until it is removed, so a three-member fleet that lost two has no
quorum to create anything with, and nothing on the presence side says why.

```
crewlet fleet broker list
```

puts what each node advertises beside how the group counts it, and names every
disagreement: a **dead member** (a voter no live node is, or whose node came
back as a leaf or a client), a node advertising a member the group does not
count, and a node that does not say. A node that is starting, or that
[restarts or is drained](#restarting-or-draining-a-node), is none of them, and is
listed as away; one that [somebody stopped](#stopping-a-node-and-starting-it-again) is a
dead member until it is started. Once a dead member is not coming back, [remove its node](#removing-a-node), which
takes it out of the group too.

The group counts a voter by its raft **peer id**, derived from its node id, and
a member hears another's *name* only from that server itself. So once the
survivors have restarted since the member died (a rolling upgrade does it),
none can name it: `list` shows it as `(name unknown)` with its peer id. Where
you no longer know which node it was, take that one voter out, by the peer id
`list` shows:

```
crewlet fleet broker remove -peer 9iReXzcw -confirm 9iReXzcw
```

The node you ask forwards the removal to a live member, never the one being
removed (a member cannot see itself dropped). It is refused while the voter's
node still holds a live presence lease **as a member**, or is away: a running
member taken out of the group stores and answers nothing until its next start.
`-force` overrides that for a member wedged in a way that still renews its
lease, but never takes out one that the others need: of three with one down,
the one that is down goes first. A node that came back as a **leaf** or **client** under the voter's name
is removed without `-force`: its broker never rejoins. The dead member is often
the group's **leader**, and only a leader answers a membership change, so the
removal asks again while the survivors elect another, and returns
once the member carrying it no longer counts the dead one. The whole removal is
bounded by one wait (two minutes and eleven seconds). Where nobody answers as
leader for ten seconds before it is asked for, nothing is removed: ask again,
and where it stays so the group is without quorum and cannot change its own
membership, so bring enough members back first. A carrying member that goes
silent ends it as an outcome nobody knows, so read `list` before asking again.
A member carries each signed removal once: it takes each request's id once,
and the removal names the member as it runs now, so a copy replayed later
removes nothing, even after that member restarts and the voter has rejoined.
A member that was taken out and starts again follows the group at once, and
gets a vote and copies five minutes after it was taken out, at the earliest.
On the dashboard the **Broker members** panel (**Settings › Nodes**) offers
**Remove the node** for a dead member, and **Remove from the group** for one that
no node can be named for.

**Where too few are left for a majority and none comes back**, the company goes on
[on the last one alone](#from-one-node-to-several), or from its backup, for which [one
server is enough](backup.md#restoring-a-fleet-onto-one-server). It has to be a backup
from before the loss: none can be taken while no server leads the others, and what was
written since is only on the servers that are left. Where several are, one goes on and the
others stay stopped: they would be the same company twice.

## Node roles

Every process declares what it is willing to do. The default is all six, the
single-node deployment.

```yaml
# Tier A, per node
node:
  id: "${CREWLET_NODE_ID}"
  roles: [data, gitlet, ingress, mail, seats, workers]   # the default; omit the key
```

| Role | What it does |
|---|---|
| `data` | Keeps the company's durable state on this node's disk: a full copy of the replicated estate (the tracker, the knowledge base, chat, the identity directory, the usage days, the artifacts, their datastores, Ask Crewlet's conversations, the seats' executor sessions and access history, Gitlet's repositories, the atlas, the Advisor's findings and the agents' emails) and the event log. The company's files are not under it: they are in the [object store](../concepts/object-store.md), which on the default `nats` backend is a stream the broker's members keep. The one role that is a promise about the **disk** rather than about work — see [Nodes that hold no data](#nodes-that-hold-no-data). It says nothing about the broker, which is the node's [broker kind](#the-broker-members-and-leaves) |
| `gitlet` | Serves the company's git repositories, where the company sets [`code.backend: gitlet`](../concepts/gitlet.md): a disposable [cache](../concepts/gitlet.md#the-cache-on-a-gitlet-node) of them on this node's disk, sized by its Tier A [`gitlet` block](../concepts/configuration.md#gitlet), and git itself run for their clones, fetches and pushes. Needs `ingress`, whose listener its routes are served on — and so, in this release, `data` too. Does nothing for a company that hosts no code |
| `ingress` | Serves the HTTP API: webhooks from every integration, the dashboard, the REST endpoints, and the tool bridge (`/mcp/{token}`) every seat's executor reaches its tools through from its box, which relays each call to the node holding the run's seat (see [What a fleet needs](#what-a-fleet-needs)). A node without it serves the network only its [probes](../reference/api-endpoints.md#probes-on-a-node-without-ingress) on `api.port` |
| `mail` | Makes the node a [mail server](deployment.md#a-mail-server): it takes the [agents' email](../concepts/email.md) from other mail servers, on a port of its own, and sends what agents write. Needs `data`, since it says that it has taken an email only once its own copy holds it. Does nothing for a company without email |
| `seats` | Claims seat leases, spawns the agents, consumes their inboxes, runs turns. Answers its own seats' executor runs' tool calls — relayed to it over the broker by whichever `ingress` node a box's call reached, or, for a `direct` box, taken on its own listener on loopback, which a node without `ingress` serves on `api.port` to its own host alone — because a bridged session lives in the process holding the seat |
| `workers` | The company-wide [singleton duties](../concepts/seat-ownership.md#singleton-duties): the scheduler tick, the maintenance sweep (retention, removed-seat mailbox retirement, and forgetting the chat read state and Home board of a human seat the company no longer has), the state-log trim, the object store's collector, the storage count, the fleet settings duty, the node removal duty, the files' move, the key renewal, the identity sweep, the trash reaper, Chatlet's message horizon, the code-retention duty, the box meter, the machine history, the delegated decisions sweep, the launch-node watch, the integration reconcile loop, the atlas collect duty, and the atlas wake duty on one lease |

Roles decide what a node serves and which duties it holds. Only `data` decides
**which state logs it applies**: a data node applies all fourteen (the
tracker, the knowledge base, the identity directory, the usage history, the
artifacts, their datastores, Ask Crewlet's conversations, chat, the seats'
executor sessions, Gitlet, the seats' access history, the atlas, the
Advisor's findings and the agents' emails), whatever its other roles and whether or not a
company has been published. A node without `data` applies none. So every data
node holds your people, the verifiers of their credentials and their sessions,
and decides a sign-in from its own rows with nothing cached; a seats-only
satellite holds none of it and reads who holds each seat from a data node. See
[what a satellite holds](satellite-nodes.md#what-a-satellite-holds) for what
that means for its host.

A role is subtracted from **this node, not from the company**. A fleet can end
up with a whole job done by nobody while no node's config is wrong, and every
symptom is an absence: nothing fires on a schedule, no webhook arrives, and no
node that left for good has its runs judged gone. Nothing raises. So the engine checks the shape against live
node presence and logs `fleet_role_unmanned` when a role has nobody doing it,
and `fleet_role_manned` when it comes back.

`gitlet` and `mail` are the two roles a company may not need: `gitlet` is reported
unmanned only where the company sets `code.backend: gitlet`, and `mail` only where
it has [email](../concepts/email.md) on. A role that stops being needed while nobody
held it is logged once as `fleet_role_unneeded`, never as a node coming back.

**Which nodes to give `gitlet`.** Every ingress node a load balancer sends `/git/`
to. A node that **lists** its roles serves git only if the list names it (a
fleet that wrote `[data, ingress, …]` before it hosted code serves none until
it does). A node that declares no roles has every role, so a fleet that never
wrote `node.roles` gives every node a cache, and each syncs each repository it
is asked for: correct, but a cold sync of every repository on every node. Route
`/git/<name>` by repository (a balancer hashing the path to a node, with the
next in line when it is down) to keep each repository warm on one or two nodes.
See [Deployment](deployment.md#gitlet) and
[Scaling Out](../concepts/scaling.md#gitlet-nodes).

A node that does not run seats is also excluded from the denominator its peers
divide seats by; counting an ingress-only node would strand the difference.

### Nodes that hold no data

A node without `data` keeps nothing the fleet needs to outlive it. Its store is
**scratch**: deleted at every boot, opened with no copy of the replicated
estate. The boxes it keeps for their conversations' next turns, and their
records, are under its [box root](deployment.md#where-a-box-writes), not in
that store. On an embedded stream its broker joins the fleet as a **leaf** of the
members': no JetStream, no replica, no vote in any quorum. It suits a small,
disposable agent host; [Running One Agent Somewhere Else](satellite-nodes.md)
walks through one.

It can run `seats` alone. `ingress`, `mail` and `workers` read and write a node's
own copy of the estate directly (the API's retention report, capacity, reanchor,
eviction and backup surfaces, the emails a mail server takes, the scheduler, the
trim), so Tier A refuses each without `data`, naming the field and why. The API's tracker,
knowledge-base and chat routes and the operator's MCP do not need a local copy:
they go through the router a seat's tools use, so a data node whose copy of
those is out of service answers its operator from a peer's copy. A stateless
node's seats use the same tools as a data node's, each asking a data node over
the broker:

- **Reads and writes** go to any data node (every one holds the whole estate),
  picked by the asking node, moving to the next if it does not answer or ran
  nothing. The exception is a knowledge-base or chat write whose caller named
  no operation: a repeat could not be collapsed, so it is reported as unknown
  rather than sent twice (a seat's own writes always carry one). A data node's
  own seats use the same router and are answered from its own copy
  ([how a request reaches the estate](../concepts/scaling.md#how-a-request-reaches-the-estate)).
- **Who holds each seat is read from a data node too.** Which person the
  identity directory binds to each human seat (what attributes an inbound chat
  message, and what a lead's tool resolves a colleague's login to) is an estate
  read floored on the identity log and re-read every thirty seconds. Until the
  node has read it once, its human seats are withheld from routing rather than
  routed by the org chart alone.
- **Its seats' executor sessions are recorded through a data node.** The
  engine's record of what each seat's box did (the session it leaves, how its
  turn ended), and the next launch's read of the conversation it continues, go
  to the [executor log](../concepts/conversation-sessions.md#where-a-session-lives)
  through the same router. These writes are the engine's alone; no tool or
  person can make one.
- **Its own writes are visible to its next read** on whichever data node
  answers: every request carries the furthest position the node has been told
  landed, and a data node that has not applied that far says so rather than
  answer from before it. When no data node can serve the call, the tool fails
  naming the estate nobody served.
- **Its audit trail is kept by a data node.** What it publishes about its turns
  goes to a data node's event log, where `GET /events` on that node shows it.
- **Its files go straight to the object store.** Bytes travel to and from the
  one [object store](../concepts/object-store.md) the fleet shares (the
  broker's bucket across its leaf link, or the S3 bucket directly), so it needs
  to reach that store as every other node does; none are kept on the stateless
  node.
- **It is never counted as a copy.** The trim waits on data nodes' positions
  only, and the search fan-out divides its buckets between data nodes only (a
  stateless node publishes to no state log).

Seat admission on a stateless node asks a data node whether its copies of the
tracker, the knowledge base and chat are level with their logs, so it claims no
seat until they are. While no data node answers, its seats' tracker, knowledge
and chat tools fail saying so, and `fleet_role_unmanned` names `data` if no
live node holds it.

A stateless node joins at the address you open the dashboard at, or at a leaf
listener that members open (`stream.leaf.port`)
([how](satellite-nodes.md#1-give-the-satellite-a-tier-a-config)). The leases it
holds are the fleet's, reached over the same link.

### How `workers` is enforced

Two independent things decide who runs a singleton duty, and both are needed:

- **The `worker:{duty}` lease** decides *which* node among the ones asking.
  Without it, two willing nodes both run the sweep.
- **The `workers` role** decides *whether this node asks at all*. Without it, a
  node configured `roles: [seats]` competes for every duty and wins some.

A node without the role **refuses** the duty rather than abstaining from the
claim: internally "no duty gate" means "there is no fleet, so this is always
mine", so an ingress-only node that abstained would run every duty. The
refusal is silent, because the node is doing what it was told.

**A `worker:` lease is not always a duty**, and one deliberately ignores the
role. `worker:setup-provision-<kind>` is mutual exclusion around provisioning
*one integration*, taken by whoever writes at that surface (an operator's pass
from the dashboard, a tick of the reconcile loop, a disconnect's teardown). It
is work a node has been asked to do, at whichever node serves the API, so
refusing it on the role would make it impossible: on `-roles data,ingress`
every Connect would answer *"another pass for this integration is running"* and
every Disconnect *"being provisioned right now; try again in a moment"*,
permanently. It gates on the coordination store alone.

**The integration reconcile loop has a third gate**, which the other duties do
not: it declines while this node's [config posture](../concepts/control-plane.md)
is `shed` or `stuck`, since every reconciler reads the live company document
and a node the fleet has moved past would converge third-party apps to a
replaced revision. It declines *before* claiming, so its lease lapses and a
peer on the current revision takes the loop over, and it logs
`integration_reconcile_shed` on the way in: the one refusal here that is not
silent, because a stalled reconcile loop looks like a converged company.

That gate is deliberately **not** applied to every duty. Roles and posture are
decided by subsystems that do not consult each other: a peer counted healthy by
the posture rule may be ingress-only and never claim a singleton. Gate them all
and an `ingress` + `seats,workers` fleet whose worker node fails one apply ends
with *no* node running *any* duty, with `/ready` green on the survivor and
nothing logged.

### Common shapes

```yaml
# Three interchangeable nodes. Simplest fleet there is.
node: {id: "${CREWLET_NODE_ID}"}          # all roles, on each
```

```yaml
# Ingress split out: two ingress nodes behind a load balancer, three
# running the seats and the duties. Every node runs the engine, so the
# ingress nodes hold the stream and a store of their own like the rest.
# api.external_url is the load balancer's address on every one, and a
# container box dials it for its seat's tools and its git. A seats node's
# own direct boxes dial its api.port on loopback instead.
# The ingress nodes serve git too, where the company hosts code.
node: {id: "${CREWLET_NODE_ID}", roles: [data, gitlet, ingress]}
node: {id: "${CREWLET_NODE_ID}", roles: [data, seats, workers]}
```

```yaml
# A satellite: agents only, no duties, no inbound traffic, and no data —
# a scratch store and a leaf of the members' broker (see the satellite
# guide for the rest of its file). Runs seats pinned to it, in a network
# zone the rest of the fleet is not in.
node: {id: sat-eu-1, roles: [seats], labels: {zone: eu}}
```

The last is the shape for a *single* agent that must be somewhere specific (a
host that sees an internal API, a licensed binary, a GPU) while the rest of the
company stays put. **[Running One Agent Somewhere Else](satellite-nodes.md)**
walks it end to end. It is also the quickest way to more room for agents:
**[Adding a Server](adding-a-server.md)** takes one line, and writes that file.

## Placement

By default any node that runs seats may hold any seat, and the fleet spreads
them by [how much their agents' runs use and how much each node has](../concepts/seat-ownership.md#placement):
a bigger node takes more, and an agent that builds large projects counts for more
than one that writes messages. Nobody sets a number. `role.placement` narrows
where a seat may go:

```yaml
# Tier B, on a role
roles:
  - name: EU Support
    placement:
      labels: {zone: eu}        # any node carrying this label

  - name: Build Engineer
    placement:
      node: builder-1           # exactly this node
```

Give both and both must hold; a placement only narrows. Labels come from
`node.labels` in each node's Tier A file, are compared exactly, and are
advertised on the presence lease, so a change takes effect one heartbeat after
the restart that made it. Only an agent seat takes a placement: a
[human seat](../concepts/humans-in-the-org.md) is never claimed, so one
carrying a placement is refused.

**A selector is held to what a node can advertise.** A selector no node could
carry is refused at company validation rather than left unserved:

| Part | Rule |
|---|---|
| `node` | A node id under `node.id`'s rule: starts with a letter or digit, then letters, digits, `.`, `_` or `-`, at most 64 characters. A `${VAR}` is **not** resolved (Tier B compares the pin as written), so write the node id itself. The published schema carries the same pattern |
| label key | 1 to 63 bytes of UTF-8, no whitespace or unprintable character. Dots, slashes and non-ASCII letters are fine (`topology.example.com/zone`). Same grammar as `node.labels` in Tier A |
| label value | At most 64 bytes of printable characters, compared exactly: interior spaces and the empty string are values; a tab, control character or line separator is refused, as in `node.labels`. Whitespace around a value is refused, not trimmed (nodes' values are trimmed at load, so `" eu"` could never match, and the difference is invisible in the file) |
| labels | At most 16, as many as a node can carry under `node.labels`: a seat is placed only on a node carrying every one |

A document with several bad keys reports every one, in the same order on every
run, on both sides of the match.

**A pinned seat is never crowded out.** How full a node is decides which of the
nodes a seat matches takes it, and never whether one does. So a satellite
labelled for one agent runs that agent however busy its host already is, and
seats that others may run go to them instead.

**A node that cannot serve its seats steps out.** A node whose seats' calls
cannot reach the estate gives every seat back (`seats_shed_unserviceable`) and
says so on its presence row. No seat falls to it until it recovers: its peers
take them up, and a seat only it matches is reported unplaceable rather than
left waiting.

**A seat no live node can run is not served**: none matches its selector, or each
that does is without [something its work needs](#what-an-agent-needs-of-its-node).
The engine will not widen a selector, so it logs `seats_unplaceable` with the handles
and what is missing where, and leaves them.
Expect this after a pinned node dies: the pin is a constraint, and a constraint
has a cost. A seat can also wait without that warning for a node that is live and
takes none yet (catching up, `seat_claims_withheld`). Settings › Nodes names that
node, which takes the seat once level.

**A seat that stops matching is handed back.** Narrow a selector under a node
holding the seat, or change that node's labels, and from the next sweep the node
starts no new turn on it: a turn already at work finishes first, however long it
has to go, then the node releases the seat and an eligible peer picks it up.

**A placement narrows a seat, not a node.** *Unpinned* seats fall to a satellite
that runs seats too, as they do to any other node. If a seat needs something only
the core has, pin it to the core.

### What an agent needs of its node

An agent goes only to a node that has what its work runs on. Each node that runs
seats looks every 15 seconds at what its machine has. What it is without stands on
its page under **Settings › Nodes**, with the agents that need it and what to do, and
on its row of [`GET /fleet`](../reference/api-endpoints.md#get-fleet):

| What the agent's work needs | It is there when | A node without it |
|---|---|---|
| The [cell](../concepts/code-sandbox.md#choosing-a-cell) its runs start in | The cell [is ready](../concepts/code-sandbox.md#whether-a-cell-is-ready) | never runs the agent |
| Its model's harness | The program is on the engine's `PATH`; for a `direct` run, on that of the engine user's login shell or the engine's | never runs the agent |
| A sign-in for its model | The entry's login, token or key is there, or a call on it has been answered | keeps the agent, and is given no other |
| What its [tool servers](tools-and-mcp.md) start with | The program is on the engine's `PATH` | runs the agent without those tools, where no node that may run it has them |

On an [LLM fleet](../concepts/llm-fleets.md) one member is enough: the agent goes to a
node that can run it on any, and works there on those.

**Installing it is all there is to do.** Within about half a minute the node takes the
agents that need it, with nothing restarted. A node that loses something keeps its agents for two
minutes, since a daemon or a harness may only be restarting. Then it gives each up once the
turn it is in has ended.

**Where no node has it, the agent waits.** Settings › Nodes lists it under **Not running
anywhere**, with what each node it may run on is without. Ten minutes without a cell or a
harness for it raise the alarm [`llm_no_server`](../reference/alarms.md).

**A missing sign-in stops no agent that runs**, since a harness can be signed in by a way
that the engine doesn't see. An agent that no node is signed in for starts all the same,
unless the node it was last on is away, or has lost the cell or the harness: then it waits
for that one, until you sign its model in on another or [remove that node](#removing-a-node).

**What can't be told for certain keeps no agent away**: a program whose name holds a
`${VAR}`, the programs of a box whose [`sandbox.setup`](../concepts/code-sandbox.md) can
install its own, what an image has in it, whether a vendor takes the sign-in, and what the
node reaches over its network. Work that lacks one of these fails on the node, and says
what it lacked.

### Placement and sandboxes

Every agent seat's executor runs in a [box](../concepts/code-sandbox.md),
launched by the node holding the seat, so pinning any agent seat has these to
get right, which the engine cannot check:

- The node holding the seat **launches** the run, on its own host: a `container`
  needs an image with the harness in it.
- The run's box **dials the tool bridge**; the address depends on its cell. A
  `direct` box dials the launching node's own listener on loopback wherever
  that node binds `api.port` (on a node without `ingress`, served to that host
  alone). Every other box, and a `direct` one on a node with `api.port: 0`, dials
  [the fleet's address](#what-a-fleet-needs), whatever the node's roles. A launch
  whose box would reach no tools is refused, naming what to set (see
  [Code Sandbox](../concepts/code-sandbox.md#the-tool-bridge--a-seats-own-tools-from-inside-a-box)).
- A box is polled, collected and reclaimed on the host of the node that
  launched it, whoever holds the seat afterwards. A node that leaves for good
  has its runs' jobs lost with it (`launch_node_gone`) once the `workers` node
  holding the `launch-node-watch` duty has found no engine of it running for
  `host_grace_seconds` and another node holds their agents' seats, which carries
  their rounds on in fresh boxes (see
  [Code Sandbox](../concepts/code-sandbox.md#durability-completion-and-observability)).
  [Stop it](#stopping-a-node-and-starting-it-again) first, and they finish.
- `CREWLET_SANDBOX_OTEL_RECEIVER_URL` must point at an address the *sandbox*
  can reach, which means an ingress node. It is explicit config, never derived
  from the launching node, so a satellite never advertises itself by accident.
  A `direct` box needs none: a node that forwards to
  `OTEL_EXPORTER_OTLP_ENDPOINT` and binds `api.port` hands its own boxes its
  loopback listener, as for the bridge.

The engine knows what a node has, not what it can talk to.

## Draining and rolling upgrades

Nodes of two consecutive releases serve one fleet together while it rolls, so
upgrade one release at a time; which versions run together, and pinning the
one you run, is [Versions and Upgrades](versions-and-upgrades.md).

A node stops by draining: it stops taking new work, lets in-flight turns
finish, releases each seat as it goes idle, gives back every fleet duty once
its duty loops have finished their last tick, and exits. An executor's run that
finishes during the drain, or a person's answer to one, is not resumed here; it
is left for the seat's next holder, as is every turn the drain refuses. Peers
pick up the seats and duties. A node that is killed releases nothing: its seats
move after the lease TTL, and its duties after their own TTL (45 minutes for the
retention sweep, three hours for the chat prune).

Point load-balancer readiness at `/ready` (`503` while draining) and liveness
at `/health` (stays `200` through a drain), and give the orchestrator a
termination grace period longer than your longest turn; the engine imposes no
cutoff of its own. A node without `ingress` answers both on `api.port` too, and
its `/ready` is what a rollout should wait on before replacing the next node: it
turns `200` only once the node has linked to the broker, holds its presence
lease and, running seats, has been admitted to claim (see
[Probes on a node without ingress](../reference/api-endpoints.md#probes-on-a-node-without-ingress)).

A node coming up answers both from its first seconds: `/ready` is `503 starting` until it serves, which holds the rollout, and `/health` is `503` only
while the node recovers what it holds (the startup probe's window, sized by the
store and, on a data node of a fleet, by the join it may have to make; see
[Sizing the startup probe](deployment.md#sizing-the-startup-probe)), then `200`
while its company's tools come up, so a slow tool server never gets a starting
node restarted (see
[While a node is starting](../reference/api-endpoints.md#while-a-node-is-starting)).

The node keeps its listener for the whole drain, so both probes answer until
the last turn has finished. A request that still reaches it meanwhile (a
webhook or config write the load balancer sent before its readiness probe
caught up) is refused with `503` and a `Retry-After`, which sends it to a peer;
reads and the dashboard keep answering. See
[During a drain](../reference/api-endpoints.md#during-a-drain).

**A data node's drain moves no files.** The company's files are in the
[object store](../concepts/object-store.md), not on any one node. On `nats` the
objects are a stream at `stream.replicas` copies on the broker's members, with
the same quorum arithmetic as the logs (three members at three replicas keep
writing files with one down; two members at two replicas cannot write with
either down), and a returning member is caught up by the broker. On `s3` no node
holds an object. So between one data node and the next, wait for what the logs
need, and on an embedded broker of several members for its copies too: two
minutes, and until no node raises `stream_copy_short`. `/ready` doesn't show a
short copy, so nothing holds back a rollout that goes by it (see
[A member whose copy is short](deployment.md#a-member-whose-copy-is-short)).
[`crewlet fleet restart`](#restarting-or-draining-a-node) checks both itself, so
one can follow another as soon as the node before is back.

### Restarting or draining a node

An admin restarts or drains any node through any other, with no account on its
machine: on the node's page in the dashboard (**Settings › Nodes**), or from a
terminal:

```sh
crewlet fleet restart node-b -wait
crewlet fleet drain node-b
```

- **`restart`**: the node drains, goes down and is started again, by
  [`crewlet run`](../reference/cli.md#crewlet-run) or by what always starts
  [`crewlet engine`](../reference/cli.md#crewlet-engine) again (Kubernetes,
  systemd).
- **`drain`**: the node drains and stays up, taking no work and serving its
  dashboard, until somebody restarts it. What its agents had running in boxes
  there goes on until it is done, and the node keeps the seat of each of them that
  no other node would take, since a run's tools come from its seat's holder.

**One node goes at a time.** Either is refused while another node is restarting,
draining, drained or stopping, whoever sent it away, while one is starting, after a
crash say, and while one [can't run its engine](#a-node-whose-engine-cant-run). A node
that crashed and is started again at once takes work again after up to a minute, since
the others count its last process until that one's lease has lapsed. Two nodes that were
both drained, the second one with `-force`, don't hold each other's restart.

**A node the broker needs doesn't go down.** On an embedded broker of several
members a restart is refused:

- **while the metadata group, or a stream the node holds a copy of, would be left
  without a majority** of its copies, since another member is down, is still
  catching up, is being given its copy, or
  [no longer writes it](deployment.md#a-stream-that-is-no-longer-written) and has
  to be restarted first. What is kept in one copy or two stops without any one of
  them whenever it goes, so a fleet of one or two members is never refused for
  that;
- **while another member's copy of a stream lacks messages** that the node's own
  copy holds, since [a restart now could lose them](deployment.md#a-member-whose-copy-is-short).
  The member with that copy fills it by itself, and its `stream_copy_short` alarm
  says how far that is. One found short after a crash holds the others until it has
  stayed whole for half a minute, once it is filled or by itself, however long that takes.
  A mailbox's copy that stays short is looked at once a minute, so add that minute;
- **while another member has just started after a crash**, and it can't be told yet
  whether its copies are whole: its broker may still drop messages for some seconds. They
  count once they have stayed whole for half a minute, so ask again a minute later. Nobody
  waits for that longer than two minutes after such a start. Each start counts anew. Where
  one comes within ten minutes of the last, the refusal says how many there were in a row and
  offers to force, unless another member is on its first. A clean stop ends this only where
  the copies were shown to be whole by then;
- **while another member is about to go as well, or has [stepped
  aside](deployment.md#when-it-is-the-list-of-streams)**, and too few would be left. The
  members ask each other last of all, so of two nodes told at the same moment only as
  many go as the others can spare. A node that waits says for whom.

A copy that the node's own broker [no longer
writes](deployment.md#a-stream-that-is-no-longer-written) holds its restart up only where it [may
be the last whole one](deployment.md#where-the-stopped-copies-may-be-the-last-whole-ones): the
refusal then says to copy the node's `store_dir` first, and a stop goes. Any other is mended by
nothing but that restart. Nor does such a node wait for
another one's, or for another node that was told to restart and only waits: two of
them would wait for each other. A node that somebody drained doesn't hold it either,
since that one stays up until it is restarted itself. And one that no longer writes the broker's list of
streams waits only for what can finish without its restart. No node gets up before
that, so it goes past one that is down or isn't up yet. A node that went to be
started again holds it until that node's broker answers again, ten minutes at most,
so that the two are never down at once. It also waits for a node whose broker [stepped
aside](deployment.md#when-it-is-the-list-of-streams), which so long goes by the same
rule.

The broker's list of streams counts as a stream does, with a copy on every member.
With three members the others wait for one that
[no longer writes it](deployment.md#a-stream-that-is-no-longer-written), and with
five they needn't. Until that one restarts no short copy is refilled, except by its
own node's start. So a node whose copy lacks messages waits for no node that holds
them: those wait for just its start. Nor does it wait for another node's engine to be up,
which can't be before that, but only for that node's broker, whose copies count from then on.

A node of either kind, with a copy that only its own restart has written or filled again,
doesn't wait either for one whose copy lacks what a third member holds whole: that one may
be waiting for it. And last of all it asks the others only whether another one goes too.

**A node that wouldn't start again doesn't go down either.** The program installed on
its machine by now, a new release's where you have just put one there, first [checks
the start](../reference/cli.md#checking-a-start), and a restart is refused with what it
finds wrong: a line of the file half edited, a key that is gone from Vault, a setting
the new release refuses.

A drain can take as long as a turn, so the node asks all of it again once it has
drained, and waits, still serving, until it may go. Two that wait don't wait for each
other: whichever finds nothing else in its way goes first. So a node you told to
[stop](#stopping-a-node-and-starting-it-again) may go before one that waits to restart. That
one then waits until somebody starts the stopped node, and in a fleet of three it takes no
work until then.

Two kinds of pair do wait for each other, both while a node no longer writes the broker's
[list of streams](deployment.md#when-it-is-the-list-of-streams):

- **Two such nodes that both wait, and whose brokers don't hear each other.** Each says that
  the other is restarting. Mend the network between them, or tell one of them again with
  `-now`, which may cost what is said of it below.
- **Such a node, and one whose copy lacks messages.** The first is refused because the
  other's copy lacks messages, and the other because the first has to be restarted first.
  The other goes as soon as it has found that the first one's copy holds more, which takes
  seconds, so repeat its order. Where little is missing, and the stream is written hundreds
  of times a second or more without a pause, it may not find that. Then let the work pause
  for a few seconds, or give its order with `-force`: the list takes no change until that
  node is back, and the refusal says where forcing may lose messages.

`-force` has the node you name go all the same. A refusal says what to do first, and
offers forcing except where another member's copy is known to lack messages that this
node's holds, since no other node may have them, or where a member has just crashed for the
first time in ten minutes: whatever the refusal is for, a minute tells whether its copies do.
Where the node no longer writes copies that [may be the last whole
ones](deployment.md#where-the-stopped-copies-may-be-the-last-whole-ones), a restart with `-force`
starts them again at once, and what only they hold can be lost. So a refusal names it only behind
copying the node's `store_dir`, and it counts for the copies that had stopped by then. Where not every copy could be compared, or [only a mailbox's seem to lack
some](deployment.md#a-member-whose-copy-is-short), it says that forcing may lose messages
that only this node's copies hold. A stop by the machine itself (`SIGTERM`) is never held up ([ADR-3395](https://github.com/crewlet/crewlet/blob/main/adr/3395-a-node-restarts-when-the-fleet-can-spare-it.md)).

**A drain waits for the turns it runs**, however long they take. `-now` ends them
where they are, and whichever node takes each seat runs its turn again, so what a
turn had done outside Crewlet may be done twice. Asked again with `-now`, a node that
waits for anything stops waiting, for another member's copy that lacks messages too:
messages that only this node's copies hold may be lost then. It doesn't pass by copies of
its own that [may be the last whole ones](deployment.md#where-the-stopped-copies-may-be-the-last-whole-ones):
that takes `-force`.

**A node never hangs halfway down.** Once nothing is left to wait for, one that isn't
down within [150 s](../concepts/agent-runtime.md#graceful-shutdown) ends itself.

**How far a node has got** is on [`GET /fleet`](../reference/api-endpoints.md#get-fleet)
(`away`) for as long as it takes no work, whoever sent it away or started it. One that
restarts and isn't back ten minutes after it went down is **overdue**: look at its
machine and at its log. It holds up no other restart from then on, and stays listed for
a day.

### Stopping a node, and starting it again

To service a node's machine, to leave it off for the night, or before you
[remove it](#removing-a-node), have the node go down and stay down: with
**Stop** on its page, or through any node:

```sh
crewlet fleet stop node-b -wait
crewlet fleet start node-b -wait
```

It drains and goes down when the fleet can spare it, as for a
[restart](#restarting-or-draining-a-node), and goes past nobody for a copy that some
broker no longer writes, since only a restart mends that. Where the node's own copies [may be the last
whole ones](deployment.md#where-the-stopped-copies-may-be-the-last-whole-ones) it goes too, and its
answer says what to copy before you start it. Since it isn't back in seconds,
it leaves nothing that only it can do or mend:

- **Another node has to have its roles.** A stop is refused while the company needs a role
  of its that no other node at work has.
- **The broker has to have a majority without it.** A stop is refused where the broker has
  one or two members, or the node holds one of a stream's only one or two copies: what a
  restart holds up for seconds would stand still until somebody starts the node.
- **Its broker has to write its [list of
  streams](deployment.md#when-it-is-the-list-of-streams)**, or to have stepped aside.
  Otherwise restart the node first, then stop it: until its next start that broker refuses
  the whole fleet nearly every request, those that a stop is judged by among them.
- **What its agents run in boxes there finishes first**, and its result is kept for their
  turns to go on with elsewhere. `-now` ends it, and it is carried on elsewhere from what it
  had pushed.

`-force` gets past the first three, which is how a company's only node is stopped: the company
stands still until it is started.

**While it is stopped** the node is listed with who stopped it and when. It raises no alarm
and holds no other node up: the others restart, and it can be evicted, or removed from the
broker, at once. Nobody waits for it, so an agent that goes on elsewhere does so without
what it left in a box there, uncommitted changes above all. To keep those, drain the node
first and stop it later: where the company's files are in S3, a drained node still [hands a
box over](../concepts/code-sandbox.md#a-box-asked-for) when its agent goes on elsewhere. An
agent that no other node may run goes on where it was once this one is started.

Once a data node was stopped for 30 days with nothing left there that answers, it counts
as [one that should run](#a-node-that-should-run-and-doesnt).

**Start it** on its page or through any other node. With no other to ask, open the node's
[own address](../reference/api-endpoints.md#while-a-node-is-stopped) and give the page one of
its own tokens that holds `admin`.

**A stop lasts as long as `crewlet run` does.** Whoever starts the node's service again, or
its machine, starts the node: to keep it down through a reboot, disable the service too.
And a node whose engine something else always starts again (`crewlet engine`, on Kubernetes
or under systemd) refuses a stop and says so, since only what runs it can keep it down
([ADR-3625](https://github.com/crewlet/crewlet/blob/main/adr/3625-a-stopped-node-stays-down-until-somebody-starts-it.md)).

### A node whose engine can't run

An engine that failed [is started again by itself](../reference/cli.md#when-the-engine-fails).
Until it runs, every other node says which node it is, why its engine can't run, how
often it has failed and when it is tried again: on **Settings › Nodes**, on
[`GET /fleet`](../reference/api-endpoints.md#get-fleet) (`away`, as `failed`), and to
whoever waits for it with `-wait`. It holds the other nodes up as one that restarts does.

Where a setting is what it fails at, you can [see what its file
says](node-settings.md#seeing-what-a-node-runs-with) and [change
it](node-settings.md#changing-a-setting) through them too, between two of its starts. The node then
starts its engine with the change at once.

**Once you have put right what it fails at, start it at once**: its next try can be five
minutes away. Press **Start now** on the node's page, or tell it through any other node:

```sh
crewlet fleet start node-b -wait
```

The node is down already, so nothing holds the start up or is checked first: it says
itself what is still wrong. A node that is back by then is left as it is. To have it tried
no more, [stop it](#stopping-a-node-and-starting-it-again).

**With no other node to ask, open the node's own address in a browser.** Give the page a
token that holds `admin` from [the node's own file](../reference/api-endpoints.md#while-a-nodes-engine-cant-run):
it then says why the engine can't run, and starts the next one when you press **Start
now**. The command works at that address too.

The node tells them itself, over the way to the fleet's broker that its own `stream`
block gives. So they can't say it of a node whose machine is down, whose Tier A file
can't be read, or that doesn't reach the broker, only that [nothing comes from
it](#a-node-that-should-run-and-doesnt). Ask [the node's own
address](../reference/api-endpoints.md#while-a-nodes-engine-cant-run), or its log.

Where something else starts the engine again (Kubernetes, systemd), each engine that
fails says so as it ends. No time is given for the next, and nothing there takes an order:
have what runs the node start it
([ADR-3487](https://github.com/crewlet/crewlet/blob/main/adr/3487-a-node-whose-engine-cannot-run-tells-the-fleet-itself.md)).

### A node that should run and doesn't

A node that is down can't raise an alarm itself, so every data node judges the others,
by what the fleet's stores keep of each:

- **`node_gone`** (*A server is gone*): nothing has come from it for ten minutes, though a
  state log still counts it, or it went down to start again.
- **`node_failing`** (*A server can't start*): its engine has failed to start six times in a
  row, which takes a little over five minutes, or its starts together have taken longer than
  a node may take to rejoin (`stream.tracker_retention.rejoin_window`, 30 minutes unless you
  set it).

**Settings › Nodes** lists each over the table, and the node's own page says what is known of
it. A node is under one of them at a time: what failed and then says nothing more is gone.
Both clear by themselves once the node's engine runs again.

**A data node that its machine stops raises `node_gone`** until it is started again or
[removed](#removing-a-node), since the state logs keep every change for it:
[stop it through Crewlet](#stopping-a-node-and-starting-it-again) where it is meant to be
down. A node without `data` raises it only where it went to start again, and for a day at most: one
that goes down at its work, or that its machine stops, as an autoscaler does, is waited for by
nothing.

**After the whole fleet or its broker was down**, each node has the ten minutes again, from
when the first is back: a node is gone only beside another that was heard all that time. An
alarm that stood before goes on standing.

**Neither is raised** for a node somebody drained or stopped, for one that starts for the
first time, or for one evicted from every log.

### Removing a node

One request takes a node out of the fleet for good. Ask first what it comes to,
then confirm it:

```sh
crewlet fleet remove node-c
crewlet fleet remove node-c -confirm node-c -wait
```

Or press **Remove** on the node's page (**Settings › Nodes**), which says the same before
you confirm.

A node with [`workers`](#node-roles) sees to all of it while the company works, and the
node's page and `crewlet fleet removals` say how far it is:

1. **Others get its copies.** Each stream that the node's broker keeps a copy of moves
   to another server, one after the other, the smallest first. A server takes one only
   while a tenth of what it may store stays free, and none leaves the node that may be
   the only whole one. Where every other server has a copy already, as with three servers and
   three copies, the stream goes on with one less
   [until there is another](node-settings.md#settings-of-the-whole-fleet).
2. **The node [goes down](#stopping-a-node-and-starting-it-again)** once its turns are
   done, or at once with `-now`.
3. **Nothing counts it any more.** It leaves the broker's group, is
   [evicted](retention.md#eviction) from every state log, which would keep each change
   for it, and nothing waits for what its last process left behind.

A node that is down already goes on with the third step, and so does one whose
[engine can't start](#a-node-whose-engine-cant-run). One without `data` needs only the
second.

**It is refused where the others could not go on:** fewer than two nodes that hold data
would be left, or fewer than three where one of them needs
[three copies of each stream](deployment.md#what-an-acknowledged-publish-has-reached), too few
of the broker's servers would run to decide anything, or no other node has `workers`, to see
to it.

**It is refused, too, where the company would lose something with it.** You say which loss
you accept, and the check names each thing that is lost:

| Only this node has | It goes all the same with |
|---|---|
| A role that the company needs | `-without-roles` |
| A copy of a stream, or all of the company's data, and it is down | `-without-copies` |
| Records of a state log that [it had read and the log doesn't hold](retention.md#a-log-that-ends-before-what-this-node-had-read), but for what an eviction of it gave up already, and it is down | `-without-copies` |

**One whose [row can't be read](retention.md#a-node-whose-row-cant-be-read)** goes like any other
while a node that stays has all of the company's data. Else nobody can tell what is lost with it, and it
takes `-without-copies` once it is down. The check says by which earlier report it is known what
the node had read, or that nobody knows.

**A stream that no server leads can't be read**, as when too many of the servers with a copy of
it are down, and then nobody can tell whether the node has the only one. The check names each
such stream, and a node that is down goes `-without-copies`. Where that is so of the fleet's own
store, which a removal is kept in, every removal is refused. Take the node's server out of
the broker first, through a node that is a member, whose refusal names the command:

```sh
crewlet fleet broker remove -peer 9iReXzcw -confirm 9iReXzcw -force
```

While none of the broker's servers leads the others, none can be taken out of it, and the refusal
says so: start those that are down until more than half of them run, and ask again. Where they
[are gone for good](#a-member-that-is-gone-for-good), the company goes on on the last one
alone, or from a backup.

A role is given up by its name: another that only this node has later is asked for again.
Copies and records are given up only for as long as the node is down. Of one that runs none
is ever lost, since whatever only it has is given to others first. What can't be, such as a
stream that no other server has room for, holds the removal up, and so do records that the
node had read and a log doesn't hold, until you re-anchor that log on it. To go without it,
[stop the node](#stopping-a-node-and-starting-it-again) with `-force`, and then remove it
`-without-copies`.

An agent that no other node can run stops with it: only this node meets its
[placement](#placement), or [has what it needs](#what-an-agent-needs-of-its-node). The check
names up to twenty: give each another placement first, or another node what it needs. It
names those too whose model is signed in on no other: they go to one all the same, and every
turn they take there without this node's sign-in is refused. Sign the model in on another
first.

Several nodes that run are removed one after another, and one that is down waits for none
of them. To have another go first, have the one whose turn it is back, and remove it again
later.

**It stays down.** Nobody can start it, and its engine asks the others before it joins
and goes down again where they say that it was removed. One whose engine can't start is
tried no more. Only where the others could decide nothing without it, as while the whole
fleet starts, does it run until they can. What always starts an engine again (Kubernetes,
systemd) has to be told to stop: its machine or pod is yours to take away.

**To have it back:**

```sh
crewlet fleet readmit node-c -wait
```

or **Have it back** on its page, which **Settings › Nodes** lists under **Removed**.
Where its `crewlet run` still runs, that starts its engine too, or restarts it if it was
still finishing its work. Anywhere else start it on its machine. Nothing on its disk was
deleted, so it catches up from there, or
[takes a snapshot](#how-a-node-that-fell-behind-catches-up) where it was away for too
long, and the others count on it again. The broker gives it a vote and copies five minutes
after it was taken out, at the earliest, and deletes on its disk the streams that others
keep now. Until then the disk holds them as they were when the node went down, so keep it
until you are sure. Within a minute after it was taken out, the others may tell its broker
so once more as it joins: it starts over by itself, for up to three minutes.

**A removal that waits for something** says what, at each step: a server without room, a
broker that couldn't spare the node because another went down since, or that no other node
has all of the company's data yet, as in the middle of an upgrade that adds a state log
([Who can donate to whom](#who-can-donate-to-whom)), or while the others wait for a log to
be re-anchored on them. A node sees to removals only while its own copy of every log that
says who counts is in service and up to date, and leaves them to another otherwise. Where
every node left does that, nobody has taken the removal on: it says so within a few
minutes, names one of them and why, and goes on once one of them is back in order. The
answer to your request says it at once, where the node you ask can tell. Where the logs can't be read
past a record, [evict the node by hand](retention.md#evicting-from-a-node-that-stands-at-a-record)
meanwhile, so that they stop keeping each change for it. After half an hour without a step forward,
[`node_removal_waits`](../reference/alarms.md#every-alarm) is raised. A node that hangs gives its
copies away as long as its broker runs, and then has to be ended on its machine.

**What only its own file holds goes with a data node.** Its event store holds the events
that it published and those it keeps in custody for a node without `data`, and the
dashboard's turns, traces and audit log are read from every live data node as you look.
Once a data node is gone no screen shows its part any more; the spend, turn counts and
page reads it recorded survive in the replicated `usage` domain. The runs of schedules and
the revisions of the company's settings that it recorded go with it too. A
[backup](backup.md#what-state-exists-and-where) made on it before keeps all of this, and
an OTLP sink the turns. See
[Reading the fleet's history](../concepts/event-system.md#reading-the-fleets-history).

### Upgrading the nodes

**Upgrade one node at a time, and let each one finish.** Leases carry a
protocol version, and a node refuses to claim seats while any live presence or
seat lease is held at a lower one. The current version is **1**. The rule is
asymmetric on purpose: lower-protocol nodes keep working, higher ones wait,
visibly, with `seat_claims_blocked_by_older_protocol`, until the last lower
lease lapses or is released. A rolling deploy converges that way.

- **A stalled rollout stalls placement.** If one old node stays running, the
  new ones hold nothing. The log line says so.
- **An old node that crashes holds nothing up for long.** Its presence and seat
  leases lapse within a lease TTL, and the duties it held do not count, though
  they stay live for up to three hours. See
  [Mixed-version fleets](../concepts/seat-ownership.md#mixed-version-fleets).
- **Rolling *back* across a protocol bump needs a full stop.** The check only
  looks down, so a lower-protocol build is never refused and takes over a higher
  node's expired leases unchecked.
- **A company revision an older node cannot run leaves it running.** A revision
  written on a newer node may carry something the older build refuses. The older
  node reports the refusal (`config_status: error`) and keeps running the
  revision it served before. A node starts on the last revision its own engine
  applied, never one it refused, so restarting it (onto the new build or not)
  brings it back on that one, and once it runs a build that takes the fleet's
  revision, it applies it. While peers on the newer build run the revision, the
  older node sheds (refuses new work and fails `/ready`, so its work goes to
  them), and once its three attempts are spent it reports `stuck` and stops
  retrying (see
  [Posture](../concepts/control-plane.md#posture-what-a-lagging-node-does)).
  Every config read and write through it answers the fleet's revision like any
  other node's. **Settings › Nodes** counts it as behind on config and names the
  revision it runs, which [`GET /fleet`](../reference/api-endpoints.md#get-fleet)
  gives as `config_serving_revision_id`.
- **Mid-rollout, a history read can name a node as speaking another
  protocol.** The history scatter carries a version, and a node on a build that
  reshaped it answers with its own version and nothing else, which the answer's
  `coverage` names rather than merging rows it cannot read.
- **Mid-rollout, a request that uses a newer field waits for a newer data
  node.** A data node refuses a request carrying a field its build does not
  declare (a write, or a read asking by a newer argument) rather than run it
  without the field; the asking node tries the next data node. Where none is on
  the newer build yet, a seat's tool or a person's request answers
  `fleet_builds_differ`; the engine's record of how a turn ended stays owed (the
  seat's mail waits on it); a coding run whose change's open uses one comes back
  with the change not opened, for its seat to open again with
  `code_open_change`; and the refusing data node logs `estate_request_refused`
  at `WARN` with `disposition=unknown_keys`, naming the keys, once per request
  refused. A request that does not use the field is served as before. **Upgrade
  the data nodes first**, so no data node refuses a request. That order costs
  something too: once a newer node writes a newer field, a node not yet upgraded
  is refused the answers it would carry into another request (a publish keeping
  a version's files, a view save and the views listed to make one, the
  catalogue, a project's fields or a datastore's schema sent back whole, a
  list's query, a Gitlet node's sync of a repository, the queue work a
  repository's home Gitlet node lands its merge queue from) and answers
  `fleet_builds_differ` for those until upgraded too, while such a home's merge
  queues wait, losing nothing. See
  [A build reads what it is asked whole](../concepts/scaling.md#a-build-reads-what-it-is-asked-whole-or-runs-none-of-it).
- **A roll finishes within the hour, or its wakes are dead-lettered.** Every
  node pulls each domain's wake feed from one durable consumer, so a node on the
  older build that meets a record the newer build wrote (or a node that can't
  open the key it was signed under) hands it back for a peer that
  can read it, waiting two to thirty seconds between attempts, rather than
  acknowledge it for the whole fleet (`crewlet.tracker.feed.deferred` counts
  each). A record no node has read within an hour of being stored is kept whole,
  its sealed frame inside, as a dead letter in `CREWLET_DLQ`, and let go, and
  `feed_dead_lettered` is raised from the first one. The first node whose feed
  starts able to read an entry replays it, derives its wake once and drops it,
  so a stalled roll is finished by restarting the remaining nodes onto the new
  build.
  [`crewlet feeds dead-letters`](../reference/cli.md#crewlet-feeds-dead-letters)
  lists every entry by id, with its record, why no node read it and how long it
  has left. An entry no node will ever read (a record sealed under a key retired
  from every node, one no build translates) is abandoned with
  [`crewlet feeds discard <id> -confirm <id>`](../reference/cli.md#crewlet-feeds-discard),
  which loses its wake for good
  (`crewlet.tracker.feed.dead_letter_discarded`). An entry nothing replays or
  discards is kept for `stream.event_retention_hours` and then expires, and its
  wake with it (`crewlet.tracker.feed.dead_letter_expired`). See
  [Dead letters](../concepts/event-system.md#dead-letters).
- **An older node hands a newer record's wake back to the fleet, and a node of
  the newer build delivers what the fleet did not.** Every node takes the
  notification service's deliveries from one consumer group, `notify-inbound`,
  so a wake whose record the newer build wrote can reach an older node, which
  hands it back rather than acknowledge it for the whole fleet
  (`inbound_deferred` and `delivery_passed`, both at `INFO`). So does a
  delivery from a first-party source the newer build added (a domain given a
  wake feed, say) that the older node cannot parse (`reason=newer_source`), and
  a delivery from an app connected since the settings this node runs
  (`reason=newer_settings`), which says when the settings it was taken under
  were activated. Any other webhook nothing parses is acknowledged. Handed-back
  deliveries return on the redelivery backoff (a second doubling to thirty) for
  the group's 25 deliveries, about ten minutes, and nothing steers them to a
  newer node, so early in a roll every one can go to an older node.
  - A delivery no node took by then is dead-lettered with its copy among the
    group's unhandled deliveries,
    `dlq.crewlet.notifications.inbound.notify-inbound.unhandled.{digest}`
    (`dead_lettered` at `ERROR`, with `returned=pass` and
    `reason=newer_record`). So is one whose last delivery a node that sheds or
    stops handed back after the passes, or reached a newer node that could not
    publish its wake (its broker did not answer, or its stop ended the
    handler): that node's failure, never the wake's (`handler_failed` with
    `fault=node`).
  - Every node of the newer build replays that subject: a running one within
    ten seconds of the keep, a starting one at its start. It delivers each
    copy's wake and drops the copy (`inbound_dead_letters_replayed`), so a roll
    longer than ten minutes loses no wake to its length.
  - A copy whose keep fails (refused, or cut by a node that stopped or was
    killed mid-crossing) is kept by the message's next delivery
    (`dead_letter_failed` at `WARN`), since the broker delivers a message five
    times past its budget for that. Two losses remain: a copy whose keep fails
    at every one of those deliveries (`dead_letter_failed` at `ERROR`), and one
    no node of a build that reads it runs to replay before the retention lets
    it go.
  - Each waiting copy holds one of the group's acknowledgement slots for up to
    ten minutes, out of the broker's 1000, so only a sustained 1.7 such wakes a
    second early in a roll would delay the group's other mail.
  - While any such wake waits, `inbound_dead_lettered` is raised on every data
    node, naming how many wait and how soon the first expires: one that stays
    is one no running node reads, so finish the roll, or start a node of the
    newer build if it has paused, and it is delivered. One that expires first is
    a lost wake (`crewlet.notify.inbound.dead_letter_expired`).
  - `crewlet feeds
    dead-letters` does not list these: they are the notification service's,
    not a wake feed's.

  See [Delivery semantics](../concepts/event-system.md#delivery-semantics) and
  [Dead letters](../concepts/event-system.md#dead-letters).

**Adding a state-log domain is a coordinated upgrade**, for the same reason as
the seat-protocol rule: the fleet briefly runs two builds that disagree about
what a node must hold.

A snapshot artefact's manifest names a position per domain, and a joiner
refuses one that names no position for a domain **it runs**. So on the day a
domain is added, every artefact already on disk is unadoptable by the new
build. A node whose newest artefact is short of a domain it runs takes a
complete one immediately instead of waiting for the interval
(`statelog_snapshot_recent_but_short`), and until it has one it reports itself
as holding **no** snapshot at all (not even for the domains the old artefact
covers), so the trim stops counting it as a donor and keeps the records a
joiner would still need.

So **upgrade every node before letting any node fall below the trim floor**:
the ordinary rolling deploy plus one check. Watch **Settings › Nodes** until
every data node reports a snapshot again before restoring, rebuilding or adding
nodes.

## Watching a fleet

- **`fleet_role_unmanned`**: a job nobody is doing. Fix the roles. For
  `gitlet`, said only where the company sets `code.backend: gitlet`, and for
  `mail` only where it has email on; `fleet_role_unneeded` is the role no longer
  being needed.
- **`seats_unplaceable`**: a seat nobody can run. Fix the selector, start a node
  that matches, install [what it needs](#what-an-agent-needs-of-its-node) on one
  (`missing` says what each is without), or clear what made the only matching node
  withdraw (`seats_shed_unserviceable` on that node).
- **`seats_wait_for_a_sign_in`**: a seat waits for the node it was last on, since no
  live node is signed in for its model. Start that node again, sign the model in on
  another, or [remove the node](#removing-a-node) if it is gone for good.
- **`node_lacks`**: what the company's agents need that this node is without, each
  time that changes. Nothing is wrong where another node has it.
- **`seat_claims_blocked_by_older_protocol`**: an unfinished upgrade.
- **`objects_missing`**: the object store's collector audited the company's
  files and found some whose bytes the store does not hold, or holds at the
  wrong size or digest, so they cannot be downloaded; `crewlet objects status`
  names them. Check the store's health. On `nats` another member may still
  [hold them whole](../concepts/object-store.md#unfinished-uploads); otherwise
  restore them from a backup, or upload them again.
- **`object_store_shared`**: another company, or a copy of this one, keeps its
  files in the same bucket and prefix, so [neither's collector deletes
  anything](../concepts/object-store.md#another-company-in-the-same-place). Give
  one of them a place of its own.
- **`files_left_behind`**: the company's files were moved out of the fleet's own
  bucket, and [what they left there](../concepts/object-store.md#moving-the-files-to-a-bucket)
  can't be deleted. The alarm names what keeps it.
- **`fleet_key_waits`**: the next of [the fleet's own keys](../concepts/secret-store.md#renewing-the-fleets-own-keys)
  can't come into use, because a node that runs hasn't said that it has it. The
  alarm names the node, and the key that its `secrets.keys` lacks where it is that.
- **`history_partial`**: history reads are coming back without a node that did
  not answer inside the fleet read budget. Every such answer names the node in
  its `coverage`.
- **`clock_skew`**: a clock has left the fleet's by more than an hour. The
  fleet's clock is the median of every data node's, which each node reads off
  the position register on its heartbeat, so read the alarm across nodes: their
  rows on `GET /fleet` (`alarms`), and each node's detail on its `alarm_raised`
  line. A node whose detail names **this node's clock** is the machine whose
  clock moved: run NTP there. When every node raises it naming **the clock of
  the broker member leading the position register**, that member's clock moved
  and is the one to fix: on an embedded broker one of the data nodes (the one
  whose detail names its own clock as well), on an external NATS cluster the
  server leading `KV_crewlet_statelog_positions`. With two data nodes neither
  clock outvotes the other, so both are named once they stand more than two
  hours apart. What rests on the clocks is in
  [Every machine's clock](deployment.md#every-machines-clock).
- **`offline_revision_not_published`**: at warn, from the node that logs it. A
  `crewlet config import` or `activate` made there while it was
  stopped was built on a revision the fleet has since moved on from. It is
  withheld rather than published over the fleet's newer company; the node starts
  on it, says so on every start while it stands, and moves to the fleet's
  revision once it applies it, which it says once more. The change stays in the
  node's history under the `revision` the line names. Put up as it stands, it
  would undo what the fleet changed since, so read the change with
  `GET /config/revisions/<revision>/diff?against=<built_on>` on that node and
  make it again on the fleet's document (through the dashboard, or
  `crewlet config import -api`); `POST /config/revisions/<revision>/revert`
  there puts it up as it stands, for an operator who means that (see [What a
  booting node publishes](../concepts/control-plane.md#what-a-booting-node-publishes)).
- **`/health`** carries this node's seats, in-flight count and config posture;
  the dashboard's **Settings › Nodes** screen puts every node's side by side,
  with seat ownership, the config epoch each last attempted and the revision
  each runs. It counts as behind on config every node that does not run the
  activated revision: one on an older epoch, one that refused it or applied it
  only in part, one on another revision, and one that has reported nothing.
- **Each node's status record** carries how each of its MCP servers started
  (one row per server, counting the instances that started and failed, with one
  failure's reason) beside its models, its runners and what it runs on. See
  [Its status record](../concepts/coordination.md#its-status-record).
- **What is firing on each node** rides its heartbeat: every
  [alarm](../reference/alarms.md) the node's own table has up, by kind and with
  when it was raised, longest-standing first. `GET /fleet` lists them on each
  node's row (`alarms`). An alarm about one model, tool server or other node is on
  no row, since every data node judges them all: `GET /fleet` lists each once
  beside the rows, under its name. So one read says what is wrong
  anywhere, where `/health` counts only the alarms of the node that answered. A
  node that evaluated its table and found nothing lists none (`[]`); one whose
  first evaluation has not run yet carries no `alarms` at all, which reads as not
  saying, not as healthy. Read the measurement and remedy on a node's own
  `alarm_raised` line.

A node whose reported config epoch lags the fleet's is not an error on its own;
every rollout produces lag. See [the control plane](../concepts/control-plane.md)
for when lag becomes a posture change. A node that reports the fleet's epoch
with `config_status:
error` has refused the revision rather than lagged it: it runs the revision its
`config_serving_revision_id` names, and
[Reading a stuck node](../concepts/control-plane.md#reading-a-stuck-node) tells
the revision's fault from the node's.

### What each machine is doing

Every node measures the machine it runs on every 15 seconds: its processors and
memory, the volumes it writes to, its network, and how much of the time work
waited for any of them, and what Crewlet itself uses of it. **Settings › Nodes**
shows CPU, memory and disk for every node and the rest on a node's own page, with
what is using the machine listed under it. `GET /fleet` carries every figure
([`machine`](../reference/api-endpoints.md#get-fleet)), `fleet_health` reads them
to an assistant or an agent, and each node exports its own as `crewlet.node.*`
[metrics](../reference/metrics.md).

**What each machine did is kept for 30 days**, a node that is gone included. A
node's page draws its last hour, day, week or month: CPU and memory with Crewlet's
own part of them, each disk, the network and how long work waited. A server that
died has left the table, so it's listed under it, with when it was last heard of,
and its page opens on its last hour. Ask Crewlet reads the same history
([`GET /fleet/history`](../reference/api-endpoints.md#what-each-nodes-machine-did)).

- **A node held to less CPU or memory than its machine has is measured against
  that**: a container's limit, a service's, or the processors it is pinned to. On
  Kubernetes this needs no metrics server.
- **What uses the machine is told apart**: the engine, each box a run or a change's
  check works in, by whose it is, and everything else there. A box's figures count
  all that was started in it, and the engine's count none of that. On macOS its
  processors can read low: once a program replaces itself with another, the kernel
  forgets what the commands it ran had used. A box kept for its conversation's next
  turn uses nothing until one runs in it.
- **Memory in use leaves out the file cache**, which the kernel gives back when
  asked. What the node may still take can be less than the rest of its limit,
  where others on the machine have taken part of that.
- **A volume is listed once**, by where it is mounted, however many things the
  node keeps on it, and its reads and writes are its whole disk's. A directory held
  to a quota of its own is listed apart, by its path. A network mount whose server
  is gone is left out until it answers, and costs no other figure.
- **A figure the machine does not give is not measured, never zero.** macOS counts
  neither pressure nor a disk's traffic, a Linux kernel can have pressure switched
  off, a node held to a CPU quota is not told how long its machine waited for a
  disk, and a paused container on another kernel than the node's (Docker Desktop's)
  cannot say what it holds. A figure that ought to read and does not is on that
  node's `machine_unread` log line.

**Boxes on Kubernetes have a card of their own** under the nodes, since they run on
the cluster's machines and are in no node's figures: how many are open, the CPU and
memory they use together, and how much of their namespace's quota is taken. The quota
counts what each box [asks for and may grow
to](../concepts/code-sandbox.md#kubernetes-boxes), not what it uses, and a run whose
box needs more than is left of it waits until one ends. What they use now needs a
metrics server in the cluster. What the cluster's machines do isn't shown, since the
engine may only read its boxes' namespace.

### What a node logged

Every node keeps a copy of its own log, and any node tells you what another logged, so reading it takes no account on that machine. It's the **Log** tab of the node's page (**Settings › Nodes**), and a command:

```
crewlet fleet log node-b -level error -since 3h
```

It prints the newest lines, of the last hour where you don't say otherwise. Where the window holds more, it lists how many of each name there are, and how to ask for the ones before. `-words` keeps the lines that hold all of some words, such as an agent's handle and a turn's id. Ask Crewlet reads the same log, and so does the Advisor's model when it [looks into a finding](advisor.md#looking-into-a-finding) ([the route](../reference/api-endpoints.md#what-a-node-logged)). Reading it takes `admin`.

- **It holds every line at `info` and above**, whatever [`logging.level`](deployment.md#logging) is, so it says what happened and holds [no company content](deployment.md#what-a-line-at-info-carries). An error in it can quote what a vendor or a tool server answered.
- **It is 64 MB at most**, beside the node's store (`<store.path>.log` and seven older parts), and the oldest lines go first. The answer says since when there are any. A node whose store is in memory keeps none.
- **A node [whose engine can't run](#a-node-whose-engine-cant-run) still answers**, with what the engine said as it failed. One whose process or machine is gone doesn't, since the log is on its own disk. [What the machine did](#what-each-machine-is-doing) is kept on the other nodes.

### What runs on a node's machine

[What each machine is doing](#what-each-machine-is-doing) says that one is busy. With what, any node tells you of any other, so finding out takes no account on that machine. It's the **Programs** tab of the node's page, and a command:

```
crewlet fleet programs node-b
```

The node watches its machine for two seconds and lists the programs that take most of its processors or its memory, each with whose it is: an agent's turn, a check, Crewlet itself, the kernel, or the user that another program runs as. All processes of one name that are one owner's are one row. Ask Crewlet reads the same, and so does the Advisor's model when it [looks into a finding](advisor.md#looking-into-a-finding), which isn't told those users ([the route](../reference/api-endpoints.md#what-runs-on-a-nodes-machine)). Reading it takes `admin`.

- **A program is listed by its name, never by the command it was started with**, whose arguments can hold a secret.
- **What ends while the machine is watched counts for what started it**, so a build's compilers are the build's. What can't be put down to anybody is in no row: together the rows can come to less than the machine's own figures, never to more.
- **It says what it can't show**: other users' programs, where the machine hides them (`/proc` mounted with `hidepid`, and any Mac); what runs outside the container that the node runs in; and what its agents' containers run, where they are on another machine.
- **A node [whose engine can't run](#a-node-whose-engine-cant-run) still answers**, since a full machine can be why. It can't say then which programs run in its agents' containers.

### What a node's engine is busy with

Where it is Crewlet itself that takes [most of a machine](#what-runs-on-a-nodes-machine), or that is slow on one with room to spare, the engine says with what, by places in its own code. It's the **Engine** tab of the node's page, and a command:

```
crewlet fleet profile node-b
```

It watches itself for five seconds and says where its processor time went, which goroutines another one keeps waiting and for what, who held the locks they waited for, and where the memory that it holds was made. Any node answers for any other. Ask Crewlet reads the same, and so does the Advisor's model when it [looks into a finding](advisor.md#looking-into-a-finding): each can read [Crewlet's source](https://github.com/crewlet/crewlet) at the places named. Reading it takes `admin`.

- **It holds names of functions, counts and sizes**, never anything that the engine works on.
- **Watching costs little**, about a hundredth of what the engine does anyway, so it can be asked of a node that is busy.
- **An engine that isn't running has nothing to say here.** [What it logged](#what-a-node-logged) says why it ended.

### The health tools

Two read-only tools give an assistant or agent the same view:

| Tool | What it answers |
|---|---|
| `fleet_health` | Every live node as its heartbeat states it (roles, broker participation, running turns, draining, config posture, seats held), what it `lacks` of [what agents need](#what-an-agent-needs-of-its-node), every alarm firing on it, by kind and since, longest first, and [what its machine is doing](#what-each-machine-is-doing): the processors, memory and disk it has and uses in a listing, every figure with `node`. A listing also says which models, tool servers and nodes an alarm is about, each once, by kind, name and since (`alarms`), which nodes take no work and why, one whose engine can't run with what it failed at (`away`), and what the boxes on Kubernetes use together (`box_pods`). A node with no table it evaluated says `alarms_evaluated: false`, never an empty list. Nodes by id, paged (`limit` 1 to 100, 25 by default; `next` back as `cursor`), a page cut whole-row where it would outgrow one tool answer. `firing`: only nodes with an alarm firing, plus a count of nodes that cannot say (`unevaluated`) instead of their rows. `node`: that one node, with why where it takes no work. |
| `code_status` | The Gitlet nodes, each as it states itself: cache bytes against budget, repositories held, copies evicted and repaired over the last hour and day, and the fleet's hottest repositories (each node's own count served and its copy there; the hottest twenty of the hour and of the day). `repo`: one repository on every Gitlet node. Paged by node id as `fleet_health` is (`limit` 1 to 100, 25 by default; `next` back as `cursor`); the hot list rides the first page alone; with `node`, the answer is that Gitlet node with its own hot list. A page asks only its own Gitlet nodes (read off the presence leases) and waits only for them; the first page asks every Gitlet node, for the hot list. A node that does not answer holds up only the pages that list it. A page's `coverage` names each of its nodes that did not answer inside the fleet read budget; `complete` says whether every node it lists answered (on the first page, every Gitlet node). A fleet whose presence cannot be read is refused `unavailable`, as `fleet_health` refuses it. Offered where the company hosts code. |

**They set no thresholds.** What is wrong is the [alarm table's](../reference/alarms.md) to say: `fleet_health` reports each node's alarms as the node raised them, beside its heartbeat facts, and judges nothing else (many turns or draining with nothing firing is reported with nothing firing). `code_status` reports what nodes counted; a cache past its budget is two numbers, never a flag.

**Who may read them.** A person holding `admin` reads both through their own assistant, as they read `GET /fleet`. An agent seat reads them only where its role carries the grant, in the company document:

```yaml
roles:
  - name: SRE
    handle: sre
    health_tools: true   # fleet_health and code_status, an administrator's reads
```

Every seat's registry holds both tools, but the authority table refuses a seat whose role lacks the grant before anything is named, and the same decision leaves them off its surfaces. Setting or clearing `health_tools` takes `admin`, even inside a team a person leads: a lead who could give a seat the administrator's view would read it through that seat's trail. The grant opens the deployment's view, never a repository: `code_status` holds a seat to its own [repository grant](../concepts/gitlet.md). Its answer leaves out repositories the seat may not read and counts those hotter than the list's cut (`withheld`); a repository named with `repo` that the seat may not read is refused, as the code tools refuse it. The list is judged hottest first and only as far as its cut, so a call reads the twenty of each window it is answered plus the hotter ones it may not read, however many Gitlet nodes there are; only the first page reads the list. The first read that fails answers the call `unavailable` at once.

**Who they are read for.** In a turn somebody woke, a granted seat reads the deployment for them, and both tools hold it to the company:

- A colleague seat or person of the company is answered the seat's whole view; they need not hold `admin`.
- A turn woken by somebody the company does not know (a chat sender no seat or person maps to), by a person who may not act in the company now, or by a credential acting as no seat (a pipeline's token or service account, whose reach is the apps its permissions name) is answered nothing, so a seat never relays the deployment outside the company or past a token's pin.
- `fleet_health` decides on `fleet.health.read`, which everybody of the company who may act holds. `code_status` decides on Gitlet's read verb, which takes the Gitlet permission: a turn a person without Gitlet woke gets nothing from `code_status` and the seat's whole view from `fleet_health`.
- `code_status`'s repository reads are code reads made for that somebody ([Reads made for somebody else](../concepts/gitlet.md#reads-made-for-somebody-else)), so in a colleague seat's turn it also leaves out what the colleague may not read.
- An alarm's wake is nobody's errand: in the turn it starts, both tools read on the seat's own grant.

**A granted seat is also woken by the alarms.** Each time an alarm fires or clears on a node, or a node's first evaluation since start finds one firing, every agent seat whose role carries `health_tools` is notified once, with the alarm, the node it stands on or the model, tool server or node it is about, what was measured and the table's remedy, and is sent to `fleet_health` with `firing: true` before it acts (the notification is one change, as one node saw it; `fleet_health` says what is firing now). One alarm is one conversation, so copies pending when a seat's turn starts are one turn. With `notification_coalesce_window_seconds` at its default `0`, one fleet-wide condition raised by every data node costs each granted seat two turns (the first copy's, then one for copies that arrived during it); a window of ten seconds, the alarm interval, makes it one. Nothing holds a transition back, so an alarm that fires and clears more slowly than a turn runs wakes every granted seat once per fire and once per clear while it flaps. A seat may look and do nothing. See [Alarm wakes](../concepts/event-system.md#alarm-wakes) for how a transition reaches the seats, and why a node that dies mid-alarm loses at most a notification, never the state `fleet_health` reads.

## How a node that fell behind catches up

Worklet, Doclet's pages, the identity directory, the artifacts and their datastores, Ask Crewlet's conversations, chat, the usage history, the seats' executor sessions and access history, Gitlet's repositories, the atlas, the Advisor's findings and the agents' emails are each derived on every data node from an ordered log the fleet shares. A node replays each log from where its rows say it stopped, which works only while the log still **holds** those records. A record is trimmed once every data node has applied past it, a backup covers it and it is at least a week old.

A node down long enough, or never run, can wake below what the log holds; waiting produces nothing to replay. It asks the fleet for a **snapshot** (a copy of another member's replicated estate), verifies it against its own requirements and a checksum, and installs it wholesale before anything reads from it. This is automatic, at boot, before the node serves anything, inside its recovery, so an orchestrator's startup probe must allow for it: see [Sizing the startup probe](deployment.md#sizing-the-startup-probe), which sizes it by `stream.tracker_retention.rejoin_window`. The transfer logs `statelog_join_progress` every ten seconds. A fleet with one data node never transfers anything: nobody can donate.

Three things make that work, all per data node (a node without `data` holds no copy to fall behind with):

- **Every data node publishes its own position**, every ten seconds, also while a log has no leader, and at once when it takes a snapshot. The trim reads it; a node that publishes nothing is invisible, and the log is trimmed past records it still needs.
- **Every data node takes snapshots**, into `store.snapshot_dir` (default `snapshots/` beside the store file), no more often than `stream.tracker_retention.snapshot_interval` (default 24h). It declines while catching up, holding a record it cannot decode, short of disk, or counting no other data node, and retries shortly rather than waiting out the interval.
- **Every data node serves them.** There is no designated donor: one that was down would leave nothing to give.

### Who can donate to whom

**Any data node to any other.** Every data node runs every state-log domain whatever its other roles, so a node holding `data` alone is as good a donor as one running every role. A node without `data` neither donates nor adopts.

A **donor that runs other domains than the recipient** is refused: with every data node running all of them, a donor on another build during a rolling upgrade. It is refused from its manifest alone, before any byte moves: an artefact naming no position for a domain the recipient runs would leave the recipient believing it was caught up, with a checkpoint and no rows, and one naming a domain the recipient does not run holds rows nothing there keeps. The joiner moves to the next offer, logging `statelog_adoption_refused` naming the donor, and only if **every** offer was unusable says so, with `statelog_no_snapshot_offered`.

So is a snapshot **from before a broker restore**, where a log that is one history for the fleet holds another record at the snapshot's checkpoint: also before the transfer, and once more after it. The donor's next snapshot is of the restored log. On the usage log, which each node follows from its own rows, such a snapshot is adopted and followed from the first record written since the restore (`statelog_copy_placed`). It is refused where records written since may be gone from the log: where a trim had removed records past the copy the broker came back from, or has removed some since. The refusal says so. [Re-anchor](retention.md#re-anchoring-a-recreated-or-restored-log) that log on the donor, and the next snapshot it takes is adopted.

A node that found no usable offer does not stop. It comes up on the history it has, its reads report the coverage they could not account for, the domains that gate seat admission keep it from claiming work it cannot answer for, and it asks again on a widening interval.

A refusal is only about the **offer** (its transfer, bytes, schema, positions, or a trim that passed it in flight). Two other endings are never logged against a donor:

- **A fault of the joining node's own** before anything is installed: its disk refusing the copy, its store refusing a write, the coordination store refusing the pin on the log's tail. Every other offer would meet the same fault, so the join ends, logging `statelog_join_unable` at error with the fault named. Nothing was installed and the database is untouched, so the node carries on as when nobody could donate: a booting node comes up on the history it has, and a node behind keeps asking on its widening interval, meeting the same fault until what the line names is fixed.
- **Anything after the install.** Once the artefact is renamed into place it is the node's database and the join is an adoption whatever fails next; it never fetches another offer over it. If the node's record of the adoption (its `statelog_adoption` row) cannot be advanced, it logs `statelog_adoption_unrecorded` at error beside `statelog_adopted`, serves on the artefact, and the row stays incomplete. If the artefact cannot be opened, the node has no replicated database open: see `statelog_estate_lost` in [the join runbook](retention.md#the-join-runbook).

**A fleet with no successful backups eventually stops trimming**, deliberately (see [Backup and restore](backup.md)); until it trims, nothing falls below the floor and this path is never needed.

Watch for **`statelog_no_snapshot_yet`** (a warning): a node has never successfully taken a snapshot, and the line says why. A fleet where every data node logs it has no recovery path.

It is logged once per change of reason, not per retry: its appearing means the answer moved, and no repeat does not mean recovery. `crewlet retention snapshots` says what each node holds now.

It concerns the artefact the node **holds**, not what this process has taken, so a restart is silent: a node that snapshotted yesterday and restarted skips for `recent`, still holds a copy a peer can adopt, and has nothing to report.

A **single node** is not a warning. It skips for `sole_node` and says so once, at info, as **`statelog_snapshot_sole_node`**. Nothing is wrong: a solo deployment's recovery artefact is its [backup](backup.md), and the skip ends when a second node joins.

## See also

- [Running one agent somewhere else](satellite-nodes.md): pinning one seat to a host that can reach what it needs, and what that costs
- [Scaling out](../concepts/scaling.md): what a node is, what the fleet shares, and where the constants above (the 45-second TTL, the 25-delivery budget a handoff spends one of) were measured
- [Seat ownership](../concepts/seat-ownership.md): leases, fencing, admission, takeover
- [Control plane](../concepts/control-plane.md): how a config revision reaches every node
- [Deployment](deployment.md): processes, database, broker, probes
