package door

import (
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// Outcome is what became of a connection or of a message. The set is closed, since it is
// what the engine counts by. One that a fixed rule says no by is also the reason in the
// book's line about that email ([email.Arrival.Rule]).
type Outcome string

// What becomes of a connection. All but the first two end it.
const (
	// Open is one that began to bring a message, and Silent one that left without: a load balancer
	// that looks whether the server is well, somebody who looks who is there, or one who said nothing
	// while others found no room ([Talk.HangUp]).
	Open   Outcome = "open"
	Silent Outcome = "silent"
	// Closed is that no email may come at this moment, or not any more ([Company.Now]).
	Closed Outcome = "closed"
	// PrivateClient is one whose address is from inside a network and who wants to bring a message,
	// or finds no place to say so. Nobody can tell who wrote it: a load balancer hides the other server's.
	PrivateClient Outcome = "private_client"
	// NoProxyLine is one that a load balancer brought which has to say whom it brings, and didn't.
	// UnlistedProxy is one that says it, and that nobody has listed, so that it isn't believed.
	NoProxyLine   Outcome = "no_proxy_line"
	UnlistedProxy Outcome = "unlisted_proxy"
	// Busy is one that finds no room beside those of others, and NetworkBusy one too many from its
	// network.
	Busy        Outcome = "busy"
	NetworkBusy Outcome = "network_busy"
)

// A yes to a message.
const (
	// Accepted is one that its agent gets, and Held one that no agent does: its sender
	// hears the same.
	Accepted Outcome = "accepted"
	Held     Outcome = "held"
	// Automatic is an automatic reply, and Returned a mail server's notice that it could
	// not deliver an email of the company's. Of both only that they came is kept.
	Automatic Outcome = "automatic"
	Returned  Outcome = "returned"
	// Again is one that was taken before, and whose sender did not hear it.
	Again Outcome = "again"
	// Dropped is one at a private address from anybody but the system or site that may write
	// there. THIS COUNT IS ALL THAT IS KEPT OF IT. It is a yes, since some mailing services
	// never write to an address again that refused them once.
	Dropped Outcome = "dropped"
)

// "Later": the other server keeps the message, and tries again.
const (
	// Alone is a recipient whose messages are held to other rules than those of the first
	// one: a return address, a private one, or postmaster beside an agent. It gets the message
	// by itself.
	Alone Outcome = "alone"
	// LaterDirectory, LaterChecks, LaterBook and LaterServer are that [Company], [Checks],
	// [Book] or [Mail] could not answer. The book can't yet for a notice whose email is leaving.
	LaterDirectory Outcome = "later_directory"
	LaterChecks    Outcome = "later_checks"
	LaterBook      Outcome = "later_book"
	LaterServer    Outcome = "later_server"
	// LaterPlace is that no place at the check is free that it could have, LaterRoom that a limit is
	// used up that opens again within a day, and LaterDNS that a DNS server was silent.
	LaterPlace Outcome = "later_place"
	LaterRoom  Outcome = "later_room"
	LaterDNS   Outcome = "later_dns"
	// LaterClosed is [Closed] for an email that was to begin, or to be taken.
	LaterClosed Outcome = "later_closed"
	// LaterWord is that the check gave no word, none in time, or one that is about too little by now
	// ([email.Joined]).
	LaterWord Outcome = "later_word"
	// LaterFault is a fault in this program, which ended the talk it happened in.
	LaterFault Outcome = "later_fault"
	// Unfinished is a message that did not come whole, or that nobody waits for any more: its
	// sender broke off, the mail server turned it away in words of its own, as one that is too
	// long, or this server stops. Only in the last case does a client hear this one.
	Unfinished Outcome = "unfinished"
)

// "No", for good.
const (
	NoSuchAddress Outcome = "no_such_address"
	// Broken is a message that can't be read in one way, wears out whoever reads it, or goes
	// round in a circle, and TooLong one that is too long to be read. NoWriter is one whose
	// From line has no address, more than one, or one that is none.
	Broken   Outcome = "broken"
	TooLong  Outcome = "too_long"
	NoWriter Outcome = "no_writer"
	// FromHere says it is from the agents' own mail domain, and comes from outside.
	FromHere Outcome = "from_here"
	// Unproven is a writer nothing proves, OtherDomain one beside whom another domain is
	// proven, and OwnDomain one at the company's own domain without both proofs.
	Unproven    Outcome = "unproven"
	OtherDomain Outcome = "other_domain"
	OwnDomain   Outcome = "own_domain"
	// A file that nobody should open. SealedArchive is one that may have a password, and that
	// nobody here can look into.
	Program       Outcome = "program"
	Script        Outcome = "script"
	Macros        Outcome = "macros"
	LockedArchive Outcome = "locked_archive"
	SealedArchive Outcome = "sealed_archive"
	// Bulk is a newsletter, mass mail or an automatic notice.
	Bulk Outcome = "bulk"
	// ShutOut is a writer of whom the check stopped several, NoRoom a limit that is used
	// up for more than a day, and Stopped one that the check stopped.
	ShutOut Outcome = "shut_out"
	NoRoom  Outcome = "no_room"
	Stopped Outcome = "stopped"
)

// notNow is what a client hears where the reason is the company's own.
const notNow = "The message can't be taken at the moment. Try again later."

// goodClient, goodSender and goodRecipient are a yes to a part of what it takes to bring a message.
// More questions follow, so none is counted.
var (
	goodClient    = smtptalk.Answer{Code: yes, Enhanced: "2.0.0", Text: "Go on."}
	goodSender    = smtptalk.Answer{Code: yes, Enhanced: "2.1.0", Text: "Go on."}
	goodRecipient = smtptalk.Answer{Code: yes, Enhanced: "2.1.5", Text: "Go on."}
)

// line is what a client hears for an outcome, with the code of RFC 3463 beside SMTP's own.
type line struct {
	outcome  Outcome
	code     int
	enhanced string
	text     string
}

// words are the lines for all outcomes. With the two above they are ALL THAT THE DOOR EVER
// SAYS TO A STRANGER, but for where a person can turn.
//
// Each is for the person who gets it back from their own mail server, and speaks of the
// message. A mailing service that is told something about an address may never write there
// again, so only the one about an address that isn't there does that. UNTIL stands for how
// long.
var words = []line{
	{Open, 250, "2.0.0", "Go on."}, // as the ones above say it
	{Silent, 250, "2.0.0", "Go on."},
	{Closed, 421, "4.3.2", notNow},
	{PrivateClient, 421, "4.7.0", "This connection comes from inside a network, so nobody can tell who wrote. Try again later."},
	{NoProxyLine, 421, "4.7.0", "This connection doesn't say which server it comes from, so nobody can tell who wrote. Try again later."},
	{UnlistedProxy, 421, "4.7.0", "Nobody has said that this connection's word on where it comes from counts, so nobody can tell who wrote. Try again later."},
	{Busy, 421, "4.3.2", "There are too many connections at the moment. Try again later."},
	{NetworkBusy, 421, "4.7.0", "There are too many connections from your network. Try again in a few minutes."},

	{Accepted, 250, "2.0.0", "Message accepted."},
	{Held, 250, "2.0.0", "Message accepted."},
	{Automatic, 250, "2.0.0", "Message accepted."},
	{Returned, 250, "2.0.0", "Message accepted."},
	{Again, 250, "2.0.0", "Message accepted."},
	{Dropped, 250, "2.0.0", "Message accepted."},

	{Alone, 452, "4.5.3", "Send the message once more for this recipient alone."},
	{LaterDirectory, 451, "4.3.0", notNow},
	{LaterChecks, 451, "4.3.0", notNow},
	{LaterBook, 451, "4.3.0", notNow},
	{LaterServer, 451, "4.3.0", notNow},
	{LaterPlace, 451, "4.3.2", notNow},
	{LaterRoom, 451, "4.7.0", "We take no more messages for the moment. Try again later."},
	// The code is what RFC 7208 has for it (section 8.6).
	{LaterDNS, 451, "4.4.3", "The DNS gave no full answer, so nobody can tell who wrote. Try again later."},
	{LaterClosed, 421, "4.3.2", notNow},
	{LaterWord, 451, "4.7.0", "Our automatic check of the message needs more time. Try again in a few minutes."},
	{LaterFault, 421, "4.3.0", notNow},
	{Unfinished, 451, "4.3.0", notNow},

	{NoSuchAddress, 550, "5.1.1", "There is no such address here."},
	{Broken, 550, "5.6.0", "Message not accepted: it is broken, has too many parts, or came through too many servers."},
	{TooLong, 552, "5.3.4", "Message not accepted: it is too large, or what is packed in it is."},
	{NoWriter, 550, "5.6.0", "Message not accepted: its From line has to name exactly one writer."},
	{FromHere, 550, "5.7.1", "Message not accepted: its From line names our own mail domain, and no such message comes from outside."},
	// The code is RFC 7372's for a message that no proof holds for.
	{Unproven, 550, "5.7.26", "Message not accepted: neither SPF nor DKIM proves that it comes from the domain in its From line."},
	{OtherDomain, 550, "5.7.26", "Message not accepted: what SPF or DKIM proves is another domain than the one in its From line."},
	{OwnDomain, 550, "5.7.26", "Message not accepted: its From line names a domain of ours, and that takes both SPF and DKIM."},
	{Program, 550, "5.7.1", "Message not accepted: it carries a program."},
	{Script, 550, "5.7.1", "Message not accepted: it carries a file with a script in it."},
	{Macros, 550, "5.7.1", "Message not accepted: it carries an Office file with macros."},
	{LockedArchive, 550, "5.7.1", "Message not accepted: it carries an archive with a password."},
	{SealedArchive, 550, "5.7.1", "Message not accepted: it carries an archive that nobody here can look into. Send its files as they are, or as a zip."},
	{Bulk, 550, "5.7.1", "Message not accepted: newsletters, mass mail and automatic notices are not read here."},
	{ShutOut, 550, "5.7.1", "Message not accepted: our automatic check stopped several messages of yours, so none is taken UNTIL."},
	{NoRoom, 550, "5.7.1", "Message not accepted: we take no more messages UNTIL."},
	{Stopped, 550, "5.7.1", "Message not accepted by our automatic check. Wrong?"},
}

// Outcomes is every [Outcome].
func Outcomes() []Outcome {
	list := make([]Outcome, len(words))
	for i, w := range words {
		list[i] = w.outcome
	}
	return list
}

// OfConnection is whether o is what became of a whole connection, and not of one message or
// recipient.
func (o Outcome) OfConnection() bool {
	switch o {
	case Open, Silent, Closed, PrivateClient, NoProxyLine, UnlistedProxy, Busy, NetworkBusy:
		return true
	default:
		return false
	}
}

// Valid reports one of [Outcomes].
func (o Outcome) Valid() bool { return slices.Contains(Outcomes(), o) }

// verdict is what the door came to about one connection or message. Without an outcome its
// questions go on.
type verdict struct {
	Outcome
	ref   string    // what finds the email again, for one that the check stopped
	until time.Time // when what is used up opens again
}

// stands is whether there is one, so that nothing more is asked.
func (v verdict) stands() bool { return v.Outcome != "" }

// isNo is whether v is a no for good.
func (v verdict) isNo() bool { return v.answer("").Code >= 500 }

// answer is what a client hears, with where a person can turn and what to name there.
func (v verdict) answer(contact string) smtptalk.Answer {
	at := slices.IndexFunc(words, func(w line) bool { return w.outcome == v.Outcome })
	if at < 0 {
		return smtptalk.Answer{} // which is no yes
	}
	w, until := words[at], "for now"
	if !v.until.IsZero() {
		// With the hour and the zone, since a day alone is another one elsewhere.
		until = "until " + v.until.UTC().Format("2 January 2006 15:04 MST")
	}
	text := strings.ReplaceAll(w.text, "UNTIL", until)
	if contact != "" && w.code != yes {
		text += " Contact: " + contact // without a full stop, which programs take for a part of a link
	}
	if v.ref != "" {
		text += " Ref " + v.ref
	}
	return smtptalk.Answer{Code: w.code, Enhanced: w.enhanced, Text: text}
}

const yes = 250
