package engine

import (
	"context"
	"errors"
	"maps"
	"net"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHILE NO DNS SERVER ANSWERS a mail server takes no email and sends none, and says so: the test `dns_answers`.

// fewNames is a DNS that says something of these names alone, and where one begins with a dot of every name below it:
// that there is an entry where the error is nil.
type fewNames struct {
	silentDNS
	says  map[string]error
	asked []string
}

func (f *fewNames) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	f.asked = append(f.asked, name)
	for _, of := range []string{name, name[strings.Index(name, "."):]} {
		switch err, says := f.says[of]; {
		case !says:
		case err != nil:
			return nil, err
		default:
			return []*net.MX{{Host: "mx.example.net."}}, nil
		}
	}
	return nil, errSilentDNS
}

// ANY ANSWER IS ONE, also that there is no such name, and where nobody says anything of a name below the domain of
// the first witness what is said of one below the other's. WHAT A DNS SERVER HAS IN ITS CACHE IS NONE, nor what it is
// in charge of, as it may be of the company's own domain: it says that though it reaches nobody. So each question is
// for a name that nobody asked for before. Without an answer nobody can tell at first, and it is a no after five
// minutes, less half a minute since the test is asked once a minute but never exactly. A question that was broken off
// says nothing of anybody.
//
// Mutations, each red: ask for the company's own domain first; ask for the witnesses' domains, or twice for one name;
// ask for one below the first alone; take "there is none" for a silence, or a silence for an answer; go on asking
// behind an answer; wait for the whole five minutes, or for less than four; count a silence that nobody waited out.
func TestAnyAnswerIsADNSServers(t *testing.T) {
	t.Parallel()
	const one, another = ".gmail.com.", ".outlook.com."
	none := &net.DNSError{Err: "there is none", IsNotFound: true}
	before := map[string]bool{}
	for name, tc := range map[string]struct {
		says  map[string]error
		want  coord.MailAnswer
		below []string
	}{
		"that there is no such name":         {map[string]error{one: none}, coord.MailYes, []string{one}},
		"that there is one":                  {map[string]error{one: nil}, coord.MailYes, []string{one}},
		"something of the second name alone": {map[string]error{another: none}, coord.MailYes, []string{one, another}},
		"what it has in its cache":           {map[string]error{"gmail.com.": nil, "outlook.com.": nil}, coord.MailCantTell, []string{one, another}},
		"what it is in charge of":            {map[string]error{"agents.example.com.": nil, ".agents.example.com.": none}, coord.MailCantTell, []string{one, another}},
		"nothing":                            {nil, coord.MailCantTell, []string{one, another}},
	} {
		e, names := emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc)), &fewNames{says: tc.says}
		meets(e, func(w *emailWorld) { w.names = names })
		got := e.testEmailNames(t.Context())
		var below []string
		for _, asked := range names.asked {
			if before[asked] {
				t.Errorf("where the DNS says %s it is asked for %s once more", name, asked)
			}
			before[asked] = true
			below = append(below, asked[strings.Index(asked, "."):])
		}
		if got.Answer != tc.want || got.Said == "" || !slices.Equal(below, tc.below) {
			t.Errorf("where the DNS says %s, and is asked for %q, the test says %+v; want %q after a name below each of %q", name, names.asked, got, tc.want, tc.below)
		}
	}
	e := emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
	over, end := context.WithCancel(t.Context())
	end()
	if err := e.emailNamesAsked(over); !errors.Is(err, context.Canceled) || !e.email.server.silent.IsZero() {
		t.Errorf("a question that was broken off comes to %v, and counts since %s", err, e.email.server.silent)
	}
	for ago, want := range map[time.Duration]coord.MailAnswer{4 * time.Minute: coord.MailCantTell, 5*time.Minute - time.Second: coord.MailNo} {
		e.email.server.silent = time.Now().Add(-ago)
		if got := e.testEmailNames(t.Context()); got.Answer != want {
			t.Errorf("where nobody has answered for %v the test says %+v, want %q", ago, got, want)
		}
	}
}

