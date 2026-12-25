# ADR-0020: A node's own day is a compacted domain, and every node writes only its own

- **Status:** accepted
- **Authority:** `internal/usage`
- **Enforced-by:**
  - `internal/usage.TestADepartedNodesSpendIsStillAnswered`, for the decision
  - `internal/usage.TestTheOwnerAndAPutBackNeverReplaceEachOther` and `internal/usage.TestThreeNodesPutOneHistoryBackOnce`, for the amendment on a lost day
  - `internal/usage.TestWhatANodeDoesCountsOnceWhateverBecameOfItsFile`, `internal/usage.TestANodeAndItsBackupCountTheRowsTheyShareOnce`, `internal/usage.TestNoTotalDependsOnTheClockAStartWasTakenBy` and `internal/store.TestACopyNeverPassesForTheFileThatRanLast`, for the amendment on a file's lives
- **Measured:** the stream holds one message per (node, company day, seat, schedule or person) for 181 days, so its size is a census rather than a rate: a three-node fleet of forty seats and twenty schedules is about 32 600 messages, and at a busy seat-day's ≈ 9.5 KiB (6.5 KiB of spend, turns and reads, and about 150 bytes for each of twenty MCP tools it called) that is about 320 MB against the 1 GiB default ceiling. A person's day is a handful of spend cells (well under 1 KiB) and only for the people who asked a question that day, so it moves neither figure. A seat-day's page reads are capped at 256 (page, via) entries, under 200 KiB with a full-length search query in every entry and under 1 MiB however those queries are spelled, and its tool calls at 512 (server, tool) entries, under 150 KiB at the longest names; with both at their caps a seat-day is still under 1 MiB, so no record approaches the largest the log takes (`statelog.MaxTransportRecordBytes`, the transport's 8 MiB message ceiling less what an append adds to a record).
- **Cost-when-tried:** spend, turn and read history was a query over `crewlet_events`, the NODE estate's own audit log, so every answer described the node that happened to serve it. A three-node fleet showed a third of its spend on whichever node the dashboard reached; a "90 days" chart was drawn over the thirty the audit log keeps, with the previous window silently empty at 30 and 90 days; and a node that left the fleet took its share of the company's history with it, so every window after its departure under-reported by exactly what it had spent.
- **Tag-status:** unreleased

## The decision

What each node's seats and schedules did each company day is a domain of the
state-log framework, `usage`, and a **compacted** one: stream
`CREWLET_USAGE_LOG`, one message per subject, a 181-day age bound. Its answer to
"who has to agree on it?" is *every node, and only the current value* — the
compacted-changelog answer of ADR-0014: one writer's current value, replayed
where it is read.

**The node is part of the subject**, and that is the whole design. A node can
only derive what its own event log holds, so each node publishes its own days
and nothing else: one record per (node, day, seat), per (node, day, schedule)
and per (node, day, person) — a human seat an auxiliary call spent for, which
has no agent id to be a seat's — re-derived from that node's records and
republished WHOLE every time it moves. Every object therefore has exactly one
node that derives it, and the reader sums across nodes. (Another node may only
repeat a day the log lost: the last amendment below.) An apply
REPLACES the object's rows under a monotone position guard. Every node's
applier writes every node's days into its replicated estate, so any node
answers for the fleet — including for a node that has gone, and a node that
joins later replays the days from the stream alone.

**A node's day is the rows it keeps.** A data node also writes the custody
batches of nodes without `data` (ADR-0025), and until a batch's claim settles
two data nodes can hold it — so a day counts only what its node keeps, and the
fleet's sum holds every row once. A turn's figures are read off the ONE record
that ends it, which states the whole turn — its reviews, its send-backs, every
segment's duration — because its other records reach the data nodes a custody
batch at a time, kept by whichever node won each claim, and a resumed turn
leaves its first segment on another node: summed from what each node held,
the turn was counted short on one node and nowhere on the rest. A turn whose
end states no tally (one resumed from a park a build before that record made)
counts nowhere. So a row changes only the day it falls on (spend, the days its
charges named; below), and a batch settled as kept changes those days, however
far back;
the node derives every such day again, except one older than its event log is
read back, which keeps the value it was last published at rather than be
replaced by a derivation of rows partly swept. A day derived again keeps the instants it
was first cut on, so a moved company clock never moves rows between days
already published, and no day — today and yesterday included — is ever
published below what the fleet holds of it: inside the read floor a day only
grows, so a smaller derivation proves the node's own log lost rows — a
restore, an emptied store, a parked turn's earliest records swept — rather
than that the day shrank, and what goes out is the derivation JOINED with the
fleet's record, every figure at the larger of the two, which on an ordinary
day is the derivation itself. `internal/usage`'s publisher says how. A row
falls on the day its record's `event_time` falls on, an instant stamped on the
clock of the node that emitted the event. Each tick finds today at the fleet's
time, cut at its latest edge as a budget window is (ADR-0019), so the day a
node publishes as today has begun by the day the budget counts in.

