package shortcopy

import (
	"testing"

	"github.com/nats-io/nats-server/v2/server"
)

func ids(members ...string) (out []peerID) {
	for _, m := range members {
		out = append(out, idOf(m))
	}
	return out
}

// recordOf is the record of the member called self, which has heard the names of all others.
func recordOf(self string) *record {
	r := newRecord(self)
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		r.names[idOf(name)] = name
	}
	return r
}

// groupIs is a note of the group a, b and c, whose copies are as full as copies says.
func groupIs(copies map[string]fullness) roster {
	out := roster{}
	for _, name := range []string{"a", "b", "c"} {
		out[idOf(name)] = noted{Name: name, Copy: copies[name]}
	}
	return out
}

// peers is members as a server lists them that has heard their names.
func peers(members ...string) (out []*server.PeerInfo) {
	for _, m := range members {
		out = append(out, &server.PeerInfo{Name: m, Peer: string(idOf(m))})
	}
	return out
}

// A LOOK THAT CAN'T TELL LEAVES A COPY AS FULL AS IT WAS TAKEN FOR, and a mailbox that holds less
// is not said to have lost anything: an acknowledgement may be on its way.
func TestHowFullACopyIsGoesByTheLastLookThatCouldTell(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		is        verdict
		was, want fullness
	}{
		"not compared":            {verdict{}, copyLacking, copyLacking},
		"open":                    {verdict{compared: true, open: true}, copyLacking, copyLacking},
		"open, never seen":        {verdict{compared: true, open: true}, copyUnseen, copyUnseen},
		"nothing missing":         {verdict{compared: true}, copyLacking, copyWhole},
		"some missing":            {verdict{compared: true, missing: 1}, copyWhole, copyLacking},
		"some of a mailbox's not": {verdict{compared: true, missing: 1, settles: true}, copyWhole, copyUnseen},
	} {
		if got := fullnessOf(c.is, c.was); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A COPY THAT LACKED MESSAGES IS WHOLE ONCE IT HOLDS WHAT THE FULLEST ONE DID, which where messages
// are always written only an earlier look at that one tells, this member's own being read last.
// Not where as many were written meanwhile as it lacked: those would make up for them. And what
// it lacked goes with the note to the next run of this member.
//
// Mutation: don't look at the earlier one; let any number be written; or forget how many it lacked.
func TestACopyIsWholeAgainOnceItHasMadeUpForWhatItLacked(t *testing.T) {
	t.Parallel()
	before, now := held("a", 1000, 1, 1000), held("a", 1030, 1, 1030)
	overwritten := held("a", 1012, 1, 1020) // The last eight took the place of others.
	for name, c := range map[string]struct {
		own, theirs streamCopy
		// lacked is what it did when a thousand were all there were.
		lacked uint64
		want   fullness
		lacks  uint64
	}{
		"filled again":                       {now, held("c", 1012, 1, 1012), 246, copyWhole, 0},
		"filled again, nothing written":      {before, held("c", 1000, 1, 1000), 246, copyWhole, 0},
		"one more was missing than written":  {now, held("c", 1012, 1, 1012), 13, copyWhole, 0},
		"as many were missing as written":    {now, held("c", 1012, 1, 1012), 12, copyLacking, 12},
		"five still missing, twelve written": {overwritten, held("c", 1007, 6, 1012), 5, copyLacking, 5},
		"nobody noted how many":              {now, held("c", 1012, 1, 1012), 0, copyLacking, 0},
		"still short":                        {now, held("c", 766, 247, 1012), 246, copyLacking, 246},
		"short by more now":                  {now, held("c", 700, 313, 1012), 246, copyLacking, 312},
		"not as far as before":               {now, held("c", 990, 1, 990), 246, copyLacking, 246},
		"of another group":                   {now, with(held("c", 1012, 1, 1012), func(c *streamCopy) { c.group = "S-2" }), 246, copyLacking, 246},
	} {
		last := recordOf("a")
		last.weighed(pair{"S", idOf("c")}, copyLacking, lack{c.lacked, 1000, 1000})
		r, p := recordOf("a"), pair{"S", idOf("c")}
		r.learn("S", last.rosterOf("S", ids("a", "b", "c")))
		r.own, r.before = copies(c.own, false), copies(before, false)
		r.weigh(copies(c.theirs, false), noon)
		if got := r.rosterOf("S", ids("c"))[idOf("c")]; got.Copy != c.want || got.Lack != r.lacked[p] || got.Lack.Missing != c.lacks {
			t.Errorf("%s: %q, lacking %+v; want %q, %d", name, got.Copy, got.Lack, c.want, c.lacks)
		}
	}
	// What the stream dropped since may be what it lacked, all but the few that others make up for.
	for dropped, want := range map[uint64]fullness{0: copyWhole, 235: copyWhole, 236: copyLacking, 400: copyLacking} {
		r, p := recordOf("a"), pair{"S", idOf("c")}
		r.weighed(p, copyLacking, lack{246, 1000, 1000})
		upTo := func(member string, last uint64) streamCopy { return held(member, last-dropped, dropped+1, last) }
		r.own, r.before = copies(upTo("a", 1520), false), copies(upTo("a", 1500), false)
		if r.weigh(copies(upTo("c", 1510), false), noon); r.full["S"][p.member] != want {
			t.Errorf("with %d dropped since, and ten written: %q, want %q", dropped, r.full["S"][p.member], want)
		}
	}
	// Beside a member that holds more than this one, that one's last answer is the earlier look.
	for written, want := range map[uint64]fullness{0: copyWhole, 68: copyWhole, 69: copyLacking} {
		r, own := threeCopies(held("a", 197, 70, 266), held("b", 266, 1, 266), held("c", 266+written, 1, 266+written), noon)
		r.differs[pair{"S", idOf("b")}] = difference{since: noon.Add(-lookEvery), last: noon, missing: 69}
		r.weighed(pair{"S", idOf("c")}, copyLacking, lack{69, 266, 266})
		weighAll(r, own, noon)
		if got := r.full["S"][idOf("c")]; got != want {
			t.Errorf("with b as the fullest and %d written since: %q, want %q", written, got, want)
		}
	}
}

// A MEMBER'S STORE IS COPIED FIRST UNLESS SOMETHING RULES OUT THAT IT IS THE ONLY WHOLE ONE: it
// was seen to lack messages, or another whole one holds all that it does.
func TestAStoreIsCopiedFirstUnlessItIsKnownNotToBeTheOnlyWholeOne(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		b, c   fullness
		behind string
		want   bool
	}{
		"never seen, another whole":   {copyUnseen, copyWhole, "", true},
		"never seen, another lacking": {copyUnseen, copyLacking, "", true},
		"whole, another unseen":       {copyWhole, copyUnseen, "", true},
		"whole, another lacking":      {copyWhole, copyLacking, "", true},
		"whole, as another is":        {copyWhole, copyWhole, "", false},
		"whole, and another was":      {copyWhole, copyWhole, "c", true},
		"lacking, another unseen":     {copyLacking, copyUnseen, "", false},
	} {
		copies := map[peerID]fullness{idOf("b"): c.b, idOf("c"): c.c}
		if got := copyFirst(idOf("b"), copies, func(other peerID) bool { return other != idOf(c.behind) }); got != c.want {
			t.Errorf("%s: copied first %t, want %t", name, got, c.want)
		}
	}
}
