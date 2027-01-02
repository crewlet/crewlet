package shortcopy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/shortcopy/lastwhole"
)

const (
	// AsideDir holds, in a member's store directory, the blocks of the copies it
	// took anew: a directory a stream, in it one named for the time. Beside the
	// server's own directory, on the same volume.
	AsideDir = "set-aside"

	// noteFile is what is known of a copy set aside, beside its blocks.
	noteFile = "note.json"

	// markFile, in the server's directory of a stream, holds the name of the
	// directory its blocks were last set aside in. The server removes it with the
	// copy, so a copy that still has it never left ([aside.inUse]). The files don't
	// tell: a copy in use rolls and compacts its last block within seconds.
	markFile = "crewlet-set-aside"

	// raftDir is nats-server's: the raft logs, a directory a group, in the system
	// account's. The one of a copy set aside gets the mark too ([aside.onOldLog]).
	raftDir = "_js_"

	// unfinished ends the name of a directory not all blocks are in yet.
	unfinished = ".part"

	// blocksDir is nats-server's: a stream's messages.
	blocksDir = lastwhole.BlocksDir

	// roomLeft is what a volume keeps free beside a copy taken anew: a full one
	// stops every stream of the member. What a backup leaves free too.
	roomLeft = 1 << 30

	// keepFor is how long the group has to have been whole before old blocks go:
	// what turns out to be missing on a Friday evening is noticed by Monday's.
	keepFor = 3 * 24 * time.Hour

	// awayFor is how long the group may go unseen, a member of it being away,
	// without keepFor starting anew: a rolling restart takes minutes. Longer is an
	// outage, in which nobody looks for what is missing.
	awayFor = time.Hour

	// looksFile, in a member's store directory, holds what the looks found of each
	// directory below AsideDir ([looked]): one file, since after a rolling restart there
	// are hundreds of those, and it follows the looks.
	looksFile = "set-aside.json"

	// noteEvery is how often it does: what a restart loses of them has to stay well
	// within awayFor.
	noteEvery = awayFor / 6
)

// outcome is what became of the copy made in the place of one set aside.
type outcome string

const (
	// outcomeOpen is a copy on its way, or not seen whole yet.
	outcomeOpen  outcome = ""
	outcomeWhole outcome = "whole"
	// outcomeAlike is one that is like one other, while a third couldn't be compared ([groupAlike]). Found short later it came out
	// short, and that says nothing of the volume's files either, so it counts as a try.
	outcomeAlike outcome = "alike"
	// outcomeShort is one that came out short like the old one.
	outcomeShort outcome = "short"
	// outcomeCut is one that came out short because it was made on the old one's raft
	// log, after a crash while that one was let go, or since the log couldn't be moved
	// ([aside.takeLog]). It says nothing of the volume's files, so it doesn't count as a try.
	outcomeCut outcome = "cut"
	// outcomeMoved is one that was never made here: the stream has all its copies without this member, since another one got it or there is one
	// fewer to be ([record.wentElsewhere]). Whoever holds them judges them. No try, for no copy was made here.
	outcomeMoved outcome = "moved"
	// outcomeUntold is no copy taken anew, but blocks this member had when all copies were last whole, of which
	// nobody can tell why they went ([mender.renews]).
	outcomeUntold outcome = "untold"
)

// aside is a copy set aside, and what its note says.
type aside struct {
	Stream string `json:"stream"`
	Bytes  int64  `json:"bytes"`
	// At is when it was. It had been short since Since, of Missing messages that
	// Member held: what the alarm goes on saying until the new copy is whole.
	At      time.Time `json:"at"`
	Since   time.Time `json:"since"`
	Missing uint64    `json:"missing"`
	Member  peerID    `json:"member"`
	// Group is its raft group, which the new copy has too where the stream keeps more than two,
	// and Members who was in it, this member among them: another one there since got the new
	// copy. Created is when the stream was made ([known]), and Held what the copy held then.
	Group   string    `json:"group"`
	Created time.Time `json:"created,omitzero"`
	Members roster    `json:"members"`
	Held    *counts   `json:"held,omitempty"`
	Outcome outcome   `json:"outcome"`
	// Gap is whether the server had each of these blocks still when they were set aside, but too few messages ([wholes.mayLack]).
	// They are the least likely to hold what somebody misses, so they go first where the volume runs out of room.
	Gap bool `json:"gap,omitempty"`
	// Emptying is whether a start set it aside, whose raft log has to follow the blocks
	// ([finishHalves]).
	Emptying bool `json:"emptying,omitempty"`
	looked

	dir string
	// used is whether the server still keeps the copy ([aside.left]).
	used bool
}

