// Package try shows an author what the engine makes of one call of a module's tool, or of
// one delivery of the app's, from the module's files alone.
//
// NOTHING IS SENT AND NOTHING IS KEPT. There is no node behind it, no company and no key:
// the one agent of a call is made up, the agents of a delivery are those the author names,
// and what the fleet would remember is held in memory until the answer is printed.
//
// EVERY RULE IS THE ENGINE'S OWN CODE. A call is a [builtin.ModuleTool]'s, whose connection
// answers from a recording in place of the app; a delivery is judged by [deliver], and
// parsed and written out by the parser of [notify.NewModule]. This package finds the words
// around what they answer, and decides nothing, so what it shows can't drift from what a
// node does.
//
// NO SECRET IS TAKEN AND NONE IS SHOWN. What signs a request stands there by the names of
// its places. A setting that is a secret is refused. A recorded delivery may hold the
// app's real token, and one that brings a secret holds that: both are named and never
// printed.
//
// WHAT IT CAN'T KNOW IT SAYS: whether the app takes the request, whether the key has the
// rights, and whether a signature is the app's. What the module's program answers it
// doesn't guess at, and names the test kit that runs one ([Kit]).
package try
