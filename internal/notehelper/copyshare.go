package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A COPY SEVERAL RUNS HOLD. Homes may link their skills to one directory, so a
// copy there is every run's that uses it: each adds an entry naming the copies
// it holds beside the directory's real path, touched by its script while it
// lives, and whoever finds no live entry naming a copy takes it out
// (internal/sandbox/executor's checkoutcopies.go, whose shell takes the lock
// and takes a copy out here too, so the protocol is written once). What landed
// is told by the copy's list ([copyList]) alone, beside the directory too: a
// directory without one is a person's, whatever it holds. What the list does
// not name (a skill's script writes beside itself) stays when the copy goes, a
// [remainder] the next copy lands around; so does a file of the copy's that
// changed since, which the next copy sets aside ([heldCopies.setAside]).

// copyMark is the file in a copy that tells a person what it is, copyMarkText.
// Nothing reads it.
const (
	copyMark     = ".crewlet-copy"
	copyMarkText = "Crewlet placed this copy of a repository's skill here, and it goes when no run uses it any more.\n"
)

// What stands beside a skills directory runs share, past its real path: the
// lock and the runs' entries begin with copyShared, and copyLists is the
// directory of the [copyList]s, one a copy under its name. They guard against
// accidents alone: a run that can write there could delete the skill itself.
const (
	copyShared = ".crewlet-shared"
	copyLists  = copyShared + ".c"
)

// A copyList is what landed at a copy's name: its version sum ([listSum]), "" for a
// [remainder]'s, who held it (holder), and a line for each entry still there, `d
// <path>` a directory, `f <SHA-256> <path>` a file and `x <SHA-256> <path>` one that
// runs, SKILL.md first, so a removal, which goes by it, never leaves a skill listed in
// part. It is written whole, by a rename under the lock and BEFORE what it names
// lands, and goes after it, so a run killed anywhere leaves a line without its file
// and never a file without its line.
type copyList struct {
	sum    string
	holder string
	lines  []string
}

// heldByMany is the holder of a copy more than one run ever used; one run's alone has
// its entry's token there and the version it landed ([heldCopies.own]). The line goes
// with what stays of the copy (the executor's copyGone), and never back to one run
// while a file changed under it is in place: so a run that finds its own there, its
// entry dropped while its machine slept, knows the changes for its own and keeps them
// ([heldCopies.stands]). What says anything else, or nothing, is no such answer. An
// edit nobody recorded counts as the run's, as it does while awake.
const heldByMany = "shared"

// errListDamaged is a list that is there and cannot be gone by.
var errListDamaged = errors.New("the list of what was copied there is damaged, so all of it counts as a person's")

// copyRecords is the file under the state with what a run whose entry another
// dropped needs to take its copies back ([runCopiesRetake]).
const copyRecords = "copies.json"

// nestedLockWait bounds a nested firing's wait for the directory's lock: half
// of the 10 s its harness gives the hook. A launch waits as long as the lock's
// own shell does.
const nestedLockWait = 5 * time.Second

// copyShare is how a run shares its skills directory with other runs, nil for
// a directory of the run's own: Held, the path its records begin with in the
// work directory; Box, the box's id; Lock, the shell that takes the lock of
// the path "$1", which has held "$4" for "$3" seconds already where that is not
// "", drops the entries of the dead but "$2", prints the lock's token and holds it
// until its input ends; Gone, the shell that takes the copy "$2" out of the
// directory "$1" under the lock held by the token "$3".
type copyShare struct {
	Held string `json:"held"`
	Box  string `json:"box"`
	Lock string `json:"lock"`
	Gone string `json:"gone"`
}

// heldCopies is a run's hold of the directory dir, its lock taken: the path
// its records there begin with, the lock, the run's entry and the copies it
// names.
type heldCopies struct {
	share   *copyShare
	dir, at string
	lock    *sharedLock
	entry   string
	names   []string
	said    bytes.Buffer
}

// copyRecord is one copy a run made or joined, for [runCopiesRetake] to make
// again as it was: what it was planned from, and its list's lines.
type copyRecord struct {
	Name    string   `json:"name"`
	Src     string   `json:"src"`
	Command bool     `json:"command,omitempty"`
	Root    string   `json:"root"`
	Bare    bool     `json:"bare,omitempty"`
	Lines   []string `json:"lines"`
}

func (r copyRecord) list() copyList { return copyList{sum: listSum(r.Lines), lines: r.Lines} }

