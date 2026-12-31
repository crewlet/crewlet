package sandbox

import (
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/provenance"
)

// searchedLog is the executor log as a search reads it, its archives streamed
// from the store: every row of the harness but the launching conversation's,
// in the order it holds them, whenever they were kept, as a data node of an
// older build does, and cut, the turns a bound left out. None that sight does not
// show, which every data node that answers holds it to.
type searchedLog struct {
	*keptRestore
	order  []string
	cut    []string
	asked  []executorkeep.SearchedKept // the window of each read
	sights []executorkeep.EmailSight   // and which emails it was to see
}

func (l *searchedLog) Searched(_ context.Context, _, conversationKey, harness string,
	kept executorkeep.SearchedKept, sight executorkeep.EmailSight) (SearchedRows, error) {
	l.asked, l.sights = append(l.asked, kept), append(l.sights, sight)
	out := SearchedRows{Cut: l.cut, CutUnread: 2}
	for _, turn := range l.order {
		if row := l.rows[turn]; row.Harness == harness && row.ConversationKey != conversationKey && sight.Shows(turn, row.Emails) {
			out.Rows = append(out.Rows, row)
		}
	}
	return out, nil
}

// waitedRestore is a store whose read of the archive of slow answers only
// once the read's context ends, as a store that does not answer in time.
type waitedRestore struct {
	*keptRestore
	slow string
}

