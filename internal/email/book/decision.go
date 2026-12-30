package book

import (
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/textcut"
)

// decision is one verb at work: what it has read, and what it has changed so far.
type decision struct {
	numbers
	by    Verb
	rows  []Row // as the decision leaves them, in the order it touched them
	from  map[uuid.UUID]email.State
	files []uuid.UUID
	block []Block
	gone  []uuid.UUID
}

// decide begins a decision, once l says all that it needs. AN END NEEDS THE CLOCK ALONE, whatever is
// wrong with the settings by then: one that was refused would have an email that arrived sent a second
// time. What the fixed sentence needs besides, [decision.sentence] asks for.
func decide(v View, l Limits, by Verb) (*decision, error) {
	err := l.Validate()
	switch {
	case by == VerbEnd && !l.Now.IsZero():
	case err != nil:
		return nil, err
	case l.Domain == "" && slices.Contains([]Verb{VerbTake, VerbWrite, VerbClaim}, by):
		return nil, l.hasDomain()
	case l.Space <= 0:
		return nil, errors.New("book: Limits.Space is not set: how many bytes the files of all emails may take")
	}
	return begin(v, l, by), nil
}

func begin(v View, l Limits, by Verb) *decision {
	return &decision{numbers: numbers{v: v, l: l}, by: by, from: map[uuid.UUID]email.State{}}
}

// change is what the decision comes to.
func (d *decision) change() Change {
	return Change{Rows: d.rows, Files: d.files, Counts: d.changed(), Blocks: d.block, Gone: d.gone}
}

