package shortcopy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/hostbox"
)

const (
	// AsideDir holds, in a member's store directory, the blocks of the copies it
	// took anew: a directory a stream, in it one named for the time. Beside the
	// server's own directory, on the same volume.
	AsideDir = "set-aside"

	// noteFile is what is known of a copy set aside, beside its blocks.
	noteFile = "note.json"

	// lastFile is a second name of the copy's last block, so that it can be told
	// whether the server still uses the files ([aside.inUse]).
	lastFile = "last"

	// unfinished ends the name of a directory not all blocks are in yet.
	unfinished = ".part"

	// blocksDir and blockSuffix are nats-server's: a stream's messages, in files
	// numbered from 1.
	blocksDir, blockSuffix = "msgs", ".blk"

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

	// noteEvery is how often the note follows the looks: what a restart loses of
	// them has to stay well within awayFor.
	noteEvery = awayFor / 6
)

// aside is a copy set aside, and what its note says.
type aside struct {
	Stream string `json:"stream"`
	Bytes  int64  `json:"bytes"`
	// Whole is since when the looks found the stream's group whole, Seen the last
	// one that did.
	Whole time.Time `json:"whole"`
	Seen  time.Time `json:"seen"`

	dir string
	// noted is Seen as the note has it.
	noted time.Time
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
		if a.Whole.IsZero() || now.Sub(a.Seen) > awayFor {
			a.Whole = now
		}
		a.Seen = now
		return now.Sub(a.Whole) >= keepFor
	}
	return false
}

// note writes the note, whole or not at all.
func (a *aside) note() error {
	body, err := json.Marshal(a)
	if err != nil {
		return err
	}
	if err := hostbox.ReplaceFile(filepath.Join(a.dir, noteFile), bytes.NewReader(body)); err != nil {
		return err
	}
	a.noted = a.Seen
	return nil
}

// inUse is whether the server at storeDir still keeps the copy these blocks are
// of: a refill that never began left them, or is about to begin.
func (a *aside) inUse(storeDir string) bool {
	last, err := os.Stat(filepath.Join(a.dir, lastFile))
	if err != nil {
		return false
	}
	blocks, _, err := blocksIn(filepath.Join(streamDir(storeDir, a.Stream), blocksDir))
	if err != nil {
		return false
	}
	for _, name := range blocks {
		now, err := os.Stat(filepath.Join(streamDir(storeDir, a.Stream), blocksDir, name))
		if err == nil && os.SameFile(last, now) {
			return true
		}
	}
	return false
}

// streamDir is where the server of a member keeps a stream.
func streamDir(storeDir, stream string) string {
	return filepath.Join(storeDir, server.JetStreamStoreDir, server.DEFAULT_GLOBAL_ACCOUNT, "streams", stream)
}

// setAside gives the blocks of a stream's copy a second name each in a directory
// of their own, while the server uses them. A block is never changed in place but
// the last one, which it appends to and is copied (nats-server 2.15.3,
// filestore.go); one it compacts or removes meanwhile keeps its content here, or is
// skipped. The index beside them is left: a server makes it anew.
func setAside(storeDir, stream string, now time.Time) (*aside, error) {
	from := filepath.Join(streamDir(storeDir, stream), blocksDir)
	blocks, last, err := blocksIn(from)
	if err != nil {
		return nil, fmt.Errorf("shortcopy: read the blocks of stream %s: %w", stream, err)
	}
	a := &aside{Stream: stream, dir: filepath.Join(storeDir, AsideDir, stream, now.UTC().Format("20060102T150405.000Z"))}
	part := *a
	part.dir += unfinished
	if err = part.fill(from, blocks, last); err == nil {
		err = os.Rename(part.dir, a.dir)
	}
	for _, dir := range []string{filepath.Dir(a.dir), filepath.Join(storeDir, AsideDir), storeDir} {
		if err == nil {
			err = hostbox.SyncDir(dir)
		}
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("shortcopy: set the blocks of stream %s aside: %w", stream, err),
			os.RemoveAll(part.dir), os.RemoveAll(a.dir))
	}
	a.Bytes = part.Bytes
	return a, nil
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
			if err = os.Link(at, filepath.Join(a.dir, lastFile)); err == nil {
				err = copyFile(at, filepath.Join(to, name))
			}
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

func copyFile(from, to string) (err error) {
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

// blocksIn is the block files of a directory, and the last of them: the one with
// the highest number.
func blocksIn(dir string) (names []string, last string, err error) {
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

// setAsideIn reads what a member has set aside, and removes what one that stopped
// halfway left: a directory without all its blocks, or one whose copy the server
// still uses, unless its stream is lowered: that copy may be about to go. A
// directory without a note is somebody else's. Only the one that sets aside may
// call it.
func setAsideIn(storeDir string, lowered func(stream string) bool) ([]*aside, error) {
	dirs, err := filepath.Glob(filepath.Join(storeDir, AsideDir, "*", "*"))
	if err != nil {
		return nil, err
	}
	var out []*aside
	var errs []error
	for _, dir := range dirs {
		a := &aside{dir: dir}
		if strings.HasSuffix(dir, unfinished) {
			errs = append(errs, a.remove())
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, noteFile)) //nolint:gosec // the node's own store directory
		if err != nil || json.Unmarshal(body, a) != nil || a.Stream != filepath.Base(filepath.Dir(dir)) {
			continue
		}
		if !lowered(a.Stream) && a.inUse(storeDir) {
			errs = append(errs, a.remove())
			continue
		}
		a.noted = a.Seen
		out = append(out, a)
	}
	return out, errors.Join(errs...)
}

// remove deletes the blocks, and the stream's directory with the last of them.
func (a *aside) remove() error {
	if err := os.RemoveAll(a.dir); err != nil {
		return fmt.Errorf("shortcopy: remove the blocks set aside in %s: %w", a.dir, err)
	}
	_ = os.Remove(filepath.Dir(a.dir)) // Refused while it holds another.
	return nil
}
