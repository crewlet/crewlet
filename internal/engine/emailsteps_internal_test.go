package engine

import (
	"cmp"
	"context"
	"crypto"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/quotedprintable"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/emailwake"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/fleet"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/toolsession"
)

// THE WAY OUT OF AN EMAIL, UNDER TEST. The servers with their loops, the check with its line and
// its session, the book's decisions and the signature are the real ones. A test plays the model,
// the agents and everybody else's mail servers, and may end a server at any change of the book.

// theSentence is what an [email.KindSentence] to an outsider begins with.
const theSentence = "I can't help with this by email."

// wordsIn finds whose words an email has: an agent's in these tests, or the engine's own. An
// agent's have a letter and no number, behind which the check would put a remark of its own.
var wordsIn = regexp.MustCompile(`Answer [A-Z]\.|` + regexp.QuoteMeta(theSentence))

// answerNo is the nth words that an agent writes, from 1 on.
func answerNo(n int) string { return "Answer " + string(rune('A'+n-1)) + "." }

// signingKey is one key for every test that signs, since it takes a moment to make one.
var signingKey = sync.OnceValue(func() crypto.Signer {
	text, err := mailout.NewKey()
	if err != nil {
		panic(err)
	}
	key, err := mailout.ParseKey(text)
	if err != nil {
		panic(err)
	}
	return key
})

// judge is the company's first model. It has a word for each email that it is asked about.
type judge struct {
	mu sync.Mutex
	// says is its word about an email, the n-th time that it is asked, from 1 on. Nil lets each
	// one through.
	says func(words string, n int) string
	// away is why nobody can ask it now.
	away error
	// looks is what happens while it reads an email, for the server that asked.
	looks func(ctx context.Context, words string, asks *life) error

	asked map[string]int  // how often about each email
	let   map[string]bool // whether its last word about it was "send"
	shown []string        // each question, whole
}

// asking is the judge as one server asks it.
type asking struct {
	*judge
	life *life
}

func (asking) Model() string { return "judge" }

func (j asking) Unready(context.Context) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.away
}

func (j asking) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	words, word := wordsIn.FindString(req.Messages[1].Content), string(email.WordSend)
	j.mu.Lock()
	j.asked[words]++
	if j.says != nil {
		word = j.says(words, j.asked[words])
	}
	j.let[words] = word == string(email.WordSend)
	j.shown = append(j.shown, req.Messages[1].Content)
	looks := j.looks
	j.mu.Unlock()
	if looks != nil {
		if err := looks(ctx, words, j.life); err != nil {
			return nil, err
		}
	}
	return (&promptModel{word: word}).Complete(ctx, req)
}

// goes has nobody be able to ask it from now on, or everybody again.
func (j *judge) goes(away error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.away = away
}

// answers has its word about an email be what says has for it, from now on.
func (j *judge) answers(says func(words string, n int) string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.says = says
}

// looksAs has it be so while it reads an email, from now on.
func (j *judge) looksAs(looks func(ctx context.Context, words string, asks *life) error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.looks = looks
}

// since is each question that it was asked since the last call, once all there is to do now is
// done.
func (j *judge) since() (shown []string) {
	synctest.Wait()
	j.mu.Lock()
	defer j.mu.Unlock()
	shown, j.shown = j.shown, nil
	return shown
}

// What another mail server says to an email.
var (
	saidYes        = smtptalk.Result{Outcome: smtptalk.Delivered, Step: smtptalk.StepMessage, Code: 250}
	saidLater      = smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepRcpt, Code: 451, Enhanced: "4.7.1", Text: "Greylisted, come again"}
	saidLaterAtEnd = smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepMessage, Code: 451, Text: "no room"}
	saidNoSuch     = smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepRcpt, Code: 550, Enhanced: "5.1.1", Text: "No such user"}
	saidNever      = smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepMessage, Code: 554, Enhanced: "5.7.1", Text: "Not here"}
	saidNothing    = smtptalk.Result{Outcome: smtptalk.Unsure, Step: smtptalk.StepMessage}
)

// cantLeave is an email that no server can be given as it is.
var cantLeave = smtptalk.Result{Outcome: "unfit"}

// otherServers is everybody else's mail servers. It notes every email that arrives whole.
type otherServers struct {
	judge *judge

	mu sync.Mutex
	// says is what comes of the n-th talk with a domain, from 1 on. Nil takes every email.
	says func(domain string, n int) smtptalk.Result
	// before and behind have a talk with a domain wait, before its last bytes or before the
	// answer to them ([otherServers.hangs]).
	before, behind map[string]chan struct{}

	arrived   map[string]int      // how often, by its words
	unlooked  []string            // what arrived though no model had let it through
	messages  []string            // whole, in their order
	envelopes []smtptalk.Delivery // of each
	talks     map[string]int      // by domain
	now       map[string]int      // the talks at work, by domain
	most      int                 // that there were at once
	crowded   []string            // domains with two at once
}

// way is the way there from one server, for as long as that lives.
type way struct {
	*otherServers
	life *life
}

func (w *way) Try(ctx context.Context, d smtptalk.Delivery, message []byte, ahead func(context.Context) error) (smtptalk.Result, error) {
	domain := d.To.Domain()
	w.mu.Lock()
	w.talks[domain]++
	if w.now[domain]++; w.now[domain] > 1 {
		w.crowded = append(w.crowded, domain)
	}
	atWork := 0
	for _, n := range w.now {
		atWork += n
	}
	w.most = max(w.most, atWork)
	said, before, behind := saidYes, w.before[domain], w.behind[domain]
	if w.says != nil {
		said = w.says(domain, w.talks[domain])
	}
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.now[domain]--
	}()
	if said == cantLeave {
		return smtptalk.Result{}, fmt.Errorf("a line is too long: %w", smtptalk.ErrUnfit)
	}
	if !waits(ctx, before) {
		return smtptalk.Result{}, ctx.Err()
	}
	if said.Step != smtptalk.StepMessage {
		return said, nil // before it saw a word of the email
	}
	if err := ahead(ctx); err != nil {
		return smtptalk.Result{}, err
	}
	if !w.life.lives() {
		return smtptalk.Result{}, errKilled
	}
	if said.Outcome != smtptalk.Later {
		w.arrives(d, string(message))
	}
	if !waits(ctx, behind) {
		return saidNothing, nil
	}
	return said, nil
}

// waits is whether on was closed before ctx was over. Nil is not waited for.
func waits(ctx context.Context, on chan struct{}) bool {
	if on == nil {
		return true
	}
	select {
	case <-on:
		return true
	case <-ctx.Done():
		return false
	}
}

func (o *otherServers) arrives(d smtptalk.Delivery, message string) {
	words := wordsIn.FindString(message)
	o.judge.mu.Lock()
	let := o.judge.let[words]
	o.judge.mu.Unlock()
	o.mu.Lock()
	defer o.mu.Unlock()
	o.arrived[words]++
	o.messages, o.envelopes = append(o.messages, message), append(o.envelopes, d)
	if words == "" || words != theSentence && !let {
		o.unlooked = append(o.unlooked, words)
	}
}

// has is how often an email with these words has arrived, once all there is to do now is done.
func (o *otherServers) has(words string) int {
	synctest.Wait()
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.arrived[words]
}

// hangs has every talk with a domain wait from now on, in where, and goesOn ends that.
func (o *otherServers) hangs(where map[string]chan struct{}, domain string) (goesOn func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	until := make(chan struct{})
	where[domain] = until
	return func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		delete(where, domain)
		close(until)
	}
}

// answers has every later talk come to what says has for it.
func (o *otherServers) answers(says func(domain string, n int) smtptalk.Result) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.says = says
}

// errKilled is what a server that was killed gets of everything.
var errKilled = errors.New("this server is gone")

// life is one server's.
type life struct {
	mu   sync.Mutex
	over bool
	ends func() // with it
}

func (l *life) lives() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.over
}

func (l *life) kill() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.over = true
	l.ends()
}

// change is one change of the book as a server makes it: the nth of its verb, from 0 on, on an
// email of that side that stood so.
type change struct {
	by   book.Verb
	of   string // "ours", "theirs" or "sentence"
	from email.State
	nth  int
	// stands is a server that is killed just after its change was written, and never hears so.
	// Otherwise it is killed just before.
	stands bool
}

// bookChanges are those of all servers over one book, one after another. One of them ends the
// server that makes it, if its test says which.
type bookChanges struct {
	*sharedBook
	mu     sync.Mutex
	away   bool   // whether nothing can be written down now
	gone   string // the words of an email that nobody can read any more, "" for none
	made   []change
	moves  int                 // that there were
	arrows map[book.Arrow]bool // that were taken, without their Why
	claims map[uuid.UUID]*life // the server at work on each email that is claimed
	ends   *change
	ended  bool
}

