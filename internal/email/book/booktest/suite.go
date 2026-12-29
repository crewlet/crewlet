package booktest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/period"
)

// Run is the suite every book passes. open gives an empty one each time it is asked, which
// holds each decision to what l says at that moment, its clock included.
func Run(t *testing.T, open func(t *testing.T, l func() book.Limits) Book) {
	t.Helper()
	for _, c := range slices.Concat(wayCases, wordCases, answerCases, limitCases, shareCases, keptCases) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.run(newWorld(t, open))
		})
	}
	t.Run("NoHistoryLosesAnAcceptedEmail", func(t *testing.T) {
		t.Parallel()
		Histories(t, open, 25)
	})
}

// suiteCase is one rule, and a company in which it is tried.
type suiteCase struct {
	name string
	run  func(w *world)
}

// The company of every case.
const (
	domain = "agents.example.com"
	space  = 1 << 30
)

// monday is when every case begins: a morning in the middle of a month, so that a day and
// a week both have some way to go.
var monday = time.Date(2026, time.December, 7, 9, 0, 0, 0, time.UTC)

// world is a company with a book, whose clock and settings a case moves.
type world struct {
	*testing.T
	book Book

	mu     sync.Mutex
	now    time.Time
	cut    time.Time // when the windows of limits were cut
	limits book.Limits
	seats  map[string]caps // of an agent, its own ceilings
	zone   *time.Location  // the company's

	count int // of what was made so far, so that no two are alike
}

// caps is what one agent, or the whole company, may receive and send.
type caps struct{ received, sent coord.Caps }

func newWorld(t *testing.T, open func(t *testing.T, l func() book.Limits) Book) *world {
	w := &world{T: t, now: monday, zone: time.UTC, seats: map[string]caps{"maya": {}, "ben": {}, "carl": {}}}
	w.limits = book.Limits{Domain: domain, Received: day(200), Sent: day(1000), Space: space,
		Agent: func(handle string) (received, sent coord.Caps) {
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.seats[handle].received, w.seats[handle].sent
		},
		Agents: func() []string { return []string{"maya", "ben", "carl"} }}
	w.book = open(t, w.current)
	return w
}

func day(n int) coord.Caps { return coord.Caps{period.Day: n} }

// current is what the book is held to now.
func (w *world) current() book.Limits {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.limits.Now = w.now; w.cut != w.now {
		for i, p := range period.Periods {
			w.limits.Windows[i] = period.At(p, w.now, w.zone)
		}
		w.cut = w.now
	}
	return w.limits
}

// set changes the company's settings.
func (w *world) set(change func(l *book.Limits)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	change(&w.limits)
}

// seat changes what one agent may receive and send.
func (w *world) seat(handle string, c caps) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seats[handle] = c
}

// pass moves the clock.
func (w *world) pass(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.now = w.now.Add(d)
}

// at moves the clock to a moment, and the company to the zone that it is of.
func (w *world) at(moment time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.now, w.zone, w.cut = moment.UTC(), moment.Location(), time.Time{}
}

func (w *world) time() time.Time { return w.current().Now }

// next is a number that nothing has had yet.
func (w *world) next() int {
	w.count++
	return w.count
}

// must ends a case that can't go on.
func (w *world) must(err error, what string) {
	w.Helper()
	if err != nil {
		w.Fatalf("%s: %v", what, err)
	}
}

func address(text string) mailtext.Address {
	a, err := mailtext.ParseAddress(text)
	if err != nil {
		panic(err)
	}
	return a
}

// ---- who writes ---- //

func outsider(from string) email.Party {
	return email.Party{Who: email.WhoOutsider, Address: address(from), Name: "somebody", Proof: "spf"}
}

func person(seat string) email.Party {
	return email.Party{Who: email.WhoPerson, Address: address(seat + "@example.com"), Name: seat, Seat: seat, Proof: "spf and dkim"}
}

func system(name string) email.Party {
	return email.Party{Who: email.WhoSystem, Address: address("noreply@" + name + ".example"), Name: name, Seat: name, Proof: "dkim"}
}

// site is a site that an agent signed up at, at its address there.
func site(domain string) email.Party {
	return email.Party{Who: email.WhoSite, Address: address("noreply@" + domain), Name: "Tool", Seat: domain, Proof: "dkim"}
}

// ---- what they write ---- //

