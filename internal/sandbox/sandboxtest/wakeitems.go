package sandboxtest

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// The cases of a WAKE ITEM ([sandbox.RunNote.Wake]): somebody's message about
// the work a job is doing, filed by the engine alone for that job while it
// works, joined by every wake filed before anything serves it, served to a
// hook once, read only once its session shows it, and the turn's once read.
var wakeItemCases = []struct {
	name string
	fn   func(*testing.T, sandbox.PendingStore)
}{
	{"AWakeIsFiledOnlyForItsJobWhileItWorks", testAWakeIsFiledOnlyForItsJobWhileItWorks},
	{"WakesBetweenTwoStepsJoinOneItem", testWakesBetweenTwoStepsJoinOneItem},
	{"AWakeIsFiledOnceHoweverOftenItIsAsked", testAWakeIsFiledOnceHoweverOftenItIsAsked},
	{"AJobsAndATurnsWakeItemsStopAtTheirBounds", testAJobsAndATurnsWakeItemsStopAtTheirBounds},
	{"PartOfTheRoomIsKeptFromEverybodyElse", testPartOfTheRoomIsKeptFromEverybodyElse},
	{"AMeetsMessagesHaveRoomOfTheirOwn", testAMeetsMessagesHaveRoomOfTheirOwn},
	{"TheMeetsRoomStopsAtItsBounds", testTheMeetsRoomStopsAtItsBounds},
	{"AWakeJoinsAnItemOnlyWhileAllOfItCanBeShown", testAWakeJoinsAnItemOnlyWhileAllOfItCanBeShown},
	{"AWakeItemIsServedToAHookOnce", testAWakeItemIsServedToAHookOnce},
	{"AWakeItemIsReadOnlyOnceItsSessionShowsIt", testAWakeItemIsReadOnlyOnceItsSessionShowsIt},
	{"ARelaunchKeepsTheWakesItsJobReadAndHandsBackTheRest", testARelaunchKeepsTheWakesItsJobReadAndHandsBackTheRest},
	{"AWakeItemIsServedOnlyWholeAsItsServerReadIt", testAWakeItemIsServedOnlyWholeAsItsServerReadIt},
	{"AJobsWakesCrowdOutNoLateCall", testAJobsWakesCrowdOutNoLateCall},
	{"APersonCannotFileAWake", testAPersonCannotFileAWake},
	{"AJobHandsBackOnlyAWakeItWasServed", testAJobHandsBackOnlyAWakeItWasServed},
	{"AMeetsMessageIsNeverHandedBack", testAMeetsMessageIsNeverHandedBack},
	{"AMeetsMessageMovesTheRunsMeetsInItsOwnWrite", testAMeetsMessageMovesTheRunsMeetsInItsOwnWrite},
	{"ARunJoinsAMeetOnceAndNoPastItsBound", testARunJoinsAMeetOnceAndNoPastItsBound},
}

// sealedWake is a wake as the engine hands the store one: its id and size
// bytes standing for its seal.
func sealedWake(id string, size int) sandbox.SealedWake {
	return sandbox.SealedWake{ID: id, Sealed: []byte(strings.Repeat("s", size)), Units: 1}
}

// fileWake files w for job on turnID's record as one its kept room is for
// ([sandbox.RoomKept]), failing the case where the store refuses it, and
// answers the item that holds it.
func fileWake(t *testing.T, s sandbox.PendingStore, turnID, job string, w sandbox.SealedWake) sandbox.RunNote {
	t.Helper()
	item, err := s.FileWake(t.Context(), turnID, sandbox.WakeFiling{Launch: job, Wake: w, Room: sandbox.RoomKept})
	if err != nil {
		t.Fatalf("FileWake %s for job %s: %v", w.ID, job, err)
	}
	return item
}

// wakesIn is each wake item on turnID's record as the ids of its wakes, in the
// record's order: "w-1,w-2".
func wakesIn(t *testing.T, s sandbox.PendingStore, turnID string) []string {
	t.Helper()
	out := []string{}
	for _, n := range mustGet(t, s, turnID).Steer.Notes {
		if !n.IsWake() {
			continue
		}
		var ids []string
		for _, w := range n.Wake.Wakes {
			ids = append(ids, w.ID)
		}
		out = append(out, strings.Join(ids, ","))
	}
	return out
}

// hookServeOf is a hook's serve of ids to job under take, handing over every
// wake each wake item among them holds on turnID's record now.
func hookServeOf(t *testing.T, s sandbox.PendingStore, turnID, job, take string, ids ...string) sandbox.HookServe {
	t.Helper()
	return sandbox.HookServe{IDs: ids, Launch: job, Statuses: sandbox.ItemStatuses,
		Serve: sandbox.HookServed{Take: take, Boundary: "tool_batch", Iteration: 1},
		Wakes: wakesNow(t, s, turnID, ids)}
}

// wakesNow is how many wakes each wake item of ids holds on turnID's record
// now, by id: what a serve that read the record now hands over.
func wakesNow(t *testing.T, s sandbox.PendingStore, turnID string, ids []string) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, n := range mustGet(t, s, turnID).Steer.Notes {
		if n.IsWake() && slices.Contains(ids, n.ID) {
			out[n.ID] = len(n.Wake.Wakes)
		}
	}
	return out
}

