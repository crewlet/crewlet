package booktest

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
)

// working are the states in which an email is not done, with how long its next step may be
// away. In every other state it is due at once or never.
var working = map[email.State]time.Duration{email.StateAccepted: 0, email.StateHanded: 12 * time.Hour,
	email.StateChecking: time.Hour, email.StateRewrite: 24 * time.Hour, email.StateWaiting: 24 * time.Hour}

// serversSay are the reasons that other mail servers give in a history.
var serversSay = []string{"limit", "busy", "no"}

// watch holds the book to what is true after every step, and notes what the step did.
func (h *history) watch() {
	all, changed := h.list(email.Filter{}), false
	now := make(map[uuid.UUID]email.Message, len(all))
	threads := map[uuid.UUID]email.Party{}
	var sentence email.Message // that this step wrote
	for _, m := range all {
		m.Late = false // which the clock alone changes
		now[m.ID] = m
		if old, was := h.before[m.ID]; !was || moving(old) != moving(m) {
			h.walk(old.State, m.State, m)
			changed = true
			if !was && m.Kind == email.KindSentence {
				sentence = m
				h.goesOut(m)
			}
			if m.State == email.StateHanded && old.State != m.State && m.Party.Who == email.WhoOutsider {
				h.had[m.ID] = h.time()
			}
			most := working[m.State]
			switch m.State {
			case email.StateStopped, email.StateUndelivered, email.StateUnsure, email.StateDropped:
				most = book.SentAgainAfter // where the last wake was let go
			case email.StateAccepted:
				if m.Party.Who.Program() {
					most = max(book.TakenWithin, book.SentAgainAfter) // for that, or for the run that signed up
				}
			}
			//fixedwait:stated the clock of the book, which the history sets
			if m.Due.After(h.time().Add(most)) && h.verb != book.VerbDelete { // of an agent that has gone
				h.breaks("a %s that is %s now is only due at %s", kindOf(m), m.State, m.Due)
			}
		}
		_, isWorking := working[m.State]
		waits := m.State == email.StateAccepted || m.State == email.StateHanded
		var went email.Encryption // nothing for an email that came in
		if ours := h.ours[m.ID]; ours != nil {
			went = ours.went
		}
		switch {
		case m.Encryption != went:
			h.breaks("a %s that is %s says that it left with %q, where the try whose yes the book took says %q", kindOf(m), m.State, m.Encryption, went)
		case m.Reason != "" && !email.Word(m.Reason).Valid() && !slices.Contains(serversSay, m.Reason) &&
			!slices.Contains(book.Reasons(m.Out), m.Reason):
			h.breaks("a %s is %s for %q, which the book doesn't list", kindOf(m), m.State, m.Reason)
		case isWorking && m.Due.IsZero():
			h.breaks("a %s that is %s is never due", kindOf(m), m.State)
		case (waits && !m.Party.Who.Program()) != !m.AnswerBy.IsZero():
			h.breaks("a %s that is %s holds a place, or has none and should: %s", kindOf(m), m.State, m.AnswerBy)
		}
		if m.Thread != uuid.Nil && !m.Party.Address.IsZero() { // or it was not taken
			p := email.Party{Who: m.Party.Who, Seat: m.Party.Seat, Address: m.Party.Address, Name: m.Agent}
			if owner, known := threads[m.Thread]; known && owner != p {
				h.breaks("two writers or two agents share a thread")
			}
			threads[m.Thread] = p
		}
	}
	for _, m := range all {
		first := now[m.Thread]
		if m.Stray && m.Thread != uuid.Nil && m.Thread != m.ID || first.Stray && !first.AnswerBy.IsZero() && !m.Out && m.ID != first.ID {
			h.breaks("a stray that nobody has answered shares its thread with another email that came in")
		}
	}
	if k := h.taken[sentence.Answers]; k != nil {
		if k.word = sentence.ID; k.letter.arrival.Stray { // one to postmaster was held, and never promised an answer
			h.breaks("whoever wrote email %d never sent it here, and gets the sentence", k.letter.n)
		}
	}
	late := map[uuid.UUID]bool{} // threads in which somebody has waited for a day, or nobody knows how long
	for _, old := range h.before {
		//fixedwait:stated the clock of the book, which the history sets
		if !old.AnswerBy.IsZero() && (!old.AnswerBy.After(h.time()) || old.AnswerBy.After(h.time().Add(25*time.Hour))) {
			late[old.Thread] = true
		}
	}
	for _, old := range slices.SortedFunc(maps.Values(h.before), byAge) {
		m, there := now[old.ID]
		if !there {
			h.walk(old.State, "", old)
			changed = true
		}
		if !old.AnswerBy.IsZero() && m.AnswerBy.IsZero() {
			h.promiseEnds(old, m, sentence)
		}
		underWay := old.State == email.StateChecking || old.State == email.StateWaiting
		switch given := m.State == email.StateDropped && m.Reason == book.ReasonSentence; {
		case given && old.State == email.StateWaiting:
			h.breaks("a %s that may leave is given up for the sentence", kindOf(old))
		case given && underWay && !late[old.Thread]:
			h.breaks("a %s that was under way is given up, and nobody had waited too long", kindOf(old))
		}
	}
	h.before = now
	if !changed || h.wasSetBack {
		return // into a day that was over, or before one in which it has counted already
	}
	h.everyLimitHolds(all)
}

