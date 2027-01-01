package book

import (
	"cmp"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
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
//   - The state of this very draft: the call was made before. Its Room says whether it still
//     has to wait. One that is to be asked about again ([email.Draft.Again]) is saved instead.
//   - [ReasonStands]: another answer stands there, with its Room, and nothing was saved.
//   - No State: nothing was saved, for the Reason or the Limit that it names.
func Write(v View, l Limits, d email.Draft) (Change, email.Standing, error) {
	dec, err := decide(v, l, VerbWrite)
	if err != nil {
		return Change{}, email.Standing{}, err
	}
	switch {
	case d.ID == uuid.Nil || d.Agent == "":
		return Change{}, email.Standing{}, errors.New("book: a draft needs the id of its call and its agent")
	case len(d.Subject) > mailtext.MaxSubject: // a cut one would hide from its check what leaves
		return Change{}, email.Standing{}, errors.New("book: the subject of a draft is longer than one that leaves")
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
	r, found, err := w.made()
	if err != nil {
		return email.Standing{}, err
	}
	if found && (!w.d.Again || r.State != email.StateRewrite) {
		return w.standing(r)
	}
	if w.d.Answers == uuid.Nil {
		return w.unasked()
	}
	return w.answer()
}

// made is the row that this very call wrote when it was made before: its own, or that of an
// earlier draft, which has the call's Message-ID since then.
func (w *writing) made() (Row, bool, error) {
	if r, found, err := w.row(w.d.ID); err != nil || found {
		return r, found, err
	}
	id := email.MessageID(w.d.ID, w.l.Domain)
	p := Pick{Column: ColumnMessage, Key: w.messageKey(w.d.To, id)}
	if w.d.Answers != uuid.Nil { // the draft does not say to whom it goes
		p = Pick{Column: ColumnAnswers, Key: idKey(w.d.Answers)}
	}
	rows, err := w.pick(p)
	i := slices.IndexFunc(rows, func(r Row) bool { return r.Out && r.MessageID == id })
	if err != nil || i < 0 {
		return Row{}, false, err
	}
	return rows[i], true, nil
}

// stands is how a row that goes out stands.
func stands(r Row) email.Standing {
	return email.Standing{ID: r.ID, State: r.State, Reason: r.Reason, Word: r.Word, Room: roomy}
}

// standing is how a row that was there before stands, and until when one has to wait that
// nobody has sent yet.
func (w *writing) standing(r Row) (s email.Standing, err error) {
	s = stands(r)
	if r.Sent.IsZero() && (r.State == email.StateChecking || r.State == email.StateWaiting) {
		_, s.Room, err = w.mayGo(r)
	}
	return s, err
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
	if i := slices.IndexFunc(rows, func(r Row) bool { return r.State == email.StateRewrite }); i >= 0 {
		return w.saveAnswer(in, rows[i])
	}
	if i := slices.IndexFunc(rows, standsThere); i >= 0 && !w.d.Another {
		s, err := w.standing(rows[i])
		s.Reason = ReasonStands
		return s, err
	}
	r := Row{Message: email.Message{ID: w.d.ID, Thread: in.Thread, Answers: in.ID, Kind: email.KindAnswer,
		Subject: in.Subject, Refers: in.Answering()}}
	w.party(&r, in.Party) // by where it goes, which a stray itself is not found by ([strays])
	return w.saveAnswer(in, r)
}

// saveAnswer saves r, an answer to in and to the earlier emails of the thread that its agent
// has. It notes that the agent has them, also where the word that it was woken has not come
// yet: that may take longer than the agent does to answer.
func (w *writing) saveAnswer(in, r Row) (email.Standing, error) {
	owed, err := w.owed(in, w.d.Given...)
	if err != nil {
		return email.Standing{}, err
	}
	r.Also = nil
	for _, o := range owed {
		if o.ID != in.ID {
			r.Also = append(r.Also, o.ID)
		}
	}
	s, err := w.save(r)
	if err != nil || s.State == "" {
		return s, err
	}
	for _, o := range owed {
		if o.State != email.StateAccepted {
			continue
		}
		if err = w.handed(&o); err != nil {
			return email.Standing{}, err
		}
	}
	return s, nil
}

// answerable is whether an agent may answer in: it has it, it is not another's to answer,
// and somebody reads the answer.
func answerable(in Row) bool {
	return !in.Out && in.Kind == email.KindMail && !in.Party.Who.Program() && in.Reason != ReasonCopy &&
		slices.Contains(email.LetIn, in.State)
}

// standsThere is whether r is an email of ours that is on its way, or has arrived, or may
// have. One that came back is none, and neither is one that never left.
func standsThere(r Row) bool {
	return r.Out && slices.Contains([]email.State{email.StateChecking, email.StateWaiting, email.StateDelivered, email.StateUnsure}, r.State)
}

// unasked writes an email that answers nobody: to an outsider, for which there are limits of
// its own, also where they wrote before, or to one of the company's people.
func (w *writing) unasked() (email.Standing, error) {
	to := w.d.To
	switch {
	case !to.Who.Valid() || to.Address.IsZero():
		return email.Standing{}, errors.New("book: a draft that answers nobody needs whom it goes to")
	case w.d.Thread != uuid.Nil:
		return email.Standing{}, errors.New("book: a draft that answers nobody begins a thread, and is in none yet")
	}
	if to.Who.Program() {
		return refused(ReasonNotYours) // nobody reads what a system or a site is sent
	}
	for _, address := range []string{to.Address.Key(), untagged(to.Address)} {
		if why, err := w.v.Blocked(w.key(ColumnAddress, address)); err != nil || why != "" {
			s, _ := refused(why)
			return s, err
		}
	}
	r := Row{Message: email.Message{ID: w.d.ID, Thread: w.d.ID, Agent: w.d.Agent, Kind: email.KindColleague, Subject: w.d.Subject,
		For: w.d.For, ForAccount: w.d.ForAccount}}
	w.party(&r, to)
	before := Pick{Column: ColumnWriter, Key: r.Keys.Writer, States: []email.State{email.StateRewrite}}
	if to.Who == email.WhoOutsider {
		r.Kind, before.States = email.KindFirst, nil
	}
	rows, err := w.pick(before)
	if err != nil {
		return email.Standing{}, err
	}
	for _, o := range rows {
		if Replaces(r.Message, o.Message) {
			w.party(&o, to)
			o.For, o.ForAccount = w.d.For, w.d.ForAccount // who asked for these words, and maybe not for the first ones
			return w.save(o)
		}
	}
	if r.Kind == email.KindColleague {
		return w.save(r)
	}
	if limit := unanswered(rows); limit != "" {
		return email.Standing{Room: email.Room{May: email.MayNo, Limit: limit}}, nil
	}
	return w.first(r)
}

// Replaces is whether m, an email that answers nobody, takes the place of o, whose check wants other words. To
// an outsider an agent has only one such email, also where its check objects to what stands in the address and
// the new one leaves that out. To a colleague there can be many, and one about something else, or to the next
// holder of the seat, is another. No draft in that state outlives its agent ([Delete]), so its handle says whose
// it is.
func Replaces(m, o email.Message) bool {
	return o.State == email.StateRewrite && o.Agent == m.Agent && o.Kind == m.Kind && writer(o.Party) == writer(m.Party) &&
		(m.Kind == email.KindFirst || o.Party.Address.Key() == m.Party.Address.Key() && o.Subject == m.Subject)
}

// unanswered is the limit that the last first email to somebody holds another one to, while it
// waits for their answer or for other words of its agent, and empty where neither is so. rows are
// all emails to and from him, the newest first. What the check stopped is no answer, nor is a stray.
func unanswered(rows []Row) string {
	for _, r := range rows {
		switch {
		case !r.Out && r.Kind == email.KindMail && !r.Stray && r.Word == email.WordFine && r.State != email.StateChecked:
			return ""
		case r.Kind != email.KindFirst:
		case r.State == email.StateRewrite:
			return LimitUnsent
		case standsThere(r):
			return LimitUnanswered
		}
	}
	return ""
}

// first saves a first email, of which an agent and the company have a few a day. One is
// used up as soon as it is saved, so nobody can have a hundred of them checked.
func (w *writing) first(r Row) (email.Standing, error) {
	scopes := []struct {
		counter
		most int
	}{{counter{coord.OrgScope, CounterFirst}, firstByCompany}, {counter{scopeOf(w.d.Agent), CounterFirst}, firstByAgent}}
	for _, c := range scopes {
		t, err := w.tally(c.counter)
		if err != nil {
			return email.Standing{}, err
		}
		if room := w.l.fits(LimitFirst, t, 0, aDay(c.most)); room.May != email.MayYes {
			return email.Standing{Room: room}, nil
		}
	}
	s, err := w.save(r)
	if err != nil || s.State == "" {
		return s, err
	}
	return s, w.add(CounterFirst, []string{"", w.d.Agent}, whole)
}

// save puts the draft into r, a new row or the one of a draft whose agent was asked for
// other words, and has it checked.
func (w *writing) save(r Row) (email.Standing, error) {
	r.Agent, r.Out, r.Keys.Agent, r.At = w.d.Agent, true, w.d.Agent, w.l.Now
	size := cmp.Or(w.d.Size, w.d.Body.Size())
	room, saved, err := w.roomFor(r, size)
	if err != nil || !saved {
		return email.Standing{Room: room}, err
	}
	if w.d.Subject != "" {
		r.Subject = w.d.Subject
	}
	if r.Return.Domain() != w.l.Domain { // it is new, or of a domain that the company has no longer
		if r.Return, err = w.returnAddress(r.ID); err != nil {
			return email.Standing{}, err
		}
		r.Keys.Return = w.key(ColumnReturn, r.Return.Key())
	}
	// Whoever composed the email put its Message-ID into it, and knew only the id of the
	// call and not into which row it goes. With another one here no answer finds its thread.
	r.MessageID = email.MessageID(w.d.ID, w.l.Domain)
	r.Keys.Message = w.messageKey(r.Party, r.MessageID)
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

// roomFor is whether there is room for r, now or soon, and whether r is saved. What somebody
// waits for goes on its place, which is good for one answer. Anything else needs room in the
// budgets, where it can wait for the next day, and at once in the store and in its thread: for
// an outsider no more answers are saved than he may get in a day.
func (w *writing) roomFor(r Row, bytes int64) (room email.Room, saved bool, err error) {
	placed, err := w.placed(r)
	if err != nil || placed {
		return roomy, placed, err
	}
	if room, err = w.toSend(w.d.Agent, sharesOf(r)); err != nil || room.May == email.MayNo {
		return room, false, err
	}
	atOnce, err := w.toStore(bytes, sharesOf(r))
	if err == nil && atOnce.May == email.MayYes && r.Kind == email.KindAnswer {
		atOnce, err = w.threadRoom(r.Thread, r.Party.Who, w.isToGo(r.ID))
	}
	if err != nil || atOnce.May != email.MayYes {
		return atOnce, false, err
	}
	return room, true, nil
}

// placed is whether r goes on the place of an email that no other answer is under way for.
func (w *writing) placed(r Row) (bool, error) {
	promises, err := w.promises(r)
	if err != nil {
		return false, err
	}
	for _, in := range promises {
		under, underErr := w.underWay(in, r.ID)
		if underErr != nil || !under {
			return underErr == nil, underErr
		}
	}
	return false, nil
}

// isToGo is whether an answer other than but is still to go for a row of a thread: one that is
// saved, or one that somebody waits for and nobody has written.
func (w *writing) isToGo(but uuid.UUID) func(r Row) (bool, error) {
	return func(r Row) (bool, error) {
		if r.Out {
			return r.ID != but && r.Sent.IsZero() && slices.Contains(unsent, r.State), nil
		}
		drafts, err := w.drafts(r)
		return r.Holds() && len(drafts) == 0, err
	}
}

// Close ends the promise to answer an email, and those of the earlier ones of its thread
// that its agent has: it says that they need no answer. noMail notes that nobody writes
// first to that address any more. Of a stray that is not noted, since its writer may have said so to
// somebody else.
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
	if noMail && !r.Stray {
		d.block = append(d.block, Block{Address: d.key(ColumnAddress, untagged(r.Party.Address)), Why: ReasonNoMail})
	}
	owed, err := d.owed(r)
	if err != nil {
		return Change{}, err
	}
	for _, in := range owed {
		if err := d.closeOne(in); err != nil {
			return Change{}, err
		}
	}
	return d.change(), nil
}

func (d *decision) closeOne(in Row) error {
	if under, err := d.underWay(in, uuid.Nil); err != nil || under {
		return err
	}
	drafts, err := d.drafts(in)
	if err != nil {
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
