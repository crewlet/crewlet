//go:build unix

package sandbox

import (
	"bufio"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/shellword"
)

// buildRuntime is a stand-in container runtime over the boxes of one root, whose
// containers are the files of its containers directory. Every box's mount is
// shared, `rm` is refused while its refuse file is there, a listing fails while its
// silent file is and is counted in its listings file, and the setup step
// buildStep fails while its fails file is. While held ([buildRuntime.hold]) a
// `run`, that step and an `rm` each wait to be let on.
type buildRuntime struct{ dir, path string }

// buildStep is the setup of the cases' cached home.
var buildStep = []SetupStep{{Name: "tools", Commands: []string{"build-the-tools"}}}

// respelt is that runtime's settings with its own default address written out.
var respelt = map[string]string{"DOCKER_HOST": "unix:///var/run/docker.sock"}

func newBuildRuntime(t *testing.T, name, root string) buildRuntime {
	t.Helper()
	r := buildRuntime{dir: t.TempDir()}
	r.path = filepath.Join(r.dir, name)
	if err := os.Mkdir(filepath.Join(r.dir, "containers"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, r.path, `#!/bin/sh
d=`+shellword.Quote(r.dir)+`
hold() {
	[ -p "$d/at" ] || return 0
	echo "$1" > "$d/at"
	read -r _ < "$d/on"
}
case "$1" in
image) echo sha256:feedface ;;
run) hold run; : > "$d/containers/$4" ;;
rm)
	hold rm
	[ -e "$d/refuse" ] && { echo "Error response from daemon: device or resource busy" >&2; exit 1; }
	rm -f "$d/containers/$3" ;;
ps)
	echo ps >> "$d/listings"
	[ -e "$d/silent" ] && { echo "Cannot connect to the Docker daemon" >&2; exit 1; }
	for c in "$d"/containers/*; do
		[ -e "$c" ] || continue
		case "$*" in *State*) printf '%s\trunning\n' "${c##*/}" ;; *) echo "${c##*/}" ;; esac
	done ;;
exec)
	for box in `+shellword.Quote(filepath.Join(root, "boxes"))+`/*; do
		case "$*" in *"${box##*/}"*) break ;; esac
	done
	if [ -e "$box/home/.crewlet/mount-probe" ]; then
		cat "$box/home/.crewlet/mount-probe"
		mkdir -p "$box/home/.crewlet/mount-probe.d"
		exit 0
	fi
	case "$*" in *build-the-tools*) hold step; [ ! -e "$d/fails" ]; exit ;; esac ;;
esac
exit 0
`)
	return r
}

// cell is a container backend driving r over root, as an engine started with
// declared for its runtime makes one.
func (r buildRuntime) cell(root string, declared map[string]string) *Local {
	return &Local{opts: LocalOptions{Placement: Container, Image: "img"}, root: root,
		cli: containerCLI{path: r.path, declared: declared}}
}

// having makes r's file name, and lacking removes it.
func (r buildRuntime) having(t *testing.T, name string) {
	t.Helper()
	writeFile(t, filepath.Join(r.dir, name), "")
}

func (r buildRuntime) lacking(t *testing.T, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(r.dir, name)); err != nil {
		t.Fatal(err)
	}
}

// holds reports whether r still has layout's container.
func (r buildRuntime) holds(layout boxLayout) bool {
	_, err := os.Stat(filepath.Join(r.dir, "containers", ContainerPrefix+layout.id))
	return err == nil
}

// listings is how often r was asked for its containers.
func (r buildRuntime) listings(t *testing.T) int {
	t.Helper()
	asked, err := os.ReadFile(filepath.Join(r.dir, "listings"))
	if err != nil && !absent(err) {
		t.Fatal(err)
	}
	return strings.Count(string(asked), "\n")
}

