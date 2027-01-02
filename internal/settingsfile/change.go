package settingsfile

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/textcut"
)

// ChangeState is how far a change of the file has got ("A change is tried" in the package doc).
type ChangeState string

const (
	// ChangeUntried is one that no engine was started with yet.
	ChangeUntried ChangeState = "untried"
	// ChangeTrying is one that an engine was started with and that isn't settled: the node isn't at work with it yet, or
	// is and waits to be told to keep it ([Change.KeepBy]).
	ChangeTrying ChangeState = "trying"
	// ChangeKept is one that an engine got to work with, and that somebody had it keep where that takes somebody.
	ChangeKept ChangeState = "kept"
	// ChangePutBack is one whose file holds again what it held before.
	ChangePutBack ChangeState = "put_back"
	// ChangeOverwritten is one that somebody wrote over before it was settled: what they wrote stays.
	ChangeOverwritten ChangeState = "overwritten"
)

// ChangeStates is every state there is, in the order a change can pass them.
func ChangeStates() []ChangeState {
	return []ChangeState{ChangeUntried, ChangeTrying, ChangeKept, ChangePutBack, ChangeOverwritten}
}

// Settled reports whether nothing is to become of a change any more.
func (s ChangeState) Settled() bool {
	return s == ChangeKept || s == ChangePutBack || s == ChangeOverwritten
}

// Valid reports whether this build knows s.
func (s ChangeState) Valid() bool { return slices.Contains(ChangeStates(), s) }

// Asked is a change as somebody asked for it.
type Asked struct {
	// By, ByKind and OperatorID are who did, as an [iam.Actor] has them, and At when.
	By         string        `json:"by"`
	ByKind     iam.ActorKind `json:"by_kind"`
	OperatorID string        `json:"operator_id,omitempty"`
	At         time.Time     `json:"at"`
	// Settings are the ones it moves, by path.
	Settings []string `json:"settings"`
	// NeedsKeeping is that the node being at work with it isn't enough, and somebody has to come in to the node and have
	// it keep the change: one that may have shut everybody out.
	NeedsKeeping bool `json:"needs_keeping"`
}

// Change is the last change that a node's process made in the file, and what became of it.
type Change struct {
	Asked
	// State is empty in the file beside the settings file for as long as the change isn't settled: what else lies
	// there says how far it has got.
	State ChangeState `json:"state,omitempty"`
	// Why is what kept the node from getting to work with one that was put back.
	Why string `json:"why,omitempty"`
	// SettledAt is when nothing was to become of it any more, zero until then.
	SettledAt time.Time `json:"settled_at,omitzero"`
	// KeepBy is when the node goes back to what it had unless it was told by then to keep the change, which it is at
	// work with. Zero for any other: the time is counted by the process that tries it, and ends with that.
	KeepBy time.Time `json:"keep_by,omitzero"`
}

// record is a change as it lies beside the file, with the digests of what that held before and after it: by them what
// lies there is known to be the change's.
type record struct {
	Change
	Before string `json:"before"`
	After  string `json:"after"`
	// Former is the change as it was before it was changed again, and still is where the process was killed between
	// writing this and the file.
	Former *record `json:"former,omitempty"`
}

// What the names of the files beside the settings file end with, after the node's id.
const (
	recordSuffix = ".change"
	// beforeSuffix is what the file held before a change that wasn't tried yet, and triedSuffix the same once an
	// engine was started with it.
	beforeSuffix = ".before"
	triedSuffix  = ".before-tried"
	// nextSuffix is a text on its way to the file, and stagedSuffix a record on its way to its own.
	nextSuffix   = ".next"
	stagedSuffix = ".change-next"
	// checkSuffix is a text that is only looked at ([File.Staged]).
	checkSuffix = ".check"
)

// passing is every name but the record's, which stays.
var passing = []string{nextSuffix, beforeSuffix, triedSuffix, checkSuffix}

var (
	// ErrTrying is a change that an engine keeps from being made that is trying the one before it.
	ErrTrying = errors.New("the change before this one is being tried")
	// ErrEdited is a change of a text that the file no longer holds.
	ErrEdited = errors.New("the file was edited meanwhile")
)

// beside is the path of what the process of node keeps beside the file.
func (f *File) beside(node, suffix string) string {
	dir, name := filepath.Split(f.target)
	return dir + lockPrefix(name) + node + suffix
}

// found is what lies beside the file of the last change of it.
type found struct {
	// change is nil where none was ever made.
	change *record
	// now is the digest of what the file holds, and old the end of the name under which what it held before the
	// change lies there, empty where nothing does.
	now, old string
}

