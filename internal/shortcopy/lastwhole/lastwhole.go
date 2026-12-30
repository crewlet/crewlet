// Package lastwhole keeps the blocks that a member's copy of each stream had when every copy was
// last seen whole, under a second name beside the server's own.
//
// # Why
//
// A whole copy can come out as short as the short ones before anybody compares them
// (crewlet/crewlet#3267). Its member was away, a short one led meanwhile and compacted its raft log,
// and the snapshot that the member is sent makes its server remove what the leader lacks. Then all
// copies are alike, and nothing tells that messages are gone. IT TAKES NO START: measured with a
// member that was cut off for 200 s while its server ran, 12 streams of 12 went from 70 messages to
// 30. So the names stand all the time, and in those 12 the old files still held everything.
//
// # What is kept
//
// `last-whole/<stream>/msgs` in the member's store directory has a hard link to every block, made
// at a look that found all copies whole, and one note says for all streams when that was, who led and
// what this member's copy held ([Copy]). A link takes no room while the server has the block too, and what
// the server compacts it writes to a new file. While a copy is short, or a member away, a set stays as
// it is, and grows to one more copy of the stream at most.
//
// A SET HOLDS WHAT THE COPY HELD AT THAT LOOK, and no byte more. The server goes on writing the last
// block, and not messages alone: what a short leader has it remove it notes there, in 30 bytes each, and
// whoever reads the block later removes that too. Measured with 300 letters in the kept files: 5 were
// read once 295 such records stood behind them. So once a set is no longer renewed its last block is no
// link any more, but a copy that ends where the block ended at the look ([Sets.Settle]).
//
// THE SERVER CUTS A BLOCK IN PLACE ONLY BEFORE IT PLAYS ITS RAFT LOG AGAIN, and the name shows the
// same file. It does so where the log holds entries after its last snapshot (read in nats-server
// 2.15.4, prepareStreamRecovery). Measured with 8 streams: none of 216 files was cut in seven clean
// stops, and 8 of 216 after seven kills. So a start replaces the names of what was written since that
// snapshot by copies, and that of the last block always, before the server opens the store
// ([BeforeStart]).
//
// # When a name goes
//
// At the next look that finds all copies whole, once the server has no such block any more. WHAT A
// BLOCK HELD MAY BE GONE FROM ALL OF THEM BY THEN, so whoever renews a set asks for the names that this
// is so for ([Sets.Gone]) and judges why, or keeps them elsewhere first (internal/shortcopy). A message
// can go while its block stays, which the counts alone tell ([Copy.Dropped]).
//
// AFTER AN ORDINARY RESTART THERE IS NOTHING TO JUDGE. A copy gets short by a crash, by a file lost, by a store that isn't the one it
// was, or by a leader that is short itself, which takes one of the others first. So a set notes the run of each member's server, which
// says after which run's clean stop it began, and is IN DOUBT from the first sign of such a loss until it is renewed ([Copy.Doubt]).
// With none, whoever led had a whole copy, and what the others dropped was read, replaced or expired. In doubt that is so of a leader
// that stayed the same, unless a look showed that a copy was short, which may have been the leader's own ([Copy.Short]).
//
// TWO COUNTS THAT DIFFER ARE SUCH A SIGN, however soon they are alike again: once the short member leads, the others drop what it lacks.
// Whole copies in use differ too, at up to one look in ten, so both are counted again until that was behind one entry of their log, and it is
// a sign unless they are alike there, and the one that held fewer didn't begin to lead before (internal/shortcopy, record.parts).
//
// WHAT SOMEBODY HAD A STREAM LET GO OF IS NO LOSS, and its set goes at once, in doubt or not and whoever is away: that was to make room, of as
// much as the broker had. The stream has to say so itself (internal/jsprovision, EmptiedThrough). That its first message lies behind all that
// the set holds doesn't tell: so it does in a copy that lost its only file (read in nats-server 2.15.4, newFileStoreWithCreatedAndMode).
//
// On a node that started alone no look finds that, and all goes after three days from the first such start
// (internal/shortcopy), or sooner for want of room. The days begin anew once the node was down for more than an
// hour, as those of a refilled copy's old blocks do: one that is off every night keeps all until the room is needed.
//
// # What it costs
//
// A NAME COSTS THE SIZE OF ITS BLOCK FROM THE MOMENT IT IS MADE: the server may drop the block at any
// time and write as much anew, as where a leader sends it a snapshot, and the drop gives no room then.
// What keeps data may never be why a node stops. So the volume always has to have free what others need
// there and what all the sets may still take ([Room]), and where it hasn't, whole sets go, the one that
// names most first ([Sets.GiveWay]): half a stream's blocks help nobody, and what is small and has no
// backup of its own, the mailboxes and the buckets, stays longest. Calculated, not measured: where a
// quarter of the volume is others' or has to stay free, every set stays until the streams take 37 % of
// it, half of what is left to them, and that is so too once a stream was turned over.
//
// # What it doesn't cover
//
// What was written after the last such look, a volume that is lost whole, and data gone bad inside a
// file, which both names show. A server that sets a stream up anew while it runs can cut the last
// block too. A copy of the store made without its hard links has the blocks twice. While a backup is
// written the volume still has to have room for a whole further one, so sets can go sooner than need be.
package lastwhole

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/hostbox"
)

