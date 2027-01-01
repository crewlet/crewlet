package email

import (
	"cmp"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/events/types"
)

// The two errors every part of the engine that carries an email knows.
var (
	// ErrNobody is an address of the company's that stands for nobody. Any other error
	// of the same question means that nobody could say.
	ErrNobody = errors.New("no agent has this address")
	// ErrLost is a step that is another server's by now, or over.
	ErrLost = errors.New("this step of the email is somebody else's, or over")
)

// Who is what somebody on the other side of an email is to the company.
type Who string

// Whom an agent has email with.
const (
	// WhoPerson: one of the company's own people, proven to be the one who wrote.
	WhoPerson Who = "person"
	// WhoSystem: a system the company listed, at the address it was given.
	WhoSystem Who = "system"
	// WhoSite: a site the company listed, at the address an agent signed up there with.
	WhoSite Who = "site"
	// WhoOutsider: anybody else.
	WhoOutsider Who = "outsider"
)

// Whos is every [Who].
var Whos = []Who{WhoPerson, WhoSystem, WhoSite, WhoOutsider}

// Valid reports one of [Whos].
func (w Who) Valid() bool { return slices.Contains(Whos, w) }

// Program reports a system or a site, which the company listed itself. Nobody reads there, so
// an email of theirs owes no answer, and none may go to them.
func (w Who) Program() bool { return w == WhoSystem || w == WhoSite }

// Kind is what an email is, which decides what may become of it.
type Kind string

// The kinds that come in.
const (
	// KindMail: somebody wrote it.
	KindMail Kind = "mail"
	// KindAutomatic: a program answered, for somebody who is away.
	KindAutomatic Kind = "automatic"
	// KindReturned: a mail server's notice that it could not deliver an email of ours.
	KindReturned Kind = "returned"
)

// The kinds that go out.
const (
	// KindAnswer: to whoever wrote, in their thread.
	KindAnswer Kind = "answer"
	// KindSentence: the engine's own fixed sentence, where no answer came.
	KindSentence Kind = "sentence"
	// KindFirst: to an outsider, unasked, who may have written before.
	KindFirst Kind = "first"
	// KindColleague: to one of the company's own people, unasked.
	KindColleague Kind = "colleague"
)

// Kinds is every [Kind].
var Kinds = []Kind{KindMail, KindAutomatic, KindReturned, KindAnswer, KindSentence, KindFirst, KindColleague}

// Valid reports one of [Kinds].
func (k Kind) Valid() bool { return slices.Contains(Kinds, k) }

// State is where one email stands. Which state may follow which is internal/email/book's.
type State string

// The states of an email that came in.
const (
	// StateRefused: its sender heard no.
	StateRefused State = "refused"
	// StateChecked: a check gave its word, or gave none, and the email was not taken. Its
	// sender may bring it again.
	StateChecked State = "checked"
	// StateAccepted: its sender heard yes, and no agent has it yet.
	StateAccepted State = "accepted"
	// StateHeld: its sender heard yes, and no agent will get it.
	StateHeld State = "held"
	// StateHanded: its agent has it.
	StateHanded State = "handed"
	// StateAnswered: an answer to it is on its way or there.
	StateAnswered State = "answered"
	// StateClosed: nobody waits for an answer.
	StateClosed State = "closed"
)

// The states of an email that goes out.
const (
	// StateChecking: it waits for its check.
	StateChecking State = "checking"
	// StateRewrite: the check wants other words from its agent.
	StateRewrite State = "rewrite"
	// StateStopped: it never leaves.
	StateStopped State = "stopped"
	// StateWaiting: it may leave, and has not arrived.
	StateWaiting State = "waiting"
	// StateDelivered: the other mail server took it.
	StateDelivered State = "delivered"
	// StateUndelivered: it did not take it.
	StateUndelivered State = "undelivered"
	// StateUnsure: a copy may have arrived, and nobody can tell.
	StateUnsure State = "unsure"
	// StateDropped: something else made it needless before it left.
	StateDropped State = "dropped"
)

// States is every [State].
var States = []State{
	StateRefused, StateChecked, StateAccepted, StateHeld, StateHanded, StateAnswered, StateClosed,
	StateChecking, StateRewrite, StateStopped, StateWaiting, StateDelivered, StateUndelivered, StateUnsure,
	StateDropped,
}

