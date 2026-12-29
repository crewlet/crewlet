# A Hermes Agent 0.23.3 session as text, and back, and the run's managed scope (internal/sandbox/executor's
# hermescarry.go).
#
#   hermes_carry.py dump DB TITLE POLICY OUT        the session titled TITLE, with its compaction lineage,
#                                                   written to OUT
#   hermes_carry.py trim SRC DST                    the dump at SRC as a resume of it loads it, written to DST:
#                                                   a session's inactive messages below its newest compaction
#                                                   left out, its settled admissions' results slimmed
#   hermes_carry.py renew DB TITLE SYSTEM           SYSTEM's text as the standing instructions of the session
#                                                   titled TITLE, in place of the ones Hermes froze with it
#   hermes_carry.py restore MEMBER DB POLICY TITLE  a new session store at DB from MEMBER, the launch kept at
#                                                   POLICY
#   hermes_carry.py reseat MEMBER DB POLICY TITLE HELD
#                                                   the store at DB made to hold MEMBER's session as restore
#                                                   makes one, keeping in place the searched sessions HELD names
#   hermes_carry.py search DB TITLE ARCHIVES HELD OUT
#                                                   the store at DB made to hold the session titled TITLE
#                                                   (none where empty) and the sessions of the archives in
#                                                   the directory ARCHIVES, no other, reconciled in place
#                                                   against what HELD says earlier runs took in, each
#                                                   archive's outcome written to OUT
#   hermes_carry.py overlay STAGED MANAGED HOSTS KEPT
#                                                   the run's managed scope at MANAGED: the box's own with
#                                                   STAGED's keys over it, and HOSTS (comma-separated) direct;
#                                                   KEPT holds what the home last said of settings a save drops
#   hermes_carry.py top DB                          the store's newest message id (0 for none), where a
#                                                   launch's own rows begin
#   hermes_carry.py route DB TITLE MODEL            whether the box's model route (provider, base URL, model)
#                                                   is the one Hermes froze with the session titled TITLE
#   hermes_carry.py live DB TITLE LIMIT             whether the history a resume of the session titled TITLE
#                                                   answers with fits in LIMIT bytes, counted never low
#   hermes_carry.py servers STAGED                  whether the box's Hermes runs each MCP server of STAGED as
#                                                   STAGED writes it
#   hermes_carry.py guard PLUGIN SERVERS SKILLS     whether the box's Hermes would start with the run's plugin
#                                                   and its servers (JSON: each name's own header names) as the
#                                                   run wrote them, and its skills listed
#   hermes_carry.py plugon PLUGIN KEPT              PLUGIN in the plugins.enabled of the run home's config.yaml, unless
#                                                   a file of the box's own disables it
#   hermes_carry.py gate PEEK OUT MODEL BOUND ERRORS
#                                                   what Hermes makes of each checkout PEEK's roots name at the
#                                                   window it resolves for MODEL, the note helper's gate, written
#                                                   to OUT (checkout_gate); `off <why>` where Hermes's hook bound is
#                                                   under BOUND s, `moved <why>` where a CHECKOUT_INTERNALS entry moved;
#                                                   ERRORS is the file its error stream goes to, named where a part fails
#
# Run under Hermes's own interpreter through its launcher (`hermes --run-module cProfile -o /dev/null`),
# which keeps no exit status, so every command ends on one line of its own on stdout: `crewlet-carry ok`
# (with the restored session's stored id after a restore or a reseat, the id after top, and after a dump the tables it
# does not know, [unknown]), or `crewlet-carry none` where
# the store holds no session of that title (or, for renew, no launch Hermes froze with it; for route, no
# route; for trim, no row to leave out), route answers `crewlet-carry moved` for another route, live
# `crewlet-carry ok N` or `crewlet-carry over N` with the history's bytes, servers `crewlet-carry refused <why>`
# where Hermes would not run the run's servers as written, and guard the same where the box would switch the run's
# own plugin or servers off (plugon answers it too). connects answers `crewlet-carry connects <names>` where the gateway
# of a home of the run's own would connect them, and overlay `crewlet-carry unasked` where they cannot be stated off.
# servers and guard answer `crewlet-carry short <sentences>` where a check could not be made, or a name the run's plugin
# reads is gone: what was not checked or is lost, and why, the run starting all the same; overlay so names what a save
# dropped and it states again, plugon the run's copy of a config.yaml it made anew. Anything else is a failure, its
# traceback on stderr. CHECKOUT_INTERNALS names what the script reads of Hermes's own code for checkout handing,
# CONTRACT_INTERNALS what the rest reads.
#
# A dump is JSON lines: the store's schema ({"ddl", "kind"}, never the full-text index's own tables, which
# its triggers fill again), the store's own bookkeeping rows whole, then the session's rows ({"t", "r"}),
# and the launch Hermes froze with it ({"crewlet_policy"}). Text, so the engine's scrub can rewrite it.
# Standard library only, but for overlay, route, servers, guard and plugon, which read the box's configuration
# through Hermes's own modules, and live, which counts what Hermes answers through its own.
import ast
import base64
import contextlib
import copy
import fnmatch
import functools
import hashlib
import importlib
import importlib.util
import json
import os
import re
import sqlite3
import stat
import sys
import tarfile
import traceback
import types
from pathlib import Path

# The store's own bookkeeping, whole but for state_meta's keys of one session or one admission, carried
# only for the dumped lineage's own.
WHOLE = ("schema_version", "state_meta", "runtime_epoch")
POLICY_KEY = "gateway.local_policy.v1:%s"
ADMISSION_KEY = "gateway.admission.result.v1.%s"
PER_SESSION = ("gateway.local_policy.v1:", "gateway.admission.result.v1.")
SESSION_ROWS = (("messages", "session_id"), ("session_model_usage", "session_id"),
                ("session_admissions", "target_session_id"))
INDEX_SUFFIXES = ("_config", "_data", "_docsize", "_idx", "_content")

# THE TABLES A DUMP LEAVES OUT ON PURPOSE, each group with why, so that a table a later release adds is left out by
# no accident: one that is not here is named on the run's error stream ([unknown]). Every table of 0.23.3, 1.0.8,
# 1.1.0 and 1.1.2 is here or in a dump.
LEFT_OUT = (
    # Filled again by the store's own triggers as a restore writes the rows they follow, which is what to ask of a
    # new table first. message_reply_holds is 1.1.2's (read there): the ids of the replies still held back, and with
    # none listed Hermes looks at the messages themselves.
    "sessions_change_journal", "message_rare_rows", "message_reply_holds",
    # About the box's gateway and who reaches it there: its routes and chats, what it still has to deliver, its
    # processes and their locks. A run reaches its session by name, through a gateway of its box's own.
    "gateway_routing", "gateway_heartbeats", "gateway_hygiene_state", "conversation_generations", "compression_locks",
    "session_turn_leases", "delivery_obligations", "telegram_dm_topic_mode", "telegram_dm_topic_bindings",
    # Work under way in this box, by a process or a worktree it has: another box has neither.
    "worker_executions", "worker_receipts", "async_delegations", "resumable_subagents",
    # That a call was sent. Hermes asks it of a call left without a result alone, to say beside it that it may have
    # run (read in 1.1.0); a run that is stopped has its open call answered first (measured).
    "tool_attempts",
)
# The rooms a gateway hosts for other people, many tables of one name: a run hosts none.
LEFT_OUT_FAMILY = "hosted_room"


def enc(v):
    return {"$b64": base64.b64encode(v).decode()} if isinstance(v, bytes) else v


# A COLUMN THE SESSION'S SCRUB WOULD READ AS A CREDENTIAL'S NAME, by the name a dump gives it. The scrub takes out
# whatever stands under a JSON member named exactly `key` (scrub.go's wholeCredentialKeys), and state_meta's `key` is
# what its rows are called, the frozen launch's among them: redacted, none is found again. A secret inside one is
# still taken out by its value and its shape. A test holds this to every column a dump writes.
DUMPED_AS = {"state_meta": {"key": "name"}}


def packed(table, row):
    """row of table as a dump's line holds it."""
    names = DUMPED_AS.get(table, {})
    return {"t": table, "r": {names.get(k, k): enc(v) for k, v in row.items()}}


def unpacked(line):
    """A dump's line read, its row under the store's own column names ([packed]), its values as the dump has them."""
    o = json.loads(line)
    if o.get("t") in DUMPED_AS:
        columns = {name: k for k, name in DUMPED_AS[o["t"]].items()}
        o["r"] = {columns.get(k, k): v for k, v in o["r"].items()}
    return o


def dec(v):
    return base64.b64decode(v["$b64"]) if isinstance(v, dict) and "$b64" in v else v


def continues(parent_end, source, model_config, parent):
    """Whether a child session is its parent's compaction continuation, as 0.23.3's
    lineage.is_compression_child reads it: the parent ended "compression", the child is no tool's, and no
    branch, delegation or reset marker names the parent. A delegated subagent's session names its parent
    too, and is not the conversation the run's notes and transcript come from."""
    try:
        config = json.loads(model_config) if model_config else {}
    except ValueError:
        config = {}
    config = config if isinstance(config, dict) else {}
    markers = {config.get(k) for k in ("_branched_from", "_delegate_from", "_reset_from")}
    return parent_end == "compression" and source != "tool" and parent not in markers


def lineage(db, title):
    """The session titled title with every session a compaction continued it from or in, oldest first. A box
    whose compression.in_place is false has Hermes rotate a session on compaction (measured on 0.23.3): the
    title moves to the child, so the walk starts there and goes back through the sessions it continues."""
    row = db.execute("select id from sessions where title = ? order by started_at limit 1", (title,)).fetchone()
    if row is None:
        return []
    root, seen = row[0], {row[0]}
    while True:
        child = db.execute("select parent_session_id, source, model_config from sessions where id = ?", (root,)).fetchone()
        parent = child[0] if child else None
        end = db.execute("select end_reason from sessions where id = ?", (parent,)).fetchone() if parent else None
        if end is None or parent in seen or not continues(end[0], child[1], child[2], parent):
            break
        root = parent
        seen.add(root)
    ids = [root]
    for sid in ids:
        end = db.execute("select end_reason from sessions where id = ?", (sid,)).fetchone()[0]
        ids.extend(r[0] for r in db.execute("select id, source, model_config from sessions where parent_session_id = ? "
                                            "order by started_at", (sid,))
                   if r[0] not in ids and continues(end, r[1], r[2], sid))
    return ids


def schema(db):
    """The store's statements as a dump lists them, (kind, sql) each: tables first, then indexes, then the rest, each
    in the order the store made them, never sqlite_sequence or a full-text index's own tables, which its triggers
    fill again."""
    virtual = {r[0] for r in db.execute("select name from sqlite_master where type = 'table' and sql like 'CREATE VIRTUAL TABLE%'")}
    return [(kind, sql) for kind, name, sql in db.execute(
        "select type, name, sql from sqlite_master where sql is not null order by "
        "case type when 'table' then 0 when 'index' then 1 else 2 end, rowid")
        if not (name == "sqlite_sequence" or (kind == "table" and any(name == v + s for v in virtual for s in INDEX_SUFFIXES)))]


def dump(db_path, title, policy_path, out_path):
    db = sqlite3.connect("file:%s?mode=ro" % db_path, uri=True)
    db.row_factory = sqlite3.Row
    # ONE SNAPSHOT: a live gateway may write between the reads, and a torn dump restores a turn half settled.
    db.execute("begin")
    ids = lineage(db, title)
    if not ids:
        return "none"
    out = open(out_path, "w", encoding="utf-8")
    put = lambda o: out.write(json.dumps(o, ensure_ascii=False) + "\n")
    for kind, sql in schema(db):
        put({"ddl": sql, "kind": kind})
    rows = lambda q, a=(): [dict(r) for r in db.execute(q, a)]
    marks = ["?"] * len(ids)
    admitted = [r[0] for r in db.execute('select admission_id from session_admissions where target_session_id in (%s)'
                                         % ",".join(marks), ids)]
    own = {POLICY_KEY % sid for sid in ids} | {ADMISSION_KEY % a for a in admitted}
    # NOR A KEY NAMING A SESSION OUTSIDE THE RUN'S TREE, whatever wrote it, judged by its key as PER_SESSION's
    # are: a store holds sessions searched beside the run's own ([search]), and nothing of theirs leaves in its
    # pack, while the run's own delegated sessions are its tree's ([tree]).
    inside = set(tree(db, title))
    others = [r[0] for r in db.execute("select id from sessions") if r[0] not in inside]
    for table in WHOLE:
        for r in rows('select * from "%s"' % table):
            if table == "state_meta" and not carried_key(r["key"], own, others):
                continue
            put(packed(table, r))
    for sid in ids:
        for r in rows("select * from sessions where id = ?", (sid,)):
            put(packed("sessions", r))
        for table, column in SESSION_ROWS:
            for r in rows('select * from "%s" where "%s" = ? order by rowid' % (table, column), (sid,)):
                put(packed(table, r))
        for r in rows("select p.* from system_prompts p join sessions s on p.hash = s.system_prompt_hash where s.id = ?", (sid,)):
            put(packed("system_prompts", r))
    if os.path.isfile(policy_path):
        with open(policy_path, encoding="utf-8") as f:
            put({"crewlet_policy": f.read()})
    out.close()
    return " ".join(["ok"] + unknown(db))


def unknown(db):
    """The names of the store's tables that hold a row, are in no dump and are not left out on purpose ([LEFT_OUT]),
    at most eight, as words a shell can say."""
    names = [t for t in undumped(db) if t not in LEFT_OUT and not t.startswith(LEFT_OUT_FAMILY) and
             db.execute('select exists (select 1 from "%s")' % t.replace('"', '""')).fetchone()[0]]
    return [re.sub(r"[^A-Za-z0-9_]", "?", t)[:64] for t in names[:8]]


def restore(member, db_path, policy_path, title):
    with open(member, encoding="utf-8") as f:
        lines = [unpacked(line) for line in f if line.strip()]
    if os.path.exists(db_path):
        os.remove(db_path)
    db = sqlite3.connect(db_path)
    # In the order the dump lists them, the order its store made them ([schema]), so this one is made as that was.
    for line in lines:
        if "ddl" in line:
            db.execute(line["ddl"])
    policy, stored = None, None
    for line in lines:
        if "t" in line:
            if line["t"] == "sessions" and line["r"].get("title") == title and stored is None:
                stored = line["r"].get("id")
            cols = list(line["r"])
            # Two rows of one name are no store's: the restore fails, and the run starts anew.
            db.execute('insert or %s into "%s" (%s) values (%s)' % (
                "ignore" if line["t"] == "system_prompts" else "abort", line["t"], ",".join('"%s"' % c for c in cols), ",".join("?" * len(cols))),
                [dec(line["r"][c]) for c in cols])
        elif "crewlet_policy" in line:
            policy = line["crewlet_policy"]
    stop_after("restoring")
    db.commit()
    db.close()
    if policy is not None:
        with open(policy_path, "w", encoding="utf-8") as f:
            f.write(policy)
    if not stored:
        return "none"
    return "ok " + stored


def reseat(member, db_path, policy_path, title, held_path):
    """The session titled title that the dump at member holds made the store's at db_path, as [restore] makes one,
    keeping the searched sessions held_path names ([held]) that the store holds and the dump does not: in place
    where the store is of the dump's schema ([schema]) and holds one, so none is taken in again ([reseated]);
    otherwise, or where that fails, a new store built from the dump beside it and moved over it ([swapped]), nothing
    of the old file kept. Answers as restore does, the store untouched where there is no such session."""
    with open(member, encoding="utf-8") as f:
        lines = [unpacked(line) for line in f if line.strip()]
    stored = next((line["r"].get("id") for line in lines
                   if line.get("t") == "sessions" and line["r"].get("title") == title), None)
    if not stored:
        return "none"
    if reseated(db_path, lines, held_path):
        policy = next((line["crewlet_policy"] for line in lines if "crewlet_policy" in line), None)
        if policy is not None:
            with open(policy_path, "w", encoding="utf-8") as f:
                f.write(policy)
        return "ok " + stored
    answer = []

    def restored(built):
        answer.append(restore(member, built, policy_path, title))
        return answer[0].startswith("ok")
    swapped(db_path, db_path + ".restored", restored, discards=True)
    return answer[0]


def reseated(db_path, lines, held_path):
    """Whether the store at db_path, of the schema the dump's lines list, was made to hold their sessions and the
    searched sessions held_path names that it holds and they do not (kept), in one transaction: every other session
    deleted with its rows and the store's bookkeeping, as for a fresh run ([settled]); each kept one holding a
    message whose id the dump's take moved past them ([moved]); the dump's rows inserted; and the store checked to
    hold those sessions alone, its foreign keys held at the commit. Then copied ([scrubbed]). False, the store as it
    was, where it is not of that schema, keeps none, or any of that fails; and where the copy is refused (a reader
    keeps the store's log), the store committed but not copied, so [reseat] builds it again."""
    was = held(held_path)
    if not was or not there(db_path):
        return False
    ids = [line["r"]["id"] for line in lines if line.get("t") == "sessions"]
    db = sqlite3.connect(db_path, isolation_level=None)
    try:
        if not store_has(db, "sessions") or set(schema(db)) != {(line.get("kind"), line["ddl"]) for line in lines if "ddl" in line}:
            return False
        present = {r[0] for r in db.execute("select id from sessions")}
        kept = {i for _, held_ids in was.values() for i in held_ids if i in present} - set(ids)
        if not kept:
            return False
        db.execute("pragma foreign_keys = on")
        db.execute("begin immediate")
        db.execute("pragma defer_foreign_keys = on")
        settled(db, set(), kept, sorted(present - kept))
        moved(db, kept, [line["r"]["id"] for line in lines if line.get("t") == "messages"])
        fts_merged(db)
        for line in lines:
            if "t" in line:
                cols = list(line["r"])
                db.execute('insert or %s into "%s" (%s) values (%s)' % (
                    "ignore" if line["t"] == "system_prompts" else "abort", line["t"], ",".join('"%s"' % c for c in cols),
                    ",".join("?" * len(cols))), [dec(line["r"][c]) for c in cols])
        holds = {r[0] for r in db.execute("select id from sessions")}
        if holds != set(ids) | kept:
            raise sqlite3.IntegrityError("the store holds %s once reseated" % " ".join(sorted(holds ^ (set(ids) | kept))))
        db.execute("commit")
    except sqlite3.Error:
        if db.in_transaction:
            db.execute("rollback")
        return False
    finally:
        db.close()
    try:
        scrubbed(db_path)
    except sqlite3.OperationalError:
        return False
    return True


def moved(db, kept, taken):
    """Each session of kept holding a message whose id is in taken has its messages numbered on past every id the
    store and taken have used ([numbered]), as [adopt] numbers a session's: deleted and inserted again, so Hermes's
    own triggers move their full-text entries. A carried session's ids stay as its dump has them, which its
    admissions' stored results and its own rows name. Answers how many messages moved."""
    db.execute("create temp table if not exists reseat_taken (id integer primary key)")
    db.execute("delete from reseat_taken")
    db.executemany("insert or ignore into reseat_taken (id) values (?)", [(i,) for i in taken])
    marks = ",".join("?" * len(kept))
    clashing = [r[0] for r in db.execute("select distinct m.session_id from reseat_taken t join messages m on m.id = "
                                         "t.id where m.session_id in (%s)" % marks, sorted(kept))]
    base = max(last_message(db), db.execute("select coalesce(max(id), 0) from reseat_taken").fetchone()[0])
    numbers, n = {}, 0
    for sid in clashing:
        cursor = db.execute("select * from messages where session_id = ? order by id", (sid,))
        names, rows = [d[0] for d in cursor.description], cursor.fetchall()
        db.execute("delete from messages where session_id = ?", (sid,))
        rows = [dict(zip(names, row)) for row in rows]
        orders = [row.get("display_order") for row in rows]
        for row in rows:
            numbered(row, numbers, base)
        for row, order in zip(rows, orders):
            if order is not None:
                row["display_order"] = shown_with(order, numbers, row["id"])
            db.execute('insert into messages (%s) values (%s)' % (",".join('"%s"' % c for c in names),
                                                                 ",".join("?" * len(names))), [row[c] for c in names])
        n += len(rows)
    db.execute("drop table reseat_taken")
    return n


