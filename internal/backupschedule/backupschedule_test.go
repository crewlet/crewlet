package backupschedule

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/objstore"
)

// noon is when every case starts unless it says otherwise: a Wednesday at
// midday, so a day's edge is twelve hours off either way.
var noon = time.Date(2026, 3, 11, 12, 0, 0, 0, time.UTC)

// node is a node with a schedule over a directory of its own: a service that
// writes a manifest where it is told to, a disk whose room is stated, and a
// clock that moves only when the case moves it.
type node struct {
	t    *testing.T
	opts Options
	s    *Schedule
	logs bytes.Buffer

	// past is how long after noon it is.
	past time.Duration

	// room is the disk as the service weighs it.
	room backup.Room

	// takes answers each take in turn, nil for one that succeeds, and every
	// take past the last succeeds; taken is where each was asked to go, and asked
	// those of them that leave the node what a person's does. One runs at a time,
	// as the service has it.
	takes        []func(dir string) error
	taken, asked []string
	running      bool

	// ended is what the schedule told of its own.
	ended []Ran

	// tests answers each test restore in turn, and every one past the last passes;
	// tried is the backup each was of, and tested what the schedule told of them.
	tests  []func(dir string) error
	tried  []string
	tested []Test

	// withdrawn is what the fleet was told not to count, and deaf a fleet that does
	// not hear it.
	withdrawn []string
	deaf      bool

	// skip is what Ready answers.
	skip Skip

	// company is the files a company keeps as each backup is taken, nil in a case that
	// needs no backup anybody could read.
	company map[objstore.Key]string
}

func newNode(t *testing.T) *node {
	t.Helper()
	n := &node{t: t, room: backup.Room{Free: 100}}
	n.opts = Options{
		Taker: n, Dir: filepath.Join(t.TempDir(), "node-0"), NodeID: "node-0",
		Interval: 6 * time.Hour, Keep: Keep{Last: 2, Daily: 3},
		Ready:  func(context.Context) (Skip, string) { return n.skip, "" },
		Ended:  func(_ context.Context, ran Ran) { n.ended = append(n.ended, ran) },
		Tested: func(_ context.Context, test Test) { n.tested = append(n.tested, test) },
		Now:    n.now,
		Log:    slog.New(slog.NewTextHandler(&n.logs, nil)),
	}
	n.start()
	return n
}

func (n *node) now() time.Time { return noon.Add(n.past) }

// start is the node starting now, over whatever its directory holds.
func (n *node) start() {
	n.t.Helper()
	s, err := New(n.opts)
	if err != nil {
		n.t.Fatalf("New: %v", err)
	}
	n.s = s
}

func (n *node) TakeScheduled(_ context.Context, dir string) (backup.Manifest, error) {
	return n.take(dir)
}

func (n *node) Take(_ context.Context, dir string) (backup.Manifest, error) {
	n.asked = append(n.asked, dir)
	return n.take(dir)
}

func (n *node) take(dir string) (backup.Manifest, error) {
	n.taken = append(n.taken, dir)
	if n.running {
		return backup.Manifest{}, backup.ErrBackupRunning
	}
	n.running = true
	defer func() { n.running = false }()
	if len(n.takes) > 0 {
		next := n.takes[0]
		n.takes = n.takes[1:]
		if next != nil {
			if err := next(dir); err != nil {
				return backup.Manifest{}, err
			}
		}
	}
	n.finish(dir)
	return backup.Manifest{NodeID: "node-0"}, nil
}

func (n *node) Room(string) (backup.Room, error) { return n.room, nil }

// finish leaves a finished backup in dir.
func (n *node) finish(dir string) {
	n.t.Helper()
	n.write(filepath.Join(dir, "store.db"), 10)
	if n.company != nil {
		n.finishWith(dir, n.company)
		return
	}
	n.write(filepath.Join(dir, backup.ManifestName), 1)
}

func (n *node) write(path string, bytes int) { n.put(path, make([]byte, bytes)) }

