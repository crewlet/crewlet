package book

import (
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/textcut"
)

// Why an email of ours went no further, beside the words of its check and whatever the
// server that tried to deliver it said.
const (
	// ReasonStopped is a no of the check.
	ReasonStopped = "check"
	// ReasonSilent is one that the check gave no word about: a model that works three times, or
	// nobody for a day.
	ReasonSilent = "no_word"
	// ReasonBroken is one that ended every server that checked it.
	ReasonBroken = "broken"
	// ReasonNotRewritten is one whose agent wrote no other words for a day.
	ReasonNotRewritten = "not_rewritten"
	// ReasonTries is one that was tried until nobody would try any longer, and ReasonTwice one of
	// which two copies may have arrived.
	ReasonTries = "tries"
	ReasonTwice = "twice"
	// ReasonUnfit is one that no server can take as it is written.
	ReasonUnfit = "unfit"
	// ReasonLeft is one to a colleague at an address that nobody active in the company has any
	// more, and ReasonUnread one that couldn't be read for as long as it may wait.
	ReasonLeft   = "left"
	ReasonUnread = "unread"
	// ReasonDomain is one from an address that the company has no longer.
	ReasonDomain = "domain"
	// ReasonGone is an address that does not exist.
	ReasonGone = "no_such_address"
	// ReasonFull, ReasonSpam and ReasonUnsaid are of one that a mail server took and sent back
	// later: since the inbox is full, as spam, or for a reason that its notice doesn't say.
	// All four are what the notice's codes are read as ([mailtext.Failures]).
	ReasonFull   = "inbox_full"
	ReasonSpam   = "refused_as_spam"
	ReasonUnsaid = "unsaid"
	// ReasonNoMail is an address whose owner wants no email.
	ReasonNoMail = "no_mail"
	// ReasonNoRoom is one that may leave and that nobody has tried yet, since a budget or a limit
	// of what is sent has no room for it until [email.Message.Due].
	ReasonNoRoom = "no_room"
)

