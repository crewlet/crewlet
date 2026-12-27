// Package mailserver opens what strangers send, and carries what the engine sends them, in
// processes that can reach nothing. A [Server] is the engine's side of these. Each is the
// engine's own binary started once more, as `crewlet email-worker`, behind the walls of
// internal/walled, which says what those are and what gets past them.
//
//   - A PROOF says who wrote an email and what proves it ([Server.Prove]). It asks the DNS
//     through the engine.
//   - A READING says what stands in it ([Server.Read]).
//   - A DELIVERY hands an email to another mail server ([Server.Deliver]), over a connection
//     that the engine opened, or only says hello there ([Server.Greet]).
//
// There is a new process for each, and none is kept for the next: whoever got into one would
// have the next stranger's email too. A start takes a tenth of a second, which is what it
// costs.
//
// # What is on which side
//
// The engine opens no email. It holds the file, opens the connections, asks the DNS, and
// judges. What it still reads of a stranger's itself is what a DNS server answers, by Go's own
// reader, and what these processes say.
//
// A process gets the email, how it came, and what the DNS says, all of it a stranger's anyway,
// or one email to deliver, which its receiver is to read. NO KEY, NO PASSWORD, NO ENVIRONMENT
// AND NO FILE REACHES ONE. The first message of its channel says what it is there for
// ([order]), and it does nothing else.
//
// # Nothing they say is believed
//
// Whoever wrote an email may have got into the process that reads it. So each message is one
// that the job can say at that point, no longer than such a one is, with nothing in it that is
// not declared, and a result has to be one that there can be ([mailproof.Result.Valid],
// [mailread.Message.Validate], [smtptalk.Result.Valid]). ONE THING THAT COULD NOT BE SO ENDS
// THE PROCESS, and what it said before counts for nothing.
//
// A lie that could be so cannot be told from the truth, so this is what somebody who got in
// can still do. In a proof he can name another writer for the email that he sent, and in a
// reading another text. In a delivery he has the one email that was to go out, the talk with
// the one server it goes to, and the word on what became of it.
//
// # Whose fault an end is
//
// A process that falls over an email, takes more than it may, or lies, would do so again with
// each try. Such an email is a [Broken] one, and whoever sent it hears a no. EVERY OTHER
// ERROR IS NO WORD ABOUT THE EMAIL, which is to come again: a process that this machine could
// not start or has killed, or had no thread for, one that fell before it had the whole email,
// a wall that did not hold, a file that cannot be read, a caller that has gone. A no there
// would lose honest mail for a fault on this side, and a yes is never what an error means.
//
// For a delivery there is one moment that counts. Until the last bytes are handed over an
// error says that the email reached nobody. From then on what goes wrong is [smtptalk.Unsure],
// since to say no would have it sent twice. But an email that can't be sent as it is written
// reached nobody whenever that shows, and never will ([smtptalk.ErrUnfit]).
//
// # What a proof may ask
//
// Whoever writes an email chooses which names are looked up for it. Four things keep that from
// showing him the company's own network, or holding up its mail:
//
//   - Only names on the internet are asked for, and an address inside a network that comes
//     back is left out ([Names], [shown]).
//   - The names of an address are asked for the client's alone, and forty questions are the
//     most ([mailproof.MaxQuestions]).
//   - NOBODY SAID IS NOT NO. A DNS server that is silent, refuses, or talks nonsense leaves the
//     proof open. To take that for "there is none" would refuse a domain's mail each time its
//     DNS is down.
//   - A question has five seconds and all of them ten, and a proof that waits for them is in
//     nobody's way ([place.rest]).
//
// # What it takes
//
// Measured on 27 December 2026 with the heaviest of the ninety emails that mailproof and mailread
// were measured with, each of 25 MB, on a server of twelve processors that others kept busy
// (linux/amd64, Go 1.27.5). It is the most of forty runs, and BenchmarkRoom does them again.
//
//	            beside the start   of the machine's memory   of one processor
//	a proof     321 MiB            316 MiB                   2.6 s
//	a reading   257 MiB            298 MiB                   4.1 s
//	a delivery  8 MiB              39 MiB                    0.4 s
//
// Two emails are worked on at once, so the heaviest that are known take 630 MiB of a machine.
// THAT IS NOT THE MOST THAT STRANGERS CAN TAKE. Somebody may find a heavier one, and what holds
// that is the limit: 512 MiB beside the start for each, so 1,080 for two. A server that has
// less to give runs out of memory by an email. A delivery may take 280 MiB, but nothing that a
// stranger sends is long there, so only somebody who got in has it take more than 39.
//
// A proof that waits for the DNS holds its email and some 10 MiB: 150 MiB for all the long ones
// together, and 10 for each short one, of which there are as many as the caller has at once.
package mailserver