// mail is a new email from somebody to agents, before any model was asked about it.
func (w *world) mail(from email.Party, to ...string) email.Arrival {
	n := w.next()
	text := fmt.Sprintf("Text %d.", n)
	a := email.Arrival{
		Case: email.Case{Writer: from, Copy: text}, With: "prompt 1, model a, model b", SPF: true, Own: true, Kind: email.KindMail,
		Subject: fmt.Sprintf("Subject %d", n), MessageID: fmt.Sprintf("%d@mail.example", n), Date: w.time(),
		Original: strings.NewReader(text), Size: int64(len(text)),
	}
	for _, agent := range to {
		a.To = append(a.To, email.Target{Agent: agent})
	}
	return a
}

// stray is a new email of somebody's of which nothing shows that he sent it to these agents, since
// somebody else brings a copy.
func (w *world) stray(from email.Party, to ...string) email.Arrival {
	a := w.mail(from, to...)
	a.SPF, a.Own, a.Stray = false, false, true
	return a
}

// private is a new email to the private address that its writer has for one agent.
func (w *world) private(from email.Party, agent string) email.Arrival {
	a := w.mail(from, agent)
	a.To = privately(from, agent)
	return a
}

func privately(from email.Party, agent string) []email.Target {
	if from.Who == email.WhoSite {
		return []email.Target{{Agent: agent, Site: from.Seat}}
	}
	return []email.Target{{Agent: agent, System: from.Seat}}
}

// again is an email as its sender's server brings it once more.
func again(a email.Arrival) email.Arrival {
	a.Word, a.Looks, a.Rule, a.Gone = "", nil, "", false
	a.Original = strings.NewReader(strings.Repeat("x", int(a.Size)))
	return a
}

// says is an email after both models said so.
func says(a email.Arrival, word email.Word) email.Arrival {
	a.Word, a.Looks = word, []email.Look{{Entry: "a", Word: word}}
	if word != email.WordFine {
		a.Looks = append(a.Looks, email.Look{Entry: "b", Word: word})
	}
	return a
}

func fine(a email.Arrival) email.Arrival { return says(a, email.WordFine) }

// proven is how an email came, the higher the surer that its writer himself sent it: by a signature
// alone, by a server that his domain lists, or by that and as his own come ([email.Arrival.Own]).
type proven int

const (
	signed proven = iota
	listed
	himself
)

func (p proven) String() string {
	return [...]string{signed: "a signature alone", listed: "a server of his domain's", himself: "he himself"}[p]
}

// brings is an email as it comes in this way.
func (p proven) brings(a email.Arrival) email.Arrival {
	a.SPF, a.Own = p >= listed, p == himself
	return a
}

// silent is an email after a model that works gave no word.
func silent(a email.Arrival) email.Arrival {
	a.Word, a.Looks = "", []email.Look{{Entry: "a"}}
	return a
}

// answers makes a an answer to an email of ours.
func answers(a email.Arrival, ours email.Message) email.Arrival {
	a.Refers = append(slices.Clone(ours.Refers), ours.MessageID)
	return a
}

// ---- what the engine does ---- //

func (w *world) look(a email.Arrival) email.Standing {
	w.Helper()
	s, err := w.book.Look(w.Context(), a)
	w.must(err, "look")
	return s
}

// take is what becomes of an email. The word that it has was given about its conversation as it stands now,
// as whoever brings one in asks for it.
func (w *world) take(a email.Arrival) email.Standing {
	w.Helper()
	if a.Word != "" {
		a.Joins = w.look(again(a)).Joins
	}
	s, err := w.book.Take(w.Context(), a)
	w.must(err, "take")
	return s
}

// taken takes an email that both models found fine, and wants it to be the agent's.
func (w *world) taken(from email.Party, to ...string) email.Message {
	w.Helper()
	return w.accepted(w.take(fine(w.mail(from, to...))))
}

func (w *world) accepted(s email.Standing) email.Message {
	w.Helper()
	if s.State != email.StateAccepted {
		w.Fatalf("the email is %s: %s", s.State, words(s))
	}
	return w.message(s.ID)
}

// words says how something stands, without a word that anybody wrote.
func words(s email.Standing) string {
	return fmt.Sprintf("state %q, reason %q, word %q, room %s (%s until %s)", s.State, s.Reason, s.Word, s.Room.May, s.Room.Limit,
		s.Room.Until.Format(time.RFC3339))
}

// message is one email as the book shows it now.
func (w *world) message(id uuid.UUID) email.Message {
	w.Helper()
	m, found := w.find(id)
	if !found {
		w.Fatalf("the email %s is not in the book", id)
	}
	return m
}

func (w *world) find(id uuid.UUID) (email.Message, bool) {
	w.Helper()
	list := w.list(email.Filter{ID: id})
	if len(list) == 0 {
		return email.Message{}, false
	}
	return list[0], true
}

