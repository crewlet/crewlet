package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// THE AGY SAVE ADAPTER copies Antigravity CLI's conversation store while the
// harness may still write it, as a checkpoint at the store's last commit would
// leave it: a quiet copy of the store and its write-ahead log, the log's
// committed frames folded into the copy, one plain store written to -out. It
// reads the file format alone (sqlite.org/fileformat2.html, "The WAL File
// Format"), never through a database library, and refuses what it cannot
// read rather than guess, so a save is the store at a commit or nothing.

// agySaveTries and agySaveWait bound the quiet copy: the store changes only
// when the harness folds its log in, and the log's salts only when a writer
// resets it after that fold, so a copy that saw either is taken again.
// Measured on 1.5.30 with a 448 KiB store: it changed only as agy opened a
// conversation killed mid-turn and as agy exited, folding its log in and
// removing it within 2.1 ms; the log's own writes, 2 to 320 ms apart through
// a turn, change no salt. A wait fifty times that fold, ten times, bounds a
// save near a second; one still refused is taken again at the next save point.
const (
	agySaveTries = 10
	agySaveWait  = 100 * time.Millisecond
)

// The write-ahead log's layout (sqlite.org/fileformat2.html): its header,
// each frame's header, and the magic of its two checksum byte orders.
const (
	walHeaderBytes = 32
	walFrameHeader = 24
	walMagicLE     = 0x377f0682
	walMagicBE     = 0x377f0683
	walVersion     = 3007000
	storeHeader    = "SQLite format 3\x00"
)

// runAgySave writes -out, the fold of the store -db at its last commit. Exit 0
// once it is written, 1 where no store was written, saying why.
func runAgySave(ctx context.Context, f flags, _ io.Reader, _, stderr io.Writer, _ func(string) string) int {
	if f.db == "" || f.out == "" {
		fmt.Fprintln(stderr, "notehelper: agy-save takes -db, the conversation's store, and -out, where its save goes")
		return exitUsage
	}
	if err := agySave(ctx, osFiles{}, f.db, f.out); err != nil {
		fmt.Fprintf(stderr, "notehelper: agy-save: %v\n", err)
		return exitError
	}
	return exitDone
}

// storeFiles is how the save reads the store and waits between tries: the
// file system and the clock, or a case's stand-in for them.
type storeFiles interface {
	// read is the file at path, at most max bytes of it where max > 0; nil
	// for no file there.
	read(path string, max int) ([]byte, error)
	wait(ctx context.Context, d time.Duration) error
}

// osFiles is the file system and the clock.
type osFiles struct{}

func (osFiles) read(path string, max int) ([]byte, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if max > 0 {
		return io.ReadAll(io.LimitReader(f, int64(max)))
	}
	return io.ReadAll(f)
}

func (osFiles) wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// agySave writes out, the store db folded at its last commit
// ([quietCopy], [foldStore]), never in db's own directory.
func agySave(ctx context.Context, files storeFiles, db, out string) error {
	dbAbs, err := filepath.Abs(db)
	if err != nil {
		return err
	}
	outAbs, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	if filepath.Dir(dbAbs) == filepath.Dir(outAbs) {
		return fmt.Errorf("%s is beside the store %s, which the harness may be writing", out, db)
	}
	store, wal, err := quietCopy(ctx, files, db)
	if err != nil {
		return err
	}
	folded, err := foldStore(store, wal)
	if err != nil {
		return fmt.Errorf("%s: %w", db, err)
	}
	return writeAtomic(outAbs, folded)
}

// quietCopy is db and its log as of one moment no fold or reset crossed: the
// store read, the log read, the store read again and the log's header; taken
// only where both store reads agree and the log's salts did not change.
func quietCopy(ctx context.Context, files storeFiles, db string) (store, wal []byte, err error) {
	walPath := db + "-wal"
	for try := 1; ; try++ {
		if store, err = files.read(db, 0); err != nil || store == nil {
			return nil, nil, storeUnread(db, err)
		}
		if wal, err = files.read(walPath, 0); err != nil {
			return nil, nil, fmt.Errorf("reading %s: %w", walPath, err)
		}
		var again, head []byte
		if again, err = files.read(db, 0); err != nil || again == nil {
			return nil, nil, storeUnread(db, err)
		}
		if head, err = files.read(walPath, walHeaderBytes); err != nil {
			return nil, nil, fmt.Errorf("reading %s: %w", walPath, err)
		}
		if bytes.Equal(store, again) && walSalts(wal) == walSalts(head) {
			return store, wal, nil
		}
		if try == agySaveTries {
			return nil, nil, fmt.Errorf("%s changed under each of %d copies %s apart", db, agySaveTries, agySaveWait)
		}
		if err = files.wait(ctx, agySaveWait); err != nil {
			return nil, nil, err
		}
	}
}

// storeUnread is the error of a store that could not be read, or is gone.
func storeUnread(db string, err error) error {
	if err == nil {
		return fmt.Errorf("%s is not there", db)
	}
	return fmt.Errorf("reading %s: %w", db, err)
}

// walSalts is a log's salts, which a reset changes; "" for no whole header.
func walSalts(wal []byte) string {
	if len(wal) < walHeaderBytes {
		return ""
	}
	return string(wal[16:24])
}

