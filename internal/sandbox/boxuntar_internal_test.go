package sandbox

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// tarEntry is one entry of a test archive.
type tarEntry struct {
	name, link, body string
	kind             byte
	mode             int64
	uid              int
}

// archived is the time every test entry is stamped with.
var archived = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// rawTar is entries as one gzip'd tar, exactly as given.
func rawTar(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{Name: e.name, Linkname: e.link, Typeflag: e.kind, Mode: mode, ModTime: archived,
			Size: int64(len(e.body)), Uid: e.uid, Gid: e.uid}
		if e.kind != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if e.kind == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := errors.Join(tw.Close(), zw.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// meta is v as an archive's JSON entry named name.
func meta(t *testing.T, name string, v any) tarEntry {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return tarEntry{name: name, kind: tar.TypeReg, body: string(body), mode: 0o600}
}

// tarOf is an archive of a whole home holding entries, each relative name
// beneath the archive's home, between its head and its end.
func tarOf(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	all := []tarEntry{meta(t, boxHeadName, boxHead{Format: boxArchiveFormat, Base: executorkeep.BoxBaseWhole})}
	for _, e := range entries {
		if !filepath.IsAbs(e.name) {
			e.name = boxHomeDir + "/" + e.name
		}
		all = append(all, e)
	}
	return rawTar(t, append(all, meta(t, boxEndName, boxEnd{}))...)
}

var roomy = untarLimits{Entries: 100, Bytes: 1 << 20}

// stagingIn is a staging directory beside an outside one, opened as a root.
func stagingIn(t *testing.T) (*os.Root, string, string) {
	t.Helper()
	dir := t.TempDir()
	stage, outside := filepath.Join(dir, "stage"), filepath.Join(dir, "outside")
	for _, d := range []string{stage, outside} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(stage)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root, stage, outside
}

// AN ARCHIVED BOX WRITES ONLY BENEATH ITS STAGING DIRECTORY AND THROUGH NO LINK
// (ADR-0204): an absolute name, a name through `..`, a hard link out or to a
// link, and a write through any link the archive wrote, out or back inside,
// are each refused as such (its box released as corrupt, never tried again),
// and nothing lands outside. A run writes any name and link into its home.
//
// Mutation: drop localName's check with untar.local's home prefix (each alone
// refuses these), the link walk, the hard link's written-file check, or write
// through the plain filesystem rather than the root, and a case goes red.
func TestAnArchivedBoxWritesOnlyBeneathItsStaging(t *testing.T) {
	t.Parallel()
	for name, entries := range map[string]func(outside string) []tarEntry{
		"an absolute name": func(outside string) []tarEntry {
			return []tarEntry{{name: filepath.Join(outside, "evil"), kind: tar.TypeReg, body: "x"}}
		},
		"a name through ..": func(string) []tarEntry {
			return []tarEntry{{name: "a/../../../outside/evil", kind: tar.TypeReg, body: "x"}}
		},
		"a hard link to a path outside": func(string) []tarEntry {
			return []tarEntry{{name: "evil", kind: tar.TypeLink, link: "../outside/victim"}}
		},
		"a write through a link out": func(outside string) []tarEntry {
			return []tarEntry{
				{name: "out", kind: tar.TypeSymlink, link: outside},
				{name: "out/evil", kind: tar.TypeReg, body: "x"},
			}
		},
		"a directory through a link out": func(string) []tarEntry {
			return []tarEntry{
				{name: "out", kind: tar.TypeSymlink, link: "../../outside"},
				{name: "out/sub/", kind: tar.TypeDir, mode: 0o755},
			}
		},
		"a write through a link inside": func(string) []tarEntry {
			return []tarEntry{
				{name: "real/", kind: tar.TypeDir, mode: 0o755},
				{name: "alias", kind: tar.TypeSymlink, link: "real"},
				{name: "alias/evil", kind: tar.TypeReg, body: "x"},
			}
		},
		"a hard link to a link": func(outside string) []tarEntry {
			return []tarEntry{
				{name: "out", kind: tar.TypeSymlink, link: filepath.Join(outside, "victim")},
				{name: "evil", kind: tar.TypeLink, link: "home/out"},
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, stage, outside := stagingIn(t)
			if err := os.WriteFile(filepath.Join(outside, "victim"), []byte("v"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := untarBox(t.Context(), root, bytes.NewReader(tarOf(t, entries(outside)...)),
				roomy); !errors.Is(err, errUntarRefused) {
				t.Fatalf("the archive was restored, or failed as one that may pass: %v", err)
			}
			got, err := os.ReadDir(outside)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Name() != "victim" {
				t.Fatalf("the restore wrote outside its staging: %v", got)
			}
			if fi, err := os.Lstat(filepath.Join(outside, "victim")); err != nil || !fi.Mode().IsRegular() ||
				fi.Size() != 1 {
				t.Fatalf("the file outside changed: %v %v", fi, err)
			}
			if _, err := os.Lstat(filepath.Join(stage, boxHomeDir, "real", "evil")); err == nil {
				t.Fatal("the restore wrote through a link inside its staging")
			}
		})
	}
}

// A BOX'S HOME COMES BACK AS IT WAS ARCHIVED: its files with their permission
// bits and mtimes (the next archive's delta compares by them), its hard links
// as one file, its links verbatim, an absolute one too, and a read-only
// directory with the files the archive put in it.
//
// Mutation: drop the hard link case, apply a directory's mode before its
// files, skip a file's mtime, or resolve a link's target, and this goes red.
func TestABoxsHomeComesBackAsItWasArchived(t *testing.T) {
	t.Parallel()
	root, stage, _ := stagingIn(t)
	archive := tarOf(t,
		tarEntry{name: "ro/", kind: tar.TypeDir, mode: 0o555},
		tarEntry{name: "ro/inside", kind: tar.TypeReg, body: "kept", mode: 0o640},
		tarEntry{name: "bin/tool", kind: tar.TypeReg, body: "#!/bin/sh\n", mode: 0o755},
		tarEntry{name: "bin/same", kind: tar.TypeLink, link: "home/bin/tool"},
		tarEntry{name: ".venv/bin/python", kind: tar.TypeSymlink, link: "/usr/bin/python3"},
	)
	got, err := untarBox(t.Context(), root, bytes.NewReader(archive), roomy)
	if err != nil {
		t.Fatal(err)
	}
	if got.Entries != 5 || got.Bytes != int64(len("kept")+len("#!/bin/sh\n")) ||
		got.Head.Base != executorkeep.BoxBaseWhole {
		t.Errorf("untarred %+v", got)
	}
	home := filepath.Join(stage, boxHomeDir)
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(home, "ro"), 0o700) })
	for name, mode := range map[string]os.FileMode{"ro/inside": 0o640, "bin/tool": 0o755} {
		fi, err := os.Lstat(filepath.Join(home, name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != mode || !fi.ModTime().Equal(archived) {
			t.Errorf("%s: mode %v at %v, want %v at %v", name, fi.Mode(), fi.ModTime(), mode, archived)
		}
	}
	if fi, _ := os.Lstat(filepath.Join(home, "ro")); fi.Mode().Perm()&0o200 == 0 || !fi.ModTime().Equal(archived) {
		t.Errorf("ro: mode %v at %v, which the restore cannot clear", fi.Mode(), fi.ModTime())
	}
	a, _ := os.Stat(filepath.Join(home, "bin/tool"))
	b, _ := os.Stat(filepath.Join(home, "bin/same"))
	if !os.SameFile(a, b) {
		t.Error("the hard link came back as two files")
	}
	if link, err := os.Readlink(filepath.Join(home, ".venv/bin/python")); err != nil || link != "/usr/bin/python3" {
		t.Errorf("the absolute link reads %q, %v, want it verbatim", link, err)
	}
}

// A RESTORED FILE HOLDS ITS PERMISSION BITS ALONE, AND IS THIS PROCESS'S: a
// setuid, setgid or sticky bit an archive states is dropped, and an owner it
// states is never taken, so a box's run cannot leave the next node a file that
// runs as anyone else.
//
// Mutation: apply the header's whole mode, or chown to the header's owner, and
// this goes red.
func TestARestoredFileHoldsItsPermissionBitsAloneAndIsThisProcesss(t *testing.T) {
	t.Parallel()
	root, stage, _ := stagingIn(t)
	archive := tarOf(t,
		tarEntry{name: "suid", kind: tar.TypeReg, body: "x", mode: 0o4755, uid: 4242},
		tarEntry{name: "sgid", kind: tar.TypeReg, body: "x", mode: 0o2750, uid: 4242},
		tarEntry{name: "sticky/", kind: tar.TypeDir, mode: 0o1777, uid: 4242},
	)
	if _, err := untarBox(t.Context(), root, bytes.NewReader(archive), roomy); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]os.FileMode{"suid": 0o755, "sgid": 0o750, "sticky": os.ModeDir | 0o777} {
		fi, err := os.Lstat(filepath.Join(stage, boxHomeDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != want {
			t.Errorf("%s: mode %v, want %v", name, fi.Mode(), want)
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
			t.Errorf("%s: owned by %d, want this process's %d", name, st.Uid, os.Getuid())
		}
	}
}

// truncated is a reader whose stream fails once its bytes are read, as a
// sealed stream cut before its last chunk does.
type truncated struct{ r io.Reader }

var errCut = errors.New("sealed stream cut short")

func (c truncated) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if errors.Is(err, io.EOF) {
		return n, errCut
	}
	return n, err
}

// A RESTORE IS NOT WHOLE UNTIL ITS SEALED STREAM ENDS WHOLE: the archive inside
// may end before the stream's last chunk is checked, so the untar reads on to
// the stream's end, and a stream failing there fails the untar. Mutation:
// return at the archive's own end, and this goes red.
func TestARestoreIsNotWholeUntilItsStreamEndsWhole(t *testing.T) {
	t.Parallel()
	root, _, _ := stagingIn(t)
	archive := append(tarOf(t, tarEntry{name: "a", kind: tar.TypeReg, body: "x"}), make([]byte, 1024)...)
	_, err := untarBox(t.Context(), root, truncated{bytes.NewReader(archive)}, roomy)
	if !errors.Is(err, errCut) {
		t.Fatalf("untar = %v, want the stream's end refused", err)
	}
}

// AN ARCHIVE PAST ITS BOUNDS OR OUT OF ITS SHAPE IS REFUSED, not written to the
// node's disk: too many entries, too many bytes, a duplicate name, a device, no
// head first, an entry after its end, no end, or a name outside its home.
func TestAnArchivePastItsBoundsIsRefused(t *testing.T) {
	t.Parallel()
	head := func(t *testing.T) tarEntry {
		return meta(t, boxHeadName, boxHead{Format: boxArchiveFormat, Base: executorkeep.BoxBaseWhole})
	}
	end := func(t *testing.T) tarEntry { return meta(t, boxEndName, boxEnd{}) }
	for name, tc := range map[string]struct {
		lim     untarLimits
		archive func(t *testing.T) []byte
	}{
		"more entries": {untarLimits{Entries: 1, Bytes: 1 << 20}, func(t *testing.T) []byte {
			return tarOf(t, tarEntry{name: "a", kind: tar.TypeReg}, tarEntry{name: "b", kind: tar.TypeReg})
		}},
		"more bytes": {untarLimits{Entries: 10, Bytes: 3}, func(t *testing.T) []byte {
			return tarOf(t, tarEntry{name: "a", kind: tar.TypeReg, body: "ab"},
				tarEntry{name: "b", kind: tar.TypeReg, body: "cd"})
		}},
		"a duplicate": {roomy, func(t *testing.T) []byte {
			return tarOf(t, tarEntry{name: "a", kind: tar.TypeReg, body: "1"},
				tarEntry{name: "a", kind: tar.TypeReg, body: "2"})
		}},
		"a device": {roomy, func(t *testing.T) []byte { return tarOf(t, tarEntry{name: "null", kind: tar.TypeChar}) }},
		"no head first": {roomy, func(t *testing.T) []byte {
			return rawTar(t, tarEntry{name: "home/a", kind: tar.TypeReg}, head(t), end(t))
		}},
		"an entry after the end": {roomy, func(t *testing.T) []byte {
			return rawTar(t, head(t), end(t), tarEntry{name: "home/a", kind: tar.TypeReg})
		}},
		"no end": {roomy, func(t *testing.T) []byte {
			return rawTar(t, head(t), tarEntry{name: "home/a", kind: tar.TypeReg})
		}},
		"a name outside the home": {roomy, func(t *testing.T) []byte {
			return rawTar(t, head(t), tarEntry{name: "crewlet-box/extra", kind: tar.TypeReg}, end(t))
		}},
		"another format": {roomy, func(t *testing.T) []byte {
			return rawTar(t, meta(t, boxHeadName, boxHead{Format: boxArchiveFormat + 1,
				Base: executorkeep.BoxBaseWhole}), end(t))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, _, _ := stagingIn(t)
			if _, err := untarBox(t.Context(), root, bytes.NewReader(tc.archive(t)), tc.lim); !errors.Is(err,
				errUntarRefused) {
				t.Fatalf("untar = %v, want it refused", err)
			}
		})
	}
}

// copiedAt writes the record a box's home is held against from, and is its
// change time: what a file of the home changed after its copy is no earlier
// than.
func copiedAt(t *testing.T, record string) unix.Timespec {
	t.Helper()
	if err := os.WriteFile(record, []byte("key-1"), 0o600); err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	if err := unix.Lstat(record, &st); err != nil {
		t.Fatal(err)
	}
	return st.Ctim
}

// writeTree writes files (name to body; a body starting "->" a link) beneath
// dir, each at archived.
func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if target, ok := strings.CutPrefix(body, "->"); ok {
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, archived, archived); err != nil {
			t.Fatal(err)
		}
	}
}

// treeOf is every file beneath dir to its body, or "->target" for a link.
func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() && d.Type()&os.ModeSymlink == 0 {
			return err // a pipe is read by nobody: opening one would wait for a writer
		}
		rel, _ := filepath.Rel(dir, p)
		if d.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			out[rel] = "->" + target
			return err
		}
		body, err := os.ReadFile(p)
		out[rel] = string(body)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A BOX SEALED AGAINST ITS CACHED HOME COMES BACK WHOLE OVER A NEW ONE: the