// hold makes r wait at each step of a build: at tells the step it waits at, and
// on lets it go on.
func (r buildRuntime) hold(t *testing.T) (at <-chan string, on func()) {
	t.Helper()
	for _, pipe := range []string{"at", "on"} {
		if err := syscall.Mkfifo(filepath.Join(r.dir, pipe), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Each open both ways throughout, so neither waits for a step nor ends after one. A
	// writer per step would let the next step on too, by its end, while it is not closed yet.
	open := func(name string) *os.File {
		pipe, err := os.OpenFile(filepath.Join(r.dir, name), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pipe.Close() })
		return pipe
	}
	pipe, letOn := open("at"), open("on")
	steps := make(chan string)
	go func() {
		for lines := bufio.NewScanner(pipe); lines.Scan(); {
			select {
			case steps <- lines.Text():
			case <-t.Context().Done():
				return
			}
		}
	}()
	return steps, func() {
		if _, err := letOn.WriteString("\n"); err != nil {
			t.Error(err)
		}
	}
}

// boxesUnder is every box under root.
func boxesUnder(t *testing.T, l *Local) []boxLayout {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(l.root, "boxes"))
	if err != nil {
		t.Fatal(err)
	}
	var out []boxLayout
	for _, e := range entries {
		out = append(out, l.layoutOf(e.Name()))
	}
	return out
}

// leftBuild is a build box of l's and its container as a node that died in the
// middle of the build leaves them, untouched for two hours.
func leftBuild(t *testing.T, l *Local) boxLayout {
	t.Helper()
	box, err := l.create(t.Context(), Spec{Placement: Container}, createOptions{build: true})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ageBox(t, box, 2*time.Hour)
	return layoutOf(t, box)
}

// said is how many lines of logs name event and layout's box.
func said(logs *syncBuffer, event string, layout boxLayout) int {
	n := 0
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, event) && strings.Contains(line, layout.id) {
			n++
		}
	}
	return n
}

// stampedAnew ages layout's stamp, as a step that takes hours would, and waits
// for whatever holds the box at that step to stamp it again.
func stampedAnew(t *testing.T, layout boxLayout, step string) {
	t.Helper()
	old := time.Unix(1_000_000_000, 0)
	if err := os.Chtimes(layout.aliveFile(), old, old); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, func() bool { return !lastSeen(layout).Equal(old) },
		"nothing stamps the build at the "+step)
}

func gone(layout boxLayout) bool {
	_, err := os.Stat(layout.root)
	return errors.Is(err, fs.ErrNotExist)
}

// A BUILD AT WORK IS NEVER REAPED, however long one of its steps takes: its
// container's start (which may pull the image), a setup step, its container's
// removal, and the cache's copy of the home it built. In each its stamp, aged as
// a step of hours would age one nothing refreshed, is made anew, and another
// engine's reaper leaves the box. Once it ends nothing stamps it again.
//
// Mutations, each red: stamp no box as it starts; stop stamping it before its
// container's removal, or as the build hands its home back; stamp it no oftener
// than the shortest grace.
func TestABuildAtWorkIsStampedToItsEnd(t *testing.T) {
	t.Parallel()
	if 4*provisionRefresh > minReapAge {
		t.Errorf("a build is stamped every %v, which one missed stamp puts near the shortest grace, %v",
			provisionRefresh, minReapAge)
	}
	root := t.TempDir()
	runtime := newBuildRuntime(t, "docker", root)
	local, other := runtime.cell(root, nil), runtime.cell(root, nil)
	local.stampEvery = time.Millisecond
	at, on := runtime.hold(t)
	type ended struct {
		end func()
		err error
	}
	built := make(chan ended, 1)
	go func() {
		_, end, err := local.buildHome(t.Context(), nil, buildStep)
		built <- ended{end, err}
	}()
	atWork := func(step string) boxLayout {
		boxes := boxesUnder(t, local)
		if len(boxes) != 1 {
			t.Fatalf("at the %s there are %d boxes, want the build's", step, len(boxes))
		}
		stampedAnew(t, boxes[0], step)
		other.reapOrphans(t.Context(), time.Minute)
		if gone(boxes[0]) {
			t.Fatalf("the build was reaped at the %s", step)
		}
		return boxes[0]
	}
	for _, want := range []string{"run", "step", "rm"} {
		select {
		case step := <-at:
			if step != want {
				t.Fatalf("the build waits at the %s, want the %s", step, want)
			}
		case b := <-built:
			t.Fatalf("the build ended before its %s: %v", want, b.err)
		}
		if box := atWork(want); want != "run" && !runtime.holds(box) {
			t.Fatalf("at the %s the build's container is gone", want)
		}
		on()
	}
	b := <-built
	if b.err != nil {
		t.Fatalf("buildHome: %v", b.err)
	}
	if box := atWork("copy"); runtime.holds(box) {
		t.Error("the build handed its home back beside its container")
	}
	b.end()
	if left := boxesUnder(t, local); len(left) != 0 {
		t.Errorf("the ended build left %d boxes", len(left))
	}
}