// A WAKE IS FILED ONLY FOR ITS JOB WHILE IT WORKS. The engine files one for the
// job the record names launching or running, its ending undecided: never for
// a run with no record, for another job, for a job in its harness's passes
// after the turn, or for a run whose completion was claimed; and one sealed past what an item holds, or naming no valid id, is
// refused before anything is written. The item filed is the job's alone,
// waiting, served to nobody, and carries no seal of its own.
//
// Mutation: file a wake whatever job the record names (wake-for-any-job), and
// this goes red.
func testAWakeIsFiledOnlyForItsJobWhileItWorks(t *testing.T, s sandbox.PendingStore) {
	const turn = "t-wake-window"
	ctx := t.Context()
	if _, err := s.FileWake(ctx, turn, sandbox.WakeFiling{Launch: "job-0", Wake: sealedWake("w-0", 64)}); !errors.Is(err,
		sandbox.ErrWakeClosed) {
		t.Errorf("a wake for a run with no record answered %v, want ErrWakeClosed", err)
	}
	job := mustLaunched(t, s, run(turn))
	for name, filing := range map[string]sandbox.WakeFiling{
		"another job's":           {Launch: "job-9", Wake: sealedWake("w-1", 64)},
		"one sealed past an item": {Launch: job, Wake: sealedWake("w-2", sandbox.MaxWakeItemBytes+1)},
		"one with no id":          {Launch: job, Wake: sealedWake("", 64)},
		"one with a spaced id":    {Launch: job, Wake: sealedWake("w 3", 64)},
		"one with no length":      {Launch: job, Wake: sandbox.SealedWake{ID: "w-3", Sealed: []byte("s")}},
		"one for no room":         {Launch: job, Wake: sealedWake("w-3", 64), Room: "everybody's"},
	} {
		if _, err := s.FileWake(ctx, turn, filing); err == nil {
			t.Errorf("%s wake was filed", name)
		}
	}
	if _, err := s.FileWake(ctx, turn, sandbox.WakeFiling{Launch: "job-9",
		Wake: sealedWake("w-4", 64)}); !errors.Is(err, sandbox.ErrWakeClosed) {
		t.Errorf("a wake for a job the record does not name answered %v, want ErrWakeClosed", err)
	}
	if _, err := s.FileWake(ctx, turn, sandbox.WakeFiling{Launch: job,
		Wake: sealedWake("w-5", sandbox.MaxWakeItemBytes+1)}); !errors.Is(err, sandbox.ErrWakeTooLarge) {
		t.Errorf("a wake sealed past an item answered %v, want ErrWakeTooLarge", err)
	}
	if _, err := s.FileWake(ctx, turn, sandbox.WakeFiling{Launch: job, Wake: sandbox.SealedWake{ID: "w-6",
		Sealed: []byte("s"), Units: sandbox.MaxWakeItemUnits + 1}}); !errors.Is(err, sandbox.ErrWakeTooLarge) {
		t.Errorf("a wake longer than one answer shows answered %v, want ErrWakeTooLarge", err)
	}
	item := fileWake(t, s, turn, job, sealedWake("w-6", 64))
	if item.For != job || !item.IsWake() || !item.Waiting() || item.Served != "" || len(item.Sealed) != 0 ||
		item.IsFor("") || !item.IsFor(job) || item.LateCall != nil {
		t.Errorf("the item is %+v, want a waiting wake item for the job alone, with no seal of its own", item)
	}
	if got := wakesIn(t, s, turn); !slices.Equal(got, []string{"w-6"}) {
		t.Errorf("the record holds wakes %v, want the one filed", got)
	}
	// NOR ONCE ITS HARNESS IS IN ITS OWN PASSES after the turn, which read no item.
	mustFinishing(t, s, turn, job)
	if _, err := s.FileWake(ctx, turn, sandbox.WakeFiling{Launch: job,
		Wake: sealedWake("w-8", 64)}); !errors.Is(err, sandbox.ErrWakeClosed) {
		t.Errorf("a wake for a job in its passes answered %v, want ErrWakeClosed", err)
	}
	if _, won, err := s.ClaimForResume(ctx, turn, sandbox.CompletionTail(job), sandbox.Fence{}); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	if _, err := s.FileWake(ctx, turn, sandbox.WakeFiling{Launch: job,
		Wake: sealedWake("w-7", 64)}); !errors.Is(err, sandbox.ErrWakeClosed) {
		t.Errorf("a wake for a job whose completion was claimed answered %v, want ErrWakeClosed", err)
	}
}

// WAKES BETWEEN TWO STEPS JOIN ONE ITEM, oldest first, so the bound counts
// items, not wakes: a wake joins the job's newest item while nothing has served
// it and it has room, and opens one once a hook served it, as a wake joining a
// served item would reach no harness, or once it is full.
//
// Mutation: open an item for every wake (no-join), or join a served item, and
// this goes red.
func testWakesBetweenTwoStepsJoinOneItem(t *testing.T, s sandbox.PendingStore) {
	const turn = "t-wake-join"
	ctx := t.Context()
	job := mustLaunched(t, s, run(turn))
	first := fileWake(t, s, turn, job, sealedWake("w-1", 64))
	if joined := fileWake(t, s, turn, job, sealedWake("w-2", 64)); joined.ID != first.ID {
		t.Errorf("the second wake opened item %s, want it to join %s", joined.ID, first.ID)
	}
	if served, err := s.ServeHook(ctx, turn, hookServeOf(t, s, turn, job, "take-1", first.ID)); err != nil || len(served) != 1 {
		t.Fatalf("ServeHook = %d, %v", len(served), err)
	}
	fileWake(t, s, turn, job, sealedWake("w-3", 64))
	for i := 4; i < 4+sandbox.MaxItemWakes; i++ {
		fileWake(t, s, turn, job, sealedWake("w-"+strings.Repeat("x", i), 64))
	}
	got := wakesIn(t, s, turn)
	want := []string{"w-1,w-2", "w-3,w-xxxx,w-xxxxx,w-xxxxxx", "w-xxxxxxx"}
	if !slices.Equal(got, want) {
		t.Errorf("the record holds wake items %v, want %v: a served item joined by nothing, a full one by "+
			"nothing more", got, want)
	}
}

