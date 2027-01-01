package executor_test

import (
	"cmp"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// homeBackend makes a box of one sandbox backend for a case that launches in
// it, its home a directory of this host the case plants files in.
type homeBackend struct {
	name string
	box  func(t *testing.T) sandbox.Sandbox
}

// homeBackends is a real box of every backend. Called before the test's
// t.Parallel: the container backend looks its runtime up on PATH once, as it
// is made ([containerBackend]).
func homeBackends(t *testing.T) []homeBackend {
	t.Helper()
	return []homeBackend{{"direct", directHomeBox}, {"container", containerBackend(t)}, {"kubernetes", kubeHomeBox}}
}

// shortDir is a directory removed with the test, of a name short enough for a
// socket below it: t.TempDir's holds the test's name, past the 107 bytes a
// unix socket's path holds.
func shortDir(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "home") //nolint:usetesting // see above
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// closedWith closes box as the test ends, under a context that outlives it.
func closedWith(t *testing.T, box sandbox.Sandbox) {
	t.Helper()
	t.Cleanup(func() {
		if err := box.Close(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("closing the box: %v", err)
		}
	})
}

func directHomeBox(t *testing.T) sandbox.Sandbox {
	t.Helper()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: shortDir(t)})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	closedWith(t, box)
	return box
}

// standInRuntimeDir names, to [standInRuntime], the directory it keeps each
// container's home in, and standInContainer marks a container's processes.
const (
	standInRuntimeDir = "CREWLET_TEST_RUNTIME"
	standInContainer  = "CREWLET_TEST_CONTAINER"
)

// hostSide and boxSide are what a container's or a pod's commands see apart
// from this host: a path naming the first reads, in the box, below the second.
const (
	hostSide = "/host-side/"
	boxSide  = "/box-side/"
)

// standInRuntime is a container runtime's CLI that runs each container's
// processes on this host: a `run` records where its home is mounted from, an
// `exec` runs its command with the box's home spelled as that directory and
// [hostSide] as [boxSide], its input handed on only under -i as a runtime hands
// it, and an `rm` ends every process the container's execs started.
const standInRuntime = `#!/bin/sh
verb=$1; shift
case $verb in
run)
	while [ $# -gt 0 ]; do
		case $1 in
		--name) name=$2; shift 2 ;;
		-v) from=${2%:` + sandbox.DefaultHome + `}; shift 2 ;;
		*) shift ;;
		esac
	done
	printf '%s\n' "$from" > "$` + standInRuntimeDir + `/$name" ;;
ps) for c in "$` + standInRuntimeDir + `"/*; do [ ! -f "$c" ] || printf '%s\trunning\n' "${c##*/}"; done ;;
rm)
	[ "$1" != -f ] || shift
	for p in $(grep -lzx -- "` + standInContainer + `=$1" /proc/[0-9]*/environ 2> /dev/null); do
		p=${p#/proc/}; kill -KILL "${p%/environ}" 2> /dev/null
	done
	rm -f -- "$` + standInRuntimeDir + `/$1" ;;
exec)
	in= cwd=` + sandbox.DefaultHome + `
	while :; do
		case $1 in
		-i) in=1; shift ;;
		-w) cwd=$2; shift 2 ;;
		*) break ;;
		esac
	done
	read -r HOME < "$` + standInRuntimeDir + `/$1" || exit 125
	export HOME ` + standInContainer + `="$1"
	shift
	move() { printf '%s\n' "$1" | sed 's|` + sandbox.DefaultHome + `|'"$HOME"'|g;s|` + hostSide + `|` + boxSide + `|g'; }
	cwd=$(move "$cwd")
	unset ` + standInRuntimeDir + `
	mkdir -p -- "$cwd" && cd -- "$cwd" || exit 126
	[ -n "$in" ] || exec < /dev/null
	case $3 in *'eval "$crewlet_s"') # a frame, its command an argument after it or the end of its script
		frame=$(printf '%s\n' "$3" | sed 's/eval "$crewlet_s"/eval "$(move "$crewlet_s")"/')
		exec /bin/sh -c 'move() { printf "%s\n" "$1" | LC_ALL=C sed "s|` + sandbox.DefaultHome +
	`|$HOME|g;s|` + hostSide + `|` + boxSide + `|g"; }; '"$frame" sh "$(move "$5")" ;;
	esac
	exec /bin/sh -c "$(move "$3")" ;;
esac
`

