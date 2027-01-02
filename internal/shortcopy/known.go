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
	"github.com/crewlet/crewlet/internal/shortcopy/lastwhole"
)

const (
	// knownFile, in a member's store directory, is what its next start is told of:
	// the copies known to be short ([known]).
	knownFile = "short-copies.json"

	// listFile is what a clean stop leaves there: the block files of every stream the
	// member holds one of several copies of ([Watch.LeaveList]).
	listFile = "stream-blocks.json"

	// thenFile is what a start makes of that list for the server that follows: who had a copy of each stream ([rosterThen]).
	thenFile = "stream-members.json"
)

// known is a copy that was short when this member last ran, or that lost files after
// its last clean stop.
type known struct {
	Stream string `json:"stream"`
	Group  string `json:"group"`
	// Created is when the stream was made ([streamCopy.remade]).
	Created time.Time `json:"created,omitzero"`
	// Member held Missing messages more, since Since. Both are empty where only the
	// files tell.
	Member  peerID    `json:"member,omitempty"`
	Missing uint64    `json:"missing,omitempty"`
	Since   time.Time `json:"since"`
	// Why is why the last start left the copy as it was.
	Why string `json:"why,omitempty"`
	// Held is what the copy held: as a clean stop left it, or else at the last look before
	// a crash. Members is who else was in its group.
	Held    *counts `json:"held,omitempty"`
	Members roster  `json:"members,omitempty"`
}

// short is what the alarm says of it until the copy has been compared.
func (k known) short() Short {
	s := Short{Stream: k.Stream, member: k.Member, Missing: k.Missing, Since: k.Since}
	if k.Why != "" {
		s.Refill = "not refilled at this node's start: " + k.Why
	}
	return s
}

// counts is what a member's server said of a copy.
type counts struct {
	Messages uint64    `json:"messages"`
	First    uint64    `json:"first"`
	Last     uint64    `json:"last"`
	FirstAt  time.Time `json:"first_at"`
	At       time.Time `json:"at"`
}

// rosterThen is the members that a stream's group had as this one last stopped.
type rosterThen struct {
	Group   string   `json:"group"`
	Members []peerID `json:"members"`
	// Owed is [stoppedCopy.Owed].
	Owed bool `json:"owed,omitempty"`
	// Arrived is [stoppedCopy.Arrived].
	Arrived []peerID `json:"arrived,omitempty"`
}

// stopList is what a clean stop leaves for the start after it.
type stopList struct {
	// Run is the id of the server that stopped.
	Run string `json:"run"`
	// Settled is whether every copy is in it, with its files.
	Settled bool                   `json:"settled"`
	Copies  map[string]stoppedCopy `json:"copies"`
}

// stoppedCopy is one stream's copy as a clean stop left it.
type stoppedCopy struct {
	counts

	Group   string    `json:"group"`
	Created time.Time `json:"created,omitzero"`
	Members roster    `json:"members,omitempty"`
	// Files is its block files with their sizes, and Unwritten whether its server no longer wrote it.
	Files     map[string]int64 `json:"files"`
	Unwritten bool             `json:"unwritten,omitempty"`
	// Unproven is whether it came back from a crash, or was found short, and wasn't shown to be whole since
	// ([record.proven]).
	Unproven bool `json:"unproven,omitempty"`
	// Differs is whether it and another one differed at a look, for however short a time, and weren't found to be alike after all
	// ([record.parts]).
	Differs bool `json:"differs,omitempty"`
	// Unmet is whether a leader in doubt may have cut it down, and it hadn't met the others since ([record.startsMet]).
	Unmet bool `json:"unmet,omitempty"`
	// Owed is whether another member's copy had still to meet this one, whose own had met all that were there before ([record.owes]). Only
	// this member's next start goes by it, and it tells nobody: this copy is as good as it was.
	Owed bool `json:"owed,omitempty"`
	// Arrived is whose copies had come and weren't found whole since ([record.arrives]), for this member's next start as well.
	Arrived []peerID `json:"arrived,omitempty"`

	// lost is whether one of them is gone since, or shorter.
	lost bool
}

// lacks is whether one of its block files isn't in now, or shorter there. A longer one lost
// nothing.
func (c stoppedCopy) lacks(now map[string]int64) bool {
	for name, size := range c.Files {
		if left, there := now[name]; !there || left < size {
			return true
		}
	}
	return false
}