func (c *bookChanges) rows(ctx context.Context) map[uuid.UUID]email.Message {
	all, _, err := c.Book.List(context.WithoutCancel(ctx), email.Filter{})
	if err != nil {
		panic(err)
	}
	rows := map[uuid.UUID]email.Message{}
	for _, m := range all {
		rows[m.ID] = m
	}
	return rows
}

// mortal is the book as one server reaches it, for as long as that lives.
type mortal struct {
	*bookChanges
	life *life
}

func (m *mortal) Due(ctx context.Context, r email.Ripe) ([]email.Message, error) {
	if !m.life.lives() {
		return nil, errKilled
	}
	return m.sharedBook.Due(ctx, r)
}

func (m *mortal) Body(ctx context.Context, id uuid.UUID) (email.Body, error) {
	if !m.life.lives() {
		return email.Body{}, errKilled
	}
	body, err := m.sharedBook.Body(ctx, id)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gone != "" && body.Text == m.gone {
		return email.Body{}, emaildomain.ErrUnreadable
	}
	return body, err
}

func (m *mortal) Claim(ctx context.Context, seen email.Message, by string) (got email.Message, err error) {
	err = m.write(ctx, book.VerbClaim, seen.ID, by, func() (err error) {
		got, err = m.Book.Claim(ctx, seen, by)
		return err
	})
	return got, err
}

func (m *mortal) Ahead(ctx context.Context, id uuid.UUID, by string) error {
	return m.write(ctx, book.VerbAhead, id, by, func() error { return m.Book.Ahead(ctx, id, by) })
}

func (m *mortal) End(ctx context.Context, id uuid.UUID, by string, o email.Outcome) error {
	return m.write(ctx, book.VerbEnd, id, by, func() error { return m.Book.End(ctx, id, by, o) })
}

// write is one change, with nobody else at the book.
func (m *mortal) write(ctx context.Context, verb book.Verb, id uuid.UUID, by string, write func() error) error {
	c := m.bookChanges
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case !m.life.lives():
		return errKilled
	case ctx.Err() != nil:
		return ctx.Err()
	case c.away:
		return errors.New("the log is away")
	}
	before := c.rows(ctx)
	was, there := before[id]
	at := change{by: verb, of: "theirs", from: was.State}
	switch {
	case was.Kind == email.KindSentence:
		at.of = "sentence"
	case was.Out:
		at.of = "ours"
	}
	for _, made := range c.made {
		if made.by == at.by && made.of == at.of && made.from == at.from {
			at.nth++
		}
	}
	due := !was.Due.IsZero() && !was.Due.After(c.now()) //fixedwait:stated against the book's own clock, which a test sets
	// A STEP is what was due, or what a claim goes on with. Two servers that wake one agent at
	// once both say so, and the word of the later one moves nothing.
	step := there && (due || by != "" && verb != book.VerbClaim)
	if step && c.dies(at, m.life) {
		return errKilled
	}
	err := write()
	switch {
	case verb == book.VerbClaim && err == nil:
		c.claims[id] = m.life
	case verb == book.VerbEnd:
		delete(c.claims, id)
	}
	after := c.rows(ctx)
	moved := err == nil
	for id, is := range after {
		if old := before[id]; old.State != is.State {
			c.arrows[book.Arrow{From: old.State, To: is.State, By: verb}] = true
			moved = true
		}
	}
	for id, old := range before {
		if _, stays := after[id]; !stays {
			c.arrows[book.Arrow{From: old.State, By: verb}] = true
			moved = true
		}
	}
	if err == nil && after[id].State == was.State {
		c.arrows[book.Arrow{From: was.State, To: was.State, By: verb}] = true
	}
	if !moved {
		return err
	}
	c.moves++
	c.moved()
	if !step {
		return err
	}
	c.made = append(c.made, at)
	if at.stands = true; c.dies(at, m.life) {
		return errKilled
	}
	return err
}

// goes has nothing be written down from now on, or everything again.
func (c *bookChanges) goes(away bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.away = away
}

// wipes has nobody read the email with these words any more.
func (c *bookChanges) wipes(words string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gone = words
}

// since is the changes that were made since the last call, once all there is to do now is done.
func (c *bookChanges) since() (made []change) {
	synctest.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	made, c.made = c.made, nil
	return made
}

// next is when the first email is due that is not yet, by the book's clock, how many changes
// there were until now, and whether a server that lives is in the middle of a step.
func (c *bookChanges) next() (due time.Time, moves int, atWork bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, m := range c.rows(context.Background()) {
		if l := c.claims[id]; l != nil && l.lives() {
			atWork = true
		}
		if m.Due.After(c.now()) && (due.IsZero() || m.Due.Before(due)) { //fixedwait:stated against the book's own clock, which a test sets
			due = m.Due
		}
	}
	return due, c.moves, atWork
}

// dies ends the server that makes at, where that is the change it is to end at.
func (c *bookChanges) dies(at change, l *life) bool {
	if c.ends == nil || c.ended || *c.ends != at {
		return false
	}
	c.ended = true
	l.kill()
	return true
}

// wayOut is a company's way out.
type wayOut struct {
	*testing.T
	fleet   *coordmem.Fleet
	shared  *sharedBook
	changes *bookChanges
	judge   *judge
	outside *otherServers
	address *scriptedTest // whether each server's address fits
	stop    coord.EmailStop
	servers []*mailLoop
	moves   int // the changes of the book until the last minute began

	agents map[uuid.UUID]bool       // the wakes that a turn has worked
	theirs map[uuid.UUID]uuid.UUID  // by thread, the email that an agent answers there
	told   []emailwake.Request      // what became of an agent's own emails, as it was told
	wrote  map[uuid.UUID]email.Kind // each email that an agent wrote
}

// wayOutOf is the way out of a company with a mail server for each of nodes.
func wayOutOf(t *testing.T, nodes ...string) *wayOut {
	t.Helper()
	w := &wayOut{T: t, fleet: coordmem.NewFleet(), shared: newSharedBook(), address: &scriptedTest{answer: coord.MailYes},
		judge:  &judge{asked: map[string]int{}, let: map[string]bool{}},
		agents: map[uuid.UUID]bool{}, theirs: map[uuid.UUID]uuid.UUID{}, wrote: map[uuid.UUID]email.Kind{}}
	w.changes = &bookChanges{sharedBook: w.shared, arrows: map[book.Arrow]bool{}, claims: map[uuid.UUID]*life{}}
	w.outside = &otherServers{judge: w.judge, arrived: map[string]int{}, talks: map[string]int{}, now: map[string]int{},
		before: map[string]chan struct{}{}, behind: map[string]chan struct{}{}}
	for _, node := range nodes {
		w.starts(node)
	}
	return w
}

// starts starts one more server, once ready has had it.
func (w *wayOut) starts(node string, ready ...func(e *Engine)) *mailLoop {
	w.Helper()
	var e *Engine
	s := loopOf(w.T, w.fleet, w.shared, node, func(b allEmails) []emailLane { return e.emailLanes(b) }, func(of *Engine) {
		e = of
		l := &life{ends: func() { e.backends.Queue.(*handedOver).refuse(true) }}
		e.email.book, e.email.road = &mortal{bookChanges: w.changes, life: l}, &way{otherServers: w.outside, life: l}
		e.email.signing.key = signingKey()
		address := w.address.test(emailAddressTest, false, false)
		address.where, address.sends = emailWhereServer, true
		e.email.tests = append(e.email.tests, address)
		e.email.workers = append(e.email.workers, e.emailAsker(address))
		asksModels(w.T, e, map[string]llm.Provider{"big": asking{judge: w.judge, life: l}, "other": plays()})
		for _, of := range ready {
			of(e)
		}
	})
	w.servers = append(w.servers, s)
	return s
}

// asksModels has the checks on e's node ask models, each by the name of its entry.
func asksModels(t *testing.T, e *Engine, models map[string]llm.Provider) {
	t.Helper()
	host, err := toolsession.NewHost()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close() })
	e.refusals, e.sessions, e.ledger = newRefusalLatch(), host, fleet.NewLedger(e.now)
	c := e.Company()
	var entries []phase.Entry
	for key := range c.Config.Providers.LLM {
		entries = append(entries, phase.Entry{Key: key, Provider: &llmtest.Script{}})
	}
	if c.Models, err = phase.NewFleetRegistry(entries, c.Config.Providers.PhaseModels().Fleets,
		phase.Balance{Ledger: e.ledger, Signals: func(string) fleet.Signals { return fleet.Signals{Kind: fleet.KindAPI} }}); err != nil {
		t.Fatal(err)
	}
	c.Checkers = models
}

