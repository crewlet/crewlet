//go:build unix

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/flock"
	"github.com/crewlet/crewlet/internal/shellword"
)

// keptEngine is the engine whose kept boxes the cases record.
var keptEngine = uuid.MustParse("5b0f3c1e-9d0a-4f6e-8a53-2f1f6f0f7a11")

// filesAt is the record of the boxes kept under root, read anew, as an engine
// process that just started reads it.
func filesAt(t *testing.T, root string) *KeptFiles {
	t.Helper()
	files, err := NewKeptFiles(root, func() (uuid.UUID, error) { return keptEngine, nil })
	if err != nil {
		t.Fatalf("NewKeptFiles: %v", err)
	}
	return files
}

// everyHostRecord runs f over each implementation of [NodeKeptBoxes]: the
// files, and the twin in memory the coordinator's cases run on.
func everyHostRecord(t *testing.T, f func(t *testing.T, reopen func() NodeKeptBoxes)) {
	t.Helper()
	t.Run("files", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		f(t, func() NodeKeptBoxes { return filesAt(t, root) })
	})
	t.Run("memory", func(t *testing.T) {
		t.Parallel()
		store := newKeptStore()
		f(t, func() NodeKeptBoxes { return store })
	})
}

// keptRecord is a kept box's record as a test writes it.
func keptRecord(box, turn string, at time.Time) KeptBox {
	return KeptBox{Engine: keptEngine, Box: box, Seat: "seat-1", Handle: "swe", Turn: turn, Harness: "claude-code",
		Placement: Container, ImageID: "sha256:img", SetupKey: "key-1", Bytes: 1 << 30, KeptAt: at,
		BoxSince: coord.StoredOn[coord.InRuns](at.Add(-time.Hour)), Removed: []string{".config/tool/token"},
		RemovedMore: 2}
}

// A KEPT BOX'S RECORD IS READ BACK WHOLE, and one kept again is its latest
// keep, every field: the turn that took it keeps it at its end under the same
// box, and the next take reverts by that keep's launch. Compared field by field
// over [KeptBox] by reflection, so a field added later and left off the record
// fails here. Mutation: keep a field out of the encoding, and it goes red.
func TestAKeptBoxsRecordIsReadBackWhole(t *testing.T) {
	t.Parallel()
	everyHostRecord(t, func(t *testing.T, reopen func() NodeKeptBoxes) {
		at := time.Date(2026, 12, 16, 20, 31, 5, 123456000, time.UTC)
		first := keptRecord("box-1", "turn-1", at)
		first.TakenBy, first.Gone, first.MemoryLaunch = "turn-2", executorkeep.BoxUnkept, "sha256:launch-1"
		first.Past, first.Handed, first.Version = []string{"turn-0"}, "sealed-1", keptRecordVersion
		first.Cut, first.MemoryNext = 1, "sha256:next-1"
		first.GoneAt, first.TriedAt = at.Add(time.Minute), at.Add(2*time.Minute)
		first.Naming = &SealName{Row: executorkeep.BoxArchiveRow{Handle: "swe", Turn: "turn-1"}, Budget: 1 << 40}
		again := KeptBox{Engine: keptEngine, Box: "box-1", Seat: "seat-2", Handle: "ops", Turn: "turn-2", Harness: "hermes-agent",
			Placement: Kubernetes, ImageID: "sha256:img-2", SetupKey: "key-2", Bytes: 2 << 30,
			KeptAt: at.Add(time.Hour), BoxSince: coord.StoredOn[coord.InRuns](at.Add(-2 * time.Hour)),
			Removed: []string{".config/other/token"}, RemovedMore: 5, TakenBy: "turn-3",
			Gone: executorkeep.BoxTaken, MemoryLaunch: "sha256:launch-2", Past: []string{"turn-0", "turn-1"},
			Handed: "sealed-2", Version: keptRecordVersion, Cut: 2, MemoryNext: "sha256:next-2",
			GoneAt: at.Add(2 * time.Hour), TriedAt: at.Add(3 * time.Hour),
			Naming: &SealName{Row: executorkeep.BoxArchiveRow{Handle: "ops", Turn: "turn-2"}, Budget: 1 << 41}}
		if unset := keptFieldsUnset(first); len(unset) != 0 {
			t.Fatalf("the first keep leaves %v unset, so its round trip proves nothing", unset)
		}
		if d := keptFieldsDiffering(first, again); len(d) != len(keptStoredFields())-3 {
			t.Fatalf("the second keep changes %v; it must change every field but Box, and Engine and Version, this build's", d)
		}
		for _, want := range []KeptBox{first, again} {
			if err := reopen().Keep(t.Context(), want); err != nil {
				t.Fatalf("Keep: %v", err)
			}
			got, err := reopen().List(t.Context())
			if err != nil || len(got) != 1 {
				t.Fatalf("List = %+v, %v; want the one record", got, err)
			}
			for _, name := range keptFieldsDiffering(got[0], want) {
				t.Errorf("read back, %s differs: got %+v, want %+v", name, got[0], want)
			}
		}
	})
}