// storePageSize is the size of store's pages, off its header.
func storePageSize(store []byte) (int, error) {
	if len(store) >= 100 && string(store[:16]) == storeHeader {
		size := int(binary.BigEndian.Uint16(store[16:18]))
		if size == 1 {
			size = 65536
		}
		if size >= 512 && size&(size-1) == 0 {
			return size, nil
		}
	}
	return 0, errors.New("the store's header is not SQLite's")
}

// foldStore is store with wal's committed frames written in, as a checkpoint
// at the last commit leaves it: each frame's page at its place, the last
// write of a page winning, the file cut to that commit's size. The frames end
// at the first whose salts differ from the header's, whose checksum breaks the
// chain or that names page 0, as SQLite reads a log after a crash; a log with
// no commit before that leaves store as it is, as an empty one does. Refused:
// a store not in WAL mode, a header either file has that is not SQLite's, a
// log of another page size, and a frame or commit past what the store and
// the log's frames hold, so a save is never larger than the bytes it read.
func foldStore(store, wal []byte) ([]byte, error) {
	pageSize, err := storePageSize(store)
	if err != nil {
		return nil, err
	}
	if store[18] != 2 || store[19] != 2 {
		return nil, errors.New("the store is not in WAL mode, so a copy beside its writer may be torn")
	}
	if len(wal) == 0 {
		return store, nil
	}
	if len(wal) < walHeaderBytes {
		return nil, errors.New("its write-ahead log has no whole header")
	}
	magic := binary.BigEndian.Uint32(wal[0:4])
	if magic != walMagicLE && magic != walMagicBE {
		return nil, fmt.Errorf("its write-ahead log's magic %#x is not SQLite's", magic)
	}
	if version := binary.BigEndian.Uint32(wal[4:8]); version != walVersion {
		return nil, fmt.Errorf("its write-ahead log's format %d is not one SQLite writes", version)
	}
	order := binary.ByteOrder(binary.LittleEndian)
	if magic == walMagicBE {
		order = binary.BigEndian
	}
	s0, s1 := walChecksum(order, wal[:24], 0, 0)
	if s0 != binary.BigEndian.Uint32(wal[24:28]) || s1 != binary.BigEndian.Uint32(wal[28:32]) {
		return nil, errors.New("its write-ahead log's header fails its checksum")
	}
	if walPage := int(binary.BigEndian.Uint32(wal[8:12])); walPage != pageSize {
		return nil, fmt.Errorf("its write-ahead log's pages are %d bytes and the store's %d", walPage, pageSize)
	}
	type frame struct{ page, at int }
	var frames []frame
	kept, commitPages := 0, 0
	for at := walHeaderBytes; at+walFrameHeader+pageSize <= len(wal); at += walFrameHeader + pageSize {
		head := wal[at : at+walFrameHeader]
		n0, n1 := walChecksum(order, head[:8], s0, s1)
		n0, n1 = walChecksum(order, wal[at+walFrameHeader:at+walFrameHeader+pageSize], n0, n1)
		page := int(binary.BigEndian.Uint32(head[0:4]))
		if !bytes.Equal(head[8:16], wal[16:24]) || n0 != binary.BigEndian.Uint32(head[16:20]) ||
			n1 != binary.BigEndian.Uint32(head[20:24]) || page == 0 {
			break
		}
		s0, s1 = n0, n1
		frames = append(frames, frame{page: page, at: at + walFrameHeader})
		if size := int(binary.BigEndian.Uint32(head[4:8])); size != 0 {
			kept, commitPages = len(frames), size
		}
	}
	if kept == 0 {
		return store, nil
	}
	held := len(store)/pageSize + kept
	pages := len(store) / pageSize
	for _, fr := range frames[:kept] {
		if fr.page > held {
			return nil, fmt.Errorf("a frame of its write-ahead log names page %d, past the %d the store and its "+
				"log hold", fr.page, held)
		}
		pages = max(pages, fr.page)
	}
	if commitPages > pages {
		return nil, fmt.Errorf("its last commit holds %d pages, and the store and its log hold %d", commitPages, pages)
	}
	out := make([]byte, max(len(store), pages*pageSize))
	copy(out, store)
	for _, fr := range frames[:kept] {
		copy(out[(fr.page-1)*pageSize:fr.page*pageSize], wal[fr.at:fr.at+pageSize])
	}
	return out[:commitPages*pageSize], nil
}

// walChecksum continues the log's checksum (s0, s1) over data, read as 32-bit
// words in order, as sqlite.org/fileformat2.html's "Checksum Algorithm".
func walChecksum(order binary.ByteOrder, data []byte, s0, s1 uint32) (uint32, uint32) {
	for i := 0; i+8 <= len(data); i += 8 {
		s0 += order.Uint32(data[i:]) + s1
		s1 += order.Uint32(data[i+4:]) + s0
	}
	return s0, s1
}

// writeAtomic writes data to path through a file beside it renamed over it,
// so a reader of path sees the old file or the whole new one.
func writeAtomic(path string, data []byte) error {
	name, err := stageBeside(path, ".agy-save-*", data, 0o600)
	if err == nil {
		if err = os.Rename(name, path); err != nil {
			_ = os.Remove(name)
		}
	}
	if err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}

// stageBeside writes data, on disk, to a new file beside path named by pattern
// ([os.CreateTemp]) with mode, and is its name, leaving none where it fails.
func stageBeside(path, pattern string, data []byte, mode os.FileMode) (string, error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), pattern)
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Chmod(mode)
	}
	if serr := tmp.Sync(); err == nil {
		err = serr
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}