// WHOEVER ASKED FIRST MAY BE THE LAST TO GIVE UP: the test asks, and so does each delivery. A silence from before
// somebody else's answer is over, and takes back no yes. A name that was asked for behind that answer counts, though
// the question began before it.
//
// Mutations, each red: let the last one to end have its say; go by when the question began.
func TestASilenceFromBeforeAnAnswerIsOver(t *testing.T) {
	t.Parallel()
	for after, want := range map[time.Duration]coord.MailAnswer{
		emailNameTime + time.Second: coord.MailYes, // while it asks for its second name
		time.Second:                 coord.MailCantTell,
	} {
		synctest.Test(t, func(t *testing.T) {
			e, o := aMailServer(t, coordmem.NewFleet(), "node-a")
			e.startEmail(t.Context())
			defer e.stopEmail()
			time.Sleep(time.Second)
			drops := func(kind string) { o.is(func(o *mailWorld) { o.drops = kind }) }
			drops("MX")
			first := make(chan error, 1)
			go func() { first <- e.emailNamesAsked(t.Context()) }()
			time.Sleep(after)
			drops("")
			second := e.emailNamesAsked(t.Context())
			drops("MX")
			if err := errors.Join(second, <-first); err != nil {
				t.Fatal(err)
			}
			if got := emailSays(e, emailNamesTest); got.Answer != want {
				t.Errorf("behind a question that nobody answered, and another %v after its beginning that was, the test says %+v, want %q", after, got, want)
			}
		})
	}
}

// outages are the two ways in which the DNS finds nobody for a mail server: no DNS server says anything, or one has its
// cache alone, since the line behind it is down.
var outages = map[string]func(o *mailWorld, is bool){
	"nobody says anything": func(o *mailWorld, is bool) { o.silent = is },
	"one has its cache":    func(o *mailWorld, is bool) { o.cut = is },
}

// alarmsFor looks at the two alarms about email that waits, as an operator hears them of e, every ten seconds for
// d: when in it each was first up, and what those say that are up at its end.
//
//fixedwait:bubble
func alarmsFor(t *testing.T, e *Engine, d time.Duration) (first map[statelog.Kind]time.Duration, up map[statelog.Kind]string) {
	t.Helper()
	first = map[statelog.Kind]time.Duration{}
	for passed := statelog.AlarmInterval; passed <= d; passed += statelog.AlarmInterval {
		time.Sleep(statelog.AlarmInterval)
		synctest.Wait()
		read := doorReading(t, e)
		e.emailReading(t.Context(), &read)
		up = map[statelog.Kind]string{}
		for _, a := range statelog.Evaluate(read) {
			if a.Kind != statelog.KindEmailNotTaken && a.Kind != statelog.KindEmailNotSent {
				continue
			}
			if _, was := first[a.Kind]; !was {
				first[a.Kind] = passed
			}
			up[a.Kind] = a.Detail
		}
	}
	return first, up
}

