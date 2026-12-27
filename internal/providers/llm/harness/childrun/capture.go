package childrun

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/crewlet/crewlet/internal/flock"
)

// StreamKind is how a capture is bounded, decided by what its reader does
// with it.
type StreamKind int

const (
	// OneAnswer is a stream read as one answer at the end: a text function's
	// stdout, an auxiliary's. It is kept whole up to [MaxOutput], and past
	// it the watcher kills the child and the run is refused, the verdict a
	// clipped answer always got.
	OneAnswer StreamKind = iota
	// ReadToEnd is a stream whose every line is delivered: a run with tools'
	// JSONL record, every stderr, a server's stdout. Its first
	// [Stream.Keep] bytes are kept for the end, and what the reader has
	// read past [MaxOutput] is given back to the volume (a hole punched),
	// so it may run on past the bound as a pipe's stream did. It is ended
	// only when it gets MaxOutput ahead of its reader, or when its volume
	// refuses the room ahead.
	ReadToEnd
)

// LastLine is what becomes of a stream's unterminated last line once the
// child is done.
type LastLine int

const (
	// LastLineDropped leaves it unread, as the line tee a stderr went
	// through always did: it is in what the stream keeps all the same.
	LastLineDropped LastLine = iota
	// LastLineHanded hands it on as a line: the device sign-in's, whose last
	// words a bufio.Scanner always delivered.
	LastLineHanded
	// LastLineEvent is a JSONL stream's rule (a line stream's): one JSON
	// object is a whole last event written without its line break and is
	// handed on; bytes beginning with '{' that do not decode are a stream
	// cut inside its last event ([collected.cutLine]); anything else is a
	// trailer, skipped as the extractor skips a line that does not decode.
	LastLineEvent
)

// Stream is how one stream of a child is captured.
type Stream struct {
	Kind StreamKind
	// Keep is how many of a [ReadToEnd] stream's first bytes are kept for
	// the end: [MaxOutput] for a record and a stderr, which is what today's
	// capped buffers kept, and nothing for a server's stdout and the device
	// sign-in, which keep nothing. A [OneAnswer] stream keeps all of itself.
	Keep int64
	// OnLine receives each complete line as the reader reads it, from the
	// reader's goroutine, in order. Nil reads the stream only for its end.
	OnLine func(string)
	// Mirror receives every byte as the reader reads it, before the lines
	// are split: the capture-token command's UI, whose prompt ends without
	// a line break and has to reach the operator's terminal as it is.
	Mirror io.Writer
	// Last is the rule for the unterminated last line.
	Last LastLine
}

// CutWhy is why the engine ended a run over its output.
type CutWhy string

const (
	// CutBound is a one-answer stream that passed [MaxOutput].
	CutBound CutWhy = "bound"
	// CutBehind is a stream read to its end that ran more than MaxOutput ahead
	// of the engine's reading.
	CutBehind CutWhy = "behind"
	// CutRoom is a volume that would not keep the room ahead of a stream, or
	// would not give back what was read of it.
	CutRoom CutWhy = "room"
	// CutFile is a file of the child's that its caller reads somewhere else and
	// that could not be kept there.
	CutFile CutWhy = "file"
)

// Cut is a run the engine ended over its output: the cause its call is
// cancelled with, and what [Result.Cut] carries.
type Cut struct {
	// Stream is the one that ended it, stdout, stderr or a merged child's output,
	// or the file's name.
	Stream string
	Why    CutWhy
	// Size is the stream's size when the watcher measured it.
	Size int64
	// Dir and Err are a refused room's: where, and what the volume said. A file has
	// an Err too.
	Dir string
	Err error
}

func (c *Cut) Error() string {
	switch c.Why {
	case CutBehind:
		return fmt.Sprintf("its %s ran more than %d bytes ahead of the engine's reading of it "+
			"(%d written), so the engine ended it", c.Stream, MaxOutput, c.Size)
	case CutRoom:
		return fmt.Sprintf("the volume under %s would not keep %d bytes of room ahead of its %s "+
			"(%v), so the engine ended it; free room on that volume or move the entry's "+
			"state_dir", c.Dir, MaxOutput, c.Stream, c.Err)
	case CutFile:
		return fmt.Sprintf("its %s could not be followed (%v), so the engine ended it", c.Stream, c.Err)
	default:
		return fmt.Sprintf("its %s passed the %d-byte bound on one answer (%d written), so the "+
			"engine ended it", c.Stream, MaxOutput, c.Size)
	}
}

