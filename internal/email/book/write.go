package book

import (
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/textcut"
)

// Why an email of an agent's was not saved, where no limit was the reason. The Standing
// that [Write] gives has no State then, but for the first.
const (
	// ReasonStands is an answer that stands there already. The Standing is that one's, and
	// one more has to be asked for ([email.Draft.Another]).
	ReasonStands = "stands"
	// ReasonErased is an answer to an email that is no longer in the book.
	ReasonErased = "erased"
	// ReasonNotYours is an answer to an email that this agent can't answer: another
	// agent's, a copy, one that nobody waits for an answer to, or one it never got.
	ReasonNotYours = "not_yours"
)

// Returned is the email of ours that has this return address, or [email.ErrNobody].
func Returned(v View, to mailtext.Address) (uuid.UUID, error) {
	if to.IsZero() {
		return uuid.Nil, email.ErrNobody
	}
	rows, err := v.Rows(Pick{Column: ColumnReturn, Key: keyOf(v, ColumnReturn, to.Key()), Most: 1})
	if err != nil {
		return uuid.Nil, err
	}
	if len(rows) == 0 {
		return uuid.Nil, email.ErrNobody
	}
	return rows[0].ID, nil
}

// Write decides what becomes of an email an agent wrote. The Standing says what stands
// there afterwards:
//
//   - State checking and no Reason: it is saved, under the Standing's ID, which is the
//     draft's own or that of the one it was to replace. Its Room says whether it has to
//     wait for a window of the budgets.
//   - The state of this very draft: the call was made before.
//   - [ReasonStands]: another answer stands there, and nothing was saved.
//   - No State: nothing was saved, for the Reason or the Limit that it names.
func Write(v View, l Limits, d email.Draft) (Change, email.Standing, error) {
	dec, err := decide(v, l, VerbWrite)
	if err != nil {
		return Change{}, email.Standing{}, err
	}
	if d.ID == uuid.Nil || d.Agent == "" {
		return Change{}, email.Standing{}, errors.New("book: a draft needs the id of its call and its agent")
	}
	w := &writing{decision: dec, d: d}
	s, err := w.write()
	if err != nil {
		return Change{}, email.Standing{}, err
	}
	return w.change(), s, nil
}

// writing is one email an agent wrote, as it is judged.
type writing struct {
	*decision
	d email.Draft
}

func (w *writing) write() (email.Standing, error) {
	if r, found, err := w.row(w.d.ID); err != nil || found {
		return stands(r), err
	}
	if w.d.Answers == uuid.Nil {
		return w.unasked()
	}
	return w.answer()
}

// stands is how a row that goes out stands.
func stands(r Row) email.Standing {
	return email.Standing{ID: r.ID, State: r.State, Reason: r.Reason, Word: r.Word, Room: roomy}
}

// Said is how an email that goes out stands, and whether its check has said its word. It is
// what waits for one ask.
func Said(r Row) (email.Standing, bool) { return stands(r), r.State != email.StateChecking }

func refused(reason string) (email.Standing, error) {
	return email.Standing{Reason: reason, Room: roomy}, nil
}

// answer writes to whoever wrote the email that the draft answers. The receiver comes from
// that email and never from the draft.
func (w *writing) answer() (email.Standing, error) {
	in, found, err := w.row(w.d.Answers)
	switch {
	case err != nil:
		return email.Standing{}, err
	case !found:
		return refused(ReasonErased)
	case in.Keys.Agent != w.d.Agent || w.d.Thread != uuid.Nil && in.Thread != w.d.Thread || !answerable(in):
		return refused(ReasonNotYours)
	case in.Reason == ReasonSentence:
		return refused(ReasonSentence)
	}
	rows, err := w.pick(Pick{Column: ColumnAnswers, Key: idKey(in.ID)})
	if err != nil {
		return email.Standing{}, err
	}
	if i := slices.IndexFunc(rows, func(r Row) bool { return r.Call == w.d.ID }); i >= 0 {
		return stands(rows[i]), nil
	}
	if i := slices.IndexFunc(rows, func(r Row) bool { return r.State == email.StateRewrite }); i >= 0 {
		return w.save(rows[i])
	}
	if i := slices.IndexFunc(rows, standsThere); i >= 0 && !w.d.Another {
		s := stands(rows[i])
		s.Reason = ReasonStands
		return s, nil
	}
	return w.save(Row{Message: email.Message{ID: w.d.ID, Thread: in.Thread, Answers: in.ID, Kind: email.KindAnswer,
		Party: in.Party, Subject: in.Subject, Refers: answering(in)},
		Keys: Keys{Address: in.Keys.Address, Writer: in.Keys.Writer, Domain: in.Keys.Domain}})
}

