package door

import (
	"fmt"
	"net/netip"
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

// fillUp has strangers of so many networks connect, ten of each.
func fillUp(t *testing.T, d *Door, networks int) (talks []*Talk) {
	t.Helper()
	for n := range networks {
		for i := range maxOfNetwork {
			talk := d.Talk()
			if said := talk.Connect(t.Context(), netip.AddrFrom4([4]byte{94, 2, byte(n), byte(i)})); said.Code != yes {
				t.Fatalf("number %d of network %d hears %d %s", i, n, said.Code, said.Text)
			}
			talks = append(talks, talk)
		}
	}
	return talks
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
		d.Talk().Connect(t.Context(), netip.MustParseAddr("93.184.216.14"))
		talks := fillUp(t, d, 18)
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
