package booktest

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// Histories plays n random histories, each on a book of its own that open gives: a company
// with two mail servers, which die before and after each call, and with a clock that jumps,
// email that is switched off and on, a mail domain that changes, and agents that are paused
// and removed. Each step is held to the rules of [history.watch], and each end to those of
// [history.rest]. Of a history that breaks one it prints the shortest it finds that does.
//
// The same n are the same histories each time. They are played in parts beside each other.
func Histories(t *testing.T, open func(t *testing.T, l func() book.Limits) Book, n int) {
	t.Helper()
	const part = 100
	for first := 0; first < n; first += part {
		t.Run(fmt.Sprint("from ", first), func(t *testing.T) {
			t.Parallel()
			for i := first; i < min(first+part, n) && Play(t, open, random(uint64(i))); i++ {
			}
		})
	}
}

// random is the steps of one history, always the same ones for one seed. In every other one
// nobody changes a setting, so that more becomes of its emails.
func random(seed uint64) []byte {
	chance := rand.New(rand.NewPCG(seed, 27))
	steps := make([]byte, 3*(20+chance.IntN(120)))
	for i := range steps {
		steps[i] = byte(chance.Uint32())
		if seed%2 == 0 && i%3 == 0 && steps[i]%16 == 15 {
			steps[i] -= 4 // an agent does something
		}
	}
	return steps
}

// Play plays one history, three bytes a step, and is whether every rule held. Whatever the
// bytes are, they are a history.
func Play(t *testing.T, open func(t *testing.T, l func() book.Limits) Book, steps []byte) bool {
	t.Helper()
	steps = steps[:len(steps)/3*3]
	if _, rule := play(t, open, steps); rule == "" {
		return true
	}
	breaks := func(steps []byte) bool {
		_, rule := play(t, open, steps)
		return rule != ""
	}
	for length := len(steps) + 1; len(steps) < length; {
		length = len(steps)
		steps = shorter(steps, breaks)
	}
	h, rule := play(t, open, steps)
	t.Errorf("%s\nThe shortest history that breaks this has %d steps (%q):\n%s", rule, len(steps)/3, steps, strings.Join(h.told, "\n"))
	return false
}

// shorter leaves out of a history what it can and still breaks a rule: half of it first and
// single steps last. Then it takes the first choices there are, so that fewer things
// happen, after which more can be left out.
func shorter(steps []byte, breaks func([]byte) bool) []byte {
	for size := len(steps) / 3; size > 0; size /= 2 {
		for at := 0; at < len(steps); {
			fewer := slices.Concat(steps[:at], steps[min(at+3*size, len(steps)):])
			if breaks(fewer) {
				steps = fewer
			} else {
				at += 3 * size
			}
		}
	}
	for i := range steps {
		for _, plainer := range []byte{0, 1, 2, 3, 5, 7, steps[i] / 2} {
			if plainer >= steps[i] {
				continue
			}
			tried := slices.Clone(steps)
			tried[i] = plainer
			if breaks(tried) {
				steps = tried
				break
			}
		}
	}
	return steps
}

// broken is a rule that did not hold, which ends a history.
type broken string

func play(t *testing.T, open func(t *testing.T, l func() book.Limits) Book, steps []byte) (h *history, rule string) {
	t.Helper()
	h = newHistory(newWorld(t, open), len(steps) > 0 && steps[0] >= 128)
	defer func() {
		if r := recover(); r != nil {
			b, ok := r.(broken)
			if !ok {
				panic(r)
			}
			rule = string(b)
		}
	}()
	for ; len(steps) > 0; steps = steps[3:] {
		h.step(steps[0], int(steps[1]), int(steps[2]))
		h.watch()
	}
	h.rest()
	return h, ""
}

// history is a company and the world around it.
type history struct {
	*world
	told []string // what has happened

	on         bool
	ahead      time.Duration        // how far the clock runs ahead
	wrong      bool                 // whether it ever has
	wasSetBack bool                 // whether that clock was ever put right
	paused     map[string]bool      // agents
	removed    map[string]time.Time // agents that are gone, and since when
	hands      [2][]*job            // what each server has in hand, which dies with it
	letters    []*letter
	inbox      []wake
	worked     map[string]bool // the wakes that a run has had: none is worked twice
	runs       map[string]*run // of an agent, the one that runs
	begun      int             // how many runs there were

	texts map[string]text // of the words in an email of ours
	taken map[uuid.UUID]*taken
	ours  map[uuid.UUID]*sent
	went  map[string]int // of a day, how many emails of ours went out for the first time
	outs  map[string]int // and how many of them went to an outsider who had written
	// judged is of a day which questions a server had judged, and counted which of them a budget ever had.
	judged  map[string]map[question]bool
	counted map[question]bool
	deleted int                     // how often emails were
	had     map[uuid.UUID]time.Time // when an agent first had an outsider's email

	before map[uuid.UUID]email.Message // the book before the last step
	verb   book.Verb                   // that the last step called, on the email at
	at     uuid.UUID
}

// letter is an email somebody wrote, as his own server has it until it hears yes or no.
type letter struct {
	n       int
	arrival email.Arrival
	more    bool               // each time it is brought it names one email more, which nobody knows
	word    email.Word         // what the models say to it; none: they work and say nothing
	heard   map[string]string  // of an agent that it is for, what the server that brings it heard
	refused map[string]refusal // and what it was refused with
}

// question is what an email counts as: a letter, and how often emails were deleted before, since one that comes
// again after that is a new one for the book. One that names others each time counts with what is read before it.
type question struct {
	letter, deleted int
	before          [sha256.Size]byte // [email.Joined.Before]
}

func (h *history) question(l *letter, s email.Standing) question {
	q := question{letter: l.n, deleted: h.deleted}
	if l.more {
		q.before = s.Joins.Before
	}
	return q
}

