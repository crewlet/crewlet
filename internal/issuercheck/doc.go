// Package issuercheck asks the company's identity issuer, at least hourly, whether
// each sign-in it proved still stands there, and ends the sessions of one that does
// not (ADR-0185).
//
// # What is kept, and where
//
// A sign-in through the issuer gets an id, which its session's row names and every
// session replacing that one keeps ([session.IssuerCheck]). Under it [File] keeps
// the refresh token the issuer gave, with the subject it was given for, SEALED under
// the fleet keyring in a coordination bucket ([coord.IssuerChecks]).
//
// The issuer and the client it was given to are sealed beside it, and it is sent to no
// other: a company that moves to another issuer has sign-ins nobody can ask about.
//
// # What one node does
//
// [Duty] runs where the API is served, on the node that holds its lease. It starts
// from the ROWS, never from the records: a session whose record is missing is one
// nobody can ask about, which must end, and not one to forget. A record no live
// session names is removed.
//
// # When it asks
//
// Ten minutes before the hour is over, or at half of the time the issuer says that the
// token lives unused ([oidc.Refresh]), whichever is sooner: a token left to die is
// answered as a sign-in that is over.
//
// # What ends a session
//
//   - The issuer's word that it is over there ([oidc.ErrEnded]): at once.
//   - No good answer for [coord.IssuerCheckEvery] and the company's grace: the issuer
//     is silent, refuses this client, or gave nothing to ask with. The time counts
//     from its last good answer, or from the sign-in.
//
// A STORE THAT CAN'T BE READ ENDS NOTHING, nor does one bad answer: a sign-in past its
// time has its chance first ([Duty.given]). So after every node was down past the grace,
// the issuer is asked before anybody is signed out.
//
// # Where nobody asks
//
// The ends stop with the duty, so the holder writes down when it began the last pass
// that left nothing past its time open ([coord.IssuerPass]), and every node that checks
// cookies reads it ([Watch]). Once it is older than the hour and the grace, a sign-in the
// issuer hasn't confirmed for as long is UNKNOWN there: 503, never a sign-out. A session
// can so go unconfirmed for twice that time: up to one before the last pass, and one
// after it.
//
// ONE PERSON'S TROUBLE HOLDS NO PASS UP, nor does one session this build can't read, or it
// would raise the alarm and cost each other unconfirmed sign-in a 503: a pass counts where the issuer has
// confirmed anybody within the hour and everybody past their time was asked about.
//
// # A silent issuer, and one that refuses
//
// A holder begins with ONE sign-in and goes on with the rest once that is answered, and
// one silent answer brings it back there, or a down issuer would be asked for every
// session at [askFor] each. It asks about the same one [asksOfOne] times before the
// next: answers may be all that is lost, each with a spent token. A refusal is an
// answer, so the pass goes on, and what was refused rests for [refusedRest].
//
// ONE PERSON'S TROUBLE IS NOT THE ISSUER'S. It may be silent about a single account, whose
// ten asks would let everybody else's tokens die, so the third ask is about somebody
// answered lately ([Duty.witness]), and a later one about one more where that brings no
// answer: two tokens more at risk at most, which tell the two apart ([Duty.settle]). And
// others' good answers say nothing about it, so each sign-in has a count of its own
// ([Duty.bad]).
//
// After [handsOnAfter] with no good answer, or with a token it can't open, it gives its
// lease back, HAVING ENDED NOBODY FOR THAT: another node may reach the issuer, or hold the
// key. It ends what is past its time once it has the lease again, still gets no answer,
// and no record shows that another node had one meanwhile. A lone node does so a quarter of
// an hour after its first ask, and of several, none with a way out, the first to come round.
//
// # A token that is spent by its use
//
// An issuer that rotates its tokens takes a spent one presented again as stolen, and
// ends the sign-in. So a token is asked with by one node at a time, inside its lease,
// its successor is written at the version read, and a stopping node waits [stopsWithin]
// for an answer under way. An answer lost all the same makes that person sign in again.
//
// While the store takes no successor nobody is asked, and NOBODY ENDS FOR THAT: the
// issuer has answered. Those at hand are written first, by a node that has lost the
// lease too, at the version they were asked at: a later write of another node's stands.
package issuercheck