func (w waitedRestore) Open(ctx context.Context, row executorkeep.TurnRow) (io.ReadCloser, error) {
	if row.Turn == w.slow {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return w.keptRestore.Open(ctx, row)
}

// searchingRunner is a runner whose harness searches its own store, or not, the
// sessions search says, and takes an archive of a release past 0.1.
type searchingRunner struct {
	Runner
	searches bool
	search   SessionSearch
	idle     time.Duration        // how long ago a session was kept at least, zero for any
	learned  map[string]time.Time // what [searchingRunner.LearnedSessions] answers
	asked    *string              // the session the launch said the run continues
	env      *map[string]string   // the box's environment the launch said it has
}

func (searchingRunner) Name() string { return "hermes" }
func (r searchingRunner) SessionSearch(_ *HarnessMemory, env map[string]string, continuing string, now time.Time) (SessionSearch, bool) {
	if r.asked != nil {
		*r.asked = continuing
	}
	if r.env != nil {
		*r.env = env
	}
	if r.idle != 0 {
		r.search.Kept.Before = now.Add(-r.idle)
	}
	return r.search, r.searches
}

func (searchingRunner) TakesSearched(archive SessionArchive) bool { return archive.Version != "0.1.0" }

func (r searchingRunner) LearnedSessions(context.Context, *HarnessMemory, MemoryRoom,
	time.Time) (map[string]time.Time, error) {
	return r.learned, nil
}

var _ SessionSearcher = searchingRunner{}

// searchedWorld is a seat's log of seven sessions of the searching harness,
// newest first, one under another entry, one of a release no box restores, one
// the launch continues, one at the whole plaintext budget, one stating no size
// and one whose archive the store no longer holds; and two the read's bound
// cut.
func searchedWorld(t *testing.T) *searchedLog {
	t.Helper()
	at := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	log := &searchedLog{keptRestore: &keptRestore{rows: map[string]executorkeep.TurnRow{},
		archives: map[string][]byte{}}, cut: []string{"cut-1", "cut-2"}}
	for _, k := range []struct {
		turn    string
		plain   int64
		entry   string
		release string
	}{
		{"newest", 1 << 20, "entry-a", "0.23.3"},
		{"elsewhere", 1 << 20, "entry-b", "0.23.3"},
		{"floor", 1 << 20, "entry-a", "0.1.0"},
		{"continued", 1 << 20, "entry-a", "0.23.3"},
		{"too-large", executorkeep.SearchedPlainMaxBytes, "entry-a", "0.23.3"},
		{"gone", 1 << 20, "entry-a", "0.23.3"},
		{"older", 1 << 20, "entry-a", "0.23.3"},
		{"unstated", 0, "entry-a", "0.23.3"},
	} {
		key := objstore.KeyAt(at.Add(time.Duration(len(log.order)) * time.Minute))
		body := []byte("archive of " + k.turn)
		log.rows[k.turn] = executorkeep.TurnRow{Handle: "swe", Turn: k.turn, ConversationKey: "chat:" + k.turn,
			Harness: "hermes", HarnessVersion: k.release, SessionID: "s-" + k.turn, Entry: k.entry,
			ArchiveFormat: 1, PlainBytes: k.plain,
			CapturedAt: at.Add(-time.Duration(len(log.order)) * time.Hour),
			Object:     objstore.Object{Key: key, Hash: objstore.HashOf(body), Size: int64(len(body))}}
		if k.turn != "gone" {
			log.archives[key.String()] = body
		}
		log.order = append(log.order, k.turn)
	}
	return log
}

// searchedRequest is a launch of a new conversation of seat swe under entry-a.
var searchedRequest = LaunchRequest{Entry: "entry-a",
	Turn: TurnRef{AgentHandle: "swe", TurnID: "t-now", ConversationKey: "chat:now"}}

// handedOf opens each session of set as a runner would, failing t on one that
// does not stream its row's archive, and answers their ids.
func handedOf(t *testing.T, set searchedSet) []string {
	t.Helper()
	var handed []string
	for _, s := range set.sessions {
		body, err := s.Open(t.Context())
		if err != nil {
			t.Fatalf("open %s: %v", s.Archive.SessionID, err)
		}
		got, err := io.ReadAll(body)
		if err = errors.Join(err, body.Close()); err != nil || string(got) != "archive of "+s.Turn {
			t.Errorf("searched session %s streamed %q (%v), want its row's archive", s.Archive.SessionID, got, err)
		}
		handed = append(handed, s.Archive.SessionID)
	}
	return handed
}

// A HARNESS SEARCHING ITS STORE IS HANDED THE SEAT'S OTHER SESSIONS: a launch
// on a searching runner hands its run every other session the log answers,
// each the archive its row names, newest first, one run under another entry
// included (a searched session is never resumed); never the session it
// continues; and it names each it left out and why: one past what the
// plaintext budget leaves (one stating no size counted at the most a session
// holds) and one of a release no box restores. A runner that searches no
// store is handed none.
//
// Mutation: drop the budget, leave a cut unnamed, hold a searched session to
// the launch's entry, hand the continued session again, or hand a
// non-searching runner its sessions, and a check goes red.
func TestAHarnessSearchingItsStoreIsHandedTheSeatsOtherSessions(t *testing.T) {
	t.Parallel()
	log := searchedWorld(t)
	c := &Coordinator{now: time.Now, searches: log, restore: log.keptRestore}

	set := c.searchedSessions(t.Context(), searchedRequest, searchingRunner{searches: true}, nil, "s-continued")
	if want := []string{"s-newest", "s-elsewhere", "s-older"}; !slices.Equal(handedOf(t, set), want) {
		t.Errorf("the run is handed %v, want the seat's other sessions newest first, within the budget: %v",
			handedOf(t, set), want)
	}
	want := &executorkeep.SessionsSearched{Handed: 3, CutUnread: 2, LeftOut: []executorkeep.SearchedLeftOut{
		{Turn: "cut-1", Why: executorkeep.SearchedPastBound}, {Turn: "cut-2", Why: executorkeep.SearchedPastBound},
		{Turn: "floor", Session: "s-floor", Why: executorkeep.SearchedNotRestored},
		{Turn: "too-large", Session: "s-too-large", Why: executorkeep.SearchedPastBudget},
		{Turn: "gone", Session: "s-gone", Why: executorkeep.SearchedUnreadable},
		{Turn: "unstated", Session: "s-unstated", Why: executorkeep.SearchedPastBudget}}}
	if !reflect.DeepEqual(set.record, want) {
		t.Errorf("the launch says %+v, want %+v", set.record, want)
	}
	if line := searchedLine(set.record.LeftOut); line != "cut-1: past_bound; cut-2: past_bound; "+
		"floor: not_restored; too-large: past_budget; gone: unreadable; unstated: past_budget" {
		t.Errorf("the launch's line names %q", line)
	}

	none := c.searchedSessions(t.Context(), searchedRequest, searchingRunner{}, nil, "s-continued")
	if len(none.sessions) != 0 || none.record != nil {
		t.Errorf("a runner that searches no store is handed %d sessions, and its launch says %+v",
			len(none.sessions), none.record)
	}
}

// A HARNESS WITH A USE ONLY FOR SESSIONS IDLE FOR A WHILE IS HANDED NONE
// FRESHER, by the launch's own clock: the log is asked for the others alone, and
// one too fresh that an older data node answers all the same is passed over, and
// not named left out, since a later launch hands it. What that node cut says
// nothing of its age, so it stays named.
//
// Mutation: ask the log for any session, trust its answer, or drop its cut.
func TestAHarnessIsHandedNoSessionTooFreshForIt(t *testing.T) {
	t.Parallel()
	log := searchedWorld(t)
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for turn, idle := range map[string]time.Duration{"newest": time.Hour, "elsewhere": 6 * time.Hour, "older": 9 * time.Hour} {
		row := log.rows[turn]
		row.EndedAt = at.Add(-idle)
		log.rows[turn] = row
	}
	log.order, log.cut = []string{"newest", "elsewhere", "older"}, []string{"cut-1"}
	c := &Coordinator{now: func() time.Time { return at }, searches: log, restore: log.keptRestore}
	set := c.searchedSessions(t.Context(), searchedRequest, searchingRunner{searches: true, idle: 6 * time.Hour}, nil, "")
	if got, want := handedOf(t, set), []string{"s-elsewhere", "s-older"}; !slices.Equal(got, want) {
		t.Fatalf("the run is handed %v, want those idle for six hours %v", got, want)
	}
	if want := []executorkeep.SearchedKept{{Before: at.Add(-6 * time.Hour)}}; !slices.Equal(log.asked, want) {
		t.Errorf("the log was asked for what was kept within %+v, want %+v", log.asked, want)
	}
	if want := []executorkeep.SearchedLeftOut{{Turn: "cut-1", Why: executorkeep.SearchedPastBound}}; !slices.Equal(
		set.record.LeftOut, want) {
		t.Errorf("the launch names %+v left out, want the one the log cut alone, %+v", set.record.LeftOut, want)
	}
	log.cut = nil

	// AND NONE IT HAS USED ALREADY, but one that went on since.
	// Mutation: hand a used one again, keep back one that went on, or count a
	// used one among the fewest.
	used := searchingRunner{searches: true, idle: 6 * time.Hour, learned: map[string]time.Time{
		"s-elsewhere": at.Add(-7 * time.Hour), "s-older": at.Add(-9 * time.Hour)}}
	set = c.searchedSessions(t.Context(), searchedRequest, used, nil, "")
	if got, want := handedOf(t, set), []string{"s-elsewhere"}; !slices.Equal(got, want) || len(set.record.LeftOut) != 0 {
		t.Errorf("the run is handed %v, %+v left out; want the one that went on since it was used, %v, and none named",
			got, set.record.LeftOut, want)
	}
	used.search.Fewest = 2
	if set = c.searchedSessions(t.Context(), searchedRequest, used, nil, ""); len(set.sessions) != 0 ||
		!strings.Contains(set.record.Unsearched, "once 2 can be handed to it, and 1 can") {
		t.Errorf("a harness that searches two, one of them used, is handed %d, its launch saying %+v",
			len(set.sessions), set.record)
	}
}

// boundedLog is the executor log as this build's data node reads it: what was
// kept within the window, newest first, at its bounds. Past reads of it fail.
type boundedLog struct {
	*searchedLog
	reads int
}

func (l *boundedLog) Searched(_ context.Context, _, _, _ string, kept executorkeep.SearchedKept,
	sight executorkeep.EmailSight) (SearchedRows, error) {
	l.sights = append(l.sights, sight)
	if l.asked = append(l.asked, kept); len(l.asked) > l.reads {
		return SearchedRows{}, errors.New("no data node answers")
	}
	var out SearchedRows
	for _, turn := range l.order {
		switch row := l.rows[turn]; {
		case !kept.Holds(row.CapturedAt, row.EndedAt):
		case len(out.Rows) < executorkeep.SearchedMaxSessions:
			out.Rows = append(out.Rows, row)
		case len(out.Cut) < executorkeep.SearchedMaxSessions:
			out.Cut = append(out.Cut, turn)
		default:
			out.CutUnread++
		}
	}
	return out, nil
}

// A SESSION ITS HARNESS HAS USED TAKES NO OTHER'S PLACE: where the newest the log
// answers are used, it is asked for older ones, two kept at one instant both
// read, until as many as it answers are handed or it cut none. An older read
// that fails leaves the run what the others found.
//
// Mutations, each red: ask once; ask for what was kept strictly before; hand
// past the bound, or leave those unnamed; hand none where a later read fails; or
// stop at an older read that repeats one row and has no other used.
func TestAUsedSessionTakesNoOthersPlace(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	log := &searchedLog{keptRestore: &keptRestore{rows: map[string]executorkeep.TurnRow{}, archives: map[string][]byte{}}}
	used := searchingRunner{searches: true, learned: map[string]time.Time{}}
	for i := range 40 {
		turn, kept := strconv.Itoa(i), at.Add(-time.Duration(i)*time.Hour)
		if i == 16 {
			kept = at.Add(-15 * time.Hour)
		}
		key, body := objstore.KeyAt(at.Add(time.Duration(i)*time.Minute)), []byte("archive of "+turn)
		log.rows[turn] = executorkeep.TurnRow{Handle: "swe", Turn: turn, ConversationKey: "chat:" + turn, Harness: "hermes",
			HarnessVersion: "0.23.3", SessionID: "s-" + turn, ArchiveFormat: 1, PlainBytes: 1, CapturedAt: kept,
			Object: objstore.Object{Key: key, Hash: objstore.HashOf(body), Size: int64(len(body))}}
		log.archives[key.String()] = body
		log.order = append(log.order, turn)
		if i < 20 && i != 16 {
			used.learned["s-"+turn] = kept
		}
	}
	ids := func(prefix string, from, to int) (out []string) {
		for i := from; i <= to; i++ {
			out = append(out, prefix+strconv.Itoa(i))
		}
		return out
	}
	for reads, want := range map[int]struct{ handed, cut []string }{
		3: {handed: append([]string{"s-16"}, ids("s-", 20, 34)...), cut: ids("", 35, 39)},
		2: {handed: append([]string{"s-16"}, ids("s-", 20, 30)...), cut: ids("", 31, 39)},
	} {
		log.asked = nil
		c := &Coordinator{now: time.Now, searches: &boundedLog{searchedLog: log, reads: reads}, restore: log.keptRestore}
		set := c.searchedSessions(t.Context(), searchedRequest, used, nil, "")
		if got := handedOf(t, set); !slices.Equal(got, want.handed) {
			t.Errorf("after %d reads the run is handed %v, want %v", reads, got, want.handed)
		}
		var cut []string
		for _, out := range set.record.LeftOut {
			cut = append(cut, out.Turn)
		}
		if !slices.Equal(cut, want.cut) || set.record.CutUnread != 0 {
			t.Errorf("after %d reads the launch names %v and %d more left out, want %v", reads, cut, set.record.CutUnread, want.cut)
		}
		if len(log.asked) != 3 {
			t.Errorf("the log was asked %d times, want 3", len(log.asked))
		}
	}
	// THE FIRST PAGE USED WHOLE: the next opens at its last row, and is one short.
	for i := 16; i < 20; i++ {
		delete(used.learned, "s-"+strconv.Itoa(i))
	}
	log.asked = nil
	c := &Coordinator{now: time.Now, searches: &boundedLog{searchedLog: log, reads: 3}, restore: log.keptRestore}
	set := c.searchedSessions(t.Context(), searchedRequest, used, nil, "")
	if got, want := handedOf(t, set), ids("s-", 16, 31); !slices.Equal(got, want) {
		t.Errorf("past a page used whole the run is handed %v, want %v", got, want)
	}
}

// A HARNESS THAT SEARCHES ONLY WHAT IS NEW IS HANDED ONLY THAT, EACH WITH WHEN
// IT WAS KEPT, AND NOTHING IS READ WHERE IT SEARCHES NONE: the log is asked for
// what was kept after the harness's instant, and one an older data node answers
// all the same is passed over, with every conversation it cut, each older still;
// with fewer than the harness searches at all none is handed, said with since
// when, no archive streamed, counting only those the launch could hand; and a
// harness that searches none now has its reason said and the log left unread.
//
// Mutations, each red: ask the log from the zero instant, trust its answer or
// its cut, drop Kept or date it by the capture alone, count the continued session
// or one of a release no box takes, read the log before None, or leave the
// harness untold the box's environment or which session the run continues.
func TestAHarnessSearchingOnlyWhatIsNewIsHandedOnlyThat(t *testing.T) {
	t.Parallel()
	log := searchedWorld(t)
	c := &Coordinator{now: time.Now, searches: log, restore: log.keptRestore}
	after := log.rows["too-large"].CapturedAt
	// Captured before it, by a turn that ended since.
	older := log.rows["older"]
	older.EndedAt = after.Add(time.Minute)
	log.rows["older"] = older
	var asked string
	var env map[string]string
	req := searchedRequest
	req.Spec.Env = map[string]string{"HARNESS_SWITCH": "1"}
	run := func(search SessionSearch) searchedSet {
		return c.searchedSessions(t.Context(), req,
			searchingRunner{searches: true, search: search, asked: &asked, env: &env}, nil, "s-continued")
	}
	// Kept after it: newest, elsewhere and older; floor, which no box takes;
	// and continued, which the run goes on in.
	newer := executorkeep.SearchedKept{After: after}
	set := run(SessionSearch{Kept: newer, Fewest: 3})
	if asked != "s-continued" {
		t.Errorf("the harness was asked what a run continuing %q searches, want s-continued", asked)
	}
	if env["HARNESS_SWITCH"] != "1" {
		t.Errorf("the harness was asked under the environment %v, want the box's own", env)
	}
	if got := handedOf(t, set); !slices.Equal(got, []string{"s-newest", "s-elsewhere", "s-older"}) {
		t.Errorf("the run is handed %v, want those kept after %v", got, after)
	}
	if want := []executorkeep.SearchedLeftOut{{Turn: "floor", Session: "s-floor", Why: executorkeep.SearchedNotRestored}}; !slices.Equal(
		set.record.LeftOut, want) || set.record.CutUnread != 0 {
		t.Errorf("the launch leaves out %+v and %d more, want %+v and none kept before %v", set.record.LeftOut,
			set.record.CutUnread, want, after)
	}
	for _, s := range set.sessions {
		want := log.rows[s.Turn].CapturedAt
		if s.Turn == "older" {
			want = older.EndedAt
		}
		if !s.Kept.Equal(want) {
			t.Errorf("session %s is handed as kept at %v, want %v", s.Turn, s.Kept, want)
		}
	}
	streamed := log.streams()
	if few := run(SessionSearch{Kept: newer, Fewest: 4}); len(few.sessions) != 0 ||
		!strings.Contains(few.record.Unsearched, "once 4 kept since "+after.Format(time.RFC3339)+" can be handed to it, and 3 can") ||
		len(few.record.LeftOut) != 0 {
		t.Errorf("with fewer than it searches the run is handed %d sessions, its launch saying %+v", len(few.sessions), few.record)
	}
	if want := []executorkeep.SearchedKept{newer, newer}; !slices.Equal(log.asked, want) {
		t.Errorf("the log was asked for what was kept within %+v, want %+v", log.asked, want)
	}
	if none := run(SessionSearch{None: "not due"}); len(none.sessions) != 0 || none.record.Unsearched != "not due" ||
		len(log.asked) != 2 {
		t.Errorf("a harness that searches none now is handed %d sessions, its launch saying %+v, after %d reads of the log",
			len(none.sessions), none.record, len(log.asked))
	}
	if n := log.streams(); n != streamed {
		t.Errorf("launches that handed nothing streamed %d archives", n-streamed)
	}
}

// A HARNESS IS NEVER HANDED FEWER SESSIONS THAN IT SEARCHES, whatever the
// launch's reads leave out: where one that would have made the number cannot be
// read, none is handed, and the launch says so beside the one it could not read.
//
// Mutation: judge the fewest before the reads alone.
func TestAHarnessIsHandedNoSessionWhereItsReadsLeaveTooFew(t *testing.T) {
	t.Parallel()
	log := searchedWorld(t)
	c := &Coordinator{now: time.Now, searches: log, restore: log.keptRestore}
	set := c.searchedSessions(t.Context(), searchedRequest,
		searchingRunner{searches: true, search: SessionSearch{Fewest: 4}}, nil, "s-continued")
	unread := executorkeep.SearchedLeftOut{Turn: "gone", Session: "s-gone", Why: executorkeep.SearchedUnreadable}
	if len(set.sessions) != 0 || set.record.Handed != 0 || !strings.Contains(set.record.Unsearched, "and 3 can") ||
		!slices.Contains(set.record.LeftOut, unread) {
		t.Errorf("with one of four unreadable the run is handed %d sessions, its launch saying %+v", len(set.sessions), set.record)
	}
}

// A COMPANY THAT KEEPS NO SESSION HANDS A SEARCHING HARNESS NONE, and says
// so: the keep switch binds a searched session as it binds a continued one,
// read or not. So does a node built with nothing to restore from.
//
// Mutation: drop the keep check in searchedSessions, and the run is handed the
// seat's sessions and the log is read.
func TestACompanyThatKeepsNoSessionHandsASearchingHarnessNone(t *testing.T) {
	t.Parallel()
	log := searchedWorld(t)
	for name, c := range map[string]*Coordinator{
		"keeps none":         {now: time.Now, searches: log, restore: log.keptRestore, keep: keepsNone{}},
		"nothing to restore": {now: time.Now, searches: log},
	} {
		set := c.searchedSessions(t.Context(), searchedRequest, searchingRunner{searches: true}, nil, "")
		if len(set.sessions) != 0 || set.record == nil || set.record.Handed != 0 ||
			set.record.Unsearched != c.continuesNoKept() || set.record.Unsearched == "" {
			t.Errorf("%s: the run is handed %d sessions, and its launch says %+v", name, len(set.sessions), set.record)
		}
	}
	if n := log.streams(); n != 0 {
		t.Errorf("a launch that hands nothing streamed %d archives", n)
	}
}

// A LAUNCH WAITS ON ITS SEARCHED SESSIONS' READS searchedReadWait IN ALL: a
// store that does not answer one leaves it and every one after it out, named
// past_wait, and the run starts with those read before it.
//
// Mutation: drop the wait (the launch blocks on the store forever, and the
// bubble reports it), or leave the sessions after it unnamed.
func TestALaunchWaitsOnItsSearchedSessionsReadsBoundedly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		log := searchedWorld(t)
		c := &Coordinator{now: time.Now, searches: log, restore: waitedRestore{keptRestore: log.keptRestore, slow: "elsewhere"}}
		began := time.Now()
		set := c.searchedSessions(t.Context(), searchedRequest, searchingRunner{searches: true}, nil, "s-continued")
		if waited := time.Since(began); waited != searchedReadWait {
			t.Errorf("the launch waited %v on its reads, want %v", waited, searchedReadWait)
		}
		if got := handedOf(t, set); !slices.Equal(got, []string{"s-newest"}) {
			t.Errorf("the run is handed %v, want the one read in time", got)
		}
		var waited []string
		for _, out := range set.record.LeftOut {
			if out.Why == executorkeep.SearchedPastWait {
				waited = append(waited, out.Turn)
			}
		}
		if want := []string{"elsewhere", "gone", "older"}; !slices.Equal(waited, want) {
			t.Errorf("the launch names %v past its wait, want %v", waited, want)
		}
	})
}