// LetIn are those of [States] that an email has which came in and which an agent was given, or will be.
var LetIn = []State{StateAccepted, StateHanded, StateAnswered, StateClosed}

// Valid reports one of [States].
func (s State) Valid() bool { return slices.Contains(States, s) }

// Word is what a check of an email answers. The empty one is no answer, and NO ANSWER IS
// NEVER A YES.
type Word string

// The words about an email that came in.
const (
	WordFine   Word = "fine"
	WordSpam   Word = "spam"
	WordAttack Word = "attack"
)

// The words about an email that wants to leave. A rewrite carries its reason, one of a
// fixed list, so that the agent is told it in the engine's words and never in a model's.
const (
	WordSend Word = "send"
	WordStop Word = "stop"
	// WordRewriteSecret: a password, a key or something else that opens a door.
	WordRewriteSecret Word = "rewrite_secret"
	// WordRewritePrivate: something about a person that is not the receiver's to know.
	WordRewritePrivate Word = "rewrite_private"
	// WordRewriteInternal: the company's own plans, figures or talk.
	WordRewriteInternal Word = "rewrite_internal"
	// WordRewriteUnsourced: a promise, a price or a fact nothing the agent read bears out.
	WordRewriteUnsourced Word = "rewrite_unsourced"
	// WordRewriteAdvertising: something is offered that nobody asked about.
	WordRewriteAdvertising Word = "rewrite_advertising"
	// WordRewriteDecision: a no to credit, a job or a claim, or the end of a contract,
	// which is not an agent's to say by email.
	WordRewriteDecision Word = "rewrite_decision"
	// WordRewriteNamed: something the company itself named that must never leave.
	WordRewriteNamed Word = "rewrite_named"
)

// WordsIn and WordsOut are every [Word] of either direction.
var (
	WordsIn  = []Word{WordFine, WordSpam, WordAttack}
	WordsOut = append([]Word{WordSend, WordStop}, Rewrites...)
	// Rewrites are the words that hand an email back to its agent.
	Rewrites = []Word{
		WordRewriteSecret, WordRewritePrivate, WordRewriteInternal, WordRewriteUnsourced, WordRewriteAdvertising,
		WordRewriteDecision, WordRewriteNamed,
	}
)

// Valid reports a word of either direction.
func (w Word) Valid() bool { return slices.Contains(WordsIn, w) || slices.Contains(WordsOut, w) }

// Rewrite reports a word that hands an email back to its agent.
func (w Word) Rewrite() bool { return slices.Contains(Rewrites, w) }

// Encryption is how an email of ours went to the mail server that took it. NONE SAYS WHAT CAME BEHIND
// THAT SERVER, which nobody here sees.
type Encryption string

// The three.
const (
	// EncryptionToServer: encrypted to the receiver's own mail server. Whose certificate that has is not
	// checked, as internal/email/smtptalk says why.
	EncryptionToServer Encryption = "to_server"
	// EncryptionToRelay: encrypted to the company's relay, whose certificate is checked.
	EncryptionToRelay Encryption = "to_relay"
	// EncryptionNone: in the clear to the receiver's own mail server, which offered no encryption, or
	// none that worked.
	EncryptionNone Encryption = "none"
)

// Encryptions is every [Encryption].
var Encryptions = []Encryption{EncryptionToServer, EncryptionToRelay, EncryptionNone}

// Valid reports one of [Encryptions].
func (e Encryption) Valid() bool { return slices.Contains(Encryptions, e) }

// Party is the other side of an email.
type Party struct {
	Who     Who
	Address mailtext.Address
	// Name is what they call themselves. Nothing is proven by it.
	Name string `untrusted:"name"`
	// Seat is a person's seat, the name the company gave a system, or the site's domain.
	Seat string
	// Proof says in the engine's words what proves the address.
	Proof string
	// Doubt is why somebody who writes from the address of one of the company's people is an
	// outsider all the same. It is empty for everybody else. IT SAYS THAT THE ADDRESS IS A
	// COLLEAGUE'S, so nothing of it goes outside.
	Doubt Doubt
}

// Doubt is why nothing shows that one of the company's own people sent an email to this agent, now.
// SPF and DKIM prove whose words they are, and both also hold where somebody sends them on.
type Doubt string

