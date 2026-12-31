package emaildomain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/store"
)

// Change is one decision of the book: everything it touched, as it is afterwards.
type Change struct {
	// Rows are emails written whole: those that are new, and those whose words or file
	// changed.
	Rows []Row `json:"rows,omitempty"`
	// Steps are emails of which only what a step moves changed. An email's words are most
	// of its record, and each step of it is another one: five for an answer that arrives at
	// the first try, and two or three for each further one.
	Steps  []Step  `json:"steps,omitempty"`
	Counts []Count `json:"counts,omitempty"`
	Blocks []Block `json:"blocks,omitempty"`
	// Gone are the ids of emails that are deleted.
	Gone []string `json:"gone,omitempty"`
}

// Step is what the steps of an email move, all of it as it is afterwards. Instants are
// [store.EncodeTime]'s integers, 0 for none, here and in the table.
type Step struct {
	ID    string      `json:"id"`
	State email.State `json:"state"`
	// Reason is why it is there, sealed ([Keys.reason]).
	Reason   string     `json:"reason,omitempty"`
	AgentKey string     `json:"agent_key,omitempty"`
	Word     email.Word `json:"word,omitempty"`
	AskedAt  int64      `json:"asked_at,omitempty"`
	Silent   int        `json:"silent,omitempty"`
	DueAt    int64      `json:"due_at,omitempty"`
	AnswerBy int64      `json:"answer_by,omitempty"`
	Tries    int        `json:"tries,omitempty"`
	Rewrites int        `json:"rewrites,omitempty"`
	// CountedAt and SentAt are when it was counted as received and as sent.
	CountedAt int64     `json:"counted_at,omitempty"`
	SentAt    int64     `json:"sent_at,omitempty"`
	Shuts     book.Shut `json:"shuts,omitempty"`
	HandedAt  int64     `json:"handed_at,omitempty"`
	Told      bool      `json:"told,omitempty"`
	ClaimedBy string    `json:"claimed_by,omitempty"`
	Claims    int       `json:"claims,omitempty"`
	Copies    int       `json:"copies,omitempty"`
	Leaving   bool      `json:"leaving,omitempty"`
	// Encryption is how the try went that delivered it ([email.Message.Encryption]).
	Encryption email.Encryption `json:"encryption,omitempty"`
}

// Row is one email whole, as the log and the table hold it.
type Row struct {
	Step
	Thread  string `json:"thread,omitempty"`
	Answers string `json:"answers,omitempty"`
	// Also are the ids of the other emails that an answer is for, with a space between two.
	Also  string     `json:"also,omitempty"`
	Agent string     `json:"agent,omitempty"`
	Out   bool       `json:"out,omitempty"`
	Kind  email.Kind `json:"kind"`
	Who   email.Who  `json:"who,omitempty"`
	At    int64      `json:"at"`
	// New is a writer whom no agent had answered, and SPF whether their domain lists the
	// address that brought the email.
	New bool `json:"new,omitempty"`
	SPF bool `json:"spf,omitempty"`

	// The keyed hashes it is found by ([book.Keys]), and Ref in the clear.
	SameKey    string `json:"same_key,omitempty"`
	WordKey    string `json:"word_key,omitempty"`
	MessageKey string `json:"message_key,omitempty"`
	ReturnKey  string `json:"return_key,omitempty"`
	AddressKey string `json:"address_key,omitempty"`
	WriterKey  string `json:"writer_key,omitempty"`
	DomainKey  string `json:"domain_key,omitempty"`
	Ref        string `json:"ref,omitempty"`

	// Sealed is every word that somebody else chose or that names them ([private]), as one
	// envelope under the company's key for email.
	Sealed string `json:"sealed,omitempty"`

	// Size is how much room the email takes by the book's reckoning, its part of a file that
	// several rows have, and the others are the file as the object store has it. An email
	// without a file has none of them.
	Size       int64  `json:"size,omitempty"`
	Object     string `json:"object,omitempty"`
	ObjectHash string `json:"object_hash,omitempty"`
	ObjectSize int64  `json:"object_size,omitempty"`

	// WorkingFor is whom an email that answers none was written for, and WorkingForAccount their
	// account ([email.Message.For]). IN THE CLEAR, as on every log that carries one: a build that
	// doesn't know them keeps the record back, and among what is sealed it would drop them without a
	// word.
	WorkingFor        *types.WorkingFor `json:"working_for,omitempty"`
	WorkingForAccount string            `json:"working_for_account,omitempty"`

	// Stray is an email of which nothing shows that its writer sent it to the company
	// ([email.Message.Stray]). In the clear for the same reason: a build that dropped it would answer
	// somebody who never wrote.
	Stray bool `json:"stray,omitempty"`
}