// finishedEmail is an email of an agent's as whoever saves it composes it.
func finishedEmail(words string) email.Body {
	return email.Body{Text: words, Order: "Answer them.", Bytes: []byte("From: Maya <maya@agents.example.com>\r\nSubject: Plan B\r\n\r\n" + words + "\r\n")}
}

// writes has an agent write d with new words, and is its id and these words.
func (w *wayOut) writes(d email.Draft) (uuid.UUID, string) {
	w.Helper()
	words := answerNo(len(w.wrote) + 1)
	d.ID, d.Body = uuid.Must(uuid.NewV7()), finishedEmail(words)
	got, err := w.shared.Write(w.Context(), d)
	if err != nil || got.State != email.StateChecking {
		w.Fatalf("an email of %s is %q for %q, with room for it %+v: %v", d.Agent, got.State, got.Reason, got.Room, err)
	}
	w.wrote[got.ID] = email.KindAnswer
	w.shared.moved()
	return got.ID, words
}

// answers has the agent of the email in answer it.
func (w *wayOut) answers(in uuid.UUID) (uuid.UUID, string) {
	w.Helper()
	m := w.servers[0].message(in)
	return w.writes(email.Draft{Thread: m.Thread, Answers: m.ID, Agent: m.Agent})
}

// toDana has maya write to a colleague who has not asked, whom nothing is promised to.
func (w *wayOut) toDana(domain string) (uuid.UUID, string) {
	w.Helper()
	address, err := mailtext.ParseAddress("dana@" + domain)
	if err != nil {
		w.Fatal(err)
	}
	return w.writes(email.Draft{Agent: "maya", Subject: fmt.Sprintf("Plan %d", len(w.wrote)),
		To: email.Party{Who: email.WhoPerson, Seat: "dana", Address: address}})
}

// turns plays the agents until now: each answers what it was woken with, once, and finds other
// words where the check wants them. No turn starts for a wake that stands no longer, as
// [Engine.standingEmails] has it.
func (w *wayOut) turns() {
	w.Helper()
	for _, s := range w.servers {
		woken, _ := s.since()
		for _, r := range woken {
			id := emailwake.WakeID(r)
			m, there := w.changes.rows(w.Context())[r.Email]
			if w.agents[id] || !there || !(emailwake.About{State: r.State, Rewrites: r.Rewrites}).Stands(m) {
				continue
			}
			w.agents[id] = true
			switch r.State {
			case email.StateAccepted:
				w.theirs[r.Thread] = r.Email
				w.answers(r.Email)
			case email.StateRewrite:
				w.writes(email.Draft{Thread: r.Thread, Answers: w.theirs[r.Thread], Agent: r.Agent})
			default:
				w.told = append(w.told, r)
			}
		}
	}
	synctest.Wait()
}

// comesToRest plays the agents until every email rests, and has each happen before each minute.
//
//fixedwait:bubble
func (w *wayOut) comesToRest(each func()) {
	w.Helper()
	for range 500 {
		w.turns()
		if each != nil {
			each()
			synctest.Wait()
		}
		if !slices.ContainsFunc(slices.Collect(maps.Values(w.changes.rows(w.Context()))), func(m email.Message) bool { return !m.Due.IsZero() }) {
			return
		}
		w.minutePasses()
	}
	for _, m := range w.changes.rows(w.Context()) {
		w.Errorf("an email (%s) never rests: it is %q for %q, after %d tries, due %s", m.Kind, m.State, m.Reason, m.Tries, m.Due)
	}
}

// minutePasses lets a minute pass. WHERE NOTHING MOVED IN THE LAST ONE the book's clock goes on
// to the minute before the next email is due, since those between would be the same. Not while a
// step is under way, whose claim it would end.
//
//fixedwait:bubble
func (w *wayOut) minutePasses() {
	synctest.Wait()
	due, moves, atWork := w.changes.next()
	if ahead := due.Add(-2 * time.Minute).Sub(w.shared.now()); !due.IsZero() && moves == w.moves && !atWork && ahead > 0 {
		w.shared.passes(ahead)
	}
	w.moves = moves
	w.sleeps(time.Minute)
}

// bookPasses is the book d later, with two minutes of it for the servers to look at it again.
// What there is to do by now is done before, or it would be dated d later.
//
//fixedwait:bubble
func (w *wayOut) bookPasses(d time.Duration) {
	synctest.Wait()
	w.shared.passes(d - 2*emailEvery)
	w.sleeps(2 * emailEvery)
}

