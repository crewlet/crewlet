package shortcopy

import (
	"cmp"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// A MEMBER'S COUNTS ARE READ BY WHAT ITS SERVER SAID JUST BEFORE THEM. A stop stands until the
// server says that it writes the copy, or has started again, and what it wrote at the last
// question proves nothing at this one. Where its list of streams stopped it says nothing of any
// copy again until it starts, so all of them count as standing still from there on.
//
// Mutation: let one word do for the counts of later questions; forget a stop where the check
// can't tell; keep it past the server's start; or wait for the word of one whose list stopped.
func TestAServersWordHoldsForTheCountsThatFollowIt(t *testing.T) {
	t.Parallel()
	mine := held("a", 266, 1, 266)
	w := &Watch{ns: ownCopy{&mine}, stopped: writesAll, record: recordOf("a"), answers: "in"}
	hears := func(end string, v any) {
		t.Helper()
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		w.said(&nats.Msg{Subject: w.answers + end, Data: body})
	}
	theirs := held("b", 266, 1, 266)
	counted, err := ownCopy{&theirs}.Jsz(nil)
	if err != nil {
		t.Fatal(err)
	}
	counted.AccountDetails[0].Streams[0].Config.Storage = server.FileStorage
	well := &server.HealthStatus{StatusCode: 200, Status: "ok"}
	says := func(kind server.HealthZErrorType, stream, what string) *server.HealthStatus {
		return &server.HealthStatus{StatusCode: 503, Errors: []server.HealthzError{{Type: kind, Account: server.DEFAULT_GLOBAL_ACCOUNT, Stream: stream, Error: what}}}
	}
	still := says(server.HealthzErrorStream, "S", "JetStream stream '$G > S' write error: no space left on device")
	cannotTell := says(server.HealthzErrorJetStream, "", "JetStream has not established contact with a meta leader")
	noList := says(server.HealthzErrorJetStream, "", "JetStream meta layer write error: no space left on device")
	for _, c := range []struct {
		name, from string
		// word is what the server says first, nil for nothing.
		word *server.HealthStatus
		want writing
		// counts is which start of it counts then, empty for the same.
		counts string
		// list is whether it counts among those that no longer write their list of streams.
		list bool
	}{
		{"nothing said yet", "B1", nil, writingUntold, "", false},
		{"well", "B1", well, writingOn, "", false},
		{"nothing said at the next question", "B1", nil, writingUntold, "", false},
		{"can't tell", "B1", cannotTell, writingUntold, "", false},
		{"another stream stopped", "B1", says(server.HealthzErrorStream, "T", "JetStream stream '$G > T' write error: x"), writingOn, "", false},
		{"a consumer of it stopped", "B1", &server.HealthStatus{StatusCode: 503, Errors: []server.HealthzError{{Type: server.HealthzErrorConsumer,
			Account: server.DEFAULT_GLOBAL_ACCOUNT, Stream: "S", Consumer: "one", Error: "JetStream consumer '$G > S > one' write error: x"}}}, writingOn, "", false},
		{"stopped", "B1", still, writingStopped, "", false},
		{"stopped, and nothing said since", "B1", nil, writingStopped, "", false},
		{"stopped, and can't tell", "B1", cannotTell, writingStopped, "", false},
		{"well again", "B1", well, writingOn, "", false},
		{"stopped once more", "B1", still, writingStopped, "", false},
		{"started again, and can't tell", "B2", cannotTell, writingUntold, "", false},
		{"well, and started again before it counts", "B2", well, writingUntold, "B3", false},
		{"stopped, and started again before it counts", "B3", still, writingUntold, "B4", false},
		{"its list of streams stopped", "B5", noList, writingHidden, "", true},
		{"its list stopped, and nothing said since", "B5", nil, writingHidden, "", true},
		{"its list stopped, and can't tell why", "B5", cannotTell, writingHidden, "", true},
		{"its list stopped, and started again", "B6", cannotTell, writingUntold, "", false},
		{"the copy stopped", "B6", still, writingStopped, "", false},
		{"the copy stopped, and then the list", "B6", noList, writingStopped, "", true},
	} {
		from := &server.ServerInfo{Name: "b", ID: c.from}
		if c.word != nil {
			hears(writesSaid, server.ServerAPIHealthzResponse{Server: from, Data: c.word})
		}
		counted.ID = cmp.Or(c.counts, c.from)
		hears(countsSaid, server.ServerAPIJszResponse{Server: &server.ServerInfo{Name: "b", ID: counted.ID}, Data: counted})
		if got := w.record.said[idOf("b")].copies["S"]; got.group == "" || got.writes != c.want {
			t.Errorf("%s: the copy is %+v, want writes %d", c.name, got, c.want)
		}
		if got := len(w.record.unlisted()) > 0; got != c.list {
			t.Errorf("%s: counted among those without a list %t, want %t", c.name, got, c.list)
		}
	}
	// Its own word it has from its broker, at any time.
	hears(writesSaid, server.ServerAPIHealthzResponse{Server: &server.ServerInfo{Name: "a"}, Data: still})
	if _, heard := w.record.healths[idOf("a")]; heard || w.record.own["S"].writes != writingOn {
		t.Errorf("this member's own copy: %+v, from the others' question: %t; want it written", w.record.own["S"], heard)
	}
	w.stopped = func() ([]stoppedwrites.Stop, error) {
		return []stoppedwrites.Stop{{Scope: stoppedwrites.Metadata}}, stoppedwrites.ErrUnread
	}
	if own, err := w.ownCopies(); err != nil || own["S"].writes != writingHidden || !w.due(time.Now()) {
		t.Errorf("its own list stopped: its copy is %+v (%v), and the others are asked again at once %t", own["S"], err, w.due(time.Now()))
	}
	// The look before a member's server starts goes by the same two answers.
	from, asks := &server.ServerInfo{Name: "b", ID: "B4"}, noAnswers(names{})
	counted.ID = from.ID
	hears = func(end string, v any) {
		t.Helper()
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		asks.take(&nats.Msg{Subject: "in" + end, Data: body})
	}
	hears(writesSaid, server.ServerAPIHealthzResponse{Server: from, Data: still})
	hears(countsSaid, server.ServerAPIJszResponse{Server: from, Data: counted})
	if got := asks.of("S")[idOf("b")]; got.writes != writingStopped {
		t.Errorf("the look before a start: %+v, want the copy standing still", got)
	}
}

// NOTHING IS COMPARED WITH A COPY THAT STANDS STILL, whichever of the two it is. The others drop
// messages meanwhile, so it holds more than they do: it gets no lead, and raises no alarm.
//
// Mutation: compare it, on either side.
func TestACopyThatStandsStillMeasuresNobody(t *testing.T) {
	t.Parallel()
	still, on := stopped(held("b", 266, 1, 266)), leader(held("a", 100, 201, 300))
	r := recordOf("a")
	for after := time.Duration(0); after <= 2*lookEvery; after += lookEvery / 4 {
		hand, _ := r.look(map[string]streamCopy{"S": on}, map[string]streamCopy{"S": still}, noon.Add(after))
		if len(hand)+len(r.differs)+len(r.giveUp(noon.Add(after))) > 0 {
			t.Fatalf("after %s: gives the lead for %+v, and found %+v", after, hand, r.differs)
		}
	}
	for name, c := range map[string][2]streamCopy{"theirs": {on, still}, "this one": {still, on}, "both": {still, stopped(on)},
		"theirs, whose list stopped": {on, hidden(still)}, "this one, whose list stopped": {hidden(still), on}} {
		if v := judge(c[0], c[1]); v != (verdict{}) {
			t.Errorf("%s stands still, and is compared: %+v", name, v)
		}
	}
	// Whoever holds it doesn't measure the others by it either.
	r = recordOf("b")
	r.look(map[string]streamCopy{"S": still}, map[string]streamCopy{"S": on}, noon)
	r.weigh(map[string]streamCopy{"S": on}, noon)
	if got := r.full["S"][idOf("a")]; got != copyUnseen || len(r.heard) > 0 {
		t.Errorf("held against a copy that stands still, a is %q, and compared: %v", got, r.heard)
	}
	// That it stands still needs nothing to be held against, nor that it is written again.
	r, own := threeCopies(held("a", 197, 70, 266), held("b", 266, 1, 266), held("c", 266, 1, 266), noon)
	r.differs[pair{"S", idOf("b")}] = difference{since: noon.Add(-lookEvery), last: noon, missing: 69}
	for i, want := range []struct {
		c    streamCopy
		full fullness
	}{{stopped(held("c", 266, 1, 266)), copyStopped}, {held("c", 270, 5, 274), copyUnseen}} {
		now := noon.Add(time.Duration(i+1) * time.Hour) // b answers no more
		r.said[idOf("c")] = report{at: now, copies: map[string]streamCopy{"S": want.c}, since: noon}
		r.own = own
		r.weigh(r.said[idOf("c")].copies, now)
		if got := r.full["S"][idOf("c")]; got != want.full {
			t.Errorf("with the fullest away, %+v is %q, want %q", want.c, got, want.full)
		}
	}
}

// WHERE A SERVER CAN'T SAY WHETHER IT WRITES A COPY, A LOSS IS ACTED ON AND NOTHING IS TAKEN FOR
// WHOLE. What was found by such looks alone goes once the server says that the copy stands
// still, and so does what the looks of the last half minute found. An older one stands, and is
// told of at once: no later look can find it, and that copy may be the only whole one.
//
// Mutation: wait for the word before the lead goes; call it whole or compared; keep the
// difference; drop one that is older; or go on waiting for its minute.
func TestWhatAnUntoldCopyShowsCountsOnlyAgainstThisOne(t *testing.T) {
	t.Parallel()
	mine, full := leader(held("a", 197, 70, 266)), held("b", 266, 1, 266)
	at := func(c streamCopy) map[string]streamCopy { return map[string]streamCopy{"S": c} }
	p := pair{"S", idOf("b")}
	minute := func(c streamCopy) []streamCopy { return slices.Repeat([]streamCopy{c}, int(lookEvery/relookEvery)+1) }
	for name, c := range map[string]struct {
		// theirs is b's copy at each look, relookEvery apart.
		theirs []streamCopy
		// found is whether the difference is known in the end.
		found bool
	}{
		"never told, then stopped":         {append(minute(untold(full)), stopped(full)), false},
		"written once, a moment before":    {[]streamCopy{full, stopped(full)}, false},
		"written for less than half":       {append(minute(full)[:6], stopped(full)), false},
		"written for half a minute":        {append(minute(full)[:7], stopped(full)), true},
		"written so, and the list stopped": {append(minute(full)[:7], hidden(full)), true},
		"never told for half a minute":     {append(minute(untold(full))[:7], stopped(full)), false},
		"written for a minute":             {append(minute(full), stopped(full)), true},
		"untold at first, written since":   {append(append([]streamCopy{untold(full)}, minute(full)...), stopped(full)), true},
		"written once, a minute ago":       {append(append([]streamCopy{full}, minute(untold(full))...), stopped(full)), true},
		"found again after it was dropped": {[]streamCopy{untold(full), stopped(full), full}, true},
	} {
		r := recordOf("a")
		for i, theirs := range c.theirs {
			hand, _ := r.look(at(mine), at(theirs), noon.Add(time.Duration(i)*relookEvery))
			if i == 0 && len(hand) != 1 {
				t.Errorf("%s: the lead goes to nobody at the first look", name)
			}
		}
		if _, found := r.differs[p]; found != c.found {
			t.Errorf("%s: found %t, want %t", name, found, c.found)
		}
		if again := name == "found again after it was dropped"; !again && len(r.short(noon.Add(time.Hour))) > 0 != c.found {
			t.Errorf("%s: told of %t, want %t", name, !c.found, c.found)
		}
	}
	// One that this member knew of from its last run stands, whatever the look before could tell.
	for _, theirs := range []streamCopy{full, untold(full)} {
		r := recordOf("a")
		r.known["S"] = known{Stream: "S", Group: "S-1", Member: p.member, Missing: 69, Since: noon.Add(-time.Hour)}
		r.look(at(mine), at(theirs), noon)
		r.look(at(mine), at(stopped(full)), noon.Add(time.Second))
		if got := r.short(noon.Add(time.Second)); len(got) != 1 {
			t.Errorf("a loss known from the last run, seen again beside %+v: reported %+v, want it standing", theirs, got)
		}
	}

	r := recordOf("a")
	r.differs[p] = difference{since: noon.Add(-2 * lookEvery), last: noon.Add(-time.Second), missing: 69}
	r.look(at(leader(held("a", 266, 1, 266))), at(untold(full)), noon)
	r.weigh(at(untold(full)), noon)
	if _, short := r.differs[p]; !short || r.heard[p] || r.judged[p] || r.full["S"][p.member] == copyWhole {
		t.Errorf("a copy that may stand still ended the alarm (%t), or counts as compared (%t, %t) or whole (%q)",
			!short, r.heard[p], r.judged[p], r.full["S"][p.member])
	}
}

// THE MEMBER WHOSE COPY STANDS STILL GIVES UP WHAT IS READ THROUGH IT, to one that is known to write
// its copy. Not to one that lacks messages, as a look found before or as the third one's copy shows
// now: it steps over them for good, and the letters that wait here are lost to nobody. One whose
// own server chooses who gets it gives up nothing while anybody who might lacks some.
//
// Mutation: give it to one that can't say, or that lacks some, by the look before or by the third
// one's copy; give up what is written; or let the server choose one that lacks some.
func TestTheReadingGoesFromACopyThatStandsStill(t *testing.T) {
	t.Parallel()
	still, theirs := stopped(held("a", 266, 1, 266)), held("b", 300, 1, 300)
	third := func(msgs uint64) streamCopy { return held("c", msgs, 1, 300) }
	for name, c := range map[string]struct {
		mine, theirs streamCopy
		was          fullness
		want         []string
		// third is c's copy, as it was said then, and anywhere whether the server chooses.
		third    streamCopy
		silent   bool
		anywhere bool
	}{
		"written there":                        {mine: still, theirs: theirs, want: []string{"S"}},
		"written there, seen whole":            {mine: still, theirs: theirs, was: copyWhole, want: []string{"S"}},
		"written there again":                  {mine: still, theirs: theirs, was: copyStopped, want: []string{"S"}},
		"written there, seen to lack messages": {mine: still, theirs: theirs, was: copyLacking},
		"not known to be written there":        {mine: still, theirs: untold(theirs), was: copyWhole},
		"standing still there too":             {mine: still, theirs: stopped(theirs), was: copyWhole},
		"no list of streams there":             {mine: still, theirs: hidden(theirs), was: copyWhole},
		"no copy there":                        {mine: still},
		"of another group":                     {mine: still, theirs: with(theirs, func(c *streamCopy) { c.group = "S-2" })},
		"written here":                         {mine: held("a", 266, 1, 266), theirs: theirs, was: copyWhole},

		"the third holds as many":                {mine: still, theirs: theirs, third: third(300), want: []string{"S"}},
		"the third holds more":                   {mine: still, theirs: held("b", 250, 1, 300), third: third(300)},
		"the third held more, and is gone":       {mine: still, theirs: held("b", 250, 1, 300), third: third(300), silent: true, want: []string{"S"}},
		"the third holds more, and stands still": {mine: still, theirs: held("b", 250, 1, 300), third: stopped(third(300)), want: []string{"S"}},
		"the third holds fewer":                  {mine: still, theirs: theirs, third: third(250), want: []string{"S"}},
		"no list of streams here":                {mine: hidden(still), theirs: theirs, third: third(300), want: []string{"S"}, anywhere: true},
		"no list here, and the third lacks some": {mine: hidden(still), theirs: theirs, third: third(250), anywhere: true},
		"no list here, and that one is gone":     {mine: hidden(still), theirs: theirs, third: third(250), silent: true, want: []string{"S"}, anywhere: true},
	} {
		r, own := recordOf("a"), map[string]streamCopy{"S": c.mine}
		r.full["S"] = map[peerID]fullness{idOf("b"): c.was}
		at := noon
		if c.silent {
			at = noon.Add(-time.Hour)
		}
		r.hears(idOf("c"), "C1", map[string]streamCopy{"S": c.third}, at)
		r.hears(idOf("b"), "B1", map[string]streamCopy{"S": c.theirs}, noon)
		if got := r.leaves(idOf("b"), own, map[string]streamCopy{"S": c.theirs}, c.anywhere, noon); !slices.Equal(got, c.want) {
			t.Errorf("%s: gives up %q, want %q", name, got, c.want)
		}
		clear(r.said)
		r.look(own, map[string]streamCopy{"S": c.theirs}, noon)
		if got, want := r.suspect("S", noon), c.mine.writes.ended(); got != want {
			t.Errorf("%s: a consumer won is a reason to ask %t, want %t", name, got, want)
		}
	}
}