// keptStoredFields is every field of [KeptBox] a host records: the exported
// ones. The unexported are the kubernetes cell's claim on a home and a box end's
// own note.
func keptStoredFields() []reflect.StructField {
	var stored []reflect.StructField
	for _, f := range reflect.VisibleFields(reflect.TypeFor[KeptBox]()) {
		if f.IsExported() {
			stored = append(stored, f)
		}
	}
	return stored
}

// keptFieldsUnset names the stored fields of k at their zero value.
func keptFieldsUnset(k KeptBox) []string {
	v := reflect.ValueOf(k)
	var unset []string
	for _, f := range keptStoredFields() {
		if v.FieldByIndex(f.Index).IsZero() {
			unset = append(unset, f.Name)
		}
	}
	return unset
}

// keptFieldsDiffering names the stored fields of a and b that differ: by a
// field's own Equal where its type has one (an instant), else deep equality.
func keptFieldsDiffering(a, b KeptBox) []string {
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	var differ []string
	for _, f := range keptStoredFields() {
		fa, fb := va.FieldByIndex(f.Index), vb.FieldByIndex(f.Index)
		same := reflect.DeepEqual(fa.Interface(), fb.Interface())
		if eq := fa.MethodByName("Equal"); eq.IsValid() {
			same = eq.Call([]reflect.Value{fb})[0].Bool()
		}
		if !same {
			differ = append(differ, f.Name)
		}
	}
	return differ
}

// ONE NEXT TURN TAKES A KEPT BOX, however many race for it and whichever engine
// process on the host each runs in, and none takes it for a turn its record does
// not name, nor once its box is gone, which it is told by why. Each racer opens
// the record itself, as a process of its own does.
//
// The winner asking again, its launch cut and made anew, has it still.
//
// Mutations: run a write without the lock, or drop the taker from Take's
// condition, and several racers take one box; refuse the winner its own take;
// answer taken for a box evicted or
// released, and it goes red.
func TestOneNextTurnTakesAKeptBox(t *testing.T) {
	t.Parallel()
	everyHostRecord(t, func(t *testing.T, reopen func() NodeKeptBoxes) {
		at := time.Date(2026, 12, 16, 20, 31, 0, 0, time.UTC)
		for round := range 20 {
			box := fmt.Sprintf("box-%d", round)
			if err := reopen().Keep(t.Context(), keptRecord(box, "turn-1", at)); err != nil {
				t.Fatalf("Keep: %v", err)
			}
			if lost, err := reopen().Take(t.Context(), KeptBox{Box: box, Turn: "turn-0"}, "next-x", ""); err != nil ||
				lost != executorkeep.BoxTaken {
				t.Fatalf("a take for a turn the record does not name = %q, %v; want taken", lost, err)
			}
			var (
				wg    sync.WaitGroup
				mu    sync.Mutex
				wins  []string
				start = make(chan struct{})
			)
			for i := range 8 {
				by, store := fmt.Sprintf("next-%d", i), reopen()
				wg.Go(func() {
					<-start
					lost, err := store.Take(t.Context(), KeptBox{Box: box, Turn: "turn-1"}, by, "")
					if err != nil {
						t.Errorf("Take(%s): %v", by, err)
						return
					}
					if lost == "" {
						mu.Lock()
						wins = append(wins, by)
						mu.Unlock()
					}
				})
			}
			close(start)
			wg.Wait()
			if len(wins) != 1 {
				t.Fatalf("takers that won = %v, want exactly one", wins)
			}
			records, err := reopen().List(t.Context())
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			i := slices.IndexFunc(records, func(r KeptBox) bool { return r.Box == box })
			if i < 0 || records[i].TakenBy != wins[0] {
				t.Fatalf("records = %+v; want %s taken by %s", records, box, wins[0])
			}
			if lost, err := reopen().Take(t.Context(), records[i], wins[0], ""); err != nil || lost != "" {
				t.Fatalf("the winner's take made again = %q, %v; want it", lost, err)
			}
		}

		gone := keptRecord("box-gone", "turn-2", at)
		gone.Gone = executorkeep.BoxEvicted
		if err := reopen().Keep(t.Context(), gone); err != nil {
			t.Fatalf("Keep: %v", err)
		}
		if lost, err := reopen().Take(t.Context(), KeptBox{Box: "box-gone", Turn: "turn-2"}, "next-e", ""); err != nil ||
			lost != executorkeep.BoxEvicted {
			t.Fatalf("a take of an evicted box = %q, %v; want evicted", lost, err)
		}
		for range 2 {
			if err := reopen().Forget(t.Context(), gone); err != nil {
				t.Fatalf("Forget, of a record there or gone: %v", err)
			}
		}
		if lost, err := reopen().Take(t.Context(), KeptBox{Box: "box-gone", Turn: "turn-2"}, "next-e", ""); err != nil ||
			lost != executorkeep.BoxUnkept {
			t.Fatalf("a take of a box released since it was listed = %q, %v; want not_kept", lost, err)
		}
	})
}

