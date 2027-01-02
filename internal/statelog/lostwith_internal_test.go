package statelog

import (
	"strings"
	"testing"
	"time"
)

// WHAT THE LOG LOST AND THE EVICTED NODE'S ROWS HOLD IS NEVER PASSED OVER WHERE NOBODY COULD READ IT: the refusal that sends to the
// eviction says that it may go, and says nothing of it where it was read and there is none.
//
// Mutations: say nothing of it where it's unread; say it of every price that couldn't be counted.
func TestAnEvictionWhosePriceIsUnreadSaysWhatItMayGiveUp(t *testing.T) {
	t.Parallel()
	const unread = `what the log lost and only the rows of "node-b" hold, which couldn't be read yet`
	held := HeldRecord{StreamCreatedAt: time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC), Generation: 1, Seq: 9}
	goes := GoesToo{LostRecord: LostRecord{Held: held, Records: 2}}
	for name, tc := range map[string]struct {
		price        VoidedBy
		want, unsaid string
	}{
		"nobody read it":                   {VoidedBy{Uncounted: true}, "MAY GIVE UP " + unread, ""},
		"there is none":                    {VoidedBy{Uncounted: true, Lost: []GoesToo{}}, "GIVES UP ", "MAY GIVE UP"},
		"it was read, the log's part not":  {VoidedBy{Uncounted: true, Lost: []GoesToo{goes}}, goes.String(), unread},
		"all of it was read, and is known": {VoidedBy{Lost: []GoesToo{goes}}, goes.String(), unread},
	} {
		in := ReanchorInputs{Node: "node-a", ClaimsIdentity: true, ReanchoredPeers: []string{"node-b"}, AfterEviction: tc.price}
		said, _ := Tell(in.evictingGivesUp(&Telling{Say: "Evict it."}))
		if !strings.Contains(said, tc.want) {
			t.Errorf("where %s, the refusal says %q, want %q in it", name, said, tc.want)
		}
		if tc.unsaid != "" && strings.Contains(said, tc.unsaid) {
			t.Errorf("where %s, the refusal says %q, and not %q", name, said, tc.unsaid)
		}
	}
}

// TWO LOSSES IN ONE ANSWER ARE TOLD APART, those that go for sure and those that may: each has commas and an "and" of its own.
//
// Mutations: join them as a list; leave the second one out; say what may go as sure.
func TestEachLossOfAnEvictionStandsByItself(t *testing.T) {
	t.Parallel()
	loss := func(seq uint64, may string) GoesToo {
		at := HeldRecord{StreamCreatedAt: time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC), Generation: 1, Seq: seq}
		return GoesToo{LostRecord: LostRecord{Held: at, Records: 2}, May: may}
	}
	a, b := loss(5, ""), loss(9, "")
	c, d := loss(12, `"node-c" may still hold`), loss(15, "nobody can say which other node still holds")
	for _, tc := range []struct {
		goes []GoesToo
		want string
	}{
		{nil, ""},
		{[]GoesToo{a, b}, "gives up " + a.String() + "; " + b.String()},
		{[]GoesToo{c, d}, "may give up " + c.String() + "; " + d.String()},
		{[]GoesToo{a, c, b, d}, "gives up " + a.String() + "; " + b.String() + ". It may also give up " + c.String() + "; " + d.String()},
	} {
		if said := SayGoesToo(tc.goes); said != tc.want {
			t.Errorf("of %d losses it says %q, want %q", len(tc.goes), said, tc.want)
		}
	}
}
