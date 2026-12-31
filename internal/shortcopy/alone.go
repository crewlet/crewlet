package shortcopy

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/shortcopy/lastwhole"
)

// aloneFile, in a node's store directory, says since when it has run alone ([alone]).
const aloneFile = "alone.json"

// alone is since when a node runs with no other to compare its copies with, and when that was last so.
type alone struct {
	Since time.Time `json:"since"`
	Seen  time.Time `json:"seen"`
}

// BeforeStartAlone is [BeforeStart] of a node whose server starts with no others. It has nobody to be refilled from, so what its last run
// knew of its short copies goes.
//
// WHAT IT KEPT OF WHOLE COPIES STAYS, as at any start, and for [keepFor] from the first one alone: whoever starts one node alone may do
// so since the others are lost, or by a slip in its settings, and then this is all that is left of what they had it drop. It can't take
// that back into its cluster (internal/queue/jetstream, ErrStoreRanAlone): with a new store directory it leaves the files in the old one.
// NO FILE GOES FOR BEING THE SERVER'S TOO: that can have dropped messages and have the file still ([wholes.mayLack]).
func BeforeStartAlone(storeDir string, now time.Time) error {
	streams, err := wholesIn(storeDir)
	err = errors.Join(err, removeState(storeDir, listFile), removeState(storeDir, knownFile))
	if len(streams) == 0 {
		return errors.Join(err, removeState(storeDir, aloneFile))
	}
	copiesBlocks(storeDir, roomLeft)
	var is alone
	unread := readState(storeDir, aloneFile, &is)
	if unread == nil {
		_ = longEnough(&is.Since, &is.Seen, now) // The first look removes what is over ([Alone]).
		unread = writeState(storeDir, aloneFile, is)
	}
	bytes, uncounted := KeptBeside(storeDir)
	if err = errors.Join(err, unread, uncounted); unread == nil {
		dirs := slices.DeleteFunc([]string{filepath.Join(storeDir, lastwhole.Dir), filepath.Join(storeDir, AsideDir)}, func(dir string) bool {
			_, missing := os.Stat(dir)
			return errors.Is(missing, fs.ErrNotExist)
		})
		logging.Get("shortcopy").Info("whole_copies_stay", "streams", streams, "bytes", bytes, "dirs", dirs, "until", is.Since.Add(keepFor),
			"detail", "this node runs alone now, and keeps the files of the copies that were whole in its fleet until then: what the others "+
				"had its broker drop is in them alone. They go sooner only where the volume runs out of room, and stay in a store directory "+
				"that no node runs on any more")
	}
	return err
}

// wholesIn is the streams of which a member keeps anything as it was in a whole copy, a name of its server's own file too.
func wholesIn(storeDir string) ([]string, error) {
	sets, err := lastwhole.Open(storeDir)
	untold, unread := untoldIn(storeDir)
	streams := sets.Streams()
	for _, a := range untold {
		streams = append(streams, a.Stream)
	}
	slices.Sort(streams)
	return slices.Compact(streams), errors.Join(err, unread)
}

// Alone looks after that on a node that runs alone, where no [Watch] does: once a minute it gives way for want of room, and it goes once
// its time is over. It goes by the files, and ends with the last of them.
type Alone struct {
	w       *Watch
	wake    chan struct{} // Asks for a look now.
	stop    context.CancelFunc
	looking sync.WaitGroup
}

// StartAlone begins that at storeDir, until [Alone.Close]. Nil where nothing is kept.
func StartAlone(ctx context.Context, storeDir string) *Alone {
	if streams, err := wholesIn(storeDir); len(streams) == 0 && err == nil {
		return nil
	}
	running, stop := context.WithCancel(context.WithoutCancel(ctx))
	a := &Alone{w: &Watch{storeDir: storeDir, record: newRecord("")}, wake: make(chan struct{}, 1), stop: stop}
	a.looking.Go(func() {
		tick, m := time.NewTicker(lookEvery), newMender(a.w)
		defer tick.Stop()
		for m.looksAlone(running, time.Now()) {
			select {
			case <-running.Done():
				return
			case <-tick.C:
			case <-a.wake:
			}
		}
	})
	return a
}

// Close ends it. Nil is a node that keeps nothing.
func (a *Alone) Close() {
	if a != nil {
		a.stop()
		a.looking.Wait()
	}
}

// Kept is [Watch.Kept] of a node alone, all of it with the one date.
func (a *Alone) Kept() Kept {
	if a == nil {
		return Kept{}
	}
	return a.w.Kept()
}

// LeaveFree is [Watch.LeaveFree] of a node alone, which looks at once by what it is told.
func (a *Alone) LeaveFree(bytes func() (int64, error)) {
	if a == nil {
		return
	}
	a.w.LeaveFree(bytes)
	select {
	case a.wake <- struct{}{}:
	default: // It is asked already.
	}
}

// looksAlone is one look, and answers whether anything is left to look after.
func (m *mender) looksAlone(ctx context.Context, now time.Time) bool {
	w, k := m.w, &m.w.wholes
	var is alone
	err := readState(w.storeDir, aloneFile, &is)
	was := is
	if longEnough(&is.Since, &is.Seen, now) { // Never by a date that can't be read, which is of now then.
		if err = errors.Join(forgetWholes(w.storeDir), removeState(w.storeDir, aloneFile)); err == nil {
			w.mu.Lock()
			w.kept = Kept{}
			w.mu.Unlock()
			return false
		}
	}
	if err == nil && (!is.Since.Equal(was.Since) || is.Seen.Sub(was.Seen) >= noteEvery) {
		err = writeState(w.storeDir, aloneFile, is)
	}
	k.until = is.Since.Add(keepFor)
	k.weighed, k.counted = time.Time{}, time.Time{} // The last look was a minute ago.
	err = errors.Join(err, m.settlesByFiles(ctx, now))
	untold, unread := untoldIn(w.storeDir)
	m.untold = map[string][]*aside{}
	for _, a := range untold {
		m.untold[a.Stream] = append(m.untold[a.Stream], a)
	}
	m.unreadWholes(errors.Join(err, unread))
	m.counts(now)
	return len(k.sets.Streams())+len(untold) > 0 || unread != nil
}

// forgetWholes removes all that a node kept of whole copies which has run alone for long enough.
func forgetWholes(storeDir string) error {
	streams, err := wholesIn(storeDir)
	bytes, uncounted := KeptBeside(storeDir)
	sets, unread := lastwhole.Open(storeDir)
	_, _, unremoved := removesUntold(storeDir)
	for _, stream := range sets.Streams() {
		unremoved = errors.Join(unremoved, sets.Drop(stream))
	}
	if unremoved = errors.Join(unremoved, sets.Note()); unremoved == nil && len(streams) > 0 {
		logging.Get("shortcopy").Info("whole_copies_removed", "streams", streams, "bytes", bytes, "store_dir", storeDir,
			"detail", "this node has run alone for three days, so what it kept of the copies that were whole in its fleet is gone")
	}
	return errors.Join(err, uncounted, unread, unremoved)
}
