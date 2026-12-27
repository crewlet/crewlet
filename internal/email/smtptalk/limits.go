package smtptalk

import "time"

// MaxMessage is the largest message a [Server] takes, in bytes, and what it says
// after SIZE: 25 MiB, since Gmail lets a person send 25 MB. As RFC 1870 has it, the
// dots a sender doubled do not count, nor does the line that ends the message. A
// [Door] is handed one thing more, of less than 1,000 bytes: the Received line on top.
const MaxMessage = 25 << 20

// What one connection may cost. Each is a constant, since no company has a reason to
// want another.
const (
	// maxLine is the longest command, its CRLF included: four times what RFC 5321
	// section 4.5.3.1.4 asks for, and what Postfix reads (line_length_limit). It is
	// also as much as this package reads ahead.
	maxLine = 2048
	// maxRecipients is how many recipients of one message the door is asked about. RFC
	// 5321 section 4.5.3.1.8 allows no fewer, and 4.5.3.1.10 has 452 for each one more.
	maxRecipients = 100
	// maxRcpt is how many recipients of one message are answered at all. A sender may
	// name all it has at once and then sends the ones that heard 452 in a message of
	// their own, so these are no abuse until there are more than Postfix takes at most
	// (smtpd_recipient_limit).
	maxRcpt = 1000
	// maxMails is how many messages one connection may begin. A sender with more opens
	// another one, and how many of those it may have is the caller's to say.
	maxMails = 10
	// maxUseless is how many commands that are wrong, or bring no message nearer, are
	// answered: Postfix ends a talk at as many errors (smtpd_hard_error_limit).
	maxUseless = 20
)

// How long one connection may take.
const (
	// commandTime is the time for one command, from the wait for its first byte to its
	// last: RFC 5321 section 4.5.3.2.7. One answer to be taken has as long, and so has a
	// handshake.
	commandTime = 5 * time.Minute
	// messageTime is the longest wait for the next piece of a message: what RFC 5321
	// section 4.5.3.2.5 gives a client for the same piece.
	messageTime = 3 * time.Minute
	// minRate is how many bytes of a message earn one second of messageTime again:
	// Postfix's smtpd_min_data_rate.
	minRate = 500
	// talkTime is the longest a talk may last: enough for a message of 25 MiB at 15 kB a
	// second, and three times what a client waits for its last answer (RFC 5321 section
	// 4.5.3.2.6).
	talkTime = 30 * time.Minute
	// lastTime is how long a talk that is over waits for its last word to be read: a
	// round trip to anywhere, and one packet that had to be sent again.
	lastTime = 2 * time.Second
)

// maxReply is the longest answer of a [Server], its CRLF included: RFC 5321 section
// 4.5.3.1.5.
const maxReply = 512
