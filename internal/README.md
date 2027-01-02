# The packages under `internal/`

**Every package states its own rationale in its package doc.** `go doc ./internal/coord` is the authority on coordination, not this file. What follows is a map, so you know which doc to read: one line per package, saying what it is for. A row that still runs longer holds decisions its package doc has not absorbed yet (#1474 folds them in package by package); read it with the doc, and record a new decision in the doc, never here. A row may not grow (`internal/commentgate`), and a new package gets a one-line row at its place: each table is in byte order of the first package a row names, so two branches that each add one change different lines.

## The spine — what everything else is built on

Read these first, in this order: `org`, `config`, `events`, `queue`, `coord`, `store`, `statelog`.

| Package | What it is for |
|---|---|
| `accessdomain` | The state log's record of each seat's access (ADR-0103): what each turn was told of its own access, the SSH certificates signed, the SSH commands run or denied, and the verdicts on delegated requests (ADR-0125). |
| `accessreview` | Turns a change to an agent seat's access into one review turn for that seat (ADR-0111). |
| `advisor` | Turns what the engine knows of a company's setup and work into findings an administrator acts on, each carrying its fix as data the administrator previews and sends. |
| `advisor/duty` | The Advisor's background duty (ADR-0164): one node under a lease runs the rule groups hourly and on a change to the setup, the model pass daily, and a person's Run now, and records what `advisor.Reconcile` decides on the advisor log. |
| `advisor/modelpass` | The Advisor's model pass: one run on `advisor.model` over the week's records as read tools, whose findings the engine grounds before any is kept (ADR-0164). |
| `advisordomain` | The Advisor's state-log domain: what the Advisor found and what became of it (each finding key's episodes, runs, weekly reports, alarm episodes), and what each node's machine did. |
| `artifactdata` | The artifact datastore: shared, durable collections of documents as a strict state-log domain of its own, written by sequenced records and decided per write in the applier. |
| `artifactdata/canon` | Pure: the ONE canonical document encoding (sorted keys, numbers as decimal text) and the store state digest (a modular sum of document digests) |
| `artifactdata/query` | Pure: compiles the datastore query grammar to SQL over the field index, refusing any filter the index does not hold |
| `artifacts` | The artifacts vocabulary, values only: ids, kinds, capabilities, roles, shares, manifests, limits, authority stamps, upload intents, view tickets and datastore shapes; a leaf `authz` and `config` import |
| `artifacts/brandformat` | Pure: the format of a `brand` kit (`brand.json` plus its logo and font files): strict decoding, field rules, stored asset form, contrast, and the one generated brand stylesheet, canonical index and slide theme an adoption makes |
| `artifacts/canvasformat` | Pure: a `design`'s `canvas.json` format (artboard positions, draw order, notes), parsed strictly, with the outline the gallery reads and the comment anchor. |
| `artifacts/commentanchor` | Pure: where a comment on an artifact points, and how its place is found again in each version at read, with no per-version write. |
| `artifacts/dashspec` | Pure: the format of a `dashboard` artifact's `dashboard.json` (datasets, widgets, engine source catalogue, closed deterministic calculations, outline, comment anchor) and its validation |
| `artifacts/manifest` | The grammar of an artifact version's file list: paths, reserved paths, whole and patch publishes, carries and the canonical manifest encoding. |
| `artifacts/mediatype` | Pure: the ONE extension table an artifact may publish (served type, class, compressible, scriptable). The served type is always the table's, never a client's |
| `artifacts/slideformat` | Pure: the slide format a `slides` deck holds (`deck.json` and one `<section>` per slide), checked at publish into one canonical tree the dashboard draws; a closed subset, refused rather than dropped. |
| `artifacts/svgsafe` | Pure: the ONE drawing allowlist an inline slide `<svg>` and a standalone `.svg` logo are both held to, with a strict XML front end and a stored re-serialisation. |
| `artifactsdomain` | The artifacts state-log domain (`CREWLET_ARTIFACTS_LOG`): artifacts, versions, the objects they name, assets, shares, folders, the adopted brand, comment threads and their inbox notices |
| `assistantdomain` | The Dashboard Assistant's state-log domain: a person's conversations, turns, cards, proposals and files, sealed and replicated to every data node. |
| `atlas` | The company atlas's closed vocabulary and the one pure fold that turns typed, source-ranked claims into entries, relations and facts, plus the joins and reads over them (ADR-0126). |
| `atlas/codescan` | Reads a Gitlet or forge repository's deploy and dependency files into LIKELY atlas claims by exact keys only, in the repository's own voice (ADR-0133, ADR-0136). |
| `atlas/collect` | The atlas-collect duty (ADR-0129): reads each connected integration's vendor on an interval and records on the atlas log only what moved. |
| `atlas/derive` | Pure functions from company settings and the engine's records to atlas claims, computed at every read and never stored. |
| `atlas/gather` | Reads the atlas from the places the engine keeps what it knows, derives claims and folds them, reporting each source's coverage. |
| `atlasdomain` | The atlas's state-log domain: what people, agents and integrations' reads tell the engine about what the company runs on, as claims on one subject an entry (ADR-0126). |
| `atlaswake` | Wakes the agent seat that owns an atlas entry when it drifts, at most once a UTC day, bounded by a coordination record claimed before the publish. |
| `authz` | The one authority table: whether a principal may do a verb to an object, decided by `Decide` over a row per verb, the route policy and refusal envelope, and the artifact, assistant and requester-ceiling rules. |
| `authz/orgchart` | `authz.Chart` over one `org.Organization`: who leads a person, project, unit or page container, who sits in a unit, and which grants a seat's role carries, as pure arithmetic over a tree for the engine and `/config` writes alike. |
| `config` | The two configuration tiers, Tier A (`Bootstrap`, the operator's file) and Tier B (`Company`, the founder's stored document): their decoding, `${VAR}` resolution, validation, warnings and JSON Schema. |
| `configplane` | The control plane: how a fleet agrees which company configuration it runs, via an append-only activation pointer and per-node apply status, and the posture a node takes when it lacks the current one. |
| `coord` | Cross-process ownership and fleet agreement: TTL leases with a monotonic fencing epoch, and the contracts for every record the whole company must agree on now (activation pointer, counters, claims, node statuses, sandbox runs), kept by `coord/kv` and the `coord/memory` twin. |
| `costlimit` | The engine's one cost-weighted, per-node limiter: two token buckets per charge (a principal on a scope, and the scope), paid together or not at all. |
| `engine` | Assembles one process's part in a company (the config, the org, the models, the tools and the turn machinery between them), wiring which concrete thing satisfies which seam. |
| `estate` | Routes every node's reads and writes of the replicated estate, signed, to the one data node (or, for git work, the Gitlet node) whose copy serves it, with read-your-writes floors and a failover rule per operation. |
| `events` | The event envelope and the typed-payload registry that reconstructs events off the wire, with the event-type catalogue and its feed and rate rules. |
| `executordomain` | The seats' executor sessions: `statelog`'s domain on `CREWLET_EXECUTOR_LOG`, one row per seat's turn naming its sealed session objects, its conversation's head and the seat's own search. |
| `executordomain/executordomaintest` | TEST-ONLY: one data node's copy of the executor log, the shipped applier and reader over a replicated estate of its own, for suites that may not name the state log (`internal/sandbox`) |
| `executorkeep` | The leaf vocabulary of kept executor work that the log's domain and the sandbox share: a turn's `Ending`, the session, harness and id bounds, `Excerpt`, the sealed shapes, `TurnRow` and `ConversationHead` (ADR-0073). |
| `executorread` | One read of a seat's kept executor session for every surface that reads one: the turn's row, the sealed object it names and a page of the transcript, with what the read came to said in one set of words. |
| `fleettime` | Fleet time as an interval over a node's measured offset; five stamps whose type is their promise (deadline never early, lapse never late, age either way, an event ordered past its error): no raw edge leaves it (ADR-0203) |
| `iam` | The engine's identity vocabulary, a leaf of values only: principals, the three login grammars, permissions and proof recency, and the one `OwnerOf` that resolves whose record a name is. |
| `incarnation` | One running engine process's name, `{node}:{boot}`: the owner of its presence lease and the address a request to one process names; a leaf, so a state log domain makes the one cut. |
| `jsonform` | The strict JSON reader the artifact formats hold their indexes to, and the one reference of each index's shape an agent reads, both derived from the format's Go type (ADR-0059) |
| `keyset` | A row's place in an order as the per-depth ARMS that read the rows after or before it, each one index seek, so a later page costs what the first does; NULL is a position, last in both directions |
| `node` | Composes a broker client, a coordination backend and the seat host into a runnable node: attaches a seat's mailbox on acquire, admits every turn (`AdmitTurn`), and drains |
| `objstore` | The fleet's OBJECT STORE (ADR-0026): the bytes of files too large for a replicated row, one object per upload under a minted `Key`, behind a `Backend` and a verifying `Store`; also the reference-table declarations the collector, audit and backup walk |
| `objstore/collect` | The object store's one fleet duty (`object-collector`): an hourly lock-free collection of unreferenced objects and a daily audit that counts the objects the store has lost |
| `objstore/heldtest` | For tests: the most a load holds in a node's heap, measured in a child of the test binary, and the served load every backend's figure is held to. |
| `objstore/memobj`, `objstore/objstoretest` | The in-memory object-store backend for tests, and the one conformance suite every backend, the twin included, runs. |
| `objstore/move` | Takes a company's files to another object store while its nodes work: what comes next of that, and what copies all that some stores list into another, held to their rows. |
| `objstore/natsobj` | The default object backend: a JetStream object store bucket on the fleet's own broker, in NATS's own format, under a byte reservation so a full bucket refuses only uploads; it writes, reads and deletes through the stream, never the library's verbs |
| `objstore/references` | The one list of replicated tables whose rows name object-store objects, read by the collector, audit, backup and store move, and held against the schema both ways by a gate |
| `objstore/s3obj` | The object store's S3 backend (AWS SDK) for any S3-compatible bucket: bounded, stall-watched, throttle-gated requests, multipart puts and ranged reads; `s3fake` is its in-process test server. |
| `objstore/whereabouts` | Where a company's files are as one node goes by it: it follows the fleet's record, holds each store that this names open, and has each put and each read ask whether the record still stands. |
| `org` | The organization model: the hierarchy, the seats that hold it, and the derived seat identity every node shares. |
| `queue` | The EventQueue contract: durable mailboxes, ephemeral ask/broadcast, dead letters; the `memory` and `jetstream` backends certified by one `queuetest` suite. |
| `rendezvous` | The one order a fleet's nodes are preferred in for a key: rendezvous (highest-random-weight) hashing, so every node computes the same placement from the same member set with no table to agree on |
| `search` | Search by keyword: the BM25 index over pages, work items and the engine's docs, the chat and change indexes, and the fan-out that divides a large corpus over the data nodes. |
| `seat` | Which seats this node runs: its part of a fleet spread by load, claimed and given away by lease, a freshness-based admission gate, the heartbeat, and the watchdog. |
| `statelog` | The replicated state-log framework: one ordered stream per domain is the write-ahead log every data node derives identical SQL rows from, with its write authority, read levels, retention, recovery and alarm table. |
| `store` | The node's local databases: its own file (audit log, config revisions) and the replicated estate beside it, which only a state log's applier writes; backup copies, locks and migrations. |
| `textindex` | The engine's own lexical search: the analyzer that turns a document into terms, BM25 ranking over the inverted list, and term search of a single text; pure functions, the SQL is `search`'s. |