// Due is what can be worked now, the longest due first. It leaves out what r says can take
// nothing at the moment, and what an outsider sent to an agent that has enough of his kind;
// never an email whose writer has waited too long, since its sentence needs neither. What r
// has begun is left out before anything else, that one too: a step that failed would else be
// due again at once, ahead of all the others.
func Due(v View, l Limits, r email.Ripe) ([]email.Message, error) {
	d, err := decide(v, l, "")
	if err != nil {
		return nil, err
	}
	domains := map[string]bool{}
	for _, domain := range r.Domains {
		domains[d.key(ColumnDomain, mailtext.Owner(domain))] = true
	}
	begun := map[uuid.UUID]email.Begun{}
	for _, b := range r.Begun {
		begun[b.ID] = b
	}
	ripe := &ripe{decision: d, Ripe: r, domains: domains, begun: begun, inHand: map[string]map[string]int{}, taken: map[string]bool{}}
	var out []email.Message
	for _, s := range l.spans(r.States) {
		s.Most = pageSize
		for {
			rows, err := v.Due(s)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				if len(out) >= r.Most {
					return out, nil
				}
				m, can, err := ripe.work(row)
				if err != nil {
					return nil, err
				}
				if can {
					out = append(out, m)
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

// spans are where the rows are that are due in some states ([Limits.due]). What a clock
// that ran ahead has dated comes first: each step puts it right, and it must not wait until
// nothing else is due.
func (l Limits) spans(states []email.State) []Span {
	waits := map[time.Duration][]email.State{}
	for _, s := range states {
		waits[longest(s)] = append(waits[longest(s)], s)
	}
	var spans []Span
	for _, wait := range slices.Sorted(maps.Keys(waits)) {
		spans = append(spans, Span{States: waits[wait], After: l.Now.Add(wait + clockError), Until: endOfTime})
	}
	return append(spans, Span{States: states, Until: l.Now})
}

// endOfTime is later than any time a row can have.
var endOfTime = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// ripe is one question for what is due.
type ripe struct {
	*decision
	email.Ripe
	domains map[string]bool // that can take nothing now
	begun   map[uuid.UUID]email.Begun
	inHand  map[string]map[string]int // of an agent, how many emails of each of the [crowds] it was handed
	taken   map[string]bool           // of a domain, whether it has taken an email of ours
}

// work is row as whoever works it is shown it, and whether that can be done now.
func (r *ripe) work(row Row) (m email.Message, can bool, err error) {
	m = Show(r.l.Now, row)
	if b, begun := r.begun[row.ID]; begun && (b.UnderWay || b.State == row.State && b.Due.Equal(row.Due)) {
		if !b.Failed {
			_, err = r.wakes(row, true) // It is on its way to its agent, and takes its place there.
		}
		return m, false, err
	}
	if m.Late {
		return m, true, nil
	}
	away := slices.Contains(r.Agents, r.agentOf(row))
	if row.State == email.StateAccepted || row.State == email.StateHanded {
		if away || row.Keys.Agent == "" {
			// Nobody can be woken with it now, or ever, and only the sentence is left. It has
			// a day until then, unless nobody can say when that is over.
			m.Late = r.l.undated(row)
			return m, m.Late, nil
		}
		can, err = r.wakes(row, false)
		return m, can, err
	}
	if away || r.domains[row.Keys.Domain] {
		return m, false, nil
	}
	if r.Known {
		can, err = r.took(row.Keys.Domain)
		return m, can, err
	}
	return m, true, nil
}

// agentOf is whom row is for by now, which the settings say of a listed system ([email.Ripe]).
func (r *ripe) agentOf(row Row) string {
	if now := r.Systems[row.Party.Seat]; now != "" && row.Party.Who == email.WhoSystem {
		return now
	}
	return row.Keys.Agent
}

// took is whether the domain with this key has taken an email of ours before.
func (r *ripe) took(domain string) (bool, error) {
	taken, asked := r.taken[domain]
	if !asked {
		rows, err := r.pick(Pick{Column: ColumnDomain, Key: domain, States: []email.State{email.StateDelivered}, Most: 1})
		if err != nil {
			return false, err
		}
		taken = len(rows) > 0
		r.taken[domain] = taken
	}
	return taken, nil
}

// wakes is whether its agent can be woken with row, which an outsider's may have to wait for. Where
// it can, or has begun to be, row takes its place in each of its crowds.
func (r *ripe) wakes(row Row, begun bool) (bool, error) {
	its := crowds(row)
	if row.State != email.StateAccepted || len(its) == 0 {
		return true, nil
	}
	inHand, asked := r.inHand[row.Keys.Agent]
	if !asked {
		// One that was handed over within the hour has come within a day, and an hour is for the clocks.
		rows, err := r.pick(Pick{Column: ColumnAgent, Key: row.Keys.Agent, Since: r.l.Now.Add(-aheadOfTime),
			States: []email.State{email.StateHanded}, Whos: []email.Who{email.WhoOutsider}})
		if err != nil {
			return false, err
		}
		inHand = map[string]int{}
		for _, o := range rows {
			if r.l.fresh(o.Handed, wakesFor) {
				for _, crowd := range crowds(o) {
					inHand[crowd]++
				}
			}
		}
		r.inHand[row.Keys.Agent] = inHand
	}
	if !begun && slices.ContainsFunc(its, func(crowd string) bool { return inHand[crowd] >= wakesAtOnce }) {
		return false, nil
	}
	for _, crowd := range its {
		inHand[crowd]++
	}
	return true, nil
}

// crowds are those with whom the writer of r wakes an agent [wakesAtOnce] at a time: every outsider at
// his domain, or himself alone at a mail service, and all new writers where he was one. All strays are
// one crowd whomever they name. The company's people and what it listed are in none.
func crowds(r Row) []string {
	if r.Party.Who != email.WhoOutsider {
		return nil
	}
	its := []string{r.Keys.Domain}
	if !r.Stray && !countsTogether(mailtext.Owner(r.Party.Address.Domain())) {
		its[0] = r.Keys.Writer
	}
	if r.New {
		its = append(its, "") // which is no key of a domain or of a writer
	}
	return its
}

// Claim takes the next step of an email that waits for its check or for its delivery, for a
// server that saw it stand as seen does. by names this one claim and no other, also where one
// server claims twice.
//
// A CLAIM IS FOR THE STEP THAT ITS SERVER SAW AND FOR THE WORDS THAT IT READ. Where another server
// has taken that step since, or an agent wrote other words, the error is [email.ErrLost] and
// nothing is changed: whether this one may take the step after it was asked of nobody.
//
// ITS CHANGE IS WRITTEN ALSO WHERE THE ERROR IS [email.ErrLost]. The step is then not the
// caller's, and the change says what became of the email instead: there is no room for it
// yet, its word is too old, or it goes no further.
func Claim(v View, l Limits, seen email.Message, by string) (Change, email.Message, error) {
	d, err := decide(v, l, VerbClaim)
	if err != nil {
		return Change{}, email.Message{}, err
	}
	if by == "" {
		return Change{}, email.Message{}, errors.New("book: a claim has to name itself")
	}
	r, found, err := d.row(seen.ID)
	if err != nil {
		return Change{}, email.Message{}, err
	}
	isSo := r.State == seen.State && r.Rewrites == seen.Rewrites
	if !found || !isSo || !l.due(r) || r.State != email.StateChecking && r.State != email.StateWaiting {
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
	return d.change(), Show(l.Now, r), nil
}

// claimCheck lets one server ask the check about r.
func (d *decision) claimCheck(r *Row, by string) error {
	if r.Claims++; r.Claims >= maxClaims {
		return lost(d.stopped(r, ReasonBroken))
	}
	if !r.Asked.IsZero() {
		r.Asked = r.Asked.Add(d.l.Now.Sub(r.Due)) // Nobody asked while it lay there, as on a day without email.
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
		return lost(d.over(r, r.orUnsure(email.StateDropped)))
	case r.spent():
		return lost(d.over(r, r.end()))
	case written && r.Sent.IsZero() && (r.Word != email.WordSend || !d.l.fresh(r.Asked, wordSends)):
		return lost(d.checkAgain(r))
	}
	if r.Sent.IsZero() {
		promises, room, err := d.mayGo(*r)
		if err != nil {
			return err
		}
		if room.May != email.MayYes {
			r.Due, r.Reason = d.l.again(room), ReasonNoRoom
			return lost(d.step(r, email.StateWaiting))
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

// checkAgain has the check say once more whether r may go, since its last word is too old. AN ANSWER
// THAT MIGHT HAVE LEFT IS NOT GIVEN UP FOR THE MINUTES THAT TAKES. So whoever waits for it is looked
// at again only after as long as his email ever waits for its next step ([longest]): twelve hours, by
// when a model whose limit was used up can mostly be asked again. THE TIME IS NOTED ON HIS EMAIL and
// not on r, so it ends also where nobody can ask a model for days. His emails that were put off before
// for other answers have it too: it is over for all of them at once, and he hears one word.
func (d *decision) checkAgain(r *Row) error {
	waiting, err := d.waiting(r.Thread)
	if err != nil {
		return err
	}
	for _, in := range waiting {
		if !isFor(*r, in) && !d.l.putOff(in) {
			continue
		}
		in.Due = d.l.Now.Add(longest(in.State))
		if err := d.step(&in, in.State); err != nil {
			return err
		}
	}
	r.Word, r.Asked, r.Due, r.Reason = "", time.Time{}, d.l.Now, ""
	return d.step(r, email.StateChecking)
}

// mayGo is whether there is room for r, which nobody has sent yet, and the emails that somebody
// still waits for and that it is an answer to: their place is r's.
func (d *decision) mayGo(r Row) (promises []Row, room email.Room, err error) {
	if promises, err = d.promises(r); err != nil || len(promises) > 0 {
		return promises, roomy, err
	}
	room, err = d.unpromised(r)
	return nil, room, err
}

// spent is whether r is not tried again.
func (r Row) spent() bool { return r.Copies >= maxCopies || r.Tries >= maxTries }

// end is what became of a spent r.
func (r *Row) end() email.State {
	if r.Reason = ReasonTries; r.Copies >= maxCopies {
		r.Reason = ReasonTwice
	}
	return r.orUnsure(email.StateUndelivered)
}

// orUnsure is none, which says that no copy of r arrived, or unsure. WHERE ONE MAY HAVE, NOBODY SAYS
// THAT NONE DID: its agent would write the same again.
func (r *Row) orUnsure(none email.State) email.State {
	if r.Copies > 0 {
		return email.StateUnsure
	}
	return none
}

// wait is how long after so many tries the next one is.
func wait(tries int) time.Duration { return waits[min(tries, len(waits))-1] }

// again is when an email is looked at again for which there is no room: once the window
// turns over, and after a day at most.
func (l Limits) again(room email.Room) time.Time {
	if room.Until.IsZero() {
		return l.Now.Add(placesWait)
	}
	return earlier(room.Until, l.Now.Add(longestWait))
}

// promises are the emails that somebody still waits for and that r is an answer to, the one it
// was written to first.
func (d *decision) promises(r Row) ([]Row, error) {
	rows, err := d.waiting(r.Thread)
	return front(slices.DeleteFunc(rows, func(in Row) bool { return !isFor(r, in) }), r.Answers), err
}

// isFor is whether r is an answer to in. That was settled when its words were written, and no
// clock is asked again.
func isFor(r, in Row) bool { return r.Answers == in.ID || slices.Contains(r.Also, in.ID) }

// waiting are the emails of a thread that somebody waits for an answer to.
func (d *decision) waiting(thread uuid.UUID) ([]Row, error) {
	rows, err := d.pick(Pick{Column: ColumnThread, Key: idKey(thread), States: []email.State{email.StateAccepted, email.StateHanded}})
	return slices.DeleteFunc(rows, func(r Row) bool { return !r.Holds() }), err
}

// front is rows with the one that has this id, if there is one, before all others.
func front(rows []Row, id uuid.UUID) []Row {
	if i := slices.IndexFunc(rows, func(r Row) bool { return r.ID == id }); i > 0 {
		rows[0], rows[i] = rows[i], rows[0]
	}
	return rows
}

// owed are the emails that whoever answers in now, or says that it needs no answer, speaks of,
// as long as somebody waits for it: in itself, which comes first, and the earlier ones of its
// thread that its agent has, by the book or because its run was given them. One that came later
// wakes the agent by itself, and so does one that it was not woken with.
func (d *decision) owed(in Row, given ...uuid.UUID) ([]Row, error) {
	rows, err := d.waiting(in.Thread)
	if err != nil {
		return nil, err
	}
	rows = slices.DeleteFunc(rows, func(o Row) bool {
		has := o.State == email.StateHanded || slices.Contains(given, o.ID)
		// What a clock that ran ahead wrote came before anything that a right one has written.
		isEarlier := !o.At.After(in.At) || d.l.ahead(o.At) && !d.l.ahead(in.At)
		return o.ID != in.ID && (!has || !isEarlier)
	})
	return front(rows, in.ID), nil
}

// unpromised is whether there is room for an email that nobody waits for: beside every
// place that is held for one somebody does.
func (d *decision) unpromised(r Row) (email.Room, error) {
	room, err := d.toSend(r.Keys.Agent, sharesOf(r))
	if err != nil || r.Kind != email.KindAnswer {
		return room, err
	}
	inThread, err := d.threadRoom(r.Thread, r.Party.Who, promised)
	return worst(room, inThread), err
}

// promised is whether an answer to r is to go because somebody waits for it.
func promised(r Row) (bool, error) { return r.Holds(), nil }

// threadRoom is whether one more answer may go to an outsider in his thread today, beside
// those that were sent today and one for each row that isToGo names.
func (d *decision) threadRoom(thread uuid.UUID, who email.Who, isToGo func(r Row) (bool, error)) (email.Room, error) {
	if who != email.WhoOutsider {
		return roomy, nil
	}
	rows, err := d.pick(Pick{Column: ColumnThread, Key: idKey(thread)})
	if err != nil {
		return email.Room{}, err
	}
	held, day := 0, coord.Slot{Label: d.l.Windows[0].Label}
	for _, r := range rows {
		if r.Out && d.l.today(r.Sent) {
			day.Used++
			continue
		}
		toGo, err := isToGo(r)
		if err != nil {
			return email.Room{}, err
		}
		if toGo {
			held++
		}
	}
	return d.l.fits(LimitThread, coord.Tally{Slots: [len(period.Periods)]coord.Slot{day}}, held, aDay(answersInThread)), nil
}

// first is the first claim of r: r counts as sent, and nobody waits any longer for what it
// answers.
func (d *decision) first(r *Row, promises []Row) error {
	r.Sent, r.Reason = d.l.Now, ""
	if err := d.sent(r.Keys.Agent, sharesOf(slices.Concat(promises, []Row{*r})...)); err != nil {
		return err
	}
	for _, in := range promises {
		if err := d.keptPromise(&in, email.StateAnswered, ""); err != nil {
			return err
		}
	}
	// An agent may answer an email after it said that none was needed, and a stray after its day.
	in, found, err := d.row(r.Answers)
	if err != nil || !found || in.State != email.StateClosed || !slices.Contains([]string{ReasonNoAnswer, ReasonStray}, in.Reason) {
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
	if err := d.l.hasDomain(); err != nil {
		return err
	}
	if err := d.l.Windows.Validate(); err != nil {
		return err
	}
	r := Row{Message: email.Message{
		ID: sentenceID(in.ID), Thread: in.Thread, Answers: in.ID, Agent: in.Agent, Out: true, Kind: email.KindSentence,
		Party: in.Party, Subject: in.Subject, MessageID: email.MessageID(sentenceID(in.ID), d.l.Domain),
		Refers: in.Answering(), At: d.l.Now, Due: d.l.Now,
	}, Sent: d.l.Now}
	r.Keys = Keys{Agent: in.Keys.Agent, Message: d.messageKey(in.Party, r.MessageID), Address: in.Keys.Address,
		Writer: in.Keys.Writer, Domain: in.Keys.Domain}
	if err := d.sent(r.Keys.Agent, sharesOf(in)); err != nil {
		return err
	}
	return d.step(&r, email.StateWaiting)
}

// dayOver is for in, whose writer has waited for a day. AN ANSWER THAT MAY LEAVE IS NOT GIVEN UP FOR
// THE FIXED SENTENCE (the package doc): in stays open for it, and is looked at again. Without one the
// sentence ends the promise, and every answer that no check has let leave. WHOEVER WROTE HEARS ONE
// WORD, so where such an answer is for more of his emails than in, the one sentence is for all of them
// that have no better one.
//
// A STRAY ENDS ALONE, and without a word: what else its agent has written to him still goes, where there
// is room for one more.
func (d *decision) dayOver(in Row) error {
	ready, err := d.ready(in)
	if err != nil {
		return err
	}
	if ready {
		in.Due = d.l.Now.Add(placesWait)
		return d.step(&in, in.State)
	}
	if in.Stray {
		return d.endStray(in)
	}
	promises := []Row{in}
	for i := 0; i < len(promises); i++ {
		answers, err := d.answers(promises[i])
		if err != nil {
			return err
		}
		for _, r := range answers {
			its, err := d.promises(r)
			if err != nil {
				return err
			}
			for _, o := range its {
				// An answer to a later email whose agent is to write other words goes on while that one's day does.
				if isAmong(promises, o) || isRewriteOfLater(r, promises[i]) && !d.l.late(o) {
					continue
				}
				if ready, err := d.ready(o); err != nil {
					return err
				} else if !ready {
					promises = append(promises, o)
				}
			}
		}
	}
	return d.saySentence(promises)
}

// endStray ends a stray where any other email gets the fixed sentence. NOTHING SHOWS THAT ITS WRITER EVER
// WROTE HERE, so he hears nothing. The place for an answer goes back, and its agent may still write one.
func (d *decision) endStray(in Row) error { return d.keptPromise(&in, email.StateClosed, ReasonStray) }

// ready is whether an answer for in may leave, and waits for nothing but its first try: whoever waits
// has a place for it. ONE THAT IS CHECKED ONCE MORE COUNTS TOO, and shows by in alone.
func (d *decision) ready(in Row) (bool, error) {
	drafts, err := d.drafts(in)
	return d.l.putOff(in) || slices.ContainsFunc(drafts, func(r Row) bool { return r.State == email.StateWaiting }), err
}

// putOff is whether in is looked at again only later although its day is over, since an answer for it
// may still leave. Nothing but [decision.dayOver] and [decision.checkAgain] does that to an email.
func (l Limits) putOff(in Row) bool { return l.late(in) && !l.due(in) }

// isAmong is whether r is one of rows.
func isAmong(rows []Row, r Row) bool {
	return slices.ContainsFunc(rows, func(o Row) bool { return o.ID == r.ID })
}

// saySentence ends promises with the fixed sentence, which is written to the first of
// them, and ends every draft for one of them that nobody has sent yet.
func (d *decision) saySentence(promises []Row) error {
	var drafts []Row
	for _, in := range promises {
		its, err := d.drafts(in)
		if err != nil {
			return err
		}
		drafts = append(drafts, slices.DeleteFunc(its, func(r Row) bool { return isAmong(drafts, r) })...)
	}
	if err := d.sentence(promises[0]); err != nil {
		return err
	}
	for _, in := range promises {
		if err := d.keptPromise(&in, email.StateClosed, ReasonSentence); err != nil {
			return err
		}
	}
	for _, r := range drafts {
		r.Reason, r.By, r.Due = ReasonSentence, "", time.Time{}
		if err := d.step(&r, email.StateDropped); err != nil {
			return err
		}
	}
	return nil
}

// unsent are the states of an email that an agent wrote and that may still go. In the last one
// it may be on its way.
var unsent = []email.State{email.StateChecking, email.StateRewrite, email.StateWaiting}

// answers are the answers for in that nobody has sent and that may still go.
func (d *decision) answers(in Row) ([]Row, error) {
	rows, err := d.pick(Pick{Column: ColumnThread, Key: idKey(in.Thread), States: unsent})
	return slices.DeleteFunc(rows, func(r Row) bool { return !r.Sent.IsZero() || !isFor(r, in) }), err
}

// drafts are those of them that end with the promise to answer in. One to a later email whose agent is
// to write other words does not: it is for whatever those are for.
func (d *decision) drafts(in Row) ([]Row, error) {
	rows, err := d.answers(in)
	return slices.DeleteFunc(rows, func(r Row) bool { return isRewriteOfLater(r, in) }), err
}

// isRewriteOfLater is whether r, an answer for in, is one to a later email whose agent is to write other
// words.
func isRewriteOfLater(r, in Row) bool { return r.State == email.StateRewrite && r.Answers != in.ID }

// underWay is whether another answer for an email than the one with the id but may still go,
// without its agent having to write anything.
func (d *decision) underWay(in Row, but uuid.UUID) (bool, error) {
	drafts, err := d.drafts(in)
	return slices.ContainsFunc(drafts, func(r Row) bool { return r.ID != but && r.State != email.StateRewrite }), err
}

// stopped ends an email that must not leave. Whoever waited for it gets the fixed
// sentence, in the same change, unless another answer is on its way to him or his email is a
// stray. Where nobody gets it the agent is told.
func (d *decision) stopped(r *Row, reason string) error {
	r.Reason = reason
	promises, err := d.promises(*r)
	if err != nil {
		return err
	}
	var left []Row
	for _, in := range promises {
		under, err := d.underWay(in, r.ID)
		if err != nil {
			return err
		}
		switch {
		case under:
		case in.Stray:
			if err := d.endStray(in); err != nil {
				return err
			}
		default:
			left = append(left, in)
		}
	}
	if len(left) == 0 {
		return d.over(r, email.StateStopped)
	}
	r.By, r.Due = "", time.Time{}
	if err := d.step(r, email.StateStopped); err != nil {
		return err
	}
	return d.saySentence(left)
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

// theyHave is whether whoever r went to has it for certain: an agent began a thread with it, and they
// have written there since. No mail server's word about a copy changes that (the package doc).
func (d *decision) theyHave(r Row) (bool, error) {
	if r.Kind != email.KindFirst && r.Kind != email.KindColleague {
		return false, nil
	}
	rows, err := d.pick(Pick{Column: ColumnThread, Key: idKey(r.Thread)})
	return slices.ContainsFunc(rows, func(in Row) bool { return in.Kind == email.KindMail }), err
}

// Ahead asks whether the last bytes of a delivery may go. Without a nil error they may
// not: the claim is another server's by now, or over, or somebody erased the email.
//
// It is a change of its own, so the book knows of every copy that may have arrived. A claim
// lets one go, and after [maxCopies] there is no further claim, so a third never goes.
func Ahead(v View, l Limits, id uuid.UUID, by string) (Change, error) {
	d, err := decide(v, l, VerbAhead)
	if err != nil {
		return Change{}, err
	}
	r, found, err := d.row(id)
	if err != nil {
		return Change{}, err
	}
	if !found || r.State != email.StateWaiting || by == "" || r.By != by || l.due(r) || r.Leaving {
		return Change{}, email.ErrLost
	}
	r.Copies++
	r.Leaving = true
	if err := d.step(&r, email.StateWaiting); err != nil {
		return Change{}, err
	}
	return d.change(), nil
}

// End says how a step of an email ended. What it may say depends on where the email is:
//   - accepted or handed: State handed, once its agent was woken. State closed, once its day is
//     over ([email.Message.Late]), which writes the fixed sentence, but for a stray.
//   - accepted, and from a system or a site: also State closed with [ReasonTaken], State held
//     with [ReasonUnlisted], or State accepted with the Agent that a system has now.
//   - checking: the Word of the check, or none. Silent says that a model that works gave none.
//   - waiting: State delivered or undelivered. None says that it is to be tried again.
//   - either of the two, claimed by nobody: State stopped, where no step can help it.
//   - rewrite, stopped, undelivered, unsure, dropped: the same State, once its agent was told.
//
// Again, with the State that a wake was about, says that it was let go. The package doc has whose
// word counts, and the error is [email.ErrLost] for any other.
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
	case email.StateClosed:
		if r.Reason == ReasonSystem && o.State == email.StateAccepted && o.Again {
			err = d.sendAgain(&r)
		} else {
			err = email.ErrLost
		}
	case email.StateChecking, email.StateWaiting:
		end := d.endCheck
		switch {
		case o.State == email.StateStopped:
			end = d.givenUp
		case r.State == email.StateWaiting:
			end = d.endTry
		}
		err = end(&r, by, o)
	case email.StateRewrite, email.StateStopped, email.StateUndelivered, email.StateUnsure, email.StateDropped:
		err = d.endTold(&r, by, o)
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
	case !r.Holds():
		return d.endProgram(r, o)
	case o.State == email.StateClosed && d.l.due(*r) && (d.l.late(*r) || d.l.undated(*r)):
		return d.dayOver(*r)
	case o.State == email.StateClosed:
		return email.ErrLost // an answer may still come, or it was put off for one meanwhile
	case o.State != email.StateHanded:
		return errors.New("book: an email that came in ends a step handed or closed")
	case d.l.putOff(*r):
		return email.ErrLost // since its agent was woken, and the time that its answer has stays
	}
	return d.handed(r)
}

// endProgram ends a step of a system's or a site's email, which nobody waits for an answer to.
func (d *decision) endProgram(r *Row, o email.Outcome) error {
	switch {
	case o.State == email.StateHanded && d.l.due(*r):
		r.Due, r.Reason = time.Time{}, ReasonSystem
		return d.step(r, email.StateClosed)
	case o.State == email.StateHanded:
		return email.ErrLost // its wake was let go meanwhile, and is sent once more
	case o.State == email.StateClosed && o.Reason == ReasonTaken:
		r.Due, r.Reason = time.Time{}, o.Reason
		return d.step(r, email.StateClosed)
	case o.State == email.StateHeld && o.Reason == ReasonUnlisted:
		r.Due, r.Reason, r.Keys.Message = time.Time{}, o.Reason, "" // nobody goes on where no agent is shown it
		return d.step(r, email.StateHeld)
	case o.State == email.StateAccepted && o.Again:
		return d.sendAgain(r)
	case o.State == email.StateAccepted && o.Agent != "" && r.Party.Who == email.WhoSystem:
		// In a new thread, also where it began its one: what else is in that is the first agent's.
		r.Thread = uuid.NewSHA1(r.ID, []byte("thread of "+o.Agent))
		r.Agent, r.Keys.Agent, r.Due = o.Agent, o.Agent, d.l.Now
		return d.step(r, email.StateAccepted)
	}
	return errors.New("book: a system's or a site's email ends no step in this way")
}

// sendAgain has the wake for an email of a system or a site sent once more, since the last one was
// let go. NOT AT ONCE: the inbox that let it go keeps no more of what waits.
func (d *decision) sendAgain(r *Row) error {
	r.Due, r.Reason = d.l.Now.Add(SentAgainAfter), ""
	return d.step(r, email.StateAccepted)
}

// handed says that its agent has an email that somebody waits for an answer to, and when
// the same wake is sent once more.
func (d *decision) handed(r *Row) error {
	if r.Handed.IsZero() || d.l.ahead(r.Handed) {
		r.Handed = d.l.Now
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

// givenUp stops an email that no step can help ([ReasonLeft], [ReasonUnread]). WITHOUT A CLAIM,
// since the first one of an answer ends the promise to whoever waits, who gets the fixed sentence
// this way. That one is never given up itself: it has no words that can be lost, and is for
// whoever wrote, wherever he is by now.
func (d *decision) givenUp(r *Row, _ string, o email.Outcome) error {
	switch {
	case r.Kind == email.KindSentence || o.Reason != ReasonLeft && o.Reason != ReasonUnread:
		return errors.New("book: only what an agent wrote is given up, and only for want of its receiver or its words")
	case !d.l.due(*r):
		return email.ErrLost // Somebody has claimed it since.
	case r.Copies > 0:
		r.Reason = o.Reason
		return d.over(r, email.StateUnsure)
	}
	return d.stopped(r, o.Reason)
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
		r.Told, r.Due = false, d.l.Now.Add(rewriteWait)
		return d.step(r, email.StateRewrite)
	case o.Word != "":
		return errors.New("book: this is no word about an email that goes out")
	}
	if o.Silent {
		if r.Silent++; r.Silent >= maxSilent {
			return d.stopped(r, ReasonSilent)
		}
	}
	if !o.Due.IsZero() { // Its server had to stop, which is no failure.
		r.Due = d.l.forward(r.Due, o.Due)
		return d.step(r, email.StateChecking)
	}
	// AN EMAIL COUNTS ONCE, HOWEVER OFTEN IT IS CHECKED, so one that breaks a model off each time
	// would have it asked for ever. It waits for half as long as it is asked in vain by then, which
	// comes to some thirty checks in a day, and then it goes no further.
	if r.Asked.IsZero() || d.l.ahead(r.Asked) {
		r.Asked = d.l.Now
	}
	vain := d.l.Now.Sub(r.Asked)
	if vain >= longestWait {
		return d.stopped(r, ReasonSilent)
	}
	if next := d.l.Now.Add(min(vain/2, vainRest)); next.After(r.Due) {
		r.Due = next
	}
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

func (d *decision) endTry(r *Row, by string, o email.Outcome) (err error) {
	arrived := o.State == email.StateDelivered && r.Tries > 0
	if arrived {
		r.Encryption = o.Encryption
	} else {
		if by == "" || r.By != by {
			return email.ErrLost
		}
		if r.Leaving && !o.Unsure {
			r.Copies-- // they answered, so this one did not arrive
		}
		if arrived, err = d.theyHave(*r); err != nil { // but an earlier copy may have
			return err
		}
	}
	if arrived {
		r.Reason, r.By, r.Leaving, r.Due = "", "", false, time.Time{}
		return d.step(r, email.StateDelivered)
	}
	r.By, r.Leaving, r.Reason = "", false, textcut.Within(o.Reason, maxReason)
	switch {
	case o.State == email.StateUndelivered:
		if o.Dead {
			r.Reason = ReasonGone
			d.block = append(d.block, Block{Address: r.Keys.Address, Why: ReasonGone})
		}
		return d.over(r, r.orUnsure(email.StateUndelivered))
	case o.State != "" && o.State != email.StateWaiting:
		return errors.New("book: a try to deliver ends delivered or undelivered, or is made again")
	case r.spent():
		return d.over(r, r.end())
	}
	r.Due = d.l.forward(earlier(r.Due, d.l.Now.Add(wait(r.Tries))), o.Due)
	return d.step(r, email.StateWaiting)
}

func (d *decision) endTold(r *Row, by string, o email.Outcome) error {
	switch {
	case by != "": // whose try or check was over before he said so, and who told its agent nothing
		return email.ErrLost
	case o.State == r.State && o.Again:
		r.Told, r.Due = false, d.l.Now.Add(SentAgainAfter)
		return d.step(r, r.State)
	case o.State != r.State || !d.l.due(*r): // Another server has told it.
		return email.ErrLost
	}
	if r.State != email.StateRewrite {
		r.Due = time.Time{}
		return d.step(r, r.State)
	}
	if !r.Told {
		// An email that somebody waits for ends with the sentence before that.
		r.Told, r.Due = true, d.l.Now.Add(longestWait)
		return d.step(r, email.StateRewrite)
	}
	r.Reason, r.Due = ReasonNotRewritten, time.Time{}
	return d.step(r, email.StateStopped)
}
