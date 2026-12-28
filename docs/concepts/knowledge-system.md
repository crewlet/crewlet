# Knowledge System

The knowledge system (`internal/knowledge`) is the read path agents use to find context not in their system prompt: the team knowledge base. **Exactly one backend per company**, chosen by `knowledge.backend`, behind a `knowledge.Searcher` seam every consumer reads through. A `Searcher` takes plain text (never a backend fragment or space key) and answers ranked hits. The executor writes that text itself and searches with `search_knowledge`; no turn-start block carries pages.

**One backend is a rule, not a limitation.** "What do we already know about this" must not depend on which searcher was asked, so the config refuses a company that wires two.

## The two backends

```yaml
knowledge:
  backend: doclet      # the default: Doclet, the engine's own pages
# backend: confluence  # a live search against Confluence at query time
# backend: acme_wiki   # the same, for an app that an installed module connects
# backend: none        # no knowledge base, and no search_knowledge
```

| | `doclet` | `confluence` |
|---|---|---|
| Where pages live | the fleet's own ordered log, applied into every data node's database | a Confluence site |
| How search works | keyword (BM25 over the node's own index) | CQL against the site's search API, live at query time |
| Who it searches as | the engine: every seat reads every page, so no per-seat credential can be missing | **the agent's own user**, so Confluence enforces its page permissions natively |
| Staleness | the index is built behind the node's own applied rows; a node still indexing SAYS SO rather than answering empty | none: no local copy |
| What it costs to set up | nothing | a site, a space, and a per-seat account |

### Doclet: an index, and what that means

Every page change is one record on an ordered log; every data node applies it into its own database, and a lexical index is built behind those rows asynchronously (tokenising a large wiki takes minutes; inline it would sit inside the apply transaction that holds the node's only writer).

So a search on a freshly joined node can run against an index still building, which is **a different fact from an empty company**. The dashboard and a seat's own prompt both say which: a seat is told "the knowledge base is not searchable from this node yet — ask a colleague rather than concluding nothing has been written down", because a seat reading an empty result would write a page that already exists.

Ranking is BM25 with term-frequency saturation and length normalisation (so a 20 KB runbook does not outrank the one-paragraph page that is the answer), and each word a page holds counts however long the page (so a long reference table that lists a name is still found by it). A word is found in any of its forms, and inside text written without spaces, and a name typed whole (a path, a metric, a work item's key) finds the page that writes it whole first ([How words match](../guides/search.md#how-words-match)). There is no phrase query, proximity or query language: an agent writes a keyword line and a person types into a box.

The engine keeps three keyword indexes, each over its own rows and none ranked against another: the knowledge base's (pages and work items); chat's ([Chatlet](chatlet.md)); and the words of Gitlet's changes ([Searching changes by their words](gitlet.md#searching-changes-by-their-words)), which narrow a listing of changes and are never ranked.

### Nothing is ranked by meaning

A search finds a page by the words it holds, never by what it is about: the engine computes no embedding of a page or of a question ([ADR-3368](https://github.com/crewlet/crewlet/blob/main/adr/3368-nothing-is-searched-by-meaning.md)). So search works from the first page on with no vendor account, sends no page to one, and never waits on one. What it can't find is a page that shares no word with the question ("how do we handle rate limits" against "429 backoff in the GitLab client"): the remedy is to ask again in the words such a page would use, as a search that finds nothing tells a seat.

### Every document carries a bucket

The index stamps each document, a page or a work item, with a **search shard**: a stable hash of its own identity into 64 fixed buckets.

It is unrelated to anything else the engine partitions on (stream, project, container, log position, node holding the row), and that independence is the point:

- **A source that moves keeps its bucket.** Bucketing on the filed project would re-bucket every task a re-file touches, and a search over the old bucket would miss it silently (a result set one document short looks like a corpus one document short).
- **The division follows the corpus, not the company's shape.** Bucketing on a project puts the busiest project in one bucket.

**A single node reads every bucket.** A fleet above 50 000 documents divides them: each live data node scans a contiguous range, returns its best candidates *with scores*, and the asking data node merges. There is no routing plan and nothing to configure: the division is a sorted roster of the data nodes and a remainder, and every node computes the same one. See [Search](../guides/search.md) for the merge order, why BM25 stays comparable across a divided scan, and what a partial answer names.

The count is fixed for the life of a deployment and not configurable: changing it re-buckets every document, costing a full index rebuild rather than a rebalance.

### Confluence: no local copy at all

Shared knowledge is read straight from the backend on demand: no sync worker, no index to keep fresh, no staleness window. It authenticates as the agent's own user, so the backend's own permissions apply.

There is no scope ladder for shared docs on this backend.

---

## Data flow

```mermaid
flowchart TD
    KS["KnowledgeSearcher<br/>search_knowledge: the seat's own query"]
    DOCLET["doclet: this node's own rows,<br/>through its BM25 index"]
    CQL["confluence: live CQL at the site,<br/>as the seat's own user"]
    RESULT["tool result"]
    KS --> DOCLET --> RESULT
    KS --> CQL --> RESULT
```

The knowledge base is read on demand, by `search_knowledge`, through the backend the company wired (this node's own applied rows on Doclet, a live query at the site on Confluence), scoped to the role's accessible containers.

---

## The knowledge.Searcher seam

`internal/knowledge` defines the one seam between the agent runtime and the knowledge backend:

```go
type Hit struct {
    Title     string
    URL       string   // shareable human link; "" when unbuildable
    Container string   // Confluence space key
    PageID    string
    Snippet   string   // the page's text around the query's words, about 200 bytes; may be ""
    Matched   []string // what of the title and the page the query matched, as they write it
    Ancestors []string // ancestor page titles, outermost first
}

type Query struct {
    Text             string            // plain language, never a CQL fragment
    Seat             *org.Role         // whose credential the search runs as
    Org              *org.Organization // supplies the read scope, per call
    Limit            int               // 0 takes DefaultLimit (8)
}

type Searcher interface {
    // Backend names the integration answering, for logs and for the
    // operator surface that reports which one a company wired.
    Backend() string

    // CanSearch is the cheap, no-I/O pre-gate.
    CanSearch(seat *org.Role, o *org.Organization) bool

    // Search returns up to Query.Limit ranked hits, and what part of the
    // corpus the search covered. It never reports an error: every failure
    // path is an answer with no hits.
    Search(ctx context.Context, q Query) Result
}
```

**A search that did not run says so.** Doclet is searched on a data node (this one with the `data` role, else another). A search no data node could run returns no hits and **covers no node**, never a plain empty list: "nothing matched" and "the knowledge base could not be searched" send a seat to different places. `search_knowledge` says the second in words.

Contract semantics every backend honors:

- **Scope lives behind the seam.** `Search` derives its container scope from the organization ([`knowledge.scope`](#accessible-containers)); callers pass a role and a plain-text query, never CQL fragments, space keys or project lists. The organization is a per-call parameter, so live edits to `knowledge.scope` need no refresh hook.
- **Unscoped-vs-nothing is enforced inside `Search`**: empty scope + a self-authenticating role searches unscoped (the backend's ACLs bound the hits); empty scope + a credential-less role returns no results.
- **`CanSearch` is a cheap, no-I/O pre-gate** ("could a search hit anything?"). It lets `search_knowledge` tell a seat that could hit nothing so without a round trip.
- **Best-effort, never silent**: `Search` never reports an error; a failure returns no hits, and a search that did not run covers no node, so `search_knowledge` says the knowledge base "could not be searched just now" instead of "no team documents match". The `Result` carries a `Coverage{nodes, complete, buckets_missing}`, so a caller can also tell "nothing matched" from "part of the corpus was not scanned", which `search_knowledge` says to the seat in words.

**Selection is by `knowledge.backend`, and single-homed.** Engine start constructs exactly one searcher: Doclet's over this node's own page index, the Confluence one, the one of the module's connection it names, or none. One home keeps every reader agreeing about what the company knows. With `backend: none` no searcher is wired and `search_knowledge` is not offered. A live config change re-points the running turn engine at the new searcher (or none).

An empty `backend` **derives**: a company that declares `integrations.confluence` gets `confluence`, one that declares nothing gets `doclet`.

The seam has two implementations because consumers (the `search_knowledge` builtin, the dashboard's knowledge queries) declare `knowledge.Searcher`, so a new backend is a new implementation, not a rewrite.

### Doclet backend: the engine's own pages

`internal/doclet` + `internal/search`. The knowledge base is a [state-log domain](../guides/replication.md): every change is one record on `CREWLET_PAGES_LOG`, a deterministic applier writes it into every data node's replicated database, and a lexical index is built behind those rows. The log's byte ceiling is `stream.pages_log_max_bytes`, reserved beside every other state log's inside one budget (see [how the byte ceilings are sized](../guides/replication.md#how-the-byte-ceilings-are-sized)). A search is BM25 over that index (term-frequency saturation and length normalisation), so a long runbook that mentions a word thirty times does not outrank the short page about it.

Properties that differ from the vendor path:

- **Every seat reads every page.** There is no per-seat credential, so `CanSearch` reduces to "is there an index at all" and the credential-less case below does not arise.
- **An index that is still building says so**, distinct from an empty company: "the knowledge base is not searchable from this node yet — ask a colleague rather than concluding nothing has been written down". The gate is this node's FIRST BUILD (one lap over every corpus), not "nothing is waiting to be indexed": a page saved a moment ago is ordinary staleness, and gating on a pending count made every empty search on a busy company answer "still building". After the first lap a search is a true answer over slightly older rows.
- **A CONTAINER IS A DOCUMENT**, and the engine writes one for every `space:`
  the org chart names (a unit's, a seat's own) plus the two reserved ones,
  on every config apply and every boot. It is idempotent: a container whose
  row already matches the org chart is not rewritten, so the log grows with
  edits, not restarts.

  Its name and purpose follow the configuration **activated last**. The row
  carries the instant its configuration was activated (`chart_epoch`, Unix
  milliseconds), and an earlier activation never overwrites a later one, so a
  node restarting on a replaced revision leaves the newer names alone, as
  Worklet's projects do (see [Worklet](../guides/worklet.md#projects-and-keys)).
  A later activation over unchanged settings is still written (a **re-stamp**),
  so no activation in between can overwrite the row. A node never runs a
  configuration no activation has named: it starts on the revision its store
  activated, or with no company.

  A page merely **names** its container, so a page can exist in a container
  with no document: reachable by address and search, missing from
  `GET /containers` and the dashboard's row of spaces. That is what an
  undeclared space looks like.
- **THE DASHBOARD BROWSES A SPACE AS AN OUTLINE**, one level at a time: a
  space's top (`pages{container, roots: true}`) and one page's children
  (`pages{parent}`), each read when its row opens, in windows of 500 with the
  listing's `total` and an `after` cursor. Each page says how many `children`
  the same listing would show under it, so an expander never opens onto a level
  of trashed pages. A later window resumes the listing's order (space, title,
  id), so the tenth window of a large space costs what the first does. A search
  there reads THIS NODE'S OWN COPY (the rows and the lexical index), as current
  as this node's place on the pages log, and the screen says so.
  See [the dashboard's Doclet](../reference/dashboard-design.md#doclet-the-spaces-a-landing-and-search-with-real-modes).
- **THE NEWEST TOOL SKILLS ARE READ IN THEIR OWN ORDER.** `pages{skills:
  true, order: "newest"}` lists the tool skills by last change, newest first,
  from an index of the skill rows' own (replicated migration 0067), paged by a
  cursor in that order; Agent skills' **Newest** and Home's Agent skills widget
  read it. Whether a page is a skill is derived from its body on every node,
  not stored, so `newest` is
  refused anywhere but beside `skills=true`.
- **A PAGE KNOWS WHO READ IT AND WHO LINKS TO IT.** Every read a seat makes
  is a recorded `knowledge_read`, kept per company day in the replicated
  `usage` domain, so `page_reads` names each seat, how the page reached it and
  in which turn, identically on every node, a departed node's reads included.
  Backlinks are the answering data node's, one whose copies of both Doclet and
  Worklet serve, since links are read from both: the lexical indexer extracts
  every page id a body links to (`doclet.Links`: `/doclet/pages/<id>` or the
  dashboard's `#/doclet/pages/<id>`, outside code) into `page_links`, and a
  task links a page as a page relation or by an address in its description. A link is BY ID, never by title (a rename moves
  a title); `write_page` and `save_page` tell a seat so on their `body`
  parameter, with an example a test holds against `doclet.Links`:
  `[its title](#/doclet/pages/<page id>)`. A `[[CONTAINER/Title]]` wiki link is
  not read by the engine: it is drawn as the brackets it is and counts for
  nothing in "Linked from". A build that changes what the index derives
  re-derives every older row once, on its own (`search.IndexDerivation`).
- **THE DASHBOARD EDITS AS THE PERSON.** A save, a new page and a comment go
  through `/operator/act` as the principal the person signed in as: a person
  writes as the seat they hold, as does a token or service account the
  identity directory binds to one, and a credential bound to no seat writes
  under its own login. History names who wrote it, never "the dashboard". A
  save states the revision it edited; one against a stale revision is refused
  rather than overwriting somebody else's prose.
- **THE AUTHOR IS ONE NAME, AND EVERYTHING ABOUT THE WRITER READS IT.** A
  person writes as the seat they hold, so a page's author, last saver, a
  revision's author, a comment's and a change's are that seat's handle; a
  credential bound to no seat writes under its whole login (author kind
  `operator`); the credential a write came through rides beside either as
  `operator_id`. No second field names a person behind a credential. A watch
  follows the page under the seat the writer acts as, because a wake reaches a
  seat and nothing else: a credential bound to no seat subscribes nobody, so
  its create is watched by whoever it named and its `watch` moves no set and
  writes no record. A page somebody creates subscribes them; their own write
  wakes neither their subscription nor the lead's copy for a space they lead;
  and a page that names no space lands in the space of the seat that wrote it
  (`engine.LiveSeatSpace`), while a credential bound to no seat, whose login
  no seat matches, is told the page needs a container. This is Worklet's rule,
  applied to Doclet.
- **A BODY HAS A HISTORY**, and revision N is the body at version N. The
  dashboard reads any one back and shows what a save changed against the
  version before it, by line.
- **A body is MARKDOWN**, the only format (see `internal/doclet`). The
  dashboard renders it (headings, lists, tables, code, links), shows raw HTML
  as text and restricts a link's scheme to `http(s):`, `mailto:` and the app's
  own routes: an agent writes pages from content it read elsewhere, so a href
  is untrusted input.
- **A title is an ADDRESS.** It is unique within its container, claimed
  first-writer-wins on the fleet, and a page is fetched by `CONTAINER/Title`
  as readily as by id. The address is the title NORMALISED (lowercased, runs of
  whitespace collapsed), so `ENG/deploy runbook` reaches "Deploy  Runbook" and
  titles differing only in spacing or case cannot coexist.
- **The address and the displayed title are two things, and a rename can move
  either.** The page stores the address it is claimed at and the title as its
  author capitalised it; a link is resolved by the first and rendered by the
  second. Renaming "Deploy Runbook" to "Deploy Guide" moves the address (the
  old one is freed and can be taken again); renaming it to "DEPLOY RUNBOOK"
  leaves the address and changes only what readers see. **Both are real
  changes**: each writes a revision and tells watchers. Only a rename to the
  title already displayed does nothing, and it reports success.
- **A container is a TREE, and a parent has to keep it one.** A page's
  `parent` must exist, be in the **same container**, not be in the trash, and
  be neither the page itself nor beneath it. Anything else is refused at write,
  naming `parent_id` and what to do instead, because the tree is read from the
  top down and a page under a missing page, or two pages under each other, is
  never reached. An empty parent is the container's top.
  Two sound moves can still race (A under B on one node, B under A on another),
  as can a move and its parent's purge. Every data node then files the page
  where it can, identically: a move whose parent it can no longer hold leaves
  the page where it was, a create lands at the top, and a
  `pages_parent_salvaged` warning names the page. **Purging a page re-files
  its children** under its own parent (or the top).
- **A FOLDER IS A PAGE WITH NOTHING WRITTEN IN IT.** There is no folder type:
  a page with an empty body is a folder, one that only groups the pages filed
  under it. The mark is derived from the body on every read, never stored:
  write a paragraph into a folder and it is a page with children; empty a page
  and it is a folder. `write_page` files one with an empty body.
- **"Last saved" is a change to what the page says.** A listing names the last
  create, save or rename (`saved_by`, `saved_at`), each of which writes a
  revision; a label, a watch or a move updates the page and leaves its last
  save where it was.
- **A save's note is the one its writer gave.** The one line `save_page`
  takes as `message` is what the page's activity and each watcher's wake show
  under the saver's name; a save without one shows none. It never falls back
  to a line of the page (the opening heading is the same before and after an
  edit below it). What changed is the revision's to say, and History shows it
  by line.

The tool-skills container is excluded from every result: a tool skill is machinery the engine injects into a phase, and a seat told to read one as knowledge would follow it as an instruction. The exclusion costs a result that page, never a place: the search walks its ranking past every page it does not return, so a full answer still comes back.

#### Who may write where

Reading and authoring pages (`get_page`, `list_pages`, `search_knowledge`, `write_page`, `save_page`, `comment_on_page`) is the **`doclet` app**, which every agent seat holds and a person holds when an administrator ticks it (`admin` includes it). Five rules sit beside it.

**A page lives in a space the company declares.** Creating a page under a container key the company does not declare is refused, for a person and an agent alike, with a sentence naming the key and how a space is declared (as for a task in an undeclared project). The declared spaces are every unit's and seat's `space:`, `knowledge.root_space` and the tool-skills container (`knowledge.skills_container`), read off the configuration current at each create; a company that declares none can create no page. Creating is the only way into a container (a save cannot move a page and a rename keeps its container), so Doclet's own store asks the rule of `write_page`, the human write surface's `POST /doclet/pages` and the operator's assistant alike, and never re-judges a page's existing container. A container the chart's apply creates for a declared space needs no create of its own.

**Two containers are reserved from agents, for different reasons, so they hold back different writes.** Doclet's own **store** enforces both, answering `ErrReserved`:

| Container | What it holds | What an agent may not do there |
|---|---|---|
| The tool-skills container (`knowledge.skills_container`) | Pages the engine injects into a phase of every seat's turn as instructions. Excluded from knowledge search and routing | **Anything**: create, save or rename a page, or add, edit or remove a remark. A page a seat wrote there would never be read, or be read by every seat as an order |
| The org root (`knowledge.root_space`) | What is true of the whole company. Searched and routed like any other container | **Add a page.** A new page at the top of the company is a person's decision; a seat publishes into its own team's space. Keeping a root page current, renaming it and remarking on it is ordinary upkeep, not refused |

The rule is in the store because it was once one check on `write_page`, and a seat barred from creating in the skills container could still save over, rename and comment on one. It is about the **actor**, not capability: an agent cannot see that a page is machinery or a container is the company's canon, while a person publishing into either on purpose (through their own assistant over [`/operator/mcp`](#on-doclet-your-own-assistant)) is what they are for. Container keys are read off the configuration current at each write, so an apply that moves `skills_container` or `root_space` moves the rule.

**A tool skill is configuration, and a person writing one needs `admin`.** The store exempts every person, since it holds no permissions, so the tool layer asks once the container is known. Creating or saving a page in the skills container (`write_page`, `save_page`), and renaming, trashing, restoring or purging one over the [write surface](../reference/api-endpoints.md#the-human-write-surface), is decided as `pages.skill.write` on top of the verb's own rule: `admin`, the permission that edits the company document, because a skill page is injected into every seat's turn. The `doclet` app alone does not put words in every agent's mouth. A remark on a skill page is not the skill and stays an ordinary comment. The org root needs only the app: publishing the onboarding tree there is what a `doclet` holder does.

**A remark is its author's.** Only the author edits a comment (nobody puts words in another's mouth on a record that outlives the body). Removing one is the author's or an administrator's (`admin`); a lead is not automatically a moderator. Both need the `doclet` app beside the authorship.

**A page's creator tidies it.** Renaming a page, publishing a draft or taking it back to a draft, trashing it and restoring it are its **creator's** (whoever wrote it first, which a save never changes), its container's lead's and an administrator's, each with the `doclet` app. A **purge**, which nothing undoes, stays an administrator's alone, asks for a recent proof, and is never an agent's.

**A page container is led through a unit's `space:`.** The container lead's rules (renaming, publishing, trashing and restoring a page) ask who leads the unit whose `space:` names the container (or the seat whose own container it is). That is separate from the project question: a unit declares its tracker project and page container in two fields, and asking one with the other's key would refuse the lead of every company that spells them differently. See [the authority table](identity-and-access.md#the-authority-table-one-function-decides).

### The trash is emptied after thirty days

A trashed page is out of every reader's way and restorable by anybody who could trash it, for **thirty days**. After that the `trash-reaper` [fleet duty](seat-ownership.md#singleton-duties) purges it through the same purge record an administrator's purge writes: the page, revisions, comments and history go (a page beneath it is filed under its parent), and a deletion marker keeps who purged it (`trash-reaper`, recorded as an operator) and why (the cutoff). The marker stops a redelivered record resurrecting the page.

- **The term runs from the latest trash.** A page restored and trashed again restarts its thirty days, and a page restored while a pass runs is never purged: each purge is decided in the snapshot its record is decided in, so a restore that lands first refuses it.
- **Hourly, oldest first, in bounded passes.** A pass purges at most 1,000 pages, oldest first, and runs the next pass at once when it stops at that bound, so a backlog drains without one burst competing with seat writes. A failed purge is retried ten minutes later under the same operation id, so a purge that landed is never published twice.
- **Nobody is woken.** Watchers were told when the page went into the trash; the purge carries no notification.
- **What a pass did** is recorded in the coordination store (the `objects` bucket's trash reap record) by whichever node held the duty, and logged as `trash_reap_pass` at `info` when it purged, skipped or failed anything. A failed purge logs `trash_reap_purge_failed` with the page and the error.

The trash on Confluence is Confluence's own: this duty empties Doclet's trash only.

### Confluence backend — the Confluence searcher

`internal/confluence` (`confluence.Searcher`). The query text is wrapped into a CQL `text ~ "..."` clause (`confluence.BuildCQL`), optionally narrowed by `space IN (...)` from the [read scope](#accessible-containers), and run against the Confluence REST API (`/rest/api/content/search`), so Confluence does the matching and ranking. Authentication is **as the agent's own Atlassian user**, using the seat's Confluence credential from its `mcp_env` (the `atlassian` or `confluence` server entry, read by `atlassian.CredentialOf`, which accepts `CONFLUENCE_API_TOKEN`, `CONFLUENCE_PERSONAL_TOKEN`, `CONFLUENCE_TOKEN` or `ATLASSIAN_API_TOKEN`, and a `JIRA_API_TOKEN` on the shared `atlassian` entry). Confluence enforces page permissions natively: a restricted page the agent's user cannot see does not come back, with no engine-side handling. Seats without their own credential fall back to the **org token** (`integrations.confluence.token`) and see whatever that account sees, subject to the empty-scope rule below.

---

### A module's wiki

`internal/module/connection` (`connection.Wiki`), for an app that an installed [module](../getting-started/configuration.md#knowledge) connects. The module's program searches the app with the words of the query and answers what it found; the engine keeps no copy. It is told as whom to search: the agent, whose own credential then signs every request, or the company, whose search is held to the [read scope](#accessible-containers). What it finds outside the scope, or in the skills' space, is left out. Where the app refuses the account, the agent is told whose account that was and what the program says of it.

---

## Accessible containers

The search scope is set by **one** thing: the org-wide `knowledge.scope` list, normalised once by `internal/knowledge`:

```text
knowledge.scope: ["HANDBOOK"]   # scoped to these containers
knowledge.scope: []             # empty ⇒ unscoped / ACL-bound for
                                            # self-authenticating agents
```

It is **role- and unit-independent**: every agent has the same read scope.

> **Read scope ≠ team identity.** A unit's own container, `space` (runtime `org.Unit.Space`), is *integration identity*: it decides webhook routing (page activity → the unit lead) and is the team's write / skill-promotion home. It does **not** narrow reads: an Engineering agent searches everything its own account can read, not just `ENG`. (See [Confluence § integration identity](../integrations/confluence.md).)

**The list is optional, and empty is the useful default.** With an empty list, behaviour depends on how the search authenticates:

- A role with **its own backend credentials** searches **unscoped**: the container clause is dropped and the backend's ACLs bound the results.
- A **credential-less** role (engine/admin-token fallback) searches **nothing**: an unscoped query would read the shared account's entire view, so empty means "no search", not "everything".

Set `knowledge.scope` only to *narrow* reads to a curated floor (e.g. a company handbook); a fully per-agent-credentialled org leaves it unset. The backend's permissions remain the hard boundary regardless.

> **Single-homed, and validation enforces it.** A company that sets `knowledge.backend: doclet` *and* declares `integrations.confluence` is refused, because "what do we already know about this" would depend on which searcher was asked. Also refused: a read scope with no backend behind it (`knowledge.scope` under `backend: none` narrows nothing).

---

## Where content comes from

Shared knowledge **is** the backend; there is no separate engine-managed store to populate. The writers feeding the read:

| Writer | Read by | Reach |
|---|---|---|
| Humans + agents via the backend's MCP tools (`confluence_create_page` / `confluence_update_page` / `confluence_add_comment`) | `knowledge.Searcher` (live query) | Whoever the page's backend permissions allow |
| `crewlet confluence import` ([below](#publishing-knowledge-docs)) | `knowledge.Searcher` (live query) | Same |

**The company's chat is not in this corpus, by design.** Chat has its own index and tool (`search_messages`); a knowledge query never reaches it. A work item's comment thread is not indexed either: a thread is a conversation *about* something, and one busy conversation would outrank every page written on purpose for any word said in passing. See [Chatlet § Search](chatlet.md#search) and [ADR-0071](../../adr/0071-chat-is-a-keyword-corpus-and-takes-no-vectors.md).

Static org configuration (mission, vision, policies, role profile, team roster, unit context, integration hints) is another source but not "knowledge" in the read-path sense: it renders straight into the executor's system prompt via the section builders in `internal/agent/prompts`, with no seed step or reconcile pass, because the prompt **is** the configuration. Documents that change often (procedures, ADRs, runbooks) belong in the knowledge base.

---

## Publishing knowledge docs

Most shared knowledge is authored directly: a seat calls `write_page` (Doclet) or the vendor's MCP tools (Confluence). For docs kept in **version control** (onboarding pages, runbooks, playbooks) there are two paths, one per backend.

### On Doclet: your own assistant

There is no import CLI. Point any MCP client
at [`/operator/mcp`](../reference/api-endpoints.md#operatormcp--your-own-assistant)
with your API token and tell it what to publish:

> Publish everything under `examples/nimbus-docs/` — one container per
> directory, the page title from each file's first `# H1`.

It calls `write_page` per file, and each page names its author as every write through that surface does, with the credential beside it: the seat you hold (every person holds one) through a token you minted for yourself (`crewlet iam token -login`), or the deployment token's own login (`token:<id>`) through a Tier A token bound to no seat. It handles what a flag-driven CLI handles badly: the parent chain, a title that already exists (`save_page` with the version it read), and a file that turns out to be a [tool skill](tool-skills.md) rather than prose.

The [reserved containers](#who-may-write-where) are **not** refused to it, unlike a seat: publishing the tool skills and the company's root pages on purpose is what a person does there. The root takes the token's ordinary `doclet`; the tool skills take **`admin`**, because each is injected into every seat's turn. It is also how [tool skills](tool-skills.md) are seeded on Doclet: a file with a `trigger:` in its frontmatter belongs in the skills container, where it is injected into a phase as an instruction, and every other file belongs anywhere else. Which containers those are is read from the running company at each write, so a revision that moves `knowledge.skills_container` or `knowledge.root_space` moves the rule with no restart.
### On Confluence: the import CLI

```
crewlet confluence import <company.yaml> <directory>
```

The first argument is the **Tier B company YAML** (the importer reads credentials from its `integrations.confluence` block); the second is the directory to publish, walked recursively, dot-directories skipped. Each `.md` file is routed by frontmatter: a `trigger:` makes it a [Tool Skill](tool-skills.md) (published to the Tool Skills container); **every other file is a knowledge doc.**

Knowledge docs follow a **directory-based convention**; files are pure prose, no frontmatter required:

- **Container = the file's immediate parent directory name.** `<root>/ENG/onboarding.md` publishes to container `ENG`: a Doclet container, or a Confluence space of that key.
- **Title = the file's first `# H1` heading.** That line is stripped from the body, since the backend shows the title separately.

`examples/nimbus-docs/` holds the Nimbus company's pages. The bundled example runs **Doclet**, so it is no argument to this CLI; its pages publish through the assistant path above. A company moving to Confluence adds the `confluence:` block per [Confluence](../integrations/confluence.md); its company YAML is then the argument.

```
examples/nimbus-docs/
├── HOME/
│   └── Onboarding.md          → the ROOT container: what is true of the
│                                whole company
├── ENG/
│   └── Onboarding.md          → space ENG,  title "Onboarding"
├── LEAD/
│   ├── Onboarding.md          → space LEAD, title "Onboarding"
│   ├── Repo Ownership.md      → space LEAD, title "Repo Ownership"
│   └── Manager 1-1.md         → space LEAD, title "Manager 1:1"
└── PROD/
    └── Onboarding.md          → space PROD, title "Onboarding"
```

`HOME` is `knowledge.root_space`'s default. It holds what is true of the whole company, so it is not repeated (and left to go stale) in every team's `Onboarding`.

```markdown
# Onboarding

## Who is here
...
```

Optional frontmatter is for **overrides only**:

| Field | Required | Description |
|---|---|---|
| `title` | no | Overrides the H1 as page title. |
| `space` | no | Overrides the container for a doc the tree cannot place. |
| `parent` | no | Title of a page in the same space to nest under. Parents publish first, so one published by the **same run** resolves; a `parent:` cycle stops the walk naming the files. A parent nobody publishes is a note and a page at the space root. An *existing* page is **never re-parented**: people move pages deliberately. |
| `labels` | no | The author's page labels, lower-cased and de-duplicated (as Confluence stores them). Attached on every run, not only create; a label that will not attach is a note, not a page failure. |

A doc with neither a frontmatter `title:` nor an `# H1` **stops the walk** naming the fix; so do two files that would publish as the same page. Skipping them would report success with a doc unpublished.

Key properties:

- **Clean prose.** The markdown body renders straight to the backend's page format (Confluence storage XHTML), with no YAML metadata box (skill pages carry a binding-metadata code block the engine parses back).
- **Idempotent, and always a write.** An existing page is updated in place, so an edited file always reaches the backend. `-dry-run` previews without page writes. The match key is `(space, title)`. The importer never creates its container: a missing space fails before any page is written, naming the space to create.
- **Searched live, not registered.** Docs are read on demand through the query-time search (`search_knowledge`), not loaded into an in-memory registry, so nothing needs resyncing (`crewlet confluence resync` is skills-only).

---

## Wiring it up

There is no orchestrator object. Engine start builds **the `knowledge.Searcher`** from the backend `knowledge.backend` names (see [the seam](#the-knowledgesearcher-seam)). Confluence's needs the site connection and nothing local; Doclet's needs this node's own store and lexical index. Neither calls a model: `search_knowledge` searches by the executor's own words. With `backend: none`, or a `confluence` company missing its integration, no searcher is wired and `search_knowledge` is not offered.

---

## How a seat searches

With `search_knowledge`, on a query it writes once it knows what the task needs: a turn's prompt carries no knowledge-base pages. The searcher runs it live (scoped to the role's accessible containers), and the executor sees title + snippet bullets, inside one [fence](agent-runtime.md#text-somebody-else-wrote) of the turn's token, under the label the backend stamped on each hit (`knowledge.Hit.Provenance`: a Doclet page is a colleague's with nobody named, a Confluence page `external` with nobody named). The search runs as the agent's own backend user, so restricted pages it cannot see never appear; no draft or restriction filter is applied engine-side.

Full page bodies open via the backend's page-read MCP tool, further searches via its search tool (`confluence_get_page` / `confluence_search`).

## What agents read

Each time a seat reads from the knowledge base the engine records one `knowledge_read` event per act, so a company can tell which pages staff actually read (retire the unread; weigh the mistakes in pages every turn is given).

A read names the pages it reached (`pages[{id, container, title, rank}]`), the backend their ids address, the seat, turn and phase, and **how** they arrived (`via`):

| `via` | What happened | Phase |
|---|---|---|
| `get_page` | The seat read one page in full with `get_page` (Doclet). | the phase that called it |
| `search` | The seat ran `search_knowledge`; `pages` are the ranked hits shown, `query` what it searched for. | the phase that called it |
| `skill_loaded` | The seat loaded a [tool skill](tool-skills.md)'s body with `load_tool_skill`; the page is the skill's source. | the phase that loaded it |
| `skill_injected` | A phase was offered tool skills: its prompt carried the catalogue, or its harness was handed them as its own; `pages` are the pages behind each skill offered. One read per rendered catalogue (the reviewer's) and per launch of the executor's run. | the phase offered them |

Rules:

- **One event per act, listing its pages.** A six-page search is one read with six pages, since rank is a fact about that search.
- **Nothing is recorded for nothing.** A search with no hits, a page not found and a catalogue listing no skill publish no event; an empty row would count toward every "read today" total.
- **Only a seat reads.** The operator surface serves `get_page` and `search_knowledge` to people too, but those calls are audited by its own `operator_acted` record, never a `knowledge_read`.

A search's `query` is clipped to 200 bytes on a character boundary (trailing `…` when cut); it is a label, not an input anything re-runs. The event is stored under its category beside `skill_used`; see [Event System](event-system.md) for the catalogue entry.

---

## Configuration

The block is `knowledge.backend`, `knowledge.scope`, `knowledge.skills_container` and `knowledge.root_space`, field by field in [Configuration](../getting-started/configuration.md#knowledge). On Doclet an administrator changes the last three in place on Settings under Company › Integrations (**Company pages**, **Tool skills**, **Search reaches**), each shown as applied beside its default (the derived one included) and checked by the engine before storing.

`integrations.confluence` is required by `backend: confluence`, and refused beside `backend: doclet` (pages would live in two places with nothing keeping them in step). The query-time search authenticates with each role's per-agent token (`mcp_env.atlassian`), falling back to the org-level `confluence.token`; a `confluence` company missing both has no searcher, so `search_knowledge` answers that the knowledge base is not searchable from the seat. Doclet needs none of it: it searches as the engine, over this node's applied rows.

See [Configuration](../getting-started/configuration.md) for the YAML shape and [Confluence integration](../integrations/confluence.md) for setup.