// capture is one stream of one child: the engine's read-write description of
// the file the child writes, and where the reader and the watcher are in it.
//
// The file is 0600 O_EXCL in a directory only the engine writes, given
// [MaxOutput] of room, PINNED ([flock.Pin]) on the description the child gets,
// and UNLINKED before the child starts, so nothing can open it by name and a
// crash leaves none behind. A child handed or printing a credential captures
// into a memfd on linux instead, so a token never reaches a disk
// ([Spec.InMemory]).
type capture struct {
	stream string
	r      *os.File
	// memory is a capture in memory (a memfd), which has no room to keep.
	memory bool
	// dir is where a file capture was made, for an error that names it.
	dir   string
	spec  Stream
	hooks *Hooks
	// block is the filesystem's block size, which a punch is aligned to.
	block int64

	// delivered is how far the reader has read and handed on: written by the
	// reader, read by the watcher.
	delivered atomic.Int64
	// split is the reader's.
	split LineSplitter

	// given and room are the watcher's: how far what was read has been given
	// back, and how far room is reserved.
	given, room int64
}

// newCapture makes one capture in dir for stream (2.2 of the design): a file
// made, opened twice, given its room, pinned and unlinked, or on linux, where
// inMemory asks for it, a file in memory. setting names
// what the operator sets to move dir, for an error. It returns the capture and
// the child's write description, which the caller hands to the child and then
// closes.
func newCapture(dir, setting, stream string, inMemory bool, spec Stream,
	hooks *Hooks) (*capture, *os.File, error) {
	c := &capture{stream: stream, dir: dir, spec: spec, hooks: hooks, split: LineSplitter{On: spec.OnLine}}
	var w *os.File
	if inMemory && memoryCaptures {
		r, mw, err := openMemoryCapture(stream)
		if err != nil {
			return nil, nil, fmt.Errorf("making its %s's capture in memory: %w", stream, err)
		}
		c.r, w, c.memory = r, mw, true
		c.block = blockSize(r)
	} else {
		r, fw, err := c.openFile(setting)
		if err != nil {
			return nil, nil, err
		}
		c.r, w = r, fw
	}
	if err := flock.Pin(w); err != nil {
		c.discard(w)
		return nil, nil, fmt.Errorf("pinning its %s's capture in %s: %w", stream, dir, err)
	}
	pinned, err := hooks.doPinned(c.r)
	switch {
	case err != nil:
		c.discard(w)
		return nil, nil, fmt.Errorf("asking whether its %s's capture in %s is pinned: %w", stream, dir, err)
	case !pinned:
		c.discard(w)
		return nil, nil, fmt.Errorf("the filesystem under %s keeps no lock per open file "+
			"description, so the engine could not see who still holds the %s it would hand "+
			"the harness; %s must be a local filesystem that does (ext4, xfs, btrfs, tmpfs, "+
			"APFS)", dir, stream, setting)
	}
	return c, w, nil
}

// openFile makes a file capture's file, its two descriptions and its room,
// and removes its name. The pin is the caller's, which comes before the name
// goes only in the sense that matters: nobody else can open the file by name
// in between, since its directory is the engine's alone and its name random.
func (c *capture) openFile(setting string) (r, w *os.File, err error) {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	path := filepath.Join(c.dir, ".crewlet-"+c.stream+"-"+hex.EncodeToString(raw[:]))
	w, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND, 0o600) //nolint:gosec // a random name in the engine's own directory
	if err != nil {
		return nil, nil, fmt.Errorf("making its %s's capture in %s (under %s): %w", c.stream, c.dir, setting, err)
	}
	// THE NAME GOES ON EVERY WAY OUT: once both descriptions are open,
	// nothing needs it, and a capture refused below must leave nothing.
	defer func() { _ = os.Remove(path) }()
	if c.hooks != nil && c.hooks.betweenOpens != nil {
		c.hooks.betweenOpens(path)
	}
	r, err = reopenCapture(w, path)
	if err != nil {
		_ = w.Close()
		return nil, nil, fmt.Errorf("opening its %s's capture in %s for the engine: %w", c.stream, c.dir, err)
	}
	c.block = blockSize(r)
	if err := c.hooks.doReserve(r, 0, MaxOutput); err != nil {
		_ = r.Close()
		_ = w.Close()
		return nil, nil, fmt.Errorf("the volume under %s would not reserve %d bytes of room for "+
			"its %s (%w); free room there, or set %s to a volume that has it", c.dir, MaxOutput,
			c.stream, err, setting)
	}
	c.room = MaxOutput
	return r, w, nil
}

// discard closes a capture refused before any child was given it.
func (c *capture) discard(w *os.File) {
	_ = w.Close()
	_ = c.r.Close()
}

