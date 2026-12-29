package door

import (
	"context"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// TestAShortageIsAStateAndNoVisitor: strangers find no room from the moment the last place that they can
// have is taken. One that comes free now and then ends that no more than somebody who gets in, and it is
// over once there was room for as long as there was none, or for half a minute.
func TestAShortageIsAStateAndNoVisitor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, begin := newCrowd(5, 2, 2), time.Now()
		enter := func() *place {
			t.Helper()
			p, _ := c.enter(ip("94.1.1.1"))
			if p == nil {
				t.Fatal("there is no room")
			}
			return p
		}
		says := func(when string, since time.Time) {
			t.Helper()
			got := c.shortFor()
			if since.IsZero() && got != nil || !since.IsZero() && (got == nil || !got.Since.Equal(since)) {
				t.Errorf("%s after %v strangers find no room as %+v says, want since %v", when, time.Since(begin), got, since)
			}
		}
		says("before anybody came,", time.Time{})
		enter()
		other, _ := c.enter(ip("94.1.2.1"))
		time.Sleep(time.Hour)
		says("while one is free,", time.Time{})

		third, full := enter(), time.Now()
		says("as the last is taken,", full)
		for range 30 { // five minutes in which there is room for a second of each ten
			time.Sleep(9 * time.Second)
			third.leave()
			time.Sleep(time.Second)
			third = enter()
			says("where each is taken again,", full)
		}
		time.Sleep(9 * time.Second)
		third.leave()
		time.Sleep(makesUp - time.Second)
		says("with room for less than half a minute,", full)
		time.Sleep(time.Second)
		says("with room for half a minute,", time.Time{})

		third, full = enter(), time.Now()
		time.Sleep(3 * time.Second)
		third.leave()
		time.Sleep(2 * time.Second)
		says("where some came together a moment ago,", full)
		time.Sleep(time.Second)
		says("where it is as long ago as it lasted,", time.Time{})

		// Where there is room for more than half of the time it is over again and again.
		for range 30 {
			third, full = enter(), time.Now()
			time.Sleep(10 * time.Second)
			third.leave()
			says("where there is room most of the time,", full)
			time.Sleep(11 * time.Second)
		}
		other.leave()
	})
}

// waiting is a talk with somebody from an address who has been let in, and whether he was told goodbye.
func waiting(t *testing.T, d *Door, from string) (*Talk, *atomic.Int32) {
	t.Helper()
	told, talk := new(atomic.Int32), d.Talk()
	talk.HangUp = func() { told.Add(1) }
	if said := talk.Connect(t.Context(), netip.MustParseAddr(from)); said.Code != yes {
		t.Fatalf("one from %s hears %d %s", from, said.Code, said.Text)
	}
	return talk, told
}

// fillUp has so many strangers connect whom nobody can end, ten of each network.
func fillUp(t *testing.T, d *Door, many int) (talks []*Talk) {
	t.Helper()
	for i := range many {
		talk := d.Talk()
		if said := talk.Connect(t.Context(), netip.AddrFrom4([4]byte{94, 2, byte(i / maxOfNetwork), byte(i % maxOfNetwork)})); said.Code != yes {
			t.Fatalf("number %d hears %d %s", i, said.Code, said.Text)
		}
		talks = append(talks, talk)
	}
	return talks
}