// A SESSION THE RUNNER COULD NOT WRITE IS LEFT OUT, NAMED: the launch's word
// on what it handed counts only those its runner wrote into the box.
func TestALaunchSaysWhichSearchedSessionsItsRunnerCouldNotWrite(t *testing.T) {
	t.Parallel()
	set := searchedSet{record: &executorkeep.SessionsSearched{Handed: 3,
		LeftOut: []executorkeep.SearchedLeftOut{{Turn: "cut", Why: executorkeep.SearchedPastBound}}}}
	unwritten := executorkeep.SearchedLeftOut{Turn: "t", Session: "s", Why: executorkeep.SearchedNotWritten}
	got := set.started(RunHandle{SearchedNotWritten: []executorkeep.SearchedLeftOut{unwritten}})
	if got.Handed != 2 || !slices.Equal(got.LeftOut, append(set.record.LeftOut, unwritten)) {
		t.Errorf("the launch says %+v", got)
	}
	if set.record.Handed != 3 || len(set.record.LeftOut) != 1 {
		t.Errorf("saying so changed what the launch read: %+v", set.record)
	}
	if (searchedSet{}).started(RunHandle{}) != nil {
		t.Error("a runner that searches no store says something of it")
	}
}

// A MEMORY A RUN HANDED THE SEAT'S SESSIONS LEAVES NAMES THE SEAT AMONG WHOSE
// WORDS IT READ, beside the senders that woke its turn: its harness reads them
// inside itself, where no bridge counts them. A run handed none names no more
// than its senders, whichever harness it runs.
//
// Mutation: attach the senders alone, or the seat whatever was handed.
func TestARunHandedTheSeatsSessionsCountsTheSeatAmongItsMemorysAuthors(t *testing.T) {
	t.Parallel()
	person := provenance.Author{Kind: iam.ActorHuman, Seat: "founder"}
	sender := executorkeep.EntryAuthor{Kind: person.Kind, Seat: person.Seat}
	for _, handed := range []bool{true, false} {
		t.Run(strconv.FormatBool(handed), func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, restore, kept := keptTurn(t)
				rig.runner.Searches = true
				log := &searchedLog{keptRestore: restore}
				if handed {
					row := restore.rows["t1"]
					row.Turn, row.ConversationKey, row.SessionID, row.CapturedAt = "t-before", "chat:before", "s-before", time.Now()
					restore.rows["t-before"], log.order = row, []string{"t-before"}
				}
				req := continuingKept(kept)
				req.MemoryAuthors = []provenance.Author{person}
				c, err := NewCoordinator(CoordinatorOptions{
					Fleet:   fleetOf(nil),
					Answers: rigAnswers(), Leads: rigLeads(),
					Queue: rig.queue, Pending: rig.pending, Manager: rig.manager,
					Resume: &resumeSpy{}, Audience: &audienceSpy{}, Pushes: &pushSpy{},
					Lease:    leased(rigLease),
					Restore:  restore,
					Searches: log,
					SpoolDir: rig.coordinator.spoolDirectory(),
				})
				if err != nil {
					t.Fatalf("NewCoordinator: %v", err)
				}
				t.Cleanup(c.Stop)
				if _, err := c.Launch(t.Context(), rig.manager, req); err != nil {
					t.Fatalf("relaunch: %v", err)
				}
				want := []executorkeep.EntryAuthor{sender}
				if handed {
					want = append(want, executorkeep.EntryAuthor{Kind: iam.ActorAgent, Seat: "swe"})
				}
				if got := rig.get("t1").MemoryAuthors; !slices.Equal(got.Authors, want) {
					t.Errorf("the run's memory names %+v, want %+v", got.Authors, want)
				}
			})
		})
	}
}

