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
// # What one node does
//
// [Duty] runs where the API is served, on the node that holds its lease. It starts
// from the ROWS, never from the records: a session whose record is missing is one
// nobody can ask about, which must end, and not one to forget. A record no live
// session names is removed.
//
// # What ends a session
//
//   - The issuer's word that it is over there ([oidc.ErrEnded]): at once.
//   - No good answer for [coord.IssuerCheckEvery] and the company's grace: the issuer
//     is silent, refuses this client, or gave nothing to ask with. The time counts
//     from its last good answer, or from the sign-in.
//
// A STORE THAT CAN'T BE READ ENDS NOTHING, nor does a session this holder has not
// tried to ask about: after every node was down past the grace, the issuer is asked
// before anybody is signed out.
//
// # Where nobody asks
//
// The ends stop with the duty, so the holder writes down when it began the last pass
// that left nothing past its time open ([coord.IssuerPass]), and every node that checks
// cookies reads it ([Watch]). Once it is older than the hour and the grace, a sign-in as
// old is UNKNOWN there: 503, never a sign-out. A session can so go unconfirmed for
// twice that time: up to one before the last pass, and one after it.
//
// # A silent issuer, and one that refuses
//
// One silent answer stops the pass, or a down issuer would be asked for every session
// at [askFor] each; the next pass asks about ONE, the longest untried, and goes on
// with the rest once that is answered. A refusal is an answer, so the pass goes on,
// and what was refused rests for [refusedRest].
//
// # A token that is spent by its use
//
// An issuer that rotates its tokens takes a spent one presented again as stolen, and
// ends the sign-in. So a token is asked with by one node at a time, inside its lease,
// its successor is written at the version read, tried again within the pass, and a
// stopping node waits [stopsWithin] for an answer under way. An answer lost all the
// same signs that person in once more.
package issuercheck
