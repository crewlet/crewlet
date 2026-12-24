package shortcopy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/hostbox"
)

const (
	// knownFile, in a member's store directory, is what its next start is told of:
	// the copies known to be short ([known]).
	knownFile = "short-copies.json"

	// listFile is what a clean stop leaves there: the block files of every stream the
	// member holds one of several copies of ([Watch.LeaveList]).
	listFile = "stream-blocks.json"
)

// known is a copy that was short when this member last ran, or that lost files after
// its last clean stop.
type known struct {
	Stream string `json:"stream"`
	Group  string `json:"group"`
	// Member held Missing messages more, since Since. Both are empty where only the
	// files tell.
	Member  string    `json:"member,omitempty"`
	Missing uint64    `json:"missing,omitempty"`
	Since   time.Time `json:"since"`
	// Why is why the last start left the copy as it was.
	Why string `json:"why,omitempty"`
	// Stopped is the copy as the stop left it, where files are gone since.
	Stopped *counts `json:"stopped,omitempty"`
}

// short is what the alarm says of it until the copy has been compared.
func (k known) short() Short {
	s := Short{Stream: k.Stream, Member: k.Member, Missing: k.Missing, Since: k.Since}
	if k.Why != "" {
		s.Refill = "not refilled at this node's start: " + k.Why
	}
	return s
}

// counts is what a member's server said of a copy last, before it stopped.
type counts struct {
	Messages uint64    `json:"messages"`
	First    uint64    `json:"first"`
	Last     uint64    `json:"last"`
	FirstAt  time.Time `json:"first_at"`
	At       time.Time `json:"at"`
}

// stoppedCopy is one stream's copy as a clean stop left it.
type stoppedCopy struct {
	counts

	Group string `json:"group"`
	// Files is its block files with their sizes.
	Files map[string]int64 `json:"files"`
}

// lost is whether one of its block files is gone from now, or shorter there. A longer
// one lost nothing.
func (c stoppedCopy) lost(now map[string]int64) bool {
	for name, size := range c.Files {
		if left, there := now[name]; !there || left < size {
			return true
		}
	}
	return false
}

// LeaveList reads what this member holds one of several copies of, while its server still
// runs, and answers what leaves the list of their block files once that has stopped. A
// stream of one copy has nobody to be refilled from.
func (w *Watch) LeaveList() (stopped func() error) {
	if w == nil || w.storeDir == "" {
		return func() error { return nil }
	}
	own, _ := w.ownCopies()
	maps.DeleteFunc(own, func(_ string, c streamCopy) bool { return len(c.members) < 2 })
	return func() error { return writeList(w.storeDir, own) }
}

func writeList(storeDir string, streams map[string]streamCopy) error {
	list := map[string]stoppedCopy{}
	for stream, c := range streams {
		files, err := blockSizes(filepath.Join(streamDir(storeDir, stream), blocksDir))
		if errors.Is(err, fs.ErrNotExist) {
			continue // Removed since it was counted.
		}
		if err != nil {
			return fmt.Errorf("shortcopy: list the files of stream %s: %w", stream, err)
		}
		list[stream] = stoppedCopy{Group: c.group, Files: files,
			counts: counts{Messages: c.msgs, First: c.first, Last: c.last, FirstAt: c.firstAt, At: c.at}}
	}
	return writeState(storeDir, listFile, list)
}

// lostFiles is the copies that lost a block file since the last clean stop. It removes
// that stop's list, which is good for the one start after it: a server that ran without
// leaving another moved the files. A member that crashed has none.
func lostFiles(storeDir string, now time.Time) (map[string]known, error) {
	var list map[string]stoppedCopy
	if err := readState(storeDir, listFile, &list); err != nil {
		return nil, err
	}
	if err := removeState(storeDir, listFile); err != nil {
		return nil, err
	}
	out := map[string]known{}
	var errs []error
	for stream, was := range list {
		files, err := blockSizes(filepath.Join(streamDir(storeDir, stream), blocksDir))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("shortcopy: read the files of stream %s: %w", stream, err))
			continue
		}
		if was.lost(files) {
			before := was.counts
			out[stream] = known{Stream: stream, Group: was.Group, Since: now.UTC(), Stopped: &before}
		}
	}
	return out, errors.Join(errs...)
}

