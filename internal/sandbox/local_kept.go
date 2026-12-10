package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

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
		runtime = filepath.Base(l.cli.path)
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
// ended (a container stopped, a direct box's job group killed), every login it
// was seeded with written back ([collectCredentials]) and removed, the run's
// Gitlet credential removed, and every file of its home holding one of secrets
// (what its launches handed it, at least eight bytes each) removed by the home
// cache's scan ([homecache.Scrub]). In that order: nothing runs in the box while
// it is read. An error keeps nothing the caller may rely on: it reclaims the box.
func (l *Local) KeepBox(ctx context.Context, id string, secrets []string) (KeptFacts, error) {
	layout, err := l.layout(id)
	if err != nil {
		return KeptFacts{}, err
	}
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
	if l.opts.Placement == Container {
		box := &containerBox{layout: layout, cli: l.cli, container: l.containerName(id)}
		// UNPAUSED FIRST: a collected box is paused, and a runtime may refuse to
		// stop a paused container.
		box.unpause(ctx)
		var res ExecResult
		res, err = runHost(ctx, l.cli.command(0, "stop", "-t", strconv.Itoa(keptStopGrace), box.container))
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		if err != nil {
			return KeptFacts{}, fmt.Errorf("sandbox: stopping container %s to keep it: %w", box.container, err)
		}
		if image, layer, err = l.keptLayer(ctx, box.container); err != nil {
			return KeptFacts{}, err
		}
	} else {
		killJobGroup(ctx, layout)
	}
	collectCredentials(ctx, layout, readCredentialMap(layout))
	if err = dropLogins(layout); err != nil {
		return KeptFacts{}, err
	}
	removed, bytes, err := homecache.Scrub(layout.home(), secrets)
	if err != nil {
		return KeptFacts{}, err
	}
	return KeptFacts{SetupKey: string(key), ImageID: image, Bytes: bytes + layer, Removed: removed}, nil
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

// dropLogins removes from a kept box every file the engine wrote into it from
// a credential that it can name: each login it was seeded with, by its record,
// and the run's Gitlet credential ([GitAccessFile]); then the record. Every
// other such file is the scan's ([homecache.Scrub]). Through the home's root, so
// no link the box made leads a removal elsewhere.
func dropLogins(layout boxLayout) error {
	home, err := layout.openHome()
	if err != nil {
		return fmt.Errorf("sandbox: opening kept box %s's home: %w", layout.id, err)
	}
	defer func() { _ = home.Close() }()
	names := []string{GitAccessFile}
	for rel := range readCredentialMap(layout) {
		names = append(names, rel)
	}
	slices.Sort(names)
	for _, rel := range names {
		if err := home.Remove(rel); err != nil && !absent(err) {
			return fmt.Errorf("sandbox: removing %s from kept box %s: %w", rel, layout.id, err)
		}
	}
	if err := removeRecord(layout, credentialsRecord); err != nil {
		return fmt.Errorf("sandbox: removing kept box %s's login record: %w", layout.id, err)
	}
	return nil
}

// TakeBox takes box id, kept by [Local.KeepBox], for spec's run, the next turn
// of the conversation it was kept for: its container started, its run record
// naming spec's turn (so its host's sweep asks that turn's row of it), seeded
// with spec's logins as a new box is, and stamped alive. Its setup steps that
// hold credentials are the caller's to run again.
func (l *Local) TakeBox(ctx context.Context, id string, spec Spec) (Sandbox, error) {
	layout, err := l.layout(id)
	if err != nil {
		return nil, err
	}
	if info, serr := os.Stat(layout.root); serr != nil || !info.IsDir() {
		return nil, boxGone{localErrorf("kept box %q is gone from this host", id)}
	}
	if err = recordRun(layout, boxRun{TurnID: spec.TurnID, Placement: l.opts.Placement}); err != nil {
		return nil, fmt.Errorf("sandbox: recording kept box %s's run: %w", id, err)
	}
	seeded := seedCredentials(ctx, layout, spec.CredentialFiles, spec.CredentialRules)
	if err = recordCredentialMap(layout, seeded); err != nil {
		localLog.Warn("local_sandbox_credential_map_unwritable", "sandbox_id", id, "error", err.Error())
	}
	touchAlive(layout)
	if l.opts.Placement == Direct {
		return &directBox{layout: layout, env: spec.Env, credentials: seeded}, nil
	}
	box := &containerBox{layout: layout, cli: l.cli, container: l.containerName(id), env: spec.Env,
		credentials: seeded}
	res, err := runHost(ctx, l.cli.command(0, "start", box.container))
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		return nil, fmt.Errorf("sandbox: starting kept container %s: %w", box.container, err)
	}
	return box, nil
}

// HoldsBox reports whether box id's directory is on this host: a kept box whose
// directory is gone (a host rebuilt, a removal by hand) is taken by nobody.
func (l *Local) HoldsBox(id string) bool {
	layout, err := l.layout(id)
	if err != nil {
		return false
	}
	info, err := os.Stat(layout.root)
	return err == nil && info.IsDir()
}

// FreeBytes is what the disk holding this backend's boxes has free for this
// process's user, which a kept box must never take from a new one.
func (l *Local) FreeBytes() (int64, error) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(l.root, &fs); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			err = syscall.Statfs(filepath.Dir(l.root), &fs)
		}
		if err != nil {
			return 0, fmt.Errorf("sandbox: reading the free space of %s: %w", l.root, err)
		}
	}
	return int64(fs.Bavail) * int64(fs.Bsize), nil //nolint:gosec,unconvert // block counts of a real disk fit
}
