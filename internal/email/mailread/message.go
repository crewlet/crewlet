package mailread

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/kept"
)

// The limits of what [Read] takes and returns. A message past one of the first four is
// broken ([Message.Broken]), and what is longer than a later one is cut or left out.
const (
	// MaxMessage is how long a message may be, and so what its parts come to at most when
	// they are decoded: 25 MB, the most that Gmail lets a person send, and the line that
	// whoever took it put on top, which is shorter than 1,000 bytes (smtptalk.MaxMessage).
	MaxMessage = 25<<20 + 1_000
	// MaxLevels is how deep parts may stand in one another. Postfix stops at 100
	// (mime_nesting_limit), and a message forwarded ten times has about thirty.
	MaxLevels = 100
	// MaxParts is how many parts a message may have, nested messages with theirs. A
	// message with 100 files, each beside a text of its own, has some 200.
	MaxParts = 1_000
	// MaxFiles is how many files a message may have, pictures inside its text and the
	// files of nested messages included. Each takes a line of the copy.
	MaxFiles = 100
	// MaxText is how long the reading copy may be: about 25,000 tokens, which a model
	// reads in a few seconds.
	MaxText = 100 << 10
	// MaxIDs is how many messages References and In-Reply-To may name. A thread is found
	// by its first and its last ones.
	MaxIDs = 50
	// MaxRecipients is how many addresses To and Cc may hold together: what RFC 5321
	// (section 4.5.3.1.8) has every server take of one message.
	MaxRecipients = 100
	// MaxJSON is how long a [Message] may be as JSON. The limits above and below come to
	// less, whatever stands in it.
	MaxJSON = 512 << 10

	// maxLine is how long a header line may be (RFC 5322, section 2.1.1), and so what is
	// kept of one.
	maxLine = 998
	// maxID is the longest message ID that a header line of ours can hold, with its two
	// brackets and the space before them.
	maxID = maxLine - 3
	// maxIDs is what the IDs of one line may come to in JSON: a hundred bytes for each of
	// 50, and three times that to spare.
	maxIDs = 20 << 10
	// maxPeople is what the names and addresses of To and Cc may come to in JSON: for 100 of
	// them the longest name there is and an address of 400 bytes.
	maxPeople = 64 << 10
	// maxTextJSON is what the copy may come to in JSON, where <, > and & take six bytes
	// each. Text takes about what it is long, and one that is mostly those three ends sooner.
	maxTextJSON = 240_000
	// maxName is how many letters are kept of a name, of a file or of a person: what a
	// line of the copy holds beside the rest of it.
	maxName = 80
	// maxExample is how many letters a sign's example has: a sentence.
	maxExample = 100
)

// Message is what one message says.
type Message struct {
	// Broken is why the message can't be read as one. Nothing else is filled in then.
	Broken Reason `json:"broken,omitempty"`
	// Text is the reading copy: all that a model reads of the message. The package doc
	// says what is in it, and [Marks] tells it to a model.
	Text string `json:"text,omitempty" untrusted:"fence"`
	// Header is what its header lines say.
	Header Header `json:"header,omitzero"`
	// Files are the files in it, in their order, a nested message before its own files.
	Files []File `json:"files,omitempty"`
	// Signs are what is odd about it, each kind once.
	Signs []Sign `json:"signs,omitempty"`
	// Notice is what it says of another message that came back, where it is a mail server's
	// notice of that.
	Notice *Notice `json:"notice,omitempty"`
}

// Header is what the engine needs of a message's header lines. Who wrote it is not among
// them: a From line is only a claim, and proving it is another package's work.
type Header struct {
	// MessageID, InReplyTo and References name messages, without the brackets around an
	// ID. Each is of visible ASCII characters, so it can be written into a header line.
	MessageID  string   `json:"message_id,omitempty" untrusted:"name"`
	InReplyTo  []string `json:"in_reply_to,omitempty" untrusted:"name"`
	References []string `json:"references,omitempty" untrusted:"name"`
	// Date is when the writer says it was sent, in UTC. It is zero where there is none,
	// or none that can be read.
	Date time.Time `json:"date,omitzero"`
	// Subject has the brackets that its writer put there, but for the marks. An answer repeats
	// it, and some mail programs tell by it which thread an email belongs to. In the copy it is
	// as clean as any other text.
	Subject string `json:"subject,omitempty" untrusted:"name"`
	// To and Cc are who the writer says it was sent to, as many as there is room for: with
	// More the lines name others too. A line that can't be read is ToUnread or CcUnread, is
	// counted as a [SignBrokenLine], and has nobody in it but whom it ends in ([mailtext.LastAddress]).
	To       []Recipient `json:"to,omitempty"`
	Cc       []Recipient `json:"cc,omitempty"`
	More     bool        `json:"more,omitempty"`
	ToUnread bool        `json:"to_unread,omitempty"`
	CcUnread bool        `json:"cc_unread,omitempty"`
	// The lines that programs write when no person sent the message, as they stand.
	AutoSubmitted   string `json:"auto_submitted,omitempty" untrusted:"name"`
	Precedence      string `json:"precedence,omitempty" untrusted:"name"`
	ListID          string `json:"list_id,omitempty" untrusted:"name"`
	ListUnsubscribe string `json:"list_unsubscribe,omitempty" untrusted:"name"`
}