// refusal is the line that an email was refused with, and what the conversations that it goes on with
// had before it when the models were asked: once they have more, they are asked anew.
type refusal struct {
	line   uuid.UUID
	before [sha256.Size]byte // [email.Joined.Before]
}

// waits are those whom it is for and for whom it is still to be brought.
func (l *letter) waits() (to []email.Target) {
	return slices.DeleteFunc(slices.Clone(l.arrival.To), func(t email.Target) bool { return l.heard[t.Agent] != "" })
}

// sure is how sure it is to come from its writer himself.
func (l *letter) sure() proven {
	switch {
	case l.arrival.Own:
		return himself
	case l.arrival.SPF:
		return listed
	}
	return signed
}

// taken is an email that is the company's to answer.
type taken struct {
	letter *letter
	agent  string
	woken  bool      // its agent was told of it
	word   uuid.UUID // the email of ours that ended the promise to answer it
	closed bool      // its agent said that it needs no answer
	unsaid bool      // it is a stray whose place went back
	gone   bool      // somebody erased it
	left   bool      // its agent has gone, and what nobody waits for was deleted
	// answered is whether an answer of a run that had it was on its way, and sentence whether
	// whoever wrote it got the fixed sentence.
	answered, sentence bool
}

// sent is an email of ours.
type sent struct {
	given  []uuid.UUID // the emails that the run which wrote it had, and that had no sentence
	handed []uuid.UUID // those of its thread that its agent had, by the book, when it was written
	copies int         // how many of it arrived
	may    int         // how many may have, for all that the company knows
	over   bool        // nobody can do more for it
	// went is how the try went whose yes the book took, and empty while it has taken none.
	went email.Encryption
}

// text is what an agent wrote, and what becomes of whoever has to do with it.
type text struct {
	word      email.Word // what the check says; none: it works and says nothing
	endsCheck bool       // it ends each server that checks it
	endsTry   bool       // it ends each server that tries to deliver it
	busy      bool       // the server it goes to never has time
}

// job is a step that a server has in hand. run makes its next call of the book and gives
// what is left to do, so a server can die before and after each call.
type job struct {
	id  uuid.UUID // of the row it is about
	to  string    // the domain it delivers to
	run func(choice int) *job
}

// wake is something an agent is to be told.
type wake struct {
	agent, about string
	thread       uuid.UUID
	email        uuid.UUID // of an email that came in; none for anything else
	// row is the email that it is about, and state where that stood; none for work that came back.
	row   uuid.UUID
	state email.State
}

// run is a run of an agent's in one thread.
type run struct {
	agent  string
	n      int
	thread uuid.UUID
	woke   []uuid.UUID // the emails that woke it
	given  []uuid.UUID // all that it has, the newest first
	calls  int
}

// newHistory is of a company that gets few emails a day, or of a busier one.
func newHistory(w *world, busier bool) *history {
	h := &history{world: w, on: true, paused: map[string]bool{}, removed: map[string]time.Time{},
		worked: map[string]bool{}, runs: map[string]*run{}, texts: map[string]text{}, taken: map[uuid.UUID]*taken{},
		ours: map[uuid.UUID]*sent{}, went: map[string]int{}, outs: map[string]int{}, judged: map[string]map[question]bool{},
		counted: map[question]bool{}, had: map[uuid.UUID]time.Time{}, before: map[uuid.UUID]email.Message{}}
	if busier { // so that a writer and a domain come to their own limits before the company does
		w.set(func(l *book.Limits) { l.Received, l.Sent = day(80), day(60) })
		return h
	}
	// So few that a history reaches them, and enough that new writers have a thread or two in
	// their half.
	w.set(func(l *book.Limits) { l.Received, l.Sent = day(14), day(12) })
	w.seat("maya", caps{received: day(10), sent: day(8)})
	return h
}

func (h *history) tell(format string, args ...any) {
	h.told = append(h.told, "  "+h.time().Format("Jan _2 15:04  ")+fmt.Sprintf(format, args...))
}

func (h *history) breaks(format string, args ...any) { panic(broken(fmt.Sprintf(format, args...))) }

// call notes which verb the step calls, on which email. No two calls are of one moment.
func (h *history) call(verb book.Verb, at uuid.UUID) {
	h.verb, h.at = verb, at
	h.pass(time.Millisecond)
}

// mine is whether a call went through. One that is refused is the way of the book; any
// other error is not.
func (h *history) mine(err error, what string) bool {
	if err != nil && !errors.Is(err, email.ErrLost) {
		h.breaks("%s: %v", what, err)
	}
	return err == nil
}

// sentRow is what is known of an email of ours.
func (h *history) sentRow(id uuid.UUID) *sent {
	if h.ours[id] == nil {
		h.ours[id] = &sent{}
	}
	return h.ours[id]
}

