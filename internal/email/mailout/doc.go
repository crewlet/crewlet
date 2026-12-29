// Package mailout makes an email of what an agent wrote, and takes it to the receiver's own
// mail server. [Faults] holds the words to the rules that need no model. [Compose] writes the
// finished email, which the check reads and which is kept, and [Envelope] what is said about
// it to the receiver's mail server. [Sign] signs it, at each try anew, with a key that
// [NewKey] made, and [Selector] and [KeyRecord] are the DNS entry that goes with the key.
// [Road.Try] is one try to deliver it, and [Relay.Try] one through a relay. The package keeps
// nothing but what the last login there came to, logs nothing, and has its caller say whether an
// email may go.
//
// # The fixed rules
//
// No password, key or token leaves that its shape gives away, or that the caller says is one of
// Crewlet's, and a link leaves only where the agent has read it: one that it made up leads nowhere
// or to somebody else, and one that it built can carry what it knows to whoever owns the site.
// Text decides both, so they come before the check and cost nothing. They are a net and no wall. A
// secret that somebody spelled another way is one that only the check may see, and so is one so short
// that it stands in half of all texts, which the caller doesn't name. So is a link that opens
// something for whoever has it, as one with ?token= in it does: it may be made for the receiver, and
// no rule can tell.
//
// A LINK IS WHAT SOME MAIL PROGRAM OPENS, and programs differ in where one begins and ends.
// Android and Thunderbird are the two whose code can be read. What touches a link and one of
// them takes for a part of it has to stand in the same source, or a link that was read would
// carry what was not.
//
// Each fault is a sentence for the agent: where it is, what to do, and what to do if the
// rule is wrong. The secret is not in it, since what a tool answers is kept with the run,
// and neither is anything that stands behind one.
//
// # What every email says
//
// The first line says that an AI agent wrote it and for which company, whatever the agent
// wrote and whoever reads it. People have a right to know that, in the European Union by
// law (Regulation 2024/1689, Article 50). Below the agent's words stand the company's own
// details, where it has written any, behind the line that mail programs know a signature
// by (RFC 3676 section 4.3).
//
// NOTHING IS QUOTED OF THE EMAIL THAT IT ANSWERS. The check reads all that the agent wrote, and
// is not shown that email, so whoever wrote it does not talk to the check through this package.
// Only an answer has their subject, and the check is not shown that either.
//
// # Bytes
//
// THE SAME EMAIL IS THE SAME BYTES each time it is composed: its date is the email's own
// and not the clock's, and its Message-ID is made of the email's id. So a second copy is known for
// one by its Message-ID.
//
// The words arrive as they were given. They have the one form of an agent's words by then
// ([mailtext.PlainText]), and [Compose] refuses any other: the rules, the check and the book have
// read them before it, and what it would change they had read as something else.
//
// It is plain text, UTF-8 in quoted-printable, so what goes over the wire is ASCII in short
// lines that no server on the way has a reason to change. A changed byte breaks the
// signature. A paragraph is one line however long it is, and the reader's program wraps it
// to the width it has. Lines cut at a fixed width look torn on a phone, and format=flowed,
// which was made against that, is one that not every program reads.
//
// # Header lines
//
// NO WORD REACHES A HEADER LINE AS IT STANDS. An address is one that mailtext read. The
// subject and a name are put on one line, and encoded (RFC 2047) where they hold anything but
// plain signs, or what a reader would decode. An id of another message, which a stranger
// wrote, can't be encoded: one with any such sign in it, a blank or a bracket is left out.
// There is one receiver.
//
// The engine's own fixed sentence is an automatic reply and says so (RFC 3834), and has no
// return address, so two machines that answer each other stop at the first answer. NO CHECK READS IT, SO
// IT HAS NO WORD THAT SOMEBODY OUTSIDE WROTE. That is why its subject is the engine's own, where section
// 3.1.5 there has an automatic reply repeat the one that it answers. The ids of the messages before it
// keep it in its thread.
//
// # The signature
//
// DKIM (RFC 6376) with RSA of 2048 bits, relaxed in the header and in the body. The lines
// that a reader is shown, or that say how the text is to be read, are named once more than
// they stand there. One that is added on the way then breaks the signature (section 8.15).
// It ends after two days, since it holds on a copy that anybody sends on to anybody.
//
// A key goes by a name that is made of it. So a company whose key was lost has an entry
// missing in its DNS, which is easy to see, and not one that is wrong.
//
// The code is the package's own. go-msgauth, which mailproof checks with, takes the time of
// a signature from its own clock, and writes the names of the signed lines as one long word
// that a server on the way may break. The tests hold it to that library.
//
// # The way out
//
// The receiver's domain names its mail servers in the DNS, so anybody can have the engine
// connect to an address of his choice. ONLY PUBLIC ADDRESSES ARE DIALLED (ADR-0072): each
// is judged when the DNS has named it, and again where the connection is made. They are of
// IPv4, which is all that the sending domain's own entries speak for.
//
// The engine opens the connection, and somebody else speaks on it ([Carrier]), in a process
// that holds no secret. It is handed the signed email and no key. It is not handed the end
// of the email before the caller has said that it may go, and a text without its end reaches
// nobody. That is for a talk that breaks off and for two servers that have the same email,
// and not for a process that somebody else has taken over: it can guess the sign that is
// missing. It has no more by that than the one email, which was checked, and the one server.
//
// A domain that says it takes no email, or names no server with a public IPv4 address, is a
// no at once and for good. One whose DNS or whose servers are silent is not, and neither is
// one with more servers than a try asks: then nobody knows, and the email goes later.
//
// Encryption is taken wherever it is offered, and where it fails the email goes in the
// clear, as smtptalk says why.
//
// # Through a relay
//
// Many hosts keep port 25 shut. A company there has an account at a mail server that others run,
// and [Relay] takes the same signed email to that one, whomever it is for. The settings name it,
// and no stranger does, so it is dialled where it stands, also inside the company's own network.
//
// NOTHING GOES TO IT WITHOUT A CERTIFICATE FOR ITS NAME, and there is no way on in the clear: the
// engine is about to say a password there, and every email of the company goes the same way. The
// engine logs in itself and keeps the connection, and what it is encrypted with. The process that
// speaks with the relay does so through the engine ([RelayCarrier]), and holds no secret here either.
//
// WHAT IS WRONG WITH THE ACCOUNT ENDS NO EMAIL, where the relay says it before the email begins. A
// password that is wrong today is right once somebody has mended it, so the email waits, and
// [Relay.Shut] and [Relay.Check] say what has to be done. A login that was refused is not said again
// for ten minutes, by however many emails wait: a relay that hears a wrong password often locks the
// account. A no behind the whole email ends that one, as anywhere else, though some relays say
// only there that they want none from a domain: nobody can tell the two apart.
package mailout
