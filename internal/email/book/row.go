package book

import (
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/period"
)

// Row is one email as the book keeps it: what others are shown of it, and what the next
// decision about it needs. A store keeps every field. What it adds of its own, such as
// where the body lies, it keeps beside the row through each [Change] of it.
type Row struct {
	email.Message
	// Keys are what the row is found by.
	Keys Keys

	// Word is what the check said, and Asked when it said that. Where it gave no word, Asked is
	// when it was last asked about an email that came in, and since when it is asked in vain
	// about one that goes out, without the time in which nobody asked.
	Word  email.Word
	Asked time.Time
	// Silent is how often in a row a model that works was asked and gave no word.
	Silent int
	// Counted is when an email that came in was last counted as received, and Sent when one
	// that goes out was counted as sent. Zero is not yet.
	Counted, Sent time.Time

	// New is an email whose writer no agent had answered when it came.
	New bool
	// Own is one that the writer himself was seen to send here then ([email.Arrival.Own]).
	Own bool
	// Once is what an email that came in counts as, once a day: a hash as those of Keys, of the email,
	// of what is asked about it alone and of the ids that it names, as they are looked up. IT IS KNOWN FROM
	// THE EMAIL ITSELF, whatever was let in before it was asked about, or a burst of them would use up their
	// writer's day. Where the same was asked before on that day it is what that one counts as. Nothing is
	// found by it.
	Once string
	// Shuts is whom this email may shut out for [ShutOutFor], as the last of too many that the
	// check stopped. It is the sign to count those again for whoever writes next.
	Shuts Shut
	// Handed is when its agent first had an email that came in, and Told whether the agent of
	// one that is to have other words was told so.
	Handed time.Time
	Told   bool
	// Also are the emails that an answer is for beside the one it was written to
	// ([email.Message.Answers]): those of its thread that its agent had when it wrote.
	Also []uuid.UUID

	// By is who has claimed it, as long as Due is ahead, and Claims how many claims in a
	// row nobody ended.
	By     string
	Claims int
	// Copies is how many copies may have arrived, the one that a mail server said it took among
	// them, less those that came back. Leaving is whether the claim that runs has let one go.
	Copies  int
	Leaving bool
}

// Holds is whether a place among the emails that may be sent is kept for an answer to it. Somebody
// waits for that answer then, unless it is a stray.
func (r Row) Holds() bool { return !r.AnswerBy.IsZero() }

// Show is what others are shown of a row now, by the log's clock ([Limits.Now]).
func Show(now time.Time, r Row) email.Message {
	r.Late = Limits{Now: now}.late(r)
	return r.Message
}

// AtRest is whether nobody has to look at it again.
func (r Row) AtRest() bool { return r.Due.IsZero() }

// Column is one thing that rows are found by.
type Column string

// The columns.
const (
	// ColumnID, ColumnThread and ColumnAnswers are the row's own ids, as text.
	ColumnID      Column = "id"
	ColumnThread  Column = "thread"
	ColumnAnswers Column = "answers"
	// ColumnAgent is the handle of the agent whose email it is.
	ColumnAgent Column = "agent"
	// The others are keyed hashes ([View].Key): see the fields of [Keys].
	ColumnSame    Column = "same"
	ColumnWord    Column = "word"
	ColumnMessage Column = "message"
	ColumnReturn  Column = "return"
	ColumnAddress Column = "address"
	ColumnWriter  Column = "writer"
	ColumnDomain  Column = "domain"
	// ColumnRef is the signs a refusal ended in ([email.Ref]).
	ColumnRef Column = "ref"
)

// Columns is every [Column].
var Columns = []Column{ColumnID, ColumnThread, ColumnAnswers, ColumnAgent, ColumnSame, ColumnWord, ColumnMessage,
	ColumnReturn, ColumnAddress, ColumnWriter, ColumnDomain, ColumnRef}

// Valid reports one of [Columns].
func (c Column) Valid() bool { return slices.Contains(Columns, c) }

// Keys are what a row is found by, beside its ids. The book fills them in, each only where
// the row is to be found by it, and a store looks up what it was given and no more.
type Keys struct {
	// Agent is the handle, not hashed. It is empty once the agent has gone, although the
	// row still says who wrote it: whoever has the handle next has nothing to do with it.
	Agent string
	// Same is the email whoever it was written to, and Word what the check was asked ([asking]).
	Same, Word string
	// Message is the Message-ID that an answer of the other side's may name, and Return the
	// address that a notice of failure comes back to.
	Message, Return string
	// Address is the other side's address as it is, for whoever lists or erases.
	Address string
	// Writer and Domain are whom the limits count: an address without its plus tag, and
	// the domain of one owner, or one and the same for every stray. An email that a rule
	// refused has neither.
	Writer, Domain string
	// Ref is what a refusal ended in, in clear.
	Ref string
}

// Key is what r is found by in column c, and empty where it is not found by it.
func (r Row) Key(c Column) string {
	switch c {
	case ColumnID:
		return idKey(r.ID)
	case ColumnThread:
		return idKey(r.Thread)
	case ColumnAnswers:
		return idKey(r.Answers)
	case ColumnAgent:
		return r.Keys.Agent
	case ColumnSame:
		return r.Keys.Same
	case ColumnWord:
		return r.Keys.Word
	case ColumnMessage:
		return r.Keys.Message
	case ColumnReturn:
		return r.Keys.Return
	case ColumnAddress:
		return r.Keys.Address
	case ColumnWriter:
		return r.Keys.Writer
	case ColumnDomain:
		return r.Keys.Domain
	case ColumnRef:
		return r.Keys.Ref
	}
	return ""
}

func idKey(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

// Shut is whom a stopped email may shut out.
type Shut string

// Whom one can shut out.
const (
	ShutsNobody Shut = ""
	// ShutsWriter is its writer, whom a plus tag does not make another.
	ShutsWriter Shut = "writer"
	// ShutsDomain is everybody at its domain whom no agent has answered, where nobody of the
	// company's own is known by it ([arriving.paysForDomain]).
	ShutsDomain Shut = "domain"
)

// Shuts is every [Shut].
var Shuts = []Shut{ShutsNobody, ShutsWriter, ShutsDomain}

// Valid reports one of [Shuts].
func (s Shut) Valid() bool { return slices.Contains(Shuts, s) }

// Count is one number of the book: how much of a counter a scope has used up in one
// window. One that runs through all time has neither a period nor a label.
type Count struct {
	Scope, Counter string
	Period         period.Period
	Label          string
	Used           int64
}

// Block is an address that nobody writes to first any more. It outlives every email of
// that address, and holds nothing but the key.
type Block struct{ Address, Why string }

// Change is what one decision does to the book. A store writes all of it or nothing, and
// only if no other change came in between: otherwise it asks for the decision again.
type Change struct {
	// Rows are those that are new or changed, whole, as they are afterwards.
	Rows []Row
	// Files are the ids of those of Rows whose body is the one that came with this call.
	// The body has to be safe before the change is written.
	Files []uuid.UUID
	// Counts are the numbers that changed, as they are afterwards.
	Counts []Count
	Blocks []Block
	// Gone are rows that are deleted, and their bodies with them.
	Gone []uuid.UUID
}

// Empty is whether there is nothing to write.
func (c Change) Empty() bool {
	return len(c.Rows) == 0 && len(c.Counts) == 0 && len(c.Blocks) == 0 && len(c.Gone) == 0
}
