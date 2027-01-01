package book

import "time"

// The figures of the book, each with its reason. "Nobody has measured it" marks one that
// was chosen without a figure from outside, and that a company's own mail may prove wrong.

// pageSize is how many due rows are read at once: more than are due at one moment in a company
// that receives a few hundred emails a day, so one question is enough as a rule. What can't
// go now is passed over, and hides nothing behind it. Nobody has measured it.
const pageSize = 64

// How long somebody waits, and how long a step may take.
const (
	// AnswerWithin is when whoever wrote has to have heard something. Their own mail server
	// told them that the email was taken, so nobody else will tell them that it was not.
	AnswerWithin = 24 * time.Hour
	// TakenWithin is how long an email of a site waits for the run that signed up there to take
	// it, before it wakes its agent. One question for it waits for four minutes
	// (internal/agent/builtin), so what comes between two questions is still there for the next.
	// Nobody has measured it.
	TakenWithin = 5 * time.Minute
	// SentAgainAfter is how long a wake that was let go waits before it is sent once more. What
	// fills its agent's inbox waits for email too, which a stop keeps away for longer and a start of
	// the engine for less. Nobody has measured it.
	SentAgainAfter = 5 * time.Minute
	// TriedAgainWithin is the longest time from one try to deliver an email to the next ([waits]).
	TriedAgainWithin = 3 * time.Hour
	// longestWait is the longest that any step waits, so that nothing which goes wrong is
	// looked at later than a day after. It is also the longest for which another mail server
	// is told to come again: that of Microsoft 365 gives up after a day.
	longestWait = 24 * time.Hour
	// aheadOfTime is how far ahead a time may be before a clock that ran ahead must have
	// written it. An hour is more than two clocks of one company differ by. Nobody has
	// measured it.
	aheadOfTime = longestWait + clockError
	clockError  = time.Hour
	// checkClaim is how long a check is its claimer's: well over what the engine gives one, its
	// wait for a free slot included (emailCheckTime in internal/engine). Nobody has measured it.
	checkClaim = 5 * time.Minute
	// vainRest is the longest that an email waits for its next check after one that gave no
	// word. Somebody may wait for it, so it leaves within the hour once a model that failed
	// works again. Nobody has measured it.
	vainRest = time.Hour
	// tryClaim is the least that a delivery is its claimer's. A try ends after 15 minutes,
	// since the answer to a whole email alone may take ten (RFC 5321 section 4.5.3.2.6),
	// and five are left for what two servers' clocks differ by.
	tryClaim = 20 * time.Minute
	// rewriteWait is how long an agent has to write other words before it is told that they
	// are wanted. The run that wrote the first ones hears it within four minutes and is
	// usually still at it. Nobody has measured it.
	rewriteWait = 15 * time.Minute
	// placesWait is when an email is looked at again that only answers still to come leave
	// no room for, and one whose day is over and whose answer can't leave yet. That may change
	// at any moment, and each look is a record. Nobody has measured it.
	placesWait = time.Hour
)

// wakesAgain is how long after its agent first had an email the same wake is sent once
// more, in case it was lost. It costs nothing where it was not: one wake is one turn for
// seven days (internal/coord). Nobody has measured the three.
var wakesAgain = []time.Duration{time.Hour, 4 * time.Hour, 12 * time.Hour}

// waits is the time from one try to deliver an email to the next, the last one for all that
// follow. RFC 5321 (section 4.5.4.1) asks for half an hour at least; the two shorter ones are
// for servers that turn away whoever they have not seen before, for a few minutes.
var waits = []time.Duration{5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, TriedAgainWithin}

// How often something is tried.
const (
	// maxTries is how often an email is tried before it is given up: with [waits] that is
	// five days, as RFC 5321 (section 4.5.4.1) has it. They are counted and not timed, so a
	// day on which email was off costs none.
	maxTries = 44
	// maxCopies is how many copies may arrive of an email whose receiver broke off before
	// the last answer. The second is sent since the first may be lost.
	maxCopies = 2
	// maxRewrites is how often a check may ask for other words. An agent that has not found
	// them after the second time won't at the third.
	maxRewrites = 2
	// maxSilent is after how many checks without a word an email goes no further. The model
	// works and says nothing about this one.
	maxSilent = 3
	// maxClaims is which claim in a row that nobody ended stops an email: it has ended the
	// server that checked it each time. Four may be four restarts. Nobody has measured it.
	maxClaims = 5
)

// How long a word of the check holds.
const (
	// wordKept is for an email that comes in: its sender's server brings it again for as
	// long (RFC 5321 section 4.5.4.1), and it must not cost another check each time.
	wordKept = 5 * 24 * time.Hour
	// wordSends is for one that goes out, from the word to the first try. What was right
	// yesterday, such as a price, may be wrong today. Nobody has measured it.
	wordSends = 24 * time.Hour
	// silentRest is how long nobody asks again about an email that [maxSilent] checks said
	// nothing about, and the longest that any other waits for its next question, since a model
	// may be put right within a day. Nobody has measured it.
	silentRest = 6 * time.Hour
)

