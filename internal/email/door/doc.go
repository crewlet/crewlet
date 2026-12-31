// Package door says what becomes of an email that comes in, from the first word of the mail
// server that brings it to the last word that one hears. A [Talk] is the [smtptalk.Door] of
// one connection.
//
// It decides by fixed rules, and has the rest answered by four others: [Mail], whose
// processes keep, prove and read an email behind walls, since the engine opens none itself.
// [Company], which knows who is who. [Checks], which ask the company's models. And [Book],
// in which every email is a row, for all servers of the company.
//
// # The order
//
// THE FIRST QUESTION THAT DOES NOT SAY "GO ON" ENDS IT. What is cheap and sure stands
// before what is dear or may have no answer. And whatever can be asked before the text is,
// so that nobody sends one that nobody here could take or answer.
//
// At the greeting:
//
//  1. open: may an email come at this moment?
//  2. connections: is there room for one more, in all and of its network?
//
// At MAIL, which can come half an hour later:
//
//  3. client: is its address on the public internet? Any other is that of a load balancer
//     which hides who brings the email, so nobody could tell who wrote it. This is not asked at
//     the greeting, since a load balancer also looks every few seconds whether the server is well,
//     and says nothing: that is nobody whom an operator has to hear of ([Silent]). Only for whom
//     there is no more room it is the answer there.
//  4. still open: as before.
//
// At each RCPT:
//
//  5. address: does it stand for somebody here? The fifth that does not ends the talk.
//  6. alone: is it held to the same rules as the recipient before it (see below)?
//  7. places: is one free at the check?
//  8. models: can both be asked?
//  9. room: can the book be read, and does it have room for an email, whoever writes it? The
//     answer to these two holds for ten seconds for all who name the same recipient.
//
// Behind the last byte, from which the clock runs:
//
//  10. text: has it come whole, and is it kept?
//  11. place: is one still free? It stays taken until the end, so whoever sends slowly
//     takes none.
//  12. reading: does the process that reads it come to its end? What it says is judged below.
//     But nobody has to be asked for it, and the book keeps a line of each email that is
//     refused, which has its subject then whatever it is refused for.
//  13. writer: does the From line name one, not from the agents' own mail domain, whom SPF
//     or DKIM proves, and both for a domain of the company's? At a private address this is
//     the company's answer to the next question.
//  14. person: who is that to the company? One of its people only where nothing speaks against
//     it that they sent it here now, and an outsider's email is a stray where nothing shows that
//     he sent it here at all (see below). Whoever is not the one that a private address was given
//     hears yes there, and the email is dropped.
//  15. form: could the message be read, and in one way?
//  16. files: does it carry one that nobody should open?
//  17. reply: did a program write it, for somebody who is away? It is taken then, and no
//     agent reads it. A listed system or site is not asked this, nor question 21.
//  18. turn: is another email of its writer's in the same conversation at the check? Then it waits
//     until that one is in the book. It is read with it, so each costs one check.
//  19. known: does the book have it, with an answer? Its sender hears that again. A yes is for
//     the email. A no is for what was asked: one that a stranger altered on its way has nobody
//     turned away who brings the email itself.
//  20. shut out: has the check stopped several of its writer's?
//  21. bulk: is it a newsletter, mass mail or an automatic notice, and no answer to an email
//     of the company's own?
//  22. limits: is there room for one more of this writer's?
//  23. in vain: were the models asked about it without a word, and so lately that it rests?
//  24. last place: a writer whom no agent has answered yet never has the last free one.
//  25. check: what do the models say?
//  26. open at the end: as before. Who turns email off hears no more yes.
//  27. book: is it entered? Only then does its sender hear that it is accepted.
//
// Where the book has the models' word already, 23 to 25 are left out.
//
// # Later, no and yes
//
// NO ANSWER IS "LATER", and never a no or a yes: a DNS server that is silent, a book nobody
// can read, a part that fails, a fault in this program. The other server keeps the email
// then and comes again. A no is one that a rule or both models said. A yes has one source,
// which is the state that the book gives an email.
//
// All that a stranger hears stands in one table (outcome.go), and what is counted has the
// same names. Nothing that a stranger sent is in either, or in a line of the log.
//
// # The clock
//
// From its last byte an email has 25 seconds, since some mail servers hang up after 30. The
// questions have the first 20 of them, and among those the check has 15 at most, where two
// models need three to six. Saving has the last five, and what is left of the others. Each
// answer before the text has five.
//
// A CHECK GOES ON WITHOUT ITS TALK. Where the word is late the sender hears "later", the
// check runs on for as long as one may, and the book keeps the word for when the email is
// brought again. It is the [Door]'s and not the talk's, it keeps the place that it had, and
// [Door.Close] ends it. Two talks that bring the same email at one moment share one check.
//
// # Who sent it
//
// SPF says which server brings an email, and a signature who wrote it. NEITHER SAYS WHO SENT IT
// HERE, to whom and when. A signature holds on every copy, and anybody can send one on. One of the
// servers that a domain lists can be sending on too, as where an address leads to another one, and
// then both hold on an email of last year's, or on one to somebody else.
//
// So the door asks besides whether an email goes back to its writer, names the agent who is to
// answer it, and is from the last week by a date that is signed (sent.go). Only then one of the
// company's people is taken for one. What is left is that a server of their own domain's keeps their
// return address and sends on, within the week, what they wrote to that agent, or to anybody where
// no signature is over the lines that say to whom.
//
// Of an outsider's email the door asks less: whether anything shows that he sent it to the company at all.
// Two things do. A server that his domain lists brought it under his own return address, which holds for
// a blind copy too. Or To or Cc, where it can be his, names an address at one of the company's domains.
// SPF alone doesn't, since a mail service sends the email of one customer on for another. An email with
// neither is a STRAY ([email.Arrival.Stray]), a copy that somebody else may have sent on. Its writer is
// not to hear of it, so the book promises him nothing, and its agent is told.
//
// Of an email that isn't seen to be sent here by its writer the book is told so, and counts it apart
// from those that are. The check is told why a colleague counts as an outsider, and what speaks for a
// copy (facts.go). And where a signature proves the writer and his own server didn't bring the email
// for him, the book knows it by its text, and by its Message-ID and date only as far as those are
// signed, or it would be a new one with each other ID or date.
//
// # One message, one set of rules
//
// Each email of the company's has a return address of its own, which nobody knows but
// whoever got that one. So what comes there needs no proof, which notices of failure often
// don't have, and no check, since no agent reads a word of it: the book keeps that a notice
// or an automatic reply came. Of a notice it is told the reason as well, one of a closed list,
// and whom that is about ([mailread.Notice]), and says the email did not arrive. So a forged one
// can end the one email whose address it came to, which its receiver could have refused as well.
// A notice to any other address is an email like others.
//
// What comes to postmaster or abuse is not turned away by a check, nor because its writer is
// shut out: whoever was turned away by mistake can say so there (RFC 5321, section 4.5.1). A STRAY COUNTS AS
// WRITTEN TO NEITHER. It is turned away there like anywhere else, which tells the server that brought it,
// and no model hears that somebody wrote to the postmaster. Whoever does names the address, so his is none.
//
// A PRIVATE ADDRESS IS ONE WRITER'S ALONE, a system or a site that the company listed. Nobody
// reads a refusal there, and some mailing services never write again after one. So the door says
// no to nothing there. What is not proven to come from the one who may write there is dropped,
// and no line of it kept, or a stranger could fill the book with them. What does come from there
// and is stopped, by a rule or by the check, is held, and the company is told.
//
// SMTP still says it, to a text that is too large, that begins with a space or a tab, or that has
// a bare CR, a bare LF or a NUL in it (internal/email/smtptalk). The door never has the whole of
// such a one, so the book can't hold it, and the log says whose it was.
//
// An agent's address beside one of these would be a way around the proof or the check. So a
// recipient that is held to other rules than the first one hears "later", and gets the
// message by itself.
//
// # Limits
//
// What must hold over all servers of a company is the book's: budgets, how many emails one
// writer has, who is shut out. Here is only what one server can hold itself, in memory: its
// connections, and its places at the check. They are counted by address and by each block around it that one
// customer can have ([email.Network]): whoever has one address can have others there. ONE ADDRESS HAS HALF OF ITS
// BLOCK'S CONNECTIONS, since the next one can be somebody else's.
//
// UNTIL AN EMAIL IS PROVEN ITS ADDRESS STANDS FOR WHOEVER WROTE IT. So a part of both is kept for the addresses
// from which one of the company's people, or a system or a site that it listed, has written since the door was
// opened. Each of them counts by itself, whatever its neighbours take. And half of that part is for the others in
// its network, since a large mail service sends from many addresses and has a first time with each. AN OUTSIDER'S
// ADDRESS IS NOT KEPT ROOM FOR, even where an agent has answered him: somebody who means to fill a server could
// get an answer to each of his first. And whoever sends pays for the time in which his emails held a place and no
// model was asked: a stranger chooses the DNS servers that a proof waits for, and none of those emails counts in
// the book.
//
// WHAT REMAINS: until a server has brought one such email, somebody with a few addresses beside it can keep it out,
// and with a single one for some of the time, by two emails at once that each take long at the check. So can those at
// its hoster who have all that the /48 or the /32 around it may. While others find room that is no shortage, so
// [Door.Full] says nothing of it.
//
// Somebody with enough networks can still fill the strangers' part, and only the operator can shut him
// out. So the door knows since when strangers have found no room, and which networks have it
// ([Door.Full]). By itself it ends the cheapest way to fill it, which is to connect and wait: while
// strangers find no room, one hears goodbye who for ten seconds has neither begun an email nor sent more
// of one. His server comes again, and no email is lost, since it was not taken yet. It is no way to have
// others thrown out either: one network has ten connections, so it fills nothing alone, and nobody goes
// who begins an email within ten seconds of the greeting, and goes on within ten of each answer and of
// each piece of his text.
package door