## The agent runtime

| Package | What it is for |
|---|---|
| `agent/builtin` | The tools the engine itself ships to a seat and the operator, and the one authorizer that gates every one of them at registration. |
| `agent/colleague` | Resolving a free-text query to one seat or an honest list of candidates, never a guess: the lookup before a meet call, a chat mention or a page mention |
| `agent/execstate` | The versioned wire format of a turn parked on its executor's run: the turn's bookkeeping and start-of-turn context, serialized into the pending-run row and held to its share of it. |
| `agent/inbox` | What wakes a seat, and what it must not be woken by twice. `ledgered` is the completion side |
| `agent/ledger` | The prior-work ledger: what a seat already did across the `self_iterate` rounds of one turn, structured from what the engine recorded and rendered into each next round. |
| `agent/phase` | The per-phase vocabulary: which phase is running, which provider chain it runs on, and what a turn concluded. |
| `agent/prefetch` | Renders the context blocks a turn's prompt is built with, frozen at turn start: the chat thread, open asks and named systems. |
| `agent/prompts` | The per-phase prompt text and one builder per phase, each returning its outline beside its text, plus the continuation briefs for a kept session, a send-back and a relaunch. |
| `agent/runner` | Drives a turn's phases against real models and tools: the executor's run in a box, launched, carried on and collected, and every other phase on the engine host. |
| `agent/runner/steersourcetest` | The one contract suite every `runner.SteerSource` runs: the first segment's box and the executor's record of a resumed segment, held to the same take, `Waiting` and brief promises. |
| `agent/skills` | Tool-skill subsystem: guidance from the knowledge base that the registry keeps by source page and that is offered to a phase, with the load-before-use guard. |
| `agent/skillsync` | The one loop per node that keeps the tool-skill registry current: walks, single-page reads, fleet broadcast, periodic walk and bounded retry, all on one goroutine |
| `agent/steer` | A person's note to a running turn: the box one turn holds, the signed wire a note crosses, and the record of where it was read. |
| `agent/structured` | How a phase gives a typed answer: it calls a tool, the ordinary tool loop carries the arguments out, and `Remarshal` maps them to a payload, refusing unknown fields. |
| `agent/toolloop` | One phase's model-and-tools conversation: starts harness runs, serves each the phase's tools through a dispatcher that gates every call, and folds the runs back into the phase's record (ADR-0049) |
| `agent/turn` | The turn loop: executor, reviewer and the guards that decide whether a turn reached anybody and whether a broken one may run again. |
| `agent/turnctx` | What a turn IS, carried as an explicit argument rather than ambient state: work key, run id, holds, lookups, call log and answers seen, shared safely across its goroutines. |
| `alarmwake` | Turns a node's alarm transitions into wakes (ADR-0095) for every agent seat whose role carries `health_tools`: the notify spine's parser and prompt for the inbound source `alarms`. |
| `boxhome` | Whose a record in a harness's directory out of the box's home is, by the directory it names, for the engine and the note helper alike. |
| `caveat` | What a landed write or a refusal tells its caller beside the outcome, worded for a model and for a person at once, with the action asked of a person (ADR-0060) |
| `changefeed` | Durable, fleet-wide pull consumer over a state log that derives a wake from each committed record, with replay and dead-lettering of records a node cannot read |
| `chatlet` | Chatlet, the engine's own chat, a `statelog` domain: channels, rooms, DMs, threads, messages, reactions, retention, erase and prune, with the routing snapshot a wake derives from. |
| `claudesettings` | The one reading of what settings of Claude Code's take from a run Crewlet starts, or decide in the launch's place, for the engine and the note helper alike. |
| `codeindex` | Gitlet's trigram index as pure functions over bytes: per-blob segments, tip maps, the plan of a regexp over them, and the query syntax, so a code search reads only the few files that can match. |
| `codesearch` | Code search of every repository an asker may read, on the Gitlet nodes that hold them: one repository a git read, more one signed scatter with an exact merge and a coverage of what was not searched (M6-D14). |
| `copilottrust` | The folders Copilot's `config.json` trusts at a start, for the engine and the note helper alike. |
| `decision` | The shape of a structured ask (question, two to four options, recommendation, evidence, role) and its validation, shared by the tracker and executor asks that put a choice to a person. |
| `delegated` | Delegated decisions (ADR-0125): the typed act of a request that waits on a person, how a panel's verdicts combine, and the engine's limits, escalating paths and required checks that bound a delegate; values only. |
| `deployfiles` | The closed list of a repository's deploy and dependency files the atlas may be told about, decided by path alone, shared by Gitlet's listing and the atlas scan. |
| `doclet` | Doclet, the engine's own knowledge base (containers, pages, revisions, change record), a `statelog` domain; one searcher of the `knowledge` seam. |
| `es256` | Signs a typed JWT with ES256 (ECDSA P-256) on the standard library alone, and publishes its key set. |
| `flock` | The one exclusive cross-process file lock (`store`, `queue/jetstream`, `hostbox`, `gitlet/cache`), plus a pin: a lock on a file description a child inherits, held while any process holds it. |
| `gitlet` | The code domain of Gitlet, the engine's own git host: repositories, their changes, reviews and merge queue as records on the `CREWLET_CODE_LOG` state log, with the packs' bytes in the object store. |
| `gitlet/cache` | Each Gitlet node's disposable bare repositories, one a repository it serves, derived by convergence from the code log's rows and the object store, from which real git upload-pack answers clones and fetches. |
| `gitlet/cache/cachetest`, `gitlet/cache/internal/seam` | A suite's reach into a running cache from outside package cache (its maintainer's passes run at once, as though the debounce had passed), and the seam cache hands it over through, which no other package reaches. |
| `gitlet/checkrun` | Runs a repository's queued checks on every Gitlet node, each in a box with no harness, and the home's sweep of attempts whose runner is gone. |
| `gitlet/compact` | The maintainer's three loops over a repository's packs: compaction bounds their count, publication writes its bitmap layers, expunge drops what no ref reaches. |
| `gitlet/gitletcluster` | Test-only and solo: Gitlet on three data nodes through the production estate router, running the fleet suite (`gitlettest.RunFleet`) and the commit-chain benchmark. |
| `gitlet/gitletfault` | The named fault points of Gitlet's push, sync, maintenance, write, check, expunge and mirror paths, in order, and the injector the crash suites arm at them; nil in production. |
| `gitlet/gitlettest` | The one suite every Gitlet topology passes, real git through a real code log, and the data-node and Gitlet-node blocks every topology is built from |
| `gitlet/gitproc` | The one wrapper that starts git: every git process the engine runs, with its built environment and configuration, lane slot, process-tree end and classified failure, plus the git version floors (ADR-0087). |
| `gitlet/home` | A repository's home Gitlet node at work: the loop that schedules each repository's change, check, merge-queue and registered workers from the rows, and the merge previews beside it. |
| `gitlet/host` | Gitlet's smart-HTTP git surface for persons and boxes: admission, fetch and push serving, the one landing every push and engine write takes to an applied row, cache repair, verifies, merge chains and downloads. |
| `gitlet/mirror` | A repository's import, pull-mirror syncs and push-mirror pushes, run as a worker of its home Gitlet node's loop. |
| `gitlet/query` | Server-side git reads of a repository by object id on a Gitlet node's pinned cache copy: trees, files, diffs, histories, blames, a change's revisions, code search and find. |
| `gitlet/readaudit` | The ledger that folds a node's reads of `visibility: unit` repositories into one `code_fetched` record per reader a flush, off the read's path. |
| `growth` | What agents do at an app beside reading it: the six classes, the steps the access log keeps, money in micros and account-local days (ADR-0170, ADR-0171). |
| `harnessprompt` | Answers what a run's harness would ask the person at its terminal: puts a step or a plan to a person as the run's own question, and lets through the steps they allowed. |
| `homesettings` | What a box home's settings file is to be after a run: the run's own entries out, what somebody changed meanwhile kept, edited into the person's own text; run in the box by `notehelper`. |
| `hostbox` | The primitives for running somebody else's process on the engine host: one environment allowlist, safe file placement, and journaled shared-login writes, shared by the harness backend, local sandbox and MCP stdio children. |
| `hostbox/hostboxtest` | The kill matrix every writer of a shared login passes: it SIGKILLs the re-executed writer at each named step of its journaled writes and judges what the kill left. |
| `iam/authevents` | The one trail authentication facts reach: verified facts publish as events, failed attempts only count per source and publish one `iam_login_failures` per closed minute. |
| `iam/credential` | What somebody proves themselves with: argon2id passwords, TOTP second factors, recovery codes, machine tokens, one-time password links, and the sign-in throttle. Stores verifiers, never secrets. |
| `iam/session` | The signed session cookie a browser holds, and the tables that resolve it to a person and a seat, answering 503 and never 401 on a node that is behind. |
| `iamdomain` | The company's identity estate: people, their logins and addresses, credentials, invitations and sessions, as a `statelog` domain over the `iam` values leaf. |
| `inbox` | A person's inbox as every native domain keeps one: the marks over a domain's notices, the one gesture that moves them, the classifier a page is marked by, and the movement an applier announces. |
| `jsonobject` | Changes one member of a JSON object another program owns, every other member keeping its bytes and place, for the engine and the note helper alike. |
| `keylock` | One lock for each key, which whoever waits for it gives up with their context: one at a time works on each thing (`emaildomain`, `email/mailout`, `engine`, `module/call`, `sandbox`). |
| `knowledge` | The backend-neutral seam through which `search_knowledge` searches the one team knowledge base, best effort, plus the one bound on ranked-search query text. |
| `knowledge/publish` | A folder of authored Markdown as pages of the company's wiki: which page a file is, and one page written, or one imported tool skill taken away, through whatever app keeps them. |
| `lru` | A least-recently-used cache bounded in bytes, in which nothing expires by itself. |
| `machine` | What this node's machine is doing: its processors, memory, volumes, network and pressure, and what of them the node may and does use. |
| `mcp` | MCP client: supervises each server (a stdio child is a process tree on an allowlisted environment), files and levels its tools, and reports why a server failed. |
| `mcp/catalogue` | The MCP servers this build knows: the curated table, the one recognition of a configured server by address or command, and the search of a community registry |
| `mcp/oauth` | The OAuth client a remote MCP server is signed in with: PKCE S256 only, resource-bound (RFC 8707), refresh required, renewal, revocation, dynamic registration. Holds nothing; the grant is `engine`'s (ADR-0075) |
| `meet` | A meet between agent seats: its record (who is in it and in which run, its budget, how it closed; no words but its title), the transitions that return each change with its row, and the store over the fleet's. |
| `modelnote` | Carries, in process only, the sentence a tool call answered a model with, from the answering route to an in-process caller whose own model made the request (the Dashboard Assistant). |
| `module/asks` | What a module asks of the company that installs it: its hosts, secrets, box entries, tools and every sentence an agent is told, and what an update adds. |
| `module/modulekeep` | Finds the package of a module the settings name: this node's folder, then the company's object store, then its registry; and has the company keep it. |
| `module/pack` | A module as one file: the archive its author publishes, written the same each time and read with every bound held before a byte is unpacked, and the digest that names it. |
| `module/registry` | Fetches a module's package from the container registry it was published to: one request for a pinned digest, the manifest only for a version somebody typed, public packages only. |
| `module/storeindex` | The signed list of modules a company can browse, and the files it names, each module's details and logo: read from a registry and kept, built and signed for the store that publishes them. |
| `nativelib` | The native-library cache a library the binary embeds is unpacked into (Turso's, the speech recognizer's), its cross-process lock and the verified archive extraction. |
| `nodebudget` | The lines of a node's memory budget beside Gitlet's lanes (the Go runtime's share, the page cache, the read lane), which Gitlet's reserve and the Go memory limit both read. |
| `nodebudget/nodeshape` | What a node of a given configuration holds memory for, which the engine sizes its lines from, and the memory reference page generated from it. |
| `nodememory` | The memory this node's processes may hold, the least of the machine's and every cgroup limit above the process: the one reader for every bound that is a share of it. |
| `notehelper` | A `main` package built per box arch with the engine and written into a box: beside a harness with no hook or plugin, hands it the bridge's notes, caps a turn's model responses and reports skill loads, through an adapter (Codex app-server). |
| `notehelper/helperbuild` | The one recipe that builds the note helper per box arch, for the release, the image, `make notehelper` and the tests (`WithHelpers`). |
| `notehelper/helpersource` | The stamped digest of the note helper's source, which the helper carries and the engine checks, so a helper from other source is refused. |
| `oidc` | The OpenID Connect relying party for the one issuer a node configures (ADR-0185): discovery, PKCE S256, the code exchange and every ID token check. Holds no session; `api/authapi` signs the person in |
| `oidc/oidctest` | An OpenID Connect issuer a test serves itself over https: discovery, keys, PKCE-checked codes and ID tokens a test reshapes to prove each refusal |
| `pickup` | The WORK PICKUP (ADR-0112): the one wake derived from state rather than from a change, so an item a turn did not act on is handed to its holder again. |
| `procfs` | What Linux's `/proc` says of a process: the mounts it sees, and the control groups it is in, what they hold it to and what they use. |
| `procgroup` | Signals a child process tree as one group, ends what left it, tells whether a recorded group is still the same one, and says what processes use |
| `providers/llm` | The model contract a harness implements: a conversation in, an answer and usage out, and for a seat at work the phase's tools as a `ToolHost` the harness calls natively |
| `providers/llm/chain` | The seat's model fallback: an `llm.Provider` over its entries tried in order, per call, with a per-launch `Pick` for executors and `Unready`/`KnownLimit` to answer without a call |
| `providers/llm/fleet` | The LLM fleet balancer: which member of a fleet of entries takes a seat job's next piece of work, from its sign-ins' readings, sit-outs and refusals, and the walk a failed call takes |
| `providers/llm/harness` | The only model backend: drives a vendor's own harness as a process, with a seat home per call, the seat's tools served as one MCP server, and a spent sign-in benched on this node. |
| `providers/llm/harness/boxrun` | One child of a harness run in a box closed to the network, all of it carried over one exec. |
| `providers/llm/harness/childrun` | One child of a harness: started in a process group of its own, its output captured into files, and ended with everything that it started. |
| `providers/llm/harness/harnessprofile` | The harness profile table (`profiles.yaml`): what each harness accepts, the merge of an entry's `overrides` and the rules a merged profile is held to; a leaf so `config` can judge entries against it. |
| `providers/llm/harness/webgate` | The proxy a harness call's web fetch goes through, one per call: public addresses, and what the entry names. |
| `providers/llm/llmtest` | A scripted-model provider for tests that drives the tool host through its real MCP session, as a harness does |
| `providers/llm/wiretest` | TEST-ONLY: a stand-in model provider over HTTP, answering each API a harness asks a model in from one script, so a real harness runs with no vendor and no key. |
| `repoconfig` | The one reading of a checkout's own harness config a seat may trust: which files count, their digest and a remote's key, for the engine and the note helper alike. |
| `routing` | Who a committed record concerns and which of them it wakes: the one rule every native domain routes by (one reason per handle, ordered fallback chain, roster-filtered wake, delivery states). |
| `sandbox` | The executor runtime: every agent seat's executor is its harness's own run in a box, launched detached, collected and resumed by the engine, its session kept between boxes; the in-box runners are `sandbox/executor`'s. |
| `sandbox/boxscripttest` | TEST-ONLY: reads a box script's numbers as a shell of 32-bit integers meets them, for each package's test that holds its scripts to it. |
| `sandbox/homecache` | A node's cache of provisioned container box homes: a seat's setup run once per key, a new box's home copied from it, no credential ever kept. |
| `sandbox/kubetest` | TEST-ONLY: a stand-in cluster behind client-go's fakes whose pods run each exec's real shell, so a suite drives the `kubernetes` cell end to end. |
| `sandbox/kubetest/kubemsg` | TEST-ONLY: the refusals Kubernetes' scheduler and API server word, adapted from its source under the Apache License 2.0 (its LICENSE beside it), for `sandbox/kubetest`. |
| `schedule` | Role- and unit-scoped cron work: at-most-once delivery, missed-tick catchup, manual runs, and a conversation per schedule per seat. |
| `shellword` | The one quoting of a value as a word of a POSIX shell, for every command the engine writes for a shell to read. |
| `shellword/shellwordtest` | TEST-ONLY: the login profiles that print, under which every read of a box's login shell is tested. |
| `skillname` | The one rewrite of a skill's name as a harness lists it (Grok Build's), for the engine and the note helper alike. |
| `sockcount` | What a TCP socket's kernel holds unacknowledged and has had acknowledged, read from the connection's own descriptor (Linux and darwin). |
| `speech` | Dictation's speech-to-text: a local streaming recognizer (sherpa-onnx, fetched per platform, in a walled process of its own) behind the `Streamer` interface, its pinned model table and the `Fake`. |
| `spendguard` | Holds an ad product's spend to the company's per-account caps at the ask and again at the apply, under one lease per account; micros only, and `spendguardtest` is the one contract every capacity runs. |
| `tools` | The tool registry and the per-phase surfaces built from it: four kinds of tool under one contract, with where each came from recorded at registration. |
| `tools/argval` | How a first-party tool reads one argument a model sent: one reader per declared type that both decides whether a value is one and returns it, shared by the surface check and the builtin tools (ADR-0059). A leaf over the standard library |
| `tools/toolargs` | A tool call's arguments: the one decode every transport shares, and the canonical form (closed-set members spelt as the set spells them, nulls left out) every step after the entry reads. |
| `tools/toolschema` | A tool's input schema as an MCP client takes it: the one object-schema builder every catalogue uses, and the check the tool session lists a tool by. A leaf over the standard library |
| `tools/toolschema/toolschematest` | Holds every first-party tool's input schema to that check and the JSON Schema meta-schema, and its words to a length |
| `usage` | What each node's seats, schedules and people did each company day, and who read unit-private repositories: one record per node and day, replicated by `statelog` (ADR-0020), summed by the reader. |
| `worklet` | Worklet, the engine's own work tracker and `statelog`'s first domain: its records, subjects, writer, applier, reads and the routing of who hears about a change. |