// A WAKE IS FILED ONCE HOWEVER OFTEN IT IS ASKED: its id is its identity, so a
// retry, before its item is served or after, answers the item holding it and
// adds nothing.
//
// Mutation: file a retry as a new wake, and its item carries it twice.
func testAWakeIsFiledOnceHoweverOftenItIsAsked(t *testing.T, s sandbox.PendingStore) {
	const turn = "t-wake-once"
	ctx := t.Context()
	job := mustLaunched(t, s, run(turn))
	first := fileWake(t, s, turn, job, sealedWake("w-1", 64))
	if again := fileWake(t, s, turn, job, sealedWake("w-1", 64)); again.ID != first.ID {
		t.Errorf("the retry answered item %s, want %s", again.ID, first.ID)
	}
	if _, err := s.ServeHook(ctx, turn, hookServeOf(t, s, turn, job, "take-1", first.ID)); err != nil {
		t.Fatal(err)
	}
	if again := fileWake(t, s, turn, job, sealedWake("w-1", 64)); again.ID != first.ID {
		t.Errorf("the retry after a serve answered item %s, want %s", again.ID, first.ID)
	}
	if got := wakesIn(t, s, turn); !slices.Equal(got, []string{"w-1"}) {
		t.Errorf("the record holds wakes %v, want the one wake once", got)
	}
}

// A JOB'S AND A TURN'S WAKE ITEMS STOP AT THEIR BOUNDS: a job holds at most
// [sandbox.MaxJobWakes] items and the turn at most [sandbox.MaxTurnWakes], the
// read ones every relaunch keeps counted; a wake past either is refused, left to
// a turn of its own.
//
// Mutation: count the job's items alone (no-turn-bound), and a third job is
// handed a fifth item of a full turn.
func testAJobsAndATurnsWakeItemsStopAtTheirBounds(t *testing.T, s sandbox.PendingStore) {
	const turn = "t-wake-bound"
	ctx := t.Context()
	full := func(job, prefix string) []string {
		var ids []string
		for i := range sandbox.MaxJobWakes {
			ids = append(ids, fileWake(t, s, turn, job, sealedWake(prefix+strings.Repeat("x", i),
				sandbox.MaxWakeItemBytes)).ID)
		}
		return ids
	}
	readBy := func(job string, ids []string) {
		taken, err := s.TakeNotes(ctx, turn, sandbox.NoteTake{IDs: ids, Launch: job, Statuses: sandbox.ItemStatuses,
			Read:     sandbox.NoteRead{Phase: "execute", Boundary: "step", Launch: job, Take: "take-" + job},
			Confirms: true})
		if err != nil || len(taken) != len(ids) {
			t.Fatalf("TakeNotes = %d of %d, %v", len(taken), len(ids), err)
		}
	}
	first := mustLaunched(t, s, run(turn))
	firstIDs := full(first, "a")
	if _, err := s.FileWake(ctx, turn, sandbox.WakeFiling{Launch: first,
		Wake: sealedWake("a-past", 64)}); !errors.Is(err, sandbox.ErrWakesSpent) {
		t.Errorf("a wake past the job's items answered %v, want ErrWakesSpent", err)
	}
	readBy(first, firstIDs)
	second := carryRoundOn(t, s, turn)
	readBy(second, full(second, "b"))
	third := carryRoundOn(t, s, turn)
	if _, err := s.FileWake(ctx, turn, sandbox.WakeFiling{Launch: third,
		Wake: sealedWake("c-past", 64)}); !errors.Is(err, sandbox.ErrWakesSpent) {
		t.Errorf("a wake past the turn's items answered %v, want ErrWakesSpent", err)
	}
	if got := len(wakesIn(t, s, turn)); got != sandbox.MaxTurnWakes {
		t.Errorf("the record holds %d wake items, want the turn's %d", got, sandbox.MaxTurnWakes)
	}
}

// PART OF THE ROOM IS KEPT FOR WHOM THE RUN WORKS FOR AND WHO LEADS IT: everybody
// else's wakes fill at most a job's items less [sandbox.KeptJobWakes] and a
// turn's less [sandbox.KeptTurnWakes], and join no item in what is kept, while
// a kept wake still finds room behind them.
//
// Mutation: hold every wake to one bound, count the kept room by job alone, or
// let anybody join a kept item, and this goes red.
func testPartOfTheRoomIsKeptFromEverybodyElse(t *testing.T, s sandbox.PendingStore) {
	const turn = "t-wake-kept"
	ctx := t.Context()
	files := func(job, id string, size int, kept bool) error {
		room := sandbox.RoomShared
		if kept {
			room = sandbox.RoomKept
		}
		_, err := s.FileWake(ctx, turn, sandbox.WakeFiling{Launch: job, Wake: sealedWake(id, size), Room: room})
		return err
	}
	fills := func(job, prefix string, others int) {
		t.Helper()
		for i := range others {
			if err := files(job, prefix+strings.Repeat("x", i), sandbox.MaxWakeItemBytes, false); err != nil {
				t.Fatalf("another's wake %d of %d for job %s: %v", i+1, others, job, err)
			}
		}
		if err := files(job, prefix+"-past", 64, false); !errors.Is(err, sandbox.ErrWakesSpent) {
			t.Errorf("another's wake into the kept room of job %s answered %v, want ErrWakesSpent", job, err)
		}
	}
	first := mustLaunched(t, s, run(turn))
	fills(first, "a", sandbox.MaxJobWakes-sandbox.KeptJobWakes)
	if err := files(first, "k-1", 64, true); err != nil {
		t.Fatalf("the requester's wake behind a busy thread's: %v", err)
	}
	if err := files(first, "a-join", 64, false); !errors.Is(err, sandbox.ErrWakesSpent) {
		t.Errorf("another's wake joining the kept item answered %v, want ErrWakesSpent", err)
	}
	var held []string
	for _, n := range mustGet(t, s, turn).Steer.Notes {
		held = append(held, n.ID)
	}
	if taken, err := s.TakeNotes(ctx, turn, sandbox.NoteTake{IDs: held, Launch: first, Statuses: sandbox.ItemStatuses,
		Read:     sandbox.NoteRead{Phase: "execute", Boundary: "step", Launch: first, Take: "take-1"},
		Confirms: true}); err != nil || len(taken) != len(held) {
		t.Fatalf("TakeNotes = %d of %d, %v", len(taken), len(held), err)
	}
	second := carryRoundOn(t, s, turn)
	fills(second, "b", sandbox.MaxTurnWakes-sandbox.KeptTurnWakes-sandbox.MaxJobWakes)
	for i := range sandbox.KeptTurnWakes {
		if err := files(second, "k-2"+strings.Repeat("x", i), sandbox.MaxWakeItemBytes, true); err != nil {
			t.Fatalf("the requester's wake %d in the turn's kept room: %v", i+1, err)
		}
	}
	if err := files(second, "k-past", 64, true); !errors.Is(err, sandbox.ErrWakesSpent) {
		t.Errorf("a wake past the turn's whole room answered %v, want ErrWakesSpent", err)
	}
}