// looked is since when the looks found a stream's group whole, and the last one that did.
type looked struct {
	Whole time.Time `json:"whole"`
	Seen  time.Time `json:"seen"`
}

// name is a's in [looksFile].
func (a *aside) name() string { return filepath.Join(a.Stream, filepath.Base(a.dir)) }

// short is what the alarm says while the new copy hasn't been seen whole.
func (a *aside) short() Short {
	return Short{Stream: a.Stream, member: a.Member, Missing: a.Missing, Since: a.Since,
		Refill: "being refilled since " + a.At.Format(time.RFC3339) + "; its old blocks are in " + a.dir}
}

// asked is what it says until the group has let the old copy go.
func (a *aside) asked() Short {
	s := a.short()
	s.Refill = "the stream's group is asked to let this node's copy go, to make it anew; its blocks are in " + a.dir + " too"
	return s
}

// refusal is why a stream whose old blocks are in kept isn't taken anew again: one
// that lost messages after a new copy was whole loses files. Where the new copy
// came out short itself, that says nothing of the volume, and it is tried once more.
// NO TRY is what was set aside of whole copies ([outcomeUntold]) or where the stream has its copies without this member ([outcomeMoved]), nor are the blocks of an
// older stream of that name, which say nothing of this one, whose copy is is.
func refusal(kept []*aside, is streamCopy) string {
	tries := 0
	for _, a := range kept {
		switch {
		case a.Outcome == outcomeUntold, a.Outcome == outcomeCut, a.Outcome == outcomeMoved, !a.used && is.remade(a.Group, a.Created):
		case a.used:
			return "the last try was not finished, and is given up at " + a.At.Add(againAfter).Format(time.RFC3339)
		case a.Outcome == outcomeWhole:
			return fmt.Sprintf("it was refilled within the last days and the old blocks are still in %s, so this volume keeps losing files", a.dir)
		default:
			tries++
		}
	}
	if tries > 1 {
		return fmt.Sprintf("it was refilled %d times and came out short each time, so look at this node's volume, then copy %s elsewhere and remove it here to have it tried again",
			tries, filepath.Dir(kept[0].dir))
	}
	return ""
}

// goes is the earliest its blocks are removed.
func (a *aside) goes(now time.Time) time.Time {
	if a.Whole.IsZero() {
		return now.Add(keepFor)
	}
	return a.Whole.Add(keepFor)
}

// look takes what one look found of the stream's group, and answers whether the
// blocks have been kept long enough.
func (a *aside) look(state groupState, now time.Time) (over bool) {
	switch state {
	case groupShort:
		a.Whole = time.Time{}
	case groupWhole:
		return longEnough(&a.Whole, &a.Seen, now)
	}
	return false
}

// letGo is whether a is blocks of a whole copy whose messages somebody had the stream let go of since, as is, the copy there is now,
// says ([streamCopy.letGo]). NOT OF A COPY TAKEN ANEW: what it held is noted as of a look, and it may have got more after that.
func (a *aside) letGo(is streamCopy) bool {
	return a.Outcome == outcomeUntold && a.Held != nil && a.Held.Messages > 0 && !is.remade(a.Group, a.Created) && is.letGo(a.Held.Last)
}

// longEnough takes a look into since when something is so and when it was last seen, and answers whether that is [keepFor].
func longEnough(since, seen *time.Time, now time.Time) bool {
	// A time to come is a clock that has been set back since.
	if since.IsZero() || now.Sub(*seen) > awayFor || since.After(now) {
		*since = now
	}
	*seen = now
	return now.Sub(*since) >= keepFor
}

// note writes the note, whole or not at all.
func (a *aside) note() error {
	body, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return hostbox.ReplaceFile(filepath.Join(a.dir, noteFile), bytes.NewReader(body))
}

// inUse is whether the server at storeDir still keeps the copy these blocks are
// of: a refill that failed left them, or one is about to begin.
func (a *aside) inUse(storeDir string) (bool, error) {
	return a.marks(streamDir(storeDir, a.Stream))
}