// heldRows is a run's rows that say what each run holds of emails, or refuse to.
type heldRows struct {
	PendingStore
	held    map[string]executorkeep.EmailHeld
	refuses error
}

func (h *heldRows) HoldEmails(_ context.Context, turn string, held executorkeep.EmailHeld) (executorkeep.EmailHeld, error) {
	if h.refuses != nil {
		return executorkeep.EmailNone, h.refuses
	}
	h.held[turn] = h.held[turn].With(held)
	return h.held[turn], nil
}

// A SEARCHING HARNESS IS HANDED NO SESSION WHOSE EMAILS ITS TURN MAY NOT SEE: it would find them in
// its own store, where no tool is asked. A launch that does not say what its turn sees is handed
// none of them, and NEITHER IS A HARNESS THAT WRITES NOTES FOR LATER TURNS, though the turn itself
// may see every one, since those notes are read by whoever comes next. What is handed the run's row
// says it holds, before the harness is started, and one that cannot say so is handed nothing.
//
// Mutations, each red: ask the log for all of them where the launch says nothing; pass over
// ForLater; hand them with no word on the row; or hand them where the row refused it.
func TestASearchingHarnessIsHandedNoEmailItsTurnMayNotSee(t *testing.T) {
	t.Parallel()
	const theirs, others = "email:018f3a3a-0000-7000-8000-000000000001", "email:018f3a3a-0000-7000-8000-000000000002"
	world := func(t *testing.T) *searchedLog {
		log := searchedWorld(t)
		at := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
		log.order, log.cut = nil, nil
		for i, held := range []executorkeep.EmailHeld{executorkeep.EmailNone, theirs, others, executorkeep.EmailOfMany,
			executorkeep.EmailOfSite, executorkeep.EmailWritten, "a word of a newer build"} {
			row := log.rows["newest"]
			key, body := objstore.KeyAt(at.Add(time.Duration(i)*time.Hour)), []byte("archive of t-"+strconv.Itoa(i))
			row.Turn, row.SessionID, row.ConversationKey = "t-"+strconv.Itoa(i), "s-"+strconv.Itoa(i), "chat:"+strconv.Itoa(i)
			row.Emails, row.Object = held, objstore.Object{Key: key, Hash: objstore.HashOf(body), Size: int64(len(body))}
			log.rows[row.Turn], log.archives[key.String()] = row, body
			log.order = append(log.order, row.Turn)
		}
		return log
	}
	all := executorkeep.EmailSight{Scope: executorkeep.EmailsAll, Turn: "t-now"}
	for name, tc := range map[string]struct {
		sees   executorkeep.EmailSight
		search SessionSearch
		want   []string
		held   executorkeep.EmailHeld
	}{
		"a launch that says nothing": {want: []string{"s-0"}},
		"a turn that sees none":      {sees: executorkeep.EmailSight{Scope: executorkeep.EmailsNone}, want: []string{"s-0"}},
		"an email's own turn": {sees: executorkeep.EmailSight{Scope: executorkeep.EmailsOfThread, Conversation: theirs},
			want: []string{"s-0", "s-1"}, held: theirs},
		"a turn that sees all":                        {sees: all, want: []string{"s-0", "s-1", "s-2", "s-3", "s-5"}, held: executorkeep.EmailOfMany},
		"a harness that writes notes for later turns": {sees: all, search: SessionSearch{ForLater: true}, want: []string{"s-0"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log, rows := world(t), &heldRows{held: map[string]executorkeep.EmailHeld{}}
			c := &Coordinator{now: time.Now, searches: log, restore: log.keptRestore, pending: rows}
			req := searchedRequest
			req.Turn.EmailSight = tc.sees
			runner := searchingRunner{searches: true, search: tc.search}
			if got := handedOf(t, c.searchedSessions(t.Context(), req, runner, nil, "")); !slices.Equal(got, tc.want) {
				t.Errorf("the run is handed %v, want %v", got, tc.want)
			}
			if got := rows.held["t-now"]; got != tc.held {
				t.Errorf("the run's row says that it holds %q, want %q", got, tc.held)
			}
			rows.refuses = errors.New("the run is gone")
			set := c.searchedSessions(t.Context(), req, runner, nil, "")
			if tc.held == executorkeep.EmailNone {
				if got := handedOf(t, set); !slices.Equal(got, tc.want) {
					t.Errorf("a run with nothing to say on its row is handed %v, want %v", got, tc.want)
				}
			} else if len(set.sessions) != 0 || set.record.Handed != 0 || !strings.Contains(set.record.Unsearched, "the run is gone") {
				t.Errorf("a run whose row can't say what it holds is handed %d sessions, its launch saying %+v",
					len(set.sessions), set.record)
			}
		})
	}
}