// sleeps lets d pass, and has all be done that there is to do by then.
//
//fixedwait:bubble
func (w *wayOut) sleeps(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// holds is what is so of every way out, whatever happened on it.
func (w *wayOut) holds() {
	w.Helper()
	synctest.Wait()
	w.outside.mu.Lock()
	defer w.outside.mu.Unlock()
	if len(w.outside.unlooked) > 0 {
		w.Errorf("emails left that no model had let through: %q", w.outside.unlooked)
	}
	if len(w.outside.crowded) > 0 && len(w.servers) == 1 {
		w.Errorf("two emails were on their way to one domain at once: %q", w.outside.crowded)
	}
}

// deathCase is one way out, from an email that comes in to where the agent's own rests.
type deathCase struct {
	says    func(words string, n int) string
	answers func(domain string, n int) smtptalk.Result
	// held is that no email can leave until each has it so.
	held bool
	// begins is what an agent writes, and the email that it is about. Nil is an answer to one
	// that came in.
	begins func(w *wayOut)
	// each is what else happens, looked at before each minute.
	each func(w *wayOut)
	// ends is where the agent's email comes to rest, empty for one that is in the book no more,
	// and ours and sentence are how often it and the fixed sentence arrive.
	ends           email.State
	ours, sentence int
}

// playedOut is c on two servers until every email rests. The one that makes the change at ends
// ends with it.
//
//fixedwait:bubble
func (c deathCase) playedOut(t *testing.T, ends *change) *wayOut {
	t.Helper()
	w := wayOutOf(t, "node-a", "node-b")
	w.changes.mu.Lock()
	w.changes.ends = ends
	w.changes.mu.Unlock()
	w.judge.answers(c.says)
	w.outside.answers(c.answers)
	if c.held {
		w.address.says(coord.MailNo)
		w.sleeps(emailAgain)
	}
	if c.begins != nil {
		c.begins(w)
	} else {
		w.servers[0].takes(email.WhoOutsider, "maya")
	}
	each := func() {}
	if c.each != nil {
		each = func() { c.each(w) }
	}
	w.comesToRest(each)
	return w
}

// holds is c having come to its end, though a server ended at ends.
//
// ONE MORE COPY MAY ARRIVE, AND ONLY WHERE THE DEATH LEAVES IT OPEN whether the first did: behind
// its last bytes, and before what came of it is written down.
func (c deathCase) holds(w *wayOut, ends *change) {
	w.Helper()
	w.holds()
	if ends != nil && !w.changes.ended {
		w.Errorf("no server came to %+v, so this shows nothing", *ends)
	}
	state, mails := email.State(""), 0
	for _, m := range w.changes.rows(w.Context()) {
		if m.Out && m.Kind != email.KindSentence {
			state, mails = m.State, mails+1
		}
	}
	if state != c.ends || mails > 1 {
		w.Errorf("the agent's email ends as %q, want %q", state, c.ends)
	}
	ours, sentences := 0, w.outside.arrived[theSentence]
	for words, n := range w.outside.arrived {
		if words != theSentence {
			ours += n
		}
	}
	open := func(of string) bool {
		return ends != nil && ends.of == of && ends.by == book.VerbEnd && ends.from == email.StateWaiting && !ends.stands
	}
	for of, n := range map[string]struct{ got, want int }{"ours": {ours, c.ours}, "sentence": {sentences, c.sentence}} {
		least, most := min(n.want, 1), n.want
		if ends == nil {
			least = n.want
		}
		if open(of) && n.want > 0 {
			most = 2 // and never a third
		}
		if n.got < least || n.got > most {
			w.Errorf("%s arrived %d times, want %d to %d", of, n.got, least, most)
		}
	}
}

// once runs do at the first call for which when holds, and bothOf runs each of all.
func once(when func(w *wayOut) bool, do func(w *wayOut)) func(w *wayOut) {
	done := false
	return func(w *wayOut) {
		if !done && when(w) {
			done = true
			do(w)
		}
	}
}

func bothOf(all ...func(w *wayOut)) func(w *wayOut) {
	return func(w *wayOut) {
		for _, do := range all {
			do(w)
		}
	}
}

// stands is whether an email is in state that no server has tried yet, the engine's own sentence
// or else the agent's.
func stands(sentence bool, state email.State) func(w *wayOut) bool {
	return func(w *wayOut) bool {
		for _, m := range w.changes.rows(w.Context()) {
			if m.Out && (m.Kind == email.KindSentence) == sentence && m.State == state && m.Tries == 0 {
				return true
			}
		}
		return false
	}
}

// always is one answer to every talk, and inTurn each of all in turn, the last one from then on.
func always(said smtptalk.Result) func(string, int) smtptalk.Result { return inTurn(said) }

func inTurn(all ...smtptalk.Result) func(string, int) smtptalk.Result {
	return func(_ string, n int) smtptalk.Result { return all[min(n, len(all))-1] }
}

// deathCases is every way that an email of an agent's can go. Between them they take every step
// of the book's table that these two lanes do.
func deathCases() map[string]deathCase {
	changesDomain := func(w *wayOut) { w.shared.moves("agents.example.net") }
	agentGoes := func(w *wayOut) {
		if _, err := w.shared.Delete(w.Context(), email.Filter{Agent: "maya"}); err != nil {
			w.Fatal(err)
		}
	}
	aDayLater := func(w *wayOut) { w.shared.passes(25 * time.Hour) }
	unasked := func(w *wayOut) {
		w.judge.goes(errors.New("signed out"))
		w.servers[0].takes(email.WhoOutsider, "maya")
	}
	canAsk := func(w *wayOut) { w.judge.goes(nil) }
	fits := func(w *wayOut) { w.address.says(coord.MailYes) }
	all := map[string]deathCase{
		"it is let through and taken": {ends: email.StateDelivered, ours: 1},
		"the check has no word at first": {ends: email.StateDelivered, ours: 1, says: func(_ string, n int) string {
			if n == 1 {
				return "nothing it was offered"
			}
			return "send"
		}},
		"the check wants other words": {ends: email.StateDelivered, ours: 1, says: func(words string, _ int) string {
			if words == "Answer A." {
				return string(email.WordRewriteSecret)
			}
			return "send"
		}},
		"the check stops it":      {ends: email.StateStopped, sentence: 1, says: func(string, int) string { return "stop" }},
		"the other side is slow":  {ends: email.StateDelivered, ours: 1, answers: inTurn(saidLater, saidLaterAtEnd, saidYes)},
		"nobody has that address": {ends: email.StateUndelivered, answers: always(saidNoSuch)},
		"no answer comes, twice":  {ends: email.StateUnsure, ours: 2, answers: always(saidNothing)},
		"it is tried for days":    {ends: email.StateUndelivered, answers: always(saidLater)},
		"the sentence is faster than its check": {ends: email.StateDropped, sentence: 1, begins: unasked,
			each: bothOf(once(stands(false, email.StateChecking), aDayLater), once(stands(true, email.StateWaiting), canAsk))},
		"its word is a day old before it can go": {ends: email.StateDelivered, ours: 1, held: true,
			begins: func(w *wayOut) { w.toDana("client-1.example") },
			each: once(stands(false, email.StateWaiting), func(w *wayOut) {
				aDayLater(w)
				fits(w)
			})},
		"its agent goes, and then the check stops it": {sentence: 1, says: func(string, int) string { return "stop" }, begins: unasked,
			each: once(stands(false, email.StateChecking), func(w *wayOut) {
				agentGoes(w)
				canAsk(w)
			})},
	}
	// ONE STEP AFTER THE OTHER, or the two lanes would race for it, and each run would be another.
	all["the sentence is faster than its delivery"] = deathCase{ends: email.StateDropped, sentence: 1, held: true,
		each: bothOf(once(stands(false, email.StateWaiting), aDayLater), once(stands(true, email.StateWaiting), fits))}
	for name, c := range map[string]struct {
		deathCase
		then func(w *wayOut)
	}{
		"the domain changes": {deathCase{ends: email.StateDropped, sentence: 1}, changesDomain},
		"its agent goes":     {deathCase{ours: 1}, agentGoes},
		"its agent goes, and the domain changes": {deathCase{sentence: 1}, func(w *wayOut) {
			agentGoes(w)
			changesDomain(w)
		}},
	} {
		c.held, c.each = true, once(stands(false, email.StateWaiting), func(w *wayOut) {
			c.then(w)
			fits(w)
		})
		all[name] = c.deathCase
	}
	return all
}

// EVERY STEP SURVIVES THE DEATH OF THE SERVER THAT TAKES IT, at every arrow of the book's table
// that a server of these lanes can take: just before its change is written and just after. The
// other server goes on, and all comes to the end that it has without a death. Nothing is lost,
// nothing leaves that no model let through, and a second copy arrives only where the last bytes
// were out and nobody wrote down what came of them.
//
// Mutation: write no claim, let one hold for ever, send before the book was asked whether the
// last bytes may go, or end a step that nobody claimed.
func TestEveryStepSurvivesADeath(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	taken := map[book.Arrow]bool{}
	// One group, so that every case is over before the arrows are counted.
	t.Run("case", func(t *testing.T) {
		for name := range deathCases() {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				// run plays the case anew, and is the changes that it came to.
				run := func(ends *change) (made []change) {
					synctest.Test(t, func(t *testing.T) {
						c := deathCases()[name]
						w := c.playedOut(t, ends)
						c.holds(w, ends)
						made = w.changes.made
						mu.Lock()
						defer mu.Unlock()
						maps.Copy(taken, w.changes.arrows)
					})
					if t.Failed() {
						t.Fatalf("with a death at %+v", ends)
					}
					return made
				}
				made := run(nil)
				for i, at := range made {
					same := func(o change) bool { return o.by == at.by && o.of == at.of && o.from == at.from }
					if at.nth > 0 && slices.ContainsFunc(made[i+1:], same) {
						continue // Neither the first nor the last of its kind.
					}
					for _, stands := range []bool{false, true} {
						at.stands = stands
						run(&at)
					}
				}
			})
		}
	})
	// These two take the deaths of several servers, one after another.
	alone := []book.Arrow{{From: email.StateChecking, To: email.StateStopped, By: book.VerbClaim}, {From: email.StateChecking, By: book.VerbClaim}}
	for _, a := range book.Arrows() {
		a.Why = ""
		ours := (a.From == email.StateChecking || a.From == email.StateWaiting) && slices.Contains([]book.Verb{book.VerbClaim, book.VerbAhead, book.VerbEnd}, a.By)
		if ours && !taken[a] && !slices.Contains(alone, a) {
			t.Errorf("no case took the arrow from %q to %q by %s", a.From, a.To, a.By)
		}
	}
}

// A DRAFT THAT ENDS EVERY SERVER WHICH CHECKS IT COMES TO REST: the fifth claim in a row that
// nobody ended stops it, whether the servers died of it, a step of theirs broke, or none of them
// can read what it says. Whoever waited for it gets the fixed sentence. The other emails go their
// way meanwhile.
//
// Mutation: write down how a step ended that broke off or could read nothing, or claim without a
// count.
func TestADraftThatEndsTheEngineIsStopped(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		breaks  func(ctx context.Context, asks *life) error
		gone    string // the words of an email whose file is gone
		leaves  bool   // its agent is gone by then
		servers int
		asked   int // how often the model is shown the draft
	}{
		"each server dies":             {servers: 5, asked: 4, breaks: func(_ context.Context, asks *life) error { asks.kill(); return errKilled }},
		"each step breaks":             {servers: 1, asked: 4, breaks: func(context.Context, *life) error { panic("a model's program answers nonsense") }},
		"nobody can read it":           {servers: 1, gone: "Answer A."},
		"its agent has gone meanwhile": {servers: 1, asked: 4, leaves: true, breaks: func(context.Context, *life) error { panic("nonsense") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := wayOutOf(t, "node-a")
				w.changes.wipes(c.gone)
				w.judge.looksAs(func(ctx context.Context, words string, asks *life) error {
					if words == "Answer A." {
						return c.breaks(ctx, asks)
					}
					return nil
				})
				w.servers[0].takes(email.WhoOutsider, "maya")
				w.turns()
				if c.leaves {
					if _, err := w.shared.Delete(t.Context(), email.Filter{Agent: "maya"}); err != nil {
						t.Fatal(err)
					}
				}
				for i := 1; i < c.servers; i++ {
					w.starts(fmt.Sprintf("node-%d", i))
					w.sleeps(6 * time.Minute) // The claim of the one before is over.
				}
				_, other := w.toDana("client-9.example")
				if n := w.outside.has(other); c.servers == 1 && n != 1 {
					t.Errorf("beside a draft that breaks the check, another email arrived %d times", n)
				}
				w.comesToRest(nil)
				w.holds()
				if asked := w.judge.asked["Answer A."]; asked != c.asked {
					t.Errorf("the model was shown the draft %d times, want %d", asked, c.asked)
				}
				if ours, sentences := w.outside.has("Answer A."), w.outside.has(theSentence); ours != 0 || sentences != 1 {
					t.Errorf("the draft arrived %d times and the sentence %d times", ours, sentences)
				}
				for id := range w.wrote {
					m, there := w.changes.rows(w.Context())[id]
					if m.Party.Seat == "dana" {
						continue
					}
					if there == c.leaves || there && (m.State != email.StateStopped || m.Reason != book.ReasonBroken) {
						t.Errorf("the draft is %q for %q, there: %t", m.State, m.Reason, there)
					}
				}
			})
		})
	}
}

