package door

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// TestAShortageIsAStateAndNoVisitor: strangers find no room from the moment on in which the last place that
// they can have is taken. One that comes free now and then ends that no more than somebody who gets in. It
// is over once there was room for as long as there was none, or for two and a half minutes. What is told
// of it is the time in which there was none.
func TestAShortageIsAStateAndNoVisitor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, begin := newCrowd(5, bounds{2, 2}, 2), time.Now()
		enter := func() *place {
			t.Helper()
			p, _ := c.enter(ip("94.1.1.1"))
			if p == nil {
				t.Fatal("there is no room")
			}
			return p
		}
		says := func(when string, since time.Time, without time.Duration) {
			t.Helper()
			if got := c.short.full(); got == nil || !got.Since.Equal(since) || got.For != without {
				t.Errorf("%s after %v strangers find no room as %+v says, want since %v, and for %v", when, time.Since(begin), got, since, without)
			}
		}
		over := func(when string) {
			t.Helper()
			if got := c.short.full(); got != nil {
				t.Errorf("%s after %v strangers find no room as %+v says", when, time.Since(begin), got)
			}
		}
		over("before anybody came,")
		enter()
		c.enter(ip("94.1.2.1"))
		time.Sleep(time.Hour)
		over("while one is free,")

		third, full := enter(), time.Now()
		says("as the last is taken,", full, 0)
		var without time.Duration
		held := func(long, free time.Duration) {
			time.Sleep(long)
			third.leave()
			without += long
			time.Sleep(free)
		}
		for _, free := range []time.Duration{time.Second, time.Minute / 2, makesUp - time.Second} {
			for range 5 { // five minutes each time, with room at their end
				held(5*time.Minute-free, free)
				third = enter()
				says("where each is taken again,", full, without)
			}
		}
		held(time.Hour, makesUp-time.Second)
		says("a second before there was room for long enough,", full, without)
		time.Sleep(time.Second)
		over("once there was room for long enough,")

		third, full, without = enter(), time.Now(), 0
		held(3*time.Second, 2*time.Second)
		says("where some came together a moment ago,", full, without)
		time.Sleep(time.Second)
		over("where it is as long ago as it lasted,")

		// Where there is room for more than half of the time it is over again and again.
		for range 30 {
			third, full, without = enter(), time.Now(), 0
			held(10*time.Second, 0)
			says("where there is room most of the time,", full, without)
			time.Sleep(11 * time.Second)
		}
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
			t.Error("somebody whose address is known was told goodbye")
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

// TestWhoIsKnownIsNoStrangerAnyMore: from the moment on in which somebody known has written from an address, those
// who are in from there already give a stranger room, are not said to hold the server, and may stay.
func TestWhoIsKnownIsNoStrangerAnyMore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newWorld(t).door()
		_, told := waiting(t, d, "94.3.9.1")
		fillUp(t, d, 179)
		time.Sleep(time.Second)
		if got := d.Full(); got == nil || got.Held != 180 || len(got.From) != 19 {
			t.Fatalf("premise: strangers have their whole part, and the door says %+v", got)
		}
		d.know(ip("94.3.9.1"))
		waiting(t, d, "94.3.1.1")
		if got := d.Full(); got == nil || got.Held != 180 || !slices.Contains(got.From, Holder{ip("94.3.1.1")[email.Near], 1}) ||
			slices.Contains(got.From, Holder{ip("94.3.9.1")[email.Near], 1}) {
			t.Errorf("one of 180 strangers is known now and another one has come, and the door says %+v", got)
		}
		time.Sleep(time.Hour)
		if synctest.Wait(); told.Load() != 0 {
			t.Error("somebody was told goodbye whose address is known by now")
		}
	})
}

// TestTheDoorSaysWhoHasItsRoom: how much of it strangers had where they found none last, and which networks they
// came from, the one with the most first, of which a customer's with a /48 is one. One that is known is not
// among them, and a stranger who begins to bring an email changes nothing. THE PORT AND THE CHECK ARE ONE
// SHORTAGE: where the one is full behind the other nothing begins anew, and the port is named first, which
// nobody gets past.
func TestTheDoorSaysWhoHasItsRoom(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		d := w.door()
		if d.Full() != nil {
			t.Error("a door that nobody came to is full")
		}
		says := func(when string, want Full) {
			t.Helper()
			if got := d.Full(); !reflect.DeepEqual(got, &want) {
				t.Errorf("%s the door says %+v, want %+v", when, got, want)
			}
		}
		since := time.Now()
		check := Full{Since: since, For: 10 * time.Minute, AtCheck: true, Most: 12, Kept: 4, Held: 8}
		var places []*place
		for _, from := range []string{"94.5.1.1", "2606:4700:2:1::1", "2606:4700:1:1::1", "2606:4700:1:1::2", "2606:4700:1:2::1", "94.5.2.1", "94.5.2.2", "94.5.3.1"} {
			p, _ := d.places.enter(ip(from))
			places = append(places, p)
		}
		for i, prefix := range []string{"2606:4700:1::/48", "94.5.2.0/24", "94.5.1.0/24", "94.5.3.0/24", "2606:4700:2::/48"} {
			check.From = append(check.From, Holder{netip.MustParsePrefix(prefix), []int{3, 2, 1, 1, 1}[i]})
		}
		time.Sleep(10 * time.Minute)
		says("while strangers have all places at the check", check)

		d.know(ip("93.184.216.14"))
		waiting(t, d, "93.184.216.14")
		talks := fillUp(t, d, 180)
		w.hears(talks[0].Mail(t.Context(), smtptalk.Envelope{}), Open)
		port := Full{Since: since, For: 10 * time.Minute, Most: 200, Kept: 20, Held: 180}
		for i := range 18 {
			port.From = append(port.From, Holder{ip(fmt.Sprintf("94.2.%d.1", i))[email.Near], 10})
		}
		says("once they have all connections too", port)
		talks[0].End()
		says("while the port has room again", check)
		talks[0] = fillUp(t, d, 1)[0]
		for _, p := range places {
			p.leave()
		}
		says("while the check has room again", port)

		time.Sleep(time.Minute)
		port.For += time.Minute
		for _, talk := range talks[:15] {
			talk.End()
		}
		time.Sleep(makesUp - time.Second)
		says("until there was room for long enough", port)
		time.Sleep(time.Second)
		if got := d.Full(); got != nil {
			t.Errorf("once there is room again everywhere the door says %+v", got)
		}
	})
}