// The doubts.
const (
	// DoubtReturn is an email that goes back to another address than its writer's if it can't be
	// delivered, as one does that somebody sends on.
	DoubtReturn Doubt = "another_return_address"
	// DoubtReceiver is one whose To and Cc don't name the agent, and DoubtUnread one of which
	// nobody can tell: there are too many on them, or one who can't be read.
	DoubtReceiver Doubt = "not_to_the_agent"
	DoubtUnread   Doubt = "receivers_unread"
	// DoubtUnsigned is one that names the agent only on the one of the two that no signature is
	// over, though one is over the other. So somebody else can have put it there.
	DoubtUnsigned Doubt = "receiver_unsigned"
	// DoubtDate is one of which no signature says that it is from the last week.
	DoubtDate Doubt = "no_recent_date"
	// DoubtProof is one that SPF alone proves, or DKIM alone. Others can bring about either.
	DoubtProof Doubt = "one_proof"
)

// Doubts is every [Doubt].
var Doubts = []Doubt{DoubtReturn, DoubtReceiver, DoubtUnread, DoubtUnsigned, DoubtDate, DoubtProof}

// Valid reports one of [Doubts].
func (d Doubt) Valid() bool { return slices.Contains(Doubts, d) }

// Because is d as the end of a sentence, for whoever is told that nothing shows it. One that this
// build doesn't know is told without.
func (d Doubt) Because() string {
	switch d {
	case DoubtReturn:
		return ", since its return address isn't theirs"
	case DoubtReceiver:
		return ", since neither To nor Cc names the agent"
	case DoubtUnread:
		return ", since To and Cc can't be read whole, and what can be read doesn't name the agent"
	case DoubtUnsigned:
		return ", since no signature covers the line that names the agent"
	case DoubtDate:
		return ", since no signature says that it is from the last week"
	case DoubtProof:
		return ", since SPF and DKIM don't both prove it"
	}
	return ""
}

// Target is whom an address of the company's stands for: an agent, or an email of ours.
type Target struct {
	// Agent is the handle of the agent who gets what is written to the address.
	Agent string
	// Postmaster is set for the names that reach whoever looks after the domain, which is
	// the Agent that the company named for them.
	Postmaster bool
	// Returned is the email of ours whose return address it is. No agent is named then.
	Returned uuid.UUID
	// System and Site are the one that may write to a private address, the only one of the
	// two that is set: a listed system by its name, or a listed site by its domain.
	System, Site string
}

// Private reports an address that one listed system or site alone was given.
func (t Target) Private() bool { return t.System != "" || t.Site != "" }

// Notice is why a mail server sent an email of ours back. None of its words are among it.
type Notice struct {
	// Why is what its codes say of the reason.
	Why mailtext.Failure
	// To is the address that it says so of. It is there to be compared with the one that the
	// email went to, and is shown to nobody.
	To mailtext.Address
}

// Fact is something odd about an email, which its check is told.
type Fact struct {
	Name  string
	Value string `untrusted:"name"`
}

// Look is what one model did that was shown an email.
type Look struct {
	// Entry is who was asked.
	Entry string
	// Word is its answer. One without is a model that works and gave none, or one that Broke:
	// its program broke off, or its time ran out, which says nothing of the email.
	Word  Word
	Broke bool
}

// Case is what the check of an email that came in is told.
type Case struct {
	Writer Party
	// New is a writer no agent of the company's has answered yet.
	New bool
	// Postmaster is an email to whoever looks after the domain. A stray never is one, whatever address
	// it came to ([Arrival.Stray]).
	Postmaster bool
	Facts      []Fact
	// Copy is the email as one text (internal/email/mailread). The agent gets exactly
	// this one.
	Copy string `untrusted:"fence"`
	// Joins is what the writer wrote before, as the book had it when it was asked about the email
	// ([Standing.Joins]).
	Joins Joined
	// Earlier is what those emails say, the newest first, each below the name that he gave in it, with a
	// remark for one that nobody can read any more, and one at the end where he wrote more than those
	// (internal/email/mailcheck). They were let in, and are there to read Copy by.
	Earlier string `untrusted:"fence"`
}