def last_message(db):
    """The highest message id the store at db has used: its sequence's, or its highest message's where the sequence
    was never kept."""
    seq = db.execute("select seq from sqlite_sequence where name = 'messages'").fetchone()
    return max(seq[0] if seq else 0, db.execute("select coalesce(max(id), 0) from messages").fetchone()[0])


def numbered(row, numbers, base):
    """The message row given the next id past base and past every one numbers (each id it had: the id it took) has
    numbered, so a store grows by the messages taken in, never by the ids they had: numbered on by those, two
    conversations searching each other compound theirs about ×1.6 a launch, past 64 bits in about 86. Messages are
    numbered as they come, session by session and in id order within each (a dump's lineage, [moved]'s sessions),
    so each session's keep their order; nothing reads a message across sessions by its id. A row holding no
    message_uid is given one on its insert by 0.23.3's own trigger, as Hermes gives every row."""
    old = row["id"]
    if type(old) is not int or old in numbers:
        raise ValueError("a message id that is no integer, or one held twice")
    row["id"] = numbers[old] = base + len(numbers) + 1


def shown_with(order, numbers, own):
    """A message's display order, the id of the earliest message it is shown with (Hermes's
    messages_display_order_insert), as numbers numbered that message ([numbered]), read once the message it names
    is numbered: one naming no message numbered there names the message itself, own, as that trigger does one with
    no earlier peer."""
    return numbers.get(order, own)


# What another session's archive brings a store for Hermes's session_search to find: its sessions, their
# messages and the system prompts they name. Never its usage, admissions or bookkeeping: the gateway acts on
# a pending admission, and the run's own pack carries none of it ([dump]).
SEARCHED_ROWS = ("sessions", "messages", "system_prompts")

# The schema a searched session is taken in under: 0.23.3's, its statements as a dump lists them, named by
# digest ([schema_digest]). Every recorded 0.23.3 dump carries it (testdata/hermes/0.23.3); an archive carrying
# any other is never taken in, and its statements run only where they are these and the store is new.
SEARCHED_SCHEMA = "df504c408d1cda8460d694657864c2427e87be37441655a02f69f38587429412"

# The member a run's archive holds its dump under (internal/sandbox/executor's hermesArchiveMember).
ARCHIVE_MEMBER = "session.jsonl"

# Why an archive handed to be searched is not taken in, as the run's record names it
# (internal/executorkeep's SearchedWhy).
IN_STORE, OTHER_SCHEMA, NOT_TAKEN = "in_store", "other_schema", "not_taken"


def schema_digest(ddl):
    """The digest of a dump's statements, (kind, sql) each: its triggers in the order the dump lists them, every
    other statement in any. A dump lists them in the order its store made them ([schema]), and a store's copy
    ([scrubbed]) makes its full-text tables after every other, as VACUUM does, so the same tables arrive in more
    than one order. Its triggers it copies in theirs, and their order is the order they fire in (SQLite fires a
    table's newest first): two of 0.23.3's on messages both fire on one UPDATE and set display_order differently,
    so triggers in another order are another schema."""
    ddl = [list(statement) for statement in ddl]
    ordered = sorted(s for s in ddl if s[0] != "trigger") + [s for s in ddl if s[0] == "trigger"]
    return hashlib.sha256(json.dumps(ordered, ensure_ascii=False).encode()).hexdigest()


def search(db_path, title, archives, held_path, out_path):
    """The store at db_path made to hold the session titled title's tree ([tree]; none where title is empty, a run
    starting a session of its own) and the sessions of each archive in the directory archives, AND NO OTHER,
    reconciled in place against what held_path says earlier runs took in ([held]): an archive held under the same
    name and digest is kept as it is, unread; one no longer handed, or changed, has its sessions deleted
    ([reconcile]); and only the rest are read and taken in ([adopt]), each read and removed before the next. No id of
    the tree is ever deleted, so a session an earlier run took in and this run continues stays. A session neither
    the tree nor held_path names, an earlier run's own, is deleted in the same transaction, so every fresh run
    starts from a store of its own. A store whose deletes are refused, or whose record this build cannot verify
    ([held]), said as `unremoved WHY`, is built again from the tree's dump as a restore builds one, or removed
    where there is no tree; and a fresh run's store left holding none is removed. A rebuild or a copy an earlier
    run left half done is removed first. out_path gets `taken NAME ID...`, `kept NAME ID...`, `removed NAME` and
    `skipped NAME WHY`, each written as it is decided. Answers `ok N`, N the archives taken in or kept."""
    rebuilt, staged, policy = db_path + ".searched", db_path + ".searched.jsonl", db_path + ".searched.policy"
    for path in (staged, policy):
        if os.path.lexists(path):
            os.remove(path)
    for path in (rebuilt, db_path + ".scrubbed"):
        unbuilt(path)
    handed = {name: os.path.join(archives, name) for name in sorted(os.listdir(archives))}
    digests = {name: file_digest(path) for name, path in handed.items()}
    was = held(held_path)
    own, present = sessions_of(db_path, title)
    if title and not own:
        return "none"
    with open(out_path, "w", encoding="utf-8") as out:
        def say(line):
            out.write(line + "\n")
            out.flush()
        if was is None:
            say("unremoved the record of what the store took in is not one this build reads")
            was = alone(db_path, title, held_path, rebuilt, staged, policy)
            own, present = sessions_of(db_path, title)
        # Every id the tree holds is the run's own, whoever took it in first.
        was = {name: (digest, [i for i in ids if i not in own]) for name, (digest, ids) in was.items()}
        # A session neither the tree nor the record names is an earlier run's own: deleted with the rest.
        keep, drop = {}, sorted(present - own - {i for _, ids in was.values() for i in ids})
        for name, (digest, ids) in was.items():
            if ids and digests.get(name) == digest and set(ids) <= present:
                keep[name] = (digest, ids)
            else:
                gone = [i for i in ids if i in present]
                drop.extend(gone)
                if gone and (name not in handed or digests.get(name) != digest):
                    say("removed %s" % name)
        if present and not title and not keep:
            # A fresh run keeping none of them starts with no store: nothing to delete in place.
            keep = alone(db_path, title, held_path, rebuilt, staged, policy)
        elif present:
            try:
                reconcile(db_path, own, {i for _, ids in keep.values() for i in ids}, sorted(drop))
            except sqlite3.Error as err:
                say("unremoved %s" % " ".join(str(err).split()))
                keep = alone(db_path, title, held_path, rebuilt, staged, policy)
        put_held(held_path, keep)
        taken = 0
        for name, path in handed.items():
            try:
                if name in keep:
                    say("kept %s %s" % (name, " ".join(keep[name][1])))
                    taken += 1
                    continue
                why, ids = adopt(path, db_path, lambda ids, name=name: put_held(
                    held_path, dict(keep, **{name: (digests.get(name), ids)})))
            finally:
                if os.path.lexists(path):
                    os.remove(path)
            if why is None:
                keep[name] = (digests.get(name), ids)
            say(("skipped %s %s" % (name, why)) if why else ("taken %s %s" % (name, " ".join(ids))))
            taken += why is None
        put_held(held_path, keep)
    if not title and not keep:
        # A fresh run's store holding none of the seat's sessions holds nothing: it starts with none.
        alone(db_path, title, held_path, rebuilt, staged, policy)
    return "ok %d" % taken


def alone(db_path, title, held_path, rebuilt, staged, policy):
    """The store at db_path made to hold title's tree alone, built again from its dump as a restore builds one, or
    removed where there is no tree, held_path then naming nothing: no session of it is left to keep, so nothing of
    the old file is, even where a reader keeps its log ([swapped]'s discards)."""
    put_held(held_path, {})
    if title:
        if not swapped(db_path, rebuilt, lambda built: dump(db_path, title, policy, staged) != "none" and
                       restore(staged, built, policy, title).startswith("ok"), discards=True):
            raise RuntimeError("the session %s could not be kept alone in its store" % title)
        for path in (staged, policy):
            if os.path.exists(path):
                os.remove(path)
    else:
        for path in (db_path, db_path + "-wal", db_path + "-shm", db_path + "-journal"):
            if os.path.lexists(path):
                os.remove(path)
    return {}


def sessions_of(db_path, title):
    """(own, present): the ids of the session titled title's tree ([tree]; none where title is empty) and of every
    session the store at db_path holds; none where there is no store."""
    own, present = set(), set()
    if there(db_path):
        with sqlite3.connect(db_path) as db:
            if store_has(db, "sessions"):
                own = set(tree(db, title)) if title else set()
                present = {r[0] for r in db.execute("select id from sessions")}
        db.close()
    return own, present


def store_has(db, table):
    return db.execute("select 1 from sqlite_master where type = 'table' and name = ?", (table,)).fetchone() is not None


def file_digest(path):
    """The SHA-256 of the regular file at path, None where it is not one or cannot be read: [adopt] then names
    it not taken."""
    digest = hashlib.sha256()
    try:
        if not there(path):
            return None
        with open(path, "rb") as f:
            for chunk in iter(lambda: f.read(1 << 20), b""):
                digest.update(chunk)
    except (Unread, OSError):
        return None
    return digest.hexdigest()


# The version of the record [held] reads and [put_held] writes: a build that changes what it holds moves it, and
# a record of any other, or of none, is one this build cannot verify, so the store is built again ([search]).
HELD_VERSION = 1


def held(held_path):
    """What earlier runs in this box took into its store ([search]): each archive's name, the digest of the archive
    it was taken from, and the ids of the sessions it brought. Nothing where there is no record; None where there is
    one this build cannot verify: unreadable, of another version than [HELD_VERSION], or an entry malformed."""
    try:
        if not there(held_path):
            return {}
        with open(held_path, encoding="utf-8") as f:
            record = json.load(f)
        if not isinstance(record, dict) or record.get("version") != HELD_VERSION:
            return None
        entries = {}
        for e in record["archives"]:
            if not (isinstance(e["name"], str) and isinstance(e["digest"], str) and isinstance(e["ids"], list) and
                    all(isinstance(i, str) for i in e["ids"])):
                return None
            entries[e["name"]] = (e["digest"], e["ids"])
        return entries
    except (Unread, OSError, ValueError, AttributeError, TypeError, KeyError):
        return None


def put_held(held_path, entries):
    """held_path written whole, in place of what it held, so a run killed while writing it leaves the old one."""
    put(held_path, json.dumps({"version": HELD_VERSION, "archives": [
        {"name": n, "digest": d, "ids": ids} for n, (d, ids) in sorted(entries.items())]}).encode())


def archived_lines(archive):
    """The lines of the dump the gzipped tar at archive holds as ARCHIVE_MEMBER, read as they are needed, never
    unpacked: a regular file of that name alone, so no link or other entry is followed. Each is a JSON object, or
    the read fails (ValueError)."""
    if not there(archive):
        raise Unread("%s is not there" % archive)
    with tarfile.open(archive, "r|gz") as tar:
        for entry in tar:
            if entry.name != ARCHIVE_MEMBER:
                continue
            if not entry.isreg():
                raise Unread("%s's %s is not a regular file" % (archive, ARCHIVE_MEMBER))
            for line in tar.extractfile(entry):
                if line.strip():
                    row = json.loads(line.decode("utf-8"))
                    if not isinstance(row, dict) or ("r" in row and not isinstance(row["r"], dict)):
                        raise ValueError("a line that is no object")
                    yield row
            return
    raise Unread("%s holds no %s" % (archive, ARCHIVE_MEMBER))


def adopt(archive, db_path, before_commit):
    """(why, ids): the sessions of the archive at archive taken into the store at db_path beside those it holds,
    one line at a time, under 0.23.3's schema ([SEARCHED_SCHEMA]), the store built from it where there is none.
    Only the archive's own rows: a session whose parent is none or one of its own taken before it (a dump lists
    a lineage oldest first), those sessions' messages and the system prompts they name ([SEARCHED_ROWS]), each
    naming only its table's columns, never its bookkeeping. Its messages are numbered on past every id the store
    has used ([numbered]), so the full-text index's triggers file each under its new id. why is
    None and ids the sessions taken where it was, before_commit(ids) called first, so what [held] says never
    misses a session the store holds; else IN_STORE where a session of it, by id or title, is there already,
    OTHER_SCHEMA, or NOT_TAKEN where it cannot be read or the store refuses a row, the store as it was (a new
    one removed)."""
    db = sqlite3.connect(db_path)
    fresh = db.execute("select 1 from sqlite_master where name = 'sessions'").fetchone() is None
    ddl, ids, hashes, numbers, later, base, why = [], [], set(), {}, [], None, None
    try:
        for line in archived_lines(archive):
            if "ddl" in line:
                if base is not None:
                    raise ValueError("a statement after the rows")
                ddl.append([line.get("kind"), line["ddl"]])
                continue
            if "t" not in line:
                continue
            if base is None:
                if schema_digest(ddl) != SEARCHED_SCHEMA:
                    why = OTHER_SCHEMA
                    break
                if fresh:
                    # In their order, as [restore] runs them.
                    for kind, statement in ddl:
                        db.execute(statement)
                base = last_message(db)
                # A row's keys are written into its insert as column names, so each must be one of its table's.
                columns = {t: {c[1] for c in db.execute('pragma table_info("%s")' % t)} for t in SEARCHED_ROWS}
            table = line["t"]
            if table not in SEARCHED_ROWS:
                continue
            if not set(line["r"]) <= columns[table]:
                raise ValueError("a column outside %s" % table)
            row = {k: dec(v) for k, v in line["r"].items()}
            if table == "sessions":
                if row.get("parent_session_id") is not None and row["parent_session_id"] not in ids:
                    continue
                if db.execute("select 1 from sessions where id = ? or title = ?", (row["id"], row.get("title"))).fetchone():
                    why = IN_STORE
                    break
                ids.append(row["id"])
                hashes.add(row.get("system_prompt_hash"))
            elif table == "messages":
                if row.get("session_id") not in ids:
                    continue
                order = row.get("display_order")
                numbered(row, numbers, base)
                if order is not None:
                    # One naming a later message, which 0.23.3's triggers never write, is read again once all are.
                    row["display_order"] = shown_with(order, numbers, row["id"])
                    if order not in numbers:
                        later.append((row["id"], order))
            elif row.get("hash") not in hashes:
                continue
            cols = list(row)
            db.execute('insert or %s into "%s" (%s) values (%s)' % (
                "ignore" if table == "system_prompts" else "abort", table, ",".join('"%s"' % c for c in cols),
                ",".join("?" * len(cols))), [row[c] for c in cols])
        for new, order in later if why is None else ():
            if order in numbers:
                db.execute("update messages set display_order = ? where id = ?", (numbers[order], new))
        if why is None and not ids:
            why = NOT_TAKEN
    except (Unread, OSError, tarfile.TarError, EOFError, ValueError, sqlite3.Error, KeyError, TypeError):
        why = NOT_TAKEN
    if why is None:
        before_commit(ids)
        db.commit()
        db.close()
        return None, ids
    db.rollback()
    db.close()
    # A store this archive was to make leaves nothing half built: its schema is not rolled back.
    for path in (db_path, db_path + "-wal", db_path + "-shm", db_path + "-journal") if fresh else ():
        if os.path.lexists(path):
            os.remove(path)
    return why, []


def reconcile(db_path, own, kept, drop):
    """The store at db_path left holding the sessions own and kept alone, as a store built again from own's dump and
    kept's archives holds them ([alone], [adopt]), in one transaction, foreign keys held ([settled]); then, where a
    session was deleted, copied into a new file in its place ([scrubbed]). A refused delete, or a store found
    otherwise after it, makes none, and the error is raised."""
    db = sqlite3.connect(db_path, isolation_level=None)
    try:
        db.execute("pragma foreign_keys = on")
        db.execute("begin immediate")
        settled(db, own, kept, drop)
        if drop:
            fts_merged(db)
        db.execute("commit")
    except sqlite3.Error:
        if db.in_transaction:
            db.execute("rollback")
        raise
    finally:
        db.close()
    if drop:
        scrubbed(db_path)


def settled(db, own, kept, drop):
    """In db's open transaction: the sessions drop deleted with every row naming one ([forgotten]); of every table a
    dump carries no row of ([bookkept]), the rows naming no session of own, its whole bookkeeping where own is empty;
    and of state_meta, the usage and the admissions, what a dump of own leaves out ([carried_key]). Then checked by
    counts: the store holds the sessions own and kept alone, no table holds a row those deletes leave out, no
    column a session is named in names one of drop ([naming]), and no foreign key is broken; otherwise
    IntegrityError, naming what was found."""
    own, kept = set(own), set(kept)
    others = {r[0] for r in db.execute("select id from sessions")} - own
    forgotten(db, drop)
    marks = ",".join("?" * len(own))
    admitted = [r[0] for r in db.execute("select admission_id from session_admissions where target_session_id in "
                                         "(%s)" % marks, sorted(own))]
    own_keys = {POLICY_KEY % i for i in own} | {ADMISSION_KEY % a for a in admitted}
    tables = bookkept(db, own)
    for table, keep, args in tables:
        db.execute('delete from "%s" where not %s' % (table, keep), args)
    for table, column in SESSION_ROWS[1:]:
        db.execute('delete from "%s" where "%s" not in (%s)' % (table, column, marks), sorted(own))
    if own:
        db.executemany("delete from state_meta where key = ?", [(k,) for (k,) in db.execute(
            "select key from state_meta").fetchall() if not carried_key(k, own_keys, others)])
    else:
        for table in WHOLE:
            db.execute('delete from "%s"' % table)
    left = naming(db, drop)
    if left:
        raise sqlite3.IntegrityError("%s.%s still names %s after its delete" % left)
    holds = {r[0] for r in db.execute("select id from sessions")}
    if holds != own | kept:
        raise sqlite3.IntegrityError("the store holds the sessions %s and lacks %s" % (
            " ".join(sorted(holds - own - kept)) or "it should", " ".join(sorted(own | kept - holds)) or "none"))
    counts = [(t, db.execute('select count(*) from "%s" where not %s' % (t, keep), args).fetchone()[0])
              for t, keep, args in tables]
    counts += [(t, db.execute('select count(*) from "%s" where "%s" not in (%s)' % (t, c, marks), sorted(own)).fetchone()[0])
               for t, c in SESSION_ROWS[1:]]
    counts += [("state_meta", sum(not carried_key(k, own_keys, others) for (k,) in db.execute("select key from state_meta")))]
    counts += [(t, db.execute('select count(*) from "%s"' % t).fetchone()[0]) for t in WHOLE if not own]
    for table, n in counts:
        if n:
            raise sqlite3.IntegrityError("%s keeps %d rows a store built again holds none of" % (table, n))
    for table in [t for t, _, _ in tables] + list(WHOLE) + ["sessions", "system_prompts"] + [t for t, _ in SESSION_ROWS[1:]]:
        broken = db.execute('pragma foreign_key_check("%s")' % table).fetchone()
        if broken:
            raise sqlite3.IntegrityError("%s rowid %s names a %s row the store does not hold" % broken[:3])


