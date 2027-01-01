package engine

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailready"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/seat/placement"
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
	checks []relayCheck
	sent   []mailout.Account
	road   emailRoad
}

// relayCheck is one check: with which account, by which server, and for which sender.
type relayCheck struct {
	of         mailout.Account
	name, from string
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

func (r *aRelay) Check(ctx context.Context, a mailout.Account, name string, from mailtext.Address) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checks = append(r.checks, relayCheck{a, name, from.String()})
	if err := r.asked(a); err != nil {
		return err
	}
	r.last = nil
	return ctx.Err()
}

// heard is what it was asked and which emails it took on, once all there is to do now is done. An
// email that was just written has not reached it before.
func (r *aRelay) heard() (checks []relayCheck, sent []mailout.Account) {
	synctest.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.checks), slices.Clone(r.sent)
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

// hasEmail gives e's company its email as change leaves it, from now on.
func hasEmail(e *Engine, change func(*config.Email)) {
	next, cfg := *e.Company(), *e.Company().Config
	change(&cfg.Email)
	next.Config = &cfg
	e.epoch.current.Store(&next)
}

// throughARelay has the emails of e's company leave through a relay, which hands them on by the road
// that they had until now.
func throughARelay(e *Engine) *aRelay {
	r := &aRelay{road: e.email.road}
	e.email.port.relay = r
	hasEmail(e, func(m *config.Email) { m.Relay = theRelay })
	knowsPassword(e, "correct horse")
	mayLeave(e)
	return r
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
// and never loses it again, also one without containers, whose test asks there too. The entries
// that it prints say what is not known here.
//
// Mutation: hold out_25 to port 25, look at the reverse name, count the containers' way out, or let
// the address run out before it is asked for again.
func TestAServerWithARelayNeedsNoPort25(t *testing.T) {
	t.Parallel()
	for name, boxes := range map[string]bool{"with containers": true, "without": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, o, _ := relayedServer(t)
				if !boxes {
					e.profile = placement.NodeProfile{Roles: placement.RoleSet{placement.RoleData: {}, placement.RoleMail: {}}}
				}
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
				if said := emailSays(e, emailOutTest).Said + emailSays(e, "reverse_name").Said; strings.Count(said, string(theRelay.Host)) != 2 {
					t.Errorf("the tests say %q", said)
				}
				o.is(func(o *mailWorld) {
					visitedHourly(t, "the server", o.met)
					for _, address := range customers {
						if n := len(o.met[address]); n < 4 || n > 5 {
							t.Errorf("in four hours %s was asked for the address %d times, want about once an hour", address, n)
						}
					}
					if n := len(o.tried); n > 0 {
						t.Errorf("%d containers were made to try a port that doesn't matter", n)
					}
				})
				for _, entry := range entriesOf(t, e) {
					if entry.Answer != coord.MailYes || entry.Type == "PTR" || (entry.Value == "") != (entry.Test == mailready.TestSPF) {
						t.Errorf("an entry is %+v", entry)
					}
				}
			})
		})
	}
}

