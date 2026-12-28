package settingsfile

import (
	"os"
	"path/filepath"
	"time"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/textcut"
)

// Begin is the file as an engine of node is to be started with it, and the change of it that this start tries
// ([ChangeTrying]) or settled, nil for neither. The lock of [File.Hold] goes with the file it answers, and nobody
// calls it whom that refused: it is what says that the process before has ended.
//
// NOTHING BUT THE NEXT PROCESS OF THE NODE PUTS AN OLD FILE BACK. However an engine on trial ends, by an error, a kill
// or a power cut, another one follows, and what lies there tells it.
//
// An error beside a change is that something about it couldn't be written down. One without is a change that can
// neither be tried nor taken back: WHAT THE FILE HELD BEFORE IT is then the answer, and stays there for the next one.
func (f *File) Begin(node string) (*File, *Change, error) { return f.follow(node, true) }

// Settle is [File.Begin] for what stands in for an engine, and tries nothing: a change that no engine was started with
// yet stays one, and [File.Proven] is the file without it.
func (f *File) Settle(node string) (*File, *Change, error) { return f.follow(node, false) }

// follow goes on with node's last change from where the process before this one left it.
func (f *File) follow(node string, tries bool) (*File, *Change, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	lies, err := f.find(node)
	if err != nil {
		return f, nil, err
	}
	if lies.change == nil || lies.change.State.Settled() {
		if f.release != nil {
			// Left there by a process that was killed as it made a change or settled one. What stays goes with the next.
			_ = f.drop(node, passing)
		}
		return f, nil, nil
	}
	c, state := lies.change, lies.state()
	switch {
	case state.Settled():
		why := ""
		if state == ChangePutBack && lies.old != "" {
			why = "the process that was to change the file ended before it did"
		}
		return f, &c.Change, f.settle(node, c, state, why)
	case state == ChangeUntried && !tries:
		return f, nil, nil
	}
	before, err := f.before(node, lies)
	if err != nil {
		return f, nil, err
	}
	if state == ChangeUntried {
		// MARKED BEFORE IT IS TRIED: one that isn't, and fails, would be tried again at each start.
		if err = os.Rename(f.beside(node, beforeSuffix), f.beside(node, triedSuffix)); err == nil {
			c.State = ChangeTrying
			return f, &c.Change, hostbox.SyncDir(filepath.Dir(f.target))
		}
	} else {
		err = f.putBack(node, lies, "its process ended while it tried that, and nothing says why: it was killed, for want "+
			"of memory say, or it crashed")
	}
	before.release, f.release = f.release, nil
	if c.State == ChangePutBack {
		return before, &c.Change, err
	}
	return before, nil, err
}

// AwaitsKeeping says of the change that this process tries, and is at work with, that it goes back to what it had then
// unless somebody has it keep the change by that time ([Asked.NeedsKeeping]).
func (f *File) AwaitsKeeping(until time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keepBy = until.UTC()
}

// Kept settles the change that node's engine was started with: it is at work with it, and was told to keep it where that
// takes somebody. Somebody may have written over the file meanwhile, and what they wrote stays.
func (f *File) Kept(node string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	lies, err := f.find(node)
	if err != nil || lies.change == nil || lies.change.State.Settled() {
		return err
	}
	state := lies.state()
	if state == ChangeTrying {
		state = ChangeKept
	}
	return f.settle(node, lies.change, state, "")
}

// Failed keeps why the engine that was started with node's change doesn't keep it, for the process that puts the old file
// back to say.
func (f *File) Failed(node, why string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	lies, err := f.find(node)
	if err != nil || lies.change == nil || lies.state() != ChangeTrying {
		return err
	}
	lies.change.Why = textcut.Within(why, whyMost)
	return f.note(node, lies.change)
}