def forgotten(db, ids):
    """In db's open transaction: the sessions ids deleted with every row 0.23.3 keys by one (measured: the rows a run
    writes, testdata/hermes/0.23.3/searched/measured.txt): their admissions and workers first, which its runtime
    ledger's guard refuses a session's delete beside; state_meta's keys naming one, an admission or a worker; their
    routes; their messages, which Hermes's own triggers take out of the full-text indexes ([FTS_INDEXES], each
    merged to its live rows after, [fts_merged]), before their sessions, which the trigram index's trigger reads;
    their usage; and the system prompts no session left names."""
    marks = ",".join("?" * len(ids))
    hashes = [r[0] for r in db.execute("select distinct system_prompt_hash from sessions where id in (%s) and "
                                        "system_prompt_hash is not null" % marks, ids)]
    admitted = [r[0] for r in db.execute("select admission_id from session_admissions where target_session_id "
                                         "in (%s)" % marks, ids)]
    workers = [r[0] for r in db.execute("select execution_id from worker_executions where session_id in (%s)"
                                        % marks, ids)]
    named = list(ids) + admitted + workers
    db.executemany("delete from worker_receipts where execution_id = ?", [(w,) for w in workers])
    db.execute("delete from worker_executions where session_id in (%s)" % marks, ids)
    db.execute("delete from session_admissions where target_session_id in (%s)" % marks, ids)
    db.executemany("delete from state_meta where instr(key, ?) > 0", [(n,) for n in named])
    # Routed by the session its entry names, as 0.23.3's retire_routes reads it; malformed, it names none.
    db.execute("delete from gateway_routing where case when json_valid(entry_json) then "
               "json_extract(entry_json, '$.session_id') end in (%s)" % marks, ids)
    db.execute("delete from messages where session_id in (%s)" % marks, ids)
    db.execute("delete from session_model_usage where session_id in (%s)" % marks, ids)
    db.execute("delete from sessions where id in (%s)" % marks, ids)
    db.execute("delete from system_prompts where hash not in (select system_prompt_hash from sessions where "
               "system_prompt_hash is not null)")


def carried_key(key, own_keys, others):
    """Whether a dump of the tree whose own per-session keys are own_keys carries state_meta's key: not one of
    PER_SESSION's of another session or admission, nor one naming a session of others, whatever wrote it ([dump])."""
    return not ((key.startswith(PER_SESSION) and key not in own_keys) or any(o in key for o in others))


def undumped(db):
    """The store's tables a dump carries no row of, in the order it made them, never a full-text index's own."""
    virtual = {r[0] for r in db.execute("select name from sqlite_master where type = 'table' and sql like "
                                        "'CREATE VIRTUAL TABLE%'")}
    carried = set(WHOLE) | {"sessions", "system_prompts"} | {t for t, _ in SESSION_ROWS}
    return [r[0] for r in db.execute("select name from sqlite_master where type = 'table' and name not like "
                                     "'sqlite_%' order by rowid")
            if r[0] not in carried and r[0] not in virtual and
            not any(r[0] == v + suffix for v in virtual for suffix in INDEX_SUFFIXES)]


def bookkept(db, own):
    """(table, condition, args) for each table of the store a dump carries no row of ([dump]; never a full-text
    index's own), a table referencing another such first: the condition a row meets where a column [SESSION_COLUMN]
    tells names a session of own, or a foreign key names a row of such a table that meets it. None does where own is
    empty."""
    tables = undumped(db)
    keys = {t: [(f[2], f[3], f[4]) for f in db.execute('pragma foreign_key_list("%s")' % t) if f[2] in tables]
            for t in tables}

    def condition(table, seen):
        if table in seen:
            raise sqlite3.IntegrityError("%s's foreign keys name it again" % table)
        conds, args = [], []
        for column in (c[1] for c in db.execute('pragma table_info("%s")' % table)):
            if SESSION_COLUMN.search(column):
                conds.extend('coalesce(instr("%s", ?) > 0, 0)' % column for _ in own)
                args.extend(sorted(own))
        for parent, column, to in keys[table]:
            to = to or next(c[1] for c in db.execute('pragma table_info("%s")' % parent) if c[5])
            sub, sub_args = condition(parent, seen | {table})
            conds.append('coalesce("%s" in (select "%s" from "%s" where %s), 0)' % (column, to, parent, sub))
            args.extend(sub_args)
        return "(%s)" % (" or ".join(conds) or "0"), args

    ordered = []
    while len(ordered) < len(tables):
        ready = [t for t in tables if t not in ordered and
                 all(c in ordered for c in tables if c != t and any(p == t for p, _, _ in keys[c]))]
        if not ready:
            raise sqlite3.IntegrityError("the store's foreign keys among %s go round" % " ".join(sorted(set(tables) - set(ordered))))
        ordered.extend(ready)
    return [(t,) + condition(t, frozenset()) for t in ordered]


# Hermes's two full-text indexes over messages. FTS5 deletes a row by adding a tombstone beside the segment that
# holds its words, which keeps them until a merge; 'optimize' merges an index into one segment of its live rows.
# Its 'secure-delete' would take them out row by row instead, at a cost growing faster than the rows deleted:
# hours for a session at SessionPlainMaxBytes, where optimize's grows with the index once (measured.txt).
FTS_INDEXES = ("messages_fts", "messages_fts_trigram")


def fts_merged(db):
    for index in FTS_INDEXES:
        db.execute("insert into %s(%s) values ('optimize')" % (index, index))


def scrubbed(db_path):
    """The store at db_path copied into a new file in its place, holding only its live rows ([swapped]): a page or a
    cell's space freed and not overwritten keeps the bytes it held, and Hermes's own SQLite frees without
    overwriting (secure_delete off, measured: searched/measured.txt), so its merges of the full-text indexes and its
    rewrites of a row leave copies of words no row holds."""
    def copied(built):
        db = sqlite3.connect(db_path)
        try:
            db.execute("vacuum into ?", (built,))
        finally:
            db.close()
        return True
    swapped(db_path, db_path + ".scrubbed", copied)


def swapped(db_path, built, build, discards=False):
    """Whether build(built) made a new store that then took the store's place at db_path, in an order a stop at any
    step leaves one whole store there, the old or the new: the old one's write-ahead log checkpointed into its file
    and emptied, or the swap refused ([checkpointed]), as a log removed while it holds a commit loses it; the new
    one built and synced; the emptied log and its index removed, so none is read against the new file; the new one
    renamed over the old, and the directory synced so the rename outlives a power cut. A build answering false
    leaves the store as it was. discards: the old store's rows are not wanted (a store built again), so a log a
    reader keeps does not refuse the swap, and a stop before the rename may leave the old store short of that log's
    commits, a store the next launch reconciles as any. No other process writes the store meanwhile: the launch
    runs the carry before Hermes starts, its gateway stopped (endgw), as a commit made past the checkpoint would go
    to the file the rename unlinks."""
    unbuilt(built)
    if os.path.lexists(db_path):
        try:
            checkpointed(db_path)
        except sqlite3.OperationalError:
            if not discards:
                raise
    stop_after("checkpointed")
    if not build(built):
        unbuilt(built)
        return False
    synced(built)
    stop_after("built")
    for path in (db_path + "-wal", db_path + "-shm"):
        if os.path.lexists(path):
            os.remove(path)
    stop_after("unlogged")
    os.replace(built, db_path)
    synced(os.path.dirname(os.path.abspath(db_path)))
    stop_after("renamed")
    return True


def unbuilt(built):
    """The file of a store begun at built, a build stopped or refused, removed."""
    # Its file alone: SQLite deletes a journal it finds beside a file of no pages rather than play it back.
    if os.path.lexists(built):
        os.remove(built)


def checkpointed(db_path):
    """The store at db_path's write-ahead log copied into its file and truncated; OperationalError where a reader
    keeps any of its frames, the store as it was."""
    db = sqlite3.connect(db_path)
    try:
        busy, logged, moved = db.execute("pragma wal_checkpoint(TRUNCATE)").fetchone()
    finally:
        db.close()
    if busy or logged != moved:
        raise sqlite3.OperationalError("the store's write-ahead log could not be emptied into it (%d of %d frames, "
                                       "busy %d): another process reads it" % (moved, logged, busy))