// NOTHING OF AN AGENT'S LEAVES THAT NO MODEL LET THROUGH: not while the model can't be asked,
// not where it gives none of its words, and new words are asked about anew. As long as nobody
// can ask it no check is claimed, so that none counts against an email. The engine's own
// sentence needs no word.
//
// Mutation: deliver what waits for its check, take a check without a word for a yes, claim
// one while the model is away, or have the sentence checked.
func TestNothingLeavesUnchecked(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t, "node-a")
		w.judge.goes(errors.New("signed out"))
		w.judge.answers(func(words string, _ int) string {
			return cmp.Or(map[string]string{"Answer B.": "stop", "Answer C.": "nothing it was offered",
				"Answer D.": string(email.WordRewriteSecret), "Answer E.": "stop"}[words], "send")
		})
		var ids []uuid.UUID
		for i := range 4 {
			id, _ := w.toDana(fmt.Sprintf("client-%d.example", i+1))
			ids = append(ids, id)
		}
		w.answers(w.servers[0].takes(email.WhoOutsider, "ben"))
		w.servers[0].since()
		w.changes.since()
		w.bookPasses(3 * time.Hour)
		claimed := func(c change) bool { return c.of == "ours" }
		if made, shown := w.changes.since(), w.judge.since(); slices.ContainsFunc(made, claimed) || len(shown)+len(w.outside.arrived) > 0 {
			t.Errorf("while the model can't be asked: %+v, %d questions, and %v arrived", made, len(shown), w.outside.arrived)
		}
		w.judge.goes(nil)
		w.sleeps(20 * time.Minute)
		if got := w.outside.arrived; !maps.Equal(got, map[string]int{"Answer A.": 1, theSentence: 1}) {
			t.Errorf("%v arrived, want the one that the model let through, and the sentence in place of the answer it stopped", got)
		}
		for i, want := range []email.State{email.StateDelivered, email.StateStopped, email.StateStopped, email.StateRewrite} {
			if m := w.servers[0].message(ids[i]); m.State != want {
				t.Errorf("email %d is %q for %q, want %q", i+1, m.State, m.Reason, want)
			}
		}
		if n := w.judge.asked["Answer C."]; n != 3 {
			t.Errorf("an email that got no word was asked about %d times, want 3", n)
		}
		m := w.servers[0].message(ids[3])
		w.judge.since()
		_, words := w.writes(email.Draft{Agent: "maya", Subject: m.Subject, To: m.Party})
		if shown := w.judge.since(); len(shown) != 1 || !strings.Contains(shown[0], words) || w.outside.has(words) != 1 {
			t.Errorf("the other words were asked about %d times, and arrived %d times", len(shown), w.outside.has(words))
		}
		w.holds()
	})
}

// A SLOW RECEIVER HOLDS UP NOBODY ELSE. A server delivers eight emails at once and one to a
// domain, so what else waits for a slow one stays behind it alone. At most four of the eight are
// to domains that never took an email of ours: any number of those can hang, and one that
// did gets its email at once. Four slow ones that did are no reason to keep a new one out. A
// talk that hangs is ended after a quarter of an hour.
//
// Mutation: deliver two to one domain, count no domain as new, count one that did take an
// email as new, or let a try go on for ever.
func TestASlowReceiverHoldsUpNobodyElse(t *testing.T) {
	t.Parallel()
	// hangs writes an email to each of n domains, from the from-th on, whose servers hang. goesOn
	// has the first one take its email.
	hangs := func(w *wayOut, kind string, from, n int) (goesOn func()) {
		for i := range n {
			domain := fmt.Sprintf("%s-%d.example", kind, from+i)
			ends := w.outside.hangs(w.outside.before, domain)
			if goesOn == nil {
				goesOn = ends
			}
			w.toDana(domain)
		}
		synctest.Wait()
		return goesOn
	}
	atWork := func(w *wayOut) (busy []string) {
		synctest.Wait()
		w.outside.mu.Lock()
		defer w.outside.mu.Unlock()
		for domain, n := range w.outside.now {
			if n > 0 {
				busy = append(busy, domain)
			}
		}
		slices.Sort(busy)
		return busy
	}
	knows := func(w *wayOut, kind string, n int) {
		for i := range n {
			if _, words := w.toDana(fmt.Sprintf("%s-%d.example", kind, i+1)); w.outside.has(words) != 1 {
				w.Fatalf("the first email to %s-%d never arrived", kind, i+1)
			}
		}
	}
	t.Run("new ones hang", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := wayOutOf(t, "node-a")
			knows(w, "known", 1)
			hangs(w, "new", 1, 6)
			first := atWork(w)
			if len(first) != 4 {
				t.Errorf("%q are at work, want four new domains", first)
			}
			if _, words := w.toDana("known-1.example"); w.outside.has(words) != 1 {
				t.Error("beside four new domains that hang nothing gets to one that took an email before")
			}
			_, answer := w.answers(w.servers[0].takes(email.WhoOutsider, "ben"))
			if n := len(w.judge.since()); n != 9 {
				t.Errorf("%d emails were checked, want all nine: a slow delivery holds up no check", n)
			}
			if w.outside.has(answer) != 0 {
				t.Error("beside four new domains that hang a fifth one got its email")
			}
			w.sleeps(emailTryTime + time.Second)
			again := func(domain string) bool { return slices.Contains(first, domain) }
			if busy := atWork(w); len(busy) != 2 || slices.ContainsFunc(busy, again) || w.outside.has(answer) != 1 {
				t.Errorf("a quarter of an hour later %q are at work and the answer arrived %d times, want the two new ones that waited, and once",
					busy, w.outside.has(answer))
			}
			w.holds()
		})
	})
	t.Run("known ones hang", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := wayOutOf(t, "node-a")
			knows(w, "known", 9)
			goesOn := hangs(w, "known", 1, 4)
			if _, words := w.toDana("new-1.example"); w.outside.has(words) != 1 {
				t.Error("beside four known domains that hang nothing gets to a new one")
			}
			_, second := w.toDana("known-1.example")
			w.sleeps(emailEvery)
			if n := w.outside.has(second); n != 0 {
				t.Error("a second email went to a domain that still has the first one in hand")
			}
			goesOn()
			if n := w.outside.has(second); n != 1 {
				t.Errorf("once the first one was over the second arrived %d times", n)
			}
			hangs(w, "known", 4, 6)
			w.sleeps(emailEvery)
			if busy := atWork(w); len(busy) != emailDeliveries || w.outside.most != emailDeliveries {
				t.Errorf("%q are at work, and there were %d at once, want eight", busy, w.outside.most)
			}
			w.holds()
		})
	})
}

// AS MANY EMAILS ARE CHECKED AT ONCE AS THE MODEL HAS SLOTS. One more would wait in its line on
// a claim that runs out, and five such claims stop an email that no model has looked at.
//
// Mutation: claim whatever is due, or one after another.
func TestAsManyAreCheckedAtOnceAsTheModelHasSlots(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t)
		w.starts("node-a", func(e *Engine) {
			entries := e.Company().Config.Providers.LLM
			big := entries["big"]
			big.MaxConcurrent = 2
			entries["big"] = big
		})
		read := make(chan struct{})
		w.judge.looksAs(func(ctx context.Context, _ string, _ *life) error {
			waits(ctx, read)
			return ctx.Err()
		})
		for i := range 5 {
			w.toDana(fmt.Sprintf("client-%d.example", i+1))
		}
		if claims, asked := len(w.changes.since()), len(w.judge.since()); claims != 2 || asked != 2 {
			t.Errorf("of five emails %d are claimed and the model has %d in hand, want two and two", claims, asked)
		}
		close(read)
		synctest.Wait()
		if n := len(w.outside.arrived); n != 5 {
			t.Errorf("once the model goes on %d emails arrive, want five", n)
		}
		w.holds()
	})
}

