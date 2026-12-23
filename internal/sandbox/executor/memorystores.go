package executor

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A HARNESS'S STORE TRAVELS WITH ITS SEAT'S MEMORY as a session's store does
// with its session: a take sets it and its write-ahead log aside, rebuilds it
// through the driver with every value scrubbed ([rebuildStore]), and keeps the
// copy gzipped in the take's room until it is applied; a launch streams the
// kept copy into the box and checks it there. A store the take cannot keep is
// named with its size, and its stored copy stands. A TAKE HANDED NO ROOM is of
// a job that still runs, and measures its stores alone.

// storeSides are what SQLite keeps beside a store: never files of the seat's
// memory, and stale beside a store written in its place.
var storeSides = []string{storeLogSuffix, "-shm", storeJournalSuffix}

// isStore reports whether p, stored, is a store row declares ([memoryStore.Stores]).
func (row memoryStore) isStore(p string) bool {
	names := strings.Split(p, "/")
	return slices.ContainsFunc(row.Stores, func(glob string) bool {
		return globMatch(strings.Split(glob, "/"), names)
	})
}

// isStoreSide reports whether p, stored, lies beside a store row declares as
// SQLite's own ([storeSides]).
func (row memoryStore) isStoreSide(p string) bool {
	return slices.ContainsFunc(storeSides, func(side string) bool {
		base, ok := strings.CutSuffix(p, side)
		return ok && row.isStore(base)
	})
}

// storeTake is one memory take's stores.
type storeTake struct {
	harness string
	box     sandbox.Sandbox
	scrub   scrubber
	room    sandbox.MemoryRoom

	// releases are the holds each store's rebuild ends ([memoryStore.Releases]).
	releases []storeRelease

	// kept is what the stores kept so far hold, together held to
	// [executorkeep.HarnessStoresMaxBytes].
	kept int64

	// came is what became of each store it was asked to keep and did not: why,
	// "" for one that stands as the launch restored it.
	came map[string]executorkeep.LeftOutReason
}

// became notes that the store p was not kept, for why ([storeTake.came]).
func (t *storeTake) became(p string, why executorkeep.LeftOutReason) {
	if t.came == nil {
		t.came = map[string]executorkeep.LeftOutReason{}
	}
	t.came[p] = why
}

// errStoreUnchanged is a store whose bytes are its base's, with no log to
// replay: nothing to keep.
var errStoreUnchanged = errors.New("executor: the store is as the launch restored it")

// errStoreMeasured is a store of a job that still runs: measured, not taken.
var errStoreMeasured = errors.New("executor: the store's job still runs")

// keep takes the store at in the box as change, its content beside it in
// take's Stores; one it cannot keep is named with its size
// ([executorkeep.LeftStoreRefused]), or [executorkeep.LeftStillRunning] by a
// take with no room. Its error is the take's end alone.
func (t *storeTake) keep(ctx context.Context, take *sandbox.MemoryTake, change executorkeep.FileChange,
	at string) error {
	size, store, err := t.rebuilt(ctx, change, at)
	switch {
	case errors.Is(err, errStoreMeasured) && ctx.Err() == nil:
		take.LeftOut.AddStore(change.Path, executorkeep.LeftStillRunning, size)
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("executor: taking the seat's store %q: %w", change.Path, ctx.Err())
	case errors.Is(err, errStoreUnchanged):
		t.became(change.Path, "")
		return nil
	case err != nil:
		log.WarnContext(ctx, "harness_store_refused", "harness", t.harness, "store", change.Path, "bytes", size,
			"detail", err.Error())
		take.LeftOut.AddStore(change.Path, executorkeep.LeftStoreRefused, size)
		t.became(change.Path, executorkeep.LeftStoreRefused)
		return nil
	case change.Base != nil && change.Base.Digest == store.Digest:
		t.became(change.Path, "")
		return nil // what the run wrote, the scrub took out again
	}
	t.kept += store.Size
	change.Digest, change.Size = store.Digest, store.Size
	if take.Stores == nil {
		take.Stores = map[string]*sandbox.HarnessStore{}
	}
	take.Stores[change.Path] = store
	take.Changes = append(take.Changes, change)
	return nil
}

