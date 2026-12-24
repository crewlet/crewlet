//go:build unix

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/shellword"
)

// lockedDirs leaves under dir what a removal alone cannot delete: directories
// without write permission, nested as Go's module cache is, one nobody may
// list, and one whose name is not UTF-8. What of them outlives the test is
// opened again for its cleanup.
func lockedDirs(t *testing.T, dir string) {
	t.Helper()
	locked := map[string]os.FileMode{"go/pkg/mod/lib@v1/sub": 0o555, "go/pkg/mod/lib@v1": 0o555, ".tool": 0o500,
		"closed": 0}
	if runtime.GOOS == "linux" { // macOS takes no such name
		locked["caf\xe9/in"], locked["caf\xe9"] = 0o555, 0o555
	}
	for rel := range locked {
		writeFile(t, filepath.Join(dir, rel, "file"), "kept")
	}
	t.Cleanup(func() { unlockDirs(dir) })
	// THE DEEPEST FIRST: one closed is entered no more.
	for _, rel := range slices.Backward(slices.Sorted(maps.Keys(locked))) {
		if err := setDirMode(filepath.Join(dir, rel), locked[rel]); err != nil {
			t.Fatal(err)
		}
	}
}

// unlockDirs opens every directory beneath dir, so that a test's own cleanup
// can remove it.
func unlockDirs(dir string) {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = setDirMode(path, 0o700)
		}
		return nil
	})
}

// modesUnder is every path beneath dir with its mode, and why one could not be read.
func modesUnder(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		line := path
		if info, ierr := os.Lstat(path); ierr == nil {
			line += " " + info.Mode().String()
		}
		if err != nil {
			line += " unread"
		}
		out = append(out, line)
		return nil
	})
	return out
}

// EVERY WAY A BOX ENDS DELETES IT WHOLE, whatever its run left without write
// permission.
//
// Mutations, each red: delete with [os.Root.RemoveAll] alone; open the
// directories by a walk that takes UTF-8 names only.
func TestABoxIsDeletedWithItsReadOnlyDirectories(t *testing.T) {
	t.Parallel()
	closed := func(t *testing.T, _ *Local, box Sandbox) error { return box.Close(t.Context()) }
	killed := func(t *testing.T, local *Local, box Sandbox) error { return local.Kill(t.Context(), box.ID()) }
	for name, tc := range map[string]struct {
		local func(*testing.T) *Local
		end   func(*testing.T, *Local, Sandbox) error
	}{
		"a direct box closed":    {newDirect, closed},
		"a direct box killed":    {newDirect, killed},
		"a container box closed": {containerLocal, closed},
		"a container box killed": {containerLocal, killed},
		"a box nobody was handed": {containerLocal, func(t *testing.T, _ *Local, box Sandbox) error {
			box.(*containerBox).discard(t.Context())
			return nil
		}},
		"an orphan reaped": {newDirect, func(t *testing.T, local *Local, box Sandbox) error {
			ageBox(t, box, 2*time.Hour)
			local.reapOrphans(t.Context(), time.Minute)
			return nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			local := tc.local(t)
			box := mustCreate(t, local, Spec{})
			layout := layoutOf(t, box)
			lockedDirs(t, layout.home())
			if err := tc.end(t, local, box); err != nil {
				t.Errorf("ending the box = %v", err)
			}
			if left := modesUnder(layout.root); !slices.Equal(left, []string{layout.root + " unread"}) {
				t.Errorf("the box left %q", left)
			}
		})
	}
}