const (
	// Dir holds the sets, in a member's store directory: on the volume of the server's own files,
	// which a link can't leave.
	Dir = "last-whole"

	// BlocksDir and blockSuffix are nats-server's: a stream's messages, in files numbered from 1.
	BlocksDir, blockSuffix = "msgs", ".blk"

	// noteFile says of every set what its [Copy] was.
	noteFile = "note.json"
)

// Copy is this member's copy of a stream at a look that found all of them whole.
type Copy struct {
	// Group is the stream's raft group and Created when it was made: another stream of its name has
	// others.
	Group   string    `json:"group"`
	Created time.Time `json:"created"`
	// At is when the look was. Leader led the stream then, by its raft peer id, on the start of its server that has the id
	// Server, and Led is what that one's clock said as it was elected.
	At     time.Time `json:"at"`
	Leader string    `json:"leader"`
	Server string    `json:"server"`
	Led    time.Time `json:"led"`
	// Runs is each member's server, by the id of its start: the one at that look, or one that began since after the clean stop of the
	// one before, as far as this member heard. Doubt is whether a copy may have lost messages since for all that is known, and Short
	// whether a look showed that one had.
	Runs  map[string]string `json:"runs"`
	Doubt bool              `json:"doubt,omitempty"`
	Short bool              `json:"short,omitempty"`
	// Messages is how many it held, from the sequence First to Last.
	Messages uint64 `json:"messages"`
	First    uint64 `json:"first"`
	Last     uint64 `json:"last"`
	// Block is the last block, the one that the server goes on writing, and Length how long it was: what
	// lies behind that was written later. Bytes is the size of all blocks.
	Block  string `json:"block"`
	Length int64  `json:"length"`
	Bytes  int64  `json:"bytes"`
	// Lacks is whether the blocks were given up for want of room ([Sets.GiveUp]).
	Lacks bool `json:"lacks,omitempty"`
}

// SameLead is whether whoever led the stream at c still led it at later, without an end in between. NO CLOCK IS ASKED HOW
// LONG IT WAS, neither this member's nor the leader's: either may have been set meanwhile. A server notes the moment that it is
// elected once, so the same start of it naming the same moment is the same lead.
func (c Copy) SameLead(later Copy) bool {
	return c.Leader == later.Leader && c.Server == later.Server && !c.Led.IsZero() && c.Led.Equal(later.Led)
}

// Dropped is how many messages the copy dropped from c to later, of what it held then and what was written since.
func (c Copy) Dropped(later Copy) uint64 {
	had := c.Messages + max(later.Last, c.Last) - c.Last
	return had - min(later.Messages, had)
}

// Dense is whether the copy held every message from its first to its last: what it dropped went before the first.
func (c Copy) Dense() bool { return c.Messages == 0 || c.Messages == c.Last-c.First+1 }

// Sets is the sets of one member. It is not safe for concurrent use.
type Sets struct {
	dir string
	of  map[string]Copy
	// sizes is what each took of the volume when that was read last.
	sizes map[string]sizes
	// noted is whether the disk says all this.
	noted bool
}