// A HOST THAT NEVER KEPT A BOX RECORDS NONE, and asking makes nothing on its
// disk: a company whose boxes are all elsewhere leaves this host's box root as
// it was. Mutation: make the records' directory on a read, and it goes red.
func TestAHostThatNeverKeptABoxRecordsNone(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "boxroot")
	files := filesAt(t, root)
	records, err := files.List(t.Context())
	if err != nil || len(records) != 0 {
		t.Errorf("List = %+v, %v; want none", records, err)
	}
	if lost, err := files.Take(t.Context(), KeptBox{Box: "box-1", Turn: "t1"}, "t2", ""); err != nil || lost != executorkeep.BoxUnkept {
		t.Errorf("Take = %q, %v; want not_kept", lost, err)
	}
	if err := errors.Join(files.Forget(t.Context(), KeptBox{Box: "box-1"}), files.Tidy(t.Context())); err != nil {
		t.Errorf("Forget and Tidy: %v", err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("asking made the box root: %v", err)
	}
}

// A BOX'S RECORD IS NEVER ANOTHER FILE'S: an id that is a path names no record.
// Mutation: drop the id's check from a write, and it goes red.
func TestAnIDThatIsAPathNamesNoRecord(t *testing.T) {
	t.Parallel()
	files := filesAt(t, t.TempDir())
	for _, id := range []string{"", "..", "../boxes/b", "a/b"} {
		_, err := files.Take(t.Context(), KeptBox{Box: id, Turn: "t1"}, "t2", "")
		if kept := files.Keep(t.Context(), KeptBox{Box: id, Turn: "t1"}); kept == nil || err == nil ||
			files.Forget(t.Context(), KeptBox{Box: id}) == nil {
			t.Errorf("box id %q was taken for one: keep %v, take %v", id, kept, err)
		}
	}
}

// RECORDS THAT CANNOT BE READ ARE AN ERROR, NEVER NONE: their boxes may be kept,
// and a sweep answered "none" would reclaim every one. The others are answered beside it,
// and the error says whose is missing. Mutations: answer none for a directory or a record
// that cannot be read; leave the others, or the missing one's name, out.
func TestRecordsThatCannotBeReadAreAnErrorNeverNone(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	files := filesAt(t, root)
	if err := files.Keep(t.Context(), keptRecord("box-1", "t1", time.Unix(0, 0))); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	if os.Geteuid() != 0 { // ROOT reads a file no mode lets it read.
		record := filepath.Join(root, keptDir, "box-1"+keptExt)
		if err := os.Chmod(record, 0); err != nil {
			t.Fatal(err)
		}
		if err := files.Keep(t.Context(), keptRecord("box-2", "t2", time.Unix(0, 0))); err != nil {
			t.Fatalf("Keep: %v", err)
		}
		records, err := files.List(t.Context())
		if unreadOf(err, "box-1") == nil || unreadOf(err, "box-2") != nil {
			t.Errorf("the list's error is %v; want it to say box-1's record is missing, and only that", err)
		} else if !strings.Contains(err.Error(), "the record box-1"+keptExt) {
			t.Errorf("the list's error %q does not name the file that did not read", err)
		}
		if len(records) != 1 || records[0].Box != "box-2" {
			t.Errorf("the records beside one that could not be read are %+v, want box-2's", records)
		}
		if err := files.Tidy(t.Context()); err != nil {
			t.Errorf("Tidy: %v", err)
		}
		if _, err := os.Stat(record); err != nil {
			t.Errorf("a record that could not be read was tidied away: %v", err)
		}
	}
	if err := os.RemoveAll(filepath.Join(root, keptDir)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, keptDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if records, err := files.List(t.Context()); unreadOf(err, "box-3") == nil {
		t.Errorf("records that could not be listed were answered as %+v", records)
	}
}

// keptHost is one host's box root in one of the local cells, over every engine
// process that runs on it in turn: what outlives a restart is what is here.
type keptHost struct {
	placement Placement
	root      string
	runtime   string // the stand-in container runtime; "" in the direct cell
}

// roomyLocal is a [Local] on a disk with room, whatever the machine's has: a
// case's kept boxes are never evicted for the disk it happens to run on.
type roomyLocal struct{ *Local }

func (roomyLocal) FreeBytes() (int64, error) { return 100 << 30, nil }

// eachKeptHost runs f on a host of each local cell.
func eachKeptHost(t *testing.T, f func(t *testing.T, h keptHost)) {
	t.Helper()
	for _, placement := range []Placement{Direct, Container} {
		t.Run(string(placement), func(t *testing.T) {
			t.Parallel()
			h := keptHost{placement: placement, root: t.TempDir()}
			if placement == Container {
				h.runtime = newHostRuntime(t)
			}
			f(t, h)
		})
	}
}

// newHostRuntime is a stand-in container runtime holding any number of
// containers, each a state and the home it was run over in a file of its own,
// so what it holds outlives every process that asks it, as a daemon's does.
// `exec` runs its command on the host with the container's home read as the
// box's.
func newHostRuntime(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "docker")
	writeExecutable(t, path, `#!/bin/sh
d=`+shellword.Quote(dir)+`
verb=$1; shift
for last; do :; done
case "$verb" in
image) echo sha256:img;;
container) echo "sha256:img 1024";;
run)
	while [ $# -gt 0 ]; do
		case "$1" in
		--name) name=$2; shift;;
		-v) home=${2%%:*}; shift;;
		esac
		shift
	done
	echo "$home" > "$d/home-$name"
	echo running > "$d/state-$name";;
ps)
	for f in "$d"/state-*; do
		[ -e "$f" ] && printf '%s\t%s\n' "${f##*/state-}" "$(cat "$f")"
	done;;
stop) echo exited > "$d/state-$last";;
start|unpause) echo running > "$d/state-$last";;
rm) rm -f "$d/state-$last";;
exec)
	for a; do [ -f "$d/home-$a" ] && home=$(cat "$d/home-$a"); done
	cmd=$(printf '%s' "$last" | sed "s#`+DefaultHome+`#$home#g")
	exec /bin/sh -c "$cmd";;
info) exit 1;;
esac
exit 0
`)
	return path
}

