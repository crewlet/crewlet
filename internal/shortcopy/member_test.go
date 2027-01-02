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
	r := startedRecord(self)
	for _, stream := range []string{"S", "T", "MAIL"} {
		r.met[stream] = true
	}
	return r
}

// startedRecord is recordOf a member that has only just started.
func startedRecord(self string) *record {
	r := newRecord(self)
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		r.names[idOf(name)] = name
	}
	return r
}

// afterAStop is startedRecord of a member whose last clean stop listed its copies of S, which mail and held make.
func afterAStop(self string) *record {
	r := startedRecord(self)
	r.stopped = map[string]rosterThen{"S": {Group: held(self, 1, 1, 1).group, Members: ids("a", "b", "c")}}
	return r
}

// besideDoubt is startedRecord of a member that started beside one in doubt, so that the copies of its mailboxes have to meet.
func besideDoubt(self string) *record {
	r := startedRecord(self)
	for _, stream := range []string{"S", "T", "NEW"} {
		r.mustMeet[stream] = true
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
		"not compared":                              {verdict{}, copyLacking, copyLacking},
		"open":                                      {verdict{compared: true, open: true}, copyLacking, copyLacking},
		"open, never seen":                          {verdict{compared: true, open: true}, copyUnseen, copyUnseen},
		"nothing missing":                           {verdict{compared: true}, copyLacking, copyWhole},
		"some missing":                              {verdict{compared: true, missing: 1}, copyWhole, copyLacking},
		"some of a mailbox's not":                   {verdict{compared: true, missing: 1, settles: true}, copyWhole, copyUnseen},
		"nothing missing, one maybe not written":    {verdict{compared: true, unsure: true}, copyLacking, copyLacking},
		"some missing, one maybe not written":       {verdict{compared: true, missing: 1, unsure: true}, copyWhole, copyLacking},
		"written again, not compared":               {verdict{}, copyStopped, copyUnseen},
		"written again, open":                       {verdict{compared: true, open: true}, copyStopped, copyUnseen},
		"written again, whole":                      {verdict{compared: true}, copyStopped, copyWhole},
		"written again, whole, maybe stopped again": {verdict{compared: true, unsure: true}, copyStopped, copyUnseen},
	} {
		if got := fullnessOf(c.is, c.was); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A COPY ITS SERVER NO LONGER WRITES IS NEITHER WHOLE NOR LACKING, whatever it holds and was taken
// for: it lacks what came since, and holds what the others may have dropped or lost. Nor does
// it make another one either.
//
// Mutation: leave it what it was taken for, or judge it by its counts.
func TestACopyThatStandsStillIsNeitherWholeNorLacking(t *testing.T) {
	t.Parallel()
	whole, short := held("b", 266, 1, 266), held("c", 197, 70, 266)
	for _, was := range []fullness{copyUnseen, copyWhole, copyLacking, copyStopped} {
		for name, c := range map[string]struct{ is, against streamCopy }{
			"as full": {whole, held("a", 266, 1, 266)}, "short": {short, whole}, "against one that stands still too": {whole, stopped(short)}, "against none": {whole, streamCopy{}},
		} {
			if got := stopped(c.is).fullness(judge(stopped(c.is), c.against), was); got != copyStopped {
				t.Errorf("%s, taken for %q: %q, want it stopped", name, was, got)
			}
		}
		want := was
		if was == copyStopped {
			want = copyUnseen
		}
		if got := short.fullness(judge(short, stopped(whole)), was); got != want {
			t.Errorf("a short copy taken for %q, held against one that stands still: %q, want %q", was, got, want)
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
		last.weighed(pair{"S", idOf("c")}, copyLacking, lack{Missing: c.lacked, Messages: 1000, Last: 1000})
		r, p := recordOf("a"), pair{"S", idOf("c")}
		r.learn("S", last.rosterOf("S", ids("a", "b", "c")))
		r.own, r.before = copies(c.own, false), copies(before, false)
		r.weigh(copies(c.theirs, false), r.before, noon)
		if got := r.rosterOf("S", ids("c"))[idOf("c")]; got.Copy != c.want || got.Lack != r.lacked[p] || got.Lack.Missing != c.lacks {
			t.Errorf("%s: %q, lacking %+v; want %q, %d", name, got.Copy, got.Lack, c.want, c.lacks)
		}
	}
	// What the stream dropped since may be what it lacked, all but the few that others make up for.
	for dropped, want := range map[uint64]fullness{0: copyWhole, 235: copyWhole, 236: copyLacking, 400: copyLacking} {
		r, p := recordOf("a"), pair{"S", idOf("c")}
		r.weighed(p, copyLacking, lack{Missing: 246, Messages: 1000, Last: 1000})
		upTo := func(member string, last uint64) streamCopy { return held(member, last-dropped, dropped+1, last) }
		r.own, r.before = copies(upTo("a", 1520), false), copies(upTo("a", 1500), false)
		if r.weigh(copies(upTo("c", 1510), false), r.before, noon); r.full["S"][p.member] != want {
			t.Errorf("with %d dropped since, and ten written: %q, want %q", dropped, r.full["S"][p.member], want)
		}
	}
	// Beside a member that holds more than this one, that one's last answer is the earlier look.
	for written, want := range map[uint64]fullness{0: copyWhole, 68: copyWhole, 69: copyLacking} {
		r, own := threeCopies(held("a", 197, 70, 266), held("b", 266, 1, 266), held("c", 266+written, 1, 266+written), noon)
		r.differs[pair{"S", idOf("b")}] = difference{since: noon.Add(-lookEvery), last: noon, missing: 69}
		r.weighed(pair{"S", idOf("c")}, copyLacking, lack{Missing: 69, Messages: 266, Last: 266})
		weighAll(r, own, noon)
		if got := r.full["S"][idOf("c")]; got != want {
			t.Errorf("with b as the fullest and %d written since: %q, want %q", written, got, want)
		}
	}
}

// A COPY THAT STANDS STILL ENDS NO FINDING, about itself or another: one that lacked messages
// before still does once it is written again, in this run or the next, until it has made up for
// them. And none is shown to be whole by a copy here that stands still, or before its own server
// said that it writes it.
//
// Mutation: forget what a copy lacked as it stands still, or in the note; compare with one that
// does; or let one of which nobody said whether it is written make up for what it lacked.
func TestACopyThatStandsStillEndsNoFinding(t *testing.T) {
	t.Parallel()
	before, now := held("a", 1000, 1, 1000), held("a", 1030, 1, 1030)
	filled, still := held("c", 1012, 1, 1012), stopped(held("c", 755, 247, 1001))
	for name, c := range map[string]struct {
		own, before streamCopy
		// theirs is one answer after the other, each to another run of this member.
		theirs []streamCopy
		want   fullness
		lacks  uint64
	}{
		"while it stands still":                      {now, before, []streamCopy{still}, copyStopped, 246},
		"standing still with as many as the others":  {now, before, []streamCopy{stopped(filled)}, copyStopped, 246},
		"written again, and no look can tell":        {now, before, []streamCopy{still, held("c", 990, 1, 990)}, copyLacking, 246},
		"written again, and still short":             {now, before, []streamCopy{still, held("c", 766, 247, 1012)}, copyLacking, 246},
		"written again, and filled":                  {now, before, []streamCopy{still, filled}, copyWhole, 0},
		"filled, its server can't say yet":           {now, before, []streamCopy{untold(filled)}, copyLacking, 246},
		"started again, its server can't say yet":    {now, before, []streamCopy{still, untold(filled)}, copyLacking, 246},
		"filled, and the one here stands still":      {stopped(now), stopped(before), []streamCopy{filled}, copyLacking, 246},
		"filled, and the one here stood still since": {stopped(now), before, []streamCopy{filled}, copyWhole, 0},
	} {
		r, p := recordOf("a"), pair{"S", idOf("c")}
		r.weighed(p, copyLacking, lack{Missing: 246, Messages: 1000, Last: 1000})
		for _, theirs := range c.theirs {
			next := recordOf("a")
			next.learn("S", r.rosterOf("S", ids("a", "b", "c")))
			next.own, next.before = copies(c.own, false), copies(c.before, false)
			next.weigh(copies(theirs, false), next.before, noon)
			r = next
		}
		if got := r.rosterOf("S", ids("c"))[p.member]; got.Copy != c.want || got.Lack.Missing != c.lacks {
			t.Errorf("%s: %q, lacking %+v; want %q, %d", name, got.Copy, got.Lack, c.want, c.lacks)
		}
	}
}

// A MEMBER'S STORE IS COPIED FIRST UNLESS SOMETHING RULES OUT THAT IT IS THE ONLY WHOLE ONE: it
// was seen to lack messages, or another whole one holds all that it does. One that stood still may
// be the last that holds what the others lost before that, and rules it out for nobody.
//
// Mutation: take one that stands still for lacking, or for whole; or have a find that may be a mistake rule it out.
func TestAStoreIsCopiedFirstUnlessItIsKnownNotToBeTheOnlyWholeOne(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		b, c    fullness
		doubted bool // The find that b is short.
		behind  string
		want    bool
	}{
		"never seen, another whole":            {copyUnseen, copyWhole, false, "", true},
		"never seen, another lacking":          {copyUnseen, copyLacking, false, "", true},
		"whole, another unseen":                {copyWhole, copyUnseen, false, "", true},
		"whole, another lacking":               {copyWhole, copyLacking, false, "", true},
		"whole, as another is":                 {copyWhole, copyWhole, false, "", false},
		"whole, and another was":               {copyWhole, copyWhole, false, "c", true},
		"lacking, another unseen":              {copyLacking, copyUnseen, false, "", false},
		"lacking by a doubted find":            {copyLacking, copyUnseen, true, "", true},
		"lacking by such a one, another whole": {copyLacking, copyWhole, true, "", false},
		"stopped, another whole":               {copyStopped, copyWhole, false, "", false},
		"stopped, and another was":             {copyStopped, copyWhole, false, "c", true},
		"stopped, another lacking":             {copyStopped, copyLacking, false, "", true},
		"stopped, as another is":               {copyStopped, copyStopped, false, "", true},
		"whole, another stopped":               {copyWhole, copyStopped, false, "", true},
		"never seen, another stopped":          {copyUnseen, copyStopped, false, "", true},
	} {
		copies := map[peerID]fullness{idOf("b"): c.b, idOf("c"): c.c}
		if got := copyFirst(idOf("b"), copies, c.doubted, func(other peerID) bool { return other != idOf(c.behind) }); got != c.want {
			t.Errorf("%s: copied first %t, want %t", name, got, c.want)
		}
	}
}
