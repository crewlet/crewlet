package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A CLOSED BOX is a container for one command of the engine's own, where an agent's
// ([containerBox]) is one for its work: no network, no capability, nothing of the
// host in it, an image it cannot write, and files that are its memory. It is made
// for that command and gone with it, so nothing is left to pause, to come back to
// or to sweep. Everything goes in and comes out over the command's own streams,
// which end with the engine, and with them a command that reads its stdin.

// ErrImageAbsent is a closed box whose image this machine does not hold. It is not
// fetched for one: somebody is waiting for the command ([Local.FetchImage]).
var ErrImageAbsent = errors.New("its image is not on this machine")

// ClosedSpec is what a closed box is given.
type ClosedSpec struct {
	// Dirs are the directories that it may write beside its /tmp, each empty.
	Dirs []string
	// FilesBytes bounds what each of those holds, and MemoryBytes what the box
	// takes in all, its files among it.
	FilesBytes, MemoryBytes int64
}

// check refuses a closed box for argv that would run nothing, or without a bound.
func (s ClosedSpec) check(argv []string) error {
	if len(argv) == 0 || s.FilesBytes <= 0 || s.MemoryBytes <= 0 {
		return fmt.Errorf("sandbox: a closed box needs a command and a bound on its files and its memory, "+
			"not %d words, %d bytes and %d bytes", len(argv), s.FilesBytes, s.MemoryBytes)
	}
	return nil
}

// closedExit is a closed box's command that exited code, other than 0.
func closedExit(code int) error {
	return fmt.Errorf("sandbox: the command of a closed box ended with exit status %d", code)
}

const (
	// closedPrefix names every closed box, apart from the agents' boxes, which a
	// sweep finds by [ContainerPrefix].
	closedPrefix = "crewlet-closed-"

	// closedProcesses is how many processes and threads a closed box may have. A
	// harness and what its model's commands start take a few hundred, and a command
	// that starts itself for ever would take all of a machine's.
	closedProcesses = 1024

	// closedAsk bounds the question about its image, a few milliseconds' work:
	// somebody is waiting for the command, and an answer without a box is quicker
	// than a runtime that hangs.
	closedAsk = 10 * time.Second

	// closedLeave is how long a closed box has to end by itself once ctx has: its
	// command's end and its removal are a fraction of a second on a machine with any
	// time to spare. closedRemoval bounds its removal by name after that.
	closedLeave   = 5 * time.Second
	closedRemoval = 15 * time.Second

	// runtimeRefused is what `run` exits with where the runtime failed, before any
	// command of the box's.
	runtimeRefused = 125
)

// RunClosed runs argv in a closed box of its own from the backend's image, and
// returns once the box is gone. An error is a command that never ran or exited other
// than 0. ctx's end ends the box and is then the error: the caller ends stdin with
// it, which a command that reads it heeds, and a box still there after [closedLeave]
// is removed.
func (l *Local) RunClosed(ctx context.Context, spec ClosedSpec, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if l.opts.Placement != Container {
		return localErrorf("a closed box is a container, and these boxes are %q", l.opts.Placement)
	}
	if err := spec.check(argv); err != nil {
		return err
	}
	volumes, err := l.closedImage(ctx)
	if err != nil {
		return err
	}
	var id [8]byte
	_, _ = rand.Read(id[:]) // never fails on the platforms this builds for
	name := closedPrefix + hex.EncodeToString(id[:])

	// THE BOX ENDS FIRST AND ITS CLIENT WITH IT. A runtime whose client is killed
	// while it makes a box may make it all the same, once a removal has found none.
	client, kill := context.WithCancel(context.WithoutCancel(ctx))
	defer kill()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(closedLeave, kill) })()
	cmd := l.cli.command(0, l.closedArgv(name, spec, volumes, argv)...)
	cmd.stdin = stdin
	out, said := &lastingWriter{w: stdout}, &lastingWriter{w: stderr}
	state, err := hostProc(client, cmd, out, said)
	if state == nil || !state.Exited() {
		// Nor is the end of a client that was killed the box's, which the runtime
		// runs.
		l.endClosed(context.WithoutCancel(ctx), name)
	}
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case state == nil, state.Success():
		return errors.Join(err, out.err, said.err)
	case state.ExitCode() == runtimeRefused:
		// Why is on the stderr that the caller reads.
		return localRefusedf(WhyConfiguration, "the container runtime would not start a closed box from image %q", l.opts.Image)
	}
	code, _ := hostExit(state, "")
	return closedExit(code)
}

// FetchImage has this machine hold the backend's image, for the closed boxes to come:
// a pull where it holds none, which takes as long as the image is large.
func (l *Local) FetchImage(ctx context.Context) error {
	_, err := l.imageID(ctx)
	return err
}