// keptNode is one engine process on a [keptHost]: what it holds in memory is
// its own, as a restarted engine's is.
type keptNode struct {
	rig     *coordRig
	manager *Manager
	meter   *keptMeterSpy
	logbook *conversationLog
	local   *Local
}

// boot starts an engine process on h, on the executor log logbook, a log of
// its own where nil. The host is the only thing it shares with one before it.
//
//fixedwait:bubble
func (h keptHost) boot(t *testing.T, logbook *conversationLog) keptNode {
	t.Helper()
	rig, own, _ := conversingRig(t)
	if logbook == nil {
		logbook = own
	}
	rig.coordinator.sessions, rig.coordinator.restore = logbook, logbook
	local := &Local{opts: LocalOptions{Placement: h.placement, Image: "img:1", HostGrace: DefaultHostGrace},
		root: h.root, cli: containerCLI{path: h.runtime}}
	m, err := NewManager(ManagerOptions{Providers: map[Placement]Provider{h.placement: roomyLocal{local}},
		Runners: map[string]Runner{"claude-code": rig.runner}, KeptBoxesMaxBytes: 32 << 30,
		KeptBoxes: filesAt(t, h.root)})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	meter := &keptMeterSpy{}
	rig.coordinator.SetManager(m)
	rig.coordinator.node, rig.coordinator.kept.heads, rig.coordinator.kept.meter = "node-a", headsSpy{}, meter
	keptOnRead(rig, true)
	rig.current.Store(m)
	rig.waiter.kept = rig.coordinator
	return keptNode{rig: rig, manager: m, meter: meter, logbook: logbook, local: local}
}

// keep launches t2 on n and keeps its box at its settled end, a file of the
// turn's work in its home. It answers the box's record and the ended turn, which
// names this node as the box's keeper.
func (n keptNode) keep(t *testing.T) (KeptBox, executorkeep.TurnRow, string) {
	t.Helper()
	kept, ended := keptFor(t, n.rig, n.manager, n.logbook, "t2", n.logbook.endedTurn(t, "b1", "s-base", "b1's"))
	layout, err := n.local.layout(kept.Box)
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(layout.workspace(), "uncommitted.go")
	if err := os.WriteFile(work, []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ended.KeptOn = "node-a"
	return kept, ended, work
}

// record is the path of box's record on h.
func (h keptHost) record(box string) string { return filepath.Join(h.root, keptDir, box+keptExt) }

// A KEPT BOX OUTLIVES ITS ENGINE, whatever became of everything else the engine
// held: the next process on the host, which shares only the box root with the
// last, sweeps the host and leaves the box be, and its conversation's next turn
// continues in it, its uncommitted work there. The same after a drain as after
// a crash, the first process never told to stop. The sweep is one that
// reclaims: a box beside it that no turn keeps goes in the same pass.
//
// Mutations: keep the record anywhere but under the box root, and the sweep
// takes the box; answer no record kept to the sweep, and it does too.
func TestAKeptBoxOutlivesItsEngine(t *testing.T) {
	t.Parallel()
	for name, drained := range map[string]bool{"drained": true, "crashed": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachKeptHost(t, func(t *testing.T, h keptHost) {
				inBubble(t, func(t *testing.T) {
					first := h.boot(t, nil)
					kept, ended, work := first.keep(t)
					stray, err := first.local.Create(t.Context(), Spec{TurnID: "t-gone"})
					if err != nil {
						t.Fatalf("Create: %v", err)
					}
					if drained {
						first.rig.coordinator.Stop()
					}

					next := h.boot(t, first.logbook)
					next.rig.tick()
					if next.local.HoldsBox(stray.ID()) {
						t.Fatal("the sweep left a box no turn keeps, so it proves nothing of the kept one")
					}
					if !next.local.HoldsBox(kept.Box) {
						t.Fatal("the restarted node's sweep reclaimed the kept box")
					}
					next.rig.coordinator.WatchKept(t.Context())
					launchBase(t, next.rig, next.manager, next.logbook, "t3", ended, nil)
					if got := next.rig.get("t3").SandboxID; got != kept.Box {
						t.Errorf("the next turn ran in %s, want the kept box %s", got, kept.Box)
					}
					if got := next.meter.said(); !slices.Equal(got, []string{"in_place/"}) {
						t.Errorf("the next turn's box was counted %v, want in_place", got)
					}
					if _, err := os.Stat(work); err != nil {
						t.Errorf("the last turn's uncommitted work is gone: %v", err)
					}
				})
			})
		})
	}
}