// Open reads what the last run noted of the sets below storeDir. One without a note is a set all
// the same, of a [Copy] that is zero.
func Open(storeDir string) (*Sets, error) {
	s := &Sets{dir: filepath.Join(storeDir, Dir), of: map[string]Copy{}, sizes: map[string]sizes{}, noted: true}
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, fmt.Errorf("lastwhole: read the kept names: %w", err)
	}
	noted := map[string]Copy{}
	body, err := os.ReadFile(filepath.Join(s.dir, noteFile))
	if err == nil {
		err = json.Unmarshal(body, &noted)
	}
	for _, e := range entries {
		if e.IsDir() {
			s.of[e.Name()] = noted[e.Name()]
		}
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return s, fmt.Errorf("lastwhole: read what the kept names are of: %w", err)
	}
	return s, nil
}

// Streams is the streams there is a set of, by name.
func (s *Sets) Streams() []string { return slices.Sorted(maps.Keys(s.of)) }

// Of is what stream's copy was when its set was renewed last.
func (s *Sets) Of(stream string) (Copy, bool) {
	c, kept := s.of[stream]
	return c, kept
}

// Blocks is where the names of stream's set are.
func (s *Sets) Blocks(stream string) string { return filepath.Join(s.dir, stream, BlocksDir) }

// Names is the blocks of stream's set, the lowest first.
func (s *Sets) Names(stream string) ([]string, error) {
	names, _, err := BlocksIn(s.Blocks(stream))
	slices.SortFunc(names, func(a, b string) int { return cmp.Compare(number(a), number(b)) })
	return names, err
}

// Gone is the names of a set whose blocks the server no longer has, and their size.
type Gone struct {
	Names []string
	Bytes int64
	// again is the names that are copies of what the server wrote again, all of it.
	again []string
}

// Gone is what is gone of the blocks of stream's set from live, the server's own directory of them. ONE
// THAT IT WROTE ANEW IS GONE TOO, unless that begins with all that the kept one has: after a crash it
// writes again what it cut off, and the name is a copy then.
func (s *Sets) Gone(stream, live string) (Gone, error) {
	var out Gone
	kept, _, err := BlocksIn(s.Blocks(stream))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Gone{}, err
	}
	for _, name := range kept {
		held, err := os.Stat(filepath.Join(s.Blocks(stream), name))
		if errors.Is(err, fs.ErrNotExist) {
			continue // Somebody asks while the set is renewed.
		}
		if err != nil {
			return Gone{}, err
		}
		same, has, err := hasAll(filepath.Join(live, name), filepath.Join(s.Blocks(stream), name), held)
		switch {
		case err != nil:
			return Gone{}, err
		case !has:
			out.Names, out.Bytes = append(out.Names, name), out.Bytes+held.Size()
		case !same:
			out.again = append(out.again, name)
		}
	}
	return out, nil
}

// hasAll is whether the block at live is the file kept, which held is of (same), or begins with all that
// one has.
func hasAll(live, kept string, held fs.FileInfo) (same, has bool, err error) {
	is, err := os.Stat(live)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, false, nil
	case err != nil:
		return false, false, err
	case os.SameFile(is, held):
		return true, true, nil
	case is.Size() < held.Size():
		return false, false, nil
	}
	a, err := os.Open(live) //nolint:gosec // the node's own store directory
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	defer func() { _ = a.Close() }()
	b, err := os.Open(kept) //nolint:gosec // likewise
	if err != nil {
		return false, false, err
	}
	defer func() { _ = b.Close() }()
	has, err = sameBytes(io.LimitReader(a, held.Size()), b)
	return false, has, err
}

func sameBytes(a, b io.Reader) (bool, error) {
	x, y := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		n, errA := io.ReadFull(a, x)
		m, errB := io.ReadFull(b, y)
		if !bytes.Equal(x[:n], y[:m]) {
			return false, nil
		}
		if errA != nil || errB != nil {
			for _, err := range []error{errA, errB} {
				if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
					return false, err
				}
			}
			return true, nil
		}
	}
}

// Renew makes stream's set that of c, a copy whose blocks the server has in live: each of them gets a
// name, and those in gone go. A BLOCK THAT WENT SINCE keeps its name until somebody asked for it too, and A
// COPY'S NAME IS NEVER MISSING: that of the server's own block is made beside it and renamed over it.
// [Sets.Note] says all this on the disk.
func (s *Sets) Renew(stream string, c Copy, live string, gone Gone) error {
	to, added := s.Blocks(stream), false
	names, last, err := BlocksIn(live)
	if err == nil {
		err = os.MkdirAll(to, 0o700)
	}
	if err == nil {
		added, err = linkAgain(gone.again, live, to)
	}
	if err == nil {
		err = removeAll(to, gone.Names)
	}
	if err == nil {
		var more bool
		more, err = linkAll(names, live, to)
		added = added || more
	}
	if err == nil {
		c.Block, c.Length, c.Bytes, err = ends(to, last)
	}
	if _, kept := s.of[stream]; err == nil && (added || !kept) {
		err = errors.Join(hostbox.SyncDir(to), hostbox.SyncDir(filepath.Dir(to)), hostbox.SyncDir(s.dir))
	}
	if err != nil {
		return fmt.Errorf("lastwhole: keep the blocks of stream %s: %w", stream, err)
	}
	s.of[stream], s.noted = c, false
	s.sizes[stream] = sizes{named: c.Bytes, has: c.Bytes} // The server's own, all of them.
	return nil
}