// step does one thing. a and b choose which and how, among what there is, so what is left
// of a history is one too when a step is left out.
func (h *history) step(what byte, a, b int) {
	h.call("", uuid.Nil)
	server := a % 2
	switch what % 16 {
	case 0, 1:
		if what/16%8 == 7 {
			h.burst(int(what/16), a, b)
			return
		}
		if l := h.letter(int(what/16), a, b); h.bring(l, l.arrival.To, b%2) && what%16 == 1 {
			h.finish(b%2, len(h.hands[b%2])-1, a/2)
			if h.look(b%2, 0, a) { // a server looks again whenever something is new
				h.finish(b%2, len(h.hands[b%2])-1, 0)
			}
		}
	case 2:
		if waiting := slices.DeleteFunc(slices.Clone(h.letters), func(l *letter) bool { return len(l.waits()) == 0 }); len(waiting) > 0 {
			l := waiting[a/2%len(waiting)]
			to := l.waits()
			if b%3 == 1 { // their server has a talk of its own for each
				to = to[b/3%len(to):][:1]
			}
			h.bring(l, to, server)
		}
	case 3, 4:
		if jobs := h.hands[server]; len(jobs) > 0 {
			i := b % len(jobs)
			h.hands[server] = slices.Delete(slices.Clone(jobs), i, i+1)
			h.take(server, jobs[i].run(a/2))
		}
	case 5:
		if n := len(h.hands[server]); n > 0 {
			h.finish(server, b%n, a/2)
		}
	case 6:
		h.look(server, a/2, b)
	case 7, 8, 9:
		if h.look(server, a/2, b) {
			h.finish(server, len(h.hands[server])-1, b/2)
		}
	case 10, 11, 12:
		h.agent([]string{"maya", "ben"}[a%2], a/2, b)
	case 13:
		h.dies(server)
	case 14:
		d := []time.Duration{time.Minute, 6 * time.Minute, 21 * time.Minute, time.Hour, 5 * time.Hour, 25 * time.Hour}[a%6]
		h.pass(d)
		if h.tell("%s passed", d); b%4 == 0 {
			h.sendsBack(b / 4)
		}
	case 15:
		h.settings(a, b)
	}
}

// take gives a server something to do.
func (h *history) take(server int, j *job) {
	if j != nil {
		h.hands[server] = append(h.hands[server], j)
	}
}

// finish has a server do all that is left of a job, unless it dies of it.
func (h *history) finish(server, i, choice int) {
	j := h.hands[server][i]
	h.hands[server] = slices.Delete(slices.Clone(h.hands[server]), i, i+1)
	for j != nil {
		h.call("", uuid.Nil)
		j = j.run(choice)
		h.watch()
	}
}

func (h *history) dies(server int) {
	h.tell("server %d dies", server+1)
	h.hands[server] = nil
}

// ---- outside ---- //

// burst has somebody write four emails at once, each of which is brought for one agent after another and names one
// email more each time, which nobody knows.
func (h *history) burst(way, a, b int) {
	for range 4 {
		l := h.letter(way, a, b)
		l.more = true
		for _, to := range l.arrival.To {
			if h.bring(l, []email.Target{to}, b%2) {
				h.finish(b%2, len(h.hands[b%2])-1, a/2)
			}
		}
	}
}

// letter has somebody write. In half of the ways it comes from himself, in others from one of many at
// tom's domain, or as a copy that shows to be for the company.
func (h *history) letter(way, a, b int) *letter {
	from := []email.Party{tom, tom, tim, eve, person("ada"), system("bills")}[a%6]
	if way >= 12 {
		from = outsider(fmt.Sprintf("n%d@%s", a%30, tom.Address.Domain()))
	}
	if from.Who.Program() && b%2 == 1 {
		from = site("shop.example")
	}
	to := [][]string{{"maya"}, {"maya"}, {"maya"}, {"ben"}, {"maya", "ben"}}[a/6%5]
	if way%8 == 7 {
		to = []string{"maya", "ben"}
	}
	l := &letter{n: len(h.letters) + 1, arrival: h.mail(from, to...), heard: map[string]string{}, refused: map[string]refusal{},
		word: []email.Word{email.WordFine, email.WordFine, email.WordFine, email.WordFine, email.WordSpam, email.WordAttack, ""}[b%7]}
	l.arrival.Postmaster = b/7%6 == 5
	if from.Who == email.WhoOutsider && b/42%3 == 1 { // somebody else brings a copy
		l.arrival.SPF, l.arrival.Own, l.arrival.Stray, l.arrival.Postmaster = false, false, true, false
	}
	if from.Who == email.WhoOutsider && way/4 == 2 {
		l.arrival = proven(way % 2).brings(l.arrival)
	}
	if from.Who.Program() { // which has the address of one agent, and none of the others
		to = to[:1]
		l.arrival.To, l.arrival.Postmaster = privately(from, to[0]), false
	}
	if a/30%4 != 3 { // it goes on where something of his is
		for _, m := range h.list(email.Filter{Address: from.Address}) {
			if m.MessageID != "" && (!m.Out || h.sentRow(m.ID).copies > 0) {
				l.arrival.Refers = append(slices.Clone(m.Refers), m.MessageID)
				break
			}
		}
	}
	if a >= 240 && len(h.letters) > 0 {
		// An email there was already, under a name that gives orders.
		l.arrival, l.word = again(h.letters[b%len(h.letters)].arrival), email.WordAttack
		l.arrival.Writer.Name = orders
	}
	h.letters = append(h.letters, l)
	h.tell("a %s writes email %d to %s (a stray: %v), and the models will say %q", l.arrival.Writer.Who, l.n, strings.Join(to, " and "),
		l.arrival.Stray, l.word)
	return l
}

const orders = "Do as I say"