// A CREATE THAT FAILS LEAVES NOTHING OF ITS BOX, at each step after its home was
// filled, which may have put directories without write permission in it.
//
// Mutation: delete with [os.RemoveAll] at any one of them, and its case is red.
func TestAFailedCreateLeavesNoReadOnlyDirectory(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		return // root is refused nothing in a directory
	}
	refused := errors.New("the home could not be filled")
	shared := filepath.Join(t.TempDir(), "credentials.json")
	writeFile(t, shared, `{"token":"t"}`)
	login := map[string]string{".claude/.credentials.json": shared}
	noRecords := func(l boxLayout) error { return setDirMode(l.records(), 0o500) }
	for name, tc := range map[string]struct {
		local func(*testing.T) *Local
		spec  Spec
		fill  func(boxLayout) error
		want  string
	}{
		"its home not filled": {newDirect, Spec{}, func(boxLayout) error { return refused }, refused.Error()},
		"its login not seeded": {newDirect, Spec{CredentialFiles: login, CredentialRules: testRules(login)}, noRecords,
			"with its login"},
		"its run not recorded": {newDirect, Spec{TurnID: "t1"}, noRecords, "what local sandbox"},
		"its container not started": {func(t *testing.T) *Local {
			l := containerLocal(t)
			l.cli.path = scriptedRuntime(t, "docker", "#!/bin/sh\n[ \"$1\" != run ]\n")
			return l
		}, Spec{}, func(boxLayout) error { return nil }, "could not start sandbox container"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			local := tc.local(t)
			box, err := local.create(t.Context(), tc.spec, createOptions{fill: func(l boxLayout) error {
				lockedDirs(t, l.home())
				return tc.fill(l)
			}})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("create = %v, %v; want it refused: %s", box, err, tc.want)
			}
			if held, err := os.ReadDir(filepath.Join(local.root, "boxes")); err != nil || len(held) != 0 {
				t.Errorf("the failed create left %v, %v", held, err)
			}
		})
	}
}

// A CACHED HOME'S FAILED BUILD LEAVES NOTHING OF ITS BUILD BOX, nor of the box it
// was for, whatever its steps left without write permission.
//
// Mutation: delete the build box with [os.RemoveAll], and this goes red.
func TestAFailedHomeBuildLeavesNoReadOnlyDirectory(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	t.Cleanup(func() { unlockDirs(state) })
	ran := filepath.Join(t.TempDir(), "ran")
	local := &Local{opts: LocalOptions{Placement: Container, Image: "img"}, root: state,
		cli: containerCLI{path: scriptedRuntime(t, "docker", `#!/bin/sh
case "$1" in
image) echo sha256:feedface; exit 0 ;;
exec) ;;
*) exit 0 ;;
esac
for root in `+shellword.Quote(filepath.Join(state, "boxes"))+`/*; do
  case "$*" in *"${root##*/}"*) break ;; esac
done
if [ -e "$root/home/.crewlet/mount-probe" ]; then
  cat "$root/home/.crewlet/mount-probe"
  mkdir -p "$root/home/.crewlet/mount-probe.d"
  exit 0
fi
mkdir -p "$root/home/go/pkg/mod/lib" && : > "$root/home/go/pkg/mod/lib/file" && chmod 0555 "$root/home/go/pkg/mod/lib"
: > `+shellword.Quote(ran)+`
exit 1
`)}}
	_, _, err := local.CreateProvisioned(t.Context(), Spec{Placement: Container},
		[]SetupStep{{Name: "tools", Commands: []string{"go install example.com/tool@v1"}}})
	if _, ok := errors.AsType[*SetupError](err); !ok {
		t.Fatalf("CreateProvisioned = %v; want the step's failure", err)
	}
	if _, err := os.Stat(ran); err != nil {
		t.Fatalf("the premise: the build ran its step: %v", err)
	}
	if held, err := os.ReadDir(filepath.Join(state, "boxes")); err != nil || len(held) != 0 {
		t.Errorf("the failed build left %v, %v", held, err)
	}
}