// A BOX WHOSE HOME LEFT THE DISK IS FOUND GONE, and its next turn told so,
// whether the box alone went, whose record beside it says what was kept, or the
// whole volume, whose records went with it: the turn's end names this node as
// the box's keeper, which is the evidence that it was kept.
//
// A box whose record alone went, its taker's end or a failed take having removed
// it, is not kept, and its next turn is not told it is gone.
//
// Mutation: answer not_kept where the records' directory went, or gone where it
// did not, or keep the record inside the box, and a case goes red.
func TestABoxWhoseHomeLeftTheDiskIsFoundGone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		wipe         func(h keptHost, box string) error
		lead, counts string
	}{
		"the box alone": {func(h keptHost, box string) error {
			return os.RemoveAll(filepath.Join(h.root, "boxes", box))
		}, "Gone", "fresh/gone"},
		"the whole volume": {func(h keptHost, _ string) error { return os.RemoveAll(h.root) }, "Gone", "fresh/gone"},
		"its record alone": {func(h keptHost, box string) error { return os.Remove(h.record(box)) },
			"Replaced", "fresh/not_kept"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachKeptHost(t, func(t *testing.T, h keptHost) {
				inBubble(t, func(t *testing.T) {
					first := h.boot(t, nil)
					kept, ended, _ := first.keep(t)
					if err := tc.wipe(h, kept.Box); err != nil {
						t.Fatal(err)
					}

					next := h.boot(t, first.logbook)
					next.rig.coordinator.WatchKept(t.Context())
					launchBase(t, next.rig, next.manager, next.logbook, "t3", ended, nil)
					started := next.rig.runner.Started()
					if last := started[len(started)-1]; last.Brief != leadWords[tc.lead] {
						t.Errorf("the next turn was handed %q, want the %s lead", last.Brief, tc.lead)
					}
					if got := next.meter.said(); !slices.Equal(got, []string{tc.counts}) {
						t.Errorf("the next turn's box was counted %v, want %s", got, tc.counts)
					}
				})
			})
		})
	}
}

// A LAUNCH NEVER WAITS ON A STUCK RECORD: with the lock held by a process that
// lets it go never, the take gives up after [keptLockWait] and the turn starts
// in a new box, counted `failed`, the kept one left as it was for whoever can
// read the record next.
//
// Mutations: wait for the lock without a bound, and the case never ends; write
// past a lock not held, and the record names a taker; end the launch as for a
// record that could not be written, and no turn of the conversation runs.
func TestALaunchNeverWaitsOnAStuckRecord(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		h := keptHost{placement: Direct, root: t.TempDir()}
		n := h.boot(t, nil)
		kept, ended, _ := n.keep(t)
		held, err := flock.Try(filepath.Join(h.root, keptDir, keptLock))
		if err != nil {
			t.Fatalf("holding the records' lock: %v", err)
		}
		defer held.Release()

		began := time.Now()
		if _, err := filesAt(t, h.root).Take(t.Context(), KeptBox{Box: kept.Box, Turn: "t2"}, "t9", ""); !errors.Is(err, flock.ErrHeld) {
			t.Fatalf("a take under a held lock = %v, want the lock's holder named", err)
		}
		if waited := time.Since(began); waited != keptLockWait {
			t.Errorf("the take waited %s for the lock, want %s", waited, keptLockWait)
		}
		launchBase(t, n.rig, n.manager, n.logbook, "t3", ended, nil)
		if got := n.rig.get("t3").SandboxID; got == kept.Box {
			t.Error("the next turn ran in a box it could not record taking")
		}
		if got := n.meter.said(); got[len(got)-1] != "fresh/failed" {
			t.Errorf("the next turn's box was counted %v, want fresh/failed last", got)
		}
		if r, ok, err := n.rig.coordinator.keptOf(t.Context(), "t2"); err != nil || !ok || !r.waiting() {
			t.Errorf("the kept box's record is %+v (%v, %v), want it still waiting", r, ok, err)
		}
	})
}

