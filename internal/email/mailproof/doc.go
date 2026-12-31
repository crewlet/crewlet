// Package mailproof says who wrote an email and how that is proven, by SPF (RFC 7208),
// DKIM (RFC 6376) and DMARC (RFC 9989).
//
// [Check] is given the message, what is known of the connection that brought it, and
// somebody who answers DNS questions. It opens nothing itself, so it can run in a process
// without a network, which is where the words of a stranger should be read.
//
// # The writer is the From line and nothing else
//
// From is what a person and an agent take for the writer, so it is what has to be proven.
// There must be exactly one such line with exactly one address. Two are refused, not
// weighed against each other, because one mail program shows the first and another the
// last. The return address, Sender and Reply-To never make a writer. Another address on
// one of those two lines, or in the name beside the writer's, is reported as a sign.
//
// # What proves a writer
//
// Either of two things: the writer's domain lists the server that brought the message
// (SPF), or it signed the message (DKIM). Both prove a domain and not a person. Anybody
// can have both for a domain of his own and write another one into From, so a proof
// counts only where its domain is aligned with the writer's.
//
// A signature counts only where it is over the whole body (one with `l=` leaves the end of
// it open) and over each From and each Subject line there is. It is over the lowest lines
// of a name, so one that is put on top later changes what is read and not the signature.
// So where it is over one of the other lines that a message has once ([Lines]), no other of
// that name may say something else: with a new Date and Message-ID on top, an old message
// would pass for another one as often as somebody likes. SHA-1, an RSA key under 1,024
// bits (RFC 8301) and a time that has passed rule a signature out as well.
//
// A signature need not be over any of those other lines, and many honest ones leave some
// out. What such a line says may be somebody else's, so [Result.Unproven] names it: where
// an answer goes (Reply-To), or how the body is read (Content-Type), and with that which of
// the words in it. A line that somebody took out leaves no trace. A signature also holds on
// a copy that is sent on, to anybody and as often as somebody likes (RFC 6376 section 8.6):
// a proof says who wrote a message, and not to whom.
//
// NOR DO BOTH TOGETHER. The server that SPF finds in the domain's list may be one that sends
// on what others wrote, and the signature holds there too. So the lines are named whoever
// brought the message, and who sent it, to whom and when is for those who know the envelope
// (internal/email/door).
//
// In places more counts than the standards allow: a key that is marked as a test (`t=y`),
// or one that may sign for no name below its domain and does (`t=s`, RFC 6376 section
// 3.6.1), a server that an SPF record lists ahead of a mistake in it (RFC 7208 section 4.6)
// or behind more than two names that have no address (section 4.6.4), or a DMARC record with
// a tag in it twice. These and their like are in the hands of the domain's owner, and open his
// name to nobody else.
//
// In one place less counts than should. The DKIM library blanks what stands behind every
// `b=` in a signature line, not in the tag b alone (its issue 77). So an honest one does not
// hold where it has a copy of the date (`z=`, which PHPMailer adds by default) with a
// `Feb=20` in it. SPF may still prove such a message.
//
// # Which domains are aligned
//
// A domain is always aligned with itself. Two different ones are aligned if they are one
// owner's and the writer's domain has a DMARC record that does not ask for the very same
// (`aspf`, `adkim`). Who the owner is comes from a walk up the names, as RFC 9989 has it,
// `psd` included. Without a record nothing says where an owner's part of the DNS begins, so
// only the same domain counts.
//
// The list at publicsuffix.org comes before all that, which is stricter than the
// standard. Two names that were registered apart are never one owner's, whatever a record
// above them says. The list takes no question either, so a DNS server that is silent cannot
// leave open whether a stranger's domain is the writer's.
//
// Nor are two customers of a service that shares its domain out among them, such as two help
// desks at zendesk.com ([mailtext.Owner]). The service has one record above all of them, by
// which they would be one. It speaks itself for each of them where that record lets it: it
// signs what they send with its own name, and most of their emails have no other signature.
//
// What the record asks to be done with a message that is not proven (`p`) is reported and
// decides nothing.
//
// # Yes, no, and nobody can tell
//
// A domain without a record is a no. A DNS server that does not answer is [Unknown],
// because the answer may have been a yes: whoever turned such a message away for good
// would lose honest mail each time a DNS server is down. It is the sum only where nothing
// else proves the writer and the missing answer could have. While a key's server is silent
// nobody checks whether the message was changed either, so a changed one is Unknown until
// it answers.
//
// Silence never becomes a yes or a no. Where nobody can say what the client's own name is,
// SPF goes on to the next term (RFC 7208 section 5.5), and a server that one of those lists
// passes. If none does it is Unknown, since `ptr` may have listed the name. So a stranger
// with a silent reverse zone is put off, not refused, by a domain that has that term.
//
// A client address that is not one on the public internet ([httpx.Public]) is Unknown as
// well, before anything else is looked at. It is not the other server's but that of a load
// balancer or a proxy on the way, so the mistake is on this side and no message should be
// lost for it.
//
// # What a stranger can make it cost
//
// The writer of a message chooses which DNS questions it takes and how much there is to
// compute, so both have limits. A message takes at most [MaxQuestions], one after another,
// and none twice. At most [MaxSignatures] of its signatures are looked at. The DKIM library
// looks for each line that a signature names among all the lines it is given. It is given
// only the ones that are named, so its time does not grow with the rest of the header.
//
// Measured on one core of a small server, the worst message of 25 MB takes a second. The
// process then has 310 MB of memory at most, where the body is nothing but line ends, and
// 115 MB where it is text.
package mailproof