func (n *node) put(path string, body []byte) {
	n.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		n.t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		n.t.Fatal(err)
	}
}

// hold leaves a finished backup taken that long ago, and answers its name.
func (n *node) hold(ago time.Duration) string {
	n.t.Helper()
	name := n.now().Add(-ago).Format(Layout)
	n.finish(filepath.Join(n.opts.Dir, name))
	return name
}

// held is the name of everything in the node's directory but what the schedule and
// its copier remember.
func (n *node) held() []string {
	n.t.Helper()
	entries, err := os.ReadDir(n.opts.Dir)
	if err != nil {
		n.t.Fatal(err)
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.Name() != memoryFile && entry.Name() != copiesFile {
			out = append(out, entry.Name())
		}
	}
	return out
}

// passes runs the schedule for that long, moving the clock by what each Run asks.
func (n *node) passes(until time.Duration) {
	n.t.Helper()
	for end := n.past + until; ; {
		wait := n.s.Run(n.t.Context())
		if wait <= 0 || wait > Every {
			n.t.Fatalf("a Run asks for a wait of %s, want one of at most %s", wait, Every)
		}
		if n.past+wait > end {
			n.past = end
			return
		}
		n.past += wait
	}
}

// refuse is a take that ends in err having written part of a backup.
func (n *node) refuse(err error) func(string) error {
	return func(dir string) error {
		n.write(filepath.Join(dir, "store.db"), 10)
		return err
	}
}

// A NEW NODE BACKS ITSELF UP WITHIN THE HALF HOUR, and never as it boots: its
// first copy waits for the boot to settle, and as long again by node id, so a
// fleet started together does not copy together.
//
// Mutations: drop FirstAfter from New, or the spread, and each begins early; have
// the spread answer one time for every id, and all five fall on one minute.
func TestTheFirstBackupWaitsForTheBootAndIsSpreadOverTheFleet(t *testing.T) {
	t.Parallel()
	seen := map[time.Duration]bool{}
	for _, id := range []string{"node-0", "node-1", "node-2", "crewlet-data-0", "crewlet-data-1"} {
		at := spread(id)
		if at < 0 || at >= Spread {
			t.Errorf("%s waits %s more, outside [0, %s)", id, at, Spread)
		}
		seen[at] = true
		n := newNode(t)
		n.opts.NodeID = id
		n.start()
		n.passes(FirstAfter + at - time.Second)
		if len(n.taken) != 0 {
			t.Errorf("%s backed itself up within %s of its start", id, FirstAfter+at)
		}
		n.passes(2 * Every)
		if len(n.taken) != 1 {
			t.Errorf("%s took %d backups in its first %s, want one", id, len(n.taken), FirstAfter+at+2*Every)
		}
	}
	if len(seen) != 5 {
		t.Errorf("five nodes back up at %d times, want five", len(seen))
	}
}

// WHAT IS DUE IS READ OFF THE DISK, so a node restarted every hour still backs
// up every six, and one that was off all day does so once its boot settles.
//
// Mutation: count the interval from the start rather than from the newest
// backup, and the restarted node takes none.
func TestTheNewestBackupOnTheDiskSaysWhenTheNextIsDue(t *testing.T) {
	t.Parallel()
	restarted := newNode(t)
	restarted.hold(3 * time.Hour)
	for range 2 {
		restarted.start()
		restarted.passes(time.Hour)
	}
	if len(restarted.taken) != 0 {
		t.Fatalf("a backup was taken %s after the last, before its interval", 5*time.Hour)
	}
	for range 2 {
		restarted.start()
		restarted.passes(time.Hour)
	}
	if len(restarted.taken) != 1 {
		t.Errorf("%d backups in the seven hours after the last, over four starts; want one", len(restarted.taken))
	}

	off := newNode(t)
	off.hold(24 * time.Hour)
	off.start()
	off.passes(FirstAfter - time.Second)
	if len(off.taken) != 0 {
		t.Error("an overdue backup began while the node was still booting")
	}
	off.passes(Spread + Every)
	if len(off.taken) != 1 {
		t.Errorf("a node off for a day took %d backups once back, want one", len(off.taken))
	}
}

