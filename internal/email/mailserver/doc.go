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
// The engine opens no email. It holds the file, opens the connections, asks the DNS, keeps
// the time, and judges. What it still reads of a stranger's itself is what a DNS server
// answers, by Go's own reader, and what these processes say.
//
// A process gets the email, how it came, and answers from the DNS, all of it a stranger's
// anyway, or one email to deliver, which its receiver is to read. NO KEY, NO PASSWORD, NO
// ENVIRONMENT AND NO FILE REACHES ONE. The first message of its channel says what it is there
// for ([order]), and there is no second one.
//
// # Nothing they say is believed
//
// Whoever wrote an email may have got into the process that reads it. So each message is one
// that the job can say at that point, no longer than such a one is, with nothing in it that is
// not declared, and a result has to be one that there can be ([mailproof.Result.Valid],
// [mailread.Message.Validate], [smtptalk.Result.Valid]). ONE THING THAT COULD NOT BE SO ENDS
// THE PROCESS, and what it said before counts for nothing.
//
// A lie that could be so cannot be told from the truth. So this is what somebody has who got
// in, and no more: with a proof, another writer for this one email, his own; with a reading,
// another text for it; with a delivery, the one email that was to go out, the talk with the
// one server it goes to, and the word on what became of it.
//
// # Whose fault an end is
//
// A process that falls over an email, takes more than it may, or lies, would do so again with
// each try. Such an email is a [Broken] one, and whoever sent it hears a no. EVERY OTHER
// ERROR IS NO WORD ABOUT THE EMAIL, which is to come again: a process that this machine could
// not start or has killed, a wall that did not hold, a file that cannot be read, a caller that
// has gone. A no there would lose honest mail for a fault on this side, and a yes is never
// what an error means.
//
// For a delivery there is one moment that counts. Until the last bytes are handed over an
// error says that the email reached nobody. From then on no error says that any more, and what
// goes wrong is [smtptalk.Unsure], since to say no would have it sent twice.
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
//   - A question has five seconds and all of them ten.
//
// # What it takes
//
// Measured on 27 December 2026 with the worst of the fifty emails that mailproof and mailread
// were measured with, each of 25 MB, on a server of twelve processors that others kept busy
// (linux/amd64, Go 1.27.5). BenchmarkRoom does it again with the heaviest of them.
//
//	            beside the start   of the machine's memory   of one processor
//	a proof     321 MiB            342 MiB                   1.4 s
//	a reading   258 MiB            279 MiB                   3.5 s
//	a delivery  1 MiB              32 MiB                    0.4 s
//
// All of them had room with 384 MiB, and may have 512. With 320 two had not. At most two
// emails are open at once, so what strangers send takes 700 MiB of a machine at most, and each
// delivery beside them 32.
package mailserver