## The edges

| Package | What it is for |
|---|---|
| `activityline` | The executor activity transcript's line grammar: a numbered call, its whole input where cut, its timed result; written by `sandbox/executor`, read by the dashboard. |
| `adr` | The gate behind `adr/`: checks every decision record's fields, Authority, Enforced-by and citations |
| `alloctest` | TEST-ONLY: what a call allocates by itself, read from a memory profile under the call's own frame, so nothing else that the process does meanwhile is in it. |
| `api` | REST, the sockets and the dashboard, served inside the engine's process over its own store, broker and coordination plane; every request is guarded, and each surface states its authority where it mounts. |
| `api/artifactsapi`, `api/artifactdataapi` | The HTTP surfaces for artifacts and for their datastores on the API listener, behind one admission that decides each verb on the artifact before anything is read. |
| `api/assistantapi` | `/assistant/`: a person's assistant conversations, turns, streams, files and approvals over HTTP, guarded and refusing in the engine's envelope. |
| `api/auth/authtest` | TEST-ONLY: somebody signed in at a surface's own tests, let in by the real guard until the test signs them out. |
| `api/authapi` | `/auth`: how a person becomes a principal (sign-in, second factor, step-up, invitation and reset links, password change, token exchange, sign-out); owns the HTTP shape and the refusals. |
| `api/browserapi` | A person's REST surface onto a seat's browser: the frames stream, and taking, handing back and acting in it, each decided on the run's seat; the stream held to its credential and served inert; each watch and take audited. Decisions are in the package doc. |
| `api/configapi` | `/config`: the versioned company document, its revision history and diffs, entity routes over seats, units and charter, and the one write path onto it (`/setup`, the charter and the engine's own writers use it too). |
| `api/datasetsapi` | A dashboard artifact's datasets, answered as their viewer, plus the engine source catalogue |
| `api/dictation` | The `/ws/dictation` socket: a person's audio to the recognizer and its partials and finals back, admitted and kept decided as `/ws/stream` is, with its session limits. |
| `api/emailapi` | What an administrator does about agents' email: stops it everywhere and lifts that stop, and erases emails; and one email's original as a download |
| `api/httpjson` | How every JSON surface answers: the refusal envelope, 503/429 with `Retry-After`, immutable answers, strict body reading, the engine header. |
| `api/iamapi` | `/iam`: the company's identity directory over HTTP: people, service accounts, seats, invitations, tokens and password links, always guarded. |
| `api/knowledgeapi` | An administrator's folder of Markdown on its way into the app that is the company's knowledge base, one page a request, and what a node reads there as tool skills. |
| `api/llmapi` | The routes Settings › Models & Fleets writes through: a credential tested before it is stored, checks run on the node's own time, retries, host-login checks and Codex device sign-ins, each audited |
| `api/mcpapi` | Settings › MCP & tools' own routes: the catalogue, a server's detail, restart, the tests, tool levels, write-only values and the OAuth sign-in, each guarded and audited |
| `api/mcpbridge` | Serves a detached box run's tool surface (a seat's executor) to its harness over MCP on HTTP, dispatching through `tools.Surface`, fleet-addressed and relayed to the seat holder. |
| `api/modulesapi` | The modules a company installed, and what one would ask for before it is: an address looked up, a file taken in. |
| `api/operator` | The operator catalogue: Worklet, Doclet, Chatlet, code and health tools, built per call and served to the people running the company through one dispatch over MCP, the dashboard act route and the write surface. |
| `api/opkey` | The HTTP half of an operation id: the `Idempotency-Key` header, the rule a caller's key is held to, and the request digest and canonical encoding that bind a key to the request that asked for it |
| `api/paced` | The per-mebibyte pace a client's connection is held to, both ways, in one package for every streaming surface (files, artifacts, git, a box's screen): `Body`, `Writer`, `Send`. |
| `api/pagepolicy` | The browser-facing response policy: Content-Security-Policy, framing, sniffing, referrer and HSTS headers for the API, the dashboard, the artifact origin and somebody's bytes, plus the one gzip negotiation. |
| `api/repoconfigapi` | Settings › Access's view of the repository configs seats trust: every seat's or one's, and a person's revoke at the version read, audited |
| `api/secretsapi` | `/secrets`: the company's credentials, written through a running node because the coordination broker has no socket; admin-only, reveals are break-glass and logged, a write re-activates the revision that reads it. |
| `api/setupapi` | `/setup`: connecting an integration from the dashboard, admin-only; it writes through `/secrets` and `PATCH /config`, never on its own. |
| `api/stream` | The dashboard's `/ws/stream` socket: pushes decided per reader and room, its query channel, and how any held connection's credential is decided again. |
| `api/trips` | The two pages of a person's trip to an app and back for an agent's account at a connected module. |
| `api/webhooks` | Inbound app webhooks and the OAuth landings, each verified before the delivery is recorded |
| `api/workapi` | The human write surface over Worklet, Doclet and Chatlet: `/worklet/*`, `/doclet/pages`, `/chatlet/channels`, as adapters over the same tools a seat holds. |
| `appgate` | Test-only: no file names a third-party app, but for a reason of its own, which the inventory says |
| `artifactrender` | Renders a published version in an operator-run Chromium as a viewer sees it, for a seat checking its own page (`render_artifact`), and reports what it finds. |
| `artifactrender/internal/cdp` | The artifact render's Chrome DevTools Protocol client: one websocket to a browser, every session flat on it, declaring only the commands and events the render sends and reads. |
| `artifactserve` | The artifact origin: the `api.artifacts` listener that serves artifact versions' bytes under a path-borne view ticket and re-decides every document request, plus the frame builder the API mints a viewer's frame through. `artifactserve/ticket` mints and opens the tickets |
| `artifactspike` | Test-only: the artifacts capacity spikes as reproducible benchmarks over the shipped components; they gate nothing and run alone |
| `artifactupload` | How bytes become an artifact version: upload intents, reservations, the transfer legs, the verified finalize and the one publish pipeline every surface calls. |
| `artifactupload/edits`, `artifactupload/lint`, `artifactupload/vendor` | Publish-time machinery for an HTML artifact: pure exactly-once edits, the policy linter that rewrites and verifies a page, and the guarded fetch of allowlisted CDN files copied into each version. |
| `assistant` | The Dashboard Assistant's orchestrator: a person's question answered by a model through `agent/toolloop`, every read made as that person and every write a proposal they approve; not a seat (ADR-0050). |
| `assistant/assistanttest` | The Dashboard Assistant's test-only support: golden files, a turn-frame builder, example args, a sample company and the suite rig over `assistant/evals` |
| `assistant/cards` | Turns a tool's answer into the engine-built cards the Dashboard Assistant shows (table, entity, open in app, error, notice), never authored by the model |
| `assistant/catalog` | The Dashboard Assistant's tool catalogue: curated tools with their own schema, card and preview, and the generic API tools that reach any route the person may use, each call a proposal or read. |
| `assistant/evals` | The Dashboard Assistant run without a node, as production code: the one scripted provider, the shared rig and the evaluation cases `crewlet assistant eval` loads and judges. |
| `assistant/exec` | The ordinary request an assistant tool call becomes: `Request`, `Response`, and the `Dispatcher` and `Grant` seams, a leaf `api/auth` implements |
| `assistant/live` | A Dashboard Assistant turn's live stream: a bounded in-memory frame log on the running node, and the fleet half that lets another node follow it and stop it |
| `assistant/plan` | Builds plan cards: an integration's setup from its own setup, and a goal's typed steps bound as the person, each step's state read anew (ADR-0183, ADR-0184) |
| `assistant/proposal` | The pure logic of a Dashboard Assistant proposal: the digest binding an approval to the previewed request, the legal state moves, expiry, and the card's rows drawn from the server's preview. No I/O (ADR-0051) |
| `assistant/proposal/approval` | Carries a person's decision on a Dashboard Assistant proposal out: approve, decline, Stop on a parked turn, and a page action's claim and report (ADR-0051) |
| `assistant/wire` | The Dashboard Assistant's protocol vocabulary, a leaf: event kinds, closed sets, frames, cards and route bodies, and the stream's one encoding, held to the dashboard's TypeScript contract both ways |
| `auxspend` | The seats' auxiliary-model spend, recorded: the `Use` attribution and its `Budget` meter, and the `Ledger` coalescing calls into `auxiliary_spend` records |
| `backup` | A restorable copy of a node's store, streams and objects, taken from inside the engine because it alone reaches all three; the manifest, written last, is the claim. |
| `backupschedule` | A data node backing itself up with nobody asking: when the next one is due, read off its own directory, which older ones stay, and what gives way when the disk runs short. |
| `brokergate` | Test-only: every subject and seat mailbox comes from `queue/topics`, every answer counts against the node's budget, and every test's NATS server declares its size and store |
| `brokerleave` | Decides, among the embedded broker's members, whether one of them can leave the cluster now. |
| `brokerleave/brokerleavetest` | TEST-ONLY: carries the members' questions and answers between them in one process, each to whom a test lets it reach. |
| `browser` | The Chromium floor (`MinChromiumMajor`), the Playwright release a box installs (`Outdated`), a box's ensure values, the browser server's name (`ServerName`), the wire a box's relay speaks, and that no Go but the artifact render's client names a DevTools method. |
| `browser/boxhelper` | The helper written into a seat's box to run its browser: ensure (`EnsureCommand`, `ParseEnsure`), installing the tree locked in `tree/` with the box's npm, a supervisor serving Chromium through Playwright MCP behind a fenced shim (`ShimArgs`), the Node and npm floors. |
| `browser/boxhelper/boxhelpertest` | Test support: a seat's box as the engine writes it (`Start`), ensure run as the engine runs it, an MCP client over the shim (`MCPOver`), the probe, a stand-in registry (`Registry`), each Node with its npm and a Chromium (`Each`) and the suite's tree (`Tree`). |
| `browser/boxhelper/control` | The box helper's side of a person's control of a seat's browser: the hold and what the model is told at its end, the person's input, read against the engine's lists, the field guard before their typing, and what its pages ask. Decisions are in the package doc. |
| `browser/boxhelper/live` | The box helper's live view of a seat's browser: its tabs, its screen while somebody watches, the check-in, and the relay, one per job, that carries them over `relay.sock` to the run's bridge. Decisions are in the package doc. |
| `browser/chromiumtest` | Test support: the two pinned Chromiums a case drives (`Newest`, `Floor`, `Each`), how one is launched, and what its protocol describes (`Protocol`), never the machine's Chrome. |
| `browser/control` | A person's control of a seat's browser on the seat's holder: the lease, followed by one class watch a node; the hold a hub restates to its box; who holds it, its words and trace; hand-back and input on a signed channel; `wait_for_browser`. Decisions are in the package doc. |
| `browser/holderask` | The one loop asking a seat's holder on the browser's signed channels, generic over the channel: the seat's lease read, the incarnation it names asked, only its bound reply believed, a move followed within one budget. Decisions are in the package doc. |
| `browser/hostreach` | The launch's check that a browser seat's box is off its host's network: the box on the engine's own kernel (`EngineKernel`), and no route of it reaching a listener on the engine's loopback (`Check`), with the box's half (`reach.js`). |
| `browser/screen` | A seat's browser screen across the fleet: the hub on the seat's holder bounding what a box's relay posts, and the follower streaming it to whoever watches. Decisions are in the package doc. |
| `capability` | What one agent seat can reach, as the seat is told it: a pure snapshot of its access, the closed list of what counts as a change, the difference between two snapshots, and the two prompt sections that say them. |
| `check` | The closed set of read-only checks a plan step or a watch makes (an engine route read, a setup requirement, a vendor probe an integration declares, a public URL on the company's hosts, a seat asked to verify), each bound to the company's targets; imports no write path. |
| `check/reads` | What a check reads with, as a plan's person or a watch's seat: the vendor probes the engine's credentials hold, their probers, and the company's bound values and hosts. |
| `childpipe` | Hands a child process ends of pipes at descriptors past its standard three, named by what they are, and has the child find them and keep them from what it starts |
| `clientca` | A company's own certificate authority, whose short-lived certificates sign one in at a vendor, on the standard library alone. |
| `clientsource` | Finds a declaration the dashboard makes, by name and syntax rather than path or layout, so a gate can hold it against the engine's own copy |
| `clocktest` | Forges instants whose wall and monotonic clock readings have parted (a host that slept, a wall clock stepped), for tests of code that measures time across them. Imported only by tests |
| `coalesce` | How a node publishes a record it makes many times a second: occurrences folded per key, sealed into one retry-safe event a flush, published off the caller's path (ADR-0008); `auxspend` and `gitlet/readaudit` own the records |
| `codehost` | A company's code host in words no host owns: its repositories and changes, the one rule for how a required check stands, and the company's hosts as the engine reads and merges through them. |
| `codehost/codehosttest` | TEST-ONLY: what every code host is held to, at a made-up host each stands up its own way. |
| `commentgate` | Test-only: holds every comment block outside a package doc to 12 lines and every row of this file to one line, each against an inventory of older code that only shrinks (#1474), and the rows of each table here to byte order |
| `conflictmarkers` | A test-only package that fails the build when a file in the tree still carries a merge conflict's markers; its package doc has the reasoning. |
| `decisioncites` | Test-only: refuses a design decision cited by a bare number in the tree's comments, scripts and pages, where no reader can look it up; its package doc has the reasoning. |
| `devtoolsgate` | Test-only: no Go text but the artifact render's client names a DevTools method either pinned Chromium describes (ADR-0165) |
| `docsgate` | Test-only gates holding the tree's markdown links, anchors, docs index, coordination-bucket inventories and the always-loaded agent instructions to the files and code they name |
| `docslinks` | Test-only guard that every docs-site link this repository carries names a page the site builds under its product and version segment. |
| `e2e` | The gates only a whole running node can answer: a real engine, API and scripted-model turn, with the dashboard's own protocol module reading the frames that come out; no exported surface, runs in `make test-solo` |
| `e2e/standintest` | Test support: `e2e`'s stand-in for Claude Code in a box, one harness run by the e2e test binary in a `direct` box and as `./standin`, built static and small, in a container box |
| `email` | Agents' email (ADR-3915): an agent's address, the names no agent may have, and the rules that bind whatever in the engine carries a message. |
| `email/book` | Decides what becomes of every email: which step may follow which, who may take it, how many there may be, and who still waits for a word. Pure: a store asks it. |
| `email/book/booktest` | TEST-ONLY: the book of all emails in memory, and the suite that it and every other store of the book pass. |
| `email/door` | Says what becomes of an email that comes in: which questions it has to pass and in which order, what its sender hears, and how many there may be at once. |
| `email/mailcheck` | Asks a model one closed question about each email: may it reach an agent, may it leave? It writes the prompts, holds the answers to them and gives the verdict; who asks is its caller's. |
| `email/mailout` | Makes an email of what an agent wrote, holds it to the rules that need no model, signs it, and takes it to the receiver's mail server or a relay. |
| `email/mailproof` | Says who wrote a message and whether SPF, DKIM and DMARC prove it: yes, no, or nobody can tell. It asks the DNS through whoever calls it. |
| `email/mailread` | Says what is in an email and its PDF and office files: one plain text with marks around what nobody would see, its files by what they are, and what is odd. It opens nothing and decides nothing. |
| `email/mailready` | Says which DNS entries a company's email needs, ready to paste, and whether each stands: yes, no, or nobody can tell. It asks the DNS through whoever calls it. |
| `email/mailserver` | Takes emails in, opens them, and carries them to other mail servers, in walled-off processes of the engine's own binary: starts these, answers what they ask, and believes nothing they say. |
| `email/mailtext` | Reads a message's header lines, addresses, character sets and links one way for all of the engine's email. |
| `email/proxyline` | Reads the PROXY line by which a load balancer names the mail server that it brings, and not one byte behind it. |
| `email/smtptalk` | Speaks SMTP over a connection somebody else opened: takes messages and asks a door about each, or delivers one and says what became of it. |
| `emaildomain` | The state log's record of every email an agent gets or sends: `email/book`'s decisions made on one node's rows and arbitrated on one subject, with what names a stranger sealed and found by keyed hashes. |
| `emailwake` | Turns an email into a turn of its agent: the wake, what the agent is told before it reads a word of it, and whether the turn is still to start. |
| `enginedocs` | The engine's own `docs/` and `adr/` pages, embedded (the module root's `Docs`), searched with `textindex`'s BM25 and read by section; `Anchor` is the one GitHub-slug rule the docs gate also uses. |
| `engineparent` | `crewlet run`: the small process that starts the node's engine, stays beside it, starts it again when it asked for that or failed, with a caretaker standing in while it is down, and ends as it ended; and the engine's side of their two pipes |
| `enginesource` | Crewlet's own source at the build that runs, fetched once from the public repository as its archive and searched here, for the Advisor's model to look a fault up in. |
| `errorcount` | Counts the lines this node logs at error, by name, over the last hour, for the Advisor to find what keeps coming back. |
| `eventfan` | Answers the fleet's turn-level history (events, turns, traces, tool calls, outcomes) by asking every data node its own store at query time and merging exactly, with a coverage naming nodes that did not answer (ADR-0021) |
| `fixedwait` | The gate that refuses a new fixed wait or elapsed-time reading in test code that no marker, bubble or inventory entry covers. |
| `fleetkeys` | The fleet's own keys, which its nodes make and everything is sealed and signed under: read from the coordination store, agreed on, and kept in each node's database; the keys in a node's file open them. |
| `fleetlink` | A node's link to another one's broker through the address of its API: a WebSocket with TLS between the two nodes inside it, each of whose ends says what it has passed on. |
| `fleetsecrets` | The company's credential store on the coordination KV: this package owns the sealing key, coordination owns the bytes; an operator view and a separate engine view over one bucket. |
| `gitref` | The grammar of git names the engine and its config share: repository names, refs, branches, protection patterns, path globs, remote URLs, commit text and tag objects, standard library only (ADR-0008). |
| `harnesscheck` | TEST-ONLY: the daily check of each harness's newest release: drives the one on `PATH` as the engine does, against a stand-in model, and says which facts this build no longer reads of it. |
| `harnesscheck/resumes` | TEST-ONLY: Claude Code sessions with what the engine's model of its resume answers of each record and what each measured release sent, held by the model's suite and the daily check. |
| `httprelay` | Carries one HTTP exchange from the node that received it to the process holding what answers it, over the broker's ephemeral request and reply, as signed, acknowledged frames. |
| `httpx` | The one outbound HTTP transport every client shares, the public-address guard for a URL a remote party named (ADR-0072), and the rate-limit rule a vendor client waits out a 429 by. |
| `imagetest` | Test support: a container image a case runs, built from its Dockerfile once a process, held by the runtime, or loaded from a cache directory CI keeps between runs (`Provide`). |
| `integration` | The app-neutral reconcile spine for external surfaces: the finding/phase vocabulary, the who-acts schedule, the fleet-singleton worker, the disconnect intent and the tool roll-up; `integrationtest` certifies every reconciler. |
| `issuercheck` | The duty that asks the OpenID Connect issuer again whether each sign-in through it stands, and what a sign-in keeps for it to ask with. |
| `issuereport` | The defects the engine finds in itself, as typed records; a relay files them as GitHub issues for a company that opts in. |
| `jobsupervisor` | `crewlet job-supervisor <grace> <command...>`: what a `direct` box's job runs under, the process the kernel ties everything the job started to, which it ends when the job ends |
| `jsapi` | Which JetStream API a connection speaks (embedded fleet domain vs external cluster), decided once; leader reads, hedged listings, pulls and write budgets for the JetStream clients. |
| `jsinflight` | Waits out a conditional JetStream publish refused as in flight (10164), which decides nothing, so it is never read as a lost compare-and-set race (10071). |
| `jsoncarry` | How a record round-trips through a build that only half understands it: a decode keeps the fields the struct has no home for and the next encode folds them back in; a carried field loses to a known one. A leaf over `encoding/json` and `reflect`. |
| `jsonscan` | Reads one JSON text a token at a time from an `io.Reader`, never holding a string, name or number whole, so session readers handle lines of any size. |
| `jsonwhole` | The one rule a message that makes its reader act is read by: whole, or refused naming the first member its build does not declare, by its JSON pointer. A leaf over the standard library. |
| `jsprovision` | The one place that decides how long a replicated JetStream create gets, how a forming cluster is re-asked, and how metadata reads are hedged; shared by `queue/jetstream` and `coord/kv`. |
| `kept` | What a record keeps of a payload too large to keep whole: `Len` weighs a value as the encoder escapes it, and `Record.Text` and `Record.Args` leave out the rest so that it reads as left out. |
| `keyring` | How whatever seals or signs under the fleet's keys reads them: at each use, since they may be renewed while a node runs. A leaf. |
| `loggate` | Test-only: no collected log line carries a company's content, and no logger is dropped or bound to the boot default |
| `logging`, `secrets`, `provision`, `envref`, `envfile`, `redact`, `workkey`, `backoff`, `cron`, `period` | The small shared grammars each package's doc describes, importing only the standard library, `words`, `plainjson` and one another, so any layer, `config` included, may use them. |
| `maintenance` | The retention sweep for short-horizon tables, state-log operation ledgers, coordination removal markers, removed seats' chat read state and Home boards, and mailbox retirement; a fleet singleton, never a replicated row |
| `mcphttp` | An MCP server reached over HTTP as a harness's stdio server: hands messages on as they are, and says why a server was not reached. |
| `mcprelay` | `crewlet mcp-relay <socket>`: the stdio MCP server a harness starts for a seat's tool session, copying stdin to the engine's per-run unix socket and back; reads only its argv |
| `mcpreview` | Decides from the fleet's MCP listings and the accepted tool definitions which tools a server changed since their levels were decided and which ask a person first (ADR-0078); one pure reading shared by every caller |
| `mergepatch` | Applies a JSON merge patch (RFC 7396) to a decoded document, and the one form in which two equal decoded values are equal in Go. A leaf over the standard library. |
| `metaterm` | The gate that refuses a JetStream metadata request in non-test code that no term's helper or marker covers, so none waits the client's five-second request term. |
| `modelcatalog` | What a model step suggests: each coding harness vendor's models, read from models.dev's public keyless catalogue and cached in memory on this node, never through a model vendor's API. |
| `module` | The format an integration outside the engine is written in: `module.yaml`, read strictly and checked as a whole, with the small language of its templates, paths and conditions. |
| `module/ask` | Asks a module's program a question for one connection: what the program is told, what its run may do, and what its answer may say. |
| `module/ask/asktest` | TEST-ONLY: a module's program written as Go functions, one for each question. |
| `module/atlasread` | Reads what a connection has at its vendor for the atlas, a part at a time, by asking the module's program. |
| `module/call` | Sends the requests a module's definition writes down, and those its program makes, for one connection: fills and signs each, waits and tries again as its vendor asks, and keeps what it signed with out of what comes back. |
| `module/connection` | One connection to an installed module: the form a person fills in, the Test beside a credential, and the pass that keeps its secrets and looks after it, read from the module's definition. |
| `module/deliver` | Reads one webhook delivery by a module's definition: the proof over its raw bytes, the handshake, the event it is, and the agents it wakes. Pure. |
| `module/host` | Runs the programs modules bring: each in a process of its own started from the engine's binary, WebAssembly behind Landlock and system call filters, held to a node's line of memory (ADR-3795). |
| `module/host/native` | Runs a module's program as an ordinary process for whoever writes one, with nothing holding it; no part of the engine. |
| `module/host/protocol` | What a module's program and the engine say to each other over the program's standard input and output: one question, the calls it makes, its answer. |
| `module/moduletest` | TEST-ONLY: two made-up modules, a support desk's and a code host's, and an installed package that holds the first. |
| `module/plan` | A module's call an administrator has to allow, before it is made: what they read of it, the digest of what they allow, and what the access log keeps. |
| `module/try` | What the engine makes of one call of a module's tool, or of one recorded delivery, from the module's files alone, for `crewlet module try`. |
| `named` | What a sentence the engine writes NAMES (a work item, a change, a commit, a page, a turn), carried beside its words as typed refs, each a kind, an id and the words that spell it, built by one builder so the two cannot drift. |
| `nodejoin` | What a server says to become a node and what it is told, over one request that it repeats: the code that signs both, the key its settings are sealed to, and the steps in between. |
| `nodelog` | The copy each node keeps of its own log, beside its store, and the reading of it by time, level and words |
| `nodestart` | What one start of a node leaves for the next, in files beside its store (its engine id, that it has ever started), and the lock of the one process that keeps the node |
| `nodetls` | What a node proves itself with to another of its company over TLS: a certificate made from each key in its file, trust in those the same keys made, and a pass that tells it from a stranger. |
| `notify` | The backend-neutral notification spine: conversation keys, digest coalescing, party resolution, the rate valve, wake-body fencing, and thread reads and status writes across chat surfaces. |
| `notify/notifytest` | Test-only: what a source's stated events owe a run they may join, asserted from each source's own tests |
| `objectives` | Service objectives as named constants with their reasons, plus the `Meter` every recording site calls and the `Beacon` that admits the dashboard's ready reports; alarms borrow thresholds from them (ADR-0015). |
| `observe` | The observability edge: what becomes a durable event-store row, what reaches the live dashboard, and the custody that lets a node without `data` keep its events on the fleet's data nodes. |
| `origin` | records where a failure left the engine's own code: a deferred stamp names the function a failure passed through. |
| `outside` | Each integration's vendor roots (a host and the company's values) a path extends, and shortcuts: what setup steps link and Ask Crewlet offers as a vendor page card. |
| `pagecharset` | Reads a page or a text as browsers do where its character set is in question: which one it is in, and what its bytes stand for in that, for the pages of an email and for what an agent opens. A leaf over `pagetokens`, `golang.org/x/net` and `golang.org/x/text`. |
| `pagetokens` | Takes a page apart into its tokens as `golang.org/x/net/html` does, with the end of a script where browsers have it. A leaf over the standard library and `golang.org/x/net`. |
| `panics` | The one way a contained panic is read: every `recover()` that keeps a defect from ending the process calls `Recovered`, which names the panicking function and its kind and tells the observers. |
| `personpush` | What waits on a person, said as their own devices are told it: one line for each thing, worded from the domains' rows. |
| `plainjson` | JSON written for a reader who reads it as text: `Marshal` leaves `<`, `>` and `&` unescaped and ends where its value does, and `Unreadable` says a caller's undecodable JSON in field terms. A leaf over the standard library. |
| `platformmail` | Opt-in mail through an operator's hook: template-only mail, signed, queued sealed in the coordination store and retried until the hook takes or refuses it. |
| `prefixgate` | Test-only: `api/httpjson`'s list of the module's package names is the tree's packages, both ways, one name a line in byte order |
| `prereqtest` | Test support: the one rule for a program or directory a machine may lack (fail under the make targets, skip in a bare `go test`), plus pin-file reading. |
| `presence` | The node's presence hub: who is in each room (an artifact's or a chat's) and what they are looking at, told between nodes and never stored, each frame sealed one way under the keyring. |
| `programtest` | Test support: writes a program a case then runs, under the fork lock, so no child forked meanwhile holds it open and has the kernel refuse it (`WriteFile`). |
| `provenance` | The one fence around text a model reads that somebody else wrote: a per-turn boundary, an author label and a trust level, one trust rule per surface, and a walk that holds every model call and every declared field to it. A leaf. |
| `publishgate` | Test-only: holds the workflows that publish the engine's image, and the scripts they ask the registry with, to a signature, a provenance and tags the registry really shows |
| `pushdevice` | The browsers a person is told on: who turned each on, on which proof, and when it is over with the session it was added from. |
| `pushduty` | The duty that tells people on their devices what has come to wait on them: what is news, what is held back, and how much at once. |
| `raftpeer` | How nats-server's raft groups count a member: the peer id, derived from the server's name. |
| `recordseal` | A record's seal under the fleet's keyring (ADR-0031): the frame, `Signer`, `Verifier` and three verdicts (`Verified`, `KeyUnknown`, `Tampered`). A leaf that links only `keyring`, so every sealing channel can use it. |
| `redeliver` | Webhook catch-up: has each vendor that can redeliver what failed while the edge was away, and the edge serving record of apps that gave up (ADR-0193) |
| `redeliver/redelivertest` | TEST-ONLY: what every vendor that keeps missed deliveries is held to, a hook the engine registers and a module's address alike, at a made-up vendor each stands up its own way. |
| `reference` | The reference pages this build generates (`crewlet reference`), and the marker that places each in the page `docs/` commits. |
| `regexlit`, `regexlit/regexlittest` | The literal substrings every match of a regular expression contains, derived once from its syntax tree so scans skip non-matching texts, and the generator that certifies it. |
| `research` | Web pages read for a model: any public `https` page, `GET` with no credentials, redirects only to public `https` addresses, 2 MiB in 15 s through the guarded dial, text in 12 KiB parts, cached ten minutes per node. |
| `runstep` | What went wrong in a run's own steps: its calls that failed or were made over and over, counted by `sandbox/executor` and told to the round's reviewer. |
| `runtoken` | The signed, self-describing per-run credential (OTLP receiver, tool bridge, Gitlet box git, artifact view ticket) that any node of a fleet can mint and verify; its key derivation also feeds the broker credentials. |
| `scenario` | Test-only: synthetic timelines of a company's work, each the shape of a measured operating pattern and nothing else, held to a closed vocabulary so no company data enters; imports no engine package. |
| `selfprofile` | What this process is busy with and waits for, watched for a moment, by places in the code. |
| `settingsfile` | A node's settings file on its machine: its text as the process read it, whether another file can take its place, and which other nodes go by it |
| `setup` | What an integration needs before it works, in one vocabulary every vendor and the dashboard share: requirements, the secret-then-pointer-then-epoch write order, vendor passes and credential checks |
| `shortcopy` | Finds an embedded member's copy of a stream that holds fewer messages than another member's, takes every lead off it, and refills and reports it until whole. |
| `shortcopy/lastwhole` | Keeps the blocks that a member's stream copies had when every copy was last whole, as second names for the server's own files. |
| `signedask` | The one rule for a request one node asks another to carry out over the queue's ephemeral verbs, and its reply: sealed with the fleet's record seal, bound to an id and deadline, never replayable (ADR-0031) |
| `signedask/signedasktest` | TEST-ONLY: a signed channel's meter, counting the ids its guards hold as the engine's gauge does. |
| `sigv4` | AWS request signing on the standard library alone: Signature Version 4 with an access key, and the IAM Roles Anywhere form that signs the same canonical request with an X.509 key. |
| `skipgate` | Runs `go test -json` for both test pipelines and fails the run on a skip no allowlist entry declares or an `Always` entry that stopped skipping. It also writes the `-timings` file the partition reads and prints the run's CPU and slowest tests. |
| `solo` | Declares a test package must have the runner to itself; `solo/partition` computes `make test`'s and `make test-solo`'s halves and CI shards from the imports, and a roster guard fails both ways |
| `solo/treegate` | Declares a test package a gate over the source tree, which `make test-gates` runs without the race detector |
| `sourcetree` | Where this repository's tree is for everything that reads its own files: the module root and a walk that skips VCS metadata, nested checkouts and `node_modules`; the module's one type-check loader for gates, and the byte order of a list branches add to. |
| `sourcetree/decltype` | Types a Go expression from the declarations it reaches, read from source with no type checker: the one walk every static gate that judges a value by its type is built on |
| `ssh` | The company's servers: the commands run on them, seat access and atlas read. |
| `stacks` | The stacks of a process's goroutines, read from the text that Go prints them as. |
| `stoppedwrites` | Tells which streams the embedded broker no longer writes, after a disk error it doesn't recover from without a restart. |
| `storegate` | Test-only: one writer and one reader of each database file, one door to the driver, and release targets that are the driver's |
| `tabular` | CSV and XLSX downloads of a table, one implementation of each, escaping formula-like cells and refusing what a format cannot hold, shared by the datastore export and the assistant's table cards |
| `testbinary` | Says whether this process is a test binary, for the few rules shipping code holds only a test to, and names the directories a test broker keeps its store in. |
| `textcut` | Shortening text with one marker for every cut: a payload named by size and digest, a long text kept at both ends, a rune-boundary cut last |
| `tokens` | Rolls LLM spend into the one breakdown a dashboard renders (phase, model, provider, worker, seat, time), for the live window and for named windows read from the replicated `usage` domain. |
| `tomltext` | Reads and writes TOML, alone in linking the library that does: a text is measured first, and one too long, too deep or of too many keys is refused before it costs the process. |
| `toolname` | Declares once the engine's own tool names that a package must spell but cannot import from the tool's owner; a leaf, with a suite walking the module's string literals for copies. |
| `toolname/toolnametest` | TEST-ONLY: the set of tool names `toolname`'s walk holds every string literal to, shared with the suites that hold a tool surface to it. |
| `toolsession` | One phase's tools served to one harness run over MCP, on a unix socket per run: the engine's end of `crewlet mcp-relay`. Transport only; the tool loop decides every call. |
| `toolsession/toolsessiontest` | The one contract suite every `toolsession.Dispatcher` (the tool loop's, the bridge's) runs, through a real MCP session, so the gates both hold are written once |
| `tracing` | OpenTelemetry wiring: one always-installed TracerProvider configured from `OTEL_*`, and the conversion between OTel spans and the event envelope's trace ids |
| `trashreap` | The trash reaper duty: purges what is past its term, as the system, for every domain the engine hands it (pages first, then artifacts, agents' emails last), under derived operation ids so a moved duty never purges twice |
| `unseen` | The signs that take no room where a text is shown, and the one rule for which of them its letters and pictures need and which only hide something; the text without them, or with those marked. A leaf over the standard library and `golang.org/x/text`. |
| `vaultkeyring`, `vaultkeyring/vaultkeyringtest` | Opens a keyring kept as Vault transit ciphertext (`secrets.vault`) at start, one login and one decrypt per entry, the token dropped; and a recorded fake of those two calls. |
| `vendortext` | The one form of the words a person follows at a vendor: plain words, the vendor's own UI names and menu paths, and each page linked on the words that name it. |
| `version` | What the binary calls itself: the stamped release tag, else the module build info, else `dev`; `IsDevelopment` allowlists the unversioned spellings so the credential-free development principal never runs on an unknown one. |
| `walled` | Holds a process that reads what strangers wrote: the engine's binary started again behind Landlock, system call filters and a limit on its memory, which it puts up by itself. |
| `watch` | Watches: a check run on a work item's behalf with no model turn, waking the item only when the result changes or matches; the caps, the cadence and the duty (ADR-0162). |
| `webpush` | Sends one encrypted message to one browser through its own push service (Web Push), and says what the service answered. |
| `webpush/webpushtest` | TEST-ONLY: a browser that opens the messages it is sent, and a push service that keeps what it took. |
| `whsec` | The Standard Webhooks signing-secret format, decided in one place for minting and verifying. |
| `wiregate` | Test-only: every flag and number a client receives is sent at zero or its field says why not, the dashboard's wire types declare each as it is sent, and its contract directory is `clientsource`'s contract, both ways |
| `words` | Says a set in a sentence (`Or`, `And`, `AndMore`, `Said`) instead of Go's bracketed slice. |
| `words/wordstest` | For tests: holds the names people write or press (settings, flags, commands, routes, questions, tools) to the words of `docs/reference/words.md`, with the names excepted from it. |
| `wordsgate` | Test-only: refuses a set printed in brackets or joined by hand in the module's text, an em dash in person-facing text, and a new setting, flag, command or question with a word `docs/reference/words.md` replaced |
| `yamledit` | Changes a YAML document in its own text by a JSON merge patch, every other byte left as it was written, or says why a person has to. |