// NO STEP OUTLASTS ITS CLAIM, or a second server takes it meanwhile: the model is asked twice, or
// two copies arrive. A minute is left at least for what two servers' clocks differ by.
//
// Mutation: let a try go on for as long as its claim holds.
func TestNoStepOutlastsItsClaim(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newSharedBook()
		to, err := mailtext.ParseAddress("dana@client.example")
		if err != nil {
			t.Fatal(err)
		}
		d := email.Draft{ID: uuid.Must(uuid.NewV7()), Agent: "maya", Subject: "Plan B",
			To: email.Party{Who: email.WhoPerson, Seat: "dana", Address: to}, Body: finishedEmail(answerNo(1))}
		if _, err := b.Write(t.Context(), d); err != nil {
			t.Fatal(err)
		}
		for _, step := range []struct {
			of    email.State
			lasts time.Duration
		}{{email.StateChecking, emailCheckStep}, {email.StateWaiting, emailTryTime}} {
			m, err := b.Claim(t.Context(), email.Message{ID: d.ID, State: step.of}, "a claim")
			if err != nil {
				t.Fatalf("claim an email that is %q: %v", step.of, err)
			}
			if holds := m.Due.Sub(b.now()); holds < step.lasts+time.Minute {
				t.Errorf("a step of an email that is %q lasts up to %s, and its claim holds for %s", step.of, step.lasts, holds)
			}
			if err := b.End(t.Context(), d.ID, "a claim", email.Outcome{Word: email.WordSend}); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// WHOEVER GETS NO ANSWER HEARS ONE SENTENCE OF THE ENGINE'S OWN, in the words that are for them,
// from the agent they wrote to and in the company's name, signed. It has no return address, or
// two programs would answer each other without end. Nobody wrote it, so it is made as it leaves:
// after a change of the domain it is from the new one.
//
// Mutation: sign it for the domain that was written to, give it a return address, or leave a
// part of the company out.
func TestTheFixedSentenceIsMadeAsItLeaves(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t, "node-a")
		s := w.servers[0]
		w.judge.goes(errors.New("signed out"))
		s.takes(email.WhoOutsider, "maya")
		s.takes(email.WhoPerson, "ben")
		synctest.Wait()
		w.shared.moves("agents.example.net")
		settings := &s.e.Company().Config.Email
		settings.Domain, settings.Footer = "agents.example.net", "Acme Inc., 1 Example Street"
		w.bookPasses(25 * time.Hour)
		if len(w.outside.messages) != 2 {
			t.Fatalf("%d emails arrived, want a sentence for each of the two who wrote", len(w.outside.messages))
		}
		for i, message := range w.outside.messages {
			from, words := "maya@agents.example.net", theSentence+" Please contact https://example.com/contact"
			if w.outside.envelopes[i].To.Domain() == "client-2.example" {
				from, words = "ben@agents.example.net", theSentence+" Please ask me in chat."
			}
			head, body, _ := strings.Cut(message, "\r\n\r\n")
			text, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(body)))
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range []string{"DKIM-Signature: ", "d=agents.example.net;", "<" + from + ">", "Auto-Submitted: auto-replied"} {
				if !strings.Contains(head, line) {
					t.Errorf("the sentence of %s has no %q: %s", from, line, head)
				}
			}
			for _, line := range []string{"I am an AI agent of Acme.", words, settings.Footer} {
				if !strings.Contains(string(text), line) {
					t.Errorf("the sentence of %s doesn't say %q: %s", from, line, text)
				}
			}
			if back := w.outside.envelopes[i].From; !back.IsZero() {
				t.Errorf("the sentence of %s can be answered at %s", from, back)
			}
		}
		w.holds()
	})
}

// WHO HAS LEFT THE COMPANY GETS NOTHING MORE THAT WAS WRITTEN FOR A COLLEAGUE, though a model let
// it through: that lets them read what stays inside. The fixed sentence tells nothing, and so it
// reaches them. While nobody can tell whether somebody has left nothing is claimed, and it all
// leaves once somebody can.
//
// Mutation: don't ask, ask after the claim, or hold back the sentence too.
func TestWhoHasLeftGetsNothingMore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t, "node-a")
		s := w.servers[0]
		s.takes(email.WhoPerson, "ben") // whom nobody answers
		w.changes.since()
		s.people.says("", "", errors.New("the accounts can't be read"))
		_, words := w.toDana("client-8.example")
		w.sleeps(10 * time.Minute)
		if made := w.changes.since(); len(made) > 0 || w.outside.has(words) != 0 {
			t.Errorf("while the accounts can't be read: %+v, and it arrived %d times", made, w.outside.has(words))
		}
		s.people.says("account of dana", "dana", nil)
		w.sleeps(2 * emailEvery)
		if n := w.outside.has(words); n != 1 {
			t.Errorf("once the accounts can be read it arrived %d times", n)
		}

		w.address.says(coord.MailNo)
		w.sleeps(emailAgain)
		id, words := w.toDana("client-8.example")
		if m := s.message(id); m.State != email.StateWaiting {
			t.Fatalf("premise: the email is %q, want one that a model let through", m.State)
		}
		s.people.says("", "", nil)
		w.address.says(coord.MailYes)
		w.sleeps(2 * emailEvery)
		if m := s.message(id); m.State != email.StateUndelivered || m.Reason != book.ReasonLeft || w.outside.has(words) != 0 {
			t.Errorf("the email to whoever has left is %q for %q and arrived %d times", m.State, m.Reason, w.outside.has(words))
		}
		w.bookPasses(25 * time.Hour)
		if n := w.outside.has(theSentence); n != 1 {
			t.Errorf("the fixed sentence reached whoever has left %d times", n)
		}
		w.holds()
	})
}

// A SERVER THAT HASN'T READ THE KEY SENDS NOTHING, since what is not signed is taken for spam,
// and claims nothing, since the first claim counts an email as sent. An operator hears why, and
// once the key is read all of it leaves.
//
// Mutation: ask for the key after the claim, or send without one.
func TestAServerWithoutTheKeySendsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t)
		s := w.starts("node-a", func(e *Engine) { e.email.signing.key = nil })
		_, words := w.toDana("client-1.example")
		w.sleeps(32 * time.Minute)
		if got := endsOf(w.changes.since()); got != "checking" || w.outside.has(words) != 0 {
			t.Errorf("without the key steps ended on emails that were %q and it arrived %d times, want the check alone", got, w.outside.has(words))
		}
		if _, detail := s.reads(); !strings.Contains(detail, "1 email(s)") || !strings.Contains(detail, errEmailKeyUnread.Error()) {
			t.Errorf("an operator hears %q", detail)
		}
		func() {
			s.e.email.signing.mu.Lock()
			defer s.e.email.signing.mu.Unlock()
			s.e.email.signing.key = signingKey()
		}()
		w.sleeps(2 * emailEvery)
		if n := w.outside.has(words); n != 1 {
			t.Errorf("minutes after the key was read it arrived %d times", n)
		}
		w.holds()
	})
}

// A WORD OLDER THAN A DAY IS ASKED AGAIN, since what was right yesterday may be wrong today, and
// the new word counts.
//
// Mutation: send on the first word, or take the second one for a formality.
func TestAWordOlderThanADayIsAskedAgain(t *testing.T) {
	t.Parallel()
	for second, want := range map[email.Word]email.State{email.WordSend: email.StateDelivered, email.WordStop: email.StateStopped} {
		t.Run(string(second), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := wayOutOf(t, "node-a")
				w.judge.answers(func(_ string, n int) string {
					if n == 1 {
						return "send"
					}
					return string(second)
				})
				w.address.says(coord.MailNo)
				w.sleeps(emailAgain)
				id, words := w.toDana("client-1.example")
				w.bookPasses(23 * time.Hour)
				if n := len(w.judge.since()); n != 1 {
					t.Errorf("within the day it was checked %d times", n)
				}
				w.bookPasses(time.Hour + time.Minute)
				w.address.says(coord.MailYes)
				w.sleeps(2 * emailEvery)
				if n := len(w.judge.since()); n != 1 {
					t.Errorf("after a day it was checked %d times more, want once", n)
				}
				arrived := 0
				if want == email.StateDelivered {
					arrived = 1
				}
				if m, n := w.servers[0].message(id), w.outside.has(words); m.State != want || n != arrived {
					t.Errorf("with %q as its second word it is %q and arrived %d times", second, m.State, n)
				}
				w.holds()
			})
		})
	}
}