// A MEET'S MESSAGES HAVE ROOM OF THEIR OWN: a job holding every other wake it may
// still takes a meet's whole budget at its widest, and one holding every meet's
// message it may still takes the requester's word and everybody else's. Neither
// kind joins an item of the other's, whichever was filed last.
//
// Mutation: count the two kinds together, join the newest item whatever its kind,
// or leave a meet's item unmarked, and this goes red.
func testAMeetsMessagesHaveRoomOfTheirOwn(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	widest := sandbox.MaxMeetWakeBytes / sandbox.MaxWakeItemBytes
	for name, first := range map[string]sandbox.WakeRoom{
		"a meet's behind everybody's": sandbox.RoomKept,
		"everybody's behind a meet's": sandbox.RoomMeet,
	} {
		turn := "t-wake-meet-" + string(first)
		job := mustLaunched(t, s, run(turn))
		files := func(room sandbox.WakeRoom) int {
			for i := 0; ; i++ {
				_, err := s.FileWake(ctx, turn, sandbox.WakeFiling{Launch: job, Room: room,
					Wake: sealedWake(string(room)+"-"+strconv.Itoa(i), sandbox.MaxWakeItemBytes)})
				if errors.Is(err, sandbox.ErrWakesSpent) {
					return i
				}
				if err != nil || i > sandbox.MaxMeetWakes {
					t.Fatalf("%s: wake %d of room %q: %v", name, i+1, room, err)
				}
			}
		}
		want := map[sandbox.WakeRoom]int{sandbox.RoomMeet: widest, sandbox.RoomKept: sandbox.MaxJobWakes}
		second := sandbox.RoomMeet
		if first == sandbox.RoomMeet {
			second = sandbox.RoomKept
		}
		for _, room := range []sandbox.WakeRoom{first, second} {
			if got := files(room); got != want[room] {
				t.Errorf("%s: the record takes %d wakes of room %q at their widest, want %d", name, got, room, want[room])
			}
		}
	}
	const turn = "t-wake-kinds"
	job := mustLaunched(t, s, run(turn))
	for _, w := range []struct {
		id   string
		room sandbox.WakeRoom
	}{{"o-1", sandbox.RoomShared}, {"m-1", sandbox.RoomMeet}, {"o-2", sandbox.RoomShared}, {"m-2", sandbox.RoomMeet}} {
		item, err := s.FileWake(ctx, turn, sandbox.WakeFiling{Launch: job, Room: w.room, Wake: sealedWake(w.id, 64)})
		if err != nil || item.Wake.Meet != (w.room == sandbox.RoomMeet) {
			t.Fatalf("FileWake %s = %+v, %v, want it on an item marked by its kind", w.id, item.Wake, err)
		}
	}
	if got := wakesIn(t, s, turn); !slices.Equal(got, []string{"o-1,o-2", "m-1,m-2"}) {
		t.Errorf("the record holds %v, want each kind joined to its own item", got)
	}
}

// THE MEETS' ROOM STOPS AT ITS BOUNDS: the turn holds at most
// [sandbox.MaxMeetWakes] items of meets' messages, the read ones every relaunch
// keeps counted, whichever of its jobs they were filed for, and at most
// [sandbox.MaxMeetWakeBytes] of their seals; one past either is refused.
//
// Mutation: count the job's items alone, or the unread ones, or hold no sum of the
// seals, and this goes red.
func testTheMeetsRoomStopsAtItsBounds(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	// AS LONG AS ONE ANSWER SHOWS, so that none joins the one before it.
	alone := func(id string, size int) sandbox.SealedWake {
		w := sealedWake(id, size)
		w.Units = sandbox.MaxWakeItemUnits
		return w
	}
	files := func(turn, job string, w sandbox.SealedWake) error {
		_, err := s.FileWake(ctx, turn, sandbox.WakeFiling{Launch: job, Room: sandbox.RoomMeet, Wake: w})
		return err
	}
	for name, size := range map[string]int{"items": 64, "bytes": 2 * sandbox.MaxMeetWakeBytes / sandbox.MaxMeetWakes} {
		turn, held := "t-wake-meets-"+name, min(sandbox.MaxMeetWakes, sandbox.MaxMeetWakeBytes/size)
		job := mustLaunched(t, s, run(turn))
		for i := range held {
			if i == held/2 {
				var read []string
				for _, n := range mustGet(t, s, turn).Steer.Notes {
					read = append(read, n.ID)
				}
				if taken, err := s.TakeNotes(ctx, turn, sandbox.NoteTake{IDs: read, Launch: job,
					Statuses: sandbox.ItemStatuses, Confirms: true, Read: sandbox.NoteRead{Phase: "execute",
						Boundary: "step", Launch: job, Take: "take-1"}}); err != nil || len(taken) != len(read) {
					t.Fatalf("%s: TakeNotes = %d of %d, %v", name, len(taken), len(read), err)
				}
				job = carryRoundOn(t, s, turn)
			}
			if err := files(turn, job, alone("m-"+strconv.Itoa(i), size)); err != nil {
				t.Fatalf("%s: a meet's message %d of the %d a turn may hold: %v", name, i+1, held, err)
			}
		}
		if err := files(turn, job, alone("m-past", size)); !errors.Is(err, sandbox.ErrWakesSpent) {
			t.Errorf("%s: a meet's message past the turn's %d = %v, want ErrWakesSpent", name, held, err)
		}
		if got := len(wakesIn(t, s, turn)); got != held {
			t.Errorf("%s: the record holds %d meets' messages, want %d", name, got, held)
		}
	}
}

