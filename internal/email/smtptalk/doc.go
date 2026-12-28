// Package smtptalk speaks SMTP with other mail servers: [Server] takes messages from
// them, and [Deliver] hands them one. Each works on a connection that somebody else
// opened, opens nothing itself, and closes it at the end. [LogIn] alone hands it on.
//
// It decides nothing about a message. The receiving half asks a [Door] at every step,
// and the sending half says what the other server answered. It is made for one process
// that is kept away from everything else and holds two hundred talks beside each other:
// a talk shares nothing with another one, every wait for the other side has an end, and
// what a talk holds does not grow with what the other side sends.
//
// # A yes is the door's
//
// NOTHING IS "250" BEFORE THE DOOR SAID SO. With its answer to the last byte a server
// takes the message over (RFC 5321 section 4.2.5), and the other one forgets it. So an
// [Answer] that is none becomes "try again later", and so does a yes to a message that
// was not read to its end. The [Door] is told where the client seems not to have heard what
// it said: the client had closed its side, the answer could not be sent, or something was
// wrong with the message and the server said so itself. It is not told where nobody can
// know: the answer went out and the connection broke behind it, or the client had sent its
// next command along with the message (RFC 2920 section 3.1) and left. A message that comes
// a second time can be told by its Message-ID.
//
// # Where a message ends
//
// A MESSAGE ENDS AT CRLF.CRLF AND NOWHERE ELSE. A server that takes an LF alone for a
// line end can be sent two messages where the server before it saw one, and the second
// comes with the good name of the first: SMTP smuggling (CVE-2023-51764 and its like). A
// bare CR, a bare LF or a NUL has the message refused here, behind its real end. It is
// never mended, since two programs that mend it differently read two different messages.
// The end of a connection is not the end of a message either.
//
// That is why the reader is the package's own. The one of net/textproto takes an LF for a
// line end. go-smtp always offers CHUNKING, and there (v0.26.0) hands over a chunk that
// the connection cut short as if it had come whole.
//
// # What is offered
//
// PIPELINING, SIZE, 8BITMIME, ENHANCEDSTATUSCODES, and STARTTLS where the [Server] has
// something to encrypt with. Encryption is never demanded, which RFC 3207 section 4
// forbids a server that the whole world writes to. SMTPUTF8 is not offered, since
// mailtext reads no such address, and neither are CHUNKING, AUTH and EXPN; the answer to
// VRFY is 252. Nothing is relayed unless the door takes the recipient. Behind STARTTLS
// nothing counts that was said in the clear, except towards the limits.
//
// A message has one line on top that this server wrote, Received (RFC 5321 section 4.4).
// Everything under it is the stranger's, so a message that begins with a space or a tab,
// which would go on with that line, is refused as one with a bare LF is. Whoever wants to
// stop a message that goes round in circles counts those lines with mailtext, the one
// reader of header lines; RFC 5321 section 6.3 names 100 as the number.
//
// # Who does not listen
//
// Many a web server sends a request to an address that a stranger names, with words of the
// stranger's in it, and such words can be a whole talk. The message would come from that
// server, which SPF lets speak for its domains. But whoever has written a talk down waits
// for nobody. So a talk ends where the client says something before the greeting, or behind
// EHLO, HELO, STARTTLS or DATA before that has its answer. An honest one does not: Postfix
// refuses it by itself since 3.9 (smtpd_forbid_unauth_pipelining), and only a server that
// offers PIPECONNECT, as Exim does, lets a client begin early. It is watched for a moment
// each time, and what a slow network brings later is not noticed. What comes along with
// STARTTLS may also have been put there by somebody between the two servers (CVE-2011-0411).
//
// A client that waits for the greeting alone, as one of FTP does, says a word of its own
// first. A first line that is no command of SMTP ends the talk too, as those of HTTP do with
// Postfix (smtpd_forbidden_commands).
//
// # What a stranger may cost
//
// Every limit stands in limits.go with its reason. A client over one hears a 421 or a
// 452, or a 552 where its message is too large and a 501 where its name is too long. It
// hears nothing only where nothing can be said, which is in the middle of a handshake, and
// where it does not take its answers. A server that stops says 421 where it waits for a
// client, and 451 to a client that waits for the door.
//
// The pace of a message is Postfix's (smtpd_min_data_rate). A client has three minutes to
// be silent in, spends them by waiting and earns them by sending, so one that stumbles is
// not cut off, and one that sends a byte a second is after three minutes.
//
// TLS has no limit of its own that would do: it keeps what it made of a hello until the
// handshake is over, and any message until that is whole. So it may bring 20 KiB and no more
// before there is a word of the talk in them, whenever that is.
//
// A talk that hangs in the middle of a message holds some 24 kB, an encrypted one some 65
// kB, or 90 behind a long hello, and a delivery some 45 kB. One that hangs in the middle of
// a handshake holds up to 350. That is measured with 200 of each on 28 December 2026
// (linux/amd64, Go 1.27.5), and what the door keeps comes on top.
//
// # What became of a message
//
// [Deliver] sends one message to one recipient, byte for byte, since it is signed: only
// a dot that begins a line is doubled. Its [Result] is one of four. [Delivered] takes a
// 250 to the end of the message, and nothing else is one. [Unsure] is what is left where
// the talk breaks behind the last byte and before the answer (RFC 1047): the caller sends
// the message again, and now and then it arrives twice, which is better than never.
//
// [Result.Step] tells a no to us from a no to an address. A server that has something
// against the sender says so at the greeting or at MAIL, and some say it at RCPT, so
// [Result.NoSuchAddress] wants the code of RFC 3463 that says that nobody is there.
//
// Encryption is taken wherever it is offered. THE CERTIFICATE IS NOT CHECKED, because
// nothing says what to check it against: the name of a mail server comes from the DNS,
// where whoever can sit between two servers can often write too. Neither is an old version
// or cipher refused where the server knows no other, as with Postfix (smtp_tls_protocols),
// since the message would go in the clear instead (RFC 9325 section 5.2). A server that
// takes back its offer is talked to in the clear. Where the handshake fails the connection
// is lost with it, and [Result.EncryptionFailed] tells the caller that a new one may do
// without.
//
// [Greet] says hello and leaves, which shows whether other servers can be reached at all.
//
// # A relay
//
// A relay is a mail server that takes email from its customers and hands it on, for a company
// whose own server can't get out at port 25. [LogIn] opens an [Account] there, and [Deliver] goes
// on from MAIL FROM over the same connection ([Delivery.Ready]).
//
// THERE THE CERTIFICATE IS CHECKED, and nothing is sent without a good one: neither the user name
// and password nor the email. The settings say which name the relay has to have, so here is
// something to check against, and a relay has every email in its hands. An old version of TLS is
// refused for the same reason, since the choice is not between that and the clear but between
// that and nothing. [NoLogin] says what was in the way, and never in the relay's words.
//
// The two are apart because the caller has them in two processes: the one that knows the password
// reads what the relay answers to a login, which is some lines of numbers, and never an email.
//
// net/smtp has a client, and it is not enough: it asks for SMTPUTF8 wherever that is
// offered, turns a bare LF into a CRLF, reads a line of any length, and does not say
// whether a connection broke before the end of a message or behind it.
package smtptalk