**Spend counts in the day it was charged.** A spend record (a phase, a
collected launch, an auxiliary record) names its tokens and calls per company
day its charges counted in, by the label the budget cut (`spend_days`), and
each share counts in that day whenever the record was written: a phase charged
either side of midnight counts in both, as its budget did, and a record that
names no day counts in none. A record names at most the longest budget
period's days plus one (`toolloop.MaxSpendDays`, 32 today); a phase charged
over more folds its oldest days into one entry on the newest of them, counted
by `crewlet.usage.spend_days.folded`, so only their split is lost. A call a
record names one day for is charged at the instant that day was cut on.

**The horizon is the applier's.** A record for day D deletes every row older
than D minus 181 days in the transaction that writes D, which is a pure function
of the record — so the history ages out identically on every node and nothing
but the applier ever writes the replicated estate (ADR-0002).

## Why the obvious alternative is wrong

The obvious alternative is to ask every node at query time — scatter the spend
query and sum the answers. It is the right shape for turn-level DETAIL, where a
missing node can be named, but for aggregates it has no answer to the case this
exists for: a node that has left cannot be asked, so its history is simply gone,
and the ninety-day comparison is only as long as the shortest audit log in the
fleet. It also costs every chart a round trip to every node.

The second is a strictly ordered, arbitrated domain holding one row per
(day, seat) that every node adds its deltas into. That puts N writers on one
subject for every seat that ran on more than one node, makes a lost or repeated
delta a permanent miscount, and turns the stream into a history nobody needs —
the only value anybody reads is the current total, which a compacted subject
holds by construction.

The third is a fleet-singleton duty that reads everyone's spend and publishes
it. No node can read another's event log, so there is nothing for it to read.

## What this does not decide

It does not decide which answers are served from these rows or what shapes they
take — those are the API's, over the rows this domain writes. It does not carry
turn-level detail: which turn spent what is answered from each node's own
event log, which is a different mechanism with a different retention.

## Amendment — a node without `data` publishes no day

ADR-0025 left a node without `data` no event log and no state log, so every
"every node" above reads "every data node", on both sides: each data node
publishes its own days and applies every data node's, and a node without
`data` publishes none. Its seats' spend is counted in the day of the data node
that keeps its events in custody — which is what **A node's day is the rows it
keeps** above already decides, so the node a subject names is the node that
kept the events, not necessarily the node whose seat spent them. Nothing else
here moves: one node deriving each object, and a reader summing across the
nodes that have days.

## Amendment: a node's day meters outlive the horizon

ADR-0190 adds one record kind, `meters`, per (node, day), whose rows the
horizon leaves in place: the usage totals are their sum. Every other row still
goes at 181 days, and one node deriving each object and a reader summing across
nodes hold for it as for every other kind.

## Amendment: a day the log lost is put back by any node that still holds it

A log restored from an older copy, or rebuilt, lost days that are in the nodes'
rows alone. The node a day belongs to may be gone, or its event log may no longer
reach the day, and a node that adopts a peer's snapshot replaces its rows with
that peer's. So a node keeps, in its own file, the records of ANY node's days that
its rows hold and the log lost, before a record of the new generation or a
snapshot can replace them, and publishes them again. It derives nothing: it repeats
what was on the log.

Two nodes can now write one object, so **every publish is arbitrated**: it is
conditional on the object's last record on the log, and its content is the join
with what that record holds, so neither writer takes the other's figures away
whichever comes first. The condition is read off the log each time and never taken
from a row's version, which is a position in a number space a restored log counts
through again. The alternative, carrying the days into the adopted snapshot, leaves
them on one node: two nodes would answer differently for one day, and that node's
disk would be the only copy.

## Amendment: the node in a subject is one life of its file

A join takes the larger of every figure, which is right only while the node's event
log holds every row the fleet's record counted. A file restored from a backup, or
started empty, does not: its new rows, added to the days it published before, counted
for nothing until they passed what it had lost. A file under another node id had the
opposite fault: its old rows were published a second time under the new id.

So the node a subject names is one **life** of the node's file: the node's id and a
random part, which no node id can spell. A row counts in the life it was written in, for
good, and the reader's sum over nodes is a sum over lives without knowing it. A life too
many costs a second row for a day and moves no total, so every doubt begins one.

A life goes on only where the file proves it is the one that ran last: a random number,
new at each start and after each copy of the file, stands in it and beside it, where no
backup takes it. Anything else, another node id included, begins a life at that very
start. A whole volume put back brings both numbers, so the log is asked as well: a node
whose newest record carries a higher **edition** than its file, which raises its own on
disk before every publish, or whose newest record can no longer be read, begins one too.
That answer comes after rows are written, so a row says which START wrote it. A copy
settles the starts it holds, because the file and what the copy becomes cannot ask each
other.

Which rows a life has is asked of the rows, never of a clock: one start days off counted
days twice, for good, since a join never lowers a figure.

The alternatives each lose one end. Leaving a day whole to the old life hides what the
node does in it since; cutting the days at an instant cannot place a charge, which counts
by the day it names; giving every start a life of its own needs no proof and no check, but
splits the day at each ordinary restart; and adding the new rows to the fleet's figures needs to know which
of them the record already counted, which is what the lost rows would have said.