// A WAKE JOINS AN ITEM ONLY WHILE EVERY WAKE OF IT CAN BE SHOWN TOGETHER, since a read
// of the item claims them all: one that would pass what one answer shows opens
// the next item, or is refused where there is none, and is never on an item
// that could not show it.
//
// Mutation: hold an item to its bytes and its count alone, or forget what
// parts two messages, and this goes red.
func testAWakeJoinsAnItemOnlyWhileAllOfItCanBeShown(t *testing.T, s sandbox.PendingStore) {
	const turn, half = "t-wake-shown", sandbox.MaxWakeItemUnits / 2
	job := mustLaunched(t, s, run(turn))
	long := func(id string, units int) sandbox.SealedWake {
		w := sealedWake(id, 64)
		w.Units = units
		return w
	}
	fileWake(t, s, turn, job, long("w-1", half))
	fileWake(t, s, turn, job, long("w-2", sandbox.MaxWakeItemUnits-half))
	fileWake(t, s, turn, job, long("w-3", half-2))
	fileWake(t, s, turn, job, long("w-4", 1))
	if got := wakesIn(t, s, turn); !slices.Equal(got, []string{"w-1", "w-2,w-3", "w-4"}) {
		t.Errorf("the items hold %v, want none past what one answer shows", got)
	}
}

// A WAKE ITEM IS SERVED TO A HOOK ONCE: a serve its harness gave up is lost, and
// the item is never served to the job again, its deliveries left to turns of
// their own, where a note beside it is served again; a serve the inbox
// answered nothing is removed and spends nothing, so the item is served again.
//
// Mutation: hold a wake item to a note's three serves, and it is served again
// after its serve was lost.
func testAWakeItemIsServedToAHookOnce(t *testing.T, s sandbox.PendingStore) {
	const turn = "t-wake-serve"
	ctx := t.Context()
	job := mustLaunched(t, s, run(turn))
	item := fileWake(t, s, turn, job, sealedWake("w-1", 64))
	if filed, _, err := s.FileNote(ctx, turn, sandbox.NoteFiling{MaxWaiting: 5, MaxNotes: 10,
		Note: sandbox.RunNote{ID: "n-1", Sealed: []byte("seal")}}); err != nil || filed != sandbox.NoteAccepted {
		t.Fatalf("FileNote = %s, %v", filed, err)
	}
	if served, err := s.ServeHook(ctx, turn, hookServeOf(t, s, turn, job, "take-1", item.ID, "n-1")); err != nil ||
		len(served) != 2 {
		t.Fatalf("the first serve = %d, %v", len(served), err)
	}
	answeredNothing := hookServeOf(t, s, turn, job, "take-2", item.ID, "n-1")
	answeredNothing.Unanswered = []string{"take-1"}
	call := sandbox.NoteCall{Session: "mcp-1", ID: "7"}
	answeredNothing.Serve.Call = &call
	if served, err := s.ServeHook(ctx, turn, answeredNothing); err != nil || len(served) != 2 {
		t.Fatalf("a serve after one answered nothing = %d, %v, want both served again", len(served), err)
	}
	cancelled := hookServeOf(t, s, turn, job, "take-3", item.ID, "n-1")
	cancelled.Cancelled = []sandbox.NoteCall{call}
	served, err := s.ServeHook(ctx, turn, cancelled)
	if err != nil || len(served) != 1 || served[0].ID != "n-1" {
		t.Errorf("a serve after one its harness gave up served %+v, %v, want the note alone", served, err)
	}
	for _, n := range mustGet(t, s, turn).Steer.Notes {
		if n.ID == item.ID && (len(n.Serves) != 1 || n.Serves[0].Lost != sandbox.ServeCancelled || n.Served != "") {
			t.Errorf("the item holds serves %+v, served %q, want its one serve lost to the cancel", n.Serves, n.Served)
		}
	}
}

