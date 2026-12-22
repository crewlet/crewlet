package main

import (
	"bufio"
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
	"strings"
	"sync/atomic"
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
// not name (a skill's script writes beside itself), or what changed since,
// stays when the copy goes, a [remainder] the next copy lands around.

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

// A copyList is what landed at a copy's name: its version sum ([listSum]), ""
// for a [remainder]'s, and a line for each entry, `d <path>` a directory,
// `f <SHA-256> <path>` a file and `x <SHA-256> <path>` one that runs, SKILL.md
// first, so a removal, which goes by it, never leaves a skill listed in part.
// It is written whole, by a rename under the lock and BEFORE what it names
// lands, and goes after it, so a run killed anywhere leaves a line without its
// file and never a file without its line.
type copyList struct {
	sum   string
	lines []string
}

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
// the path "$1", drops the entries of the dead but "$2", prints the lock's
// token and holds it until its input ends; Gone, the shell that takes the
// copies named after "$1", the directory, out of it.
type copyShare struct {
	Held string `json:"held"`
	Box  string `json:"box"`
	Lock string `json:"lock"`
	Gone string `json:"gone"`
}

// heldCopies is a run's hold of the directory dir, its lock taken: the path
// its records there begin with, the lock's token, the run's entry and the
// copies it names.
type heldCopies struct {
	share         *copyShare
	dir, at, lock string
	entry         string
	names         []string
	shell         *exec.Cmd
	input         io.Closer
	stderr        bytes.Buffer // the lock's shell's, read once it ended
	said          bytes.Buffer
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
	if err = h.take(ctx, wait); err != nil {
		return nil, err
	}
	if err = h.record(state); err != nil {
		h.release()
		return nil, err
	}
	return h, nil
}

// take runs the lock's shell until it says the lock is held. NOT ENDED WITH ctx:
// a shell killed outright would leave the lock to its lease, and [heldCopies.release]
// ends it.
func (h *heldCopies) take(ctx context.Context, wait time.Duration) error {
	cmd := exec.CommandContext(context.WithoutCancel(ctx), "sh", "-c", h.share.Lock, "crewlet-copies", h.at, h.entry) //nolint:gosec // the engine's own shell
	cmd.Stderr = &h.stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		return fmt.Errorf("the lock of the shared skills could not be taken: %w", err)
	}
	var late atomic.Bool
	if wait > 0 {
		defer time.AfterFunc(wait, func() {
			late.Store(true)
			_ = cmd.Process.Signal(syscall.SIGTERM) // whose trap lets go of the lock
		}).Stop()
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if h.lock = strings.TrimSpace(line); err == nil && h.lock != "" {
		h.shell, h.input = cmd, in
		return nil
	}
	_ = in.Close()
	_ = cmd.Wait()
	if late.Load() {
		return fmt.Errorf("another run kept the lock of the skills in %s for %s", h.dir, wait)
	}
	return fmt.Errorf("the lock of the skills in %s was not taken: %s", h.dir, strings.TrimSpace(h.stderr.String()))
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
	if raw, err := os.ReadFile(h.at + ".lock"); err != nil || string(raw) != h.lock {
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
// of the same version there already, joined, and first finished where a killed
// landing left it in part; into a [remainder], entry by entry ([heldCopies.fill]).
// One of another version is taken out first where no live run uses it, so no
// name is ever listed at two versions, and leaves the run's out where one does.
// The entry names the copy before it lands, so no copy of a live run is ever
// unnamed, and the lock is held throughout, so no two runs land into one
// directory at once.
func (h *heldCopies) land(built, name string, list copyList) error {
	if err := h.ours(); err != nil {
		return err
	}
	final := filepath.Join(h.dir, name)
	there, todo, err := h.stands(name, list)
	if err == nil && there == otherCopy {
		var used bool
		if used, err = h.used(name); err != nil {
			return fmt.Errorf("the runs that use the copy of %s could not be read: %w", name, err)
		}
		if used {
			return fmt.Errorf("another run in this home uses another version of %s, so this run's was not copied; "+
				"the next run after it ends gets its own", name)
		}
		if err = h.gone(name); err == nil {
			there, todo, err = h.stands(name, list)
		}
	}
	if err != nil {
		return err
	}
	had := slices.Contains(h.names, name)
	if !had {
		h.names = append(h.names, name)
		if err = h.write(); err != nil {
			h.names = h.names[:len(h.names)-1]
			return err
		}
	}
	switch there {
	case noCopy:
		if err = h.writeList(name, list); err != nil {
			break
		}
		if err = renameCopy(built, final); err != nil && h.ours() == nil {
			err = errors.Join(err, os.Remove(h.listPath(name)))
		}
	case remainder, partCopy:
		err = h.fill(built, name, list, todo)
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

// standing is what stands at a copy's place.
type standing string

// THE STANDINGS: nothing; the copy whole; what a killed landing of it left,
// each entry there as it landed; a REMAINDER, what nobody landed in a copy
// since taken out, whose list names at most the directories it is in; or a
// copy of another version, one somebody changed being none of its own.
const (
	noCopy    standing = "none"
	wholeCopy standing = "whole"
	partCopy  standing = "part"
	remainder standing = "remainder"
	otherCopy standing = "other"
)

// stands is what stands at name where list's copy is to land, and the lines
// still to land there, SKILL.md's last. A person's directory there, or an entry
// at a place the copy would take that no list names, is its error.
func (h *heldCopies) stands(name string, list copyList) (standing, []string, error) {
	final := filepath.Join(h.dir, name)
	info, err := os.Lstat(final)
	if errors.Is(err, fs.ErrNotExist) {
		return noCopy, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	was, err := h.readList(name)
	switch {
	case errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir():
		return "", nil, fs.ErrExist
	case err != nil:
		return "", nil, err
	case was.sum != "" && was.sum != list.sum:
		return otherCopy, nil, nil
	}
	var todo, last []string
	for _, line := range list.lines {
		rel := listedPath(line)
		path := filepath.Join(final, rel)
		_, err := os.Lstat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist) && rel == "SKILL.md":
			last = append(last, line)
			continue
		case errors.Is(err, fs.ErrNotExist):
			todo = append(todo, line)
			continue
		case err != nil:
			return "", nil, err
		}
		now, err := listLine(path, rel)
		same, landed := err == nil && now == line, slices.Contains(was.lines, line)
		switch {
		case landed && !same:
			return otherCopy, nil, nil
		case !same, !landed && !strings.HasPrefix(line, "d "):
			return "", nil, fmt.Errorf("the home's skills hold %s, which no run copied there as it stands; "+
				"once it is removed the skill is copied again", filepath.Join(name, rel))
		}
	}
	todo = append(todo, last...)
	switch {
	case was.sum == "":
		return remainder, todo, nil
	case len(todo) == 0:
		return wholeCopy, nil, nil
	}
	return partCopy, todo, nil
}

// fill lands todo, entries of built, at name one by one, replacing nothing, its
// list written first ([copyList]), which goes on naming the directories a
// remainder's did. A landing that fails and is alive to say so (a name taken
// half way) takes back what it landed itself, as long as it stands as it
// landed, and the list is again what it was. Without the lock nothing is
// undone, the directory being another run's to judge by that list.
func (h *heldCopies) fill(built, name string, list copyList, todo []string) error {
	was, err := h.readList(name)
	if err != nil {
		return err
	}
	now := copyList{sum: list.sum, lines: slices.Clone(list.lines)}
	for _, line := range was.lines {
		if !slices.Contains(now.lines, line) {
			now.lines = append(now.lines, line)
		}
	}
	if err = h.writeList(name, now); err != nil {
		return err
	}
	final := filepath.Join(h.dir, name)
	for i, line := range todo {
		rel := listedPath(line)
		if err = h.ours(); err == nil {
			err = landEntry(filepath.Join(built, rel), filepath.Join(final, rel))
		}
		if err == nil {
			continue
		}
		if h.ours() == nil {
			for _, landed := range slices.Backward(todo[:i]) {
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

// landEntry moves the file from to to, or makes the directory it is there.
func landEntry(from, to string) error {
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return os.Mkdir(to, info.Mode().Perm())
	}
	return renameCopy(from, to)
}

// gone takes the copy name out of the directory, by the executor's shell.
func (h *heldCopies) gone(name string) error {
	if err := h.ours(); err != nil {
		return err
	}
	out, err := exec.CommandContext(context.Background(), "sh", "-c", h.share.Gone, //nolint:gosec // the engine's own shell
		"crewlet-copies", h.dir, name).CombinedOutput()
	if err != nil {
		return fmt.Errorf("the copy of %s no run uses could not be taken out: %w: %s", name, err, bytes.TrimSpace(out))
	}
	h.said.Write(out)
	return nil
}

// release lets go of the lock, and is what the shell said meanwhile.
func (h *heldCopies) release() []string {
	_ = h.input.Close()
	_ = h.shell.Wait()
	var said []string
	for line := range strings.Lines(h.stderr.String() + h.said.String()) {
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

// text is the list as written: `copy <sum>`, `-` for none, its lines, and an
// `end` that tells a whole one from one cut short.
func (l copyList) text() string {
	sum := l.sum
	if sum == "" {
		sum = "-"
	}
	return strings.Join(append(append([]string{"copy " + sum}, l.lines...), "end"), "\n") + "\n"
}

// listForm is what each line of a list but its last reads as; the executor's
// copyGone holds a list to the same.
var listForm = regexp.MustCompile(`^(?s:copy (-|[0-9a-f]{64})|d .+|[fx] [0-9a-f]{64} .+)$`)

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
	return copyList{sum: sum, lines: lines[1:]}, nil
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
	f, err := os.Open(path) //nolint:gosec // a copy's own entry
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	text := sha256.New()
	if _, err = io.Copy(text, f); err != nil {
		return "", err
	}
	kind := "f"
	if info.Mode().Perm()&0o100 != 0 {
		kind = "x"
	}
	return fmt.Sprintf("%s %x %s", kind, text.Sum(nil), rel), nil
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
	staging, err := stagingFor(c.State, c.Spec)
	if err != nil {
		return err
	}
	held, err := holdCopies(ctx, c.State, c.Spec, nestedLockWait) // one not had is had at the script's next touch
	if err != nil {
		return err
	}
	err = held.takeBack(c.State, staging, said)
	said.sayAll(held.release())
	return err
}

// takeBack holds again every copy the run recorded that its entry no longer
// names, another run having dropped the entry; one it cannot have back is said
// once and forgotten.
func (h *heldCopies) takeBack(state, staging string, said *skips) error {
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
		err := h.retake(r, staging)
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
// as it was and landed ([heldCopies.land]).
func (h *heldCopies) retake(r copyRecord, staging string) error {
	built := filepath.Join(staging, r.Name)
	if there, _, err := h.stands(r.Name, r.list()); err == nil && there == wholeCopy {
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
	defer func() { _ = os.RemoveAll(built); _ = os.Remove(staging) }()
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
	err = h.land(built, r.Name, list)
	if errors.Is(err, fs.ErrExist) {
		return errors.New("the home's skills hold " + r.Name + " now")
	}
	return err
}
