package executor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// codexThread is the thread of the rollout fixture ([codexRolloutFixture]).
const codexThread = "01a1ff62-fbda-7aa2-af57-6c0abeb8e50b"

// codexOwnPath is where codexBox's rollout stands under sessions/, as Codex
// names one, and so the member it is packed as.
const codexOwnPath = "2026/11/21/rollout-2026-11-21T18-33-59-" + codexThread + ".jsonl"

// codexRenewer is a stand-in note helper that records the argv it is run with beside itself. It knows no word for the home's
// settings, which the script then writes by itself.
const codexRenewer = "#!/bin/sh\ncase $2 in settings-*) exit 2;; esac\nprintf '%s\\n' \"$@\" > \"$0.argv\"\n"

// codexBox is a box home with Codex's rollout of codexThread written where
// Codex dates it, holding rollout.
func codexBox(t *testing.T, rollout []byte) Paths {
	t.Helper()
	p := Paths{Home: t.TempDir()}
	dir := filepath.Join(p.CodexSessions(), "2026", "11", "21")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, config := range map[string]string{p.CodexConfig(): "continued\n", p.CodexConfigFresh(): "fresh\n"} {
		if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A STAND-IN NOTE HELPER whose codex-renew renews the rollout as it is,
	// recording its argv beside itself: the gate's renew is its own case.
	writeHostProgram(t, p.CodexNoteHelper(), []byte(codexRenewer), 0o600)
	if rollout != nil {
		name := filepath.Join(dir, "rollout-2026-11-21T18-33-59-"+codexThread+".jsonl")
		if err := os.WriteFile(name, rollout, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// codexShell runs script with sh in dir, and returns its stdout, stderr and
// exit status.
func codexShell(t *testing.T, dir, script string) (string, string, int) {
	t.Helper()
	cmd := exec.Command("sh", "-c", script) //nolint:gosec // the script under test
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return stdout.String(), stderr.String(), exit.ExitCode()
	case err != nil:
		t.Fatalf("run the script: %v", err)
	}
	return stdout.String(), stderr.String(), 0
}

// codexGate runs the session gate for session in p's box, from dir, wired
// for a fresh session where rewired, on a box whose Codex is the supported
// release, and returns what it named: sid, k and w.
func codexGate(t *testing.T, p Paths, dir string, session Session, rewired bool) (s, k, w, stderr string) {
	t.Helper()
	return codexGateOn(t, p, dir, session, rewired, "codex-cli "+codexCarryRelease)
}

// codexGateOn is [codexGate] on a box whose `codex --version` printed version.
func codexGateOn(t *testing.T, p Paths, dir string, session Session, rewired bool,
	version string) (s, k, w, stderr string) {
	t.Helper()
	out, errText, code := codexShell(t, dir, codexPrinted(version)+
		codexGateScript(session, p, rewired)+`printf '%s\n%s\n%s\n' "$sid" "$k" "$w"`)
	if code != 0 {
		t.Fatalf("the gate exited %d: %s", code, errText)
	}
	lines := strings.SplitN(out, "\n", 3)
	if len(lines) != 3 {
		t.Fatalf("the gate printed %q", out)
	}
	return lines[0], lines[1], strings.TrimSuffix(lines[2], "\n"), errText
}

// codexGateScript is the gate as a run's script has it, behind what puts the run's configuration in
// the home ([launchedStands]).
func codexGateScript(session Session, p Paths, rewired bool) string {
	return launchedStands(p.codexSettings(), p) + codexSessionGate(session, p, rewired)
}

// codexPrinted is the script's reading of a box whose `codex --version`
// printed version ([codexReleaseParse]).
func codexPrinted(version string) string {
	return "v=" + shellword.Quote(version) + "\n" + codexReleaseParse()
}

// codexMembers is every member of a gzipped tar and its content, by name.
func codexMembers(t *testing.T, archive []byte) map[string]string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("the archive is not gzip: %v", err)
	}
	tr := tar.NewReader(zr)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("reading the archive's members: %v", err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("reading %s: %v", h.Name, err)
		}
		out[h.Name] = string(body)
	}
}

// codexFile is path's content, failing the test where it cannot be read.
func codexFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A CODEX SESSION PACKED IN ONE BOX IS RESUMED FROM A FRESH CODEX_HOME IN
// ANOTHER CWD: the run's capture packs the rollout's whole lines as the one
// member, its digest kept; the gate of a box that holds nothing restores it
// at the path it had in the first box, records its digest and names the thread
// to resume. In a home whose Codex never saw the thread a resume needs nothing
// else and no matching cwd (measured on 0.171.0).
//
// Mutation: pack the torn tail, pack under another member name, restore at
// another path, or skip the digest, and a case below fails.
func TestACodexSessionPackedInOneBoxIsResumedFromAFreshCodexHome(t *testing.T) {
	t.Parallel()
	whole := codexRolloutFixture(t)
	from := codexBox(t, append(append([]byte(nil), whole...), `{"type":"response_item","pay`...))
	_, errText, code := codexShell(t, from.Home, "sid="+codexThread+" packed=\n"+codexCapture(from)+
		`[ -n "$packed" ] || exit 9`)
	if code != 0 {
		t.Fatalf("the capture exited %d: %s", code, errText)
	}
	archive := codexFile(t, from.SessionCapture())
	members := codexMembers(t, archive)
	if len(members) != 1 || members[codexOwnPath] != string(whole) {
		t.Fatalf("the capture holds %d members, want the rollout's whole lines as %s", len(members),
			codexOwnPath)
	}
	if !strings.Contains(string(codexFile(t, from.SessionDigests())), codexThread+" ") {
		t.Error("the capture kept no digest of its archive")
	}

	to := codexBox(t, nil)
	if err := os.WriteFile(to.SessionCarried(), archive, 0o600); err != nil {
		t.Fatal(err)
	}
	s, k, w, _ := codexGate(t, to, t.TempDir(), Session{ID: codexThread, Continues: true}.by(codexCarryRelease), false)
	if s != codexThread || k != "yes" || w != "" {
		t.Fatalf("the gate named %q continued %q why %q, want the carried thread continued", s, k, w)
	}
	if got := codexFile(t, codexDated(to)); !bytes.Equal(got, whole) {
		t.Error("the restored rollout is not the packed one")
	}
	found, _, _ := codexShell(t, t.TempDir(), codexRolloutPath(to, codexThread))
	if strings.TrimSpace(found) != codexDated(to) {
		t.Errorf("the locator found %q, not the restored rollout", found)
	}
	if _, err := os.Stat(to.SessionCarried()); !errors.Is(err, os.ErrNotExist) {
		t.Error("the carried archive is left in the box")
	}
	if !strings.Contains(string(codexFile(t, to.SessionDigests())), codexThread+" ") {
		t.Error("the restore recorded no digest of what it restored")
	}
}

