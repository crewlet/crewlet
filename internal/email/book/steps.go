package book

import (
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/period"
)

// Why an email of ours went no further, beside the words of its check and whatever the
// server that tried to deliver it said.
const (
	// ReasonStopped is a no of the check.
	ReasonStopped = "check"
	// ReasonSilent is one that the check gave no word about, however often it was asked.
	ReasonSilent = "no_word"
	// ReasonBroken is one that ended every server that checked it.
	ReasonBroken = "broken"
	// ReasonNotRewritten is one whose agent wrote no other words for a day.
	ReasonNotRewritten = "not_rewritten"
	// ReasonTries is one that was tried until nobody would try any longer.
	ReasonTries = "tries"
	// ReasonDomain is one from an address that the company has no longer.
	ReasonDomain = "domain"
	// ReasonGone is an address that does not exist.
	ReasonGone = "no_such_address"
	// ReasonNoMail is an address whose owner wants no email.
	ReasonNoMail = "no_mail"
)

// pageSize is how many due rows are read at once. Those that can't go now are passed over,
// so that they hide nothing behind them.
const pageSize = 64

// Due is what can be worked now, the longest due first. It leaves out what r says can take
// nothing at the moment, and what a new writer sent to an agent that has enough of those;
// never an email whose writer has waited too long, since its sentence needs neither.
func Due(v View, l Limits, r email.Ripe) ([]email.Message, error) {
	d, err := decide(v, l, "")
	if err != nil {
		return nil, err
	}
	domains := map[string]bool{}
	for _, domain := range r.Domains {
		domains[d.key(ColumnDomain, registered(domain))] = true
	}
	ripe := &ripe{decision: d, Ripe: r, domains: domains, inHand: map[string]int{}, taken: map[string]bool{}}
	var out []email.Message
	for _, s := range []Span{
		// What a clock that ran ahead wrote comes first: each step puts it right, and it
		// must not wait until nothing else is due.
		{After: l.Now.Add(aheadOfTime), Until: endOfTime},
		{Until: l.Now},
	} {
		s.States, s.Most = r.States, pageSize
		for {
			rows, err := v.Due(s)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				if len(out) >= r.Most {
					return out, nil
				}
				can, err := ripe.can(row)
				if err != nil {
					return nil, err
				}
				if can {
					out = append(out, Show(l, row))
				}
			}
			if len(rows) < pageSize {
				break
			}
			s.Skip += len(rows)
		}
	}
	return out, nil
}

// endOfTime is later than any time a row can have.
var endOfTime = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// ripe is one question for what is due.
type ripe struct {
	*decision
	email.Ripe
	domains map[string]bool // that can take nothing now
	inHand  map[string]int  // of an agent, the emails of new writers that it was handed
	taken   map[string]bool // of a domain, whether it has taken an email of ours
}

// can is whether r can be worked now.
func (r *ripe) can(row Row) (bool, error) {
	if r.l.late(row) {
		return true, nil
	}
	in := row.State == email.StateAccepted || row.State == email.StateHanded
	if in && row.Keys.Agent == "" || slices.Contains(r.Agents, row.Agent) || r.domains[row.Keys.Domain] {
		return false, nil // the first one's agent has gone, and only the sentence is left to say
	}
	if r.Known {
		taken, asked := r.taken[row.Keys.Domain]
		if !asked {
			rows, err := r.pick(Pick{Column: ColumnDomain, Key: row.Keys.Domain, States: []email.State{email.StateDelivered}, Most: 1})
			if err != nil {
				return false, err
			}
			taken = len(rows) > 0
			r.taken[row.Keys.Domain] = taken
		}
		if !taken {
			return false, nil
		}
	}
	if row.State != email.StateAccepted || !row.New {
		return true, nil
	}
	n, asked := r.inHand[row.Agent]
	if !asked {
		// One that is still handed has come within a day, and an hour is for the clocks.
		rows, err := r.pick(Pick{Column: ColumnAgent, Key: row.Keys.Agent, Since: r.l.Now.Add(-aheadOfTime),
			States: []email.State{email.StateHanded}})
		if err != nil {
			return false, err
		}
		for _, o := range rows {
			if o.New && r.l.fresh(o.Handed, newWakesFor) {
				n++
			}
		}
	}
	if n >= newWakes {
		r.inHand[row.Agent] = n
		return false, nil
	}
	r.inHand[row.Agent] = n + 1
	return true, nil
}

