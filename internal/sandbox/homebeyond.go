package sandbox

import (
	"context"
	"fmt"
	"io"
	"path"
)

// WHERE A HOME FILE'S LINK LEADS OUT OF THE HOME ([HomeFiles]), each backend
// reaches the file as the box's own processes reach it, as the run's own
// user: a direct box opens it on the engine host, which is the box's; a
// container or kubernetes box runs its scripts in the box ([beyondWay]), since
// a container's home is a bind mount whose host side names nothing else of
// the box's, and a pod's file scripts reach only its home ([kubeWay]); the
// twin reads its own model. None of it is the box's file contract, which
// keeps refusing every path out of the home ([wayOutWords]).

// beyondPath is p, a path beyond a box's home, cleaned, refused unless
// absolute: there is no directory to read a relative one from.
func beyondPath(p string) (string, error) {
	if !path.IsAbs(p) {
		return "", fmt.Errorf("sandbox: %q is no absolute path, and a file beyond a box's home is named "+
			"from the root", p)
	}
	return path.Clean(p), nil
}

// beyondStaged is p and stage, a name beside it, beyond a box's home.
func beyondStaged(p, stage string) (string, string, error) {
	abs, err := beyondPath(p)
	if err != nil {
		return "", "", err
	}
	at, err := beyondPath(stage)
	if err != nil {
		return "", "", err
	}
	return abs, at, stagedBeside(p, abs, at)
}

// beyondLoops is the refusal of p, beyond box's home, whose way goes
// through more links than a lookup follows, or round.
func beyondLoops(box, p string) error {
	return &PathRefusedError{Path: p, Refusal: PathLoops, err: fmt.Errorf("sandbox: box %s: the way to %s goes "+
		"through more than %d links, or round to one it passed, so it was not followed: point the link at the "+
		"file itself", box, p, homeLinkHops)}
}

// beyondUnwritable is the refusal of a write of p, beyond box's home, whose
// directory dir the box's user cannot write (or make): the write is staged
// beside the file it replaces, so it needs the directory, and none writes the
// file in place, which a reader could find half written.
func beyondUnwritable(box, p, dir string) error {
	return &PathRefusedError{Path: p, Refusal: PathDenied, err: fmt.Errorf("sandbox: box %s did not write %s: "+
		"its directory %s cannot be written by the box's user, and a write is staged beside the file it "+
		"replaces: make the directory writable, or point the link at a file in one that is", box, p, dir)}
}

// readOnlyRefused is the refusal of a home file's write of p, in the home
// or beyond it, whose mode grants no write to anyone (a /nix/store file):
// the person made it read-only, so it is not replaced though its directory
// would let it be. Its mode decides, not the box user's access, which root
// passes.
func readOnlyRefused(box, p string) error {
	return &PathRefusedError{Path: p, Refusal: PathDenied, err: fmt.Errorf("sandbox: box %s did not write %s: "+
		"it is read-only, its mode granting no write, so it was not replaced: make it writable (chmod u+w), "+
		"or point the link at a writable copy", box, p)}
}

// readOnlyFS is the refusal of a write of p whose directory dir is on a
// read-only filesystem: nothing can be staged there, by any user.
func readOnlyFS(box, p, dir string) error {
	return &PathRefusedError{Path: p, Refusal: PathDenied, err: fmt.Errorf("sandbox: box %s did not write %s: "+
		"its directory %s is on a read-only filesystem, and a write is staged beside the file it replaces: "+
		"point the link at a file on a writable one", box, p, dir)}
}

// beyond is what a kubernetes box reaches beyond its home, by its scripts.
func (b *kubeBox) beyond() scripted {
	s := b.homeFiles()
	s.walk, s.said = beyondWalk, beyondSaid(b.id)
	return s
}

// OpenWholeOutside is [kubeBox.OpenWhole] of p beyond the box's home.
func (b *kubeBox) OpenWholeOutside(ctx context.Context, p string) (io.ReadCloser, int64, error) {
	abs, err := beyondPath(p)
	if err != nil {
		return nil, 0, err
	}
	return b.beyond().openWhole(ctx, p, abs)
}