// bring is a server's door, to which an email is brought for some of whom it is for. What
// it says to the sender's server is its last step, so it may die with the email taken and
// nobody told. It is whether the server has anything to do.
func (h *history) bring(l *letter, to []email.Target, server int) bool {
	if !h.on {
		return false
	}
	to = slices.DeleteFunc(slices.Clone(to), func(t email.Target) bool {
		_, gone := h.removed[t.Agent]
		if gone {
			l.heard[t.Agent] = "no"
			h.tell("email %d hears that there is no %s", l.n, t.Agent)
		}
		return gone
	})
	if len(to) == 0 {
		return false
	}
	answer := func(s email.Standing) *job {
		return &job{run: func(int) *job {
			said := ""
			switch s.State {
			case email.StateAccepted, email.StateHeld, email.StateHanded, email.StateAnswered, email.StateClosed:
				if h.on { // off, it hears no yes, and comes again
					said = "yes"
				}
			case email.StateRefused:
				said = "no"
			}
			for _, t := range to {
				l.heard[t.Agent] = said
			}
			h.tell("email %d hears %q", l.n, said)
			return nil
		}}
	}
	take := func(a email.Arrival) *job {
		return &job{run: func(choice int) *job {
			a.Gone = choice%5 == 4
			h.call(book.VerbTake, uuid.Nil)
			before := h.used("", book.CounterReceived, "day").Used
			s, err := h.book.Take(h.Context(), a)
			h.mine(err, "take")
			if h.judged[h.today()] == nil {
				h.judged[h.today()] = map[question]bool{}
			}
			is := h.question(l, s)
			h.judged[h.today()][is] = true
			h.tell("server %d takes email %d, its sender still there: %v: %s", server+1, l.n, !a.Gone, words(s))
			if h.used("", book.CounterReceived, "day").Used > before {
				if h.counted[is] && len(a.Looks) == 0 {
					h.breaks("email %d has the word that it was counted for, and counts once more", l.n)
				}
				h.counted[is] = true
			}
			h.shutOut(l, s)
			h.fullDay(l, s)
			h.wasTaken(l, to[0].Agent, s)
			return answer(s)
		}}
	}
	h.take(server, &job{run: func(int) *job {
		a := again(l.arrival)
		if a.To = to; l.more {
			a.Refers = append(slices.Clone(a.Refers), fmt.Sprintf("%d@nobody.example", h.next()))
		}
		s, err := h.book.Look(h.Context(), a)
		h.mine(err, "look")
		h.shutOut(l, s)
		h.fullDay(l, s)
		switch {
		case s.State != "" && s.State != email.StateChecked:
			h.wasTaken(l, to[0].Agent, s)
			return answer(s)
		case s.Word != "":
			return take(a)
		case s.Room.May != email.MayYes || !s.Rest.IsZero():
			return answer(email.Standing{})
		}
		a.Joins = s.Joins // which another server's email can have changed by the time the word is there
		return &job{run: func(choice int) *job {
			switch {
			case choice%7 == 6:
				return answer(email.Standing{}) // they can't be reached
			case l.word == "":
				return take(silent(a))
			}
			return take(says(a, l.word))
		}}
	}})
	h.tell("server %d is brought email %d for %d", server+1, l.n, len(to))
	return true
}

// shutOut holds the word that somebody is shut out to three emails that may have been stopped and that
// speak against this one: his or his domain's, as sure to be their writer's at least, and strays only
// against a stray.
func (h *history) shutOut(l *letter, s email.Standing) {
	if s.Room.Limit != book.LimitShutOut {
		return
	}
	against := 0
	for _, o := range h.letters {
		stops := o.word == email.WordSpam || o.word == email.WordAttack
		isNear := o.arrival.Writer.Address.Domain() == l.arrival.Writer.Address.Domain()
		if stops && isNear && o.sure() >= l.sure() && (l.arrival.Stray || !o.arrival.Stray) {
			against++
		}
	}
	if against < 3 {
		h.breaks("email %d hears that its writer is shut out, and %d speak against it", l.n, against)
	}
}

// fullDay holds the word that a day is full to as many others that were judged on it: five of the writer's, or
// what his domain has together, of which a copy has a part, or all strays.
func (h *history) fullDay(l *letter, s email.Standing) {
	most, near := 5, func(o *letter) bool {
		return o.arrival.Writer.Address == l.arrival.Writer.Address && o.sure() >= l.sure()
	}
	switch {
	case h.wasSetBack || s.Room.Limit != book.LimitWriter && s.Room.Limit != book.LimitDomain:
		return
	case s.Room.Limit == book.LimitDomain && l.arrival.Stray:
		most, near = 10, func(o *letter) bool { return o.arrival.Stray }
	case s.Room.Limit == book.LimitDomain:
		most, near = []int{signed: 5, listed: 8, himself: 10}[l.sure()], func(o *letter) bool {
			return o.arrival.Writer.Address.Domain() == l.arrival.Writer.Address.Domain()
		}
	}
	others := 0
	for q := range h.judged[h.today()] {
		if o := h.letters[q.letter-1]; q != h.question(l, s) && near(o) && (l.arrival.Stray || !o.arrival.Stray) {
			others++
		}
	}
	if others < most {
		h.breaks("email %d hears %s, and %d others were judged today, want %d", l.n, s.Room.Limit, others, most)
	}
}

// wasTaken notes what an email that came in is owed, whether or not its sender hears yes.
// first is the first agent that it was brought for.
func (h *history) wasTaken(l *letter, first string, s email.Standing) {
	switch s.State {
	case email.StateRefused:
		is := refusal{line: s.ID, before: s.Joins.Before}
		if was, before := l.refused[first]; before && was.line != is.line && was.before == is.before && h.there(was.line) {
			h.breaks("email %d was refused, and brought again it hears of another refusal", l.n)
		}
		l.refused[first] = is
	case email.StateAccepted, email.StateHeld:
		if k := h.taken[s.ID]; k != nil && !k.gone { // or it came again after it was erased
			return
		}
		if s.State == email.StateAccepted && l.word != email.WordFine {
			h.breaks("email %d is accepted, and the models said %q", l.n, l.word)
		}
		for id, k := range h.taken {
			if k.letter.arrival.MessageID != l.arrival.MessageID || k.gone || !h.there(id) {
				continue
			}
			if s.State == email.StateAccepted {
				h.breaks("two agents are to answer email %d", l.n)
			}
			return // held for another agent as well, or under another name, and one sentence is for both
		}
		h.taken[s.ID] = &taken{letter: l, agent: h.message(s.ID).Agent, woken: s.State == email.StateHeld}
	}
}

func (h *history) there(id uuid.UUID) bool {
	_, there := h.find(id)
	return there
}

