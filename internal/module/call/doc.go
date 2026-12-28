// Package call sends the requests a module's definition writes down, for one
// connection: it fills their places, signs them, sends them, and says what the
// answer means by the definition's own words for it.
//
// # The engine sends, and a definition only says what
//
// Everything that decides where a company's keys go is here and in
// internal/module, once for every app. A value stays where the definition put
// it ([module.Template.Address]). A host the definition names is its author's
// choice, and so is a setting's default, so both are reached on the public
// internet alone (ADR-0072); an address a person of the company gave is dialled
// as it is, since a server of their own on a private network is what such a
// setting is for ([module.Definition.Theirs]). A redirect to another
// host is followed for a read, without the credential and to a public address
// over TLS, and never for a write. One on the same host is followed with it, but
// where what signs the request is good for its one address ([module.Auth.Bound]).
//
// # A request that is signed whole goes out as it was signed
//
// The vendor computes such a signature over the characters it was sent, and
// net/http leaves some as they are that AWS's rules escape. So the address is
// written by those rules before anything is made of it (wire), and a program's
// before it is judged or shown to anybody: to S3 a `%2F` is a slash like any
// other, so a request that reads under one part of a path may not under two.
//
// # A file is known by its digest until its request leaves
//
// Whoever is shown a request reads what each file in it is, and what is sent has the bytes
// of that digest or is not sent ([Unread]). They are read once and held with the rest of the
// body: a signature is computed over all of it, and a vendor that was busy gets the same
// again. A node holds no more than [MaxFileBytes] of them at once.
//
// # What was sent is never handed back
//
// A vendor that quotes a request in its answer would put the company's key in
// an agent's transcript. So every secret a request was signed with, in the forms
// it was sent in, and what was made with one (a token, a hash, a signature) is
// taken out of the answer and of the vendor's sentence before anybody reads
// either, and neither an error nor a log line holds a query, where some vendors
// take their key.
//
// # What is tried again
//
//   - A read the vendor failed to answer, twice, after a short pause.
//   - Anything the vendor asked to wait for, as long as [httpx.VendorRateLimit]
//     allows inside one call. Until that wait is over nobody else of the same
//     account asks either: the vendor counts them as one.
//   - Anything refused for a credential the engine itself had fetched, once, with
//     a fresh one. Such a credential can be taken away before its time.
//
// A WRITE IS NEVER REPEATED where it may have been done. One that went out and
// got no answer, or only a gateway's, is an [Error] with Unsure, and whoever
// asked for it has to look before asking again.
//
// # The vendor's own MCP servers
//
// An agent's session with one is an MCP client's, not this package's, which signs
// what that client sends and hands back what it is answered ([Caller.Server]). So
// a message is sent once: the client knows whether it may ask again.
//
// # Credentials fetched while an agent works
//
// A kept value with a request of its own (`issued`) is fetched when something
// first needs it, held in memory for as long as it serves, never logged, and sealed
// only where that request spends what it asks with (below). It is held for what it
// was fetched with, so a key a person replaced is not outlived by what the old one
// fetched.
//
// ONE IS HELD FOR ALL WHO USE IT on this node: these requests, a tool server and
// an agent's box ([Caller.Issue]). Some vendors end the last credential as they
// give the next, so a second holder would take the first's away. Only a vendor's
// clear no to the next fetch ends one before its time ([TakesAway]): one that did
// not answer said nothing of what it gave before, nor did one that says no to an
// agent whose last change it is still applying ([Early]).
//
// # One that is fetched with a value that works once
//
// Some vendors trade a refresh token for a credential and the next refresh token, and end
// the one they were asked with ([module.Issued.Next]). Two nodes that ask at once, or one
// that loses the answer, then leave the company with neither. So ONE NODE ASKS AT A TIME,
// as ADR-0075 has it for the engine's own grants, and what came is sealed as one text, the
// credential and what to ask with next, before anything goes out with it ([Keeper]).
// Whoever waited meanwhile reads it there and asks nobody.
//
// WHAT A PERSON PASTES ANEW IS A NEW BEGINNING, whatever is kept: the text says which
// pasted value it began with. A refused request brings one renewal for the fleet, by the
// first who finds that the credential it went out with is still the one that is kept. And
// NO TEST USES A VALUE UP: a caller without a keeper, which looks at what nobody saved,
// fetches nothing with one, and what proves it is the pass after the save ([Caller.Ready]).
package call
