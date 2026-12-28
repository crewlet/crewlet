package smtptalk

import "time"

// MaxMessage is the largest message a [Server] takes, in bytes, and what it says after
// SIZE. It is two and a half times what Postfix takes by itself (message_size_limit), and
// counts the message as it travels: files do in base64, 78 bytes for every 57, so some 19 MB
// of them fit. As RFC 1870 has it, the dots a sender doubled do not count, nor does the line
// that ends the message. A [Door] is handed one thing more, of less than 1,000 bytes: the
// Received line on top.
const MaxMessage = 25 << 20

// What one talk asks its [Door] at most, for whoever answers from another process: more is
// nothing that a [Server] asks. Each is a constant, since no company has a reason to want
// another, and so are those below.
const (
	// MaxHelo is the longest name a client may give itself: no domain is longer (RFC 5321
	// section 4.5.3.1.2).
	MaxHelo = 255
	// MaxMails is how many messages one connection may begin. That there is a limit makes the
	// caller's own, on connections, one on messages too. Ten is a judgement: one server seldom
	// has more for one company at a time, and one that has opens another connection.
	MaxMails = 10
	// MaxRecipients is how many recipients of one message the door is asked about. RFC 5321
	// section 4.5.3.1.8 allows no fewer, and 4.5.3.1.10 has 452 for each one more.
	MaxRecipients = 100
	// MaxTalk is the longest a talk may last: enough for a message of 25 MiB at 15 kB a
	// second, and three times what a client waits for its last answer (RFC 5321 section
	// 4.5.3.2.6).
	MaxTalk = 30 * time.Minute
	// MaxGoodbye is how long a talk goes on at most that is to end, behind the last answer of
	// its door: lastTime for the word that says so, for the end of what it has to say, and for
	// that of the connection.
	MaxGoodbye = 3 * lastTime
)

// What else one connection may cost.
const (
	// maxLine is the longest command, its CRLF included: four times what RFC 5321
	// section 4.5.3.1.4 asks for, and what Postfix reads (line_length_limit). It is
	// also as much as this package reads ahead, in either half.
	maxLine = 2048
	// maxAnswered is how many recipients of one message are answered at all. A sender may
	// name all it has at once and then sends the ones that heard 452 in a message of
	// their own, so these are no abuse until there are more than Postfix takes at most
	// (smtpd_recipient_limit).
	maxAnswered = 1000
	// maxSent is how many bytes may come for one message before it is given up. A sender a
	// little over MaxMessage hears so behind the end and keeps its connection, and one that has
	// sent as much again is not about to end.
	maxSent = 2 * MaxMessage
	// maxUseless is how many commands that are wrong, or bring no message nearer, are
	// answered: Postfix ends a talk at as many errors (smtpd_hard_error_limit).
	maxUseless = 20
	// maxWordless is how many bytes of TLS may come before one of the talk is in them: the
	// longest record there is, of 18,437 with its header, and a little. The handshake of an
	// honest client has some 4,000 at most, where it says hello twice.
	maxWordless = 20 << 10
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
	// lookTime is how long a client that has to wait is watched before it has its answer. What
	// was sent in one go has come by now or is right behind, so this is for a busy machine,
	// which may take some milliseconds to get to look.
	lookTime = 10 * time.Millisecond
	// lastTime is how long a talk that is over waits for its last word to be read: a
	// round trip to anywhere, and one packet that had to be sent again.
	lastTime = 2 * time.Second
)

// How long [Deliver] waits, by RFC 5321 section 4.5.3.2. The greeting, MAIL and RCPT
// have the five minutes of commandTime. So have EHLO, STARTTLS and the handshake,
// which the section does not name. A piece of the message has messageTime.
const (
	// dataTime is the time for the answer to DATA (section 4.5.3.2.4).
	dataTime = 2 * time.Minute
	// endTime is the time for the answer to a whole message (section 4.5.3.2.6). To give
	// up while the other server still works on it is to have it arrive twice.
	endTime = 10 * time.Minute
)

const (
	// maxAnswer is how many bytes of one answer [Deliver] reads. The longest is the one
	// to EHLO, with a line for each thing a server can do: this is room for 128 lines of
	// 512 bytes, the longest RFC 5321 section 4.5.3.1.5 allows.
	maxAnswer = 64 << 10
	// maxText is how many characters of an answer a [Result] keeps: enough for a reason
	// and the address of the page that explains it.
	maxText = 500
	// maxReply is the longest answer of a [Server], its CRLF included: RFC 5321 section
	// 4.5.3.1.5.
	maxReply = 512
	// blockSize is how much of a message goes out at once: the most one TLS record holds.
	blockSize = 16 << 10
)
