package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/sandbox/homecache"
)

// A box kept after its turn, the local cells' half (ADR-0204; keptbox.go is the
// coordinator's): a container is stopped with its writable layer and home, a
// direct box's job ended and its directory kept, both scrubbed of every file
// the engine wrote from a credential first; and a next turn's launch takes it
// back, its logins written again. Neither is this backend's decision: the
// coordinator decides which box is kept and which launch takes it.

// setupRecord is the box's record of the setup key it was made under
// ([Local.SetupKey]), in its records beside its run.
const setupRecord = "setup"

// keptStopGrace is how long a kept container's processes get to end at its
// stop before the runtime kills them: its job is already over (the box is kept
// only at its turn's settled end) and its PID 1 is `sleep infinity` under
// `--init`, which ends at the signal, so ten seconds, the runtimes' own default,
// only bounds a process the job left behind.
const keptStopGrace = 10

// KeptFacts is what [Local.KeepBox] found of a box it kept: the setup key it
// was made under, the image its container runs ("" in the direct cell), the
// bytes it holds on the node (its home, and a container's writable layer), and
// each path the credential scan removed, as a reader is told it.
type KeptFacts struct {
	SetupKey string
	ImageID  string
	Bytes    int64
	Removed  []string
}

// SetupKey is the key of the setup a box made for spec with steps (the launch's
// steps but its credential steps) holds: the home cache's key of the steps that
// need no credential, which a box keeps whatever its turn did
// ([homecache.KeyOf], [homecache.CachedPrefix]), over the runtime and the image
// in the container cell and over neither in the direct one; and how many of
// steps it covers. The steps after them are the ones every box runs itself, a
// kept box taken again included ([Local.TakeBox]'s caller).
func (l *Local) SetupKey(ctx context.Context, spec Spec, steps []SetupStep) (string, int, error) {
	var runtime, image string
	if l.opts.Placement == Container {
		var err error
		if image, err = l.imageID(ctx); err != nil {
			return "", 0, err
		}
		runtime = filepath.Base(l.cli.binary())
	}
	env := buildEnv(spec.Env, steps)
	cached := cachedSteps(steps)
	prefix := homecache.CachedPrefix(cached, withheld(spec.Env, env), spec.Secrets)
	key := homecache.KeyOf(homecache.Input{Runtime: runtime, ImageID: image, Env: env, Steps: cached}, prefix)
	return string(key), prefix, nil
}

// recordSetup writes the box's setup key ([Local.SetupKey]) to its records, for
// [Local.KeepBox] to find. A key that could not be known or written is said and
// leaves none: such a box is never taken by a next turn, which costs a new box.
func (l *Local) recordSetup(ctx context.Context, layout boxLayout, spec Spec, steps []SetupStep) {
	key, _, err := l.SetupKey(ctx, spec, steps)
	if err == nil {
		err = writeRecord(layout, setupRecord, []byte(key))
	}
	if err != nil {
		localLog.Warn("local_sandbox_setup_unrecorded", "sandbox_id", layout.id, "error", err.Error(),
			"detail", "a box whose setup is not recorded is never continued in by its conversation's next turn")
	}
}

