// Package usage is what each node's seats, schedules and people did each
// company day — and who read the repositories a unit keeps to itself —
// replicated to every data node: the state-log framework's one COMPACTED domain.
//
// # The question it answers, and who has to agree on it
//
// "How much did this company spend last month, and on what" was answered from
// `crewlet_events`, the node estate's audit log. That log is this node's
// alone, so every such answer described the node that happened to answer it: a
// three-node fleet showed a third of its spend on whichever node the dashboard
// reached, a ninety-day window drew thirty days of data (the audit log's own
// horizon), and a node that left the fleet took its history with it.
//
// Every node has to agree on a node's day, and only its CURRENT value matters —
// which is ADR-0014's fourth answer, a compacted changelog. Each data node
// derives its own day from its own event log ([store.DB.UsageForDay]), folds it
// into one record per (node, day, seat), per (node, day, schedule), per
// (node, day, person) and per (node, day, unit repository read), and publishes
// the record whole — signed, as every
// state-log record is (ADR-0031) — and every data node's applier writes it into
// the replicated estate. ADR-0020 is the decision.
//
// A NODE WITHOUT `data` PUBLISHES NOTHING, because it keeps no event log to
// derive a day from: its events are written by a data node that keeps them in
// custody (internal/observe, ADR-0025), so its seats' spend is counted in that
// keeper's day, under the keeper's node id — and in no other data node's, since
// the custody claim gives each batch exactly one keeper.
//
// # A day is the rows a node KEEPS, and every day those change is published
//
// The claim decides the keeper only after a batch is written, so until it
// settles two data nodes can hold one batch's rows. A day therefore counts the
// rows its node keeps and never a batch in flight ([store.DB.UsageForDay]) —
// counted on both nodes, every reader summing the fleet would bill the batch
// twice, and once the losing copy was deleted the double count would stay in
// the history of any day nobody derived again. Every count of a day is read
// off rows inside it — a turn's off the one record that ends it, which states
// the whole turn (internal/events/types' TurnTally), and a turn whose end
// states none counts nowhere — so settled as kept, a batch's rows count on the
// days they fall on and on no other, which can be days back; the settle marks
// the oldest in its own transaction and the [Publisher] derives every day from
// it again, never one older than the event log is read back
// ([store.EventHistory]), whose rows may already be swept. A day derived again keeps the instants it was first
// cut on, whatever the company's clock does since, and NO day — today and
// yesterday included — is ever published below what the fleet already holds
// of it: what goes out is the derivation joined with the fleet's record, the
// larger of the two in every figure ([Join]), because inside the read floor a
// day only grows and a smaller derivation means this node's log lost rows that
// record counted (a restore, an emptied store, a turn whose earliest records
// were swept), not that the day shrank. What the publisher
// still owes on its own account — the day before the newest it fingerprinted,
// or an older one it could not settle — is a watermark in the node's store,
// which its next start derives every day from again: the day a node stopped
// in reaches the fleet when it comes back inside that read floor, a day older
// than the dispatch ledger's retention without its schedules. And an orderly
// stop flushes today and yesterday once more, after every writer of a usage
// row (the custody keeper among them) has stopped, so a node stopped and never
// started again leaves its last day whole; one that crashed and never returns
// loses up to a tick of it.
//
// # A day the log lost is put back by whichever node still holds it
//
// A usage log restored from an older copy lost days that only some node's rows hold.
// That node keeps them in its own file before its rows are replaced (owed.go) and
// publishes them again, of any node's days (putback.go). So a day can have two
// writers, and every publish is conditional on the object's last record and joined
// with it ([Publisher.append]).
//
// # A node's file has lives
//
// The join above holds only while this node's event log has every row the fleet's record
// counted. A file restored from a backup, or started empty, does not: its new rows would
// count for nothing until they passed what it lost. And a file under another node id would
// count its old rows a second time, since a reader sums the nodes.
//
// So the node a subject names is one LIFE of the node's file ([store.UsageLife]): the node's
// id, and from the second life on the id and a random part. A row counts in the life that
// wrote it, for good; a day with rows of two is derived and published once for each. The
// older lives' days stay this node's to derive, since what they had not published yet is in
// this file alone. Splitting by the row, not by the day or the instant, gets both ends right:
// a day left whole to the old life hides what the node does in it since, and an instant can't
// cut a charge, which counts by the day it names. life.go says when one begins.
//
// # Why the node is part of the identity
//
// A node can only derive what its own log holds. Putting the node in the
// subject makes each object single-writer — nothing to arbitrate, no merge at
// write time — and leaves the merge to the reader, which sums across nodes. A
// seat that moved at noon is two rows for that day, and both are true.
//
// # And what names the seat, the schedule and the person
//
// Their IDENTITIES, never their names, because a day is kept for half a year
// and a name is prose somebody retypes: a seat by its agent id — derived from
// its handle (ADR-0013) — a schedule by its scope's identity (`scope_type`,
// `scope_id`) and its name within that scope, the key the dispatch ledger
// keys a fire on, and a person by the HANDLE of the human seat their spend was
// charged to — the seat the request's principal holds ([iam.RecordOwner]),
// immutable like every handle, since a human seat derives no agent id. It is
// NOT the identity estate's person id: a day records which seat spent, and the
// person holding that seat is the directory's answer, which moves when
// somebody is moved to another seat. A principal bound to no seat charges the
// company's day alone and no person's. A seat's handle rides its record as a
// LABEL only, for a seat the organisation no longer holds; a reader resolves
// a seat's id to its handle. A day derived again once the seat has left the
// chart keeps the handle the fleet's record already states wherever its own
// rows name nobody ([Join]).
//
// # What a record holds
//
// A seat-day: its spend by (phase, worker, model, provider key) with the cache
// counts, its ended turns (count, failed, reviewed, first-pass, send-backs and
// a mergeable duration [Hist]), and the pages it read — capped at
// [ReadsPerSeatDay] with the remainder counted. A schedule-day: every fire the
// node's scheduler recorded, with the tick it stands for, and every fire of the
// schedule a seat on the node did not run because a later fire ran in its
// place, filed on the day the node recorded that ([ScheduleRuns] joins the two
// by trace). A person-day: what auxiliary calls
// spent for a human seat — a question answered on the operator surface — by
// the same cells, and nothing else, since a
// person has no agent id, no turns and no reads ([KindPerson]). A
// repository-day: every credential and seat that read a `visibility: unit`
// repository's contents on the node that served them — a git fetch that
// carried a pack, a code tool's answer, which that node records a reader's
// reads of a flush at a time (types.CodeFetched, internal/gitlet/readaudit) —
// with how often and how many bytes, capped at [ReadersPerRepoDay] with the
// remainder counted ([KindRepoRead]). A record is always the cumulative value; an
// apply REPLACES under a monotone position guard, so a republished day is
// harmless and a replayed older one a no-op.
//
// A seat-day also carries its turns' calls to each MCP server's tool (read off
// the tally each turn's end states, capped at [ToolsPerSeatDay]) and its code
// day, [Record.Code]: the changes it opened, the reviews it gave, and, counted
// on the OWNER of the change, the findings, failed checks and queue ejections
// of its changes, each once by its id. The code day is written only where it
// counts something, so a day with none stays the base format every build
// applies, and a day with failed checks or ejections is retained by an older
// build rather than applied without them. A person's record is published at
// once, like a seat's and a schedule's, every [FlushInterval] when a cheap
// fingerprint moves; an unresolved publish is sent again, while a refusal no
// retry changes (a record too large, a full log) is logged once per object
// and skipped until it changes.
//
// # The totals: a node's day as its meters (ADR-0190)
//
// Each publish of a day also sends one [KindMeters] record for the node's whole
// day ([Meters]): the sum of its seat and person records as published, each
// joined with the fleet's, plus what the fleet holds of every seat and person
// the derivation lost whole, so a log that lost rows still adds what it holds:
// ended turns, busy time, input and output tokens, MCP tool calls counted
// before a seat-day's entries are capped, and each agent's working time. It is
// itself joined with the fleet's meters, and the apply replaces the node-day's
// rows in `usage_meter_days` and `usage_meter_agent_days` under the head row's
// version. The horizon never sweeps those tables, so [MeterTotals], their sum,
// only grows. The record names its kind and its fields: a build that does not
// read one retains it, so no copy's rows depend on which build swept a
// day. A day that counted nothing publishes none.
//
// # Busy time as it passes (ADR-0202)
//
// A seat-day's busy time is the part of each turn segment's span inside the
// day, read off the segment's own completion, not the turn's tally: a segment
// crossing midnight counts on both days, and a turn's days sum to its tally
// once it ends. A segment the node still runs ([PublisherDeps.Segments]) counts
// from its start to the tick, and a day it overlaps is derived every tick, so
// a long turn's seconds reach the totals as they pass.
//
// # Working time, per agent (ADR-0207)
//
// A seat-day's working time, which the totals' `busy_seconds` counts, is its
// turns' wall time less what their runs waited on a person: each completion
// states the park before its segment ([types.TurnPark]), so its stretch runs
// from that park's start to the segment's end, the executor's box run
// included, and a park still running is counted by the node holding its seat
// ([PublisherDeps.Parked]). It rides the seat's record ([Turns.WorkingMS]) and,
// per agent, the node-day's meters ([Meters.Agents]), which the horizon never
// sweeps, so each agent's total only grows, and a seat removed keeps its own.
//
// # Reading a window, a page at a time
//
// The reads a window grows ([Spend], [SeatTurns], [PersonSpend], [SeatDays],
// [PageReads]) are each the first page of a paged read asked with no budget,
// and a peer answers the same read a page at a time ([Fill]); a repository's
// readers ([RepoReadsPage]) are paged by their caller, a reader at a time. A
// page pays for its own rows: the read walks its window one leading key at a
// time — a company day, a page id, a principal kind — each by a statement that
// seeks the key and the place inside it the page resumes at, and streams in the
// read's order, so a page stops reading where it ends.
//
// Measured with BenchmarkAUsageWindowInPages (ninety days, three nodes, 120
// seats with six spend cells and four page reads a day — 194 400 spend rows —
// on a four-vCPU 2.8 GHz Xeon), each read whole and walked at the routed
// page's budget of 2 MiB:
//
//	             one statement a window          one statement a key
//	spend        whole 4.6 s, 19 pages 11.6 s    whole 3.5 s, 19 pages 4.0 s
//	page reads   whole 2.9 s, 16 pages  7.0 s    whole 3.0 s, 16 pages 4.1 s
//	seat days    whole 1.0 s,  4 pages  1.3 s    whole 1.0 s,  4 pages 1.0 s
//
// The whole spend read got faster as well: its heads are read once a day and
// joined in memory, where the one statement probed the head table once a
// spend cell and sorted the window. What a page still costs beyond the whole
// read is the encoding it measures each row by — which the wire then carries
// rather than encoding the row again ([Page.AppendJSON]).
//
// # What it deliberately is not
//
// Not turn-level detail. A day's row cannot say which turn spent what, and
// the questions that need one turn — a trace, a phase, an event — are answered
// by asking every data node's own event log at query time, which is a
// different mechanism with a different retention.
//
// Not swept. The horizon ([History]) is applied by the applier from the
// record's own day, so the rows leave on every data node in the same
// transaction that writes the day that makes them old, and nothing but the
// applier writes the replicated estate. A node-day's meters never leave.
package usage