// Recipient is one address of To or Cc, with the name that stands beside it.
type Recipient struct {
	Name    string           `json:"name,omitempty" untrusted:"name"`
	Address mailtext.Address `json:"address"`
}

// File is a file in a message: a part that is not the message's own text.
type File struct {
	// Name is what the message calls it, without a path. It may have none.
	Name string `json:"name,omitempty" untrusted:"name"`
	// Stated is the type that the message says it has, and Shown the one that its first
	// bytes show, which is empty where they show none that is known.
	Stated string `json:"stated,omitempty" untrusted:"name"`
	Shown  string `json:"shown,omitempty" untrusted:"name"`
	// Size is how many bytes it has.
	Size int  `json:"size"`
	Kind Kind `json:"kind"`
	// Holds is the name of the file inside it that it has its kind from, where it is an
	// archive or an office file.
	Holds string `json:"holds,omitempty" untrusted:"name"`
	// Closed is whether it is known to hold others that could not be looked at: it is an
	// archive but no zip, or one that is damaged or past a limit, a page or a notebook with
	// files in it, or a message that can't be read. One with a password is told by its Kind.
	Closed bool `json:"closed,omitempty"`
	// Sealed is whether it, or a file in it, is an archive that may have a password of which
	// nobody here can tell: a RAR, a 7z and their like, or one that is an archive by its name
	// alone. A zip says so itself, and has the Kind of it.
	Sealed bool `json:"sealed,omitempty"`
	// In is the nested message that it is a file of, as its place in [Message.Files]
	// counted from 1. It is 0 for a file of the message itself.
	In int `json:"in,omitempty"`
}

// Kind is what a file is, by its content first and by its name where that tells more: a
// text called run.js is a [KindScript].
type Kind string

// The kinds of file. An archive is of the worst kind that a file in it is, in the order
// program, script, macros, locked, archive.
const (
	// KindText is a text without any form, such as txt, csv, md, ics, json or log.
	KindText Kind = "text"
	// KindPicture is a picture.
	KindPicture Kind = "picture"
	// KindDocument is a document that is opened to be read, such as PDF, Word or HTML. A
	// file that is packed in a PDF, in an RTF or in an office file of before 2007 is not
	// looked for, and neither is a script in a PDF.
	KindDocument Kind = "document"
	// KindArchive is a file that holds other files, none of a worse kind as far as it
	// could be looked through ([File.Closed]).
	KindArchive Kind = "archive"
	// KindProgram is a program, an installer, or a link that starts one.
	KindProgram Kind = "program"
	// KindScript is a text that a computer runs when it is opened, a page with a script
	// in it included.
	KindScript Kind = "script"
	// KindMacros is an office file with macros.
	KindMacros Kind = "macros"
	// KindLockedArchive is an archive that needs a password.
	KindLockedArchive Kind = "locked_archive"
	// KindLockedDocument is a document that is encrypted and was not read. Many a PDF opens
	// without a password all the same, since only changing it takes one, and is a
	// [KindDocument] once it was read.
	KindLockedDocument Kind = "locked_document"
	// KindMessage is a message sent as a file.
	KindMessage Kind = "message"
	// KindUnknown is anything else, sound and film included.
	KindUnknown Kind = "unknown"
)

// Valid is whether this is one of the kinds.
func (k Kind) Valid() bool {
	switch k {
	case KindText, KindPicture, KindDocument, KindArchive, KindProgram, KindScript, KindMacros, KindLockedArchive,
		KindLockedDocument, KindMessage, KindUnknown:
		return true
	}
	return false
}

// Sign is something odd about a message. It proves nothing by itself: newsletters hide
// text, and links that count clicks lead elsewhere than they say.
type Sign struct {
	Kind SignKind `json:"kind"`
	// Count is how often it was seen, in what the copy holds: characters for those that
	// are about characters, places for the others.
	Count int `json:"count"`
	// Example is one of them, cut short.
	Example string `json:"example,omitempty" untrusted:"name"`
}

