# Budgets and Spend

Two numbers describe what a company's models consumed; reading one as the other causes most confusion about spend. This guide says what each is, where it comes from, how far back it reaches, and how Settings › Spend draws it.

| | The **budget counter** | The **spend rollup** |
|---|---|---|
| What it is | The fleet's shared counter the budget gate charges with every model round on the engine host the moment its reply arrives, and with an executor run's whole spend when the run is collected | A breakdown of what the calls consumed, by phase, model, provider entry, auxiliary purpose and seat (or person) |
| Its window | One calendar window (day, ISO week or month) on the company's clock | The live 24 hours, or any run of 1 to 90 company days |
| Where it lives | The coordination store (`budgets`), one record per scope | The live projection for the last 24 hours; the replicated `usage` domain for every named window |
| What it is for | Stopping a turn whose round did not fit a ceiling, and every round and launch after it | Understanding where the tokens went |
| Read by | `GET /budgets`, the `budget` push, the meters on the Spend, Budgets and seat screens | `GET /tokens/breakdown`, `GET /tokens/series`, the figures and chart on Settings › Token spend |

They are never comparable: the counter is what a ceiling is divided into, the rollup says *why*. Both count the same calls (every round of a turn and every [auxiliary call](#auxiliary-spend)); [the reasons they part are listed](#why-the-counter-and-the-rollup-still-differ).

## Budget windows

A `token_budget` is a set of ceilings per calendar window (`day`, `week`, `month`, each optional) on the company, on an agent seat, or both:

```yaml
timezone: Europe/Berlin
token_budget: {day: 3000000, month: 40000000}
```

Windows are cut on the company's one [clock](../getting-started/configuration.md#the-companys-clock): a day is local midnight to midnight, a week the ISO week from Monday, a month from the 1st. Every model round on the engine host (reviewer, side pass) is charged in all three windows it falls in, against the company and its seat, as soon as its reply arrives; what it asked for runs only while every capped window of both had room.

A seat's executor is its harness's own run in a box, whose requests the engine never sees singly, so its whole spend is charged once, when the run is collected: a **post-charge**. That spend is what the harness's own record says the run spent, the sessions of its own sub-agents included. It never refuses and can take a window past its ceiling (`sandbox_spend_over_budget`); the seat's next round and delivery are then refused until the window turns over. What admits a run is the floor at its launch.

A harness that runs [passes of its own after the turn](../concepts/code-sandbox.md#a-harnesss-own-passes-after-the-turn) is charged twice, never for the same tokens: what its answer had spent when the turn resumed on it, then the rest when the passes end, in the windows of that first charge, so a launch's spend lands on one day on both counters. Passes lost with their box charge nothing more; the launch's record says its spend is cut.

**A ceiling has room for one executor run, or it is refused.** Every executor launch, including one mid-turn, needs `turn_engine.executor_min_budget_tokens` (by default the fixed part of one run's opening request) plus its brief (a token per four bytes) left in every capped window of its seat and the company. A seat short of it is parked until the window turns over. The default is [sized](../concepts/code-sandbox.md#budgets) for the opening request of a seat with only the engine's own tools on every supported harness (about 48 000 tokens on Claude Code, 11 000 on Grok Build, which defers them); a company on a lighter harness can lower it, but a floor below a run's opening request admits runs that cannot finish their first round.

- A launch whose fresh brief takes that past the most room the capped windows can leave is held instead (`executor_floor_held`), at the floor alone where the floor fits. Room is each window's ceiling less what the launch's own turn spent there before (gathered context, a review).
- Held at the floor alone, it goes out once a window has the floor left, whatever other seats spent first, so a busy company never keeps it waiting; its opening request may take that window past its ceiling.
- Only where the turn's own spend left less than the floor is it held at the room, waiting for a window holding nothing but its own turn's spend.
- **A launch refused below the floor with its brief, or with a session's context, waits one turnover at most**: other seats spend first after every turnover. In the next window its next try is held at the floor alone and continues a session only where that window has room. That covers the next try of the same message's delivery or the same turn's relaunch, never the launch of a person's message the seat is handed first after turnover, which is held to its own floor.
- A reviewer sending work back on a window that cannot pay for it **holds** the job the turn just collected: it waits collected in its paused box, seat held behind it, and the turn resumes once the window turns over or a revision raises the ceiling (`sandbox_resume_held` in the log), rather than reviewing again into the same refusal. A run that finishes while its window is full is held the same way; its tokens are charged in the window it ran in.
- A person's answer carrying a parked run on is not let in while the window is full or too short for a launch. One whose relaunch is refused anyway waits, uncharged, in its own series of attempts (`sandbox_resume_refused`), until turnover or a raised ceiling (see [Mid-run clarification](../concepts/code-sandbox.md#mid-run-clarification-ask_and_wait)).
- A ceiling below the floor never has it left, so on a seat that runs an executor, or a company that has one, it is refused at validation, at the ceiling: raise it to the floor, or lower the floor (`0` turns it off for every launch whose session's context is not known).

**A launch that continues a session needs room for that session.** A send-back, a person's answer, a lost job or a replaced sign-in [continues the turn's harness session](../concepts/code-sandbox.md#a-relaunch-continues-the-turns-session) where it can; a conversation's next turn [continues the session its last turn left](../concepts/code-sandbox.md#a-conversations-next-turn-continues-its-last-turns-session), and a schedule's next fire [the session its last fire left](../concepts/scheduling.md#each-fire-continues-the-last-fires-session). A continued run sends the session's whole context again before its brief, so its launch needs the larger of the floor and that context plus the continuing brief's estimate: the whole input of the session's last request, cache included, recorded at capture. A 90 000-token session handed a 2 000-token continuation needs 92 000 left in every capped window.

- It never needs less than the floor with its fresh brief (held as above where past the room), since its box starts a session of its own wherever it cannot take the session up.
- This holds for a run continued in its own box and one restored into another, and for the session a conversation's last turn left (that capture's recorded context).
- A run continued in its own box is held to the larger of its job's newest capture's measure and what the job's collection found the copy's newest request carried (which a company that keeps no session has alone). A session neither measured has no known context; its launch needs the floor plus the continuing brief.
- A relaunch below its figure is held (an answer, turned back) as above, one turnover at most.
- A turn's first launch below its figure **parks the seat's mail on that figure**, never the floor alone: a window with room for a fresh run but not the session would read as having room and hand the delivery straight back into the same refusal. The reason names what the figure is made of.
- A session whose figure is past the most room the capped windows can leave (each ceiling less what the launch's own turn spent there), which no turnover ever leaves, is not continued: the launch starts a session of its own, on the floor with its fresh brief, held as above where past the room.
- A seat with no capped window continues a session of any size.

**And it pays for its context on every request.** Every request sends the harness's whole conversation and is charged its whole input, cache's share included ([Cache share](#cache-share)). A run continuing a 60 000-token session with 20 requests is charged about 1.2 million input tokens for that context alone, mostly cache reads, where a fresh run begins at its harness's prompt, instructions and brief. A conversation's next turn pays as a relaunch does. A session's context is bounded by its harness's compaction for that reason.

- Claude Code compacts where its own rule for the model says, which the engine leaves alone: about 33 000 tokens short of [the window it goes by](../concepts/code-sandbox.md#what-a-continued-launch-costs), or once a request passes it. A continued run of *n* requests is charged up to about *n* × 967 000 input tokens on a 1 000 000-token model, *n* × 367 000 where Claude Code goes by 400 000 of them, and *n* × 200 000 on a 200 000-token one.
- To cap that per seat, set Claude Code's own `CLAUDE_CODE_AUTO_COMPACT_WINDOW` in the seat's `role.sandbox.env`: it compacts about 33 000 tokens short of that. Too small a window starves the run: its first request already carries the harness's prompt, tools and brief, and one too small for those and the files read compacts repeatedly until the harness stops it ([What a continued launch costs](../concepts/code-sandbox.md#what-a-continued-launch-costs)).
- OpenCode compacts once its own count of the conversation (last settled reply's input, cache, output and reasoning, plus an estimate of what follows) reaches its model's limit (input limit where set; on 2.2 the smaller of input and context limits) less 15% on 2.1 and 2.2, or 10% on 2.0, at least 16 000 tokens, or less a configured `compaction.buffer`, which the engine does not move (it is a share or count of a window the engine does not know). A continued OpenCode run of *n* requests on a 200 000-token model is charged up to about *n* × 170 000. A Claude Code run whose settings switch compaction off grows to its model's window and ends there.
- A session is continued wherever the seat's budget can carry it (the floor above).

**A schedule pays for its session on every fire.** A schedule is a conversation of each seat that runs it, so each fire continues the session its last fire left on that seat and pays for it on every request, up to about its harness's compaction point. An hourly check making ten requests at Claude Code's 367 000 is charged about 3.7 million input tokens a fire, some 88 million a day on its seat and the company, mostly cache reads. Its first launch needs that context left in every capped window and, short of it, parks the seat's mail until a window has room. There is no per-schedule switch: the ceilings bound it, and `turn_engine.conversation_session.enabled: false` starts every fire and every conversation's next turn fresh ([Scheduling](../concepts/scheduling.md#each-fire-continues-the-last-fires-session)).

A round's size is known only from its reply, so the vendor has billed it by the time it is judged, and **a refused round is counted like any other**. The refusing window reads **over its ceiling** by that round: a day at 98 000 of 100 000 whose next 4 000-token round is refused reads 102 000 of 100 000 on `GET /budgets`, the Spend, Budgets and seat meters and `crewlet budgets show`, and that is the figure the budget park judges. Every later round is refused until the window turns over or the ceiling is raised. The figure is what the company was billed; leaving the refused round out would read below the invoice and let a smaller round in on room already spent.

Because every later round is certain to be refused, **a refusal also stops every later model call of the turn before it is sent**: the next phase and an executor launch. Each is the gate's refusal like any other, recorded as the window's `refused_at` (the "last refused" on Company › Budgets and in `crewlet budgets show`) the first time a turn holds one there.

- The refused round is the one a turn pays for past its ceiling; a turn running alongside on the same company can still pay for one round of its own before the counter tells it.
- A turn's own [auxiliary calls](#auxiliary-spend) go through the same meter: a context assembly or tool call that takes a window to its ceiling has its round refused before it is sent, and the turn makes no further auxiliary call while that window is full.
- "Certain" is on the turn's own clock: a turn begun before the company's `timezone` moved east can stop on a day other nodes have already turned over. Its message then runs again, since the park finds nothing refusing, unless the turn had already written outside the engine, in which case it is recorded, as after any refusal.

The same holds wherever the engine turns work away on an already full window before making a call: a seat's delivery parked until turnover. Each is the gate's refusal, recorded as `refused_at` on the scope a charge would have been refused by (the company's before the seat's), so a window filled by an executor's launch or a background pass says when it last turned work away.

A third ceiling holds each **person's** Ask Crewlet questions: `assistant.token_budget`, the same three windows, charged per person on top of the company's (see [Ask Crewlet's budgets](assistant.md#budgets-and-limits)).

A fourth holds the two [checks of agents' email](../concepts/email.md#who-goes-first) together: `email.checks.token_budget`, on top of the company's as well. Outsiders together may use three quarters of it, and writers no agent has answered yet half, each with a counter of its own, or strangers could use up what an answer needs. A check that takes a window past its ceiling still has its word, since that is paid for and an email waits for it, and the next one is refused before a model is asked. With a full window an email is turned away before its text is taken, and with a full part once it is known who wrote it. `refused_at` notes either once a minute on each node, however many come.

Of the ceilings beneath the company's own, whatever runs the engine may [withhold](operate.md#withholding-features) a team's, a seat's and each person's from the company's plan (`team_budgets`), never the email checks'. While it does, a ceiling already set still holds and any write may remove it, and a write adding or changing one, window by window, is refused `409 feature_withheld`; the company's own ceilings stay as they are.

Every ceiling is part of the company document. The **company's** `token_budget`, a **seat's**, **each person's Ask Crewlet ceiling** and the **email checks'** are written through [`/config`](configure-via-api.md) (`admin`), a seat's alone with `PUT /config/roles/{handle}`, and every node enforces them once it has applied that epoch. The write is a revision recorded with a summary such as "Raise the company's daily token ceiling from 2M to 5M". A seat ceiling the company's own makes unable to refuse a turn (a seat's day at or above the company's day) is a warning at the seat's ceiling from `crewlet validate` and on every `/config` write's answer. A refusal one of them caused names it (its `remedy`), so the dashboard offers whoever may raise it the way to that ceiling on Company › Budgets, and tells anybody else who can. See [Dashboard design § Company › Budgets](../reference/dashboard-design.md#company--budgets-raised-in-place).

## The spend rollup, and why it has two sources

**The live 24 hours** are held by each node's live projection: the phase and auxiliary records of the last day, folded on every node and pushed over the dashboard's socket every few seconds (the [`tokens` push](../reference/api-endpoints.md#pushes)). It is instant and can list recent turns one by one; no screen of the bundled dashboard draws it.

**Every named window** (7, 30 or 90 days, or two dates you name) is read from the replicated [`usage` domain](replication.md#the-compacted-domain-each-data-nodes-day). Every data node derives its own day from its own event log (its own seats' and those of nodes without `data` whose events it keeps through [custody](deployment.md#custody-the-rows-of-a-node-without-data)) and publishes it whole; every data node applies every data node's days. So a named window is:

- **the company's**, whichever node answers;
- **whole company days** on the company's clock, so "the last 7 days" is the same seven days everywhere;
- **counted in the day each token was charged**: a model call counts in the company day the budget counted it, so a phase that ran across midnight is split between the two days, and a day's spend agrees with that day's budget counter however late its record was written;
- **there after a node leaves**: a departed node's days stay.

A company day holds nothing finer than a day, so a named window has no list of turns and no hourly chart column. The costliest turns over a window are the turn list sorted by tokens (`GET /turns?sort=-tokens`), which reads the fleet's event logs and reaches back as far as they do.

Settings › Token spend reads named windows only: 7, 30 or 90 company days (it opens on 30), or two dates on the company's clock, so every figure is the company's and every card names its window. A window the engine refuses is shown once, in the engine's own sentence, with no figures under it. The two refusals differ with their fixes: a window longer than ninety days is told to narrow its dates wherever it lies; one starting behind the history's floor is told the first day it may start on. See [Dashboard design § Spend](../reference/dashboard-design.md#spend-tokens-by-phase-agent-and-model).

## How far back

| History | Reaches back | Bounded by |
|---|---|---|
| Spend (named windows) | **181 days** | The `usage` domain's history (`spend_history_seconds` on `GET /health`) |
| Turns, events, traces | 30 days | Each data node's event log (`event_history_seconds`) |

181: the longest window is 90 days, comparing it with the 90 before reaches back 180, and one more day covers a window cut on a clock that moved. A window whose first day (or whose previous window's) is older than the floor is refused, naming what to change, rather than drawn short. Every answer states its `horizon` (`days` and `floor`, the oldest company day still answerable) so a screen can say where history ends.

## Reading the chart: three bands

Split by phase, the chart draws **three bands**, folded once by the engine so no screen folds a phase differently:

| Band | What spent it |
|---|---|
| **Execute** | The seat's own turn doing its work: the executor, its harness's own run in a box. What the run spent is recorded from the box once per launch (`executor_collected`), which names no phase and is filed here; the executor's own record carries no tokens |
| **Review** | The reviewer's pass over that work |
| **Auxiliary** | Everything not the turn's own work: the [auxiliary calls](#auxiliary-spend) (a parked model's probe, a working seat's intake, a person's Ask Crewlet, the Advisor, a check of email) |

The other splits (model, provider entry, seat, unit, worker) draw the four biggest and fold the rest into one "other" band.

- **Worker** is auxiliary spend by purpose (`intake`, `provider_probe`, …). It is only part of the Auxiliary band, which also holds any phase a newer peer records (no purpose), so the Worker split sums to the band less those.
- **Provider** answers "which configured entries are we paying for", which **model** cannot: two entries can run one model (a subscription entry and an `auth.mode: api-key` entry for the same Claude model), and only the entry says which account paid.

## Auxiliary spend

The engine makes a few model calls outside a turn's phases, each on a model of its own: a busy seat's intake (`llm_intake`), the probe of a model entry parked at its usage limit (the parked entry itself), Ask Crewlet (`assistant.model`), the Advisor (`advisor.model`) and, where agents have email, its two [checks](../concepts/email.md#the-checks) (`email.checks`). Every such call goes through one seam that charges the [budget counter](#budget-windows) and records an `auxiliary_spend` event, which the live and named windows fold. None is part of a seat's turn: a turn's cost is its phases and its executor's launches. An Ask Crewlet turn's calls are charged through that turn's own budget meter, asked before each call, so one a full window would refuse is never made.

Each call states its **stage** (whose cost it is) and its **purpose**:

| Stage | What spent it (purposes) | Charged to |
|---|---|---|
| `background` | The probe of a model entry at its usage limit when tried again, one per seat parked on it, charged to the parked seat it runs as (`provider_probe`); a working seat's decision whether to [take new work on or join a meet](../concepts/code-sandbox.md#a-seat-can-decide-what-it-takes-on), which has no turn yet (`intake`); the Advisor's model rounds (`advisor_model`); and the checks of an email (`email_check`, `email_second_check`), which the checks' own `email.checks.token_budget` holds as well | the seat and the company (the company alone for the Advisor and the checks) |
| `operator` | An Ask Crewlet turn's rounds, title, summary and web searches (`assistant_turn`, `assistant_brief`, `assistant_title`, `assistant_summary`, `assistant_search`), and a probe of a model entry a person asked for (`provider_probe`) | the company alone, and an Ask Crewlet call also the person's `assistant.token_budget`: a person has no seat budget |

**A person is their own row.** What is spent for a person (their Ask Crewlet questions) names no agent seat, so per-seat breakdowns draw it as the person's row (`person: true`), with no turns. It reaches the named windows as the `usage` domain's person record, published with the rest of the node's day.

**Coalesced, a flush behind.** A node's ledger keeps one record per (stage, seat or person, turn, purpose, model, provider entry, company day its call was charged in; a call charged across midnight files each day's share, the earlier with no call) and publishes it every **15 seconds**. Seventy calls of one key in a flush are one record of seventy calls. The live window therefore trails the counter by up to one flush, a named window by up to two (the flush and the usage publisher's own tick). Every figure's **calls** are provider calls (a phase's model rounds; an executor launch's own turns as its harness reported them, one per launch where it reports none, as OpenCode; an auxiliary record's coalesced calls), never records. The executor's own record counts none, since its run's calls are its launches'.

### Why the counter and the rollup still differ

They count the same calls, so a gap is one of these, each of known size:

- **The flush.** An auxiliary call reaches the rollup up to one 15-second flush after the counter (two for a named window); a phase record, the moment its phase ends.
- **A node that stopped hard.** A dying process loses the auxiliary records it had not published: at most one flush, plus, if it dies while the broker is refusing them, every refused record held for retry, up to the 4 096 below. The counter holds that spend; the rollups are short by it.
- **A broker that refused records.** A node keeps up to 4 096 unpublished records for its next flush (most of an hour of a busy company) and logs any it drops past that, with their tokens.
- **A charge that failed.** A counter the node could not reach is short of that call; the record still reaches the rollup. A charge that reached the company's counter and then failed on the seat's keeps the call on the company and leaves only the seat's counter short, logged as `coord_kv_budget_spend_uncounted`.

## A seat's changes and reviews

Beside turns and spend, a seat's day counts what it did on [Gitlet](../concepts/gitlet.md): the **changes it opened**, the **reviews it gave**, the **findings it received** (every finding a review raised on a change the seat owns, counted on the owner, whose day counts the review), and what the merge gate did to its changes: the **checks that failed** them and their **ejections** from a merge queue, each counted on the change's owner. They are kept in the replicated `usage` domain with spend, for the same 181 days, and summed across every node.

| Figure | Counted when | On whose day |
|---|---|---|
| `changes_opened` | A change is opened, by a change tool, the API, or a push's `-o change` options | The change's owner, the seat that opened it |
| `reviews_given` | A review of a change lands | The seat that gave it |
| `findings_received` | A review that raised findings lands | The seat that owns the change it judged, whoever reviewed it, a person included |
| `checks_failed` | A check of a change's head ends failing it (failed, or errored past the home's own requeue: its third attempt, or an error its infrastructure did not cause), whether the engine ran it or a person's CI reported it, which counts on the live change (open or draft) into its target at the commit reported | The seat that owns the change, whoever pushed the head or reported the check |
| `ejections` | A merge queue puts a change's entry out (a check failed, a conflict, the gate no longer met, the head moved) | The seat that owns the change, whoever queued it |

Each is counted once, by the data node whose record landed it, from the `change_opened`, `review_submitted`, `code_check_finished` and `code_queue_ejected` events that node announces (see [the event system](../concepts/event-system.md)), never once per data node and never again for a retried write the code log collapsed onto the first: a failed check once by its attempt, whatever corrections of its ending follow, and an ejection once by its queue entry. A **person** has no seat day: a change a person opens or a review a person gives is counted nowhere, though a person's review still counts its findings on the seat whose change it judged. A change carries no spend of its own: its turns' tokens are the seat's spend.

The seat activity answer (`GET /agents/activity`, the `seat_activity` question in the [API reference](../reference/api-endpoints.md)) returns `changes_opened`, `reviews_given`, `findings_received`, `checks_failed` and `ejections` over the window, and over the window before it when `previous=true`.

During a rolling upgrade a node whose build does not read one of these counts
keeps a seat's day that holds it aside, unapplied, until upgraded; a day with none of them stays readable by every build.

## Cache share

Every figure carries the prompt cache's share of its input: `cache_read_tokens` (served from the cache) and `cache_write_tokens` (stored into it). They are a **breakdown** of `input_tokens`, never an addition (the backend adds the harness's reported cache counts into its input total), so the share of input a cache served is `cache_read_tokens / input_tokens`, and `total_tokens` is input plus output. A harness that reports no cache counts carries zero for both; one that reports no usage at all is charged an estimate, four characters a token, which `crewlet llm doctor` names on its `token usage` line.

## Spend Crewlet could not read

An executor run's spend is read off what its harness left in its box: its stream, its own records, its session's reports. Where that read fails or is cut short, the run's figure is marked rather than passed off as whole:

- **unknown**: nothing read states what the run spent. Its box was lost or stopped before it was read, its stream ended with no usage while it made requests, its Claude Code or OpenCode harness was killed outright, its stream is not a file the engine may read, its rollout lines did not read or the only usage line among them came torn, an Antigravity CLI stream holds no event, or an OpenCode run's server listed its sessions without the run's, or gave no report of the session a run continued (charged nothing rather than the session's whole spend), and the run's plugin kept nothing of it. The run is charged zero.
- **cut**: part of it was read. A line past what the read keeps (a usage line's tokens unread), a stream still being written, a Codex rollout line torn mid-write (a sub-agent's thread's included), a Claude Code result whose per-model figures did not read or an older release that states none while the run's sub-agents made requests, a Claude Code run whose memory selector ran (its request counted nowhere) or whose session's saved totals did not read, a run that ended with a model request [still unanswered](#requests-still-unanswered-when-a-run-ended), an OpenCode run whose sessions may run past the thousand its server lists, or that is charged what its plugin kept of each since the server's own list or report did not read, a Hermes run whose main agent or a delegate met its step limit (the summary Hermes then asks for states no usage), a Hermes run whose session store did not read, or holds fewer responses than the run's plugin heard, a Qwen Code run whose records of requests are missing, not a file the engine may read, changed while read, behind its stream or hold a line or tokens it could not read, a Qwen Code run whose own usage file does not read, or holds no line of the run's, as a kill leaves it, an Antigravity CLI run whose stream ended with no result or that searched the web (the search's own request counted nowhere), a Copilot or Muse Code compaction whose usage did not read, or a Grok Build run in which a memory-v2 Dream started (its requests unmeasured), or that was charged its stream in place of daemon logs it could not read whole. The run is charged what was read, a lower bound.

A sub-agent still working as its run ended (at its deadline, its turn cap or on request, or where the harness itself does not wait for one) leaves the spend cut only where a model request was [still unanswered](#requests-still-unanswered-when-a-run-ended) then: one ended inside a tool had every request answered and charged. The run's record and its report say apart (`subagent_gap`) where a sub-agent's answer never reached its main agent, working or not, since its answer is not the whole of its work ([how each runner tells](../concepts/code-sandbox.md#each-runners-cap)).

A run is marked so, cut or unknown by whether the rest stated any spend, where a record its runner's script reads for its spend or its count is there and cannot be read: a pipe, a directory or a link in its place, one closed to the box's user, or one whose read fails or runs out of time. So is one a link leads to, anywhere from the harness's own directory of records down, and one whose length as the run began could not be counted, since an earlier run's spend would be charged with it. So is a run whose script ended, however it did, after its harness started and before it had read every record. A run under a turn cap fails with the cap unheld then, unless its runner counts its steps off a store of its harness's (Grok Build, Hermes Agent) and that store read whole: that count holds the cap. The records, by harness:

- **Antigravity CLI**: a conversation's transcript, its main agent's or a sub-agent's, what agy keeps of the sub-agents beside it, or what the run's launch and hooks kept of them.
- **Codex**: its rollout, each rollout of its sub-agents, and one that does not say whose session it is.
- **Copilot**: its session's `events.jsonl`, rotated files included.
- **Grok Build**: a daemon log, their directory, or the sizes its launch recorded of them; and, where `~/.grok` leads out of the box's home, a daemon log that shows a request and [not whose it is](../concepts/code-sandbox.md#records-in-a-directory-two-homes-share).
- **Hermes Agent**: its plugin's record, which holds its spend alone. Its session store, read for the count alone, leaves the cap unheld where it cannot be read, and the spend unknown only where nothing else stated it.
- **Kimi Code**: an agent's `wire.jsonl`, or the lines each held before the run.
- **Muse Code**: its session's `session.jsonl`, a subagent's, or the lines a subagent's held before the run.

A record the run's own commands remove or rewrite is not detected, except Grok Build's recorded sizes gone: the records live in the run's box, where its commands [reach everything](../concepts/code-sandbox.md#local-sandboxes).

Spend Crewlet could not read counts as zero against a seat's cap, so the seat can spend past its cap by that much.

Every figure that sums runs carries how many of them were not read whole (`gapped`): a seat's or a period's spend, a turn, a work item (`spend_gapped`), a ledger row and the live window. The dashboard shows such a figure as "at least" it, or "unknown" where it is zero. Each gap is logged (`sandbox_spend_gap`) and counted in `crewlet.executor.spend.gaps` by kind and harness, and a run of either kind raises [`spend_unread`](../reference/alarms.md#every-alarm) on the node that collected it, for a company day, the window of a seat's daily cap.

**A gap the run's own end makes raises nothing** where every request it finished was read, since there is nothing to repair; its figure still shows short and is still logged and counted:

- `run interrupted while it worked` and `side request left unanswered`, where a person, a cap or a deadline stopped the run, or it finished by itself;
- `reply dropped for a newer message`;
- `sub-agent cut while working`, where a person or a limit stopped the run.

Nor do `memory requests uncounted`, the requests of a harness's own memory pass that no run's record counts, and `web search requests uncounted`, the request an Antigravity CLI web search makes: the harness's documented behaviour, not a fault, and stated on its section of the [code sandbox page](../concepts/code-sandbox.md). The figure still reads "at least" it.

A run its harness's own cap, or its runner's, stopped there was stopped, even where its collection then counts it past that cap ([What ends a run](../concepts/code-sandbox.md#what-ends-a-run-each-launch-is-published-as-its-own-record)).

Every other gap raises it, a lost request of a stopped run included, and so does the same cut made by a crash or by the kernel ending the run for its memory. So does any gap of a run Crewlet had to kill with its script, stopped or not: even the requests it finished may be uncounted.

Other requests a harness's own record states nothing for are not marked: they are part of how that harness is read, not a read that failed, and its runner's section in [Code sandbox](../concepts/code-sandbox.md#harnesses) says what it leaves out.

### Requests a harness lost and sent again

A model request whose connection drops, or that goes unanswered until its client gives up, ends with no HTTP status. The vendor may have made the answer and billed it, but the harness sends the request again and states the second answer's usage alone. A run that lost one, the main agent's or a subagent's, is marked `lost request sent again`: cut, or unknown where nothing else stated its spend. The missing tokens are never estimated. Where the harness states part of what it lost, that part is charged too: Claude Code states the prompt of a reply cut off part-way, and so did Antigravity CLI 1.5.30.

A request the vendor **refused**, a 429 or a 500, is billed nothing and marks nothing. Nor does a request never sent, its port refused or its host unknown, or one the harness did not send again. On Codex and Grok Build an error the vendor sends inside a reply it had begun is marked too, since they word it as a reply cut off.

Where Crewlet reads that a request was lost: by a field, or where the harness gives none, by its **words** or a log line's **form**; and the releases each was measured on:

| Harness | Read from | Measured on |
|---|---|---|
| Antigravity CLI | its stream, a reply cut off part-way or empty; the **form** of its own log's lines on a retry, the rest; on every release from 1.5.30 | 1.5.30, 1.6.4 |
| Claude Code | its stream, the main thread's (`api_retry`, its `error_status`); the **form** of its debug log's lines at the `warn` level, the rest, which the run switches on for this; on every release from 2.1.143 | 2.1.143, 2.1.163, 2.1.267, 2.1.310, 2.1.330, 2.1.358 |
| Codex | the **form** of its server's log lines on a retry, which the run switches on for its core and its HTTP client (`RUST_LOG`), and its stream's notice of one; on every release from 0.171.0 | 0.171.0, 0.180.0 |
| Copilot | its stream's `model.call_failure` (`failureKind`, `statusCode`) | 1.0.129 |
| Grok Build | **words** of its daemon logs | 2.0.15 |
| Hermes Agent | **words** of its own warnings, through the run's plugin, on every release that still has them | 0.23.3, 1.0.8, 1.1.0 |
| Kimi Code | its server's events, each subagent's included (a retry's `status_code`) | 2.7.2 |
| Muse Code | its session's `session.jsonl` and each subagent's (`error_kind`, `http_status`) | 1.4.25 |
| OpenCode | its server's events, through the run's count plugin (a retry's `status`) | 2.3.2 |
| Pi | its stream: a failed message sent again (`stopReason`) whose error names no refusal and no connection never made, so one in words this build doesn't know counts as lost; on every release | 1.6.0, 1.12.0 |
| Qwen Code | its records of requests (`api_error`, its `status_code`); **words** of its debug log, a memory recall's, which the run switches on for this on this release alone (`QWEN_DEBUG_LOG_FILE`) | 0.28.4 |

- **A connection never made reads as one that broke** in Claude Code, Grok Build and Hermes Agent, and in Muse Code's own retries, so there it marks the run as well.
- **A retry in no form this build knows**, in Codex's log, Claude Code's or Antigravity CLI's, marks the run cut, `lost requests not read on this release`, and `spend_unread` names the release: a loss it cannot read is never taken for none. So does a Codex log that no longer says when a request is over, and a Claude Code or Antigravity CLI log with no line for a request its stream says was sent again.
- **Claude Code's run is marked so only where its stream would not say a loss**: its subagents made requests, it compacted, it called WebFetch or WebSearch (each asks a model itself), its result charges a model none of its answers named, or a reply came without streaming, as the one after a reply gone quiet does. So is such a run on a release before 2.1.143, which keeps no log.
- **On any other release** a field is read all the same, and words are not, since another release may word a lost request otherwise. There a run that spent anything is marked cut, `lost requests not read on this release`, whether it lost one or not, and `spend_unread` names the release: every run of a harness read by words, but Hermes Agent's only where its plugin, asking the Hermes that runs, finds that it no longer words a lost request so or no longer lets the plugin hear it. Run one of these releases, or take the Crewlet build that measured yours. Qwen Code's debug log is not kept there either, since it may hold a request's text, and its run is marked so only where it started with a memory to recall.
- **Only the fact is kept**, never a line of a log. Claude Code's and Qwen Code's debug logs and Codex's server log are deleted as the run ends, a teardown included; one a killed run leaves is cleared by the next launch, and Claude Code's is never in a box kept for another node. Where the box's own environment has Qwen Code's log on, its files stay.
- **A log that is there and cannot be read**, and one of Claude Code's that could not be made, marks the run as any record refused does, its cap held all the same.
- **Not marked:** a compaction's of a Codex subagent cut off part-way, where Codex compacts by itself, which nothing says.

### Requests still unanswered when a run ended

A run stopped while a model request is out, its own or a subagent's, is charged every request its records show answered and marked `run interrupted while it worked`, or `sub-agent cut while working` where a subagent was at work then: cut, or unknown where none was answered. Its charge is a lower bound: the vendor may bill what it had made of a request out, which no harness states, and an answer that came as the run was stopped may be in no record. A Claude Code run whose workflow agents the engine ended at its cap recorded 15,510 of the 16,521 input tokens answered (measured on 2.1.330), a Copilot one, ended at a cap of 6 with four agents at work, 23,055 of 25,105 (on 1.0.129). A run stopped **inside a tool call**, its own or a subagent's, with no other request out, has every request's tokens and no mark, and nor has one whose last request was refused and not sent again yet. A finished run can be marked too: where its main agent stopped a subagent whose request was out, or where Kimi Code opened a turn on work that ended with [too few steps left for one](../concepts/code-sandbox.md#kimi-code) and had asked its model by the time that turn was stopped.

| Harness | What says a request was out |
|---|---|
| Antigravity CLI | its hooks, which say a request was sent, a sub-agent's too, with no whole reply to it in that agent's transcript |
| Claude Code | its session's and each subagent's record: an `api-request` with no answer after it |
| Codex | its rollout and each subagent's: a turn, a message or a tool's last result with no `token_usage_record` after it |
| Copilot | its stream: a `model.call_finished` whose `outcome` is `cancelled`, or a `model.call_start` never finished |
| Grok Build | **words** of its daemon logs, on 2.0.15 alone: on another release the run is marked as a lost request's is |
| Hermes Agent | the run's plugin, which is told as each request starts and ends, a subagent's too |
| Kimi Code | each agent's `wire.jsonl`: a step or a compaction begun with no usage |
| Muse Code | its session's `session.jsonl` and each subagent's: a trace or an attempt with no `model_completed` |
| OpenCode | its server's message list: a stopped session's newest request states no tokens; and the run's own plugin, which notes each request as it is sent, those of a session beside the run, of a summary of the conversation and of one stopped before its answer began among them |
| Pi | its stream: a turn or a compaction begun with no message after it |
| Qwen Code | its stream, and its records of requests for a background subagent's, which the stream leaves out: a request's lifecycle never ended, or ended `cancelled`; its memory's extraction, dream and skill review are waited for past the turn, up to 450 seconds, or twice the box's `memory.agentTimeoutMinutes` and 30 seconds where it is set (0: an hour; no setting takes it past that), and one still working then is marked so. From 0.32.0 the extraction is a plain request its stream leaves out: it is waited for up to two minutes, or that setting once, and charged from the usage file Qwen Code writes as it exits; one not known to have ended by then is marked so |

### Side requests given up

Three harnesses ask a model something beside the work, and go on without the answer. The vendor may bill that request, and the harness states nothing for it. Such a run, finished or stopped, is marked `side request left unanswered`: cut, or unknown where nothing else stated its spend. One the vendor refused before it was given up marks nothing, but on OpenCode, which doesn't say that it was.

| Harness | What it gives up | What says so |
|---|---|---|
| Grok Build | a session's title, still out as its turn ends, and a memory capture cancelled as a stopped run exits or timed out at its 120 seconds | **words** of its daemon logs, on 2.0.15 alone |
| Qwen Code | the recall of its memory, where the main reply comes first, 30 seconds pass or the run is stopped | **words** of its debug log, on 0.28.4 alone |
| OpenCode | a text a plugin or a Code Mode program has a model write, or a request that keeps a prompt cache warm, still out as the run ends, stopped or failed | the run's own plugin, which notes each as it is sent, and that its session's totals never grew by it |

On another release a run of Grok Build or Qwen Code is marked `lost requests not read on this release`, Qwen Code's only where it started with a memory to recall. On 0.28.4 such a run whose log is gone as it ends is marked `recall log missing`. Both raise `spend_unread`.

### Replies dropped for a newer message

A message handed to a run while its model is answering, a person's note or a subagent's, makes two harnesses drop that reply and ask again with the message in it. The vendor may bill the dropped reply, and the harness states the second one's usage alone. Such a run is marked `reply dropped for a newer message`: cut, or unknown where nothing else stated its spend. The missing tokens are never estimated. A message handed over during a tool call drops nothing.

| Harness | What it does | What says so |
|---|---|---|
| Codex | breaks a streamed reply off, or waits for a whole one and throws it away | its server's log, where it writes a line as each request is over (`RUST_LOG`), against its rollouts' `token_usage_record`s: a turn with more lines than records dropped the rest. Read on every release from 0.171.0 (measured on 0.171.0 and 0.180.0); a log with no such line after a finished turn marks the run `lost requests not read on this release` |
| Kimi Code | breaks the request off | each agent's `wire.jsonl`: a step ended `interrupted` with no usage, and another begun after it |

Every other harness lets the reply end, and both are charged (measured on the releases [above](#requests-a-harness-lost-and-sent-again)).

**Known limit:** a message that reaches Codex while it waits to retry a request the vendor kept refusing (a 500, past its HTTP client's own retries) marks the run as well, though nothing was billed: its figure then reads "at least" where it was exact. This is read in Codex's source, not measured.

**A run is marked once, for one reason, and a reason that raises nothing never hides one that raises `spend_unread`.** Where several hold, it names one that always raises first: a request lost and sent again, lost requests not read on this release, a recall log missing, or a record refused. Then, in this order: `sub-agent cut while working`, where a request was still unanswered as the run ended with a subagent at work; a request still unanswered with none at work; a side request given up; and a reply dropped. Memory uncounted is named only where no other gap holds.

**A run killed outright**, its script with it, leaves only what its stream and its harness had written, and is marked unknown, or cut where its stream states part of what it spent: by the same reading where the stream carries it, else `request record not read before its script ended`, `result line missing` (Claude Code) or `closing report missing` (OpenCode). Where Crewlet killed it, because its script outlived a stop, a cap or a deadline, those read `closing record lost when its job was killed`, and the node logs the kill (`sandbox_job_killed`).

## Tokens, never money

The dashboard measures spend in tokens only. A price is reported only by an executor's launch, in its harness's own figure, and by no call on this host, so a currency figure would leave out every reviewer and auxiliary call while reading as the company's spend.