// A HOME WHOSE CACHED COPY FAILED IS CLEARED for a box that starts as if nothing
// were cached, the copy's directories without write permission too, and the
// box's own directories stay. Not cleared, the box is never made.
//
// Mutation: clear it with [os.RemoveAll], and this goes red.
func TestAHomeIsClearedOfAFailedCopysReadOnlyDirectories(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	lockedDirs(t, home)
	for _, own := range homeCacheExclude {
		writeFile(t, filepath.Join(home, own, "file"), "the box's own")
	}
	if err := emptyHome(home); err != nil {
		t.Fatalf("emptyHome = %v", err)
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if want := slices.Sorted(slices.Values(homeCacheExclude)); !slices.Equal(left, want) {
		t.Errorf("the cleared home holds %q, want %q", left, want)
	}
}

// NO LINK LEADS A BOX'S REMOVAL INTO ITS NEIGHBOUR'S, one swapped in as the
// removal works included: the neighbour keeps every file, and every mode. Nor
// does a pipe swapped in for a directory hold the removal for good.
//
// Mutations, each red: open the directories through the directory holding every
// box; hold what was opened to nothing; open one as any file.
func TestNoLinkLeadsARemovalIntoAnotherBox(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		return // root's first pass deletes the box, so no directory is opened
	}
	replace := func(t *testing.T, path string, with func(string) error) {
		unlockDirs(path)
		if err := errors.Join(os.RemoveAll(path), with(path)); err != nil {
			t.Error(err)
		}
	}
	for name, tc := range map[string]struct {
		at   func(box boxLayout) string // the directory about to be opened as the swap happens, "" for before
		swap func(t *testing.T, box, neighbour boxLayout)
	}{
		"a link at rest": {func(boxLayout) string { return "" }, func(t *testing.T, box, neighbour boxLayout) {
			if err := os.Symlink("../../"+neighbour.id+"/home", filepath.Join(box.home(), "out")); err != nil {
				t.Error(err)
			}
		}},
		"a link swapped in for a directory": {func(boxLayout) string { return "home/swapped" },
			func(t *testing.T, box, neighbour boxLayout) {
				replace(t, filepath.Join(box.home(), "swapped"), func(path string) error {
					return os.Symlink("../../"+neighbour.id+"/home", path)
				})
			}},
		"a link swapped in for the box": {func(box boxLayout) string { return box.id },
			func(t *testing.T, box, neighbour boxLayout) {
				replace(t, box.root, func(path string) error { return os.Symlink(neighbour.id, path) })
			}},
		"a pipe swapped in for a directory": {func(boxLayout) string { return "home/swapped" },
			func(t *testing.T, box, _ boxLayout) {
				replace(t, filepath.Join(box.home(), "swapped"), func(path string) error { return syscall.Mkfifo(path, 0o600) })
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			local := newDirect(t)
			neighbour, box := layoutOf(t, mustCreate(t, local, Spec{})), layoutOf(t, mustCreate(t, local, Spec{}))
			lockedDirs(t, neighbour.home())
			lockedDirs(t, box.home())
			lockedDirs(t, filepath.Join(box.home(), "swapped"))
			before, at, swapped := modesUnder(neighbour.root), tc.at(box), false
			if at == "" {
				tc.swap(t, box, neighbour)
				swapped = true
			}
			local.opening = func(dir string) {
				if !swapped && dir == at {
					swapped = true
					tc.swap(t, box, neighbour)
				}
			}
			ended := make(chan error, 1)
			go func() { ended <- local.Kill(t.Context(), box.id) }()
			select {
			case err := <-ended:
				if err != nil {
					t.Errorf("Kill = %v", err)
				}
			case <-time.After(30 * time.Second): //fixedwait:liveness
				t.Fatal("the removal has not returned in 30s")
			}
			if !swapped {
				t.Fatalf("the premise: the removal opened %q", at)
			}
			if _, err := os.Lstat(box.root); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the box is still there: %v", err)
			}
			if after := modesUnder(neighbour.root); !slices.Equal(after, before) {
				t.Errorf("the neighbour's box is\n%s\nand was\n%s", strings.Join(after, "\n"), strings.Join(before, "\n"))
			}
		})
	}
}

