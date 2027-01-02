package shortcopy

import (
	"cmp"
	"strings"
	"testing"
	"time"
)

// WHOEVER AN ALARM HAS RESTARTED IS FILLED AT ITS START, FROM A COPY THAT HOLDS WHAT ITS OWN DOES. So the restart is asked for only where
// both are short of the leader by looks that stand, and the leader isn't known to be short itself: a start goes by the leader's copy alone,
// and what only the old one held would be in its old blocks, outside the group. Of a mailbox one asking shows more letters at the leader
// now and then, also where that one is the short one.
//
// NOR WHERE THE LEADER CAME BACK FROM A CRASH and nothing has shown yet what that cost it: it may hold more than both and lack what they hold.
//
// NOR IS THIS MEMBER'S COPY MADE ANEW FROM ONE THAT WAS FOUND SHORT, which may lack what only this one holds.
//
// Mutations: go by what one asking shows of this member's copy, or of the third's; leave out that the leader was found short; ask for its crash only where one
// copy is short; or name nobody beside it for good.
func TestNobodyIsRestartedToBeFilledFromAShortCopy(t *testing.T) {
	t.Parallel()
	const (
		both   = `members "a" and "c" have short copies: restart member a, which is then filled at its start, and no other until its copy is whole`
		nobody = "no member that holds more leads the stream"
	)
	now := time.Now()
	found := difference{since: now.Add(-70 * time.Second), last: now, missing: 3}
	led := raftLog{ID: "B", State: "LEADER", Leader: "B", Term: 7, PTerm: 7, PIndex: 40}
	follows := raftLog{ID: "C", State: "FOLLOWER", Leader: "B", Term: 7, PTerm: 7, PIndex: 40}
	for name, tc := range map[string]struct {
		beside    string   // Whom this member's copy is short of by looks that stand.
		leads, at fullness // How full the leader's copy, and c's, were found to be.
		third     uint64   // What this asking shows at c, 990 where it says nothing.
		crashed   bool     // Whether the leader came back from a crash,
		proven    bool     // and was found equal to c's copy since.
		want      string
	}{
		"both are short of a whole leader":                 {beside: "b", leads: copyWhole, at: copyLacking, want: both},
		"the leader came back from a crash":                {beside: "b", leads: copyWhole, at: copyLacking, crashed: true, want: comparedFirst},
		"it did, and was proven since":                     {beside: "b", leads: copyWhole, at: copyLacking, crashed: true, proven: true, want: both},
		"the leader was found short":                       {beside: "b", leads: copyLacking, at: copyLacking, want: nobody},
		"the leader was, and this one beside the third":    {beside: "c", leads: copyLacking, at: copyWhole, want: nobody},
		"only this one is short, and so is the leader":     {beside: "b", leads: copyLacking, at: copyWhole, third: 993, want: nobody},
		"only this asking shows the third short":           {beside: "b", leads: copyWhole, at: copyWhole},
		"only this asking shows this one below the leader": {beside: "c", leads: copyWhole, at: copyLacking, want: nobody},
	} {
		// This asking shows three letters more at the leader than here, and as many more than at c.
		a, b, c := with(mail("a", 990), func(c *streamCopy) { c.term, c.ledBy = 1, idOf("b") }), leader(mail("b", 993)), mail("c", cmp.Or(tc.third, 990))
		r, own := threeCopies(a, b, c, now)
		r.own = own
		wereAsked(r, own, "b", "c")
		r.differs[pair{"S", idOf(tc.beside)}] = found
		lacksBeside(r, tc.beside, 3, now)
		r.full["S"] = map[peerID]fullness{idOf("b"): tc.leads, idOf("c"): tc.at}
		showsWhole(r, "c", "b", a, now)
		if r.runs[idOf("b")] = (run{crashed: tc.crashed}); tc.proven {
			r.proofs[pair{"S", idOf("b")}] = map[peerID]proof{idOf("c"): {since: now.Add(-time.Minute), last: now}}
		}
		_, why := r.spare("S", own, before(1000), now)
		if why != tc.want {
			t.Errorf("%s: the alarm says %q, want %q", name, why, tc.want)
		}
		if !strings.Contains(why, "restart member a") {
			continue
		}
		k := r.noteOf(Short{Stream: "S", member: idOf(tc.beside), Missing: 3, Since: now}, own)
		b.copies, c.copies = 3, 3
		answers := groupAnswers(b, c, led, follows)
		if got := k.judge(r.self, answers, answers); !got.may {
			t.Errorf("%s: a is to be restarted, and its start doesn't fill it: %q", name, got.why)
		} else if tc.leads == copyLacking {
			t.Errorf("%s: a's start fills it from a copy that was found short", name)
		}
	}
}