// everyLimitHolds is what is true of the numbers after each step: no budget is passed, a quarter of
// each is left by outsiders and half by new writers, no email that comes in counts twice, what went out and
// what the files take is what was counted, and nobody has more emails taken in a day than he may write.
func (h *history) everyLimitHolds(all []email.Message) {
	used, err := h.book.Used(h.Context())
	h.mine(err, "used")
	limits, files := map[string]int{}, map[string]int{}
	for _, u := range used {
		limits[u.Agent+" "+u.Period+" "+u.Counter] = u.Ceiling
	}
	for _, m := range all {
		files[book.CounterBytes] += int(m.Size)
		if m.Party.Who == email.WhoOutsider && m.Kind != email.KindFirst {
			files[ofOutsiders(book.CounterBytes)] += int(m.Size)
		}
	}
	for _, u := range used {
		whole := book.Whole(u.Counter)
		limit, quarters := limits[u.Agent+" "+u.Period+" "+whole], map[string]int{whole: 4, ofOutsiders(whole): 3, ofNew(whole): 2}[u.Counter]
		switch {
		case u.Counter == ofNew(book.CounterBytes): // and no email says whether its writer was new
		case whole == book.CounterBytes && u.Used != files[u.Counter]:
			h.breaks("the files that are there take %d bytes, and %d count as %s", files[u.Counter], u.Used, u.Counter)
		case whole == book.CounterBytes:
		case 4*(u.Used+u.Held) >= quarters*limit+4: // a part of one is a whole one
			h.breaks("of %d emails %s a day %d are used up and %d held as %s", limit, whole, u.Used, u.Held, u.Counter)
		case u.Agent == "" && u.Counter == book.CounterReceived && u.Used > len(h.judged[h.today()]):
			h.breaks("%d emails were judged today, and %d count as received", len(h.judged[h.today()]), u.Used)
		case u.Agent == "" && u.Counter == book.CounterSent && u.Used != h.went[h.today()]:
			h.breaks("%d emails went out today, and %d count", h.went[h.today()], u.Used)
		case u.Agent == "" && u.Counter == ofOutsiders(book.CounterSent) && u.Used != h.outs[h.today()]:
			h.breaks("%d emails went to outsiders today who had written, and %d count", h.outs[h.today()], u.Used)
		}
	}
	today := map[string]map[string]bool{} // of a writer, the subjects: an email to two agents is two rows
	sure := map[string]proven{}
	for _, l := range h.letters {
		sure[l.arrival.MessageID] = l.sure()
	}
	for _, m := range all {
		isTaken := slices.Contains([]email.State{email.StateAccepted, email.StateHeld, email.StateHanded, email.StateAnswered, email.StateClosed}, m.State)
		isOld := m.At.Before(h.current().Windows[0].Start) //fixedwait:stated the clock of the book, which the history sets
		if !isTaken || isOld || m.Reason == book.ReasonCopy || m.Party.Who != email.WhoOutsider {
			continue
		}
		writer := fmt.Sprint(m.Party.Address.Key(), m.Stray, sure[m.MessageID]) // a copy takes nothing from what is surer to be his
		if today[writer] == nil {
			today[writer] = map[string]bool{}
		}
		if today[writer][m.Subject] = true; len(today[writer]) > 5 {
			h.breaks("more than five emails of one outsider are taken in a day")
		}
	}
}

