package connection_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/seataccess"
)

const adasPast = "MODULE_DESK__RETIRED__ADA"

// ending is a staff whose desk ends a token when asked, by no, and what it was asked to end.
type ending struct {
	*staff
	no    http.HandlerFunc
	ended []string
}

func newEnding(t *testing.T) *ending {
	t.Helper()
	s := &ending{staff: newStaff(t)}
	s.definition = desk(t, "\nauth:\n", "\n  revoke: {post: \"{company.url}/api/tokens/end\", as: ending}\nauth:\n  ending: {form: {token: \"{agent.token}\"}}\n")
	knows := s.desk
	s.desk = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tokens/end" {
			knows.ServeHTTP(w, r)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.ended = append(s.ended, r.FormValue("token"))
		if s.no != nil {
			s.no(w, r)
			return
		}
		delete(s.users, r.FormValue("token"))
		fmt.Fprint(w, `{}`)
	})
	s.user("pat-1", "U1", "")
	s.user("pat-2", "U1", "")
	s.seal(adasToken, "pat-1")
	s.sync(ada)
	s.want("ada", "ok as U1 ")
	return s
}

// paste saves another token for Ada as the form does.
func (s *ending) paste(token string) {
	s.t.Helper()
	of, err := connection.Of(s.company(ada), "desk")
	if err != nil {
		s.t.Fatal(err)
	}
	name, value, err := of.SetAside("ada", map[string]string{"token": token}, s.sealed.Held)
	if err != nil {
		s.t.Fatal(err)
	}
	if name != "" {
		s.seal(name, value)
	}
	s.seal(adasToken, token)
}

// asks is what the desk was asked to end since the last time.
func (s *ending) asks(want ...string) {
	s.t.Helper()
	if !slices.Equal(s.ended, want) {
		s.t.Errorf("the desk was asked to end %q, want %q", s.ended, want)
	}
	s.ended = nil
}

// WHAT AN AGENT NO LONGER SIGNS IN WITH IS ENDED AT ITS VENDOR, whoever has a copy, and
// asked for until the vendor has said so.
func TestAReplacedTokenIsEndedAtItsVendor(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		no    http.HandlerFunc
		is    string
		stays bool
	}{
		"ended":           {nil, "ok as U1 ", false},
		"deleted there":   {answers(http.StatusUnauthorized, `{}`), "ok as U1 ", false},
		"known no longer": {answers(http.StatusNotFound, `{}`), "ok as U1 ", false},
		"not answered":    {answers(http.StatusInternalServerError, `{}`), "failed: Acme Desk answered with an error of its own (500)", true},
		"refused": {answers(http.StatusForbidden, `{"error": "Only an owner can."}`),
			"waiting: Delete what it signed in with before at Acme Desk, which did not end it when asked. It said: Only an owner can.", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newEnding(t)
			s.paste("pat-1")
			s.sync(ada)
			s.asks()

			s.no = c.no
			s.paste("pat-2")
			s.sync(ada)
			if c.no == nil || !c.stays {
				s.asks("pat-1")
			} else if !slices.Contains(s.ended, "pat-1") || slices.Contains(s.ended, "pat-2") {
				t.Errorf("the desk was asked to end %q", s.ended)
			}
			if got := s.is("ada"); !strings.HasPrefix(got, c.is) {
				t.Errorf("ada is %q, want %q", got, c.is)
			}
			if there := len(s.has(adasPast)) == 1; there != c.stays || len(s.has(adasToken)) != 1 {
				t.Errorf("the old one is kept: %t, want %t", there, c.stays)
			}
			rec, _ := s.ledger.Record("desk", "ada")
			if left := rec.Lanes["desk"].Observed.Retired; (len(left) == 1) != c.stays {
				t.Errorf("its row shows %+v as left", left)
			}

			s.no, s.ended = nil, nil
			s.sync(ada)
			s.want("ada", "ok as U1 ")
			if c.stays {
				s.asks("pat-1")
			}
			if len(s.has(adasPast)) != 0 {
				t.Error("what is ended is still kept")
			}
		})
	}
}

// AN AGENT THAT IS TURNED OFF, OR LEAVES, SIGNS IN NOWHERE: its box has nothing at once, and
// what it had is ended as soon as the vendor answers, also where the agent is on again by then.
func TestATurnedOffAgentsTokenIsEnded(t *testing.T) {
	t.Parallel()
	for name, roles := range map[string][]string{"off": {adaOff}, "left": {bob}} {
		s := newEnding(t)
		s.no = answers(http.StatusInternalServerError, `{}`)
		s.sync(roles...)
		if len(s.has(adasToken, adasHook)) != 0 || len(s.has(adasPast)) != 1 {
			t.Errorf("%s: unanswered, %q is left", name, s.has(adasToken, adasHook, adasPast))
		}
		s.no, s.ended = nil, nil
		s.sync(roles...)
		s.asks("pat-1")
		if len(s.has(adasPast)) != 0 {
			t.Errorf("%s: what is ended is still kept", name)
		}
	}

	s := newEnding(t)
	s.no = answers(http.StatusInternalServerError, `{}`)
	s.sync(adaOff)
	s.no, s.ended = nil, nil
	s.sync(ada)
	s.asks("pat-1")
	if got := s.is("ada"); !strings.HasPrefix(got, `waiting: Fill in its "Personal token"`) || len(s.has(adasPast)) != 0 {
		t.Errorf("on again, ada is %q, with %q left", got, s.has(adasPast))
	}
}