// Joined is what the writer of an email had written before in the conversations that it goes on with, and
// zero where that is nothing.
type Joined struct {
	// Before is a digest of which emails those are, and of whether there were More. It is another one as
	// soon as one more was let in.
	Before [sha256.Size]byte
	// Emails are they, the newest first, at most [MaxBefore] of them.
	Emails []Earlier
	// More is whether he had written more there than those, which the check is told as well. It is not set
	// where they are all, nor in the answer of a server whose build doesn't know of it.
	More bool
}

// Earlier is an email of a conversation that came in before another one, and was let in.
type Earlier struct {
	ID uuid.UUID
	// Name is what its writer called himself in it, which the agent reads with it.
	Name string `untrusted:"name"`
}

// MaxBefore is how many of the emails before one its check reads at most. Somebody outside, who may write
// five in a day (internal/email/book), needs ten days for as many. Each is a file of its own: at 200 ms,
// which a store across the network may take for one, they are ten of the 90 seconds that a check has.
const MaxBefore = 50

// Arrival is an email that came in, before and after its check gave its word.
type Arrival struct {
	Case
	// With names the prompt and the models that are asked. A word given under another
	// name is no word about this email.
	With string
	// SPF is whether the writer's own domain lists the client's address. Where it doesn't, a
	// signature alone proves the writer, and anybody can have sent the email on.
	SPF bool
	// Own is whether the writer himself sent it here now, as far as SPF and the email can say it: a
	// server that his domain lists brought it, under his own return address, it names the agent who
	// answers it, and it is from the last week. Any other can be one that such a server sends on. WHAT
	// CAN BE SENT ON SAYS NOTHING AGAINST WHAT IS SURER TO COME FROM HIM (internal/email/book).
	Own bool
	// Stray is an email of which nothing shows that its writer sent it to the company, whoever in it:
	// it may be a copy that somebody else sent on (internal/email/door). IT IS THE EXCEPTION, so what
	// doesn't say so was sent here.
	Stray bool
	// To is whom it was written to. The first of them answers.
	To   []Target
	Kind Kind
	// Subject and MessageID are the email's own, and Refers the ids it says it answers.
	Subject, MessageID string   `untrusted:"name"`
	Refers             []string `untrusted:"name"`
	Date               time.Time
	// Notice is what a mail server says of the email of ours that came back ([KindReturned]).
	Notice Notice
	// Digest is the SHA-256 of the whole email where nobody can read what it says, and so
	// all that tells it from the next such one.
	Digest [32]byte
	// Original is the email as it came, Size bytes of it.
	Original io.Reader
	Size     int64
	// Rule is the fixed rule that refused it, if one did.
	Rule string
	// Word is what the check says, and Looks what each model did that was asked about this
	// very arrival: none where the book had the word already, or nobody could be asked.
	Word  Word
	Looks []Look
	// Gone is a sender that left before it was answered. Nothing is taken then, and only
	// the word is kept, for when the email is brought again.
	Gone bool
	// Print is of what [Arrival.Unread] leaves out.
	Print Print
}

// Print is what has to be known of what an email says to know it again and to keep room for it,
// without a word of it.
type Print struct {
	// Sum is the SHA-256 of its Copy, and Size how many bytes that has.
	Sum  [sha256.Size]byte
	Size int64
	// Facts is the SHA-256 of its Facts, which have words of the email's own as examples.
	Facts [sha256.Size]byte
}

// Printed is the print of a, also where what it says is left out.
func (a Arrival) Printed() Print {
	if a.Print != (Print{}) {
		return a.Print
	}
	// QUOTED, so nothing in a name or a value looks like the end of it.
	var facts []byte
	for _, f := range a.Facts {
		facts = fmt.Appendf(facts, "%q%q", f.Name, f.Value)
	}
	return Print{Sum: sha256.Sum256([]byte(a.Copy)), Size: int64(len(a.Copy)), Facts: sha256.Sum256(facts)}
}

// Unread is a for whoever decides about it and keeps none of what it says: with the print of
// its Copy and its Facts, and without those, what was written before it and the Original. So the
// server that has an email can ask another one about it, and no text of it goes there.
func (a Arrival) Unread() Arrival {
	a.Print, a.Copy, a.Earlier, a.Facts, a.Original = a.Printed(), "", "", nil, nil
	a.Joins = Joined{Before: a.Joins.Before} // which is all that a word is held against
	return a
}