// OpenFileOutside is [kubeBox.OpenFile] of p beyond the box's home.
func (b *kubeBox) OpenFileOutside(ctx context.Context, p string) (io.ReadCloser, error) {
	abs, err := beyondPath(p)
	if err != nil {
		return nil, err
	}
	return b.beyond().openFile(ctx, p, abs)
}

// OpenTailOutside is [kubeBox.OpenTail] of p beyond the box's home.
func (b *kubeBox) OpenTailOutside(ctx context.Context, p string, n int64) (io.ReadCloser, int64, error) {
	abs, err := beyondPath(p)
	if err != nil {
		return nil, 0, err
	}
	return b.beyond().openTail(ctx, p, abs, n)
}

// OpenRangeOutside is [kubeBox.OpenRange] of p beyond the box's home.
func (b *kubeBox) OpenRangeOutside(ctx context.Context, p string, off, n int64) (io.ReadCloser, int64, error) {
	abs, err := beyondPath(p)
	if err != nil {
		return nil, 0, err
	}
	return b.beyond().openRange(ctx, p, abs, off, n)
}

// WriteOutsideStaged is [kubeBox.WriteStreamStaged] of p beyond the box's home.
func (b *kubeBox) WriteOutsideStaged(ctx context.Context, p string, content io.Reader, stage string) error {
	abs, at, err := beyondStaged(p, stage)
	if err != nil {
		return err
	}
	return b.beyond().writeStream(ctx, p, abs, at, content)
}

// beyond is what a container box reaches beyond its home: its scripts run in
// the container ([containerBox.runScript]), which alone sees the box's root.
func (b *containerBox) beyond() scripted {
	return scripted{id: b.layout.id, name: "container sandbox " + b.layout.id, run: b.runScript,
		walk: beyondWalk, said: beyondSaid(b.layout.id), readCap: b.readCap, home: true}
}

// runScript runs script in the container from its home, stdin handed on
// (`exec -i`) and its output streamed, until it exits or ctx ends.
func (b *containerBox) runScript(ctx context.Context, script string, stdin io.Reader, stdout,
	stderr io.Writer) (int, error) {
	args, done, err := b.execArgv(script, ExecOptions{Cwd: DefaultHome, Stdin: stdin})
	if err != nil {
		return 0, err
	}
	defer done()
	run := b.cli.command(0, args...)
	run.stdin = stdin
	state, err := hostProc(ctx, run, stdout, stderr)
	if state == nil {
		return 0, err
	}
	code, _ := hostExit(state, "")
	return code, err
}

// OpenFileOutside is [containerBox.OpenFile] of p beyond the box's home.
func (b *containerBox) OpenFileOutside(ctx context.Context, p string) (io.ReadCloser, error) {
	abs, err := beyondPath(p)
	if err != nil {
		return nil, err
	}
	return b.beyond().openFile(ctx, p, abs)
}

// OpenWholeOutside is [containerBox.OpenWhole] of p beyond the box's home.
func (b *containerBox) OpenWholeOutside(ctx context.Context, p string) (io.ReadCloser, int64, error) {
	abs, err := beyondPath(p)
	if err != nil {
		return nil, 0, err
	}
	return b.beyond().openWhole(ctx, p, abs)
}

// OpenTailOutside is [containerBox.OpenTail] of p beyond the box's home.
func (b *containerBox) OpenTailOutside(ctx context.Context, p string, n int64) (io.ReadCloser, int64, error) {
	abs, err := beyondPath(p)
	if err != nil {
		return nil, 0, err
	}
	return b.beyond().openTail(ctx, p, abs, n)
}

// OpenRangeOutside is [containerBox.OpenRange] of p beyond the box's home.
func (b *containerBox) OpenRangeOutside(ctx context.Context, p string, off, n int64) (io.ReadCloser, int64, error) {
	abs, err := beyondPath(p)
	if err != nil {
		return nil, 0, err
	}
	return b.beyond().openRange(ctx, p, abs, off, n)
}

// WriteOutsideStaged is [containerBox.WriteStreamStaged] of p beyond the
// box's home, staged and landed in the container.
func (b *containerBox) WriteOutsideStaged(ctx context.Context, p string, content io.Reader, stage string) error {
	abs, at, err := beyondStaged(p, stage)
	if err != nil {
		return err
	}
	return b.beyond().writeStream(ctx, p, abs, at, content)
}
