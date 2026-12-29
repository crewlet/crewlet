package engine

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/statelog"
)

// crowdedServer is a mail server that takes email, and whoever comes to its port.
type crowdedServer struct {
	*testing.T
	e *Engine
	l *emailListener
}

func newCrowdedServer(t *testing.T) *crowdedServer {
	t.Helper()
	s := &crowdedServer{T: t, e: readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))}
	s.e.email.server.state, s.e.email.server.found = coord.MailOpen, map[string]emailFound{}
	for _, name := range []string{emailModelTest, emailSecondModelTest, emailRoomTest} {
		s.finds(name, coord.MailYes, "All is well.")
	}
	s.l = &emailListener{door: door.New(s.e.emailDoorOptions(newSharedBook()))}
	s.e.email.entrance.at = s.l
	return s
}

// finds has the test called name have answered so.
func (s *crowdedServer) finds(name string, answer coord.MailAnswer, said string) {
	s.e.email.server.found[name] = emailFound{of: s.e.Company(), MailTest: coord.MailTest{Name: name, Answer: answer, Said: said}}
}

// comes is a talk with somebody from an address who gets in and stays.
func (s *crowdedServer) comes(network, host byte) *door.Talk {
	s.Helper()
	talk := s.l.door.Talk()
	if said := talk.Connect(s.Context(), netip.AddrFrom4([4]byte{94, 1, network, host})); said.Code != 250 {
		s.Fatalf("whoever comes from network %d hears %d %s", network, said.Code, said.Text)
	}
	return talk
}

// fills has strangers take every connection that they can have, until they leave.
func (s *crowdedServer) fills() (talks []*door.Talk, leave func()) {
	s.Helper()
	for network := range byte(18) {
		for host := range byte(10) {
			talks = append(talks, s.comes(network, host))
		}
	}
	return talks, func() {
		for _, talk := range talks {
			talk.End()
		}
	}
}

// letsPass lets time go by, in which the alarms are looked at every ten seconds, and is what an operator is
// told of email that isn't taken, for the first time in it and at its end.
//
//fixedwait:bubble
func (s *crowdedServer) letsPass(d time.Duration) (first time.Duration, at string) {
	s.Helper()
	for passed := statelog.AlarmInterval; passed <= d; passed += statelog.AlarmInterval {
		time.Sleep(statelog.AlarmInterval)
		at = ""
		for _, a := range statelog.Evaluate(doorReading(s.T, s.e)) {
			if a.Kind == statelog.KindEmailNotTaken {
				at = a.Detail
			}
		}
		if at != "" && first == 0 {
			first = passed
		}
	}
	return first, at
}

// OTHERS WHO HAVE THE WHOLE PORT ARE AN ALARM once strangers have found no room there for five minutes: how
// many hold it, from how many networks and since when, and what to do. HOW THE PORT STANDS DECIDES THAT, and
// no visitor: neither does a place that is free for a moment end it, nor a stranger who begins an email.
// It is over within three minutes after they have left. The server's status, by which the others go too,
// has it a minute after it began, in the place of the test `room`.
//
// Mutations, each red: leave a full port out of the status or the alarm; begin the five minutes with the
// status; end them with whoever begins an email, or as a place comes free; count networks by address; say
// it in the first minute.
func TestAPortThatOthersHoldIsAnAlarm(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newCrowdedServer(t)
		if _, told := s.letsPass(10 * time.Minute); told != "" {
			t.Fatalf("premise: before anybody came an operator is told %q", told)
		}
		began := time.Now()
		talks, leave := s.fills()
		if s.letsPass(40 * time.Second); !TakesEmail(s.e.mailStatus()) {
			t.Errorf("after forty seconds the status says %+v", s.e.mailStatus().Tests)
		}
		if s.letsPass(100 * time.Second); TakesEmail(s.e.mailStatus()) {
			t.Error("strangers have found no room for two minutes, and the status says that this server takes email")
		}

		talks[0].End()
		time.Sleep(time.Second)
		talks[0] = s.comes(200, 1)
		if said := talks[0].Mail(t.Context(), smtptalk.Envelope{}); said.Code != 250 {
			t.Fatalf("premise: a stranger who begins an email hears %d %s", said.Code, said.Text)
		}
		first, told := s.letsPass(4 * time.Minute)
		if first += time.Since(began) - 4*time.Minute; first <= statelog.EmailNotTakenAlarm || first > statelog.EmailNotTakenAlarm+20*time.Second {
			t.Errorf("an operator is told after %v", first)
		}
		for _, want := range []string{
			began.UTC().Format("Since 15:04 on 2 January UTC"), "19 networks that it doesn't know have 180 of its 200 connections",
			"Shut those networks out in its firewall", "wait",
		} {
			if !strings.Contains(told, want) {
				t.Errorf("an operator is told %q, without %q", told, want)
			}
		}
		if said := emailSays(s.e, emailRoomTest); said.Answer != coord.MailNo || len(said.Said) > coord.MaxMailSaidBytes || !strings.Contains(told, said.Said) {
			t.Errorf("the status says %+v, and an operator is told %q", said, told)
		}

		leave()
		if _, told := s.letsPass(3 * time.Minute); told != "" || !TakesEmail(s.e.mailStatus()) {
			t.Errorf("three minutes after they left the status says %+v, and an operator is told %q", s.e.mailStatus().Tests, told)
		}
	})
}