// A BUILD ITS NODE DIED IN GOES WHOLE, CONTAINER FIRST, as the next engine on the
// machine makes a box: the container runs on whatever became of the build, so its
// existence keeps nothing. One whose container went already goes too, and one whose
// runtime is set up otherwise since and still lists it.
//
// Mutations, each red: record nothing on a build box; take its container for a
// sign of life; delete its directory alone; ask no runtime set up otherwise.
func TestABuildItsNodeDiedInGoesWithItsContainer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		containerGone bool
		declared      map[string]string
	}{
		"its container running":       {},
		"its container gone":          {containerGone: true},
		"its runtime's address given": {declared: respelt},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			runtime := newBuildRuntime(t, "docker", root)
			left := leftBuild(t, runtime.cell(root, nil))
			if !runtime.holds(left) {
				t.Fatal("the premise: the build has a container")
			}
			if tc.containerGone {
				runtime.lacking(t, filepath.Join("containers", ContainerPrefix+left.id))
			}

			box := mustCreate(t, runtime.cell(root, tc.declared), Spec{TurnID: "t1", Placement: Container})

			if !gone(left) || runtime.holds(left) {
				t.Errorf("the build's box gone: %v, its container kept: %v; want neither there", gone(left),
					runtime.holds(left))
			}
			if made := layoutOf(t, box); gone(made) || !runtime.holds(made) {
				t.Error("the new box went with it")
			}
		})
	}
}

// WHAT OF A LEFT BUILD STAYS IS TRIED ONCE A GRACE until it goes, however many
// launches ask: its box, record and all, while the runtime keeps its container,
// and its files alone once the container went.
//
// Mutations, each red: delete the box beside a container the runtime kept; leave
// the box as old as it was; say it reaped whatever came of it.
func TestWhatStaysOfALeftBuildIsTriedOnceAGrace(t *testing.T) {
	for name, tc := range map[string]struct {
		hold     func(t *testing.T, r buildRuntime, l *Local) (release func())
		says     string
		recorded bool
	}{
		"its container": {func(t *testing.T, r buildRuntime, _ *Local) func() {
			r.having(t, "refuse")
			return func() { r.lacking(t, "refuse") }
		}, "local_sandbox_container_kept", true},
		"its files": {func(t *testing.T, _ buildRuntime, l *Local) func() { return holdBoxes(t, l) },
			"local_sandbox_not_removed", false},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "its files" && os.Geteuid() == 0 {
				return // root is refused nothing in a directory
			}
			logs := captureLogs(t)
			root := t.TempDir()
			runtime := newBuildRuntime(t, "docker", root)
			local := runtime.cell(root, nil)
			left := leftBuild(t, local)
			release := tc.hold(t, runtime, local)
			age := func() { ageBox(t, &containerBox{layout: left}, 2*time.Hour) }
			for grace := 1; grace <= 2; grace++ {
				age()
				for range 3 {
					local.reapOrphans(t.Context(), time.Minute)
				}
				tried, reaped := said(logs, tc.says, left), said(logs, "local_sandbox_orphan_reaped", left)
				if tried != grace || reaped != 0 {
					t.Fatalf("after %d graces of three launches the build was tried %d times and said reaped %d; "+
						"want %d and 0", grace, tried, reaped, grace)
				}
				run, _, _ := recordedRun(left)
				if gone(left) || runtime.holds(left) != tc.recorded || run.Build != tc.recorded {
					t.Fatalf("after %d graces the box is gone: %v, its container kept: %v, its record %+v", grace,
						gone(left), runtime.holds(left), run)
				}
			}
			release()
			age()
			local.reapOrphans(t.Context(), time.Minute)
			if !gone(left) || runtime.holds(left) || said(logs, "local_sandbox_orphan_reaped", left) != 1 {
				t.Errorf("once it may go the box is gone: %v, its container kept: %v, said reaped %d times", gone(left),
					runtime.holds(left), said(logs, "local_sandbox_orphan_reaped", left))
			}
		})
	}
}