// A WEEK OF BACKUPS KEEPS TWO RECENT ONES AND THE LAST OF THREE DAYS, the
// default, and at no moment more than one beside those.
//
// Mutation: prune only after a take, and four are held while another is taken.
func TestAWeekOfBackupsKeepsTheRecentAndTheDaily(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	most := 0
	for range 28 {
		n.takes = []func(string) error{func(string) error {
			most = max(most, len(n.held()))
			return nil
		}}
		n.passes(6 * time.Hour)
	}
	got := n.held()
	if len(got) != 4 {
		t.Fatalf("a week leaves %v, want four", got)
	}
	days := map[string]int{}
	for _, name := range got {
		days[name[:8]]++
	}
	if len(days) != 3 {
		t.Errorf("the four kept are of %d days, want three: %v", len(days), got)
	}
	// Beside the one being taken: what it replaces has gone already.
	if most != 3 {
		t.Errorf("up to %d backups were held while another was taken, want 3", most)
	}
}

// THE NEWEST FINISHED BACKUP STAYS until another is finished, however many
// attempts fail and whatever the rule says.
//
// Mutation: let prune take the newest and the only backup is gone before its
// successor is written.
func TestTheNewestStaysUntilAnotherIsFinished(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.opts.Keep = Keep{Last: 1}
	only := n.hold(24 * time.Hour)
	n.start()
	broken := n.refuse(errors.New("the disk was pulled"))
	n.takes = []func(string) error{broken, broken, broken}
	for len(n.takes) > 0 {
		n.passes(Every)
		if got := n.held(); !slices.Equal(got, []string{only}) {
			t.Fatalf("after %d failures the node holds %v, want %s alone", len(n.taken), got, only)
		}
	}
	n.passes(2 * time.Hour)
	if got := n.held(); len(got) != 1 || got[0] == only {
		t.Errorf("once one finished the node holds %v, want the new one alone", got)
	}
}

// ONLY WHAT THE SCHEDULE NAMED IS REMOVED, and what a crash left of a copy is.
//
// Mutation: skip the manifest check and the crash's leavings count as the
// newest backup, so none is taken for six hours.
func TestWhatACrashLeftGoesAndWhatSomebodyElsePutThereStays(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	crashed := n.now().Add(-time.Hour).Format(Layout)
	n.write(filepath.Join(n.opts.Dir, crashed, "store.db"), 10)
	n.write(filepath.Join(n.opts.Dir, "notes.txt"), 1)
	n.finish(filepath.Join(n.opts.Dir, "before-the-upgrade"))
	n.passes(Every)
	if got, want := n.held(), []string{"before-the-upgrade", "notes.txt"}; !slices.Equal(got, want) {
		t.Fatalf("the directory holds %v, want %v", got, want)
	}
	n.passes(FirstAfter + Spread)
	if len(n.taken) != 1 {
		t.Errorf("%d backups were taken beside what a crash left, want one", len(n.taken))
	}
}

// A CLOCK THAT WENT BACK COSTS NO BACKUP: those it named ahead of now are neither
// taken for recent ones nor removed.
//
// Mutation: count them and none is taken; prune them and they are gone.
func TestBackupsDatedAheadAreNeitherCountedNorRemoved(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.opts.Keep = Keep{Last: 1}
	ahead := []string{n.hold(-40 * 24 * time.Hour), n.hold(-41 * 24 * time.Hour)}
	n.start()
	n.passes(FirstAfter + Spread + Every)
	if len(n.taken) != 1 {
		t.Fatalf("%d backups were taken beside two dated ahead, want one", len(n.taken))
	}
	n.passes(12 * time.Hour)
	got := n.held()
	for _, name := range ahead {
		if !slices.Contains(got, name) {
			t.Errorf("%s, dated ahead of the clock, was removed", name)
		}
	}
	if len(got) != 3 {
		t.Errorf("the directory holds %v, want the two dated ahead and the newest", got)
	}
}

