package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailready"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// theRelay is the one of a company that has one.
var theRelay = config.EmailRelay{Host: "smtp.example.net", Username: "crewlet", Password: "${RELAY_PASSWORD}"}

// relayedDoc is [emailDoc] with that relay, and relaysSPF an SPF entry that lists it alone.
var relayedDoc = strings.Replace(emailDoc, "  postmaster: maya\n",
	"  postmaster: maya\n  relay: {host: smtp.example.net, username: crewlet, password: \"${RELAY_PASSWORD}\"}\n", 1)

const relaysSPF = "v=spf1 ip4:93.184.221.0/24 -all"

// aRelay is a relay as [mailout.Relay] promises it: a no to an account stands until a check of it
// went well.
type aRelay struct {
	mu sync.Mutex
	// says is what it has against an account, nil for nothing.
	says func(a mailout.Account) *smtptalk.NoLogin
	last *smtptalk.NoLogin
	of   mailout.Account
	// checks is what each check came with, and sent the account of each email that it took on,
	// which goes on from it by road.
	checks []mailout.Account
	from   []string
	sent   []mailout.Account
	road   emailRoad
}

// answers has it say so from now on.
func (r *aRelay) answers(says func(mailout.Account) *smtptalk.NoLogin) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.says = says
}

func (r *aRelay) asked(a mailout.Account) error {
	if r.says != nil {
		if no := r.says(a); no != nil {
			r.last, r.of = no, a
			return no
		}
	}
	return nil
}

func (r *aRelay) Try(ctx context.Context, a mailout.Account, d smtptalk.Delivery, message []byte, ahead func(context.Context) error) (smtptalk.Result, error) {
	r.mu.Lock()
	err := r.asked(a)
	if err == nil {
		r.sent = append(r.sent, a)
	}
	r.mu.Unlock()
	if err != nil {
		return smtptalk.Result{}, err
	}
	return r.road.Try(ctx, d, message, ahead)
}

func (r *aRelay) Check(ctx context.Context, a mailout.Account, _ string, from mailtext.Address) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checks, r.from = append(r.checks, a), append(r.from, from.String())
	if err := r.asked(a); err != nil {
		return err
	}
	r.last = nil
	return ctx.Err()
}

func (r *aRelay) Shut(a mailout.Account) *smtptalk.NoLogin {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.of != a {
		return nil
	}
	return r.last
}

// knowsPassword has e hold value for ${RELAY_PASSWORD} from now on, and nothing for "".
func knowsPassword(e *Engine, value string) {
	values := map[string]string{}
	if value != "" {
		values["RELAY_PASSWORD"] = value
	}
	e.installSnapshot(fleetsecrets.Snapshot{Values: values})
}

// relayedServer is a mail server of a company with a relay, ready but for its door: its host keeps
// port 25 shut, for its containers too, and only another mail server can tell it its address.
//
//fixedwait:bubble
func relayedServer(t *testing.T) (*Engine, *mailWorld, *aRelay) {
	t.Helper()
	e, o := aMailServerOf(t, coordmem.NewFleet(), "node-a", relayedDoc)
	r := &aRelay{}
	e.email.port.relay = r
	knowsPassword(e, "correct horse")
	o.is(func(o *mailWorld) {
		o.cards, o.out = nil, false
		o.has["TXT agents.example.com"] = []string{relaysSPF}
	})
	return e, o, r
}

// WITH A RELAY A MAIL SERVER NEEDS NOTHING OF PORT 25, nor a reverse name: one whose host keeps
// that port shut opens its door and sends, though nothing on the machine knows its address. It
// learns that where the other mail servers take the email of their own customers, an hour apart,
// and never loses it again. The entries that it prints say what is not known here.
//
// Mutation: hold out_25 to port 25, look at the reverse name, count the containers' way out, or let
// the address run out before it is asked for again.
func TestAServerWithARelayNeedsNoPort25(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o, r := relayedServer(t)
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(2 * time.Second)
		for minute := range 4 * 60 {
			synctest.Wait()
			if got := e.mailStatus(); got.State != coord.MailOpen || got.Address != mailOne.String() || e.emailSendingShut() != nil {
				t.Fatalf("in minute %d the server says %+v, and sending is held back by %v", minute, got, e.emailSendingShut())
			}
			for _, test := range e.mailStatus().Tests {
				if test.Answer != coord.MailYes {
					t.Fatalf("in minute %d %s is %s: %s", minute, test.Name, test.Answer, test.Said)
				}
			}
			time.Sleep(time.Minute)
		}
		if said := emailSays(e, "out_25").Said + emailSays(e, "reverse_name").Said; strings.Count(said, theRelay.Host) != 2 {
			t.Errorf("the tests say %q", said)
		}
		o.is(func(o *mailWorld) {
			visitedHourly(t, "the server", o.met)
			for _, address := range customers {
				if n := len(o.met[address]); n < 4 || n > 5 {
					t.Errorf("in four hours %s was asked for the address %d times, want about once an hour", address, n)
				}
			}
			if o.tried > 0 {
				t.Errorf("%d containers were made to try a port that doesn't matter", o.tried)
			}
		})
		if n := len(r.checks); n < 4 || n > 5 || r.from[0] != "postmaster@agents.example.com" {
			t.Errorf("in four hours the relay was asked %d times, for %q, want about once an hour", n, r.from)
		}
		for _, entry := range entriesOf(t, e) {
			if entry.Answer != coord.MailYes || entry.Type == "PTR" || (entry.Value == "") != (entry.Test == mailready.TestSPF) {
				t.Errorf("an entry is %+v", entry)
			}
		}
	})
}