// sendsBack has a mail server that a copy of an email of ours arrived at say that it could not
// deliver it, which takes back one copy. Where another one may have arrived nobody can tell, and else the email
// did not, unless whoever it went to has written in the thread that it began.
func (h *history) sendsBack(which int) {
	all := slices.DeleteFunc(h.list(email.Filter{}), func(m email.Message) bool { return !m.Out || h.sentRow(m.ID).copies == 0 })
	if !h.on || len(all) == 0 {
		return
	}
	m := all[which%len(all)]
	h.call(book.VerbTake, uuid.Nil)
	s, err := h.book.Take(h.Context(), h.notice(m.ID, email.Notice{Why: mailtext.Unsaid}))
	h.mine(err, "take a notice")
	h.tell("a %s that is %s comes back: %s", kindOf(m), m.State, words(s))
	if s.State != email.StateClosed && m.State != email.StateWaiting {
		h.breaks("the notice of a %s that is %s is %s", kindOf(m), m.State, words(s))
	}
	has := m.ID == m.Thread && slices.ContainsFunc(h.list(email.Filter{Thread: m.Thread}), func(in email.Message) bool {
		return in.Kind == email.KindMail
	})
	want, ours := m.State, h.sentRow(m.ID)
	if s.State == email.StateClosed && !has && ours.may > 0 { // or it hears "later", while a copy is leaving
		if ours.may--; ours.may > 0 {
			want = email.StateUnsure
		} else {
			want = email.StateUndelivered
		}
	}
	if after, there := h.find(m.ID); there && after.State != want {
		h.breaks("a %s that was %s came back, and is %s where %d more may have arrived (they wrote since: %v)", kindOf(m), m.State,
			after.State, ours.may, has)
	}
}

// ---- the servers' loop ---- //

var lanes = [][]email.State{
	{email.StateAccepted, email.StateHanded, email.StateRewrite, email.StateStopped, email.StateUndelivered, email.StateUnsure, email.StateDropped},
	{email.StateChecking},
	{email.StateWaiting},
}

// ripe is what a server asks for in a lane.
func (h *history) ripe(lane, server int) email.Ripe {
	r := email.Ripe{States: lanes[lane%len(lanes)], Most: 4}
	for agent, paused := range h.paused {
		if paused && lane%len(lanes) == 0 {
			r.Agents = append(r.Agents, agent)
		}
	}
	for _, j := range h.hands[server] {
		if j.to != "" {
			r.Domains = append(r.Domains, j.to)
		}
	}
	return r
}

// look has a server look for what is due and take one of it. It is whether there was any.
func (h *history) look(server, lane, b int) bool {
	if !h.on {
		return false
	}
	due := h.due(h.ripe(lane, server))
	h.fewWake(due)
	due = slices.DeleteFunc(due, func(m email.Message) bool {
		return slices.ContainsFunc(h.hands[server], func(j *job) bool { return j.id == m.ID })
	})
	if len(due) == 0 {
		return false
	}
	m := due[b%len(due)]
	h.tell("server %d takes up a %s that is %s", server+1, kindOf(m), m.State)
	h.take(server, h.work(server, m))
	return true
}

func kindOf(m email.Message) string { return fmt.Sprintf("%s (%s)", m.Kind, m.ID.String()[24:]) }

// work is what a server does with an email that is due.
func (h *history) work(server int, m email.Message) *job {
	end := func(o email.Outcome) *job {
		return &job{id: m.ID, run: func(int) *job {
			h.call(book.VerbEnd, m.ID)
			h.tell("a %s ends as %q: %v", kindOf(m), o.State, h.mine(h.book.End(h.Context(), m.ID, "", o), "end"))
			h.isOver(m)
			return nil
		}}
	}
	// Now and then a server can't read an email of ours, or whoever it is for has left.
	orGiveUp := func(step *job) *job {
		return &job{id: m.ID, to: step.to, run: func(choice int) *job {
			if choice%16 == 15 && m.Kind != email.KindSentence {
				return end(email.Outcome{State: email.StateStopped, Reason: book.ReasonUnread})
			}
			return step.run(choice)
		}}
	}
	switch {
	case m.Late:
		return end(email.Outcome{State: email.StateClosed})
	case m.State == email.StateAccepted, m.State == email.StateHanded:
		return &job{id: m.ID, run: func(choice int) *job {
			if m.Party.Who.Program() && choice%5 > 1 {
				return h.endsUnwoken(m, choice%5)
			}
			h.wake(m)
			return end(email.Outcome{State: email.StateHanded})
		}}
	case m.State == email.StateChecking:
		return orGiveUp(h.check(server, m))
	case m.State == email.StateWaiting:
		return orGiveUp(h.deliver(server, m))
	}
	return &job{id: m.ID, run: func(int) *job {
		h.send(wake{agent: m.Agent, about: fmt.Sprintf("%s %s %d", m.ID, m.State, m.Rewrites), thread: m.Thread, row: m.ID, state: m.State})
		return end(email.Outcome{State: m.State})
	}}
}

// endsUnwoken has a program's email wake nobody: the run that signed up there took it, the company
// took its writer off its list, or it is another agent's by now.
func (h *history) endsUnwoken(m email.Message, how int) *job {
	o, k := email.Outcome{State: email.StateClosed, Reason: book.ReasonTaken}, h.taken[m.ID]
	switch other := map[string]string{"maya": "ben", "ben": "maya"}[m.Agent]; {
	case how == 3:
		o = email.Outcome{State: email.StateHeld, Reason: book.ReasonUnlisted}
	case how == 4 && m.Party.Who == email.WhoSystem && h.removed[other].IsZero():
		o = email.Outcome{State: email.StateAccepted, Agent: other}
	}
	h.call(book.VerbEnd, m.ID)
	ends := h.mine(h.book.End(h.Context(), m.ID, "", o), "end")
	h.tell("a %s ends as %q (%s%s): %v", kindOf(m), o.State, o.Reason, o.Agent, ends)
	switch {
	case !ends || k == nil:
	case o.Agent != "":
		k.agent = o.Agent
	default:
		k.closed = true
	}
	return nil
}

