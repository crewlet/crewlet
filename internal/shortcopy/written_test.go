package shortcopy

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// A MEMBER'S COUNTS ARE READ BY WHAT ITS SERVER SAID JUST BEFORE THEM. A stop stands until the
// server says that it writes the copy, or has started again, and what it wrote at the last
// question proves nothing at this one.
//
// WHERE NO WORD IS TO COME, ITS RAFT GROUPS SAY IT: with its own list of streams stopped, or with
// another member's, which can leave the list without a leader for good. A group that runs is
// written; one that doesn't isn't, or has yet to be opened where the server's own list goes on.
// Counts from before that are asked for again, and only the groups of streams held here.
//
// Mutation: let one word do for the counts of later questions; forget a stop where the check
// can't tell; keep it past the server's start; take every copy for stopped whose server's list
// did, or none; ask while no list stopped; or judge by the counts of before.
func TestAServersWordHoldsForTheCountsThatFollowIt(t *testing.T) {
	t.Parallel()
	mine := held("a", 266, 1, 266)
	asks, asked := systemOf(t)
	w := &Watch{ns: ownCopy{&mine}, system: asks, stopped: writesAll, record: recordOf("a"), answers: "in"}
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
	elsewhere := counted.AccountDetails[0].Streams[0]
	elsewhere.Name, elsewhere.RaftGroup = "ELSEWHERE", "E-1"
	counted.AccountDetails[0].Streams = append(counted.AccountDetails[0].Streams, elsewhere)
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
		// group is what it says of the copy's raft group, empty where it isn't to be asked.
		group string
	}{
		{"nothing said yet", "B1", nil, writingUntold, "", false, ""},
		{"well", "B1", well, writingOn, "", false, ""},
		{"nothing said at the next question", "B1", nil, writingUntold, "", false, ""},
		{"can't tell", "B1", cannotTell, writingUntold, "", false, ""},
		{"another stream stopped", "B1", says(server.HealthzErrorStream, "T", "JetStream stream '$G > T' write error: x"), writingOn, "", false, ""},
		{"a consumer of it stopped", "B1", &server.HealthStatus{StatusCode: 503, Errors: []server.HealthzError{{Type: server.HealthzErrorConsumer,
			Account: server.DEFAULT_GLOBAL_ACCOUNT, Stream: "S", Consumer: "one", Error: "JetStream consumer '$G > S > one' write error: x"}}}, writingOn, "", false, ""},
		{"stopped", "B1", still, writingStopped, "", false, ""},
		{"stopped, and nothing said since", "B1", nil, writingStopped, "", false, ""},
		{"stopped, and can't tell", "B1", cannotTell, writingStopped, "", false, ""},
		{"well again", "B1", well, writingOn, "", false, ""},
		{"stopped once more", "B1", still, writingStopped, "", false, ""},
		{"started again, and can't tell", "B2", cannotTell, writingUntold, "", false, ""},
		{"well, and started again before it counts", "B2", well, writingUntold, "B3", false, ""},
		{"stopped, and started again before it counts", "B3", still, writingUntold, "B4", false, ""},
		{"its list of streams stopped", "B5", noList, writingOn, "", true, "FOLLOWER"},
		{"its list stopped, and nothing said since", "B5", nil, writingOn, "", true, "LEADER"},
		{"its list stopped, and can't tell why", "B5", cannotTell, writingOn, "", true, "CANDIDATE"},
		{"its list stopped, and it says nothing of the group", "B5", noList, writingUntold, "", true, silent},
		{"its list stopped, and the copy's group", "B5", noList, writingStopped, "", true, notRun},
		{"its list and the copy stopped, and it says nothing of the group", "B5", noList, writingStopped, "", true, silent},
		{"its list stopped, and started again", "B6", cannotTell, writingUntold, "", false, ""},
		{"its list stopped, and the copy's group just closed", "B6", noList, writingStopped, "", true, "CLOSED"},
		{"started again", "B7", well, writingOn, "", false, ""},
		{"the copy stopped", "B7", still, writingStopped, "", false, ""},
		{"the copy stopped, and then the list", "B7", noList, writingStopped, "", true, notRun},
		// From here on it is c's list that stopped.
		{"another's list stopped, and it can tell", "B8", well, writingOn, "", false, ""},
		{"another's list stopped, and it can't tell", "B8", cannotTell, writingOn, "", false, "FOLLOWER"},
		{"another's list stopped, and the group isn't open yet", "B8", cannotTell, writingUntold, "", false, notRun},
	} {
		if c.from == "B8" {
			w.record.healths[idOf("c")], w.record.said[idOf("c")] = health{server: "C1", list: true}, report{server: "C1"}
		}
		from := &server.ServerInfo{Name: "b", ID: c.from}
		if c.word != nil {
			hears(writesSaid, server.ServerAPIHealthzResponse{Server: from, Data: c.word})
		}
		counted.ID = cmp.Or(c.counts, c.from)
		counts := server.ServerAPIJszResponse{Server: &server.ServerInfo{Name: "b", ID: counted.ID}, Data: counted}
		judged := w.record.said[idOf("b")].at
		hears(countsSaid, counts)
		want := []string(nil)
		if c.group != "" {
			want = []string{fmt.Sprintf(logsAsked, c.from) + " S-1", fmt.Sprintf(countsAsked, c.from) + " "}
		}
		if got := asked(); !slices.Equal(got, want) {
			t.Errorf("%s: asked %q before the counts are judged, want %q", c.name, got, want)
		}
		if c.group != "" {
			if !w.record.said[idOf("b")].at.Equal(judged) {
				t.Errorf("%s: its counts are judged before it says whether it runs the group", c.name)
			}
			hears(logSaid+"S-1", groupSays(from, "S-1", c.group))
			another := "FOLLOWER"
			if c.group == another {
				another = notRun
			}
			hears(logSaid+"S-1", groupSays(&server.ServerInfo{Name: "b", ID: "B0"}, "S-1", another))
			hears(judgedSaid, counts)
		}
		if got := w.record.said[idOf("b")].copies["S"]; got.group == "" || got.writes != c.want {
			t.Errorf("%s: the copy is %+v, want writes %d", c.name, got, c.want)
		}
		if got := slices.Contains(w.record.unlisted(), idOf("b")); got != c.list {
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
	for _, want := range []writing{writingOn, writingStopped} {
		mine.writes = want
		if own, err := w.ownCopies(); err != nil || own["S"].writes != want || !w.due(time.Now()) {
			t.Errorf("its own list stopped: its copy is %+v (%v), want writes %d, and the others are asked again at once %t", own["S"], err, want, w.due(time.Now()))
		}
	}
	mine.members = ids("a")
	if own, err := w.ownCopies(); err != nil || own["S"].writes != writingUntold {
		t.Errorf("its own list stopped: a stream of one copy, which has no group, is %+v (%v), want it untold", own["S"], err)
	}
}

// THE LOOK BEFORE A MEMBER'S SERVER STARTS goes by the same words, and what each server says of the
// copy's raft log is its word on that copy too. Nobody is waited for whose copy stopped.
//
// Mutation: go by the first two answers alone; or wait for the log of a copy that stopped.
func TestTheLookBeforeAStartGoesByTheGroupsToo(t *testing.T) {
	t.Parallel()
	const well, copyStill, noList, cannotTell = "", "JetStream stream '$G > S' write error: x", "JetStream meta layer write error: x", "JetStream has not established contact with a meta leader"
	for name, c := range map[string]struct {
		// says is what c's check ends with, and group what it says of the copy's group.
		says, group string
		want        writing
		// waits is whether the look goes on for c.
		waits bool
	}{
		"well":                                {well, "FOLLOWER", writingOn, false},
		"well, and nothing of the group":      {well, notRun, writingOn, true},
		"well, and silent on the group":       {well, silent, writingOn, true},
		"the copy stopped":                    {copyStill, notRun, writingStopped, false},
		"the copy stopped, and silent since":  {copyStill, silent, writingStopped, false},
		"its list stopped":                    {noList, "FOLLOWER", writingOn, false},
		"its list and the copy stopped":       {noList, notRun, writingStopped, false},
		"its list stopped, and silent since":  {noList, silent, writingUntold, true},
		"can't tell, and the group runs":      {cannotTell, "FOLLOWER", writingOn, false},
		"can't tell, and the group isn't yet": {cannotTell, notRun, writingUntold, true},
	} {
		asks := noAnswers(names{})
		hears := func(end string, v any) {
			t.Helper()
			body, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			asks.take(&nats.Msg{Subject: "in" + end, Data: body})
		}
		for _, member := range []string{"b", "c"} {
			from, check, group := &server.ServerInfo{Name: member, ID: member + "1"}, &server.HealthStatus{StatusCode: 200}, "LEADER"
			if member == "c" {
				group = c.group
				if c.says != well {
					kind, stream := server.HealthzErrorJetStream, ""
					if c.says == copyStill {
						kind, stream = server.HealthzErrorStream, "S"
					}
					check = &server.HealthStatus{StatusCode: 503, Errors: []server.HealthzError{{Type: kind, Account: server.DEFAULT_GLOBAL_ACCOUNT, Stream: stream, Error: c.says}}}
				}
			}
			info, err := (ownCopy{ptr(held(member, 266, 1, 266))}).Jsz(nil)
			if err != nil {
				t.Fatal(err)
			}
			led := info.AccountDetails[0].Streams[0].Cluster
			led.Replicas, led.Leader = []*server.PeerInfo{{Name: "a", Peer: string(idOf("a"))}, {Name: "c", Peer: string(idOf("c"))}}, "b"
			info.ID, info.AccountDetails[0].Streams[0].Config.Storage = from.ID, server.FileStorage
			hears(writesSaid, server.ServerAPIHealthzResponse{Server: from, Data: check})
			hears(countsSaid, server.ServerAPIJszResponse{Server: from, Data: info})
			hears(logSaid+"S-1", groupSays(from, "S-1", group))
		}
		if got := asks.of("S")[idOf("c")]; got.writes != c.want {
			t.Errorf("%s: %+v, want writes %d", name, got, c.want)
		}
		if waits := !asks.all(idOf("a"), map[string]known{"S": {Stream: "S", Group: "S-1"}}); waits != c.waits {
			t.Errorf("%s: waits for more %t, want %t", name, waits, c.waits)
		}
	}
}

// EVERY MEMBER SAYS WHO REFUSES THEM ALL, one that is starting included, which waits for that member
// without a word of its own: once for each start of its server.
//
// Mutation: say it at every answer, or not again of a server that started since; or say it of a
// member that writes its list, or can't tell.
//
//nolint:paralleltest // It reads the log, which is one for the whole process.
func TestAMemberThatRefusesIsNamedOnce(t *testing.T) {
	lines := &logLines{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, lines)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	noList := &server.HealthStatus{StatusCode: 503, Errors: []server.HealthzError{{Type: server.HealthzErrorJetStream,
		Account: server.DEFAULT_GLOBAL_ACCOUNT, Error: "JetStream meta layer write error: no space left on device"}}}
	w := &Watch{ns: ownCopy{ptr(held("a", 266, 1, 266))}, record: recordOf("a")}
	for _, c := range []struct {
		name, from string
		word       *server.HealthStatus
		said       bool
	}{
		{"well", "B1", &server.HealthStatus{StatusCode: 200}, false},
		{"nothing said", "B1", nil, false},
		{"its list stopped", "B1", noList, true},
		{"still", "B1", noList, false},
		{"nothing said since", "B1", nil, false},
		{"and still", "B1", noList, false},
		{"started again, and well", "B2", &server.HealthStatus{StatusCode: 200}, false},
		{"stopped again", "B2", noList, true},
		{"started, and stopped at once", "B3", noList, true},
	} {
		body, err := json.Marshal(server.ServerAPIHealthzResponse{Server: &server.ServerInfo{Name: "b", ID: c.from}, Data: c.word})
		if err != nil {
			t.Fatal(err)
		}
		w.writes(&nats.Msg{Data: body})
		if _, said := lines.taken(t)["broker_member_refuses"]; said != c.said {
			t.Errorf("%s: says so %t, want %t", c.name, said, c.said)
		}
	}
}

const (
	// notRun is an answer of a server that doesn't run the group it is asked about, and silent one that
	// says nothing of any.
	notRun = "not run"
	silent = "silent"
)

// groupSays is what the server from answers about group: that it runs it so, or [notRun] or [silent].
func groupSays(from *server.ServerInfo, group, state string) any {
	said := map[string]any{"server": from}
	switch state {
	case silent:
	case notRun:
		said["data"] = map[string]any{}
	default:
		said["data"] = map[string]any{server.DEFAULT_GLOBAL_ACCOUNT: map[string]any{group: map[string]any{"state": state, "wal_error": map[string]any{}}}}
	}
	return said
}

// systemOf is a connection to the members' servers, and what was asked over it since the last time: each
// subject, and the raft group that is asked about.
func systemOf(t *testing.T) (conn *nats.Conn, asked func() []string) {
	t.Helper()
	ns, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true, ServerName: "system"})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	if conn, err = nats.Connect("", nats.InProcessServer(ns)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	sub, err := conn.SubscribeSync("$SYS.REQ.SERVER.>")
	if err != nil {
		t.Fatal(err)
	}
	return conn, func() (all []string) {
		t.Helper()
		if err := conn.Flush(); err != nil { // Its answer comes behind whatever was asked before it.
			t.Fatal(err)
		}
		for n, _, _ := sub.Pending(); n > 0; n-- {
			m, err := sub.NextMsg(time.Second)
			if err != nil {
				t.Fatal(err)
			}
			var of server.RaftzOptions
			if err := json.Unmarshal(m.Data, &of); err != nil {
				t.Fatal(err)
			}
			all = append(all, m.Subject+" "+of.GroupFilter)
		}
		return all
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
	for name, c := range map[string][2]streamCopy{"theirs": {on, still}, "this one": {still, on}, "both": {still, stopped(on)}} {
		if v := judge(c[0], c[1]); v != (verdict{}) {
			t.Errorf("%s stands still, and is compared: %+v", name, v)
		}
	}
	// Whoever holds it doesn't measure the others by it either.
	r = recordOf("b")
	r.look(map[string]streamCopy{"S": still}, map[string]streamCopy{"S": on}, noon)
	r.weigh(map[string]streamCopy{"S": on}, r.before, noon)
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
		r.weigh(r.said[idOf("c")].copies, r.before, now)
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
	r.weigh(at(untold(full)), r.before, noon)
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
		"no copy there":                        {mine: still},
		"of another group":                     {mine: still, theirs: with(theirs, func(c *streamCopy) { c.group = "S-2" })},
		"written here":                         {mine: held("a", 266, 1, 266), theirs: theirs, was: copyWhole},

		"the third holds as many":                {mine: still, theirs: theirs, third: third(300), want: []string{"S"}},
		"the third holds more":                   {mine: still, theirs: held("b", 250, 1, 300), third: third(300)},
		"the third held more, and is gone":       {mine: still, theirs: held("b", 250, 1, 300), third: third(300), silent: true, want: []string{"S"}},
		"the third holds more, and stands still": {mine: still, theirs: held("b", 250, 1, 300), third: stopped(third(300)), want: []string{"S"}},
		"the third holds fewer":                  {mine: still, theirs: theirs, third: third(250), want: []string{"S"}},
		"no list of streams here":                {mine: still, theirs: theirs, third: third(300), want: []string{"S"}, anywhere: true},
		"no list here, and the third lacks some": {mine: still, theirs: theirs, third: third(250), anywhere: true},
		"no list here, and that one is gone":     {mine: still, theirs: theirs, third: third(250), silent: true, want: []string{"S"}, anywhere: true},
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
		if got, want := r.suspect("S", noon), c.mine.writes == writingStopped; got != want {
			t.Errorf("%s: a consumer won is a reason to ask %t, want %t", name, got, want)
		}
	}
}
