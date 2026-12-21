package sandboxtest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// boxAccesses is every read and write of a box's file, each answering the
// content it read or wrote, or its error.
func boxAccesses(box sandbox.Sandbox) map[string]func(ctx context.Context, path string, content []byte) ([]byte, error) {
	accesses := map[string]func(ctx context.Context, path string, content []byte) ([]byte, error){
		"ReadFile": func(ctx context.Context, path string, _ []byte) ([]byte, error) { return box.ReadFile(ctx, path) },
		"ReadTail": func(ctx context.Context, path string, _ []byte) ([]byte, error) {
			tail, err := box.ReadTail(ctx, path, 1<<20)
			return tail.Data, err
		},
		"WriteFile": func(ctx context.Context, path string, content []byte) ([]byte, error) {
			return content, box.WriteFile(ctx, path, content)
		},
		"WriteStream": func(ctx context.Context, path string, content []byte) ([]byte, error) {
			return content, box.WriteStream(ctx, path, bytes.NewReader(content))
		},
	}
	for name, open := range opens(box) {
		accesses[name] = func(ctx context.Context, path string, _ []byte) ([]byte, error) {
			r, err := open(ctx, path)
			if err != nil {
				return nil, err
			}
			defer func() { _ = r.Close() }()
			return io.ReadAll(r)
		}
	}
	return accesses
}

// A LINK ON A FILE'S WAY IS FOLLOWED AS A LOCAL BOX'S ROOT FOLLOWS IT, by
// every read and write on every backend: a relative link that stays in the
// home is followed, into ~/.crewlet too; an absolute one, even into the home,
// and one that climbs out are refused as leading out, what they name left
// untouched. A kubernetes box walks the way in its script; a physical-path
// check alone would follow the absolute link into ~/.crewlet.
//
// Mutation: drop the kubernetes walk, or follow an absolute link that stays
// in the home, and a row goes red on that backend.
func testALinkOnAFilesWayIsFollowedAsARootFollowsIt(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	home := homePath(box, "")
	kept := homePath(box, ".crewlet/f")
	out := home + "../crewlet-box-suite-out/f"
	write(t, box, kept, []byte("kept"))
	edit.Link(t, home+".a", ".crewlet")
	edit.Link(t, home+".b", home+".crewlet")
	edit.Link(t, home+".c", "../crewlet-box-suite-out")
	edit.Link(t, home+".d", home+"../crewlet-box-suite-out")
	accesses := boxAccesses(box)
	for name, access := range accesses {
		for _, refused := range []string{".b/f", ".c/f", ".d/f"} {
			_, err := access(t.Context(), homePath(box, refused), []byte(name))
			words := []string{homePath(box, refused), "is absolute or leads out of the home"}
			if !refusedFor(err, sandbox.PathOutside, words...) {
				t.Errorf("%s ~/%s = %v, want it refused as leading out of the home, in the words every "+
					"box says it in", name, refused, err)
			}
		}
	}
	if got := read(t, box, kept); got != "kept" {
		t.Errorf("an access through the absolute link into ~/.crewlet left its file %q", got)
	}
	if got, there := edit.Peek(t, out); there {
		t.Errorf("an access through a link out of the home wrote %q beside the home", got)
	}
	for name, access := range accesses {
		got, err := access(t.Context(), homePath(box, ".a/f"), []byte(name))
		if now := read(t, box, kept); err != nil || string(got) != now {
			t.Errorf("%s ~/.a/f = %q, %v; want ~/.crewlet/f's %q", name, got, err, now)
		}
	}
}

// A FILE'S WAY IS FOLLOWED THROUGH AS MANY LINKS AS A LOCAL BOX'S ROOT
// FOLLOWS, eight, and refused as a loop past them, on every backend.
//
// Mutation: follow a ninth link, or refuse the eighth, and a row goes red.
func testAFilesWayIsFollowedThroughNoMoreLinksThanARootFollows(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	home := homePath(box, "")
	write(t, box, homePath(box, ".crewlet/f"), []byte("eight"))
	for i := 1; i <= 8; i++ {
		edit.Link(t, home+"k"+strconv.Itoa(i), "k"+strconv.Itoa(i+1))
	}
	edit.Link(t, home+"k9", ".crewlet")
	for name, access := range boxAccesses(box) {
		if got, err := access(t.Context(), homePath(box, "k2/f"), []byte("eight")); err != nil || string(got) != "eight" {
			t.Errorf("%s through eight links = %q, %v; want the file", name, got, err)
		}
		if _, err := access(t.Context(), homePath(box, "k1/f"), []byte("nine")); !refusedFor(err, sandbox.PathLoops) {
			t.Errorf("%s through nine links = %v, want it refused as a loop", name, err)
		}
	}
}