// answerable is whether an agent may answer in: it has it, it is not another's to answer,
// and somebody reads the answer.
func answerable(in Row) bool {
	return !in.Out && in.Kind == email.KindMail && in.Party.Who != email.WhoSystem && in.Reason != ReasonCopy &&
		slices.Contains([]email.State{email.StateAccepted, email.StateHanded, email.StateAnswered, email.StateClosed}, in.State)
}

// standsThere is whether r is an email of ours that is on its way, or has arrived, or may
// have. One that came back is none, and neither is one that never left.
func standsThere(r Row) bool {
	return r.Out && slices.Contains([]email.State{email.StateChecking, email.StateWaiting, email.StateDelivered, email.StateUnsure}, r.State)
}

// unasked writes to somebody who did not write first: an outsider, for which there are
// limits of its own, or one of the company's people.
func (w *writing) unasked() (email.Standing, error) {
	to := w.d.To
	if !to.Who.Valid() || to.Address.IsZero() {
		return email.Standing{}, errors.New("book: a draft that answers nobody needs whom it goes to")
	}
	if to.Who == email.WhoSystem {
		return refused(ReasonNotYours) // nobody reads what a system is sent
	}
	for _, address := range []string{to.Address.Key(), untagged(to.Address)} {
		if why, err := w.v.Blocked(w.key(ColumnAddress, address)); err != nil || why != "" {
			s, _ := refused(why)
			return s, err
		}
	}
	r := Row{Message: email.Message{ID: w.d.ID, Thread: w.d.Thread, Kind: email.KindColleague}}
	if r.Thread == uuid.Nil {
		r.Thread = r.ID
	}
	to.Name = textcut.Within(to.Name, maxName)
	w.party(&r, to, true)
	before := Pick{Column: ColumnWriter, Key: r.Keys.Writer, States: []email.State{email.StateRewrite}}
	if to.Who == email.WhoOutsider {
		r.Kind, before.States = email.KindFirst, nil
	}
	rows, err := w.pick(before)
	if err != nil {
		return email.Standing{}, err
	}
	for _, o := range rows {
		switch {
		case o.Call == w.d.ID:
			return stands(o), nil
		case o.State == email.StateRewrite && o.Kind == r.Kind && o.Keys.Agent == w.d.Agent:
			return w.save(o)
		}
	}
	if r.Kind == email.KindColleague {
		return w.save(r)
	}
	if unanswered(rows) {
		return email.Standing{Room: email.Room{May: email.MayNo, Limit: LimitUnanswered}}, nil
	}
	return w.first(r)
}

// unanswered is whether the last first email to somebody still waits for an answer. rows
// are all emails to and from him, the newest first.
func unanswered(rows []Row) bool {
	for _, r := range rows {
		if !r.Out && r.Kind == email.KindMail && r.State != email.StateRefused && r.State != email.StateChecked {
			return false
		}
		if r.Kind == email.KindFirst && standsThere(r) {
			return true
		}
	}
	return false
}

// first saves a first email, of which an agent and the company have a few a day. One is
// used up as soon as it is saved, so nobody can have a hundred of them checked.
func (w *writing) first(r Row) (email.Standing, error) {
	scopes := []struct {
		counter
		most int
	}{{counter{coord.OrgScope, CounterFirst}, firstByCompany}, {counter{agentScope(w.d.Agent), CounterFirst}, firstByAgent}}
	for _, c := range scopes {
		t, err := w.tally(c.counter)
		if err != nil {
			return email.Standing{}, err
		}
		if room := w.l.budget(LimitFirst, t, 0, aDay(c.most)); room.May != email.MayYes {
			return email.Standing{Room: room}, nil
		}
	}
	s, err := w.save(r)
	if err != nil || s.State == "" {
		return s, err
	}
	for _, c := range scopes {
		if err := w.add(c.counter); err != nil {
			return email.Standing{}, err
		}
	}
	return s, nil
}