// FOUR MINUTES ARE NONE, however long it takes until they count as over, nor is anything while another server
// takes email: whoever finds no room here goes there. The places at the check are held like the port, and a
// disk without room is said first, since no firewall helps against that.
//
// Mutations, each red: count the time in which there is room again, in the alarm or in the status; go by
// this server alone; leave out the check; say who fills the server over the no of the disk.
func TestAFullPortIsNoAlarmForFourMinutes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newCrowdedServer(t)
		_, leave := s.fills()
		s.letsPass(40 * time.Second)
		leave()
		if s.letsPass(30 * time.Second); !TakesEmail(s.e.mailStatus()) {
			t.Errorf("strangers had no room for forty seconds, and half a minute later the status says %+v", s.e.mailStatus().Tests)
		}
		s.letsPass(time.Minute)

		_, leave = s.fills()
		if first, _ := s.letsPass(4 * time.Minute); first != 0 {
			t.Errorf("an operator is told after %v", first)
		}
		leave()
		if first, told := s.letsPass(time.Hour); first != 0 {
			t.Errorf("strangers had no room for four minutes, and %v later an operator is told %q", first, told)
		}

		_, leave = s.fills()
		for range 20 {
			fleetOf(t, s.e, map[string]*coord.NodeStatusRecord{"node-b": {Mail: &coord.MailStatus{Carries: 1, State: coord.MailOpen}}})
			if first, told := s.letsPass(time.Minute / 2); first != 0 { // within the presence of the other one
				t.Fatalf("beside a server that takes email an operator is told %q", told)
			}
		}
		s.finds(emailRoomTest, coord.MailNo, "The disk is full.")
		if said := emailSays(s.e, emailRoomTest).Said; said != "The disk is full." {
			t.Errorf("on a full disk the status says %q", said)
		}
		leave()
	})
	said := filledBy(&door.Full{AtCheck: true, Held: 8, Most: 12, Networks: 1})
	if len(said) > coord.MaxMailSaidBytes || !strings.Contains(said, "at this server's check: 1 network that it doesn't know has 8 of its 12 places.") {
		t.Errorf("where strangers have all places at the check the status says %q", said)
	}
}

// AN OPERATOR HEARS WHAT KEEPS EMAIL OUT NOW: whoever has filled a server by the time when what kept it shut is
// mended is named at once, and it counts from when he came.
//
// Mutation: say it by the tests, which all say yes by then.
func TestWhoFillsAServerIsNamedAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newCrowdedServer(t)
		s.finds(emailModelTest, coord.MailNo, "It is at its limit.")
		if _, told := s.letsPass(10 * time.Minute); !strings.Contains(told, "It is at its limit.") {
			t.Fatalf("premise: with a model at its limit an operator is told %q", told)
		}
		s.finds(emailModelTest, coord.MailYes, "All is well.")
		_, leave := s.fills()
		defer leave()
		time.Sleep(20 * time.Second)
		if got := doorReading(t, s.e); got.EmailShutFor != 20*time.Second || !strings.Contains(got.EmailShutWhy, "18 networks that it doesn't know have 180") {
			t.Errorf("twenty seconds after strangers filled it an operator is told %q for %v", got.EmailShutWhy, got.EmailShutFor)
		}
	})
}

// WHOEVER SAYS NOTHING WHILE OTHERS FIND NO ROOM IS TOLD GOODBYE, as every talk is once what it runs under is
// over (internal/email/mailserver). One who comes later has his ten seconds too.
//
// Mutations, each red: tell the door nothing of how a talk ends; let the talk go on under what the port has.
func TestATalkIsOverOnceItsDoorWantsThat(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newCrowdedServer(t)
		over := map[byte]time.Duration{}
		begin := time.Now()
		says := func(network byte) {
			s.l.talk(t.Context(), func(ctx context.Context, talk *door.Talk) {
				talk.Connect(ctx, netip.AddrFrom4([4]byte{94, 2, network, 1}))
				select {
				case <-ctx.Done():
				case <-time.After(time.Hour):
				}
				over[network] = time.Since(begin)
			})
		}
		done := make(chan struct{})
		go func() { defer close(done); says(1) }()
		synctest.Wait()
		for network := range byte(18) {
			for host := range byte(10) {
				if network > 0 || host > 0 {
					s.comes(network, host)
				}
			}
		}
		<-done
		says(2) // his place is free now, and the next one takes it
		if over[1] != 10*time.Second || over[2] != 20*time.Second {
			t.Errorf("two who say nothing at a full port are told goodbye after %v", over)
		}
	})
}
