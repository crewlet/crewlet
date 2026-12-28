package connection_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// AS A CONNECTION GOES EVERY AGENT IS OFF, whatever the company's document still says: what an
// agent signs in with is forgotten without a word from the vendor, which may answer nobody.
func TestADisconnectForgetsAnAgentNobodyCanRead(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.user("pat-1", "U1", "")
	s.seal(adasToken, "pat-1")
	s.sync(ada)
	s.want("ada", "ok as U1 ")
	asked := len(s.asked)
	s.desk = answers(http.StatusInternalServerError, `{}`)
	in := s.input(s.company(ada))
	in.Disconnect = true
	if found := s.run(in); len(found) != 0 || len(s.asked) != asked {
		t.Errorf("it says %+v, and asked the desk %d times", found, len(s.asked)-asked)
	}
	if left := s.has(adasToken, adasHook, adasMail); len(left) != 0 {
		t.Errorf("%q is still sealed", left)
	}
	if rec, _ := s.ledger.Record("desk", "ada"); !rec.Off() {
		t.Errorf("the ledger has it as on: %+v", rec)
	}
}

// TO REMOVE AN ACCOUNT THAT A PERSON MADE IS TO FORGET IT: Crewlet has nothing to delete at the
// vendor, and one that stayed on record would hold a disconnect that is to remove them.
func TestAPersonsAccountIsRemovedByForgettingIt(t *testing.T) {
	t.Parallel()
	ends := newEnding(t)
	plain := newStaff(t)
	plain.user("pat-1", "U1", "")
	plain.seal(adasToken, "pat-1")
	plain.sync(ada)
	for name, s := range map[string]*staff{"forgotten": plain, "ended at the vendor too": ends.staff} {
		in := s.input(s.company(ada))
		in.Disconnect, in.Asks = true, map[string]seataccess.Ask{"ada": {Remove: true}}
		if found := s.run(in); len(found) != 0 {
			t.Errorf("%s: it says %+v", name, found)
		}
		s.want("ada", "nobody")
		if left := s.has(adasToken, adasHook, adasMail, adasPast); len(left) != 0 {
			t.Errorf("%s: %q is still sealed", name, left)
		}
	}
	ends.asks("pat-1")
}

// A PROGRAM IS TOLD OF NO AGENT THAT IT IS ON as the connection goes, and takes each account's
// access away.
func TestADisconnectAsksTheProgramToTurnEveryAgentOff(t *testing.T) {
	t.Parallel()
	w := newWorks(t)
	w.sync(robotAda, robotBob)
	var on []string
	w.program["accounts"] = func(ctx context.Context, q asktest.Question) (any, error) {
		var asked ask.AccountsQuestion
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		for _, m := range asked.Agents {
			if m.On {
				on = append(on, m.Handle)
			}
		}
		return w.accounts(ctx, q)
	}
	in := w.input(w.company(robotAda, robotBob))
	in.Disconnect = true
	w.run(in)
	w.did("ada", "ok", "ada disable 1/1", "ada revoke 1/1", "bob disable 1/1", "bob revoke 1/1")
	if len(on) != 0 {
		t.Errorf("the program is told that %q are on", on)
	}
	for _, r := range w.robots {
		if r.On || len(r.Tokens) != 0 {
			t.Errorf("the vendor has %+v", r)
		}
	}
	for _, name := range []string{robotToken, "MODULE_DESK__TOKEN__BOB"} {
		if _, held := w.sealed.Held(name); held {
			t.Errorf("%s is still sealed", name)
		}
	}
}
