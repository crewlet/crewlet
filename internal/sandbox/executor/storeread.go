package executor

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/store"
)

// storeReadAnswerBytes bounds what a question asked of a store may come to:
// 256 KiB, over twice what the largest asked takes, the threads of Codex's
// memory (as many as a seat's set holds files, under 100 bytes each).
const storeReadAnswerBytes = 256 << 10

// readStore is the rows query comes to in the stored store f, read in room by
// the child a rebuild runs in ([askStoreChild]): a box wrote what the store
// holds, so no statement on it runs in the engine's own process. The store is
// streamed onto this node's disk for the read, and leaves it before it returns.
func readStore(ctx context.Context, f sandbox.HarnessMemoryFile, room sandbox.MemoryRoom, query string) ([][]string,
	error) {
	spool, err := room(ctx)
	if err != nil {
		return nil, err
	}
	place := spoolPlace{dir: spool.Dir, take: spool.Take, give: spool.Give, rebuild: spool.Rebuild}
	dir, err := os.MkdirTemp(place.dir, storeDirPrefix+"*")
	if err != nil {
		return nil, fmt.Errorf("executor: a directory to read the store %q in: %w", f.Path, err)
	}
	disk := &takenWriter{place: place}
	defer func() {
		_ = os.RemoveAll(dir)
		if place.give != nil && disk.n > 0 {
			place.give(disk.n)
		}
	}()
	if place.rebuild != nil {
		release, rerr := place.rebuild(ctx, f.Store.Size)
		if rerr != nil {
			return nil, fmt.Errorf("executor: the store %q was not read: %w", f.Path, rerr)
		}
		defer release()
	}
	e := &asideStore{name: f.Path, dir: dir, storeAt: 0, logAt: -1, storeN: f.Store.Size}
	if err = writeStoreOut(ctx, f, e.storePath(), disk); err != nil {
		return nil, fmt.Errorf("executor: the store %q was not read: %w", f.Path, err)
	}
	answer, err := askStoreChild(ctx, e, storeRebuildLimitsOf(f.Store.Size), scrubberOf(nil),
		storeRebuildRequest{Query: query}, storeReadAnswerBytes)
	if err = cmp.Or(err, answer.err(e.name, scrubberOf(nil))); err != nil {
		return nil, err
	}
	if !answer.Read {
		return nil, errStoreRefused(e.name, "its reading answered in a form this build does not read")
	}
	return answer.Rows, nil
}

// writeStoreOut streams f's store to a new file at p through disk.
func writeStoreOut(ctx context.Context, f sandbox.HarnessMemoryFile, p string, disk *takenWriter) error {
	body, err := f.Store.Open(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	out, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // the launch's own spool directory
	if err != nil {
		return err
	}
	disk.w = out
	n, err := io.Copy(disk, endingRead{r: body, ended: ctx.Err})
	if err = cmp.Or(err, out.Close()); err == nil && n != f.Store.Size {
		err = fmt.Errorf("%d bytes of it were read, where it is %d", n, f.Store.Size)
	}
	return err
}

// readStoreRows is the child's half of [readStore]: every row query comes to
// in the store e holds, each value as text. A value that is null is refused,
// as a query that needs one says so itself.
func readStoreRows(ctx context.Context, e *asideStore, query string) ([][]string, error) {
	if _, err := readStoreHeader(e.name, e.storePath()); err != nil {
		return nil, err
	}
	db, err := store.OpenForeign(ctx, e.storePath())
	if err != nil {
		return nil, refusedRead(e, err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, refusedRead(e, err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		return nil, refusedRead(e, err)
	}
	var all [][]string
	for held := 0; rows.Next(); {
		row, into := make([]string, len(cols)), make([]any, len(cols))
		for i := range row {
			into[i] = &row[i]
		}
		if err = rows.Scan(into...); err != nil {
			return nil, refusedRead(e, err)
		}
		for _, v := range row {
			held += len(v)
		}
		if held > storeReadAnswerBytes/2 {
			return nil, errStoreRefused(e.name, "what it was read for came to more than %d bytes", storeReadAnswerBytes/2)
		}
		all = append(all, row)
	}
	if err = rows.Err(); err != nil {
		return nil, refusedRead(e, err)
	}
	return all, nil
}

// storeReadAnswerOf is the child's answer to its reading's rows or err.
func storeReadAnswerOf(rows [][]string, err error) storeRebuildAnswer {
	if err != nil {
		return storeRebuildAnswerOf(err)
	}
	return storeRebuildAnswer{Read: true, Rows: rows}
}

// codexMemoryDatabase is Codex's memory database of its second format, under
// its home ([memoryStore.Stores]).
const codexMemoryDatabase = "memories_v2_1.sqlite"

// codexFirstDatabase is that of its first.
const codexFirstDatabase = "memories_1.sqlite"

// codexRememberedQuery is the threads Codex's memory database holds a memory
// of and each one's last time in seconds, in the order Codex 0.171.0 chooses
// what its consolidation keeps (get_phase2_input_selection), as many as a
// seat's set may hold files: each one chosen has a summary file of its own, so
// the memory of more could not be carried. Codex drops the rest by age itself.
// Beside each is when Codex last consolidated them ([codexConsolidatedAt]), and
// the time it tells the thread's age by.
var codexRememberedQuery = fmt.Sprintf(`SELECT thread_id, source_updated_at, `+codexConsolidatedAt+`,
	COALESCE(last_usage, source_updated_at) FROM stage1_outputs
WHERE length(trim(raw_memory)) > 0 OR length(trim(rollout_summary)) > 0
ORDER BY COALESCE(usage_count, 0) DESC, COALESCE(last_usage, source_updated_at) DESC, source_updated_at DESC,
	thread_id DESC
LIMIT %d`, executorkeep.HarnessSetMaxFiles)

// codexConsolidatedAt is when the last consolidation that succeeded ended, in
// seconds, 0 for none: the one a later claim of the work, or its failure, has
// not replaced, by the marks Codex holds its next one off by itself
// (try_claim_global_phase2_job).
const codexConsolidatedAt = `(SELECT COALESCE(MAX(finished_at), 0) FROM jobs
	WHERE kind = 'memory_consolidate_global' AND last_error IS NULL)`

// codexHeldQuery is a row for each of threads the database holds words of, each
// a uuid ([codexThreadIDs]): whether the last consolidation chose it, how many
// it chose in all, when the last that succeeded ended, and when the last began,
// in seconds, 0 for none.
func codexHeldQuery(threads []string) string {
	return fmt.Sprintf(`SELECT thread_id, selected_for_phase2 <> 0,
	(SELECT COUNT(*) FROM stage1_outputs WHERE selected_for_phase2 <> 0), %s,
	(SELECT COALESCE(MAX(started_at), 0) FROM jobs WHERE kind = 'memory_consolidate_global')
FROM stage1_outputs
WHERE thread_id IN ('%s') AND (length(trim(raw_memory)) > 0 OR length(trim(rollout_summary)) > 0)`,
		codexConsolidatedAt, strings.Join(threads, "', '"))
}