// KeepBox keeps box id where it ran, for its conversation's next turn: its job
// ended (a container stopped, a direct box's job and all it was set up with killed), every login it
// was seeded with written back ([collectCredentials]) and removed where it lies, the run's
// Gitlet credential removed, every credential file a link led out of a
// container's home emptied ([containerBox.emptyLanded]), and every file of its
// home holding one of secrets (what its launches handed it, at least eight
// bytes each) removed by the home cache's scan ([homecache.Scrub]). In that
// order: nothing runs in the box while it is read. An error keeps nothing the
// caller may rely on: it reclaims the box.
func (l *Local) KeepBox(ctx context.Context, id string, secrets []string, handing Handing) (KeptFacts, error) {
	layout, err := l.layout(id)
	if err != nil {
		return KeptFacts{}, err
	}
	layout.handing = handing
	if _, err = os.Stat(layout.root); err != nil {
		return KeptFacts{}, fmt.Errorf("sandbox: box %s cannot be kept: %w", id, err)
	}
	key, err := readRecord(layout, setupRecord)
	if err != nil {
		return KeptFacts{}, fmt.Errorf("sandbox: box %s records no setup key, so no next turn could take it: %w",
			id, err)
	}
	var image string
	var layer int64
	ending, ended := context.WithTimeout(ctx, discardGrace)
	defer ended()
	if l.opts.Placement == Container {
		box := &containerBox{layout: layout, cli: l.cli, container: l.containerName(id)}
		// UNPAUSED FIRST: a collected box is paused, and a runtime may refuse to
		// stop a paused container.
		box.unpause(ending)
		// WHILE IT RUNS, which alone sees where they landed.
		if err = box.emptyLanded(ending); err != nil {
			return KeptFacts{}, err
		}
		var res ExecResult
		res, err = runHost(ending, l.cli.command(0, "stop", "-t", strconv.Itoa(keptStopGrace), box.container))
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		if err != nil {
			return KeptFacts{}, fmt.Errorf("sandbox: stopping container %s to keep it: %w", box.container, err)
		}
		if image, layer, err = l.keptLayer(ending, box.container); err != nil {
			return KeptFacts{}, err
		}
	} else {
		killJobGroup(ending, layout)
		endMarked(ending, layout, JobStopGrace)
	}
	dropped, err := dropLogin(ending, layout, nil, false)
	if err != nil {
		return KeptFacts{}, err
	}
	// WHAT WENT UNREAD held values nobody knows, so the home cannot be scrubbed of them.
	if dropped.unread != nil {
		return KeptFacts{}, fmt.Errorf("sandbox: box %s cannot be kept: %w", id, dropped.unread)
	}
	// secrets HOLD WHAT THE LOGINS DID as they were read before the keep; what one held
	// as it went is newer.
	secrets = slices.Concat(secrets, dropped.values)
	scan, scanned := context.WithTimeoutCause(ctx, keepScanTimeout, errKeepScan)
	removed, bytes, err := homecache.Scrub(scan, layout.home(), secrets)
	scanned()
	if err != nil {
		return KeptFacts{}, errors.New(withoutValues(err.Error(), secrets))
	}
	markKept(layout)
	return KeptFacts{SetupKey: string(key), ImageID: image, Bytes: bytes + layer, Removed: removed}, nil
}

// errKeepScan is a scan of a home that [keepScanTimeout] ended.
var errKeepScan = fmt.Errorf("reading the home for what its launches were handed outlasted %s", keepScanTimeout)

// ReopenBox implements [boxReopener]: a container its keep stopped is started again, and one
// in any other state left as it is.
func (l *Local) ReopenBox(ctx context.Context, id string) error {
	if l.opts.Placement != Container {
		return nil
	}
	box := &containerBox{cli: l.cli, container: l.containerName(id)}
	state, err := box.state(ctx)
	if err != nil || state != "exited" {
		return err
	}
	return runtimeCall(ctx, l.cli, "start", box.container)
}

// markKept records on a box that its run is over, until its next turn's launch
// records its own ([Local.TakeBox]). What cannot be recorded costs what the run used
// being told only then ([BoxUse]), never the box.
func markKept(layout boxLayout) {
	run, recorded, err := recordedRun(layout)
	if recorded {
		run.Kept = true
		err = recordRun(layout, run)
	}
	if err != nil {
		localLog.Warn("local_sandbox_kept_unrecorded", "sandbox_id", layout.id, "error", err.Error(),
			"detail", "what the run in this box used counts for its seat once the box's next turn starts or the box is gone")
	}
}

// BoxBytes is what box id holds on the node, counted as [Local.KeepBox] counts a
// kept box: its home's regular files and a container's writable layer. Read
// from the outside, the box left as it is: a parked box is live.
func (l *Local) BoxBytes(ctx context.Context, id string) (int64, error) {
	layout, err := l.layout(id)
	if err != nil {
		return 0, err
	}
	var bytes int64
	err = filepath.WalkDir(layout.home(), func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err == nil {
			bytes += info.Size()
		}
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("sandbox: measuring box %s's home: %w", id, err)
	}
	if l.opts.Placement == Container {
		_, layer, err := l.keptLayer(ctx, l.containerName(id))
		if err != nil {
			return 0, err
		}
		bytes += layer
	}
	return bytes, nil
}

// keptLayer is the image a stopped container runs and the bytes of its
// writable layer, which lives with the runtime, outside the box's directory:
// `inspect --size`, the same on Docker and Podman.
func (l *Local) keptLayer(ctx context.Context, container string) (string, int64, error) {
	res, err := runHost(ctx, l.cli.command(0, "container", "inspect", "--size", "--format",
		"{{.Image}} {{.SizeRw}}", container))
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		return "", 0, fmt.Errorf("sandbox: reading kept container %s's image and size: %w", container, err)
	}
	fields := strings.Fields(res.Stdout)
	if len(fields) != 2 {
		return "", 0, fmt.Errorf("sandbox: kept container %s's inspection answered %q, not an image and a "+
			"size", container, strings.TrimSpace(res.Stdout))
	}
	size, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || size < 0 {
		return "", 0, fmt.Errorf("sandbox: kept container %s's writable layer is %q bytes, not a size",
			container, fields[1])
	}
	return fields[0], size, nil
}