// lastingWriter is a caller's writer that a box's client can write to until the box is
// gone. TOLD THAT NOBODY READS, a client dies of its next word, and leaves the box to
// end after its caller took it to be over.
type lastingWriter struct {
	w io.Writer
	// err is why the caller's took no more.
	err error
}

func (l *lastingWriter) Write(p []byte) (int, error) {
	if l.err == nil {
		_, l.err = l.w.Write(p)
	}
	return len(p), nil
}

// closedImage is the directories that the backend's image declares as volumes, and
// [ErrImageAbsent] where this machine does not hold it.
func (l *Local) closedImage(ctx context.Context) (volumes []string, err error) {
	res, err := runHost(ctx, l.cli.command(closedAsk, "image", "inspect", "--format", "{{json .Config.Volumes}}", l.opts.Image))
	said := strings.ToLower(res.Stderr)
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case err == nil && res.ExitCode == 0:
		var declared map[string]struct{}
		err = json.Unmarshal([]byte(res.Stdout), &declared)
		volumes = slices.Sorted(maps.Keys(declared))
	case err == nil && (strings.Contains(said, "no such image") || strings.Contains(said, "image not known")): // Docker's words, and Podman's
		err = ErrImageAbsent
	case err == nil:
		err = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		return nil, Because(WhyProviderUnavailable, fmt.Errorf("sandbox: a closed box from image %q: %w", l.opts.Image, err))
	}
	return volumes, nil
}

// closedArgv is the runtime's command line for one closed box, from an image that
// declares volumes.
func (l *Local) closedArgv(name string, spec ClosedSpec, volumes, argv []string) []string {
	user, memory := strconv.Itoa(KubeBoxUser), strconv.FormatInt(spec.MemoryBytes, 10)
	run := []string{
		"run", "--rm", "--interactive", "--name", name,
		"--network", "none", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only",
		// NOBODY OF THIS MACHINE'S, where an agent's box is its engine's user, whose
		// files it shares: this one shares none.
		"--user", user + ":" + user,
		// NOT KEPT ANYWHERE: what the command says on stdout is its caller's, and a
		// runtime logs it, to its disk or to wherever this machine's logs go.
		"--log-driver", "none",
		"--pull", "never", "--init",
		"--pids-limit", strconv.Itoa(closedProcesses),
		// Both alike is no swap, which would be a disk's.
		"--memory", memory, "--memory-swap", memory,
		"--workdir", "/tmp",
	}
	own := append([]string{"/tmp"}, spec.Dirs...)
	for _, dir := range volumes {
		// NOT A VOLUME, which is a directory on this machine's disk that the box may
		// fill, and which Docker makes read-only only where it has a name. What the
		// image holds there, Podman copies into it and Docker leaves out.
		if dir = path.Clean(dir); !slices.Contains(own, dir) {
			own = append(own, dir)
		}
	}
	for _, dir := range own {
		// Programs run from it: one of them is how the box is driven.
		run = append(run, "--tmpfs", dir+":rw,exec,nosuid,nodev,mode=1777,size="+strconv.FormatInt(spec.FilesBytes, 10))
	}
	if score, ok := boxOOMScore(); ok {
		run = append(run, "--oom-score-adj", strconv.Itoa(score))
	}
	// LAST, as in an agent's box, so the operator's word on these is the last.
	run = append(run, machinesRunArgs(l.opts.RunArgs)...)
	// Its command is the entrypoint: an image's own may be anything.
	return append(append(run, "--entrypoint", argv[0], l.opts.Image), argv[1:]...)
}

// machinesArgs are the run_args that say how this machine runs a container.
var machinesArgs = []string{"--runtime", "--platform", "--user", "-u", "--cgroup-parent", "--cpus", "--cpuset-cpus"}

// machinesRunArgs is what a closed box takes of an operator's run_args: how this
// machine runs a container, and NOTHING THAT GIVES ONE ANYTHING, a mount, a device,
// a variable or a network. Those were given to the agents, and what an agent may see
// is not everybody's who asks the engine a question.
func machinesRunArgs(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		name, _, whole := strings.Cut(args[i], "=")
		if !slices.Contains(machinesArgs, name) {
			continue
		}
		out = append(out, args[i])
		if !whole && i+1 < len(args) {
			i++
			out = append(out, args[i])
		}
	}
	return out
}

// endClosed removes a closed box whose client is gone, and says so where it cannot:
// nothing else ends it but its own command.
func (l *Local) endClosed(ctx context.Context, name string) {
	res, err := runHost(ctx, l.cli.command(closedRemoval, "rm", "--force", "--volumes", name))
	said := strings.ToLower(res.Stderr)
	// The other words are Docker's of a box that has ended, and that it is removing.
	if err == nil && res.ExitCode != 0 && !strings.Contains(said, "no such container") && !strings.Contains(said, "already in progress") {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		localLog.WarnContext(ctx, "local_sandbox_closed_box_left", "container", name, "error", err.Error())
	}
}
