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
// what this member's copy held ([Copy]). A link takes no room while the server has the block too: it
// appends to the last one alone, and what it compacts it writes to a new file. While a copy is short,
// or a member away, a set stays as it is, and grows to one more copy of the stream at most.
//
// THE SERVER CUTS A BLOCK IN PLACE ONLY BEFORE IT PLAYS ITS RAFT LOG AGAIN, and the name shows the
// same file. It does so where the log holds entries after its last snapshot (read in nats-server
// 2.15.4, prepareStreamRecovery). Measured with 8 streams: none of 216 files was cut in seven clean
// stops, and 8 of 216 after seven kills. So a start replaces the names of what was written since that
// snapshot by copies, before the server opens the store ([BeforeStart]).
//
// # When a name goes
//
// At the next look that finds all copies whole, once the server has no such block any more. WHAT A
// BLOCK HELD MAY BE GONE FROM ALL OF THEM BY THEN, so whoever renews a set asks for the names that this
// is so for ([Sets.Gone]) and judges why, or keeps them elsewhere first (internal/shortcopy).
//
// AND BEFORE THE VOLUME IS FULL: such names are given up first of all that takes room there
// ([Sets.GiveUp]).
//
// # What it doesn't cover
//
// What was written after the last such look, a volume that is lost whole, and data gone bad inside a
// file, which both names show. A server that sets a stream up anew while it runs can cut the last
// block too. A copy of the store made without its hard links has the blocks twice.
package lastwhole

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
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
	// At is when the look was. Leader led the stream then, by its raft peer id, since Led.
	At     time.Time `json:"at"`
	Leader string    `json:"leader"`
	Led    time.Time `json:"led"`
	// Messages is how many it held, from the sequence First to Last.
	Messages uint64 `json:"messages"`
	First    uint64 `json:"first"`
	Last     uint64 `json:"last"`
	// Block is the last block, the one that the server goes on writing, and Length how long it was: what
	// lies behind that was written later.
	Block  string `json:"block"`
	Length int64  `json:"length"`
	// Lacks is whether blocks of it were given up for want of room ([Sets.GiveUp]).
	Lacks bool `json:"lacks,omitempty"`
}

// Sets is the sets of one member. It is not safe for concurrent use.
type Sets struct {
	dir string
	of  map[string]Copy
	// noted is whether the disk says all this.
	noted bool
}

// Open reads what the last run noted of the sets below storeDir. One without a note is a set all
// the same, of a [Copy] that is zero.
func Open(storeDir string) (*Sets, error) {
	s := &Sets{dir: filepath.Join(storeDir, Dir), of: map[string]Copy{}, noted: true}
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
// name, and those in gone go. A BLOCK THAT WENT SINCE keeps its name until somebody asked for it too.
// [Sets.Note] says all this on the disk.
func (s *Sets) Renew(stream string, c Copy, live string, gone Gone) error {
	to, added := s.Blocks(stream), false
	names, last, err := BlocksIn(live)
	if err == nil {
		err = os.MkdirAll(to, 0o700)
	}
	if err == nil {
		err = removeAll(to, slices.Concat(gone.Names, gone.again))
	}
	if err == nil {
		added, err = linkAll(names, live, to)
	}
	if err == nil {
		is, unread := os.Stat(filepath.Join(to, last))
		if unread == nil && last != "" {
			c.Block, c.Length = last, is.Size()
		}
	}
	if _, kept := s.of[stream]; err == nil && (added || !kept) {
		err = errors.Join(hostbox.SyncDir(to), hostbox.SyncDir(filepath.Dir(to)), hostbox.SyncDir(s.dir))
	}
	if err != nil {
		return fmt.Errorf("lastwhole: keep the blocks of stream %s: %w", stream, err)
	}
	s.of[stream], s.noted = c, false
	return nil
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

// GiveUp removes the names in gone from stream's set, which lacks them until it is renewed
// ([Copy.Lacks]).
func (s *Sets) GiveUp(stream string, gone Gone) error {
	if err := removeAll(s.Blocks(stream), gone.Names); err != nil {
		return fmt.Errorf("lastwhole: give up blocks of stream %s: %w", stream, err)
	}
	c := s.of[stream]
	c.Lacks = true
	s.of[stream], s.noted = c, false
	return nil
}

// Drop removes stream's set.
func (s *Sets) Drop(stream string) error {
	if err := os.RemoveAll(filepath.Join(s.dir, stream)); err != nil {
		return fmt.Errorf("lastwhole: remove the kept names of stream %s: %w", stream, err)
	}
	delete(s.of, stream)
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
		number, isBlock := strings.CutSuffix(e.Name(), blockSuffix)
		n, err := strconv.ParseUint(number, 10, 64)
		if !isBlock || err != nil {
			continue
		}
		names = append(names, e.Name())
		if last == "" || n > highest {
			highest, last = n, e.Name()
		}
	}
	return names, last, nil
}

// CopyBlock makes to a copy of the block from, which has to be new.
func CopyBlock(from, to string) (err error) {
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
	if _, err = io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}