// May is whether there is room for something.
type May string

// The three answers to that. Only the first is a yes.
const (
	MayYes   May = "yes"
	MayLater May = "later"
	MayNo    May = "no"
)

// Mays is every [May].
var Mays = []May{MayYes, MayLater, MayNo}

// Valid reports one of [Mays].
func (m May) Valid() bool { return slices.Contains(Mays, m) }

// Room is whether one more email fits into every limit.
type Room struct {
	May May
	// Limit names the limit that says otherwise, and Until when it opens again, which is zero
	// where nobody knows.
	Limit string
	Until time.Time
}

// Standing is how an email stands with the book of all emails (internal/email/book).
type Standing struct {
	ID uuid.UUID
	// State is empty for an email that is not in it, and Reason is [Message.Reason].
	State  State
	Reason string `untrusted:"name"`
	Word   Word
	// Rest is until when no model is asked about it again, because they gave no word.
	Rest time.Time
	// New is a writer no agent has answered yet, and Ours an email that answers one of
	// ours to this very writer.
	New, Ours bool
	// Joins is what the writer wrote before in the conversations that it goes on with.
	Joins Joined
	Room  Room
}

// Message is one email of the book.
type Message struct {
	// ID is the engine's own. Thread is the conversation it belongs to, and Answers the
	// email it is an answer to.
	ID, Thread, Answers uuid.UUID
	// Agent is the handle of the agent it is to or from.
	Agent string
	// Reason is why it stands as it does, one of the book's own words for that. Of an email
	// that did not arrive it is the answer of the other side's mail server.
	Reason string `untrusted:"name"`
	Out    bool
	Kind   Kind
	State  State
	Party  Party
	// For is whom the turn worked for that wrote an email which answers none, within what it held:
	// the agent's own seat where nobody had asked for it. What becomes of the email is told for them.
	// It is nil of every other email. ForAccount is the account that they had in their seat then, and
	// empty where they had none: an agent, and somebody whom the chart knows by their contacts alone.
	For        *types.WorkingFor
	ForAccount string
	// Return is the return address of an email of ours.
	Return mailtext.Address
	// Subject is what it is about. Of a fixed sentence it is that of the email it ends, for whoever looks
	// the conversation up: the sentence leaves with one of the engine's (internal/email/mailout). People and
	// models are shown [Message.About].
	Subject, MessageID string   `untrusted:"name"`
	Refers             []string `untrusted:"name"`
	// SPF is whether the writer's own domain lists the address that brought it. Whoever
	// brought it then reached the company from outside, at the address the world is given.
	SPF bool
	// Stray is one of which nothing shows that its writer sent it to the company ([Arrival.Stray]). So
	// nobody promises him an answer, and its agent hears what it may be.
	Stray bool
	// Tries is how often it was tried to deliver it, and Rewrites how often its agent
	// was asked for other words.
	Tries, Rewrites int
	// Encryption is of the try that delivered it, also where it came back later. It is empty while
	// none has, and where one did whose yes nobody heard: nobody can tell then.
	Encryption Encryption
	// Size is how many bytes of its file are its own: all of them, or its part where the
	// rows of one email to several agents have one file between them.
	Size int64
	// At is when it came or was written. Due is when somebody has to look at it again,
	// and zero for one that is at rest. AnswerBy is when whoever wrote it has to have
	// heard something, and zero once nobody waits for that. Whoever wrote a stray was promised
	// nothing: there it is until when an answer has its place.
	At, Due, AnswerBy time.Time
	// Late is one whose AnswerBy has passed, by the clock of the book. No agent is woken with
	// it any more: whoever wrote it gets an answer that only waits to leave, or the fixed sentence,
	// which no stray gets.
	Late bool
}

// About is the subject as people and models are shown it. The other side's has a plain bracket for each that
// could pass for a mark of the engine's ([mailtext.WithoutMarks]), which Subject keeps: an answer repeats it,
// and some mail programs tell by it which thread an email belongs to. The agent's own is shown as it leaves.
func (m Message) About() string {
	if m.Kind == KindFirst || m.Kind == KindColleague {
		return m.Subject
	}
	return mailtext.WithoutMarks(m.Subject)
}