// NOBODY WAITS LONGER THAN A DAY FOR A WORD, whatever keeps the answer: whoever wrote gets the
// fixed sentence within minutes of the day's end and not before, and nothing after it. Email
// that was off at that moment sends it as soon as it is on.
//
// Mutation: have the sentence wait for the check, for the agent, or behind what can't go.
func TestNobodyWaitsLongerThanADay(t *testing.T) {
	t.Parallel()
	const day = book.AnswerWithin
	for name, c := range map[string]struct {
		// before is what is so as the email comes, and after what happens then. mends is what
		// happens two days after it came. Nil is nothing.
		before, after, mends func(w *wayOut)
		held                 bool // whether the address of the server has changed before
		plays                bool // whether its agent answers
	}{
		"its agent writes nothing": {},
		"nobody can ask the model": {plays: true, before: func(w *wayOut) { w.judge.goes(errors.New("signed out")) }},
		"other words are never written": {
			before: func(w *wayOut) { w.judge.answers(func(string, int) string { return string(email.WordRewriteSecret) }) },
			after:  (*wayOut).turns,
		},
		"the address of the server changed": {held: true, plays: true,
			mends: func(w *wayOut) { w.address.says(coord.MailYes) },
		},
		"email goes off": {plays: true,
			after: func(w *wayOut) { w.stop = stopEmailOf(w.T, w.fleet) },
			mends: func(w *wayOut) { liftEmailStop(w.T, w.fleet, w.stop) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := wayOutOf(t, "node-a")
				if c.held {
					w.address.says(coord.MailNo)
					w.sleeps(emailAgain)
				}
				if c.before != nil {
					c.before(w)
				}
				soonest, mended := day, c.mends == nil
				began, took := w.shared.now(), time.Duration(0)
				w.servers[0].takes(email.WhoOutsider, "maya")
				synctest.Wait()
				if c.after != nil {
					c.after(w)
				}
				for w.outside.has(theSentence) == 0 && took < 3*day {
					if !mended && took >= 2*day {
						c.mends(w)
						mended, soonest = true, took
					}
					if c.plays {
						w.turns()
					}
					w.minutePasses()
					took = w.shared.now().Sub(began)
				}
				if took < soonest || took > soonest+4*emailEvery {
					t.Errorf("whoever wrote heard after %s, want %s and a few minutes at most", took, soonest)
				}
				w.judge.goes(nil)
				w.judge.answers(nil)
				w.comesToRest(nil)
				w.holds()
				if got := w.outside.arrived; !maps.Equal(got, map[string]int{theSentence: 1}) {
					t.Errorf("%v arrived, want the sentence alone", got)
				}
			})
		})
	}
}

// ONCE EMAIL IS OFF NO STEP BEGINS, AND ON AGAIN WHAT WAITED MOVES ON, whoever turned it off: an
// administrator, the company's hold, or this server's own end. A check and a delivery whose last
// bytes are not out break off at that moment and wait for nothing once it is on. One whose last
// bytes are out has a minute for the answer, which counts. Where none comes the email may have
// arrived, so it goes once more. What agents write meanwhile is kept.
//
// Mutation: end a delivery behind its last bytes at once, let one before them go on, begin a
// step while email is off, count what was broken off against the email, or write down nothing
// once the minute is over.
func TestOnAgainWhatWaitedMovesOn(t *testing.T) {
	t.Parallel()
	for name, turn := range map[string]func(w *wayOut) (on func()){
		"an administrator stops it": func(w *wayOut) func() {
			stop := stopEmailOf(w.T, w.fleet)
			return func() { liftEmailStop(w.T, w.fleet, stop) }
		},
		"the company is put on hold": func(w *wayOut) func() {
			w.servers[0].e.adoptCompanyHold(w.Context(), billingHold())
			return func() { w.servers[0].e.adoptCompanyHold(w.Context(), nil) }
		},
		"the server is told to end": func(w *wayOut) func() {
			go w.servers[0].e.leaveEmail()
			return func() { w.starts("node-b") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := wayOutOf(t, "node-a")
				noBytes := w.outside.hangs(w.outside.before, "before.example")
				answers := w.outside.hangs(w.outside.behind, "taken.example")
				silence := w.outside.hangs(w.outside.behind, "silent.example")
				ids := map[string]uuid.UUID{}
				for _, domain := range []string{"before.example", "taken.example", "silent.example"} {
					ids[domain], _ = w.toDana(domain)
				}
				synctest.Wait()
				w.judge.looksAs(func(ctx context.Context, _ string, _ *life) error {
					<-ctx.Done()
					return ctx.Err()
				})
				ids["checked.example"], _ = w.toDana("checked.example")
				synctest.Wait()
				w.changes.since()
				w.judge.since()

				on := turn(w)
				w.judge.looksAs(nil)
				synctest.Wait()
				ids["written.example"], _ = w.toDana("written.example")
				w.sleeps(emailStopTime / 2)
				if got := endsOf(w.changes.since()); got != "checking waiting" {
					t.Errorf("as email went off steps ended on emails that were %q, want on the check and on the delivery before its last bytes", got)
				}
				answers()
				synctest.Wait()
				if m := w.servers[0].message(ids["taken.example"]); m.State != email.StateDelivered {
					t.Errorf("a delivery whose answer came half a minute after email went off is %q", m.State)
				}
				w.sleeps(emailStopTime)
				if got := endsOf(w.changes.since()); got != "waiting waiting" {
					t.Errorf("after the minute steps had ended on emails that were %q, want on the two whose last bytes were out", got)
				}
				noBytes()
				silence()
				w.sleeps(2 * emailEvery)
				if made, shown := w.changes.since(), w.judge.since(); len(made)+len(shown) > 0 {
					t.Errorf("while email was off: %+v, and %d checks", made, len(shown))
				}

				on()
				w.sleeps(emailEvery) // No claim that was made before is over by itself yet.
				last := w.servers[len(w.servers)-1]
				for domain, id := range ids {
					want := email.StateDelivered
					if domain == "silent.example" { // It may have arrived, so its next try keeps its pause.
						want = email.StateWaiting
					}
					if m := last.message(id); m.State != want {
						t.Errorf("a minute after email is on again the one to %s is %q for %q, want %q", domain, m.State, m.Reason, want)
					}
				}
				w.bookPasses(time.Hour)
				if m := last.message(ids["silent.example"]); m.State != email.StateDelivered {
					t.Errorf("one that may have arrived is %q an hour later", m.State)
				}
				if want := map[string]int{"Answer A.": 1, "Answer B.": 1, "Answer C.": 2, "Answer D.": 1, "Answer E.": 1}; !maps.Equal(w.outside.arrived, want) {
					t.Errorf("%v arrived, want %v", w.outside.arrived, want)
				}
				w.holds()
			})
		})
	}
}

// endsOf is what the emails were on which made ended a step.
func endsOf(made []change) string {
	var states []string
	for _, c := range made {
		if c.by == book.VerbEnd {
			states = append(states, string(c.from))
		}
	}
	slices.Sort(states)
	return strings.Join(states, " ")
}

// A CHANGED ADDRESS HOLDS BACK SENDING ALONE. A server that the SPF entry doesn't list sends
// nothing, or the other side would take the company's email for a forgery. It goes on to take
// email, to wake agents and to check, and no answer counts as sent. Another server whose address
// fits sends all of it. Mended, this one sends again within minutes. "Can't tell" holds back
// nothing.
//
// Mutation: ask for the address after the claim, shut the door at that no, take "can't tell"
// for one, or ask that test as seldom as those that say yes.
func TestAChangedAddressHoldsBackOnlySending(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t, "node-a")
		a := w.servers[0]
		w.address.says(coord.MailCantTell)
		w.sleeps(emailAgain)
		if _, words := w.toDana("client-1.example"); w.outside.has(words) != 1 {
			t.Error("a server that can't tell whether its address fits sends nothing")
		}
		w.address.says(coord.MailNo)
		w.sleeps(emailAgain)
		in := a.takes(email.WhoOutsider, "maya")
		w.turns()
		w.bookPasses(time.Hour)
		if m := a.message(in); !a.e.emailDoorOpen() || m.State != email.StateHanded || m.AnswerBy.IsZero() {
			t.Errorf("the door is open: %t; the email that came in is %q, and still waited for: %t", a.e.emailDoorOpen(), m.State, !m.AnswerBy.IsZero())
		}
		if n, shown := w.outside.has("Answer B."), len(w.judge.since()); n != 0 || shown != 2 {
			t.Errorf("the answer left %d times and %d emails were checked, want none and both", n, shown)
		}
		w.address.says(coord.MailYes)
		w.sleeps(2 * emailEvery)
		if n := w.outside.has("Answer B."); n != 1 {
			t.Errorf("minutes after its address fits again the answer arrived %d times", n)
		}

		goesOn := w.outside.hangs(w.outside.before, "client-2.example")
		id, words := w.toDana("client-2.example")
		synctest.Wait()
		w.address.says(coord.MailNo)
		time.Sleep(emailEvery / 2)
		a.e.askEmailTest(t.Context(), a.e.email.tests[1])
		goesOn()
		if m := a.message(id); w.outside.has(words) != 0 || m.State != email.StateWaiting || m.Tries != 1 {
			t.Errorf("as the address changed before its last bytes an email arrived %d times and is %q after %d tries", w.outside.has(words), m.State, m.Tries)
		}

		w.address.says(coord.MailNo)
		w.sleeps(emailAgain)
		w.address = &scriptedTest{answer: coord.MailYes}
		w.starts("node-b")
		if _, words := w.toDana("client-1.example"); w.outside.has(words) != 1 {
			t.Error("beside a server whose address changed, one whose address fits sends nothing")
		}
		w.holds()
	})
}