// size is the capture's size now.
func (c *capture) size() (int64, error) {
	info, err := c.r.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// pinned reports whether anything still holds the child's description.
func (c *capture) pinned() (bool, error) { return c.hooks.doPinned(c.r) }

// contents reads the capture from its start up to n bytes.
func (c *capture) contents(n int64) string {
	if n <= 0 {
		return ""
	}
	buf := make([]byte, n)
	got, _ := c.r.ReadAt(buf, 0)
	return string(buf[:got])
}

// hand delivers what the reader read: every byte to the mirror, and the
// complete lines to the line callback.
func (c *capture) hand(b []byte) {
	if c.spec.Mirror != nil {
		_, _ = c.spec.Mirror.Write(b)
	}
	if c.spec.OnLine != nil || c.spec.Last == LastLineEvent {
		c.split.Feed(b)
	}
}

// limit is how far the reader may read of a capture whose size is size: all of
// it, but no more than [MaxOutput] of one answer.
func (c *capture) limit(size int64) int64 {
	if c.spec.Kind == OneAnswer && size > MaxOutput {
		return MaxOutput
	}
	return size
}

// kept is how much of a capture of size bytes the end keeps.
func (c *capture) kept(size int64) int64 {
	keep := int64(MaxOutput)
	if c.spec.Kind == ReadToEnd {
		keep = c.spec.Keep
	}
	return min(size, keep)
}

// check is the watcher's measure of one capture: the bound, how far the
// writer is ahead, what to give back and the room ahead. A run to end is the
// returned cut.
func (c *capture) check() *Cut {
	size, err := c.size()
	if err != nil {
		// A measure the kernel would not give decides nothing: the next
		// tick measures again, and the end reads what is there.
		return nil //nolint:nilerr // see above
	}
	if c.hooks != nil && c.hooks.Watched != nil {
		c.hooks.Watched(c.stream, size, allocated(c.r))
	}
	if c.spec.Kind == OneAnswer {
		if size <= MaxOutput {
			return nil
		}
		// PAST THE BOUND NOTHING IS READ ([capture.limit]) and the run is
		// over, so what lands there is given back as it lands: a writer the
		// kill did not reach (one that escaped the group) holds no more of
		// the volume than a tick of its writes until the end. A punch the
		// volume refuses changes nothing: the bound has already ended the run.
		_ = c.giveBack(MaxOutput, size)
		return &Cut{Stream: c.stream, Why: CutBound, Size: size}
	}
	delivered := c.delivered.Load()
	if size-delivered > MaxOutput {
		return &Cut{Stream: c.stream, Why: CutBehind, Size: size}
	}
	// GIVEN BACK ONLY PAST MaxOutput, so a filesystem that cannot punch
	// matters only to a stream that long; and only what was read, past what
	// is kept, so nothing the reader has not handed on and nothing the end
	// reads is lost.
	if size > MaxOutput {
		if err := c.giveBack(c.spec.Keep, delivered); err != nil {
			return &Cut{Stream: c.stream, Why: CutRoom, Size: size, Dir: c.where(), Err: err}
		}
	}
	if !c.memory {
		want := delivered + MaxOutput
		if from := max(c.room, size); want > from {
			if err := c.hooks.doReserve(c.r, from, want-from); err != nil {
				return &Cut{Stream: c.stream, Why: CutRoom, Size: size, Dir: c.where(), Err: err}
			}
			c.room = want
		}
	}
	return nil
}

// giveBack punches out of the capture what lies from `from` to `to`, aligned
// inward to whole blocks, past what it gave back before.
func (c *capture) giveBack(from, to int64) error {
	start := roundUp(max(from, c.given), c.block)
	end := to / c.block * c.block
	if end <= start {
		return nil
	}
	if err := c.hooks.doPunch(c.r, start, end-start); err != nil {
		return err
	}
	c.given = end
	return nil
}

// where is the place a refused room names: the capture's directory, or memory.
func (c *capture) where() string {
	if c.memory {
		return "memory"
	}
	return c.dir
}

// empty gives back everything the capture holds: its blocks, its room and its
// size, through the engine's read-write description, while a holder may still
// append to it.
func (c *capture) empty() error { return c.r.Truncate(0) }

// sameFile refuses a capture whose two descriptions are not of one file: its
// path was replaced between the opens, which only a reopen by path (darwin's)
// can meet.
func sameFile(w, r *os.File) error {
	wi, err := w.Stat()
	if err != nil {
		return err
	}
	ri, err := r.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(wi, ri) {
		return errors.New("its path was replaced between its two opens, so the file the engine " +
			"would read is not the one the harness would write")
	}
	return nil
}

// roundUp is n rounded up to a multiple of block.
func roundUp(n, block int64) int64 { return (n + block - 1) / block * block }