// FIVE MINUTES WITHOUT A DNS SERVER ARE AN ALARM, both ways: nobody reaches the agents, though the door is open,
// and they reach nobody. The server says so of itself within the minute in which it asks, so that no other one
// believes that it takes email, and the alarms say since when nobody answers and where to look. A minute after
// one answers again both are over, and a hiccup of a minute raises neither. EACH SILENCE COUNTS FROM ITS OWN
// BEGINNING: email that was off meanwhile, or a name that led elsewhere, had nobody ask.
//
// Mutations, each red: say no at once, or never; count from the last question; have email stay out only once it
// is a no, or not at all; shut the door; keep since when after an answer, once email went off, or once the name
// leads elsewhere.
func TestFiveMinutesWithoutADNSServerAreAnAlarm(t *testing.T) {
	t.Parallel()
	for name, outage := range outages {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fleet := coordmem.NewFleet()
				e, o := aMailServer(t, fleet, "node-a")
				e.startEmail(t.Context())
				defer e.stopEmail()
				time.Sleep(time.Second)
				silent := func(is bool) { o.is(func(o *mailWorld) { outage(o, is) }) }
				goes := func(when string, want bool) {
					t.Helper()
					synctest.Wait()
					if is := e.mailStatus(); TakesEmail(is) != want || is.Sends != want || !e.emailDoorOpen() {
						t.Errorf("%s the server says that it takes email: %t, and sends it: %t, and its door is %s; want %t of both, and it open",
							when, TakesEmail(is), is.Sends, is.State, want)
					}
				}
				goes("with everybody there", true)

				silent(true)
				if first, _ := alarmsFor(t, e, emailEvery); len(first) != 0 {
					t.Errorf("a minute without a DNS server is an alarm: %v", first)
				}
				goes("after a minute without a DNS server", false)
				silent(false)
				if first, _ := alarmsFor(t, e, statelog.EmailNotTakenAlarm+emailEvery); len(first) != 0 {
					t.Errorf("a minute without a DNS server is an alarm once it is over: %v", first)
				}
				goes("minutes after one answers again", true)

				silent(true)
				alarmsFor(t, e, emailEvery)
				since, said := emailSays(e, emailNamesTest).Asked, emailSays(e, emailNamesTest).Said
				if got := emailSays(e, emailNamesTest); got.Answer != coord.MailCantTell || len(said) > coord.MaxMailSaidBytes {
					t.Errorf("as nobody answers the test says %+v, in %d bytes", got, len(said))
				}
				first, up := alarmsFor(t, e, 7*time.Minute)
				for _, kind := range []statelog.Kind{statelog.KindEmailNotTaken, statelog.KindEmailNotSent} {
					// FROM THE FIRST QUESTION ON, which was less than a minute after the silence began.
					if after, is := first[kind]; !is || after < 4*time.Minute || after > 6*time.Minute {
						t.Errorf("%s is up %v after a minute without a DNS server, and at last %q", kind, after, up[kind])
					}
					for _, want := range []string{since.Format("15:04 on 2 January") + " UTC", "/etc/resolv.conf", "port 53", said} {
						if !strings.Contains(up[kind], want) {
							t.Errorf("%s says %q, without %q", kind, up[kind], want)
						}
					}
				}
				silent(false)
				if _, still := alarmsFor(t, e, emailEvery+statelog.AlarmInterval); len(still) != 0 {
					t.Errorf("a minute after a DNS server answers again an operator is told %q", still)
				}
				goes("a minute after one answers again", true)

				silent(true)
				time.Sleep(7 * time.Minute)
				liftEmailStop(t, fleet, stopEmailOf(t, fleet))
				time.Sleep(emailEvery)
				synctest.Wait()
				if got := emailSays(e, emailNamesTest); got.Answer != coord.MailCantTell {
					t.Errorf("a minute after email went on again nobody has answered for five: %+v", got)
				}
				e.foundEmailTest(t.Context(), emailAddressTest, coord.MailTest{Answer: coord.MailNo, Said: "The name leads elsewhere."})
				e.email.server.mu.Lock()
				counts := e.email.server.silent
				e.email.server.mu.Unlock()
				if !counts.IsZero() {
					t.Errorf("a server that the name doesn't lead to counts a silence since %s", counts)
				}
			})
		})
	}
}

// asksNames has e, before it starts, ask o whether a DNS server answers, as every mail server does.
func asksNames(t *testing.T, e *Engine, o *mailWorld) {
	t.Helper()
	meets(e, func(w *emailWorld) { w.names = o })
	others := e.email.tests
	e.email.tests = nil
	asks := testsCalled(t, e, emailNamesTest)[0]
	e.email.tests, e.email.workers = append(others, asks), append(e.email.workers, e.emailAsker(asks))
}

