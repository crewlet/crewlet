# gen.py DIR: writes the fixtures of Codex's memory jobs, each a store
# (<name>.store) copied with its write-ahead log (<name>.wal) while SQLite still
# held it open, and want.json, every row of `split`'s table. The table is Codex
# 0.171.0's (state/memory_migrations/0001_memories.sql). Made with python3's
# sqlite3 at 1 KiB pages. Run once; the files are committed, never regenerated
# by a test.
import json, os, shutil, sqlite3, sys

out = sys.argv[1]
TABLE = """CREATE TABLE jobs (
    kind TEXT NOT NULL,
    job_key TEXT NOT NULL,
    status TEXT NOT NULL,
    worker_id TEXT,
    ownership_token TEXT,
    started_at INTEGER,
    finished_at INTEGER,
    lease_until INTEGER,
    retry_at INTEGER,
    retry_remaining INTEGER NOT NULL,
    last_error TEXT,
    input_watermark INTEGER,
    last_success_watermark INTEGER,
    PRIMARY KEY (kind, job_key)
)"""
INSERT = "insert into jobs values(?, ?, ?, ?, 'token', ?, ?, NULL, NULL, 3, ?, 7, NULL)"
LEARN, WRITE = "memory_stage1", "memory_consolidate_global"

def make(name, before, after, alter=None):
    path = os.path.join(out, "work")
    c = sqlite3.connect(path, isolation_level=None)
    c.execute("pragma page_size=1024")
    c.execute("pragma journal_mode=wal")
    c.execute("pragma wal_autocheckpoint=0")
    c.execute(TABLE)
    c.executemany(INSERT, before)
    c.execute("pragma wal_checkpoint(truncate)")
    if alter:
        c.execute(alter)
    for sql, args in after:
        c.execute(sql, args)
    shutil.copyfile(path, os.path.join(out, name + ".store"))
    shutil.copyfile(path + "-wal", os.path.join(out, name + ".wal"))
    rows = [list(r) for r in c.execute("select kind, job_key, status, worker_id, started_at, finished_at, last_error, "
                                       + ("priority" if alter else "NULL") + " from jobs order by rowid")]
    c.close()
    for f in (path, path + "-wal", path + "-shm"):
        if os.path.exists(f):
            os.remove(f)
    return rows

# A table of many pages, errors past a page, integers of every size and sign, and
# a column added once rows stood.
sizes = [0, 1, -1, 127, -128, 300, -300, 70000, -70000, 1 << 30, -(1 << 30), 1 << 40, -(1 << 40), 1 << 60, -(1 << 60)]
many = [(LEARN, "t-%d" % i, "done", None if i % 7 == 0 else "w-%d" % (i % 3), sizes[i % len(sizes)], 5000 + i,
         "e" * (4000 + i) if i % 20 == 0 else None) for i in range(90)]
want = make("split", many, [(INSERT.replace("NULL)", "NULL, 4)"), (WRITE, "global", "running", "w-1", 9000, None, "last"))],
            "ALTER TABLE jobs ADD COLUMN priority INTEGER")
json.dump(want, open(os.path.join(out, "want.json"), "w"), separators=(",", ":"))

# The jobs of a run on t-1 whose first turn began at 1000: one an earlier run of
# the thread was killed in, one of another thread's, one learned from, and one
# still at work, its row in the log alone.
make("run", [(LEARN, "t-old", "running", "t-1", 900, None, None), (WRITE, "global", "running", "t-2", 1100, None, None),
             (LEARN, "t-a", "running", "t-1", 1000, None, None)],
     [("update jobs set status = 'done', finished_at = 1040 where job_key = 't-a'", ()),
      (INSERT, (LEARN, "t-b", "running", "t-1", 1005, None, None))])