// copiesConfig is [copyRecords]: the run's spec and state, and its copies.
type copiesConfig struct {
	State  string       `json:"state"`
	Spec   checkoutSpec `json:"spec"`
	Copies []copyRecord `json:"copies"`
}

// mountTable lists the mounts this process sees, a line each whose fifth field
// is where; a test stands in for it.
var mountTable = "/proc/self/mountinfo"

// isMount reports whether dir, a real path, is a mount point of its own.
func isMount(dir string) bool {
	raw, err := os.ReadFile(mountTable)
	if err != nil { // no Linux, or a table kept from the box: none is known
		return false
	}
	want := strings.NewReplacer(`\`, `\134`, " ", `\040`, "\t", `\011`, "\n", `\012`).Replace(dir)
	for line := range strings.Lines(string(raw)) {
		if at := strings.Fields(line); len(at) > 4 && at[4] == want {
			return true
		}
	}
	return false
}

// holdCopies takes the lock of spec's skills directory within wait (0: as long
// as the lock's shell waits) and reads the run's hold of it, writing the
// records the run's script keeps it live by where it has none yet. A
// directory that is a mount point of its own takes no copy, landed or joined:
// no rename reaches into it, and another box that mounts it elsewhere keeps
// its records beside a path this one does not see.
func holdCopies(ctx context.Context, state string, spec checkoutSpec, wait time.Duration) (h *heldCopies, err error) {
	if err = os.MkdirAll(spec.Skills, 0o700); err != nil {
		return nil, err
	}
	dir, err := filepath.EvalSymlinks(spec.Skills)
	if err != nil {
		return nil, err
	}
	if isMount(dir) {
		return nil, &otherFilesystemError{skills: spec.Skills, staging: filepath.Dir(dir)}
	}
	h = &heldCopies{share: spec.Share, dir: dir, at: dir + copyShared}
	target, _ := os.ReadFile(spec.Share.Held + ".target") //nolint:gosec // the run's own record
	if token, unread := os.ReadFile(spec.Share.Held + ".token"); unread == nil && string(target) == dir {
		h.entry = string(token)
	} else {
		raw := make([]byte, 12)
		if _, err = rand.Read(raw); err != nil {
			return nil, err
		}
		h.entry = hex.EncodeToString(raw)
	}
	if err = h.take(ctx, state, wait); err != nil {
		return nil, err
	}
	if err = h.record(state); err != nil {
		h.release()
		return nil, err
	}
	return h, nil
}

// take takes the lock ([takeSharedLock]), the entries of the dead dropped, going
// on with what the run's earlier firings waited ([lockWait]).
func (h *heldCopies) take(ctx context.Context, state string, wait time.Duration) (err error) {
	waits := readLockWait(state)
	h.lock, err = takeSharedLock(ctx, h.share.Lock, wait, h.at, h.entry, waits.stood(), waits.Lock)
	if errors.Is(err, errLockKept) {
		if waits.goOn(state, h.at+".lock") {
			err = errLockAwaited
		}
		return fmt.Errorf("%w of the skills in %s for %s", err, h.dir, wait)
	}
	_ = os.Remove(filepath.Join(state, lockWaitFile))
	if err != nil {
		return fmt.Errorf("the lock of the skills in %s was not taken: %w", h.dir, err)
	}
	return nil
}

// A lockWait is what a run's firings have waited for its skills directory's lock
// between them, under its state: since First, and the lock's content, Lock, that
// has stood since Since. A firing waits [nestedLockWait], less than a lock stands
// before one left by a killed run is broken, so without it none would ever break
// one: each hands the shell how long the lock has stood ([copyShare]).
type lockWait struct {
	First time.Time `json:"first"`
	Lock  string    `json:"lock"`
	Since time.Time `json:"since"`
}

const lockWaitFile = "lockwait"

// lockGiveUp is how long a run's firings wait for the lock between them before
// their checkouts go without skills: as long as a launch's one wait
// (internal/sandbox/executor's heldLockGiveUp), twice what breaks a dead run's.
const lockGiveUp = 60 * time.Second

// errLockAwaited is [errLockKept] where a later firing may still have the lock.
var errLockAwaited = fmt.Errorf("%w", errLockKept)

// readLockWait is the wait recorded, none where the clock was set back since:
// what is dated after now would end only as the clock is there again.
func readLockWait(state string) (w lockWait) {
	raw, err := readBounded(filepath.Join(state, lockWaitFile), maxConfig)
	if err != nil || json.Unmarshal(raw, &w) != nil || w.Since.After(time.Now()) {
		return lockWait{}
	}
	return w
}

// stood is how many whole seconds the lock's content stood when last seen until
// now, "" where no firing waited.
func (w lockWait) stood() string {
	if w.Since.IsZero() {
		return ""
	}
	return strconv.FormatInt(int64(time.Since(w.Since)/time.Second), 10)
}

// goOn records one more wait for the lock at lock, and is whether a later firing
// is to go on with it: not past [lockGiveUp], which ends the wait, nor where it
// cannot be recorded.
func (w lockWait) goOn(state, lock string) bool {
	at := filepath.Join(state, lockWaitFile)
	raw, _ := os.ReadFile(lock) //nolint:gosec // gone or unread since: "", which no lock holds
	now := time.Now().UTC()
	if w.First.IsZero() {
		w.First = now
	}
	if now.Sub(w.First) >= lockGiveUp {
		_ = os.Remove(at)
		return false
	}
	if held := strings.TrimRight(string(raw), "\n"); w.Since.IsZero() || held != w.Lock {
		w.Lock, w.Since = held, now
	}
	kept, err := json.Marshal(w)
	return err == nil && os.WriteFile(at, kept, 0o600) == nil
}

// record reads the copies the run's entry names and, where it has no entry,
// writes the records that name it, then it: the records first, so an entry is
// never one its script does not know of.
func (h *heldCopies) record(state string) error {
	raw, err := os.ReadFile(h.entryPath())
	if err == nil {
		h.names = entryNames(raw)
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	helper, err := os.Executable()
	if err != nil {
		return err
	}
	for _, r := range [][2]string{{".target", h.dir}, {".token", h.entry},
		{".retake", helper + "\n" + filepath.Join(state, copyRecords) + "\n"}} {
		if err = os.WriteFile(h.share.Held+r[0], []byte(r[1]), 0o600); err != nil {
			return err
		}
	}
	return h.write()
}

func (h *heldCopies) entryPath() string { return filepath.Join(h.at+".d", h.entry) }

// write writes the run's entry whole, by a rename, naming h.names: its host,
// an empty line (no other host's record proves a copy's holder live, only its
// lease), the box, the held path, and each copy as `n:<name>`.
func (h *heldCopies) write() error {
	if err := h.ours(); err != nil {
		return err
	}
	if err := os.MkdirAll(h.at+".d", 0o700); err != nil {
		return err
	}
	host, _ := os.Hostname()
	text := host + "\n\n" + h.share.Box + "\n" + h.share.Held + "\n"
	for _, n := range h.names {
		text += "n:" + n + "\n"
	}
	tmp := h.at + ".lockn." + h.entry
	if err := os.WriteFile(tmp, []byte(text), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, h.entryPath())
}

// entryNames is the copies an entry names.
func entryNames(raw []byte) (names []string) {
	for line := range strings.Lines(string(raw)) {
		if name, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "n:"); ok {
			names = append(names, name)
		}
	}
	return names
}

// ours refuses to go on where another run broke the lock.
func (h *heldCopies) ours() error {
	if !h.lock.ours() {
		return fmt.Errorf("the lock of the skills in %s was broken from under the run", h.dir)
	}
	return nil
}

// used reports whether another run's entry names the copy name, every entry
// left under the lock being a live run's.
func (h *heldCopies) used(name string) (bool, error) {
	entries, err := os.ReadDir(h.at + ".d")
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if e.Name() == h.entry {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(h.at+".d", e.Name()))
		if err != nil {
			return false, err
		}
		if slices.Contains(entryNames(raw), name) {
			return true, nil
		}
	}
	return false, nil
}

// land gives the run the copy built, of list, as name: moved into place whole;
// of the same version there already, joined, that recorded first ([heldCopies.joined]),
// and first finished where a killed landing left it in part; into a [remainder],
// entry by entry ([heldCopies.fill]).
// One of another version is taken out first, and a file changed since it landed
// set aside, where no other live run uses the copy, so no name is ever listed at
// two versions; where one does, the run's is left out.
// The entry names the copy before it lands, so no copy of a live run is ever
// unnamed, and the lock is held throughout, so no two runs land into one
// directory at once.
func (h *heldCopies) land(ctx context.Context, built, name string, list copyList) error {
	if err := h.ours(); err != nil {
		return err
	}
	final := filepath.Join(h.dir, name)
	at, err := h.stands(name, list)
	if err == nil && (at.there == otherCopy || len(at.changed) > 0) {
		var used bool
		if used, err = h.used(name); err != nil {
			return fmt.Errorf("the runs that use the copy of %s could not be read: %w", name, err)
		}
		if used {
			uses := "another version of " + name
			if at.there != otherCopy {
				uses = "the copy of " + name + ", a file of which was changed since"
			}
			return fmt.Errorf("another run in this home uses %s, so this run's was not copied; the next run after it ends gets its own", uses)
		}
		if at.there == otherCopy {
			if err = h.gone(ctx, name); err == nil {
				at, err = h.stands(name, list)
			}
		}
	}
	if err != nil {
		return err
	}
	if at.there == wholeCopy || at.there == partCopy {
		if err = h.joined(name, list.sum); err != nil {
			return err
		}
	}
	had := slices.Contains(h.names, name)
	if !had {
		h.names = append(h.names, name)
		if err = h.write(); err != nil {
			h.names = h.names[:len(h.names)-1]
			return err
		}
	}
	switch at.there {
	case noCopy:
		list.holder = h.own(list.sum)
		if err = h.writeList(name, list); err != nil {
			break
		}
		if err = renameCopy(built, final); errors.Is(err, syscall.EINVAL) { // [landEntry]
			err = h.fillNew(built, name, list)
		}
		if err != nil && h.ours() == nil {
			err = errors.Join(err, os.Remove(h.listPath(name)))
		}
	case remainder, partCopy:
		err = h.fill(built, name, list, at)
	case otherCopy: // taken out, and there again: not under this lock
		err = fs.ErrExist
	}
	if err != nil && !had {
		h.names = h.names[:len(h.names)-1]
		return errors.Join(err, h.write())
	}
	if err != nil {
		return err
	}
	return os.RemoveAll(built)
}

// own is the holder of a copy of the version sum only this run ever held.
func (h *heldCopies) own(sum string) string { return h.entry + " " + sum }

// joined records that the copy name, of the version sum, is not one run's alone,
// where it is not this run's own. It stands before the run counts as one that uses
// the copy, so a run killed between the two leaves the careful answer.
func (h *heldCopies) joined(name, sum string) error {
	was, err := h.readList(name)
	if err != nil || was.holder == h.own(sum) || was.holder == heldByMany {
		return err
	}
	was.holder = heldByMany
	return h.writeList(name, was)
}

// standing is what stands at a copy's place.
type standing string

// THE STANDINGS: nothing; the copy whole; what a killed landing of it left,
// each entry there as it landed; a REMAINDER, what stayed as a copy was taken
// out, whose list, of no version, names the files changed since they landed and
// the directories what stayed is in; or a copy of another version.
const (
	noCopy    standing = "none"
	wholeCopy standing = "whole"
	partCopy  standing = "part"
	remainder standing = "remainder"
	otherCopy standing = "other"
)

// A place is what stands at a copy's name: there, how; todo, the lines still to
// land, SKILL.md's last; and changed, the paths among them where a file of
// another text stands, to be set aside first ([heldCopies.setAside]): one another
// run changed since it landed, or one of its own that the repository tracks since.
type place struct {
	there         standing
	todo, changed []string
}

// stands is what stands at name where list's copy is to land. A person's
// directory there, or an entry at a place the copy would take that is no file,
// or cannot be read, is its error. A file changed in a copy only this run held is
// the run's, so it counts as landed ([heldByMany]).
func (h *heldCopies) stands(name string, list copyList) (place, error) {
	final := filepath.Join(h.dir, name)
	info, err := os.Lstat(final)
	if errors.Is(err, fs.ErrNotExist) {
		return place{there: noCopy}, nil
	}
	if err != nil {
		return place{}, err
	}
	was, err := h.readList(name)
	switch {
	case errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir():
		return place{}, fs.ErrExist
	case err != nil:
		return place{}, err
	case was.sum != "" && was.sum != list.sum:
		return place{there: otherCopy}, nil
	}
	landed := map[string]string{}
	for _, line := range was.lines {
		landed[listedPath(line)] = line
	}
	at := place{there: partCopy}
	var last []string
	add := func(line string) {
		if listedPath(line) == "SKILL.md" {
			last = append(last, line)
		} else {
			at.todo = append(at.todo, line)
		}
	}
	for _, line := range list.lines {
		rel := listedPath(line)
		path := filepath.Join(final, rel)
		// ENOTDIR: below a file that is itself to be set aside for a directory.
		if _, err = os.Lstat(path); errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			add(line)
			continue
		}
		if err != nil {
			return place{}, err
		}
		now, unread := listLine(path, rel)
		as := landed[rel]
		switch {
		case unread == nil && now == line: // whoever put it there
		case unread == nil && now == as && !strings.HasPrefix(as, "d "): // a remainder's, as it landed once
			return place{there: otherCopy}, nil
		case unread != nil || strings.HasPrefix(now, "d "):
			return place{}, fmt.Errorf("the home's skills hold %s, which no run copied there as it stands; "+
				"once it is removed the skill is copied again", filepath.Join(name, rel))
		case was.holder == h.own(list.sum) && !strings.HasPrefix(line, "d "): // the run's own change
		default:
			at.changed = append(at.changed, rel)
			add(line)
		}
	}
	at.todo = append(at.todo, last...)
	switch {
	case was.sum == "":
		at.there = remainder
	case len(at.todo) == 0:
		at.there = wholeCopy
	}
	return at, nil
}

// fill lands at.todo, entries of built, at name one by one, replacing nothing,
// its list written first ([copyList]), which goes on naming what a remainder's
// did and the copy does not bring, and what somebody changed set aside, the copy
// the run's own once it is ([heldByMany]). A landing that fails and is alive to say
// so (a name taken half way) takes back
// what it landed itself, as long as it stands as it landed, and the list is
// again what it was. Without the lock nothing is undone, the directory being
// another run's to judge by that list.
func (h *heldCopies) fill(built, name string, list copyList, at place) error {
	was, err := h.readList(name)
	if err != nil {
		return err
	}
	brings := map[string]bool{}
	for _, line := range list.lines {
		brings[listedPath(line)] = true
	}
	now, own := copyList{sum: list.sum, holder: was.holder, lines: slices.Clone(list.lines)}, h.own(list.sum)
	settled := own // the holder once nothing changed is in its place
	for _, line := range was.lines {
		if !brings[listedPath(line)] {
			now.lines = append(now.lines, line)
			if was.holder != own && !strings.HasPrefix(line, "d ") {
				settled = heldByMany
			}
		}
	}
	switch {
	case was.holder == own:
	case len(at.changed) > 0:
		now.holder = heldByMany
	case at.there == remainder:
		now.holder = settled
	}
	if err = h.writeList(name, now); err != nil {
		return err
	}
	for _, rel := range at.changed {
		if err = h.setAside(name, rel, brings); err != nil {
			return errors.Join(err, h.writeList(name, was))
		}
	}
	if len(at.changed) > 0 && now.holder != settled {
		now.holder = settled
		if err = h.writeList(name, now); err != nil {
			return errors.Join(err, h.writeList(name, was))
		}
	}
	// What the ends of runs set aside of a SKILL.md (the executor's copyAside) counts here.
	for _, line := range list.lines {
		if rel := listedPath(line); filepath.Base(rel) == "SKILL.md" {
			if err = h.dropOldest(name, rel, "", brings); err != nil {
				return errors.Join(err, h.writeList(name, was))
			}
		}
	}
	final := filepath.Join(h.dir, name)
	for i, line := range at.todo {
		rel := listedPath(line)
		if err = h.ours(); err == nil {
			err = landEntry(filepath.Join(built, rel), filepath.Join(final, rel))
		}
		if err == nil {
			continue
		}
		if h.ours() == nil {
			for _, landed := range slices.Backward(at.todo[:i]) {
				path := filepath.Join(final, listedPath(landed))
				if as, lerr := listLine(path, listedPath(landed)); lerr == nil && as == landed {
					_ = os.Remove(path) // a directory only where nothing else is in it
				}
			}
			err = errors.Join(err, h.writeList(name, was))
		}
		return err
	}
	return nil
}

// fillNew lands the copy built at name, where its list is written and nothing
// stands, entry by entry ([heldCopies.fill]) into a directory it makes.
func (h *heldCopies) fillNew(built, name string, list copyList) error {
	final := filepath.Join(h.dir, name)
	if err := os.Mkdir(final, 0o700); err != nil {
		return err
	}
	at, err := h.stands(name, list)
	if err == nil {
		err = h.fill(built, name, list, at)
	}
	if err != nil && h.ours() == nil {
		_ = os.Remove(final) // where nobody put anything in it meanwhile
	}
	return err
}

// changedMark, after a copied file's name and before the first digits of the
// changed text's SHA-256, names what a run changed once it was set aside. It ends
// in no .md, so it is no skill by name: Codex, Hermes Agent, Kimi Code and Qwen
// Code open SKILL.md by that whole name (read in their code), and Kimi Code's
// loose files are those ending in .md.
//
// changedKept is how many of one file stay: a skill whose script keeps its state
// in a file of its own leaves one a run, so the last eight runs', never a
// directory that grows for as long as the repository is worked on.
const (
	changedMark = ".changed-"
	changedKept = 8
)

// setAside moves rel, where the copy name has another text ([place]), to a name
// by its text beside it, so the same text is there once however often a run
// writes it, and removes the oldest past [changedKept]. Longer names are for a
// text whose first digits another one there shares; brings is the copy's paths.
func (h *heldCopies) setAside(name, rel string, brings map[string]bool) error {
	path := filepath.Join(h.dir, name, rel)
	sum, err := fileSum(path)
	if err != nil {
		return err
	}
	for n := 8; n <= len(sum); n *= 2 {
		to := path + changedMark + sum[:n]
		if err = h.ours(); err != nil {
			return err
		}
		err = landEntry(path, to)
		if there, unread := fileSum(to); errors.Is(err, fs.ErrExist) && unread == nil && there == sum {
			err = os.Rename(path, to) // the same text, its time the later one
		}
		if err == nil {
			fmt.Fprintf(&h.said, "%s is not as the repository has it, so it is set aside as %s and the repository's own takes its place\n",
				path, filepath.Base(to))
			return h.dropOldest(name, rel, to, brings)
		}
		if !errors.Is(err, fs.ErrExist) {
			break
		}
	}
	return fmt.Errorf("%s is not as the repository has it, and could not be set aside: %w", path, err)
}

// dropOldest removes, of the texts of rel set aside in the copy name, the oldest
// past [changedKept], never kept, just set aside ("" for none). One whose text is
// no longer the one its name gives was edited since: a person's, neither counted
// nor removed.
func (h *heldCopies) dropOldest(name, rel, kept string, brings map[string]bool) error {
	path := filepath.Join(h.dir, name, rel)
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	type aside struct {
		path, digits string
		at           time.Time
	}
	var old []aside
	for _, e := range entries {
		digits, ok := strings.CutPrefix(e.Name(), filepath.Base(path)+changedMark)
		info, unread := e.Info()
		one := filepath.Join(filepath.Dir(path), e.Name())
		if !ok || len(digits) < 8 || unread != nil || !info.Mode().IsRegular() || one == kept ||
			brings[filepath.Join(filepath.Dir(rel), e.Name())] {
			continue
		}
		old = append(old, aside{path: one, digits: digits, at: info.ModTime()})
	}
	room := changedKept
	if kept != "" {
		room--
	}
	if len(old) <= room { // read none where none can go
		return nil
	}
	old = slices.DeleteFunc(old, func(a aside) bool {
		sum, unread := fileSum(a.path)
		return unread != nil || !strings.HasPrefix(sum, a.digits)
	})
	slices.SortStableFunc(old, func(a, b aside) int { return a.at.Compare(b.at) })
	for _, a := range old[:max(len(old)-room, 0)] {
		if err = h.ours(); err != nil {
			return err
		}
		if err = os.Remove(a.path); err != nil {
			return err
		}
		fmt.Fprintf(&h.said, "%s, the oldest of more than %d set aside of that file, was removed\n", a.path, changedKept)
	}
	return nil
}

// gone takes the copy name out of the directory, by the executor's shell, NOT ENDED
// WITH ctx, as the lock is not ([takeSharedLock]).
func (h *heldCopies) gone(ctx context.Context, name string) error {
	if err := h.ours(); err != nil {
		return err
	}
	out, err := exec.CommandContext(context.WithoutCancel(ctx), "sh", "-c", h.share.Gone, //nolint:gosec // the engine's own shell
		"crewlet-copies", h.dir, name, h.lock.token).CombinedOutput()
	if err != nil {
		return fmt.Errorf("the copy of %s no run uses could not be taken out: %w: %s", name, err, bytes.TrimSpace(out))
	}
	h.said.Write(out)
	return nil
}

// release lets go of the lock, and is what the shell said meanwhile.
func (h *heldCopies) release() []string {
	h.lock.release()
	var said []string
	for line := range strings.Lines(h.lock.stderr.String() + h.said.String()) {
		if line = strings.TrimSpace(line); line != "" {
			said = append(said, strings.TrimPrefix(line, "crewlet: "))
		}
	}
	return said
}

func (h *heldCopies) listPath(name string) string { return filepath.Join(h.dir+copyLists, name) }

// readList is the list of the copy name, [fs.ErrNotExist] where it has none.
func (h *heldCopies) readList(name string) (copyList, error) { return readList(h.listPath(name)) }

// writeList writes the list of the copy name whole, by a rename.
func (h *heldCopies) writeList(name string, list copyList) error {
	if err := h.ours(); err != nil {
		return err
	}
	if err := os.MkdirAll(h.dir+copyLists, 0o700); err != nil {
		return err
	}
	tmp := h.at + ".lockn." + h.entry
	if err := os.WriteFile(tmp, []byte(list.text()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, h.listPath(name))
}

// text is the list as written: `copy <sum>`, `-` for none, `h <holder>` where one is
// recorded, its lines, and an `end` that tells a whole one from one cut short.
func (l copyList) text() string {
	sum := l.sum
	if sum == "" {
		sum = "-"
	}
	head := []string{"copy " + sum}
	if l.holder != "" {
		head = append(head, "h "+l.holder)
	}
	return strings.Join(append(append(head, l.lines...), "end"), "\n") + "\n"
}

// listForm is what each line of a list but its last reads as; the executor's
// copyGone holds a list to the same. A holder of any form is one: it damages nothing.
var listForm = regexp.MustCompile(`^(?s:copy (-|[0-9a-f]{64})|h .*|d .+|[fx] [0-9a-f]{64} .+)$`)

// readList is the list at path, [errListDamaged] for one that is none.
func readList(path string) (copyList, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return copyList{}, err
	}
	if !info.Mode().IsRegular() {
		return copyList{}, errListDamaged
	}
	raw, err := readBounded(path, maxCopyBytes)
	if err != nil {
		return copyList{}, err
	}
	body, whole := strings.CutSuffix(string(raw), "\nend\n")
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		if !whole || !listForm.MatchString(line) || strings.HasPrefix(line, "copy ") != (i == 0) {
			return copyList{}, errListDamaged
		}
	}
	sum := strings.TrimPrefix(lines[0], "copy ")
	if sum == "-" {
		sum = ""
	}
	list := copyList{sum: sum}
	for _, line := range lines[1:] {
		holder, is := strings.CutPrefix(line, "h ")
		switch {
		case !is:
			list.lines = append(list.lines, line)
		case list.holder == "":
			list.holder = holder
		default: // two say nothing of one run
			list.holder = heldByMany
		}
	}
	return list, nil
}

// markCopy writes [copyMark] into the copy built, and is the copy's list.
func markCopy(built string) (copyList, error) {
	if err := os.WriteFile(filepath.Join(built, copyMark), []byte(copyMarkText), 0o600); err != nil {
		return copyList{}, err
	}
	var first, lines []string
	err := filepath.WalkDir(built, func(path string, _ fs.DirEntry, err error) error {
		if err != nil || path == built {
			return err
		}
		rel, err := filepath.Rel(built, path)
		if err != nil {
			return err
		}
		line, err := listLine(path, rel)
		if rel == "SKILL.md" {
			first = append(first, line)
		} else {
			lines = append(lines, line)
		}
		return err
	})
	lines = slices.Concat(first, lines)
	return copyList{sum: listSum(lines), lines: lines}, err
}

// listSum is the SHA-256 naming the version of the copy whose list is lines.
func listSum(lines []string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(lines, "\n"))))
}

// listedPath is the path in its copy the line of a list names.
func listedPath(line string) string {
	kind, rest, _ := strings.Cut(line, " ")
	if kind != "d" {
		_, rest, _ = strings.Cut(rest, " ")
	}
	return rest
}

// listLine is the line of a list for what stands at path, rel in its copy.
func listLine(path, rel string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "d " + rel, nil
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is no file", path)
	}
	sum, err := fileSum(path)
	if err != nil {
		return "", err
	}
	kind := "f"
	if info.Mode().Perm()&0o100 != 0 {
		kind = "x"
	}
	return kind + " " + sum + " " + rel, nil
}

// fileSum is the SHA-256 of the file at path, in hex.
func fileSum(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // an entry of a copy, or one beside it
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	text := sha256.New()
	if _, err = io.Copy(text, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(text.Sum(nil)), nil
}

// keepCopies adds records to the run's [copyRecords].
func keepCopies(state string, spec checkoutSpec, records []copyRecord) error {
	c, err := readCopies(filepath.Join(state, copyRecords))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	c.State, c.Spec, c.Copies = state, checkoutSpec{Skills: spec.Skills, Staging: spec.Staging, Share: spec.Share},
		append(c.Copies, records...)
	return writeCopies(state, c)
}

func writeCopies(state string, c copiesConfig) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tmp := filepath.Join(state, copyRecords+".tmp")
	if err = os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(state, copyRecords))
}

func readCopies(path string) (c copiesConfig, err error) {
	raw, err := readBounded(path, maxCopyBytes)
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(raw, &c)
}

// runCopiesRetake is the copies-retake adapter, run by the run's script where
// another run dropped its entry: the run could not renew it for the length of
// a lease (a suspended machine, a paused box). It holds its copies again, each
// joined where it still stands and landed as it was where its name is free;
// one it cannot have back is said in the run's [skippedLog]. After the run's
// end it does nothing.
func runCopiesRetake(ctx context.Context, f flags, _ io.Reader, _, stderr io.Writer, _ func(string) string) int {
	c, err := readCopies(f.config)
	if err == nil && (c.State == "" || c.Spec.Skills == "" || c.Spec.Share == nil) {
		err = errors.New("it names no state or no shared skills")
	}
	if err == nil {
		err = retakeCopies(ctx, c, stderr)
	}
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: taking the run's copies back: %v\n", err)
		return exitError
	}
	return exitDone
}

func retakeCopies(ctx context.Context, c copiesConfig, stderr io.Writer) error {
	lock, err := os.OpenFile(filepath.Join(c.State, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	if _, err = os.Lstat(filepath.Join(c.State, endedMarker)); err == nil {
		return nil
	}
	said := &skips{stderr: stderr, keep: filepath.Join(c.State, skippedLog)}
	defer said.kept()
	held, err := holdCopies(ctx, c.State, c.Spec, nestedLockWait) // one not had is had at the script's next touch
	if err != nil {
		return err
	}
	err = held.takeBack(ctx, c.State, newCopyStaging(c.State, c.Spec), said)
	said.sayAll(held.release())
	return err
}

// takeBack holds again every copy the run recorded that its entry no longer
// names, another run having dropped the entry; one it cannot have back is said
// once and forgotten.
func (h *heldCopies) takeBack(ctx context.Context, state string, staging *copyStaging, said *skips) error {
	c, err := readCopies(filepath.Join(state, copyRecords))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	had := len(c.Copies)
	c.Copies = slices.DeleteFunc(c.Copies, func(r copyRecord) bool {
		if slices.Contains(h.names, r.Name) {
			return false
		}
		err := staging.with(func(dir string) error { return h.retake(ctx, r, dir) })
		if err != nil {
			said.say("the run's copy of %s was given up while the run stood still past its lease and is lost to it: %v", r.Name, err)
		}
		return err != nil
	})
	if len(c.Copies) == had {
		return nil
	}
	return writeCopies(state, c)
}

// retake holds r again: joined where it stands whole, and otherwise made anew
// as it was and landed ([heldCopies.land]), around what the run changed in it.
func (h *heldCopies) retake(ctx context.Context, r copyRecord, staging string) error {
	built := filepath.Join(staging, r.Name)
	if at, err := h.stands(r.Name, r.list()); err == nil && at.there == wholeCopy {
		if err = h.joined(r.Name, r.list().sum); err != nil {
			return err
		}
		h.names = append(h.names, r.Name)
		return h.write()
	}
	root, err := filepath.EvalSymlinks(r.Root)
	if err != nil {
		return err
	}
	plan, _, err := planEntry(skillDir{src: r.Src, command: r.Command}, root, r.Name, r.Bare, false)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(built); dropStaging(staging) }()
	if err = buildCopy(built, plan.items, plan.renamed); err != nil {
		return err
	}
	list, err := markCopy(built)
	if err != nil {
		return err
	}
	if list.sum != r.list().sum {
		return fmt.Errorf("%s changed since it was copied", r.Src)
	}
	err = h.land(ctx, built, r.Name, list)
	if errors.Is(err, fs.ErrExist) {
		return errors.New("the home's skills hold " + r.Name + " now")
	}
	return err
}