// TestWhoSaysNothingGivesWay while others find no room, ten seconds after he had the word last: before he
// has begun an email and in the middle of one. While there is room he may take his time, nobody goes for
// others who has said something or whom this server keeps waiting, and nobody does who is known.
func TestWhoSaysNothingGivesWay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		d := w.door()
		d.know(ip("94.3.9.1"))
		silent, silentTold := waiting(t, d, "94.3.1.1")
		_, knownTold := waiting(t, d, "94.3.9.1")
		halfway, halfwayTold := waiting(t, d, "94.3.2.1")
		envelope := smtptalk.Envelope{Helo: "mail.customer.example", From: address("tom@customer.example")}
		halfway.Mail(t.Context(), envelope)
		time.Sleep(time.Hour)
		if silentTold.Load()+halfwayTold.Load() != 0 {
			t.Error("somebody was told goodbye while there is room for everybody")
		}

		late, lateTold := waiting(t, d, "94.3.3.1")
		others := fillUp(t, d, 170)
		time.Sleep(quietTime - time.Second)
		active, activeTold := waiting(t, d, "94.3.4.1")
		if silentTold.Load()+halfwayTold.Load() != 0 {
			t.Error("somebody was told goodbye while there are six more places")
		}
		for i := range 6 { // the last that strangers can have
			waiting(t, d, fmt.Sprintf("94.4.%d.1", i))
		}
		if silentTold.Load() != 1 || halfwayTold.Load() != 1 || lateTold.Load() != 0 {
			t.Errorf("as the last place is taken two who have said nothing for an hour are told goodbye %d and %d times, and one of nine seconds %d",
				silentTold.Load(), halfwayTold.Load(), lateTold.Load())
		}
		pass := func(d time.Duration) { time.Sleep(d); synctest.Wait() } // so that whoever is to go then has been told
		pass(time.Second)
		if lateTold.Load() != 1 {
			t.Error("the third goes on after ten seconds without a word")
		}
		for range 5 { // within each ten seconds one word
			active.Mail(t.Context(), envelope)
			pass(quietTime - time.Second)
		}
		w.now = func() error { time.Sleep(4 * time.Second); return nil } // this server takes its time
		active.Mail(t.Context(), envelope)
		if activeTold.Load() != 0 {
			t.Error("somebody was told goodbye who says something every nine seconds")
		}
		pass(quietTime)
		if activeTold.Load() != 1 || silentTold.Load() != 1 || halfwayTold.Load() != 1 || lateTold.Load() != 1 {
			t.Errorf("each of four who say nothing is told goodbye once, and they were %d, %d, %d and %d times",
				activeTold.Load(), silentTold.Load(), halfwayTold.Load(), lateTold.Load())
		}
		if knownTold.Load() != 0 {
			t.Error("somebody whose network is known was told goodbye")
		}

		for _, talk := range slices.Concat(others, []*Talk{silent, halfway, late, active}) {
			talk.End()
		}
		_, laterTold := waiting(t, d, "94.3.5.1")
		pass(time.Hour)
		if laterTold.Load() != 0 {
			t.Error("somebody was told goodbye once there was room again")
		}
	})
}

// TestWhoGoesOnWithAnEmailStays while others find no room, for as long as he likes: he has to name somebody
// or send a piece of its text within each ten seconds, and what he waits for may take longer. Wherever
// he falls silent he is told goodbye ten seconds later: behind the answer to his email, behind a
// recipient and in the middle of a text.
func TestWhoGoesOnWithAnEmailStays(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		d := w.door()
		w.takes(12*time.Second, email.WordFine)
		fillUp(t, d, 179)
		begins := func() (*Talk, *atomic.Int32) {
			talk, told := waiting(t, d, "94.3.1.1")
			talk.Mail(t.Context(), smtptalk.Envelope{Helo: "mail.customer.example", From: address("tom@customer.example")})
			return talk, told
		}
		names := func(talk *Talk, name string) {
			if said := talk.Rcpt(t.Context(), address(name+"@"+domain)); said.Code != yes {
				t.Fatalf("whoever names %s hears %d %s", name, said.Code, said.Text)
			}
		}
		pause := func() { time.Sleep(quietTime - time.Second) }
		fallsSilent := func(where string, talk *Talk, told *atomic.Int32) {
			t.Helper()
			before := told.Load()
			time.Sleep(quietTime)
			if synctest.Wait(); before != 0 || told.Load() != 1 {
				t.Errorf("%s one was told goodbye %d times before he fell silent, and %d ten seconds later", where, before, told.Load())
			}
			talk.End()
		}

		talk, told := begins()
		for _, name := range []string{"maya", "ben", "kim"} {
			pause()
			names(talk, name)
		}
		left := 3
		w.hears(talk.Message(t.Context(), smtptalk.Envelope{}, readerFunc(func(into []byte) (int, error) {
			if pause(); left == 0 {
				return 0, io.EOF
			}
			left--
			return copy(into, question), nil
		})), Accepted)
		fallsSilent("behind an answer", talk, told)

		talk, told = begins()
		names(talk, "maya")
		fallsSilent("behind a recipient", talk, told)

		talk, _ = begins()
		names(talk, "maya")
		began := time.Now()
		ctx, hangUp := context.WithTimeout(t.Context(), time.Hour)
		defer hangUp()
		talk.HangUp = hangUp
		w.hears(talk.Message(ctx, smtptalk.Envelope{}, io.MultiReader(strings.NewReader(question), readerFunc(func([]byte) (int, error) {
			<-ctx.Done()
			return 0, ctx.Err()
		}))), Unfinished)
		if took := time.Since(began); took != quietTime {
			t.Errorf("a text of which nothing more comes is over after %v", took)
		}
	})
}

