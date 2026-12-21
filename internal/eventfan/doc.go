// Package eventfan answers the fleet's turn-level history by asking every data
// node its own event store at query time, and says which nodes answered.
//
// # Why this is a scatter and not a table (ADR-0021)
//
// Every event is written ONCE, to the event store of the node that published
// it: the publish listener is inline on the publishing node and there is no
// consumer group behind it, so no two nodes ever write one row of their own
// (see internal/observe). A node without `data` keeps no store, and hands its
// events to ONE data node in custody batches instead — one, once the fleet has
// settled which, and for the moments before that possibly two (below). That is
// what makes the audit log cheap and exact — and it is also why a read of it
// answered for ONE node. A three-node fleet's turn
// list was a third of the company's turns on whichever node the dashboard
// reached; a turn resumed on another node after a restart showed half its
// phases; a trace whose inbound webhook landed on node B and whose agent work
// ran on node A was two unrelated half-traces on two screens.
//
// Replicating the detail would put every prompt and every response of every
// phase on every data node's disk — the one table in the deployment whose size
// is a function of how much the company talks — to answer a question that is
// asked a few times a minute. So the question travels instead: a read is
// scattered to every live DATA node on [topics.ObserveRead] over the queue's
// EPHEMERAL verbs ([queue.EventQueue.Ask] and Serve — no stream, no consumer,
// no record, since a read of the event log that wrote an event would grow the
// log every time somebody looked at it), every one answers from its own store,
// and the asker merges. A node without `data` holds no store to answer from, so
// it is never asked: what it published is answered for by the data node that
// keeps it. It still ASKS, because the turns it runs read history (a seat's
// pauses, a meet's words), through a [Fleet] with no local part
// (internal/engine's armHistory): the roster a Fleet is handed is the data
// nodes, and an asker without `data` is never on it nor named in a coverage,
// since no answer is read from it. Aggregates —
// spend, turn counts, page reads — are the other mechanism and live in the
// replicated `usage` domain (ADR-0020); this package is only the detail, and
// only the detail a node still holds.
//
// The scatter ends when every node the roster NAMES has answered, never at a
// count of replies: every node serves, including one the roster does not hold
// (a draining node gives its presence back first and serves until it stops), so
// a count would end on an answer from outside the roster and drop a named one.
//
// # A gone node's detail is gone
//
// This is the cost the decision accepts, and it is stated on every answer
// rather than hidden: a node that has left the fleet, or that did not answer
// inside [FleetReadBudget], is NAMED in the answer's [Coverage], and the answer
// is complete only when every live data node answered. A short answer that did
// not say so would be indistinguishable from a quiet company.
//
// # The merges are exact, and each says why
//
// The merges are pure functions over values ([MergeListing], [MergeSeries],
// [MergeTurnShares], [MergeOutcomes], [MergeSpend], [FirstFound]), and they
// rest on each node's store being disjoint from every other's — which every row
// of a node's own is, and a stateless node's row is once its custody batch is
// settled. A batch whose claim failed is written by a second keeper before the
// first has learned it is not its own, so until the first settles it — a pass
// a minute, and for as long as that node cannot reach coordination — two logs
// hold the same rows. A merge that unions rows holds such a row once by its
// identity, `(time, id)`: a listing, a trace's or a turn's rows, the spend
// records. A merge that ADDS — the axis's bars, totals, failed share and
// facets, a trace's and a turn's total, a page of turns' sums, the outcome
// counts — adds parts that each COUNT WHAT THEIR NODE KEEPS and NAME the rows
// it holds of a batch it has not settled, by identity and with what each count
// adds them in by ([store.UnsettledRow]); when any node named one, every node
// is asked which of them it keeps ([QuestionKept]), and the merge adds each
// named row once — unless a node that keeps it, and did not name it, counted
// it already ([Counted], [once]). One shape and one resolution for every
// count, because what makes a row unsettled is a property of the row, never of
// the question that met it. Each merge is otherwise exact for a reason it
// states:
// a keyset page is merged k-way on (time, id) and cut at the newest position
// any FULL page stopped at, a histogram's bars are summed over one pinned
// window that every node cuts alike — the partial bar a window the history
// clips begins with is dropped after the sum — a turn's
// aggregate is re-folded from
// each node's partial with the SQL's own aggregates, the integrations' outcome
// counts are summed over a window whose both edges the asker named, and a
// list of turns is TWO
// scatters — the candidates, then every node's share of exactly those turns,
// because the node a turn was selected on is not always the only node that
// holds it — paged where a node's page lists each turn, since a cursor can
// resume only from there ([Fleet.Turns]).
//
// # A count is asked over a window, never taken from a page
//
// A page of the newest rows spans whatever it spans, so a number derived from
// one is a count over a stretch of time nobody named — and stated beside a
// window the answer DOES name, it reads as that window's. The integrations
// answer did exactly that with what became of its deliveries, until the
// outcome counts became a question of their own ([Fleet.NotificationOutcomes]):
// every node counts `[since, at)` from its own store, grouped in SQL, and the
// asker sums — each node the rows it keeps, and the asker each row a custody
// batch still in flight puts on two nodes once.
//
// # Every question is asked at one reading
//
// Exact for disjoint stores, and only if every store answers the same
// question — and every one of these is floored at the thirty-day history
// horizon, which is a function of WHEN it is asked. So the asker reads its
// [Fleet.FleetTime] once per question — to the microsecond, the store's own
// resolution, or the floor a statement applies and the window the asker pins
// are two edges a tick apart — and sends both edges with it: every node
// floors at the earliest, so no row inside the history is hidden, and caps a
// window at the latest, so none stamped by then is (ADR-0203). One node's
// part of an answer is read at that one pair throughout (see parts.go), so a
// count is never floored a moment later than the rows it counts. Floored at
// each node's own clock, a merged answer was a union of horizons, and a node
// that answered a second late dropped that second's rows from an axis the
// answer said covered them. A node refuses a question missing an edge it
// reads, and a node on another protocol version refuses every question by
// version and is named in the coverage ([Protocol]): none answers as of its
// own clock.
//
// # Nothing above this package may read one node and call it the fleet
//
// internal/api/queries declares the interface it reads history through, and
// every method on it returns a [Coverage] beside its answer. A bare
// [store.EventLog] does not satisfy it, so a read that quietly answers for one
// node does not compile.
package eventfan