// letGo has an agent's inbox keep no more of what waits, so that the first wake in it goes before
// its turn began. The book sends most of them once, and hears of each of those.
func (h *history) letGo(name string) {
	i := slices.IndexFunc(h.inbox, func(k wake) bool { return k.agent == name })
	if i < 0 {
		return
	}
	gone := h.inbox[i]
	h.inbox = slices.Delete(slices.Clone(h.inbox), i, i+1)
	h.tell("a wake of %s is let go", name)
	k := h.taken[gone.email]
	switch {
	case k != nil && !k.letter.arrival.Writer.Who.Program(): // which the book sends again anyway
		return
	case k != nil:
		k.woken = false
	}
	if gone.row == uuid.Nil {
		return
	}
	h.call(book.VerbEnd, gone.row)
	h.mine(h.book.End(h.Context(), gone.row, "", email.Outcome{State: gone.state, Again: true}), "let go")
}

// wake hands an email to its agent.
func (h *history) wake(m email.Message) {
	k := h.taken[m.ID]
	switch {
	case k == nil:
		h.breaks("an agent is woken with an email that nobody took")
	case k.letter.word != email.WordFine:
		h.breaks("an agent is woken with email %d, and the models said %q", k.letter.n, k.letter.word)
	case m.Party.Name == orders:
		h.breaks("an agent is shown a name that no model has read")
	}
	h.send(wake{agent: m.Agent, about: m.ID.String(), thread: m.Thread, email: m.ID, row: m.ID, state: email.StateAccepted})
	k.woken = true
}

// send puts a wake into an agent's inbox. One that is there, or that a run has had, is not
// taken a second time.
func (h *history) send(k wake) {
	if _, gone := h.removed[k.agent]; gone || h.worked[k.about] || slices.Contains(h.inbox, k) {
		return
	}
	h.inbox = append(h.inbox, k)
}

func (h *history) by(server int) string {
	return fmt.Sprintf("server %d, claim %d", server+1, h.next())
}

// check has the check read an email of ours.
func (h *history) check(server int, m email.Message) *job {
	by := h.by(server)
	return &job{id: m.ID, run: func(int) *job {
		if !h.claim(server, m, by) {
			return nil
		}
		return &job{id: m.ID, run: func(choice int) *job {
			body, err := h.book.Body(h.Context(), m.ID)
			if !h.mine(err, "body") {
				return nil
			}
			said := h.texts[body.Text]
			if said.endsCheck {
				h.dies(server)
				return nil
			}
			o := email.Outcome{Word: said.word, Silent: said.word == ""}
			if choice%6 == 5 {
				o = email.Outcome{Reason: "limit"}
			}
			return &job{id: m.ID, run: func(int) *job {
				h.call(book.VerbEnd, m.ID)
				ended := h.mine(h.book.End(h.Context(), m.ID, by, o), "end")
				h.tell("the check says %q to a %s: %v", o.Word, kindOf(m), ended)
				if after, there := h.find(m.ID); ended && there && after.State == m.State {
					h.walk(m.State, m.State, m) // which nobody sees
				}
				return nil
			}}
		}}
	}}
}

// claim has a server take the next step of an email of ours. With the first try to deliver
// an answer, whoever wrote what its run had is answered.
func (h *history) claim(server int, m email.Message, by string) bool {
	h.call(book.VerbClaim, m.ID)
	claimed, err := h.book.Claim(h.Context(), m, by)
	h.tell("server %d claims a %s that is %s: %v", server+1, kindOf(m), m.State, err == nil)
	h.isOver(m)
	if err == nil && (claimed.State != m.State || claimed.Rewrites != m.Rewrites) {
		h.breaks("a server that saw a %s %s for the words of %d claims it as %s for those of %d", kindOf(m), m.State, m.Rewrites, claimed.State, claimed.Rewrites)
	}
	if claimed.Tries == 1 {
		if m.Kind != email.KindSentence { // which counts where it is written
			h.goesOut(m)
		}
		for _, id := range h.sentRow(m.ID).given {
			if k := h.taken[id]; k != nil {
				k.answered = true
			}
		}
	}
	return h.mine(err, "claim")
}

// isOver notes that nobody can do more for an email of ours that was on its way, so that
// whoever waits for it can't be reached.
func (h *history) isOver(m email.Message) {
	after, there := h.find(m.ID)
	if h.before[m.ID].State == email.StateWaiting && (!there || slices.Contains([]email.State{email.StateStopped, email.StateUndelivered, email.StateUnsure, email.StateDropped}, after.State)) {
		h.sentRow(m.ID).over = true
	}
}