// fewWake holds what can be handed now, with what each agent first had within the hour, to three
// emails from one domain, and to three strays from wherever.
func (h *history) fewWake(due []email.Message) {
	if h.wrong {
		return // and nobody can tell when anything was handed
	}
	of := func(m email.Message) string {
		if m.Stray {
			return m.Agent + " strays"
		}
		return m.Agent + " " + m.Party.Address.Domain()
	}
	inHand := map[string]int{}
	for id, at := range h.had {
		//fixedwait:stated the clock of the book, which the history sets
		if m, there := h.find(id); there && m.State == email.StateHanded && h.time().Sub(at) < time.Hour {
			inHand[of(m)]++
		}
	}
	for _, m := range due {
		if m.State != email.StateAccepted || m.Party.Who != email.WhoOutsider || m.Late {
			continue
		}
		if inHand[of(m)]++; inHand[of(m)] > 3 {
			h.breaks("%s can be woken with a fourth email from one domain, or with a fourth stray", m.Agent)
		}
	}
}

func byAge(a, b email.Message) int {
	return cmp.Or(a.At.Compare(b.At), bytes.Compare(a.ID[:], b.ID[:])) //fixedwait:stated the clock of the book, which the history sets
}

// moved is what a step can change of an email.
type moved struct {
	state             email.State
	reason, messageID string
	tries, rewrites   int
	at, due, answerBy time.Time
}

func moving(m email.Message) moved {
	return moved{state: m.State, reason: m.Reason, messageID: m.MessageID, tries: m.Tries, rewrites: m.Rewrites, at: m.At, due: m.Due, answerBy: m.AnswerBy}
}

// promiseEnds notes how the promise to answer an email ended, which m is by now: with an
// email of ours that goes to whoever wrote it, or because its agent said that it needs no
// answer, or somebody erased it, or without a word where it is a stray. There is no other way.
func (h *history) promiseEnds(old, m, sentence email.Message) {
	k := h.taken[old.ID]
	switch {
	case k == nil:
		h.breaks("nobody took a %s that was promised an answer", kindOf(old))
	case h.verb == book.VerbDelete:
		if !k.gone {
			h.breaks("email %d is deleted, and whoever wrote it waits for a word", k.letter.n)
		}
	case h.verb == book.VerbClose:
		if k.closed = true; !k.woken || m.Reason != book.ReasonNoAnswer {
			h.breaks("email %d needs no answer, says an agent that never had it", k.letter.n)
		}
	case m.Reason == book.ReasonStray:
		if k.unsaid = true; !k.letter.arrival.Stray {
			h.breaks("whoever wrote email %d sent it here, and hears nothing", k.letter.n)
		}
	case sentence.ID != uuid.Nil:
		if k.word, k.sentence = sentence.ID, true; k.answered {
			h.breaks("a run that had email %d has answered, and whoever wrote it gets the sentence as well", k.letter.n)
		}
	case h.verb == book.VerbClaim:
		if k.word = h.at; !slices.Contains(h.sentRow(h.at).handed, old.ID) {
			h.breaks("email %d is answered by words that were written before its agent had it", k.letter.n)
		}
	case k.left && k.letter.arrival.Stray: // its line is gone as well, and there is nothing to read that from
		k.unsaid = true
	default:
		h.breaks("the promise to answer email %d ends, and nobody says why", k.letter.n)
	}
}

// arrows is the table of the book.
var arrows = sync.OnceValue(func() map[book.Arrow]bool {
	table := map[book.Arrow]bool{}
	for _, a := range book.Arrows() {
		a.Why = ""
		table[a] = true
	}
	return table
})

// walk holds one step of an email to the table.
func (h *history) walk(from, to email.State, m email.Message) {
	if !arrows()[book.Arrow{From: from, To: to, By: h.verb}] {
		h.breaks("a %s went from %q to %q by %q, and no arrow leads there", kindOf(m), from, to, h.verb)
	}
}