// A FILE AMONG THE RECORDS THAT HOLDS NONE KEEPS NO BOX, AND DOES NOT STAY: the
// sweep reclaims the box it was written for, and the node's watch removes it,
// with a write a crash cut before its rename. Nothing else there is touched: a
// record a newer build wrote a key into is read without it, and a file this
// build does not know stays.
//
// Mutations: fail the listing on such a file, and no box of the host is swept
// or evicted while it lies there; skip the tidying, and it is there for good;
// refuse a key this build does not know, and a kept box is reclaimed.
func TestAFileThatHoldsNoRecordKeepsNoBoxAndDoesNotStay(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		h := keptHost{placement: Direct, root: t.TempDir()}
		first := h.boot(t, nil)
		kept, _, _ := first.keep(t)
		record, err := os.ReadFile(h.record(kept.Box))
		if err != nil {
			t.Fatal(err)
		}
		lost, err := first.local.Create(t.Context(), Spec{TurnID: "t-lost"})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		other := keptRecord("box-other", "t5", time.Unix(0, 0))
		if err := filesAt(t, h.root).Keep(t.Context(), other); err != nil {
			t.Fatalf("Keep: %v", err)
		}
		if err := os.Rename(h.record("box-other"), h.record("box-renamed")); err != nil {
			t.Fatal(err)
		}
		for path, content := range map[string]string{
			h.record(kept.Box):   `{"a_later_builds":{"key":1},` + string(record[1:]),
			h.record(lost.ID()):  string(record[:len(record)/2]),
			h.record("empty"):    "",
			h.record("turnless"): `{"Box":"turnless"}`,
			filepath.Join(h.root, keptDir, ".crewlet-tmp-cut"): string(record[:10]),
			filepath.Join(h.root, keptDir, "a-later-builds"):   "its own",
		} {
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Mkdir(h.record("directory"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(h.record(kept.Box), h.record("link")); err != nil {
			t.Fatal(err)
		}

		next := h.boot(t, first.logbook)
		next.rig.tick()
		if next.local.HoldsBox(lost.ID()) {
			t.Error("a box whose record was cut is kept by the sweep")
		}
		if !next.local.HoldsBox(kept.Box) {
			t.Error("a box whose record holds a later build's key was reclaimed")
		}
		next.rig.coordinator.WatchKept(t.Context())
		entries, err := os.ReadDir(filepath.Join(h.root, keptDir))
		if err != nil {
			t.Fatal(err)
		}
		left := map[string]bool{}
		for _, e := range entries {
			left[e.Name()] = true
		}
		want := map[string]bool{kept.Box + keptExt: true, keptLock: true, keptBegan: true, "a-later-builds": true}
		if !maps.Equal(left, want) {
			t.Errorf("after the watch's pass the records are %v, want %v", left, want)
		}
	})
}

// AN APPLY THAT MOVES THE BOX ROOT MOVES THE RECORD WITH IT: the node reads the
// boxes kept under the root its configuration names now, and under the old one
// again once it is named again. Mutation: fix the record at the first
// configuration's, and it goes red.
func TestAnApplyThatMovesTheBoxRootMovesTheRecordWithIt(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		old, moved := keptHost{placement: Direct, root: t.TempDir()}, keptHost{placement: Direct, root: t.TempDir()}
		n := old.boot(t, nil)
		kept, _, _ := n.keep(t)
		there := func() bool {
			_, found, err := n.rig.coordinator.KeptBoxOf(context.Background(), "t2", "node-a", HomeReader{})
			if err != nil {
				t.Fatalf("KeptBoxOf: %v", err)
			}
			return found
		}
		was := n.manager
		n.rig.coordinator.SetManager(moved.boot(t, n.logbook).manager)
		if there() {
			t.Errorf("box %s is kept under a root the configuration no longer names", kept.Box)
		}
		n.rig.coordinator.SetManager(was)
		if !there() {
			t.Error("the box kept under the old root is not kept once it is named again")
		}
	})
}

// A SWEEP UNDER WAY WHEN AN APPLY MOVES THE BOX ROOT KEEPS WHAT IT LISTED: each
// box is judged by the records of the root it was listed under, so the pass that
// began before the apply reclaims the old root's stray box and not its kept one.
// Mutation: judge it by the current configuration's records, and the kept box
// goes with its turn's work.
func TestASweepUnderWayWhenTheBoxRootMovesKeepsWhatItListed(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		old, moved := keptHost{placement: Direct, root: t.TempDir()}, keptHost{placement: Direct, root: t.TempDir()}
		n := old.boot(t, nil)
		kept, _, _ := n.keep(t)
		stray, err := n.local.Create(t.Context(), Spec{TurnID: "t-gone"})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		// THE APPLY LANDED, the waiter's pass still on the manager it began with.
		n.rig.coordinator.SetManager(moved.boot(t, n.logbook).manager)
		n.rig.tick()
		if n.local.HoldsBox(stray.ID()) {
			t.Fatal("the sweep left a box no turn keeps, so it proves nothing of the kept one")
		}
		if !n.local.HoldsBox(kept.Box) {
			t.Error("the sweep reclaimed a box its own root's records keep")
		}
	})
}

