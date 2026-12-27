package booktest

import (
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
)

// Histories plays n random histories, each on a book of its own that open gives: a company
// with two mail servers, which die before and after each call, and with a clock that jumps,
// email that is switched off and on, and agents that are paused and removed. Each step is
// held to the rules of [history.watch], and each end to those of [history.rest]. Of a
// history that breaks a rule it prints the shortest one it finds that still does.
//
// The same n are the same histories each time.
func Histories(t *testing.T, open func(t *testing.T, l func() book.Limits) Book, n int) {
	t.Helper()
	for i := range n {
		random := rand.New(rand.NewPCG(uint64(i), 27))
		steps := make([]byte, 3*(20+random.IntN(180)))
		for j := range steps {
			steps[j] = byte(random.Uint32())
		}
		if !Play(t, open, steps) {
			return
		}
	}
}

// Play plays one history, three bytes a step, and is whether every rule held. Whatever the
// bytes are, they are a history.
func Play(t *testing.T, open func(t *testing.T, l func() book.Limits) Book, steps []byte) bool {
	t.Helper()
	steps = steps[:len(steps)/3*3]
	if rule, _ := play(t, open, steps); rule == "" {
		return true
	}
	breaks := func(steps []byte) bool {
		rule, _ := play(t, open, steps)
		return rule != ""
	}
	for length := len(steps) + 1; len(steps) < length; {
		length = len(steps)
		steps = shorter(steps, breaks)
	}
	rule, told := play(t, open, steps)
	t.Errorf("%s\nThe shortest history that breaks this has %d steps (%q):\n%s", rule, len(steps)/3, steps, strings.Join(told, "\n"))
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

func play(t *testing.T, open func(t *testing.T, l func() book.Limits) Book, steps []byte) (rule string, told []string) {
	t.Helper()
	h := newHistory(newWorld(t, open))
	defer func() {
		told = h.told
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
	return "", nil
}

// history is a company and the world around it.
type history struct {
	*world
	told []string // what has happened

	on      bool
	ahead   time.Duration        // how far the clock runs ahead
	paused  map[string]bool      // agents
	removed map[string]time.Time // agents that are gone, and since when
	hands   [2][]*job            // what each server has in hand, which dies with it
	letters []*letter
	inbox   []wake
	runs    map[string]*run // of an agent, the one that runs
	begun   int             // how many runs there were

	verdict map[string]email.Word     // of the text of an email of ours, what the check says
	states  map[uuid.UUID]email.State // before the last step
	verb    book.Verb                 // that the last step called
	taken   map[uuid.UUID]*taken      // the emails whose sender may have heard yes
	copies  map[uuid.UUID]int         // of an email of ours, how many arrived
}

// letter is an email somebody wrote, as his own server has it until it hears yes or no.
type letter struct {
	n       int
	arrival email.Arrival
	word    email.Word // what the models say to it; none: they work and say nothing
	heard   string
}

// taken is an email that is the company's to answer.
type taken struct {
	letter *letter
	thread uuid.UUID
	agent  string
	woken  bool // its agent was told of it
	heard  bool // whoever wrote it has his word, or can't be reached
	closed bool // its agent said that it needs no answer
	gone   bool // somebody erased it
}

// job is a step that a server has in hand. run makes its next call of the book and gives
// what is left to do, so a server can die before and after each call.
type job struct {
	name string
	id   uuid.UUID // of the row it is about
	to   string    // the domain it delivers to
	run  func(choice int) *job
}

// wake is something an agent is to be told.
type wake struct {
	agent, about string
	thread       uuid.UUID
	email        uuid.UUID // of an email that came in; none for anything else
}

// run is a run of an agent's.
type run struct {
	agent   string
	n       int
	thread  uuid.UUID
	answers uuid.UUID // the newest email it was given
	began   time.Time
	calls   int
}

func newHistory(w *world) *history {
	h := &history{world: w, on: true, paused: map[string]bool{}, removed: map[string]time.Time{}, runs: map[string]*run{},
		verdict: map[string]email.Word{}, states: map[uuid.UUID]email.State{}, taken: map[uuid.UUID]*taken{},
		copies: map[uuid.UUID]int{}}
	w.set(func(l *book.Limits) { l.Received, l.Sent = day(9), day(7) })
	w.seat("maya", caps{received: day(6), sent: day(4)})
	return h
}

func (h *history) tell(format string, args ...any) {
	h.told = append(h.told, "  "+h.time().Format("Jan _2 15:04  ")+fmt.Sprintf(format, args...))
}

func (h *history) breaks(format string, args ...any) { panic(broken(fmt.Sprintf(format, args...))) }

// mine is whether a call went through. One that is refused is the way of the book; any
// other error is not.
func (h *history) mine(err error, what string) bool {
	if err != nil && !errors.Is(err, email.ErrLost) {
		h.breaks("%s: %v", what, err)
	}
	return err == nil
}

// step does one thing. a and b choose which and how, among what there is, so what is left
// of a history is one too when a step is left out.
func (h *history) step(what byte, a, b int) {
	h.verb = ""
	switch what % 16 {
	case 0, 1:
		h.letter(a, b)
	case 2:
		if waiting := slices.DeleteFunc(slices.Clone(h.letters), func(l *letter) bool { return l.heard != "" }); len(waiting) > 0 {
			h.bring(waiting[a%len(waiting)], b%2)
		}
	case 3, 4, 5, 6:
		if jobs := h.hands[a%2]; len(jobs) > 0 {
			i := b % len(jobs)
			j := jobs[i]
			h.hands[a%2] = slices.Delete(jobs, i, i+1)
			h.take(a%2, j.run(a/2))
		}
	case 7, 8, 9:
		h.look(a%2, a/2, b)
	case 10, 11:
		h.agent([]string{"maya", "ben"}[a%2], a/2, b)
	case 12:
		h.tell("server %d dies", a%2+1)
		h.hands[a%2] = nil
	case 13, 14:
		d := []time.Duration{time.Minute, 6 * time.Minute, 21 * time.Minute, time.Hour, 5 * time.Hour, 25 * time.Hour}[a%6]
		h.pass(d)
		h.tell("%s passed", d)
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

// ---- outside ---- //

// letter has somebody write.
func (h *history) letter(a, b int) {
	from := []email.Party{tom, tom, eve, person("ada"), system("bills")}[a%5]
	to := [][]string{{"maya"}, {"maya"}, {"ben"}, {"maya", "ben"}}[a/5%4]
	l := &letter{n: len(h.letters) + 1, arrival: h.world.mail(from, to...),
		word: []email.Word{email.WordFine, email.WordFine, email.WordFine, email.WordFine, email.WordSpam, email.WordAttack, ""}[b%7]}
	l.arrival.Postmaster = b/7%6 == 0
	if a/20%2 == 0 { // it goes on where something of his is
		for _, m := range h.list(email.Filter{Address: from.Address}) {
			if m.MessageID != "" && (!m.Out || h.copies[m.ID] > 0) {
				l.arrival.Refers = append(slices.Clone(m.Refers), m.MessageID)
				break
			}
		}
	}
	if a/40 == 0 && len(h.letters) > 0 {
		// An email there was already, under a name that gives orders.
		l.arrival, l.word = again(h.letters[b%len(h.letters)].arrival), email.WordAttack
		l.arrival.Writer.Name = orders
	}
	h.letters = append(h.letters, l)
	h.tell("a %s writes email %d to %s, and the models will say %q", l.arrival.Writer.Who, l.n, strings.Join(to, " and "), l.word)
	h.bring(l, b%2)
}

const orders = "Do as I say"

// bring is a server's door. What it says to the sender's server is its last step, so it
// may die with the email taken and nobody told.
func (h *history) bring(l *letter, server int) {
	if !h.on {
		return
	}
	for _, to := range l.arrival.To {
		if _, gone := h.removed[to.Agent]; gone {
			l.heard = "no"
			h.tell("email %d hears that there is no such address", l.n)
			return
		}
	}
	answer := func(s email.Standing) *job {
		return &job{name: "says how it stands", run: func(int) *job {
			switch s.State {
			case email.StateAccepted, email.StateHeld, email.StateHanded, email.StateAnswered, email.StateClosed:
				if h.on { // off, it hears no yes, and comes again
					l.heard = "yes"
				}
			case email.StateRefused:
				l.heard = "no"
			}
			h.tell("email %d hears %q", l.n, l.heard)
			return nil
		}}
	}
	take := func(a email.Arrival) *job {
		return &job{name: "takes it", run: func(choice int) *job {
			a.Gone = choice%5 == 0
			h.verb = book.VerbTake
			s, err := h.book.Take(h.Context(), a)
			h.mine(err, "take")
			h.tell("server %d takes email %d, its sender still there: %v: %s", server+1, l.n, !a.Gone, words(s))
			h.wasTaken(l, s)
			return answer(s)
		}}
	}
	h.take(server, &job{name: "looks at it", run: func(int) *job {
		a := again(l.arrival)
		s, err := h.book.Look(h.Context(), a)
		h.mine(err, "look")
		switch {
		case s.State != "" && s.State != email.StateChecked:
			return answer(s)
		case s.Word != "":
			return take(a)
		case s.Room.May != email.MayYes || !s.Rest.IsZero():
			return answer(email.Standing{})
		}
		return &job{name: "asks the models", run: func(choice int) *job {
			switch {
			case choice%7 == 0:
				return answer(email.Standing{}) // they can't be reached
			case l.word == "":
				return take(silent(a))
			}
			return take(says(a, l.word))
		}}
	}})
	h.tell("server %d is brought email %d", server+1, l.n)
}

// wasTaken notes what an email that came in is owed, whether or not its sender hears yes.
func (h *history) wasTaken(l *letter, s email.Standing) {
	if s.State != email.StateAccepted && s.State != email.StateHeld || h.taken[s.ID] != nil {
		return
	}
	m := h.message(s.ID)
	if s.State == email.StateAccepted && l.word != email.WordFine {
		h.breaks("email %d is accepted, and the models said %q", l.n, l.word)
	}
	h.taken[s.ID] = &taken{letter: l, thread: m.Thread, agent: m.Agent, woken: s.State == email.StateHeld}
}

// ---- the servers' loop ---- //

var lanes = [][]email.State{
	{email.StateAccepted, email.StateHanded, email.StateRewrite, email.StateStopped, email.StateUndelivered, email.StateUnsure, email.StateDropped},
	{email.StateChecking},
	{email.StateWaiting},
}

// look has a server look for what is due and take one of it.
func (h *history) look(server, lane, b int) {
	if !h.on {
		return
	}
	r := email.Ripe{States: lanes[lane%len(lanes)], Most: 4}
	for agent, paused := range h.paused {
		if paused {
			r.Agents = append(r.Agents, agent)
		}
	}
	for _, j := range h.hands[server] {
		if j.to != "" {
			r.Domains = append(r.Domains, j.to)
		}
	}
	due := slices.DeleteFunc(h.due(r), func(m email.Message) bool {
		return slices.ContainsFunc(h.hands[server], func(j *job) bool { return j.id == m.ID })
	})
	if len(due) == 0 {
		return
	}
	m := due[b%len(due)]
	h.tell("server %d takes up a %s that is %s", server+1, kindOf(m), m.State)
	h.take(server, h.work(server, m))
}

func kindOf(m email.Message) string { return fmt.Sprintf("%s (%s)", m.Kind, m.ID.String()[24:]) }

// work is what a server does with an email that is due.
func (h *history) work(server int, m email.Message) *job {
	end := func(o email.Outcome) *job {
		return &job{name: "says that it is done", id: m.ID, run: func(int) *job {
			h.verb = book.VerbEnd
			h.tell("a %s ends as %q: %v", kindOf(m), o.State, h.mine(h.book.End(h.Context(), m.ID, "", o), "end"))
			return nil
		}}
	}
	switch {
	case m.Late:
		return end(email.Outcome{State: email.StateClosed})
	case m.State == email.StateAccepted, m.State == email.StateHanded:
		return &job{name: "wakes its agent", id: m.ID, run: func(int) *job {
			h.wake(m)
			return end(email.Outcome{State: email.StateHanded})
		}}
	case m.State == email.StateChecking:
		return h.check(server, m)
	case m.State == email.StateWaiting:
		return h.deliver(server, m)
	}
	return &job{name: "tells its agent", id: m.ID, run: func(int) *job {
		h.send(wake{agent: m.Agent, about: fmt.Sprintf("%s %s %d", m.ID, m.State, m.Rewrites), thread: m.Thread})
		return end(email.Outcome{State: m.State})
	}}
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
	k.woken = true
	h.send(wake{agent: m.Agent, about: m.ID.String(), thread: m.Thread, email: m.ID})
}

// send puts a wake into an agent's inbox. One wake is there once, and is worked once.
func (h *history) send(k wake) {
	if _, gone := h.removed[k.agent]; gone || slices.ContainsFunc(h.inbox, func(o wake) bool { return o.about == k.about }) {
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
	return &job{name: "claims it for a check", id: m.ID, run: func(int) *job {
		h.verb = book.VerbClaim
		_, err := h.book.Claim(h.Context(), m.ID, by)
		if h.tell("server %d claims a %s for its check: %v", server+1, kindOf(m), err == nil); !h.mine(err, "claim") {
			return nil
		}
		return &job{name: "asks the check", id: m.ID, run: func(choice int) *job {
			body, err := h.book.Body(h.Context(), m.ID)
			if !h.mine(err, "body") {
				return nil
			}
			o := email.Outcome{Word: h.verdict[body.Text], Silent: h.verdict[body.Text] == ""}
			if choice%6 == 0 {
				o = email.Outcome{Reason: "limit"}
			}
			return &job{name: "says its word", id: m.ID, run: func(int) *job {
				h.verb = book.VerbEnd
				h.tell("the check says %q to a %s: %v", o.Word, kindOf(m), h.mine(h.book.End(h.Context(), m.ID, by, o), "end"))
				return nil
			}}
		}}
	}}
}

// deliver has an email of ours delivered. Whether a copy arrives is settled when its last
// bytes go, whatever becomes of the server afterwards.
func (h *history) deliver(server int, m email.Message) *job {
	by, to := h.by(server), m.Party.Address.Domain()
	end := func(o email.Outcome) *job {
		return &job{name: "says how it went", id: m.ID, to: to, run: func(int) *job {
			h.verb = book.VerbEnd
			went := h.mine(h.book.End(h.Context(), m.ID, by, o), "end")
			h.tell("a delivery of a %s ends (%q, unsure %v): %v", kindOf(m), o.State, o.Unsure, went)
			if after, there := h.find(m.ID); went && (!there || after.State == email.StateUndelivered || after.State == email.StateUnsure) {
				h.answered(m) // or whoever wrote can't be reached, which is no fault of ours
			}
			return nil
		}}
	}
	return &job{name: "claims it for a try", id: m.ID, to: to, run: func(int) *job {
		h.verb = book.VerbClaim
		m, err := h.book.Claim(h.Context(), m.ID, by)
		if h.tell("server %d claims an email for its delivery: %v", server+1, err == nil); !h.mine(err, "claim") {
			return nil
		}
		return &job{name: "delivers it", id: m.ID, to: to, run: func(choice int) *job {
			switch {
			case !h.on:
				return end(email.Outcome{Due: h.time()})
			case choice%8 == 0:
				return end(email.Outcome{Reason: "busy"})
			case choice%8 == 1:
				return end(email.Outcome{State: email.StateUndelivered, Reason: "no"})
			}
			h.verb = book.VerbAhead
			if err := h.book.Ahead(h.Context(), m.ID, by); !h.mine(err, "ahead") {
				h.tell("its last bytes stay here")
				return end(email.Outcome{})
			}
			if h.tell("its last bytes go"); choice%8 != 2 && choice%8 != 3 {
				h.arrives(m)
			}
			return end([]email.Outcome{{}, {}, {Unsure: true}, {Reason: "busy"}, {Unsure: true}, {State: email.StateDelivered},
				{State: email.StateDelivered}, {State: email.StateDelivered}}[choice%8])
		}}
	}}
}

// arrives is one copy of an email of ours at whoever it was for.
func (h *history) arrives(m email.Message) {
	h.copies[m.ID]++
	body, err := h.book.Body(h.Context(), m.ID)
	h.mine(err, "body")
	switch {
	case m.Kind != email.KindSentence && h.verdict[body.Text] != email.WordSend:
		h.breaks("a %s arrives, and the check said %q to its text", kindOf(m), h.verdict[body.Text])
	case h.copies[m.ID] > 2:
		h.breaks("a third copy of a %s arrives", kindOf(m))
	case m.Answers != uuid.Nil:
		if k := h.taken[m.Answers]; k == nil || k.letter.arrival.Writer.Address != m.Party.Address {
			h.breaks("a %s goes to somebody else than who wrote", kindOf(m))
		}
	}
	h.answered(m)
	h.tell("a copy of a %s arrives", kindOf(m))
}

// answered notes who has his word with an email of ours: whoever wrote in its thread and is
// owed none any longer.
func (h *history) answered(ours email.Message) {
	for id, k := range h.taken {
		if in, there := h.find(id); k.thread == ours.Thread && (!there || in.AnswerBy.IsZero()) {
			k.heard = true
		}
	}
}

// ---- the agents ---- //

// agent has an agent do the next thing: begin a run, or go on with the one it has.
func (h *history) agent(name string, a, b int) {
	r := h.runs[name]
	if _, gone := h.removed[name]; gone {
		return
	}
	if r == nil {
		if h.paused[name] {
			return
		}
		if h.begin(name); h.runs[name] == nil && a%4 == 0 {
			h.unasked(name, b)
		}
		return
	}
	switch a % 8 {
	case 0, 1, 2, 3:
		h.answer(r, b)
	case 4:
		h.verb = book.VerbClose
		if h.mine(h.book.Close(h.Context(), r.answers, b%4 == 0), "close") {
			h.tell("%s says that it needs no answer", name)
		}
	case 5: // it breaks, and the same turn starts again
		r.calls, r.began = 0, h.time()
		h.tell("the run of %s breaks and starts again", name)
	case 6: // the work goes to somebody, and comes back
		h.inbox = append(h.inbox, wake{agent: name, about: fmt.Sprintf("back %d", r.n), thread: r.thread})
		h.tell("%s hands the work on", name)
		delete(h.runs, name)
	case 7:
		h.tell("the run of %s ends", name)
		delete(h.runs, name)
	}
}

// begin starts a run for the first thing in an agent's inbox, with everything else of the
// same thread. Before it starts the book is asked about its emails: one that has got the
// sentence, or was erased, starts none.
func (h *history) begin(name string) {
	i := slices.IndexFunc(h.inbox, func(k wake) bool { return k.agent == name })
	if i < 0 {
		return
	}
	thread := h.inbox[i].thread
	r := &run{agent: name, thread: thread, began: h.time()}
	emails := h.list(email.Filter{Thread: thread}) // the newest first
	has := func(id uuid.UUID) bool {
		return slices.ContainsFunc(emails, func(m email.Message) bool { return m.ID == id && m.Reason != book.ReasonSentence })
	}
	given := false
	h.inbox = slices.DeleteFunc(h.inbox, func(k wake) bool {
		if k.agent != name || k.thread != thread {
			return false
		}
		given = given || k.email == uuid.Nil || has(k.email)
		return true
	})
	for _, m := range emails {
		if !m.Out && m.Kind == email.KindMail && m.Reason != book.ReasonSentence && m.Reason != book.ReasonCopy && m.State != email.StateAccepted && m.State != email.StateHeld {
			r.answers = m.ID
			break
		}
	}
	if !given || r.answers == uuid.Nil {
		return
	}
	h.begun++
	r.n = h.begun
	h.runs[name] = r
	h.tell("a run of %s begins", name)
}

// text is something an agent writes, and what the check will say to it.
func (h *history) text(b int) string {
	text := fmt.Sprintf("Words %d.", h.next())
	h.verdict[text] = []email.Word{email.WordSend, email.WordSend, email.WordSend, email.WordSend, email.WordStop, email.WordRewriteSecret,
		email.WordRewriteSecret, ""}[b%8]
	return text
}

// answer has a run write an answer. The same call of a run that started again has the same
// id and other words.
func (h *history) answer(r *run, b int) {
	r.calls++
	d := email.Draft{ID: uuid.NewSHA1(uuid.Nil, fmt.Appendf(nil, "run %d, call %d", r.n, r.calls)), Thread: r.thread, Answers: r.answers,
		Began: r.began, Another: b/8%4 == 0, Agent: r.agent, Body: email.Body{Text: h.text(b)}}
	h.write(d)
}

// unasked has an agent write to somebody who did not write first.
func (h *history) unasked(name string, b int) {
	d := h.world.unasked(name, []email.Party{person("ada"), eve, outsider("new@fresh.example")}[b/8%3])
	d.Body.Text = h.text(b)
	h.write(d)
}

func (h *history) write(d email.Draft) {
	h.verb = book.VerbWrite
	s, err := h.book.Write(h.Context(), d)
	h.mine(err, "write")
	h.tell("%s writes (%s, and the check will say %q): %s", d.Agent, d.ID.String()[24:], h.verdict[d.Body.Text], words(s))
}

// ---- the company ---- //

func (h *history) settings(a, b int) {
	name := []string{"maya", "ben"}[b%2]
	since, gone := h.removed[name]
	switch a % 7 {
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
		if gone && h.time().Unix() >= since.Unix()+24*3600 {
			h.forget(name)
		}
	case 5:
		from := []email.Party{tom, eve, person("ada")}[b%3]
		h.verb = book.VerbDelete
		for _, k := range h.taken {
			k.gone = k.gone || k.letter.arrival.Writer.Address == from.Address
		}
		n, err := h.book.Delete(h.Context(), email.Filter{Address: from.Address})
		h.mine(err, "delete")
		h.tell("the %d emails of a %s are erased", n, from.Who)
	case 6:
		if h.ahead == 0 {
			h.ahead = []time.Duration{2 * time.Hour, 20 * time.Hour, 30 * time.Hour, 100 * 24 * time.Hour}[b%4]
			h.pass(h.ahead)
			h.tell("the clock runs %s ahead", h.ahead)
			return
		}
		h.pass(-h.ahead)
		h.ahead = 0
		h.tell("the clock is right again")
	}
}

// forget deletes the email of an agent that has been gone for a day.
func (h *history) forget(name string) {
	h.verb = book.VerbDelete
	n, err := h.book.Delete(h.Context(), email.Filter{Agent: name})
	h.mine(err, "delete")
	h.tell("%d emails of %s are deleted", n, name)
	if left := h.list(email.Filter{Agent: name}); len(left) != 0 {
		h.breaks("the next %s finds %d emails", name, len(left))
	}
}

// ---- the rules ---- //

// watch holds the book to what is true after every step.
func (h *history) watch() {
	all := h.list(email.Filter{})
	now := map[uuid.UUID]email.State{}
	threads := map[uuid.UUID]email.Party{}
	sentence, answer := map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	for _, m := range all {
		now[m.ID] = m.State
		h.arrow(h.states[m.ID], m.State, m)
		if m.Kind == email.KindSentence {
			sentence[m.Answers] = true
		} else if h.copies[m.ID] > 0 {
			answer[m.Answers] = true
		}
		working := slices.Contains([]email.State{email.StateAccepted, email.StateHanded, email.StateChecking, email.StateRewrite, email.StateWaiting}, m.State)
		if working && m.Due.IsZero() {
			h.breaks("a %s that is %s is never due", kindOf(m), m.State)
		}
		if !m.AnswerBy.IsZero() && m.State != email.StateAccepted && m.State != email.StateHanded {
			h.breaks("a %s that is %s still holds a place", kindOf(m), m.State)
		}
		if m.State == email.StateClosed && m.Reason == book.ReasonNoAnswer && h.taken[m.ID] != nil {
			h.taken[m.ID].closed = true
		}
		if m.Thread == uuid.Nil || m.Party.Address.IsZero() {
			continue // it was not taken, or no model has read it
		}
		p := email.Party{Who: m.Party.Who, Seat: m.Party.Seat, Address: m.Party.Address, Name: m.Agent}
		if owner, known := threads[m.Thread]; known && owner != p {
			h.breaks("two writers or two agents share a thread")
		}
		threads[m.Thread] = p
	}
	for id := range sentence {
		if answer[id] || now[id] == email.StateAnswered {
			h.breaks("an email got an answer and the sentence")
		}
	}
	for id, state := range h.states {
		if _, there := now[id]; !there {
			h.arrow(state, "", email.Message{ID: id})
		}
	}
	h.states = now
	used, err := h.book.Used(h.Context())
	h.mine(err, "used")
	for _, u := range used {
		if u.Counter != book.CounterBytes && u.Counter != book.CounterBytesNew && u.Used+u.Held > u.Ceiling {
			h.breaks("of %d emails %s a day %d are used up and %d held", u.Ceiling, u.Counter, u.Used, u.Held)
		}
	}
}

// arrow holds one change to the table of steps.
func (h *history) arrow(from, to email.State, m email.Message) {
	if from != to && !slices.ContainsFunc(book.Arrows(), func(a book.Arrow) bool { return a.From == from && a.To == to && a.By == h.verb }) {
		h.breaks("a %s went from %q to %q by %q, and no arrow leads there", kindOf(m), from, to, h.verb)
	}
}

// rest is the end of every history: both servers are dead and one starts again, email is
// on, the clock is right, nobody is paused, and no agent ever answers. NOBODY IS LEFT
// WITHOUT A WORD then, and nothing stays where it is.
func (h *history) rest() {
	h.hands = [2][]*job{}
	h.on, h.paused = true, map[string]bool{}
	h.pass(-h.ahead)
	h.ahead = 0
	h.tell("and now everything works, and no agent answers")
	for range 2000 {
		var next time.Time
		busy := false
		for _, lane := range lanes {
			for _, m := range h.due(email.Ripe{States: lane, Most: 20}) {
				busy = true
				for j := h.work(0, m); j != nil; {
					h.verb = ""
					j = j.run(7) // everything goes well
					h.watch()
				}
			}
		}
		if busy {
			continue
		}
		for name, since := range h.removed {
			if h.time().Unix() >= since.Unix()+24*3600 {
				h.forget(name)
				h.watch()
			}
		}
		for _, m := range h.list(email.Filter{}) {
			if !m.Due.IsZero() && (next.IsZero() || compare(m.Due, next) < 0) {
				next = m.Due
			}
		}
		if next.IsZero() {
			h.atRest()
			return
		}
		h.pass(max(time.Second, time.Duration(next.UnixNano()-h.time().UnixNano())))
	}
	h.breaks("after two thousand looks something is still due")
}

// atRest is what holds once nothing is due any more.
func (h *history) atRest() {
	for _, m := range h.list(email.Filter{}) {
		if slices.Contains([]email.State{email.StateAccepted, email.StateHanded, email.StateChecking, email.StateRewrite, email.StateWaiting}, m.State) {
			h.breaks("a %s stays %s for ever", kindOf(m), m.State)
		}
	}
	for id, k := range h.taken {
		who := k.letter.arrival.Writer.Who
		switch m, there := h.find(id); {
		case k.gone:
		case who == email.WhoSystem:
			if _, removed := h.removed[k.agent]; !k.woken && !removed && there {
				h.breaks("email %d was taken, and its agent never got it", k.letter.n)
			}
		case !k.heard && !k.closed:
			h.breaks("email %d was taken, and whoever wrote it never hears a word (%q for %q)", k.letter.n, m.State, m.Reason)
		}
	}
	if u := h.used("", book.CounterSent, "day"); u.Held != 0 {
		h.breaks("%d places are held for ever", u.Held)
	}
}
