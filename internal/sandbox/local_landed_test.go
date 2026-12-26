//go:build unix

package sandbox

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/shellword"
)

// landedHost is one engine host whose container boxes run on this host
// ([containerOnHost]), each over the container layer and the volume of every
// other: layer is gone from a container made over a box's volumes, its home
// among them, and df says which of the two a file lies in.
type landedHost struct {
	root, layer, volume, bin string
}

const landedToken = "tok-0123456789"

func newLandedHost(t *testing.T) landedHost {
	t.Helper()
	h := landedHost{root: t.TempDir(), layer: t.TempDir(), volume: t.TempDir(), bin: t.TempDir()}
	writeExecutable(t, filepath.Join(h.bin, "df"), `#!/bin/sh
for f; do :; done
echo 'Filesystem 1024-blocks Used Available Capacity Mounted on'
case $f in `+shellword.Quote(h.layer)+`/*) echo 'overlay 9 1 8 11% /' ;; *) echo '/dev/v 9 1 8 11% /vol' ;; esac
`)
	return h
}

// box is the host's box id, its launch's, handed [landedToken], and the calls
// its runtime logs. A file "bare" beside the runtime leaves the box the
// programs of h.bin alone.
func (h landedHost) box(t *testing.T, id string) (*Local, *containerBox, func() []string) {
	t.Helper()
	dir := t.TempDir()
	local := &Local{opts: LocalOptions{Placement: Container, Image: "img:1"}, root: h.root,
		cli: containerCLI{path: filepath.Join(dir, "docker")}}
	layout, err := local.layout(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{layout.workspace(), layout.records()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeExecutable(t, local.cli.path, `#!/bin/sh
d=`+shellword.Quote(dir)+` PATH=`+shellword.Quote(h.bin)+`:$PATH
[ ! -e "$d/bare" ] || PATH=`+shellword.Quote(h.bin)+`
echo "$1" >> "$d/calls"
case $1 in
container) case "$*" in *SizeRw*) echo 'sha256:img 1024' ;; *) echo 'sha256:img 1000:1000' ;; esac; exit 0 ;;
run)
	for last; do :; done
	exec /bin/sh -c "$(printf '%s\n' "$last" | sed 's|`+h.layer+`|/nonexistent|g; s|`+DefaultHome+`|`+layout.home()+`|g')" ;;
esac
`+strings.TrimPrefix(containerOnHost(layout.home()), "#!/bin/sh\n"))
	if err := writeRecord(layout, setupRecord, []byte("a-key")); err != nil {
		t.Fatal(err)
	}
	madeBy(t, local, layout)
	return local, &containerBox{layout: layout, cli: local.cli, container: local.containerName(id),
		secrets: func() []string { return []string{landedToken} }}, func() []string {
		raw, err := os.ReadFile(filepath.Join(dir, "calls"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return strings.Fields(string(raw))
	}
}

// linked is a file of box's home kept as a link to target, which holds what the
// person left there.
func linked(t *testing.T, box *containerBox, name, target string) string {
	t.Helper()
	if err := os.WriteFile(target, []byte("the person's"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(box.layout.home(), name)); err != nil {
		t.Fatal(err)
	}
	return box.Home() + "/" + name
}

func holds(t *testing.T, target string) string {
	t.Helper()
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// setsUp applies one setup step's files to box, as its launch does.
func setsUp(t *testing.T, box Sandbox, files map[string]string) error {
	t.Helper()
	return ApplySetup(t.Context(), box, []SetupStep{{Name: "auth", Files: files}}, nil)
}

// A KEPT CONTAINER HOLDS NO CREDENTIAL A LINK LED OUT OF ITS HOME: a setup
// step's file holding a value the run was handed and a token the poll wrote are
// emptied where they lie, each keeping its mode, even one the run closed; a
// file no credential is in stays as written, for no step writes it again. One
// that cannot be emptied keeps the box from being kept.
//
// Mutation: record no landing, empty none at the keep, pass over a closed one,
// record every file, or keep the box whatever the emptying said, and a check
// goes red.
func TestAKeptContainerHoldsNoCredentialBeyondItsHome(t *testing.T) {
	t.Parallel()
	h := newLandedHost(t)
	local, box, _ := h.box(t, "box1")
	step, polled, closed, sealed, plain := filepath.Join(h.layer, "netrc"), filepath.Join(h.layer, "token"),
		filepath.Join(h.layer, "closed"), filepath.Join(h.volume, "sealed"), filepath.Join(h.layer, "settings")
	files := map[string]string{linked(t, box, ".netrc", step): "password " + landedToken,
		linked(t, box, ".closed", closed): landedToken, linked(t, box, ".sealed", sealed): landedToken, linked(t, box, ".settings", plain): "color = blue"}
	if err := setsUp(t, box, files); err != nil {
		t.Fatalf("ApplySetup: %v", err)
	}
	if err := ReplaceCredentialFile(t.Context(), box, linked(t, box, ".token", polled), []byte("renewed-since")); err != nil {
		t.Fatalf("the poll's write: %v", err)
	}
	if got := holds(t, step); got != "password "+landedToken {
		t.Fatalf("the step's file holds %q, so this case shows nothing", got)
	}
	if raw, err := readRecord(box.layout, landedRecord); err != nil || strings.Contains(string(raw), "0123456789") {
		t.Errorf("the record of the landings = %q, %v; want the paths and no value", raw, err)
	}
	if err := errors.Join(os.Chmod(closed, 0o400), os.Chmod(sealed, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := local.KeepBox(t.Context(), "box1", []string{landedToken}, nil); err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	for target, want := range map[string]struct {
		content string
		mode    fs.FileMode
	}{step: {"", 0o640}, polled: {"", 0o640}, closed: {"", 0o400}, sealed: {"", 0}, plain: {"color = blue", 0o640}} {
		info, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(target, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := holds(t, target); got != want.content || info.Mode().Perm() != want.mode {
			t.Errorf("%s holds %q (%v) in the kept box, want %q (%v)", filepath.Base(target), got,
				info.Mode().Perm(), want.content, want.mode)
		}
	}
	t.Run("one that cannot be emptied", func(t *testing.T) {
		t.Parallel()
		h := newLandedHost(t)
		local, box, calls := h.box(t, "box1")
		if err := setsUp(t, box, map[string]string{linked(t, box, ".netrc", filepath.Join(h.layer, "netrc")): landedToken}); err != nil {
			t.Fatalf("ApplySetup: %v", err)
		}
		// NO SHELL TO RUN IN: the box's home is gone from under its execs.
		if err := os.RemoveAll(box.layout.home()); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(box.layout.home(), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := local.KeepBox(t.Context(), "box1", []string{landedToken}, nil); err == nil ||
			!strings.Contains(err.Error(), "beyond its home") {
			t.Errorf("KeepBox of a box whose credential stays = %v; want it refused, saying so", err)
		}
		if slices.Contains(calls(), "stop") {
			t.Error("the box that is not kept was stopped for its keep")
		}
	})
}

// A BOX'S END EMPTIES ITS CREDENTIALS IN A MOUNTED VOLUME, which outlasts it,
// without running the box again; and of two boxes over one volume the last to
// end does, by its keep or its end, as the other's run reads the file still. In
// the container's own layer a keep empties whatever another box records.
//
// Mutation: empty nothing at a box's end, resume the box to do it, or empty a
// file another box records, and a check goes red.
func TestABoxsEndEmptiesItsCredentialsInAMountedVolume(t *testing.T) {
	t.Parallel()
	h := newLandedHost(t)
	mounted, own := filepath.Join(h.volume, "netrc"), filepath.Join(h.layer, "own")
	var boxes []*containerBox
	var locals []*Local
	var logs []func() []string
	for _, id := range []string{"box1", "box2", "box3"} {
		local, box, calls := h.box(t, id)
		files := map[string]string{linked(t, box, ".netrc", mounted): landedToken,
			linked(t, box, ".own", own): landedToken}
		if err := setsUp(t, box, files); err != nil {
			t.Fatalf("ApplySetup in %s: %v", id, err)
		}
		boxes, locals, logs = append(boxes, box), append(locals, local), append(logs, calls)
	}
	if err := locals[0].Kill(t.Context(), "box1"); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if _, err := locals[1].KeepBox(t.Context(), "box2", nil, nil); err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	if got := holds(t, mounted); got != landedToken {
		t.Errorf("the volume's file holds %q while box3 still reads it, want its token", got)
	}
	if got := holds(t, own); got != "" {
		t.Errorf("the kept box's own layer holds %q, want nothing", got)
	}
	if err := boxes[2].Close(t.Context()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := holds(t, mounted); got != "" {
		t.Errorf("the volume's file holds %q once every box ended, want nothing", got)
	}
	for _, verb := range []string{"unpause", "start", "exec"} {
		if after := logs[2](); slices.Contains(after[slices.Index(after, "container"):], verb) {
			t.Errorf("the ending box's runtime was asked to %s it: %v", verb, after)
		}
	}
}

// A FILE NO CREDENTIAL WAS WRITTEN TO IS NEVER EMPTIED: a step's write refused
// for a file its person closed leaves nothing recorded, and the box's end
// leaves the file.
//
// Mutation: leave the landing recorded where its write was refused, and its
// record goes red.
func TestARefusedCredentialWriteEmptiesNothing(t *testing.T) {
	t.Parallel()
	h := newLandedHost(t)
	local, box, _ := h.box(t, "box1")
	target := filepath.Join(h.volume, "netrc")
	asked := linked(t, box, ".netrc", target)
	if err := os.Chmod(target, 0o440); err != nil {
		t.Fatal(err)
	}
	if err := setsUp(t, box, map[string]string{asked: landedToken}); err == nil {
		t.Fatal("a step's file over one closed to writes was written")
	}
	if landed, err := landedIn(box.layout); err != nil || len(landed) != 0 {
		t.Errorf("the refused write left the record %+v, %v; want none", landed, err)
	}
	if err := local.Kill(t.Context(), "box1"); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if got := holds(t, target); got != "the person's" {
		t.Errorf("the person's file holds %q after the box's end, want it as it was", got)
	}
}

// A WRITE CUT SHORT LEAVES NO VALUE BESIDE ITS FILE: the stage of one killed
// before its rename is cleared at the box's keep, and at its end by the
// container over its volumes, whoever else records the file it was for.
//
// Mutation: clear no stage at the keep, or at the end, or leave the end's
// container unrun where another box records every file, and a row goes red.
func TestAWriteCutShortLeavesNoStageBeyondTheHome(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ kept, shared bool }{
		"kept": {kept: true}, "ended": {}, "ended beside another box": {shared: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newLandedHost(t)
			target := filepath.Join(h.volume, "netrc")
			if c.shared {
				_, other, _ := h.box(t, "box2")
				if err := setsUp(t, other, map[string]string{linked(t, other, ".netrc", target): landedToken}); err != nil {
					t.Fatalf("the other box's ApplySetup: %v", err)
				}
			}
			local, box, _ := h.box(t, "box1")
			asked, mv := linked(t, box, ".netrc", target), filepath.Join(h.bin, "mv")
			writeExecutable(t, mv, "#!/bin/sh\nkill -9 $PPID\n")
			if err := setsUp(t, box, map[string]string{asked: landedToken}); err == nil {
				t.Fatal("a write killed before its rename was taken for one that landed")
			}
			if err := os.Remove(mv); err != nil {
				t.Fatal(err)
			}
			if got := stagesIn(t, h.volume); len(got) != 1 {
				t.Fatalf("the killed write left the stages %v, so this case shows nothing", got)
			}
			if c.kept {
				if _, err := local.KeepBox(t.Context(), "box1", []string{landedToken}, nil); err != nil {
					t.Fatalf("KeepBox: %v", err)
				}
			} else if err := local.Kill(t.Context(), "box1"); err != nil {
				t.Fatalf("Kill: %v", err)
			}
			if got := stagesIn(t, h.volume); len(got) != 0 {
				t.Errorf("the volume holds the stages %v, want none", got)
			}
		})
	}
}

// stagesIn is the staged writes dir holds.
func stagesIn(t *testing.T, dir string) []string {
	t.Helper()
	stages, err := filepath.Glob(filepath.Join(dir, homeStagedPrefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	return stages
}

// ONE FILE THAT CANNOT BE EMPTIED STOPS NO OTHER, AND IS SAID: one the box's
// user may not open, and one in a directory it may not search, which looks as
// one that is gone. The keep of such a box fails, and its end logs both. Root searches and opens
// everything, so it finds the second and empties it.
//
// Mutation: stop at the first failure, or take a file nobody could look for as
// gone, and a check goes red.
func TestAFileThatCannotBeEmptiedStopsNoOther(t *testing.T) {
	root := os.Geteuid() == 0
	for end, ends := range map[string]func(*Local) error{
		"keep": func(l *Local) error { _, err := l.KeepBox(t.Context(), "box1", []string{landedToken}, nil); return err },
		"end":  func(l *Local) error { return l.Kill(t.Context(), "box1") },
	} {
		logs := captureLogs(t)
		h := newLandedHost(t)
		shut, unseen, open := filepath.Join(h.volume, "a"), filepath.Join(h.volume, "dir", "b"), filepath.Join(h.volume, "c")
		if err := os.Mkdir(filepath.Dir(unseen), 0o700); err != nil {
			t.Fatal(err)
		}
		local, box, _ := h.box(t, "box1")
		if err := setsUp(t, box, map[string]string{linked(t, box, ".a", shut): landedToken,
			linked(t, box, ".b", unseen): landedToken, linked(t, box, ".c", open): landedToken}); err != nil {
			t.Fatalf("ApplySetup: %v", err)
		}
		// CLOSED TO WRITES AND NOT OPENED AGAIN, as a file of another user's is.
		writeExecutable(t, filepath.Join(h.bin, "chmod"), "#!/bin/sh\nexit 1\n")
		if err := os.Chmod(shut, 0o400); err != nil {
			t.Fatal(err)
		}
		dir, err := os.Open(filepath.Dir(unseen))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = dir.Chmod(0o700), dir.Close() }) //nolint:gosec // the case's own directory
		if err = dir.Chmod(0); err != nil {
			t.Fatal(err)
		}
		said := ""
		if err = ends(local); err != nil {
			said = err.Error()
		}
		if end == "end" {
			if err != nil {
				t.Fatalf("Kill: %v", err)
			}
			said = logs.String()
		}
		if got := holds(t, open); got != "" {
			t.Errorf("the %s left %q in the file beside those it cannot empty, want nothing", end, got)
		}
		for _, stuck := range []string{shut + ": it could not be emptied", unseen + ": its directory cannot be searched"} {
			if strings.Contains(said, stuck) == root {
				t.Errorf("the %s says %q; want %q in it (root: %v)", end, said, stuck, root)
			}
		}
	}
}

// ONLY WHAT THE ENGINE WROTE IS EMPTIED, at the keep and at the end: a write
// that failed once its landing was recorded leaves the file there, one changed
// since in a volume is left and said with its path, and a token written again is
// emptied, whichever writing the file holds. IN THE CONTAINER'S OWN LAYER, which
// is nobody's but the box's, one written goes whatever the run made of it.
//
// Mutation: empty a file whatever it holds, keep the first or the last digest
// alone, say a file no write landed in, or judge the box's own layer as a
// volume, and a row goes red.
func TestOnlyWhatTheEngineWroteIsEmptied(t *testing.T) {
	const theirs = "written by its person since"
	adds := func(t *testing.T, _ landedHost, _ *containerBox, _, target string) {
		if err := os.WriteFile(target, []byte(landedToken+"\n"+theirs), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	renews := func(t *testing.T, _ landedHost, box *containerBox, asked, _ string) {
		if err := ReplaceCredentialFile(t.Context(), box, asked, []byte("renewed-since")); err != nil {
			t.Fatalf("the poll's write: %v", err)
		}
	}
	for name, c := range map[string]struct {
		failed bool
		own    bool // in the container's own layer, which goes with a box that ends
		since  func(t *testing.T, h landedHost, box *containerBox, asked, target string)
		want   string
		said   bool
	}{
		"a write that failed":                                {failed: true, want: "the person's"},
		"a write that failed in the box's own layer":         {failed: true, own: true, want: "the person's"},
		"one the run added a line to":                        {since: adds, want: landedToken + "\n" + theirs, said: true},
		"one the run added a line to in the box's own layer": {own: true, since: adds},
		"one its person wrote again": {since: func(t *testing.T, _ landedHost, _ *containerBox, _, target string) {
			if err := os.WriteFile(target, []byte(theirs), 0o640); err != nil {
				t.Fatal(err)
			}
		}, want: theirs, said: true},
		"a renewed token": {since: renews},
		"a renewed token whose first writing is back": {since: func(t *testing.T, h landedHost, box *containerBox, asked, target string) {
			renews(t, h, box, asked, target)
			if err := os.WriteFile(target, []byte(landedToken), 0o640); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		for _, kept := range []bool{true, false} {
			if c.own && !kept {
				continue
			}
			logs := captureLogs(t)
			h := newLandedHost(t)
			local, box, _ := h.box(t, "box1")
			target := filepath.Join(h.volume, "netrc")
			if c.own {
				target = filepath.Join(h.layer, "netrc")
			}
			asked, mv := linked(t, box, ".netrc", target), filepath.Join(h.bin, "mv")
			if c.failed {
				writeExecutable(t, mv, "#!/bin/sh\necho 'mv: No space left on device' >&2\nexit 1\n")
			}
			if err := setsUp(t, box, map[string]string{asked: landedToken}); (err != nil) != c.failed {
				t.Fatalf("%s: ApplySetup = %v", name, err)
			}
			if c.since != nil {
				c.since(t, h, box, asked, target)
			}
			var err error
			if kept {
				_, err = local.KeepBox(t.Context(), "box1", []string{landedToken}, nil)
			} else {
				err = local.Kill(t.Context(), "box1")
			}
			if err != nil {
				t.Fatalf("%s (kept: %v): %v", name, kept, err)
			}
			if got := holds(t, target); got != c.want {
				t.Errorf("%s (kept: %v): the file holds %q, want %q", name, kept, got, c.want)
			}
			said := logs.String()
			if left := strings.Contains(said, "local_sandbox_landing_left") && strings.Contains(said, target); left != c.said ||
				strings.Contains(said, landedToken) || strings.Contains(said, theirs) {
				t.Errorf("%s (kept: %v): the log is %q; want the file said to be left: %v", name, kept, said, c.said)
			}
		}
	}
}

// THE LAST BOX OVER A SHARED FILE EMPTIES IT WHOEVER WROTE IT LAST: a box done
// with it, kept or ended, hands what it knows the file by to the others.
//
// Mutation: hand nothing over, and the token of the box that went first stays.
func TestTheLastBoxOverASharedFileEmptiesWhatAnotherWrote(t *testing.T) {
	t.Parallel()
	for _, kept := range []bool{true, false} {
		h := newLandedHost(t)
		target := filepath.Join(h.volume, "netrc")
		first, one, _ := h.box(t, "box1")
		last, two, _ := h.box(t, "box2")
		for _, w := range []struct {
			box   *containerBox
			token string
		}{{two, "the-last-ones"}, {one, "the-first-ones"}} {
			if err := ReplaceCredentialFile(t.Context(), w.box, linked(t, w.box, ".netrc", target), []byte(w.token)); err != nil {
				t.Fatalf("writing %s's token: %v", w.box.ID(), err)
			}
		}
		var err error
		if kept {
			_, err = first.KeepBox(t.Context(), "box1", nil, nil)
		} else {
			err = first.Kill(t.Context(), "box1")
		}
		if err != nil {
			t.Fatalf("the first box's end (kept: %v): %v", kept, err)
		}
		if got := holds(t, target); got != "the-first-ones" {
			t.Errorf("the file holds %q while the other box reads it (kept: %v), want its token", got, kept)
		}
		if err := last.Kill(t.Context(), "box2"); err != nil {
			t.Fatalf("Kill: %v", err)
		}
		if got := holds(t, target); got != "" {
			t.Errorf("the file holds %q once both boxes are done (kept: %v), want nothing", got, kept)
		}
	}
}

// WHAT ANOTHER BOX WROTE IS SAID, NEVER TAKEN FOR THIS ONE'S: a changed file in a
// volume is logged by the last box that records it, though its own write failed;
// one at the same path in this box's own layer, which the other never wrote, is
// left.
//
// Mutation: drop the other's writing, and nothing is logged; take it for this
// box's, and its own layer's file is emptied.
func TestAFileAnotherBoxWroteIsSaidByTheLast(t *testing.T) {
	logs := captureLogs(t)
	h := newLandedHost(t)
	mounted, own := filepath.Join(h.volume, "netrc"), filepath.Join(h.layer, "own")
	first, one, _ := h.box(t, "box1")
	last, two, _ := h.box(t, "box2")
	if err := setsUp(t, one, map[string]string{linked(t, one, ".netrc", mounted): landedToken,
		linked(t, one, ".own", own): landedToken}); err != nil {
		t.Fatalf("ApplySetup: %v", err)
	}
	links := []string{linked(t, two, ".netrc", mounted), linked(t, two, ".own", own)}
	writeExecutable(t, filepath.Join(h.bin, "mv"), "#!/bin/sh\nexit 1\n")
	for _, asked := range links {
		if err := ReplaceCredentialFile(t.Context(), two, asked, []byte("the-last-ones")); err == nil {
			t.Fatal("a write whose rename fails was taken for one that landed")
		}
	}
	if err := first.Kill(t.Context(), "box1"); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if strings.Contains(logs.String(), "local_sandbox_landing_left") {
		t.Errorf("the first box logged a file the last one still reads: %q", logs.String())
	}
	if _, err := last.KeepBox(t.Context(), "box2", nil, nil); err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	if got := []string{holds(t, mounted), holds(t, own)}; !slices.Equal(got, []string{"the person's", "the person's"}) {
		t.Errorf("the files hold %q, want what stands there since", got)
	}
	if said := logs.String(); strings.Count(said, "local_sandbox_landing_left") != 1 || !strings.Contains(said, mounted) {
		t.Errorf("the log is %q; want the volume's file said to be left, and no other", said)
	}
}

// A BOX THAT CANNOT TELL WHOSE A FILE IS SAYS SO, never passing it for
// another's: with no program that digests, or one that fails, or with a changed
// file whose filesystem it cannot tell, its keep is refused and its end logged,
// each naming the file.
//
// Mutation: read no digest as another's content, or no filesystem as a volume,
// and a row goes red.
func TestAFileThatCannotBeToldIsSaid(t *testing.T) {
	for name, why := range map[string]string{
		"none":  "neither sha256sum nor shasum is here to tell what it holds",
		"fails": "what it holds could not be told",
		"no df": "whether a volume holds it could not be told",
	} {
		logs := captureLogs(t)
		h := newLandedHost(t)
		local, box, _ := h.box(t, "box1")
		target := filepath.Join(h.volume, "netrc")
		if err := setsUp(t, box, map[string]string{linked(t, box, ".netrc", target): landedToken}); err != nil {
			t.Fatalf("ApplySetup: %v", err)
		}
		switch name {
		case "fails":
			writeExecutable(t, filepath.Join(h.bin, "sha256sum"), "#!/bin/sh\nexit 1\n")
		case "no df":
			writeExecutable(t, filepath.Join(h.bin, "df"), "#!/bin/sh\nexit 1\n")
			if err := os.WriteFile(target, []byte(landedToken+"\nmore"), 0o640); err != nil {
				t.Fatal(err)
			}
		default:
			for _, tool := range []string{"cat", "chmod", "mkdir", "rm", "rmdir", "sed"} {
				at, err := exec.LookPath(tool)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(at, filepath.Join(h.bin, tool)); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(local.cli.path), "bare"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		said := target + ": " + why
		if _, err := local.KeepBox(t.Context(), "box1", nil, nil); err == nil || !strings.Contains(err.Error(), said) {
			t.Errorf("%s: KeepBox = %v; want it refused with %q", name, err, said)
		}
		if err := local.Kill(t.Context(), "box1"); err != nil {
			t.Fatalf("%s: Kill: %v", name, err)
		}
		if got := logs.String(); !strings.Contains(got, "local_sandbox_landings_not_emptied") || !strings.Contains(got, said) {
			t.Errorf("%s: the end's log is %q; want %q in it", name, got, said)
		}
	}
}
