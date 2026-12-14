# Agent Learning

The agent-learning subsystem keeps what a seat's finished turns leave behind, so the same seat improves without retraining the model: the notes it chose to keep, and an account of every turn it can search.

This page describes the shipped architecture: what runs in-engine, where each piece slots into the [Turn Engine](turn-engine.md) and [Knowledge System](knowledge-system.md), and the non-goals.

> **Provider-agnostic by design.** Learning lives in the org/data layer, not in a model checkpoint. Any `llm.Provider` can back any role. Model fine-tuning is never required and is not part of the in-engine learning loop.

> **A seat learns by its own hand.** No model runs after a turn to decide what the seat learned: a seat keeps a note when it calls `reflect_and_persist`, and the engine records each turn as an episode, which asks no model. A pass that wrote memory for a seat on a cheaper model wrote conclusions the seat never drew, at a cost nobody saw on the turn.

---

## Why tools alone are not enough

Adding memory tools does not make an agent "learn." Four layers must line up:

| Layer | What it does | Where Crewlet carries it |
|---|---|---|
| **1. Model training** | Weights that know the memory protocol | **Not required.** Layers 2-4 do the work; any stock Claude/GPT works. |
| **2. Per-phase contract** | Short system-prompt rules saying *when* to persist and recall | The executor and review prompt builders in `internal/agent/prompts`: guidance blocks injected only when the matching tool is registered. See [Prompt scaffolding](#prompt-scaffolding). |
| **3. Tool descriptions** | One-line *when to use* text on each tool; guardrails go in descriptions, not prompts | Builtins (`query_episodes`, `reflect_and_persist`, `refresh_memory`, `mark_onboarded`). |
| **4. Deterministic harness** | Code that records each turn whether or not the LLM "remembers" to | The reflect dispatcher and its episode writer. |

Crewlet puts the weight on layers **2-4**.

---

## Subsystems

Small components with one responsibility each.

**Two ways in.** What a turn leaves arrives on one event through one dispatcher; the retention pass runs on a clock.

```mermaid
flowchart TD
    TC["reflection_due wake<br/>(on the seat's own subject)"] --> RE
    RE["learning.Reflector<br/>(one dispatcher per process,<br/>fed by every seat it holds)"]
    RE --> EPW["Episodist"]
    EPW --> EP["episodes<br/>(one row per turn)"]

    CLK["retention loop<br/>(every node, over the seats it holds)"]
    CLK -->|hourly| ELW["episode lifecycle<br/>(three deletes)"]
    ELW --> EP

    AT["a running turn<br/>(turn-start prefetch + tools)"]
    AT -->|"reflect_and_persist, refresh_memory"| AD["agent_diary<br/>(private)"]
    AT -->|"query_episodes"| EP
```

### Diary and `reflect_and_persist` (in-flight personal memory)

The agent's private observation log. Two kinds:

| Kind | TTL | Use |
|---|---|---|
| `diary_long` | None | Durable preferences and facts (`Stakeholder X prefers digests`). **Capped per seat at 500 entries**, because recall scans and cosines every one at every turn start. Past the cap the sweep evicts by *use*, not age: least-retrieved first, then least-recently-retrieved, then oldest, so what goes is what has never been recalled. A **use** is an entry a similarity search *surfaced to the seat*, not one recency alone listed (that would move the newest notes' counters every turn, whatever they are about). Both similarity reads, the `## Personal memory` block's shown hits and `refresh_memory`'s hinted search, run through that one search, so both count. The write is detached from the turn's context so a recall is still recorded when the turn is finishing. |
| `diary_short` | 1 to 180 days, 30 when its writer proposes none (`learning.CoerceTTLDays`; the tool refuses `ttl_days` on any other kind) | Situational state (`Sprint freeze runs through 2026-05-10`, `Opened PR-123 from my box, awaiting review`). Excluded by the read's own SQL predicate once the TTL passes (an expired row never takes a slot in the recency window), and physically deleted by the [retention sweep](../guides/fleet.md), on the same fleet-wide singleton tick as the other short-horizon tables. The TTL is on [fleet time](../guides/deployment.md#every-machines-clock): stamped at the earliest the fleet's time can be and passed once its latest reaches it, so no node shows a note past it. |

The seat writes a note with the `reflect_and_persist` builtin, through `learning.Diary.Write`, which embeds the content in the same `INSERT` as the row, whole and tagged with its model, so the row is reachable by vector similarity and the [memory changelog](seat-ownership.md#a-seats-memory-follows-it) carries the vector.

**Embedding.** The embed has a two-second budget (`learning.DiaryEmbedBudget`). A note whose vector cannot be had in time, or at all, or comes back with no direction (all zeros or not finite; stored, it would read as one the note has), is stored without one, never refused; an episode's is too.

**The holder fills what is missing.** Once a minute the node holding a seat embeds, in batches, its live notes with no vector of the current model and width: those whose embed failed, and every note of a model or width the company has left. A minute's fill is one pass over every seat the node holds, held to what the provider answers:
- A rate limit, timeout, refused key or model the endpoint does not serve ends the minute for every seat.
- A refused batch is split in halves until the refused note is alone; that note is held back an hour, then offered again alone.
- A note answered with a vector with no direction costs only itself: held back an hour (`memory_fill_vector_unusable` names it with its size), costing no request, then offered again with its neighbours.
- A refusal that is the minute's first answer is judged by one plain word sent alone. Refused too: the refusal is the configuration's (a `dimensions` the model does not take, say); `memory_fill_configuration_refused` is logged and nothing is sent for an hour, or until an apply changes `providers.embeddings`' model, width, limits or endpoint; the first refusal after the hour is judged again. Accepted: it was the notes', isolated as above. (Judging by the word rather than the notes: a rule that read two notes refused alone as the configuration's stopped a node's fill for an hour over two poison notes.)
- What the fill holds back, notes and pause alike, concerns the provider *as configured* (the knowledge corpus's rule, on the same four). An apply that changes anything else, or re-activates an unchanged revision to rotate the key, keeps it; one that changes any of the four retries every held note at once.
- A minute is bounded by what it sends, refused requests included: sixteen requests a node and a million bytes of text across the whole company, shared equally among the nodes that run seats (a provider limits an account, not a node). That is the million tokens a minute of OpenAI's lowest paid tier for these models, about 500 notes at the 2,000-byte note bound. A minute that runs out starts the next at the seat it ran out at.
- Setting a vector stamps the note with a fresh change sequence, so the changelog carries it like a new note and a peer holding the vectorless copy takes the filled vector over it.

**Reading.** The `## Personal memory` prefetch uses **hybrid candidate selection**: `learning.Diary.Recall` (vector top-K to the trigger) unioned with the seat's newest notes (recency top-K), deduped by row id and ranked in code, similarity hits first. No model picks the notes. Vector search catches **topical / semantic matches**; recency catches **broadly-applicable operational rules** that may not match topically (e.g. "use semantic commit messages on every PR"). `refresh_memory` reads either half on demand.

**A preference names its person.** A `preference` note is about how one person likes to work, so it carries that person (`person_handle`, `person_external_id`, `person_platform`, `person_name`; node migration `0080`): `reflect_and_persist` takes it as `person`, one of the turn's senders, and refuses one that names nobody. No other kind of note names anybody. A preference note is shown only on a turn its person is a sender of, matched by seat handle or by platform and platform id, in the store's query and again in Go, so a row carried in from a peer under an older build, naming nobody, is never shown.

**Write-boundary hygiene.** `learning.Diary.Write` has **no duplicate guard of its own**: its one writer is the seat, deciding to keep something, and a byte-exact guard would catch none of the paraphrases. Content is stored verbatim, never length-truncated. A note past `learning.MaxContentChars` (2 000) is **refused, never trimmed**, with the limit named so the model can tighten and retry. Nothing is sliced for the embeddings provider: a note longer than the model's input is split between words and its pieces' vectors pooled. Prompt-injection scanning at this boundary is a separate concern, not bundled here.

The diary is read by:
- The `## Personal memory` prefetch block (see [Personal memory prefetch + refresh](#personal-memory-prefetch--refresh)).
- The mid-turn `refresh_memory` builtin: the seat's newest notes, or with a `context_hint` its notes most like the hint.

### Episodes and `query_episodes` (search own past)

Agents can search their own prior turns.

- **Source:** the `episodes` table in the node's own store, replicated onto the memory changelog under the seat's **id** and keyed in the row by the seat's handle, so it follows the seat across nodes. One row per completed turn (`agent_handle`, `task_summary`, `ask` and the `ask_provenance` label it was asked under, `plan_summary`, `tool_sequence`, `review_outcome`, `started_at`, `ended_at`, `duration_ms`, `embedding` and the `embedding_model` it came from), filed against the work item the turn was charged to as its backend-qualified ref (`native:<id>`, `jira:<id>`; see [Which work a turn is on](turn-engine.md#which-work-a-turn-is-on)); a turn on nothing is filed against none. The column is `work_item` (renamed from `task_id` by node migration `0033`).
- **Vector:** each turn is embedded as ONE text, whole (a text past the model's input is split between words and its pieces' vectors pooled): the label of the waking event (`task_summary`, the line a feed shows: "Message from Ana: Slack message"), what it was **asked** (each interaction's body; for a wake with no interactions, such as a colleague's question, a schedule's task or the resumed half of a coding turn, the `ask` field `turn_completed` carries, parked with the conversation across a suspension), and what it **did** (`plan_summary`: the last review's account of what had landed, or the final answer). The label alone is the same line for every message on a surface. A scheduled turn's label names its **schedule** (`swe was assigned scheduled work weekly-report`), never the fire's run id, which differs every fire and would make two fires of one schedule unalike to similarity search.
- **Fill:** the ask is **stored on the row** (`ask`, node migration `0042`), whole, so the vector is a function of the row alone and the holder **fills** it like a diary note's (for a row written while the embedder was unreachable, and for every raw row after a model or width change), under the same once-a-minute pass and budget (above). A row whose text is longer than a minute's pass sends (an ask is bounded only by the event that carried it) is sent a request at a time: the pieces each request embeds are kept on the node, `memory_fill_input_continued` names the row and how many pieces are in, and the next minute sends the rest. The vector is still the pool of the whole text. A piece the provider refuses, or answers with no direction, holds the row back an hour with the earlier pieces kept, so the retry resumes at that piece and the rows and seats behind are filled meanwhile. A failure not about the row (rate limit, timeout, server error) ends that minute and the next sends that request again. Until filled, a row is found by recency and conversation only. A turn told nothing stores no ask and is filled from its label and what it did.
- **Cost of storing the ask:** bounded by the [lifecycle](#episode-lifecycle)'s count: at most 500 asks a seat on each node holding a copy (half a megabyte at a kilobyte each); on the memory changelog (one message per row, no deletes) every ask ever asked, about 18 MB a year at fifty turns a day, beside a vector already 6 KiB a row at 1 536 dimensions.
- **Builtin:** `query_episodes(id?, query?, conversation?, outcome_filter?, limit?)`, available to the executor and scoped to the calling seat by its handle: the one turn named by `id`, whole, when it is given; similarity to each past turn's text when `query` is, the seat's own turns in one conversation when `conversation` is, recency otherwise. Each turn is answered with **what woke it** (the waking event's label, marked `woken by:`, because unmarked a model read "Message from Ana: Slack message" as the question it had been asked), **what it was asked** (`asked:`, the stored ask; none shown if the turn was told nothing), how it ended, and **what it did** (`what it did:`, `plan_summary`). Its description states the retention the seat is held to, from the applied [lifecycle](#episode-lifecycle) knobs (the newest 500 turns; a tool-free turn 90 days, a mid-state one 14), so the seat knows what it can no longer find and that what it means to keep longer goes in `reflect_and_persist`.
  - **What it was asked is fenced as whoever wrote it**, under the turn's own token and the label the row keeps ([ADR-0040](https://github.com/crewlet/crewlet/blob/main/adr/0040-content-a-model-reads-carries-its-provenance.md)): a stranger's month-old message is not the seat's own memory because it was recalled, so it reads as that stranger's words and nothing it spells (the turn's closer, a forged opener) gets out. An ask that was the company's own (a schedule's task) is neutralised in place, as is everything else on the line: the label, the account and the scope asked for. The tool, the turn-start block and the summary's input render a past turn through one function (`learning.RenderPastTurn`).
  - The ask and the account are each on one line, whole up to 600 bytes (`learning.EpisodeAccountBytes`) and past that keeping its opening and its end, with a note where its middle was saying how much was left out; the turn then carries its `id`, and `query_episodes` with that `id` reads the turn whole.
  - A `query` answer is headed as **most similar** first, and says how many of the seat's turns its search could **not reach** (rows with no vector of the current model yet, which the holder is filling), naming `conversation` and recency as the way to read them. An empty answer means "this is new work" only when there were no unreachable rows.
  - A `query` that cannot run says what stopped it, because each cause sends the seat somewhere different: a company with no embeddings (stop asking by meaning); an embedder that refuses its **configuration** (rejected key, missing model or endpoint, a vector width the store was not sized for: `embeddings.ErrConfiguration`), which no query gets past until an operator fixes `providers.embeddings`; an embedder that refuses **this query** (`embeddings.ErrRefused`), which only a different query may get past; an embedder that could not answer **now** (429, 5xx, network failure, timeout), which may answer if called again; anything else, such as an unreadable episode store, said as what it was with no promise; and a registry with no search wired. Each names `conversation` and recency as the paths that still work.
- **An episode is a turn's account; its transcript is its session.** What a past turn read, called and wrote is the seat's executor session in the object store, which the executor reads with `list_sessions` and `read_session` ([A seat reads its own](code-sandbox.md#a-seat-reads-its-own)).
- **Frozen-at-turn-start:** the `## Similar prior work` prefetch resolves once per turn and bakes its bullets into the system prompt. A `self_iterate` round reuses the same prefix so the provider's prompt cache keeps working.

### Reflector (the orchestrator)

The deterministic harness. Owns when reflection runs; its one worker, the **Episodist**, writes the turn's episode, embedding it on the way (no completion).

- **Hooks:** reflection runs **on the node holding the seat**. When a turn closes, the node that ran it publishes `turn_completed` (the record) and a `reflection_due` wake carrying that turn onto the **seat's own reflection subject** (`crewlet.agent.<seat-id>.reflect`, group `agent-<seat-id>-reflect`). The node that acquires a seat attaches that subject **after hydrating the seat's memory** and lets it go on release, **before** the release's last memory flush, as it does the seat's sandbox control subject; a wake published while the seat is moving waits for the next holder. The subject is per seat because reflection writes the seat's memory into the store of the node that runs it, and only the holder [carries that memory](seat-ownership.md#a-seats-memory-follows-it) onward and answers reads of it; a fleet-wide group would write rows no holder ever reads. A node without `seats` reflects on nothing; a [node without `data`](scaling.md#a-node-that-holds-no-data) reflects on its seats exactly as a data node does (memory is node-local on both).
- **What a move costs.** A release does not wait for a pass already running (the fenced release must not wait on an embedding request), so a pass that finishes after the flush writes rows this node no longer carries, lost like whatever the flush does not reach ([what a crash and a handoff lose](seat-ownership.md#a-seats-memory-follows-it)). A wake still waiting when a seat is removed from the company is deleted with the seat's other subscriptions when [its mailbox retires](seat-ownership.md#the-removed-seat).
- **One wake, one place to look.** One subscription means one redelivery window and one place to find a company that records nothing.
- **One dispatcher per process, not per config revision.** A [config apply](configuration.md) swaps the org and worker set behind it; the subscriptions and the redelivery guard stay. Rebuilding per revision would empty the guard and dispatch a redelivery twice. A refused worker set leaves the previous one serving: a stale org is a smaller wrong than not reflecting. A node that boots with no company builds the dispatcher on its first apply; a wake arriving earlier is acknowledged and logged (none can carry a turn, since no seat has run one).
- **Gates, in order.** Each is reported by name, per turn, so "this company never learns" says *which* gate closed:
  1. **No workers** — nothing is wired.
  2. **No role** — the turn came from a seat this revision no longer has (a seat whose handle changed is in this class: a removal and a creation). Learning about it would write memory under an identity nothing can read back.
  3. **Per-role opt-out** — `learning_enabled: false` opts a noisy or sensitive role out without disabling the subsystem. Unset inherits the company-wide setting.
  4. **Duplicate** — a bounded ring of settled turns' work keys: a redelivery is dispatched once. A parked segment does not spend the mark, since its resumed half publishes under the same run. The ring is per-process and not durable; a second node reflecting the same turn collides on the episode row's work-key index. It **evicts** past the bound, far outside any backend's redelivery window.
  5. **No engagement** — the turn was skipped (`review_outcome: skipped`), or finished `done` having called no tool.
  6. **Per-worker skip** — the Episodist writes no row for an unsettled turn (a `self_iterate` segment; the settled turn is the episode) nor for a turn keyed on no seat.
- **Only a turn that did something is learned from.** A turn engaged when it committed something (`moved` or `words`, the turn ledger's outcome) or when a successful call of it could reach somebody outside the engine (`acted` on `turn_completed`: a reply through a chat vendor's tools, which the ledger's outcome does not count). Otherwise, however many tools it read with, no reflection pass starts (no episode) and `reflection_skipped_no_engagement` logs the outcome and `acted` it was decided by. A turn with no stated outcome (a parked segment) keeps the older test: skipped, or done having called no tool.
- **Failure mode:** every dispatch is best-effort and each worker runs under its own panic recovery, so a worker's bug never costs the sentinel. A failed worker logs; a failed reflect never fails the parent turn. The handler **always acks**: a nak would redeliver a finished turn to reach the same row.

#### What the turn event has to carry

The node that takes a wake is the seat's holder then, which after a move is not the node that ran the turn and never saw its trigger. Everything the gates and the episode read therefore rides on the `turn_completed` payload: the tool sequence, the outcome and the opt-out decision, the inbound interactions with senders resolved and each body's label, and, for a wake with no interactions, what the turn was asked (`ask`) and whose words it was (`ask_provenance`). A missing field is a fact no worker can consult, and the gates fail **open-looking**: an absent tool sequence reads as "engaged with nothing", silently skipping the episode of every successful turn while the dispatcher reports a clean pass.

---

## Prompt scaffolding

Short, conditional guidance fragments are appended to the executor's system prompt, **only when the matching tool is registered for the role**. They come from the [Tool Skills](tool-skills.md) registry (knowledge-base pages, such as Confluence, that operators edit at runtime), not engine prose. The bundled `examples/tool-skills/` files ship ready-made versions:

| Bundled skill | Trigger | What it teaches |
|---|---|---|
| `examples/tool-skills/reflect-and-persist.md` | `tool: reflect_and_persist` | Persist *declarative facts, not instructions to yourself*. |
| `examples/tool-skills/retrieval-research.md` | `any_of` of `query_episodes` / `search_knowledge` / `get_work_item` / `refresh_memory` | The consolidated retrieval re-search rule, below. |
| `examples/tool-skills/observed-directives.md` | `any_of` of the chat posting tools (`post_message`, `reply_in_thread`, `send_dm`, `slack_conversations_add_message`) | Share team-relevant directives via the agent's broadcast surface. |
| `examples/tool-skills/getting-unstuck.md` | `any_of` of colleague-surface tools (`post_message`, `reply_in_thread`, `send_dm`, `slack_conversations_add_message`, `comment_on_work_item`, `comment_on_page`, `a2a_ask`) | Manager-handoff conventions: when stuck, mention the manager on the surface where the problem lives. |
| `examples/tool-skills/channel-discovery.md` | `any_of` of the room-listing, joining and posting tools of the company's own chat (`list_channels`, `join_channel`, `post_message`) and Slack's channel, post and user-search tools | How to choose the right room or surface, and how to fall back when membership is missing. |

The `retrieval-research` skill carries the **consolidated retrieval re-search block**. The two similarity prefetches (`## Similar prior work`, `## Personal memory`) derive from the *triggering message as it stood at turn start, before any recon*, so they share one rule: after recon gives a richer query, re-query the corresponding tool, *even when the initial block already had entries*; the knowledge base is searched only on demand. The skill's preamble states it once, with one terse line per tool: `query_episodes`, `search_knowledge` and `refresh_memory`. The body is fixed text, so all three lines reach every seat the skill is offered to, whichever trigger tool brought it. On a thin trigger the turn-start message is a bare pointer (the [thin-trigger gate](#thin-trigger-gate) skips the prefetch); on a substantive one it is the whole message but still pre-recon.

Plus the two similarity prefetch blocks (rendered when the data exists):

- **`## Similar prior work`** — top 3 episode-search hits, each as what woke it (`woken by:`), its outcome and tools, what it was asked (`asked:`, fenced as whoever wrote it under the turn's token) and what it did (`what it did:`). An ask or account past 600 bytes keeps its two ends, as `query_episodes` does; both render through `learning.PastTurns`, which asks no model.
- **`## Personal memory`** — at most eight diary entries, [ranked in code](#hybrid-candidate-selection), and a line saying how many more there are.

No block carries knowledge-base pages: the executor searches with `search_knowledge` ([Relevant-knowledge prefetch](#relevant-knowledge-prefetch)).

Plus the conditional prefetches:

- **`## The thread so far`** — the chat thread this turn was woken in, read at turn start on the seat's own chat credential and handed over. Rendered only for a chat *thread* reply (a top-level message has no earlier conversation). Bounded by whole messages (8000 bytes): past it, the messages between the root and the newest are shown whole where they fit a quarter of the bound, and otherwise left out with their count reported. The root and the newest of what was read always survive; a root with nothing readable (an alert app's attachment-only post, a deleted opening) keeps its place as a line saying so. Senders are resolved through the party registry and the seat's own replies marked. A thread that could not be read, one that was read and empty, and one too long for the backend to read to its end (newest messages missing) each render a different sentence. It is **not** a learning prefetch and **not** gated by the thin-trigger gate: it makes a thin trigger thick. See [Agent Runtime](agent-runtime.md#the-thread-a-turn-was-woken-in).

First-turn onboarding is not a block of the executor's prompt: it is a [pass of its own](turn-engine.md#first-turn-onboarding) before the executor, on its own budget; the executor neither reaches `mark_onboarded` nor is told to onboard. The pass's prompt lists the `Onboarding` knowledge-base pages on the agent's unit chain. Markers live in `agent_onboarding_markers`, keyed by `agent_id` and stamped with a `chain_hash`, so an org-chain change invalidates the marker and the pass runs again.

These blocks are **layer 2** from the four-layer table above. The reflect engine (layer 4) runs whether or not the LLM follows them: the scaffolding is an optimization, not a dependency.

---

## Personal memory prefetch + refresh

The `## Personal memory` block runs once at turn start (`prefetch.Fetcher.personalMemory`): it assembles a candidate pool of the agent's diary rows, ranks it in code, and renders the first eight into the system prompt, which is not re-queried mid-turn. No model is asked.

### Hybrid candidate selection

`Fetcher.memoryCandidates` returns the **union** of two top-K reads against the agent's diary, in this order:

- **Vector top-K** — `learning.Diary.Recall` ranks by cosine distance against the diary's embedding column, scoped to the agent's id, to unexpired rows and to vectors of the query's own model (`embedding_model`): two models of one width are two spaces, and a row from another is no match. The database computes the distance (`vector_distance_cos`), so only rows above the relevance floor cross the driver boundary. This catches *topical / semantic matches*, ranked by score.
- **Recency top-K** — `learning.Diary.RecentHeldTo` reads the most-recent unexpired rows of the agent's id, newest first. This catches *broadly-applicable operational rules* ("use semantic commit messages on every PR", "always tag the security channel before merging auth changes") that the vector half misses when the trigger is unrelated to the rule's topic.

The sets are deduped by row id, the similarity hit keeping its place. Their sizes (50 each, `memoryVectorLimit` and `memoryRecencyLimit`) bound the pool (at most 100). The block shows the first eight (`memoryShown`) and then, outside any note, one line counting the notes the turn may read that it did not show, naming `refresh_memory` as where they are read. Both halves leave out a held-back note and a preference about none of the turn's senders ([A preference names its person](#diary-and-reflect_and_persist-in-flight-personal-memory)). A similarity hit shown is marked retrieved, which the diary's trim orders by; a note only recency found is not, or the newest notes' counters would move every turn whatever they are about.

**One person is named one way.** A note's person, and every sender a turn's prompt names, is shown by name and then the identity that outlives a rename (seat handle or platform id): `Sam (slack:U1)` or `Dev Bot (dev)` (`learning.Subject.Label`). A preference note names that identity as its person, so two people called Sam on two surfaces are two people.

### Failure modes

The prefetch searches by the **salient inbound message**, the raw message and not the notification builder's enriched task description (see [Salient-body sourcing](#salient-body-sourcing)). Two failure modes follow:

1. **Context-thin triggers** ("yes", "+1", a thread reply with little content) — nothing to search by meaning, so the block holds the newest notes alone.
2. **Richer triggers** give a ranked block, but the notes nearest the trigger may not be the most relevant once the executor has read the thread / fetched the ticket / queried knowledge and learned what the conversation is *actually* about.

The `refresh_memory(context_hint=…)` builtin fixes both. The `refresh_memory` line of the bundled `retrieval-research` [Tool Skill](tool-skills.md) (`examples/tool-skills/retrieval-research.md`) tells the executor to call it after any tool call that materially changed its understanding, *even when the initial block had entries*. With a hint the tool searches the seat's notes by meaning against the hint alone (the block's own similarity search, `prefetch.Fetcher.SearchMemories`), most similar first; with no embeddings configured it is refused, pointing at the call without a hint. Without a hint it lists the newest notes. Both answers keep a preference note to a turn its person is a sender of, on the resumed half of a coding turn too, which re-reads no trigger and so reads the senders its turn **parked with**. It returns the notes as the tool result, so the LLM provider's prompt cache stays valid across iterations.

No count of hints is kept. A call with a hint costs one embedding request, under the two-second `prefetch.EmbedBudget`, and no completion; `query_episodes` with a `query` and `search_knowledge` embed the same way, uncounted.

---

## Relevant-knowledge prefetch

There is none. A turn starts with no knowledge-base pages in its prompt: a search on the trigger's words (a pointer like "POC-518 got a comment", a scaffolded notification) puts pages in front of the seat that nobody chose. The executor searches with **`search_knowledge`**, on a query it writes once it knows what the task needs, over the [`knowledge.Searcher` seam](knowledge-system.md#the-knowledgesearcher-seam) as the same seat. Its hits are fenced as somebody else's words (`knowledge.Render`), and a backend that is unreachable, unconfigured, or scoped to nothing answers with a sentence saying which.

### Why "knowledge" and not "skills"

A special "team-skill" label for pages meant as procedures would make a second skill surface beside [tool skills](tool-skills.md), which the project avoids. **A knowledge-base page is a knowledge-base page**: the search runs against the agent's accessible containers, the backend's own relevance ranking decides what comes back, and the engine has no "skill" label for pages.

---

## Thin-trigger gate

Both similarity-driven turn-start prefetches (`## Personal memory`, `## Similar prior work`) rank by the embedding of the **bare trigger** *before* any recon. For a self-contained trigger (a full task assignment, a detailed issue body) that is high-value.

For an **event-driven turn the trigger is a pointer, not the context**: a Jira webhook says "POC-518 got a comment", a Slack reply says "+1"; the context exists only after the agent fetches the issue or reads the thread. Ranking by the bare pointer is near-guaranteed low-value, and embedding it costs a provider call for a search the agent redoes via tools.

The gate skips the similarity search when the trigger is a pointer. It is **pure logic, no LLM call**: the decision is read from notification metadata (`issue_key` / `thread_ts` / `event_type`).

| Stage | Carries the signal |
|---|---|
| **Notification builder** | `notify.Prompt.RequiresRecon`: true when the trigger is a pointer at the real thing rather than the thing itself. Jira and Confluence page events (whose prompt carries a `## Get full context` block naming what to fetch), GitHub `review_requested` (the diff must be read), chat thread replies (the engine hands the thread over at turn start). The generic builder returns false, because its body *is* the message. |
| **the notification service** | Carries the builder's answer onto the notification it publishes, so nothing downstream re-derives it. |
| **The inbound interaction** | The flag is read off the trigger event into the interaction: the one normalized, platform-agnostic property workers *may* branch on (not an event-type check). A coalesced trigger yields one interaction per constituent message, all carrying the event-level merged flag, and the whole-trigger predicate is true when any is. A2A and internal `task_assigned` triggers carry their own context, so always false. |
| **Prefetch** | Both similarity prefetches read it. When set, nothing is embedded: personal memory keeps its recency half, and episode recall renders its **gate-path hint** (`EmptyRecallHint`). The matching per-tool line in the [retrieval re-search guidance](#prompt-scaffolding) carries the same nudge. |

The signal lives at the builder because the builder *decides* whether its trigger is a pointer; classifying from `event.type` downstream would duplicate that decision and let the two drift. A token-count heuristic fails: a webhook `task_description` is *long* (title, event metadata, the prompt's own `## How to handle this` scaffolding) but *thin on substance*.

Per block on a thin trigger:

- **Personal memory** still does its cheap diary recency list (a DB read, no LLM) and shows the newest notes. The vector half is skipped; nothing is embedded.
- **Empty ask:** a trigger whose [ask](#salient-body-sourcing) is empty is gated the same way (nothing to rank by meaning against); `trigger_requires_recon` stays the builder's flag and reads false for it. This is rare: a chat parser drops a message with no text before routing and an attachment arrives as a line naming the file, so it is a wake carrying nothing readable as an ask (a source sending neither subject nor message, or an event whose payload holds no text).
- **Episode recall** skips the vector query and renders its hint unconditionally: the only way to know whether an agent *has* matching past episodes is the vector query the gate skips. The hint is conditional ("if this task resembles something you have done before…") so it reads correctly for an agent with no episodes.

**Observability.** The summary's `trigger_requires_recon` records the gate decision once per turn. Without it a gated prefetch and a search that ran and found nothing look alike; with it, a recall block holding only its hint is distinguishable as *gated* rather than *broken*. The trace view's summary line shows the count of blocks that hit out of five (`prefetch: N/5 hits`), marked as a thin trigger with its searches gated when the gate fired. The denominator is the length of the engine's block list, so a newly added block never reads "6/5".

The prefetch is thus an **optimization for rich triggers**; for event-driven turns the tool-call path is the *primary* retrieval path and re-query-after-recon is the expected pattern. The agent pulls mid-turn via `refresh_memory` / `search_knowledge` / `query_episodes`, guided by the [retrieval re-search guidance](#prompt-scaffolding).

**Two blocks are not gated, deliberately.** The first is `## The thread so far`: on a chat thread reply the gate fires because the trigger is a pointer, and the thread is what it points AT, so gating it would withhold context on the turns that need it most. Reading it is one HTTP call on a credential the node already holds (no embedding, no model call), so the gate saves nothing. The flag stays true regardless: it describes the trigger *body*, and the three filters still have only "+1" to judge by.

The second is the conversation's own session. A pointer-shaped trigger is very often a *follow-up on a conversation this seat already worked* (the second comment on POC-518, a reply in a thread it answered yesterday), and its turn [continues the session the conversation's last turn left](conversation-sessions.md), told how the earlier turns ended. That lookup is a keyed read of the executor log on the trigger's **conversation identity**, not a similarity match: no embedding, no model call, nothing for the gate to save. So when all three prefetches go quiet, the seat still arrives with what it last said and did in this conversation, which stops it answering the same question twice while it re-reads the thread.

---

## Salient-body sourcing

The relevance prefetches, the episode's vector and `refresh_memory` all reason about *what the sender said*, not the notification builder's scaffolding.

A source's `notify.Prompt` builds the **enriched body**: for a Slack message, the sender, the seat's handle and id, the `## Triage` guidance (or, on a message the engine reads as addressed, its verdict) before the message, and the channel, thread and mention lines after it. It becomes the turn's task text (the executor needs the triage contract). A relevance judgement against it is made mostly against scaffolding identical on every Slack turn: embedded, it dominates the vector, and its names for the seat and its groups read to a model as people, roles and search terms.

So the raw message rides separately. The notification's `SalientBody` carries the inbound body verbatim beside the enriched `body`. `InboundInteraction.body` is sourced from it (falling back to the enriched `body` for events with no `salient_body`); a [coalesced trigger](event-system.md#inbox-batching--coalescing) sources one interaction body per constituent message, and the merged notification's `salient_body` is those messages joined chronologically with sender attribution (`Alice: …`).

**The turn's ask.** At turn start the engine derives from the trigger **what the turn was asked** (`prefetch.Request.Ask`), beside the executor's task: each notification's salient body, led by its subject where the source says the subject is part of what was sent (an issue's key and title, a page's title, a monitor's alert, a tracker comment's topic); a chat message's subject is only the surface's name ("Slack message"), so a chat turn's ask is what was said (`notify.Prompt.SubjectIsLabel`, stamped on the wake as `subject_is_label`); a coalesced burst's merged salient body; a colleague's question with who asked; a schedule's name and task. Every relevance judgement is made against it:

| Surface | Reads |
|---|---|
| The episode's vector | the turn's label, its ask and what it did, as one text; see [Episodes](#episodes-and-query_episodes-search-own-past) |
| `## Personal memory` prefetch | the ask: the similarity half's vector |
| `## Similar prior work` (episode recall) | the ask: the vector query |
| `refresh_memory` | its `context_hint`, the executor's own account of the task after recon |

`turn_completed` holds its `ask` and every interaction's `body` redacted, so every surface reading them after the turn reads them redacted; the turn-start prefetch reads the ask as it came.

**No model judges for the turn before it starts.** The ask reaches the turn-start blocks only as a vector; the one place it is handed to a model is the past turn's `asked:` line, fenced as whoever wrote it under the turn's token. The vector and the recorded `ask` are unfenced, since a fence's token is random and would make one question's vector differ every time.

**Who wrote it travels with it.** The fence label is decided once, at turn start, and kept: every `InboundInteraction` carries its body's (`provenance`, decided by the source's own prompt), and `turn_completed.ask_provenance` carries the ask's, the parts' labels merged (a colleague's question under that colleague; nil for the company's own words, such as a schedule's task). A turn parked on its executor parks the label beside the ask. So every later reader (the episode, a seat recalling it a month on) fences the same words the same way. The episode keeps it in `ask_provenance` (node migration `0058`), carried between nodes with the row; a label that does not decode reads as the zero label (fenced, vouched for by nobody), never as the company's own words. A rewrite of a long ask reads it under that label too.

**What a store hands back reaches the seat defused.** A note or a past turn's account may hold other people's words. Wherever one is handed back to a seat (`## Personal memory`, `refresh_memory`, the episode block, `query_episodes`) it gets the fence's two escapes under the turn's token, so nothing a store holds opens or closes a fence.

The ask is embedded **once** a turn, shared by the memory and episode searches, under a two-second budget (`prefetch.EmbedBudget`; the knowledge search's own is `QueryEmbedBudget`), and **whole**: an ask longer than the embedding model's input is split between words and its pieces' vectors pooled into one, in one request. Nothing is embedded on a thin trigger or an empty ask (the searches treat it as thin). The executor's task text is unchanged.

---

---

## Episode lifecycle

The `episodes` table gains a row per finished turn, and recall scans a seat's embedded rows linearly at every turn start (no vector index is reachable from the Go driver), so the bound on a seat's episodes is a latency bound: 500 rows is about 4 ms of scan at 1 536 dimensions (`BenchmarkRecallScan`).

**An hourly pass on every node that holds seats**, over the seats it holds (`learning.Background`, `learning.LifecycleInterval`). Never a fleet singleton: episodes are each node's own rows, and the [memory changelog](seat-ownership.md#a-seats-memory-follows-it) carries rows to a seat's next holder but no delete, so a pass on one node over every seat would prune only that node's copies. The holder's pass bounds what the seat recalls and hands on. The loop is the process's and the knobs are the revision's: every [config apply](configuration.md#the-engine-half) hands it the revision's pass, keeping its clock.

**Three deletes, in order, each indexed; no model.** A row is kept whole or deleted, never rewritten:

| Order | Drops | Knob (`learning.episode_lifecycle`) | Default | Why |
|---|---|---|---|---|
| 1 | Mid-state rows (`self_iterate`) | `non_terminal_max_age_days` | 14 | Half a turn: the honest record of a day an operator may investigate, and noise in recall after that. |
| 2 | Turns that called no tool | `tool_free_max_age_days` | 90 | A conversation, which decays with its thread; a quarter is when one stops being live on every backend. A fact worth keeping longer is a note. |
| 3 | The oldest rows past the count | `max_raw_episodes_per_agent` | 500 | The recall scan's bound, whatever the rows hold. Last, so the horizons take what they would anyway before the count reaches rows within both. |

`query_episodes`' description states the three to the seat ([Episodes](#episodes-and-query_episodes-search-own-past)). A pass that removed anything logs `episode_retention_pass` with each count; its deletions are irrecoverable. Nothing runs inside a turn, and a seat with nothing to drop costs three indexed deletes an hour.

---

## Telemetry harness

A turn-start block stuck at 0% hit rate (an empty `## Similar prior work` every turn) is almost always a configuration or data problem, visible only if hit and miss are recorded.

| Surface | What's tracked | Where it lands |
|---|---|---|
| `skill_used` event | One per `load_tool_skill(key)` (`source_kind: registry`, naming the tool skill's page in `source_page_id` / `source_container`) | `crewlet.events.skill_used`; correlated to the host turn via `trace_id` / `span_id`. |
| `knowledge_read` event | One per knowledge-base read (a `get_page`, a `search_knowledge`, a tool-skill load, a phase's tool-skill catalogue), naming the pages reached. See [Knowledge System § What agents read](knowledge-system.md#what-agents-read). | `crewlet.events.knowledge_read`. |
| `prefetch_summary` event | One per turn after the five context prefetches resolve: per-block `hit` (bool) + `bytes` (rendered size), the chat thread's `thread_context_posts` / `_read` / `_stopped_short`, the `trigger_requires_recon` gate decision, and `turn_embedding`, what became of the one vector the memory and episode searches rank by: `embedded`, `failed` (the embedder refused or missed the two-second budget, so those searches did not run; an empty `## Similar prior work` is then not "nothing similar"), `unconfigured`, or absent where no search asked for one. Every block but the chat-thread and systems ones (which say in words when their source could not be read, the systems one when the atlas missed its deadline) degrades silently, so this is the only signal distinguishing an unreachable store from one with nothing to say. | `crewlet.events.prefetch_summary`, once per turn. |
| `episode_written` / `reflection_completed` events | The episode a turn left, and the pass's trailing sentinel (with `workers_run: 0` when the engagement gate declined the turn) | `crewlet.events.*`; the turn screen draws them as what the turn left behind. |

**Best-effort rule.** Every telemetry publish is best-effort: a failure is logged once and swallowed so the host path (skill load, turn) is never broken by measurement. Test mode (no event queue / no DB) is a silent no-op.

---

## What learning costs

No completion. The episode and a note each cost one embedding request when written (two seconds' budget, `learning.DiaryEmbedBudget`), and the holder's fill re-embeds what a failure or a model change left without a vector, under its own per-minute bound (above). A seat's own calls to `reflect_and_persist` are rounds of its turn and charged as the turn. The completions the engine makes for a seat outside its turns' phases (a busy seat's wake triage, a parked model's probe) are in [Budgets and spend § Auxiliary spend](../guides/budgets-and-spend.md#auxiliary-spend).

---

## Integration points

| Touchpoint | Role |
|---|---|
| `internal/engine` (the turn's telemetry) | Emits `turn_completed` when a turn closes, carrying what the reflection gates read: what the turn did, what it was asked where no interaction says (`ask`), its outcome, the final round's tool sequence, the review outcome, and the inbound interactions with senders resolved. |
| `internal/agent/prompts` | The executor's prompt builder injects guidance blocks gated on tool availability. |
| `internal/knowledge`, `internal/confluence` | The knowledge-search seam and its one backend, the Confluence searcher (CQL), backing `search_knowledge`; the org-wide read scope narrows it by space. See [Knowledge System](knowledge-system.md). |
| `internal/agent/builtin` | Builtins, registered into `internal/tools`: `query_episodes`, `reflect_and_persist`, `refresh_memory`, `mark_onboarded`. |
| `internal/events` | `turn_completed`, `reflection_due`, `episode_written`, `reflection_completed`, `skill_used`, `prefetch_summary`, `knowledge_read`. |
| `internal/store` | Holds `episodes`, `agent_diary` and the dashboard's event log, in the node's own file. |
| `internal/learning/memsync` | Makes that file a cache, not the only copy: every memory row is published to a compacted changelog on the stream, and a node acquiring a seat replays it into its store before the mailbox attaches, a table at a time. A row not carried yet is the file's alone, which is what a crash or lost file costs. Without it a seat that moved node would forget everything. See [A seat's memory follows it](seat-ownership.md#a-seats-memory-follows-it). |
| `internal/learning/memread` | Reads a seat's memory from the node that HOLDS the seat (the copy memsync keeps current): the reader follows the seat's lease, answers here, asks the holding incarnation on an ephemeral scatter, or answers empty for a seat no node holds; every answer names who gave it (`held_by`). Every node answers for the seats it holds. The OVERVIEW (`memory_overview`) is the same rule for every agent at once, in one round: one listing of the seat leases, one scatter naming each holder's seats, one reply per holder, and a `coverage` naming any holder that did not answer. See [A seat's memory follows it](seat-ownership.md#a-seats-memory-follows-it). |
| `internal/learning` | The reflect dispatcher (`Reflector`) and its `Episodist`, the retention loop (`Background`) and its pass (`Lifecycle`), `Diary`, `Episodes`, and the onboarding marker store. The turn-start prefetches are `internal/agent/prefetch`. |
| `internal/config` | `learning:` block: the master switch, the episode query's `retrieval_limit`, and the lifecycle knobs; a role's `learning_enabled` opts it out. See [Configuration](../getting-started/configuration.md). |
| `internal/api` | `GET /agents/{id}/memory` (and the `agent_memory` query) serves the diary and episodes (each a page with its counted total), plus the latest reflection and when the seat onboarded, for the seat page's **Memory** tab, its Overview and one agent's page under **Doclet › Agent diaries**; the `memory_overview` query serves that screen's list: every agent seat's totals and newest note, each counted by its holder. Rows are projected by `memread`, not marshalled from the domain types. See [API endpoints](../reference/api-endpoints.md#get-agentsidmemory). |

---

## Data model summary

### A seat is keyed on its handle

A seat's handle is its identity and immutable: a document that changes one removes the seat and creates another ([ADR-0013](https://github.com/crewlet/crewlet/blob/main/adr/0013-a-seats-identity-is-derived.md)). Every table below names a seat by it: `agent_diary` and `agent_onboarding_markers` by the agent id derived from it; `episodes` by the handle itself (`agent_handle`). Memory replication carries a row between nodes by its column names.

| Table | What it holds | Keyed by |
|---|---|---|
| `episodes` | One row per completed turn | `id`; unique on `(agent_handle, work_key)`, indexed by `ended_at` |
| `agent_diary` | The agent's private observation log; rows carry an `embedding` and its `embedding_model` for the vector half of the `## Personal memory` prefetch's hybrid candidate selection | `id`; indexed by `agent_id`, `created_at`; no vector index: recall is a per-agent scan the database ranks |
| `agent_onboarding_markers` | `mark_onboarded` bookkeeping | `agent_id` (PK) |

Shared knowledge has no table *here*: on Doclet it is rows in the REPLICATED estate (pages and their derived vectors), and on Confluence there is no local copy, only a live query (see [Knowledge System](knowledge-system.md)).

---

## Deliberate non-goals

- **Single-user persona model.** Crewlet is multi-party; a preference note names the one person it is about and is shown only on that person's turns.
- **Model-level fine-tuning as a core feature.** Optional, downstream of a stable trajectory dataset. No role requires a learning-aware model.
- **Cross-seat memory leakage.** A seat's notes and episodes are its own; what a team shares is a knowledge-base page someone wrote.
- **A model writing memory for a seat.** Nothing after the turn decides what the seat concluded; a note is the seat's own call to `reflect_and_persist`.
- **Auto-promotion of casual remarks to team rules.** A directive issued in Slack to one agent reaches another only when (a) a human or authorized agent updates the relevant knowledge-base page, (b) the receiving agent broadcasts to the team, or (c) someone with structural authority decides to formalise. A seat's notes are never promoted to unit-shared knowledge.
- **A monolithic "learning agent."** A note tool, an episode writer and a retention pass, each testable alone, beat a single reflective super-loop.

---

## Prior art: Hermes Agent

The learning subsystem was designed with [Nous Research's Hermes Agent](https://github.com/NousResearch/hermes-agent) as a reference, reimplemented rather than depended on. Hermes is a vertically-integrated single-user CLI agent, not a library: its memory manager and session search are threaded through a 600k-line monolith assuming home-directory storage, a single user and agent, and no hierarchy, incompatible with Crewlet's org model. Several of its design choices are adopted:

| Hermes pattern | Adopted where |
|---|---|
| Conditional prompt-guidance blocks injected only when the matching tool is registered | [Prompt scaffolding](#prompt-scaffolding) |
| "Declarative facts, not instructions to yourself" memory-writing rule | the `reflect-and-persist` tool skill |
| Frozen memory snapshot at session start for prefix-cache stability | Context prefetches frozen at turn start |
| Pluggable `MemoryProvider` interface (mem0, honcho, supermemory, …) | Validates the `agent_diary` store shape |

Explicitly rejected:

- **Monolithic CLI coupling:** Hermes's learning loop is threaded through its agent entry point; ours sits behind the `EventQueue` as its own package.
- **LLM-nudge-only triggers:** Hermes records only if the model invokes the tool; ours records every turn's episode through the deterministic reflect dispatcher.
- **Single-user `USER.md` persona:** replaced by preference notes, each naming its person by platform identity.
- **Home-dir file storage:** replaced by tables in the engine's own store, each row carrying its embedding and source model (no vector index; recall is a per-seat scan the database ranks).
- **A cheap model summarizing recalled turns:** `## Similar prior work` shows the turns themselves, bounded in code; a summary would cost a completion on every turn and stand between the seat and what it had actually done.
- **No model fine-tuning requirement:** Hermes also runs on stock models; Crewlet's in-engine learning never touches weights.