// SignKind is what is odd.
type SignKind string

// The signs. The first eight are text that a person does not see, by how it is hidden.
const (
	// SignNotShown is text that a style or an element keeps off the page.
	SignNotShown SignKind = "hidden_not_shown"
	// SignTransparent is text without color.
	SignTransparent SignKind = "hidden_transparent"
	// SignTiny is text in letters of at most two pixels.
	SignTiny SignKind = "hidden_tiny"
	// SignNoRoom is text in a box without width or height, or one that is clipped away.
	SignNoRoom SignKind = "hidden_no_room"
	// SignOffPage is text moved off the page.
	SignOffPage SignKind = "hidden_off_page"
	// SignSameColor is text in the color of what is behind it, or nearly.
	SignSameColor SignKind = "hidden_same_color"
	// SignCovered is text in a file that a picture or a box was put over.
	SignCovered SignKind = "hidden_covered"
	// SignDeleted is text in a file that its writer deleted, and that stands in it still.
	SignDeleted SignKind = "hidden_deleted"
	// SignLinkElsewhere is a link whose words name another host than it opens.
	SignLinkElsewhere SignKind = "link_elsewhere"
	// SignNoWidth is characters that take no room and that nobody sees.
	SignNoWidth SignKind = "characters_without_width"
	// SignDirection is characters or styles that change the direction of a text.
	SignDirection SignKind = "changed_direction"
	// SignTagLetters is letters written in Unicode's tag characters, which are never seen.
	SignTagLetters SignKind = "tag_letters"
	// SignMixedLetters is a host with letters of several alphabets in one word.
	SignMixedLetters SignKind = "mixed_letters"
	// SignOtherLetters is text in a file that shows other letters than the file says they are.
	SignOtherLetters SignKind = "other_letters"
	// SignUnknownSet is text whose character set is not certain, so that a person may see other
	// words: its header names one that nobody knows, or a page names one that browsers don't go by,
	// or has letters and names none.
	SignUnknownSet SignKind = "unknown_character_set"
	// SignContradiction is a plain text that says other things than the page beside it.
	SignContradiction SignKind = "parts_contradict"
	// SignSecondSubject is a Subject line behind the first one.
	SignSecondSubject SignKind = "second_subject"
	// SignBrokenPart is a part that is not written as it should be, and was read as far
	// as it could.
	SignBrokenPart SignKind = "broken_part"
	// SignBrokenLine is a header line of [Header] that can't be read.
	SignBrokenLine SignKind = "broken_line"
)

// signKinds are the signs in the order that a message has them in.
var signKinds = []SignKind{
	SignNotShown, SignTransparent, SignTiny, SignNoRoom, SignOffPage, SignSameColor, SignCovered, SignDeleted,
	SignLinkElsewhere, SignNoWidth, SignDirection, SignTagLetters, SignMixedLetters, SignOtherLetters, SignUnknownSet,
	SignContradiction, SignSecondSubject, SignBrokenPart, SignBrokenLine,
}

// Valid is whether this is one of the signs.
func (k SignKind) Valid() bool { return slices.Contains(signKinds, k) }

// Reason is why a message can't be read as one.
type Reason string

// The reasons. Each is a message that no mail program writes, or that two of them would
// read as two different ones.
const (
	// BrokenHeader is a message, or a part of it, whose header lines can't be read.
	BrokenHeader Reason = "header"
	// BrokenAmbiguous is a message that says two things about where its parts end or what
	// they are: half a line end, two types for one part, a part behind the last one.
	BrokenAmbiguous Reason = "ambiguous"
	// BrokenTooDeep is one with more than [MaxLevels].
	BrokenTooDeep Reason = "too_deep"
	// BrokenTooManyParts is one with more than [MaxParts].
	BrokenTooManyParts Reason = "too_many_parts"
	// BrokenTooManyFiles is one with more than [MaxFiles].
	BrokenTooManyFiles Reason = "too_many_files"
	// BrokenTooLong is one longer than [MaxMessage], or in which messages that were sent
	// encoded come to more than twice that.
	BrokenTooLong Reason = "too_long"
)

// Valid is whether this is one of the reasons.
func (r Reason) Valid() bool {
	switch r {
	case BrokenHeader, BrokenAmbiguous, BrokenTooDeep, BrokenTooManyParts, BrokenTooManyFiles, BrokenTooLong:
		return true
	}
	return false
}

// errMessage is a value that [Read] does not return.
var errMessage = errors.New("not what reading a message gives")