// OLDER BACKUPS GO BEFORE THE NODE'S DISK RUNS SHORT, the oldest first and no
// more than it takes; none goes where all of them would not be enough, unless the
// node is about to stop, where each of them helps.
//
// Mutations: remove them whatever they give back, and the fourth row loses its
// history to a disk somebody else filled; never look at the reserve, and the last
// two keep theirs on a node that stops.
func TestOlderBackupsGiveWayToTheNode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		short int64
		// stops is how far under what the node cannot go on without.
		stops int64
		stay  int
	}{
		{"enough room", 0, 0, 4},
		{"one is enough", 11, 0, 3},
		{"all but the newest are just enough", 33, 0, 1},
		{"all but the newest are not enough", 34, 0, 4},
		{"not enough, and two keep the node writing", 34, 12, 2},
		{"not enough, whatever goes", 90, 80, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := newNode(t)
			var held []string
			for _, ago := range []time.Duration{50, 26, 8, 2} {
				held = append(held, n.hold(ago*time.Hour))
			}
			n.start()
			// Each is eleven bytes.
			n.room = backup.Room{Free: 100, Leaves: 100 + tc.short, Reserve: 100 + tc.stops}
			n.s.Run(t.Context())
			if got, want := n.held(), held[len(held)-tc.stay:]; !slices.Equal(got, want) {
				t.Errorf("short by %d bytes, the node holds %v, want %v", tc.short, got, want)
			}
		})
	}
}

// A BACKUP WITH NO ROOM TAKES THE ROOM OF OLDER ONES, once, and says so where
// they do not have it: a store that outgrew its disk keeps fewer points to go
// back to before it stops being backed up at all.
//
// Mutation: skip at once on a refusal, and the first two rows take nothing.
func TestABackupWithNoRoomTakesTheRoomOfOlderOnes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal *backup.NoRoomError
		tries   int
		stay    int
		skipped bool
	}{
		{"short of what one gives back", &backup.NoRoomError{Needs: 111, Free: 100}, 2, 2, false},
		{"stopped part-way, short by nobody knows how much", &backup.NoRoomError{Free: 100}, 2, 2, false},
		{"short of more than they hold", &backup.NoRoomError{Needs: 200, Free: 100}, 1, 2, true},
		{"a database's own disk is short", &backup.NoRoomError{Needs: 111, Free: 100, Database: "/var/lib/x.db"}, 1, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := newNode(t)
			// Of two days, so the rule keeps both beside a new one.
			older, newest := n.hold(40*time.Hour), n.hold(20*time.Hour)
			n.start()
			n.past += FirstAfter + Spread
			n.takes = []func(string) error{func(string) error { return tc.refusal }}
			n.s.Run(t.Context())
			if len(n.taken) != tc.tries {
				t.Errorf("%d attempts, want %d", len(n.taken), tc.tries)
			}
			got := n.held()
			if len(got) != tc.stay || !slices.Contains(got, newest) {
				t.Errorf("the node holds %v, want %d with %s among them", got, tc.stay, newest)
			}
			if gone := !slices.Contains(got, older); gone == tc.skipped {
				t.Errorf("the older one gone %v, want %v", gone, !tc.skipped)
			}
			if said := strings.Contains(n.logs.String(), "reason=no_room"); said != tc.skipped {
				t.Errorf("said to have no room %v, want %v:\n%s", said, tc.skipped, n.logs.String())
			}
		})
	}
}

