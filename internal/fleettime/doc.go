// Package fleettime is the fleet's time as one node can read it, and the
// stamps an instant takes whose TYPE is the promise it keeps (ADR-0203).
//
// # The rule
//
// A node reads the fleet's time as an interval: its own clock less the offset
// its beat last measured (ADR-0201), the measure's error `within` either side.
// An instant another node judges is STAMPED at the interval's latest edge, and
// one another node stamped is JUDGED at its earliest, so a window L is honoured
// between two measured nodes for [L, L + 2(w_stamp + w_judge)] of true time
// and no token carries the stamper's error. Unmeasured, or past
// objstore.AssumedClockSkew (or a tighter cap a window asks,
// [Clock.WithinAtMost]), both edges are this node's own clock: early or late
// by two raw clocks' difference, confined to the first beats after a boot and
// a register outage.
//
// A Clock reads afresh at every stamp and judgement. One decision asked
// several times reads once: [Clock.Pinned] fixes a Clock at one reading, so a
// later check never finds stale what an earlier one admitted.
//
// # Converting at receipt
//
// An instant from outside the engine (a vendor's guess at when a grant
// applies, an end an agent picks) enters on ONE node, which measures what is
// left of it on one reading of its own clock, d = t − now, and mints
// [Clock.DeadlineIn](d) on that same reading, held to [WindowClockErr] (an
// act it dates in the past, d = now − t, mints [Clock.ProvedAgo](d); one other
// nodes order theirs against mints [Clock.HappenedBy](t), which takes no d). It
// travels as that Deadline wherever the record carrying it has no store stamp
// of the write being judged (ADR-0203; one with such a stamp carries d and is
// judged on the store's clock, ADR-0210). So it is never early relative to the
// receiving node's reading at receipt, and at most 4·WindowClockErr late. The
// receiver's own skew against whoever stated t is inherent to reading an
// outside instant, as checking it against now already is. An instant that
// only shapes what a person sees is not converted ([Local instants]).
//
// # Local instants
//
// An instant that only shapes what a person sees (a snooze, a do-not-disturb
// end, the end an operator announces on a notice), or one a node reads and
// judges itself without storing it or handing it on, holds no other node to a
// promise, so it stays a time.Time, judged on whatever clock its read takes,
// this node's own included. Its field or reading says so with a
// `//fleettime:local` comment, its reason on the same line or the one above.
// That is a convention today;
// the rule is that every instant a record field holds is one of the stamps
// below, a field the store's clock stamps (ADR-0210), or so marked.
//
// # Five promises, five types
//
// Which edge stamps and which judges is a promise to one side, and getting it
// backwards is silent: the code compiles and a deadline ends early on a node
// whose clock runs ahead. So the edges never leave this package; an instant
// leaves only as one of five stamps, each minting and judging on the edges its
// promise needs, and none converts to another or compares with a raw time:
//
//   - [Deadline] promises its HOLDER at least L, never early: stamped at the
//     latest ([Clock.DeadlineIn]), passed only once the earliest reaches it
//     ([Deadline.Passed]). A session's absolute and idle deadlines, a token's
//     or a ticket's expiry, a sign-in's state.
//   - [Lapse] promises its GRANTOR at most L, never late: stamped at the
//     earliest ([Clock.LapseIn]), passed once the latest reaches it
//     ([Lapse.Passed]). What the grantor must stop honouring by a bound,
//     such as a step-up proof's window ([Proved.Lapse]) or a seat grant's
//     expiry.
//   - [Started] counts an age for its holder, never early: stamped at the
//     latest ([Clock.Started]), aged from the earliest ([Started.Older]), and
//     refused as not yet stamped only past the latest ([Started.Ahead]). A
//     check's claim a sweep must not end early; a sign-in a lifetime counts
//     from ([Started.Deadline]); an event's instant, which a node mints
//     without waiting and reports measured or not ([Clock.StartedMeasured]).
//   - [Proved] counts an age for its grantor, never late: stamped at the
//     earliest ([Clock.Proved]), fresh only while the latest is within the
//     window ([Proved.Fresh]). A backup's copy, which the trim must not
//     count fresh late.
//   - [Happened] orders an event for anyone, never wrongly after: stamped at
//     the latest on a measure held to [WindowClockErr] ([Clock.Happened]),
//     after another only when its earliest possible instant is past the
//     other's latest ([Happened.SurelyAfter]). Its mint WAITS for such a
//     measure, which the source signals ([Clock.WithMeasured]), rather than
//     stamp an unmeasured clock; a process with no fleet to measure against
//     (New with no offset) stamps its own clock. A login's install record.
//
// # Zero values fail closed
//
// A zero [Clock] (one not made by [New]) panics on first use, naming New: a
// clock nobody built is a wiring fault, and reading it as the wall clock would
// silently drop the fleet's correction. A zero [Deadline] and a zero [Lapse]
// have PASSED; a zero [Started] is never [Started.Older] (a missing start ends
// nothing early); a zero [Proved] is never [Proved.Fresh]; a zero [Happened]
// orders against nothing. Each type's IsZero
// is its time's, so a field tagged `omitzero` is omitted exactly as a
// time.Time was.
//
// # The doors
//
// An instant crosses the type boundary only at a door a reader can find, and
// a door that names a marker only inside a function carrying it (a gate,
// doors_test.go, refuses any other caller):
//
//   - Shown, on each type: the instant for display, a log line, or an encoding
//     (a signed string's Unix seconds, a row's column). What it answers is
//     never judged against a clock.
//   - StoredDeadline, StoredLapse, StoredStarted and StoredHappened: a stamp
//     a decoder read back from its own column, string or token. The
//     enclosing function carries a `//fleettime:decode` marker, so a rebuilt
//     stamp is never minted anywhere but where its own encoding is read.
//   - Clock.CalendarAt and CalendarDeadline: a calendar window (a token
//     budget's day, week or month, ADR-0019) is cut at the latest edge, and
//     its end, a boundary every node computes alike from the window's label
//     and zone and so no clock's reading, waits as a Deadline judged at the
//     earliest. The latest-edge cut and the earliest-edge deadline bracket
//     each other, so every node has rolled to the new window before any hold
//     on the old one lifts. The enclosing function carries a
//     `//fleettime:calendar` marker.
//   - JSON: each type marshals and unmarshals byte for byte as time.Time does,
//     so a record or a wire body keeps its bytes across the retype. A Lapse
//     does in YAML too, so a company document that holds one keeps its
//     bytes as well.
//   - Started.Age: the least time since a start, a duration read at the
//     earliest edge, for a record or a window its holder keeps.
//   - Proved.Age: the most time since a proof, read at the latest edge, for a
//     refusal's words or an alarm.
//   - Deadline.Until: the least time left before a deadline, read at the
//     earliest edge, for a local timer or a context that must not end first,
//     or a header's max-age that must not outlive this node's Passed.
//   - Deadline.Past: the least time since a deadline passed, read at the
//     earliest edge, for an alarm over what was due by then.
//   - Lapse.Until: the most time left before a lapse, read at the latest
//     edge, for a local timer that must fire no later than it passes.
//   - Clock.DeadlinesPassedBy and Clock.LapsesPassedBy: a query's bound for a
//     column of one polarity, which a store compares where Passed cannot run.
//     Each is the edge its type's Passed judges at, so a row is selected
//     exactly when its stamp would read as passed.
//   - Clock.StartsAgedAt: the same for a column of starts, the earliest edge
//     [Started.Older] ages at, so a sweep or a history's horizon counted back
//     from it drops a row only once it is surely past.
//   - Clock.AskedAt: one reading's two edges for a read pinned across nodes,
//     its horizon counted back from the earliest and its newest rows capped
//     at the latest, so neither end hides a row early.
//   - Clock.NumberPast: a counter's next number, which no node reads as an
//     instant again and only ever compares with another of the counter's.
//   - Clock.Outside: one reading to take or refuse an instant somebody outside
//     dates on their own clock, a token's issuer say, which is judged once and
//     never handed on: gone by at the earliest edge, still to come at the latest,
//     and whether a measure bounded either.
//
// # What is deliberately absent
//
// No Sub or Add, and no Before or After but on a start, between two lapses
// or between two proofs: two stamps compare only through a method naming both types
// ([Deadline.Sooner], [Deadline.Later], [Lapse.Sooner], [Lapse.After],
// [Started.Deadline], [Proved.Lapse], [Started.After], [Started.Before],
// [Started.SurelyAfter], [Proved.After], [Happened.SurelyAfter],
// [Happened.Later]), which reads no clock, and a stamp
// judges only against a [Clock]. A raw time.Time edge is not exported either,
// but the calendar's cut behind its marker: a caller that needs one is a judge
// this package does not yet name, and gets a method here rather than an escape.
package fleettime
