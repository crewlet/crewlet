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