// pick is what the view has for p, with what this decision has changed of it. Rows that
// are new in this decision are not among them.
func (d *decision) pick(p Pick) ([]Row, error) {
	rows, err := d.v.Rows(p)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, r := range rows {
		if slices.Contains(d.gone, r.ID) {
			continue
		}
		if i := slices.IndexFunc(d.rows, func(c Row) bool { return c.ID == r.ID }); i >= 0 {
			if r = d.rows[i]; len(p.States) > 0 && !slices.Contains(p.States, r.State) {
				continue
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// row is the row with this id, and whether there is one.
func (d *decision) row(id uuid.UUID) (Row, bool, error) {
	rows, err := d.pick(Pick{Column: ColumnID, Key: idKey(id), Most: 1})
	if err != nil || len(rows) == 0 || id == uuid.Nil {
		return Row{}, false, err
	}
	return rows[0], true, nil
}

// step brings r into a state and puts it into the change. A row that is new has none
// before. One whose agent has gone is deleted once it comes to rest: nobody is left to
// whom it belongs.
func (d *decision) step(r *Row, to email.State) error {
	from, touched := d.from[r.ID]
	if !touched {
		from = r.State
	}
	r.State = to
	if r.Keys.Agent == "" && r.AtRest() {
		return d.drop(*r, from)
	}
	if err := leads(from, to, d.by); err != nil {
		return err
	}
	d.from[r.ID] = from
	if i := slices.IndexFunc(d.rows, func(c Row) bool { return c.ID == r.ID }); i >= 0 {
		d.rows[i] = *r
	} else {
		d.rows = append(d.rows, *r)
	}
	return nil
}

// drop deletes r, which was in state from.
func (d *decision) drop(r Row, from email.State) error {
	if err := leads(from, "", d.by); err != nil {
		return err
	}
	d.rows = slices.DeleteFunc(d.rows, func(c Row) bool { return c.ID == r.ID })
	d.gone = append(d.gone, r.ID)
	return d.store(r, -r.Size)
}

// file says that r gets the body of this call, of so many bytes.
func (d *decision) file(r *Row, bytes int64) error {
	d.files = append(d.files, r.ID)
	was := r.Size
	r.Size = bytes
	return d.store(*r, bytes-was)
}

// ---- time ---- //

// ahead is whether t is so far ahead that a clock which ran ahead must have written it.
func (l Limits) ahead(t time.Time) bool { return t.After(l.Now.Add(clockError)) }

// fresh is whether t is less than so long ago. One that is far ahead is not: what it dates
// would seem fresh until then.
func (l Limits) fresh(t time.Time, within time.Duration) bool {
	return !t.IsZero() && t.After(l.Now.Add(-within)) && !l.ahead(t)
}

// today is whether t is in the company's day.
func (l Limits) today(t time.Time) bool { return !t.Before(l.Windows[0].Start) && !l.ahead(t) }

// isOfToday is whether r, which came in, is an email of the company's day: a model was asked about it, or it was
// taken or refused.
func (l Limits) isOfToday(r Row) bool {
	return l.today(r.Counted) || r.State != email.StateChecked && l.today(r.At)
}

// longest is how long an email in a state waits for its next step at most.
func longest(s email.State) time.Duration {
	switch s {
	case email.StateAccepted: // a site's, or one whose wake was let go, and any other is due at once
		return max(TakenWithin, SentAgainAfter)
	case email.StateStopped, email.StateUndelivered, email.StateUnsure, email.StateDropped:
		return SentAgainAfter
	case email.StateHanded: // from the last of its wakes to the sentence
		return AnswerWithin - wakesAgain[len(wakesAgain)-1]
	case email.StateChecking:
		return vainRest
	case email.StateRewrite, email.StateWaiting:
		return longestWait
	}
	return 0 // due at once, or never
}

// due is whether somebody may look at r now. One that would wait longer than any in its
// state does was dated by a clock that ran ahead, and is due now.
func (l Limits) due(r Row) bool {
	return !r.AtRest() && (!r.Due.After(l.Now) || l.ahead(r.Due.Add(-longest(r.State))))
}

// late is whether whoever wrote r has waited too long for a word.
func (l Limits) late(r Row) bool { return r.Holds() && !r.AnswerBy.After(l.Now) }

// undated is whether a clock that ran ahead has dated the promise to answer r, so that
// nobody can say when its day is over.
func (l Limits) undated(r Row) bool { return r.Holds() && r.AnswerBy.After(l.Now.Add(aheadOfTime)) }

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// ---- keys ---- //

func (d *decision) key(c Column, text string) string { return keyOf(d.v, c, text) }

// keyOf is the key of a text in column c. The column is part of what is hashed, so that
// nobody who sees two columns sees that they hold the same.
func keyOf(v View, c Column, text string) string { return v.Key(string(c) + ":" + text) }

// messageKey is what an email to or from p is found by when p names its Message-ID. THE OTHER
// SIDE IS PART OF IT: whoever writes chooses the Message-ID, so without that he could leave a
// thousand emails under the one of somebody else's, and each look for that one would read them.
func (d *decision) messageKey(p email.Party, id string) string {
	return d.key(ColumnMessage, writer(p)+"\x00"+id)
}

// untagged is what every spelling of one mailbox has in common: the address in lower case and
// without its plus tag, behind which its owner may write anything. AT GMAIL ITS DOTS SAY AS LITTLE,
// and googlemail.com is the same as gmail.com (support.google.com/mail/answer/7436150 and /10313): so
// one mailbox there is one writer however it is spelled. The first page says that dots do count at a
// company's own domain that Google keeps. It is for counting and comparing, never for writing to.
func untagged(a mailtext.Address) string {
	address := iam.NormalizeEmail(a.Key())
	if name, domain, _ := strings.Cut(address, "@"); domain == "gmail.com" || domain == "googlemail.com" {
		return strings.ReplaceAll(name, ".", "") + "@gmail.com"
	}
	return address
}

// writer names p as the limits count: one of the company's people by their seat, a system
// by its name, and an outsider by his mailbox ([untagged]).
func writer(p email.Party) string {
	if p.Who != email.WhoOutsider && p.Seat != "" {
		return string(p.Who) + ":" + p.Seat
	}
	return string(p.Who) + ":" + untagged(p.Address)
}

// party puts the other side into r, with what it is found by and what the limits count.
func (d *decision) party(r *Row, p email.Party) {
	p.Name = textcut.Within(p.Name, maxName)
	r.Party = p
	r.Keys.Address = d.key(ColumnAddress, p.Address.Key())
	r.Keys.Writer = d.key(ColumnWriter, writer(p))
	r.Keys.Domain = d.key(ColumnDomain, mailtext.Owner(p.Address.Domain()))
}

// ---- ids ---- //

// arrivalID is the id of the row of an email for one agent. It is of version 7, so it
// begins with the time, and the rest is made of the email and of what was asked about it,
// since a decision has no source of chance: asked twice at one moment it gives the same id.
func arrivalID(now time.Time, print [32]byte, agent string) uuid.UUID {
	sum := sha256.Sum256(append(print[:], agent...))
	var id uuid.UUID
	binary.BigEndian.PutUint64(id[:8], uint64(now.UnixMilli())<<16)
	copy(id[6:], sum[:])
	id[6] = 0x70 | id[6]&0x0f
	id[8] = 0x80 | id[8]&0x3f
	return id
}

// sentenceID is the id of the fixed sentence for an email. Each has one, so there is no
// second one even where two servers write it.
func sentenceID(id uuid.UUID) uuid.UUID { return uuid.NewSHA1(id, []byte("sentence")) }

// returnAddress is where a notice comes back to that an email of ours did not arrive. It
// is made with the book's secret and has 130 bits, so nobody can guess it, and a notice
// that is sent to it is about this email.
func (d *decision) returnAddress(id uuid.UUID) (mailtext.Address, error) {
	sum := sha256.Sum256([]byte(d.key(ColumnReturn, "for "+id.String())))
	letters := strings.ToLower(base32.StdEncoding.EncodeToString(sum[:])[:26])
	a, err := mailtext.ParseAddress("engine." + letters + "@" + d.l.Domain)
	if err != nil {
		return mailtext.Address{}, fmt.Errorf("book: Limits.Domain is no mail domain: %w", err)
	}
	return a, nil
}
