// Package book decides what becomes of every email, in and out: which step may follow
// which, who may take it, how many there may be, and who still waits for a word.
//
// IT IS PURE. A decision is a function of the book as it stands ([View]) and of what it is
// held to ([Limits]): rows and numbers in, a [Change] out. There is no clock, no store and
// no goroutine here. A store keeps rows and numbers, asks for a decision, writes the change
// if nothing came in between, and asks again if something did. IT KNOWS NOTHING ABOUT
// STATES, LIMITS OR WHO MAY ANSWER, so two stores can't differ about them.
//
// # A row
//
// Every email is one [Row], and one that is written to several agents is a row for each.
// [Arrows] is every step a row can take. There is no other: each verb asks the table before
// it changes a row, so a verb that is wrong ends in an error and not in a row that nobody
// knows what to do with.
//
// One that was checked and not taken has a row for each question that was asked about it, and
// what no model has read, such as an automatic reply, is a row of its own beside those. So
// nobody makes the book forget what it knows of an email by bringing it another way.
//
// A ROW THAT IS NOT AT REST SAYS WHEN SOMEBODY HAS TO LOOK AT IT AGAIN (Due), and [Due]
// finds it then. So a server that dies leaves nothing to repair, and nobody has to notice
// that it did. A step that costs money or reaches somebody outside is claimed before it is
// taken, and the claim itself says when another server may try: 5 minutes for a check, at
// least 20 for a delivery. A wake needs no claim, since the same wake twice is one turn.
//
// # Whose word ends a step
//
// A check and a delivery are ended by whoever claimed them ([End]). Only a delivery that the other
// mail server took is believed of a claim that is over, since a copy more would be the price of
// not listening. That an agent was told what became of its email, or was woken with a system's,
// is believed once for each time that it is due: the next server to say so was slower.
//
// HOW AN EMAIL WENT IS KEPT OF THAT YES ALONE ([email.Message.Encryption]), also where its claim is over,
// since a try before it may have gone another way. Where nobody heard a yes nothing is kept, also
// where an answer from its receiver shows that the email arrived.
//
// A WAKE CAN BE LET GO BEFORE ITS TURN BEGAN, by an inbox that has no room left for it. An email
// that somebody waits for an answer to wakes its agent again by itself. A system's or a site's
// does it once, and so does what became of an email of the agent's. These are sent again, but
// after a while ([SentAgainAfter]), since the inbox would still be full.
//
// # The promise, and the place
//
// Whoever wrote was told by their own mail server that the email was taken, and by nobody
// what became of it. So he hears something within a day ([AnswerWithin]): an answer, or the
// fixed sentence that there is none. The promise lies on the email that came, in
// Row.AnswerBy and nowhere else. A place goes with it, which is room to send one answer. An
// email is only taken while there is such room, and what it takes nobody else can use up.
// So an answer goes on the fullest day, and what nobody waits for goes after it.
//
// Both end in one change with what ends them: the first claim of an answer, the word of its
// agent that none is needed ([Close]), or the sentence. AN ANSWER OR THE SENTENCE, NEVER
// BOTH, whichever the book has first: the claim ends the promise that the sentence is for,
// and the sentence ends every answer that no check has let leave.
//
// AN ANSWER THAT MAY LEAVE IS NOT GIVEN UP FOR THE SENTENCE. What keeps it after a day is a way
// out that is shut, or email that is off, and the sentence would leave no sooner. So the email
// stays open, and keeps its place, until that answer goes or can't go any more. One whose word
// grew old by then is checked once more as it is claimed, and has twelve hours to be let leave
// again before the sentence goes after all. WHETHER A SERVER CAN READ IT THE BOOK DOESN'T KNOW:
// one that can't has to give it up ([ReasonUnread]), or the email would stay open for good.
//
// One answer is for the email it was written to and for the earlier ones of its thread that
// the agent had when it wrote, whether an email woke the run that wrote it or work that came
// back. One that came later wakes the agent by itself. What one answer is for hears one word:
// if that answer can't go any more, one sentence is for all of them.
//
// A place is good for one answer. An agent may write more, and each of those needs room of its
// own.
//
// THE WRITER OF A STRAY IS PROMISED NOTHING ([email.Message.Stray]). A signature holds on every copy, so
// whoever has one can bring it here, and the sentence would go to somebody who never wrote to the
// company. Its agent may answer, since some companies have their email sent on from an address that
// Crewlet doesn't know, and for that it has its place and its day like any other. But it ends without a
// word wherever another one gets the sentence. The price: where no agent answers, whoever wrote to such
// an address hears nothing.
//
// # The word
//
// NOTHING IS WOKEN OR SENT WITHOUT THE WORD OF ITS CHECK, and none is never a yes. A word is
// about exactly what the models were asked ([Prints]), and the first one stands: an email
// that is brought again costs no second check, and neither do the copies of one. The models read
// it with what its writer wrote before in every conversation that it goes on with ([email.Joined]). So
// where another email of his is let in there while they read, their word is about half of what he says
// and counts for nothing, and the email has to be brought once more.
//
// An email that no word came of is brought again, and asked about again LESS AND LESS OFTEN, or
// one that no model can read would cost a check each time. A model that works and said nothing
// three times has said something of the email, and rests for hours. One that broke off has not,
// so an outage costs no email more than half the time it lasted. Where no model could be asked
// nothing is noted. One of ours rests in the same way, and goes no further after a day of it.
//
// A CHECK IS NEVER FREE. It costs the company money and a stranger nothing, so an email counts
// as received once for each question that is asked about it, and none is asked where the
// budgets or the day of its writer have no room. Whoever changes a name, or hangs up before
// he hears no, only uses up what is his. That another email was let in meanwhile is not his doing, and
// counts nothing again on the same day.
//
// # Copies
//
// A connection that breaks behind the last byte leaves open whether the email arrived. It
// goes once more then, since a lost answer is worse than one that comes twice, and never a
// third time. [Ahead] counts a copy before it goes, so that is so whatever dies. WHERE ONE MAY
// HAVE ARRIVED, NOBODY SAYS THAT NONE DID: whatever ends the email then leaves it unsure, their
// server's no to the next copy too, and its agent hears why no other one goes.
//
// # What comes back
//
// A mail server that took an email can send it back later, with a notice that says why in a
// code. The email is undelivered then and its agent is told, as if the server had said no at
// once. The same where nobody had answered that copy: no second one goes then. BUT A NOTICE TAKES
// BACK ONE COPY. Where another one may have arrived nobody can tell, so the email is unsure, and
// its agent hears that once.
//
// NOBODY HAS TO PROVE A NOTICE. So it counts for the one email at whose return address it
// comes ([Returned]), only where a copy of that one may have arrived, and each notice once. No
// address is given up but the one that the notice names.
//
// WHOEVER HAS WRITTEN IN THE THREAD THAT AN AGENT BEGAN HAS ITS EMAIL. So no notice ends that one any
// more, nor does their server's no to a second copy. Its news is for whoever asked for the email, and
// starts a turn in the session that holds what the receiver wrote: the receiver is not to bring it about.
//
// # Outsiders, and new writers
//
// NO OUTSIDER GETS THE LAST OF ANYTHING. Everybody can write, and with as many addresses as he
// likes, so what new writers use together has a ceiling of its own: half of what may be received,
// of what may be sent with the places for an answer, and of the space. An answer changes that for
// whoever got it. But an agent gives it by itself, and nobody at the company knows to whom: so all
// outsiders together have three quarters, and the last one is for the company's own people, for the
// systems and sites it listed and for what an agent writes to somebody first. One table says who
// has how much of every limit, and which emails count in it (shares.go).
//
// ONE DOMAIN IS NOT ALL THE OTHERS EITHER. Whoever has one makes a new address for each email, so an
// answer makes nobody known but whoever got it: the outsiders there share a limit for a day, those
// whom an agent has answered and the new ones each their own, new ones are shut out together, and all
// of them wake an agent three at a time. At a mail service each writer stands for himself.
//
// A DOMAIN'S DAY IS ONE HOWEVER ITS EMAILS ARE PROVEN. Whoever has a signed email can send copies of it on,
// through a server of its writer's domain too. So what is less sure to come from the writer himself has only a
// part of that day, uses up nothing of his own, and shuts out nobody whose emails are surer.
//
// ALL STRAYS TOGETHER HAVE THE DAY OF THE NEW WRITERS AT ONE DOMAIN, and wake an agent three at a time,
// whoever wrote them: that says nothing of who brought them, and there are as many copies as there are
// domains that sign. One counts against nothing that its writer sent here himself, so three that are
// stopped shut out more strays in the same name, and nothing else.
//
// WHOM THREE STOPPED EMAILS SHUT OUT IS COUNTED ANEW FOR EACH ONE THAT COMES, out of those that speak against
// its writer as he stands by now. The last of the three only has a note that it is time to count. If the note
// were the answer, the order of the three would decide whom they are held against, and for a week nobody could
// take it back: not an agent that answers him at postmaster, not a colleague who writes from his domain.
//
// # Threads
//
// A thread belongs to one agent and to one address as one kind of writer, since the agent's
// session goes on by it. Naming an email of a thread is not enough to join it: whoever was
// forwarded one has its id too.
//
// A STRAY IS A THREAD OF ITS OWN: it joins none, and nobody joins one by naming a stray. What an agent
// answers, closes or leaves is a thread's, and nothing shows that a stray is part of what its writer
// sent here. He goes on in it with his answer to ours, which he has read.
//
// An email of one of the company's people that comes in twice, sent by them and sent on by
// somebody, is one of theirs and one of an outsider's ([email.Party.Doubt]). Where theirs is
// first the copy is the same email again. Where the copy is first theirs is another one, with a
// thread and an answer of its own: twice is better than an order that nobody works on. So it is with an
// outsider's whose copy came as a stray before his own was taken, or he would hear nothing of what he did
// send here.
//
// # Clocks
//
// All times are of one clock, the store's ([Limits].Now), and that one can run ahead. NO
// STEP WAITS LONGER THAN A DAY, so what is due later than that was dated by such a clock and
// is due now. For the same reason a word, a count or a promise from more than an hour ahead
// holds nothing back.
//
// # Whose words these are
//
// A subject, a name and an address are a stranger's. They pass through here into the row and
// into nothing else: not into an error, and not into a Reason of this package's. What a row
// is found by are keyed hashes ([Keys]), so a store can seal the rest.
package book