// archive holds only what differs from the cached home and the paths deleted
// from it, and a new box of the same setup restored from it holds exactly the
// box's home, its temporary files and its pipe aside, the pipe told in its
// end. A file rewritten to the cached one's size and time (as npm stamps
// every file) is changed all the same: its change time is after the copy's.
//
// Mutation: drop the deleted paths from the end, compare without the change
// time, write the unchanged files too, or leave the merge's replaced entries in
// place, and this goes red.
func TestABoxSealedAgainstItsCachedHomeComesBackWhole(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	base, home, fresh := filepath.Join(dir, "base"), filepath.Join(dir, "box", "home"),
		filepath.Join(dir, "next", "home")
	cached := map[string]string{"tool/bin": "v1", "tool/lib/a": "a", "tool/lib/b": "b", "keep": "same",
		"gone/x": "x", "link": "->tool/bin"}
	writeTree(t, base, cached)
	writeTree(t, home, cached)
	writeTree(t, fresh, cached)
	since := copiedAt(t, filepath.Join(dir, "box", "record"))
	if err := os.RemoveAll(filepath.Join(home, "gone")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(home, "tool/lib/b")); err != nil {
		t.Fatal(err)
	}
	writeTree(t, home, map[string]string{"tool/bin": "v2", "work/main.go": "package main", ".tmp/scratch": "t"})
	if err := os.Remove(filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	writeTree(t, home, map[string]string{"link": "->/usr/bin/env"})
	if err := syscall.Mkfifo(filepath.Join(home, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	var sealed bytes.Buffer
	_, made, err := makeBoxArchive(t.Context(), &sealed, home, &heldAgainst{dir: base, key: "key-1", since: since})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"gone", "tool/lib/b"}; !slices.Equal(made.Deleted, want) || made.Pipes != 1 {
		t.Errorf("the archive's end is %+v, want deleted %v and one pipe", made, want)
	}

	stage := filepath.Join(dir, "stage")
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	staged, err := root.OpenRoot("stage")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = staged.Close() }()
	got, err := untarBox(t.Context(), staged, &sealed, roomy)
	if err != nil {
		t.Fatal(err)
	}
	if got.Head.Base != executorkeep.BoxBaseDelta || got.Head.BaseKey != "key-1" {
		t.Errorf("the archive's head is %+v, want a delta against key-1", got.Head)
	}
	held := treeOf(t, filepath.Join(stage, boxHomeDir))
	for _, name := range []string{"tool/bin", "link", "work/main.go"} {
		if _, ok := held[name]; !ok {
			t.Errorf("the archive holds %v, without the changed %s", held, name)
		}
	}
	// EVERY FILE CHANGED BEFORE THE RECORD, as a reader sealing long after
	// finds them, is held by its attributes alone: the unchanged ones stay out.
	var again bytes.Buffer
	if _, _, err := makeBoxArchive(t.Context(), &again, home, &heldAgainst{dir: base, key: "key-1",
		since: unix.Timespec{Sec: 1 << 40}}); err != nil {
		t.Fatal(err)
	}
	second, _, _ := stagingIn(t)
	if _, err := untarBox(t.Context(), second, &again, roomy); err != nil {
		t.Fatal(err)
	}
	if got, want := treeOf(t, filepath.Join(second.Name(), boxHomeDir)), map[string]string{
		"link": "->/usr/bin/env", "work/main.go": "package main"}; !maps.Equal(got, want) {
		t.Errorf("an archive by attributes alone holds %v, want %v", got, want)
	}
	if err := mergeHome(t.Context(), root, filepath.Join("stage", boxHomeDir), filepath.Join("next", "home"),
		got.End.Deleted); err != nil {
		t.Fatal(err)
	}
	want := treeOf(t, home)
	delete(want, ".tmp/scratch")
	if got := treeOf(t, fresh); !maps.Equal(got, want) {
		t.Errorf("the restored home is\n%v\nwant\n%v", got, want)
	}
}

// A MERGE FOLLOWS NO LINK THE HOME HOLDS: a staged directory where the home
// holds a link replaces the link, and a deleted path beneath a link removes
// nothing, so a restore writes and removes only beneath the home whatever its
// new box's home links to.
//
// Mutation: descend into a home entry without checking it is a directory, or
// remove a deleted path without walking its parents, and the outside changes.
func TestAMergeFollowsNoLinkTheHomeHolds(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside")
	writeTree(t, outside, map[string]string{"victim": "v", "y": "y"})
	writeTree(t, filepath.Join(dir, "next", "home"), map[string]string{"lib": "->" + outside,
		"other": "->" + outside})
	writeTree(t, filepath.Join(dir, "stage", "home"), map[string]string{"lib/x": "x"})
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := mergeHome(t.Context(), root, filepath.Join("stage", "home"), filepath.Join("next", "home"),
		[]string{"other/y"}); err != nil {
		t.Fatal(err)
	}
	if got, want := treeOf(t, outside), map[string]string{"victim": "v", "y": "y"}; !maps.Equal(got, want) {
		t.Errorf("the outside is %v after the merge, want %v", got, want)
	}
	if fi, err := os.Lstat(filepath.Join(dir, "next", "home", "lib")); err != nil || !fi.IsDir() {
		t.Errorf("the home's link was not replaced by the staged directory: %v %v", fi, err)
	}
}

// A DELETED PATH STAYS BENEATH THE HOME: a restore's end names the paths its
// box deleted, written by whoever ran in it, so one through `..` or absolute
// is refused as an untar's names are, and nothing beside the home is removed.
//
// Mutation: drop localName's local check, and a deletion leaves the home.
func TestADeletedPathStaysBeneathTheHome(t *testing.T) {
	t.Parallel()
	for _, deleted := range []string{"../records/kept", "a/../../records/kept", "/records/kept"} {
		t.Run(deleted, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeTree(t, filepath.Join(dir, "next"), map[string]string{"records/kept": "k", "home/a/f": "f"})
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			if err := mergeHome(t.Context(), root, "", filepath.Join("next", "home"),
				[]string{deleted}); !errors.Is(err, errUntarRefused) {
				t.Errorf("a deletion of %q merged: %v, want refused", deleted, err)
			}
			if got := treeOf(t, filepath.Join(dir, "next")); got["records/kept"] != "k" {
				t.Errorf("the deletion of %q removed beside the home: %v", deleted, got)
			}
		})
	}
}
