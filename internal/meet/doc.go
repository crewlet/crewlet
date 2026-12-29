// Package meet keeps the record of a meet: a live exchange between agent
// seats about one piece of work, which a seat calls and its colleagues join in
// their own runs. A meet is the only path agents' words take to each other
// (ADR-0216).
//
// # The record authorizes and counts; it never carries
//
// A [Meet] says who was called, who is in it and in which run, who could not
// be or left and why, how far its messages have counted against the budget,
// which message is its outcome and who is done with it, and how it closed. It is
// what the node holding each seat reads to decide whether a message reaches that
// seat's run, and what a person reads afterwards to see who took part.
//
// It holds NO WORDS but its title ([Meet.Summary], at most [MaxSummaryRunes],
// redacted before it is written), which every list of meets needs and which a
// title is short enough to carry. Every message, the outcome among them, travels
// on the events (internal/events/types' meet.go): as written on the wake that
// hands it to a seat, redacted on the audit row people read. A record holding the
// words would be a second transcript, read by every node that decides a delivery,
// kept for the retention, and one more place a secret said in a meet survives.
//
// # Nothing is queued for a seat that cannot join
//
// A message reaches a seat's run that is in the meet, or starts a turn where
// the seat has room; otherwise it is not delivered, the seat is recorded
// declined or left with a [Reason], and the sender is told. There is no
// backlog of meet messages anywhere: a message held for a seat that is paused,
// out of budget or at capacity would arrive after the exchange it belonged to
// had moved on, and be answered out of order.
//
// Nor is anything queued for a seat still called, whose start may never bring it
// in: as it joins, the start tells it how far the meet had got
// ([Participant.Since]), and it reads what was said meanwhile in the meet.
//
// # The whole company agrees on it now
//
// The record lives in the fleet's coordination store ([coord.Meets]), because
// its seats are on different nodes and each node decides deliveries from it at
// the moment they happen. A node's own
// database would answer "no such meet" to the node that did not write it, and
// a replicated log would answer late. Every write is a compare-and-swap on
// the record's revision, asked again on a conflict, so two seats moving at
// once lose neither move.
//
// # A transition returns the record and its row
//
// Each change is a pure function of the record that returns the changed
// record and the one audit row to publish: [Open], which makes the record
// with every named seat called, then [Meet.Join], [Meet.Decline],
// [Meet.Leave], [Meet.SayDone], [Meet.Close] and [Meet.PostOutcome].
// [Meet.Send] returns the new seq, and the caller builds the message's row
// with [MessageSent], which carries the words the record never holds; so does
// [Meet.Steer], with [Meet.PersonMessageSent]. So a
// writer cannot change the record without the row that says so, nor publish a
// row for a change that did not land. The usage, but for the changes whose word
// is owed (below), is: run the transition inside
// [Store.Update]'s apply (or on [Open]'s value before [Store.Create]), keep
// the row in the closure, and publish it once the write returns nil. The store
// publishes nothing. The two wakes are built off the record too
// ([Meet.Message], [Meet.Start]), so whichever node sends one, a turn it
// starts continues the caller's conversation and item, or its own session's
// ([Participant.Session]), and works for whom the caller does.
//
// A transition that would change nothing answers [ErrNoChange] (leaving a meet
// already left, closing one already closed): Update writes nothing and the
// caller publishes nothing. That is what makes the hold guard, the router's
// stale-delivery rules and an idle close safe to race one another.
//
// # A meet ends together
//
// NOBODY IN A MEET CAN SEE WHAT ANOTHER IS STILL AT, so none of them is asked to
// judge that it is over. One that thinks it is puts the outcome, a message to
// everyone ([types.MeetKindOutcome]) that says it is done itself, and each of the
// rest says whether it is too ([Meet.DoneSaid]) or what is missing
// ([types.MeetKindMissing]), which leaves the meet going on. The record closes in the
// write that leaves everybody still in it done ([Meet.Settled]), whichever it is: the
// last one's word, a message that answers what it was asked, or the leaving of the one
// it waited for. A member whose run ended holds up nobody.
//
//   - DONE IS WITH ONE OUTCOME: another one asks everybody again. It is also with all
//     that asked it anything, so what is said to the outcome's writer has it say again
//     that the outcome stands, put another, or answer ([Meet.IsDone]).
//   - ONE OUTCOME STANDS AT A TIME, and only its writer puts another while it is in the
//     meet ([ErrOutcomeStands]): two in turn would each ask everybody again. The
//     first is not counted against the budget, so a meet always has room for one.
//   - NOBODY IS HELD BY A MEMBER THAT DOES NOT ANSWER: any of them closes it on the
//     outcome that stands ([Meet.CloseNow]), and the record names who was not done
//     with it ([Meet.NotDone]). It takes an outcome, so that they were asked.
//   - NOBODY ENDS IT OVER WORDS IT WAS NOT HANDED: an outcome, a done and a close over
//     something said to their sender since are held once ([Meet.HoldUnread]).
//   - THE MEET NEVER WAITS FOR ONE THAT DOES NOT KNOW: whoever is done has nothing left
//     to say, so of the members who are not, the last to wait is refused ([ErrAwaited]),
//     and where all of them wait already they are told so ([WordAwaited]). That is why
//     one that was done leaves a meet that goes on unsaid ([Meet.LeaveSaid]).
//
// Who posts the outcome where the work lives is read off the record too
// ([Meet.Poster]): its writer, or, once that one has left, the first still in it.
//
// # A word is owed until it is sent
//
// A change the rest of the meet must hear (somebody out, a run in a fresh session,
// whom it waits for, the close) owes them the engine's word of it in the same write:
// [Meet.SendSaid], [Meet.DoneSaid], [Meet.LeaveSaid], [Meet.DeclineSaid],
// [Meet.FreshSessionSaid] and [Meet.CloseSaid] number the word
// and put it on [Meet.Unsent], with whom it is for and whether its rows are out, and
// [Meet.Told] takes it off, by its number, as it is sent. So a word outlives the
// process that wrote the change, and a write whose answer was lost: any node sends
// what the record owes, a copy being the same delivery and the same row
// (internal/engine). A full list lets go a word about a fresh session, then one a
// newer word says again: never anybody's only word that they are out, nor the close.
// The words themselves are read off the record, which holds none. A build older than
// [Meet.Unsent] drops what is owed when it writes the record, and a word is then lost
// as it was before.
//
// # A run of the caller's seat is a participant too
//
// A call may name runs of the caller's own seat beside its colleagues
// ([Participant.Run], by turn id): a seat's runs talk to each other in a
// meet as seats do. Every participant is named by its key
// ([Participant.Key]): a seat's handle, or `<seat>/<turn id>` for a run, which
// no handle can be, since a handle holds no "/". A run joins in its own run,
// is never started and never claimed, and says whether it is done as any other. Its
// turn id, not a launch's, keys it, because a run resumed in its own session is
// relaunched.
//
// # Each seat is met in its session on the work
//
// A meet is about one session's work: the caller's, whose conversation and item the
// record holds, unless the call names a session of the seat it calls. The seat is met
// in its own session on that work, and where that is in another conversation the record
// keeps the turn that names it ([Participant.Session]), so a message that finds no run
// of the seat starts its turn there. THE TURN ALONE, which stands for the session for as
// long as the seat keeps it: a conversation's name takes up to two kilobytes, and the
// record is read at a small value's bound. Whoever sends a message finds the session by
// it (internal/engine).
//
// # A person speaks in it and is never in it
//
// Somebody reading the meet on its page may say something to everyone in it
// ([Meet.Steer]): a message in its one order, which ends every wait and asks again
// whoever was done with the outcome. THEY ARE NO PARTICIPANT, because a person leaves
// without a word: the meet waits for them neither to join, to speak, to be done nor to
// post, so it closes as it would without them and needs no time limit to.
//
//   - WHAT IT KEEPS OF THEM ([Person]) is the name a member answers them by, the number
//     of their last message and the request that sent it, so that request sent again is
//     the same message. It has room for [coord.MaxMeetPeople], and lets go first whoever
//     spoke longest ago.
//   - A MEMBER MAY ASK THEM SOMETHING AND WAIT FOR IT where nobody else could speak, for
//     at most [AnswerWait] from its message ([Meet.Wait]). Past that the wait is refused as
//     any that nobody would end: whoever has not answered ([Meet.Unanswered]) may be gone,
//     so the members go on, and what is still open goes in the outcome and on the work.
//   - THEIR MESSAGES ARE COUNTED APART ([MaxSteers]) and take nothing off the members'
//     budget: each adds one message for every member in the meet, to answer it with.
//   - ONE THAT COMES AS THE MEET CLOSES is refused ([ErrClosed]), the record's order
//     deciding, so nobody is told their words were sent to a meet that had ended.
//
// # Waiting
//
// A seat's wait in a meet is its place on the record ([Meet.Wait], [Waiting]),
// cleared when the wait ends ([Meet.Unwait]). Any message ends a wait, so a
// meet is stuck only once every seat in it waits: Wait refuses the wait that
// would make it so ([ErrEveryoneWaits]), decided in the record's write. A MESSAGE
// ENDS A WAIT AS IT IS SENT, not as its call returns: the record keeps the number of
// the last message said to each until its run is known to have been handed it
// ([Participant.Unread]), so the wait of whoever spoke is decided by what the others
// are about to hear. Below two seats in it ([Meet.Seated]) nobody is left to answer
// anybody, and the engine closes it, whoever else speaks in it.
//
// # The numbers
//
//   - [MessageBudget], sixteen messages from the participants (the engine's
//     own words and the first outcome are not counted, and saying one is done is
//     no message). A back-and-forth needing more is a discussion, which belongs on
//     the work, where people see it. The send that reaches it is delivered; the
//     engine then closes the meet (reason budget) and tells [Meet.Poster] to write
//     the outcome where the work lives.
//   - [MaxSteers], ten messages from people, as many as notes one turn takes; and
//     [AnswerWait], four minutes for a person's answer, which is one wait call.
//   - [MaxColleagues], seven seats and runs beside the caller: every message is a
//     prompt in each recipient's session, eight seats is a seat's own most
//     runs around it (sandbox.MaxRunsAround), and at seven each speaking once
//     is half the budget.
//   - [IdleClose], an hour without a message: twice the silence of a message
//     still on its way; and [Retention], seven days after the close, a
//     weekend's reading.
//   - [MaxSummaryRunes], two hundred: a title, not a brief, which goes in the
//     first message.
package meet