// TestAnOperatorIsToldWhomHeCanShutOut: he shuts out what he is told, so nobody is in it whom the company has
// got email from, and one who comes from another network each time is not a hundred lines of it. Strangers are named by
// their network, or by the /32 around it once those in there have more than one customer could; and beside one that is
// known by the widest block that he is not in, which for a neighbour of his is the address alone.
//
// Mutations, each red: name by the network beside a known one too; roll up a /32 whatever its networks have, or
// never; roll up one that a known one is in.
func TestAnOperatorIsToldWhomHeCanShutOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newWorld(t).door()
		c := d.connections
		d.know(ip("94.7.1.1"))
		d.know(ip("2606:4702:1:1::1"))
		want := map[string]int{
			"94.7.1.2/32": 5, "94.7.1.3/32": 5, // beside the known one
			"94.7.2.0/24":      10,                         // two of one network
			"2606:4700::/32":   21,                         // more than one customer could have
			"2606:4701:1::/48": 10, "2606:4701:2::/48": 10, // as many as one could
			"2606:4702:1:1::2/128": 1, "2606:4702:1:2::/64": 1, // beside the known one, and in its /48
		}
		come := func(from string, many int) {
			t.Helper()
			for range many {
				if p, _ := c.enter(ip(from)); p == nil {
					t.Fatalf("premise: one from %s finds no room", from)
				}
			}
		}
		come("94.7.1.1", 3)
		come("94.7.1.2", 5)
		come("94.7.1.3", 5)
		come("94.7.2.1", 5)
		come("94.7.2.2", 5)
		for i := range 21 {
			come(fmt.Sprintf("2606:4700:%x::1", i), 1)
		}
		for i := range 5 {
			come(fmt.Sprintf("2606:4701:1:%x::1", i), 2)
			come(fmt.Sprintf("2606:4701:2:%x::1", i), 2)
		}
		come("2606:4702:1:1::2", 1)
		come("2606:4702:1:2::1", 1)
		for i := range 30 { // more than one customer could have, and nobody shuts out the known one with them
			come(fmt.Sprintf("2606:4702:%x::1", 0x10+i), 1)
			want[fmt.Sprintf("2606:4702:%x::/48", 0x10+i)] = 1
		}
		for i := 0; c.strange < c.most-c.kept; i++ {
			come(fmt.Sprintf("95.1.%d.%d", i/10, i%10), 1)
			want[fmt.Sprintf("95.1.%d.0/24", i/10)]++
		}
		got, many := map[string]int{}, 0
		for _, is := range d.Full().From {
			got[is.Network.String()] = is.Held
			many += is.Held
		}
		if !maps.Equal(got, want) || many != c.most-c.kept {
			t.Errorf("an operator is told of %v, want %v", got, want)
		}
	})
}

// TestAHosterIsNamedAtTheCheckToo: a /32 may have more places there than one customer's /48. Once those in it have more
// than that it is named by its own, and not by a line for each of them.
//
// Mutations, each red: a /32 has no more places than a /48; name each one there by his /48.
func TestAHosterIsNamedAtTheCheckToo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newWorld(t).door()
		for i := range 30 {
			d.places.enter(ip(fmt.Sprintf("2606:4700:%x::1", i)))
		}
		d.places.enter(ip("94.5.1.1"))
		d.places.enter(ip("94.5.1.2"))
		want := Full{Since: time.Now(), AtCheck: true, Most: 12, Kept: 4, Held: 8, From: []Holder{
			{netip.MustParsePrefix("2606:4700::/32"), 6}, {netip.MustParsePrefix("94.5.1.0/24"), 2},
		}}
		if got := d.Full(); !reflect.DeepEqual(got, &want) {
			t.Errorf("with six places taken from one hoster and two from elsewhere the door says %+v, want %+v", got, want)
		}
	})
}

// TestKnownAddressesCanFillADoorToo, since they have the strangers' part as well while no stranger needs it. Strangers
// find no room then either, and whoever is asked who has it sees that no stranger does.
func TestKnownAddressesCanFillADoorToo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newWorld(t).door()
		since := time.Now()
		d.places.enter(ip("94.1.1.1"))
		for i := range 6 {
			n := ip(fmt.Sprintf("94.6.%d.1", i))
			d.know(n)
			d.places.enter(n)
			d.places.enter(n)
		}
		want := Full{Since: since, AtCheck: true, Most: 12, Kept: 4, Held: 1, From: []Holder{{ip("94.1.1.1")[email.Near], 1}}}
		if got := d.Full(); !reflect.DeepEqual(got, &want) {
			t.Errorf("with eleven places of twelve taken from addresses that are known the door says %+v, want %+v", got, want)
		}
	})
}
