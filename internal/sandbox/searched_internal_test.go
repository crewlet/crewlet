package sandbox

import (
	"context"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
)

// searchedLog is the executor log as a search reads it, its archives streamed
// from the store: every row of the harness but the launching conversation's,
// in the order it holds them.
type searchedLog struct {
	*keptRestore
	order []string
}

func (l *searchedLog) Searched(_ context.Context, _, conversationKey, harness string) ([]executorkeep.TurnRow,
	error) {
	var out []executorkeep.TurnRow
	for _, turn := range l.order {
		if row := l.rows[turn]; row.Harness == harness && row.ConversationKey != conversationKey {
			out = append(out, row)
		}
	}
	return out, nil
}

// searchingRunner is a runner whose harness searches its own store, or not,
// and restores an archive of a release past 0.1, under the entry it ran under
// alone.
type searchingRunner struct {
	Runner
	searches bool
}

func (searchingRunner) Name() string             { return "hermes" }
func (r searchingRunner) SearchesSessions() bool { return r.searches }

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
	at := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	log := &searchedLog{keptRestore: &keptRestore{rows: map[string]executorkeep.TurnRow{},
		archives: map[string][]byte{}}}
	type kept struct {
		turn    string
		plain   int64
		entry   string
		release string
	}
	for _, k := range []kept{
		{"newest", 1 << 20, "entry-a", "0.23.3"},
		{"elsewhere", 1 << 20, "entry-b", "0.23.3"},
		{"floor", 1 << 20, "entry-a", "0.1.0"},
		{"continued", 1 << 20, "entry-a", "0.23.3"},
		{"too-large", executorkeep.SearchedPlainMaxBytes, "entry-a", "0.23.3"},
		{"older", 1 << 20, "entry-a", "0.23.3"},
		{"unstated", 0, "entry-a", "0.23.3"},
	} {
		key := objstore.KeyAt(at.Add(time.Duration(len(log.order)) * time.Minute))
		body := []byte("archive of " + k.turn)
		log.rows[k.turn] = executorkeep.TurnRow{Handle: "swe", Turn: k.turn, ConversationKey: "chat:" + k.turn,
			Harness: "hermes", HarnessVersion: k.release, SessionID: "s-" + k.turn, Entry: k.entry,
			ArchiveFormat: 1, PlainBytes: k.plain,
			Object: objstore.Object{Key: key, Hash: objstore.HashOf(body), Size: int64(len(body))}}
		log.archives[key.String()] = body
		log.order = append(log.order, k.turn)
	}
	c := &Coordinator{searches: log, restore: log.keptRestore}
	req := LaunchRequest{Entry: "entry-a",
		Turn: TurnRef{AgentHandle: "swe", TurnID: "t-now", ConversationKey: "chat:now"}}

	set := c.searchedSessions(t.Context(), req, searchingRunner{searches: true}, "s-continued")
	defer set.close()
	var handed []string
	for _, s := range set.sessions {
		body, err := io.ReadAll(s.Body)
		if err != nil || string(body) != "archive of "+s.Archive.SessionID[2:] {
			t.Errorf("searched session %s streamed %q (%v), want its row's archive", s.Archive.SessionID, body, err)
		}
		handed = append(handed, s.Archive.SessionID)
	}
	if want := []string{"s-newest", "s-elsewhere", "s-older"}; !slices.Equal(handed, want) {
		t.Errorf("the run is handed %v, want the seat's other sessions newest first, within the budget: %v",
			handed, want)
	}
	want := []searchedLeftOut{{"floor", searchedNotRestored}, {"too-large", searchedPastBudget},
		{"unstated", searchedPastBudget}}
	if !slices.Equal(set.leftOut, want) {
		t.Errorf("the launch names %+v left out, want %+v", set.leftOut, want)
	}
	if line := set.leftOutLine(); line != "floor: "+searchedNotRestored+"; too-large: "+searchedPastBudget+
		"; unstated: "+searchedPastBudget {
		t.Errorf("the launch's line names %q", line)
	}

	if none := c.searchedSessions(t.Context(), req, searchingRunner{}, "s-continued"); len(none.sessions) != 0 ||
		len(none.leftOut) != 0 {
		t.Errorf("a runner that searches no store is handed %d sessions", len(none.sessions))
	}
}