// Claim takes the next step of an email that waits for its check or for its delivery. by
// names this one claim and no other, also where one server claims twice.
//
// ITS CHANGE IS WRITTEN ALSO WHERE THE ERROR IS [email.ErrLost]. The step is then not the
// caller's, and the change says what became of the email instead: there is no room for it
// yet, its word is too old, or it goes no further.
func Claim(v View, l Limits, id uuid.UUID, by string) (Change, email.Message, error) {
	d, err := decide(v, l, VerbClaim)
	if err != nil {
		return Change{}, email.Message{}, err
	}
	if by == "" {
		return Change{}, email.Message{}, errors.New("book: a claim has to name itself")
	}
	r, found, err := d.row(id)
	if err != nil {
		return Change{}, email.Message{}, err
	}
	if !found || !l.due(r.Due) || r.State != email.StateChecking && r.State != email.StateWaiting {
		return Change{}, email.Message{}, email.ErrLost
	}
	claim := d.claimCheck
	if r.State == email.StateWaiting {
		claim = d.claimTry
	}
	if err := claim(&r, by); err != nil && !errors.Is(err, email.ErrLost) {
		return Change{}, email.Message{}, err
	} else if err != nil {
		return d.change(), email.Message{}, err
	}
	return d.change(), Show(l, r), nil
}

// claimCheck lets one server ask the check about r.
func (d *decision) claimCheck(r *Row, by string) error {
	if r.Claims++; r.Claims >= maxClaims {
		return lost(d.stopped(r, ReasonBroken))
	}
	r.By, r.Due = by, d.l.Now.Add(checkClaim)
	return d.step(r, email.StateChecking)
}

// lost says that a step is not the caller's, unless something worse happened.
func lost(err error) error {
	if err != nil {
		return err
	}
	return email.ErrLost
}

// claimTry lets one server try to deliver r. The claim itself says when the next try is,
// so a server that dies leaves nothing to repair. The first one ends the promise that r
// answers, and counts r as sent.
func (d *decision) claimTry(r *Row, by string) error {
	written := r.Kind != email.KindSentence // by an agent
	switch {
	case written && r.Return.Domain() != d.l.Domain:
		// Its text, its signature and its return address are of a domain that is no longer
		// the company's. The fixed sentence has none of that before it is tried.
		r.Reason = ReasonDomain
		return lost(d.over(r, email.StateDropped))
	case r.Copies >= maxCopies:
		return lost(d.over(r, email.StateUnsure))
	case r.Tries >= maxTries:
		r.Reason = ReasonTries
		return lost(d.over(r, email.StateUndelivered))
	case written && r.Sent.IsZero() && (r.Word != email.WordSend || !d.l.fresh(r.Asked, wordSends)):
		r.Word, r.Due = "", d.l.Now
		return lost(d.step(r, email.StateChecking))
	}
	if r.Sent.IsZero() {
		promises, err := d.promises(*r)
		if err != nil {
			return err
		}
		if len(promises) == 0 {
			room, err := d.unpromised(*r)
			if err != nil {
				return err
			}
			if room.May != email.MayYes {
				r.Due = d.l.again(room)
				return lost(d.step(r, email.StateWaiting))
			}
		}
		if err := d.first(r, promises); err != nil {
			return err
		}
	}
	r.Tries++
	r.By, r.Leaving = by, false
	r.Due = d.l.Now.Add(max(tryClaim, wait(r.Tries)))
	return d.step(r, email.StateWaiting)
}

// wait is how long after so many tries the next one is.
func wait(tries int) time.Duration { return waits[min(tries, len(waits))-1] }

// again is when an email is looked at again for which there is no room: once the window
// turns over, and after a day at most.
func (l Limits) again(room email.Room) time.Time {
	if room.Until.IsZero() {
		return l.Now.Add(placesWait)
	}
	return earlier(room.Until, l.Now.Add(24*time.Hour))
}

// promises are the emails that r answers and somebody still waits for: the one it was
// written to, which comes first, and those of its thread that its agent had before the run
// that wrote it began. One that was handed later wakes the agent by itself.
func (d *decision) promises(r Row) ([]Row, error) {
	if r.Answers == uuid.Nil {
		return nil, nil
	}
	rows, err := d.pick(Pick{Column: ColumnThread, Key: idKey(r.Thread),
		States: []email.State{email.StateAccepted, email.StateHanded}})
	if err != nil {
		return nil, err
	}
	rows = slices.DeleteFunc(rows, func(in Row) bool {
		given := in.State == email.StateHanded && !r.Began.IsZero() && !in.Handed.After(r.Began)
		return !in.Holds() || in.ID != r.Answers && !given
	})
	if i := slices.IndexFunc(rows, func(in Row) bool { return in.ID == r.Answers }); i > 0 {
		rows[0], rows[i] = rows[i], rows[0]
	}
	return rows, nil
}