// ends is how long last is, the last block of dir, and how large all of them are. Of no name where the server removed it.
func ends(dir, last string) (block string, length, all int64, err error) {
	sizes, err := sizesIn(dir)
	for _, size := range sizes {
		all += size.Size()
	}
	if is, has := sizes[last]; has {
		block, length = last, is.Size()
	}
	return block, length, all, err
}

// sizesIn is the block files of dir by name, none where that isn't there. One that goes meanwhile is left out.
func sizesIn(dir string) (map[string]fs.FileInfo, error) {
	names, _, err := BlocksIn(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	out := map[string]fs.FileInfo{}
	for _, name := range names {
		is, unread := os.Stat(filepath.Join(dir, name))
		switch {
		case unread == nil:
			out[name] = is
		case !errors.Is(unread, fs.ErrNotExist):
			return nil, unread
		}
	}
	return out, err
}

// Settle ends stream's set at what the copy held at the look that renewed it last: its last block becomes a file of its
// own, no longer than it was then, and one that the server began later goes. It answers how much it copied, 0 where all
// that is so already. live is the server's own directory of the blocks.
//
// WHERE NOBODY NOTED how long the last block was, it is copied as it is.
func (s *Sets) Settle(stream, live string) (copied int64, err error) {
	c, dir := s.of[stream], s.Blocks(stream)
	names, last, err := BlocksIn(dir)
	if errors.Is(err, fs.ErrNotExist) || err == nil && last == "" {
		return 0, nil
	}
	if c.Block == "" {
		c.Block, c.Length = last, math.MaxInt64
	}
	var later []string
	for _, name := range names {
		if number(name) > number(c.Block) {
			later = append(later, name)
		}
	}
	if err == nil {
		err = removeAll(dir, later)
	}
	if err == nil && slices.Contains(names, c.Block) {
		copied, err = ownBlock(filepath.Join(dir, c.Block), filepath.Join(live, c.Block), c.Length)
	}
	if err == nil && copied > 0 {
		err = hostbox.SyncDir(dir)
	}
	if err != nil {
		return copied, fmt.Errorf("lastwhole: copy the last block of stream %s: %w", stream, err)
	}
	return copied, nil
}

// ownBlock replaces the kept name at by a copy that is no longer than length, unless it is no longer and the server
// writes another file at live, or none.
func ownBlock(at, live string, length int64) (copied int64, err error) {
	held, err := os.Stat(at)
	if err != nil {
		return 0, err
	}
	is, err := os.Stat(live)
	own := errors.Is(err, fs.ErrNotExist)
	if err != nil && !own {
		return 0, err
	}
	if held.Size() <= length && (own || !os.SameFile(is, held)) {
		return 0, nil
	}
	length = min(length, held.Size())
	if err = os.RemoveAll(at + unfinished); err == nil {
		err = copyBlock(at, at+unfinished, length)
	}
	if err == nil {
		err = os.Rename(at+unfinished, at)
	}
	if err != nil {
		return 0, errors.Join(err, os.RemoveAll(at+unfinished))
	}
	return length, nil
}

// linkAgain gives each of names, which are copies in to, the block of that name in live instead, and is whether any got it. One
// that the server removes meanwhile stays a copy.
func linkAgain(names []string, live, to string) (added bool, err error) {
	for _, name := range names {
		at := filepath.Join(to, name)
		if err = os.RemoveAll(at + unfinished); err != nil {
			return added, err
		}
		err = os.Link(filepath.Join(live, name), at+unfinished)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = os.Rename(at+unfinished, at)
		}
		if err != nil {
			return added, err
		}
		added = true
	}
	return added, nil
}

