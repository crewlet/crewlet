package shortcopy

import (
	"testing"
	"time"
)

// WHAT IS WRITTEN AFTER THE OTHER ANSWERED HIDES NO LOSS: its counts are held against this member's from before it was
// asked too. Where even those go further than the other's, equal counts prove nothing, but on a mailbox.
//
// Mutation: compare the later counts alone; go by earlier ones of a copy that was filled or emptied since, or of another
// one; or take a copy for whole while the other lags behind.
func TestWhatWasWrittenSinceHidesNoLoss(t *testing.T) {
	t.Parallel()
	mailbox := func(c streamCopy) streamCopy { return with(c, func(c *streamCopy) { c.dropsOnAcks = true }) }
	whole := held("b", 266, 1, 266)
	for name, c := range map[string]struct {
		own, before, other streamCopy
		want               verdict
	}{
		"one lost, one written since":         {held("a", 266, 1, 267), held("a", 265, 1, 266), whole, verdict{compared: true, missing: 1, hidden: true}},
		"one lost, a hundred since":           {held("a", 365, 1, 366), held("a", 265, 1, 266), whole, verdict{compared: true, missing: 1, hidden: true}},
		"one lost, the other took on two":     {held("a", 268, 1, 269), held("a", 263, 1, 264), whole, verdict{compared: true, missing: 1, hidden: true}},
		"one lost, none since":                {held("a", 265, 1, 266), held("a", 265, 1, 266), whole, verdict{compared: true, missing: 1}},
		"a block lost, four since":            {held("a", 201, 70, 270), held("a", 197, 70, 266), whole, verdict{compared: true, missing: 69}},
		"none lost, four since":               {held("a", 270, 1, 270), held("a", 266, 1, 266), whole, verdict{compared: true}},
		"none lost, the other took on two":    {held("a", 270, 1, 270), held("a", 264, 1, 264), whole, verdict{compared: true}},
		"one lost, the other behind":          {held("a", 270, 1, 271), held("a", 269, 1, 270), whole, verdict{compared: true, open: true, lags: true}},
		"none lost, the other behind":         {held("a", 271, 1, 271), held("a", 270, 1, 270), whole, verdict{compared: true}},
		"a block lost, the other behind":      {held("a", 202, 70, 271), held("a", 201, 70, 270), whole, verdict{compared: true, missing: 59}},
		"a mailbox, the other behind":         {mailbox(held("a", 270, 1, 271)), mailbox(held("a", 269, 1, 270)), mailbox(whole), verdict{compared: true, hides: true}},
		"a mailbox, one lost":                 {mailbox(held("a", 266, 1, 267)), mailbox(held("a", 265, 1, 266)), mailbox(whole), verdict{compared: true, missing: 1, settles: true, hidden: true}},
		"filled since":                        {held("a", 270, 1, 270), held("a", 197, 70, 266), whole, verdict{compared: true}},
		"emptied since, and being filled":     {held("a", 100, 1, 100), held("a", 197, 70, 266), whole, verdict{compared: true, open: true}},
		"another copy before":                 {held("a", 270, 1, 270), with(held("a", 197, 70, 266), func(c *streamCopy) { c.group = "S-0" }), whole, verdict{compared: true}},
		"not looked at before, and further":   {held("a", 266, 1, 267), streamCopy{}, whole, verdict{compared: true, open: true, lags: true}},
		"written no more since":               {stopped(held("a", 266, 1, 267)), held("a", 265, 1, 266), whole, verdict{}},
		"it isn't told whether it is written": {untold(held("a", 266, 1, 267)), held("a", 265, 1, 266), whole, verdict{compared: true, missing: 1, hidden: true}},
	} {
		if got := compare(c.own, c.before, c.other); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

// written is what a member that lost some messages of a stream sees of it, look after look, while messages are written all
// the time: more of them between its question and the read of its own copy at some looks than at others.
type written struct {
	*record
	lost, last uint64
	leads      bool
}

// looks takes b's answer at at, since messages after this member asked, of a copy that goes behind messages less far than
// this one did as it asked.
func (w *written) looks(at time.Time, since, behind uint64) (hand []handOver, again bool) {
	w.last += 100
	mine := func(last uint64) map[string]streamCopy { return copies(held("a", last-w.lost, 1, last), w.leads) }
	w.before = mine(w.last)
	clear(w.lagged)
	return w.look(mine(w.last+since), copies(held("b", w.last-behind, 1, w.last-behind), false), at)
}

// A COPY THAT LACKS A FEW MESSAGES IS REPORTED THOUGH ITS STREAM IS WRITTEN ALL THE TIME: a minute after it was first found
// short, and from then on until it is whole. Each case is one that was reported late, not for long, or never.
//
// Mutation: compare the counts read after the answer alone.
func TestAShortCopyIsReportedWhileItsStreamIsWritten(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		lost  uint64
		since func(look int) uint64
	}{
		"one lost, now and then one since":      {1, func(look int) uint64 { return uint64(look % 5 / 4) }},
		"one lost, some since at each look":     {1, func(look int) uint64 { return uint64(1 + look%3) }},
		"three lost, up to four since":          {3, func(look int) uint64 { return uint64(look % 5) }},
		"nine lost, more since than that":       {9, func(int) uint64 { return 40 }},
		"one lost, more written after the loss": {1, func(look int) uint64 { return uint64(max(0, look-13)) }},
	} {
		w := &written{record: recordOf("a"), lost: c.lost, last: 1000}
		for look := range 61 { // Five minutes.
			after := time.Duration(look) * relookEvery
			w.looks(noon.Add(after), c.since(look), 0)
			got, want := w.short(noon), 0
			if after >= lookEvery {
				want = 1
			}
			if len(got) != want || want == 1 && (got[0].Missing != c.lost || !got[0].Since.Equal(noon)) {
				t.Errorf("%s: %v after the first look %+v is reported, want %d of %d lost", name, after, got, want, c.lost)
				break
			}
		}
		w.lost = 0
		if w.looks(noon.Add(time.Hour), 3, 0); len(w.short(noon)) != 0 {
			t.Errorf("%s: it is whole again and still reported", name)
		}
	}
}

// WHILE THE OTHER COPY LAGS BEHIND, WHAT WAS FOUND STANDS: a look at it can't tell whether this one has the messages now. It
// goes once the two are as far apart as their counts, which only a whole copy is.
//
// Mutation: take the short copy for whole there.
func TestALossStandsWhileTheOtherCopyLagsBehind(t *testing.T) {
	t.Parallel()
	w := &written{record: recordOf("a"), lost: 2, last: 1000}
	for look := range 13 {
		w.looks(noon.Add(time.Duration(look)*relookEvery), 0, 0)
	}
	for look := range 13 {
		at := noon.Add(lookEvery + time.Duration(look+1)*relookEvery)
		if w.looks(at, uint64(look), 5); len(w.short(noon)) != 1 {
			t.Fatalf("a look %d messages ahead of the other copy: %+v is reported, want what was found", 5+look, w.short(noon))
		}
	}
	w.lost = 0
	if w.looks(noon.Add(3*lookEvery), 0, 5); len(w.short(noon)) != 0 {
		t.Errorf("a whole copy ahead of the other is reported: %+v", w.short(noon))
	}
}

// A SHORT LEADER OF A STREAM THAT IS WRITTEN ALL THE TIME IS FOUND: the others lag behind it, so they are asked again at once
// until one has caught up. WHAT NO LOOK FOUND BEFORE MOVES THE LEAD FROM THE SECOND ONE ON, a second later: one that sees more
// also sees more of what one member dropped and the other not yet. A copy known to be short gives it up at the first.
//
// Mutation: ask a member that lags behind no more; hand over at the first look that alone found it, or that came of asking
// again; or have a copy wait too that is known to be short, or whose later counts show the loss.
func TestAShortLeaderIsFoundWhileItsStreamIsWritten(t *testing.T) {
	t.Parallel()
	leads := func() *written {
		w := &written{record: recordOf("a"), lost: 1, last: 1000, leads: true}
		w.elected("S", idOf("a"), noon)
		return w
	}
	w := leads()
	if hand, again := w.looks(noon, 1, 3); len(hand) != 0 || !again {
		t.Fatalf("the other lags behind: handed over %+v, asked again %t; want nothing and true", hand, again)
	}
	if hand, _ := w.looks(noon, 1, 0); len(hand) != 0 {
		t.Errorf("the first look that found it handed over %+v", hand)
	}
	if hand, _ := w.looks(noon.Add(relookEvery), 1, 0); len(hand) != 1 || hand[0].missing != 1 {
		t.Errorf("the second look handed over %+v, want the lead for one message lost", hand)
	}

	w = leads()
	w.looks(noon, 1, 3)
	asked := copies(held("b", w.last, 1, w.last), false) // The same question, answered by one that caught up.
	if hand, _ := w.look(w.before, asked, noon); len(hand) != 0 {
		t.Errorf("a look that came of asking again handed over %+v", hand)
	}
	w.lost = 0
	if hand, _ := w.looks(noon.Add(relookEvery), 1, 0); len(hand) != 0 || len(w.differs) != 0 {
		t.Errorf("a difference gone at the next look left %+v and handed over %+v", w.differs, hand)
	}

	w = leads()
	w.before = copies(held("a", 200, 1, 200), true) // It is the one behind, and that hides nothing.
	if _, again := w.look(w.before, copies(held("b", 266, 1, 266), false), noon); !again {
		t.Error("counts that prove nothing yet, and it doesn't ask again")
	}
	w.before = copies(held("a", 265, 1, 266), true)
	if hand, _ := w.look(w.before, copies(held("b", 266, 1, 266), false), noon); len(hand) != 1 {
		t.Errorf("a loss that the later counts show handed over %+v at the first look, want the lead", hand)
	}

	w = leads()
	w.known["S"] = known{Stream: "S", Since: noon.Add(-time.Hour)}
	if hand, _ := w.looks(noon, 1, 0); len(hand) != 1 {
		t.Errorf("a copy known to be short handed over %+v at the first look, want its lead", hand)
	}
}

// wereAsked has each of members have answered a question before which this member held before.
func wereAsked(r *record, before map[string]streamCopy, members ...string) {
	for _, member := range members {
		said := r.said[idOf(member)]
		said.asked = before
		r.said[idOf(member)] = said
	}
}

// A COPY THAT LACKS A FEW MESSAGES IS MADE ANEW THOUGH ITS STREAM IS WRITTEN ALL THE TIME, and neither the
// group nor a new copy is called whole that lacks some: what this member took on since it asked hides
// nothing there either. Of two short ones each names the same.
//
// Mutation: hold the copy read after the answers alone against them, in any one of the four.
func TestAShortCopyIsMadeAnewWhileItsStreamIsWritten(t *testing.T) {
	t.Parallel()
	const nobodyMore = "no member that holds more leads the stream"
	for name, c := range map[string]struct {
		lost  uint64
		leads bool
		held  string
		state groupState
	}{
		"one lost":               {1, false, "", groupShort},
		"one lost, and it leads": {1, true, nobodyMore, groupShort},
		"whole":                  {0, false, nobodyMore, groupWhole},
	} {
		at := func(last uint64) streamCopy {
			return with(held("a", last-c.lost, 1, last), func(s *streamCopy) { s.leads = c.leads })
		}
		theirs := with(held("b", 266, 1, 266), func(s *streamCopy) { s.leads = !c.leads })
		r, own := threeCopies(at(270), theirs, held("c", 266, 1, 266), noon)
		wereAsked(r, map[string]streamCopy{"S": at(266)}, "b", "c")
		if _, why := r.spare("S", own, before(250), noon); why != c.held {
			t.Errorf("%s: held back by %q, want %q", name, why, c.held)
		}
		if got := r.group("S", own, before(250), noon); got != c.state {
			t.Errorf("%s: the group's state is %d, want %d", name, got, c.state)
		}
		if got := r.filled("S", idOf("a"), own, before(250), &likened{held: map[peerID]bool{}}, noon); got != c.state {
			t.Errorf("%s: the new copy's state is %d, want %d", name, got, c.state)
		}
	}
	r := recordOf("b") // It lacks one more than a does.
	wereAsked(r, copies(held("b", 263, 1, 266), false), "a")
	both := map[peerID]streamCopy{idOf("a"): held("a", 264, 1, 266), idOf("b"): held("b", 267, 1, 270)}
	if got := r.poorest("S", []peerID{idOf("a"), idOf("b")}, both); got != idOf("b") {
		t.Errorf("%s is restarted first, want b, which a can do without", nameOf(got))
	}
}

// A WHOLE COPY COUNTS AS WHOLE THOUGH EACH QUESTION FINDS IT BEHIND THE LEADER, as it does while messages are written: it
// isn't called short, so nobody sets it aside, and one that was refilled ends its alarm as on a stream that stands still.
//
// Mutation: take a copy that is behind for a short one, or have it wait for a look at which it isn't.
func TestAWholeCopyIsWholeThoughItIsBehindUnderLoad(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		keeps       int // How many messages the stream keeps, 0 for all.
		asked, read int // How far from the leader's end it goes as it asks, and once that has answered.
	}{
		"ahead once that has answered":                   {0, -8, 4},
		"still behind then":                              {0, -8, -3},
		"far behind":                                     {0, -40, -20},
		"of a stream that is trimmed":                    {100, -8, 4},
		"of a stream that is trimmed, still behind then": {100, -8, -3},
	} {
		at := func(member string, last int) streamCopy {
			first := 1
			if c.keeps > 0 {
				first = last - c.keeps + 1
			}
			return with(held(member, uint64(last-first+1), uint64(first), uint64(last)), func(s *streamCopy) { s.copies = 3 })
		}
		r, own := threeCopies(at("a", 1000), leader(at("b", 1000)), at("c", 1000), noon)
		for look := range 25 { // Two minutes.
			now, end := noon.Add(time.Duration(look)*relookEvery), 1000+500*look
			r.before = map[string]streamCopy{"S": at("a", end+c.asked)}
			own["S"] = at("a", end+c.read)
			for _, theirs := range []streamCopy{leader(at("b", end)), at("c", end)} {
				said := r.said[theirs.member]
				said.at, said.copies, said.asked = now, map[string]streamCopy{"S": theirs}, r.before
				r.said[theirs.member] = said
				r.look(own, said.copies, now)
			}
			if len(r.differs) != 0 || len(r.short(now)) != 0 {
				t.Fatalf("%s: at look %d it is found short: %+v", name, look, r.differs)
			}
			ends := before(uint64(end - 500))
			if got := r.filled("S", idOf("a"), own, ends, &likened{held: map[peerID]bool{}}, now); got != groupWhole {
				t.Fatalf("%s: at look %d the new copy's state is %d, want whole", name, look, got)
			}
			if got := r.group("S", own, ends, now); got != groupWhole {
				t.Fatalf("%s: at look %d the group's state is %d, want whole", name, look, got)
			}
		}
	}
}