// EVERYTHING THAT CAN BE WRONG WITH A RELAY IS SAID WITH WHAT TO DO, each in words of its own and
// within the room there is for them. It holds back sending alone, and that at once, not when the
// test is next asked. A minute after somebody has mended it nothing is held back. The words have
// no password in them.
//
// Mutation: leave out a reason, give two the same words, wait for the test, or shut the door.
func TestEveryFaultOfARelaySaysWhatToDo(t *testing.T) {
	t.Parallel()
	if len(relayFaults) != len(smtptalk.Whys) {
		t.Errorf("there are words for %d reasons of %d", len(relayFaults), len(smtptalk.Whys))
	}
	heard := map[string]smtptalk.Why{}
	for _, why := range smtptalk.Whys {
		synctest.Test(t, func(t *testing.T) {
			e, _, r := relayedServer(t)
			e.startEmail(t.Context())
			defer e.stopEmail()
			time.Sleep(2 * time.Second)
			synctest.Wait()
			if err := e.emailSendingShut(); !e.emailDoorOpen() || err != nil {
				t.Fatalf("premise: the server says %+v, and sending is held back by %v", e.mailStatus(), err)
			}
			r.answers(func(mailout.Account) *smtptalk.NoLogin {
				return &smtptalk.NoLogin{Why: why, Code: 535, Enhanced: "5.7.8"}
			})
			a, _ := e.relayAccount(e.Company())
			_, err := e.emailRoad().Try(t.Context(), smtptalk.Delivery{}, nil, nil) // the next email finds it
			shut := e.emailSendingShut()
			if err == nil || shut == nil || r.Shut(a) == nil {
				t.Fatalf("%s: an email comes to %v, and sending is held back by %v", why, err, shut)
			}
			time.Sleep(time.Minute)
			synctest.Wait()
			if held := e.emailSendingHeld(); !e.emailDoorOpen() || held == nil || held.Name != "out_25" || held.Said != shut.Error() {
				t.Errorf("%s: the door is %s, and sending is held back by %+v, want %q", why, e.mailStatus().State, held, shut)
			}
			said := shut.Error()
			if other, is := heard[said]; is || len(said) > 512 || strings.ContainsAny(said, "{}") || strings.Contains(said, "horse") {
				t.Errorf("%s: %d bytes, the same as of %q: %s", why, len(said), other, said)
			}
			heard[said] = why
			if !strings.Contains(said, theRelay.Host) && !strings.Contains(said, "`email.relay`") {
				t.Errorf("%s doesn't say what it is about: %s", why, said)
			}
			r.answers(nil)
			time.Sleep(time.Minute)
			synctest.Wait()
			if err := e.emailSendingShut(); !e.emailDoorOpen() || err != nil {
				t.Errorf("%s: once it is mended the server says %+v, and sending is held back by %v", why, e.mailStatus(), err)
			}
		})
	}
}

// AN EMAIL LEAVES THROUGH THE RELAY OF THE SETTINGS, WITH THE PASSWORD OF THAT MOMENT, and straight
// to its receiver without one. Which it is, is asked at each try and never kept.
//
// Mutation: keep the road, or the password, that the server started with.
func TestAnEmailLeavesByTheWayOfThatMoment(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t, "node-a")
		e := w.servers[0].e
		r := &aRelay{road: e.email.road}
		e.email.port.relay = r
		runs := func(relay config.EmailRelay) {
			next, cfg := *e.Company(), *e.Company().Config
			cfg.Email.Relay, next.Config = relay, &cfg
			e.epoch.current.Store(&next)
		}
		for i, c := range []struct {
			relay    config.EmailRelay
			password string
		}{{}, {theRelay, "correct horse"}, {theRelay, "battery staple"}, {}, {theRelay, "battery staple"}} {
			runs(c.relay)
			knowsPassword(e, c.password)
			before := len(r.sent)
			if _, words := w.toDana(fmt.Sprintf("client-%d.example", i)); w.outside.has(words) != 1 {
				t.Fatalf("%d: the email arrived %d times", i, w.outside.has(words))
			}
			var want []mailout.Account
			if c.relay.On() {
				want = []mailout.Account{{Port: 587, Account: smtptalk.Account{Host: "smtp.example.net", User: "crewlet", Password: c.password}}}
			}
			if got := r.sent[before:]; !slices.Equal(got, want) {
				t.Errorf("%d: %d emails went through the relay, want %d with the password of now", i, len(got), len(want))
			}
		}
		w.holds()
	})
}