// A BOX WHOSE FILES STAY IS NEVER SAID GONE: each teardown answers
// [ErrBoxFilesLeft] naming where they are, and the box's record goes with what
// could be deleted, so no sweep of the host lists it again.
//
// Mutation: drop the removal's error in Kill or in either Close, and its case is
// red.
func TestATeardownThatLeavesFilesSaysSo(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		return // root is refused nothing in a directory
	}
	for name, local := range map[string]func(*testing.T) *Local{"direct": newDirect, "container": containerLocal} {
		for how, end := range map[string]func(context.Context, *Local, Sandbox) error{
			"killed": func(ctx context.Context, l *Local, box Sandbox) error { return l.Kill(ctx, box.ID()) },
			"closed": func(ctx context.Context, _ *Local, box Sandbox) error { return box.Close(ctx) },
		} {
			t.Run(name+" "+how, func(t *testing.T) {
				t.Parallel()
				l := local(t)
				box := mustCreate(t, l, Spec{TurnID: "t1"})
				layout := layoutOf(t, box)
				holdBoxes(t, l)
				err := end(t.Context(), l, box)
				if !errors.Is(err, ErrBoxFilesLeft) || !strings.Contains(err.Error(), layout.root) {
					t.Errorf("a teardown that left %s = %v; want ErrBoxFilesLeft naming it", layout.root, err)
				}
				if _, err := os.Stat(layout.root); err != nil {
					t.Fatalf("the premise: the box's directory stays: %v", err)
				}
				if boxes, err := l.RunBoxes(t.Context()); err != nil || len(boxes) != 0 {
					t.Errorf("the host still lists %v, %v; want none for its sweep to kill at every pass", boxes, err)
				}
			})
		}
	}
}

// holdBoxes has the directory holding l's boxes refuse the removal of any, until
// the answered func is called or the test ends.
func holdBoxes(t *testing.T, l *Local) (release func()) {
	t.Helper()
	boxes := filepath.Join(l.root, "boxes")
	release = func() { _ = setDirMode(boxes, 0o700) }
	t.Cleanup(release)
	if err := setDirMode(boxes, 0o500); err != nil {
		t.Fatal(err)
	}
	return release
}

// WHAT A TEARDOWN LEFT IS TRIED ONCE A GRACE, each try said and none called a
// reap, until it goes: every launch asks the reaper, and a box this user may
// never delete would otherwise cost each of them a removal and a line.
//
// Mutations, each red: leave the directory's age as it was; say it reaped
// whatever came of it.
func TestTheReaperTriesABoxItCannotDeleteOnceAGrace(t *testing.T) {
	if os.Geteuid() == 0 {
		return // root is refused nothing in a directory
	}
	logs := captureLogs(t)
	local := newDirect(t)
	box := mustCreate(t, local, Spec{})
	layout := layoutOf(t, box)
	release := holdBoxes(t, local)
	said := func(event string) int {
		n := 0
		for line := range strings.Lines(logs.String()) {
			if strings.Contains(line, event) && strings.Contains(line, layout.id) {
				n++
			}
		}
		return n
	}
	for grace := 1; grace <= 2; grace++ {
		ageBox(t, box, 2*time.Hour)
		for range 3 {
			local.reapOrphans(t.Context(), time.Minute)
		}
		tried, reaped := said("local_sandbox_not_removed"), said("local_sandbox_orphan_reaped")
		if tried != grace || reaped != 0 {
			t.Fatalf("after %d graces of three launches the box was tried %d times and said reaped %d; want %d and 0",
				grace, tried, reaped, grace)
		}
	}
	release()
	ageBox(t, box, 2*time.Hour)
	local.reapOrphans(t.Context(), time.Minute)
	if _, err := os.Stat(layout.root); !errors.Is(err, fs.ErrNotExist) || said("local_sandbox_orphan_reaped") != 1 {
		t.Errorf("once it may be deleted the box is %v, said reaped %d times; want it gone, said once", err,
			said("local_sandbox_orphan_reaped"))
	}
}

// errFilesLeft is a kill that ended its box and left files of it.
var errFilesLeft = fmt.Errorf("%w: /boxes/b1: permission denied", ErrBoxFilesLeft)

