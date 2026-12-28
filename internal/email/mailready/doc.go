// Package mailready says what has to stand in the DNS, and at the host of a mail server,
// before a company's agents have email, and whether it stands there. [Entries] is what an
// administrator enters, ready to paste, and [Judge] asks the DNS about each of them. [Here]
// is whether the mail server's name leads to the server that asks, and [Named] and [Lists]
// say which servers the entries mean. The package changes nothing and keeps nothing.
//
// # What each entry is for
//
// Other mail servers believe an entry of a domain, and nothing else that somebody says of
// himself (internal/email/mailproof).
//
//   - MX and A lead whoever writes to an agent to this server.
//   - SPF lists the addresses that the domain's email comes from (RFC 7208), and DKIM holds the
//     other half of the key that each email is signed with (RFC 6376). Either proves an email.
//     Both are asked for, since each fails somewhere: SPF where an email is sent on, a
//     signature where something on the way changes a line.
//   - DMARC asks others to refuse what neither proves (RFC 9989).
//   - The reverse name of the address is no entry of the company's: whoever rents out the
//     address sets it. Large mail servers take nothing from an address without one.
//   - CAA is advice, and holds nothing back ([TestCAA]).
//
// # What the values are
//
// An address of ours is written as an address (`ip4:`), which costs whoever checks it no
// further question. Where this server doesn't know its own address, the entry names the
// server (`a:`), which is as good. All else is refused (`-all`), since nobody but the
// company's mail servers writes as an agent. For the same reason DMARC asks for `p=reject`.
//
// There is no SPF entry for the server's own name, by which an email without a return address
// is judged (RFC 7208 section 2.4): its signature proves that one.
//
// # Behind a relay
//
// A company's email may leave through a mail server of somebody else's ([Want.Relay]). The SPF
// entry has to list that one's servers then, and which they are stands on its owner's pages alone.
// So [Entries] has no value for it, and [Judge] finds what is wrong for sure: no entry, one that
// can't be used, and one that lists nobody but the company's own servers, as it was right before.
// The signature proves each email all the same, but many refuse one by SPF before they have it. The
// address of our own server is nobody's concern then, and so is its reverse name.
//
// # How they are judged
//
// BY WHAT OTHERS WILL SEE, never by comparing texts: a sample is signed with the company's key
// and proven over the entries as they stand, by the same code that proves everybody else's
// email. An entry that is written another way and does the same is right. The SPF entry behind a
// relay alone is read.
//
// NOBODY SAID IS NOT NO, as everywhere here: a DNS server that is away makes no entry wrong.
//
// WHAT SOMEBODY ALREADY HAS IS NAMED and never called missing: an entry that sends the domain's
// email elsewhere, or that says that it takes none, may be there on purpose. Nothing of it
// is repeated but names and addresses.
//
// Each answer is one or two sentences for somebody who knows nothing of email: what stands
// there, and for a no what to do, with the entry in it.
package mailready