// A YES OF THE RELAY'S HOLDS FOR AN HOUR, FOR ONE ACCOUNT AND ONE MAIL DOMAIN. Whoever changes either is
// told within a minute what the relay says to it. It is asked under this server's own name.
//
// Mutation: ask it every minute, or let a yes stand for another password or another domain.
func TestTheRelayIsAskedOnceAnHourAndAtEachChange(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, _, r := relayedServer(t)
		defer e.stopEmail()
		a := mailout.Account{Port: 587, Account: smtptalk.Account{Host: "smtp.example.net", User: "crewlet", Password: "correct horse"}}
		want := relayCheck{a, "mx.agents.example.com", "postmaster@agents.example.com"}
		for _, change := range []func(){
			func() { e.startEmail(t.Context()) },
			func() { knowsPassword(e, "battery staple"); want.of.Password = "battery staple" },
			func() {
				hasEmail(e, func(m *config.Email) { m.Domain = "other.example" })
				want.from = "postmaster@other.example"
			},
		} {
			before, _ := r.heard()
			change()
			time.Sleep(emailEvery)
			synctest.Wait()
			if checks, _ := r.heard(); !slices.Equal(checks[len(before):], []relayCheck{want}) {
				t.Errorf("within a minute the relay was asked %+v, want once %+v", checks[len(before):], want)
			}
			time.Sleep(4*time.Hour + time.Second)
			synctest.Wait()
			checks, _ := r.heard()
			if n := len(checks) - len(before); n < 4 || n > 5 {
				t.Errorf("in four hours it was asked %d times, want about once an hour", n)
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
			_, _, err := e.emailRoad().Try(t.Context(), smtptalk.Delivery{}, nil, nil) // the next email finds it
			shut := e.emailSendingShut()
			if err == nil || shut == nil || r.Shut(a) == nil {
				t.Fatalf("%s: an email comes to %v, and sending is held back by %v", why, err, shut)
			}
			time.Sleep(time.Minute)
			synctest.Wait()
			if held := e.emailSendingHeld(); !e.emailDoorOpen() || held == nil || held.Name != emailOutTest || held.Said != shut.Error() {
				t.Errorf("%s: the door is %s, and sending is held back by %+v, want %q", why, e.mailStatus().State, held, shut)
			}
			said := shut.Error()
			if other, is := heard[said]; is || len(said) > 512 || strings.ContainsAny(said, "{}") || strings.Contains(said, "horse") {
				t.Errorf("%s: %d bytes, the same as of %q: %s", why, len(said), other, said)
			}
			heard[said] = why
			if !strings.Contains(said, string(theRelay.Host)) && !strings.Contains(said, "`email.relay`") {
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
		r := throughARelay(e)
		for i, c := range []struct {
			relay    config.EmailRelay
			password string
		}{{}, {theRelay, "correct horse"}, {theRelay, "battery staple"}, {}, {theRelay, "battery staple"}} {
			hasEmail(e, func(m *config.Email) { m.Relay = c.relay })
			knowsPassword(e, c.password)
			mayLeave(e)
			_, before := r.heard()
			if _, words := w.toDana(fmt.Sprintf("client-%d.example", i)); w.outside.has(words) != 1 {
				t.Fatalf("%d: the email arrived %d times", i, w.outside.has(words))
			}
			var want []mailout.Account
			if c.relay.On() {
				want = []mailout.Account{{Port: 587, Account: smtptalk.Account{Host: "smtp.example.net", User: "crewlet", Password: c.password}}}
			}
			_, sent := r.heard()
			if got := sent[len(before):]; !slices.Equal(got, want) {
				t.Errorf("%d: %d emails went through the relay, want %d with the password of now", i, len(got), len(want))
			}
		}
		w.holds()
	})
}

// AN EMAIL SAYS HOW IT LEFT: encrypted, in the clear, or encrypted to the relay, which is as far as anybody
// here sees. It is how the try went that delivered it, whichever way the ones before it took.
//
// Mutation: keep how the first try went, or how each did; take the relay for the receiver's own server; or
// leave out that an email went in the clear.
func TestAnEmailSaysWhetherItLeftEncrypted(t *testing.T) {
	t.Parallel()
	type try struct {
		said  smtptalk.Result
		relay bool
	}
	over := func(said smtptalk.Result) smtptalk.Result {
		said.Encrypted = true
		return said
	}
	straight := func(said smtptalk.Result) try { return try{said, false} }
	relayed := func(said smtptalk.Result) try { return try{over(said), true} }
	for name, c := range map[string]struct {
		tries []try
		want  email.Encryption
	}{
		"encrypted":                                {[]try{straight(over(saidYes))}, email.EncryptionToServer},
		"in the clear":                             {[]try{straight(saidYes)}, email.EncryptionNone},
		"through the relay":                        {[]try{relayed(saidYes)}, email.EncryptionToRelay},
		"put off encrypted, taken in the clear":    {[]try{straight(over(saidLater)), straight(saidYes)}, email.EncryptionNone},
		"put off in the clear, taken encrypted":    {[]try{straight(saidLater), straight(over(saidYes))}, email.EncryptionToServer},
		"unanswered encrypted, taken in the clear": {[]try{straight(over(saidNothing)), straight(saidYes)}, email.EncryptionNone},
		"put off by the relay, taken in the clear": {[]try{relayed(saidLater), straight(saidYes)}, email.EncryptionNone},
		"put off in the clear, taken by the relay": {[]try{straight(saidLater), relayed(saidYes)}, email.EncryptionToRelay},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := wayOutOf(t, "node-a")
				e := w.servers[0].e
				throughARelay(e)
				var id uuid.UUID
				for i, try := range c.tries {
					w.outside.answers(always(try.said))
					hasEmail(e, func(m *config.Email) {
						if m.Relay = (config.EmailRelay{}); try.relay {
							m.Relay = theRelay
						}
					})
					mayLeave(e)
					if i == 0 {
						id, _ = w.toDana("client-1.example")
					} else {
						w.bookPasses(time.Hour)
					}
					state, want := email.StateWaiting, email.Encryption("")
					if i == len(c.tries)-1 {
						state, want = email.StateDelivered, c.want
					}
					if m := w.servers[0].message(id); m.State != state || m.Tries != i+1 || m.Encryption != want {
						t.Errorf("after %d tries the email is %s and says that it left with %q, want %s and %q", m.Tries, m.State, m.Encryption, state, want)
					}
				}
				w.holds()
			})
		})
	}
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
		r := throughARelay(e)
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
		for _, m := range w.changes.rows(w.Context()) {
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

// WHAT A RELAY SAYS TO ONE LOGIN CUTS NO OTHER EMAIL. Some take so many at once and no more, and turn
// the one too many away while they have all of another email but its end. That one arrives, also
// once `out_25` says the no, and the other goes when the relay takes it.
//
// Mutation: ask before an email's last bytes what `out_25` says, or what the relay said last.
func TestANoToOneLoginCutsNoOtherEmail(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t)
		var r *aRelay
		s := w.starts("node-a", func(e *Engine) {
			out := emailTest{name: emailOutTest, always: true, sends: true, run: e.testEmailOut}
			e.email.tests, e.email.workers = append(e.email.tests, out), append(e.email.workers, e.emailAsker(out))
			r = throughARelay(e)
		})
		goesOn := w.outside.hangs(w.outside.before, "client-1.example")
		_, first := w.toDana("client-1.example")
		if _, sent := r.heard(); w.outside.has(first) != 0 || len(sent) != 1 {
			t.Fatalf("premise: the relay has taken on %d emails, and the first arrived %d times", len(sent), w.outside.has(first))
		}
		r.answers(func(mailout.Account) *smtptalk.NoLogin { return &smtptalk.NoLogin{Why: smtptalk.WhyAway, Code: 421} })
		_, second := w.toDana("client-2.example")
		w.sleeps(emailEvery)
		if held := s.e.emailSendingHeld(); held == nil || held.Name != emailOutTest || s.e.emailRelayShut() == nil {
			t.Fatalf("premise: sending is held back by %+v and %v", held, s.e.emailRelayShut())
		}
		goesOn()
		if n := w.outside.has(first); n != 1 {
			t.Errorf("the email that the relay had but for its end arrived %d times", n)
		}
		r.answers(nil)
		w.bookPasses(time.Hour)
		if n := w.outside.has(second); n != 1 {
			t.Errorf("once the relay takes another login the second email arrived %d times", n)
		}
		w.holds()
	})
}