// TestWhoIsKnownIsNoStrangerAnyMore: from the moment on in which somebody known has written from a network, those
// who are in from there already give a stranger room, are not said to hold the server, and may stay.
func TestWhoIsKnownIsNoStrangerAnyMore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newWorld(t).door()
		_, told := waiting(t, d, "94.3.9.1")
		fillUp(t, d, 179)
		time.Sleep(time.Second)
		if got := d.Full(); got == nil || got.Held != 180 || got.Networks != 19 {
			t.Fatalf("premise: strangers have their whole part, and the door says %+v", got)
		}
		d.know(ip("94.3.9.1"))
		waiting(t, d, "94.3.1.1")
		if got := d.Full(); got == nil || got.Held != 180 || got.Networks != 19 {
			t.Errorf("one of 180 strangers is known now and another one has come, and the door says %+v", got)
		}
		time.Sleep(time.Hour)
		if synctest.Wait(); told.Load() != 0 {
			t.Error("somebody was told goodbye whose network is known by now")
		}
	})
}

// TestTheDoorSaysWhoHasItsRoom: since when strangers have found none, at the port before the check, how much
// of it they had when there was none last, and from how many networks they came, of which a customer's with
// a /48 is one. One that is known is not among them. A stranger who begins to bring an email changes nothing.
func TestTheDoorSaysWhoHasItsRoom(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		d := w.door()
		if d.Full() != nil {
			t.Error("a door that nobody came to is full")
		}
		var places []*place
		for i := range 4 {
			for _, n := range []email.Network{ip(fmt.Sprintf("2606:4700:%x:1::1", i)), ip(fmt.Sprintf("2606:4700:%x:2::1", i))} {
				p, _ := d.places.enter(n)
				places = append(places, p)
			}
		}
		check := time.Now()
		time.Sleep(time.Minute)
		if got := d.Full(); got == nil || *got != (Full{AtCheck: true, Since: check, Held: 8, Most: 12, Networks: 4}) {
			t.Errorf("while strangers have all places at the check the door says %+v", got)
		}

		d.know(ip("93.184.216.14"))
		waiting(t, d, "93.184.216.14")
		talks := fillUp(t, d, 180)
		port := time.Now()
		time.Sleep(time.Minute)
		w.hears(talks[0].Mail(t.Context(), smtptalk.Envelope{}), Open)
		if got := d.Full(); got == nil || *got != (Full{Since: port, Held: 180, Most: 200, Networks: 18}) {
			t.Errorf("once strangers have all connections too the door says %+v", got)
		}
		for _, talk := range talks[:15] {
			talk.End()
		}
		if got := d.Full(); got == nil || *got != (Full{Since: port, Held: 180, Most: 200, Networks: 18}) {
			t.Errorf("a moment after fifteen have left the door says %+v", got)
		}
		time.Sleep(makesUp)
		if got := d.Full(); got == nil || !got.AtCheck {
			t.Errorf("once there is room at the port again the door says %+v", got)
		}
		for _, p := range places {
			p.leave()
		}
		time.Sleep(makesUp)
		if got := d.Full(); got != nil {
			t.Errorf("once there is room again everywhere the door says %+v", got)
		}
	})
}