// AN UNFINISHED BACKUP'S CAUSE DECIDES WHEN IT IS TRIED AGAIN: soon for one that
// passes by itself, further and further apart for one that fails, and hourly for
// a disk with no room. A cause that has not changed is said once, but a failure
// every time.
func TestABackupThatDidNotHappenIsTriedAgain(t *testing.T) {
	t.Parallel()
	overdue := func(t *testing.T) *node {
		n := newNode(t)
		n.past = FirstAfter + Spread
		return n
	}
	// The gap between one attempt and the next, over four.
	gaps := func(n *node, attempts func() int) []time.Duration {
		var out []time.Duration
		last, seen := n.past, attempts()
		for len(out) < 4 {
			wait := n.s.Run(n.t.Context())
			if now := attempts(); now != seen {
				if seen > 0 {
					out = append(out, n.past-last)
				}
				last, seen = n.past, now
			}
			n.past += wait
		}
		return out
	}

	t.Run("failing", func(t *testing.T) {
		t.Parallel()
		n := overdue(t)
		broken := n.refuse(errors.New("the store will not be read"))
		n.takes = slices.Repeat([]func(string) error{broken}, 9)
		got := gaps(n, func() int { return len(n.taken) })
		if want := []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute}; !slices.Equal(got, want) {
			t.Errorf("tried again after %v, want %v", got, want)
		}
		if said := strings.Count(n.logs.String(), "backup_schedule_failed"); said != len(n.taken) {
			t.Errorf("%d failures were logged of %d", said, len(n.taken))
		}
		if got := n.held(); len(got) != 0 {
			t.Errorf("failed backups left %v", got)
		}
	})
	t.Run("with no room", func(t *testing.T) {
		t.Parallel()
		n := overdue(t)
		n.takes = slices.Repeat([]func(string) error{
			func(string) error { return &backup.NoRoomError{Needs: 9, Free: 1} }}, 9)
		got := gaps(n, func() int { return len(n.taken) })
		if want := slices.Repeat([]time.Duration{time.Hour}, 4); !slices.Equal(got, want) {
			t.Errorf("tried again after %v, want %v", got, want)
		}
		if said := strings.Count(n.logs.String(), "backup_schedule_skipped"); said != 1 {
			t.Errorf("an unchanged cause was logged %d times, want once:\n%s", said, n.logs.String())
		}
	})
	t.Run("while somebody's own runs", func(t *testing.T) {
		t.Parallel()
		n := overdue(t)
		n.takes = slices.Repeat([]func(string) error{
			func(string) error { return backup.ErrBackupRunning }}, 9)
		got := gaps(n, func() int { return len(n.taken) })
		if want := slices.Repeat([]time.Duration{5 * time.Minute}, 4); !slices.Equal(got, want) {
			t.Errorf("tried again after %v, want %v", got, want)
		}
	})
	t.Run("on a node not ready for one", func(t *testing.T) {
		t.Parallel()
		n := overdue(t)
		n.skip = SkipBehind
		n.passes(time.Hour)
		if len(n.taken) != 0 {
			t.Errorf("%d backups began on a node behind its logs", len(n.taken))
		}
		n.skip = ""
		n.passes(retryFirst + Every)
		if len(n.taken) != 1 {
			t.Errorf("%d backups once the node caught up, want one", len(n.taken))
		}
	})
}

// A DIRECTORY THAT CANNOT BE READ IS SAID AS OFTEN AS IT IS TRIED, no oftener:
// at the pace of any failure, where every look at the disk would say it again.
//
// Mutation: hold its wait to Every, and an hour says it sixty times.
func TestADirectoryThatCannotBeReadIsTriedAtAFailuresPace(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	// A file where the node's directory goes.
	n.write(n.opts.Dir, 1)
	var got []time.Duration
	for range 5 {
		got = append(got, n.s.Run(t.Context()))
		n.past += got[len(got)-1]
	}
	want := []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute, time.Hour}
	if !slices.Equal(got, want) {
		t.Errorf("tried again after %v, want %v", got, want)
	}
	if err := os.Remove(n.opts.Dir); err != nil {
		t.Fatal(err)
	}
	n.passes(Every)
	if len(n.taken) != 1 {
		t.Errorf("%d backups once the directory could be made, want one", len(n.taken))
	}
}