// rebuilt is the store at in the box rebuilt and scrubbed in the take's room,
// and its size in the box with its log.
func (t *storeTake) rebuilt(ctx context.Context, change executorkeep.FileChange, at string) (int64,
	*sandbox.HarnessStore, error) {
	n, err := storeSizes(ctx, t.box, at)
	size := n.store + n.log
	if err != nil {
		return size, nil, err
	}
	at, unstage, err := t.reachable(ctx, at)
	if err != nil {
		return size, nil, err
	}
	defer unstage()
	switch {
	case t.room == nil:
		return size, nil, t.measured(ctx, change, at, n)
	case n.journal > 0:
		if err = t.settled(ctx, change.Path, at); err != nil {
			return size, nil, err
		}
	}
	spool, err := t.room(ctx)
	if err != nil {
		return size, nil, err
	}
	place := spoolPlace{dir: spool.Dir, take: spool.Take, give: spool.Give, rebuild: spool.Rebuild}
	aside := &storeAside{place: place}
	defer aside.remove()
	was, err := setBoxStoreAside(ctx, t.box, aside, change.Path, at, n)
	switch {
	case err != nil:
		return size, nil, err
	case n.log == 0 && change.Base != nil && change.Base.Digest == was:
		return size, nil, errStoreUnchanged
	}
	aside.stores[0].releases = t.releases
	var large passBudget
	defer large.release()
	kept, err := newKeptStore(place)
	if err != nil {
		return size, nil, err
	}
	err = aside.rebuildOne(ctx, aside.stores[0], large.gate(ctx), t.scrub, ctx.Err,
		func() (io.Writer, error) { return kept, nil })
	if err = cmp.Or(err, kept.end()); err == nil && t.kept+kept.n > executorkeep.HarnessStoresMaxBytes {
		err = errStoreRefused(change.Path, "rebuilt it is %d bytes beside %d of the seat's other stores, and "+
			"together they may be %d", kept.n, t.kept, executorkeep.HarnessStoresMaxBytes)
	}
	if err != nil {
		kept.drop()
		return size, nil, err
	}
	return size, &sandbox.HarnessStore{Size: kept.n, Digest: hex.EncodeToString(kept.sum.Sum(nil)),
		Open: kept.open}, nil
}