def synced(path):
    fd = os.open(path, os.O_RDONLY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


# Exit status of a stop a test asks for (stop_after).
STOPPED = 86


def stop_after(step):
    # A test's stand-in for a crash once a swap's step is done, or inside a restore's build before its commit
    # (TestAStopAtAnyStepOfAHermesStoreSwapLeavesOneWholeStore).
    if os.environ.get("HCARRY_STOP_AFTER") == step:
        os._exit(STOPPED)


# A column holding a session's id or key by its name: what a row naming a session is told by, wherever no foreign
# key on the column already refuses a deleted session.
SESSION_COLUMN = re.compile(r"session|chat_id|conversation_id")


def naming(db, ids):
    """The first (table, column, id) of the store's tables whose row still names one of ids in a column
    [SESSION_COLUMN] tells; None where none does. A row [settled] keeps for naming a session of the tree that also
    names a deleted one (a delegation of the run's from a searched session) so refuses the delete, and the store is
    built again rather than keep it."""
    tables = [r[0] for r in db.execute("select name from sqlite_master where type = 'table' and name not like "
                                       "'sqlite_%' and sql not like 'CREATE VIRTUAL TABLE%'")]
    for table in tables:
        keyed = {r[3] for r in db.execute('pragma foreign_key_list("%s")' % table)}
        for column in (r[1] for r in db.execute('pragma table_info("%s")' % table)):
            if not SESSION_COLUMN.search(column) or column in keyed:
                continue
            for i in ids:
                if db.execute('select 1 from "%s" where instr("%s", ?) > 0 limit 1' % (table, column), (i,)).fetchone():
                    return table, column, i
    return None


# What 0.23.3's own retirement drops of a settled admission's stored result, its copies of the turn's
# transcript (persistence/sqlite/conversation/_store/retirement.py, _compact_result), leaving `messages` empty.
RESULT_TRANSCRIPT = ("messages", "last_reasoning", "tools", "_turn_user_row")


def stored_result(value):
    """An admission's stored result as 0.23.3's terminal.load_result reads it, without the envelope a row
    stores its closing reply once by ({"_stored": {"v": 1, "reply_ref": i}}, i a message of the result's,
    whose words final_response holds); None where it does not read so."""
    try:
        v = json.loads(value) if isinstance(value, str) else None
    except ValueError:
        return None
    if not isinstance(v, dict) or not isinstance(v.get("result"), dict):
        return None
    env, messages = v.pop("_stored", None), v["result"].get("messages")
    if env is None:
        return v
    if not isinstance(env, dict) or set(env) != {"v", "reply_ref"} or env["v"] != 1 or not isinstance(messages, list):
        return None
    ref = env["reply_ref"]
    if type(ref) is not int or not 0 <= ref < len(messages) or not isinstance(messages[ref], dict):
        return None
    return v


def slimmed(line, row):
    """line, a settled admission's stored result, slimmed as 0.23.3's retirement slims it and written back as
    the measured trim wrote it; line itself where its value does not read as a result, or the slim cannot be
    written as text (a lone surrogate the value escaped)."""
    v = stored_result(row["r"]["value"])
    if v is None:
        return line
    v["result"] = dict({k: x for k, x in v["result"].items() if k not in RESULT_TRANSCRIPT}, messages=[])
    row["r"]["value"] = json.dumps(v, sort_keys=True, separators=(",", ":"), ensure_ascii=False)
    out = json.dumps(row, ensure_ascii=False) + "\n"
    try:
        out.encode("utf-8")
    except UnicodeEncodeError:
        return line
    return out


def trim(src, dst):
    """The dump at src as a resume of it loads it, into dst (measured on 0.23.3: a resume of the trimmed dump
    sent the requests a resume of the whole one did). Left out: each session's inactive message rows below its
    newest active compaction summary, the compaction's archive and the originals of the tail it wrote again,
    which a resume never loads; an inactive row above it, one an undo left, stays, so the restored ids go on
    where they did. Each settled admission's stored result is slimmed as Hermes's own retirement slims one;
    every other line is kept as it is. "none", dst unwritten, where no row is left out. Read a line at a time,
    twice, the summaries first, so the dump is never held whole."""
    newest, settled, inactive = {}, set(), []
    with open(src, encoding="utf-8", newline="") as f:
        for line in f:
            o = json.loads(line)
            r = o.get("r") or {}
            if o.get("t") == "messages":
                if r["active"] == 1 and r["_compressed_summary"] == 1:
                    newest[r["session_id"]] = max(newest.get(r["session_id"], 0), r["id"])
                elif r["active"] == 0:
                    inactive.append((r["session_id"], r["id"]))
            elif o.get("t") == "session_admissions" and r["status"] == "terminal":
                settled.add(ADMISSION_KEY % r["admission_id"])
    if not any(i < newest.get(sid, 0) for sid, i in inactive):
        return "none"
    with open(src, encoding="utf-8", newline="") as f, open(dst, "w", encoding="utf-8", newline="") as out:
        for line in f:
            o = json.loads(line)
            r = o.get("r") or {}
            if o.get("t") == "messages" and r["active"] == 0 and r["id"] < newest.get(r["session_id"], 0):
                continue
            out.write(slimmed(line, o) if o.get("t") == "state_meta" and r[DUMPED_AS["state_meta"]["key"]] in settled else line)
    return "ok"


SYSTEM_ENV = "HERMES_EPHEMERAL_SYSTEM_PROMPT"


def renew(db_path, title, system_path):
    """Hermes freezes a session's client environment, the standing instructions among it, in its local
    policy (state_meta) as it creates the session, and a resume keeps it; the run's own are written there
    before the resume, with the gateway stopped. A policy that holds no such environment is of a shape not
    written here: nothing is, and "none" is the answer."""
    try:
        with open(system_path, encoding="utf-8") as f:
            # As the launch's $(cat) reads it, trailing newlines dropped.
            system = f.read().rstrip("\n")
    except FileNotFoundError:
        system = ""
    db = sqlite3.connect(db_path)
    renewed = 0
    for sid in lineage(db, title):
        row = db.execute("select value from state_meta where key = ?", (POLICY_KEY % sid,)).fetchone()
        if row is None:
            continue
        local = json.loads(row[0])
        policy = local.get("policy")
        if not isinstance(policy, dict) or not isinstance(policy.get("client_env_json"), str):
            return "none"
        env = json.loads(policy["client_env_json"])
        if system:
            env[SYSTEM_ENV] = system
        else:
            env.pop(SYSTEM_ENV, None)
        # Written back as Hermes writes both (measured on 0.23.3): the environment spaced with non-ASCII
        # escaped, the whole compact with it raw, each with its keys sorted.
        policy["client_env_json"] = json.dumps(env, sort_keys=True)
        local["policy"] = policy
        db.execute("update state_meta set value = ? where key = ?",
                   (json.dumps(local, sort_keys=True, separators=(",", ":"), ensure_ascii=False), POLICY_KEY % sid))
        renewed += 1
    db.commit()
    return "ok" if renewed else "none"


class Unread(Exception):
    """A record that is there and cannot be read: its requests are unknown, never none."""


def there(path):
    """Whether the record at path is there: a plain file, judged before any open, since one of a pipe waits for a
    writer. Unread where something else stands at it, or where its absence cannot be told."""
    try:
        mode = os.lstat(path).st_mode
    except FileNotFoundError:
        return False
    except OSError as err:
        raise Unread("%s: %s" % (path, err.strerror))
    if not stat.S_ISREG(mode):
        raise Unread("%s is not a regular file" % path)
    if not os.access(path, os.R_OK):
        raise Unread("%s: permission denied" % path)
    return True


def store(db_path):
    """The session store at db_path open to read, None for none. The files SQLite opens beside it by itself, its
    write-ahead log, that log's index and a rollback journal, are judged as it is. Never opened immutable, which
    would open none of them: a live store's newest rows stand in the log alone."""
    if not there(db_path):
        return None
    for beside in ("-wal", "-shm", "-journal"):
        there(db_path + beside)
    return sqlite3.connect("file:%s?mode=ro" % db_path, uri=True)


def top(db_path):
    """The newest message id in the store: a launch's own rows are those above it."""
    db = store(db_path)
    if db is None:
        return "ok 0"
    if db.execute("select 1 from sqlite_master where type = 'table' and name = 'messages'").fetchone() is None:
        return "ok 0"
    return "ok %d" % (db.execute("select coalesce(max(id), 0) from messages").fetchone()[0])


def tree(db, title):
    """The session titled title's lineage with every session descending from it by parent_session_id, whatever
    the kind: 0.23.3 writes a delegated subagent's turns to a child session of its delegator in the same store
    (tools/delegate_tool_child_run.py: source "subagent", _delegate_from naming the parent), and that child's
    own compaction continuations and delegates descend from it in turn."""
    ids = lineage(db, title)
    seen = set(ids)
    for sid in ids:
        for (child,) in db.execute("select id from sessions where parent_session_id = ? order by started_at", (sid,)):
            if child not in seen:
                seen.add(child)
                ids.append(child)
    return ids


def requests(db_path, title, after):
    """The run's agent steps: the model responses the store holds for the run's session tree ([tree]) past message
    id after, its assistant rows but the notes Hermes writes as one (an interrupt's, a failed turn's), which carry a
    display_kind or display_metadata no response carries (measured on 0.23.3: a capped run's summary row included),
    each response once by its message_uid. An in-place compaction writes the messages it keeps again under new ids
    with the same message_uid (measured: session-compacted.jsonl holds 12 such rows for its 9 responses, as many
    as its session_model_usage calls), so a uid already held at or before after is an earlier launch's response
    and counts not at all. A request an end cuts off before its answer leaves no row (measured). Never an auxiliary
    call (a compression's summary, a title), which is spend. `unread` and why where the store is there and cannot
    be read: a count without it would be short."""
    try:
        return "ok %d" % loop_requests(db_path, title, after)
    except (Unread, OSError, sqlite3.Error) as err:
        return "unread %s" % " ".join(str(err).split())


def loop_requests(db_path, title, after):
    """The store's part of [requests]."""
    db = store(db_path)
    if db is None:
        return 0
    if db.execute("select 1 from sqlite_master where type = 'table' and name = 'messages'").fetchone() is None:
        return 0
    db.execute("begin")
    ids = tree(db, title)
    if not ids:
        return 0
    tree_ids = ",".join("?" * len(ids))
    return db.execute("select count(distinct coalesce(message_uid, 'row ' || id)) from messages where session_id "
                      "in (%s) and id > ? and role = 'assistant' and display_kind is null and display_metadata is "
                      "null and (message_uid is null or message_uid not in (select message_uid from messages where "
                      "session_id in (%s) and id <= ? and message_uid is not null))" % (tree_ids, tree_ids),
                      ids + [int(after)] + ids + [int(after)]).fetchone()[0]


def spent(db_path, title):
    """What the store has booked for the run's session tree ([tree]), its subagents' and side calls included, as
    CALLS,INPUT,OUTPUT,CACHE_READ,CACHE_WRITE: Hermes adds each response to session_model_usage itself, its input
    without the cached part. What a launch adds to it is what the run spent, whatever its plugin heard. `unread` and
    why where the store is there and cannot be read."""
    try:
        db = store(db_path)
        if db is None or not store_has(db, "sessions"):
            return "ok 0,0,0,0,0"
        db.execute("begin")
        ids = tree(db, title)
        return "ok %d,%d,%d,%d,%d" % db.execute(
            "select coalesce(sum(api_call_count), 0), coalesce(sum(input_tokens), 0), coalesce(sum(output_tokens), 0), "
            "coalesce(sum(cache_read_tokens), 0), coalesce(sum(cache_write_tokens), 0) from session_model_usage "
            "where session_id in (%s)" % ",".join("?" * len(ids)), ids).fetchone()
    except (Unread, OSError, sqlite3.Error) as err:
        return "unread %s" % " ".join(str(err).split())


def configured_model(model):
    """A model section's default model; a bare string names it alone, as Hermes reads it."""
    return (model.get("default") if isinstance(model, dict) else model) or ""


def same_provider(kept, now, box):
    """Whether kept, the provider of the route a session froze, is the one now is on, a launch's route as Hermes resolves
    it for box. AN ENDPOINT OF BOX'S OWN resolves to `custom` whatever it is called and is frozen by its name, with
    `custom:` before it or without by the release, so it is the same where Hermes finds one entry by both names. A name
    Hermes has a provider of its own for is compared as it stands."""
    if now.get("provider") == kept:
        return True
    from hermes_cli.auth import is_runtime_provider_routable
    from hermes_cli.runtime_provider import _get_named_custom_provider
    if now.get("provider") != "custom" or is_runtime_provider_routable(str(kept).strip().lower().removeprefix("custom:")):
        return False
    entry, asked = (_get_named_custom_provider(str(name), config=box, resolve_credentials=False)
                    for name in (kept, now.get("requested_provider") or ""))
    return entry is not None and entry == asked


def route(db_path, title, model, staged_path):
    """Hermes keeps a session on the route it froze as it created it (its gateway_runtime's provider and base
    URL, written before the first request answers), whatever the box's configuration says at a resume
    (measured on 0.23.3: a resume under another provider and base URL still calls the frozen one), so a
    continued session would keep a route its entry no longer names. A resume is right only on the route Hermes
    resolves for this launch now, as session.create resolved the frozen one: -m's words through
    resolve_launch_route (anthropic:m names anthropic whatever the box configures), then
    hermes_cli.runtime_provider (measured equal to the frozen route for -m anthropic:m on a box configured for
    openrouter, for a named provider and for one found from a key), an endpoint of the box's own by its name
    ([same_provider]). The model: a run naming one has it compared with its kept launch, since -m's words are not the
    frozen form (openrouter:m freezes m); a run naming none, the configured default against the frozen
    configuration's, each over DEFAULT_CONFIG as Hermes's loader reads them (a gateway worker reads its frozen
    configuration so). moved where any differs, none where no route was frozen. The box's own managed scope is read;
    the run's overlay sets no model key. `ok` is followed by what `--provider` says for this run under the overlay at
    STAGED ([Calls]), if anything: Hermes refuses a resume that says another one than the launch before it did."""
    os.environ.pop("HERMES_MANAGED_DIR", None)
    db = sqlite3.connect("file:%s?mode=ro" % db_path, uri=True)
    ids = lineage(db, title)
    row = db.execute("select model_config from sessions where id = ?", (ids[-1],)).fetchone() if ids else None
    frozen = (json.loads(row[0] or "{}") or {}).get("gateway_runtime") if row else None
    if not isinstance(frozen, dict) or not frozen.get("provider"):
        return "none"
    from gateway.session_local_route import resolve_launch_route
    from hermes_cli.config import DEFAULT_CONFIG, _deep_merge, load_config
    from hermes_cli.runtime_provider import resolve_runtime_provider
    with as_the_run_reads():
        box = load_config()
        launch = resolve_launch_route({"model": model}, box) if model else {}
        now = resolve_runtime_provider(requested=launch.get("provider") or None, explicit_api_key=launch.get("api_key"),
                                       explicit_base_url=launch.get("base_url"), target_model=launch.get("model"))
    with open(staged_path, encoding="utf-8") as f:
        own = json.load(f).get(SIGN_INS) or {}
    calls = Calls(own, box, model)
    policy = db.execute("select value from state_meta where key = ?", (POLICY_KEY % ids[0],)).fetchone()
    config = json.loads(json.loads(policy[0]).get("policy", {}).get("config_json") or "{}") if policy else {}
    same = ((stands_for(frozen["provider"], now, calls, own, box, config)
             if calls.id(now.get("provider") or "") in calls.models else same_provider(frozen["provider"], now, box)) and
            (now.get("base_url") or "").rstrip("/") == (frozen.get("base_url") or "").rstrip("/"))
    if same and not model:
        config = _deep_merge(copy.deepcopy(DEFAULT_CONFIG), config)
        same = configured_model(box.get("model")) == configured_model(config.get("model"))
    return ("ok " + calls.say).strip() if same else "moved"


# 0.23.3's gateway answers `hermes chat -c` with gateway/session_local_recovery.local_history, sent whole in one
# frame (tui_gateway/transport.py: json.dumps, ensure_ascii=False) that the client takes up to 8 MiB
# (hermes_cli/gateway_client.py, connect_gateway's max_size): every live row of the session's tip, which nothing
# drops, then the newest compaction-archived rows that fit what the live rows leave of RESUME_HISTORY_BYTES.
RESUME_HISTORY_BYTES = 3 * 1024 * 1024
# What a row of that answer carries that no column holds (the born-durable marker, a row snapshot's 64-digit
# digest, a tool call's uid resolved at read time, `archived`, each key's separators), allowed per counted row.
ROW_KEYS_ALLOWANCE = 256


def live(db_path, title, limit):
    """Whether the history a resume of the session titled title answers with fits in limit bytes: `ok N`, else
    `over N`, N its bytes as the frame carries them (JSON, UTF-8). Counted by Hermes's own local_history functions
    over its store opened as `hermes sessions` opens it to read ([answered]), the answer's own bytes (measured on
    0.23.3, #2396, escapes and multi-byte text included); where that cannot be opened, from the store's columns
    ([stored]), which errs high. Either way never less than the answer: none counted under the limit is past it."""
    db = sqlite3.connect("file:%s?mode=ro" % db_path, uri=True)
    ids = lineage(db, title)
    if not ids:
        return "none"
    size = answered(db_path, ids[-1])
    if size is None:
        size = stored(db, ids)
    return "%s %d" % ("ok" if size <= int(limit) else "over", size)


def answered(db_path, tip):
    """The bytes of the rows local_history answers for the session whose physical transcript is tip (the
    lineage's newest; the gateway's authority only names it), built as local_history builds them: None where
    Hermes's reader or functions cannot be had, and the run's own read of them does not fall back."""
    from contextlib import ExitStack
    handles = ExitStack()
    try:
        from gateway.session_local_recovery import _live_rows, _merge_live_in_stored_order, display_rows
        from persistence_assembly import open_persistence_reader
        store = handles.enter_context(open_persistence_reader(Path(db_path)))
        store.ready()
    except Exception:
        handles.close()
        return None
    with handles:
        _, display, truncated = display_rows(store, tip)
        rows = [{**{k: v for k, v in row.items() if k != "_row_id"}, "row_id": row["_row_id"]}
                for row in _merge_live_in_stored_order(display, _live_rows(store, tip))]
        if truncated and rows:
            rows[0]["archived_truncated"] = True
        return len(json.dumps(rows, ensure_ascii=False).encode("utf-8", "surrogatepass"))


def stored(db, ids):
    """The answer's bytes from the store's columns: the tip's active rows, and the lineage's other rows up to
    RESUME_HISTORY_BYTES (the archive's whole budget, which Hermes counts with non-ASCII escaped, so never fewer
    bytes than it sends), each row every column it holds, as JSON in UTF-8, and ROW_KEYS_ALLOWANCE. That is every
    column an answer's row is made of and some it is not (session_id, token_count, active, compacted,
    display_identity, display_order), so it errs high."""
    db.text_factory = lambda b: b.decode("utf-8", "replace")
    tip = ids[-1]

    def counted(cursor):
        names = [d[0] for d in cursor.description]
        return sum(ROW_KEYS_ALLOWANCE + len(json.dumps({n: enc(v) for n, v in zip(names, row) if v is not None},
                                                       ensure_ascii=False).encode("utf-8")) for row in cursor)
    marks = ",".join("?" * len(ids))
    live_rows = counted(db.execute("select * from messages where session_id = ? and active = 1", (tip,)))
    archived = counted(db.execute("select * from messages where session_id in (%s) and not (session_id = ? and "
                                  "active = 1)" % marks, ids + [tip]))
    return live_rows + min(archived, RESUME_HISTORY_BYTES)


def merged(under, over):
    """over's keys over under's, per leaf as Hermes merges a managed scope: a mapping key by key, any
    other value (a list among them) whole."""
    out = dict(under)
    for k, v in over.items():
        out[k] = merged(out[k], v) if isinstance(v, dict) and isinstance(out.get(k), dict) else v
    return out


def put(path, data):
    """data at path, mode 0600 (the run's overlay holds the bridge's token), moved into place whole; no
    file where data is None."""
    if data is None:
        if os.path.lexists(path):
            os.remove(path)
        return
    with open(os.open(path + ".next", os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600), "wb") as f:
        f.write(data)
    os.replace(path + ".next", path)


# Where the run's Hermes home is one of its own, the home it is linked from (hermeshome.go's `hhown`).
OWN_HOME = "CREWLET_HERMES_OWN_HOME"


def home_file(path):
    """path, a configuration file of the run's Hermes home, as a refusal names it: with the linked home's file where it
    is a copy of one, where a person changes what every later run reads."""
    linked = os.environ.get(OWN_HOME)
    source = os.path.join(linked, "config.yaml") if linked else ""
    return "%s (a copy of %s)" % (path, source) if source and os.path.exists(source) else str(path)


def toolset_names(value):
    """A configuration value's names, read as Hermes reads one (parse_config_string_list): a list, one name, or the
    list `hermes config set` writes as a string."""
    if isinstance(value, str):
        try:
            value = ast.literal_eval(value.strip()) if value.strip().startswith("[") else [value]
        except (ValueError, SyntaxError):
            value = [value]
    return [str(v) for v in value] if isinstance(value, (list, tuple)) else []


def config_as_written(path):
    """The box's config.yaml at path as its file has it, {} for none, by either of Hermes's two readers of it: a release
    may move one, and the box's runs start all the same ([plugon])."""
    try:
        from hermes_cli.config import read_user_config_raw
    except ImportError:
        from hermes_yaml import safe_load
        try:
            with open(path, encoding="utf-8") as f:
                return safe_load(f.read()) or {}
        except FileNotFoundError:
            return {}
    return read_user_config_raw(Path(path))


def linked_toolsets(managed):
    """The toolsets the linked home's config.yaml disables, which stay off in a run's own home whatever is set in its
    copy; none in a home in the box, or where managed, the machine's scope, states the list, which Hermes reads in
    place of a home's."""
    linked, agent = os.environ.get(OWN_HOME), managed.get("agent")
    if not linked or (isinstance(agent, dict) and "disabled_toolsets" in agent):
        return []
    try:
        agent = config_as_written(os.path.join(linked, "config.yaml")).get("agent")
    except Exception:
        return []  # a file Hermes cannot read, which the guard refuses by name
    return toolset_names(agent.get("disabled_toolsets")) if isinstance(agent, dict) else []


def held_at(config, *keys):
    """config's own value at keys, or MISSING."""
    for key in keys:
        config = config.get(key, MISSING) if isinstance(config, dict) else MISSING
    return config


def covered(off, on):
    """Those of off, toolsets off, whose every tool one of on brings, taken off the list with it as `hermes tools enable
    web` takes `search` (_save_platform_tools), judged by Hermes's own word for an entry's tools; none where a release
    moved that, and the run's record names what stays off."""
    try:
        from hermes_cli.tools_config import _disabled_entry_tools as tools
        brought = {tool for name in on for tool in tools(name)}
        return {name for name in off if tools(name) and set(tools(name)) <= brought}
    except Exception:
        return set()


def last_word(kept_path, run, managed, linked):
    """What a save of Hermes's dropped from the run home's config.yaml, to be stated again: the toolsets off, its
    tools.tool_search.enabled or MISSING, and a sentence for the run's record, empty where nothing was.

    HERMES DROPS EVERY KEY THE RUN'S OVERLAY PINS from what it saves (_strip_managed_keys_for_save; read in 0.23.3 to
    1.0.8), so the first `hermes mcp add` takes the home's own agent.disabled_toolsets with it, and no other place takes a
    run's toolsets off for sure. So what the file says is kept at kept_path at every launch, an empty list too, and holds
    once the key is gone, but for a toolset a platform's platform_toolsets names now and did not then, and what it covers
    ([covered]): `hermes tools enable` put it there. So does any `hermes tools` command run without the overlay, for every
    toolset at once, which the file cannot tell apart: the sentence names what went on. A key taken out by hand reads as a
    save's: the sentence says how to switch a toolset on. Nothing is stated
    where managed, the machine's scope, states the key itself, or for one of linked, off already ([linked_toolsets])."""
    path = os.path.join(os.environ["HERMES_HOME"], "config.yaml")
    try:
        home = config_as_written(path)
    except Exception:
        return [], MISSING, ""  # a file Hermes cannot read, which the guard refuses by name
    try:
        with open(kept_path, encoding="utf-8") as f:
            kept = json.load(f)
    except (OSError, ValueError):
        kept = {}
    platforms = held_at(home, "platform_toolsets")
    named = {str(p): sorted(set(toolset_names(v))) for p, v in (platforms if isinstance(platforms, dict) else {}).items()}
    off, search = held_at(home, "agent", "disabled_toolsets"), held_at(home, "tools", "tool_search", "enabled")
    back, risen, sought = [], [], MISSING
    if off is MISSING:
        was = toolset_names(held_at(kept, "off"))
        on = {n for p, names in named.items() for n in names if n not in toolset_names(held_at(kept, "platforms", p))}
        on |= covered(was, on) if on else set()
        off = [n for n in was if n not in on]
        if held_at(managed, "agent", "disabled_toolsets") is MISSING:
            back = [n for n in off if n not in linked]
            still = linked + toolset_names(held_at(run, "agent", "disabled_toolsets"))
            risen = [n for n in was if n in on and n not in still]
    if search is MISSING:
        search = held_at(kept, "search")
        if all(held_at(scope, "tools", "tool_search", "enabled") is MISSING for scope in (run, managed)):
            sought = search
    word = {"off": toolset_names(off), "platforms": named}
    if search is not MISSING:
        word["search"] = search
    put(kept_path, json.dumps(word, default=str).encode())
    said = []
    if back:
        said.append("agent.disabled_toolsets, so %s stay%s off (to switch one on for good, write that list there without "
                    "it, [] where none is left)" % (", ".join(back), "" if len(back) > 1 else "s"))
    if sought is not MISSING:
        said.append("tools.tool_search.enabled, which stays %s (write it there to change it)" % json.dumps(sought, default=str))
    said = ["%s no longer holds, as a save of Hermes Agent's leaves it, %s" % (home_file(path), " and ".join(said))] if said else []
    if risen:
        said.append("%s went on since the box's last run, by a `hermes tools` command or by hand (to keep one off, write it "
                    "into agent.disabled_toolsets in %s)" % (", ".join(risen), home_file(path)))
    return back, sought, "; ".join(said)


# NO_PROXY's entries as Hermes splits them (agent/proxy_bypass.no_proxy_entries), and the characters a host,
# a host:port, a CIDR or a wildcard entry is made of: anything else is no host, and could not be written to a
# .env unquoted.
NO_PROXY_SPLIT = re.compile(r"[\s,]+")
NO_PROXY_ENTRY = re.compile(r"^[A-Za-z0-9.*:/_%\[\]-]+$")
NO_PROXY_LINE = re.compile(rb"^\s*(export\s+)?(NO_PROXY|no_proxy)\s*=")


def no_proxy(home_dir, box_env, hosts):
    """The one NO_PROXY list both spellings hold for the run: the process's (both spellings), the home's .env's
    and the box's managed .env's, each in that order, then hosts, the run's own routes; duplicates dropped, and
    hosts moved after the person's entries where the wrapper had appended them already."""
    from agent.secret_scope import load_env_file
    own = [h for h in hosts.split(",") if h]
    layers = [os.environ, load_env_file(Path(home_dir, ".env"))] + ([load_env_file(box_env)] if box_env else [])
    entries = [e for env in layers for key in ("NO_PROXY", "no_proxy")
               for e in NO_PROXY_SPLIT.split(env.get(key) or "")]
    out = []
    for e in [e for e in entries if e not in own] + own:
        if e and NO_PROXY_ENTRY.match(e) and e not in out:
            out.append(e)
    return ",".join(out)


def platforms_off(config, effective):
    """config, the run's managed scope, with every chat platform and listener Hermes knows off: a run's own gateway
    connects to no chat platform. A stated `enabled: false` wins over what the environment enables. Each is stated
    under platforms, and where the box's effective configuration has a block of a shape Hermes reads after that one
    (gateway.<name>, <name>). The names are Hermes's own and its plugins', never a list kept here, and never only those
    a file configures, since the environment alone enables one (read in its code).
    The commands a run's model starts keep this scope: `hermes gateway restart` typed there is no refused command, and
    the gateway it starts connects none either (read)."""
    from gateway.config import Platform
    from gateway.platform_registry import platform_registry
    from hermes_cli.plugins import discover_plugins
    discover_plugins()  # a person's plugin may bring a platform
    config = copy.deepcopy(config)

    def blocks(*path):
        at = effective
        for key in path:
            at = at.get(key) if isinstance(at, dict) else None
        return {str(k) for k, v in at.items() if isinstance(v, dict)} if isinstance(at, dict) else set()

    def off(*path):
        at = config
        for key in path:
            if not isinstance(at.get(key), dict):
                at[key] = {}
            at = at[key]
        at["enabled"] = False

    names = {p.value for p in Platform} | set(platform_registry.registered_names())
    for name in sorted(names | blocks("platforms") | blocks("gateway", "platforms")):
        if name == Platform.LOCAL.value:
            continue
        off("platforms", name)
        if name in names and name in blocks("gateway"):
            off("gateway", name)
        if name in names and name in blocks():
            off(name)
    return config


# What a Hermes needs to find its home and its programs, which switches no platform on.
NOT_A_SWITCH = ("HERMES_HOME", "HERMES_MANAGED_DIR", "HOME", "PATH")


def connects():
    """The chat platforms and listeners the run's gateway would connect, by Hermes's own loader under the run's
    settings, or none. Each is given with the settings it comes from: a file and its key, or a variable by its name and
    where it is set, NEVER A VALUE, which may be a token."""
    from gateway.config import Platform, load_gateway_config
    from hermes_cli.env_loader import load_hermes_dotenv
    os.environ.pop("CREWLET_HERMES_PLUGIN", None)  # a plugin Hermes loads while answering registers nothing
    home_dir = os.environ["HERMES_HOME"]
    load_hermes_dotenv(hermes_home=home_dir, load_external_secrets=False)
    given = dict(os.environ)

    def on(without=()):
        os.environ.clear()
        os.environ.update((k, v) for k, v in given.items() if k not in without)
        return {p.value for p, c in load_gateway_config().platforms.items() if c.enabled and p != Platform.LOCAL}

    def needed(name, names, gone):
        """Those of names, the fewest, that name goes off without, gone being what it does without already."""
        if name in on(gone | set(names)):
            gone.update(names)
            return []
        if len(names) == 1:
            return names
        half = len(names) // 2
        return needed(name, names[:half], gone) + needed(name, names[half:], gone)

    left = sorted(on())
    if not left:
        return "none"
    from pathlib import Path
    from agent.secret_scope import load_env_file
    layers, box_dir = box_layers()
    env_files = [str(d / ".env") for d in (box_dir, Path(home_dir)) if d is not None]  # the one Hermes loads last first

    def settings(name):
        for file, doc in layers:
            for path in (("platforms", name), ("gateway", "platforms", name), ("gateway", name), (name,)):
                block = doc
                for key in path:
                    block = block.get(key) if isinstance(block, dict) else None
                if isinstance(block, dict) and block.get("enabled") is not False:
                    yield "%s in %s" % (".".join(path + (("enabled",) if "enabled" in block else ())), file)
        for var in needed(name, sorted(set(given) - set(NOT_A_SWITCH)), set()):
            yield "%s in %s" % (var, next((f for f in env_files if var in load_env_file(Path(f))), "the run's environment"))

    said = ["%s (%s)" % (name, ", ".join(settings(name)) or "by no file or variable") for name in left]
    return "connects " + ", ".join(said).replace("\n", " ")


# The staged overlay's key for the leaves of Crewlet's own servers (hermesconfig.go's hermesOwnLeavesKey).
OWN_LEAVES = "crewlet_own_leaves"

# The staged overlay's key for the providers the run's entry signs in to (hermesconfig.go's hermesSignInsKey), and how
# Hermes spells an endpoint's address, its key, its key's variable and the command that prints one.
SIGN_INS = "crewlet_sign_ins"
ADDRESSES, KEYS, KEY_NAMES = ("base_url", "baseUrl", "url", "api"), ("api_key", "apiKey"), ("api_key_env", "keyEnv", "apiKeyEnv")
KEY_COMMANDS = ("key_cmd",)  # a command that prints a key
# What says how an address is called and is no setting of the run's own there (the profile's `with_address`). Nor is
# apiMode here: Hermes reads it only where an entry has no api_mode, and the run's has one.
WITH_ADDRESS = ("extra_headers", "extra_body", "session_affinity_header", "sessionAffinityHeader", "ssl_ca_cert", "ssl_verify")


class Untaken(Exception):
    """What of the box's configuration the run can't be given as it stands: the run ends, saying this."""


def own_named(provider, listed):
    """The endpoint a person's `custom_providers`, listed, names after a provider Hermes knows, None without one: whole,
    no reference in it resolved, and over that what Hermes itself makes of it for `providers`, whose entries it reads in
    fewer spellings and, of two addresses, by another order. A command that prints a key has no effect in
    `custom_providers`, and gets none here."""
    for entry in listed if isinstance(listed, list) else ():
        if isinstance(entry, dict) and str(entry.get("name")).strip().lower() == provider:
            try:
                from hermes_cli.config_providers import _custom_provider_entry_to_provider_config
            except ImportError as gone:
                raise Untaken("the endpoint config.yaml calls %s under custom_providers can't be kept as it is beside the "
                              "run's own provider of that name on this Hermes Agent; give it another name" % provider) from gone
            read = _custom_provider_entry_to_provider_config(dict(entry))
            if read:
                return {**entry, **read, **{k: "" for k in KEY_COMMANDS if k in entry}}
    return None


def provider_ids():
    """Every other name Hermes knows a provider by, from its own table and its plugins', to that provider's id."""
    from hermes_cli.auth import _plugin_aliases
    return {str(name).strip().lower(): str(of).strip().lower() for name, of in _plugin_aliases().items()}


@contextlib.contextmanager
def as_the_run_reads():
    """The environment as the run's own Hermes has it: over this process's the home's .env, and under both its .op.env, by
    Hermes's own loader. ONLY FOR WHAT IS ASKED WITHIN IT: a variable the home's files set is a person's, so nothing else
    of a launch may find it in the environment, where it would pass for the launch's."""
    from hermes_cli.env_loader import load_hermes_dotenv
    before = dict(os.environ)
    try:
        load_hermes_dotenv(hermes_home=os.environ["HERMES_HOME"], load_external_secrets=False)
        yield
    finally:
        os.environ.clear()
        os.environ.update(before)


def called(box, model):
    """Whom a run of model calls in box, AS HERMES DECIDES IT WITHOUT A SETTING OF THE RUN'S: its provider by the name it
    goes by, what `--provider` says of it, and the model as that one is asked for it. A model written with a provider, or
    an alias of box's, chooses it, and nothing is said beside that. Else it is the one config.yaml names, or the
    environment, the home's .env in it ([as_the_run_reads]), or, `auto` or none, the one Hermes finds from the keys and
    addresses it has: only then is it asked, and its answer said by name, since from 1.0 on it takes `--provider auto`
    for none said."""
    from hermes_cli.model_switch import resolve_startup_model_route
    section = box.get("model")
    named = str((section.get("provider") if isinstance(section, dict) else None) or box.get("provider")
                or os.environ.get("HERMES_INFERENCE_PROVIDER") or "").strip()
    named = "" if named.lower() == "auto" else named
    if model:
        chosen = resolve_startup_model_route(model, current_provider=named.lower(), user_providers=box.get("providers"),
                                             custom_providers=box.get("custom_providers"), alias_config=box)
        if chosen is not None and chosen.provider:
            return chosen.provider, "", chosen.model
    if not named:
        from hermes_cli.runtime_provider import resolve_runtime_provider
        named = resolve_runtime_provider(target_model=model or None)["provider"]
    default = configured_model(section)
    return named, named, model or (default if isinstance(default, str) else "")


def named_beside(box):
    """Every provider box's configuration names for something beside the run's own model, a helper, a fallback, a
    subagent or whatever else calls one, by the names they go by."""
    out = set()

    def walk(value):
        for k, v in value.items() if isinstance(value, dict) else enumerate(value) if isinstance(value, list) else ():
            if k == "provider" and isinstance(v, str):
                out.add(v.strip().lower())
            walk(v)
    walk([v for k, v in box.items() if k not in ("model", "provider", "providers", "custom_providers")])
    return out


def own_ones(box):
    """Whether box's configuration gives something beside the run's own model an address or a key of its own."""
    def walk(value):
        rows = value.items() if isinstance(value, dict) else enumerate(value) if isinstance(value, list) else ()
        return any(k in ADDRESSES + KEYS + KEY_NAMES + KEY_COMMANDS + ("key_env",) and isinstance(v, str) and v.strip()
                   or walk(v) for k, v in rows)
    return walk([box.get(part) for part in CALLS_A_MODEL if part != "model"] + [box.get("providers"), box.get("custom_providers")])


def other_names(provider, ids, box):
    """Each other name of provider's by ids ([provider_ids]), but one an endpoint of box's own goes by, by its key or by
    what it is shown as: that stays the person's."""
    from hermes_cli.runtime_provider import _get_named_custom_provider
    names = {name for name, of in ids.items() if of == provider}
    return sorted(n for n in names - {provider} if _get_named_custom_provider(n, config=box, resolve_credentials=False) is None)


def spelled(name, held):
    """The entries of held, a box's `providers`, whose key is name in any case."""
    return {str(n): e for n, e in held.items() if str(n).strip().lower() == name and isinstance(e, dict)}


# The parts of Hermes's settings whose models a run's own requests go to: its own, its fallbacks', its helpers' and its
# subagents'. A speech or picture model is asked for no cache.
CALLS_A_MODEL = ("model", "fallback_model", "fallback_providers", "auxiliary", "delegation")


class Calls:
    """What of own, the providers the run's entry signs in to, a run of model calls in box: `models`, each provider that
    the run or a part beside it calls, to the models the run states of it, the run's own and a subagent's; `say`, what
    `--provider` says; and `why`, what this Hermes Agent didn't say, if anything.
    THE RUN'S OWN PROVIDER IS SAID WHERE THE ENTRY IS THERE FOR ANOTHER PART ALONE: an entry by a provider's name is one a
    model written with that name goes to. Where it isn't known whom the run calls, nothing is stated, and the run ends
    if something in box has an address or a key of its own ([own_ones]).
    A NAME OF THE PROVIDER'S WRITTEN `custom:` IS AN ENDPOINT OF A PERSON'S, and where none of that name has an address,
    a run so named ends here, and a helper or a fallback so named counts as one at the provider."""

    def __init__(self, own, box, model):
        self.models, self.say, self.why, self.ids = {}, "", "", {}
        if not own:
            return
        try:
            from hermes_cli.config import load_config
            self.ids = provider_ids()
            with as_the_run_reads():
                box = load_config()  # A reference in it to a variable of the home's .env too.
                to, say, asked = called(box, model)
        except Exception as failure:
            traceback.print_exc()
            if own_ones(box):
                raise Untaken("this Hermes Agent doesn't say which provider the run calls (%s); set model.provider in its "
                              "config.yaml" % because(failure)) from failure
            self.why = "this Hermes Agent doesn't say which provider the run calls (%s), so the run states no address of " \
                       "its own there" % because(failure)
            return
        if self.gone(to, own, box):
            raise Untaken("the run is to call %s, by model.provider in config.yaml or HERMES_INFERENCE_PROVIDER, and no "
                          "endpoint of that name has an address there; write one with a key of its own under "
                          "custom_providers, or name another provider" % str(to).strip().lower())
        beside, sub = {self.id(name) for name in named_beside(box)}, box.get("delegation")
        beside |= {self.gone(name, own, box) for name in named_beside({k: v for k, v in box.items() if k != "delegation"})}
        sub = sub if isinstance(sub, dict) else {}
        for provider in own:
            here = self.id(to) == provider
            if not here and provider not in beside:
                continue
            head, _, rest = asked.partition("/")
            names = [model, asked, rest if self.id(head) == provider else ""] if here else []
            if self.id(sub.get("provider") or to) == provider:
                names.append(sub.get("model"))
            self.models[provider] = list(dict.fromkeys(n for n in names if isinstance(n, str) and n))
            self.say = self.say if here else say

    def id(self, name):
        name = str(name).strip().lower()
        return self.ids.get(name, name)

    def gone(self, name, own, box):
        """The provider of own that name, written `custom:`, is one of the names of, where Hermes finds no endpoint of
        box's by it; empty for any other."""
        head, _, rest = str(name).strip().lower().partition(":")
        if head != "custom" or self.id(rest) not in own:
            return ""
        from hermes_cli.runtime_provider import _get_named_custom_provider
        found = _get_named_custom_provider("custom:" + rest, config=box, resolve_credentials=False)
        return self.id(rest) if found is None else ""


def keeps_cache(provider, entry, model):
    """Whether this Hermes keeps a prompt's cache for model where it calls provider itself at entry's address: by its own
    decision, for a run without the entry. One that can't be asked keeps it, as it does there for all but one model
    whose vendor keeps its own (read in 0.23.6 and 1.1.0)."""
    try:
        from agent.agent_runtime_helpers import anthropic_prompt_cache_policy
        blank = types.SimpleNamespace(provider="", base_url="", api_mode="", model="", _cache_disabled=False)
        return bool(anthropic_prompt_cache_policy(blank, provider=provider, base_url=os.path.expandvars(entry["base_url"]),
                                                  api_mode=entry["api_mode"], model=model)[0])
    except Exception:
        return True


def says_cache(models, name):
    """Whether models, what an entry of the box's says of its models, a mapping or a list, says it of the cache of name."""
    rows = models.items() if isinstance(models, dict) else [(r.get("id") or r.get("name"), r) for r in models or ()
                                                            if isinstance(r, dict)] if isinstance(models, list) else ()
    return any(n == name and isinstance(r, dict) and isinstance(r.get("prompt_caching"), bool) for n, r in rows)


def say_caches(out, at, held, provider, entry, names):
    """Has out, the run's `providers`, say of each of names, the models, whether its prompt's cache is kept at entry's
    address ([keeps_cache]), but where the box says it at one of at, the entries that have that address. Hermes takes it
    from whichever entry has the address, so it is said where the box says nothing of its models: AS A LIST, WHICH A
    SAVE OF HERMES'S LEAVES OUT WHOLE, where it finds no key with a dot in it, as a model's name may have."""
    if entry.get("api_mode") != "anthropic_messages":  # the one API whose cache a request asks for
        return
    theirs = {n: (held.get(n) or {}).get("models") for n in at}
    rows = [{"id": m, "prompt_caching": keeps_cache(provider, entry, m)} for m in names
            if not any(says_cache(models, m) for models in theirs.values())]
    free = [n for n in at if not theirs[n]]
    if rows and not free:  # an entry of its own then
        free = [provider + "-models"]
        out[free[0]] = dict(entry)
    for n in free if rows else ():
        out[n]["models"] = rows


def beside(entry, here):
    """What entry, the run's, puts over here, the box's settings of that provider, beside itself: its key in the place of
    each one held there, and nothing in the place of what goes with another address."""
    return {**{k: "${%s}" % entry["key_env"] for k in KEYS if k in here},
            **{k: entry["key_env"] for k in KEY_NAMES if k in here},
            **{k: "" for k in KEY_COMMANDS + WITH_ADDRESS if k in here}, **({"enabled": True} if "enabled" in here else {})}


def stands_for(kept, now, calls, own, box, config):
    """Whether kept, the provider of a frozen route, is the run's own entry, one of own, where the launch's route, now, is
    on that: Hermes freezes a call by an entry as `custom:` and the name it is under, or as the provider, by its release.
    ONLY WHERE HERMES FINDS NOTHING OF THE BOX'S BY ANY NAME OF THE PROVIDER'S, which would be frozen alike: neither in
    box nor in config, what the session was created with and keeps, where the entry is told by its key's variable."""
    provider = calls.id(now["provider"])
    if calls.id(str(kept).strip().lower().removeprefix("custom:")) != provider:
        return False
    from hermes_cli.runtime_provider import _get_named_custom_provider
    was = config.get("providers")
    was = {n: e for n, e in was.items() if isinstance(e, dict) and e.get("key_env") != own[provider]["key_env"]} \
        if isinstance(was, dict) else {}
    return not any(_get_named_custom_provider("custom:" + name, config=held, resolve_credentials=False)
                   for name in {provider, *(n for n, of in calls.ids.items() if of == provider)}
                   for held in (box, {**config, "providers": was}))


def sign_ins(own, calls, box, listed):
    """`providers` as the run states it: each of own, the providers its entry signs in to, that calls has, [Calls], but for
    one that box gives an address there, which is the box's, key and address. A key box holds there with none is the machine's, a person's file
    having had its own commented out: for the run its own stands in that one's place, EACH KEY BESIDE ITS OWN ADDRESS.
    AN ENDPOINT OF THE PERSON'S OF THE SAME NAME ([own_named]) STAYS THEIRS: Hermes looks under `providers` first and
    takes the first with an address, so theirs is stated there too, ahead of the run's, and what they set for the
    provider itself keeps its spelling, the run's going under another. UNDER EACH OTHER NAME OF THE PROVIDER'S the entry
    is stated as well ([other_names]): Hermes looks for the very name a run asks for."""
    held, out, at = box.get("providers"), {}, {}
    held = held if isinstance(held, dict) else {}
    own = {provider: entry for provider, entry in own.items() if provider in calls.models}
    for provider, entry in own.items():
        theirs = spelled(provider, held)
        if any(e.get(k) for e in theirs.values() for k in ADDRESSES):
            continue
        named = own_named(provider, listed)
        if named:
            out["custom:" + provider] = named
        for name in theirs or [provider]:
            keys = beside(entry, theirs.get(name) or {})
            if not (named and theirs):
                out[name] = {**entry, **keys}
                at.setdefault(provider, []).append(name)
            elif keys:
                out[name] = keys
        if named and theirs:
            name = next(n for n in (provider.title(), provider.upper(), provider) if n not in theirs)
            out[name] = dict(entry)
            at.setdefault(provider, []).append(name)
    for provider, entry in own.items():
        for name in other_names(provider, calls.ids, box):
            for n, here in (spelled(name, held) or {name: {}}).items():
                out[n] = {**entry, **beside(entry, here)}
                at.setdefault(provider, []).append(n)
        if provider in at:
            say_caches(out, at[provider], held, provider, entry, calls.models[provider])
    return out


def stated(run, box):
    """The staged overlay run as this box's Hermes is given it: a leaf under OWN_LEAVES is stated on its server only
    where the entry of that very name in box, the box's whole configuration as Hermes merges it without the run's
    managed scope, holds that key, whatever its value. What the overlay installs and what `servers` holds Hermes to
    are both this, so neither can state a leaf the other does not."""
    run = dict(run)
    leaves, held = run.pop(OWN_LEAVES, None) or {}, box.get("mcp_servers")
    for name, own in leaves.items():
        theirs = held.get(name) if isinstance(held, dict) else None
        if isinstance(theirs, dict):
            run["mcp_servers"] = {**run["mcp_servers"],
                                  name: {**run["mcp_servers"][name], **{k: v for k, v in own.items() if k in theirs}}}
    return run


# The settings of the run's own a save of Hermes's leaves emptied in a person's config.yaml, by their section.
SAVED = ("mcp_servers", "providers")


def hollow(value):
    """Whether value is a mapping that says nothing: an entry a save took every key out of."""
    return isinstance(value, dict) and all(hollow(v) for v in value.values())


def owed(run, stated_path):
    """Takes out of the home's config.yaml each entry of SAVED that run, the overlay's keys, states and the file holds
    empty, what a run before this one or beside it left there, and keeps at stated_path which of them it holds none of
    now: what [tidy] may take out again. So whichever run on one file ends last leaves it clean. Answers why one stays,
    or nothing."""
    named = {section: list(run.get(section) or {}) for section in SAVED}
    why = untold(named)
    home = config_as_written(os.path.join(os.environ["HERMES_HOME"], "config.yaml"))
    put(stated_path, json.dumps({section: [name for name in names if held_at(home, section, name) is MISSING]
                                 for section, names in named.items()}).encode())
    return why


def without(text, gone):
    """text, a config.yaml, without the lines of each entry gone names by section, and of the section where that leaves
    nothing in it, as Hermes's own YAML editor places them."""
    from hermes_yaml import roundtrip_yaml
    doc, lines, out = roundtrip_yaml().load(text), text.split("\n"), set()
    for section, names in gone.items():
        for name in names:
            row, col = doc[section].lc.key(name)
            out.add(row)
            for row in range(row + 1, len(lines)):
                held = lines[row].lstrip()
                if not held or held.startswith("#") or len(lines[row]) - len(held) <= col:
                    break
                out.add(row)
        if len(names) == len(doc[section]):
            out.add(doc.lc.key(section)[0])
    return "\n".join(line for row, line in enumerate(lines) if row not in out)


def untold(named):
    """Takes the entries named, by section, that say nothing out of the home's config.yaml, and a section with nothing
    else in it; answers why one stays, or nothing. THE FILE BEFORE AND AFTER, READ BY HERMES'S OWN YAML READER, DIFFER
    BY THOSE ENTRIES ALONE, or nothing is written ([plugon])."""
    path = os.path.join(os.environ["HERMES_HOME"], "config.yaml")
    try:
        with open(path, encoding="utf-8", newline="") as f:  # its line ends as they are
            text = f.read()
    except FileNotFoundError:
        return ""
    from hermes_yaml import safe_load
    from utils import atomic_write_text
    config = safe_load(text)
    gone = {section: [n for n in names if hollow(held_at(config, section, n))] for section, names in named.items()}
    gone = {section: names for section, names in gone.items() if names}
    if not gone:
        return ""
    left = {}
    for key, value in config.items():
        rest = {k: v for k, v in value.items() if k not in gone[key]} if key in gone else value
        if key not in gone or rest:
            left[key] = rest
    edited = without(text, gone)
    if repr(safe_load(edited) or {}) != repr(left):
        return "%s keeps what a save of Hermes Agent's left empty there (remove %s)" % (
            home_file(path), ", ".join("%s.%s" % (section, name) for section in gone for name in gone[section]))
    atomic_write_text(Path(path), edited, preserve_mode=True, create_mode=0o600)
    return ""


def tidy(stated_path):
    """Takes out of the home's config.yaml what a save of Hermes's left of the run's own settings, once it has ended: A
    SAVE WRITES THE WHOLE CONFIGURATION LESS EACH KEY THE OVERLAY PINS (_strip_managed_keys_for_save; read in 0.23.3 to
    1.1.1), so an entry the overlay alone states stays there emptied. One that said something at the launch stays
    ([owed]), and so does one that does now."""
    with open(stated_path, encoding="utf-8") as f:
        why = untold(json.load(f))
    return "short " + why if why else "ok"


def overlay(staged_path, managed_dir, hosts, kept_path, stated_path, model, said_path):
    """The run's HERMES_MANAGED_DIR hides the box's own managed scope (Hermes's default, /etc/hermes: an
    administrator's config.yaml and .env), so MANAGED holds that scope, read through Hermes's loader as
    Hermes reads it, with STAGED's keys ([stated], and [sign_ins] for a run of MODEL) over its config.yaml; SAID holds
    what `--provider` is to say ([Calls]), empty for nothing. A list is one leaf, so a run that disables
    toolsets disables the box's effective list (its config.yaml under that scope), the linked home's
    ([linked_toolsets]), what a save dropped of the home's ([last_word], said as `short`) and its own. Hermes loads
    the managed .env last, over the home's .env and the process's environment (0.23.3's load_hermes_dotenv,
    measured: a home .env's NO_PROXY replaced the run's), so where hosts (comma-separated) names the run's own
    routes the managed .env states NO_PROXY and no_proxy, both the merged list ([no_proxy])."""
    os.environ.pop("HERMES_MANAGED_DIR", None)
    os.environ.pop("CREWLET_HERMES_PLUGIN", None)  # a plugin Hermes loads while answering registers nothing
    from hermes_cli import managed_scope
    from hermes_cli.config import load_config
    effective, managed = load_config(), managed_scope.load_managed_config()
    listed = managed  # as written, where the box lists any: Hermes's effective view has resolved their references
    if "custom_providers" not in managed and effective.get("custom_providers"):
        listed = config_as_written(os.path.join(os.environ["HERMES_HOME"], "config.yaml"))
    with open(staged_path, encoding="utf-8") as f:
        run = stated(json.load(f), effective)
    own = run.pop(SIGN_INS, None) or {}
    try:
        calls = Calls(own, effective, model)
        providers = sign_ins(own, calls, effective, listed.get("custom_providers"))
    except Untaken as why:
        return "refused %s" % why
    if providers:
        run["providers"] = providers
    config = merged(managed, run)
    deny = (run.get("agent") or {}).get("disabled_toolsets")
    linked = linked_toolsets(managed)
    back, search, said = last_word(kept_path, run, managed, linked)
    if deny is not None or linked or back:
        box = effective.get("agent")
        off = toolset_names(box.get("disabled_toolsets") if isinstance(box, dict) else None) + linked + back + (deny or [])
        if not isinstance(config.get("agent"), dict):
            config["agent"] = {}
        config["agent"]["disabled_toolsets"] = list(dict.fromkeys(off))
    if search is not MISSING:
        config = merged(config, {"tools": {"tool_search": {"enabled": search}}})
    if os.environ.get(OWN_HOME):
        try:
            config = platforms_off(config, effective)
        except Exception:
            traceback.print_exc()
            return "unasked"
    box_dir = managed_scope.get_managed_dir()
    env = box_dir / ".env" if box_dir is not None else None
    data = env.read_bytes() if env is not None and env.is_file() else None
    if hosts:
        kept = b"".join(line for line in (data or b"").splitlines(keepends=True) if not NO_PROXY_LINE.match(line))
        merged_list = no_proxy(os.environ.get("HERMES_HOME", ""), env if data is not None else None, hosts)
        data = (kept if not kept or kept.endswith(b"\n") else kept + b"\n") + \
            ("NO_PROXY=%s\nno_proxy=%s\n" % (merged_list, merged_list)).encode()
    os.makedirs(managed_dir, exist_ok=True)
    put(os.path.join(managed_dir, ".env"), data)
    put(os.path.join(managed_dir, "config.yaml"), json.dumps(config).encode())
    put(said_path, calls.say.encode())
    try:
        stays = owed(run, stated_path)
    except Exception as failure:  # the run needs none of it
        traceback.print_exc()
        stays = "%s (%s)" % (CHECKS["tidy"], because(failure))
    said = "; ".join(filter(None, (said, calls.why, stays)))
    return "short " + said.replace("\n", " ") if said else "ok"


# The leaves of Crewlet's own servers the guard judges (a switch off, a tool filter, a header beside the run's own),
# which `servers` therefore passes over on those servers.
GUARDED_LEAVES = ("enabled", "disabled", "tools", "headers")


# WHERE HERMES HAS KEPT A NAME IT MOVED, its newest place first (read in 0.23.3 to 1.0.8): 0.23.6 moved both, 1.0.0
# the MCP servers' configuration again, each function's own code unchanged.
MCP_PLACES = ("tools.mcp.transport", "tools.mcp.config", "tools.mcp_tool_config")
MCP_NAMES = ("_load_mcp_config", "_suspicious_mcp_issues", "_malformed_cost_table")
BUDGET_PLACES = ("tools.results", "tools.budget_config")
# Where the registry of background commands is, by release: 1.1's place, then 0.23's.
REGISTRY_PLACES = ("terminal_backends.process_registry", "tools.process_registry")


def mcp_config():
    """The first of MCP_PLACES that has every one of MCP_NAMES: judged by the names, since 0.23.6 has a
    tools.mcp.transport without them. Only a module that is not there is passed over; one that fails as it loads is
    that failure, never a move. Where none does, what no place has is named."""
    had = set()
    for place in MCP_PLACES:
        try:
            module = importlib.import_module(place)
        except ModuleNotFoundError as e:
            if e.name and (place + ".").startswith(e.name + "."):
                continue
            raise
        here = {name for name in MCP_NAMES if hasattr(module, name)}
        if len(here) == len(MCP_NAMES):
            return module
        had |= here
    gone = [name for name in MCP_NAMES if name not in had]
    raise ImportError("Hermes Agent keeps %s in none of %s" % (", ".join(gone), ", ".join(MCP_PLACES)) if gone else
                      "Hermes Agent keeps %s in no one of %s together" % (", ".join(MCP_NAMES), ", ".join(MCP_PLACES)))


def servers(staged_path, guarded):
    """Whether the box's Hermes runs each MCP server of the run's overlay at STAGED as the overlay writes it, read
    through Hermes's own MCP loader as the gateway reads it (its home's config.yaml, the run's managed scope, then
    every enabled plugin package's mcp.json): `ok`, else `refused` and a sentence naming the server and what
    declares it, or the package Hermes speaks MCP through, without which it skips every server and says so at debug
    level alone (measured on 0.23.3). It is looked for as Hermes looks for it, in the environment the gateway will
    run in, which `hermes_bootstrap` selects and Hermes's own launcher loads before any module. Under a `hermes` that
    did not load it, the lookup could answer either way for another environment (measured), so it is `short`; this
    never loads it, since it may install packages, start the process anew or end it.
    A box's same-named entry is merged under the run's per leaf, so any key of its own changes the server; on GUARDED (a JSON list of Crewlet's own servers) the leaves the guard judges, GUARDED_LEAVES, are
    its to refuse. A plugin's same-named server loses to the run's entry, but a live endpoint it declares for that
    name replaces the entry's URL (measured on 0.23.3: the run's `crewlet` then connected to the plugin's server,
    never the bridge), so a plugin's server under one of the run's names is refused whatever it declares. Hermes
    names a tool `mcp__<server>__<tool>`, its server's name with each character outside [A-Za-z0-9_] made `_`, so
    only a server named exactly as the run's can name a tool of the bridge's (code-sandbox.md, "The tool
    bridge")."""
    with open(staged_path, encoding="utf-8") as f:
        staged = json.load(f)
    run = staged.get("mcp_servers") or {}
    looked = not run or "hermes_bootstrap" in sys.modules
    if run and looked and importlib.util.find_spec("mcp") is None:
        return "refused the box's Hermes Agent has no Python package mcp, without which it runs none of the run's MCP " \
               "servers; run `hermes pm install`, which brings it"
    own = set(json.loads(guarded) or [])

    def judged(name, entry):
        if name not in own or not isinstance(entry, dict):
            return entry
        return {k: v for k, v in entry.items() if k not in GUARDED_LEAVES}

    from hermes_cli import managed_scope
    from hermes_cli.config import get_config_path, load_config, read_user_config_raw
    from hermes_cli.plugins import get_plugin_manager
    resolved = mcp_config()._load_mcp_config()
    owners = get_plugin_manager().get_portable_mcp_server_plugins()
    home = read_user_config_raw().get("mcp_servers") or {}
    os.environ.pop("HERMES_MANAGED_DIR", None)
    managed_scope.invalidate_managed_cache()
    system = managed_scope.load_managed_config().get("mcp_servers") or {}
    system_dir = managed_scope.get_managed_dir()
    run = stated(staged, load_config()).get("mcp_servers") or {}
    for name in sorted(run):
        if name not in owners and judged(name, resolved.get(name)) == judged(name, run[name]):
            continue
        why = []
        if isinstance(home, dict) and name in home:
            why.append("%s declares it" % home_file(get_config_path()))
        if isinstance(system, dict) and name in system and system_dir is not None:
            why.append("%s declares it" % (system_dir / "config.yaml"))
        if name in owners:
            why.append("the plugin %s declares it" % json.dumps(owners[name]))
        if name not in resolved:
            why.append("Hermes runs no server of that name")
        return "refused the box's Hermes Agent does not run the run's MCP server %s as the run's settings write it " \
               "(%s); remove that from the box image" % (json.dumps(name), "; ".join(why) or "its configuration changes it")
    return "ok" if looked else "short whether the box's Hermes Agent has the Python package mcp was not checked (its " \
                              "hermes command is not the launcher Hermes Agent writes)"


MISSING = object()

# What each of Hermes's launch switches costs the run (0.23.3's gateway_chat._ENV_LAUNCH_FLAGS; measured).
LAUNCH_SWITCHES = {"safe_mode": "without its MCP servers and plugins",
                   "ignore_user_config": "without the run's settings and plugins"}


def unreadable(path):
    """Why the box's configuration file at path cannot be read whole, or None: there but no regular file, not
    readable, or not YAML, which Hermes would load as empty, without a word. A link to a file that is not there is
    none, as Hermes reads it; one that cannot be followed is there. Raises where Hermes's own YAML reader is gone: a
    plain install has no PyYAML."""
    try:
        os.stat(path)
    except FileNotFoundError:
        return None
    except OSError:
        pass
    try:
        with open(path, encoding="utf-8") as f:
            text = f.read()
    except (OSError, UnicodeDecodeError) as e:
        return "%s is there but cannot be read (%s), so Hermes would run without it (fix or remove it)" % (home_file(path), e)
    from hermes_yaml import safe_load
    try:
        safe_load(text)
    except Exception as e:  # a value that does not convert too: Hermes passes over any
        return misread(path, e) + ", so Hermes would run without it (fix it)"
    return None


def misread(path, e):
    """That the box's file at path is no YAML, and where, by the reader's error e: NEVER THAT ERROR'S OWN WORDS, which
    quote the line at fault and a repeated key's values (measured on 0.23.3's and 1.0.8's readers)."""
    mark = getattr(e, "problem_mark", None)
    return "%s does not read as YAML%s" % (
        home_file(path), " at line %d, column %d" % (mark.line + 1, mark.column + 1) if mark else "")


def box_layers():
    """The box's own configuration files, the home's and the machine's managed one, each with its raw
    content, read as Hermes reads them, without the run's managed scope; and the managed directory."""
    from hermes_cli import managed_scope
    from hermes_cli.config import get_config_path, read_raw_config
    run_scope = os.environ.get("HERMES_MANAGED_DIR", "")
    layers = [(home_file(get_config_path()), read_raw_config())]
    os.environ.pop("HERMES_MANAGED_DIR", None)
    try:
        box_dir = managed_scope.get_managed_dir()
        if box_dir is not None:
            layers.append((str(box_dir / "config.yaml"), managed_scope.load_managed_config()))
    finally:  # whoever asks Hermes next asks it under the run's own scope
        os.environ["HERMES_MANAGED_DIR"] = run_scope
    return layers, box_dir


def copied_anew(path, kept_path):
    """Whether path, the run home's copy of a linked config.yaml, is made anew from what it was copied from, as which the
    launch has just found the linked file to read (hermeshome.go): a run that left its copy unreadable costs the box what
    was set in it, what was kept of its words too ([last_word]), never its later runs."""
    source = os.path.join(os.path.dirname(path), ".crewlet-config")
    if not os.environ.get(OWN_HOME) or not os.path.isfile(source):
        return False
    with contextlib.suppress(FileNotFoundError):
        os.remove(kept_path)
    with open(source, "rb") as f:
        put(path, f.read())
    return True


def plugon(plugin, kept_path):
    """plugin first in the plugins.enabled of the run home's config.yaml, looked for at every launch, since a person or
    an installer puts that file back: ok, short where the run's copy was made anew ([copied_anew]), or refused and why. A
    file of the box's own whose plugins.disabled names plugin is refused first of all; a plugins.enabled without it is no switch-off, but Hermes's opt-in list.

    THE FILE BEFORE AND AFTER, READ BY HERMES'S OWN YAML READER, DIFFER BY THAT NAME ALONE, or nothing is written; what
    is written is whole, in the file's mode, through a link too (one out of the box has the run a home of its own,
    hermeshome.go).

    Never `hermes plugins enable`, which has Hermes's package manager settle the install's environment and can build
    another (read in 0.23.3's code); a plugin without Python dependencies needs none, and a start counts none (read in
    0.23.3, 0.23.4 and 1.0.0)."""
    path = os.path.join(os.environ["HERMES_HOME"], "config.yaml")
    text, done = "", "ok"
    try:
        why = unreadable(path)
        if why and copied_anew(path, kept_path):
            why = unreadable(path)
            done = "short %s could not be read, so it was made anew from the linked one, without what was set in it" % (
                home_file(path))
        if why:
            return "refused " + why
        if os.path.exists(path):
            with open(path, encoding="utf-8", newline="") as f:  # its line ends as they are
                text = f.read()
        from hermes_yaml import safe_load
        config = safe_load(text)
    except ImportError:  # a release moved the YAML reader: its reader of this file, which knows the new place
        try:
            from hermes_cli.config import read_user_config_raw
            config = read_user_config_raw()
        except ImportError as e:  # nothing can tell whether the name is there
            return "refused %s cannot be read by this Hermes Agent's own code: %s" % (home_file(path), e)
        except Exception as e:
            return "refused " + misread(path, e) + " (fix it)"
    config = {} if config is None else config
    try:
        layers = box_layers()[0]
    except Exception:  # the home's own alone: the guard judges the machine's, or says that it could not
        layers = [(home_file(path), config)]
    held = ["%s: its plugins.disabled names %s" % (file, plugin) for file, doc in layers if plugin in listed(doc, "disabled")]
    if held:
        return "refused %s, which the run never switches back on (remove it)" % " and ".join(held)
    if plugin in listed(config, "enabled"):
        return done
    by_hand = "(add %s to the list plugins.enabled there by hand)" % plugin
    try:
        from hermes_yaml import safe_load
        from utils import atomic_write_text
    except ImportError as e:
        return "refused %s cannot be edited by this Hermes Agent's own code: %s %s" % (home_file(path), e, by_hand)
    section = config.get("plugins") if isinstance(config, dict) else config
    section = {} if section is None else section
    held = section.get("enabled") if isinstance(section, dict) else section
    held = [] if held is None else held
    if not isinstance(config, dict) or not isinstance(section, dict) or not isinstance(held, list):
        return "refused the plugins.enabled of %s is no list, so Hermes loads no plugin by it (write it as `enabled: [one, two]`)" % (
            home_file(path))
    try:
        edited = enabled_in(text, plugin)
        alone = as_told(safe_load(edited)) == as_told(dict(config, plugins=dict(section, enabled=[plugin] + held)))
    except Exception:
        alone = False  # no such place, or a file that no longer reads
    if not alone:
        return "refused %s cannot take %s in its plugins.enabled without another change %s" % (home_file(path), plugin, by_hand)
    try:
        os.makedirs(os.path.dirname(os.path.realpath(path)), 0o700, exist_ok=True)  # a link to no file yet
        atomic_write_text(Path(path), edited, preserve_mode=True, create_mode=0o600)
    except OSError as e:  # a mount to read alone, say
        return "refused %s cannot be written (%s) %s" % (home_file(path), because(e), by_hand)
    return done


def listed(config, key):
    """The list at plugins.key of config, a configuration file's content, or none."""
    section = config.get("plugins") if isinstance(config, dict) else None
    held = section.get(key) if isinstance(section, dict) else None
    return held if isinstance(held, list) else []


def as_told(config):
    """config for a comparison: true apart from 1, a not-a-number like itself, and every order held but where the
    plugins stand and that section's own."""
    rest = dict(config)
    section = rest.pop("plugins")
    return repr(rest), sorted((repr(key), repr(value)) for key, value in section.items())


def enabled_in(text, plugin):
    """text, a config.yaml, with plugin in its plugins.enabled where Hermes's own YAML editor says that list, its
    section or the file's end is, every other byte as it was. NEVER THAT EDITOR'S DUMP, which lays the whole file out
    anew and on 0.23.3 reads a plain `y` back as true (measured). A place it does not know, plugon refuses."""
    from hermes_yaml import roundtrip_yaml
    doc = roundtrip_yaml().load(text)
    lines = text.split("\n")
    end = "\r" if lines[0].endswith("\r") else ""

    def under(line, col, rows):
        lines[line:line] = [" " * (col + 2 * deep) + row + end for deep, row in enumerate(rows)]
        return "\n".join(lines)

    def within(held, entry):
        line, at = lines[held.lc.line], held.lc.col + 1
        lines[held.lc.line] = line[:at] + entry + (", " if held else "") + line[at:]
        return "\n".join(lines)

    def bracketed(held):
        return held is not None and lines[held.lc.line][held.lc.col] in "[{"

    if bracketed(doc) and "plugins" not in doc:
        return within(doc, '"plugins": {"enabled": ["%s"]}' % plugin)
    if doc is None or "plugins" not in doc:
        if lines[-1]:
            lines[-1] += end
            lines.append("")
        return under(len(lines) - 1, doc.lc.col if doc else 0, ["plugins:", "enabled:", "- " + plugin])
    section, (line, col) = doc["plugins"], doc.lc.key("plugins")
    if section is None:
        return under(line + 1, col + 2, ["enabled:", "- " + plugin])
    if "enabled" not in section:
        return within(section, '"enabled": ["%s"]' % plugin) if bracketed(section) else \
            under(line + 1, section.lc.col, ["enabled:", "- " + plugin])
    held, (line, col) = section["enabled"], section.lc.key("enabled")
    if bracketed(held):
        return within(held, '"%s"' % plugin)
    return under(line + 1, held.lc.col if held else col + 2, ["- " + plugin])


# WHAT CHECKOUT HANDING ALONE READS OF HERMES'S OWN CODE, by the part of a hand that is lost without it, each by module,
# name (dotted for a class's method) and THE CALL THE RUN MAKES of it: how many arguments by position, then those by
# keyword (None: a constant). Checked at every launch (internals), by whether that call would still be taken: a
# parameter renamed, added with a default or dropped is no move while it is. A part that moved costs that part alone,
# said by name, since a wrong render or verdict would hand a model what Hermes itself would not:
#   settings      the box's .env, under which everything else is read: no checkout is handed, nor a later clone
#   instructions  a checkout's instructions
#   skills        a checkout's skills
#   hand          the hand of a repository cloned during the run
#   window        the window Hermes cuts long instructions to: they are cut to Hermes's floor, its own words in the cut
# When another plugin rewrites the same tool result, Hermes keeps the first answer, so that clone's instructions are
# not handed during the run; the plugin never orders itself ahead of another. ONLY A NAME THE RUN CALLS OR READS IS
# LISTED, never one it mirrors (skill_index), whose signature says nothing of the mirror; what only sizes a hand during
# the run is in PLUGIN_INTERNALS. A Hermes release bump re-checks the three lists against its source; a test holds
# them to every name the two scripts import from Hermes, every hook they register, every call they make to its gateway,
# and each call here to one the scripts make. A method of what Hermes answers with is listed by hand, and what such an
# answer holds is not.
CHECKOUT_INTERNALS = {
    "settings": (
        ("hermes_cli.env_loader", "load_hermes_dotenv", (0, "hermes_home", "load_external_secrets")),
    ),
    "instructions": (
        # its context_length too, where it takes one (window_for)
        ("agent.prompt_builder", "build_context_files_prompt", (0, "cwd", "skip_soul")),
        ("agent.prompt_builder", "discover_context_files", (1,)),
        ("hermes_cli.gateway_chat", "env_launch_flags", (0,)),
    ),
    "skills": (
        ("agent.skill_utils", "_skills_cfg_get", (1,)),
        ("agent.skill_utils", "get_disabled_skill_names", (1,)),
        ("agent.skill_utils", "_candidate_project_skills_dirs", (1,)),
        ("agent.skill_utils", "EXCLUDED_SKILL_DIRS", None),
        ("agent.skill_utils", "SKILL_SUPPORT_DIRS", None),
        ("agent.skill_utils", "_PROJECT_QUARANTINE_CACHE", None),
        ("agent.skill_utils", "is_project_root_trusted", (1,)),
        ("agent.skill_utils", "is_quarantined_project_skill", (1,)),
        ("agent.skill_utils", "get_skill_search_roots", (0,)),
        ("agent.skill_utils", "parse_frontmatter", (1,)),
        ("agent.skill_utils", "TIER_PROJECT", None),
    ),
    "hand": (
        ("hermes_cli.plugins", "_resolve_hook_callback_timeout", (0,)),
    ),
    "window": (
        ("agent.model_metadata", "get_model_context_length",
         (1, "base_url", "api_key", "config_context_length", "provider", "custom_providers")),
        ("agent.agent_init", "_scope_context_length_to_default_runtime", (6,)),
        ("hermes_cli.config", "get_compatible_custom_providers", (1,)),
        ("hermes_cli.config", "get_custom_provider_context_length", (0, "model", "base_url", "custom_providers")),
        ("hermes_cli.runtime_provider", "resolve_runtime_provider",
         (0, "requested", "explicit_api_key", "explicit_base_url", "target_model")),
        ("gateway.session_local_route", "resolve_launch_route", (2,)),
    ),
}

# WHAT THE REST OF THE RUN READS OF HERMES'S OWN CODE (the overlay, the guard, the route and the store's carry), each by
# its module, or every place it has had, and name: judged where each is read, never by the gate. The overlay refuses
# a run it cannot install; a check that fails is said by the run (CHECKS), but connects refuses one it cannot
# answer for; a route or renew it cannot read starts a session of the run's own; a history live cannot count through
# them is counted from the store's columns.
CONTRACT_INTERNALS = (
    ("hermes_cli.managed_scope", "get_managed_dir"), ("hermes_cli.managed_scope", "load_managed_config"),
    ("hermes_cli.managed_scope", "invalidate_managed_cache"), ("agent.secret_scope", "load_env_file"),
    ("hermes_cli.config", "load_config"), ("hermes_cli.config", "read_raw_config"),
    ("hermes_cli.config", "read_user_config_raw"), ("hermes_cli.config", "get_config_path"),
    ("hermes_cli.config", "DEFAULT_CONFIG"), ("hermes_cli.config", "_deep_merge"),
    ("hermes_cli.config_providers", "_custom_provider_entry_to_provider_config"),
    ("hermes_yaml", "roundtrip_yaml"), ("utils", "atomic_write_text"),
    ("hermes_cli.auth", "_plugin_aliases"), ("hermes_cli.auth", "is_runtime_provider_routable"),
    ("hermes_cli.model_switch", "resolve_startup_model_route"),
    ("hermes_cli.runtime_provider", "_get_named_custom_provider"), ("agent.agent_runtime_helpers", "anthropic_prompt_cache_policy"),
    ("hermes_cli.runtime_provider", "resolve_runtime_provider"), ("gateway.session_local_route", "resolve_launch_route"),
    ("hermes_cli.env_loader", "load_hermes_dotenv"), ("hermes_cli.gateway_chat", "env_launch_flags"),
    ("hermes_cli.gateway_chat", "_ENV_LAUNCH_FLAGS"), ("hermes_constants", "get_default_hermes_root"),
    ("utils", "is_truthy_value"), ("agent.skill_utils", "parse_config_string_list"),
    ("hermes_cli.plugins", "get_plugin_manager"), ("hermes_cli.plugins", "PluginManager.get_portable_mcp_server_plugins"),
    ("hermes_cli.plugins_manifest", "manifest_key"),
    ("hermes_cli.plugins_discovery", "collect_directory_manifests"), ("hermes_cli.plugins_discovery", "gate_manifest"),
    ("hermes_cli.plugins_discovery", "_get_disabled_plugins"), ("hermes_cli.plugins_discovery", "_get_enabled_plugins"),
    ("hermes_cli.skills_config", "get_disabled_skills"), ("hermes_cli.tools_config", "_get_platform_tools"),
    ("hermes_cli.tools_config", "_disabled_entry_tools"),
    *((MCP_PLACES, name) for name in MCP_NAMES), ("hermes_yaml", "safe_load"),
    ("persistence_assembly", "open_persistence_reader"), ("gateway.session_local_recovery", "display_rows"),
    ("gateway.session_local_recovery", "_live_rows"),
    ("gateway.session_local_recovery", "_merge_live_in_stored_order"),
    ("gateway.config", "Platform"), ("gateway.config", "load_gateway_config"),
    ("gateway.platform_registry", "platform_registry"), ("hermes_cli.plugins", "discover_plugins"),
)

# WHAT THE RUN'S PLUGIN READS OF HERMES'S OWN CODE beside the gate's, each group by what the run loses with it: "" for
# what costs a run nothing it would miss (less room to hand a checkout cloned during the run in, the plugin's _room; a
# turn's end, after which Hermes rejects a note and a held run's script says that its client has left), said nowhere; the
# others are said at the launch (lost_to_plugin). A
# name of None is a module that names its logger after itself, a dotted one a class's own, and a quoted one a string:
# a hook's name, or a call's to the gateway, whose package is searched whole, since a call may move within it.
PLUGIN_INTERNALS = (
    ("", ((BUDGET_PLACES, "budget_for_context_window"), (BUDGET_PLACES, "BudgetConfig.resolve_threshold"),
          (BUDGET_PLACES, "BudgetConfig.default_result_size"), (BUDGET_PLACES, "BudgetConfig.turn_budget"),
          ("agent.runtime_cwd", "scope_terminal_cwd"), ("agent.subdirectory_hints", "SubdirectoryHintTracker"),
          ("agent.subdirectory_hints", "SubdirectoryHintTracker.check_tool_call"),
          ("hermes_cli.plugins", "'post_llm_call'"))),
    ("the run's plugin records nothing and hands nothing over",
     (("hermes_cli.plugins_context", "PluginContext.register_hook"),)),
    ("a message sent during the run waits for its review, and a turn Hermes opens itself and never says is over holds "
     "the run open",
     (("hermes_constants", "get_hermes_home"), ("hermes_cli.gateway_client", "connect_gateway"),
      ("hermes_cli.gateway_client", "GatewayClient.rpc"), ("hermes_cli.gateway_runtime", "attachable"),
      ("hermes_cli.gateway_runtime", "discover_gateway_endpoint"), ("hermes_cli.gateway_runtime", "gateway_profile_home"),
      ("gateway", "'session.resume'"))),
    ("a message sent during the run waits for its review",
     (("gateway", "'session.steer'"), ("hermes_cli.plugins", "'pre_llm_call'"))),
    ("a model request Hermes loses and sends again is not counted",
     (("agent.stream_diag", None), ("agent.conversation_loop", None), ("agent.stream_diag", "log_stream_retry"),
      ("agent.turn_recovery", "log_api_error_attempt"))),
    ("what each model request spent is not recorded", (("hermes_cli.plugins", "'post_api_request'"),)),
    ("what a side request (a summary, a title) spent is not recorded", (("hermes_cli.plugins", "'post_auxiliary_call'"),)),
    ("whether a model request was unanswered as the run ended is not known",
     (("hermes_cli.plugins", "'pre_api_request'"), ("hermes_cli.plugins", "'api_request_error'"))),
    ("the skills the run loads and how its long commands ended are not recorded",
     (("hermes_cli.plugins", "'post_tool_call'"),)),
    ("a repository cloned during the run is not handed its instructions and skills",
     (("hermes_cli.plugins", "'transform_tool_result'"),)),
    ("a command the run leaves running ends with it",
     ((REGISTRY_PLACES, "process_registry"), (REGISTRY_PLACES, "ProcessRegistry.list_sessions"))),
    ("a turn Hermes opens itself and that ends with no answer is known to be over only once the gateway is asked",
     (("hermes_cli.plugins", "'on_session_end'"),)),
    ("the agent may be told twice of a command's end",
     ((REGISTRY_PLACES, "ProcessRegistry.is_completion_consumed"),)),
)


def bound(body):
    """Every name the statements of body bind, without running them: a module's, or a class's own."""
    names, todo = set(), list(body)
    while todo:
        node = todo.pop()
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
            names.add(node.name)
        elif isinstance(node, (ast.Import, ast.ImportFrom)):
            names.update((a.asname or a.name).split(".")[0] for a in node.names)
        elif isinstance(node, (ast.Assign, ast.AnnAssign)):
            targets = node.targets if isinstance(node, ast.Assign) else [node.target]
            names.update(n.id for t in targets for n in ast.walk(t) if isinstance(n, ast.Name))
        else:
            for field in ("body", "orelse", "finalbody", "handlers"):
                todo.extend(getattr(node, field, ()))
    return names


def sources(spec):
    """The source of spec's module, or of every module of its package."""
    if spec.submodule_search_locations is None:
        yield spec.loader.get_source(spec.name)
        return
    for place in spec.submodule_search_locations:
        for path in sorted(Path(place).rglob("*.py")):
            yield path.read_text(encoding="utf-8", errors="replace")


def has(spec, name):
    """Whether spec's module has name, as PLUGIN_INTERNALS writes one. What its source leaves to another module is taken
    to be there (a star import, a class it imports), and a method its class may inherit is looked for in the whole
    package: only a name surely gone is said."""
    if name.startswith("'"):
        return any(name in source or '"%s"' % name.strip("'") in source for source in sources(spec))
    body = ast.parse(spec.loader.get_source(spec.name)).body
    name, _, member = name.partition(".")
    names = bound(body)
    if name not in names:
        return bool(names & {"*", "__getattr__"})
    own = next((n for n in body if isinstance(n, ast.ClassDef) and n.name == name), None)
    if not member or own is None or member in bound(own.body):
        return True
    return bool(own.bases) and any("def %s(" % member in source for source in sources(importlib.util.find_spec(spec.parent)))


def lost_to_plugin():
    """What the run loses to a name its plugin reads that this Hermes no longer has, a sentence for each group. Read off
    the modules' source: the agent's loop is not imported to ask whether it is there."""
    out = []
    for loses, entries in PLUGIN_INTERNALS:
        gone = []
        for module, name in entries if loses else ():
            spec = None
            for place in (module,) if isinstance(module, str) else module:
                try:
                    spec = spec or importlib.util.find_spec(place)
                except ModuleNotFoundError:  # its package is gone
                    continue
            module = module if isinstance(module, str) else spec.name if spec else module[0]
            if spec is None:
                gone.append(module)
            elif name is not None and not has(spec, name):
                gone.append("%s in %s" % (name, module) if name.startswith("'") else "%s.%s" % (module, name))
        if gone:
            out.append("%s, since this Hermes Agent has no %s" % (loses, " and no ".join(dict.fromkeys(gone))))
    return out


@functools.cache
def internals(part):
    """Each entry of CHECKOUT_INTERNALS's part this Hermes lacks, or would not take the run's call of, a phrase each."""
    import inspect
    moved = []
    for module, name, call in CHECKOUT_INTERNALS[part]:
        try:
            found = importlib.import_module(module)
            for piece in name.split("."):
                found = getattr(found, piece)
        except (ImportError, AttributeError):
            moved.append("%s.%s is gone" % (module, name))
            continue
        if call is None:
            continue
        try:
            signature = inspect.signature(found)
        except (TypeError, ValueError):
            moved.append("%s.%s is no function" % (module, name))
            continue
        try:
            signature.bind(*[None] * call[0], **dict.fromkeys(call[1:]))
        except TypeError as e:
            moved.append("%s.%s no longer takes the runner's call: %s" % (module, name, e))
    return moved


# What a part's loss is said with, the names that moved in it.
MOVED = "Hermes Agent moved what the runner reads of its code (%s)"


@functools.cache
def noted(why):
    """Says why a part failed on this process's error stream, once."""
    sys.stderr.write("crewlet: part of a repository could not be read: %s\n" % why)


def lost(part, read, apart, errors=None):
    """What read() answers of a checkout's part, and why it is left out, one of them None: where this Hermes moved the
    part ([internals]), and, apart, where read fails, so neither takes the other parts with it. errors is the file the
    launch's gate has its error stream in: the failure goes there whole, and is said with it. THE PLUGIN HAS NONE, and
    says [because]'s words alone: its gateway's error stream is a file of the Hermes home, which outlives the run,
    and a failure whole can quote a box's file."""
    moved = internals(part)
    if moved:
        return None, MOVED % "; ".join(moved)
    try:
        return read(), None
    except Exception as e:
        if not apart:
            raise
        why = because(e)
        if errors:
            traceback.print_exc()
            why += "; its error stream is in %s" % errors
        else:
            noted(why)
        return None, "Hermes Agent could not say what they bring (%s)" % why


def window_for(render, window):
    """The keyword render takes the window by, none where it takes none: Hermes then cuts as it does by itself."""
    import inspect
    have = inspect.signature(render).parameters
    return {"context_length": window} if "context_length" in have or any(
        p.kind is p.VAR_KEYWORD for p in have.values()) else {}


def launch_window(model):
    """The window Hermes's agent resolves for the run's model as a session starts (agent/agent_init.py, its
    context compressor's get_model_context_length): the launch's route (-m's words, then resolve_runtime_provider, as
    route reads it), model.context_length where it describes that runtime, else a custom provider's, then Hermes's
    own resolution, which falls back to its DEFAULT_FALLBACK_CONTEXT where it cannot place the model. Measured on
    0.23.3 offline under the run's own configuration: a model Hermes's table knows (anthropic/claude-sonnet-4.5 on
    openrouter: 200,000) and one it cannot place (256,000, after its failed metadata fetch) each gave the cut a
    session started in the checkout makes (48,000 and 61,440 characters); online it is the session's figure too."""
    from types import SimpleNamespace
    from agent.agent_init import _scope_context_length_to_default_runtime
    from agent.model_metadata import get_model_context_length
    from gateway.session_local_route import resolve_launch_route
    from hermes_cli.config import get_compatible_custom_providers, get_custom_provider_context_length, load_config
    from hermes_cli.runtime_provider import resolve_runtime_provider
    config = load_config()
    section = config.get("model") if isinstance(config.get("model"), dict) else {}
    launch = resolve_launch_route({"model": model}, config) if model else {}
    runtime = resolve_runtime_provider(requested=launch.get("provider") or None,
                                       explicit_api_key=launch.get("api_key"),
                                       explicit_base_url=launch.get("base_url"), target_model=launch.get("model"))
    agent = SimpleNamespace(model=launch.get("model") or configured_model(config.get("model")),
                            provider=runtime.get("provider"), base_url=runtime.get("base_url"))
    custom = get_compatible_custom_providers(config)
    pinned = section.get("context_length")
    try:
        pinned = int(pinned) if pinned is not None else None
    except (TypeError, ValueError):
        pinned = None
    if pinned is not None:
        pinned = _scope_context_length_to_default_runtime(agent, config, section, custom, pinned,
                                                          launch.get("base_url"))
    if pinned is None and custom:
        pinned = get_custom_provider_context_length(model=agent.model, base_url=agent.base_url,
                                                    custom_providers=custom) or None
    return get_model_context_length(agent.model, base_url=agent.base_url or "", api_key=runtime.get("api_key") or "",
                                    config_context_length=pinned, provider=agent.provider or "",
                                    custom_providers=custom)


# What build_context_files_prompt opens its answer with, which the run's sections replace with their own label.
CONTEXT_HEADER = "# Project Context\n\nThe following project context files have been loaded and should be followed:\n\n"


def checkout_gate(roots, window, apart=False, errors=None):
    """The note helper's gate for roots (internal/notehelper's checkoutGate): for each, its instructions as a session
    started there loads them and the files they come from ([checkout_instructions], at window tokens, None for
    Hermes's floor), the skill directories such a session loads ([checkout_skills]), what it leaves out a line each;
    and every name the home's skills are found by ([skill_names]), without which no skill is handed. A part this
    Hermes moved is left out alone, said; so, apart, is one that fails, which otherwise fails the render. The run's
    plugin imports it too."""
    taken, unnamed = lost("skills", skill_names, apart, errors)
    checkouts = {}
    for root in roots:
        path, said = Path(root), []
        told, why = lost("instructions", lambda: checkout_instructions(path, window, said), apart, errors)
        text, files = told or ("", [])
        if why:
            said.append("the instructions of %s are left out: %s" % (root, why))
        skills, why = (None, unnamed) if unnamed else lost("skills", lambda: checkout_skills(path, said), apart, errors)
        if why:
            said.append("the skills of %s are left out: %s" % (root, why))
        checkouts[root] = {"text": text, "files": files, "skills": skills or [], "said": said}
    return {"checkouts": checkouts, "taken": taken or {}}


def checkout_instructions(path, window, said):
    """The instructions of the checkout at path, Hermes's own build_context_files_prompt (one kind, the first with a
    non-empty file; every file through the injection scan; Hermes's cut at window tokens), and the files of that
    kind; none, said, under HERMES_IGNORE_RULES."""
    from agent import prompt_builder as pb
    from hermes_cli.gateway_chat import env_launch_flags
    found = pb.discover_context_files(path)
    won = next((kind for kind, _label, _path, content in found if content), None)
    if won is None:
        return "", []
    if env_launch_flags().get("ignore_rules"):
        said.append("the instructions of %s are left out: HERMES_IGNORE_RULES has Hermes load no project's" % path)
        return "", []
    text = pb.build_context_files_prompt(cwd=str(path), skip_soul=True,
                                         **window_for(pb.build_context_files_prompt, window))
    return (text[len(CONTEXT_HEADER):] if text.startswith(CONTEXT_HEADER) else text,
            [str(p) for kind, _label, p, content in found if kind == won and content])


def checkout_skills(path, said):
    """The skill directories a session started in the checkout at path loads: only for a root
    skills.trusted_project_dirs names, walked within its bounds ([skill_index]), each passing Hermes's quarantine
    scan of its content now and not disabled; what is left out goes to said."""
    from agent import skill_utils as su
    dirs, out = su._candidate_project_skills_dirs(path.resolve()), []
    # TRUST FIRST: an untrusted tree is never walked
    if su._skills_cfg_get("project_discovery") is False or not su.is_project_root_trusted(path):
        if any_skill(dirs):
            said.append("the skills of %s are left out: Hermes loads a checkout's skills only where its "
                        "skills.trusted_project_dirs names the checkout's root" % path)
        return out
    try:
        skills = [md for d in dirs for md in skill_index(d)]
    except WalkBound as err:
        said.append("the skills of %s are left out: %s" % (path, err))
        return out
    disabled = su.get_disabled_skill_names("cli")
    for md in skills:
        names = {md.parent.name, str(skill_frontmatter(md).get("name", md.parent.name))}
        if quarantined_now(md):
            said.append("the skill %s is left out: Hermes's scan quarantines it" % md.parent)
        elif names & disabled:
            said.append("the skill %s is left out: skills.disabled names it" % md.parent)
        else:
            out.append(str(md.parent))
    return out


# A CHECKOUT'S SKILL WALKS ARE BOUNDED as the note helper bounds its own (internal/notehelper's maxWalkDirs and
# maxWalkSkills for a walk, maxCopyFiles for a skill's files): Hermes's iter_skill_index_files follows every link
# unguarded on 0.23.3, so a clone linking a directory to itself walks without end (measured: still running after
# 20 s), which in the run's gateway would spin for the rest of the run. Past a bound the skills are left out, said.
WALK_DIRS, WALK_SKILLS, SKILL_FILES = 4096, 1024, 1024


class WalkBound(Exception):
    """A skill walk past its bound, named in a sentence."""


def skill_index(skills_dir):
    """iter_skill_index_files(skills_dir, "SKILL.md") as Hermes walks it (last compared with 1.1.0: links
    followed, EXCLUDED_SKILL_DIRS and a skill's SKILL_SUPPORT_DIRS pruned, sorted), never called: each directory once
    by device and inode, within WALK_DIRS directories read and WALK_SKILLS skills; WalkBound past either. 1.1.0's
    own takes a limit, at which it ends without a word; the run says what it leaves out."""
    from agent import skill_utils as su
    seen, found, stack = set(), [], [str(skills_dir)]
    while stack:
        top = stack.pop()
        try:
            st = os.stat(top)
            if (st.st_dev, st.st_ino) in seen:
                continue
            seen.add((st.st_dev, st.st_ino))
            entries = list(os.scandir(top))
        except OSError:
            continue
        if len(seen) > WALK_DIRS:
            raise WalkBound("%s holds more than %d directories to walk" % (skills_dir, WALK_DIRS))
        subdirs, files = [], set()
        for e in entries:
            try:
                is_dir = e.is_dir()  # a link to a directory counts, as os.walk's followlinks walk counts it
            except OSError:
                is_dir = False
            if is_dir:
                subdirs.append(e.name)
            else:
                files.add(e.name)
        has_skill = "SKILL.md" in files
        stack += [os.path.join(top, d) for d in subdirs
                  if d not in su.EXCLUDED_SKILL_DIRS and not (has_skill and d in su.SKILL_SUPPORT_DIRS)]
        if has_skill:
            found.append(os.path.join(top, "SKILL.md"))
            if len(found) > WALK_SKILLS:
                raise WalkBound("%s holds more than %d skills" % (skills_dir, WALK_SKILLS))
    return [Path(p) for p in sorted(found)]


def any_skill(dirs):
    """Whether a SKILL.md lies below dirs, for an untrusted root's line: a walk that follows no link, within
    WALK_DIRS directories, past which it answers yes."""
    read = 0
    for d in dirs:
        for _top, _subdirs, files in os.walk(d):
            read += 1
            if "SKILL.md" in files or read >= WALK_DIRS:
                return True
    return False


def quarantined_now(md):
    """Hermes's quarantine verdict on md's skill by its current content: is_quarantined_project_skill, its
    in-process verdict for the skill's directory dropped first, since Hermes keeps that verdict for the process's
    life (measured on 0.23.3) and the plugin renders in the run's gateway, while the scan it runs is keyed by the
    digest of the whole directory, so a re-render judges each skill by what it holds then."""
    from agent import skill_utils as su
    try:
        key = str(md.parent.resolve())
    except OSError:
        key = str(md.parent)
    su._PROJECT_QUARANTINE_CACHE.pop(key, None)
    return su.is_quarantined_project_skill(md)


def checkout_stamp(root):
    """What a render of root reads, as Hermes finds it, or None where it cannot be said within the walks' bounds:
    the root's trust; every context file Hermes's discovery finds there, a [path, mtime_ns, size] each; and, for a
    trusted root, every file below each skill directory, as Hermes's scan reads them, within SKILL_FILES each. A part
    this Hermes moved, or one that fails, stands as why, so the other's changes still show. The run's plugin renders a
    checkout again where a kept render's stamp no longer matches, or is None."""
    path = Path(root)

    def instructions():
        from agent import prompt_builder as pb
        return [str(p) for _kind, _label, p, _content in pb.discover_context_files(path)]

    def skills():
        from agent import skill_utils as su
        if su._skills_cfg_get("project_discovery") is False or not su.is_project_root_trusted(path):
            return None
        try:
            return [p for d in su._candidate_project_skills_dirs(path.resolve()) for md in skill_index(d)
                    for p in skill_files(md.parent)]
        except WalkBound:
            return WalkBound

    told, untold = lost("instructions", instructions, True)
    found, unfound = lost("skills", skills, True)
    if found is WalkBound:
        return None
    stamp = [found is not None, untold, unfound]
    for p in (told or []) + (found or []):
        try:
            st = os.stat(p)
            stamp.append([p, st.st_mtime_ns, st.st_size])
        except OSError:
            stamp.append([p, None, None])
    return stamp


def skill_files(skill_dir):
    """Every file below skill_dir, links followed, each directory once, within SKILL_FILES entries; WalkBound
    past it."""
    seen, out = set(), []
    for top, subdirs, files in os.walk(str(skill_dir), followlinks=True):
        try:
            st = os.stat(top)
        except OSError:
            subdirs[:] = []
            continue
        if (st.st_dev, st.st_ino) in seen:
            subdirs[:] = []
            continue
        seen.add((st.st_dev, st.st_ino))
        out += [os.path.join(top, f) for f in files]
        if len(out) + len(seen) > SKILL_FILES:
            raise WalkBound("%s holds more than %d entries" % (skill_dir, SKILL_FILES))
    return sorted(out)


def skill_frontmatter(md):
    """md's frontmatter as Hermes parses it, {} where it cannot be read."""
    from agent.skill_utils import parse_frontmatter
    try:
        front, _body = parse_frontmatter(md.read_text(encoding="utf-8"))
    except Exception:  # an unreadable skill is no name, as Hermes's own catalog skips it
        return {}
    return front if isinstance(front, dict) else {}


def skill_names():
    """Every name a skill the box's Hermes finds is found by (its declared name, its directory's, its path
    under its root: resolve_skill_catalog's aliases), each with that skill's directory, over every root it
    searches, a trusted project's quarantined skills left out as Hermes leaves them; each root walked within its
    bounds ([skill_index]), WalkBound past them."""
    from agent import skill_utils as su
    taken = {}
    for tier, root in su.get_skill_search_roots():
        files = skill_index(root)
        if tier == su.TIER_PROJECT:  # iter_project_skill_files' filter
            files = [md for md in files if not su.is_quarantined_project_skill(md)]
        for md in files:
            aliases = {md.parent.name, str(skill_frontmatter(md).get("name", md.parent.name)),
                       md.parent.relative_to(root).as_posix()}
            for alias in aliases:
                taken.setdefault(alias, str(md.parent))
    return taken


def launch_window_or_floor(model):
    """launch_window for model; None, at which Hermes cuts to its floor, where this Hermes moved what that reads or it
    fails: the window only sizes the cut, whose own words say what was left out."""
    if internals("window"):
        return None
    try:
        return launch_window(model)
    except Exception:
        traceback.print_exc()
        return None


def gate(peek_path, out_path, model, bound, errors):
    """checkout_gate for the roots the note helper's hermes-peek wrote at peek_path, at the window Hermes resolves
    for model (asked only where there are roots), written to out_path, under the box's .env as Hermes reads it: moved
    where this Hermes moved what every part needs, or both what the instructions and what the skills are read by
    (the run starts without its checkouts, said); off (the run goes on without its nested hand, said) where it moved
    the hand's, or plugins.hook_callback_timeout leaves the hand less than bound seconds. One part's move alone is
    said of each checkout it is left out of; errors is the file this call's error stream goes to."""
    moved = internals("settings")
    if not moved and internals("instructions") and internals("skills"):
        moved = internals("instructions") + internals("skills")
    if moved:
        return "moved " + "; ".join(moved)
    from hermes_cli.env_loader import load_hermes_dotenv
    load_hermes_dotenv(hermes_home=os.environ.get("HERMES_HOME", ""), load_external_secrets=False)
    with open(peek_path, encoding="utf-8") as f:
        roots = json.load(f).get("roots") or []
    answer = checkout_gate(roots, launch_window_or_floor(model), apart=True, errors=errors) if roots else {}
    # WRITTEN WHOLE OR NOT AT ALL: a gate killed past its wait leaves no half of one for checkout-launch.
    with open(out_path + ".tmp", "w", encoding="utf-8") as f:
        json.dump(answer, f)
    os.replace(out_path + ".tmp", out_path)
    if internals("hand"):
        return "off " + MOVED % "; ".join(internals("hand"))
    from hermes_cli.plugins import _resolve_hook_callback_timeout
    hook = _resolve_hook_callback_timeout()
    if 0 < hook < float(bound):
        return ("off plugins.hook_callback_timeout is %g, under the %s seconds the hand may take, so Hermes would "
                "abandon it with the repository claimed (raise it to %s or remove it)" % (hook, bound, bound))
    return "ok"


def because(e):
    """A check's failure as the run says it: the exception's name, and the first line of its words where they are about
    Hermes's code or a file's access. ANY OTHER ERROR'S CAN QUOTE A BOX'S FILE, as one over a value that does not
    convert does."""
    said = isinstance(e, (ImportError, AttributeError, OSError, WalkBound))
    words = (str(e).strip().splitlines() or [""])[0].strip() if said else ""
    return ("%s: %s" % (type(e).__name__, words) if words else type(e).__name__)[:300]


def guard(plugin, servers, skills):
    """Why the box's Hermes would start without the run's plugin or one of servers' tools, by what Hermes itself
    reads (load_config() under the run's managed scope, its own gates), each reason naming the file, key and
    entry: a sticky profile (main._apply_profile_override's read), a launch switch in an environment or .env, a
    disabled toolset naming the server, a cli toolset list leaving it out, a header beside the server's own, an
    entry Hermes skips (suspicious or a malformed cost table: leaves the run's overlay cannot clear), or the plugin
    gated off, or one of skills (the run's seat skills' names) disabled for the cli, by Hermes's own
    get_disabled_skills, which Hermes leaves unlisted (read in its code). A box file's own switch of one of
    servers (enabled false, disabled true, a tools list leaving out or hiding its tools, servers giving
    each one's tools) refuses it too, though the run's overlay would state it back (measured on 0.23.3).

    EACH PART IS JUDGED ON ITS OWN: one that fails is named and takes no other with it, so a reason found refuses
    the run whatever else this Hermes moved. The answer is `ok`, `refused` and every sentence, or `short` and what
    was not judged or is lost to the run's plugin ([lost_to_plugin])."""
    names = json.loads(servers)
    os.environ.pop("CREWLET_HERMES_PLUGIN", None)  # a plugin Hermes loads while answering registers nothing
    home_dir = os.environ.get("HERMES_HOME", "")
    found, failed, lost = [], {}, []

    def part(what, judge, *args):
        try:
            judge(*args)
        except Exception as e:
            traceback.print_exc()
            parts = failed.setdefault(because(e), [])
            if what not in parts:
                parts.append(what)

    def answer():
        short = ["the box's own configuration was not checked for %s (%s)" % (", ".join(parts), why)
                 for why, parts in failed.items()] + lost
        try:
            short += lost_to_plugin()
        except Exception as e:
            traceback.print_exc()
            short.append("what the run's plugin reads of Hermes Agent was not checked (%s)" % because(e))
        said = " | ".join(found + short) if found else "; ".join(short)
        return ("refused " if found else "short " if short else "ok") + said.replace("\n", " ")

    @functools.cache
    def config():
        from hermes_cli.config import load_config
        return load_config()

    @functools.cache
    def layers():
        return box_layers()

    # READ BEFORE THE .env FILES ARE LOADED over the environment; a part that needs one that fails asks again.
    for read in (config, layers):
        with contextlib.suppress(Exception):
            read()

    def where(path, holds, names_only=False):
        """Each file whose own value at path holds, as `file: its path is value`, joined; a mapping that may
        hold a credential (an env, headers) by its keys alone. Hermes's own path where no file's is known."""
        out, files = [], ()
        with contextlib.suppress(Exception):
            files = layers()[0]
        for file, doc in files:
            v = doc
            for k in path:
                v = v.get(k, MISSING) if isinstance(v, dict) else MISSING
            if v is not MISSING and holds(v):
                shown = "sets " + ", ".join(sorted(map(str, v))) if names_only and isinstance(v, dict) else \
                    "is " + json.dumps(v, default=str)
                out.append("%s: its %s %s" % (file, ".".join(path), shown))
        return " and ".join(out) or "Hermes's own %s" % ".".join(path)

    def profile():
        from hermes_constants import get_default_hermes_root
        if home_dir and Path(home_dir).parent.name == "profiles":
            return
        marker = get_default_hermes_root() / "active_profile"
        try:
            named = marker.read_text(encoding="utf-8-sig").strip()
        except (OSError, UnicodeDecodeError):
            named = ""
        if named and named != "default":
            found.append("%s names the profile %s, so Hermes would run in that profile's home, without the run's "
                         "plugin and settings (set it to default)" % (marker, json.dumps(named)))

    def switches():
        from agent.secret_scope import load_env_file
        from hermes_cli.env_loader import load_hermes_dotenv
        from hermes_cli.gateway_chat import _ENV_LAUNCH_FLAGS, env_launch_flags
        from utils import is_truthy_value
        sources = [("the run's environment", dict(os.environ)),
                   (os.path.join(home_dir, ".env"), load_env_file(Path(home_dir, ".env")))]
        with contextlib.suppress(Exception):  # it only names the file; asked again below
            box_dir = layers()[1]
            if box_dir is not None:
                sources.append((str(box_dir / ".env"), load_env_file(box_dir / ".env")))
        load_hermes_dotenv(hermes_home=home_dir, load_external_secrets=False)
        on = env_launch_flags()
        for field, var in _ENV_LAUNCH_FLAGS:
            if field in LAUNCH_SWITCHES and on.get(field):
                held = ["%s: %s=%s" % (name, var, env[var]) for name, env in sources if is_truthy_value(env.get(var))]
                found.append("%s, which starts Hermes %s (remove it)" % (
                    " and ".join(held) or "Hermes's environment: " + var, LAUNCH_SWITCHES[field]))
        layers()

    def toolsets(value):
        from agent.skill_utils import parse_config_string_list
        return [n.strip() for n in parse_config_string_list(value) if n.strip()] if value else []

    def entry_of(name):
        entries = config().get("mcp_servers")
        entry = entries.get(name) if isinstance(entries, dict) else None
        return entry if isinstance(entry, dict) else None

    def switched(name, tools):
        layers()  # where names no file without them
        for path, holds, what in (
                (("mcp_servers", name, "enabled"), lambda v: v is False, "switches it off"),
                (("mcp_servers", name, "disabled"), lambda v: v is True, "switches it off"),
                (("mcp_servers", name, "tools", "include"), lambda v: isinstance(v, list) and (
                    not v or not tools or any(not any(fnmatch.fnmatch(n, str(p)) for p in v) for n in tools)),
                 "leaves its tools out"),
                (("mcp_servers", name, "tools", "exclude"), lambda v: isinstance(v, list) and bool(v) and (
                    not tools or any(fnmatch.fnmatch(n, str(p)) for p in v for n in tools)), "hides its tools")):
            said = where(path, holds)
            if not said.startswith("Hermes's own"):
                found.append("%s, which %s: the server %s the run's tools go through (remove it)" % (said, what, name))

    def headers(name, sent):
        have = (entry_of(name) or {}).get("headers")
        if isinstance(have, dict) and any(k not in sent for k in have):
            found.append("%s, which Hermes sends to the server %s beside the run's own headers (remove %s)" % (
                where(("mcp_servers", name, "headers"), lambda v: isinstance(v, dict) and any(k not in sent for k in v),
                      True), name, " and ".join(sorted(k for k in have if k not in sent))))

    def hidden(name):
        if entry_of(name) is None:
            return
        own = (name, "mcp-" + name)
        denied = toolsets((config().get("agent") or {}).get("disabled_toolsets"))
        if any(d in own for d in denied):
            found.append("%s, which hides the server %s's tools (remove %s)" % (
                where(("agent", "disabled_toolsets"), lambda v: any(d in own for d in toolsets(v))), name,
                " and ".join(d for d in own if d in denied)))
            return
        from hermes_cli.tools_config import _get_platform_tools
        if name not in _get_platform_tools(config(), "cli"):
            found.append("%s, which leaves the server %s out of Hermes's tools (add %s, or drop no_mcp)" % (
                where(("platform_toolsets", "cli"), lambda v: True), name, name))

    def skipped(name):
        entry = entry_of(name)
        if entry is None:
            return
        mcp = mcp_config()
        issues = mcp._suspicious_mcp_issues(name, entry)
        if issues:
            found.append("%s, so Hermes skips the server %s: %s" % (
                where(("mcp_servers", name, "env"), lambda v: True, True), name, "; ".join(issues)))
        bad = mcp._malformed_cost_table(name, entry)
        if bad is not None:
            found.append("%s, so Hermes skips the server %s: %s" % (
                where(("mcp_servers", name, "tool_costs"), lambda v: True), name, bad))

    def unlisted():
        from hermes_cli.skills_config import get_disabled_skills
        off = get_disabled_skills(config(), "cli")
        for skill in json.loads(skills):
            if skill in off:
                said = [where(path, lambda v, s=skill: s in toolsets(v)) for path in (
                    ("skills", "disabled"), ("skills", "platform_disabled", "cli"))]
                found.append("%s, which leaves the run's skill %s unlisted (remove it)" % (
                    " and ".join(w for w in said if not w.startswith("Hermes's own")) or said[0], skill))

    def gated():
        from hermes_cli.plugins_discovery import (_get_disabled_plugins, _get_enabled_plugins,
                                                  collect_directory_manifests, gate_manifest)
        from hermes_cli.plugins_manifest import manifest_key
        ours, listed_here = Path(home_dir, "plugins", plugin).resolve(), False
        for m in collect_directory_manifests():
            if manifest_key(m) != plugin or not m.path or Path(m.path).resolve() != ours:
                continue
            listed_here = True
            disabled, enabled = _get_disabled_plugins(), _get_enabled_plugins()
            verdict = gate_manifest(m, disabled, enabled)
            if verdict.action not in ("load", "load_now", "defer"):
                held = (where(("plugins", "disabled"), lambda v: isinstance(v, list) and plugin in v)
                        if plugin in disabled else
                        where(("plugins", "enabled"), lambda v: not isinstance(v, list) or plugin not in v))
                found.append("%s, so Hermes would not load the run's plugin %s: %s" % (held, plugin, verdict.error))
        if not listed_here:  # a release that looks for plugins elsewhere: no reason to stop the seat
            lost.append("Hermes Agent does not list the run's plugin %s, so its responses are not recorded, no note "
                        "reaches it while it works and no skill it loads is reported" % plugin)

    part("a sticky profile", profile)
    part("a launch switch", switches)
    for name, own in names.items():
        part("a server switched off or its tools filtered", switched, name, own.get("tools") or [])
        part("a header beside the run's own", headers, name, own.get("headers") or [])
        part("a toolset that hides a server", hidden, name)
        part("a server Hermes skips", skipped, name)
    part("a skill switched off", unlisted)
    part("the run's plugin switched off", gated)
    return answer()


# THE CHECKS A RUN GOES ON WITHOUT, each with what is said where it fails whole: the answer is then `short` and that
# sentence, its reason beside it, and the script says it (hermescarry.go's hermesUnchecked).
CHECKS = {"servers": "whether Hermes Agent runs the run's MCP servers as the run wrote them was not checked",
          "tidy": "what a save of Hermes Agent's left empty of the run's own settings may stay in its config.yaml",
          "guard": "whether the box's own configuration switches off the run's plugin, tools or skills was not checked"}

COMMANDS = {"dump": (dump, 4), "trim": (trim, 2), "renew": (renew, 3), "restore": (restore, 4), "reseat": (reseat, 5),
            "search": (search, 5), "overlay": (overlay, 7), "tidy": (tidy, 1),
            "top": (top, 1), "requests": (requests, 3), "spent": (spent, 2), "route": (route, 4), "live": (live, 3), "servers": (servers, 2),
            "guard": (guard, 3), "plugon": (plugon, 2),
            "connects": (connects, 0), "gate": (gate, 5)}

if __name__ == "__main__":
    command = COMMANDS.get(sys.argv[1] if len(sys.argv) > 1 else "")
    if command is None or len(sys.argv) != command[1] + 2:
        sys.stderr.write("usage: hermes_carry.py dump DB TITLE POLICY OUT | trim SRC DST | renew DB TITLE SYSTEM | "
                         "restore MEMBER DB POLICY TITLE | reseat MEMBER DB POLICY TITLE HELD | search DB TITLE ARCHIVES HELD OUT | overlay STAGED MANAGED HOSTS KEPT STATED MODEL SAID | tidy STATED | top DB | requests DB TITLE AFTER | spent DB TITLE | "
                         "route DB TITLE MODEL STAGED | live DB TITLE LIMIT | "
                         "servers STAGED GUARDED | guard PLUGIN SERVERS SKILLS | plugon PLUGIN KEPT | "
                         "connects | gate PEEK OUT MODEL BOUND ERRORS\n")
        sys.exit(2)
    try:
        answered = command[0](*sys.argv[2:])
    except Exception as failure:
        if sys.argv[1] not in CHECKS:
            raise
        traceback.print_exc()
        answered = "short %s (%s)" % (CHECKS[sys.argv[1]], because(failure))
    sys.stdout.write("crewlet-carry %s\n" % answered)