// WHAT THE OTHER SIDE SAYS REACHES NO AGENT AND NO LOG. Their server's answer is a stranger's
// text, so it is kept for the company's people. The agent is told in the engine's own words that
// its email did not arrive, once, also where the answer is one of the words that the book itself
// has for why.
//
// Mutation: hand the reason on as it is, keep only the text of the answer, or log the answer.
func TestTheirWordsReachNoAgent(t *testing.T) {
	logs := captureLogs(t)
	texts := []string{strangers, string(emailwake.WhyDomain), string(emailwake.WhyTried)}
	var woken []emailwake.Request
	var wakes []*events.Event
	var company *Company
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t, "node-a")
		var ids []uuid.UUID
		for i, text := range texts {
			w.outside.answers(always(smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepRcpt, Code: 550, Text: text}))
			id, _ := w.toDana(fmt.Sprintf("client-%d.example", i+1))
			ids = append(ids, id)
			synctest.Wait()
		}
		w.outside.answers(always(smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepMail, Code: 451, Text: strangers}))
		w.toDana("client-9.example")
		w.bookPasses(time.Hour)
		for i, id := range ids {
			if m := w.servers[0].message(id); m.Reason != "550 (rcpt) "+texts[i] {
				t.Errorf("for the company's people the reason is %q", m.Reason)
			}
		}
		woken, wakes = w.servers[0].since()
		company = w.servers[0].e.Company()
	})
	if len(woken) != len(texts) {
		t.Fatalf("the agent was woken %d times, want %d", len(woken), len(texts))
	}
	for i, ev := range delivered(t, company, wakes...) {
		if r := woken[i]; r.State != email.StateUndelivered || r.Why != "" {
			t.Errorf("the agent is told %q for %q, want that it did not arrive, for no reason that the book knows", r.State, r.Why)
		}
		n, _ := events.DataAs[*types.ExternalNotification](ev)
		for where, said := range map[string]any{"the wake": woken[i], "what reaches the inbox": n} {
			raw, err := json.Marshal(said)
			if err != nil || strings.Contains(string(raw), strangers) || strings.Contains(string(raw), "(rcpt)") {
				t.Errorf("%s has the other side's words, %v: %s", where, err, raw)
			}
		}
	}
	logs.mu.Lock()
	defer logs.mu.Unlock()
	if said := logs.buf.String(); strings.Contains(said, strangers) || strings.Contains(said, "(rcpt)") || strings.Contains(said, "(mail)") {
		t.Errorf("the log has the other side's words:\n%s", said)
	}
}

// AN END THAT LANDS LATE MAKES NO SECOND COPY. A delivery that arrived while nothing could be
// written down is asked about nobody again: its server says what came of it until that stands.
//
// Mutation: say it once.
func TestAnEndThatLandsLateMakesNoSecondCopy(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t, "node-a", "node-b")
		arrives := w.outside.hangs(w.outside.behind, "client-1.example")
		id, words := w.toDana("client-1.example")
		synctest.Wait()
		w.changes.goes(true)
		arrives()
		w.sleeps(10 * time.Minute)
		if m := w.servers[0].message(id); m.State != email.StateWaiting {
			t.Fatalf("while nothing can be written down the email is %q", m.State)
		}
		w.changes.goes(false)
		w.sleeps(emailEndRestMost)
		if m := w.servers[0].message(id); m.State != email.StateDelivered {
			t.Errorf("once something can be written down the email is %q", m.State)
		}
		w.bookPasses(time.Hour)
		if n := w.outside.has(words); n != 1 {
			t.Errorf("it arrived %d times", n)
		}
		w.holds()
	})
}

// signs gives e the key, which its lanes find when they look again: within a minute.
func signs(e *Engine) {
	e.email.signing.mu.Lock()
	defer e.email.signing.mu.Unlock()
	e.email.signing.key = signingKey()
}

// THE SERVER THAT WAS SLOWER WITH A CHECK TAKES NO DELIVERY FOR IT. Two servers see one email
// that waits for its check, and by the time that the second one claims it the first has had it
// checked. What the second would have then is a delivery, which its lane has asked nothing
// about: whether this server may send, or how many it delivers already. And the first claim of a
// delivery ends the promise to whoever wrote. So it has nothing, also where it may send.
//
// Mutation: claim whatever an email waits for by now.
func TestWhoeverWasSlowerWithACheckTakesNoDelivery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t)
		s := w.starts("node-a", func(e *Engine) { e.email.signing.key = nil }) // So that it delivers nothing by itself.
		in := s.takes(email.WhoOutsider, "maya")
		w.turns()
		id := slices.Collect(maps.Keys(w.wrote))[0]
		seen, before := s.message(id), s.message(in)
		if seen.State != email.StateWaiting || before.AnswerBy.IsZero() {
			t.Fatalf("premise: the answer is %q, and its writer is owed one until %s", seen.State, before.AnswerBy)
		}
		seen.State = email.StateChecking
		for _, may := range []bool{false, true} {
			if may {
				signs(s.e)
			}
			if err := s.e.takeEmail(t.Context(), t.Context(), s.e.email.book, s.e.email.road, seen); !errors.Is(err, email.ErrLost) {
				t.Errorf("a server that saw the email before its check, and may send %t: %v", may, err)
			}
			if out, came := s.message(id), s.message(in); out.State != email.StateWaiting || out.Tries != 0 || came.AnswerBy.IsZero() {
				t.Errorf("where it may send %t the answer has %d tries, and its writer is owed one until %s", may, out.Tries, came.AnswerBy)
			}
		}
	})
}

// WHAT CAN NEVER ARRIVE IS NOT TRIED FOR DAYS, and its agent hears why: that nobody has the
// address, which it may put right, or that the email could not be sent at all, where the fault is
// neither theirs nor its own.
//
// Mutation: take what nobody can send for a server that is away, or an address that nobody has
// for one that says no this once.
func TestWhatCanNeverArriveIsNotTriedAgain(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		said   smtptalk.Result
		reason string
		why    emailwake.Why
	}{
		"nobody can send it":          {cantLeave, book.ReasonUnfit, emailwake.WhyUnfit},
		"nobody has the address":      {saidNoSuch, book.ReasonGone, emailwake.WhyAddress},
		"their server wants it never": {saidNever, "554 5.7.1 (message) Not here", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := wayOutOf(t, "node-a")
				w.outside.answers(always(c.said))
				id, _ := w.toDana("client-1.example")
				if m := w.servers[0].message(id); m.State != email.StateUndelivered || m.Reason != c.reason || m.Tries != 1 {
					t.Errorf("it is %q for %q after %d tries", m.State, m.Reason, m.Tries)
				}
				if woken, _ := w.servers[0].since(); len(woken) != 1 || woken[0].State != email.StateUndelivered || woken[0].Why != c.why {
					t.Errorf("its agent is told %+v, want %q", woken, c.why)
				}
			})
		})
	}
}

// claimsAsEmailEnds is a book in which email goes off while a claim is written down.
type claimsAsEmailEnds struct {
	allEmails
	off context.CancelFunc
}

func (b claimsAsEmailEnds) Claim(ctx context.Context, seen email.Message, by string) (email.Message, error) {
	m, err := b.allEmails.Claim(ctx, seen, by)
	b.off()
	if ctx.Err() != nil {
		return email.Message{}, ctx.Err() // It stands, and whoever made it never hears so.
	}
	return m, err
}

// NO CLAIM IS LEFT BEHIND WHERE EMAIL GOES OFF AS IT IS MADE: the email is due at once, and does
// not wait for the claim of nobody to run out.
//
// Mutation: make the claim in the time that ends with email.
func TestNoClaimIsLeftBehindAsEmailEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t)
		s := w.starts("node-a", func(e *Engine) { e.email.signing.key = nil }) // So that no lane is faster than the test.
		id, words := w.toDana("client-1.example")
		seen, e := s.message(id), s.e
		if seen.State != email.StateWaiting || seen.Tries != 0 {
			t.Fatalf("the email is %q after %d tries", seen.State, seen.Tries)
		}
		signs(e)
		ctx, off := context.WithCancel(t.Context())
		if err := e.takeEmail(ctx, t.Context(), claimsAsEmailEnds{e.email.book, off}, e.email.road, seen); err != nil {
			t.Errorf("a step that email's end broke off: %v", err)
		}
		if m := s.message(id); m.Tries != 1 || m.Due.After(w.shared.now()) || w.outside.has(words) != 0 {
			t.Errorf("the email has %d claims, is due at %s, which is %s, and arrived %d times", m.Tries, m.Due, w.shared.now(), w.outside.has(words))
		}
	})
}