// save puts the draft into r, a new row or the one of a draft whose agent was asked for
// other words, and has it checked.
func (w *writing) save(r Row) (email.Standing, error) {
	r.Agent, r.Out, r.Keys.Agent = w.d.Agent, true, w.d.Agent
	r.Began, r.Call = w.d.Began, w.d.ID
	promises, err := w.promises(r)
	if err != nil {
		return email.Standing{}, err
	}
	size, room := bodySize(w.d.Body), roomy
	if len(promises) == 0 {
		// What somebody waits for always goes. Anything else needs room, now or soon.
		if room, err = w.unpromised(r); err != nil || room.May == email.MayNo {
			return email.Standing{Room: room}, err
		}
		if space, err := w.toStore(size, false); err != nil || space.May != email.MayYes {
			return email.Standing{Room: space}, err
		}
	}
	if w.d.Subject != "" {
		r.Subject = textcut.Within(w.d.Subject, maxSubject)
	}
	if r.Return.IsZero() {
		if r.Return, err = w.returnAddress(r.ID); err != nil {
			return email.Standing{}, err
		}
		r.MessageID = email.MessageID(r.ID, w.l.Domain)
		r.Keys.Return, r.Keys.Message = w.key(ColumnReturn, r.Return.Key()), w.key(ColumnMessage, r.MessageID)
		r.At = w.l.Now
	}
	if err := w.file(&r, size); err != nil {
		return email.Standing{}, err
	}
	r.Word, r.Asked, r.Silent, r.Reason, r.By, r.Claims, r.Due = "", time.Time{}, 0, "", "", 0, w.l.Now
	if err := w.step(&r, email.StateChecking); err != nil {
		return email.Standing{}, err
	}
	s := stands(r)
	s.Room = room
	return s, nil
}

// bodySize is what the file of an email that goes out takes.
func bodySize(b email.Body) int64 {
	n := len(b.Text) + len(b.Order) + len(b.Bytes)
	for _, s := range b.Sources {
		n += len(s.Tool) + len(s.Text)
	}
	return int64(n)
}

// Close ends the promise to answer an email, and those of the earlier ones of its thread
// that its agent has: it says that they need no answer. noMail notes that nobody writes
// first to that address any more.
//
// AN ANSWER THAT IS UNDER WAY IS NOT LOST BY IT: the email it answers then stays as it is,
// and only noMail is noted. A draft whose check wants other words is not under way. Its
// agent says now that there will be none.
func Close(v View, l Limits, id uuid.UUID, noMail bool) (Change, error) {
	d, err := decide(v, l, VerbClose)
	if err != nil {
		return Change{}, err
	}
	r, found, err := d.row(id)
	if err != nil {
		return Change{}, err
	}
	if !found || r.Out || r.Kind != email.KindMail {
		return Change{}, email.ErrLost
	}
	if noMail {
		d.block = append(d.block, Block{Address: d.key(ColumnAddress, untagged(r.Party.Address)), Why: ReasonNoMail})
	}
	waiting, err := d.pick(Pick{Column: ColumnThread, Key: idKey(r.Thread),
		States: []email.State{email.StateAccepted, email.StateHanded}})
	if err != nil {
		return Change{}, err
	}
	for _, in := range waiting {
		if !in.Holds() || in.Keys.Agent != r.Keys.Agent || in.At.After(r.At) {
			continue
		}
		if err := d.closeOne(in); err != nil {
			return Change{}, err
		}
	}
	return d.change(), nil
}

func (d *decision) closeOne(in Row) error {
	drafts, err := d.drafts(in.ID)
	if err != nil || slices.ContainsFunc(drafts, func(r Row) bool { return r.State != email.StateRewrite }) {
		return err
	}
	for _, r := range drafts {
		r.Reason, r.Due = ReasonNoAnswer, time.Time{}
		if err := d.step(&r, email.StateDropped); err != nil {
			return err
		}
	}
	return d.keptPromise(&in, email.StateClosed, ReasonNoAnswer)
}