func (w *world) list(f email.Filter) []email.Message {
	w.Helper()
	list, _, err := w.book.List(w.Context(), f)
	w.must(err, "list")
	return list
}

// is wants an email to be in a state.
func (w *world) is(id uuid.UUID, state email.State) {
	w.Helper()
	if m := w.message(id); m.State != state {
		w.Fatalf("the email is %q for %q, want %q", m.State, m.Reason, state)
	}
}

// due is what can be worked now.
func (w *world) due(r email.Ripe) []email.Message {
	w.Helper()
	if r.Most == 0 {
		r.Most = 100
	}
	if r.States == nil {
		r.States = email.States
	}
	list, err := w.book.Due(w.Context(), r)
	w.must(err, "due")
	return list
}

// isDue is whether an email can be worked now.
func (w *world) isDue(id uuid.UUID) bool {
	w.Helper()
	return slices.ContainsFunc(w.due(email.Ripe{}), func(m email.Message) bool { return m.ID == id })
}

func (w *world) end(id uuid.UUID, by string, o email.Outcome) {
	w.Helper()
	w.must(w.book.End(w.Context(), id, by, o), "end")
}

// hand wakes the agent of an email.
func (w *world) hand(id uuid.UUID) {
	w.Helper()
	w.end(id, "", email.Outcome{State: email.StateHanded})
}

// claim takes the next step of an email as it stands now.
func (w *world) claim(id uuid.UUID) (email.Message, string) {
	w.Helper()
	by := fmt.Sprintf("claim %d", w.next())
	m, err := w.book.Claim(w.Context(), w.message(id), by)
	w.must(err, "claim")
	return m, by
}

// lost wants an error to say that a step is not the caller's.
func (w *world) lost(err error, what string) {
	w.Helper()
	if !errors.Is(err, email.ErrLost) {
		w.Fatalf("%s: got %v, want it refused", what, err)
	}
}

// wrong wants an error to say that a step can't end so, whoever ends it.
func (w *world) wrong(err error, what string) {
	w.Helper()
	if err == nil || errors.Is(err, email.ErrLost) {
		w.Fatalf("%s: got %v, want a mistake", what, err)
	}
}

// draft is an answer to an email, the newest one that its run was given.
func (w *world) draft(in email.Message) email.Draft {
	n := w.next()
	return email.Draft{ID: uuid.NewSHA1(uuid.Nil, fmt.Appendf(nil, "call %d", n)), Thread: in.Thread, Answers: in.ID,
		Agent: in.Agent, Body: email.Body{Text: fmt.Sprintf("Answer %d.", n), Bytes: []byte("finished")}}
}

func (w *world) write(d email.Draft) email.Standing {
	w.Helper()
	s, err := w.book.Write(w.Context(), d)
	w.must(err, "write")
	return s
}

// written saves an answer, and wants it to wait for its check.
func (w *world) written(d email.Draft) uuid.UUID {
	w.Helper()
	s := w.write(d)
	if s.State != email.StateChecking || s.Reason != "" {
		w.Fatalf("the draft was not saved: %s", words(s))
	}
	return s.ID
}

// check has an email of ours checked, with this word.
func (w *world) check(id uuid.UUID, word email.Word) {
	w.Helper()
	_, by := w.claim(id)
	w.end(id, by, email.Outcome{Word: word})
}

// deliver has an email of ours delivered.
func (w *world) deliver(id uuid.UUID) {
	w.Helper()
	_, by := w.claim(id)
	w.must(w.book.Ahead(w.Context(), id, by), "ahead")
	w.end(id, by, email.Outcome{State: email.StateDelivered})
}

// answered has an agent answer an email, and the answer delivered.
func (w *world) answered(in email.Message) email.Message {
	w.Helper()
	id := w.written(w.draft(in))
	w.check(id, email.WordSend)
	w.deliver(id)
	return w.message(id)
}

// sentences are the fixed sentences that were written for an email.
func (w *world) sentences(id uuid.UUID) []email.Message {
	w.Helper()
	return slices.DeleteFunc(w.list(email.Filter{}), func(m email.Message) bool {
		return m.Kind != email.KindSentence || m.Answers != id
	})
}

// used is how much of a counter is used up in one window.
func (w *world) used(agent, counter string, p period.Period) email.Used {
	w.Helper()
	all, err := w.book.Used(w.Context())
	w.must(err, "used")
	for _, u := range all {
		if u.Agent == agent && u.Counter == counter && u.Period == string(p) {
			return u
		}
	}
	w.Fatalf("nothing says how much of %q is used up in a %s", counter, p)
	return email.Used{}
}
