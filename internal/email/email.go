// Package email is agents' email: the address an agent has, the names no agent may
// have, and what holds for every email the engine carries (ADR-3915).
//
// Every agent has one address, its handle at the company's mail domain ([Address]).
// People have none here: they keep the email they have. The `email` a seat's block may
// hold is a label for commits and outside apps, and never this address. One switch in
// the company document covers all of it, `email.enabled` (internal/config,
// docs/concepts/email.md), and an administrator's stop beside it holds email back at once
// (coord.EmailStops). The engine asks for both right before each step that can't be taken
// back. This version of Crewlet can't run email yet, so it refuses to have it turned on.
//
// What follows binds every part of the engine that carries an email.
//
// # The way of a message
//
// It is one way, and nothing takes part in it but the engine and the other side's mail
// server. In: port 25 leads to a mail server that is a process of the engine's own
// binary. Fixed rules come first and ask no model. The company's checking model reads
// what they let through, and a second one has to agree before it is refused. Then it is
// stored, and wakes the agent it was written to for a normal turn. Out: fixed rules and
// the checking model come before the message is signed and goes to the receiver's own
// server. No person stands on the way.
//
// # The five rules
//
//   - THE MAIL SERVER IS WALLED OFF. What a stranger sends is opened only in a process
//     that can reach nothing and holds no secret. The engine hands that process bytes,
//     takes its result, and opens no message itself.
//   - NO WORD OF AN EMAIL REACHES AN AGENT UNCHECKED, AND NONE OF AN AGENT'S LEAVES
//     UNCHECKED. No answer from a check is never a yes: the message waits, in both
//     directions. What no agent reads or wrote needs none: a fixed sentence of the
//     engine's own, an automatic reply, and a notice of failed delivery. Of the reply an
//     agent hears nothing, and of the notice why its email came back, as one of the
//     reasons that Crewlet has words for.
//   - AN ANSWER GOES ONLY TO THE ADDRESS THAT WROTE. Work that an outsider's email
//     started can send email to that outsider alone, and to none of the company's own
//     people either, also after it was handed on inside Crewlet.
//   - NOBODY IS LEFT WITHOUT A WORD. A writer gets a refusal from their own mail server,
//     an answer, or after 24 hours one fixed sentence with the company's contact. That
//     sentence doesn't go where nothing shows that they sent their email here ([Message.Stray]).
//   - LIMITS ARE CODE, for each writer, thread, agent and company, and never something a
//     model is asked to keep to.
//
// There is no wall around the agent. It has every tool it always has, so words that get
// past the checks can use them. The checks make that rare. They can't rule it out.
//
// # What is never logged
//
// What a message says, its subject, the names of its files, and every address but the
// company's own. It is somebody's private mail, and a stranger's words in a log line
// would be read there as the engine's. A log line and an error name the rule a message
// broke and the engine's own id for it.
package email

import (
	"slices"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// MaxDomain is the longest a company's mail domain may be, in bytes. RFC 5321 leaves an
// address 254 (a path of 256 with its two brackets, section 4.5.3.1.3), and the longest
// handle and the @ take 65 of them. A longer domain would leave some agents without an
// address.
const MaxDomain = 254 - len("@") - mailtext.MaxLocal

// Address is the address of the agent with handle at the company's mail domain. Every
// handle is a name an address may have, so an error says that one of the two is no
// handle or no domain. It is a [mailtext.ErrAddress].
func Address(handle, domain string) (mailtext.Address, error) {
	return mailtext.ParseAddress(handle + "@" + domain)
}

// ReservedNames are the names no agent may have while its company has email, since each
// says something at a mail domain that is not that an agent reads it.
var ReservedNames = []string{
	// RFC 5321 (section 4.5.1) has every mail server take mail for postmaster, and others
	// report to abuse what a domain does (RFC 2142, section 4). One agent the company names
	// reads both.
	"postmaster", "abuse",
	// Where a certificate authority may write until 15 March 2028, to postmaster as well,
	// and give a certificate for the domain to whoever answers (CA/Browser Forum, Baseline
	// Requirements, section 3.2.2.4.4). Any stranger can order one, the email about it is
	// genuine, and an agent that opens its link has let them have it.
	"admin", "administrator", "webmaster", "hostmaster",
	// What mail servers write a notice of failed delivery as, so an agent's own email would
	// be taken for one and answered by nobody.
	"mailer-daemon",
	// Each says that nobody reads an answer.
	"noreply", "no-reply",
	// What the commits the engine makes itself are signed as (`engine@<domain>`).
	"engine",
}

// Reserved is whether handle is one of [ReservedNames].
func Reserved(handle string) bool { return slices.Contains(ReservedNames, handle) }
