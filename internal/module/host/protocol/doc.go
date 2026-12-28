// Package protocol is what the engine and a module's program say to each other.
//
// A program is started for one question. It reads lines of JSON on its standard
// input and writes lines of JSON on its standard output, and nothing else passes
// between the two. So a program can be written in any language, and runs the same
// under the engine's host (internal/module/host) and, while somebody is writing
// it, as a process of its own (internal/module/host/native).
//
// # A run
//
//	engine   {"protocol":1,"question":{"do":"accounts"}}
//	program  {"call":1,"send":{"method":"GET","url":"https://api.example.com/v1/users","as":"company"}}
//	program  {"call":2,"read":"cursor"}
//	engine   {"result":2,"value":"2026-12-01"}
//	engine   {"result":1,"status":200,"headers":{"content-type":"application/json"},"body":"[…]"}
//	program  {"log":"read 2 accounts"}
//	program  {"answer":[…]}
//
// The first line names the protocol's version ([Version]) and holds the question.
// The last is the program's `answer`, or `failed` with a sentence that says why
// there is none. Question and answer are JSON this package does not look into.
//
// # Calls
//
// Between the two a program asks the engine for things. It opens no socket and no
// file, so there is no other way to a vendor.
//
//	{"call":1,"send":{…}}                          send a request ([Request])
//	{"call":2,"more":1}                            the next piece of call 1's answer
//	{"call":3,"read":"cursor"}                     read the module's small state, null
//	                                               where the key holds nothing
//	{"call":4,"write":{"key":"cursor","value":7}}  write it, null to clear a key
//	{"close":1}                                    no more of call 1 is wanted, which
//	                                               is nothing where it is over already
//	{"log":"words","level":"warn"}                 a line for the node's log
//
// A program numbers its own calls and gets one `result` for each, IN WHATEVER ORDER
// THEY ARE READY. So it asks for many things and waits for them together, with no
// thread in it: write the calls, then read results until the last has come. A number
// is free again once its result has come, or, where that said `more`, once the rest
// has been read or closed. Up to [MaxOpen] are open at once.
//
// A program can also wait for a result and a time of its own together. Its input is
// made not to block as WASI has it (fd_fdstat_set_flags), and poll_oneoff then waits
// for whichever comes first. Go's runtime does both by itself.
//
// A result holds what was asked for, or a sentence in one of two words:
//
//   - `refused`: the engine did not do it, and asking again changes nothing.
//   - `failed`: it did not work out. With `"unsure":true` beside it, the request may
//     have changed something at the vendor all the same: look before asking again.
//
// # Requests
//
// A request says what to send and `as` whom. The engine signs it, so a program is
// handed no key, and what `as` may name is the module's definition's. Where a
// question is about several agents, `agent` says whose own key it is. Where the
// definition has a program say what a request is signed for, `where` has those words
// by name: {"where":{"project":"abc-0001"}}.
//
//	{"method":"POST","url":"https://api.example.com/v1/keys","as":"company","agent":"ada",
//	 "headers":{"content-type":"application/json"},"body":["{\"name\":\"ada\"}"],
//	 "keeps":{"agent.token":"data.key"}}
//
// `keeps` is for an answer that brings a secret: the name the definition gives it,
// and where the answer holds it. The engine takes it out and keeps it, and the
// program reads the answer without it. Where it could not be kept, the result says
// why in `unkept`, and the program undoes what it just had done.
//
// The body is a list of pieces, sent one after another ([Piece]): text, bytes, a
// file the engine reads, or a secret it writes, both of which the program only
// names. One rule makes a file a whole body, a part of a form and a base64 field
// inside JSON:
//
//	"text"
//	{"bytes":"3q2+7w=="}
//	{"file":"artifact:7f3a/app.aab"}
//	{"file":"artifact:7f3a/app.aab","from":0,"length":5242880}
//	{"file":"artifact:7f3a/logo.png","base64":true}
//	{"secret":"company.signing_secret","in":"json"}
//
// An answer's body comes as text in `body`, or as `bytes` in base64 where it is
// none. A line holds [PieceBytes] of it at most. `"more":true` says that there is
// more to ask for. Beside the `status`, `outcome` is what the definition makes of
// the answer.
//
// # What ends a run
//
// A program that keeps to none of this has its run ended with a [Broken]: a line
// that is no JSON, a key this version does not have, a number used twice, a line
// past [MaxLine], or an answer while a call of its own has no result yet. The last
// is a request whose outcome nobody would look at, so it is refused and not dropped.
// A call for `more` is none.
//
// Waiting for a result alone while none is owed ends it too, since none would ever come.
//
// # Versions
//
// THE ENGINE MAY SAY MORE THAN A PROGRAM KNOWS: a key it does not know is to be
// passed over. A PROGRAM MAY NOT: a key the engine does not know is refused, since
// it asks for something that would not be done. So a new thing for a program to say
// is a new version, and one that names a version the engine does not speak is not
// started.
package protocol