// Count is one number of the book ([book.Count]).
type Count struct {
	Scope   string `json:"scope"`
	Counter string `json:"counter"`
	Period  string `json:"period,omitempty"`
	Label   string `json:"label,omitempty"`
	Used    int64  `json:"used"`
}

// Block is an address nobody writes to first ([book.Block]).
type Block struct {
	AddressKey string `json:"address_key"`
	Why        string `json:"why"`
}

// private is what is sealed of an email. An address says who writes to the company, what
// proves one names its domain, and a doubt says that it is a colleague's. Own and Once stand
// beside those, since nothing looks for an email by them.
//
// Reason is sealed by itself, since a step moves it. Most are words of the engine, but why
// an email did not arrive is told by somebody else's mail server, which names the address.
type private struct {
	Address   mailtext.Address `json:"address,omitzero"`
	Name      string           `json:"name,omitempty" untrusted:"name"`
	Seat      string           `json:"seat,omitempty"`
	Proof     string           `json:"proof,omitempty"`
	Doubt     email.Doubt      `json:"doubt,omitempty"`
	Own       bool             `json:"own,omitempty"`
	Once      string           `json:"once,omitempty"`
	Return    mailtext.Address `json:"return,omitzero"`
	Subject   string           `json:"subject,omitempty" untrusted:"name"`
	MessageID string           `json:"message_id,omitempty" untrusted:"name"`
	Refers    []string         `json:"refers,omitempty" untrusted:"name"`
	Reason    string           `json:"-" untrusted:"name"`
}

// equal is whether p and o are the same, but for the reason.
func (p private) equal(o private) bool {
	return p.Address == o.Address && p.Name == o.Name && p.Seat == o.Seat && p.Proof == o.Proof && p.Doubt == o.Doubt && p.Own == o.Own &&
		p.Once == o.Once && p.Return == o.Return && p.Subject == o.Subject && p.MessageID == o.MessageID && slices.Equal(p.Refers, o.Refers)
}

// place and placeOfReason are what an email's sealed words are bound to, so that they open
// on no other row and in no other column.
func place(id string) string         { return "email/message/" + id }
func placeOfReason(id string) string { return "email/reason/" + id }

// sealed is p in one envelope for the row with this id, and nothing where there is nothing
// to seal.
func (k *Keys) sealed(id string, p private) (string, error) {
	if p.equal(private{}) {
		return "", nil
	}
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	// Six bytes for each < and > are for a page that holds the JSON, and none does.
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(p); err != nil {
		return "", fmt.Errorf("emaildomain: encode what an email seals: %w", err)
	}
	return k.seal(text.String(), place(id))
}

// reason is why the email with this id is where it is, sealed.
func (k *Keys) reason(id, why string) (string, error) {
	if why == "" {
		return "", nil
	}
	return k.seal(why, placeOfReason(id))
}

// opened is what a row has sealed.
func (k *Keys) opened(row Row) (p private, err error) {
	if row.Sealed != "" {
		var text string
		if text, err = k.open(row.Sealed, place(row.ID)); err != nil {
			return private{}, err
		}
		if json.Unmarshal([]byte(text), &p) != nil {
			// NOT WHAT IT SAYS: a decoder's error can quote the words.
			return private{}, fmt.Errorf("%w: email %s", ErrUnreadable, row.ID)
		}
	}
	if row.Reason != "" {
		if p.Reason, err = k.open(row.Reason, placeOfReason(row.ID)); err != nil {
			return private{}, err
		}
	}
	return p, nil
}

// split is a book's row as the table holds it, but for its file, and what of it is sealed.
func split(r book.Row) (Row, private) {
	return Row{
		Step: Step{
			ID: r.ID.String(), State: r.State, AgentKey: r.Keys.Agent, Word: r.Word,
			AskedAt: micros(r.Asked), Silent: r.Silent, DueAt: micros(r.Due), AnswerBy: micros(r.AnswerBy),
			Tries: r.Tries, Rewrites: r.Rewrites, CountedAt: micros(r.Counted), SentAt: micros(r.Sent),
			Shuts: r.Shuts, HandedAt: micros(r.Handed), Told: r.Told, ClaimedBy: r.By, Claims: r.Claims,
			Copies: r.Copies, Leaving: r.Leaving, Encryption: r.Encryption,
		},
		Thread: idText(r.Thread), Answers: idText(r.Answers), Also: idsText(r.Also), Agent: r.Agent, Out: r.Out, Kind: r.Kind,
		Who: r.Party.Who, At: micros(r.At), New: r.New, SPF: r.SPF,
		SameKey: r.Keys.Same, WordKey: r.Keys.Word, MessageKey: r.Keys.Message, ReturnKey: r.Keys.Return,
		AddressKey: r.Keys.Address, WriterKey: r.Keys.Writer, DomainKey: r.Keys.Domain, Ref: r.Keys.Ref,
		Size: r.Size, WorkingFor: r.For, WorkingForAccount: r.ForAccount, Stray: r.Stray,
	}, private{Address: r.Party.Address, Name: r.Party.Name, Seat: r.Party.Seat, Proof: r.Party.Proof,
		Doubt: r.Party.Doubt, Own: r.Own, Once: r.Once,
		Return: r.Return, Subject: r.Subject, MessageID: r.MessageID, Refers: r.Refers,
		Reason: r.Reason}
}