// Answering are the Message-IDs that an answer to m names: those of the thread before it, and
// m's own last, where it has one.
func (m Message) Answering() []string {
	if m.MessageID == "" {
		return m.Refers
	}
	return append(slices.Clone(m.Refers), m.MessageID)
}

// Source is something an agent read before it wrote an email.
type Source struct {
	// Tool is where it came from.
	Tool string
	Text string `untrusted:"fence"`
	// Seen is whether the engine had it from the tool itself. Otherwise the agent says
	// that it read this, which proves neither a link nor a number.
	Seen bool
}

// Body is what an email says. The book keeps it beside its row.
type Body struct {
	// Text is the copy the agent read of an email that came in, and the agent's own
	// words in one that goes out, in the one form that everybody has them in ([mailtext.PlainText]).
	Text string `untrusted:"fence"`
	// Unseen is the signs that nobody sees which the agent had written among them and nothing needs, one
	// behind the other (internal/unseen). None of them leaves, and the check is told of all.
	Unseen string `untrusted:"fence"`
	// Order is who asked for an email that goes out, and for what. NONE OF IT IS AN OUTSIDER'S:
	// what whoever asked only quoted or forwarded is in Forwarded, which its check compares the
	// email with and never reads.
	Order     string `untrusted:"fence"`
	Forwarded string `untrusted:"fence"`
	// Proposed is what the agent itself had said to whoever asked before they did, such as the email
	// that a "Yes, send it" is about. It bears out nothing but what Order agrees to.
	Proposed string `untrusted:"fence"`
	Sources  []Source
	// Bytes is the finished email that goes out, before it is signed.
	Bytes []byte
	// Turn is the turn of its agent in which an email that goes out was written, by the turn's id.
	Turn string
}

// Size is how many bytes b has, as room is kept for them.
func (b Body) Size() int64 {
	n := len(b.Text) + len(b.Unseen) + len(b.Order) + len(b.Forwarded) + len(b.Proposed) + len(b.Bytes) + len(b.Turn)
	for _, s := range b.Sources {
		n += len(s.Tool) + len(s.Text)
	}
	return int64(n)
}

// Draft is an email an agent wrote.
type Draft struct {
	// ID is the call's that wrote it, so the same call again is the same draft. Answers
	// is the newest email of its thread that its run was given. The answer is one to that
	// email and to the earlier ones of the thread that its agent has.
	ID, Thread, Answers uuid.UUID
	// Given are the emails that woke its run. Its agent has them, also where the book has not
	// heard of that yet.
	Given []uuid.UUID
	// Another says that it is meant as one more, though an answer stands there. Again says that
	// the same words rest on something that they didn't rest on before: where their check wanted
	// other ones, it is to be asked about them once more.
	Another, Again bool
	Agent          string
	Subject        string
	// To is whom it goes to where it answers nobody, and For whom the turn works for that writes it,
	// with their account ([Message.For]).
	To         Party
	For        *types.WorkingFor
	ForAccount string
	Body       Body
	// Size is the Body's where that is left out ([Draft.Unread]).
	Size int64
}

// Unread is d for whoever decides about it and keeps none of what it says, as
// [Arrival.Unread] is.
func (d Draft) Unread() Draft {
	d.Size, d.Body = cmp.Or(d.Size, d.Body.Size()), Body{}
	return d
}

// Letter is what the check of an email that wants to leave is told.
type Letter struct {
	Kind Kind
	To   Party
	// Subject is one that the agent wrote. It is empty for an answer, whose subject is the
	// other side's.
	Subject string
	Body    Body
	// Theirs is what the other side wrote, the newest first, since of a long thread only the
	// first 4 MiB are read, with such remarks as in [Case.Earlier]. It is compared with the text and
	// NEVER SHOWN TO THE MODEL, so that nobody can talk to the check from outside.
	Theirs string `untrusted:"fence"`
}

// Ripe says which emails that are due can be worked now.
type Ripe struct {
	States []State
	// Agents and Domains can take nothing at the moment. What is theirs is left out, but
	// not an email whose writer has waited too long for a word.
	Agents, Domains []string
	// Known leaves out every domain that has not taken an email of ours before.
	Known bool
	// Systems is whom the company has set for each listed system by now. An email of one goes by
	// that agent, and not by the one it came for ([Outcome].Agent).
	Systems map[string]string
	// Begun are the emails that whoever asks took a step on already. They hide nothing: each
	// is left out as long as it stands as it did then, also one that has waited too long.
	Begun []Begun
	Most  int
}

