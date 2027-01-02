package shortcopy

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// listed is c as a clean stop lists it, but for its files.
func listed(c streamCopy) stoppedCopy {
	return stoppedCopy{Group: c.group, counts: *c.counts(), Members: groupIs(map[string]fullness{"b": copyWhole})}
}

// listOf is the list of a clean stop that left copies.
func listOf(copies map[string]stoppedCopy) stopList { return stopList{Settled: true, Copies: copies} }

// A copy that lost a block file while its member was stopped, or had one cut short, is known to
// be short at the next start, by that stop's list, which is good for this one start. It comes back as after a
// crash: its server may show it whole until it has read what is left.
//
// Mutation: take the stop for a clean one all the same.
func TestACopyThatLostAFileWhileStoppedIsKnown(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(msgs string) error
		lost   bool
	}{
		"nothing changed":  {func(string) error { return nil }, false},
		"a file gone":      {func(at string) error { return os.Remove(filepath.Join(at, "1.blk")) }, true},
		"a file cut short": {func(at string) error { return os.WriteFile(filepath.Join(at, "2.blk"), []byte("t"), 0o600) }, true},
		"every file gone":  {os.RemoveAll, true},
		"its index gone":   {func(at string) error { return os.Remove(filepath.Join(at, "index.db")) }, false},
		"a file longer":    {func(at string) error { return os.WriteFile(filepath.Join(at, "2.blk"), []byte("two more"), 0o600) }, false},
		"a file more":      {func(at string) error { return os.WriteFile(filepath.Join(at, "3.blk"), []byte("3"), 0o600) }, false},
	} {
		storeDir, msgs, _ := stoppedCopyOf(t)
		if err := writeList(storeDir, listOf(map[string]stoppedCopy{"S": listed(held("a", 266, 1, 266)), "REMOVED": listed(held("a", 1, 1, 1))})); err != nil {
			t.Fatal(err)
		}
		if err := c.change(msgs); err != nil {
			t.Fatal(err)
		}
		found, err := readList(storeDir)
		if err != nil || found == nil {
			t.Fatalf("%s: read %+v (%v), want the list", name, found, err)
		}
		was := found.Copies["S"]
		if was.lost != c.lost || len(found.Copies) != 1 {
			t.Errorf("%s: found %+v, want S lost: %t", name, found, c.lost)
		}
		if endedCleanly(storeDir, found) == c.lost {
			t.Errorf("%s: the stop is taken for clean: %t", name, !c.lost)
		}
		if was.Group != "S-1" || was.Messages != 266 || was.Last != 266 {
			t.Errorf("%s: read as %+v", name, was)
		}
		if again, err := readList(storeDir); err != nil || again != nil {
			t.Errorf("%s: the start after that finds %+v (%v) by a list of before", name, again, err)
		}
	}
}