// A RELAY THAT TAKES NO LOGIN HOLDS EVERY EMAIL BACK AND ENDS NONE. The first ones that hear the no
// are tried again later, and no other is claimed meanwhile, whatever a password that somebody
// mistyped takes to be mended. Then all of them leave.
//
// Mutation: count the no as the email's own, or go on with the next one.
func TestARelayThatTakesNoLoginEndsNoEmail(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t, "node-a")
		e := w.servers[0].e
		r := &aRelay{road: e.email.road}
		e.email.port.relay = r
		next, cfg := *e.Company(), *e.Company().Config
		cfg.Email.Relay, next.Config = theRelay, &cfg
		e.epoch.current.Store(&next)
		knowsPassword(e, "a wrong one")
		r.answers(func(a mailout.Account) *smtptalk.NoLogin {
			if a.Password != "correct horse" {
				return &smtptalk.NoLogin{Why: smtptalk.WhyLogin, Code: 535, Enhanced: "5.7.8"}
			}
			return nil
		})
		var all []string
		for i := range 10 {
			_, words := w.toDana(fmt.Sprintf("client-%d.example", i))
			all = append(all, words)
		}
		w.bookPasses(3 * 24 * time.Hour)
		claimed, heard := 0, 0
		for _, m := range w.changes.rows() {
			if m.State != email.StateWaiting && m.State != email.StateChecking {
				t.Errorf("an email is %q for %q", m.State, m.Reason)
			}
			// One that was claimed as another heard the no never got to the relay, and has no reason.
			if m.Tries > 1 || m.Reason != "" && !strings.Contains(m.Reason, "refuses the login (535 5.7.8)") {
				t.Errorf("after %d tries an email waits for %q", m.Tries, m.Reason)
			}
			if claimed += m.Tries; m.Reason != "" {
				heard++
			}
		}
		if heard == 0 || claimed > emailToAnybody {
			t.Errorf("of %d emails %d were claimed and %d heard the no, want those that were under way at the first one", len(all), claimed, heard)
		}
		knowsPassword(e, "correct horse")
		for range 5 {
			w.bookPasses(time.Hour)
		}
		for _, words := range all {
			if n := w.outside.has(words); n != 1 {
				t.Errorf("with the right password %q arrived %d times", words, n)
			}
		}
		w.holds()
	})
}

// A PASSWORD THAT NOBODY STORED IS CALLED BY ITS NAME, and nobody logs in without one.
func TestAMissingPasswordIsNamed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, _, _ := relayedServer(t)
		e.email.port.relay = &mailout.Relay{} // the real one, which would have nobody to dial
		knowsPassword(e, "")
		got := e.testEmailOut(t.Context())
		if got.Answer != coord.MailNo || !strings.Contains(got.Said, "Nothing answers for `RELAY_PASSWORD`") || !strings.Contains(got.Said, "crewlet secrets set") {
			t.Errorf("without a password it is %+v", got)
		}
	})
}

// A SERVER THAT THE SPF ENTRY STILL LISTS IS TOLD TO TAKE ITSELF OUT where nobody can say whether its
// containers get out at port 25, as behind a host that keeps it shut: nothing is sent from there
// any more, so its containers would pass for the company for nothing.
//
// Mutation: say only that this server gets no connection itself.
func TestAServerThatIsStillListedBehindARelay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, o, _ := relayedServer(t)
		o.is(func(o *mailWorld) {
			o.has["TXT agents.example.com"], o.boxes = []string{"v=spf1 ip4:" + mailOne.String() + " ip4:93.184.221.0/24 -all"}, sandbox.TurnedAway
		})
		got := e.testEmailBoxes(t.Context())
		if got.Answer != coord.MailCantTell || !strings.Contains(got.Said, "take this server out of that entry") || len(got.Said) > coord.MaxMailSaidBytes {
			t.Errorf("behind a shut port it is %+v", got)
		}
	})
}