// linkAll gives each block of names in live its name in to, but one that has it, and is whether any
// got one. One that the server removes meanwhile is left out.
func linkAll(names []string, live, to string) (added bool, err error) {
	for _, name := range names {
		switch err := os.Link(filepath.Join(live, name), filepath.Join(to, name)); {
		case err == nil:
			added = true
		case !errors.Is(err, fs.ErrExist) && !errors.Is(err, fs.ErrNotExist):
			return added, err
		}
	}
	return added, nil
}

func removeAll(dir string, names []string) error {
	for _, name := range names {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Regroup notes that the raft group of stream is called group now, which its log is found by.
func (s *Sets) Regroup(stream, group string) {
	if c, kept := s.of[stream]; kept {
		c.Group = group
		s.of[stream], s.noted = c, false
	}
}

// Follow notes on stream's set who runs each member now, and whether that leaves it in doubt ([Copy.Doubt]) or a copy was shown to
// be short ([Copy.Short]), a doubt too. Both stay until it is renewed.
func (s *Sets) Follow(stream string, runs map[string]string, doubt, short bool) {
	c, kept := s.of[stream]
	doubt, short = doubt || short || c.Doubt, short || c.Short
	if !kept || doubt == c.Doubt && short == c.Short && maps.Equal(c.Runs, runs) {
		return
	}
	c.Runs, c.Doubt, c.Short = runs, doubt, short
	s.of[stream], s.noted = c, false
}

// GiveUp removes all blocks of stream's set, which lacks them until it is renewed ([Copy.Lacks]). c is what it is to be of
// where there is none yet.
func (s *Sets) GiveUp(stream string, c Copy) error {
	if err := os.RemoveAll(s.Blocks(stream)); err != nil {
		return fmt.Errorf("lastwhole: give up the blocks of stream %s: %w", stream, err)
	}
	if was, kept := s.of[stream]; kept {
		c = was
	}
	c.Lacks, c.Block, c.Length, c.Bytes = true, "", 0, 0
	s.of[stream], s.noted = c, false
	delete(s.sizes, stream)
	return nil
}

// Drop removes stream's set.
func (s *Sets) Drop(stream string) error {
	if err := os.RemoveAll(filepath.Join(s.dir, stream)); err != nil {
		return fmt.Errorf("lastwhole: remove the kept names of stream %s: %w", stream, err)
	}
	delete(s.of, stream)
	delete(s.sizes, stream)
	s.noted = false
	return nil
}

// Note says on the disk what every set is of, for the next start, where that changed.
func (s *Sets) Note() error {
	if s.noted {
		return nil
	}
	if len(s.of) == 0 {
		if err := os.RemoveAll(s.dir); err != nil {
			return fmt.Errorf("lastwhole: remove what is left of the kept names: %w", err)
		}
		s.noted = true
		return nil
	}
	body, err := json.Marshal(s.of)
	if err == nil {
		err = os.MkdirAll(s.dir, 0o700) // Every set may have been given up before it had a block.
	}
	if err == nil {
		err = hostbox.ReplaceFile(filepath.Join(s.dir, noteFile), bytes.NewReader(body))
	}
	if err != nil {
		return fmt.Errorf("lastwhole: note what the kept names are of: %w", err)
	}
	s.noted = true
	return nil
}

// BlocksIn is the block files of a directory, and the last of them: the one with
// the highest number.
func BlocksIn(dir string) (names []string, last string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, "", err
	}
	highest := uint64(0)
	for _, e := range entries {
		n := number(e.Name())
		if n == 0 {
			continue
		}
		names = append(names, e.Name())
		if n > highest {
			highest, last = n, e.Name()
		}
	}
	return names, last, nil
}

// number is that of the block called name, 0 where no block is called so.
func number(name string) uint64 {
	digits, isBlock := strings.CutSuffix(name, blockSuffix)
	n, err := strconv.ParseUint(digits, 10, 64)
	if !isBlock || err != nil {
		return 0
	}
	return n
}

// CopyBlock makes to a copy of the block from, which has to be new.
func CopyBlock(from, to string) error { return copyBlock(from, to, math.MaxInt64) }

// copyBlock copies no more than the first length bytes.
func copyBlock(from, to string, length int64) (err error) {
	in, err := os.Open(from) //nolint:gosec // the node's own store directory
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // likewise
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	if _, err = io.Copy(out, io.LimitReader(in, length)); err != nil {
		return err
	}
	return out.Sync()
}