// NO EMAIL IS TRIED WHILE NO DNS SERVER ANSWERS, for however long: none uses up one of its tries, none is given
// up, and whoever waits for an answer gets that and not the fixed sentence. A SILENCE THAT BEGAN SINCE THE TEST
// SAID YES is found right before the claim, since the first one ends the promise to whoever waits. Once a DNS
// server answers again what waited leaves in that minute, each email once.
//
// Mutations, each red: go by the last answer of the test alone; hold back nothing while it can't tell; have the
// lanes wait for their own next look.
func TestNoEmailIsTriedWithoutADNSServer(t *testing.T) {
	t.Parallel()
	for name, outage := range outages {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w, o := wayOutOf(t), aWorld(mailOne)
				o.answers, o.has["MX agents.example.com"] = time.Second/10, []string{"10 mx.agents.example.com."}
				s := w.starts("node-a", func(e *Engine) { asksNames(t, e, o) })
				silent := func(is bool) { o.is(func(o *mailWorld) { outage(o, is) }) }
				w.outside.answers(func(string, int) (said smtptalk.Result) { // as [mailout.Road] has it
					said = saidYes
					o.is(func(o *mailWorld) {
						if o.silent || o.cut {
							said = smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepGreeting, Text: "no DNS server answered"}
						}
					})
					return said
				})
				w.sleeps(time.Second)
				in := s.takes(email.WhoOutsider, "maya")
				silent(true)
				if got := emailSays(s.e, emailNamesTest); got.Answer != coord.MailYes {
					t.Fatalf("premise: the test said %+v before the silence began", got)
				}
				w.turns()
				w.toDana("colleague.example")
				w.sleeps(time.Second)
				untried := func(when string) {
					t.Helper()
					synctest.Wait()
					for _, m := range w.changes.rows(t.Context()) {
						if _, ours := w.wrote[m.ID]; ours && (m.Tries != 0 || m.State != email.StateWaiting && m.State != email.StateChecking) {
							t.Errorf("%s an email is %q for %q, after %d tries", when, m.State, m.Reason, m.Tries)
						}
					}
					if m := s.message(in); len(w.outside.talks) != 0 || m.AnswerBy.IsZero() && !m.Late {
						t.Errorf("%s these were tried: %v, and whoever wrote is promised an answer by %s", when, w.outside.talks, m.AnswerBy)
					}
				}
				untried("as the silence begins")
				for range 3 * 24 / 3 {
					w.bookPasses(3 * time.Hour)
				}
				untried("after three days")

				_, last := w.toDana("client-9.example")
				w.sleeps(emailEvery)
				untried("three days later")
				silent(false)
				w.sleeps(emailEvery)
				if n := w.outside.has(last); n != 1 {
					t.Errorf("within the minute in which a DNS server answers again what waited arrived %d times", n)
				}
				w.comesToRest(nil)
				if want := map[string]int{answerNo(1): 1, answerNo(2): 1, last: 1}; !maps.Equal(w.outside.arrived, want) {
					t.Errorf("once a DNS server answers again %v arrived, want %v", w.outside.arrived, want)
				}
				w.holds()
			})
		})
	}
}

// A SHORT SILENCE HOLDS AN EMAIL BACK FOR A MINUTE AT MOST once it is over. The step that met it right before its claim
// did nothing, so it is no step that failed and has to rest: the test asks every minute, and has the email leave with
// its first yes.
//
// Mutation: pass over an email for a minute whose step ended since nothing may leave.
func TestAShortSilenceHoldsNoEmailBackForLong(t *testing.T) {
	t.Parallel()
	for _, lasts := range []time.Duration{2 * time.Second, 20 * time.Second, 47 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			w, o := wayOutOf(t), aWorld(mailOne)
			s := w.starts("node-a", func(e *Engine) { asksNames(t, e, o) })
			silent := func(is bool) { o.is(func(o *mailWorld) { o.silent = is }) }
			w.sleeps(time.Second)
			silent(true)
			_, words := w.toDana("colleague.example")
			w.sleeps(lasts)
			if got := emailSays(s.e, emailNamesTest); got.Answer != coord.MailCantTell || w.outside.has(words) != 0 {
				t.Fatalf("premise: in a silence the test said %+v, and an email arrived %d times", got, w.outside.has(words))
			}
			silent(false)
			w.sleeps(emailEvery)
			if n := w.outside.has(words); n != 1 {
				t.Errorf("a minute after a silence of %v an email arrived %d times", lasts, n)
			}
			w.comesToRest(nil)
			w.holds()
		})
	}
}