// When a writer is shut out.
const (
	// stoppedEmails different ones that the check stopped within stoppedWithin shut their
	// writer out for [ShutOutFor]. One may be a mistake of the models, and three judgements
	// are not. Nobody has measured the three figures.
	stoppedEmails = 3
	stoppedWithin = 30 * 24 * time.Hour
	// StoppedKept is how long the row of a stopped email has to be kept for that: until the last day on
	// which it may be the first of three that shut somebody out.
	StoppedKept = stoppedWithin + ShutOutFor
	// ShutOutFor is how long that lasts: longer than a server brings an email again, so what
	// is refused in it comes back to its writer, and short enough that a person who was shut
	// out by mistake can write again.
	ShutOutFor = 7 * 24 * time.Hour
)

// The limits of one day, beside the company's own budgets. Nobody has measured any of them.
const (
	// A person who writes to an agent and waits for its answers writes a handful of emails
	// a day. A colleague or a system may well send more. A hundred is half of what a company
	// receives in a day where it sets no budget (internal/config), so a program that writes
	// in a loop leaves the others the rest.
	fromOutsider = 5
	fromKnown    = 100
	// fromUnknownDomain is for all outsiders of one domain together whom no agent has answered,
	// since whoever has a domain can make as many addresses there as he likes.
	fromUnknownDomain = 10
	// domainPart is the part of the company's day that those of one domain have together who were
	// answered: a fifth, and never less than the new ones have. Of the 200 emails that a company
	// receives in a day where it sets no budget (internal/config) that is 40, the days of eight
	// people, and one firm leaves most of what all outsiders have ([shares]) to the others. It is
	// less while the company's own domain has only begun to send ([slowStart]), ten at first.
	domainPart = 5
	// answersInThread is for one outsider: as many as he may write emails.
	answersInThread = fromOutsider
	// firstByAgent and firstByCompany are the emails that begin a conversation with an outsider,
	// also with one who wrote before. More than a few a day is advertising, which costs the
	// domain its good name.
	firstByAgent   = 5
	firstByCompany = 20
	// maxLines is how many rows of what no model read are kept: refused by a rule, an
	// automatic reply, a notice of failure. A stranger causes them at no cost, and each is a
	// record on a log that may be no larger than 64 MiB.
	maxLines = 1000
)

// sureQuarters is how many quarters of a domain's day the emails have together that are at most so sure to
// be their writer's own ([sureness]): half for what a signature alone proves, as strangers have of a limit,
// and three with what a server of the domain's brought, as all outsiders have ([shares]). So whoever sends
// copies on leaves the rest to what is surer, and a firm whose emails are forwarded, or come from a program
// that its domain doesn't list, has its half. Nobody has measured the two.
var sureQuarters = [...]int64{signed: 2, listed: 3, himself: 4}

// A domain that begins to send is watched by the large mail services, and one that sends
// a thousand emails on its first day looks taken over: Google says to begin low and that
// "immediately doubling" may be held back (support.google.com/mail/answer/81126), and senders
// of newsletters raise by at most a half at a time. It starts with slowStart a day and may send
// half as many more after every SlowDays days on which it sent, until that is slowTop. From
// then on the company's own budget counts alone. Nobody has measured the three.
const (
	slowStart = 50
	SlowDays  = 3
	slowTop   = 1000
)

// Outsiders of one domain wake an agent wakesAtOnce at a time, and so do all new writers ([crowds]).
// One that was handed wakesFor ago is no longer counted. An inbox with more than 64 waiting wakes is
// held for colleagues too (internal/queue/aside.go), and neither strangers nor one firm must be what
// fills it. Nobody has measured the two.
const (
	wakesAtOnce = 3
	wakesFor    = time.Hour
)

// How much of what somebody else wrote a row keeps.
const (
	// maxName is bytes, as [mailtext.MaxSubject] is: more than a mail program shows of it.
	maxName = 255
	// maxReason is for why an email did not arrive: a whole line of another mail server's
	// answer, which may have 512 bytes (RFC 5321 section 4.5.3.1.5).
	maxReason = 512
	// maxRefers is what the ids of the thread before an email may come to together: what
	// one header line may hold (RFC 5322 section 2.1.1). An answer names the email itself
	// behind them, so whoever writes its line cuts it to its length once more.
	maxRefers = 998
	// maxNamed is how many of the ids an email names are looked up, the last ones: a mail
	// program names the email it answers last. It is as many as are read of one line
	// (internal/email/mailread).
	maxNamed = 50
	// maxNamedRows is how many rows are read for all of those ids together. An email has one
	// for each agent it was written to, and a hundred is as many as one may have (RFC 5321
	// section 4.5.3.1.8).
	maxNamedRows = 100
)