// A FILE ON THE WAY IS REFUSED AS ON THE WAY, by every read and write on
// every backend, as a local box's root refuses it: the component named, as a
// regular file, the file itself untouched. Read as absent, a file beneath it
// would be a poll's "not there yet" for good.
//
// Mutation: let a kubernetes box's walk pass a file as a directory, or the
// twin keep a file beneath a file, and a row goes red on that backend.
func testAFileOnTheWayIsRefusedAsOnTheWay(t *testing.T, box sandbox.Sandbox, _ InPlace) {
	write(t, box, homePath(box, "f"), []byte("file"))
	for name, access := range boxAccesses(box) {
		for _, beneath := range []string{"f/x", "f/y/z"} {
			_, err := access(t.Context(), homePath(box, beneath), []byte(name))
			var refused *sandbox.NotRegularFileError
			wrote := name == "WriteFile" || name == "WriteStream"
			if !errors.As(err, &refused) || !refused.OnTheWay || refused.Kind != "a regular file" ||
				refused.Write != wrote || !strings.HasSuffix(refused.Path, "/f") {
				t.Errorf("%s ~/%s = %v, want it refused as ~/f, a regular file on the way", name, beneath, err)
			}
		}
	}
	if got := read(t, box, homePath(box, "f")); got != "file" {
		t.Errorf("the file on the way holds %q, want it untouched", got)
	}
}

// A LINK LEADING TO NOTHING ON A WRITE'S WAY IS REFUSED AS ON THE WAY, on
// every backend, naming the first such link: a local box's root makes no directory
// through it, so no box writes where it leads. A read finds nothing there.
// [sandbox.HomeFiles] follows the refusal to where the link leads.
//
// Mutation: walk on through the link a write meets, or make the local
// directory unrefused, and a write lands or fails unclassed on that backend.
func testALinkLeadingToNothingOnAWritesWayIsRefused(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	edit.Link(t, homePath(box, ".x"), "nothere")
	edit.Link(t, homePath(box, ".y"), ".x/sub")
	for name, access := range boxAccesses(box) {
		for _, beneath := range []string{".x/f", ".x/sub/f", ".y/f"} {
			got, err := access(t.Context(), homePath(box, beneath), []byte(name))
			if name != "WriteFile" && name != "WriteStream" {
				if err != nil || len(got) != 0 {
					t.Errorf("%s ~/%s = %q, %v; want nothing there", name, beneath, got, err)
				}
				continue
			}
			var refused *sandbox.NotRegularFileError
			if !errors.As(err, &refused) || !refused.OnTheWay || !refused.Write ||
				refused.Kind != "a link that leads to nothing" || !strings.HasSuffix(refused.Path, "/"+beneath[:2]) {
				t.Errorf("%s ~/%s = %v, want it refused as ~/%s, a link leading to nothing on the way",
					name, beneath, err, beneath[:2])
			}
		}
	}
	for _, landed := range []string{"nothere/f", "nothere/sub/f"} {
		if got, there := edit.Peek(t, homePath(box, landed)); there {
			t.Errorf("a write through the link left %q at ~/%s", got, landed)
		}
	}
}

// A DIRECTORY CLOSED ON A FILE'S WAY IS REFUSED AS DENIED, by every read and
// write on every backend, as a local box's root refuses it: never read as
// nothing there, never a write's unclassed failure. Where the mode binds
// nothing (the box's user is root), every access goes through.
//
// Mutation: drop the kubernetes walk's look at a directory's search
// permission, and its reads find nothing there.
func testADirectoryClosedOnAFilesWayIsRefusedAsDenied(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	write(t, box, homePath(box, "closed/f"), []byte("x"))
	binds := edit.Close(t, homePath(box, "closed"))
	for name, access := range boxAccesses(box) {
		for _, beneath := range []string{"closed/f", "closed/g", "closed/d/g"} {
			_, err := access(t.Context(), homePath(box, beneath), []byte(name))
			switch {
			case binds && !refusedFor(err, sandbox.PathDenied):
				t.Errorf("%s ~/%s = %v, want it refused as closed to the box's user", name, beneath, err)
			case !binds && err != nil:
				t.Errorf("%s ~/%s = %v, want it through: the directory's mode binds nothing", name, beneath, err)
			}
		}
	}
}