// ONE BAD DIRECTORY STOPS NOTHING: a backup nobody can tell is one is neither
// counted, so the next is taken on its day, nor removed, and is said once.
//
// Mutation: fail the pass on it, and no backup is ever taken again.
func TestABackupThatCannotBeReadStopsNoOther(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	bad := n.now().Add(-time.Hour).Format(Layout)
	if err := os.MkdirAll(filepath.Join(n.opts.Dir, bad), 0o700); err != nil {
		t.Fatal(err)
	}
	// A link to itself, which nobody can follow whoever they are.
	if err := os.Symlink(backup.ManifestName, filepath.Join(n.opts.Dir, bad, backup.ManifestName)); err != nil {
		t.Fatal(err)
	}
	n.passes(FirstAfter + Spread + Every)
	if len(n.taken) != 1 {
		t.Errorf("%d backups were taken beside one that cannot be read, want one", len(n.taken))
	}
	if !slices.Contains(n.held(), bad) {
		t.Error("a backup nobody could read was removed")
	}
	if said := strings.Count(n.logs.String(), "backup_schedule_unreadable"); said != 1 {
		t.Errorf("it was said %d times, want once:\n%s", said, n.logs.String())
	}
}

// A STOP LEAVES NOTHING HALF-WRITTEN, and is no failure to report: neither once
// the schedule has been told, nor before, where the node refuses the rest of the
// copy first.
//
// Mutation: ask nobody whether the node is stopping, and the second is reported.
func TestAStopEndsABackupWithoutAWord(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.past = FirstAfter + Spread
	ctx, stop := context.WithCancel(t.Context())
	n.takes = []func(string) error{func(dir string) error {
		n.write(filepath.Join(dir, "store.db"), 10)
		stop()
		return ctx.Err()
	}}
	if wait := n.s.Run(ctx); wait != 0 {
		t.Errorf("a stopped schedule asks for another %s", wait)
	}
	if got := n.held(); len(got) != 0 {
		t.Errorf("a stop left %v", got)
	}
	if said := n.logs.String(); strings.Contains(said, "level=WARN") {
		t.Errorf("a stop was reported as a fault:\n%s", said)
	}

	untold := newNode(t)
	untold.past = FirstAfter + Spread
	untold.takes = []func(string) error{func(dir string) error {
		untold.skip = SkipStopping
		return untold.refuse(errors.New("the store is closing"))(dir)
	}}
	untold.s.Run(t.Context())
	if got := untold.held(); len(got) != 0 {
		t.Errorf("a stop left %v", got)
	}
	if said := untold.logs.String(); strings.Contains(said, "level=WARN") || !strings.Contains(said, "reason=stopping") {
		t.Errorf("a stop that refused the copy was not said as one:\n%s", said)
	}
}

// A BACKUP SOMEBODY ASKS FOR JOINS THE SCHEDULE'S OWN: the next of those waits
// its interval from it, and it goes when the rule lets it. It leaves the node what
// one asked for does, and the schedule records nothing: whoever asked does.
//
// Mutations: take it as the schedule's own, and it is refused where a person's
// would fit; tell Ended, and the history holds it twice.
func TestABackupSomebodyAsksForJoinsTheSchedulesOwn(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.hold(5 * time.Hour)
	n.start()
	n.past += 30 * time.Minute
	dir, manifest, err := n.s.TakeNow(t.Context())
	if err != nil {
		t.Fatalf("TakeNow: %v", err)
	}
	if want := filepath.Join(n.opts.Dir, n.now().Format(Layout)); dir != want || manifest.NodeID != "node-0" {
		t.Errorf("it answers %s of %q, want %s of node-0", dir, manifest.NodeID, want)
	}
	if !slices.Equal(n.asked, []string{dir}) {
		t.Errorf("the service was asked for a person's backup into %v, want %s", n.asked, dir)
	}
	if got := n.s.Status(); got.Kept != 2 || !got.Newest.Equal(n.now()) || !got.Next.Equal(n.now().Add(n.opts.Interval)) {
		t.Errorf("the schedule stands at %+v, want two kept, this one the newest, the next in %s", got, n.opts.Interval)
	}
	n.passes(n.opts.Interval - time.Second)
	if len(n.taken) != 1 {
		t.Errorf("the schedule took %d of its own within its interval of it", len(n.taken)-1)
	}
	if len(n.ended) != 0 {
		t.Errorf("the schedule told of %d backups, none its own", len(n.ended))
	}
	n.passes(5 * 24 * time.Hour)
	if slices.Contains(n.held(), filepath.Base(dir)) {
		t.Error("it is still there once the rule has let it go")
	}
}

