//go:build unix

package sandbox

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/shellword"
)

// landedHost is one engine host whose container boxes run on this host
// ([containerOnHost]), each over the container layer and the volume of every
// other: layer is gone from a container made over a box's volumes, and df says
// which of the two a file lies in.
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
// its runtime logs.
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
echo "$1" >> "$d/calls"
case $1 in
container) case "$*" in *SizeRw*) echo 'sha256:img 1024' ;; *) echo 'sha256:img 1000:1000' ;; esac; exit 0 ;;
run)
	for last; do :; done
	exec /bin/sh -c "$(printf '%s\n' "$last" | sed 's|`+h.layer+`|/nonexistent|g')" ;;
esac
`+strings.TrimPrefix(containerOnHost(layout.home()), "#!/bin/sh\n"))
	if err := writeRecord(layout, setupRecord, []byte("a-key")); err != nil {
		t.Fatal(err)
	}
	return local, &containerBox{layout: layout, cli: local.cli, container: local.containerName(id),
		secrets: []string{landedToken}}, func() []string {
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
	step, polled, closed, plain := filepath.Join(h.layer, "netrc"), filepath.Join(h.layer, "token"),
		filepath.Join(h.layer, "closed"), filepath.Join(h.layer, "settings")
	files := map[string]string{linked(t, box, ".netrc", step): "password " + landedToken,
		linked(t, box, ".closed", closed): landedToken, linked(t, box, ".settings", plain): "color = blue"}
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
	if err := os.Chmod(closed, 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := local.KeepBox(t.Context(), "box1", []string{landedToken}); err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	for target, want := range map[string]struct {
		content string
		mode    fs.FileMode
	}{step: {"", 0o640}, polled: {"", 0o640}, closed: {"", 0o400}, plain: {"color = blue", 0o640}} {
		info, err := os.Stat(target)
		if err != nil {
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
		if _, err := local.KeepBox(t.Context(), "box1", []string{landedToken}); err == nil ||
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
	if _, err := locals[1].KeepBox(t.Context(), "box2", nil); err != nil {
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
// for a file its person closed records nothing, so the box's end leaves it.
//
// Mutation: leave the landing recorded where its write was refused, and the
// person's file is emptied.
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
	if err := local.Kill(t.Context(), "box1"); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if got := holds(t, target); got != "the person's" {
		t.Errorf("the person's file holds %q after the box's end, want it as it was", got)
	}
}
