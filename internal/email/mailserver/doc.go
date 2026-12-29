// Package mailserver opens what strangers send, and carries what the engine sends them, in
// processes that can reach nothing. A [Server] is the engine's side of these. Each is the
// engine's own binary started once more, as `crewlet email-worker`, behind the walls of
// internal/walled, which says what those are and what gets past them.
//
//   - A TALK takes an email from another mail server ([Server.Serve]), over a connection
//     that the engine accepted. The engine's own door says what is taken, and for whom.
//   - A PROOF says who wrote an email and what proves it ([Server.Prove]). It asks the DNS
//     through the engine.
//   - A READING says what stands in it ([Server.Read]).
//   - A DELIVERY hands an email to another mail server ([Server.Deliver]), over a connection
//     that the engine opened, or to the company's relay ([Server.Carry]), over one that the
//     engine has logged in on. Or it only says hello ([Server.Greet]).
//
// There is a new process for each of the last three, and none is kept for the next: whoever
// got into one would have the next stranger's email too. A start takes a tenth of a second,
// which is what it costs. ALL TALKS ARE IN ONE PROCESS, which lives as long as its engine. There
// may be 200 at once, and with one for each they would take two gigabytes before anybody has
// said a word.
//
// # What is on which side
//
// The engine opens no email. It takes and opens the connections, holds the file, asks the DNS,
// and judges. What it still reads of a stranger's itself is what a DNS server answers, by Go's
// own reader, and what these processes say.
//
// A process gets the email, how it came, and what the DNS says, all of it a stranger's anyway,
// or one email to deliver, which its receiver is to read. A talk gets its connection, whose
// that is, and the name that this server answers by. NO KEY, NO PASSWORD, NO ENVIRONMENT AND NO
// FILE REACHES ONE: the key that a talk is encrypted with its process makes for itself
// ([certificate]). The first message of its channel says what it is there for ([order]), and it
// does nothing else.
//
// AT THE COMPANY'S RELAY THE ENGINE LOGS IN ITSELF, since that takes a password, and encrypts the
// connection, since no process could go on with an encryption that another one began. So it hears
// the relay's answers up to the login, by [smtptalk.LogIn], and from then on it is a pipe between
// the relay and the process, which has one end of a connection that this machine has with
// itself. The email in it is one that the engine wrote, so nothing passes there that it did not
// have, and what the relay says to the email the process reads and not the engine.
//
// # Nothing they say is believed
//
// Whoever wrote an email may have got into the process that reads it. So each message is one
// that the job can say at that point, no longer than such a one is, with nothing in it that is
// not declared, and a result has to be one that there can be ([mailproof.Result.Valid],
// [mailread.Message.Validate], [smtptalk.Result.Valid]). ONE THING THAT COULD NOT BE SO ENDS
// THE PROCESS, and what it said before counts for nothing.
//
// The engine knows what a talk can ask next ([course]), and what it knows itself it does not
// ask for: who has connected is whom it took the connection from, and an email is for whom its
// door said yes to.
//
// A lie that could be so cannot be told from the truth, so this is what somebody who got in
// can still do. In a proof he can name another writer for the email that he sent, and in a
// reading another text. In a delivery he has the one email that was to go out, the talk with
// the one server it goes to, and the word on what became of it.
//
// WHOEVER GETS INTO THE TALKS HAS ALL OF THEM, for as long as that process lives. He can read what
// comes in, change it, say yes to an email that nobody here ever had, and bring one of his own
// over a connection that is somebody else's. An email that is proven by where it came from alone
// (SPF) may then be his, and one that is proven by its signature is not. So one that says it is
// from the company itself has to have both proofs (internal/email/door).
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
// A talk has nobody to tell. Where its process ends, all of them are cut, and whoever was to
// bring an email there brings it again. The next to connect has a new process at once. Behind a
// second end that comes soon there is none for a moment, and a longer one each time ([pause]):
// somebody who knows how to end it could else have this machine start one after the other.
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
// # Where an email is meanwhile
//
// In a file without a name on the disk of the engine's store ([Server.Keep]), from its first
// byte on until whoever has it closes it. So it is gone with the engine, whatever ends that. What
// strangers can take of the disk is limited ([mostTexts]), and it is never the last of it: a node
// that has none left commits nothing any more. Where there is no room an email is put off before
// it is sent.
//
// # The trial
//
// [Server.Try] sends one email that is built in through all four jobs, in processes of its own.
// The tries of the walls show that nothing gets out, and only this that work is possible behind
// them.
//
// # What it takes
//
// Measured from 27 to 29 December 2026 with the heaviest of the ninety emails that mailproof and
// mailread were measured with, each of 25 MB, on a server of twelve processors that others kept
// busy (linux/amd64, Go 1.27.5). It is the most of forty runs, and BenchmarkRoom does them again.
// The talks are encrypted, each behind the longest hello that is taken, and bring a megabyte each.
// Those that stop in the middle of it take no more, and those that stop in the middle of the
// handshake take the most memory.
//
//	                      beside the start   of the machine's memory   of one processor
//	a proof               321 MiB            316 MiB                   2.6 s
//	a reading             257 MiB            298 MiB                   4.1 s
//	a delivery            8 MiB              39 MiB                    0.4 s
//	200 talks             90 MiB             83 MiB                    3.1 s
//	200 in the handshake  130 MiB            143 MiB                   1.4 s
//
// The process of the talks takes 38 MiB of the machine's memory while nobody talks, and 177 where
// strangers make each of 200 hellos as heavy to keep as TLS lets them (internal/email/smtptalk).
//
// Two emails are worked on at once, so the heaviest that are known take 630 MiB of a machine.
// THAT IS NOT THE MOST THAT STRANGERS CAN TAKE. Somebody may find a heavier one, and what holds
// that is the limit: 512 MiB beside the start for each, so 1,080 for two. A server that has
// less to give runs out of memory by an email. A delivery may take 280 MiB, but nothing that a
// stranger sends is long there, so only somebody who got in has it take more than 39.
//
// A proof that waits for the DNS holds its email and some 10 MiB: 150 MiB for all the long ones
// together, and 10 for each short one, of which there are as many as the caller has at once.
//
// All of it together is [Memory], which a mail server keeps free of its machine's
// (internal/nodebudget).
package mailserver