// find looks what lies there of node's last change. Under mu.
func (f *File) find(node string) (found, error) {
	if f.target == "" {
		return found{}, nil
	}
	raw, err := os.ReadFile(f.beside(node, recordSuffix))
	if errors.Is(err, fs.ErrNotExist) {
		return found{}, nil
	}
	lies := found{change: new(record)}
	if err == nil {
		err = json.Unmarshal(raw, lies.change)
	}
	if err != nil {
		return found{}, fmt.Errorf("settingsfile: read what was changed in %s: %w", f.path, err)
	}
	text, err := os.ReadFile(f.target)
	if err != nil {
		return found{}, fmt.Errorf("settingsfile: read %s: %w", f.path, err)
	}
	lies.now = digest(text)
	if former := lies.change.Former; former != nil && lies.now == former.After {
		lies.change = former
	}
	lies.change.Former = nil
	for _, suffix := range []string{triedSuffix, beforeSuffix} {
		switch text, err = os.ReadFile(f.beside(node, suffix)); {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return found{}, fmt.Errorf("settingsfile: read what %s held before it was changed: %w", f.path, err)
		case digest(text) == lies.change.Before:
			lies.old = suffix
			return lies, nil
		}
	}
	return lies, nil
}

// state is how far the change has got. WHAT LIES THERE SAYS IT, not what was last written down: a process may have
// ended between the two.
func (l found) state() ChangeState {
	switch {
	case l.change.State.Settled():
		return l.change.State
	case l.now == l.change.After && l.old == triedSuffix:
		return ChangeTrying
	case l.now == l.change.After && l.old == beforeSuffix:
		return ChangeUntried
	case l.now == l.change.After:
		return ChangeKept
	case l.now == l.change.Before:
		return ChangePutBack
	}
	return ChangeOverwritten
}

// Change is the last change that was made in the file for node, nil for none.
func (f *File) Change(node string) (*Change, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	lies, err := f.find(node)
	if err != nil || lies.change == nil {
		return nil, err
	}
	if lies.change.State = lies.state(); lies.change.State == ChangeTrying {
		lies.change.KeepBy = f.keepBy
	}
	return &lies.change.Change, nil
}

// Proven is the file less a change for node that isn't settled: what an engine of it got to work with last. What
// stands in for one goes by it.
func (f *File) Proven(node string) (*File, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	lies, err := f.find(node)
	if err != nil || lies.change == nil || lies.state().Settled() {
		return f, err
	}
	before, err := f.before(node, lies)
	if err != nil {
		return f, err
	}
	return before, nil
}

// before is the file as it was before a change that isn't settled.
func (f *File) before(node string, lies found) (*File, error) {
	text, err := os.ReadFile(f.beside(node, lies.old))
	if err != nil {
		return nil, fmt.Errorf("settingsfile: read what %s held before it was changed: %w", f.path, err)
	}
	return &File{path: f.path, target: f.target, text: text, unheld: f.unheld}, nil
}