// left is whether the server is known to keep that copy no more.
func (a *aside) left(storeDir string) bool {
	used, err := a.inUse(storeDir)
	return err == nil && !used
}

// onOldLog is whether the new copy was made on the raft log of the old one.
func (a *aside) onOldLog(storeDir string) bool {
	marked, err := a.marks(GroupDir(storeDir, a.Group))
	return err == nil && marked
}

// mark marks dir, one of the server's, as the one whose content a has.
func (a *aside) mark(dir string) error {
	if err := hostbox.ReplaceFile(filepath.Join(dir, markFile), strings.NewReader(filepath.Base(a.dir))); err != nil {
		return err
	}
	return hostbox.SyncDir(dir)
}

// marks is whether dir, one of the server's, is still the one marked when these blocks
// were set aside. Only a mark that isn't there says no: one that can't be read may be.
func (a *aside) marks(dir string) (bool, error) {
	name, err := os.ReadFile(filepath.Join(dir, markFile)) //nolint:gosec // the node's own store directory
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil && string(name) == filepath.Base(a.dir), err
}

// streamDir is where the server of a member keeps a stream.
func streamDir(storeDir, stream string) string {
	return filepath.Join(storeDir, server.JetStreamStoreDir, server.DEFAULT_GLOBAL_ACCOUNT, "streams", stream)
}

// ListGroup is nats-server's name for the raft group of the list of streams and consumers.
const ListGroup = "_meta_"

// GroupDir is where it keeps the log of a raft group.
func GroupDir(storeDir, group string) string {
	return filepath.Join(storeDir, server.JetStreamStoreDir, server.DEFAULT_SYSTEM_ACCOUNT, raftDir, group)
}

// aside is the copy k set aside at now, in a directory named for the time.
func (k known) aside(storeDir string, now time.Time) *aside {
	return &aside{Stream: k.Stream, At: now.UTC(), Since: k.Since, Missing: k.Missing, Member: k.Member, Group: k.Group, Created: k.Created, Members: k.Members,
		Held: k.Held, dir: filepath.Join(storeDir, AsideDir, k.Stream, now.UTC().Format("20060102T150405.000Z"))}
}

// known is what a start is told of a copy whose refill the last run had only begun.
func (a *aside) known() known {
	return known{Stream: a.Stream, Group: a.Group, Created: a.Created, Member: a.Member, Missing: a.Missing, Since: a.Since, Members: a.Members, Held: a.Held}
}

// setAside gives the blocks of a short copy a second name each in a directory
// of their own, while the server uses them. It appends to the last one, which is
// copied; one it compacts or removes meanwhile keeps its content here, or is skipped
// (nats-server 2.15.4, filestore.go). It cuts an older one in place only to replay
// its log, as after a kill (prepareForWALReplay): what goes is newer than the log's
// snapshot, and the group has it. The index beside them is left: a server makes it
// anew.
func setAside(storeDir string, k known, now time.Time) (*aside, error) {
	from := filepath.Join(streamDir(storeDir, k.Stream), blocksDir)
	blocks, last, err := lastwhole.BlocksIn(from)
	if err != nil {
		return nil, fmt.Errorf("shortcopy: read the blocks of stream %s: %w", k.Stream, err)
	}
	a := k.aside(storeDir, now)
	part := *a
	part.dir += unfinished
	if err = part.fill(from, blocks, last); err == nil {
		// Before the directory has its name: one in use without the mark would pass
		// for the blocks of a copy that is gone.
		for _, dir := range []string{GroupDir(storeDir, k.Group), filepath.Dir(from)} {
			if err == nil {
				err = a.mark(dir)
			}
		}
	}
	if err == nil {
		err = part.named(storeDir, a.dir)
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("shortcopy: set the blocks of stream %s aside: %w", k.Stream, err),
			os.RemoveAll(part.dir), os.RemoveAll(a.dir))
	}
	a.Bytes = part.Bytes
	return a, nil
}

// named gives a's directory, which has all its blocks, the name dir.
func (a *aside) named(storeDir, dir string) error {
	err := os.Rename(a.dir, dir)
	for _, in := range []string{filepath.Dir(dir), filepath.Join(storeDir, AsideDir), storeDir} {
		if err == nil {
			err = hostbox.SyncDir(in)
		}
	}
	return err
}