// A RECORD'S WRITE THAT LANDED IS NEVER SAID TO FAIL: its directory's sync
// failing after the rename, the keep and the take answer what every reader now
// sees, since a caller told otherwise reclaims a box recorded as kept, or starts
// fresh beside one recorded as its own. Mutation: answer the sync's error, and
// it goes red.
func TestARecordsWriteThatLandedIsNeverSaidToFail(t *testing.T) {
	t.Parallel()
	files := filesAt(t, t.TempDir())
	syncs := 0
	files.sync = func(*os.Root) error { syncs++; return errors.New("input/output error") }
	if err := files.Keep(t.Context(), keptRecord("box-1", "t2", time.Unix(0, 0))); err != nil {
		t.Errorf("a keep whose record landed = %v, want it kept", err)
	}
	if lost, err := files.Take(t.Context(), KeptBox{Box: "box-1", Turn: "t2"}, "t3", ""); err != nil || lost != "" {
		t.Errorf("a take whose record landed = %q, %v; want it taken", lost, err)
	}
	if records, err := files.List(t.Context()); err != nil || len(records) != 1 || records[0].TakenBy != "t3" {
		t.Errorf("the records are %+v (%v), want box-1 taken by t3", records, err)
	}
	if err := files.Forget(t.Context(), KeptBox{Box: "box-1"}); err != nil {
		t.Errorf("a forget whose removal landed = %v, want it forgotten", err)
	}
	if syncs < 3 {
		t.Errorf("the directory was synced %d times, want once a write", syncs)
	}
}

// A LAUNCH CUT AFTER ITS TAKE TAKES ITS BOX BACK: the engine died once the
// record named the turn and before its row named the box, and the same turn's
// launch, made again by the next process, continues in that box rather than be
// told another turn took it. Mutation: take only a record naming no taker, and
// it goes red.
func TestALaunchCutAfterItsTakeTakesItsBoxBack(t *testing.T) {
	t.Parallel()
	eachKeptHost(t, func(t *testing.T, h keptHost) {
		inBubble(t, func(t *testing.T) {
			first := h.boot(t, nil)
			kept, ended, work := first.keep(t)
			if lost, err := filesAt(t, h.root).Take(t.Context(), KeptBox{Box: kept.Box, Turn: "t2"}, "t3", ""); err != nil || lost != "" {
				t.Fatalf("Take = %q, %v", lost, err)
			}

			next := h.boot(t, first.logbook)
			launchBase(t, next.rig, next.manager, next.logbook, "t3", ended, nil)
			if got := next.rig.get("t3").SandboxID; got != kept.Box {
				t.Errorf("the turn made again ran in %s, want the box it had taken, %s", got, kept.Box)
			}
			if got := next.meter.said(); !slices.Equal(got, []string{"in_place/"}) {
				t.Errorf("the turn's box was counted %v, want in_place", got)
			}
			if _, err := os.Stat(work); err != nil {
				t.Errorf("the last turn's uncommitted work is gone: %v", err)
			}
		})
	})
}

// A KEEP OUTWAITS A LOCK A TAKE GIVES UP ON: giving up reclaims the turn's work,
// so an ending tries again past one [keptLockWait]. Mutation: try once, and the
// box is reclaimed.
func TestAKeepOutwaitsALockATakeGivesUpOn(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		h := keptHost{placement: Direct, root: t.TempDir()}
		n := h.boot(t, nil)
		if err := os.MkdirAll(filepath.Join(h.root, keptDir), 0o700); err != nil {
			t.Fatal(err)
		}
		held, err := flock.Try(filepath.Join(h.root, keptDir, keptLock))
		if err != nil {
			t.Fatalf("holding the records' lock: %v", err)
		}
		time.AfterFunc(keptLockWait+keptLockWait/2, held.Release)
		kept, _, _ := n.keep(t)
		if !n.local.HoldsBox(kept.Box) || !kept.waiting() {
			t.Errorf("the box kept past a held lock is %+v, want it waiting on the host", kept)
		}
	})
}