// reachable is where the store at in the box is read from, and what ends that:
// itself, or, where a link leads to its directory, a copy of it and the files
// beside it in the executor's own directory. A box opens no file through a link
// that leaves its home or is absolute, and one that leads out of a container's
// home names nothing on its host, so the box's own shell copies it.
func (t *storeTake) reachable(ctx context.Context, at string) (string, func(), error) {
	paths, q := PathsFor(t.box), shellword.Quote
	staged := paths.memoryStoreRead()
	clear := "(" + clearLaunchFiles(paths.WorkDir(), staged) + ")"
	res, err := t.box.Exec(ctx, `d=$(cd -P -- `+q(path.Dir(at))+` && pwd -P) && h=$(cd -P -- `+q(paths.Home)+
		` && pwd -P) || exit 1; [ "$d" != "$h"`+q(strings.TrimPrefix(path.Dir(at), paths.Home))+` ] || exit 0; `+clear+
		` && mkdir -p -- `+q(staged)+` || exit 1; for s in '' `+storeLogSuffix+` `+storeJournalSuffix+`; do if [ -e `+q(at)+
		`"$s" ]; then cp -- `+q(at)+`"$s" `+q(staged+"/store")+`"$s" || exit 1; fi; done; echo staged`, sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	unstage := func() {
		if left := execOK(context.WithoutCancel(ctx), t.box, clear, "removing a store's copy"); left != nil {
			log.WarnContext(ctx, "harness_store_copy_left", "harness", t.harness, "sandbox_id", t.box.ID(),
				"detail", "the box's next launch removes it", "error", left.Error())
		}
	}
	switch {
	case err != nil:
		unstage()
		return "", nil, fmt.Errorf("executor: copying a store of the seat's memory from where a link leads: %w", err)
	case strings.TrimSpace(res.Stdout) == "":
		return at, func() {}, nil
	}
	return staged + "/store", unstage, nil
}

// measured is [errStoreMeasured] for a store of a job that still runs, or
// [errStoreUnchanged] where the box holds its base with no log.
func (t *storeTake) measured(ctx context.Context, change executorkeep.FileChange, at string, n storeBytes) error {
	if change.Base == nil || n.log > 0 {
		return errStoreMeasured
	}
	body, err := t.box.OpenFile(ctx, at)
	if err != nil {
		return fmt.Errorf("executor: reading the seat's store %q: %w", change.Path, err)
	}
	defer func() { _ = body.Close() }()
	sum := sha256.New()
	if _, err = io.Copy(sum, endingRead{r: body, ended: ctx.Err}); err != nil {
		return fmt.Errorf("executor: reading the seat's store %q: %w", change.Path, err)
	}
	if hex.EncodeToString(sum.Sum(nil)) == change.Base.Digest {
		return errStoreUnchanged
	}
	return errStoreMeasured
}

// settled refuses the store name at in the box whose rollback journal is hot
// ([hotJournal]).
func (t *storeTake) settled(ctx context.Context, name, at string) error {
	body, err := t.box.OpenFile(ctx, at+storeJournalSuffix)
	if err != nil {
		return fmt.Errorf("executor: reading the rollback journal of the seat's store %q: %w", name, err)
	}
	defer func() { _ = body.Close() }()
	hot, err := hotJournal(body)
	switch {
	case err != nil:
		return fmt.Errorf("executor: reading the rollback journal of the seat's store %q: %w", name, err)
	case hot:
		return errHotJournal(name)
	}
	return nil
}

// setBoxStoreAside sets the store at in box and its log, of n's sizes, aside
// as the store name, answering the store file's own digest.
func setBoxStoreAside(ctx context.Context, box sandbox.Sandbox, aside *storeAside, name, at string,
	n storeBytes) (string, error) {
	digest := ""
	for member, part := range []struct {
		suffix string
		size   int64
	}{{"", n.store}, {storeLogSuffix, n.log}} {
		if part.size == 0 && part.suffix != "" {
			continue
		}
		body, err := box.OpenFile(ctx, at+part.suffix)
		if err != nil {
			return "", fmt.Errorf("executor: reading the seat's store %q: %w", name, err)
		}
		sum := sha256.New()
		err = aside.setAside(member, &tar.Header{Name: name + part.suffix, Size: part.size}, "",
			io.TeeReader(body, sum))
		if cerr := body.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return "", err
		}
		if part.suffix == "" {
			digest = hex.EncodeToString(sum.Sum(nil))
		}
	}
	return digest, nil
}

// storeBytes is a store's size in its box, its write-ahead log's and its
// rollback journal's, 0 for one it has not.
type storeBytes struct{ store, log, journal int64 }

// storeSizesCommand prints the size of the store at, its log's and its
// journal's, a line each: 0 for one missing, a word for one no regular file.
// THE SHELL ONLY PRINTS THEM, so one past 2³¹ holds in a 32-bit shell.
func storeSizesCommand(at string) string {
	q := shellword.Quote
	return `for f in ` + q(at) + ` ` + q(at+storeLogSuffix) + ` ` + q(at+storeJournalSuffix) +
		`; do if [ -L "$f" ]; then echo link; elif [ -f "$f" ]; then wc -c < "$f" || exit 1; ` +
		`elif [ -e "$f" ]; then echo other; else echo 0; fi; done`
}

// storeSizes measures the store at in box; one that is no regular file, or a
// link beside it, is refused.
func storeSizes(ctx context.Context, box sandbox.Sandbox, at string) (storeBytes, error) {
	res, err := box.Exec(ctx, storeSizesCommand(at), sandbox.ExecOptions{})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return storeBytes{}, fmt.Errorf("executor: measuring a store of the seat's memory: %w", err)
	}
	var n [3]int64
	said := strings.Fields(res.Stdout)
	for i := range n {
		if i >= len(said) {
			return storeBytes{}, errors.New("executor: the box did not say how big the store is")
		}
		if n[i], err = strconv.ParseInt(said[i], 10, 64); err != nil || n[i] < 0 {
			return storeBytes{store: n[0]}, fmt.Errorf("executor: the store or a file beside it is a %s, not a regular file",
				firstLine(said[i], 16))
		}
	}
	return storeBytes{store: n[0], log: n[1], journal: n[2]}, nil
}