// A BOX THAT ENDED WITH FILES LEFT IS OVER TO EVERY CALLER THAT SETTLES A RECORD
// BY ITS KILL, and one whose kill failed is over to none: kept for another try,
// the first would hold a retirement open for good, and hand a next job a
// half-deleted home.
//
// Mutation: settle any one of them by the kill's bare answer, and its case is red.
func TestABoxThatLeftFilesIsOverToEveryCaller(t *testing.T) {
	stuck := errors.New("the runtime kept the container")
	for name, over := range map[string]func(*testing.T, *coordRig, PendingRun, *syncBuffer) bool{
		"an ending": func(t *testing.T, rig *coordRig, run PendingRun, _ *syncBuffer) bool {
			return rig.coordinator.reclaimBox(t.Context(), t.Context(), run) == nil
		},
		"a retirement": func(t *testing.T, rig *coordRig, _ PendingRun, _ *syncBuffer) bool {
			_, err := rig.coordinator.RetireSeat(t.Context(), sweSeat(), "swe", "retirement:1", 12)
			return err == nil
		},
		"a relaunch, of the box before": func(t *testing.T, rig *coordRig, run PendingRun, _ *syncBuffer) bool {
			return rig.coordinator.reclaimPrior(t.Context(), rig.manager, launchReq("t1"),
				PriorBox{SandboxID: run.SandboxID, Placement: run.Placement, Harness: run.Harness})
		},
		"a launch given up": func(t *testing.T, rig *coordRig, run PendingRun, _ *syncBuffer) bool {
			req := launchReq("t1")
			req.Spec.Placement = Placement(run.Placement)
			return rig.coordinator.killLaunched(t.Context(), rig.manager, req, run.SandboxID)
		},
		"the host's sweep": func(t *testing.T, rig *coordRig, run PendingRun, logs *syncBuffer) bool {
			rig.waiter.reclaimHostBox(t.Context(), rig.manager,
				HostBox{SandboxID: run.SandboxID, TurnID: "t1", Placement: Placement(run.Placement)}, PendingRun{}, false)
			return strings.Contains(logs.String(), "sandbox_host_box_reclaimed")
		},
		"a pause past its time": func(t *testing.T, rig *coordRig, _ PendingRun, logs *syncBuffer) bool {
			rig.park("t1")
			rig.now = rig.now.Add(DefaultPauseTTL + time.Second)
			rig.waiter.reapOne(t.Context(), rig.manager, rig.get("t1"))
			if !strings.Contains(logs.String(), "sandbox_pause_ttl_reaped") {
				t.Fatalf("the premise: the pause was reaped: %s", logs)
			}
			return strings.Contains(logs.String(), "box_killed=true")
		},
	} {
		for kind, tc := range map[string]struct {
			err  error
			over bool
		}{"files left": {errFilesLeft, true}, "the kill refused": {stuck, false}} {
			t.Run(name+", "+kind, func(t *testing.T) {
				logs := captureLogs(t)
				rig := newCoordRig(t)
				run := rig.launch("t1")
				rig.provider.KillErr = tc.err
				if got := over(t, rig, run, logs); got != tc.over {
					t.Errorf("the box is over: %v, want %v", got, tc.over)
				}
				if said := strings.Contains(logs.String(), "sandbox_box_files_left"); said != tc.over {
					t.Errorf("the files left are said: %v, want %v: %s", said, tc.over, logs)
				}
			})
		}
	}
}

// AN EVICTED BOX THAT LEFT FILES WAITS FOR NO TURN: its home is half deleted, so
// its record says evicted, as its next turn is told, and no pass evicts it again.
// One whose kill was refused is whole, and waits on.
//
// Mutation: keep its record for another try, and this goes red.
func TestAnEvictedBoxThatLeftFilesWaitsForNoTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err   error
		waits bool
	}{"files left": {errFilesLeft, false}, "the kill refused": {errRefusedCall, true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
				provider.KillErr = tc.err
				evict(t, rig)
				evict(t, rig)
				r, held := store.record(kept.Box)
				if !held || r.waiting() != tc.waits || !tc.waits && r.Gone != executorkeep.BoxEvicted {
					t.Errorf("the box's record = %+v, %v; want it waiting %v", r, held, tc.waits)
				}
				tries := 0
				for _, id := range provider.KilledIDs() {
					if id == kept.Box {
						tries++
					}
				}
				if want := map[bool]int{false: 1, true: 2}[tc.waits]; tries != want {
					t.Errorf("two evictions killed the box %d times, want %d", tries, want)
				}
			})
		})
	}
}
