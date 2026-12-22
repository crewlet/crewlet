package sandbox

import (
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
)

// searchedLog is the executor log as a search reads it, its archives streamed
// from the store: every row of the harness but the launching conversation's,
// in the order it holds them, where it ended within what the launch asks, and
// cut, the turns a bound left out.
type searchedLog struct {
	*keptRestore
	order []string
	cut   []string
}

func (l *searchedLog) Searched(_ context.Context, _, conversationKey, harness string,
	ended executorkeep.SearchedEnds) (SearchedRows, error) {
	out := SearchedRows{Cut: l.cut, CutUnread: 2}
	for _, turn := range l.order {
		if row := l.rows[turn]; row.Harness == harness && row.ConversationKey != conversationKey &&
			ended.Holds(row.EndedAt) {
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

// searchingRunner is a runner whose harness searches its own store, or not,
// and restores an archive of a release past 0.1, under the entry it ran under
// alone.
type searchingRunner struct {
	Runner
	searches bool
	idle     time.Duration
	learned  map[string]time.Time
}

func (searchingRunner) Name() string             { return "hermes" }
func (r searchingRunner) SearchesSessions() bool { return r.searches }

func (r searchingRunner) SearchedEnds(now time.Time) executorkeep.SearchedEnds {
	return executorkeep.SearchedEnds{Before: now.Add(-r.idle)}
}

func (r searchingRunner) LearnedSessions(context.Context, *HarnessMemory, MemoryRoom,
	time.Time) (map[string]time.Time, error) {
	return r.learned, nil
}

func (searchingRunner) CheckInPlace(context.Context, Sandbox) (CarryCheck, error) {
	return CarryCheck{}, nil
}

func (searchingRunner) CheckCarry(context.Context, Sandbox, SessionArchive) (CarryCheck, error) {
	return CarryCheck{}, nil
}

func (searchingRunner) RestoresUnder(archive SessionArchive, entry string) SessionContinuity {
	switch {
	case archive.Version == "0.1.0":
		return refusedFor(executorkeep.LossReleaseFloor, "a release no box continues")
	case archive.Entry != entry:
		return refusedFor(executorkeep.LossEntryChanged, "another entry")
	}
	return continues
}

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
			Object: objstore.Object{Key: key, Hash: objstore.HashOf(body), Size: int64(len(body))}}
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

	set := c.searchedSessions(t.Context(), searchedRequest, searchingRunner{searches: true}, "s-continued")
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

	none := c.searchedSessions(t.Context(), searchedRequest, searchingRunner{}, "s-continued")
	if len(none.sessions) != 0 || none.record != nil {
		t.Errorf("a runner that searches no store is handed %d sessions, and its launch says %+v",
			len(none.sessions), none.record)
	}
}

// A HARNESS WITH A USE ONLY FOR SESSIONS IDLE FOR A WHILE IS HANDED NONE
// FRESHER, by the launch's own clock, and each it is handed says when it ended:
// one too fresh is not named left out, since a later launch hands it.
//
// Mutation: ask the log for any session, or hand one without its end.
func TestAHarnessIsHandedNoSessionTooFreshForIt(t *testing.T) {
	t.Parallel()
	log := searchedWorld(t)
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for turn, idle := range map[string]time.Duration{"newest": time.Hour, "elsewhere": 6 * time.Hour, "older": 9 * time.Hour} {
		row := log.rows[turn]
		row.EndedAt = at.Add(-idle)
		log.rows[turn] = row
	}
	log.order, log.cut = []string{"newest", "elsewhere", "older"}, nil
	c := &Coordinator{now: func() time.Time { return at }, searches: log, restore: log.keptRestore}
	set := c.searchedSessions(t.Context(), searchedRequest, searchingRunner{searches: true, idle: 6 * time.Hour}, "")
	if got, want := handedOf(t, set), []string{"s-elsewhere", "s-older"}; !slices.Equal(got, want) {
		t.Fatalf("the run is handed %v, want those idle for six hours %v", got, want)
	}
	if ended := set.sessions[1].Ended; !ended.Equal(at.Add(-9 * time.Hour)) {
		t.Errorf("a session is said to have ended at %v, want its turn's end", ended)
	}
	if len(set.record.LeftOut) != 0 {
		t.Errorf("the launch names %+v left out, want none", set.record.LeftOut)
	}

	// AND NONE IT HAS USED ALREADY, but one that went on since.
	// Mutation: hand a used one again, or keep back one that went on.
	used := searchingRunner{searches: true, idle: 6 * time.Hour, learned: map[string]time.Time{
		"s-elsewhere": at.Add(-7 * time.Hour), "s-older": at.Add(-9 * time.Hour)}}
	set = c.searchedSessions(t.Context(), searchedRequest, used, "")
	if got, want := handedOf(t, set), []string{"s-elsewhere"}; !slices.Equal(got, want) || len(set.record.LeftOut) != 0 {
		t.Errorf("the run is handed %v, %+v left out; want the one that went on since it was used, %v, and none named",
			got, set.record.LeftOut, want)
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
		set := c.searchedSessions(t.Context(), searchedRequest, searchingRunner{searches: true}, "")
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
		set := c.searchedSessions(t.Context(), searchedRequest, searchingRunner{searches: true}, "s-continued")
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

// decidedSearches is a log of searched sessions that says, on its read,
// whether the launch reading it had told its decision yet.
type decidedSearches struct {
	decided    *[]LaunchDecision
	readsAfter []int
}

func (d *decidedSearches) Searched(context.Context, string, string, string,
	executorkeep.SearchedEnds) (SearchedRows, error) {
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