// AN OLDER READ IS HELD TO THE SAME EMAILS as the first, where a harness had used what that answered.
func TestAnOlderReadOfSearchedSessionsSeesNoMoreEmails(t *testing.T) {
	t.Parallel()
	log := searchedWorld(t)
	used := searchingRunner{searches: true, learned: map[string]time.Time{"s-newest": log.rows["newest"].CapturedAt}}
	req := searchedRequest
	req.Turn.EmailSight = executorkeep.EmailSight{Scope: executorkeep.EmailsAll, Turn: "t-now"}
	c := &Coordinator{now: time.Now, searches: log, restore: log.keptRestore}
	c.searchedSessions(t.Context(), req, used, nil, "")
	if len(log.sights) < 2 {
		t.Fatalf("the log was read %d times, want an older read too", len(log.sights))
	}
	for i, sight := range log.sights {
		if sight != req.Turn.EmailSight {
			t.Errorf("read %d sees %+v, want %+v", i, sight, req.Turn.EmailSight)
		}
	}
}

// decidedSearches is a log of searched sessions that says, on its read,
// whether the launch reading it had told its decision yet.
type decidedSearches struct {
	decided    *[]LaunchDecision
	readsAfter []int
}

func (d *decidedSearches) Searched(context.Context, string, string, string,
	executorkeep.SearchedKept, executorkeep.EmailSight) (SearchedRows, error) {
	d.readsAfter = append(d.readsAfter, len(*d.decided))
	return SearchedRows{}, nil
}

