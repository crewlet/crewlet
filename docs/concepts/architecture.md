# Architecture

Crewlet is one Go binary. Start it and a company is running: an HTTP surface,
an event stream, a database, a runtime that holds seats and executes turns,
with no broker to operate, no database to provision, nothing to install beside it.

This page draws that binary at six zoom levels, from its outside boundary down
to the path of a single trigger. It is a **map**: every box belongs to a page
that goes deeper, and [the last
section](#which-page-owns-which-box) says which. The [Overview](overview.md)
carries the one-diagram version.

---

## 1. The boundary

Everything Crewlet needs to *run* is inside the process. Everything it needs to
be *useful* is outside: the surfaces your company works on, the models, and the
tool servers. Two pictures: the round trip (work arrives on surfaces and is
delivered back to the same ones), then the supply.

```mermaid
flowchart TB
    subgraph people["People"]
        FOUNDER["<b>Founder / operator</b><br/>writes the company document<br/>reads the dashboard"]
        HUMANS["<b>Teammates</b><br/>colleagues, some of them<br/>holding seats in the org chart"]
    end

    subgraph proc["<b>crewlet run</b> — one engine, one binary"]
        NODE["<b>A node</b><br/>data · git · ingress · mail · seats · workers<br/><i>embedded event stream · local store file</i>"]
    end

    MCPS["<b>MCP servers</b><br/>stdio children this process supervises,<br/>or remote http endpoints"]

    SURF["<b>Where the work happens</b><br/><i>all optional, all independent</i><br/><b>Chat</b> — a module's<br/><b>Tracker + knowledge base</b> — a module's<br/><b>Code host</b> — a module's"]

    FOUNDER -->|"YAML seed · REST · dashboard"| NODE
    HUMANS --- SURF
    SURF -->|"webhook"| NODE
    NODE -->|"tool calls, made as each agent"| MCPS
    MCPS -->|"the agent's own credentials"| SURF
```

**The engine never calls a third-party app's API on its own account.** It calls
MCP servers, and each seat's server carries *that seat's* credentials
(`role.mcp_env`), so a comment on an issue is written by the agent, not a
service account. The engine's integration packages cover only the *inbound*
half (verifying a delivery, parsing it, deciding whose it is), provisioning,
and two calls a chat transport makes on the seat's own bot token: the working
indicator raised while the seat thinks, and reading back the thread at the
start of a turn woken in one. See [Tool
capabilities](tool-capabilities.md) for why no engine prompt names a vendor tool.

The second picture is what a node reaches while a turn runs. The two dashed
edges are connections a deployment may never make.

```mermaid
flowchart LR
    NODE["<b>A node</b><br/><i>crewlet run</i>"]

    subgraph supply["What a turn consumes"]
        LLM["<b>Models, through harnesses</b><br/>Claude Code · Codex · OpenCode · …<br/><i>on a subscription or an API key —<br/>each harness calls its own vendor</i>"]
        MCPS["<b>MCP servers</b><br/><i>the agents' hands</i>"]
        BOX["<b>Code sandbox</b><br/>where every executor runs:<br/>a container, or this host"]
    end

    OTEL["<b>OTLP collector</b><br/><i>optional — Jaeger, Tempo, …</i>"]
    NATS["<b>External NATS cluster</b><br/><i>optional — a fleet may dial one<br/>instead of embedding the stream</i>"]

    NODE -->|"per phase, per role"| LLM
    NODE -->|"tool calls, made as each agent"| MCPS
    NODE -->|"every seat's executor run"| BOX
    NODE -.->|traces| OTEL
    NODE -.->|"stream + coordination"| NATS
```

**The only hard dependencies are a model and a cell for its executor runs**
(the `local:` backend provides one on the engine host). No sandbox is valid only
for a company with no agent seat or no model yet. No chat, tracker or code host
means fewer surfaces to be reached on and act through; every other one still
routes end to end.

| Outside the boundary | Required? | What it is for | Without it |
|---|---|---|---|
| An LLM provider | **Yes** | Every phase of every turn | Nothing runs |
| MCP servers | In practice | The agents' hands: chat, tracker, wiki, code host | Agents have only the [builtins](agent-runtime.md#built-in-tools) |
| Chat · tracker · code host | No, each | Where triggers arrive and work is delivered | That surface routes nothing |
| Code sandbox | Yes, with agent seats and a model (a `local:` cell is the engine host itself) | Where every agent seat's executor runs: its harness's own detached run | A company with agent seats and a model is refused at `providers.sandbox` |
| OTLP collector | No | Exported traces | Trace ids are still minted and stored on every event row |
| External NATS | No | The stream for a fleet that will not embed it | The process embeds its own (the default) |

---

## 2. Inside one node

`crewlet run` is *the* node; what it does is a config value. `node.roles` picks
from `data`, `gitlet`, `ingress`, `mail`, `seats` and `workers`; declaring none means
all six, the single-process company: it holds the records, serves the API,
the dashboard and its hosted git repositories, runs every agent, and performs
the company-wide duties. A node without `data` holds no copy of the replicated
estate and answers its seats' tools through a node that does; see
[Scaling Out](scaling.md#a-node-that-holds-no-data).

```mermaid
flowchart TB
    ING["<b>ingress</b>: terminate inbound traffic<br/><i>webhooks · REST · /ws/stream · OTLP · probes</i>"]
    GIT["<b>git</b>: serve the company's repositories<br/><i>a disposable cache on this node's disk ·<br/>git run per request · needs ingress</i>"]
    ALWAYS["<b>Always on, whatever the roles</b><br/><i>notifications · reconciler · presence ·<br/>observability edge · chat hub</i>"]
    SEATS["<b>seats</b>: run agents<br/><i>mailbox → batching → turn engine · MCP bridge</i>"]
    WORK["<b>workers</b> — company-wide singletons<br/><i>each on a worker:DUTY lease</i>"]
    STREAM[("<b>Event stream</b><br/><i>embedded NATS JetStream, an embedded<br/>cluster, or an external one</i>")]
    KV[("<b>Coordination KV</b><br/><i>on the stream's own broker</i>")]
    DB[("<b>Store</b><br/><i>two local files this<br/>process owns exclusively</i>")]

    ING --> ALWAYS --> STREAM --> SEATS
    SEATS -->|events| STREAM
    SEATS --> KV
    WORK --> STREAM
    WORK --> DB
    ALWAYS -->|"live push"| ING
    ALWAYS --> KV
    ALWAYS --> DB
    ING --> KV
    ING --> DB
    ING --> GIT
    GIT -->|"code log reads · pushes to a committer"| STREAM
```

The always-on set runs on every node whatever `node.roles` says. `gitlet`
serves anything only for a company that sets [`code.backend: gitlet`](gitlet.md),
and only beside `ingress`, whose listener its routes are on. The three backends
open and close together; on a node without `data` the store is scratch and
holds the node estate alone.

Four of the five groups are **inventories, not pipelines**: no box inside
`ingress`, `gitlet`, `workers` or the always-on set hands work to another box in
the same group.

**What a node holds before it serves anything.** The boot order matters; two
steps exist because of what happens if they swap.

1. The **backends** (stream, coordination, store file), opened together (below).
2. The **core runtime**, on a node that holds `data`: the state log (every registered domain's stream provisioned and its applier started), with the node gate over every identity-claiming log and the [identity estate](identity-and-access.md). On a data node this is unconditional, **with a company or without one**: an unconfigured node is where a Tier A token's session signs in to create its company, and where its first person is invited once the company declares the human seat they will hold; `ingress` requires `data`, so the node anybody signs in on always has it. A node without `data` runs no core: it applies no log, and reaches the estate, identity directory and executor log through a node that holds it. It runs every domain, not just the one a companyless node can use, because a join replaces the whole replicated file, a snapshot names every registered domain, and the trim counts nodes per log. Only **Worklet's, Doclet's and Chatlet's halves** wait for a company (their writers and readers, their lexical index and chat's own, their feeds, chat's message horizon): started here when the node boots on a company that keeps them, or by the first apply that hands it one. On a node without `data` they are the router's remote halves.
3. The **tool catalogue**, equipped onto the company before anything is published: a turn can start the instant the epoch is current, and one that found an empty registry would run a seat with no tools.
4. The **epoch**, built from the revision this node boots on (the last one its engine applied, or an offline change not yet published; [Control plane](control-plane.md#a-nodes-own-store-keeps-three-facts-apart)), organization included, and published. Every reader from here on is a single atomic load. A node that boots on no revision starts unconfigured: the engine never boots on a Tier B file, so a `-company` bootstrap or an `-import-company` file comes in by its import once the node is up. The reconciler then converges the node on the revision the fleet's pointer names.
5. The **node**: its seats, duties and inbound edge.

**One broker and a file.** The stream and coordination are on one broker, the
only backend that is *chosen*, and a two-member fleet is refused, having no
quorum. The store is this node's own file, opened with them because everything
writing to it is driven by them; a node holding one without the others could
hear work it may not do, hold seats it cannot serve, or run turns it cannot
record.

**Coordination lives on the stream's broker**, never a second estate and never
the store file; see [Coordination](coordination.md) for the line between the
two estates and [section 5](#5-where-state-lives) for which fact lives where. On
an external broker it rides the queue's own connection; on the embedded one it
holds a second connection to the same in-process server, shared with the
backup's stream copies so none sits on the read loop
every mailbox consumes through. A node's holds ride a lease connection of their
own on every topology, so no bulk the node sends queues a renewal where the path
shares fairly between connections. The
connections can fail independently, so each is watched: the NATS client closing
one for good stops the node, and a node holds leases only while its data path
answers. Every topology opens the same buckets, the leases' among them: [a single
node is a fleet of one](coordination.md#one-node-has-the-same-store).

**The routes `ingress` terminates.** A path of the REST plane is a row of the table
below this one.

| Route | What it is |
|---|---|
| `/webhooks/mcp-oauth` · `/webhooks/mcp-oauth/client-metadata.json` · `/webhooks/CONNECTION` · `/webhooks/CONNECTION/AGENT` | The webhook routes. A delivery is verified, claimed once per fleet, then handed to the notification service. The last two take the deliveries of the company's modules, each at its connection's name. The two before them are the MCP server sign-in's callback and the engine's OAuth client metadata document. |
| `/` · `/dashboard` · `/static/` · `/favicon.ico` | The dashboard's page and assets, served without a credential: the page that asks for one cannot require one, and it ships no data (everything comes from an authenticated fetch over REST or the socket). `/` redirects to `/dashboard`. |
| `/trips/{connection}` | Where a person comes back to from an app they made or approved for an agent's account at an [installed module's](../getting-started/configuration.md#connecting-an-installed-module) connection, and beneath it (`/go`) the page they left from. Served without a credential, so that it can ask for one: it acts only for the person its session cookie names, with a state made as they pressed the button ([the route](../reference/api-endpoints.md#get-tripsconnection)). |
| `/artifact/{ref}` | An artifact's link on the company's address, served without a credential: it sends a browser to the artifact's page of its own in the dashboard and decides nothing ([ADR-0200](../../adr/0200-an-artifacts-link-opens-it-on-the-companys-address-and-decides-nothing.md)); the page's authenticated reads decide who may open it. |
| `/ws/stream` | The dashboard's only read channel: live pushes (from the observability edge's projector) plus a query channel. It carries no write. |
| `/dictation/languages` · `/dictation/files/{name}` | [Voice dictation](../guides/dictation.md): the languages this node has, and the files of the recognizer that a person's browser runs. What a person says never reaches the engine. |
| `/operator/mcp` · `/operator/act` | The operator catalogue (the tracker, knowledge and chat tools a seat holds), served to a person's own assistant over MCP and to the dashboard's buttons over the act route. Every call acts as the principal the guard resolved: a person writes as the seat they hold, as does a token or service account the identity directory binds to one; a credential bound to no seat writes under its own login and is refused every chat tool, because a room is read and spoken in only as a seat. Always guarded. |
| `/git/{repo}` | A person's git over HTTPS on [Gitlet](gitlet.md): a fetch or push, authenticated by the token bound to them ([Persons and their tokens](gitlet.md#persons-and-their-tokens)), plus a file's bytes and a commit's files as a ZIP, served inert (`/git/{repo}/-/raw`, `/git/{repo}/-/archive.zip`). Answered from a Gitlet node's cache, which the node a request reaches relays to. |
| `/box/git/{repo}` · `/box/gitlet/{repo}` | An executor's git and code reads from inside its box: the run's own token, minted per launch and held to the repositories its run was granted. |
| `/otlp/{token}/v1/{signal}` | Signed-token trace ingest. |
| `/mcp/{token}` | Signed-token tool bridge: one running seat's own tool surface, served to a harness in a box, and the routes its box's browser relay posts to. Per-run, good until the run ends. A session lives in the process holding the seat, which may serve no API, so the node a call reaches relays it to that node over the broker (`internal/httprelay`) and the box dials one address for the whole fleet. |
| `/health` · `/ready` | The two probes; [section 6](#6-one-node-or-a-fleet) says why they answer different questions. |

**The REST plane's paths**, each with everything beneath it. The plane writes
through the state logs and the coordination KV, and reads the store directly; some
of its reads are answers no question on the socket gives.

| Path | What it is |
|---|---|
| `/advisor` | The [Advisor](../guides/advisor.md): its findings, weekly reports and runs, and its review of what each agent may do. |
| `/agents` | The agents with their live state, what each did, its harness memory and its executor sessions. |
| `/artifact-folders` | Creating, changing and deleting a folder of artifacts. |
| `/artifacts` | The [artifacts](artifacts.md), their files and their datastores. |
| `/ask` | A person's own Ask Crewlet instructions, and the company's. |
| `/assistant` | [Ask Crewlet](assistant.md): its conversations, and the proposals and page actions a person approves. |
| `/atlas` | The [atlas](atlas.md)'s reads: its entries, map, log and review. |
| `/auth` | Signing in and out, invitations, password resets and second factors. |
| `/backup` | A backup of a node's store and streams, written on its host. |
| `/backups` | What the fleet has backed up. |
| `/brand` | The company's brand: the kit it adopted and the files it serves. |
| `/budgets` | The token caps, what counts against them, and what they refuse now. |
| `/chatlet` | [Chatlet](chatlet.md)'s rooms and messages, read and written by people. |
| `/config` | The configuration, org chart included: read, written, checked and taken back to an earlier revision. |
| `/containers` | The knowledge base's spaces, and how many pages each holds. |
| `/delegated-decisions` | What delegates decided, and under which rules ([delegated decisions](../guides/delegated-decisions.md)). |
| `/diagnostics` | The defects the engine found in itself, the nodes' recent errors, recent changes and operating insights. |
| `/doclet/pages` | Doclet's pages, read and written by people. |
| `/email` | [Agents' email](email.md): how it stands, its stop, what agents got and sent, and an erase. |
| `/events` | The event log: recent events, one event, and a trace's events. |
| `/executors` | The executors, what each says as it runs, and a person's hold on an agent's browser. |
| `/feed` | What the company did, newest first. |
| `/feeds` | The wake feeds' dead letters. |
| `/fleet` | The nodes: their settings, logs and machines, and adding, starting, stopping and removing them. The broker's membership, and another server's link to it. |
| `/gitlet` | [Gitlet](gitlet.md)'s reads (repositories, changes, reviews, pushes), a repository's verification, and the repair of damaged copies. |
| `/growth` | What agents asked an administrator for at a module's app. |
| `/home` | A person's own Home board. |
| `/iam` | The identity directory: people, their credentials and sessions, and its audit. |
| `/inbox` | A person's inbox, every domain's notices in one list. |
| `/integrations` | Every connected app: how it is wired, and what has arrived through it. |
| `/join.sh` | The script that installs Crewlet on [a new server](../guides/adding-a-server.md). |
| `/knowledge` | What `crewlet knowledge` publishes to the knowledge base, and the tool skills there. |
| `/link-hosts` | Where the company's apps live in a browser, so that a link to one is recognised. |
| `/llm` | The company's models (Settings › Models & Fleets): a credential tested and sealed, a check, a retry, a device sign-in. |
| `/mcp-approvals` | The tool calls a run holds until a person approves them. |
| `/mcp-catalogue` | What an MCP server is added from. |
| `/mcp-checks` | Testing an MCP server before it is saved. |
| `/mcp-probe` | What answers at an address, before an MCP server is added there. |
| `/mcp-servers` | The MCP servers on each node: their state and tools, a check, a retry, a restart. |
| `/mcp-sign-ins` | Where a sign-in to an MCP server stands. |
| `/modules` | The [installed modules](../getting-started/configuration.md#modules), and the store they come from. |
| `/objects` | Going on without an object store that is gone for good. |
| `/operator-notices` | The notices that whatever runs the engine set on the company. |
| `/org` | The charter, and the org chart as anybody signed in may see it. |
| `/query` | Any question of the socket, asked over REST. |
| `/research` | The web pages Ask Crewlet reads from hosts the company lists, and its web searches. |
| `/schedules` | The schedules, when each runs next, and what became of its last fires. |
| `/secrets` | The company's credentials: set, listed, revealed, re-encrypted and deleted. |
| `/setup` | Connecting an integration, and each agent's access to it. |
| `/stream/snapshot` | What the dashboard opens with, for a client without the socket. |
| `/tokens` | What was spent in tokens, by what, and over time. |
| `/tools` | The registered tools, and where each comes from. |
| `/turns` | The agents' turns, and what started each. |
| `/viewer` | Who is asking, and what they may do. |
| `/worklet` | [Worklet](../guides/worklet.md)'s projects and work items, read and written by people, and the retention of the state logs. |

**`workers` runs the company-wide singletons, each held on its own
`worker:DUTY` lease.** A `workers` node holds data too, because the duties read
and write this node's own copy of the replicated estate.
| Lease | Duty |
|---|---|
| `worker:scheduler` | Role- and unit-scoped cron; a fire is published to the stream. |
| `worker:launch-node-watch` | Ends the runs of a launch node gone for good, where another node holds their agent's seat: records each running job lost with it (`launch_node_gone`), or releases a parked run's box. Each node polls, keeps alive and reaps the boxes on its own host itself, with no duty. |
| `worker:maintenance` | The retention sweep over the records that answer "recently" rather than "ever", the retirement of a removed seat's mailbox, open work, executor, executor sessions and emails, and forgetting the chat read state, Home board and Ask Crewlet instructions of a human seat the company no longer has, and applying the harness memory that waits. |
| `worker:integration-reconcile` | The [integration reconcile](integration-reconcile.md) loop: every connected third-party app's pass, on a cadence set by who has to act. |
| `worker:atlas-collect` | The [atlas collect](atlas.md#what-integrations-read) duty: each connected integration's vendor read whole for the atlas, hourly by default, with only what changed recorded on the atlas log, and the deploy and dependency files of each repository at another code host that Gitlet does not mirror, read when its default branch moved. |
| `worker:atlas-wake` | The [atlas wake](atlas.md#the-owning-agent-is-woken-when-its-entry-drifts) duty: the atlas read every five minutes for entries that drifted, and the agent seat that owns each woken, at most once an entry a UTC day. |
| `worker:retention` | The state logs' trim: each domain's floor terms evaluated, what all of them permit purged, and the conclusion published. |
| `worker:iam_sweep` | The identity estate's retention: a sweep record for every bucket that is due, which every data node's applier carries out. |
| `worker:trash-reaper` | The trash's term and the conversations' retention: hourly, purges what has been in the knowledge base's or the artifacts' trash past thirty days, Ask Crewlet's conversations unused for thirty days or owned by a person the identity estate removed, and the seats' executor sessions untouched for `turn_engine.conversation_session.retention_days` (the setting of the revision the fleet's activation pointer names, which a holder that does not run that revision cannot know, and skips them until it can), never one whose turn's run is still live, and the agents' [emails](email.md#for-how-long) after a year, or after 37 days where they reached nobody, each through its domain's own purge or delete record, as the engine. |
| `worker:object-collector` | The [object store](object-store.md)'s collection and audit: hourly, the objects no row names and the uploads that never finished; daily, that every object a row names is there and whole. |
| `worker:storage-count` | Counts the bytes the company's files take from the rows that name them, and each node's newest backup, every minute, and records the count the [object store](object-store.md#the-companys-storage-limit)'s storage limit is held to |
| `worker:fleet-settings` | Brings the running streams to [what the whole fleet has one value of](../guides/node-settings.md#settings-of-the-whole-fleet): every 30 seconds, and at once when somebody changes it, it compares what each stream has with what it is to have, writes the difference, one stream's copies at a time, and records how far they are. After a server is gone for good, it has the streams go on with as many copies as there are others. |
| `worker:node-removals` | [Takes a node out of the fleet](../guides/fleet.md#removing-a-node) that somebody removed, and has one back: every 30 seconds, and at once when somebody asks for it, it looks what is left to do and does the next step, from the copies that others are given to the last log that counts the node. |
| `worker:files-move` | [Moves the company's files](object-store.md#moving-the-files-to-a-bucket) into the store that the whole fleet is told to keep them in: every 30 seconds, and at once when somebody changes that, it looks what is left to do and does the next step, from the nodes that open the store to the last file that is copied. A day later it deletes what they left in the fleet's own. |
| `worker:fleet-keys` | [Renews the fleet's own keys](secret-store.md#renewing-the-fleets-own-keys): every 30 seconds it looks whether the key in use is ninety days old, and once the next one is made, at once and then every second for a minute, whether each node has it. It moves what is sealed under an older key to the one in use. |
| `worker:code-retention` | [Gitlet](gitlet.md)'s retention, every 15 minutes where the company hosts code: the rows of the packs a compaction retired, the purge of the repositories deleted past `code.deleted_retention_days`, the release of a renamed repository's old name once its redirects end, and every seat's idle scratch repository, each step one record on the code log that every data node applies. |
| `worker:box-meter` | The [kubernetes boxes](code-sandbox.md#counting-what-the-boxes-use)' meter: every 15 seconds where the company's boxes run on Kubernetes, reads every box pod in the boxes namespace and the cluster's resource metrics for them, and raises each box's box time and its CPU and memory above the default size in the box meter's shards in the coordination store ([ADR-0197](../../adr/0197-the-fleet-counts-every-kubernetes-box-once.md)). |
| `worker:machine-history` | What each node's machine did: every 15 seconds, counts each node's newest [reading of its machine](../guides/fleet.md#what-each-machine-is-doing) into its minute, and writes one record a minute of them all to the Advisor's log. Not each node its own: a node that died can't write its last minute, and a record a minute per node would fill every data node's operation ledger with them. |
| `worker:delegated-decisions` | [Delegated decisions](../guides/delegated-decisions.md)' sweep: every minute, puts to people each held request that waited on its delegates past its deadline, or whose rule was turned off or its delegates changed, and records each escalation in the access log. |
| `worker:tracker-flow` | Worklet's [flow duty](../guides/worklet.md#notices): every minute, reads every item in progress, records each change of its flow state and tells a person when nobody is moving it ([ADR-0162](../../adr/0162-an-item-in-progress-says-why-it-is-not-moving.md)). Not a `workers` duty: it reads which items a turn is on and which seats are stopped from the live projection, which only a node serving the API folds, so it is held by a node that serves the API and holds the tracker's estate, whatever its roles, asked for only while that node's projection is live and given back the tick it stops being. |
| `worker:tracker-watch` | Worklet's [watch duty](../guides/worklet.md#watching-an-outside-check): every minute, runs each watch whose run has come (a vendor probe or a public URL check, no model turn), records a changed result and wakes the item when the result matches ([ADR-0162](../../adr/0162-an-item-in-progress-says-why-it-is-not-moving.md)). Held where the flow duty is, and only while work pickup runs on Worklet, since the pickup hands the woken item. |
| `worker:issuer-check` | [Asking the OpenID Connect issuer again](identity-and-access.md#the-issuer-is-asked-again-every-hour): every minute, presents each refresh token due, and ends the sessions of a sign-in the issuer says is over or hasn't confirmed in time. Not a `workers` duty: a node serving the API with `api.auth.oidc` set holds it, whatever its roles, and gives it back while its copy of the identity rows is out of service, and after ten minutes without a good answer. |
| `worker:push-notifications` | [Push notifications](humans-in-the-org.md#on-a-laptop-or-a-phone): every 20 seconds, reads what waits on each person with a device and messages their browsers what is new. Not a `workers` duty: it reads what a node serving the API answers, so one of those holds it, whatever its roles, asked for only while that node's copy of the company's rows is caught up and given back the tick it isn't. |
| `worker:chat-prune` | Chatlet's message horizon: hourly, publishes to the chat log the cutoff each room's horizon has reached, which every data node applies as the same delete. A record rather than a sweep, because the rows are replicated and a node's own clock would delete a different set on each. The horizon is read from the revision the fleet's activation pointer names, and a node that does not run that very revision neither prunes nor claims the duty. |

**Five more services run on every node, whatever the roles say, and a sixth on every data node.**

| Always on | What it does |
|---|---|
| Notification service | One fleet-wide group, `notify-inbound`: parse → resolve → valve → wake, publishing the wake to the seat's inbox on the stream. |
| Config reconciler | Polls the activation pointer, applies an epoch, reports in the KV what it attempted and the revision it serves; once an apply succeeds, that revision is what the node boots on. |
| Node presence | The `node:ID` lease in the KV, plus the posture heartbeat. |
| Observability edge | Two routes off one published event: a publish listener writes the store row, a projector pushes it live onto `/ws/stream`. |
| Chat hub | Chatlet's live half, on every node whatever its roles. Hands each committed message to this node's sockets whose reader may see that room; puts a socket in a room's presence on the node's presence hub once the room's visibility admits its reader (who is looking, who is typing, which seat is working; told between nodes in sealed frames, ADR-0038); on a node serving sockets, pushes a person's read state to their own tabs from a watch of the coordination record every node keeps. Raises its seats' working indicators from node start, whether or not the node serves the API, because a seat raises its indicator wherever its turn runs. |
| Usage publisher (data nodes) | Derives this node's own days (what its seats, schedules and the people auxiliary calls were made for spent, ran and read) from the rows its own event log **keeps**, and republishes them to `CREWLET_USAGE_LOG` whenever they move: today and yesterday on every tick; any older day a custody batch settled as kept has changed (back to the event log's 30-day read floor); every day still owed when it stopped, from its watermark, at boot; today and yesterday once more on an orderly stop. Not a duty: a node's event log holds only what its own seats did plus the batches [custody](../guides/deployment.md#custody-the-rows-of-a-node-without-data) gave it from nodes without data, so only it can derive its day. A node without `data` keeps no event log; its spend counts in the day of the data node that keeps its events. |

`seats` is the exception, the one group whose boxes hand work to each other.
This is what a wake becomes after the stream delivers it:

```mermaid
flowchart TB
    subgraph seats["<b>seats</b> — run agents"]
        CLAIM["<b>Seat host</b><br/>claims seat leases, attaches the mailbox<br/><i>acquire → equip → THEN attach</i>"]
        MBOX["<b>Per-seat mailbox</b><br/>durable consumer on<br/>crewlet.agent.SEAT-ID.inbox<br/>+ .control for sandbox resumes"]
        BATCH["<b>Inbox batching</b><br/>drain · partition by conversation<br/>· one digest turn per partition"]
        TURN["<b>Turn engine</b><br/>executor → reviewer<br/><i>node.max_concurrent gates every<br/>segment, a run's collection off<br/>.control included; the run holds none</i>"]
        REG["<b>Per-seat tool registry + bridge</b><br/>the shared catalogue, CLONED,<br/>plus this role's own MCP children"]
        PROV["<b>Provider chain</b><br/>fallback chain over<br/>the seat's harnesses"]
    end
    STREAM[("<b>Event stream</b>")]
    KV[("<b>Coordination KV</b>")]
    RUN["<b>Executor run</b><br/>the seat's harness in a box,<br/>detached from the turn"]

    STREAM --> MBOX
    MBOX --> BATCH --> TURN
    TURN -->|"launches, then parks"| RUN
    RUN -->|"the seat's tools, over the bridge"| REG
    TURN --> REG
    TURN --> PROV
    TURN -->|events| STREAM
    CLAIM --> MBOX
    CLAIM --> KV
```

**Two MCP lifetimes; the difference is a security boundary.** A
`shared: true` server is one company-wide child bound to the **config epoch**.
A `shared: false` server is a *template*: each seat it is granted to gets its
own child bound to that **seat's lease**, spawned before its mailbox opens and killed when the
lease goes. That child's credentials *are* the seat's identity, and two children of one template publish identical tool names. In one shared registry one would shadow the other, and seats would act in the tracker or chat backend as somebody else. So a claimed seat gets its own cloned registry and its own bridge.

**One model call has two layers of failure handling, each owning one
decision.** The backend *classifies* and never retries. The one thing it holds is a spent plan: a harness that reported its
vendor's rate limit (in its structured status or the vendor's words) is
`rate_limit`, and the entry sits out on this node until the reset the
vendor named, however far away, or, where none was named, for 1, 2, 5, then 15 minutes, stepping up with each probe the limit
refuses. The sit-out is node-local, not shared with the fleet: an
entry holds one login, every other node learns the same from its own
calls once per window, and a coordination read before every model call
would put the store under every turn. The fallback chain decides
whether the **model** is worth abandoning and moves to the next one in the
role's chain, publishing a `provider_fallback` event per hand-off,
addressed to the turn, phase and iteration, so a chain that flaps under load is visible on the turn that paid for it. Exhausting the chain publishes `llm_unavailable` and fails
the turn. What a classified failure *says* (log line,
`llm_unavailable`, a turn's error) is the backend's own line: how the harness
exited and the tail of what it printed, or the vendor's sentence for a
spent plan or an expired login.

**The observability edge is two routes, deliberately.**
A published event forks:
- It is written to this node's `crewlet_events` **inline,
in the publishing goroutine**, through a publish listener with no consumer
group, so no two nodes can write one row. A node without the `data`
role has no log, so its listener batches events onto the custody
topic and exactly one data node keeps each batch ([custody](../guides/deployment.md#custody-the-rows-of-a-node-without-data)).
- It is read back off the
broker by an **ephemeral broadcast** subscription on `crewlet.events.>` feeding the live projection, so a dashboard tab on node B shows turns
that ran on node A.

Swap either mechanism for the other and you lose the other's guarantee.

The two sets differ; each exception's reason is in
`internal/events`. A few types are live-only (a per-round progress signal, a
snapshot of the shared token counter): persisting them would fill the log with
intermediate states of rows it already holds finished, or replay a stale counter
as current. What the projection shows and what the store keeps are separate questions.

**The API is served inside the engine's process, and only there.** `crewlet run`
builds it over the engine's own store, broker and coordination plane. A node
without the `ingress` role serves the network only its two
[probes](../reference/api-endpoints.md#probes-on-a-node-without-ingress) on
`api.port`, plus, to its own host's loopback alone, its boxes' tool bridge and telemetry
receiver. A node with `api.port: 0`
serves nothing. `node.roles` changes what the engine
*does*, never whether there is one, so every API answers its node's in-flight
count, seats, posture and applied epoch.

**The listener binds before the boot, and the HTTP surface serves before the
engine starts.** `crewlet run` binds `api.port` (and `api.public` and
`api.artifacts`, where served) once it has checked its
Tier A. Until the node serves, that socket answers as a starting node does:
`/health` `503` while the node recovers its store, broker and copy of the estate (which only the deployment can
bound), `200` from then on while the company's configuration comes up;
`/ready` `503 starting`; every route it will serve `503 starting` with a
`Retry-After`
([While a node is starting](../reference/api-endpoints.md#while-a-node-is-starting)).
`engine.Options.Recovered`
is called once, at that boundary, so a startup probe sized for the store (and,
on a fleet's data node, its join) is never held by a tool server the
company declared.

Then the node's surface takes the socket over, and only after that does the
engine start claiming seats. A seat is not claimed until its per-role MCP
children are up (one subprocess per server per seat: spawn, handshake, `tools/list`). The example company declares no server, its chat, tracker, wiki and code being builtin tools; the same seven seats
with a per-agent server each for a tracker, a wiki and a code host run three
children each, 21 in all. Serving first means the dashboard,
REST API and every webhook route answer in that window, and `/health`
says honestly that the node holds no seats yet: its `seats` list is the seats
claimed so far, which is none. `/ready` carries no seats. Webhooks
arriving in the window wait: a mailbox keeps a letter whether or not anything
reads there yet.

---

## 3. The path a trigger takes

A person mentions an agent in a thread of the company's chat, an installed
module's app. Every hop from that
message to the agent's reply, across a fleet, where the node that *receives*
the delivery is rarely the node that *runs* the seat.

Three legs, one per process that touches the delivery (on a
fleet usually three processes; on one node, three parts of one). Each leg ends by publishing to a subject and the next
begins by consuming it; no hop hides in the seam. The coordination store and event
stream appear in more than one leg; there is one of each, company-wide. Step numbers run 1–17 straight through.

**Leg 1 — the node that took the delivery.** Verify it, claim it, publish it,
and answer the third-party app only once it is on the stream.

```mermaid
sequenceDiagram
    autonumber
    participant V as The chat's app
    participant I as Any node<br/>(ingress)
    participant KV as Coordination KV
    participant S as Event stream

    V->>I: POST /webhooks/CONNECTION/AGENT
    I->>I: verify the signature<br/>(the agent's own signing secret)
    I->>KV: claim the delivery id
    Note over I,KV: A retry that lands on another node<br/>finds the claim taken and is answered<br/>"duplicate" — one wake, however many<br/>copies the third-party app sends
    I->>S: publish RawWebhook →<br/>crewlet.notifications.inbound
    I-->>V: 200
```

**Leg 2 — any node in the inbound group.** It takes the delivery off
`crewlet.notifications.inbound`, works out whose it is, and publishes a wake
onto that seat's own subject.

```mermaid
sequenceDiagram
    autonumber 6
    participant S as Event stream
    participant R as Any node<br/>(notify-inbound)
    participant KV as Coordination KV

    S->>R: one fleet-wide group: notify-inbound
    R->>R: the third-party app's parser: who is this for?<br/>mention · assignee · watcher ·<br/>thread follow · project lead
    R->>R: resolve to a seat through the<br/>org-derived party registry
    R->>KV: notification valve — is this seat<br/>over its rate for the window?
    R->>S: publish ExternalNotification →<br/>crewlet.agent.SEAT-ID.inbox
```

**Leg 3 — the node holding that seat.** Its mailbox is a durable consumer on
`crewlet.agent.SEAT-ID.inbox`. Everything from there is the turn, and the reply
leaves as the agent rather than back down the path it arrived on.

```mermaid
sequenceDiagram
    autonumber 11
    participant S as Event stream
    participant O as The seat's owner<br/>(seats)
    participant B as The executor's box
    participant M as LLM + MCP

    S->>O: the seat's durable consumer,<br/>group agent-HANDLE
    O->>O: drain the backlog, partition by<br/>partition key, one digest per partition
    O->>O: take a slot at node.max_concurrent
    O->>B: launch the executor's run, and park
    B->>M: the run's own model, and the seat's<br/>tools over the bridge
    M-->>B: the reply is posted by the agent's<br/>own chat tool, as itself
    B-->>O: the run is collected, and the reviewer judges it
    O->>S: turn events → crewlet.events.*
    O->>S: ack the delivery
```

Five properties of that path, each the reason a step exists.

**The delivery is claimed before it is published.** Two concurrent retries must
not both wake a seat, and a retrying third-party app reaches whichever node a load
balancer picks, so the claim lives in the fleet's coordination store, not the
receiving node's memory. Publishing comes *before* the store row and
the live push, because the publish is the only step that must happen: a
delivery that reached the stream is worked even if the receiving process
dies next instruction. A failed publish releases the claim and
answers 503, so the app's retry finds the delivery unclaimed.

**Routing is a publish, never a call.** The inbound consumer group is
fleet-wide, so the node that wins a delivery is usually *not* the node running
the recipient. Every resolution goes through the org-derived registry (seat
ids are a UUIDv5 over `(org name, handle)`, so every node computes the same
answer with no database and no running instance), and every wake is a publish to
the seat's inbox subject. Resolving against local state would drop
most of a fleet's mail.

**The mailbox exists whether or not the seat is running.** A seat's inbox is a
durable consumer created with nothing attached; it retains what is
published while no node holds the seat. So a rolling upgrade, a seat moving
between nodes and a node still booting lose nothing. Every node creates a
mailbox for *every* seat in the company, not only for those it runs, and what
is published to a seat before its mailbox exists waits for it.

**One trace covers the whole path.** The webhook edge starts the span, the wake
event carries `trace_id` and `parent_span_id` forward, and every event the turn
publishes hangs beneath it, so a delivery and the turn it woke are one story at
the collector. The same ids are columns on the event rows whether or not a
collector exists.

**Every app arrives on one edge.** The deliveries of every connected module
arrive as verified HTTP on `/webhooks/*` and take every step above. Each delivery is recorded as an `inbound_delivery` event.

A schedule firing, a meet's call or message and a completed executor launch
enter further down: they publish straight to
`crewlet.agent.SEAT-ID.inbox` (or `.control`), and everything from the mailbox
onward is identical.

---

## 4. The path a turn takes

Every trigger that reaches a seat runs the same two-stage turn; a batch of
triggers for one conversation is one turn. What varies is the number of rounds and how long the executor's run works. Every turn parks on that run, so
every turn can outlive the process that started it.

```mermaid
flowchart TB
    WHO["<b>Who is waiting?</b><br/>derived from the trigger's own type,<br/>before any model runs"]
    EXEC["<b>Executor</b><br/>the seat's harness's own run, in a box:<br/>decide, discover, act, then account for it"]
    SUSP["<b>Parked</b><br/>the executor's run, detached in its box:<br/>the turn's state, no conversation,<br/>on the run's record"]
    CHECK["<b>Engine check</b><br/>does the record support<br/>what it says it did?"]
    SKIP["<b>skipped</b><br/>nobody was asking<br/>this seat to do anything"]
    OVERTO["<b>handed over</b><br/>another run of the seat<br/>owes the answer from here"]
    REV["<b>Reviewer</b><br/>is the work any good?"]
    OVER["<b>Override</b><br/>a done that answered in text<br/>on a turn somebody is waiting for"]
    DONE["<b>done</b>"]
    FAIL["<b>failed</b>"]
    AFTER["<b>What the turn leaves behind</b><br/>events · its end on the executor log ·<br/>token spend"]

    WHO --> EXEC
    EXEC -->|"launches its run"| SUSP
    SUSP -->|"collected, minutes or days later,<br/>possibly on another node"| CHECK
    CHECK -->|"no_action, and nothing acted"| SKIP
    CHECK -->|"a claim the record refutes"| EXEC
    CHECK --> REV
    REV -->|done| OVER
    OVER -->|delivered| DONE
    OVER -->|"nothing reached anybody"| EXEC
    REV -->|"self_iterate — carrying the<br/>prior-work ledger"| EXEC
    REV -->|failed| FAIL
    CHECK -->|"handed_over"| OVERTO
    DONE --> AFTER
    FAIL --> AFTER

    DONE:::ok
    FAIL:::danger
    SUSP:::happens
    classDef ok stroke:#46a758
    classDef danger stroke:#ef4444
    classDef happens stroke-dasharray:4 3
    linkStyle 6,7 stroke:#46a758,color:#46a758
    linkStyle 10 stroke:#ef4444,color:#ef4444
```

**Two nested loops.** The outer loop is the turn: executor → reviewer,
re-entered on `self_iterate` up to `turn_engine.max_iterations`. The inner loop
is the model↔tool round trip *inside each phase*, with its own cap:
the executor's harness run by `role.sandbox.max_turns`, else
`providers.sandbox.default_max_turns`, and unbounded where neither sets
one; a constant for the reviewer, which holds one submission tool. A turn is
up to `max_iterations × (executor rounds + review rounds)` priced
model calls, the number to size a budget by, not
"one call per turn". An uncapped run's spend is held by the
seat's and the company's [token budget](../getting-started/configuration.md#token-budgets):
a launch below its floor waits for the window to turn over, and every run is
charged in full when collected.

**One loop where there were two.** The executor decides and acts in one place, so it
carries the whole picture: identity, policies, the team roster, and the
**turn-start prefetch**, three blocks rendered concurrently
*before the turn starts*: the chat thread the turn was woken in, the seat's
open asks, and the atlas entries its ask names. The reviewer's question is narrower and its
prompt smaller: is this round's work right, given the record. A frontier model can do the work while a cheap one
reviews; see [Turn Engine](turn-engine.md).

**Tools are held, not enumerated.** A role with 50–150 MCP tools would send
15–25 KB of tool definitions with every model request. The executor holds every
tool from launch and no prompt lists them: the tool bridge
serves the engine's own tools as one MCP server, `crewlet`, and each of the seat's
MCP servers under its own name, and the harness keeps a large server's tools out
of requests that do not need them (Claude Code's tool search,
OpenCode's Code Mode), as it does for a person ([The tool
bridge](code-sandbox.md#the-tool-bridge--a-seats-own-tools-from-inside-a-box)). A
builtin and an MCP tool are the same to the engine: every call is decided and
recorded as the seat's ([Tool calls on this host](llm-backends.md#tool-calls-on-this-host)).

**A parked turn is why no goroutine is parked anywhere.** Every
executor launch parks its turn: the run is detached in its box, and the turn's
state (bookkeeping, no conversation, since no engine loop re-enters) is written to the run's record, not held in memory. The run
outlives the process; its turn may resume after a restart, on a different
node, days later once a person answers the agent's question. The record carries
an explicit version; a build that does not know it refuses loudly and
leaves the row untouched. A reader for an older version is kept only once a
tag has shipped it.

**Whether anything was DELIVERED is the engine's judgement, not a model's.**
Who is waiting comes from the trigger's own type before the turn starts; what
ran is the tool loop's own record. They are checked three times, in
increasing cost: a delivery claim is refused at decode time where one bounced
tool call fixes it; a claim the record refutes loops the round back without
a review call; and a reviewer's `done` on a turn that answered in text
where a tool was owed is overturned. This guards against a seat that composed a reply and never posted it, and one that posted it
twice.

**Nothing about a turn's shape is ambient.** The configuration a turn reads is
taken by value at the top of the turn from one immutable epoch, so a config
apply mid-turn cannot change the round cap between executor and
reviewer. A turn holds the company it started under until it ends.

---

## 5. Where state lives

Four estates, and which one a fact belongs to is decided by a single
question: **who has to agree on it?** — with the fourth answering a second
question the first three cannot: *and does everybody have to reach the same
answer by the same route?* Beside them sits the one thing that is **named**
rather than held by everybody — the bytes of a company's files, which a
replicated row names and one store the whole fleet shares keeps (below).

```mermaid
flowchart LR
    Q{"Who has to agree<br/>on this fact?"}
    LOCAL["<b>This node alone</b> — the node store<br/><i>one file, one process, exclusively owned</i>"]
    DERIVED["<b>Every node, identically</b> — the replicated store<br/><i>a second file, written by a state log's applier</i>"]
    FLEET["<b>The whole company</b> — coordination KV<br/><i>a bucket per lifetime, on the stream's own broker</i>"]
    STREAM["<b>In flight, or keyed</b> — the streams<br/><i>6 message streams + one ordered log per domain</i>"]

    Q -->|"nobody — it is this node's<br/>own record of what it did"| LOCAL
    Q -->|"everybody, and each derives it<br/>from the same ordered log"| DERIVED
    Q -->|"every node, or the answer<br/>is wrong on all of them"| FLEET
    Q -->|"it is a message, or a<br/>row that has to travel"| STREAM
```

**Why the store is two files and not one.** A snapshot is a copy of ONE
estate: a node too far behind to replay fetches a peer's replicated file and
installs it wholesale, and that file must not carry the donor's audit log or
the bootstrap half of its secret store. Taken from a single
file the artefact would be a copy of everything followed by a delete — and
with no in-place `VACUUM`, the deleted pages ride along in the artefact, the
transfer, the checksum and the integrity check anyway. No transaction spans
the two and no read joins across them.

What each of the four holds, in full:

**This node alone — the store.**

| Tables | What they hold |
|---|---|
| **`crewlet_events`** · `crewlet_event_parties` · `crewlet_turn_origins` · `crewlet_spend_days` | The audit log and its party index: this node's own events, and on a data node the batches of a stateless node's events it **keeps** ([custody](../guides/deployment.md#custody-the-rows-of-a-node-without-data)); every row names the node that published it, so a kept row still says where it happened. The turn-origin index holds every object a turn's start record names as what started it (a chat message, a work item, a schedule, a change on Gitlet, an alarm, a delegated request or a follow-up), each message a coalesced turn took in included, which is how the turns list's `origin=` finds the turn any of them started. The spend-days index holds a spend record's tokens and calls per company day its budget charged them in, the day a usage day counts them in. Both are written with their record and go with it, on the retention horizon and through custody |
| `custody_unsettled` · `custody_unsettled_rows` | The custody batches this node has written and not yet learned whether it keeps, and the identity of every row of each: the fleet decides which data node keeps each batch, create-only in coordination, and a node that crashed between writing a batch and claiming it asks at its next pass and deletes the rows if another node keeps them. The rows are keyed on the event log's own (time, id), so every count that leaves a batch in flight out seeks them from the row it counts — its cost the same beside a few identities as beside the tens of thousands a coordination outage leaves. Normally empty but for the batches of the last few moments; a coordination outage can leave tens of thousands, and a batch whose keeper record [nothing can read](../guides/deployment.md#custody-the-rows-of-a-node-without-data) stays until it ages past the event log's retention |
| `custody_settled` | The custody batches this node has **settled**, kept or not, so a batch the fleet redelivers — an acknowledgement lost — is written nothing: its kept rows stay counted, and a copy another node keeps is not written back. Swept with the event log |
| `usage_rederive` | The days a custody batch settled as **kept** has changed since this node's usage publisher last derived them. Every usage count leaves a batch in flight out, so a kept settle makes its rows count on whatever day they fall — possibly a week back — and the publisher, which fingerprints only today and yesterday, derives every day from the oldest of these through the day before yesterday again (none older than the event log's thirty-day read floor). Written in the settle's own transaction, one row per UTC day the settles' oldest rows fall on, and cleared up to the newest the publisher read once those days are published |
| `usage_day_windows` | The instants each of this node's company days was first cut on, by label. A day the usage publisher derives again — an older one a kept settle or the watermark names, or today and yesterday at the tick the company's `timezone` moves — keeps the cut its first derivation had, so a moved clock never shifts rows between days already published; a day cut for the first time abuts the cuts either side of it, and is clamped by any farther cut it would reach into after a move of more than a day, so the day the clock moved on is longer or shorter and no instant falls in two days or none. Swept with the event log |
| `usage_republished` | The usage log's generation on every data node, and which copy of the replicated estate this node held, as this node's usage publisher last republished every day its event log holds under. A data node whose usage generation rises past it re-anchored its copy and skipped what the others published after a restore, so this node publishes every day again and then records the generations it answered; kept across a restart so a reanchor seen on the first beat after one is still answered. A peer's snapshot is another copy, so every day is published again after one is adopted; one row |
| `usage_owed` · `usage_saved` | The usage records only this node's rows still hold, of any node's days, kept from the moment those rows stop being what the usage log says (a log restored from an older copy, a peer's snapshot about to replace them) until they are on the log again; and which rows were last looked through for them ([Retention](../guides/retention.md)) |
| `usage_start` · `usage_lives` | Which start of this node writes its rows now, the random number that proves the file is the one that ran last, the edition its usage days last went out under, and which usage days each start's rows count in: a restored, emptied or renamed file counts its new rows in days of their own, beside those it published before ([Replication](../guides/replication.md#a-nodes-usage-days-follow-its-file)). Every row of `crewlet_events` and `scheduled_runs` names the start that wrote it |
| `usage_watermark` | The oldest of this node's days its usage publisher has not confirmed published whole — the day before the newest it fingerprinted, or an older one a tick could not settle. A start derives every day from it again, which is how the tail of the day a node stopped in reaches the fleet when it comes back days later; one row |
| `alarm_standing` | The alarm instances this node's tracker has up, each with the instant it was raised, so the first evaluation after a restart says only what changed: a standing alarm is not raised again, one that cleared while the node was down is cleared once with its original instant ([Alarms](../reference/alarms.md)) |
| `mcp_instance_down` | When each tool server instance this node holds stopped serving, so its status and its alarms date an outage from its start after a restart; a row goes when the instance serves again, when no pass starts it here, or when another node holds its seat ([Alarms](../reference/alarms.md)) |
| `node_last_start` · `harness_release_seen` | What this node runs on, so it can say what is not what it was: its release and the settings of its own file as its last start found them, a credential by a keyed digest alone, and each release a harness's runs lately reported here. What moved is a `node_changed` record in the event log ([Event system](event-system.md)) |
| `llm_sign_in_window` | The newest reading of each model sign-in's limit windows this node holds, read back at each apply so an LLM fleet balances on what its members last reported after a restart; each comes back as heard from another node, so a restarted node publishes none as its own until it reads the sign-in again, and one heard over half an hour ago reads as unknown |
| `company_config` · `scheduled_runs` | Every config revision this node has met, with three facts only it can know — the revision it boots on, the fleet's revision as it last saw it, and an offline change it has not published ([Control plane](control-plane.md#a-nodes-own-store-keeps-three-facts-apart)) — and cron bookkeeping. Which revision is the company is the activation pointer, below, never a row here |
| `kb_docs` · `kb_postings` · `kb_terms` · `kb_corpus` | The knowledge search's index over those rows: its documents, each word's list of them, how many of them hold each word, and how many they are and how long together. Built asynchronously behind them and droppable wholesale when the analyzer changes |
| `page_links` | Which pages and tasks link to which page: the **backlinks**, derived by the same indexer from the same bodies it tokenises (`doclet.Links`), so a page answers "linked from" with no scan of anybody's text. Cascades from `kb_docs`, and rebuilt by the same local walk |
| `chat_docs` · `chat_postings` · `chat_index_rooms` · `chat_index_speakers` · `chat_index_writers` · `chat_index_terms` · `chat_index_state` | The **keyword** index over the company's own chat: its documents, numbered in the order they were first met, and its postings, each room's number and statistics, each speaker's number and which of each room's documents they wrote, and how many of each room's documents carry each term — summed over the rooms a search searches, so a score never depends on what is said in rooms its asker cannot read — how far its two forward walks have reached, whether a rebuild is dropping it, a batch at a time, after the replicated estate under it was replaced, and which copy of that estate it was built from — compared on every sweep with the copy's own name for itself (`statelog_estate`), so a replacement is followed even when the process that installed it stopped before saying so. Its own index rather than a corner of `kb_docs`, because a message is a remark about work rather than a statement of it — the same argument that keeps a work item's comment thread out of the knowledge index ([ADR-0071](../../adr/0071-chat-is-a-keyword-corpus-and-takes-no-vectors.md)) |
| `change_docs` · `change_postings` · `change_index_state` | The index of Gitlet changes' words: each change's document (its repository, owner and state and a hash of its title and description), keyed by the millisecond its change's id was minted in, found by the change's id and keyed newest first under each of the three, and each term's postings, keyed by their document's key so that a document's postings are one range of the table's key; how far its forward walk over `code_changes.position` has reached, never past a record this node retains; where its first build began and how far back by id it has reached; the code log's position in the newest snapshot its writes were decided from; and which copy of the estate it was built from, a new copy beginning the first build again over the documents it keeps. A listing narrowed by its words reads it and judges every match in its own snapshot ([Searching changes by their words](gitlet.md#searching-changes-by-their-words), [ADR-0156](../../adr/0156-a-changes-words-are-indexed-on-each-data-node-and-every-match-is-judged-in-the-read.md)) |
| `statelog_adoption` | This node's own history of the peer snapshots it has adopted — which donor's artefact, when the join began and whether it completed. Nothing on the write path reads it: the operation ledger travels inside the snapshot with its own watermark |
| `statelog_diverged` | This node's finding that a log **diverged** from its rows — the broker was restored from an older copy and another record now sits at the node's checkpoint — keyed to the stream, the checkpoint and both records' broker instants. Kept here rather than only in memory because the log can lose the record it was found by (an evicted node's checkpoint stops pinning the trim), and a restart must not then apply the other history on top of these rows. It holds while the checkpoint names the same record, so a reanchor or an adoption is what ends it |
| `statelog_peer_shown` | What a peer's row in the positions register showed of a log that this node [refuses over it](../guides/replication.md#reading-a-nodes-state-log-lines): where the peer stood, the furthest it had ever read, whether it asked what becomes of that, an instant at which its row said so, and the eviction it had gone on after. And the same of each of the peer's logs once its row can't be read any more. A start goes by it where that row is there and can't be read, and by nothing of it otherwise. A node that refuses nothing beside rows that all read holds no row here |
| `statelog_read_to` | How far this node ever read each log: the record, by its log's creation instant and its own broker instant. Kept beside the replicated database rather than in it, since it says [what that one held](../guides/retention.md#a-log-that-ends-before-what-this-node-had-read) once it is lost and the log came back from an older copy. Or that nobody can say, which of the node's records couldn't be read and why, until somebody decides |
| `fleet_keys` | The fleet's own keys as this node last read them, each sealed under the keys in the nodes' files: what it puts back where the coordination store lost one, and what opens its rows while the engine is stopped |
| `stream_identity` | What this node last saw of each stream's identity, which is how it notices one that was recreated underneath it. A per-node **observation** rather than shared state: two nodes can legitimately have seen different generations, so one agreed value would destroy the comparison it exists to make |

**Every node, identically — the replicated store.**

One file, the replicated estate, which every data node holds whole — written by
a state log's applier:
records arrive in one order from the log, every data node applies the same ones,
and the rows plus this node's position on the log commit in a single
transaction. There is no leader
and no node whose copy is the real one.

**Three schema rules hold over every replicated migration**, and they are one
rule underneath: a statement that can abort inside an apply transaction aborts
on every data node at once, so what would be a rare anomaly on one node is a
fleet-wide stalled log instead. **No foreign key** — a cascade is a delete
nobody committed, and an applier removes a row's children in its own statement
list, where the deletion is part of the record's effect. **No `UNIQUE` outside
a primary key** — uniqueness a writer has to see whole is arbitrated on the
record's subject at the broker, where exactly one of two writers wins and the
loser is told; a unique index cannot tell anyone anything, it can only wedge
every applier. **No `COLLATE`** — the default TEXT collation is BINARY, so an
`ORDER BY` reproduces the Go comparison exactly, and the pinned driver accepts
`COLLATE NOCASE`, which would silently collapse `A` and `a` against a
normalisation Go already did once. The node estate is deliberately not governed
by any of them: one file, one process, no applier and no peer, so a constraint
there fails one statement for one caller, which is what a constraint is for.
`internal/store.TestNoReplicatedMigrationDeclaresAConstraintTheApplyCannotSurvive`
is what makes the three real, and it reads past the prose that names them.

**Two writes in the engine are not records**, and each is a column or a row
no record could own: the clear of a duplicate-rank probe flag each node's own
applier sets, and the inbox sweep over rows whose class lets two nodes
legitimately hold different ones. They are named with their reasons in one
place, and a third fails the build — the rule and its exceptions are
`adr/0002`, held by `internal/storegate.TestOnlyTheApplierWritesTheReplicatedEstate`.
A log reanchor is not among them: it writes the framework's own checkpoint,
and the audit row a log that claims identity keeps of it is applied from the
generation record it appends to the adopted log — the usage days keep none.

| Tables | What they hold |
|---|---|
| **`tracker_tasks`** · `tracker_comments` · `tracker_history` · … | The company's work — the tracker's whole state, derived from `CREWLET_TRACKER_LOG` |
| **`pages_heads`** · `pages_revisions` · `pages_titles` · … | The company's knowledge base, derived from `CREWLET_PAGES_LOG`: a page's current body, the immutable revisions behind it, and the title claim that is what makes a name an address |
| **`iam_people`** · `iam_credentials` · `iam_invites` · `iam_sessions` · `iam_revocation_epochs` · `iam_session_generation` · `iam_history` | The company's identity estate, derived from `CREWLET_IAM_LOG`: the people and machines who can act, the verifiers they prove themselves with, the invitations that enrolled them, their sessions, the two counters that end sessions, and the authentication trail — see [Identity and Access](identity-and-access.md#the-seven-tables) |
| **`usage_tokens`** · `usage_turns` · `usage_reads` · `usage_tool_calls` · `usage_schedule_runs` · `usage_schedule_superseded` · `usage_person_tokens` | What each node's seats, schedules and people did each company day (spend by phase, worker, model and provider slot; ended turns and how they ended; the pages seats read; their turns' calls to each MCP server's tool, counted per outcome, never an argument or a result; every fire its scheduler sent, and every fire its seats did not run because a later one ran in its place, which a schedule's history joins by trace; and what auxiliary calls spent for a person, a question answered on the operator surface, filed under the human seat they hold rather than an agent id), derived from `CREWLET_USAGE_LOG`. Every data node publishes its own days and applies everyone's (a node holding no data has its events, and so its spend, kept by a data node through custody and counted in that node's day), so spend history is answered fleet-wide and outlives the node that spent it (ADR-0020). Kept 181 days, aged out by the applier rather than a sweep |
| **`artifacts`** · `artifact_versions` · `artifact_objects` · `artifact_assets` · `artifact_source_claims` · `artifact_shares` · `artifact_pins` · `artifact_reads` · `artifact_history` · `artifact_usage` | The company's artifacts, derived from `CREWLET_ARTIFACTS_LOG`: each artifact's head and owner, its retained versions with their canonical manifests (a hundred unlabelled ones plus every labelled one), the objects those versions and its live assets name, its republish-in-place address, who it is shared with and at what role, each person's pins and when they last opened it, what happened to it (a year of history, refusals included) and the company's counters the stamped quotas are enforced against. The bytes are the [object store](object-store.md)'s, and `artifact_objects` and `artifact_assets` are declared in its references so the collector never deletes a file a retained version or a live asset still names |
| **`artifact_data_stores`** · `artifact_data_collections` · `artifact_data_paths` · `artifact_data_docs` · `artifact_data_fields` · `artifact_data_writes` · `artifact_data_touches` · `artifact_data_usage` | Each artifact's datastore, derived from `CREWLET_ARTIFACT_DATA_LOG`: the store's catalogue row (its schema version, its on-disk footprint and its state digest), its collections with their columns and rules, the field paths interned to compact integers, every document as its canonical body with who created and last changed it, the field index a query is compiled against, seven days of history (at most 8 MiB per store, each row carrying who wrote, the verdict, the values each changed field held before and after, and the digest the store held after it, which is what an undo and a cell's history read), which documents each history row changed, and the company's footprint the plan quota is enforced against. Every data node decides each write from the authority stamped into it and the rows alone, so a refusal is the same refusal on every data node |
| **`code_repos`** · `code_refs` · `code_packs` · `code_pushes` · `code_protections` · `code_changes` · … | The company's [git repositories](gitlet.md) as rows, derived from `CREWLET_CODE_LOG`: each repository's settings and protection rules, its refs, the pack bundles its pushes stored, the pushes themselves, and the [changes](gitlet.md#changes) proposed on it with their descriptions, authors and revisions. A pack's bytes are not a row: each is one object in the [object store](object-store.md), named by its `code_packs` row. `code_activation` holds the activation fence — the newest configuration activation whose reconcile of `code.repos` has published one — which refuses an older activation's decision about any repository |
| **`assistant_conversations`** · `assistant_turns` · `assistant_messages` · `assistant_steps` · `assistant_cards` · `assistant_proposals` · `assistant_files` · … | Each person's [Ask Crewlet](assistant.md) conversations, derived from `CREWLET_ASSISTANT_LOG`: every conversation and its turns, the messages, steps and cards its owner saw, the proposals they decided, the files attached to it or delivered into it, an administrator's recorded compliance reads, and the marker a purge or a person's erasure leaves, so that a redelivered record cannot bring a conversation back. What a person said and saw is sealed under the fleet keyring before it is published, so the rows are the same bytes on every data node and say nothing without the keyring. A file's bytes are the [object store](object-store.md)'s, and `assistant_files` is declared in its references. The trash reaper purges a conversation nobody has used for thirty days |
| **`chat_channels`** · `chat_members` · `chat_messages` · `chat_reactions` · `chat_deletions` · `chat_verdicts` · … | The company's own chat, derived from `CREWLET_CHAT_LOG`: its rooms and who is in each, every message with its thread, mentions and reactions, the marker an erase leaves so that a redelivered post cannot bring back what the company destroyed, and what the applier decided about each message record — applied, or refused and why — which the writer reads back and keeps for the operation ledger's thirty days, beside the highest position that horizon has let go (`chat_verdicts_lost`), so a decision nobody keeps any more reads as one nobody can vouch for rather than as a message never said |
| **`executor_sessions`** · `executor_session_tombs` · `executor_seat_removals` · `executor_session_serves` · … | Each seat's executor sessions, derived from `CREWLET_EXECUTOR_LOG`: one row per turn whose executor captured its harness's session, naming the sealed object in the object store that holds it, with the turn's ending (how it ended, whether its reply was delivered, the work item it was charged to, whom it worked for and whose words came with that) and what its first launch read of its conversation — the position, and the turns that read handed out, which are what its end absorbs; the ended turn whose session that read handed it, which the turn's `begin` names on its row — the row's start, where the begin lands before any capture — and which that row holds against every release but a retirement while the turn has kept no session of its own; the tombstone that keeps an ended or removed turn from being captured again; where a removed seat's rows were removed, which refuses a capture or an end decided before that and landing after; how each turn whose row a later one's end took had ended (`executor_ended_turns`) and which other conversations it had served (`executor_ended_serves`), for a run of the seat that waited meanwhile; and each other conversation an ended turn served, its run having read a wake of it, which reads the turn's row as its own ([ADR-0073](https://github.com/crewlet/crewlet/blob/main/adr/0073-a-seats-executor-session-is-a-sealed-object-its-turns-row-names.md)) |
| **`access_told`** · `access_certificates` · `access_commands` · `access_verdicts` · `access_growth` · `access_seat_removals` · … | Each seat's access history, derived from `CREWLET_ACCESS_LOG`: what each turn of a seat was told about its own access (the snapshot it ran under and the changes since the seat's previous told record, the newest of which is the seat's baseline), every SSH certificate the engine signed (its public facts, never a key) and every SSH command it ran or a person denied, the command's text sealed under the fleet keyring and only its stdin's and output's sizes and digests kept, and every verdict on a [delegated request](../guides/delegated-decisions.md), its subject and its giver's words sealed the same way, and every step of a growth act (a call made, a held call's ask, answer and outcome), with digests, bounded values and money in micros, never a credential, a person's data or published text. Kept for the company's `access_history.retention_days` ([ADR-0103](../../adr/0103-a-seats-access-and-its-ssh-sessions-are-records-on-a-log-of-their-own.md)) |
| **`atlas_entries`** · `atlas_claims` · `atlas_purges` · … | What people record about what the company runs on, derived from `CREWLET_ATLAS_LOG`: each entry a claim was made about, every claim with its source and when it was seen (a voice's newer claim on a fact replaces its older one, which stays as history), and a marker per purged entry or value that keeps it from coming back. What the engine already keeps is never copied here: the [atlas](atlas.md) computes it when it is read. |
| **`advisor_findings`** · `advisor_keys` · `advisor_finding_history` · `advisor_runs` · `advisor_reports` · `advisor_alarm_episodes` · `advisor_machines` · … | What the [Advisor](../guides/advisor.md) found and what became of it, derived from `CREWLET_ADVISOR_LOG`: each finding key with its hold and the fixes that did not take, every episode of it with its current revision, what the Advisor's model found when it looked into it and its history (who moved it, when, the facts that moved, and what the Advisor did by itself), the Advisor's runs, its weekly reports, the alarm episodes its detectors read and what each node's machine did, added up by the minute, by five minutes and by half hour. Kept on the domain's own retention: closed episodes 90 days, runs, alarm episodes and what the machines did 30, reports 26 weeks |
| **`email_messages`** · `email_counts` · `email_blocked` · … | [Agents' email](email.md), derived from `CREWLET_EMAIL_LOG`: one row for every email an agent gets or sends, with where it stands and when somebody has to look at it again; how much of each limit on them is used up; and the addresses nobody writes to first any more. An agent's handle, states, times, sizes, whether an email left encrypted, what the checks said, which emails belong together and whether the other side is one of the company's people, a system or an outsider stand in the clear. The other side's address and name, the subject and the ids of messages are sealed under a key of the company's own, and a row is found by keyed hashes of them. What an email says is a file in the [object store](object-store.md), one for each and sealed under the same key, which its row names (`email_messages` is declared in the store's references) |
| `statelog_cursor` · each domain's operation ledger and deferred records · `statelog_ops_lost` · `statelog_ops_lost_kind` · `statelog_consumed` · `statelog_reanchored` · `statelog_left_out` · `statelog_estate` | Where this node is on each log, which operations have already been applied — a record that travels inside a snapshot — and how far back that record may have lost rows to the sweep, so a retry older than that is answered `unknown` rather than applied twice. A ledger that sweeps one kind of operation sooner than the rest — the identity estate's sessions, after an hour — records that kind's loss on its own, so every other kind is still vouched for over the month. Any record a newer build wrote that this one cannot decode. Which records of each log the rows hold, by position and broker instant, back to what the trim removed, and each eviction, readmission and re-anchoring for good: a node that would adopt a snapshot asks whether it holds its own newest one, and who is evicted after a restore is asked of these. Every re-anchoring the rows stand after: which older records it made void, and the record that opened its generation. Which records the rows left out because they build on what a re-anchoring gave up. And the one framework row that differs on every data node: which **copy** of the estate this file is, a random name minted for every snapshot a join installs, before the install, and for a file the node created itself, when the engine first opens it — so what a node derives from these rows by a walk that only moves forward, the chat keyword index and the index of changes' words, can tell its rows were replaced or started anew, and the usage publisher that every day is owed again |

**The whole company — coordination KV.**

| Bucket | What it holds |
|---|---|
| **`crewlet_leases`** | `node:` · `seat:` ownership, and nothing else. The bucket's age **is** the lease TTL, or longer where [a single node's was shortened](coordination.md#the-lease-ttl-bounds-seats-and-presence-only) |
| **`crewlet_duties`** | `worker:` ownership, and every other lease, Worklet's `move:` · `merge:` claims among them. Each record is judged by its own deadline; the bucket's age only has to outlive the longest duty |
| **`crewlet_epochs`** | The fencing counter. A lost record does not reset it, though the next number can be below the last [where the clock reads earlier than that](coordination.md#one-node-has-the-same-store). Its tokens are written into records that outlive the process, so no age at all (see below) |
| **`crewlet_config`** | The activation pointer — its own revision **is** the epoch — and the sealed company document it names, `body.<sha256>` |
| **`crewlet_status`** | One key per node: the epoch and revision it last attempted, how that went (`error` or `degraded` is a refusal), and the revision it serves. A refused re-activation of the revision a node already runs names one revision in both, so a refusal is read from the status, never from the two differing |
| `crewlet_node_status` | A node's [status record](coordination.md#its-status-record) as rows, each its own key of at most 16 KiB: `node_status.<node>` (its runners, what it runs on, the runs of its seats waiting for an operator, the waiting harness memory it can open, which of the fleet's keys it has and its backup schedule), one `mcp_status.<node>.<server>` per MCP server, one `model_status.<node>.<entry>` per model entry, `machine_status.<node>`, `box_pods_status.<node>` (on the node that counts the boxes on Kubernetes), `error_status.<node>`, `alarm_status.<node>`, `mail_status.<node>`, `files_status.<node>`, `clock_status.<node>` and `ending_status.<node>` (the runs it can't close); beside its presence rather than on it, each row counted only at the epoch of the node's own row and its presence. The bucket's age, the same minute as `crewlet_status`, removes a dead node's |
| **`crewlet_ledger`** · **`crewlet_claims`** · `crewlet_spends` · `crewlet_notices` · `crewlet_issuer_checks` · `crewlet_fires` | Turn completions, a seat's runs that are over and came with an outsider's words, webhook delivery claims, the spent markers of one-time setup states, when the identity issuer last said a session or an account of its is over, what it is asked again with for each sign-in, scheduled-fire claims and how far the schedules are settled |
| `crewlet_rebases` | The instant a unit of work's writes are minted at when its own start is older than the operation ledger remembers, so a crash re-run, a retried resume or the next half of the turn mints where the attempt before it did. The bucket's age, 30 days, is the ledger's retention |
| **`crewlet_token_windows`** · `crewlet_rate` · `crewlet_counter_windows` | The token counters (one record per scope, a slot for each calendar window, aged 32 days past its last charge), the rate windows of the notification valve and of a person's Ask Crewlet turns, each window at most a minute wide and kept three, and the counter windows up to a day wide, aged three days: the requests a [delegate](../guides/delegated-decisions.md) may allow in an hour and the records an agent may make in the [atlas](atlas.md#what-agents-record) in a UTC day |
| **`crewlet_secrets`** · `crewlet_sandbox_runs` | The company's sealed credentials, every agent seat's executor run |
| `crewlet_meets` | Every meet between agent seats: who was called, who joined and in which run, who declined or left and why, how far its messages have counted and how it closed. It holds no words but the meet's title: the messages and the outcome are on the event rows and in the sessions. **No age**, as the channels: an age cannot tell an open meet from a closed one |
| `crewlet_follows` | The chat threads each seat follows, and the conversations of a module's app it is in, so the next reply wakes it whichever node claims that delivery. The bucket's age, 90 days, is the last-activity horizon |
| `crewlet_harness_pending` | What a run changed in its harness's own memory while no node could apply it, sealed, one record per capture until one is applied. **No age**: an expired one would be memory the seat lost. The one bucket with a ceiling, 256 MiB reserved whole, and the one a company [short of room](../guides/deployment.md#the-minimum-room-for-a-fresh-node) does not have |
| `crewlet_chat_reads` | Per human seat — how far its person has read in each room of the engine's own chat, what they have muted and whether they are in do-not-disturb, inherited by the seat's next holder. **Not on the chat log**, deliberately: a cursor is a fact about one reader's attention that nobody replays and every data node would otherwise apply, and at a realistic flush rate it is the highest-volume thing the company writes. **No age** — an expired cursor would mark a room its reader had finished as unread |
| `crewlet_objects` | The `object-collector` duty's **last report**, replaced by each pass so every node's `/fleet` shows it whoever ran it, the `trash-reaper` duty's, which the next holder of the duty resumes from, and the `storage-count` duty's last count, which every node's store holds a put to. **No age**: each stands until the next one replaces it |
| `crewlet_custody` | Which data node keeps each batch of a stateless node's events: claimed create-only by the data node that wrote the batch, after it wrote it, so exactly one node's log keeps it ([custody](../guides/deployment.md#custody-the-rows-of-a-node-without-data)). The bucket's age, 32 days, outlasts the event log's retention, so a node settling a batch it wrote before a crash always finds the answer |
| `crewlet_uploads` | The bytes an artifact's upload intents have **reserved** and no record names yet: one ledger of every hold the company has outstanding, written by compare-and-set so two intents racing for the last of a budget cannot both win, and one record per upload naming the keys the engine minted for it and how far each transfer got; and each seat's ledger of the sessions its runs saved as they worked, written the same way, so a seat's saves awaiting the collector stay within its session budget. The bucket's age, 30 hours, outlasts the longest hold a reservation or a save keeps (until the [object collector](object-store.md) could have deleted the bytes), so an abandoned upload's record and a removed seat's ledger go on their own |
| `crewlet_deliveries` | Every webhook delivery the edge took of a vendor that can be asked to send it again (the apps of some installed modules), by the vendor's own delivery id, the last delivery taken at each address whose app gives up on one that fails, and when the webhook edge last served, with its last absence of an hour or more and when the memory began. The bucket's age, eight days, outlasts the longest window a vendor redelivers in (the week a module may say), so a redelivery is answered as a duplicate however late it comes ([Webhook Catch-up](webhook-catch-up.md)) |
| `crewlet_integrations` · `crewlet_mailboxes` | Each surface's reconcile status, and the seat mailboxes that may exist so a removed seat's can be retired |
| `crewlet_atlas_sources` · `crewlet_atlas_source_refreshes` · `crewlet_atlas_code_scans` | The [atlas](atlas.md)'s standings and asks: each source's standing (its last complete read, that read's calls and withheld values, its last fault, the listings it was refused, and the entries it has stopped seeing since when); a person's ask that a source be read now, until the collect duty honours it; and each scanned repository's standing, with each forge's for its repositories' files under keys of their own. **No age**: an expired standing would read as a source never read or a repository never scanned, and an expired ask would be dropped before the duty reached it |
| `crewlet_statelog_positions` | **A class for each of its key families** ([What one key holds](coordination.md#what-one-key-holds)). Four answer what the log may delete: each node's position per domain; the trim holds a backup or a join takes; what each node's newest backup and each log's newest operator acknowledgement cover, which is the only input each log's backup term has; and the floor the trim published, with the term holding it and how long it has been holding — the last is the one nothing can re-derive, because a duty that moves on a lease carries no memory across the move. **No age at all**, and this is the one where an age would be worst — an expired position reads as a node that has applied *nothing*, which either pins the trim for ever or, read the other way, deletes records that node still needs. Every other family beside them is a class of its own: a seat's pause, the stop of agents' email, an MCP server's listings and checks, a model's checks, an OAuth grant, [where the company's files are](object-store.md#one-store-per-fleet) and the rest |

Every key of every bucket is of a class its bucket declares, held to the class's bound and read in the time that bound takes to cross ([What one key holds](coordination.md#what-one-key-holds)).

**In flight, or keyed — the event stream.**

| Stream | Subjects |
|---|---|
| **`CREWLET_AGENT`** | `crewlet.agent.>` |
| **`CREWLET_NOTIFICATIONS`** | `crewlet.notifications.>` |
| **`CREWLET_EVENTS`** | `crewlet.events.>` |
| **`CREWLET_CONFIG`** | `crewlet.config.>` |
| **`CREWLET_DLQ`** | `dlq.>` — *deliberately outside* `crewlet.*`. Kept by the event stream's age: a subscription's poison for an operator to read, and a wake feed's dead letters on `dlq.changefeed.>` — a record no node could read in the hour its feed handed it back, kept whole with its sealed frame — which the first node whose feed starts able to read one replays and drops, or an operator who has given its wake up discards (`crewlet feeds discard`) ([Dead letters](event-system.md#dead-letters)) |
| **`CREWLET_CUSTODY`** | `crewlet.custody.>` — the events of nodes without `data`, in batches, until one data node keeps each; a mailbox aged at the event log's horizon. *Outside* `crewlet.events.*`, whose broadcast every dashboard streams |
| **`CREWLET_FAILED`** | `failed.>` — *one message per subject*: an empty mark for each subscription message a delivery failed **as itself**, written by the member that failed it and read by whichever member's return spends the message's budget, so a message one member failed is kept with the poison though another member handed its last delivery back ([Dead letters](event-system.md#dead-letters)). Deleted once the message is settled, and kept no longer than the event stream's age |
| **`CREWLET_TRACKER_LOG`** | `crewlet.tracker.log.>` — **the write-ahead log the replicated estate's tracker tables are derived from.** One subject per object, which is what makes the subject the unit two writers contend on; retention is bounded by durability rather than by age. Two of its subjects carry no object at all: **`…log.barrier`**, which every `linearizable` read appends one record to and then waits through what precedes it — every record that writes a row committed, and no barrier's commit waited for, since a barrier writes no row on any node; the acknowledgement is what proves a quorum agrees on a position, where a field read can be served by an isolated former leader; and **`…log.rankorder.<PROJECT>`**, which is where a board drag is arbitrated, so two people reordering one project's board contend and two reordering different ones never do |
| **`CREWLET_PAGES_LOG`** | `crewlet.pages.log.>`, **the ordered log the replicated estate's knowledge base is derived from**. The same shape as the tracker's: one subject per object, so two writers saving one page contend at the broker and two saving different pages never do. Retention is bounded by what every data node has already applied rather than by age, because a page is a fact for the life of the deployment and removing one is a decision somebody takes rather than a horizon that reaps it while a person is still reading it |
| **`CREWLET_IAM_LOG`** | `crewlet.iam.log.>`, **the ordered log the replicated estate's identity tables are derived from**. It is the one where the SUBJECT IS THE CONSTRAINT: the replicated estate forbids a `UNIQUE` index outside a primary key — a constraint violation inside an apply transaction aborts it deterministically on every data node at once, which here would be every login in the company — so there is no uniqueness check anywhere in the schema, and what keeps two people from taking one address is that every write that sets or frees an address, a login or a seat is ONE record on ONE subject, `…log.directory`, decided in a snapshot of every row: two such writes contend at the broker, and the second is decided again against the first. A session arbitrates on its own lineage, `…log.session.<lineage>`, and a person's content on `…log.person.<id>`. A session writes one record when it opens and one when it closes and nothing in between — a re-issue moves a deadline inside the signed bearer and records nothing — so this log grows with sign-ins rather than with requests |
| **`CREWLET_USAGE_LOG`** | `crewlet.usage.log.>` — the one **compacted** state log: one message per (kind, node, company day, seat, schedule or person), each the object's whole cumulative value, republished by the node that owns the day whenever it moves and aged out after 181 days. The node is part of every subject and derives its own days alone; a day the log lost is put back by any node that still holds it, so every append is conditional on the subject's last message |
| **`CREWLET_ARTIFACTS_LOG`** | `crewlet.artifacts.log.>`, a state log, strict and identity-claiming: every create, publish, rollback, share, transfer, trash and purge of an artifact. Every record that adds or removes an object reference arbitrates on the artifact's own subject, `…log.artifact.<id>`, so the broker orders every carry of a file against every removal; a republish-in-place address is a create-only `…log.source.<owner>.<token>`, an asset rides `…log.asset.<artifact>.<asset>` and a person's pins `…log.reader.<seat>`. A record the applier's rows refuse (a head that moved, a carried object no longer named, a quota crossed) is applied as its history row with the reason, on every data node alike |
| **`CREWLET_ARTIFACT_DATA_LOG`** | `crewlet.artifactdata.log.>`, a state log, strict and identity-claiming: every write, undo, schema change and purge of an artifact's datastore, on one subject per store, `…log.store.<artifact>`, because the store is the unit a batch is atomic over. A write is **sequenced**, not arbitrated: it carries no expectation, the log orders it against every other write to that store, and the applier decides it, guards and quotas included, so two people editing one sheet never contend at the broker. A schema change is arbitrated on the same subject, so it is decided against every write it migrates. A write the rows refuse is applied as its verdict, with the reason, on every data node alike |
| **`CREWLET_ASSISTANT_LOG`** | `crewlet.assistant.log.>`, a state log, strict and identity-claiming: each person's [Ask Crewlet](assistant.md) conversations, their turns and the proposals they decide. A conversation's own subject, `…log.conversation.<id>`, orders its create, its title, its purge and the opening of each turn, so a conversation has one running or parked turn whichever node opens it; a turn's, `…log.turn.<conversation>.<turn>`, orders its park, resume and close and carries its messages, steps and cards; a proposal's, `…log.proposal.<conversation>.<proposal>`, orders its decision, so two approvals on two nodes come to one; and a person's, `…log.owner.<person>`, carries the one record that erases every conversation they own. Every message, card and preview is sealed under the fleet keyring before it is published. A turn's live frames never reach it: they cross the fleet on `crewlet.assistant.live`, outside this stream, and are not stored |
| **`CREWLET_CHAT_LOG`** | `crewlet.chat.log.>`, **the ordered log the replicated estate's chat tables are derived from**. It carries TWO disciplines on one stream ([ADR-0046](../../adr/0046-a-message-is-sequenced-on-its-channels-subject.md)): a room's own state — topic, purpose, membership, archive, retention — arbitrates on `…log.channel.<id>` like any other object, while a message is SEQUENCED on its room's `…log.message.<id>`, one subject per room rather than per message, carrying no expectation, because two people talking in one room are not racing for anything and an expectation there would answer a conflict on a message somebody typed — and decided by the applier at its position, which writes a verdict per message record (`chat_verdicts`) that the writer reads back, so a post into a room archived just ahead of it, an edit of a message taken back just ahead of it or a reaction past the cap is refused to its writer rather than answered as said. A message's scope is its room's, because the applier numbers a room's messages in log order and that order is deterministic only while a record a node defers holds up its whole room |
| **`CREWLET_EXECUTOR_LOG`** | `crewlet.executor.log.>`, a state log, strict and identity-claiming: a turn's first read of its conversation (its `begin`, which the turn's first launch publishes), every capture of a seat's executor session, every turn's end and every retention or removed seat's delete. Every record about a turn arbitrates on its CONVERSATION's subject, `…log.conversation.<seat>.<digest of the conversation's key>`, so a conversation's head, what a turn's end absorbs and which attempt at one unit of work survives are decided in log order; a removed seat's delete is on `…log.seat.<handle>`. The sessions' bytes are never on it: each is a sealed object in the [object store](object-store.md) its row names |
| **`CREWLET_CODE_LOG`** | `crewlet.code.log.>` — the ordered log a repository's refs, packs and settings move on, strict and identity-claiming: one subject per repository and one per repository name, so two pushes to one repository contend at the broker and exactly one record lands per round, and two creates of one name contend for it. The node that commits a repository's pushes takes them in order and puts every push queued behind a record in flight into the next one (group commit, up to 64 a record), so a burst of pushes costs a record a batch rather than a record a push, and a push is reported `ok` only once the row its record wrote is read back. A push record names its pack bundle and never carries it — the bytes are the object store's — so the log grows with how often a company pushes, not with how large its repositories are |
| **`CREWLET_ACCESS_LOG`** | `crewlet.access.log.>`, a state log, strict and identity-claiming: one record per turn a seat was told something about its access (`…log.told.<seat>.<turn>`), per SSH certificate (`…log.certificate.<seat>.<serial>`) and per SSH command (`…log.command.<seat>.<id>`), each created once, so a retried write lands once and a second write for the same turn is answered as already recorded. A removed seat's told records go with a record on `…log.seat.<handle>`, and an hour of records past the retention with one on `…log.expiry.<hour>`, which the trash reaper publishes. A turn's dispatch reads its seat's baseline at `linearizable` |
| **`CREWLET_ATLAS_LOG`** | `crewlet.atlas.log.>`, a state log, strict and identity-claiming: one subject per [atlas](atlas.md) entry (`…log.entry.<entry id>`), on which every claim a person makes about it arbitrates on the entry's own version, one per purged value (`…log.value.<digest>`), and one per expired hour (`…log.expiry.<hour>`). |
| **`CREWLET_ADVISOR_LOG`** | `crewlet.advisor.log.>`, a state log, strict and identity-claiming: one subject per finding key (`…log.finding.<key id>`), on which every record about every episode of the key arbitrates on the key's own version, so a key has at most one open episode; one per run (`…log.run.<id>`), per weekly report (`…log.report.<week>`), per alarm series (`…log.alarm.<series id>`), per minute of what every node's machine did (`…log.machines.<minute>-<part>`, one part unless the fleet's take more than a record holds) and per day's expiry (`…log.retention.<day>`). |
| **`CREWLET_EMAIL_LOG`** | `crewlet.email.log.>`, a state log, strict and identity-claiming: every step of every [email](email.md) of the company's agents, all on ONE subject, `…log.book`. A budget, a place kept for an answer and the emails of a thread belong to many emails at once, so each decision is made on the rows that the one before it left: of two servers that decide at once the broker takes one, and the other decides again. Every data node runs the log, with email off too. The other side's words are sealed on it, and what an email says is an object of the [object store](object-store.md) that its row names |
| `OBJ_crewlet_files` | `$O.crewlet_files.>` — the [object store](object-store.md)'s bucket, `crewlet_files`, on the default `nats` backend only: one object per upload, named `files/<key>` by a key minted for that upload and never reused, and kept as a run of 128 KiB messages in NATS's own object store format. An ordinary stream at `stream.replicas` copies, so the company's files survive what its logs survive and every backup snapshots it with the rest. Absent when `store.objects.backend` is `s3` |

**Named, not replicated — the object store.** One kind of state answers "who
has to agree on it?" with *the row does, and the bytes do not*: the content of
a company's files, and of the sessions its seats' executors leave (sealed, one
object per capture, each named by its turn's row of the executor log). The row naming a file — its path, its version, its size and
SHA-256, and the key of the one object holding its bytes — is in the replicated
store like every other tracker row. The object itself, stored once per upload
under a key minted for it, is kept in **one store the whole fleet shares**
(`store.objects`):
by default a JetStream object store bucket on the fleet's own broker,
`crewlet_files`, backed by the stream **`OBJ_crewlet_files`** at
`stream.replicas` copies like every other stream, or an S3-compatible bucket.
The files [go from one to another](object-store.md#moving-the-files-to-a-bucket) while the company works.
Every node reaches it directly, a node without `data` included. Nothing here is
derived by replay, and the engine places nothing: the store keeps its own
copies, and the one thing the engine runs beside it is the `object-collector`
duty, which deletes the objects no row names, abandons uploads that never
finished, and audits that every object a live row names is there and whole. See
[Object Store](object-store.md).

**Mailboxes and event history are different kinds of stream.** The three
mailbox streams are *work queues* — a message lives until the one group that
reads its topic acks it, which is what makes a seat's inbox a mailbox rather
than a log. The event, config and dead-letter streams use *limits* retention: events
and dead letters age out, and config nudges age out within the hour because
losing one costs a poll interval and never a revision.

**The line was learned, not designed.** Migrations `0010`–`0013` are what
breaking it cost: the delivery dedupe, the completion ledger, the config
activation pointer, per-node apply status, the token counter and the
detached-run record all started as tables in one node's file,
where each of them answered a company-wide question with one node's opinion.
They were moved, and the rule is now the one above. See
[Coordination](coordination.md).

**Retention here is a bucket's age, never a per-write TTL.** On the embedded
broker a per-key TTL is create-only — an update clears it, leaving the key
immortal — so a horizon has to be fixed when its bucket is created, and that is
why there is a bucket per horizon rather than one with prefixes: three in the lease
store, and every other in the fleet store, each listed in the table above. The lease store is the sharpest illustration: `crewlet_leases` has an age, *and that age is the
lease TTL* — a renew rewrites the key and restarts the clock, so a node that
stops renewing stops holding and nothing has to notice it died. `crewlet_epochs`
sits beside it with no age at all: it holds the last number given out, which the next has to be above.
And `crewlet_duties` holds the fleet singletons and every other lease apart from
the seats, because a duty's TTL follows its own tick, up to three hours, and a
tracker walk's claim its own heartbeat, and a bucket whose age is the 45-second
seat TTL refused every one longer than that. Three buckets, three retentions,
for the same subsystem.

---

## 6. One node, or a fleet

One node is the degenerate case, not a lesser path: it runs the API, every seat
and every duty, over an embedded stream and its own coordination KV. The code path
does not change when a second node appears; ownership starts being contested,
and a lease already settles that.

```mermaid
flowchart TB
    subgraph fleetbox["A fleet — every node is the same binary"]
        N1["<b>node-a</b><br/><i>data · git · ingress · mail · seats · workers</i>"]
        N2["<b>node-b</b><br/><i>data · git · ingress · mail · seats · workers</i>"]
        N3["<b>sat-eu</b><br/><i>seats</i> · labels: zone=eu"]
    end

    subgraph shared["One NATS estate — the company"]
        MQ[("<b>Streams</b><br/>one durable consumer per seat inbox")]
        KV[("<b>Coordination KV</b><br/>leases · activation pointer<br/>counters · ledgers · secrets")]
    end

    LB["Load balancer / ingress"]
    OPS["<b>PUT /config</b><br/><i>an operator, on any node</i>"]

    LB --> N1
    LB --> N2
    N1 --- MQ
    N2 --- MQ
    N3 --- MQ
    N1 --- KV
    N2 --- KV
    N3 --- KV
    OPS -->|"compare-and-set the<br/>activation pointer"| KV
    KV -.->|"each node polls, applies,<br/>reports its own status"| N1
    KV -.-> N2
    KV -.-> N3
```

**The presence lease is the membership service.** Every node claims `node:{ID}`
on the same heartbeat as its seats, carrying its roles, labels and status.
Reading `node:*` back is all of fleet discovery (no gossip, coordinator or
registry), so adding a node is starting a process and removing one is stopping
it. A drain's first act is dropping that row.

**Seats are spread by load, with no coordinator.** Every node works out the same
arrangement of the whole fleet from the same tables: which nodes are live and
what they have for runs, who holds what, and what each seat's runs use on
average. It does only its own part of it, taking the free seats that fall to it
and giving away those that leave the fleet more even elsewhere; the lease, not
the arithmetic, settles two nodes reaching for one seat. It converges in **both**
directions, because claiming alone only converges for a shrinking fleet. A free
seat goes back to the node its lease last named (`preferred`) where that leaves
the fleet even enough, so a restarted node tends to get its agents back where
their caches and kept boxes are; a node that does not take its seat is passed over.
The rule is in [Seat Ownership](seat-ownership.md#placement).

**Acquire, equip, then attach, and release in reverse.** A seat is not serving
until its instance is spawned, its budget loaded, its MCP children up and its
executor recovered. Only then is the mailbox attached. Release is the mirror, so
a seat never consumes work it no longer owns. No composed package can express
that ordering alone, which is why [`internal/node`](seat-ownership.md) exists.

**Every ownership question is three-valued:** held, definitively not held, and
**unknown**. Treating unknown as loss tears a healthy company down over a
two-second store blip, so unknown is bounded on two clocks: a seat stops
*admitting* work once its last successful renew is older than the heartbeat
interval, and is given up only once that renew is older than the lease TTL. Stop
taking work early, hand the seat over late. See
[Coordination](coordination.md#the-three-valued-answer).

**`/health` and `/ready` answer different questions.** `/health` stays 200
through a drain (killing a node for reporting unhealthy mid-drain would destroy
the turns the drain exists to finish) and is where the posture is visible.
`/ready` steers traffic, and `shed` and `stuck` are the only postures that fail
it ([what else does](control-plane.md#operator-surface)). `wait` and
`isolated` stay ready: failing on ordinary rollout lag makes the fastest node
the cause of a fleet-wide outage, and leaving rotation when *no* peer has the
epoch is stopping, not shedding.

**History is read from every data node, not copied to every node.** Each data
node's event store holds only what it published plus what it keeps in custody
for a node without `data`, so a fleet has no single store of its turns. A
history read (the event log, a turn, a trace, the list of turns) is scattered to
every live data node at query time over the broker's ephemeral request/reply and
merged by the serving node. Every answer carries a `coverage` naming any node
that did not answer inside the two-second fleet read budget (ADR-0021).
Replicating the detail would put every prompt and response on every data node's
disk for a question asked a few times a minute. The price: a node that leaves
takes its detail with it, while the aggregates survive in the replicated `usage`
domain. See [Reading the fleet's history](event-system.md#reading-the-fleets-history).

**A draining node keeps answering both.** Its listener stays up until the drain
completes, because orchestrators read the probes while turns finish. It closes
the door to new work instead: from the drain's first moment every webhook and
write is refused with `503`, except those that carry on work begun before it (an
executor's tool calls and spans, a git fetch, a person's hold on a seat's
browser) and the operate surface's, which runs the drain. See
[Graceful shutdown](agent-runtime.md#graceful-shutdown).

**A starting node answers both before it serves.** Its listener is bound before
the boot. `/health` answers `503` while it recovers what it holds and `200`
after; `/ready` answers `503 starting` until the node serves. The startup probe
thus bounds only what the deployment can size: recovery of the node's own store
and, on a fleet's data node, the snapshot it may fetch when the logs can no
longer level its rows, which `rejoin_window` budgets. Nothing the company
configures can hold it. See [While a node is starting](../reference/api-endpoints.md#while-a-node-is-starting).

**One config, agreed by pointer.** An activation is a compare-and-set on an
append-only pointer whose revision *is* the epoch. It lands only while the
pointer still names the revision it was built on; of two operators editing the
same revision, one lands and the other is refused `revision_advanced`: `412`
where it named that revision in `If-Match`, `409` where it named none. The
pointer **is** the company; `GET /config` answers it on every node.

Each node polls the pointer, applies, and writes its own status: the epoch it
last applied, the revision it serves and the one it would come back on. While
running, a node's boot revision moves only after a successful apply, so a node
that refuses a revision goes on serving, and would restart on, the previous one.
Exceptions: a write to its boot row still being retried, or a database discarded
at every start (`store.scratch`, every node without `data`), which restarts on
nothing. That write is local and best effort, so the status names what the node
boots on as its own fact rather than leaving a reader to infer it.

A node that is behind picks a posture, `serve`, `wait`, `shed`, `isolated` or
`stuck`, from what it sees of the pointer and its peers. A shedding node refuses
at *trigger admission*: the delivery goes straight back to the broker and the
node stops consuming, on a seat's inbox and the ingress topic alike, so a peer
that has the epoch takes the work. **Lag alone never sheds**: every rollout
produces lag, and shedding on it would make the first node to apply the cause of
a fleet-wide outage. See [Control plane](control-plane.md).


---

## Which page owns which box

Every box in the diagrams above is somebody else's subject in full. This table
is the index; each package also states its own rationale in its package doc, so
`go doc ./internal/coord` is the authority on coordination rather than any page
here.

| Box | Package | Read |
|---|---|---|
| The org chart, seats, handles | `internal/org` | [Organization model](organization-model.md) · [Humans in the org chart](humans-in-the-org.md) |
| The two config tiers, the apply | `internal/config` | [Configuration](configuration.md) |
| Webhook routes, verification, parsers | `internal/api/webhooks`, `internal/whsec` | [A module's event wakes agents](event-system.md#a-modules-event-wakes-agents) |
| Routing a delivery to a seat | `internal/notify` | [Event system](event-system.md) |
| Subjects, streams, delivery semantics | `internal/queue`, `internal/events` | [Event system](event-system.md) |
| Inbox batching and coalescing | `internal/queue` (drain, partition), `internal/agent/inbox` (guard order), `internal/notify` (merge; defines both keys, inbox partition and conversation identity), `internal/engine` (which of the three runs when) | [Event system](event-system.md#inbox-batching--coalescing) |
| Seat leases, placement, acquire and release | `internal/seat`, `internal/node` | [Seat ownership](seat-ownership.md) |
| Leases, buckets, the three-valued answer | `internal/coord` | [Coordination](coordination.md) |
| The activation pointer and node postures | `internal/configplane` | [Control plane](control-plane.md) |
| The executor/reviewer loop | `internal/agent/turn`, `runner`, `toolloop` | [Turn engine](turn-engine.md) · [Agent runtime](agent-runtime.md) |
| The tool registry, MCP children | `internal/tools`, `internal/mcp` | [Tools & MCP](../guides/tools-and-mcp.md) · [Tool capabilities](tool-capabilities.md) |
| Knowledge-base-sourced prompt fragments, and keeping every node's copy current | `internal/agent/skills`, `internal/agent/skillsync` | [Tool skills](tool-skills.md) |
| Live knowledge search | `internal/knowledge` | [Knowledge system](knowledge-system.md) |
| A conversation's next turn continuing its last turn's session | `internal/executordomain`, `internal/sandbox`, `internal/engine` (`conversation.go`) | [Conversation sessions](conversation-sessions.md) |
| Models, each a harness, and the fallback chain | `internal/providers` | [Provider layer](overview.md#provider-layer) · [LLM backends](llm-backends.md) |
| Every agent seat's executor run, detached in a box | `internal/sandbox`, `internal/hostbox`, `internal/agent/runner` (`agentrun.go`) | [Code sandbox](code-sandbox.md) |
| The engine's own git repositories: their rows, the committer, the activation fence, the purge | `internal/gitlet`, `internal/engine` (the reconcile of `code.repos` and the `code-retention` duty) | [Gitlet](gitlet.md) |
| A Gitlet node's cache of each repository, and the git processes it runs | `internal/gitlet/cache`, `internal/gitlet/gitproc` | [The cache on a Gitlet node](gitlet.md#the-cache-on-a-gitlet-node) |
| A person's git over HTTPS — fetch or push, their bound token, the receive pipeline — and the code reads | `internal/gitlet/host`, `internal/api/auth` (which requests are pushes, the Basic credential), `internal/api` (the `/git/` and `/gitlet/` routes) | [Persons and their tokens](gitlet.md#persons-and-their-tokens) · [Hosting Code on Gitlet](../guides/gitlet.md) |
| Cron-scoped recurring work | `internal/schedule` | [Scheduling](scheduling.md) |
| The company's sealed credentials | `internal/fleetsecrets` | [Secret store](secret-store.md) |
| The local database and its migrations | `internal/store` | [Database](overview.md#database) · [Backups & restore](../guides/backup.md) |
| REST, the dashboard, the socket | `internal/api`, `static/dashboard` | [API endpoints](../reference/api-endpoints.md) · [Dashboard design](../reference/dashboard-design.md) |
| Event rows, live projection, traces | `internal/observe`, `internal/tracing`, `internal/tokens` | [Deployment](../guides/deployment.md) |
| The fleet's turn-level history, read from every live data node | `internal/eventfan` | [Event system](event-system.md#reading-the-fleets-history) |
| Which tracker a company runs, and why one of them keeps no state | — | [The tracker](task-engine.md) |
| DACI, and the structured ask that is all the engine records of a decision | `internal/worklet` | [Decision framework](decision-framework.md) · [Asking for a decision](../guides/worklet.md#asking-for-a-decision) |
| More than one node | `internal/seat/placement` | [Scaling out](scaling.md) · [Running a fleet](../guides/fleet.md) · [Satellite nodes](../guides/satellite-nodes.md) |
| The seal every state-log record, every signed request and every sealed answer carries under the fleet's keyring: a frame naming the key it was signed under, opened into one of three verdicts | `internal/recordseal` | [ADR-0031](https://github.com/crewlet/crewlet/blob/main/adr/0031-every-state-log-record-is-signed.md) |
| What one node asks another to carry out (an estate write, a broker removal, a note to a running turn, a read of a run's box asked of the node it is on, a box's tool call relayed to the node holding its session, a replay or a stop of an Ask Crewlet turn running elsewhere, a code search of several repositories, a test of an MCP server asked of the nodes it runs on, a person's watch or read of a seat's browser, or their hand-back of it or input to it, asked of the node holding the seat) and the live relay an out-of-service node's dashboards hear a peer through, signed and bound to one request; and the presence and Ask Crewlet frames and a watched seat's browser screen a node broadcasts for its peers to show, sealed one way | `internal/signedask` | [Scaling out](scaling.md#how-a-request-reaches-the-estate) · [ADR-0031](https://github.com/crewlet/crewlet/blob/main/adr/0031-every-state-log-record-is-signed.md) |