// LeaveList reads what this member holds one of several copies of, while its server still
// runs, and answers what leaves the list of their block files once that has stopped. A
// stream of one copy has nobody to be refilled from. What couldn't be read is in the error,
// and the rest is listed all the same. NO LIST IS LEFT WHERE NOTHING COULD BE READ: an empty
// one says that there was no copy to lose.
func (w *Watch) LeaveList() (stopped func() error) {
	if w == nil || w.storeDir == "" {
		return func() error { return nil }
	}
	own, unread := w.ownCopies()
	if unread != nil {
		return func() error { return unread }
	}
	list := stopList{Copies: map[string]stoppedCopy{}, Settled: listsAll(w.storeDir, own)}
	w.mu.Lock()
	run := w.record.runs[w.record.self]
	list.Run = run.server
	for stream, c := range own { // One in doubt may have left the group since the last look, and another come.
		w.record.comes(stream, c)
	}
	w.record.startsMet(own, time.Now())
	for stream, c := range own {
		if len(c.members) > 1 {
			_, short := w.record.fullest(stream)
			_, strayed := w.record.strayed[stream]
			list.Copies[stream] = stoppedCopy{Group: c.group, Created: c.created, counts: *c.counts(), Members: w.record.rosterOf(stream, c.members),
				Unwritten: c.writes == writingStopped, Unproven: (run.crashed || short) && !w.record.proven(stream, c.members),
				Differs: strayed || w.record.looksOn(stream), Unmet: w.record.mustMeet[stream] && !w.record.met[stream],
				Owed: w.record.owes(stream, c.members), Arrived: w.record.arriving(stream, c.members)}
		}
	}
	w.mu.Unlock()
	return func() error { return writeList(w.storeDir, list) }
}

// writeList adds their files to the streams in list, and writes it.
func writeList(storeDir string, list stopList) error {
	var errs []error
	for stream, c := range list.Copies {
		var err error
		if c.Files, err = blockSizes(filepath.Join(streamDir(storeDir, stream), blocksDir)); err != nil {
			delete(list.Copies, stream)
			if !errors.Is(err, fs.ErrNotExist) { // Else it was removed since it was counted.
				list.Settled = false
				errs = append(errs, fmt.Errorf("shortcopy: list the files of stream %s: %w", stream, err))
			}
			continue
		}
		list.Copies[stream] = c
	}
	return errors.Join(append(errs, writeState(storeDir, listFile, list))...)
}

// readList is the copies as the last clean stop left them, and which of them lost a block file
// since. It removes that stop's list, which is good for the one start after it: a server that
// ran without leaving another moved the files. A member that crashed has none, which is nil.
func readList(storeDir string) (*stopList, error) {
	var list *stopList
	unread := readState(storeDir, listFile, &list)
	if err := errors.Join(unread, removeState(storeDir, listFile)); err != nil || list == nil {
		return nil, err // One that can't be read now isn't left for a later start, which would take it for its own.
	}
	var errs []error
	for stream, was := range list.Copies {
		files, err := blockSizes(filepath.Join(streamDir(storeDir, stream), blocksDir))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			list.Settled = false
			errs = append(errs, fmt.Errorf("shortcopy: read the files of stream %s: %w", stream, err))
			continue
		}
		was.lost = was.lacks(files)
		list.Copies[stream] = was
	}
	return list, errors.Join(errs...)
}

// endedCleanly is whether the last run on storeDir ended with a clean stop, by the list that one left.
// WHAT THE SERVER COULD NO LONGER WRITE ITS STOP DIDN'T WRITE EITHER: that copy comes back as one
// does after a crash. So does one that lost a block file since ([record.mends]). AND A STOP MENDS NOTHING:
// what came back from a crash, or is short, and was never shown to be whole since, is as it was. A store that holds no
// stream has nothing to lose, as a new one hasn't.
func endedCleanly(storeDir string, list *stopList) bool {
	if list != nil {
		return list.Settled && !slices.ContainsFunc(slices.Collect(maps.Values(list.Copies)), func(c stoppedCopy) bool { return c.Unwritten || c.Unproven || c.lost })
	}
	streams, err := os.ReadDir(streamDir(storeDir, ""))
	return len(streams) == 0 && (err == nil || errors.Is(err, fs.ErrNotExist))
}

// listsAll is whether own has every stream there is a directory of: a server that just started lists none
// at first, and leaves out one whose group it can't name yet.
func listsAll(storeDir string, own map[string]streamCopy) bool {
	streams, err := os.ReadDir(streamDir(storeDir, ""))
	return (err == nil || errors.Is(err, fs.ErrNotExist)) &&
		!slices.ContainsFunc(streams, func(e fs.DirEntry) bool { _, listed := own[e.Name()]; return !listed })
}

// HeldAlone is the streams, by name, that no member but self was known to hold whole when
// self last stopped cleanly, while another one's copy lacked messages. A copy that its member no
// longer wrote is none known to be whole, and may be the only one that is, self's too. After a crash
// there is no list, and none is named.
func HeldAlone(storeDir, self string) ([]string, error) {
	var list stopList
	if err := readState(storeDir, listFile, &list); err != nil {
		return nil, err
	}
	var alone []string
	for stream, c := range list.Copies {
		whole, lacking := false, false
		for member, m := range c.Members {
			if member != idOf(self) {
				whole = whole || m.Copy == copyWhole
				lacking = lacking || m.Copy == copyLacking
			}
		}
		if lacking && !whole && c.Members[idOf(self)].Copy != copyLacking {
			alone = append(alone, stream)
		}
	}
	slices.Sort(alone)
	return alone, nil
}