// A LAUNCH TELLS HOW IT TAKES UP ITS SESSION BEFORE IT READS THE SEAT'S OTHER
// SESSIONS: the read of the executor log, bounded but not instant, never
// holds back what its caller arms and states for the session it runs in.
//
// Mutation: list the searched sessions before req.Decided, and this goes red.
func TestALaunchTellsItsDecisionBeforeItReadsTheSearchedSessions(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, restore, kept := keptTurn(t)
		rig.runner.Searches = true
		var decided []LaunchDecision
		reads := &decidedSearches{decided: &decided}
		req := continuingKept(kept)
		req.Decided = func(d LaunchDecision) { decided = append(decided, d) }
		c, err := NewCoordinator(CoordinatorOptions{
			Fleet:   fleetOf(nil),
			Answers: rigAnswers(), Leads: rigLeads(),
			Queue: rig.queue, Pending: rig.pending, Manager: rig.manager,
			Resume: &resumeSpy{}, Audience: &audienceSpy{}, Pushes: &pushSpy{},
			Lease:    leased(rigLease),
			Restore:  restore,
			Searches: reads,
			SpoolDir: rig.coordinator.spoolDirectory(),
		})
		if err != nil {
			t.Fatalf("NewCoordinator: %v", err)
		}
		t.Cleanup(c.Stop)
		if _, err := c.Launch(t.Context(), rig.manager, req); err != nil {
			t.Fatalf("relaunch: %v", err)
		}
		if !slices.Equal(reads.readsAfter, []int{1}) {
			t.Errorf("the log was read after %v decisions told, want once, after the one", reads.readsAfter)
		}
	})
}