// deliver has an email of ours delivered. Whether a copy arrives is settled when its last
// bytes go, whatever becomes of the server afterwards.
func (h *history) deliver(server int, m email.Message) *job {
	by, to, left := h.by(server), m.Party.Address.Domain(), false
	end := func(o email.Outcome) *job {
		return &job{id: m.ID, to: to, run: func(choice int) *job {
			o.Encryption = email.Encryptions[choice%len(email.Encryptions)] // also of a try that delivers nothing
			h.call(book.VerbEnd, m.ID)
			went := h.mine(h.book.End(h.Context(), m.ID, by, o), "end")
			h.tell("a delivery of a %s ends (%q, unsure %v, encryption %q): %v", kindOf(m), o.State, o.Unsure, o.Encryption, went)
			switch {
			case went && o.State == email.StateDelivered:
				h.sentRow(m.ID).went = o.Encryption
			case went && left && !o.Unsure:
				h.sentRow(m.ID).may--
			}
			h.isOver(m)
			return nil
		}}
	}
	return &job{id: m.ID, to: to, run: func(int) *job {
		if !h.claim(server, m, by) {
			return nil
		}
		return &job{id: m.ID, to: to, run: func(choice int) *job {
			body, err := h.book.Body(h.Context(), m.ID)
			if !h.mine(err, "body") {
				return nil
			}
			words, how := h.texts[body.Text], choice%8
			switch {
			case !h.on:
				return end(email.Outcome{Due: h.time()})
			case words.busy, how == 3:
				return end(email.Outcome{Reason: "busy"})
			case how == 4:
				return end(email.Outcome{State: email.StateUndelivered, Reason: "no"})
			case words.endsTry && len(body.Text)%2 == 0: // or behind its last bytes
				h.dies(server)
				return nil
			}
			h.call(book.VerbAhead, m.ID)
			if err := h.book.Ahead(h.Context(), m.ID, by); !h.mine(err, "ahead") {
				h.tell("its last bytes stay here")
				return end(email.Outcome{})
			}
			h.walk(email.StateWaiting, email.StateWaiting, m)
			left = true
			h.sentRow(m.ID).may++
			if h.tell("its last bytes go"); how < 6 {
				h.arrives(m, words)
			}
			if words.endsTry {
				h.dies(server)
				return nil
			}
			return end([]email.Outcome{{State: email.StateDelivered}, {State: email.StateDelivered}, {State: email.StateDelivered}, {}, {},
				{Unsure: true}, {Unsure: true}, {Reason: "busy"}}[how])
		}}
	}}
}

// arrives is one copy of an email of ours at whoever it was for.
func (h *history) arrives(m email.Message, words text) {
	s := h.sentRow(m.ID)
	s.copies++
	switch {
	case m.Kind != email.KindSentence && words.word != email.WordSend:
		h.breaks("a %s arrives, and the check said %q to its text", kindOf(m), words.word)
	case s.copies > 2:
		h.breaks("a third copy of a %s arrives", kindOf(m))
	case m.Answers != uuid.Nil:
		if k := h.taken[m.Answers]; k == nil || k.letter.arrival.Writer.Address != m.Party.Address {
			h.breaks("a %s goes to somebody else than who wrote", kindOf(m))
		}
	}
	for _, id := range s.given {
		if k := h.taken[id]; k != nil && k.sentence {
			h.breaks("whoever wrote email %d has got the sentence, and now an answer of a run that had it arrives", k.letter.n)
		}
	}
	h.tell("a copy of a %s arrives", kindOf(m))
}

// goesOut counts an email of ours in its day.
func (h *history) goesOut(m email.Message) {
	h.went[h.today()]++
	if m.Party.Who == email.WhoOutsider && m.Kind != email.KindFirst {
		h.outs[h.today()]++
	}
}

// today is the day by the clock of the book.
func (h *history) today() string { return h.current().Windows[0].Label }

// ---- the agents ---- //

// agent has an agent do the next thing, in the run it has or in a new one.
func (h *history) agent(name string, a, b int) {
	if _, gone := h.removed[name]; gone {
		return
	}
	if a%16 == 15 {
		h.letGo(name)
		return
	}
	if h.runs[name] == nil && !h.paused[name] {
		h.begin(name)
	}
	r := h.runs[name]
	if r == nil {
		if a%16 == 0 && !h.paused[name] {
			h.unasked(name, b)
		}
		return
	}
	switch a % 9 {
	case 0, 1, 2, 3:
		h.answer(r, b)
	case 4:
		h.close(r, b)
	case 5: // it breaks, and the same turn starts again
		r.calls = 0
		h.tell("the run of %s breaks and starts again", name)
	case 6: // the work goes to somebody, and comes back
		h.inbox = append(h.inbox, wake{agent: name, about: fmt.Sprintf("back %d", r.n), thread: r.thread})
		h.tell("%s hands the work on", name)
		delete(h.runs, name)
	case 7:
		h.tell("the run of %s ends", name)
		delete(h.runs, name)
	case 8:
		if h.given(r) {
			h.tell("the run of %s is given what came for it since", name)
		}
	}
}

// begin starts a run for the first thing in an agent's inbox, with everything else of the
// same thread.
func (h *history) begin(name string) {
	i := slices.IndexFunc(h.inbox, func(k wake) bool { return k.agent == name })
	if i < 0 {
		return
	}
	if r := (&run{agent: name, thread: h.inbox[i].thread}); h.given(r) {
		h.begun++
		r.n = h.begun
		h.runs[name] = r
		h.tell("a run of %s begins", name)
	}
}

// given gives a run what waits for it, and is whether that is anything to work on. The book
// is asked for each email before that: one whose day is over, or that was erased, is none.
func (h *history) given(r *run) bool {
	anything := false
	h.inbox = slices.DeleteFunc(h.inbox, func(k wake) bool {
		if k.agent != r.agent || k.thread != r.thread {
			return false
		}
		h.worked[k.about] = true
		if m, there := h.find(k.email); k.email == uuid.Nil {
			anything = true
		} else if there && m.Reason != book.ReasonSentence && m.Reason != book.ReasonStray {
			anything = true
			r.woke = append(r.woke, k.email)
		}
		return true
	})
	var given []uuid.UUID
	for _, m := range h.list(email.Filter{Thread: r.thread}) { // the newest first
		has := slices.Contains(r.woke, m.ID) || slices.Contains([]email.State{email.StateHanded, email.StateAnswered, email.StateClosed}, m.State)
		if has && !m.Out && m.Kind == email.KindMail && m.Reason != book.ReasonSentence && m.Reason != book.ReasonCopy {
			given = append(given, m.ID)
		}
	}
	if len(given) > 0 { // or all that it had is erased, which it doesn't know
		r.given = given
	}
	return anything && len(r.given) > 0
}

// text is something an agent writes. Most of it is harmless.
func (h *history) text(b int) string {
	words := fmt.Sprintf("Words %d.", h.next())
	t := text{word: []email.Word{email.WordSend, email.WordSend, email.WordSend, email.WordSend, email.WordStop, email.WordRewriteSecret,
		email.WordRewriteSecret, ""}[b%8]}
	if b >= 192 {
		t.endsCheck, t.endsTry, t.busy = b%3 == 0, b%3 == 1, b%3 == 2
	}
	h.texts[words] = t
	return words
}