func (a *aside) fill(from string, blocks []string, last string) error {
	to := filepath.Join(a.dir, blocksDir)
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	for _, name := range blocks {
		at := filepath.Join(from, name)
		var err error
		if name == last {
			err = lastwhole.CopyBlock(at, filepath.Join(to, name))
		} else {
			err = os.Link(at, filepath.Join(to, name))
		}
		if errors.Is(err, fs.ErrNotExist) && name != last {
			continue
		}
		if err != nil {
			return err
		}
		info, err := os.Stat(filepath.Join(to, name))
		if err != nil {
			return err
		}
		a.Bytes += info.Size()
	}
	if err := a.note(); err != nil {
		return err
	}
	return errors.Join(hostbox.SyncDir(to), hostbox.SyncDir(a.dir))
}

// setAsideIn reads what a member has set aside, and removes what one that stopped
// halfway left: a directory without all its blocks, or after againAfter one whose
// copy the server still uses, unless its stream is lowered. Until then what the
// last try sent may still let that copy go. A directory without a note is somebody
// else's. Only the one that sets aside may call it.
//
// ONE OF BEFORE, by directory, that no copy is on its way for is answered as it was, since its note says no more from
// then on: a look every few seconds took 0.3 s to read those of 300.
func setAsideIn(storeDir string, before map[string]*aside, lowered func(stream string) bool, now time.Time) ([]*aside, error) {
	dirs, err := filepath.Glob(filepath.Join(storeDir, AsideDir, "*", "*"))
	if err != nil {
		return nil, err
	}
	var out []*aside
	var errs []error
	for _, dir := range dirs {
		if was := before[dir]; was != nil && was.Outcome != outcomeOpen && !was.used {
			out = append(out, was)
			continue
		}
		a := &aside{dir: dir}
		if strings.HasSuffix(dir, unfinished) {
			errs = append(errs, a.remove())
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, noteFile)) //nolint:gosec // the node's own store directory
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
		if err != nil || json.Unmarshal(body, a) != nil || a.Stream != filepath.Base(filepath.Dir(dir)) {
			continue
		}
		if a.used, err = a.inUse(storeDir); err != nil {
			errs = append(errs, err)
			continue
		}
		if a.used && !lowered(a.Stream) && now.Sub(a.At).Abs() >= againAfter {
			errs = append(errs, a.discard(storeDir))
			continue
		}
		out = append(out, a)
	}
	return out, errors.Join(errs...)
}

// untoldIn is what a member keeps set aside of blocks that nobody can tell why its server dropped them. IT CHANGES NOTHING, so
// whoever only sizes the volume may ask too.
func untoldIn(storeDir string) ([]*aside, error) {
	notes, err := filepath.Glob(filepath.Join(storeDir, AsideDir, "*", "*", noteFile))
	var out []*aside
	for _, note := range notes {
		a := &aside{dir: filepath.Dir(note)}
		body, unread := os.ReadFile(note) //nolint:gosec // the node's own store directory
		if unread != nil && !errors.Is(unread, fs.ErrNotExist) {
			err = errors.Join(err, unread)
		}
		if unread == nil && json.Unmarshal(body, a) == nil && a.Outcome == outcomeUntold && !strings.HasSuffix(a.dir, unfinished) &&
			a.Stream == filepath.Base(filepath.Dir(a.dir)) {
			out = append(out, a)
		}
	}
	return out, err
}

// discard removes the blocks of a copy that never left, then its mark: the other
// way round, one stopped in between would pass for a copy that is gone.
func (a *aside) discard(storeDir string) error {
	if err := a.remove(); err != nil {
		return err
	}
	return errors.Join(os.RemoveAll(filepath.Join(streamDir(storeDir, a.Stream), markFile)),
		os.RemoveAll(filepath.Join(GroupDir(storeDir, a.Group), markFile)))
}

// remove deletes the blocks, and the stream's directory with the last of them.
func (a *aside) remove() error {
	if err := os.RemoveAll(a.dir); err != nil {
		return fmt.Errorf("shortcopy: remove the blocks set aside in %s: %w", a.dir, err)
	}
	_ = os.Remove(filepath.Dir(a.dir)) // Refused while it holds another.
	return nil
}