// A WAKE ITEM IS READ ONLY ONCE ITS SESSION SHOWS IT: a hook's serve leaves it
// waiting, and the settle of the job's session that shows the hook took it
// records it read off that serve, at the serve's step.
//
// Mutation: record a wake item read by its hook's serve, and it is read before
// any session showed it.
func testAWakeItemIsReadOnlyOnceItsSessionShowsIt(t *testing.T, s sandbox.PendingStore) {
	const turn = "t-wake-read"
	ctx := t.Context()
	job := mustLaunched(t, s, run(turn))
	item := fileWake(t, s, turn, job, sealedWake("w-1", 64))
	if served, err := s.ServeHook(ctx, turn, hookServeOf(t, s, turn, job, "take-1", item.ID)); err != nil || len(served) != 1 ||
		!served[0].Waiting() {
		t.Fatalf("ServeHook = %+v, %v, want the item served and waiting", served, err)
	}
	settled, err := s.SettleHook(ctx, turn, sandbox.HookSettle{Launch: job, Held: []string{"take-1"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(settled) != 1 || settled[0].Read == nil || settled[0].Read.Take != "take-1" ||
		settled[0].Read.Boundary != "tool_batch" || settled[0].WakeEnd() != "delivered" {
		t.Errorf("the settle answered %+v, want the item read off its serve", settled)
	}
}

// A RELAUNCH KEEPS THE WAKES ITS JOB READ AND HANDS BACK THE REST. A wake read is
// the turn's, its delivery worked, so the next job's record keeps it, its own
// job's alone; every wake the job never read, served or not, is handed to the
// relaunch to report, and stays on the record until the next job's start is
// recorded.
//
// Mutations, each red: hand back none (no-prior-wakes), and a job's unread wakes go
// unreported; take them off as the job is opened, and a launch cut off there loses
// them; leave them on a started job's record.
func testARelaunchKeepsTheWakesItsJobReadAndHandsBackTheRest(t *testing.T, s sandbox.PendingStore) {
	const turn = "t-wake-relaunch"
	ctx := t.Context()
	job := mustLaunched(t, s, run(turn))
	read := fileWake(t, s, turn, job, sealedWake("w-read", sandbox.MaxWakeItemBytes))
	served := fileWake(t, s, turn, job, sealedWake("w-served", sandbox.MaxWakeItemBytes))
	unread := fileWake(t, s, turn, job, sealedWake("w-unread", sandbox.MaxWakeItemBytes))
	if _, err := s.TakeNotes(ctx, turn, sandbox.NoteTake{IDs: []string{read.ID}, Launch: job,
		Statuses: sandbox.ItemStatuses, Read: sandbox.NoteRead{Phase: "execute", Boundary: "step", Launch: job,
			Take: "take-1"}, Confirms: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ServeHook(ctx, turn, hookServeOf(t, s, turn, job, "take-2", served.ID)); err != nil {
		t.Fatal(err)
	}
	next := run(turn)
	next.Continues = true
	opened, err := s.BeginLaunch(ctx, next, sandbox.Fence{})
	if err != nil {
		t.Fatalf("relaunch: %v", err)
	}
	var handed []string
	for _, n := range opened.Prior.Wakes {
		handed = append(handed, n.ID)
	}
	if want := []string{served.ID, unread.ID}; !slices.Equal(handed, want) {
		t.Errorf("the relaunch was handed wakes %v to report, want the job's unread ones %v", handed, want)
	}
	for _, n := range mustGet(t, s, turn).Steer.Notes {
		if n.IsWake() && n.IsFor(opened.LaunchID) {
			t.Errorf("the wake %s of the job before is handed to the next job", n.ID)
		}
	}
	for _, started := range []struct {
		command string
		want    []string
	}{{"", []string{"w-read", "w-served", "w-unread"}}, {"1234", []string{"w-read"}}} {
		if err := s.AttachSandbox(ctx, turn, sandbox.BoxRef{SandboxID: "box-2", CommandID: started.command},
			sandbox.Fence{}); err != nil {
			t.Fatalf("AttachSandbox: %v", err)
		}
		if got := wakesIn(t, s, turn); !slices.Equal(got, started.want) {
			t.Errorf("the next job's command %q recorded, its record holds wakes %v, want %v", started.command, got,
				started.want)
		}
	}
}

// A PERSON CANNOT FILE A WAKE: a filing of a person's note carrying wakes is
// refused before anything is written ([sandbox.ErrNoteKind]), so no filer can
// hand a job somebody's words on the store's account.
//
// Mutation: accept a filing naming wakes, and it lands as a wake item.
func testAPersonCannotFileAWake(t *testing.T, s sandbox.PendingStore) {
	const turn = "t-wake-person"
	mustLaunched(t, s, run(turn))
	_, _, err := s.FileNote(t.Context(), turn, sandbox.NoteFiling{MaxWaiting: 5, MaxNotes: 10,
		Note: sandbox.RunNote{ID: "n-1", Sealed: []byte("seal"),
			Wake: &sandbox.WakeItem{Wakes: []sandbox.SealedWake{sealedWake("w-1", 64)}}}})
	if !errors.Is(err, sandbox.ErrNoteKind) {
		t.Errorf("a filing carrying wakes answered %v, want ErrNoteKind", err)
	}
	if got := wakesIn(t, s, turn); len(got) != 0 {
		t.Errorf("the record holds wakes %v, want none", got)
	}
}

// A WAKE ITEM IS SERVED ONLY WHOLE, AS ITS SERVER READ IT. A serve hands over
// the wakes its reader rendered from the record it read; a wake that joined the
// item since would be served, read and claimed unseen, so neither a hook's
// serve nor a poll's serves an item holding more wakes than it hands over, and
// the item waits for a serve that read it whole.
//
// Mutation: serve a wake item whatever wakes a serve hands over
// (serve-unpinned), and the joined wake is served unseen.
func testAWakeItemIsServedOnlyWholeAsItsServerReadIt(t *testing.T, s sandbox.PendingStore) {
	const turn = "t-wake-whole"
	ctx := t.Context()
	job := mustLaunched(t, s, run(turn))
	item := fileWake(t, s, turn, job, sealedWake("w-1", 64))
	read := hookServeOf(t, s, turn, job, "take-1", item.ID)
	fileWake(t, s, turn, job, sealedWake("w-2", 64))
	if served, err := s.ServeHook(ctx, turn, read); err != nil || len(served) != 0 {
		t.Errorf("a hook's serve that read the item before a wake joined it served %d, %v, want nothing",
			len(served), err)
	}
	if served, err := s.ServeNotes(ctx, turn, sandbox.NoteServe{IDs: []string{item.ID}, Launch: job,
		Statuses: sandbox.ItemStatuses, Wakes: map[string]int{item.ID: 1}}); err != nil || len(served) != 0 {
		t.Errorf("a poll's serve that read the item before a wake joined it served %d, %v, want nothing",
			len(served), err)
	}
	served, err := s.ServeHook(ctx, turn, hookServeOf(t, s, turn, job, "take-2", item.ID))
	if err != nil || len(served) != 1 || len(served[0].Wake.Wakes) != 2 {
		t.Errorf("a serve that read the item whole served %+v, %v, want the item with both wakes", served, err)
	}
}

// A JOB'S WAKES CROWD OUT NO LATE CALL: the two kinds of item are held to bounds
// of their own, so a job holding every wake item it may is still handed as
// many late calls of its round as a job holding none.
//
// Mutation: count every item for the job toward the late calls' bound
// (items-share-a-bound), and the job is handed four calls fewer.
func testAJobsWakesCrowdOutNoLateCall(t *testing.T, s sandbox.PendingStore) {
	const turn = "t-wake-late"
	first := mustLaunched(t, s, run(turn))
	round := mustGet(t, s, turn).Round
	next := carryRoundOn(t, s, turn)
	for i := range sandbox.MaxJobWakes {
		fileWake(t, s, turn, next, sealedWake("w-"+strings.Repeat("x", i+1), sandbox.MaxWakeItemBytes))
	}
	for seq := 1; seq <= sandbox.MaxJobItems; seq++ {
		if !recordLate(t, s, turn, sandbox.BridgeAppend{Launch: first, Round: round,
			Call: madeAt("delegate_"+strconv.Itoa(seq), seq, seq)}) {
			t.Fatalf("late call %d was not recorded", seq)
		}
	}
	if got := lateItems(t, s, turn); len(got) != sandbox.MaxJobItems {
		t.Errorf("the job holding %d wake items is handed late calls %v, want all %d", sandbox.MaxJobWakes,
			itemCalls(got), sandbox.MaxJobItems)
	}
}

// A JOB HANDS BACK ONLY A WAKE IT WAS SERVED, all or nothing: never one nothing
// served it, a wake of another job's (a job before a park among them, whose
// delivery the park let go of), nor for a job the
// record no longer names, nor once the run's ending is decided. A hand-back
// marks the wake with its job, and one made again changes nothing. The run as
// a read holds it refuses each the same way (PendingRun.HandBackRefused).
//
// Mutation: hand back a wake whichever job it was filed for, and the next job
// hands back the one its predecessor was served; answer a decided ending's
// refusal as it is, and the last case goes red.
func testAJobHandsBackOnlyAWakeItWasServed(t *testing.T, s sandbox.PendingStore) {
	const turn = "t-wake-hand-back"
	ctx := t.Context()
	job := mustLaunched(t, s, run(turn))
	served := fileWake(t, s, turn, job, sealedWake("w-served", 64))
	if _, err := s.ServeHook(ctx, turn, hookServeOf(t, s, turn, job, "take-1", served.ID)); err != nil {
		t.Fatal(err)
	}
	fileWake(t, s, turn, job, sealedWake("w-unserved", 64))
	var refused *sandbox.WakeRefused
	_, err := s.HandBackWakes(ctx, turn, job, []string{"w-served", "w-unserved", "w-none"})
	if !errors.As(err, &refused) || len(refused.Wakes) != 2 || refused.Wakes["w-unserved"] != sandbox.HandBackNotHanded ||
		refused.Wakes["w-none"] != sandbox.HandBackNotHanded {
		t.Fatalf("a hand-back of a served wake beside two it was never handed = %v, want those two refused", err)
	}
	if handedBack(t, s, turn, "w-served") != nil {
		t.Fatal("a refused hand-back marked the wake it could have handed back")
	}
	read := mustGet(t, s, turn).HandBackRefused(job, []string{"w-served", "w-unserved", "w-none"})
	if !errors.As(read, &refused) || len(refused.Wakes) != 2 {
		t.Errorf("the read refuses the same hand-back with %v, want the store's two", read)
	}
	if _, err = s.HandBackWakes(ctx, turn, "job-other", []string{"w-served"}); !errors.Is(err, sandbox.ErrWakeClosed) {
		t.Errorf("a hand-back for a job the record does not name = %v, want ErrWakeClosed", err)
	}
	items, err := s.HandBackWakes(ctx, turn, job, []string{"w-served"})
	if err != nil || len(items) != 1 || items[0].ID != served.ID {
		t.Fatalf("a hand-back of the served wake = %+v, %v, want its item", items, err)
	}
	first := handedBack(t, s, turn, "w-served")
	if first == nil || first.Launch != job {
		t.Fatalf("the served wake is marked %+v, want handed back by job %s", first, job)
	}
	if _, err = s.HandBackWakes(ctx, turn, job, []string{"w-served"}); err != nil {
		t.Fatalf("a hand-back made again = %v", err)
	}
	if again := handedBack(t, s, turn, "w-served"); again == nil || !again.At.Equal(first.At) {
		t.Errorf("a hand-back made again moved the mark to %+v", again)
	}
	settled, err := s.SettleHook(ctx, turn, sandbox.HookSettle{Launch: job, Held: []string{"take-1"}})
	if err != nil || len(settled) == 0 {
		t.Fatalf("SettleHook = %v, %v", settled, err)
	}
	next := run(turn)
	next.Continues = true
	opened, err := s.BeginLaunch(ctx, next, sandbox.Fence{})
	if err != nil {
		t.Fatalf("relaunch: %v", err)
	}
	if _, err := s.HandBackWakes(ctx, turn, opened.LaunchID, []string{"w-served"}); !errors.As(err, &refused) ||
		refused.Wakes["w-served"] != sandbox.HandBackNotHanded {
		t.Errorf("the next job's hand-back of a wake its predecessor read = %v, want it refused", err)
	}
	decide(t, s, turn, everyJob(sandbox.Fence{}, sandbox.Active))
	if _, err := s.HandBackWakes(ctx, turn, opened.LaunchID, []string{"w-served"}); !errors.Is(err,
		sandbox.ErrWakeClosed) {
		t.Errorf("a hand-back once the ending is decided = %v, want ErrWakeClosed", err)
	}
	if err := mustGet(t, s, turn).HandBackRefused(opened.LaunchID, []string{"w-served"}); !errors.Is(err,
		sandbox.ErrWakeClosed) {
		t.Errorf("the read refuses a hand-back once the ending is decided with %v, want ErrWakeClosed", err)
	}
}

// A MEET'S MESSAGE IS NEVER HANDED BACK, though its job was served it: its meet
// settled the delivery as the run took it, so no turn of its own would run it. It
// refuses the whole hand-back, in the read as in the write.
//
// Mutation: hold a meet's item to the rule of the others, and this goes red.
func testAMeetsMessageIsNeverHandedBack(t *testing.T, s sandbox.PendingStore) {
	const turn = "t-wake-hand-back-meet"
	ctx := t.Context()
	job := mustLaunched(t, s, run(turn))
	other := fileWake(t, s, turn, job, sealedWake("w-other", 64))
	said, err := s.FileWake(ctx, turn, sandbox.WakeFiling{Launch: job, Wake: sealedWake("w-meet", 64),
		Room: sandbox.RoomMeet})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ServeHook(ctx, turn, hookServeOf(t, s, turn, job, "take-1", other.ID, said.ID)); err != nil {
		t.Fatal(err)
	}
	ids := []string{"w-other", "w-meet"}
	_, written := s.HandBackWakes(ctx, turn, job, ids)
	for name, err := range map[string]error{"the write": written, "the read": mustGet(t, s, turn).HandBackRefused(job, ids)} {
		var refused *sandbox.WakeRefused
		if !errors.As(err, &refused) || len(refused.Wakes) != 1 || refused.Wakes["w-meet"] != sandbox.HandBackInAMeet {
			t.Errorf("%s of a hand-back naming a meet's message = %v, want that one refused as %s", name, err,
				sandbox.HandBackInAMeet)
		}
	}
	if handedBack(t, s, turn, "w-other") != nil {
		t.Error("a hand-back refused for a meet's message marked the wake beside it")
	}
}

// handedBack is the mark on wake id of turnID's record, nil for none.
func handedBack(t *testing.T, s sandbox.PendingStore, turnID, id string) *sandbox.WakeHandBack {
	t.Helper()
	for _, n := range mustGet(t, s, turnID).Steer.Notes {
		if !n.IsWake() {
			continue
		}
		for _, w := range n.Wake.Wakes {
			if w.ID == id {
				return w.HandedBack
			}
		}
	}
	t.Fatalf("no wake %s on run %s's record", id, turnID)
	return nil
}

// A MEET'S MESSAGE MOVES THE RUN'S MEETS IN ITS OWN WRITE: filed with a join,
// the run is in the meet once the note is on its record, and a retry of it
// changes nothing; filed as the meet's closing word, the run is out of it;
// a join past [sandbox.MaxRunMeets] files nothing and leaves the list whole.
//
// Mutation: apply the move only to a new item, apply it after a refusal, or
// file the wake when the join is refused, and this goes red.
func testAMeetsMessageMovesTheRunsMeetsInItsOwnWrite(t *testing.T, s sandbox.PendingStore) {
	const turn = "t-wake-meet"
	ctx := t.Context()
	job := mustLaunched(t, s, run(turn))
	meet := uuid.New()
	join := sandbox.WakeFiling{Launch: job, Wake: sealedWake("m-1", 64), Meet: sandbox.MeetMove{ID: meet, Join: true}}
	for range 2 {
		if _, err := s.FileWake(ctx, turn, join); err != nil {
			t.Fatalf("a meet's message filed with a join: %v", err)
		}
	}
	if got := mustGet(t, s, turn).Meets; !slices.Equal(got, []uuid.UUID{meet}) {
		t.Errorf("after a joining message, filed twice, the run is in %v, want the meet once", got)
	}
	if _, err := s.FileWake(ctx, turn, sandbox.WakeFiling{Launch: job, Wake: sealedWake("m-2", 64),
		Meet: sandbox.MeetMove{ID: meet, Leave: true}}); err != nil {
		t.Fatalf("the meet's closing word: %v", err)
	}
	if got := mustGet(t, s, turn).Meets; len(got) != 0 {
		t.Errorf("after the meet's closing word the run is in %v, want none", got)
	}
	if _, err := s.FileWake(ctx, turn, sandbox.WakeFiling{Launch: job, Wake: sealedWake("m-3", 64),
		Meet: sandbox.MeetMove{ID: meet, Join: true, Leave: true}}); err == nil {
		t.Error("a message that both joins and leaves its meet was filed")
	}
	busy := run("t-wake-meets-full")
	for range sandbox.MaxRunMeets {
		busy.Meets = append(busy.Meets, uuid.New())
	}
	busyJob := mustLaunched(t, s, busy)
	if _, err := s.FileWake(ctx, busy.TurnID, sandbox.WakeFiling{Launch: busyJob, Wake: sealedWake("m-4", 64),
		Meet: sandbox.MeetMove{ID: meet, Join: true}}); !errors.Is(err, sandbox.ErrRunMeetsFull) {
		t.Errorf("a join past the run's meets answered %v, want ErrRunMeetsFull", err)
	}
	if got := mustGet(t, s, busy.TurnID); !slices.Equal(got.Meets, busy.Meets) || len(wakesIn(t, s, busy.TurnID)) != 0 {
		t.Errorf("a refused join left meets %v and wakes %v, want the list whole and nothing filed", got.Meets,
			wakesIn(t, s, busy.TurnID))
	}
}

// A RUN JOINS A MEET ONCE, AND NO PAST ITS BOUND. A join the meet's record
// already names writes the run's row once, a second join is no change, a run
// with no row writes nothing, and a join past [sandbox.MaxRunMeets] is refused
// with the list whole.
//
// Mutation: append the meet whatever the list holds (join-twice), and this
// goes red.
func testARunJoinsAMeetOnceAndNoPastItsBound(t *testing.T, s sandbox.PendingStore) {
	const turn = "t-join-meet"
	ctx := t.Context()
	mustLaunched(t, s, run(turn))
	meet := uuid.New()
	for i, want := range []bool{true, false} {
		wrote, err := s.JoinMeet(ctx, turn, meet)
		if err != nil || wrote != want {
			t.Errorf("join %d wrote %v (%v), want %v", i+1, wrote, err, want)
		}
	}
	if got := mustGet(t, s, turn).Meets; !slices.Equal(got, []uuid.UUID{meet}) {
		t.Errorf("after two joins the run is in %v, want the meet once", got)
	}
	if wrote, err := s.JoinMeet(ctx, "t-join-no-row", meet); wrote || err != nil {
		t.Errorf("a join for a run with no row wrote %v (%v), want nothing", wrote, err)
	}
	busy := run("t-join-meets-full")
	for range sandbox.MaxRunMeets {
		busy.Meets = append(busy.Meets, uuid.New())
	}
	mustLaunched(t, s, busy)
	if _, err := s.JoinMeet(ctx, busy.TurnID, meet); !errors.Is(err, sandbox.ErrRunMeetsFull) {
		t.Errorf("a join past the run's meets answered %v, want ErrRunMeetsFull", err)
	}
	if got := mustGet(t, s, busy.TurnID).Meets; !slices.Equal(got, busy.Meets) {
		t.Errorf("a refused join left the run in %v, want the list whole", got)
	}
}