// keptStore is a store's rebuilt copy as a take keeps it: gzipped in the
// take's room, its size and digest those of the copy itself.
type keptStore struct {
	place spoolPlace
	f     *os.File
	disk  *takenWriter
	zw    *gzip.Writer
	sum   interface {
		io.Writer
		Sum(b []byte) []byte
	}
	n int64
}

func newKeptStore(place spoolPlace) (*keptStore, error) {
	f, err := os.CreateTemp(place.dir, "kept-*")
	if err != nil {
		return nil, fmt.Errorf("executor: keeping a store on this node's disk: %w", err)
	}
	k := &keptStore{place: place, f: f, disk: &takenWriter{w: f, place: place}, sum: sha256.New()}
	k.zw, err = gzip.NewWriterLevel(k.disk, unitSpoolGzipLevel)
	if err != nil {
		k.drop()
		return nil, err
	}
	return k, nil
}

func (k *keptStore) Write(p []byte) (int, error) {
	n, err := k.zw.Write(p)
	_, _ = k.sum.Write(p[:n])
	k.n += int64(n)
	return n, err
}

// end is the copy written whole.
func (k *keptStore) end() error { return errors.Join(k.zw.Close(), k.f.Close()) }

// drop removes the copy and gives back what it held.
func (k *keptStore) drop() {
	_ = k.f.Close()
	_ = os.Remove(k.f.Name())
	if k.place.give != nil && k.disk.n > 0 {
		k.place.give(k.disk.n)
	}
	k.disk.n = 0
}

// open streams the copy from its start.
func (k *keptStore) open(ctx context.Context) (io.ReadCloser, error) {
	f, err := os.Open(k.f.Name())
	if err != nil {
		return nil, fmt.Errorf("executor: reading a store kept on this node's disk: %w", err)
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("executor: reading a store kept on this node's disk: %w", err)
	}
	return struct {
		io.Reader
		io.Closer
	}{endingRead{r: zr, ended: ctx.Err}, f}, nil
}

// placeStoreCommand moves the store at coming to at, clearing what an older one
// left beside it, where cksum answers sum, its checksum and size compared as
// words.
func placeStoreCommand(coming, at, sum string) string {
	q := shellword.Quote
	sides := ""
	for _, side := range storeSides {
		sides += " " + q(at+side)
	}
	return `[ ! -d ` + q(at) + ` ] || exit 1; set -- $(cksum < ` + q(coming) + `); [ "$1 $2" = ` + q(sum) +
		` ] || { echo "the box holds other bytes than it was sent" >&2; exit 1; }; rm -f --` + sides +
		` && mv -f -- ` + q(coming) + ` ` + q(at)
}

// restoreStore streams f's store into box at the path at: beside it first,
// then checked there against what was streamed, and moved into place with
// whatever an earlier job's store left beside it removed, so the box never
// holds half a store or one under another's log.
func restoreStore(ctx context.Context, box sandbox.Sandbox, f sandbox.HarnessMemoryFile, at string) error {
	coming := at + ".restoring"
	err := func() error {
		body, err := f.Store.Open(ctx)
		if err != nil {
			return err
		}
		sent := &cksum{}
		err = box.WriteStream(ctx, coming, io.TeeReader(body, sent))
		if cerr := body.Close(); err == nil {
			err = cerr
		}
		switch {
		case err != nil:
			return err
		case sent.n != f.Store.Size:
			return fmt.Errorf("%d bytes of it were read, where it is %d", sent.n, f.Store.Size)
		}
		return execOK(ctx, box, placeStoreCommand(coming, at, sent.String()), "putting the seat's store in place")
	}()
	if err != nil {
		_ = execOK(ctx, box, "rm -f -- "+shellword.Quote(coming), "removing a store half restored")
		return fmt.Errorf("executor: restoring the seat's store %q: %w", f.Path, err)
	}
	return nil
}
