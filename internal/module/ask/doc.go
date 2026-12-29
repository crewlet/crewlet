// Package ask puts the engine's questions to a module's program, and does for the
// program what it asks for meanwhile.
//
// # A program is asked what the engine asks its own integrations
//
// What an integration of the engine's answers in Go, a program answers in JSON, in
// the same terms: the agents' accounts, one step of a change to one, a check, a part
// of the atlas, a thread of the company's chat, its tracker's projects, its wiki's
// pages, a tool's call. So the engine keeps all it decides for either kind, and code
// that is written for the one kind moves to the other nearly as it stands. Why the
// program decides and the engine acts, and what else was tried, is ADR-3846.
//
// Each question is a struct here with [Question] in it, and so is its answer. What
// the definition must say before the engine asks is internal/module's: `by: program`
// stands where the question comes from, and nothing else is ever asked.
//
// # What a program is told
//
// Every answer the company gave and every value kept for it, by name, but A SECRET IS
// ONLY EVER true ([Values]). What a request must carry of one, the engine adds. A
// program that makes an agent's app is told where the app's events go too ([Addresses]).
//
// # What it may have done
//
//   - A REQUEST TO THE DEFINITION'S HOSTS, signed as one of its auths
//     ([call.Caller.Pass]). One signed with an agent's own is for an agent the
//     question is about, and a search that an agent makes as itself signs with
//     nothing else: it answers what that agent's account may see.
//   - A CHANGE at the vendor, in a question that may bring one. Every request is
//     taken for one that is no GET and that the definition doesn't say only reads.
//     What only looks is refused it, so a program's mistake in a preview or a check
//     stays one.
//   - A VALUE KEPT out of an answer (`keeps`), where the definition says that the
//     program brings it. It is sealed before the program reads the rest, so nothing
//     is lost with a run that ends there. One that cannot be sealed is told as
//     `unkept`: the program undoes it.
//   - A SECRET WRITTEN into the body of a request, the one the engine made for the
//     vendor to prove what it sends to the address the question is about. A key
//     somebody typed is written nowhere.
//   - A SMALL MEMORY, on this node, for as long as the connection is to the same
//     package and what the company gave stays as it is. It saves a program from asking
//     twice, and may be empty at any time.
//
// A CHANGE THAT AN ADMINISTRATOR ALLOWS IS PLANNED, NOT MADE. For a tool that asks one,
// the program only looks and answers a [Plan]: every word they read of the change, and
// the requests that make it, which the engine sends once they are allowed
// (internal/module/plan). So a plan can be made again, for whoever opens the call and
// twice after the yes, and must come out the same while nothing has changed. A call that
// comes to more than the file has its tool ask for is refused, whoever would allow it
// ([Above]). One that spends says what it adds to a day and what the day holds
// ([PlanMoney]), in whole numbers, or it is no plan: a figure that is missing is never
// read as nothing. The program is not told the company's caps, which the engine holds
// both figures to.
//
// A STAGED PLAN TAKES EFFECT WITH ITS LAST REQUEST, or not at all: the others fill a draft at
// the vendor ([Plan.Staged]). Where it stops before that, the engine sends the one that throws
// the draft away ([Plan.Undo]), since the program no longer runs by then. It may say none: some
// vendors drop a draft that nobody uses, as Google Play does with an edit (expiryTimeSeconds in
// https://developers.google.com/android-publisher/api-ref/rest/v3/edits).
//
// A FILE IS NAMED AND NEVER HANDED OVER. Of each that an agent names, the program hears what
// it is ([call.File]), and its plan says which request has it, by its place in the call
// ([PlanFile.Place]). The engine finds it each time a call is planned, as the agent and
// whoever it works for may open it, and reads it as the request leaves.
//
// NO ANSWER SHOWS IT A SECRET of the company's, or of an agent the question is about,
// not even where the vendor sends one back: [call.Withheld] stands in its place. So a
// program sees that a webhook still carries the secret of today, and never which that
// is. Of a vendor that sends none back, it compares the fingerprint
// ([WebhookQuestion.Fingerprint]).
//
// # A person on a trip
//
// Some things at a vendor only a person can do, who goes there and comes back
// ([Asker.Trip], [Asker.TripBack]). As they set out, the program says where to: an
// address, or a form for their browser to send. Either is held to the definition's hosts
// and pages, and carries the state that the engine made for this person, so the program
// is asked what came of it only once that state is back.
//
// WHAT COMES BACK WITH THEM IS AS GOOD AS A PASSWORD for some minutes. The program reads
// it, and nothing that is logged of either question has it, nor the state.
//
// # What was not delivered
//
// Of a vendor that keeps a log of what it sent, a program says what came of each try
// ([Asker.Missed]) and has the vendor make one again ([Asker.Resend]). WHICH ARE OWED IS THE
// ENGINE'S TO SAY, as for its own integrations (internal/redeliver): it knows what the fleet
// took, how often one was asked for and how fast to go. So these are two questions, one that
// only looks and one for each delivery. A program that did both in one run would decide all
// that itself, and one that was cut short would have sent again nobody knows which.
//
// WHAT CHANGED AS ONE WAS SENT AGAIN IS KEPT value by value, each under a name of its own: a
// pass may be keeping others on another node meanwhile, and neither undoes the other's.
//
// # What an event leaves out
//
// Some vendors tell that a comment was written, and not what it says. For an event whose file
// says so, the program looks that up as the company ([Asker.Fetch]), and the event's own
// entry reads it as `fetched.<path>`. It is asked where the event is routed, off the queue
// and after the vendor has its answer (internal/notify), so a slow vendor holds up no
// delivery at the edge. Nothing of it is stored: a delivery handled again asks again.
//
// # When it fails
//
// A program that crashed, was too slow, broke the protocol or answered in another
// shape is a [host.RunError]. Where a change may have left by then, that is wrapped in
// an [Unfinished], and whoever asked looks before asking again. A refusal a person has
// to do something about is no failure: it is an answer ([Refused]). One that this node had
// not begun with by then has asked for nothing ([host.Unready]), and somebody who waits
// for an answer looks at that first ([Asker.Ready]).
//
// EVERY WORD IN AN ANSWER IS SOMEBODY ELSE'S. It is cut to a length and freed of what
// nobody sees as it is read, and each field that holds one says so ("untrusted").
package ask