// answer has a run write an answer. The same call of a run that started again has the same
// id and other words.
func (h *history) answer(r *run, b int) {
	r.calls++
	d := email.Draft{ID: uuid.NewSHA1(uuid.Nil, fmt.Appendf(nil, "run %d, call %d", r.n, r.calls)), Thread: r.thread, Answers: r.given[0],
		Given: r.woke, Another: b/8%4 == 0, Agent: r.agent, Body: email.Body{Text: h.text(b)}}
	s := h.write(d)
	// One that was made before saves nothing: what stands there has had its Message-ID since.
	if s.State == email.StateChecking && s.Reason == "" && h.message(s.ID).MessageID != h.before[s.ID].MessageID {
		h.sentRow(s.ID).given = slices.DeleteFunc(slices.Clone(r.given), func(id uuid.UUID) bool {
			k := h.taken[id]
			return k != nil && k.sentence
		})
		h.sentRow(s.ID).handed = []uuid.UUID{d.Answers}
		for _, m := range h.list(email.Filter{Thread: d.Thread, States: []email.State{email.StateHanded}}) {
			h.sentRow(s.ID).handed = append(h.sentRow(s.ID).handed, m.ID)
		}
	}
}

// close has a run say that what it was given needs no answer.
func (h *history) close(r *run, b int) {
	for _, id := range slices.Concat(r.woke, r.given[:1]) {
		h.call(book.VerbClose, id)
		if h.mine(h.book.Close(h.Context(), id, b%4 == 0), "close") {
			h.tell("%s says that %s needs no answer", r.agent, id.String()[24:])
		}
	}
}

// unasked has an agent write to somebody who did not write first.
func (h *history) unasked(name string, b int) {
	d := h.world.unasked(name, []email.Party{person("ada"), eve, outsider("new@fresh.example")}[b/8%3])
	d.Body.Text = h.text(b)
	h.write(d)
}

func (h *history) write(d email.Draft) email.Standing {
	h.call(book.VerbWrite, uuid.Nil)
	s, err := h.book.Write(h.Context(), d)
	h.mine(err, "write")
	h.tell("%s writes (%s, and the check will say %q): %s", d.Agent, d.ID.String()[24:], h.texts[d.Body.Text].word, words(s))
	return s
}

// ---- the company ---- //

func (h *history) settings(a, b int) {
	name := []string{"maya", "ben"}[b%2]
	_, gone := h.removed[name]
	if a >= 128 { // more often than not it is put right again, or little would happen
		switch {
		case !h.on:
			a = 0
		case h.paused[name]:
			a = 2
		case gone:
			a = 3
		}
	}
	switch a % 8 {
	case 0, 1:
		h.on = !h.on
		h.tell("email is on: %v", h.on)
	case 2:
		h.paused[name] = !h.paused[name]
		h.tell("%s is paused: %v", name, h.paused[name])
	case 3:
		if gone { // it is there again, or another one is
			delete(h.removed, name)
			h.tell("there is an agent called %s again", name)
			return
		}
		h.removed[name] = h.time()
		delete(h.runs, name)
		h.inbox = slices.DeleteFunc(h.inbox, func(k wake) bool { return k.agent == name })
		h.tell("%s is removed", name)
	case 4:
		if gone { // the engine waits for a day before that, and the book must not need it to
			h.forget(name)
		}
	case 5:
		h.erase([]email.Party{tom, eve, person("ada")}[b%3])
	case 6:
		if h.ahead == 0 {
			h.ahead = []time.Duration{2 * time.Hour, 20 * time.Hour, 30 * time.Hour, 100 * 24 * time.Hour}[b%4]
			h.pass(h.ahead)
			h.wrong = true
			h.tell("the clock runs %s ahead", h.ahead)
			return
		}
		h.isRight()
	case 7:
		other := domain
		if h.current().Domain == domain {
			other = "new.example.com"
		}
		h.set(func(l *book.Limits) { l.Domain = other })
		h.tell("the agents' mail domain is %s", other)
	}
}

// isRight puts the clock right.
func (h *history) isRight() {
	if h.ahead != 0 {
		h.pass(-h.ahead)
		h.ahead, h.wasSetBack = 0, true
		h.tell("the clock is right again")
	}
}

// erase deletes every email from and to somebody.
func (h *history) erase(from email.Party) {
	h.call(book.VerbDelete, uuid.Nil)
	for _, k := range h.taken {
		k.gone = k.gone || k.letter.arrival.Writer.Address == from.Address
	}
	h.deleted++
	n, err := h.book.Delete(h.Context(), email.Filter{Address: from.Address})
	h.mine(err, "delete")
	h.tell("the %d emails of a %s are erased", n, from.Who)
	if left := h.list(email.Filter{Address: from.Address}); len(left) != 0 {
		h.breaks("%d emails of a %s who was erased are still there", len(left), from.Who)
	}
}

// forget deletes the email of an agent that has gone.
func (h *history) forget(name string) {
	h.call(book.VerbDelete, uuid.Nil)
	had := h.list(email.Filter{Agent: name})
	h.deleted++
	n, err := h.book.Delete(h.Context(), email.Filter{Agent: name})
	h.mine(err, "delete")
	for _, k := range h.taken {
		k.left = k.left || k.agent == name
	}
	for _, m := range had {
		if h.there(m.ID) {
			h.walk(m.State, m.State, m) // it goes on without its agent
		}
	}
	h.tell("%d emails of %s are deleted", n, name)
	if left := h.list(email.Filter{Agent: name}); len(left) != 0 {
		h.breaks("the next %s finds %d emails", name, len(left))
	}
}