// Validate says what of a message could not have come from [Read]. A process that has
// messages read in another one, and trusts nothing that comes back, asks it first.
func (m Message) Validate() error {
	if m.Broken != "" {
		if !m.Broken.Valid() {
			return fmt.Errorf("%w: the reason is none", errMessage)
		}
		if m.Text != "" || len(m.Files) > 0 || len(m.Signs) > 0 || m.Notice != nil || !m.Header.isZero() {
			return fmt.Errorf("%w: a broken message has more than a reason", errMessage)
		}
		return nil
	}
	if len(m.Text) > MaxText || kept.Len(m.Text) > maxTextJSON {
		return fmt.Errorf("%w: the text is too long", errMessage)
	}
	if !strings.HasPrefix(m.Text, markOpen+remarks[0].begins) || !isMarked(m.Text) {
		return fmt.Errorf("%w: the text has other remarks than a copy", errMessage)
	}
	for line := range strings.SplitSeq(plainMarks.Replace(m.Text), "\n") {
		if !isClean(line) {
			return fmt.Errorf("%w: the text holds what nobody sees", errMessage)
		}
	}
	if err := m.Header.validate(); err != nil {
		return err
	}
	if len(m.Files) > MaxFiles {
		return fmt.Errorf("%w: more than %d files", errMessage, MaxFiles)
	}
	for i, f := range m.Files {
		if !f.Kind.Valid() || f.Size < 0 || f.Size > MaxMessage || f.In < 0 || f.In > i || (f.In > 0 && m.Files[f.In-1].Kind != KindMessage) ||
			!short(f.Name, maxName) || !short(f.Holds, maxName) || !short(f.Stated, maxName) || !short(f.Shown, maxName) {
			return fmt.Errorf("%w: file %d", errMessage, i+1)
		}
	}
	last := -1
	for i, s := range m.Signs {
		at := slices.Index(signKinds, s.Kind)
		if at <= last || s.Count < 1 || !short(s.Example, maxExample) {
			return fmt.Errorf("%w: sign %d", errMessage, i+1)
		}
		last = at
	}
	if m.Notice != nil && !m.Notice.Why.Valid() {
		return fmt.Errorf("%w: why another message came back", errMessage)
	}
	return nil
}

func (h Header) isZero() bool {
	return h.MessageID == "" && len(h.InReplyTo) == 0 && len(h.References) == 0 && h.Date.IsZero() && h.Subject == "" &&
		len(h.To) == 0 && len(h.Cc) == 0 && !h.More && !h.ToUnread && !h.CcUnread && h.AutoSubmitted == "" && h.Precedence == "" &&
		h.ListID == "" && h.ListUnsubscribe == ""
}

func (h Header) validate() error {
	if h.MessageID != "" && !isID(h.MessageID) {
		return fmt.Errorf("%w: the message ID", errMessage)
	}
	for _, ids := range [][]string{h.InReplyTo, h.References} {
		if len(ids) > MaxIDs || weigh(ids) > maxIDs || slices.ContainsFunc(ids, func(id string) bool { return !isID(id) }) {
			return fmt.Errorf("%w: the IDs of other messages", errMessage)
		}
	}
	if len(h.Subject) > maxLine || repeated(h.Subject) != h.Subject {
		return fmt.Errorf("%w: the subject", errMessage)
	}
	for _, line := range []string{h.AutoSubmitted, h.Precedence, h.ListID, h.ListUnsubscribe} {
		if len(line) > maxLine || !isClean(line) {
			return fmt.Errorf("%w: a header line", errMessage)
		}
	}
	if len(h.To)+len(h.Cc) > MaxRecipients {
		return fmt.Errorf("%w: more than %d recipients", errMessage, MaxRecipients)
	}
	weight := 0
	for _, r := range slices.Concat(h.To, h.Cc) {
		if weight += r.weight(); !short(r.Name, maxName) || r.Address.IsZero() || weight > maxPeople {
			return fmt.Errorf("%w: a recipient", errMessage)
		}
	}
	return nil
}

// weight is what a recipient comes to in JSON.
func (r Recipient) weight() int { return kept.Len(r.Name) + kept.Len(r.Address.String()) }

// short is whether text is one that [reader.name] gives.
func short(text string, letters int) bool { return fits(text, letters) && isClean(text) }

// isClean is whether text is one that [cleaned] leaves as it is.
func isClean(text string) bool {
	seen, odd := cleaned(text)
	return seen == text && odd == oddity{}
}

// plainMarks makes the brackets of a copy into those that any text can have.
var plainMarks = strings.NewReplacer(markOpen, "[", markShut, "]")