// rest is the end of every history: both servers are dead and one starts again, email is
// on, the clock is right, and no agent ever answers. NOBODY IS LEFT WITHOUT A WORD then,
// also where an agent stays paused. And nothing stays where it is.
func (h *history) rest() {
	h.hands = [2][]*job{}
	h.on = true
	h.isRight()
	h.tell("and now everything works, and no agent answers")
	// Within a day whoever waits has heard, or the hours later that a wrong clock may have
	// dated a wake which was sent, and what clocks may differ by.
	day, isOver := h.time().Add(26*time.Hour), false
	if h.wrong {
		day = day.Add(12 * time.Hour)
	}
	for range 3000 {
		if h.worksAll() {
			continue
		}
		for _, name := range []string{"maya", "ben"} {
			//fixedwait:stated the clock of the book, which the history sets
			if since, gone := h.removed[name]; gone && h.time().Sub(since) >= 24*time.Hour {
				h.forget(name)
				h.watch()
			}
		}
		next, stuck := h.upcoming()
		switch {
		case !isOver && !h.time().Before(day): //fixedwait:stated the clock of the book, which the history sets
			for _, m := range h.list(email.Filter{}) {
				if !m.AnswerBy.IsZero() {
					h.breaks("whoever wrote a %s waits for a word for longer than a day", kindOf(m))
				}
			}
			isOver, h.paused = true, map[string]bool{}
			h.tell("nobody is paused any more")
		case !isOver:
			h.passTo(day, next)
		case stuck: // too many new writers for an agent, or outsiders of one domain, for an hour
			h.passTo(h.time().Add(time.Hour), next)
		case !next.IsZero():
			h.passTo(next, next)
		default:
			h.atRest()
			return
		}
	}
	h.breaks("after three thousand looks something is still due")
}

// worksAll has one server do whatever is due, all of which goes well.
func (h *history) worksAll() (any bool) {
	for lane := range lanes {
		r := h.ripe(lane, 0)
		r.Most = 20
		due := h.due(r)
		h.fewWake(due)
		for _, m := range due {
			any = true
			for j := h.work(0, m); j != nil; {
				h.call("", uuid.Nil)
				j = j.run(0)
				h.watch()
			}
		}
	}
	return any
}

// upcoming is when the next thing is due, and whether something is due that can't go now.
func (h *history) upcoming() (next time.Time, stuck bool) {
	for _, m := range h.list(email.Filter{}) {
		switch {
		case m.Due.IsZero():
		case !m.Due.After(h.time()): //fixedwait:stated the clock of the book, which the history sets
			stuck = true
		case next.IsZero() || m.Due.Before(next): //fixedwait:stated the clock of the book, which the history sets
			next = m.Due
		}
	}
	return next, stuck
}

// passTo moves the clock to the earlier of two times, of which the second may be none.
func (h *history) passTo(t, or time.Time) {
	if !or.IsZero() && or.Before(t) { //fixedwait:stated the clock of the book, which the history sets
		t = or
	}
	h.pass(max(time.Second, t.Sub(h.time()))) //fixedwait:stated the clock of the book, which the history sets
}

// atRest is what holds once nothing is due any more.
func (h *history) atRest() {
	for _, m := range h.list(email.Filter{}) {
		if _, isWorking := working[m.State]; isWorking || !m.Due.IsZero() {
			h.breaks("a %s stays %s for ever", kindOf(m), m.State)
		}
	}
	for id, k := range h.taken {
		_, removed := h.removed[k.agent]
		switch ours := h.ours[k.word]; {
		case k.gone, k.closed, k.unsaid:
		case k.letter.arrival.Writer.Who.Program():
			if !k.woken && !removed && h.there(id) {
				h.breaks("email %d was taken, and its agent never got it", k.letter.n)
			}
		case k.word == uuid.Nil:
			h.breaks("email %d was taken, and whoever wrote it never hears a word", k.letter.n)
		case ours == nil || ours.copies == 0 && !ours.over:
			h.breaks("email %d was answered, and the answer never went", k.letter.n)
		}
	}
	if u := h.used("", book.CounterSent, "day"); u.Held != 0 {
		h.breaks("%d places are held for ever", u.Held)
	}
}