// A WATCH UNDER WAY WHEN AN APPLY MOVES THE BOX ROOT JUDGES WHAT IT LISTED WHERE
// IT LISTED IT: an aged box of the old root is deleted there and its tombstone
// written there, and the new root records nothing of it. Mutation: judge it by
// the current configuration's cell or records, and the box outlives its record.
func TestAWatchUnderWayWhenTheBoxRootMovesJudgesWhatItListed(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		old, moved := keptHost{placement: Direct, root: t.TempDir()}, keptHost{placement: Direct, root: t.TempDir()}
		n := old.boot(t, nil)
		kept, _, _ := n.keep(t)
		kept.BoxSince = olderBy(kept.BoxSince, KeptBoxMaxAge)
		if err := filesAt(t, old.root).Keep(t.Context(), kept); err != nil {
			t.Fatalf("Keep: %v", err)
		}
		next := moved.boot(t, n.logbook).manager
		// THE APPLY LANDS between the pass's listing and its judgements.
		n.rig.coordinator.pending = &watchedStore{PendingStore: n.rig.pending,
			onNow: func() { n.rig.coordinator.SetManager(next) }}
		n.rig.coordinator.WatchKept(t.Context())
		if n.local.HoldsBox(kept.Box) {
			t.Error("the watch left the aged box on the root it listed it under")
		}
		if r, err := filesAt(t, old.root).List(t.Context()); err != nil || len(r) != 1 || r[0].Gone != executorkeep.BoxAged {
			t.Errorf("the old root's records are %+v (%v), want the box's tombstone saying aged", r, err)
		}
		if r, err := filesAt(t, moved.root).List(t.Context()); err != nil || len(r) != 0 {
			t.Errorf("the new root's records are %+v (%v), want none", r, err)
		}
	})
}

// A WRITE THAT FINISHED IS NOT TIDIED AS ONE A CRASH CUT: its staged file was
// listed, then renamed into place, so there is nothing to remove or to say.
// Mutation: call every staged name stray, and it goes red.
func TestAWriteThatFinishedIsNotTidiedAsCut(t *testing.T) {
	t.Parallel()
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	const staged = ".crewlet-tmp-1"
	if why := strayKept(dir, staged); why != nil {
		t.Errorf("a staged file since renamed is stray: %v", why)
	}
	if err := dir.WriteFile(staged, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if strayKept(dir, staged) == nil {
		t.Error("a staged file no write finished is not stray")
	}
}

// THE RECORDS SAY WHETHER AND WHEN THEY BEGAN, once and for good: never before the
// first keep, then at that keep, whatever is kept or forgotten after and whoever
// opens them. An instant missing or that cannot be read is not known, never none,
// fails no keep, and is not written again, which would date older boxes' records
// to now.
//
// Mutations: stamp each keep, or one that finds no stamp; fail one over its stamp;
// or answer a missing or cut one as never.
func TestTheRecordsSayWhenTheyBegan(t *testing.T) {
	t.Parallel()
	began := func(t *testing.T, k NodeKeptBoxes) (time.Time, bool) {
		t.Helper()
		at, ever, err := k.Began(t.Context())
		if err != nil {
			t.Fatalf("Began: %v", err)
		}
		return at, ever
	}
	everyHostRecord(t, func(t *testing.T, reopen func() NodeKeptBoxes) {
		if at, ever := began(t, reopen()); ever || !at.IsZero() {
			t.Errorf("records nothing was kept in began at %v (%v), want never", at, ever)
		}
		keep := func(box string) {
			if err := reopen().Keep(t.Context(), keptRecord(box, "t2", time.Unix(0, 0))); err != nil {
				t.Fatalf("Keep: %v", err)
			}
		}
		keep("box-1")
		first, _ := began(t, reopen())
		keep("box-2")
		for _, box := range []string{"box-1", "box-2"} {
			if err := reopen().Forget(t.Context(), KeptBox{Box: box}); err != nil {
				t.Fatalf("Forget: %v", err)
			}
		}
		if at, ever := began(t, reopen()); !ever || first.IsZero() || !at.Equal(first) {
			t.Errorf("the records began at %v (%v) after later writes, want the first keep's %v", at, ever, first)
		}
	})
	t.Run("a stamp that says nothing", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		files := filesAt(t, root)
		stamp := filepath.Join(root, keptDir, keptBegan)
		keep := func(box string) {
			t.Helper()
			if err := files.Keep(t.Context(), keptRecord(box, "t2", time.Unix(0, 0))); err != nil {
				t.Errorf("a keep beside such a stamp = %v, want it kept", err)
			}
		}
		keep("box-1")
		for name, change := range map[string]func() error{
			"missing":     func() error { return nil },
			"cut":         func() error { return os.WriteFile(stamp, []byte("20"), 0o600) },
			"a directory": func() error { return os.Mkdir(stamp, 0o700) },
		} {
			if err := errors.Join(os.Remove(stamp), change()); err != nil {
				t.Fatal(err)
			}
			keep("box-2")
			if at, ever := began(t, files); !ever || !at.IsZero() {
				t.Errorf("a stamp %s reads %v (%v), want records that began at no known instant", name, at, ever)
			}
			if err := os.RemoveAll(stamp); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(stamp, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	})
}
