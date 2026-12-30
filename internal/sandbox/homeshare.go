package sandbox

import (
	"context"
	"io"
	"path/filepath"
	"strings"
)

// WorkDirName is the engine's own directory under a box's home, which its
// file contract alone reaches: no link of the person's leads into it
// ([HomeFiles]), and the clear before a launch empties it.
const WorkDirName = ".crewlet"

// BoxHome is box's home without a trailing slash, [DefaultHome] where the box
// names none (or is none).
func BoxHome(box Sandbox) string {
	if box != nil {
		if h := strings.TrimRight(box.Home(), "/"); h != "" {
			return h
		}
	}
	return DefaultHome
}

// RealHome is box's home as the links on the way to it resolve, where that is another path than
// [BoxHome]'s: a direct box's, whose files this process sees, made below a link. A harness says where
// it works by this one. "" for every other box.
func RealHome(box Sandbox) string {
	switch b := box.(type) {
	case *HomeFiles:
		return RealHome(b.Sandbox)
	case unreachedHome:
		return RealHome(b.Sandbox)
	case *directBox:
		if resolved, err := filepath.EvalSymlinks(BoxHome(b)); err == nil && resolved != BoxHome(b) {
			return resolved
		}
	}
	return ""
}

// ThroughHomeFiles is box with its home files reached through the links the
// person keeps them by ([HomeFiles]), the work directory ([WorkDirName]) and
// a path outside the home as the box's contract has them: how the engine
// reaches every file a person may keep, a runner by it and the rest by
// [ReadHomeFile] and [ReplaceHomeFile]. One wrapper serves one operation
// whole, its read cache with it, so a box already wrapped is handed back as it
// is. A box that cannot be wrapped answers every file access with why, never a
// read around the links.
func ThroughHomeFiles(box Sandbox) Sandbox {
	switch box.(type) {
	case *HomeFiles, unreachedHome:
		return box
	}
	h, err := NewHomeFiles(box, BoxHome(box)+"/"+WorkDirName)
	if err != nil {
		return unreachedHome{Sandbox: box, err: err}
	}
	return h
}

// ReplaceHomeFile writes p, a file the engine keeps whole itself (a setup
// step's, a seat's token file): where no link is in its way by a write that
// replaces the file whatever mode a step or a run gave it, as a key a step
// closed to 0400 is ([stagedWrites]); and where the box refuses it for a link,
// through that link ([HomeFiles.WriteFile]), whose target is the person's, so
// one whose mode grants no write is refused.
func ReplaceHomeFile(ctx context.Context, box Sandbox, p string, content []byte) error {
	return replaceHomeFile(ctx, box, p, content, false)
}

// ReplaceCredentialFile is [ReplaceHomeFile] of a file whose content is a
// credential, so a box whose files beyond its home may outlive the run there
// records where it lands ([landingBox]). A setup step's file is known for one
// by the values the box's run was handed.
func ReplaceCredentialFile(ctx context.Context, box Sandbox, p string, content []byte) error {
	return replaceHomeFile(ctx, box, p, content, true)
}

func replaceHomeFile(ctx context.Context, box Sandbox, p string, content []byte, credential bool) error {
	if h, ok := ThroughHomeFiles(box).(*HomeFiles); ok {
		return h.replace(ctx, p, content, credential)
	}
	return Inner(box).WriteFile(ctx, p, content)
}

// ReadHomeFile is p whole, a home file the engine reads outside a run (a
// seat's token file, a login), through the links the person keeps it by.
func ReadHomeFile(ctx context.Context, box Sandbox, p string) ([]byte, error) {
	return ThroughHomeFiles(box).ReadFile(ctx, p)
}

// HomeWritable is [HomeFiles.Writable] of p through box's home files.
func HomeWritable(ctx context.Context, box Sandbox, p string) error {
	return judgedHome(box, func(h *HomeFiles) error { return h.Writable(ctx, p) })
}

// HomeHoldable is [HomeFiles.Holdable] of p through box's home files.
func HomeHoldable(ctx context.Context, box Sandbox, p string) error {
	return judgedHome(box, func(h *HomeFiles) error { return h.Holdable(ctx, p) })
}

// judgedHome is judge's answer of box's home files, or why none reaches them.
func judgedHome(box Sandbox, judge func(*HomeFiles) error) error {
	switch h := ThroughHomeFiles(box).(type) {
	case *HomeFiles:
		return judge(h)
	case unreachedHome:
		return h.err
	}
	return nil
}

// unreachedHome is a box whose home files no [HomeFiles] reaches: every file
// access answers err, which names what the box lacks.
type unreachedHome struct {
	Sandbox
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

func (b unreachedHome) ReadTail(context.Context, string, int) (FileTail, error) {
	return FileTail{}, b.err
}
