package executor

import (
	"context"
	"io"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// homeFiles is box as a runner reaches every file of it: the home's own
// through the links the person keeps them by, as the harness reading them
// does, and the work directory as the box's contract has it
// ([sandbox.HomeFiles]). EVERY ENTRY TAKES IT FIRST (box = homeFiles(box)), so
// no runner reads, writes or streams a home file around it
// (TestEveryRunnerEntryReachesItsBoxThroughHomeFiles); one wrapper serves a
// launch or a collection whole, its read cache with it, since a box already
// wrapped is handed back as it is. A box that cannot be wrapped answers every
// file access with why ([unreachedHome]), never a read around the links.
func homeFiles(box sandbox.Sandbox) sandbox.Sandbox {
	if h, ok := box.(*sandbox.HomeFiles); ok {
		return h
	}
	h, err := sandbox.NewHomeFiles(box, PathsFor(box).WorkDir())
	if err != nil {
		return unreachedHome{Sandbox: box, err: err}
	}
	return h
}

// unreachedHome is a box whose home files no [sandbox.HomeFiles] reaches:
// every file access answers err, which names what the box lacks.
type unreachedHome struct {
	sandbox.Sandbox
	err error
}

func (b unreachedHome) ReadFile(context.Context, string) ([]byte, error) { return nil, b.err }

func (b unreachedHome) WriteFile(context.Context, string, []byte) error { return b.err }

func (b unreachedHome) WriteStream(context.Context, string, io.Reader) error { return b.err }

func (b unreachedHome) OpenFile(context.Context, string) (io.ReadCloser, error) { return nil, b.err }

func (b unreachedHome) OpenWhole(context.Context, string) (io.ReadCloser, int64, error) {
	return nil, 0, b.err
}

func (b unreachedHome) OpenTail(context.Context, string, int64) (io.ReadCloser, int64, error) {
	return nil, 0, b.err
}

func (b unreachedHome) OpenRange(context.Context, string, int64, int64) (io.ReadCloser, int64, error) {
	return nil, 0, b.err
}

func (b unreachedHome) ReadTail(context.Context, string, int) (sandbox.FileTail, error) {
	return sandbox.FileTail{}, b.err
}

// clearStaged removes what home writes killed between their stage and their
// rename left in box's home ([sandbox.HomeFiles.ClearStaged]), from the clear
// before a launch alone: a launch is the home's only writer while it runs, so
// no write is under way. A CLEAR REFUSED NEVER FAILS THE LAUNCH: a run may
// plant a link, or what is no record, where the records lie, so the clear
// says so and removes whatever stands there unread, the stages it named left
// beside their files, rather than refuse every later turn in a kept home.
func clearStaged(ctx context.Context, box sandbox.Sandbox) error {
	h, ok := box.(*sandbox.HomeFiles)
	if !ok {
		return nil
	}
	err := h.ClearStaged(ctx)
	if err == nil {
		return nil
	}
	log.WarnContext(ctx, "executor_home_staged_not_cleared", "sandbox_id", box.ID(), "error", err.Error())
	p := PathsFor(box)
	return execOK(ctx, box, clearLaunchFiles(p.WorkDir(), h.RecordsDir()), "removing the home writes' records "+
		"the clear refused")
}

// homeWritable is [sandbox.HomeFiles.Writable] of p through box's home files.
func homeWritable(ctx context.Context, box sandbox.Sandbox, p string) error {
	switch h := homeFiles(box).(type) {
	case *sandbox.HomeFiles:
		return h.Writable(ctx, p)
	case unreachedHome:
		return h.err
	}
	return nil
}