// THROUGH A RELAY EMAILS GO ON LEAVING, since the machine's own resolver looks up its name. Only what comes in
// waits, and that is all that the test says of it then. Nobody waits for a DNS server before an email is
// claimed either, and that way out can be in order while none answers.
//
// Mutations, each red: hold back what leaves through a relay; ask before a claim there too; say of it that
// nothing leaves; find that way in order only once a DNS server answers.
func TestARelayNeedsNoDNSServer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w, o := wayOutOf(t), aWorld(mailOne)
		o.drops = "MX" // each question takes as long as anybody waits
		s := w.starts("node-a", func(e *Engine) {
			asksNames(t, e, o)
			throughARelay(e)
		})
		w.sleeps(7 * time.Minute)
		got := emailSays(s.e, emailNamesTest)
		if got.Answer != coord.MailNo || !strings.Contains(got.Said, "takes none for now") || strings.Contains(got.Said, "agents") {
			t.Errorf("beside a relay the test says %+v", got)
		}
		_, words := w.toDana("colleague.example")
		w.sleeps(time.Second)
		if n, held := w.outside.has(words), s.e.emailSendingHeld(); n != 1 || held != nil || !s.e.mailStatus().Sends {
			t.Errorf("an email through the relay arrived %d times, sending is held back by %+v, and the server says that it sends: %t", n, held,
				s.e.mailStatus().Sends)
		}

		s.e.email.server.mu.Lock()
		s.e.email.server.proven = emailLeavesBy{}
		s.e.email.server.mu.Unlock()
		for _, answer := range []coord.MailAnswer{coord.MailYes, coord.MailCantTell} {
			s.e.foundEmailTest(t.Context(), emailAddressTest, coord.MailTest{Answer: answer, Said: "As it is."})
		}
		if held := s.e.emailSendingHeld(); held != nil {
			t.Errorf("once the way through a relay was in order sending is held back by %+v", held)
		}
	})
}

// WHOEVER HAS AN EMAIL BUT FOR ITS LAST BYTES GETS THESE, though the next one would find no way: no DNS server
// answers, or port 25 is shut. The no of a test that says who this server is holds them back all the same,
// also behind the no of one of these two.
//
// Mutations, each red: ask before the last bytes whether a DNS server answers; look only at the first test that
// holds back sending.
func TestTheLastBytesAskNotForTheNextWay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		e.email.signing.key = signingKey()
		all := []string{emailNamesTest, emailAddressTest, "dns", "reverse_name", emailOutTest}
		e.email.tests = testsCalled(t, e, all...)
		for _, no := range [][]string{nil, {emailNamesTest}, {emailOutTest}, {emailNamesTest, emailOutTest},
			{emailAddressTest}, {emailNamesTest, "dns"}, {emailNamesTest, "reverse_name", emailOutTest}} {
			mayLeave(e)
			for _, name := range all {
				found := coord.MailTest{Name: name, Answer: coord.MailYes}
				if slices.Contains(no, name) {
					found.Answer, found.Said = coord.MailNo, "A no of "+name+"."
				}
				e.email.server.found[name] = emailFound{of: e.Company(), MailTest: found}
			}
			want := ""
			for _, name := range no {
				if name != emailNamesTest && name != emailOutTest {
					want = "A no of " + name + "."
				}
			}
			got := ""
			if err := e.emailForbidden(); err != nil {
				got = err.Error()
			}
			if got != want || e.emailMayLeave() != (len(no) == 0) {
				t.Errorf("with a no of %q the last bytes are kept back by %q, want %q, and the next email leaves: %t", no, got, want, e.emailMayLeave())
			}
		}
	})
}