// joined is the inverse of [split].
func joined(r Row, p private) (book.Row, error) {
	out := book.Row{
		Message: email.Message{
			Agent: r.Agent, Reason: p.Reason, Out: r.Out, Kind: r.Kind, State: r.State,
			Party:  email.Party{Who: r.Who, Address: p.Address, Name: p.Name, Seat: p.Seat, Proof: p.Proof, Doubt: p.Doubt},
			For:    r.WorkingFor,
			SPF:    r.SPF,
			Stray:  r.Stray,
			Return: p.Return, Subject: p.Subject, MessageID: p.MessageID, Refers: p.Refers,
			Tries: r.Tries, Rewrites: r.Rewrites, Encryption: r.Encryption, Size: r.Size, ForAccount: r.WorkingForAccount,
			At: instant(r.At), Due: instant(r.DueAt), AnswerBy: instant(r.AnswerBy),
		},
		Keys: book.Keys{Agent: r.AgentKey, Same: r.SameKey, Word: r.WordKey, Message: r.MessageKey,
			Return: r.ReturnKey, Address: r.AddressKey, Writer: r.WriterKey, Domain: r.DomainKey, Ref: r.Ref},
		Word: r.Word, Asked: instant(r.AskedAt), Silent: r.Silent, Counted: instant(r.CountedAt), Sent: instant(r.SentAt),
		New: r.New, Own: p.Own, Once: p.Once, Shuts: r.Shuts, Handed: instant(r.HandedAt), Told: r.Told,
		By: r.ClaimedBy, Claims: r.Claims, Copies: r.Copies, Leaving: r.Leaving,
	}
	for _, id := range []struct {
		text string
		into *uuid.UUID
	}{{r.ID, &out.ID}, {r.Thread, &out.Thread}, {r.Answers, &out.Answers}} {
		if id.text == "" {
			continue
		}
		var err error
		if *id.into, err = uuid.Parse(id.text); err != nil {
			return book.Row{}, fmt.Errorf("emaildomain: email %s holds an id that is none: %w", r.ID, err)
		}
	}
	for _, text := range strings.Fields(r.Also) {
		id, err := uuid.Parse(text)
		if err != nil {
			return book.Row{}, fmt.Errorf("emaildomain: email %s is an answer to an id that is none: %w", r.ID, err)
		}
		out.Also = append(out.Also, id)
	}
	return out, nil
}

// object is the file a row names, as the store reads one.
func (r Row) object() (objstore.Object, error) {
	key, err := objstore.ParseKey(r.Object)
	if err != nil {
		return objstore.Object{}, fmt.Errorf("emaildomain: the file of email %s: %w", r.ID, err)
	}
	hash, err := objstore.ParseHash(r.ObjectHash)
	if err != nil {
		return objstore.Object{}, fmt.Errorf("emaildomain: the file of email %s: %w", r.ID, err)
	}
	return objstore.Object{Key: key, Hash: hash, Size: r.ObjectSize}, nil
}

// name has the row name o.
func (r *Row) name(o objstore.Object) {
	r.Object, r.ObjectHash, r.ObjectSize = o.Key.String(), string(o.Hash), o.Size
}

func idText(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

func idsText(ids []uuid.UUID) string {
	texts := make([]string, len(ids))
	for i, id := range ids {
		texts[i] = id.String()
	}
	return strings.Join(texts, " ")
}

// micros is an instant as a record and the table hold it. [store.EncodeTime] would write
// none as the year one.
func micros(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return store.EncodeTime(t)
}

// instant is [micros]'s inverse.
func instant(at int64) time.Time {
	if at == 0 {
		return time.Time{}
	}
	return store.DecodeTime(at)
}