// A LEFT BUILD IS TAKEN BY ONE LAUNCH AT A TIME, however long the runtime takes
// over its container: another launch leaves it alone meanwhile, rather than ask
// again and say that a removal under way was refused. Nor does a launch take one
// that another took after both had listed it.
//
// Mutations, each red: stamp a build once as it is taken, or not at all; ask its
// age as the boxes are listed alone.
func TestALeftBuildIsTakenByOneLaunchAtATime(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	runtime := newBuildRuntime(t, "docker", root)
	local := runtime.cell(root, nil)
	local.stampEvery = time.Millisecond
	for range 2 {
		if _, err := local.create(t.Context(), Spec{Placement: Container}, createOptions{build: true}); err != nil {
			t.Fatalf("create: %v", err)
		}
	}
	builds := boxesUnder(t, local) // in the order a launch takes them
	for _, left := range builds {
		ageBox(t, &containerBox{layout: left}, 2*time.Hour)
	}
	at, on := runtime.hold(t)
	reap := func() <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			local.reapOrphans(t.Context(), time.Minute)
		}()
		return done
	}
	asksNoMore := func(launch <-chan struct{}, which string) {
		select {
		case <-launch:
		case step := <-at:
			t.Errorf("the %s launch asked the runtime for another %s", which, step)
			on()
			<-launch
		}
	}

	first := reap()
	if step := <-at; step != "rm" {
		t.Fatalf("the reaper asked the runtime for its %s, want its rm", step)
	}
	markSeen(builds[1]) // as another launch takes it
	stampedAnew(t, builds[0], "removal")
	asksNoMore(reap(), "second")
	on()
	asksNoMore(first, "first")
	for i, taken := range []bool{true, false} {
		if gone(builds[i]) != taken || runtime.holds(builds[i]) == taken {
			t.Errorf("build %d is gone: %v, its container kept: %v; want it gone whole: %v", i, gone(builds[i]),
				runtime.holds(builds[i]), taken)
		}
	}
}

// A BOX DELETED IS NOT MADE AGAIN BY ITS KEEPALIVE: a build's goes on while its
// box goes, where its container did not start.
//
// Mutation: have markSeen make the box's records, as its first stamp does, and
// this goes red.
func TestADeletedBoxIsNotMadeAgainByItsKeepalive(t *testing.T) {
	t.Parallel()
	local := newDirect(t)
	layout := layoutOf(t, mustCreate(t, local, Spec{}))
	discardBox(layout)
	markSeen(layout)
	if !gone(layout) {
		t.Error("the deleted box is there again")
	}
}

// ONLY THE CELL THAT CAN REMOVE A BUILD'S CONTAINER TAKES THE BUILD: the others
// under one root (this node's direct cell, another engine's over another runtime,
// or over another daemon of the same one) would find no such container, delete
// its box and leave it running with nothing to name it. Nor does its own take one
// inside its grace, or one with no record of what it was made for, whose
// container still says that it is in use.
//
// Mutations, each red: judge a build of any cell; tell runtimes apart by nothing,
// or by their name alone; take one that does not answer for its own; judge it by no
// stamp.
func TestABuildIsLeftToTheCellThatHoldsItsContainer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		sweeper func(t *testing.T, r buildRuntime, root string) *Local
		grace   time.Duration
		stays   bool // whatever its own cell does then, too
		spoil   func(t *testing.T, left boxLayout)
	}{
		"a direct cell": {sweeper: func(_ *testing.T, _ buildRuntime, root string) *Local {
			return &Local{opts: LocalOptions{Placement: Direct}, root: root}
		}},
		"another runtime": {sweeper: func(t *testing.T, _ buildRuntime, root string) *Local {
			return newBuildRuntime(t, "podman", root).cell(root, nil)
		}},
		"another daemon": {sweeper: func(t *testing.T, _ buildRuntime, root string) *Local {
			return newBuildRuntime(t, "docker", root).cell(root,
				map[string]string{"DOCKER_HOST": "unix:///run/user/1000/docker.sock"})
		}},
		"its own by another name, silent": {sweeper: func(t *testing.T, r buildRuntime, root string) *Local {
			r.having(t, "silent")
			return r.cell(root, respelt)
		}},
		"its own, inside the grace": {grace: 3 * time.Hour},
		"its own, no record on it": {stays: true, spoil: func(t *testing.T, left boxLayout) {
			if err := os.Remove(left.runFile()); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			runtime := newBuildRuntime(t, "docker", root)
			own := runtime.cell(root, nil)
			left, sweeper := leftBuild(t, own), own
			if tc.sweeper != nil {
				sweeper = tc.sweeper(t, runtime, root)
			}
			if tc.spoil != nil {
				tc.spoil(t, left)
			}

			sweeper.reapOrphans(t.Context(), tc.grace)
			if gone(left) || !runtime.holds(left) {
				t.Fatalf("the build's box is gone: %v, its container kept: %v; want both left", gone(left),
					runtime.holds(left))
			}
			own.reapOrphans(t.Context(), time.Minute)
			if gone(left) == tc.stays || runtime.holds(left) != tc.stays {
				t.Errorf("then its own cell left the box: %v, and its container: %v; want %v", !gone(left),
					runtime.holds(left), tc.stays)
			}
		})
	}
}