// A CODEX SAVE IS THE ROLLOUT'S WHOLE LINES AS THEY STAND: Codex appends, so a
// pack beside a working Codex copies a prefix of the session and never the
// line being written, and a later save holds what the earlier one did and
// more. A box with no rollout of the thread, or none with a whole line, has
// nothing to pack, which is no failure.
//
// Mutation: copy the file whole, or exit packFailed where there is nothing,
// and a case below fails.
func TestACodexSaveIsTheRolloutsWholeLinesAsTheyStand(t *testing.T) {
	t.Parallel()
	whole := codexRolloutFixture(t)
	p := codexBox(t, append(append([]byte(nil), whole...), `{"type":"event_msg","pa`...))
	save, err := Codex{}.PackSave(p, sessionRecord{id: codexThread}, p.SessionSaveStaging("t", "1"),
		p.SessionSave("t", "1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, errText, code := codexShell(t, p.Home, save); code != 0 {
		t.Fatalf("the save exited %d: %s", code, errText)
	}
	members := codexMembers(t, codexFile(t, p.SessionSave("t", "1")))
	if members[codexOwnPath] != string(whole) {
		t.Error("the save is not the rollout's whole lines")
	}

	for name, rollout := range map[string][]byte{"none": nil, "no whole line": []byte(`{"type":"sess`)} {
		empty := codexBox(t, rollout)
		pack := Codex{}.Pack(empty, codexThread, empty.SessionPackStaging("p"), empty.SessionPackHeld("p"), true)
		if _, errText, code := codexShell(t, empty.Home, pack); code != packNothing {
			t.Errorf("%s: the pack exited %d (%s), want packNothing", name, code, errText)
		}
	}
	if _, err := (Codex{}).PackSave(p, sessionRecord{}, "x", "y"); err == nil {
		t.Error("a save of a record naming no session was made")
	}
}

// A BOX'S OWN CODEX COPY IS KEPT ONLY WHERE IT HOLDS THE CARRIED ARCHIVE: a
// copy that went on past the archive (its digest among the box's) is resumed
// as it stands; one that does not hold it is replaced, and a copy Codex was cut
// off in is replaced whatever it holds. THE FILE KEEPS ITS PATH, which Codex's
// own state database names, and is the thread's only one: another rollout of it
// under sessions/ gives way to a link to it.
//
// Mutation: restore over a copy that holds the archive, restore under another
// name, leave a second copy, or ignore Replaces, and a case below fails.
func TestABoxsOwnCodexCopyIsKeptOnlyWhereItHoldsTheCarriedArchive(t *testing.T) {
	t.Parallel()
	whole := codexRolloutFixture(t)
	packed := codexBox(t, whole)
	if _, errText, code := codexShell(t, packed.Home, "sid="+codexThread+" packed=\n"+codexCapture(packed)); code != 0 {
		t.Fatalf("the capture exited %d: %s", code, errText)
	}
	archive := codexFile(t, packed.SessionCapture())
	digests := codexFile(t, packed.SessionDigests())
	wentOn := append(append([]byte(nil), whole...), `{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"...)
	for _, c := range []struct {
		name     string
		held     bool
		replaces bool
		want     []byte
		restored bool
	}{
		{name: "held", held: true, want: wentOn},
		{name: "not held", want: whole, restored: true},
		{name: "cut off", held: true, replaces: true, want: whole, restored: true},
	} {
		p := codexBox(t, wentOn)
		if c.held {
			if err := os.WriteFile(p.SessionDigests(), digests, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		second := filepath.Join(p.CodexSessions(), "rollout-2026-12-01T00-00-00-"+codexThread+".jsonl")
		if err := os.WriteFile(second, wentOn, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p.SessionCarried(), archive, 0o600); err != nil {
			t.Fatal(err)
		}
		s, k, w, _ := codexGate(t, p, p.Home, Session{ID: codexThread, Continues: true, Replaces: c.replaces}.by(codexCarryRelease), false)
		if s != codexThread || k != "yes" || w != "" {
			t.Fatalf("%s: the gate named %q continued %q why %q", c.name, s, k, w)
		}
		found, _, _ := codexShell(t, p.Home, codexRolloutPath(p, codexThread))
		if strings.TrimSpace(found) != codexDated(p) {
			t.Errorf("%s: the resume finds %q, want the path Codex gave it, %s", c.name, found, codexDated(p))
		}
		if got := codexFile(t, codexDated(p)); !bytes.Equal(got, c.want) {
			t.Errorf("%s: the resume finds %d bytes, want %d", c.name, len(got), len(c.want))
		}
		if to, _ := os.Readlink(second); (to == codexDated(p)) != c.restored {
			t.Errorf("%s: the second copy's path links to %q, want a link to the restored one: %v", c.name, to, c.restored)
		}
	}
}

// EVERY PATH A CODEX COPY WAS AT OPENS THE RESTORED ONE: the box's Codex opens
// the path its own database names, a person's own directory where it first saw
// the file there, and refuses the thread where that file is gone. A compressed
// copy's plain name links, as the database names that one; the restored path
// itself is the file, and the thread's only one to the pack's and the live
// count's search. A later restore points an earlier link anew, one that led
// nowhere too.
//
// Mutation: remove a copy and leave no link, link a compressed copy's own name,
// link the restored path to itself, or pass links over in a restore, and this
// goes red.
func TestEveryPathACodexCopyWasAtOpensTheRestoredOne(t *testing.T) {
	t.Parallel()
	whole := codexRolloutFixture(t)
	packed := codexBox(t, whole)
	if _, errText, code := codexShell(t, packed.Home, "sid="+codexThread+" packed=\n"+codexCapture(packed)); code != 0 {
		t.Fatalf("the capture exited %d: %s", code, errText)
	}
	p, name := codexBox(t, nil), path.Base(codexOwnPath)
	at := func(rel string) string { return filepath.Join(p.CodexSessions(), rel) }
	for _, rel := range []string{"my old runs/" + name, "it's older/" + name + ".zst", codexOwnPath + ".zst"} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(at(rel)), 0o700), os.WriteFile(at(rel), []byte("old\n"), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	stale := "stale/" + name
	if err := errors.Join(os.Mkdir(filepath.Dir(at(stale)), 0o700), os.Symlink(at("nowhere"), at(stale))); err != nil {
		t.Fatal(err)
	}
	for _, turn := range []string{"first", "second"} {
		if err := errors.Join(os.WriteFile(p.SessionCarried(), codexFile(t, packed.SessionCapture()), 0o600),
			os.WriteFile(p.CodexConfig(), []byte("continued\n"), 0o600), os.RemoveAll(p.SessionDigests())); err != nil {
			t.Fatal(err)
		}
		if _, k, w, _ := codexGate(t, p, p.Home, Session{ID: codexThread, Continues: true}.by(codexCarryRelease), false); k != "yes" {
			t.Fatalf("%s restore: continued %q because %q", turn, k, w)
		}
		for _, rel := range []string{"my old runs/" + name, "it's older/" + name, stale} {
			if to, err := os.Readlink(at(rel)); err != nil || to != codexDated(p) {
				t.Errorf("%s restore: %s links to %q (%v), want the restored rollout", turn, rel, to, err)
			}
		}
		for _, gone := range []string{"it's older/" + name + ".zst", codexOwnPath + ".zst"} {
			if _, err := os.Lstat(at(gone)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s restore: %s is left: %v", turn, gone, err)
			}
		}
		if info, err := os.Lstat(codexDated(p)); err != nil || !info.Mode().IsRegular() {
			t.Errorf("%s restore: the restored rollout is no plain file: %v", turn, err)
		}
		found, _, _ := codexShell(t, p.Home, "find "+shellword.Quote(p.CodexSessions())+" -type f")
		if strings.TrimSpace(found) != codexDated(p) {
			t.Errorf("%s restore: the thread is these files, want its restored rollout alone:\n%s", turn, found)
		}
		if got := codexFile(t, at("my old runs/"+name)); !bytes.Equal(got, whole) {
			t.Errorf("%s restore: the old path opens %d bytes, want the restored rollout's %d", turn, len(got), len(whole))
		}
	}
}

// A CODEX COPY A PERSON MOVED CONTINUES, HOWEVER OFTEN THEY MOVE IT: each run
// finds the file wherever under sessions/ it is, puts it back at the path Codex
// gave it, which is then the one its database names, links every place it was
// moved to, and renews it there. Codex records the path a link leads to, so
// a copy kept where it was moved would be refused after the next move.
//
// Mutation: link the first path to the copy where it is, leave no link, renew
// the path it was found at, or take a dead link for a file, and a row fails.
func TestACodexCopyAPersonMovedContinuesHoweverOftenTheyMoveIt(t *testing.T) {
	t.Parallel()
	whole, name := codexRolloutFixture(t), path.Base(codexOwnPath)
	const away, on = "my old runs/", "0 it's older/"
	for row, c := range map[string]struct {
		moves []string // where the person moves the file, a run after each
		first string   // what the first path links to before the first run, if anything
	}{
		"moved":                {moves: []string{away + name}},
		"moved, a dead link":   {moves: []string{away + name}, first: "nowhere"},
		"moved, a link to it":  {moves: []string{away + name}, first: away + name},
		"moved, then moved on": {moves: []string{away + name, on + name}},
		"moved, then put back": {moves: []string{away + name, codexOwnPath}},
		"moved on, then back":  {moves: []string{away + name, on + name, away + name}},
		"never moved":          {moves: []string{codexOwnPath}},
	} {
		p := codexBox(t, whole)
		at := func(rel string) string { return filepath.Join(p.CodexSessions(), rel) }
		for i, to := range c.moves {
			if at(to) != codexDated(p) {
				if err := errors.Join(os.MkdirAll(filepath.Dir(at(to)), 0o700), os.Rename(codexDated(p), at(to))); err != nil {
					t.Fatal(err)
				}
			}
			if c.first != "" {
				if err := os.Symlink(at(c.first), codexDated(p)); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(p.CodexConfig(), []byte("continued\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, k, w, _ := codexGate(t, p, p.Home, Session{ID: codexThread, Continues: true}.by(codexCarryRelease), false); k != "yes" {
				t.Fatalf("%s, run %d: continued %q because %q", row, i, k, w)
			}
			if info, err := os.Lstat(codexDated(p)); err != nil || !info.Mode().IsRegular() || !bytes.Equal(codexFile(t, codexDated(p)), whole) {
				t.Errorf("%s, run %d: the path Codex gave the copy does not hold it: %v", row, i, err)
			}
			for _, was := range c.moves[:i+1] {
				if led, _ := os.Readlink(at(was)); at(was) != codexDated(p) && led != codexDated(p) {
					t.Errorf("%s, run %d: %s links to %q, want the copy", row, i, was, led)
				}
			}
			if argv := string(codexFile(t, p.CodexNoteHelper()+".argv")); !strings.Contains(argv, "\n"+codexDated(p)+"\n") {
				t.Errorf("%s, run %d: the renew was handed %q, want the copy's path", row, i, argv)
			}
		}
	}
}

// A LINK TO A CODEX COPY OUTLIVES THE BOX'S HOME: where the home's `.codex` is a
// link to a person's own directory, the links a run leaves there open the copy
// once that home is gone, whichever of the three ways a run comes to write one.
//
// Mutation: write any of the three with the path through the box's home, and
// its row fails.
func TestALinkToACodexCopyOutlivesTheBoxsHome(t *testing.T) {
	t.Parallel()
	whole := codexRolloutFixture(t)
	packed := codexBox(t, whole)
	if _, errText, code := codexShell(t, packed.Home, "sid="+codexThread+" packed=\n"+codexCapture(packed)); code != 0 {
		t.Fatalf("the capture exited %d: %s", code, errText)
	}
	moved, read := "my old runs/"+path.Base(codexOwnPath), "2026/11/20/rollout-2026-11-20T07-08-09-"+codexThread+".jsonl"
	for row, c := range map[string]struct {
		files map[string]string // what the sessions directory holds before the run
		link  string            // the path the run links to the copy
	}{
		"a copy put back":            {files: map[string]string{moved: string(whole)}, link: moved},
		"a path Codex read it at":    {files: map[string]string{codexOwnPath: string(whole), codexRememberedPlaced: read + "\n"}, link: read},
		"a copy a restore took over": {files: map[string]string{moved: "old\n"}, link: moved},
	} {
		p, own := codexBox(t, nil), filepath.Join(t.TempDir(), "codex")
		if err := errors.Join(os.Rename(p.CodexHome(), own), os.Symlink(own, p.CodexHome())); err != nil {
			t.Fatal(err)
		}
		for rel, body := range c.files {
			put(t, p.CodexSessions(), rel, body)
		}
		if c.files[c.link] == "old\n" {
			if err := os.WriteFile(p.SessionCarried(), codexFile(t, packed.SessionCapture()), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, k, w, _ := codexGate(t, p, p.Home, Session{ID: codexThread, Continues: true}.by(codexCarryRelease), false); k != "yes" {
			t.Fatalf("%s: continued %q because %q", row, k, w)
		}
		if err := os.Rename(p.Home, filepath.Join(t.TempDir(), "gone")); err != nil {
			t.Fatal(err)
		}
		at := filepath.Join(own, "sessions", c.link)
		to, err := os.Readlink(at)
		if err != nil {
			t.Fatalf("%s: the run left no link: %v", row, err)
		}
		if got, err := os.ReadFile(filepath.Clean(at)); err != nil || !bytes.Equal(got, whole) {
			t.Errorf("%s: with the box's home gone, the link to %s opens %d bytes (%v), want the copy's %d", row, to, len(got), err, len(whole))
		}
	}
}

// THE RESTORED PATH IS NEVER LINKED TO ITSELF, whatever name the search finds
// it by: through the box's home where `.codex` is linked out of it, or through
// another directory where one under sessions/ is a link to it. BusyBox's mv
// refuses to replace such a link, so the restore would fail with the box's copy
// gone.
//
// Mutation: tell the two apart by the name found, and both rows go red.
func TestTheRestoredCodexPathIsNeverLinkedToItself(t *testing.T) {
	t.Parallel()
	for row, found := range map[string]string{
		"through the box's home":    "2026",
		"through another directory": "last year",
	} {
		p, own := codexBox(t, []byte("old\n")), filepath.Join(t.TempDir(), "codex")
		year := filepath.Join(p.CodexSessions(), "2026")
		if err := errors.Join(os.Rename(year, filepath.Join(p.CodexSessions(), "last year")), os.Symlink("last year", year),
			os.Rename(p.CodexHome(), own), os.Symlink(own, p.CodexHome())); err != nil {
			t.Fatal(err)
		}
		at := filepath.Join(p.CodexSessions(), found, strings.TrimPrefix(codexOwnPath, "2026/"))
		if _, errText, code := codexShell(t, p.Home, "pf="+shellword.Quote(codexDated(p))+"; to="+codexReal("pf")+
			"; sh -c "+shellword.Quote(codexReplaced)+` _ "$to" `+shellword.Quote(at)); code != 0 {
			t.Fatalf("%s: exit %d: %s", row, code, errText)
		}
		if _, err := os.Lstat(codexDated(p)); !errors.Is(err, os.ErrNotExist) {
			to, _ := os.Readlink(codexDated(p))
			t.Errorf("%s: a link to %q stands at the restored path before the restore (%v)", row, to, err)
		}
	}
}

// A KEPT CODEX COPY IS NEVER MOVED OVER ANOTHER FILE, nor where its name gives
// no path: each file stays as it was.
//
// Mutation: move the copy wherever its first path is no link, or name the path
// by the thread's id alone, and a row fails.
func TestAKeptCodexCopyIsNeverMovedOverAnotherFile(t *testing.T) {
	t.Parallel()
	whole := codexRolloutFixture(t)
	for row, files := range map[string]map[string]string{
		"a file at its first path": {"0 older/" + path.Base(codexOwnPath): string(whole), codexOwnPath: string(whole) + "{}\n"},
		"a name of its own":        {"mine/rollout-carried-" + codexThread + ".jsonl": string(whole)},
	} {
		p := codexBox(t, nil)
		for rel, body := range files {
			at := filepath.Join(p.CodexSessions(), rel)
			if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o700), os.WriteFile(at, []byte(body), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		if _, k, w, _ := codexGate(t, p, p.Home, Session{ID: codexThread, Continues: true}.by(codexCarryRelease), false); k != "yes" {
			t.Fatalf("%s: continued %q because %q", row, k, w)
		}
		for rel, body := range files {
			at := filepath.Join(p.CodexSessions(), rel)
			if info, err := os.Lstat(at); err != nil || !info.Mode().IsRegular() || string(codexFile(t, at)) != body {
				t.Errorf("%s: %s did not stay as it was: %v", row, rel, err)
			}
		}
	}
}

// A LINK THAT CANNOT BE MADE COSTS NO SESSION, on a file system that has none:
// a restore puts its file in place, the box's copy being gone by then, and a
// moved copy goes back to its first path.
//
// Mutation: fail on the link in either, and its row starts a new session or
// leaves the copy where it was moved.
func TestALinkThatCannotBeMadeCostsNoCodexSession(t *testing.T) {
	t.Parallel()
	whole := codexRolloutFixture(t)
	packed := codexBox(t, whole)
	if _, errText, code := codexShell(t, packed.Home, "sid="+codexThread+" packed=\n"+codexCapture(packed)); code != 0 {
		t.Fatalf("the capture exited %d: %s", code, errText)
	}
	bin := t.TempDir()
	writeHostProgram(t, filepath.Join(bin, "ln"), []byte("#!/bin/sh\necho 'ln: Operation not permitted' >&2\nexit 1\n"), 0o700)
	for row, own := range map[string]string{"a restore": "old\n", "a moved copy": string(whole)} {
		p := codexBox(t, nil)
		moved := filepath.Join(p.CodexSessions(), "my old runs", path.Base(codexOwnPath))
		if err := errors.Join(os.Mkdir(filepath.Dir(moved), 0o700), os.WriteFile(moved, []byte(own), 0o600)); err != nil {
			t.Fatal(err)
		}
		if row == "a restore" {
			if err := os.WriteFile(p.SessionCarried(), codexFile(t, packed.SessionCapture()), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out, errText, code := codexShell(t, p.Home, "PATH="+shellword.Quote(bin)+":$PATH\n"+codexPrinted("codex-cli "+codexCarryRelease)+
			codexGateScript(Session{ID: codexThread, Continues: true}.by(codexCarryRelease), p, false)+`printf '%s %s\n' "$k" "$rf"`)
		if code != 0 || strings.TrimSpace(out) != "yes "+codexDated(p) {
			t.Errorf("%s: exit %d, continued %q: %s", row, code, out, errText)
		}
		if got, err := os.ReadFile(codexDated(p)); err != nil || !bytes.Equal(got, whole) {
			t.Errorf("%s: the path Codex gave the rollout holds %d bytes (%v), want its %d", row, len(got), err, len(whole))
		}
	}
}

// A BOX THAT CANNOT MAKE THE RESTORED ROLLOUT'S DIRECTORY KEEPS ITS COPY, and
// starts a new session: the copy may hold what no archive does.
//
// Mutation: remove the box's copies before the directory is made, and this
// goes red.
func TestABoxThatCannotMakeTheRestoredRolloutsDirectoryKeepsItsCopy(t *testing.T) {
	t.Parallel()
	whole := codexRolloutFixture(t)
	packed := codexBox(t, whole)
	if _, errText, code := codexShell(t, packed.Home, "sid="+codexThread+" packed=\n"+codexCapture(packed)); code != 0 {
		t.Fatalf("the capture exited %d: %s", code, errText)
	}
	p := codexBox(t, nil)
	own := filepath.Join(p.CodexSessions(), "mine", path.Base(codexOwnPath))
	if err := errors.Join(os.RemoveAll(filepath.Join(p.CodexSessions(), "2026")), os.MkdirAll(filepath.Dir(own), 0o700),
		os.WriteFile(filepath.Join(p.CodexSessions(), "2026"), nil, 0o600), os.WriteFile(own, whole, 0o600),
		os.WriteFile(p.SessionCarried(), codexFile(t, packed.SessionCapture()), 0o600)); err != nil {
		t.Fatal(err)
	}
	if _, k, w, _ := codexGate(t, p, p.Home, Session{ID: codexThread, Continues: true}.by(codexCarryRelease), false); k != "no" || w == "" {
		t.Errorf("continued %q because %q, want a new session", k, w)
	}
	if info, err := os.Lstat(own); err != nil || !info.Mode().IsRegular() || !bytes.Equal(codexFile(t, own), whole) {
		t.Errorf("the box's own copy did not stay as it was: %v", err)
	}
}

// A CODEX SESSION IS PACKED UNDER THE PATH CODEX GAVE ITS FILE, and a box that
// never held it gets it there, where the live count reads it. So it is where a
// person moved the file since, which the box's own Codex still looks for at that
// path; and a file under a name Codex refuses is nothing to pack, nor in the way
// of one it takes.
//
// Mutation: pack a fixed name, keep the directory the file is in, pack any file
// with the thread's id, or judge only the first one's name, and a row fails.
func TestACodexSessionIsRestoredAtThePathCodexGaveIt(t *testing.T) {
	t.Parallel()
	whole := codexRolloutFixture(t)
	name := path.Base(codexOwnPath)
	refused := "2026/11/01/rollout-carried-" + codexThread + ".jsonl"
	for _, c := range []struct{ at, member, beside string }{
		{codexOwnPath, codexOwnPath, ""},
		{name, codexOwnPath, ""},
		{"my old runs/" + name, codexOwnPath, ""},
		{"2026/11/" + name, codexOwnPath, ""},
		{"2025/01/02/" + name, codexOwnPath, ""},
		{refused, "", ""},
		{codexOwnPath, codexOwnPath, refused},
	} {
		from := codexBox(t, nil)
		at := filepath.Join(from.CodexSessions(), c.at)
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, whole, 0o600); err != nil {
			t.Fatal(err)
		}
		if c.beside != "" {
			beside := filepath.Join(from.CodexSessions(), c.beside)
			if err := errors.Join(os.MkdirAll(filepath.Dir(beside), 0o700), os.WriteFile(beside, []byte("other\n"), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		pack := Codex{}.Pack(from, codexThread, from.SessionPackStaging("p"), from.SessionPackHeld("p"), true)
		_, errText, code := codexShell(t, from.Home, pack)
		if c.member == "" {
			if code != packNothing {
				t.Errorf("%s: the pack exited %d (%s), want packNothing", c.at, code, errText)
			}
			continue
		}
		if code != 0 {
			t.Fatalf("%s: the pack exited %d: %s", c.at, code, errText)
		}
		archive := codexFile(t, from.SessionPackHeld("p"))
		if members := codexMembers(t, archive); len(members) != 1 || members[c.member] != string(whole) {
			t.Errorf("%s: the pack holds %q, want the rollout as %q", c.at, slices.Sorted(maps.Keys(members)), c.member)
		}
		if !codexIsMember(c.member) {
			t.Errorf("%s: a person's read passes the member %q over", c.at, c.member)
		}
		to := codexBox(t, nil)
		if err := os.WriteFile(to.SessionCarried(), archive, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, k, w, _ := codexGate(t, to, to.Home, Session{ID: codexThread, Continues: true}.by(codexCarryRelease), false); k != "yes" {
			t.Fatalf("%s: continued %q because %q", c.at, k, w)
		}
		restored := filepath.Join(to.CodexSessions(), c.member)
		if got := codexFile(t, restored); !bytes.Equal(got, whole) {
			t.Errorf("%s: the restored rollout is not the packed one", c.at)
		}
		if !codexRolloutPlace(to).holds(restored) {
			t.Errorf("%s: the live count does not read the rollout restored at %s", c.at, restored)
		}
	}
}

// A CARRIED CODEX SESSION THE BOX CANNOT RESTORE STARTS A NEW ONE, saying why:
// never a resume of a thread the box does not hold, which Codex refuses, nor
// one the run's caller believes is the old one. The new thread is the one
// Codex mints, so the gate names none.
//
// Mutation: continue where the archive did not restore, or name the asked id
// for the new thread, and the run goes on a session it does not have. Take a
// link for the rollout, or one at a path Codex makes none at, and so it does.
func TestACarriedCodexSessionTheBoxCannotRestoreStartsANewOne(t *testing.T) {
	t.Parallel()
	whole := codexRolloutFixture(t)
	elsewhere := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(elsewhere, whole, 0o600); err != nil {
		t.Fatal(err)
	}
	var link bytes.Buffer
	zw := gzip.NewWriter(&link)
	tw := tar.NewWriter(zw)
	if err := errors.Join(tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: codexOwnPath, Linkname: elsewhere, Mode: 0o600}),
		tw.Close(), zw.Close()); err != nil {
		t.Fatal(err)
	}
	for name, carried := range map[string][]byte{"none carried": nil, "no tar": []byte("not a tar\n"),
		"a link": link.Bytes(), "a rollout at no path of Codex's": tarGzOf(t, path.Base(codexOwnPath), whole)} {
		p := codexBox(t, nil)
		if carried != nil {
			if err := os.WriteFile(p.SessionCarried(), carried, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		s, k, w, stderr := codexGate(t, p, p.Home, Session{ID: codexThread, Continues: true}.by(codexCarryRelease), false)
		if s != "" || k != "no" || w == "" || !strings.Contains(stderr, "starts a new session instead") {
			t.Errorf("%s: the gate named %q continued %q why %q (%q)", name, s, k, w, stderr)
		}
	}
	if s, k, w, _ := codexGate(t, codexBox(t, nil), t.TempDir(), Session{}, false); s != "" || k != "no" || w != "" {
		t.Errorf("a fresh run's gate named %q continued %q why %q", s, k, w)
	}
}

// A CODEX ROLLOUT CUT OFF MID-LINE IS CUT BACK BEFORE IT IS RESUMED: Codex
// appends in place, so the first line the resume writes would join the torn
// one and be lost with it.
//
// Mutation: drop the cut, and the box's copy keeps its torn tail.
func TestACodexRolloutCutOffMidLineIsCutBackBeforeItIsResumed(t *testing.T) {
	t.Parallel()
	whole := codexRolloutFixture(t)
	p := codexBox(t, append(append([]byte(nil), whole...), `{"type":"response_item"`...))
	if s, k, _, _ := codexGate(t, p, p.Home, Session{ID: codexThread, Continues: true}.by(codexCarryRelease), false); s != codexThread || k != "yes" {
		t.Fatalf("the gate named %q continued %q, want the box's own copy continued", s, k)
	}
	found, _, _ := codexShell(t, p.Home, codexRolloutPath(p, codexThread))
	if got := codexFile(t, strings.TrimSpace(found)); !bytes.Equal(got, whole) {
		t.Errorf("the copy is %d bytes after the gate, want its %d bytes of whole lines", len(got), len(whole))
	}
}

// A CODEX SESSION IS RENEWED TO THE RUN'S STANDING INSTRUCTIONS BEFORE IT IS
// RESUMED, by the note helper's codex-renew on the rollout the resume takes
// up and the run's renew config; a box with no helper, or one whose helper
// could not renew the rollout, starts a session of its own, saying why, on
// the configuration wired for one. Resumed as it stands, the session would
// hand its model an earlier launch's standing instructions as current.
//
// Mutation: drop the renew, resume where it failed, or renew another file,
// and a row goes red.
func TestACodexSessionIsRenewedToTheRunsInstructionsBeforeItIsResumed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		helper string // "" for none
		k, w   string
	}{
		"renewed":           {codexRenewer, "yes", ""},
		"no helper":         {"", "no", codexRenewNoHelper},
		"the renew refused": {"#!/bin/sh\nexit 1\n", "no", codexRenewFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := codexBox(t, codexRolloutFixture(t))
			if err := os.Remove(p.CodexNoteHelper()); err != nil {
				t.Fatal(err)
			}
			if c.helper != "" {
				writeHostProgram(t, p.CodexNoteHelper(), []byte(c.helper), 0o600)
			}
			_, k, w, _ := codexGate(t, p, p.Home, Session{ID: codexThread, Continues: true, Fresh: "fresh"}.by(codexCarryRelease), true)
			if k != c.k || w != c.w {
				t.Fatalf("the gate continued %q saying %q, want %q saying %q", k, w, c.k, c.w)
			}
			if want := map[string]string{"yes": "continued\n", "no": "fresh\n"}[k]; string(codexFile(t, p.CodexLiveConfig())) != want {
				t.Errorf("the run starts on %q, want %q", codexFile(t, p.CodexLiveConfig()), want)
			}
			if k != "yes" {
				return
			}
			found, _, _ := codexShell(t, p.Home, codexRolloutPath(p, codexThread))
			argv := strings.Split(strings.TrimSpace(string(codexFile(t, p.CodexNoteHelper()+".argv"))), "\n")
			if want := []string{"-adapter", "codex-renew", "-config", p.CodexRenew(), "-rollout",
				strings.TrimSpace(found)}; strings.Join(argv, " ") != strings.Join(want, " ") {
				t.Errorf("the helper ran %q, want %q", argv, want)
			}
		})
	}
}

// WHAT CODEX'S SESSION SAYS IS READ OF THE FLOOR AND EVERY LATER RELEASE, one rule for
// its count, its newest summary and how a resume replays it, so a release that comes
// out leaves none unread; of an older one, and one that names none, nothing is.
//
// Mutation: answer for the floor alone, or for any release, and it goes red.
func TestACodexSessionIsReadFromItsFloorOn(t *testing.T) {
	t.Parallel()
	for release, want := range map[string]bool{codexCarryRelease: true, "0.172.0": true, "0.180.0": true, "1.0.0": true,
		"0.170.9": false, "0.172.0-rc.2": false, "nightly": false, "": false} {
		if got := (Codex{}).resumeRead(release); got != want {
			t.Errorf("resumeRead(%q) = %v, want %v", release, got, want)
		}
		if why := codexSummaryWhy(release); (why == "") != want {
			t.Errorf("a summary by %q is not read for %q, want it read: %v", release, why, want)
		}
		if got := (Codex{}).recordSummary(sandbox.MainThreadAsk{Release: release, Summary: true}); got != want {
			t.Errorf("the receipts' walk reads a summary by %q: %v, want %v", release, got, want)
		}
		read := codexMetered(t, codexRolloutFixture(t), release)
		if counted := read.count != nil && read.count.Mark != sandbox.CountRelease; counted != want {
			t.Errorf("a session by %q counts as %+v, want it counted: %v", release, read.count, want)
		}
	}
}

// A CODEX RUN STARTS ON THE CONFIGURATION OF THE SESSION IT STARTS: a run that
// continues its thread on the continued one's, the fresh wiring removed; one
// that falls back on the fresh wiring, where it was handed one, and the brief
// written for a new session; a fresh run on its one configuration. A run whose
// configuration cannot be installed never starts.
//
// Mutation: install the continued configuration on a fall-back, leave the
// other wiring beside it, skip the fresh brief, append to the configuration
// a box already holds rather than replace it, or go on past a failed move,
// and a row below fails.
func TestACodexRunStartsOnTheConfigurationOfTheSessionItStarts(t *testing.T) {
	t.Parallel()
	whole := codexRolloutFixture(t)
	for _, c := range []struct {
		name     string
		rollout  []byte
		session  Session
		rewired  bool
		live     string
		k, stdin string
	}{
		{"continued", whole, Session{ID: codexThread, Continues: true}.by(codexCarryRelease), true, "continued\n", "yes", ""},
		{"fallen back, rewired", nil, Session{ID: codexThread, Continues: true}.by(codexCarryRelease), true, "fresh\n", "no", "the fresh brief"},
		{"fallen back", nil, Session{ID: codexThread, Continues: true}.by(codexCarryRelease), false, "continued\n", "no", "the fresh brief"},
		{"fresh", nil, Session{}, false, "continued\n", "no", ""},
	} {
		p := codexBox(t, c.rollout)
		if err := os.WriteFile(p.FreshBrief(), []byte("the fresh brief"), 0o600); err != nil {
			t.Fatal(err)
		}
		// A CONFIGURATION ALREADY THERE, which the install replaces whole.
		if err := os.MkdirAll(p.CodexHome(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p.CodexLiveConfig(), []byte("stale\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		out, errText, code := codexShell(t, p.Home, codexPrinted("codex-cli "+codexCarryRelease)+
			codexGateScript(c.session, p, c.rewired)+`printf '%s\n' "$k"; if [ "$k" = no ]; then cat; fi`)
		if code != 0 {
			t.Fatalf("%s: the gate exited %d: %s", c.name, code, errText)
		}
		k, stdin, _ := strings.Cut(out, "\n")
		if k != c.k || (c.session.Continues && stdin != c.stdin) {
			t.Errorf("%s: continued %q reading %q, want %q reading %q", c.name, k, stdin, c.k, c.stdin)
		}
		if got := string(codexFile(t, p.CodexLiveConfig())); got != c.live {
			t.Errorf("%s: Codex reads %q, want %q", c.name, got, c.live)
		}
		for _, left := range []string{p.CodexConfig(), p.CodexConfigFresh()} {
			if _, err := os.Stat(left); c.rewired && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: %s is left beside the installed configuration", c.name, filepath.Base(left))
			}
		}
	}
	p := codexBox(t, nil)
	if err := os.Remove(p.CodexConfig()); err != nil {
		t.Fatal(err)
	}
	if _, errText, code := codexShell(t, p.Home, codexGateScript(Session{}, p, false)+"echo started"); code != 1 ||
		!strings.Contains(errText, "does not start") {
		t.Errorf("a run with no configuration exited %d (%s), want 1 and why", code, errText)
	}
}

// A CODEX BOX RESTORES A CARRIED SESSION ONLY ON THE ONE SUPPORTED RELEASE, as
// the engine's check judges it: a box whose `codex --version` holds no
// release, or one other than 0.171.0, older or newer, restores nothing and
// starts a new session, saying why in the engine's own words.
//
// Mutation: drop either check, read the release otherwise than releaseOf
// does (a pre-release as its numbers), or word the reason otherwise than
// Codex.Continues, and a row fails.
func TestACodexBoxRestoresACarriedSessionItsReleaseReads(t *testing.T) {
	t.Parallel()
	packed := codexBox(t, codexRolloutFixture(t))
	if _, errText, code := codexShell(t, packed.Home, "sid="+codexThread+" packed=\n"+codexCapture(packed)); code != 0 {
		t.Fatalf("the capture exited %d: %s", code, errText)
	}
	archive := codexFile(t, packed.SessionCapture())
	for _, c := range []struct {
		version, k, why string
	}{
		{"codex-cli 0.171.0", "yes", ""},
		{"codex-cli 0.172.0", "yes", ""},
		{"codex-cli 0.170.9", "no", "this box runs Codex 0.170.9, older than 0.171.0"},
		{"codex-cli dev", "no", "this box's Codex named no release"},
		{"codex-cli 0.171.0-alpha.1", "no", "this box's Codex named no release"},
		{"", "no", "this box's Codex named no release"},
	} {
		p := codexBox(t, nil)
		if err := os.WriteFile(p.SessionCarried(), archive, 0o600); err != nil {
			t.Fatal(err)
		}
		_, k, w, _ := codexGateOn(t, p, p.Home, Session{ID: codexThread, Continues: true}.by(codexCarryRelease), false, c.version)
		if k != c.k || (c.why == "" && w != "") || !strings.Contains(w, c.why) {
			t.Errorf("%q: continued %q because %q, want %q because %q", c.version, k, w, c.k, c.why)
		}
		if _, err := os.Stat(codexDated(p)); (c.k == "yes") != (err == nil) {
			t.Errorf("%q: restored %v, want %v", c.version, err == nil, c.k == "yes")
		}
	}
}

// A CODEX BOX IS HELD TO THE SAME RULE FOR ITS OWN COPY: with nothing carried, one
// at least as new as the release that wrote the copy resumes it; an older one, one
// downgraded since, a pre-release or an unreadable one starts a new session, saying
// why in the engine's own words, and leaves the copy as it was.
//
// Mutation: drop the release check on the path where the box holds its copy, judge
// it by the archive's writer, or read a pre-release as its numbers, and a row fails.
func TestACodexBoxHoldsItsOwnCopyToTheSameRule(t *testing.T) {
	t.Parallel()
	whole := codexRolloutFixture(t)
	_, downgraded := Codex{}.Continues("0.172.0", "0.173.0")
	for _, c := range []struct {
		version, writer, k, why string
	}{
		{"codex-cli 0.171.0", "0.171.0", "yes", ""},
		{"codex-cli 0.172.0", "0.171.0", "yes", ""},
		{"codex-cli 0.172.0", "0.173.0", "no", downgraded},
		{"codex-cli 0.170.9", "0.171.0", "no", "this box runs Codex 0.170.9, older than 0.171.0"},
		{"codex-cli 0.171.0-alpha.2", "0.171.0", "no", "this box's Codex named no release"},
		{"codex-cli dev", "0.171.0", "no", "this box's Codex named no release"},
		{"codex-cli 0.171.0", "", "no", "named no release"},
	} {
		p := codexBox(t, whole)
		s, k, w, stderr := codexGateOn(t, p, p.Home, Session{ID: codexThread, Continues: true}.by(c.writer), false, c.version)
		if k != c.k || (c.why == "" && w != "") || !strings.Contains(w, c.why) {
			t.Errorf("%q: continued %q because %q, want %q because %q", c.version, k, w, c.k, c.why)
		}
		if c.k == "no" && (s != "" || !strings.Contains(stderr, "starts a new session instead")) {
			t.Errorf("%q: the gate names %q and says %q, want a new session and why", c.version, s, stderr)
		}
		found, _, _ := codexShell(t, p.Home, codexRolloutPath(p, codexThread))
		if got := codexFile(t, strings.TrimSpace(found)); !bytes.Equal(got, whole) {
			t.Errorf("%q: the box's copy is %d bytes after the gate, want its %d untouched", c.version, len(got), len(whole))
		}
	}
}

// A CODEX RELEASE IS READ AS A BARE MAJOR.MINOR.PATCH ALONE, by the run's
// script and by releaseOf alike: the first word starting with a digit must be
// one, so a pre-release, garbage or nothing names no release, which the script
// refuses at start, and words around one are passed over. A release below the
// floor is refused, one at or past it starts.
//
// Mutation: read the last run of digits and dots, take a pre-release for its
// numbers, accept three parts that are not all digits, start on an unreadable
// release, or let releaseOf and the script disagree, and a row fails.
func TestACodexReleaseIsReadAsABareMajorMinorPatch(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		printed, release string
		starts           bool
	}{
		{"codex-cli 0.171.0", "0.171.0", true},
		{"codex-cli 0.172.3\n", "0.172.3", true},
		{"codex-cli 0.171.0 (extra words)", "0.171.0", true},
		{"codex-cli 0.171.0.", "0.171.0", true},
		{"codex-cli 0.170.9", "0.170.9", false},
		{"codex-cli 0.150.0-alpha.1", "", false},
		{"codex-cli 0.171.0-alpha.1", "", false},
		{"codex-cli 0.172.0-rc.2", "", false},
		{"codex-cli 0.172.0-rc", "", false},
		{"codex-cli 0.172.0+build", "", false},
		{"codex-cli 0.172.x", "", false},
		{"codex-cli 0.171.0+build.7", "", false},
		{"codex-cli 0.171", "", false},
		{"codex-cli 0.171.0.1", "", false},
		{"codex-cli 0.171.0..", "", false},
		{"codex-cli dev", "", false},
		{"Usage: codex [OPTIONS] *", "", false},
		{"", "", false},
	} {
		if got := releaseOf(c.printed); got != c.release {
			t.Errorf("releaseOf(%q) = %q, want %q", c.printed, got, c.release)
		}
		out, errText, code := codexShell(t, t.TempDir(), codexPrinted(c.printed)+codexReleaseRefusal()+`printf '%s' "$n"`)
		if starts := code == 0; starts != c.starts || (c.starts && out != c.release) {
			t.Errorf("%q: the script exited %d reading %q (%s), want it starting %v on %q", c.printed, code, out,
				errText, c.starts, c.release)
		}
		if !c.starts && !strings.Contains(errText, codexFloor()+" or later") {
			t.Errorf("%q: the refusal %q names no floor", c.printed, errText)
		}
	}
}