// Make puts text in the place of base, which the file holds, for node, and keeps what it held before until the change is
// settled. ONE THAT NO ENGINE WAS STARTED WITH YET CAN BE CHANGED AGAIN and stays one change, as asked for last: what is
// put back where it fails is what the file held before the first. Where anything fails, the file and what is known of
// its last change stay as they were; and where [File.Replaceable] or [File.Hold] refused, so does this.
func (f *File) Make(node string, base, text []byte, asked Asked) error {
	if err := f.Replaceable(); err != nil {
		return err
	}
	if f.unheld != nil {
		return f.unheld
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	lies, err := f.find(node)
	if err != nil {
		return err
	}
	made, anew := &record{Change: Change{Asked: asked}, Before: digest(base), After: digest(text)}, passing
	if lies.change != nil {
		switch lies.state() {
		case ChangeTrying:
			return fmt.Errorf("settingsfile: change %s: %w", f.path, ErrTrying)
		case ChangeUntried:
			made.Before, made.Former, anew = lies.change.Before, lies.change, []string{nextSuffix}
		}
	}
	if err = f.drop(node, anew); err == nil {
		if err = f.replace(node, base, text, made); err == nil {
			return nil
		}
		err = errors.Join(err, f.drop(node, anew), f.note(node, lies.change))
	}
	return fmt.Errorf("settingsfile: change %s: %w", f.path, err)
}

// Staged has look see text in a file as the settings file is, at the path it is handed, and takes that away again: a program
// that is asked what it would make of a text has to read it somewhere. BESIDE THE SETTINGS FILE, where who may read it was
// settled, and where the node's next process finds it if this one is killed meanwhile.
func (f *File) Staged(node string, text []byte, look func(path string) error) error {
	if f.unheld != nil {
		return f.unheld
	}
	f.looking.Lock()
	defer f.looking.Unlock()
	path, only := f.beside(node, checkSuffix), []string{checkSuffix}
	err := f.drop(node, only)
	if err == nil {
		err = f.stage(path, text)
	}
	if err != nil {
		return fmt.Errorf("settingsfile: put a changed copy beside %s: %w", f.path, err)
	}
	defer func() { _ = f.drop(node, only) }()
	return look(path)
}

// replace has the file hold text and not base, once all that it takes to undo that lies beside it.
func (f *File) replace(node string, base, text []byte, c *record) error {
	if err := f.stage(f.beside(node, nextSuffix), text); err != nil {
		return err
	}
	if c.Former == nil {
		if err := f.stage(f.beside(node, beforeSuffix), base); err != nil {
			return err
		}
	}
	if err := f.note(node, c); err != nil {
		return err
	}
	// AS LATE AS IT CAN BE LOOKED AT: from here to the rename nobody is told that their edit is lost.
	now, err := f.Now()
	if err != nil {
		return err
	}
	if now.target != f.target || !bytes.Equal(now.text, base) {
		return ErrEdited
	}
	if err = os.Rename(f.beside(node, nextSuffix), f.target); err != nil {
		return err
	}
	// Whichever of the two a power cut leaves there, the next start knows it.
	_ = hostbox.SyncDir(filepath.Dir(f.target))
	return nil
}

// putBack has the file hold what it held before the change. THE NAME MOVES, which a full disk doesn't keep it from, and
// leaves nothing to put back a second time.
func (f *File) putBack(node string, lies found, why string) error {
	if err := os.Rename(f.beside(node, lies.old), f.target); err != nil {
		return fmt.Errorf("settingsfile: put %s back as it was: %w", f.path, err)
	}
	return f.settle(node, lies.change, ChangePutBack, why)
}

// settle writes down that nothing is to become of c any more, and drops what is left of it. why is for one that says
// nothing of that yet.
func (f *File) settle(node string, c *record, state ChangeState, why string) error {
	c.State, c.SettledAt = state, time.Now().UTC()
	if c.Why == "" {
		c.Why = textcut.Within(why, whyMost)
	}
	return errors.Join(f.drop(node, passing), f.note(node, c))
}

// whyMost bounds what is kept of an error. The engine's log has the whole of it.
const whyMost = 1 << 10

// drop removes what lies beside the file under suffixes of a change that is settled, or wasn't made: whoever reads the
// folder finds one settings file, and no old credential.
func (f *File) drop(node string, suffixes []string) error {
	var errs []error
	for _, suffix := range suffixes {
		if err := os.Remove(f.beside(node, suffix)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// note keeps c beside the file, in the place of what was known of the change before it, and nothing where c is nil.
func (f *File) note(node string, c *record) error {
	if c == nil {
		if err := os.Remove(f.beside(node, recordSuffix)); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return f.put(node, recordSuffix, stagedSuffix, raw)
}

// put keeps raw beside the file under suffix, by way of a file under staging, in the place of what lay there. Only the process's own user
// reads it.
func (f *File) put(node, suffix, staging string, raw []byte) error {
	dir, err := os.OpenRoot(filepath.Dir(f.target))
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	name, staged := filepath.Base(f.beside(node, suffix)), filepath.Base(f.beside(node, staging))
	// What a process left there that was killed as it wrote.
	if err = dir.Remove(staged); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err = hostbox.ReplaceFileStaged(dir, name, staged, bytes.NewReader(append(raw, '\n'))); err != nil {
		return err
	}
	return hostbox.SyncRoot(dir)
}

// stage puts text in a new file at path that is as the settings file is, but for what it holds: whose it is, which
// group's, and who may read it or write to it. Nobody else could while it was written.
func (f *File) stage(path string, text []byte) (err error) {
	as, err := os.Open(f.target)
	if err != nil {
		return err
	}
	defer func() { _ = as.Close() }()
	to, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, hostbox.FileMode)
	if err != nil {
		return err
	}
	defer func() {
		if closed := to.Close(); err == nil {
			err = closed
		}
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	if _, err = to.Write(text); err != nil {
		return err
	}
	if err = sameAccess(as, to); err != nil {
		return fmt.Errorf("give %s the same readers: %w", path, err)
	}
	return to.Sync()
}

func digest(text []byte) string {
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:])
}