// A BUILD WHOSE CONTAINER THE RUNTIME KEEPS KEEPS ITS BOX, SAID, whether its
// steps ran or one failed, and the reaper takes both a grace later. The seat's
// box starts as if nothing were cached, or fails with the step.
//
// Mutations, each red: delete the box whatever became of its container; say
// nothing where a step had failed.
func TestABuildWhoseContainerStaysKeepsItsBox(t *testing.T) {
	for name, fails := range map[string]bool{"built": false, "a step failed": true} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			root := t.TempDir()
			runtime := newBuildRuntime(t, "docker", root)
			local := runtime.cell(root, nil)
			runtime.having(t, "refuse")
			if fails {
				runtime.having(t, "fails")
			}

			box, cached, err := local.CreateProvisioned(t.Context(), Spec{TurnID: "t1", Placement: Container}, buildStep)
			if _, failed := errors.AsType[*SetupError](err); failed != fails || !fails && err != nil || cached != 0 {
				t.Fatalf("CreateProvisioned = %v, %d, %v; want a step's failure: %v, and nothing cached", box, cached,
					err, fails)
			}
			boxes := boxesUnder(t, local)
			at := slices.IndexFunc(boxes, func(l boxLayout) bool {
				run, _, _ := recordedRun(l)
				return run.Build
			})
			if at < 0 || !runtime.holds(boxes[at]) {
				t.Fatalf("of %d boxes none is the build's beside its container", len(boxes))
			}
			left := boxes[at]
			if said(logs, "local_sandbox_container_kept", left) != 1 {
				t.Errorf("nothing says that the container stayed:\n%s", logs)
			}
			runtime.lacking(t, "refuse")
			ageBox(t, &containerBox{layout: left}, 2*time.Hour)
			local.reapOrphans(t.Context(), time.Minute)
			if !gone(left) || runtime.holds(left) {
				t.Errorf("a grace later its box is gone: %v, its container kept: %v", gone(left), runtime.holds(left))
			}
		})
	}
}

// A BUILD BOX IS NO RUN'S AND NO CHECK'S: neither of their reclaimers lists it,
// nor takes its record for a broken one, and what it uses is told as nobody's.
//
// Mutations, each red: hold a record naming a build for one that cannot be used;
// tell its use as a box's.
func TestABuildBoxIsNoRunsAndNoChecks(t *testing.T) {
	logs := captureLogs(t)
	root := t.TempDir()
	runtime := newBuildRuntime(t, "docker", root)
	local := runtime.cell(root, nil)
	leftBuild(t, local)
	manager, err := NewManager(ManagerOptions{
		Providers: map[Placement]Provider{Container: local},
		Runners:   map[string]Runner{"claude-code": NewFakeRunner("claude-code")},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	runs, err := local.RunBoxes(t.Context())
	if err != nil || len(runs) != 0 {
		t.Errorf("RunBoxes = %+v, %v; want none", runs, err)
	}
	checks, err := local.CheckBoxes(t.Context())
	if err != nil || len(checks) != 0 {
		t.Errorf("CheckBoxes = %+v, %v; want none", checks, err)
	}
	if _, uses, _ := MachineUse(t.Context(), manager); uses == nil || len(uses) != 0 {
		t.Errorf("MachineUse tells the boxes %+v, want none", uses)
	}
	if strings.Contains(logs.String(), "local_sandbox_run_unreadable") {
		t.Errorf("a build's record was said to be broken:\n%s", logs)
	}
}