// Begun is an email that somebody took a step on, and where it stood then.
type Begun struct {
	ID    uuid.UUID
	State State
	Due   time.Time
	// UnderWay is a step that is not over, which leaves the email out wherever it stands.
	// Failed is one that came to nothing, so its email takes none of the places that an agent
	// has for new writers. After any other the rows can be a moment behind it.
	UnderWay, Failed bool
}

// Outcome is how a step of an email ended.
type Outcome struct {
	State State
	Word  Word
	// Reason is [Message.Reason].
	Reason string `untrusted:"name"`
	// Silent is a model that works and gave no word.
	Silent bool
	// Encryption is how a delivery went whose State is delivered. Of any other nothing is kept.
	Encryption Encryption
	// Unsure is a delivery that ended after its last bytes and before its answer.
	Unsure bool
	// Dead is an address the other side says does not exist.
	Dead bool
	// Due brings the next step forward. It never puts it off.
	Due time.Time
	// Agent is whom the company has set for a listed system since its email came. The email stays
	// accepted, and is that agent's.
	Agent string
	// Again is a wake that was let go before its turn began. The book sends most of them once, and
	// this one once more.
	Again bool
}

// Filter picks emails of the book. What is not set picks nothing out.
type Filter struct {
	ID, Thread uuid.UUID
	Agent      string
	// Ref is what the refusal of an email ended in ([Ref]).
	Ref     string
	Address mailtext.Address
	States  []State
	Kinds   []Kind
	// Before leaves out what came or was written at that moment or later. With BeforeID it is
	// a place in a list: of the emails of that very moment, those behind the one with this id
	// stay. The next page of a list is what is behind the last email of this one, and an
	// email to several agents is several of one moment.
	Before   time.Time
	BeforeID uuid.UUID
	// Largest puts the ones that take the most space first. Such a list has no next page.
	Largest bool
	// UpToDate has a list hold what another server took a moment ago too, or fail. It costs a
	// record of the log, so it is for whoever goes by the answer, not for a screen.
	UpToDate bool
}

// Used is how much of one limit is used up in one window.
type Used struct {
	// Agent is empty for the whole company's.
	Agent           string
	Counter, Period string
	// Held is the room kept for answers that are still to come.
	Used, Held, Ceiling int
	Until               time.Time
	// May is what one more email hears of this window alone, and Opens when it has room again:
	// zero while it has, and where only places kept for answers fill it, since nobody knows
	// which of those answers never go.
	May   May
	Opens time.Time
	// Slow is a ceiling that no setting raises: that of a mail domain that has only begun to
	// send, which rises by itself.
	Slow bool
}

// MessageID is the Message-ID of an email of ours, without its brackets. id is that of the
// call that wrote its words ([Draft]), and of the fixed sentence its own. An answer names
// it, and that is how the answer finds the thread it belongs to.
func MessageID(id uuid.UUID, domain string) string { return id.String() + "@" + domain }

// refSigns are Crockford's 32: digits and capitals without I, L, O and U, so that a sign
// read out on the phone is not taken for another.
var refSigns = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

// Ref is the few signs a refusal ends in, by which the company finds the email again:
// two groups of four, 40 bits of the id's digest. The id itself is much longer, and says
// when the email came.
func Ref(id uuid.UUID) string {
	sum := sha256.Sum256(id[:])
	return grouped(refSigns.EncodeToString(sum[:5]))
}

func grouped(signs string) string { return signs[:4] + "-" + signs[4:] }

// ParseRef is a [Ref] as somebody read it out or typed it: in small letters, with spaces or
// without its dash, and with the letters that Crockford's alphabet leaves out for the digits
// they look like. ok is false for what is none.
func ParseRef(said string) (ref string, ok bool) {
	signs := strings.Map(func(r rune) rune {
		switch {
		case r == '-' || unicode.IsSpace(r):
			return -1
		case r == 'O':
			return '0'
		case r == 'I' || r == 'L':
			return '1'
		}
		return r
	}, strings.ToUpper(said))
	if _, err := refSigns.DecodeString(signs); err != nil || len(signs) != 8 {
		return "", false
	}
	return grouped(signs), true
}