// containerBackend makes container boxes on [standInRuntime]: the backend's
// own boxes, their files on the host side of the mount and their commands the
// argv it hands a runtime. THE RUNTIME IS FOUND ON PATH as the backend is
// made, so PATH names the stand-in's directory for that call alone, before the
// caller's t.Parallel, while no other test runs. t.Setenv would keep the
// caller from running in parallel at all.
func containerBackend(t *testing.T) func(t *testing.T) sandbox.Sandbox {
	t.Helper()
	return containerBackendIn(t, t.TempDir())
}

// containerBackendIn is [containerBackend] whose stand-in keeps each container's home in
// homes, by the container's name: with that file gone, it runs no exec in the container.
func containerBackendIn(t *testing.T, homes string) func(t *testing.T) sandbox.Sandbox {
	t.Helper()
	bin, path := t.TempDir(), os.Getenv("PATH")
	writeStandIn(t, filepath.Join(bin, "docker"), standInRuntime)
	if err := os.Setenv("PATH", bin+string(os.PathListSeparator)+path); err != nil { //nolint:usetesting // see above
		t.Fatal(err)
	}
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Container, StateDir: shortDir(t),
		Image: "registry.example/box", Runtime: "docker", RuntimeEnv: map[string]string{standInRuntimeDir: homes}})
	if restored := os.Setenv("PATH", path); restored != nil { //nolint:usetesting // see above
		t.Fatal(restored)
	}
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	return func(t *testing.T) sandbox.Sandbox {
		t.Helper()
		box, err := local.Create(t.Context(), sandbox.Spec{})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		closedWith(t, box)
		home, err := os.ReadFile(filepath.Join(homes, sandbox.ContainerPrefix+box.ID()))
		if err != nil {
			t.Fatalf("the stand-in runtime recorded no home: %v", err)
		}
		return hostHomed{homeBox: asHomeBox(box), home: strings.TrimSpace(string(home)), tmp: shortDir(t)}
	}
}

// shortTemp is a test whose TempDir is a [shortDir].
type shortTemp struct{ testing.TB }

func (s shortTemp) TempDir() string { return shortDir(s.TB) }