// removeLoginFiles removes from a box every file the engine wrote into it from a
// credential that it can name: the login files at names, the place of each
// ([boxLayout.loginPlace]), and the run's Gitlet credential ([GitAccessFile]). Every
// other such file is the scan's ([homecache.Scrub]). Through the home's root, so no
// link the box made leads a removal elsewhere: a login behind one put there since, or
// that the box's user may not remove, is an error, but where stepped left ([dropLogin]),
// the last in shut.
func removeLoginFiles(layout boxLayout, names []string, stepped bool, shut map[string]error) error {
	home, err := layout.openHome()
	if err != nil {
		return fmt.Errorf("sandbox: opening box %s's home: %w", layout.id, err)
	}
	defer func() { _ = home.Close() }()
	return removeFiles(layout, home, slices.Concat(names, []string{GitAccessFile}), stepped, shut)
}

// removeFiles is [removeLoginFiles] of names alone, home being the box's.
func removeFiles(layout boxLayout, home *os.Root, names []string, stepped bool, shut map[string]error) error {
	for _, rel := range names {
		err := home.Remove(rel)
		passed := stepped && rel != GitAccessFile
		switch {
		case passed && movedSince(err):
			layout.saysUnplaced(rel, loginMoved(rel))
		case passed && holdsNoLogin(err):
			shut[rel] = err
		case err != nil && !absent(err):
			return refusedLogin(fmt.Errorf("sandbox: removing %s from box %s: %w", rel, layout.id, err))
		}
	}
	return nil
}

// removeLoginRecord removes a box's record of the logins it was seeded with.
func removeLoginRecord(layout boxLayout) error {
	if err := removeRecord(layout, credentialsRecord); err != nil {
		return fmt.Errorf("sandbox: removing box %s's login record: %w", layout.id, err)
	}
	return nil
}

// TakeBox takes kept's box, kept by [Local.KeepBox], for spec's run, the next
// turn of the conversation it was kept for, from the state the runtime and the
// node's disk say it is in, never from what the keep left (ADR-0204): its run
// record naming spec's turn (so its host's sweep asks that turn's row of it),
// seeded with spec's logins as a new box is, stamped alive, and its container
// running again ([Local.restart]). The answer says which box that is:
// [executorkeep.BoxInPlace], or [executorkeep.BoxRecreated] where its container
// was made again. A box whose home is gone is [ErrBoxGone]. Its setup steps
// that hold credentials are the caller's to run again.
func (l *Local) TakeBox(ctx context.Context, kept KeptBox, spec Spec) (Sandbox, executorkeep.BoxOutcome, error) {
	layout, err := l.layout(kept.Box)
	if err != nil {
		return nil, "", err
	}
	if !l.HoldsBox(kept.Box) {
		return nil, "", boxGone{localErrorf("kept box %q's home is gone from this host", kept.Box)}
	}
	if err = l.reaches(layout, l.held(ctx)); err != nil {
		return nil, "", err
	}
	if err = recordRun(layout, boxRun{TurnID: spec.TurnID, Placement: l.opts.Placement, Seat: spec.Seat}); err != nil {
		return nil, "", fmt.Errorf("sandbox: recording kept box %s's run: %w", kept.Box, err)
	}
	// WHAT AN EARLIER TAKE PUT IN GOES FIRST, a launch of the turn having ended after it:
	// the record written now names this launch's login alone.
	if _, err = dropLogin(ctx, layout, nil, false); err != nil {
		return nil, "", err
	}
	layout.handing = spec.Handing
	seeded, err := seedCredentials(ctx, layout, spec.CredentialFiles, spec.CredentialRules)
	if err != nil {
		return nil, "", err
	}
	touchAlive(layout)
	if l.opts.Placement == Direct {
		return &directBox{layout: layout, env: spec.boxEnv(), credentials: seeded}, executorkeep.BoxInPlace, nil
	}
	box := &containerBox{layout: layout, cli: l.cli, container: l.containerName(kept.Box), env: spec.boxEnv(),
		credentials: seeded, secrets: spec.handedNow()}
	image := kept.ImageID
	if image == "" {
		image = l.opts.Image
	}
	outcome, err := l.restart(ctx, box, image)
	if err != nil {
		return nil, "", err
	}
	return box, outcome, nil
}