// lacksBeside has two askings of the log show that a's own copy lacks that many letters beside other's.
func lacksBeside(r *record, other string, lost uint64, now time.Time) {
	for range 2 {
		of := versus{pair{"S", r.self}, idOf(other)}
		r.loses(of, span{least: lost, most: lost, at: r.fewer[of].at + 1, ends: 1, tells: true}, now)
	}
}

// A REQUEST TO A PERSON IS STEADY: it comes once it has been what is to be done for asksAfter, and names the same member from then on, whatever
// single askings show of the copies of a busy mailbox. Under sixty letters a second the alarm named one member and the other by turns, within
// seconds, and neither lacked what the leader had.
//
// BUT NOT WHILE THE LOG DOESN'T SHOW THAT THIS MEMBER'S LACKS ANYTHING beside the leader's: who is restarted is filled from that. Then the time
// begins anew.
//
// Mutations: ask at once; name the one that an asking shows as the poorest; begin the time anew where an answer is missing for a moment; or
// ask whatever the log shows.
func TestTheAlarmAsksForOneRestartAndStaysWithIt(t *testing.T) {
	t.Parallel()
	const asks = `members "a" and "c" have short copies: restart member a`
	now := time.Now()
	r, own := threeCopies(with(mail("a", 990), func(c *streamCopy) { c.term, c.ledBy = 1, idOf("b") }), leader(mail("b", 993)), mail("c", 990), now)
	r.differs[pair{"S", idOf("b")}] = difference{since: now.Add(-70 * time.Second), last: now, missing: 3}
	r.full["S"][idOf("c")] = copyLacking
	m := menderOf(r, t.TempDir())
	m.ends = before(1000)
	for i, seen := range []struct {
		b, c  uint64
		asks  bool
		level bool // The log shows nothing missing.
	}{
		{b: 993, c: 990}, {b: 993, c: 980}, {b: 996, c: 992}, {b: 0, c: 990}, {b: 993, c: 990, asks: true}, {b: 995, c: 980, asks: true}, {b: 995, c: 994, asks: true},
		{b: 993, c: 980, level: true},
		{b: 993, c: 980}, {b: 993, c: 990}, {b: 993, c: 990}, {b: 993, c: 990}, {b: 993, c: 980, asks: true},
	} {
		at, asked := now.Add(time.Duration(i)*asksAfter/4), time.Time{}
		for name, msgs := range map[string]uint64{"b": seen.b, "c": seen.c} {
			said := r.said[idOf(name)]
			said.at = at
			if msgs == 0 {
				asked = at.Add(time.Second) // It didn't answer this one.
			}
			c := mail(name, msgs)
			c.copies, c.leads = 3, name == "b"
			said.copies = map[string]streamCopy{"S": c}
			r.said[idOf(name)] = said
		}
		r.asked = asked
		if seen.level {
			lacksBeside(r, "b", 0, at)
		} else {
			lacksBeside(r, "b", 3, at)
		}
		_, why := m.spareNow("S", own, at)
		if got, want := strings.HasPrefix(why, asks), seen.asks; got != want || !want && strings.Contains(why, "restart member") || want && strings.Contains(why, "restart member c") {
			t.Errorf("after %v the alarm says %q; want it to ask for a's restart: %t", at.Sub(now), why, want) //fixedwait:stated the instants of the askings
		}
	}
}