// kubeHomeBox is a kubernetes box of a stand-in cluster whose pod runs each
// exec's real shell ([kubetest]).
func kubeHomeBox(t *testing.T) sandbox.Sandbox {
	t.Helper()
	cluster := kubetest.New(shortTemp{t})
	cluster.Moves = []string{hostSide, boxSide}
	cluster.OnPod = func(pod corev1.Pod) { cluster.Ready(pod.Name) }
	boxes, err := sandbox.NewKubeBoxes(sandbox.KubeBoxesOptions{
		Namespace: "acme-box", Image: "registry.example/box@sha256:" + strings.Repeat("a", 64),
		DefaultSize: sandbox.KubeSize{CPUMillicores: 500, MemoryMiB: 1024},
		Ceiling:     sandbox.KubeSize{CPUMillicores: 2000, MemoryMiB: 4096}, MaxRunSeconds: 3600,
		Owner: "f1eet/node-1", HostGrace: time.Minute, API: cluster.API(), Uses: memory.NewFleet(),
	})
	if err != nil {
		t.Fatalf("NewKubeBoxes: %v", err)
	}
	box, err := boxes.Create(t.Context(), sandbox.Spec{Placement: sandbox.Kubernetes, TurnID: "turn-1"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	closedWith(t, box)
	return hostHomed{homeBox: asHomeBox(box), home: cluster.Home(box.ID()), tmp: shortDir(t)}
}

// hostHomed is a container's or a pod's box whose stand-in runs its commands
// on this host, spelling its home as the host directory it is. A stand-in
// moves the box's home in a command, never in a file the engine writes, so a
// launch's script would name a home that is not there; here every path a
// runner spells is the host's, and each handed to the box is its own again.
// Its commands get tmp for /tmp, which every box here would share. Where spelled
// is set, a runner spells the home as that other host directory, whose files
// are this host's own and never the box's ([hostHomed.apart]).
type hostHomed struct {
	homeBox
	home, tmp, spelled string
}

func (b hostHomed) Home() string { return cmp.Or(b.spelled, b.home) }

// apart is b with its home spelled as decoy, so a read made on this host in
// place of the box's finds decoy's file, not the box's.
func (b hostHomed) apart(decoy string) hostHomed {
	b.spelled = decoy
	return b
}

// in is p as the box spells it.
func (b hostHomed) in(p string) string {
	if rest, ok := strings.CutPrefix(p, b.Home()); ok && (rest == "" || rest[0] == '/') {
		return sandbox.DefaultHome + rest
	}
	return p
}

func (b hostHomed) at(cmd string, opts sandbox.ExecOptions) (string, sandbox.ExecOptions) {
	opts.Cwd = b.in(opts.Cwd)
	if b.spelled != "" {
		cmd = strings.ReplaceAll(cmd, b.spelled, b.home)
		env := make(map[string]string, len(opts.Env))
		for k, v := range opts.Env {
			env[k] = strings.ReplaceAll(v, b.spelled, b.home)
		}
		opts.Env = env
	}
	return "export TMPDIR=" + shellword.Quote(b.tmp) + "\n" + cmd, opts
}

func (b hostHomed) Exec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	cmd, opts = b.at(cmd, opts)
	return b.homeBox.Exec(ctx, cmd, opts)
}

func (b hostHomed) StartBackground(ctx context.Context, cmd string, opts sandbox.ExecOptions) (string, error) {
	cmd, opts = b.at(cmd, opts)
	return b.homeBox.StartBackground(ctx, cmd, opts)
}

func (b hostHomed) WriteFile(ctx context.Context, p string, content []byte) error {
	return b.homeBox.WriteFile(ctx, b.in(p), content)
}

func (b hostHomed) WriteStream(ctx context.Context, p string, content io.Reader) error {
	return b.homeBox.WriteStream(ctx, b.in(p), content)
}

func (b hostHomed) ReplaceFileStaged(ctx context.Context, p string, content []byte, stage string) error {
	return b.homeBox.ReplaceFileStaged(ctx, b.in(p), content, b.in(stage))
}

func (b hostHomed) WriteFileStaged(ctx context.Context, p string, content []byte, stage string) error {
	return b.homeBox.WriteFileStaged(ctx, b.in(p), content, b.in(stage))
}

func (b hostHomed) WriteStreamStaged(ctx context.Context, p string, content io.Reader, stage string) error {
	return b.homeBox.WriteStreamStaged(ctx, b.in(p), content, b.in(stage))
}

func (b hostHomed) ReadFile(ctx context.Context, p string) ([]byte, error) {
	return b.homeBox.ReadFile(ctx, b.in(p))
}

func (b hostHomed) OpenWhole(ctx context.Context, p string) (io.ReadCloser, int64, error) {
	return b.homeBox.OpenWhole(ctx, b.in(p))
}

func (b hostHomed) OpenFile(ctx context.Context, p string) (io.ReadCloser, error) {
	return b.homeBox.OpenFile(ctx, b.in(p))
}

func (b hostHomed) ReadTail(ctx context.Context, p string, n int) (sandbox.FileTail, error) {
	return b.homeBox.ReadTail(ctx, b.in(p), n)
}

func (b hostHomed) OpenTail(ctx context.Context, p string, n int64) (io.ReadCloser, int64, error) {
	return b.homeBox.OpenTail(ctx, b.in(p), n)
}

func (b hostHomed) OpenRange(ctx context.Context, p string, off, n int64) (io.ReadCloser, int64, error) {
	return b.homeBox.OpenRange(ctx, b.in(p), off, n)
}