// WHAT COULDN'T BE READ AT A STOP IS SAID, and what could is listed all the same: a stream left
// out of the list without a word is one whose lost file nobody hears of. The next start takes such a stop for a
// crash. Where nothing could be read, there is no list at all.
//
// Mutation: leave an empty list, which says that there was nothing; or take what files are missing in it for
// a detail.
func TestAStopSaysWhatItCouldNotList(t *testing.T) {
	t.Parallel()
	storeDir, _, _ := stoppedCopyOf(t)
	blocked := streamDir(storeDir, "BLOCKED")
	if err := errOf(os.MkdirAll(blocked, 0o700), os.WriteFile(filepath.Join(blocked, blocksDir), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	err := writeList(storeDir, listOf(map[string]stoppedCopy{"S": listed(held("a", 266, 1, 266)), "BLOCKED": listed(held("a", 1, 1, 1))}))
	list, readErr := readList(storeDir)
	if err == nil || !strings.Contains(err.Error(), "BLOCKED") || readErr != nil || list == nil || len(list.Copies) != 1 || list.Copies["S"].Files["1.blk"] != 3 {
		t.Errorf("listed %+v (%v), and said %v; want S listed, and BLOCKED said", list, readErr, err)
	}
	if endedCleanly(storeDir, list) {
		t.Error("the stop is taken for clean, whose files of BLOCKED nobody knows")
	}
	if err := writeState(storeDir, listFile, listOf(map[string]stoppedCopy{"BLOCKED": listed(held("a", 1, 1, 1))})); err != nil {
		t.Fatal(err)
	}
	if list, err := readList(storeDir); err == nil || endedCleanly(storeDir, list) {
		t.Errorf("read as %+v (%v), whose files of BLOCKED the start can't read; want it said, and no clean stop", list, err)
	}
	for name, ns := range map[string]ownServer{"no answer": brokenServer{errors.New("no answer")}, "its streams off": brokenServer{}} {
		w := &Watch{ns: ns, stopped: writesAll, storeDir: storeDir, record: recordOf("a")}
		if err := w.LeaveList()(); err == nil || !strings.Contains(err.Error(), "read this member's copies") {
			t.Errorf("%s: the stop says %v", name, err)
		}
		if left, err := readList(storeDir); err != nil || left != nil {
			t.Errorf("%s: the stop leaves %+v (%v), want no list", name, left, err)
		}
	}
	mine := with(held("a", 197, 70, 266), func(c *streamCopy) { c.copies, c.leader = 3, idOf("b") })
	w := &Watch{ns: ownCopy{&mine}, stopped: writesAll, storeDir: storeDir, record: recordOf("a")}
	w.record.full["S"] = map[peerID]fullness{idOf("b"): copyWhole, idOf("c"): copyLacking}
	if err := w.LeaveList()(); err != nil {
		t.Fatal(err)
	}
	if list, readErr = readList(storeDir); readErr != nil || list == nil {
		t.Fatalf("listed %+v (%v)", list, readErr)
	}
	if s := list.Copies["S"]; s.Messages != 197 || s.Last != 266 || s.Group != "S-1" || !maps.Equal(s.Members, groupIs(map[string]fullness{"b": copyWhole, "c": copyLacking})) {
		t.Errorf("listed %+v", list)
	}
}

// A STREAM IS THIS MEMBER'S ALONE ONLY WHERE ANOTHER COPY WAS SEEN TO LACK MESSAGES and
// none was seen whole: a node that can't start says so, and one that says it of every
// stream is believed of none.
//
// Mutations: name a stream nobody was compared on; name one that another member holds
// whole; name one this member lacks messages of; take a copy that is no longer written for a whole one,
// or this member's for one that lacks messages; remove the list, which the next start reads.
func TestAStreamHeldAloneIsOneTheOthersLack(t *testing.T) {
	t.Parallel()
	storeDir := t.TempDir()
	of := func(members map[string]fullness) stoppedCopy { return stoppedCopy{Members: groupIs(members)} }
	if err := writeState(storeDir, listFile, listOf(map[string]stoppedCopy{
		"TWO":     of(map[string]fullness{"b": copyLacking, "c": copyLacking}),
		"ONE":     of(map[string]fullness{"a": copyWhole, "b": copyLacking, "c": copyUnseen}),
		"SHARED":  of(map[string]fullness{"b": copyWhole, "c": copyLacking}),
		"UNSEEN":  of(map[string]fullness{"b": copyUnseen, "c": copyUnseen}),
		"LACKING": of(map[string]fullness{"a": copyLacking, "b": copyLacking, "c": copyUnseen}),
		"STILL":   of(map[string]fullness{"a": copyStopped, "b": copyLacking, "c": copyLacking}),
		"UNSURE":  of(map[string]fullness{"a": copyWhole, "b": copyLacking, "c": copyStopped}),
	})); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got, err := HeldAlone(storeDir, "a"); err != nil || !slices.Equal(got, []string{"ONE", "STILL", "TWO", "UNSURE"}) {
			t.Errorf("held alone: %v (%v), want ONE, STILL, TWO and UNSURE", got, err)
		}
	}
	if got, err := HeldAlone(t.TempDir(), "a"); err != nil || len(got) != 0 {
		t.Errorf("held alone after a crash: %v (%v), want none named", got, err)
	}
}

// brokenServer is a server whose copies can't be read: it answers err, or that its streams are
// off.
type brokenServer struct{ err error }

func (brokenServer) Name() string                                   { return "a" }
func (brokenServer) Raftz(*server.RaftzOptions) *server.RaftzStatus { return nil }

func (s brokenServer) Jsz(*server.JSzOptions) (*server.JSInfo, error) {
	return &server.JSInfo{Disabled: true}, s.err
}

// What is known of a short copy lives through a restart, from the first second on and with the
// time it was found, until the copy was compared with the member that held more.
func TestAKnownShortCopyIsReportedUntilItWasCompared(t *testing.T) {
	t.Parallel()
	short, whole := held("a", 197, 70, 266), held("b", 266, 1, 266)
	r := recordOf("a")
	r.recall(map[string]known{"S": {Stream: "S", Group: "S-1", Member: idOf("b"), Missing: 69, Since: noon.Add(-time.Hour)}}, nil)
	says := func(when string, want int) {
		t.Helper()
		got := r.short(noon)
		if len(got) != want || want > 0 && !got[0].Since.Equal(noon.Add(-time.Hour)) {
			t.Errorf("%s: %+v, want %d since an hour ago", when, got, want)
		}
		if known := r.remembers(); len(known) != want {
			t.Errorf("%s: the next start is told of %+v", when, known)
		}
	}
	says("at the start", 1)
	r.look(map[string]streamCopy{}, copies(whole, true), noon)
	says("while the server still opens its streams", 1)
	r.look(copies(short, false), copies(held("c", 197, 70, 266), true), noon)
	says("compared with one as short", 1)
	r.look(copies(short, false), copies(whole, true), noon)
	says("compared, and as short as before", 1)
	r.look(copies(held("a", 266, 1, 266), false), copies(whole, true), noon)
	says("compared, and whole", 0)
}

// ONE LOOK MOVES NO LEAD OF A MAILBOX KNOWN TO BE SHORT FROM THE LAST RUN, as none does of any
// other: whole copies of one differ for a moment too. The alarm says all along since when the
// copy has been short, and a look that finds it whole begins the minute anew.
func TestAKnownMailboxIsActedOnOnlyOnceItsDifferenceStands(t *testing.T) {
	t.Parallel()
	mailbox := func(c *streamCopy) { c.dropsOnAcks = true }
	short, whole, full := with(held("a", 197, 70, 266), mailbox), with(held("a", 266, 1, 266), mailbox), with(held("b", 266, 1, 266), mailbox)
	for name, c := range map[string]struct {
		wholeAt time.Duration // a look that finds nothing missing, if not zero
		hands   time.Duration
	}{
		"found at each look":  {0, lookEvery},
		"gone at one of them": {lookEvery / 2, lookEvery/2 + relookEvery + lookEvery},
	} {
		r := recordOf("a")
		r.recall(map[string]known{"S": {Stream: "S", Group: "S-1", Member: idOf("b"), Missing: 69, Since: noon.Add(-time.Hour)}}, nil)
		for at := time.Duration(0); ; at += relookEvery {
			mine := short
			if c.wholeAt > 0 && at == c.wholeAt {
				mine = whole
			}
			r.before = copies(mine, true)
			hand, _ := r.look(r.before, copies(full, false), noon.Add(at))
			if got := r.short(noon); len(got) != 1 || !got[0].Since.Equal(noon.Add(-time.Hour)) {
				t.Fatalf("%s: after %s %+v is reported, want S since an hour ago", name, at, got)
			}
			if stands := r.shortHere("S"); stands != (len(hand) > 0) {
				t.Errorf("%s: after %s the refill may begin: %t, and the lead goes: %+v", name, at, stands, hand)
			}
			if len(hand) > 0 || at > 5*lookEvery {
				if at != c.hands {
					t.Errorf("%s: the lead goes after %s, want %s", name, at, c.hands)
				}
				break
			}
		}
	}
}

// A copy that lost files names no member that holds more, so it is known until every other one
// was compared with it, a difference that hasn't stood for a minute included.
func TestACopyThatLostFilesIsKnownUntilEveryoneWasCompared(t *testing.T) {
	t.Parallel()
	mine := held("a", 266, 1, 266)
	r := recordOf("a")
	r.recall(map[string]known{"S": {Stream: "S", Group: "S-1", Since: noon, Held: &counts{}}}, nil)
	for i, look := range []struct {
		theirs streamCopy
		want   int
	}{{held("c", 266, 1, 266), 1}, {held("b", 280, 1, 266), 1}, {held("b", 266, 1, 266), 0}} {
		r.look(copies(mine, false), copies(look.theirs, true), noon)
		if got := r.short(noon); len(got) != look.want {
			t.Errorf("after look %d: %+v, want %d", i+1, got, look.want)
		}
	}
}

// A MAILBOX'S COPY THAT PLAYS ITS RAFT LOG AGAIN SHOWS THE LETTERS OF ITS LOST FILE for a
// second, then drops them: the alarm stands meanwhile, whether the copy was known from the last
// run or found by this one, until it has been whole for a minute and was proven to be.
func TestAMailboxThatLooksWholeForAMomentStaysShort(t *testing.T) {
	t.Parallel()
	mailbox := func(c *streamCopy) { c.dropsOnAcks, c.place, c.readers = true, place{1, 300}, "r" }
	short, whole, full := with(held("a", 197, 70, 266), mailbox), with(held("a", 266, 1, 266), mailbox), with(held("b", 266, 1, 266), mailbox)
	for name, before := range map[string]func(*record){
		"known": func(r *record) {
			r.recall(map[string]known{"S": {Stream: "S", Group: "S-1", Member: idOf("b"), Missing: 69, Since: noon.Add(-time.Hour)}}, nil)
		},
		"found": func(r *record) {
			r.differs[pair{"S", idOf("b")}] = difference{since: noon.Add(-time.Hour), last: noon, missing: 69}
		},
	} {
		r := recordOf("a")
		before(r)
		for _, look := range []struct {
			at   time.Duration
			mine streamCopy
			want int
		}{{0, atWork(whole), 1}, {time.Second, short, 1}, {2 * time.Second, whole, 1}, {lookEvery, whole, 1}, {lookEvery + 2*time.Second, whole, 0}} {
			r.look(copies(look.mine, false), copies(full, true), noon.Add(look.at))
			got := r.short(noon)
			if len(got) != look.want || look.want > 0 && !got[0].Since.Equal(noon.Add(-time.Hour)) {
				t.Errorf("%s, %s in: %+v, want %d since an hour ago", name, look.at, got, look.want)
			}
		}
	}
}

// What was known of a copy goes with the copy: one being filled is told of by what was set
// aside, and one the group let go is none of this member's.
func TestWhatIsKnownGoesWithTheCopy(t *testing.T) {
	t.Parallel()
	without := with(leader(held("b", 266, 1, 266)), func(c *streamCopy) { c.members = ids("b", "c") })
	for name, c := range map[string]struct {
		mine, theirs streamCopy
		filling      bool
		want         int
	}{
		"held still":                     {held("a", 197, 70, 266), leader(held("b", 266, 1, 266)), false, 1},
		"not opened yet":                 {streamCopy{}, leader(held("b", 266, 1, 266)), false, 1},
		"nobody answers":                 {streamCopy{}, streamCopy{}, false, 1},
		"let go":                         {streamCopy{}, without, false, 0},
		"let go, and not dropped so far": {held("a", 197, 70, 266), without, false, 1},
		"being filled":                   {held("a", 1, 1, 1), leader(held("b", 266, 1, 266)), true, 0},
	} {
		r, own := threeCopies(c.mine, c.theirs, streamCopy{}, noon)
		if c.mine.group == "" {
			delete(own, "S")
		}
		r.known["S"] = known{Stream: "S"}
		if c.filling {
			r.filling["S"] = Short{Stream: "S"}
		}
		r.settle(own, noon)
		if len(r.known) != c.want {
			t.Errorf("%s: known %+v, want %d", name, r.known, c.want)
		}
	}
}

// WHAT IS GONE IS FORGOTTEN ON EVERY MEMBER, one that refills no copies too: the stream was
// deleted, or its group let this member go. Until the others have said so the alarm stands.
func TestAMemberThatRefillsNothingForgetsWhatIsGone(t *testing.T) {
	t.Parallel()
	in := func(c streamCopy) map[string]streamCopy { return map[string]streamCopy{"S": c} }
	for name, c := range map[string]struct {
		theirs map[string]streamCopy
		err    error
		at     time.Duration
		want   int
	}{
		"deleted":              {nil, jetstream.ErrStreamNotFound, 0, 0},
		"the broker is silent": {nil, errors.New("no answer"), 0, 1},
		"nobody answers":       {nil, jetstream.ErrStreamNotFound, time.Hour, 1},
		"let go":               {in(with(leader(held("b", 266, 1, 266)), func(c *streamCopy) { c.members = ids("b", "c", "d") })), nil, 0, 0},
		"there":                {in(leader(held("b", 266, 1, 266))), nil, 0, 1},
	} {
		w := &Watch{ns: ownCopy{}, stopped: writesAll, storeDir: t.TempDir(), record: recordOf("a"), streams: noStreams{err: c.err}}
		w.record.known["S"] = known{Stream: "S", Group: "S-1", Since: noon}
		w.remember()
		w.record.said[idOf("b")] = report{at: noon.Add(-c.at), copies: c.theirs}
		w.forgetGone(t.Context(), noon)
		noted, err := readKnown(w.storeDir)
		if got := w.record.short(noon); len(got) != c.want || len(noted) != c.want || err != nil {
			t.Errorf("%s: reported %+v, noted %+v (%v); want %d", name, got, noted, err, c.want)
		}
	}
}

// The note is written where what it tells changed, and the counts in it every few seconds, not
// with every message: a start after a crash goes by them.
func TestTheNoteIsWrittenWhereItTellsSomethingNew(t *testing.T) {
	t.Parallel()
	w := &Watch{storeDir: t.TempDir(), record: recordOf("a")}
	note := filepath.Join(w.storeDir, knownFile)
	differ := func(own streamCopy) {
		w.record.differs[pair{"S", idOf("b")}] = difference{since: noon, last: noon.Add(lookEvery), missing: 69}
		w.record.own = copies(own, false)
		w.remember()
	}
	differ(held("a", 197, 70, 266))
	first, err := readKnown(w.storeDir)
	if s := first["S"]; err != nil || s.Missing != 69 || s.Group != "S-1" || s.Member != idOf("b") || s.Held == nil || s.Held.Messages != 197 || s.Held.Last != 266 ||
		len(s.Members) != 3 || s.Members[idOf("c")].Name != "c" {
		t.Fatalf("noted %+v (%v)", first, err)
	}
	if err := os.Remove(note); err != nil {
		t.Fatal(err)
	}
	if differ(held("a", 198, 70, 267)); there(note) {
		t.Error("the note was written anew for one more message, right after the last time")
	}
	w.notedAt = w.notedAt.Add(-relookEvery)
	if differ(held("a", 198, 70, 267)); !there(note) {
		t.Error("the note still tells of a message fewer than the copy has held for seconds")
	}
	if err := os.Remove(note); err != nil {
		t.Fatal(err)
	}
	w.notedAt = w.notedAt.Add(-relookEvery)
	if differ(held("a", 198, 70, 267)); there(note) {
		t.Error("the note was written anew, and nothing had changed")
	}
	clear(w.record.differs)
	w.record.differs[pair{"S", idOf("c")}] = difference{since: noon, last: noon.Add(lookEvery), missing: 70}
	if w.remember(); !there(note) {
		t.Error("another member holds more, and the note doesn't say so")
	}
	w.record.filling["S"] = Short{Stream: "S"}
	if w.remember(); there(note) {
		t.Error("the copy is being filled, and the next start is told to look at it again")
	}
	clear(w.record.filling)
	w.remember()
	clear(w.record.differs)
	if w.remember(); there(note) {
		t.Error("nothing is short, and the note is still there")
	}
}

// closing is member a's server where it is shut down while an answer is judged: asked for its copies it says so, and once it is gone it
// tells of none.
type closing struct{ asked, gone chan struct{} }

func (closing) Name() string                                   { return "a" }
func (closing) Raftz(*server.RaftzOptions) *server.RaftzStatus { return nil }

func (s closing) Jsz(*server.JSzOptions) (*server.JSInfo, error) {
	s.asked <- struct{}{}
	<-s.gone
	return &server.JSInfo{}, nil
}

// WHAT A MEMBER KNOWS OF ITS SHORT COPIES AS IT STOPS, ITS NEXT START KNOWS. An answer may still be judged as the comparison ends, and the
// server that is shut down then tells of no copy, without an error. So nothing goes into the note after [Watch.Close].
//
// Mutation: don't seal the note; or write it although it is sealed.
func TestAnAnswerJudgedAsTheMemberStopsTakesNothingOutOfTheNote(t *testing.T) {
	t.Parallel()
	ns := closing{asked: make(chan struct{}, 8), gone: make(chan struct{})}
	w := &Watch{ns: ns, stopped: writesAll, storeDir: t.TempDir(), record: recordOf("a"), stop: func() {}}
	w.record.differs[pair{"S", idOf("b")}] = difference{since: noon.Add(-lookEvery), last: noon, missing: 69}
	w.remember()
	body, err := json.Marshal(server.ServerAPIJszResponse{Server: &server.ServerInfo{Name: "b"}, Data: &server.JSInfo{}})
	if err != nil {
		t.Fatal(err)
	}
	var judging sync.WaitGroup
	judging.Go(func() { w.answered(&nats.Msg{Data: body}) })
	<-ns.asked
	w.Close()
	close(ns.gone)
	judging.Wait()
	if noted, err := readKnown(w.storeDir); len(noted) != 1 || err != nil {
		t.Errorf("the next start is told of %+v (%v), want the copy of S that lacks 69", noted, err)
	}
}
