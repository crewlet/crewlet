# Security Policy

## Supported versions

Security fixes go to the latest release and `main`; no backports.

## Reporting a vulnerability

Report vulnerabilities **privately** via
[GitHub's private vulnerability reporting](https://github.com/crewlet/crewlet/security/advisories/new)
("Report a vulnerability" on the repository's Security tab). Never open a
public issue for anything you believe is exploitable.

Include what you can: affected version/commit, a reproduction or proof of
concept, and the impact. Expect an acknowledgement within a few days, then
updates.

## Scope notes for operators

- **Agent credentials are per-seat by design.** Each agent's external
  identities (GitHub, Slack and other tokens) are separate service accounts;
  scope them minimally. The engine never needs a personal admin token at
  runtime (provisioning CLIs need an admin credential, once).
- **Session cookies are signed with the Tier A keyring, and a node without
  one does not start.** Every node needs a keyring (`crewlet validate`
  refuses a file without one). The engine never falls back to a per-process
  key: each ingress node would accept only cookies it minted. The cookie is
  `HttpOnly`, `Secure`, `SameSite=Lax` and carries the `__Host-` prefix when
  `api.external_url` is not plain http, which stops a sibling subdomain
  writing one. It holds only ids, two deadlines and a MAC (no login, address
  or permissions), so one recovered from a proxy log discloses and
  authenticates nothing. **Dropping a keyring entry ends every session signed
  under it**; see the rotation runbook in `docs/concepts/secret-store.md`.
- **A sign-in endpoint discloses nothing about who exists.** Every refusal is
  one generic error (no such login, wrong password, wrong second-factor code,
  code already spent). A node whose keyring lacks a key somebody's password is
  sealed under refuses every login's password with one `503` instead, so it
  never says whose it can't check. Timing is kept equal two ways: the throttle
  is keyed on the subject as TYPED, from the request's source, and decides
  before any lookup (a throttle keyed on the resolved person is one only real
  people can trigger, so its delay becomes the oracle); and a nonexistent
  subject is verified against one dummy verifier at this build's cost, the same
  argon2id derivation under the same verify cap as a hit. What still separates
  the arms: the directory read before the derivation, and a verifier stored at
  another cost than this build's, until the next sign-in rewrites it.
- **A failed sign-in costs a wait, never a lockout.** Each failure doubles the
  wait before the next attempt on its key, one second to thirty; a correct
  credential after the wait always succeeds (an outsider could cause a lockout
  against any login they can type). A success clears only its own (subject,
  source) pair. A second-factor code is also throttled on a curve keyed on the
  person, reached only past their password, so guesses cannot be spread across
  addresses; the wrong code that takes it to its ceiling is announced as
  `iam_second_factor_throttled`, meaning the password is known and should be
  rotated.
  - No address is refused on its own: that let any stranger at an office's or
    proxy's address hold every sign-in from it at `429`. One password tried
    across many names from one address is bounded by the password floor, the
    argon2id cost and the verify cap, and shown in the audit trail's
    per-minute failure count by source.
  - An invitation link meets no curve; its secret's 256 bits bound a walk.
  - No curve stands before a bearer (Tier A token, machine token, session
    cookie): it names nobody until compared, so a curve could only key on the
    address, with the same `429` hold. A bearer is protected by its length and
    randomness (a Tier A value under 26 characters is refused); every refused
    one is counted in that same per-minute count.
  - Behind a proxy, name it in `api.trusted_proxies`; otherwise every caller is
    the proxy, and a stranger guessing at somebody's login slows their own
    sign-in.
  - The curve is per node, not shared through the coordination store: on N
    nodes behind a load balancer, up to N times as many attempts are admitted,
    still bounded by the twelve-character floor, the blocklist, the argon2id
    cost and, for a person who holds one, a second factor.
- **Passwords are argon2id at 64 MiB, t=3, p=1, with a twelve-character minimum
  and no composition rules.** The digest is sealed under the fleet keyring as a
  second factor's seed is (below). The parameters are in it, so raising the cost
  re-hashes each person's on their next successful sign-in (the only moment the
  plaintext is available). A re-hash only raises a cost: a node on an older
  build in a rolling upgrade leaves a newer verifier as is. Machine tokens and
  recovery codes are SHA-256, deliberately: both are minted from `crypto/rand`,
  so there is no dictionary to grind, and argon2id would add a hundred
  milliseconds to every CI request for nothing.
- **A second factor's seed is sealed, under the fleet keyring.** TOTP is
  symmetric, so the seed must be kept as a secret, not a verifier, in an
  estate replicated to every node, snapshotted, backed up and donated to
  joining peers. It is sealed at enrolment, bound to the person *and* the
  credential, and opened only to check a code; removing the person erases it
  from every node's rows, as it does their name and address.
- **An invitation link carries a secret, and the estate keeps only its hash.**
  The invitation's id is the row's key (in every snapshot, backup and access
  log it passed), so it opens nothing alone. The link is
  `…/dashboard#/invite/<id>.<secret>`, the secret after the `#`, which no
  browser sends to a server; the dashboard presents it beside the id in a
  header or body, never a URL, and a wrong one is refused exactly as an id
  nobody issued is. **Builds before this change made the id itself the
  link**, so their invitations are in every backup as working credentials;
  they are now redeemable by nobody, and the remedy is to issue them again.
- **Whoever creates a person is shown that person's first password link.** An
  administrator can create somebody directly on a vacant human seat (`POST
  /iam/people`, `crewlet iam create`, or **Create person** on the seat in the
  org chart) instead of inviting them; the answer carries the first password
  link, shown once, to send on. Until spent, or for its week, it sets the
  password of an `active` person who acts as that seat, so holding `admin`
  plus a vacant human seat is enough to obtain a credential that acts as the
  seat. Two rules bound it: a create confers only permissions its writer
  holds, as an invitation does; and the link signs nobody in, so a required
  second factor is enrolled at that person's first sign-in. `admin` is already
  host access (below), so this widens nothing; give it only to people you
  would trust to put somebody on any vacant seat. Treat the link as an
  invitation: send it over a channel only they read, and if anybody else may
  have seen it, end it before it is spent by issuing a password reset link or
  ending their sessions. The issue is an `iam_password_reset_issued` event
  marked `first`, naming who created them.
- **A first password link and an invitation link are derived, under the
  company's blind key.** So a retry of a create or invitation whose answer was
  lost returns the same link, each link's id and secret are MACs under the
  blind-index key (an invitation's of its operation key, a first password
  link's of the person the create's key derived), and the estate keeps only
  the SHA-256 of the secret. Whoever holds that key can compute every open
  link's secret, which adds no exposure beyond the keyring: the key is sealed
  under the fleet keyring, whose holder can already sign any state-log record,
  open every sealed name, address, password digest and seed, and sign session cookies. Protect
  the keyring as the root of trust; a stolen identity log, snapshot or backup
  without it computes no link. If somebody else may have it, follow
  [these steps](docs/concepts/secret-store.md#where-somebody-else-may-have-a-key).
- **Every API route requires a credential, reads included.**
  `allow_anonymous_read` is gone: it served `/events` and `/ws/stream` (full
  LLM transcripts, the roster) without
  one, by default, and could not be closed durably (an `omitempty` bool whose
  safe value was its zero, so `false` did not survive an export round trip). A read-only
  script holds a service account's token with no permission at all. Reachable
  without one is a short fixed list of *exemptions*, not a posture anything
  can widen: the probes, the signed webhook edges, the per-run token paths, and
  the dashboard shell, which ships no data.
  `api.auth.disabled`, which authenticated the *empty* credential into full
  operator authority with no bind check anywhere, is gone with it.
  `crewlet run -dev-principal <login>` is what replaces it for local work, and
  it is a **flag rather than a config field** because a field reaches
  production by being copied into an image. It is refused unless `api.host`
  binds loopback *and* the binary is a development build, grants every app —
  and `admin` only where `api.auth.admin` is `serve` — and logs a warning on
  every boot that enables it.
- **Everybody signed in sees the overview, and nobody without admin or the
  seat's lead sees a transcript.** Every principal the request guard resolves
  — a person handed no permission at all, a service account, a machine token —
  reads the company's overview: the org chart with each human seat's holder by
  name, what every agent is doing (its status), spend, budgets, schedules and
  the tools list. That is deliberate: a company is a shared place, and a
  colleague handed no app still sees what it is doing. What it never carries is
  a *body* — a prompt, a response, a tool's arguments, an executor's task or
  question, its live output, or the transcript a seat's executor session keeps
  of every file the run read and every command's output — which goes only to an
  administrator and to the seat's lead (`audit.seat.read`, one verb for all of
  a seat's trail), and for an executor's question to the person it is put to.
  A session's transcript reaches nobody its live output did not, but it holds
  more than that output showed: every tool call's whole input and each result's
  text, where the live output names a call's subject and a failure's first
  line. So a seat's lead reads the contents of the files their agent's runs
  read. The transcript is passed through the engine's redaction again as it is
  read, but that matches known credential shapes, not values: a secret of no
  recognisable shape that a run read or printed is in it as it was. Nor does
  the overview carry a credential, a login of anybody else's, an external
  contact id or the company-wide trail, which are `admin`'s, nor the company's
  code, which takes `gitlet` through every door — the dashboard, git and the
  code tools — so a person handed no app reads no repository, and an agent
  works on code in a turn they woke only if they hold it. A seat's browser, the
  state it is in and its screen as its box shows it, goes only to an
  administrator and the seat's lead (`executors.browser.watch`), a person's
  alone, never an agent seat or Ask Crewlet: its pages can show a credential,
  which pixels do not redact. Each watch is recorded as it starts and as it
  ends, a stream is opened only by a request that names its reader, and it is
  served inert. Only a person who may steer the run, in their own dashboard
  session and never through a token, takes the browser from its agent and acts
  in it (`executors.browser.control`): each take, release and hand-back is
  recorded, nothing they type, paste or copy in it is, and the agent can read
  whatever they type there. The dashboard draws its frames as pictures it types
  itself, a page's titles, addresses and dialogs as text, never as links, and a
  person's controls beside the picture, never over it, with none of it in the
  page outline Ask Crewlet is sent. If the existence of a seat, an agent's
  current status or the company's spend must not reach somebody, do not give
  them a credential
  (`docs/concepts/identity-and-access.md#everybodys-overview`).
- **Carrying a credential is not the same as being allowed to use it.** Every
  route and every socket question declares who may ask it (everybody, one of
  the [permissions](docs/concepts/identity-and-access.md#access-admin-and-one-permission-per-app),
  `admin`, `worklet`, `doclet`, `artifacts`, `chatlet` or `gitlet`, or a verb the answer
  decides record by record), and both transports are decided by the same
  registry, so a question cannot be reached by choosing a channel. A route
  registered without saying so is a build failure rather than a route that
  answers to anyone.
- **`admin` is host access: it runs code on every engine host.** It is
  deliberately one permission over the whole company — its configuration, its
  credentials, its people and its deployment — and the configuration it
  writes runs code: a stdio `mcp_servers` entry is a `command` the
  engine starts as its own user on every node that runs seats; a
  `providers.llm` entry names a harness it runs, and every agent seat's
  executor is that harness's own fully permissioned run, which a `run_in: direct`
  cell (on the entry, or as `providers.sandbox.default_run_in`) runs, with the
  seat's setup steps, as that same user on the engine host; and a seat's model
  chain (which places its run), credentials and `mcp_env` are part of the same
  document.
  Whoever holds it can therefore run anything on every
  engine host and read whatever the engine's user can: the Tier A file, the
  keyring that signs every session, and every credential the store holds. Give
  it to the people and pipelines you would give a shell on those hosts. A
  machine token can carry it — a deploy job applying configuration is what one
  is for — so minting one with it hands that job the same reach. Two locks
  keep such a token off what needs a person present: the authority table
  refuses a request that presented a token on revealing a secret, every
  directory write, ending everybody's sessions and changing how somebody proves
  who they are, and the identity domain refuses every administrative record —
  an enrolment, an invitation, a permission change, a suspension, a removal —
  written
  through a machine token, whatever it carries. Every write under it that can
  start a process — the company document, connecting an integration — asks for
  a recent step-up, so a stolen session cookie alone does not reach it.
- **A child process is handed an allowlisted environment, never the
  engine's.** The engine's environment is where Tier A's `${VAR}` references
  resolve from — the keyring, every `api.auth.tokens` value, any credential
  in an external `stream.url` — and
  where the engine reads its collector credential (`OTEL_EXPORTER_OTLP_HEADERS`),
  often beside an operator's own tokens (such as `GITHUB_TOKEN`);
  so no process the engine starts inherits it: a
  stdio MCP server, a harness, a local sandbox's harness and the
  container runtime's own CLI each get `PATH`, locale, TLS trust and proxy
  settings, the host user's home and temporary directories where they run
  in no box of their own, and what their configuration declares. That keeps the
  engine from *handing* its secrets to code that never asked for them. It is
  not isolation: a child runs as the engine's user and can read what that user
  can, `/proc/<engine pid>/environ` included. A tool server you do not trust
  needs a different user or a container around it.
- **A cross-site write is refused by its `Origin`.** CORS decides who may
  *read* an answer; on a state change that is the part an attacker does not
  need, so a separate check refuses a non-read whose `Origin` is not an address
  this deployment is reached at. An absent `Origin` is allowed for a bearer
  client — a cross-site page cannot make a bearer travel — and refused for a
  cookie-authenticated request, which a browser would always have sent one on.
- **Only the webhook and sandbox routes need to be public.** The routes a
  vendor or a box calls — `/webhooks/*` (vendor deliveries, verified by each
  vendor's signature or shared token) and the sandbox endpoints
  `/otlp/{token}`, `/mcp/{token}`, `/box/git/*` and `/box/gitlet/*` (a signed
  per-run token in the path, or as git's password: the tool bridge's has no
  expiry and ends with its run, the others expire) — hold no
  credential of a person's. A box that does not share its node's loopback (a
  container on the runtime's network, a box on a satellite in another network
  or on a seats node without ingress) reaches only what is published, and it
  runs untrusted code fully permissioned. Setting `api.public.port` serves
  these routes on a listener of their own and nowhere else, and every other
  route — `/config`, `/secrets`, `/iam` and the sign-in routes under `/auth`
  included — only on `api.port`, so a deployment can publish the first and
  keep the second private, out of every box's reach, without filtering paths
  in a proxy. A vendor is handed the
  public listener's own address, `api.public.external_url`, and a person
  `api.external_url`, so no link anybody follows points at the published
  socket. The public listener answers every route it does not serve with the
  same `404` it gives a path nothing serves, whatever credential is sent — so
  the published socket neither reveals the admin routes behind it nor answers
  differently to a valid one
  (`docs/guides/deployment.md#exposing-webhooks-without-the-admin-api`).
- **`api.auth.company_writers` prevents drift; it is not a privilege
  boundary.** It refuses a change to a managed company document from every
  credential but a listed Tier A token — a person's session, a machine token
  and a lead editing their own team included — but every administrator still
  writes the secret store and can reload (`POST /config/reload`), so they can
  rewrite any value the document references through a `${VAR}` — a model key,
  a webhook secret, an endpoint — and publish it. A value rewritten in the
  secret store alone still takes effect at the next activation: a reload, the
  managing system's next apply, or a restart. Do not grant `admin` to anyone
  you would not let change what the company does
  (`docs/concepts/configuration.md#managed-configuration`).
- **A node that cannot read identity answers `503`, never `401`.** The
  principal a node could not check and the principal that presented nothing are
  the same empty value, and reporting the first as the second tells everybody
  holding a valid credential that theirs is invalid for the length of the
  outage — which is how a company gets taught to reset working passwords during
  one.
- **`api.auth.admin` says whether a node serves admin, and it is required.** A
  person's permissions live in the replicated store, which is not a tier this
  deployment's operator controls. This is each node's statement, in the tier
  that holds the keyring, of whether `admin` counts there at all: `serve`, or
  `refuse`, which clamps admin away from every principal composed on the node
  and keeps every app. A node published to the people who use the company,
  where nobody should be able to administer it however their row reads, is a
  `refuse` node. It is applied per node, per request, so it needs no write; each
  node publishes its posture so a mixed fleet mid-rollout is visible rather
  than silent.
- **A Tier A token is a real credential and is checked as one.** Each entry
  states its own `grants` (required and non-empty, naming only `admin`,
  `worklet`, `doclet`, `artifacts`, `chatlet` and `gitlet`, and refused for `admin` on a node that refuses it),
  and its value must clear
  a 26-character floor on what the `${VAR}` *resolves to*, so a reference
  cannot be the way around the rule. At least one is required on every node
  that serves the API: a fresh deployment's identity estate is empty, so it is
  what creates the first person, and on a running one it is the way back in
  when an administrator has locked themselves out.
- **The company configuration is always sealed at rest.** Every revision is
  encrypted and authenticated under the Tier A keyring before it reaches the
  store — there is no plaintext mode, and a node reads only sealed revisions —
  so a copied store file, a backup or a volume snapshot carries ciphertext
  alone. The keyring is the root of trust: keep it out of the store's backup
  domain. See
  [Encrypted at rest, and authenticated](docs/concepts/configuration.md#encrypted-at-rest-and-authenticated).
- **The fleet's embedded broker admits only its own nodes, encrypts every link
  between them, and what crosses it as an instruction is still signed.** A fleet's embedded
  members route to each other on `stream.cluster.port`, and a node without
  `data` reaches them on `stream.leaf.port`. Every connection to an embedded
  broker presents a key derived from the Tier A keyring — a route its
  credential, a leaf link and the operator's nats tool an nkey signing the
  member's challenge, a node's own clients in process — and anything else is
  refused, counted and logged
  ([ADR-0094](adr/0094-the-fleets-broker-admits-only-a-key-derived-from-secrets-keys.md)).
  Each link runs inside TLS whose listening end proves itself by a certificate
  made from the same keyring, before the other end presents anything. But
  admission is per connection, and says nothing of who wrote a message; an
  external cluster (`stream.type: nats`) admits whom its own
  operator chooses, and a node dials one only where its servers authenticate
  their clients. So every state-log record is still signed under the
  keyring and verified before any node applies it, and so is every request one
  node asks another to CARRY OUT, and every reply, on every channel that
  carries one: a node without `data` asking a data node's estate service to
  write (the data node writes as the actor the request names), any node asking
  a broker member to remove a voter from the metadata group (the member does it
  through its own system account, changing the quorum every election runs on),
  a person's note to a running turn (the running node offers it as the person
  it names), a seat's holder asking the node a `direct` or `container` box is
  on to read it back (that host reads the box and pauses it, as the collection
  it is part of does), a box's tool call relayed to the node holding its
  session (that node runs it as whoever the call's token names, and its answer
  goes back to the box as that node's), a request about a person's
  Ask Crewlet turn running on another node (the running node hands the turn
  over, or stops it, for the person the request names), a code search of
  several repositories (each Gitlet node reads its repositories as the asker
  the request names, judged by that asker's grants), a test of an MCP
  server asked of the nodes it runs on (each launches the server's command, or
  dials its address, as the company and with the credentials the server is
  started with, a draft entry's included), a person's watch of a seat's
  browser, asked of the node holding the seat (that node has the box's
  browser show its screen to the fleet, and lists the person as watching),
  a person's hand-back of a seat's browser, asked of that node too (it
  ends the person's control and hands the box their note for the agent), and
  a person's input to a seat's browser they hold, asked of that node too (it
  has the box apply their clicks, keys and text to the browser).
  Unsigned, each would let anything the broker admitted write as anybody,
  change the broker's quorum past every check the operator's route makes, put
  words in front of a running agent under anybody's name, have a run's box
  read back and paused, call a running seat's tools as that seat, stop
  anybody's Ask Crewlet turn, read any repository as anybody, have a node
  launch any command, or dial any address, with the company's credentials,
  have any box's browser show its screen or list anybody as watching it,
  end anybody's control of a seat's browser and put words in front of its
  agent under their name, or act in a held browser as the person holding it.
  So is the live relay, which only reads but whose answers a data node whose
  own copy is out of service pushes to its dashboards as a sound peer's
  committed chat messages and datastore documents: unsigned, anything the
  broker admitted could show words in a room, or values in a shared table,
  under anybody's name. So are the frames a node broadcasts for its peers to
  show: who is in a room, an Ask Crewlet turn as it streams, which is also
  encrypted under the keyring because it carries the person's conversation,
  and a watched seat's browser screen as its box shows it, which is not: every
  node of the fleet can read the pages a watched browser shows, in that
  broadcast and in a watch's reply. A person's input is signed and not
  encrypted too: every node can read what they type and paste, and what a copy
  reads, in the request and in its reply.
  Each request is bound to an id and a deadline inside its signature, and a
  node refuses an id it has taken for as long as the request's deadline, with
  the allowance its channel gives two machines' clocks, could still admit it;
  a node that restarted inside that window has forgotten the ids it took, so
  what keeps a replay harmless there is the channel's own receiver: a box read
  is made only where the run's record licenses it, and a hand-back is carried
  out only by the process it names, as a compare-and-set at the hold's epoch
  for its owner that ends nothing twice, and a person's input applies once and
  only under its hold, by its epoch and its number. A frame under a key the
  receiver does not hold is not applied, or not run; one that fails under a key
  it holds is refused and logged. The links hide what crosses them from the
  network and from nobody the broker admits: every node can read the records,
  the event stream and the coordination store, whose writes are guarded by
  compare-and-set rather than a signature — except a person's answer to a
  parked executor and a person's note to a turn whose executor is in its box,
  which the executor's record carries sealed under the keyring and which
  nothing hands to a model until it opens — and the scatters that only answer
  the question their asker put — history, search, a sandbox's tail — are not
  signed. An external cluster's links are as private as its operator makes
  them. Keep both ports on a private network all the same, and coding boxes
  off a node's host network. The decisions are
  [ADR-0031](adr/0031-every-state-log-record-is-signed.md) and ADR-0094, and
  the note's
  [ADR-0067](adr/0067-a-note-to-an-executor-waits-sealed-on-its-record.md).
- **Removing a person erases their values from every data node's rows — and not
  from the identity log or a backup until those let go of them.** A person's
  name, address, password digest and second-factor seed are sealed under the
  fleet keyring, bound to them, before any record carrying them is published.
  Removing them deletes their rows and clears every sealed value of theirs from
  the rows that outlive them — an invitation addressed to them, the audit
  trail's rows — on every node, in the transaction that removes them. What it
  cannot rewrite: **the identity log** keeps the records that wrote those
  values, sealed, until the retention trim passes them (never before `min_age`,
  a week by default, and later while a trim term holds the log); **every
  backup** holds what it held when it was taken — the rows before the removal,
  the log's records after it — until it is deleted or ages out (about three days
  on [each data node's own
  schedule](docs/guides/backup.md#every-data-node-backs-itself-up) as it comes,
  a fortnight on the [tiered
  one](docs/guides/backup.md#where-to-put-it-and-how-often) the backup guide
  suggests), and restoring one taken before the removal brings the person back
  whole; a **raw copy of `stream.store_dir`** — the cold runbook's copy, a
  filesystem snapshot — can carry trimmed records until the broker rewrites the
  file holding them; and on a node that dials an external NATS cluster, **that
  cluster's own backups** hold the log on that cluster's retention. Every one of
  those copies is sealed under the keyring, so it is readable by whoever holds
  the copy *and* the keyring — which the operator does by design. When an
  erasure has to be complete, remove the person, let the identity log's trim
  pass the removal, and delete or expire every backup and raw copy taken before
  that. What outlives the removal on purpose: their id, the tombstone (who
  removed them, when, and which claims they held — an address as its blind,
  never its value), and the audit trail's rows naming them, because a history
  whose authors evaporate is not an audit trail. **Their login outlives it too,
  in the clear**: it is on the removal record in the identity log (so in every
  backup and donated snapshot), in the tombstone's `iam_removed.claims_json`,
  and in the trail's reasons (`suspended by jane.doe`). A login is deliberately
  not sealed — it is printed beside everything its holder does — and the one an
  invitation's form or an administrator's create proposes is derived from the
  address (`jane.doe@example.com` proposes `jane.doe`), so after a removal the
  address's local part is usually still readable. If a person's login has to be
  erasable, do not derive it from a personal address: give them one that names
  nothing about them. See [Removing somebody erases what is theirs from every
  data node's
  rows](docs/concepts/identity-and-access.md#removing-somebody-erases-what-is-theirs-from-every-data-nodes-rows).
- **Personal data in configuration revisions.** Every node keeps its own copy
  of every company-config revision it has ever met, in an append-only table
  that is in every backup of that node. A human seat's `email` and `contact`
  account ids are part of the org chart in that document, so they are
  archived in every revision that carried them — and removing the seat does
  not reach them, because the removal writes a *new* revision. The revision
  table is swept: 400 days, plus the active revision and its parent chain
  (see
  `docs/guides/retention.md#the-configuration-archive-and-the-one-thing-a-purge-cannot-reach`),
  and backups hold what they held until you delete them, so apply your own
  retention to those.
- **An artifact page can send what its viewers may read to a site its
  author chooses.** Pages run on the separate artifact origin in a sandboxed
  frame, and their policy keeps a viewer's datastore row from running as
  script and keeps fetches, sockets, images and media on the artifact's own
  origin. It does not stop the page's OWN script from loading a script from
  another site (the strict policy's `'strict-dynamic'` trusts every script a
  page's scripts create, and a page can read its own nonce), and a script
  load carries whatever the page puts in its URL. A page whose author means
  to can therefore send each viewer's readable rows, and who the bridge says
  the viewer is, to a third party without a click. Only someone holding
  `editor` (or the owner) publishes, every version names who published it,
  and the publish-time linter refuses literal remote scripts, so an honest
  page never does this by accident; share `editor` with seats and people you
  would trust with every viewer's readable rows. See
  `internal/api/pagepolicy` for why a nonce-based policy cannot close this.
- **Where each executor runs is the isolation decision.** Every agent seat's
  executor is its harness's own fully permissioned run — Claude Code with a
  model reviewing its steps, which is no boundary, or under
  `bypassPermissions` where its entry sets `auto_mode: false`; OpenCode with
  every action allowed but `question` —
  because a headless run has nobody to answer a permission prompt, so the
  cell it runs in, not the harness's own prompts, is the isolation model. The cell
  is the one the `providers.llm` entry it launches on names in `run_in`, else
  `providers.sandbox.default_run_in`. `container` is a Docker or Podman
  container on the engine host; `direct` runs
  a fully permissioned harness **as the engine's own user on the engine host**,
  which keeps each box's state apart and not the host — the run can read
  what that user can. Use `direct` only on a dedicated host you are willing
  to hand to an autonomous agent, for the entry that needs the host itself,
  or for a first run on your own machine while its seats take work from you
  alone — the quickstart's start; for any other instance, a
  workstation included, and before a seat takes work from anyone else,
  place the runs in `container`. Treat anything you put into a
  box (tokens in `role.sandbox.env`) as visible to the code that runs there.
  See
  [Code Sandbox § Local sandboxes](docs/concepts/code-sandbox.md#local-sandboxes).
- **A deck runs nothing, and its renderer is a trust boundary.** A `slides`
  artifact is drawn on the dashboard's own origin, so it is held to a closed
  subset at publish (no script, no event attribute, no embedded page, no style
  value naming a URL, a drawing that references only its own ids, images and
  typefaces only as files of the version), and the dashboard builds every
  element from the engine's parsed tree with the same allowlists again,
  never parsing a slide's markup or writing it into the page. The dashboard's
  `img-src` admits `blob:` for the object URLs it makes of a deck's images and
  of a seat's browser frames, which only script already running on that origin
  can mint. A defect in either list is a security issue; report it as one.
- **A design's canvas runs nothing, and its boards are framed one document
  per ticket.** A `design`'s `canvas.json` is drawn on the dashboard's own
  origin, so it is a closed format read strictly at publish (numbers within
  bounds, paths of the version, plain text, colour names the dashboard maps to
  its own palette, no unknown field), and the dashboard draws it with its own
  components. Each artboard is an HTML page framed on the artifact origin like
  any page, under a ticket minted for that board, which opens that page and
  no other as a document. A board cannot open a print dialog: the host prints
  it, and only on the reader's own gesture. See ADR-0035, "One document per
  ticket".
- **Artifacts run on an origin of their own, and where that origin lives is
  your decision.** An artifact is HTML and script written by a person or an
  agent, so the engine never renders one on the dashboard's origin: the
  `api.artifacts` listener serves artifact bytes and nothing else, holds no
  credential, never reads a cookie and never sets one, and a page reaches the
  engine only through the dashboard, as the viewer. Give the listener a host
  on a **registrable domain other than the dashboard's** (for example
  `https://{artifact}.example-usercontent.net` beside
  `https://crewlet.example.com`): only then does each artifact get a real
  origin of its own. On the dashboard's own site, on a second port of its
  host, or with one plain hostname, every artifact is served with an opaque
  origin instead, which is safe but leaves browser storage unavailable to
  pages, and `crewlet validate` warns about the same-site case. An origin
  equal to the dashboard's, the public listener's or any
  `api.auth.allowed_origins` entry, or a parent domain of the API host, is
  refused outright. Revoking a share stops the next document request; a node
  whose copy of the shares is stale asks a peer and answers `503` rather than
  serve from it. Put TLS in front of the listener exactly as you do for the
  dashboard, and never front `/t/` paths with a shared cache: only
  `/_crewlet/runtime/` and `/_crewlet/kit/` are cacheable. See
  `docs/guides/artifacts-serving.md`.