// ONE ASKED OF A DIRECTORY THAT CANNOT BE READ IS REFUSED BEFORE ANYTHING IS
// WRITTEN, and says so: no failed backup for a history to hold.
func TestABackupAskedOfAnUnreadableDirectoryWritesNothing(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	// A file where the node's directory goes.
	n.write(n.opts.Dir, 1)
	dir, _, err := n.s.TakeNow(t.Context())
	if !errors.Is(err, backup.ErrBadDestination) || dir != n.opts.Dir {
		t.Errorf("TakeNow answers %s, %v; want a bad destination at %s", dir, err, n.opts.Dir)
	}
	if len(n.taken) != 0 {
		t.Errorf("%d backups began", len(n.taken))
	}
}

// ONE BEING WRITTEN IS NOT WHAT A CRASH LEFT, though neither has its manifest yet:
// a look at the disk meanwhile leaves it alone, and one the schedule would begin at
// the same moment, under the same name, waits without a file of the first's gone.
//
// Mutations: drop the look's isWriting, or let begin answer true for a name that
// is taken, and the half-written one is gone.
func TestABackupBeingWrittenIsLeftAlone(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.past = FirstAfter + Spread
	var began time.Time
	n.takes = []func(string) error{func(dir string) error {
		half := filepath.Join(dir, "store.db")
		n.write(half, 10)
		began = n.s.Status().Taking
		n.s.Run(t.Context())
		if _, err := os.Stat(half); err != nil {
			t.Errorf("a look at the disk took what was being written: %v", err)
		}
		return nil
	}}
	if _, _, err := n.s.TakeNow(t.Context()); err != nil {
		t.Fatalf("TakeNow: %v", err)
	}
	if !began.Equal(n.now()) {
		t.Errorf("while it was written the schedule said one began at %s, want %s", began, n.now())
	}
	if len(n.taken) != 1 || !strings.Contains(n.logs.String(), "reason=busy") {
		t.Errorf("%d backups began, want the one alone and the schedule's waiting on it:\n%s", len(n.taken), n.logs.String())
	}
	if got := n.s.Status(); !got.Taking.IsZero() || got.Kept != 1 {
		t.Errorf("once written the schedule stands at %+v, want one kept and none being taken", got)
	}
}

// THE STATUS SAYS WHAT IS KEPT, WHAT IS OWED AND SINCE WHEN, and stops saying one
// is owed the moment it is there, whoever took it.
//
// Mutations: start Since over at each try, and a day without a backup reads as an
// hour; leave what was owed when a person's backup pays it, and it reads as
// missing for six more.
func TestTheStatusSaysWhatIsKeptAndWhatIsOwed(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	first := n.now().Add(FirstAfter + spread("node-0"))
	want := Status{Dir: n.opts.Dir, Interval: n.opts.Interval, Next: first}
	stands := func(when string) {
		t.Helper()
		if got := n.s.Status(); got != want {
			t.Errorf("%s the schedule stands at\n%+v, want\n%+v", when, got, want)
		}
	}
	stands("before its first backup")

	n.past = FirstAfter + Spread
	n.s.Run(t.Context())
	want.Kept, want.Bytes, want.Newest, want.Next = 1, 11, n.now(), n.now().Add(n.opts.Interval)
	stands("after it")

	n.past += n.opts.Interval
	since := n.now()
	short := func(string) error { return &backup.NoRoomError{Needs: 200, Free: 100} }
	for n.takes = []func(string) error{short, short}; len(n.takes) > 0; {
		n.past += n.s.Run(t.Context())
	}
	want.Owed, want.Since, want.Needs, want.Free = SkipNoRoom, since, 200, 100
	want.Next = since.Add(2 * retryMost)
	// The one that is there was tested at the look between the two.
	want.Test.Passed = since.Add(Every)
	stands("after two tries with no room")

	if _, _, err := n.s.TakeNow(t.Context()); err != nil {
		t.Fatalf("TakeNow: %v", err)
	}
	want = Status{Dir: n.opts.Dir, Interval: n.opts.Interval, Kept: 2, Bytes: 22,
		Newest: n.now(), Next: n.now().Add(n.opts.Interval), Test: want.Test}
	stands("once somebody's own was taken")
}