// unpromised is whether there is room for an email that nobody waits for: beside every
// place that is held for one somebody does.
func (d *decision) unpromised(r Row) (email.Room, error) {
	room, err := d.toSend(r.Keys.Agent)
	if err != nil || r.Kind != email.KindAnswer {
		return room, err
	}
	inThread, err := d.threadRoom(r.Thread, r.Party.Who)
	return worst(room, inThread), err
}

// threadRoom is whether one more answer may go to an outsider in his thread today, beside
// those that somebody waits for.
func (d *decision) threadRoom(thread uuid.UUID, who email.Who) (email.Room, error) {
	if who != email.WhoOutsider {
		return roomy, nil
	}
	rows, err := d.pick(Pick{Column: ColumnThread, Key: idKey(thread)})
	if err != nil {
		return email.Room{}, err
	}
	held, day := 0, coord.Slot{Label: d.l.Windows[0].Label}
	for _, r := range rows {
		switch {
		case r.Holds():
			held++
		case r.Out && d.l.today(r.Sent):
			day.Used++
		}
	}
	return d.l.budget(LimitThread, coord.Tally{Slots: [len(period.Periods)]coord.Slot{day}}, held, aDay(answersInThread)), nil
}

// first is the first claim of r: r counts as sent, and nobody waits any longer for what it
// answers.
func (d *decision) first(r *Row, promises []Row) error {
	r.Sent = d.l.Now
	if err := d.sent(r.Keys.Agent); err != nil {
		return err
	}
	for _, in := range promises {
		if err := d.keptPromise(&in, email.StateAnswered, ""); err != nil {
			return err
		}
	}
	// An agent may answer an email after it said that none was needed.
	in, found, err := d.row(r.Answers)
	if err != nil || !found || in.State != email.StateClosed || in.Reason != ReasonNoAnswer {
		return err
	}
	return d.keptPromise(&in, email.StateAnswered, "")
}

// keptPromise ends the promise of an email that came in, and its place with it.
func (d *decision) keptPromise(in *Row, to email.State, reason string) error {
	in.AnswerBy, in.Due, in.Reason = time.Time{}, time.Time{}, reason
	return d.step(in, to)
}

// sentence writes the fixed sentence for in: an email of its own that needs no check, since
// no agent and no model wrote it. It counts as sent at once, in the record that ends the
// promise, so the place passes to it and nobody can take it in between.
func (d *decision) sentence(in Row) error {
	r := Row{Message: email.Message{
		ID: sentenceID(in.ID), Thread: in.Thread, Answers: in.ID, Agent: in.Agent, Out: true, Kind: email.KindSentence,
		Party: in.Party, Subject: in.Subject, MessageID: email.MessageID(sentenceID(in.ID), d.l.Domain),
		Refers: answering(in), At: d.l.Now, Due: d.l.Now,
	}, Sent: d.l.Now}
	r.Keys = Keys{Agent: in.Keys.Agent, Message: d.key(ColumnMessage, r.MessageID), Address: in.Keys.Address,
		Writer: in.Keys.Writer, Domain: in.Keys.Domain}
	if err := d.sent(r.Keys.Agent); err != nil {
		return err
	}
	return d.step(&r, email.StateWaiting)
}

// answering is the ids that an answer to in names: those of the thread before it, and in
// itself last.
func answering(in Row) []string {
	if in.MessageID == "" {
		return in.Refers
	}
	return append(slices.Clone(in.Refers), in.MessageID)
}

// saySentence ends promises with the fixed sentence, which is written to the first of
// them, and ends every draft for one of them that nobody has sent yet.
func (d *decision) saySentence(promises []Row) error {
	if err := d.sentence(promises[0]); err != nil {
		return err
	}
	for _, in := range promises {
		if err := d.keptPromise(&in, email.StateClosed, ReasonSentence); err != nil {
			return err
		}
		drafts, err := d.drafts(in.ID)
		if err != nil {
			return err
		}
		for _, r := range drafts {
			r.Reason, r.By, r.Due = ReasonSentence, "", time.Time{}
			if err := d.step(&r, email.StateDropped); err != nil {
				return err
			}
		}
	}
	return nil
}

