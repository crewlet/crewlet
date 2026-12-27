package engine

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/words"
)

// THE TESTS OF A MAIL SERVER, AND SO ITS DOOR. Each test is asked every minute until all of
// them say yes, which opens the door, and then every hour; one marked so is asked every
// minute all the same. A no shuts an open door only from a test that says so, and "can't
// tell" neither opens nor shuts. The answers go onto the node's status record, for the
// other nodes and for whoever asks why email isn't taken.

const (
	// emailAgain is how often a test is asked again while the door is open. Most reach
	// outside (a DNS server, another mail server, a container), and what they look at
	// changes with somebody's work on it, not by itself.
	emailAgain = time.Hour

	// emailTestTime is the longest a test may take: past the 90 seconds a model has to
	// read an email, the longest wait among them.
	emailTestTime = 2 * time.Minute
)

// emailServer is what this node's tests found, and so how its door stands.
type emailServer struct {
	mu sync.Mutex
	// found is each test's last answer, by its name.
	found map[string]emailFound
	// state is how the door stands, empty for one that never was anything but off, and
	// since since when.
	state coord.MailState
	since time.Time
}

// emailFound is what a test answered.
type emailFound struct {
	coord.MailTest
	// of is the settings it was asked under, since they are what most tests look at, and
	// asked when.
	of    *Company
	asked time.Time
}

// emailAsker is the worker that asks t.
func (e *Engine) emailAsker(t emailTest) emailWorker {
	return emailWorker{name: "test " + t.name, need: emailNeedsOn,
		run:  func(ctx context.Context) error { e.askEmailTest(ctx, t); return nil },
		stop: func(ctx context.Context) { e.forgetEmailTest(ctx, t) }}
}

// askEmailTest asks t where it is due, and has the door follow.
func (e *Engine) askEmailTest(ctx context.Context, t emailTest) {
	s, c, now := &e.email.server, e.Company(), time.Now()
	s.mu.Lock()
	last := s.found[t.name]
	every := emailEvery
	if s.state == coord.MailOpen && !t.always {
		every = emailAgain
	}
	s.mu.Unlock()
	// LESS HALF A MINUTE, since the ticks that ask come a minute apart but never exactly.
	if !e.mailServer() || last.of == c && now.Sub(last.asked) < every-emailEvery/2 {
		return
	}
	asking, done := context.WithTimeout(ctx, emailTestTime)
	defer done()
	got := coord.MailTest{Answer: coord.MailCantTell, Said: "The test itself broke off; the server's log says where."}
	_ = e.emailStep(asking, "test "+t.name, func(ctx context.Context) error { got = t.run(ctx); return nil })
	if !got.Answer.Valid() {
		got.Answer = coord.MailCantTell
	}
	got.Name = t.name
	// GONE OFF MEANWHILE: the answer is to a question nobody asks any more.
	if ctx.Err() != nil || e.emailOn() != nil {
		return
	}
	if was := last.Answer; was != got.Answer {
		log.InfoContext(ctx, "email_test_answered", "test", t.name, "answer", string(got.Answer), "was", string(was))
	}
	e.judgeEmailDoor(ctx, func(s *emailServer) coord.MailState {
		s.found[t.name] = emailFound{MailTest: got, of: c, asked: now}
		switch {
		case s.allYes(e.emailTests(), c):
			return coord.MailOpen
		case s.state == coord.MailOpen && (!t.shuts || got.Answer != coord.MailNo):
			return coord.MailOpen
		}
		return coord.MailShut
	})
}

// allYes reports whether each of tests said yes under the settings of c.
func (s *emailServer) allYes(tests []emailTest, c *Company) bool {
	return !slices.ContainsFunc(tests, func(t emailTest) bool {
		f, asked := s.found[t.name]
		return !asked || f.of != c || f.Answer != coord.MailYes
	})
}