// THE HISTORY HEARS OF EVERY BACKUP THE SCHEDULE TOOK AND OF A FAULT ONCE: every
// try's would push the backups off its page. A wait that ends by itself is no
// row at all.
//
// Mutation: tell of each failure, and four of a row are four rows.
func TestTheHistoryHoldsEachBackupAndAFaultOnce(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.past = FirstAfter + Spread
	broken := n.refuse(errors.New("the store will not be read"))
	short := func(string) error { return &backup.NoRoomError{Needs: 9, Free: 1} }
	busy := func(string) error { return backup.ErrBackupRunning }
	n.takes = []func(string) error{busy, broken, broken, broken, short, short, broken}
	for len(n.taken) < 9 {
		n.past += n.s.Run(t.Context())
	}
	var got []string
	for _, ran := range n.ended {
		row := "taken"
		switch {
		case errors.As(ran.Err, new(*backup.NoRoomError)):
			row = "no room"
		case ran.Err != nil:
			row = "failed"
		case ran.Manifest.NodeID != "node-0":
			t.Errorf("%s was told without its manifest", ran.Dir)
		}
		got = append(got, row)
		if filepath.Dir(ran.Dir) != n.opts.Dir {
			t.Errorf("one was told of in %s, want under %s", ran.Dir, n.opts.Dir)
		}
	}
	if want := []string{"failed", "no room", "failed", "taken", "taken"}; !slices.Equal(got, want) {
		t.Errorf("the history holds %v, want %v", got, want)
	}
}

// THE STATUS IS READ WHILE THE SCHEDULE RUNS, by the node's status record on a
// goroutine of its own: under the race detector, this is what holds every field
// to the lock.
func TestTheStatusIsReadWhileTheScheduleRuns(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	done := make(chan struct{})
	var reader sync.WaitGroup
	reader.Go(func() {
		for {
			select {
			case <-done:
				return
			default:
				n.s.Status()
			}
		}
	})
	n.passes(12 * time.Hour)
	close(done)
	reader.Wait()
	if len(n.taken) < 2 {
		t.Errorf("%d backups in twelve hours, want two", len(n.taken))
	}
}

// A SCHEDULE MISSING WHAT IT RUNS ON IS REFUSED WHEN IT IS BUILT, not found out
// at its first backup.
func TestAnIncompleteScheduleIsRefused(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(*Options){
		"no service":           func(o *Options) { o.Taker = nil },
		"no readiness":         func(o *Options) { o.Ready = nil },
		"no history":           func(o *Options) { o.Ended = nil },
		"no history of tests":  func(o *Options) { o.Tested = nil },
		"no clock":             func(o *Options) { o.Now = nil },
		"no log":               func(o *Options) { o.Log = nil },
		"a relative directory": func(o *Options) { o.Dir = "backups/node-0" },
		"no node id":           func(o *Options) { o.NodeID = "" },
		"no interval":          func(o *Options) { o.Interval = 0 },
		"keeping none":         func(o *Options) { o.Keep = Keep{Daily: 3} },
	} {
		opts := newNode(t).opts
		spoil(&opts)
		if _, err := New(opts); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, s := range Skips {
		if !s.Valid() {
			t.Errorf("%q is not one of its own reasons", s)
		}
	}
	if Skip("").Valid() || Skip("later").Valid() {
		t.Error("a reason nobody declared is valid")
	}
}