// drafts are the answers to an email that nobody has sent and that may still go.
func (d *decision) drafts(id uuid.UUID) ([]Row, error) {
	rows, err := d.pick(Pick{Column: ColumnAnswers, Key: idKey(id),
		States: []email.State{email.StateChecking, email.StateRewrite, email.StateWaiting}})
	return slices.DeleteFunc(rows, func(r Row) bool { return !r.Sent.IsZero() }), err
}

// stopped ends an email that must not leave. Whoever waited for it gets the fixed
// sentence, in the same change. Where nobody does, or another answer is still on its way,
// the agent is told.
func (d *decision) stopped(r *Row, reason string) error {
	r.Reason = reason
	promises, err := d.promises(*r)
	if err != nil {
		return err
	}
	others, err := d.drafts(r.Answers)
	if err != nil {
		return err
	}
	if len(promises) == 0 || slices.ContainsFunc(others, func(o Row) bool { return o.ID != r.ID && o.State != email.StateRewrite }) {
		return d.over(r, email.StateStopped)
	}
	r.By, r.Due = "", time.Time{}
	if err := d.step(r, email.StateStopped); err != nil {
		return err
	}
	return d.saySentence(promises)
}

// over ends the way of an email of ours, and has its agent told. Nobody is told of the
// fixed sentence, which no agent wrote.
func (d *decision) over(r *Row, to email.State) error {
	r.By, r.Due = "", d.l.Now
	if r.Kind == email.KindSentence || r.Keys.Agent == "" {
		r.Due = time.Time{}
	}
	return d.step(r, to)
}

// Ahead asks whether the last bytes of a delivery may go. Without a nil error they may
// not: the claim is another server's by now, or over, or somebody erased the email.
//
// It is a change of its own, so the book knows of every copy that may have arrived. A
// third one never goes ([maxCopies]).
func Ahead(v View, l Limits, id uuid.UUID, by string) (Change, error) {
	d, err := decide(v, l, VerbAhead)
	if err != nil {
		return Change{}, err
	}
	r, found, err := d.row(id)
	if err != nil {
		return Change{}, err
	}
	if !found || r.State != email.StateWaiting || by == "" || r.By != by || l.due(r.Due) || r.Leaving || r.Copies >= maxCopies {
		return Change{}, email.ErrLost
	}
	r.Copies++
	r.Leaving = true
	err = d.step(&r, email.StateWaiting)
	return d.change(), err
}

// End says how a step of an email ended. What it may say depends on where the email is:
//
//   - accepted or handed: State handed, once its agent was woken. State closed, once
//     whoever wrote it has waited too long ([email.Message.Late]): the fixed sentence is
//     then written.
//   - checking: the Word of the check. An empty one is none, and Silent says that a model
//     that works gave none.
//   - waiting: State delivered or undelivered. None says that it is to be tried again.
//   - rewrite, stopped, undelivered, unsure, dropped: the same State, once its agent was
//     told.
//
// A check and a delivery are ended by whoever claimed them, or the error is
// [email.ErrLost]. Only a delivery that the other mail server took is believed of a claim
// that is over, since a copy more would be the price of not listening.
func End(v View, l Limits, id uuid.UUID, by string, o email.Outcome) (Change, error) {
	d, err := decide(v, l, VerbEnd)
	if err != nil {
		return Change{}, err
	}
	r, found, err := d.row(id)
	if err != nil {
		return Change{}, err
	}
	if !found {
		return Change{}, email.ErrLost
	}
	switch r.State {
	case email.StateAccepted, email.StateHanded:
		err = d.endWake(&r, o)
	case email.StateChecking:
		err = d.endCheck(&r, by, o)
	case email.StateWaiting:
		err = d.endTry(&r, by, o)
	case email.StateRewrite, email.StateStopped, email.StateUndelivered, email.StateUnsure, email.StateDropped:
		err = d.endTold(&r, o)
	default:
		err = email.ErrLost
	}
	if err != nil {
		return Change{}, err
	}
	return d.change(), nil
}