// NOTHING SOMEBODY SIGNS IN WITH IS ENDED: not what an agent has after a save that failed
// half way, and not what another agent has.
func TestWhatIsInUseIsNotEnded(t *testing.T) {
	t.Parallel()
	s := newEnding(t)
	s.paste("pat-2")
	s.seal(adasToken, "pat-1")
	s.sync(ada)
	s.want("ada", "ok as U1 ")
	s.asks()

	s = newEnding(t)
	s.seal(bobsToken, "pat-1")
	s.sync(adaOff, bob)
	s.asks()
	if len(s.has(adasToken, adasPast)) != 0 {
		t.Errorf("%q is left of Ada's", s.has(adasToken, adasPast))
	}
}

// A DISCONNECT WAITS FOR NO CREDENTIAL'S END, since no pass comes back to it: what the vendor
// did not end is told, and nothing of it is kept here.
func TestADisconnectSaysWhatItCouldNotEnd(t *testing.T) {
	t.Parallel()
	s := newEnding(t)
	s.no = answers(http.StatusForbidden, `an owner has to`)
	in := s.input(s.company(ada))
	in.Disconnect = true
	want := integration.Finding{Kind: integration.FindingRegistrationOrphaned, Subject: "ada", Title: "Credential left behind",
		Detail: "Acme Desk did not end what it signed in with. It said: an owner has to", Remedy: "Delete it at Acme Desk"}
	if found := s.run(in); len(found) != 1 || !same(found[0], want) {
		t.Errorf("it tells %+v, want %+v", found, want)
	}
	s.asks("pat-1")
	rec, _ := s.ledger.Record("desk", "ada")
	last := rec.Lanes["desk"].Sync
	if last == nil || last.Outcome != seataccess.OutcomeOK ||
		!strings.HasPrefix(last.Steps[len(last.Steps)-1].Text, "Acme Desk did not end what it signed in with, so delete that there") {
		t.Errorf("it ended with %+v", last)
	}
	if left := s.has(adasToken, adasPast); len(left) != 0 {
		t.Errorf("%q is left", left)
	}
}

// WHAT IS ENDED IS NOT ASKED FOR AGAIN because of one that is not.
func TestOnlyWhatIsNotEndedIsAskedForAgain(t *testing.T) {
	t.Parallel()
	s := newEnding(t)
	s.seal(adasPast, `[{"token":"pat-0"},{"token":"pat-1"}]`)
	s.seal(adasToken, "pat-2")
	s.no = func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("token") == "pat-0" {
			w.WriteHeader(http.StatusForbidden)
		}
		fmt.Fprint(w, `{}`)
	}
	s.sync(ada)
	s.asks("pat-0", "pat-1")
	if left, _ := s.sealed.Held(adasPast); left != `[{"token":"pat-0"}]` {
		t.Errorf("%s is left", left)
	}
	s.sync(ada)
	s.asks("pat-0")
}

// A REFUSAL THAT MAY BE THE COMPANY'S OWN ENDS NOTHING: where the company signs the request
// too, the vendor may not have looked at the agent's.
func TestARefusedCompanyEndsNothing(t *testing.T) {
	t.Parallel()
	s := newEnding(t)
	const alone = `ending: {form: {token: "{agent.token}"}}`
	for _, change := range [][2]string{{alone, `ending: {form: {token: "{agent.token}"}, headers: {X-Desk-Key: "{company.key}"}}`}, {", only: {plan: pro}}", "}"}} {
		if strings.Count(s.definition, change[0]) != 1 {
			t.Fatalf("the desk does not have %s once", change[0])
		}
		s.definition = strings.Replace(s.definition, change[0], change[1], 1)
	}
	s.no = answers(http.StatusUnauthorized, `{}`)
	s.paste("pat-2")
	s.sync(ada)
	s.asks("pat-1")
	if len(s.has(adasPast)) != 1 {
		t.Error("what the desk may still take is forgotten")
	}
}

// ONLY SO MANY WAIT for a vendor that ends none, and a person is told what to do.
func TestOnlySoManyWaitForTheirEnd(t *testing.T) {
	t.Parallel()
	s := newEnding(t)
	of, err := connection.Of(s.company(ada), "desk")
	if err != nil {
		t.Fatal(err)
	}
	for waiting, want := range map[int]string{
		7: "",
		8: "Acme Desk has not ended 8 credentials this agent had before: delete them there, turn the agent off and on again, then paste the new one",
	} {
		var all []string
		for i := range waiting {
			all = append(all, fmt.Sprintf(`{"token":"old-%d"}`, i))
		}
		s.seal(adasPast, "["+strings.Join(all, ",")+"]")
		said := ""
		if _, _, err := of.SetAside("ada", map[string]string{"token": "pat-2"}, s.sealed.Held); err != nil {
			said = err.Error()
		}
		if said != want {
			t.Errorf("with %d waiting it says %q, want %q", waiting, said, want)
		}
	}
}
