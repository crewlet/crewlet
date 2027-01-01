package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/hostbox"
)

// NewContainerBoxAt is a container box rooted at root, for the file contract
// suite: a container box reads and writes on the HOST side of its bind mount,
// so its contract is certified without a runtime, and nothing it reaches runs
// a command. It returns the box and its home (what the mount carries, not root,
// which also holds the engine's records), made as Create makes it, since every
// access to the box goes through it.
func NewContainerBoxAt(root string) (Sandbox, string) {
	layout := boxLayout{id: "contract", root: root}
	if err := os.MkdirAll(layout.home(), hostbox.DirMode); err != nil {
		panic(fmt.Sprintf("NewContainerBoxAt: %v", err))
	}
	return &containerBox{layout: layout, cli: containerCLI{path: "docker"}, container: "contract"}, layout.home()
}

// NewContainerBoxOnHost is [NewContainerBoxAt] with a runtime that runs each
// `exec` on this host ([containerOnHost]), so the box's execs, its home files'
// resolution and its scripts beyond the home run as a container's do, from
// the argv the box builds, with no runtime installed.
func NewContainerBoxOnHost(t *testing.T, root string) (Sandbox, string) {
	t.Helper()
	box, home := NewContainerBoxAt(root)
	if strings.ContainsAny(home, "|&\\\n") {
		t.Fatalf("the box's host home %q holds a character sed's replacement reads as its own", home)
	}
	runtime := filepath.Join(t.TempDir(), "docker")
	writeExecutable(t, runtime, containerOnHost(home))
	box.(*containerBox).cli.path = runtime
	return box, home
}

// Frames is what a command's exec in a container or a pod runs, one of the two.
var Frames = []string{frameAll, frameLines}

// containerOnHost is a stand-in runtime whose `exec` runs its command in this
// host's /bin/sh, with the box's home spelled as home, the mount's host side,
// in the command, its directory and the script its frame reads ([framed]),
// as kubetest's pods run theirs; its stdin is handed on only under -i, as a
// runtime hands it.
func containerOnHost(home string) string {
	return `#!/bin/sh
[ "$1" = exec ] || exit 0
shift
in= cwd=` + DefaultHome + `
while :; do
	case $1 in
	-i) in=1; shift ;;
	-w) cwd=$2; shift 2 ;;
	*) break ;;
	esac
done
shift
move() { printf '%s\n' "$1" | sed 's|` + DefaultHome + `|` + home + `|g'; }
cwd=$(move "$cwd")
mkdir -p -- "$cwd" && cd -- "$cwd" || exit 126
[ -n "$in" ] || exec < /dev/null
case $3 in *'eval "$crewlet_s"') # a frame, its command an argument after it or the end of its script
	frame=$(printf '%s\n' "$3" | sed 's/eval "$crewlet_s"/eval "$(move "$crewlet_s")"/')
	exec /bin/sh -c 'move() { printf "%s\n" "$1" | LC_ALL=C sed "s|` + DefaultHome + `|` + home + `|g"; }; '"$frame" sh "$(move "$5")" ;;
esac
exec /bin/sh -c "$(move "$3")"
`
}

// WriteExecutable is [writeExecutable] for the stubs the external suite's
// shell runs (setuprecipe_test.go, clone_test.go): they share this binary and
// its forks, and TestEveryExecutableThisSuiteWritesIsWrittenUnderTheForkLock
// holds every executable write of either suite to the one writer.
func WriteExecutable(t *testing.T, path, script string) {
	t.Helper()
	writeExecutable(t, path, script)
}

// CapReads caps a local box's whole reads at n bytes, so the file contract
// suite certifies the refusal one byte past the cap and the whole read at it
// (the same branch at any cap) without two 32 MiB files per backend.
// [FakeSandbox.CapReads] is exported because suites outside this package need it.
func CapReads(box Sandbox, n int) Sandbox {
	switch b := box.(type) {
	case *directBox:
		b.readCap = n
	case *containerBox:
		b.readCap = n
	case *kubeBox:
		b.readCap = n
	default:
		panic(fmt.Sprintf("CapReads: %T is not a local or kubernetes box", box))
	}
	return box
}

// ObserveCredentialWrites hands every login write-back l's boxes make the
// observer steps ([hostbox.CredentialSteps]), for the kill matrix's writer
// (writebackwriter_test.go): set before l makes a box, which takes it with its
// layout.
func ObserveCredentialWrites(l *Local, steps hostbox.CredentialSteps) { l.credentialSteps = steps }

// ReadLimit is the most box reads whole.
func ReadLimit(box Sandbox) int {
	switch b := box.(type) {
	case *directBox:
		return readLimit(b.readCap)
	case *containerBox:
		return readLimit(b.readCap)
	case *kubeBox:
		return readLimit(b.readCap)
	case *FakeSandbox:
		return b.ReadCap()
	}
	panic(fmt.Sprintf("ReadLimit: %T reads by no cap this package holds", box))
}

// KeyActivated is the activation stamp of the revision k's setup key was made
// under, as its cell recorded it.
func (k KeptBox) KeyActivated() int64 { return k.activated }

// ClaimName is the claim k's home is on, as its cell listed it.
func (k KeptBox) ClaimName() string { return k.claim }

// TookBox is whether records hold box's own record as turn's take left it.
func TookBox(records []KeptBox, turn, box string) bool {
	_, took := tookBox(records, turn, box)
	return took
}

// LaterBuild reports whether err is a write refused over a later build's record.
func LaterBuild(err error) bool { return errors.Is(err, errLaterBuild) }

// WaitKubeHomesWithin sets a kept home's waits: a take's, a new claim's
// provisioning and its look, and the sweep's for an orphaned claim.
func WaitKubeHomesWithin(k *KubeBoxes, take, provision, look, orphan time.Duration) {
	k.homeWaits = kubeHomeWaits{take: take, provision: provision, look: look, orphan: orphan, took: k.homeWaits.took}
}

// RetryKubeTooksEvery has k's teardowns write a taken home that often, as many
// times as they do.
func RetryKubeTooksEvery(k *KubeBoxes, every time.Duration) { k.homeWaits.took = every }

// KubeTookTries is how often one end of a taker's box or take tries to write it.
const KubeTookTries = int(kubeTookBudget / kubeTookRetry)

// KubeRoom is what k's namespace has left of each of [podThings], what the next box of a
// seat takes of it whose last ones used used at most, and the turns whose box it lists,
// where claimed asks for them ([KubeBoxes.podRoom]).
func KubeRoom(ctx context.Context, k *KubeBoxes, used coord.BoxUse, claimed bool) (left, next [5]int64,
	made []string, err error) {
	room, err := k.podRoom(ctx, claimed)
	return room.left, room.next(used), slices.Sorted(maps.Keys(room.made)), err
}

// CaptureLogs is [captureLogs] for a case outside the package.
var CaptureLogs = captureLogs
