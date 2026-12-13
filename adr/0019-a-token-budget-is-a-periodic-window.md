# ADR-0019: A token budget is a periodic window, and the window's turnover is its only reset

- **Status:** accepted
- **Authority:** `internal/coord`
- **Enforced-by:** `internal/coord/coordtest.TestAWindowRollsAtItsBoundary`, which runs the rollover case every backend's contract run runs too
- **Measured:** a compare-and-swap per charge made every round in flight a contender for the company's record: 32 concurrent charges exhausted sixteen immediate retries in four runs of ten on the embedded broker, and with a jittered wait of 1 ms doubling to 32 ms between attempts, through a leaf link under `-race` 32 from one node still failed in 12 runs of 15 on one busy CPU and 64 from eight nodes in 18 runs of 30 on idle CPUs, one charge losing all sixteen attempts. With each node's charges on one scope coalesced into one write, decided in arrival order, 320 concurrent charges through each of three leaves all land, and with every node a leaf of its own and sixty-four charges in a closed loop on each no batch took more than ten attempts at any size up to 128 nodes, the head count every fleet key is bounded for (`internal/coord/kv`, casline.go). The longest window is a calendar month, 31 days and at most an hour of clock change, so a counter's record is kept 32 days past its last write.
- **Cost-when-tried:** the counter was one lifetime figure per scope, in a bucket with no age, cleared only by an operator's `crewlet budgets reset`. A budget meant as an allowance per month or per day stopped the company for good the first time it was spent, and came back only when somebody zeroed the counter by hand, on a date nobody chose; the bucket kept a record for every seat that had ever run. When the budget became `{day, week, month}`, a counter with no calendar could only hold each scope to its tightest ceiling (`engine.counterCeiling`), which never let a window's allowance come back: a company capped at three million a day was refused for the rest of the deployment the first day it spent three million.
- **Tag-status:** unreleased

## The decision

A token budget is a set of ceilings **per calendar window** — the day, the ISO
week from Monday and the calendar month, cut on the company's one clock
(ADR-0018) — and the fleet counts spend per window. `coord.Budgets` keeps
**one record per scope** holding **a slot per period**: the label of the
window it counts (`2026-09-23`, `2026-W39`, `2026-09`), what has been spent in
it and when the gate last turned a call away in it. A charge is admitted only
while every capped window of the company and of the seat has room, and it is
still one compare-and-swap per scope: org first, then the seat. A charge that
is refused is counted all the same — a round is charged once its reply is in,
so it has been billed by the time it is judged — and what the refusal stops is
what follows it.

**The roll is the reset.** A slot whose label is earlier than the charge's
window is rolled — label moved on, spend and refusal cleared — inside the same
compare-and-swap that counts the charge. There is no scheduled reset, no
`POST /budgets/reset` and no `crewlet budgets reset`: room is made by raising a
ceiling, or by the window turning over. A slot never rolls back, so a node
that cuts the earlier window after a peer has rolled the slot counts in the
window the counter is already on — and a read behind that slot answers the
later window with its spend, never the earlier one unspent, so no reader of the
counter is shown room the next charge would be refused.

**The calendar is the caller's, on the fleet's time.** The windows travel in on
every charge and every read (`coord.Windows`), as the ceilings do; the store
holds labels and spend and never reads a clock to decide which window a charge
belongs to. The caller cuts them at the latest edge of its reading of the
fleet's time (ADR-0203), held to `fleettime.WindowClockErr` (`coord.WindowsAt`),
so a window rolls at most twice that early and never late, whatever the
node's own clock reads. A window's end, which every node computes alike from
its label and zone, is waited on as a deadline judged at the earliest edge
(`coord.WindowEnd`): a hold on it lifts never early and at most twice that
late, so every node has rolled to the next window before any hold on the old
one lifts. A turn is charged in the windows current when each round is
charged; a detached executor in the windows it is collected in.

The counters live in `<prefix>_token_windows`, a bucket aged at
`coord.BudgetRetention` (32 days). Charging them is part of what running a seat
means under the seat-host protocol (ADR-0016), because two builds charging
different counters side by side would each see only their own share of the
company's spend, and every cap would bind late by what the other had spent.

## Why the obvious alternative is wrong

The obvious alternative is a SCHEDULED reset: keep one figure per scope and
zero it at midnight, on Monday and on the 1st. It needs a singleton to run it,
which moves on a lease and can miss a boundary while it moves; a reset that
runs a minute late lets a company spend a minute of tomorrow against today's
ceiling, and one that runs twice zeroes spend that already happened. And one
figure cannot answer for three windows at once — a charge on the 31st counts
toward that day, that week and that month, and the week outlives the month.
Carrying the window's label in the slot makes the roll a string comparison
inside a write that already happens, on whichever node charges next, with
nothing to schedule and nothing that can run twice.

The second is a counter per window, keyed by label. That is three records per
scope and three compare-and-swaps per charge, and a charge that fails partway
then leaves its round on as many as five of six keys rather than on one of
two, each a partial somebody has to reason about.

## What this does not decide

It does not decide how a refusal is surfaced to a seat, whether an exhausted
seat is parked, or how the windows are drawn on a dashboard — those are the
engine's and the API's, over the answers this contract gives.

It does not make the window a retention horizon for anything else, and it
does not make the counter a spend history: a counter knows the current window
of each period and nothing before it.