// forgetEmailTest drops what t found, once email is off: the door is shut from then on,
// and email that is on again asks every test first.
func (e *Engine) forgetEmailTest(ctx context.Context, t emailTest) {
	e.judgeEmailDoor(ctx, func(s *emailServer) coord.MailState {
		delete(s.found, t.name)
		return coord.MailOff
	})
}

// judgeEmailDoor has judge take note of what was found and say how the door stands, and
// tells whoever has to know: the workers that run only while it is open, the node's status
// record and the log.
func (e *Engine) judgeEmailDoor(ctx context.Context, judge func(s *emailServer) coord.MailState) {
	s := &e.email.server
	s.mu.Lock()
	if s.found == nil {
		s.found = map[string]emailFound{}
	}
	was, state := s.state, judge(s)
	moved := was != state && (was != "" || state != coord.MailOff)
	if moved {
		s.state, s.since = state, e.now().UTC()
	}
	s.mu.Unlock()
	if moved {
		log.InfoContext(ctx, "email_door_moved", "state", string(state), "was", string(was))
	}
	if (was == coord.MailOpen) != (state == coord.MailOpen) {
		e.kickEmail()
	}
	e.statusRowsMoved()
}

// emailDoorOpen reports whether this node takes email.
func (e *Engine) emailDoorOpen() bool {
	e.email.server.mu.Lock()
	defer e.email.server.mu.Unlock()
	return e.email.server.state == coord.MailOpen
}

// mailStatus is this node's part in email as its status record carries it, which every
// node says, also of a company without email ([coord.MailStatus]).
func (e *Engine) mailStatus() *coord.MailStatus {
	out := &coord.MailStatus{Carries: emailCarries(), State: coord.MailOff}
	s := &e.email.server
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != "" {
		out.State, out.Since = s.state, s.since
	}
	for _, t := range e.emailTests() {
		if f, asked := s.found[t.name]; asked {
			out.Tests = append(out.Tests, f.MailTest)
		}
	}
	return out
}

// testEmailBuilds is the test `builds`: whether every live node runs a Crewlet that can take
// on the work an email starts, which may reach any of them ([coord.MailStatus.Carries]).
//
// THREE KINDS OF NODE, not two. One whose record has no part in email, or carries nothing,
// is too old, and that is a no. One that is live and whose record isn't there says nothing
// yet, as each does for a moment at its start: that is no answer, or every restart of a
// node would shut every door.
func (e *Engine) testEmailBuilds(ctx context.Context) coord.MailTest {
	leases, records, err := e.statusListings(ctx, coord.NodeStatusRead{Mail: true})
	if err != nil {
		return coord.MailTest{Answer: coord.MailCantTell,
			Said: "The coordination store doesn't answer, so nobody can say what the other servers run."}
	}
	said := coord.LiveNodeStatuses(records, leases)
	var old, silent []string
	for _, lease := range leases {
		node, ok := coord.NodeID(lease.Resource)
		if !ok || node == e.selfNode() {
			continue
		}
		switch r, there := said[node]; {
		case !there:
			silent = append(silent, node)
		case r.Mail == nil || r.Mail.Carries < 1:
			old = append(old, node)
		}
	}
	switch {
	case emailCarries() < 1:
		return coord.MailTest{Answer: coord.MailNo, Said: "This version of Crewlet can't run email yet."}
	case len(old) > 0:
		return coord.MailTest{Answer: coord.MailNo, Said: "The Crewlet on " + words.And(old) + " can't take on the " +
			"work an email starts, which may reach any server: upgrade Crewlet there."}
	case len(silent) > 0:
		return coord.MailTest{Answer: coord.MailCantTell, Said: "Nothing is heard yet from " + words.And(silent) +
			" about which Crewlet runs there. A server says it soon after its start."}
	}
	return coord.MailTest{Answer: coord.MailYes,
		Said: "Every server runs a Crewlet that can take on the work an email starts."}
}