func (d *decision) endWake(r *Row, o email.Outcome) error {
	switch {
	case o.State == email.StateClosed && d.l.late(*r):
		return d.saySentence([]Row{*r})
	case o.State == email.StateClosed:
		return email.ErrLost // an answer may still come
	case o.State != email.StateHanded:
		return errors.New("book: an email that came in ends a step handed or closed")
	}
	if r.Wakes++; r.Handed.IsZero() {
		r.Handed = d.l.Now
	}
	if !r.Holds() {
		r.Due, r.Reason = time.Time{}, ReasonSystem
		return d.step(r, email.StateClosed)
	}
	// A clock that ran ahead may have promised an answer for a week from now.
	r.AnswerBy = earlier(r.AnswerBy, d.l.Now.Add(AnswerWithin))
	r.Due = r.AnswerBy
	for _, after := range wakesAgain {
		if again := r.Handed.Add(after); again.After(d.l.Now) {
			r.Due = earlier(r.Due, again)
			break
		}
	}
	return d.step(r, email.StateHanded)
}

func (d *decision) endCheck(r *Row, by string, o email.Outcome) error {
	if by == "" || r.By != by {
		return email.ErrLost
	}
	r.By, r.Claims = "", 0
	switch {
	case o.Word == email.WordSend:
		r.Word, r.Asked, r.Silent, r.Reason, r.Due = o.Word, d.l.Now, 0, "", d.l.Now
		return d.step(r, email.StateWaiting)
	case o.Word == email.WordStop:
		r.Word, r.Asked = o.Word, d.l.Now
		return d.stopped(r, ReasonStopped)
	case o.Word.Rewrite():
		r.Word, r.Asked, r.Silent, r.Reason = o.Word, d.l.Now, 0, string(o.Word)
		if r.Rewrites >= maxRewrites || r.Keys.Agent == "" { // or its agent has gone, and nobody is left to write them
			return d.stopped(r, string(o.Word))
		}
		r.Rewrites++
		r.Wakes, r.Due = 0, d.l.Now.Add(rewriteWait)
		return d.step(r, email.StateRewrite)
	case o.Word != "":
		return errors.New("book: this is no word about an email that goes out")
	}
	if o.Silent {
		if r.Silent++; r.Silent >= maxSilent {
			return d.stopped(r, ReasonSilent)
		}
	}
	r.Due = d.l.forward(r.Due, o.Due)
	return d.step(r, email.StateChecking)
}

// forward is the next look at a row whose claim set one, where a step may bring it closer
// and never put it off.
func (l Limits) forward(due, sooner time.Time) time.Time {
	if !sooner.IsZero() {
		due = earlier(due, sooner)
	}
	if due.Before(l.Now) {
		return l.Now
	}
	return due
}

func (d *decision) endTry(r *Row, by string, o email.Outcome) error {
	if o.State == email.StateDelivered && r.Tries > 0 {
		r.Reason, r.By, r.Leaving, r.Due = "", "", false, time.Time{}
		return d.step(r, email.StateDelivered)
	}
	if by == "" || r.By != by {
		return email.ErrLost
	}
	if r.Leaving && !o.Unsure {
		r.Copies-- // they answered, so this one did not arrive
	}
	r.By, r.Leaving, r.Reason = "", false, o.Reason
	switch {
	case o.State == email.StateUndelivered:
		if o.Dead {
			r.Reason = ReasonGone
			d.block = append(d.block, Block{Address: r.Keys.Address, Why: ReasonGone})
		}
		return d.over(r, email.StateUndelivered)
	case o.State != "" && o.State != email.StateWaiting:
		return errors.New("book: a try to deliver ends delivered or undelivered, or is made again")
	case r.Copies >= maxCopies, r.Copies > 0 && r.Tries >= maxTries:
		return d.over(r, email.StateUnsure)
	case r.Tries >= maxTries:
		r.Reason = ReasonTries
		return d.over(r, email.StateUndelivered)
	}
	r.Due = d.l.forward(earlier(r.Due, d.l.Now.Add(wait(r.Tries))), o.Due)
	return d.step(r, email.StateWaiting)
}

func (d *decision) endTold(r *Row, o email.Outcome) error {
	if o.State != r.State || r.AtRest() {
		return email.ErrLost
	}
	if r.State != email.StateRewrite {
		r.Due = time.Time{}
		return d.step(r, r.State)
	}
	if r.Wakes++; r.Wakes == 1 {
		// An email that somebody waits for ends with the sentence before that.
		r.Due = d.l.Now.Add(24 * time.Hour)
		return d.step(r, email.StateRewrite)
	}
	r.Reason, r.Due = ReasonNotRewritten, time.Time{}
	return d.step(r, email.StateStopped)
}