// A SLOW RELAY KEEPS EVERY PLACE. It has the whole try the next time, as a slow receiver has. But no
// email gets past it, so two places for whoever is behind it would leave the others to nobody.
//
// Mutation: count the receivers behind a slow relay as slow.
func TestASlowRelayKeepsEveryPlace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := wayOutOf(t, "node-a")
		throughARelay(w.servers[0].e)
		var all []string
		var goesOn []func()
		for i := range emailToAnybody {
			domain := fmt.Sprintf("client-%d.example", i)
			goesOn = append(goesOn, w.outside.hangs(w.outside.before, domain))
			_, words := w.toDana(domain)
			all = append(all, words)
		}
		w.sleeps(emailSlowTime + time.Second)
		if busy := w.outside.atWork(); len(busy) != 0 {
			t.Fatalf("premise: two minutes later the relay still has %q", busy)
		}
		for i := 0; len(w.outside.atWork()) < emailToAnybody; i++ {
			if i == 60 {
				t.Fatalf("within an hour a slow relay was asked for %q at once, want all %d", w.outside.atWork(), emailToAnybody)
			}
			w.sleeps(emailEvery)
		}
		w.sleeps(emailSlowTime + time.Second)
		if busy := w.outside.atWork(); len(busy) != emailToAnybody {
			t.Errorf("the next time %q have more than two minutes, want all %d", busy, emailToAnybody)
		}
		for _, on := range goesOn {
			on()
		}
		synctest.Wait()
		for _, words := range all {
			if n := w.outside.has(words); n != 1 {
				t.Errorf("%q arrived %d times", words, n)
			}
		}
		w.holds()
	})
}

// A NAME OR A PASSWORD THAT NOBODY STORED IS CALLED BY ITS NAME, and nobody logs in with half of them.
//
// Mutation: log in with what is there.
func TestAMissingPasswordIsNamed(t *testing.T) {
	t.Parallel()
	for missing, test := range map[string]struct{ user, password string }{
		"RELAY_PASSWORD": {user: "crewlet"},
		"RELAY_USER":     {user: `corp\${RELAY_USER}`, password: "correct horse"},
	} {
		synctest.Test(t, func(t *testing.T) {
			e, _, _ := relayedServer(t)
			e.email.port.relay = &mailout.Relay{Dial: func(context.Context, string) (net.Conn, error) { // the real one
				t.Errorf("without %s somebody goes to log in", missing)
				return nil, errSilentDNS
			}}
			hasEmail(e, func(m *config.Email) { m.Relay.Username = test.user })
			knowsPassword(e, test.password)
			got := e.testEmailOut(t.Context())
			if got.Answer != coord.MailNo || !strings.Contains(got.Said, "Nothing answers for `"+missing+"`") || !strings.Contains(got.Said, "crewlet secrets set") {
				t.Errorf("without %s it is %+v", missing, got)
			}
		})
	}
}