// Forget removes all that a member kept of its streams beside its server's own files ([StreamsBeside]), and what its last run said of them, for
// one whose streams are gone from storeDir.
func Forget(storeDir string) error {
	return errors.Join(os.RemoveAll(filepath.Join(storeDir, lastwhole.Dir)), os.RemoveAll(filepath.Join(storeDir, AsideDir)),
		removeState(storeDir, looksFile), removeState(storeDir, listFile), removeState(storeDir, thenFile), removeState(storeDir, knownFile),
		removeState(storeDir, aloneFile))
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
	names, _, err := lastwhole.BlocksIn(dir)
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
		if _, filling := r.filling[stream]; !filling {
			out[stream] = r.noteOf(s, r.own)
		}
	}
	return out
}

// noteOf is what is noted of this member's copy s: as its server counts it in own, or as the
// last run noted it while the server still opens it.
func (r *record) noteOf(s Short, own map[string]streamCopy) known {
	k, was := r.known[s.Stream]
	if !was {
		k = known{Stream: s.Stream, Since: s.Since}
	}
	if s.member != "" {
		k.Member, k.Missing = s.member, s.Missing
	}
	if c, held := own[s.Stream]; held {
		k.Group, k.Created, k.Held, k.Members = c.group, c.created, c.counts(), r.rosterOf(s.Stream, c.members)
	}
	return k
}

// rosterOf is the group of stream, members, as this member knows them now. A whole copy that a start may have cut down
// since is noted as none ([record.doubts]).
func (r *record) rosterOf(stream string, members []peerID) roster {
	out := roster{}
	for _, m := range members {
		n := noted{Name: r.names[m], Copy: r.full[stream][m], Lack: r.lacked[pair{stream, m}]}
		if n.Copy == copyWhole && !r.countsWhole(pair{stream, m}) {
			n.Copy = copyUnseen
		}
		out[m] = n
	}
	return out
}

// tells is whether two notes of a copy tell a start the same, but for the counts.
func (k known) tells(other known) bool {
	return k.Group == other.Group && k.Created.Equal(other.Created) && k.Member == other.Member && k.Since.Equal(other.Since) && k.Why == other.Why &&
		maps.EqualFunc(k.Members, other.Members, func(x, y noted) bool { return x.Name == y.Name })
}

// counted is whether they have the same counts too, and the others' copies are as full, which a
// look between two writes changes.
func (k known) counted(other known) bool {
	same := k.Missing == other.Missing && (k.Held == nil) == (other.Held == nil) && maps.Equal(k.Members, other.Members)
	if same && k.Held != nil {
		x, y := *k.Held, *other.Held
		return x.Messages == y.Messages && x.First == y.First && x.Last == y.Last
	}
	return same
}

// recall puts what the last run and the start left into a new record: the alarm stands
// from the first second. A copy both known and being filled lost files since that began
// ([BeforeStart]).
func (r *record) recall(short map[string]known, kept []*aside) {
	maps.Copy(r.known, short)
	for _, a := range kept {
		if _, lost := short[a.Stream]; !lost && a.Outcome == outcomeOpen && !a.used {
			r.filling[a.Stream] = a.short()
			r.unmeets(a.Stream) // The new copy met none, as in [Watch.fills].
			r.learn(a.Stream, a.Members)
		}
	}
	for stream, k := range short {
		r.learn(stream, k.Members)
	}
}

// learn takes what a note tells of the group of stream.
func (r *record) learn(stream string, members roster) {
	r.full[stream] = map[peerID]fullness{}
	for member, m := range members {
		if m.Name != "" {
			r.names[member] = m.Name
		}
		if member != r.self {
			r.weighed(pair{stream, member}, m.Copy, m.Lack)
		}
	}
	r.unlikens(stream) // This member's copy was another one then, as far as anybody knows.
}

// compared takes a look that held this copy of stream against member's: one known to be
// short is judged by that from here on, where member is the one that held more. Where that
// one isn't in the group, or only the files told, every other member is to be compared.
func (r *record) compared(stream string, member peerID, members []peerID) {
	k, ok := r.known[stream]
	if !ok {
		return
	}
	judged := member == k.Member
	if !slices.Contains(members, k.Member) {
		judged = !slices.ContainsFunc(members, func(m peerID) bool {
			_, short := r.differs[pair{stream, m}]
			return m != r.self && (short || !r.judged[pair{stream, m}])
		})
	}
	if judged {
		delete(r.known, stream)
	}
}