var _ takenScrubber = (*Local)(nil)

// ScrubTaken removes from kept's box what a launch that took it and did not finish
// handed it, secrets, before the next take writes anything of its own: by the keep's own
// steps ([Local.KeepBox]), which end whatever that launch left running first. A container
// is run again for them, since where it landed credentials beyond its home only it sees.
func (l *Local) ScrubTaken(ctx context.Context, kept KeptBox, secrets []string) ([]string, error) {
	layout, err := l.layout(kept.Box)
	if err != nil {
		return nil, err
	}
	if !l.HoldsBox(kept.Box) {
		return nil, boxGone{localErrorf("kept box %q's home is gone from this host", kept.Box)}
	}
	if l.opts.Placement == Container {
		if err = l.reaches(layout, l.held(ctx)); err != nil {
			return nil, err
		}
		box := &containerBox{layout: layout, cli: l.cli, container: l.containerName(kept.Box)}
		if _, err = l.restart(ctx, box, cmp.Or(kept.ImageID, l.opts.Image)); err != nil {
			return nil, err
		}
	}
	facts, err := l.KeepBox(ctx, kept.Box, secrets, nil)
	return facts.Removed, err
}

// restart runs a kept box's container again, by the state its runtime lists it
// in: running, as found; paused, unpaused; stopped (the keep's own stop, a
// node's reboot, a daemon's restart), started where the runtime kept it; and
// gone, or refusing its start, made again from image over the box's home. The
// home is a host directory bind-mounted at [DefaultHome] ([Local.runArgv]) and
// holds the checkout, so a container made again keeps the turn's work: what
// went with the old one is its writable layer, all the turn wrote outside the
// home, and nothing it left running survives any of them.
func (l *Local) restart(ctx context.Context, box *containerBox, image string) (executorkeep.BoxOutcome, error) {
	state, err := box.state(ctx)
	if err != nil {
		return "", fmt.Errorf("sandbox: reading kept container %s's state: %w", box.container, err)
	}
	switch state {
	case "running":
		return executorkeep.BoxInPlace, nil
	case "paused":
		if err = runtimeCall(ctx, l.cli, "unpause", box.container); err != nil {
			return "", fmt.Errorf("sandbox: unpausing kept container %s: %w", box.container, err)
		}
		return executorkeep.BoxInPlace, nil
	case "":
	default:
		err = runtimeCall(ctx, l.cli, "start", box.container)
		if err == nil {
			return executorkeep.BoxInPlace, nil
		}
		localLog.Warn("local_sandbox_kept_start_refused", "sandbox_id", box.layout.id, "state", state,
			"error", err.Error(), "detail", "its container is made again over its home")
		if err = box.remove(ctx); err != nil {
			return "", err
		}
	}
	res, err := runHost(ctx, l.cli.command(0, l.runArgv(ctx, box.layout, box.container, image)...))
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	if err == nil {
		err = verifyMount(ctx, box, box.layout)
	}
	if err != nil {
		// The box, and any container made, are its taker's to reclaim.
		return "", fmt.Errorf("sandbox: making kept box %s's container again from image %s: %w",
			box.layout.id, image, err)
	}
	l.recordVolumes(ctx, box.layout, box.container)
	localLog.Info("local_sandbox_kept_recreated", "sandbox_id", box.layout.id, "image", image,
		"was", state)
	return executorkeep.BoxRecreated, nil
}

// runtimeCall runs the container runtime with args, an error for one that
// could not run or exited non-zero, with its words.
func runtimeCall(ctx context.Context, cli containerCLI, args ...string) error {
	res, err := runHost(ctx, cli.command(0, args...))
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return err
}

// HoldsBox reports whether box id's home is on this host: a kept box whose home
// is gone (a volume replaced or wiped, a removal by hand) is taken by nobody.
func (l *Local) HoldsBox(id string) bool {
	layout, err := l.layout(id)
	if err != nil {
		return false
	}
	for _, dir := range []string{layout.root, layout.home()} {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

// BoxDir is the directory this backend makes its boxes under.
func (l *Local) BoxDir() string { return l.root }

// FreeBytes is what the disk holding this backend's boxes has free for this
// process's user, which a kept box must never take from a new one.
func (l *Local) FreeBytes() (int64, error) {
	free, err := machine.FreeBytes(l.root)
	if err != nil {
		return 0, fmt.Errorf("sandbox: %w", err)
	}
	return free, nil
}