// Forget removes what a member's last run left for its next start, for one that runs
// alone from now on: it has nobody to be refilled from.
func Forget(storeDir string) error {
	return errors.Join(removeState(storeDir, listFile), removeState(storeDir, knownFile))
}

func readKnown(storeDir string) (map[string]known, error) {
	var noted map[string]known
	err := readState(storeDir, knownFile, &noted)
	out := map[string]known{} // Never nil, whatever the file holds.
	maps.Copy(out, noted)
	return out, err
}

func writeKnown(storeDir string, short map[string]known) error {
	if len(short) == 0 {
		return removeState(storeDir, knownFile)
	}
	return writeState(storeDir, knownFile, short)
}

// readState reads one of the two files into out, which stays as it is where there is
// none. One that can't be understood is as good as none: each is written whole.
func readState(storeDir, name string, out any) error {
	body, err := os.ReadFile(filepath.Join(storeDir, name)) //nolint:gosec // the node's own store directory
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("shortcopy: %w", err)
	}
	_ = json.Unmarshal(body, out)
	return nil
}

func writeState(storeDir, name string, state any) error {
	body, err := json.Marshal(state)
	if err == nil {
		err = hostbox.ReplaceFile(filepath.Join(storeDir, name), bytes.NewReader(body))
	}
	if err == nil {
		err = hostbox.SyncDir(storeDir)
	}
	if err != nil {
		return fmt.Errorf("shortcopy: write %s: %w", name, err)
	}
	return nil
}

func removeState(storeDir, name string) error {
	err := os.Remove(filepath.Join(storeDir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		err = hostbox.SyncDir(storeDir)
	}
	if err != nil {
		return fmt.Errorf("shortcopy: remove %s: %w", name, err)
	}
	return nil
}

// blockSizes is the block files of a directory with their sizes.
func blockSizes(dir string) (map[string]int64, error) {
	names, _, err := blocksIn(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, name := range names {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		out[name] = info.Size()
	}
	return out, nil
}

// remembers is what the next start is told of now. A copy being filled isn't in it: what
// was set aside tells of that one.
func (r *record) remembers() map[string]known {
	out := map[string]known{}
	for stream, s := range r.standing() {
		if _, filling := r.filling[stream]; filling {
			continue
		}
		k, was := r.known[stream]
		if !was {
			k = known{Stream: stream, Group: r.raft[stream], Since: s.Since}
		}
		if s.Member != "" {
			k.Member, k.Missing = s.Member, s.Missing
		}
		out[stream] = k
	}
	return out
}

// sameKnown is whether two notes tell a start the same: how many messages are missing
// changes with every write of some streams, and decides nothing.
func sameKnown(a, b map[string]known) bool {
	return maps.EqualFunc(a, b, func(x, y known) bool {
		return x.Group == y.Group && x.Member == y.Member && x.Since.Equal(y.Since) && x.Why == y.Why
	})
}

// recall puts what the last run and the start left into a new record: the alarm stands
// from the first second. A copy both known and being filled lost files since that began
// ([BeforeStart]).
func (r *record) recall(short map[string]known, kept []*aside) {
	maps.Copy(r.known, short)
	for _, a := range kept {
		if _, lost := short[a.Stream]; !lost && a.Outcome == outcomeOpen && !a.used {
			r.filling[a.Stream] = a.short()
		}
	}
}

// compared takes a look that held this copy of stream against member's: one known to be
// short is judged by that from here on, where member is the one that held more. Where that
// one isn't in the group, or only the files told, every other member is to be compared.
func (r *record) compared(stream, member string, members []string) {
	k, ok := r.known[stream]
	if !ok {
		return
	}
	judged := member == k.Member
	if !slices.Contains(members, k.Member) {
		judged = !slices.ContainsFunc(members, func(m string) bool {
			_, short := r.differs[pair{stream, m}]
			return m != r.self && (short || !r.judged[pair{stream, m}])
		})
	}
	if judged {
		delete(r.known, stream)
	}
}
