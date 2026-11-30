/**
 * One artifact's datastore as this tab holds it: the collections it has read,
 * kept current from the room's pushes, and the writes it has made and not yet
 * seen settle.
 *
 * TWO READERS, ONE STORE. The native sheet draws a collection from it and
 * writes the reader's edits through it as the dashboard (`via: dashboard`);
 * the page bridge serves a page's `crewlet.data` from it and writes as the
 * page's version (`via: bridge`, which the engine holds to the capabilities
 * that version declares). Both see the same documents, so a sheet and a page
 * open side by side never disagree about what the store holds.
 *
 * # Current, by version, not by arrival
 *
 * Every document carries its version (the packed position of the record that
 * last wrote it), and a delta is applied only when it is NEWER than what this
 * store holds for that document, tombstones included. So a push that arrives
 * while a collection is being read, a catch-up that overlaps a push, and a
 * re-read after a reconnect all converge on the same state whatever order
 * they land in, and a deleted row is never brought back by a stale delta.
 *
 * # Honest instant edits (D23)
 *
 * A write the reader makes is drawn at once as an OVERLAY on the cells it
 * touches, marked pending in the sheet's [SheetPendingEdits] until the engine
 * confirms it. Confirmed, the mark goes and the overlay stays only until the
 * document's own version reaches the write's position, when the canonical body
 * replaces it. In a collection the store holds none of (a page writing rows it
 * never subscribed to), which no push it applies reaches, the read of the
 * document that follows settles it instead: one at or past the write's
 * position, or one finding no document this reader may hold (deleted, or in a
 * collection they may write and not read). It records no version there: the
 * entry a version is kept on is a collection the store holds, read whole on
 * every join, which a page that only writes it never asked for. Refused, the
 * overlay goes, the cell reverts, and the reason is said on the cell. Each
 * write draws entries of its own, so settling one never touches what a later
 * write of the same cell drew.
 *
 * # A write nobody could confirm is never reverted
 *
 * A write whose outcome nobody could establish (an unknown answer, a verdict
 * the history never showed) may have landed, so what it drew stays, its cells
 * marked as not confirmed and its documents pending to a page, until a Retry
 * settles it or the engine's body for those documents is next read (a push
 * carrying one, or a read this store makes), which then takes its place. It
 * is kept, with its operation key, for a Retry that draws it again and sends
 * exactly it again, which the engine applies once, where the store's holder
 * offers one ([DataStoreOptions.offersRetry]: the sheet and the Data panel
 * do). A page's bridge offers none, as it mints a key for every call a page
 * makes, so nothing is kept there: the store reads the write's documents at
 * once, and the page is told that sending it again makes a new write.
 *
 * A refusal of a Retry settles nothing either, as the design reference's
 * retry rule holds of every refusal of a key sent again: the engine checks
 * access and takes the write budget before it looks the key up, so such a
 * refusal says nothing of an earlier sending. A spent budget keeps the write
 * for Retry, which can be answered once the budget refills; any other refusal
 * (access, a trashed or deleted artifact, the applier's verdict) lets it go,
 * since sending it again cannot change that answer, and the store reads its
 * documents at once.
 *
 * # A new row is not written until the engine can take it
 *
 * The engine refuses a row with a required column empty, so a new row of such a
 * collection is a DRAFT: drawn in the sheet, held here, and written whole once
 * those columns hold a value. Refused by the engine after that, it goes back to
 * being a draft, its values and the reason kept on its cells.
 */

import { SheetPendingEdits, type SheetEdit, type SheetSettle } from "@crewlethq/ui";
import type {
  ArtifactDataPush,
  ArtifactJoined,
  DataDoc,
  DataHistoryEntry,
  DataOp,
  DataSchemaAnswer,
  DataWriteAnswer,
  LiveSocket,
  LogPosition,
} from "~/protocol/index.ts";
import {
  QueryError,
  queryErrorCode,
  RestError,
  throttledWaitMs,
  unavailableRetryMs,
} from "~/protocol/index.ts";
import { DATA_BATCH_MAX_OPS, DATA_QUERY_MAX_ROWS } from "~/contract/artifactsworkspace.ts";
import { keyedWrite, type KeyedAnswer, type KeyedRequest } from "../keyedWrite.ts";
import { undoData, writeData, type DataVia } from "./api.ts";
import { requiredColumns } from "./sheet.ts";
import { dataRefusalReason, dataRefusalText } from "./words.ts";

/** The packed form of a state-log position (`statelog.Position.Packed`): `(generation << 40) | seq`. */
export function packedPosition(p: LogPosition | undefined): number {
  if (!p) return 0;
  return p.generation * 2 ** 40 + p.seq;
}

/** What one collection holds on this tab. */
export interface CollectionView {
  name: string;
  /** Live documents, by id, in no particular order. */
  docs: ReadonlyMap<string, DataDoc>;
  status: "loading" | "loaded" | "failed";
  /** Why the last read failed, when it did. */
  error: QueryError | null;
}

/** How a write ended, as a page or a sheet acts on it. */
export type WriteResult =
  /** The engine applied every op. `seq` is the write's place in the store's history. */
  | { verdict: "applied"; seq: number; position: number }
  /** Durable, and not yet applied on the node that answered: the verdict follows the push. */
  | { verdict: "pending"; position: number }
  /**
   * The engine decided against it, in its words: whether the applier
   * decided it on the log or the node refused it before appending (a value
   * the grammar refuses, a share that writes nothing, a purged store) is
   * the engine's business, and the verdict is the same either way.
   */
  | {
      verdict: "conflict" | "invalid" | "forbidden" | "quota" | "gone";
      reason: string;
      conflict?: DataDoc[];
    }
  /**
   * Nothing was decided: this node's write budget is spent, and the same write
   * may be sent again after the wait its `Retry-After` names, read by
   * `throttledWaitMs`; `retryAfterMs` is absent where it named none.
   */
  | { verdict: "rate_limited"; reason: string; retryAfterMs?: number }
  /**
   * Nobody could establish whether it landed. A Retry sends exactly it again
   * where the store's holder offers one; where it offers none, the store reads
   * its documents at once and `reason` says that sent again it is a new write.
   * `retryAfterMs` is the wait the engine named before it may be sent again
   * (the unknown answer's), absent where it named none, when nothing may send
   * it again on a timer.
   */
  | { verdict: "unknown"; reason: string; retryAfterMs?: number };

/** A document a write names. */
interface DocRef {
  collection: string;
  doc: string;
}

/** One cell a write sets, with the value drawn there until the engine answers. */
interface Cell extends DocRef {
  field: string;
  value: unknown;
}

/** What a write draws over the engine's documents: a cell's value, or a row it adds. */
interface Drawn {
  /**
   * The write's position once the engine applied it, drawn until the
   * document's version reaches it; 0 while the write is out or unconfirmed.
   */
  until: number;
  /** Nobody could confirm the write: the next read of the document takes its place. */
  unconfirmed: boolean;
}

type DrawnCell = Drawn & { value: unknown };

/**
 * Whether the engine's document has caught up with what a confirmed write drew
 * there: its version has reached the write's position. Nothing catches up with
 * a write still out or unconfirmed.
 */
const caughtUp = (entry: Drawn, version: number): boolean =>
  entry.until > 0 && version >= entry.until;

/** One write this tab made: its request, what it draws and the documents it names. */
interface Write {
  request: KeyedRequest;
  cells: Cell[];
  /** Rows the write adds, drawn until the engine hands them back. */
  rows: DocRef[];
  /** Rows the write deletes, drawn as they are until the engine has the delete. */
  deleted: DocRef[];
  /** The entries it drew last, by cell key and by row key: all its answer settles. */
  drawn: { cells: Map<string, DrawnCell>; rows: Map<string, Drawn> };
}

/** A new row the reader is filling in: nothing of it has gone to the engine. */
interface DraftRow {
  fields: Record<string, unknown>;
  /** The columns the engine requires a value in, by key. */
  needs: readonly string[];
}

/** A cleared cell is no value at all: the engine's required check holds it to that too. */
const missingFrom = (draft: DraftRow): string[] =>
  draft.needs.filter((key) => {
    const value = draft.fields[key];
    return value === undefined || value === null || value === "";
  });

/** Whether the engine decided against a write, as distinct from one still open. */
const isRefused = (result: WriteResult): result is WriteResult & { reason: string } =>
  result.verdict !== "applied" && result.verdict !== "pending" && result.verdict !== "unknown";

/** A document for a row the engine holds nothing of yet. */
function unsavedDoc(collection: string, id: string, fields: Record<string, unknown>): DataDoc {
  return {
    collection,
    id,
    fields,
    version: 0,
    created_by: { name: "", kind: "" },
    created_at: "",
    updated_by: { name: "", kind: "" },
    updated_at: "",
  };
}

/** What the store is built over. */
export interface DataStoreOptions {
  artifact: string;
  socket: LiveSocket;
  via: DataVia;
  /** Names this tab's session in its writes, so its own writes are recognised in the store's history. */
  clientID: string;
  /** Sends one keyed write; `keyedWrite` outside a suite. */
  write?: (req: KeyedRequest) => Promise<KeyedAnswer>;
  /** Mints an operation key for a new write. */
  newKey: () => string;
  /**
   * Whether the screens the store is held for offer the reader a Retry of a
   * write nobody could confirm, sending it again under its own key (the
   * sheet's and the Data panel's strips do). Where none is offered (a page's
   * bridge, which mints a key for every call), no write is kept for one: its
   * documents are read at once instead. Nor is a mark kept on a cell of a
   * write that failed, which only those strips draw and dismiss: a page hears
   * a write's end from its answer, and a mark nothing reads would stand per
   * failed cell for as long as the store does.
   */
  offersRetry: boolean;
}

const cellKey = (collection: string, doc: string, field: string) =>
  `${collection}\u0000${doc}\u0000${field}`;

const docKey = (collection: string, doc: string) => `${collection}\u0000${doc}`;

/**
 * What one push moved: the collections it named, or every collection (a
 * resync, a schema change, a store gone). What a reader that keeps no copy of
 * the rows (a dashboard's store datasets, read through the datasets route)
 * reads again on.
 */
export interface DataTouch {
  collections: ReadonlySet<string>;
  all: boolean;
}

export class ArtifactDataStore {
  readonly artifact: string;
  readonly pending = new SheetPendingEdits();
  private readonly socket: LiveSocket;
  private readonly via: DataVia;
  private readonly clientID: string;
  private readonly send: (req: KeyedRequest) => Promise<KeyedAnswer>;
  private readonly newKey: () => string;
  private readonly offersRetry: boolean;

  private schemaAnswer: DataSchemaAnswer | null = null;
  private schemaError: QueryError | null = null;
  private readonly collections = new Map<
    string,
    {
      docs: Map<string, DataDoc>;
      versions: Map<string, number>;
      status: CollectionView["status"];
      error: QueryError | null;
      through: number;
      reads: number;
    }
  >();
  /** The reader's own values, drawn over the documents until the engine's catch up. */
  private readonly overlay = new Map<string, DrawnCell>();
  /** Rows the reader added, by `collection\u0000doc`, drawn until the engine's own document arrives. */
  private readonly adding = new Map<string, Drawn>();
  /** New rows waiting on a required value, by `collection\u0000doc`. */
  private readonly drafts = new Map<string, DraftRow>();
  /**
   * What became of a new row that has no cell to say it on: why the engine
   * refused it, or that nobody could confirm it.
   */
  private addNoticeText: string | null = null;
  /** Writes nobody could confirm, kept for a Retry: none where the holder offers none. */
  private readonly unsettled: Write[] = [];
  /**
   * Cells marked as changes nobody could confirm and no Retry will send, by
   * `doc\u0000field` as the marks are keyed, with the words on each.
   */
  private readonly unconfirmedMarks = new Map<
    string,
    { doc: string; field: string; message: string }
  >();
  /** The reader's own applied writes, newest last: what Mod+Z undoes. */
  private readonly undoable: number[] = [];
  /** The undos of those, newest last: what Mod+Shift+Z undoes again. */
  private readonly redoable: number[] = [];
  private readonly listeners = new Set<() => void>();
  private readonly touchListeners = new Set<(touch: DataTouch) => void>();
  private gone = false;
  private stopped = false;

  constructor(options: DataStoreOptions) {
    this.artifact = options.artifact;
    this.socket = options.socket;
    this.via = options.via;
    this.clientID = options.clientID;
    this.send = options.write ?? keyedWrite;
    this.newKey = options.newKey;
    this.offersRetry = options.offersRetry;
    this.pending.subscribe(() => {
      // A MARK DISMISSED, OR CLEARED BY AN EDIT OF ITS CELL, is no longer counted.
      for (const [key, mark] of this.unconfirmedMarks)
        if (this.pending.refusal(mark.doc, mark.field) !== mark.message)
          this.unconfirmedMarks.delete(key);
      this.emit();
    });
  }

  // ---- reading -----------------------------------------------------------

  /** The store's collections the reader may see, its catalogue row and the reader's role. */
  get schema(): DataSchemaAnswer | null {
    return this.schemaAnswer;
  }

  /** Why the schema could not be read, when it could not. */
  get schemaFailure(): QueryError | null {
    return this.schemaError;
  }

  /** Whether the store was purged with its artifact. */
  get isGone(): boolean {
    return this.gone;
  }

  /** Read the schema, again where it was read before. */
  async loadSchema(): Promise<void> {
    try {
      const answer = await this.socket.query("artifact_data_schema", { id: this.artifact });
      if (this.stopped) return;
      this.schemaAnswer = answer;
      this.schemaError = null;
      // A COLLECTION THE SCHEMA NO LONGER HOLDS is dropped with its rows.
      const names = new Set(answer.collections.map((c) => c.name));
      for (const name of this.collections.keys())
        if (!names.has(name)) this.collections.delete(name);
    } catch (err) {
      if (this.stopped) return;
      this.schemaError = err instanceof QueryError ? err : new QueryError("query_failed");
    }
    this.emit();
  }

  /** One collection as this tab holds it, or null before it was asked for. */
  view(collection: string): CollectionView | null {
    const c = this.collections.get(collection);
    if (!c) return null;
    return { name: collection, docs: c.docs, status: c.status, error: c.error };
  }

  /**
   * A collection's documents with the reader's own values drawn over them:
   * what a sheet draws and what a page's subscription hands it.
   */
  docsOf(
    collection: string,
  ): { doc: DataDoc; fields: Record<string, unknown>; pending: boolean }[] {
    const c = this.collections.get(collection);
    if (!c) return [];
    const out: { doc: DataDoc; fields: Record<string, unknown>; pending: boolean }[] = [];
    for (const doc of c.docs.values()) {
      const fields: Record<string, unknown> = { ...(doc.fields ?? {}) };
      let pending = false;
      for (const field of Object.keys(fields)) {
        if (this.pending.isPending(doc.id, field)) pending = true;
      }
      for (const [key, entry] of this.overlay) {
        const [coll, id, field] = key.split("\u0000") as [string, string, string];
        if (coll !== collection || id !== doc.id) continue;
        if (entry.value === null) delete fields[field];
        else fields[field] = entry.value;
        // A VALUE NOBODY COULD CONFIRM is no more decided than one still out.
        if (entry.unconfirmed || this.pending.isPending(id, field)) pending = true;
      }
      out.push({ doc, fields, pending });
    }
    // A ROW THE READER ADDED that the engine has not handed back yet is
    // drawn too, with whatever the reader has typed into it, so Add row is
    // instant like an edit.
    const placed = new Set(out.map((d) => d.doc.id));
    for (const key of this.adding.keys()) {
      const [coll, id] = key.split("\u0000") as [string, string];
      if (coll !== collection || placed.has(id)) continue;
      const fields: Record<string, unknown> = {};
      for (const [cell, entry] of this.overlay) {
        const [c2, id2, field] = cell.split("\u0000") as [string, string, string];
        if (c2 === collection && id2 === id && entry.value !== null) fields[field] = entry.value;
      }
      out.push({ doc: unsavedDoc(collection, id, fields), fields, pending: true });
    }
    for (const [key, draft] of this.drafts) {
      const [coll, id] = key.split("\u0000") as [string, string];
      if (coll !== collection) continue;
      const fields = { ...draft.fields };
      out.push({ doc: unsavedDoc(collection, id, fields), fields, pending: false });
    }
    return out;
  }

  /** The new rows of a collection waiting on a required value, with the columns they still need. */
  draftsOf(collection: string): { id: string; missing: string[] }[] {
    const out: { id: string; missing: string[] }[] = [];
    for (const [key, draft] of this.drafts) {
      const [coll, id] = key.split("\u0000") as [string, string];
      if (coll === collection) out.push({ id, missing: missingFrom(draft) });
    }
    return out;
  }

  /** Whether a row is a new row nothing has been written of. */
  isDraft(collection: string, id: string): boolean {
    return this.drafts.has(`${collection}\u0000${id}`);
  }

  /** Let go of a new row: nothing to ask, as the engine never held it. */
  discardDraft(collection: string, id: string): void {
    if (this.drafts.delete(`${collection}\u0000${id}`)) this.emit();
  }

  /**
   * What became of a new row that has no cell to say it on, until the reader
   * dismisses it: why the engine refused it, or that nobody could confirm it.
   */
  get addNotice(): string | null {
    return this.addNoticeText;
  }

  dismissAddNotice(): void {
    if (this.addNoticeText === null) return;
    this.addNoticeText = null;
    this.emit();
  }

  /**
   * Read a collection whole, a page at a time: the first time it is asked for,
   * and again after a resync. Concurrent reads of one collection are one.
   */
  async load(collection: string): Promise<void> {
    let c = this.collections.get(collection);
    if (!c) {
      c = {
        docs: new Map(),
        versions: new Map(),
        status: "loading",
        error: null,
        through: 0,
        reads: 0,
      };
      this.collections.set(collection, c);
    }
    const read = ++c.reads;
    c.status = c.docs.size > 0 ? c.status : "loading";
    this.emit();
    const docs = new Map<string, DataDoc>();
    const versions = new Map<string, number>();
    let cursor = "";
    // THE LOWEST `through` ANY PAGE ANSWERED: a page read later can carry a
    // newer version than the documents an earlier page already passed, and
    // the catch-up from it would skip what changed under them.
    let through = Number.POSITIVE_INFINITY;
    try {
      for (;;) {
        const page = await this.socket.query("artifact_data", {
          id: this.artifact,
          collection,
          limit: DATA_QUERY_MAX_ROWS,
          ...(cursor ? { cursor } : {}),
        });
        if (this.stopped || c.reads !== read) return;
        for (const doc of page.docs) {
          versions.set(doc.id, doc.version);
          if (!doc.deleted) docs.set(doc.id, doc);
        }
        through = Math.min(through, page.through);
        if (!page.after) break;
        cursor = page.after;
      }
    } catch (err) {
      if (this.stopped || c.reads !== read) return;
      c.status = "failed";
      c.error = err instanceof QueryError ? err : new QueryError("query_failed");
      this.emit();
      // A FAULT OF THE DASHBOARD'S OWN is not the engine's: the view says the
      // read failed, and the error still reaches the console rather than
      // passing for a refusal (a page whose `docs` came back null did).
      if (!(err instanceof QueryError)) throw err;
      return;
    }
    // WHAT A PUSH ALREADY BROUGHT NEWER is kept over what the read saw: the
    // read and the pushes converge by version, never by arrival.
    for (const [id, version] of c.versions) {
      if ((versions.get(id) ?? -1) >= version) continue;
      versions.set(id, version);
      const held = c.docs.get(id);
      if (held) docs.set(id, held);
      else docs.delete(id);
    }
    c.docs = docs;
    c.versions = versions;
    // A WHOLE READ REPLACES WHAT WAS HELD, so its `through` replaces the
    // held one too, never ratchets it: a higher one kept from before would
    // skip what this read did not see.
    c.through = through;
    c.status = "loaded";
    c.error = null;
    // EVERY DOCUMENT OF IT WAS READ, a row the engine holds none of too.
    this.gaveWay(collection);
    this.settleOverlay();
    this.emit();
  }

  /** Read what changed in a loaded collection since what it holds, or whole where the engine says a catch-up cannot. */
  async catchUp(collection: string): Promise<void> {
    const c = this.collections.get(collection);
    if (!c || c.status !== "loaded" || c.through <= 0) return this.load(collection);
    const since = c.through;
    let cursor = "";
    try {
      let through = since;
      for (;;) {
        const page = await this.socket.query("artifact_data", {
          id: this.artifact,
          collection,
          since,
          limit: DATA_QUERY_MAX_ROWS,
          ...(cursor ? { cursor } : {}),
        });
        if (this.stopped) return;
        if (page.resync) return this.load(collection);
        for (const doc of page.docs) this.applyDoc(collection, doc);
        through = page.through;
        if (!page.after) break;
        cursor = page.after;
      }
      // ADOPTED ONLY ONCE THE LAST PAGE IS IN: a catch-up that fails part
      // way asks again from where it started, never past rows it never read.
      c.through = Math.max(c.through, through);
      // WHAT IT DID NOT CARRY IS UNCHANGED, so every document of it was read.
      this.gaveWay(collection);
    } catch (err) {
      if (this.stopped) return;
      c.error = err instanceof QueryError ? err : new QueryError("query_failed");
    }
    this.settleOverlay();
    this.emit();
  }

  /** One document read again, for a write whose push did not arrive or nobody could confirm. */
  async refreshDoc(collection: string, id: string): Promise<void> {
    try {
      const doc = await this.socket.query("artifact_data_doc", {
        id: this.artifact,
        collection,
        doc: id,
      });
      if (this.stopped) return;
      this.applyDoc(collection, doc);
    } catch (err) {
      if (this.stopped) return;
      // A DOCUMENT NOTHING HOLDS any more was deleted, or never written: forget it.
      if (err instanceof QueryError && err.message === "not_found") {
        const c = this.collections.get(collection);
        c?.docs.delete(id);
        this.gaveWay(collection, id);
        // AND IN A COLLECTION THE STORE HOLDS NONE OF, what a confirmed write
        // drew on it: no read of it will bring a version there.
        if (!c) this.settledByRead(collection, id, null);
      }
    }
    this.settleOverlay();
    this.emit();
  }

  /**
   * The room's join answer: on the first, nothing is held and every asked
   * collection loads; on a reconnect, a catch-up from what each holds, or a
   * whole read where the engine says the pushes this tab missed cannot be
   * caught up.
   */
  joined(answer: ArtifactJoined): void {
    void this.loadSchema();
    for (const name of this.collections.keys()) {
      void (answer.resync ? this.load(name) : this.catchUp(name));
    }
  }

  /** One `artifact_data` push, as this reader may see it. */
  applyPush(push: ArtifactDataPush): void {
    this.touched(push);
    if (push.gone) {
      this.gone = true;
      this.emit();
      return;
    }
    if (push.schema) void this.loadSchema();
    if (push.resync) {
      for (const name of this.collections.keys()) void this.load(name);
      return;
    }
    if (push.reread) {
      // TOO LARGE TO CARRY: the keys name what moved, and each collection
      // they touch catches up from what it holds.
      const touched = new Set((push.keys ?? []).map((k) => k.collection));
      for (const name of touched) if (this.collections.has(name)) void this.catchUp(name);
      return;
    }
    for (const delta of push.deltas ?? []) {
      const c = this.collections.get(delta.collection);
      if (!c) continue;
      this.applyDoc(delta.collection, {
        collection: delta.collection,
        id: delta.doc,
        ...(delta.body ? { fields: delta.body } : {}),
        ...(delta.deleted ? { deleted: true } : {}),
        version: delta.version,
        created_by: c.docs.get(delta.doc)?.created_by ?? { name: delta.created_by, kind: "" },
        created_at: c.docs.get(delta.doc)?.created_at ?? delta.updated_at,
        updated_by: delta.updated_by,
        updated_at: delta.updated_at,
      });
    }
    if (typeof push.through === "number") {
      for (const c of this.collections.values()) {
        if (c.status === "loaded") c.through = Math.max(c.through, push.through);
      }
    }
    this.settleOverlay();
    this.emit();
  }

  private applyDoc(collection: string, doc: DataDoc): void {
    // READ, NEWER OR NOT: what the store holds of it is the engine's body,
    // and in a collection it holds none of (a page that writes rows it never
    // subscribed to) what the write drew is drawn by nobody: a confirmed
    // write's is settled by the version read, since no other comes there.
    this.gaveWay(collection, doc.id);
    const c = this.collections.get(collection);
    if (!c) {
      this.settledByRead(collection, doc.id, doc.version);
      return;
    }
    if ((c.versions.get(doc.id) ?? -1) >= doc.version) return;
    c.versions.set(doc.id, doc.version);
    if (doc.deleted) c.docs.delete(doc.id);
    else c.docs.set(doc.id, doc);
  }

  /** Drops each overlay value, and each added row, the engine's own document has caught up with. */
  private settleOverlay(): void {
    for (const drawn of [this.overlay, this.adding]) {
      for (const [key, entry] of drawn) {
        const [collection, id] = key.split("\u0000") as [string, string];
        const version = this.collections.get(collection)?.versions.get(id) ?? 0;
        if (caughtUp(entry, version)) drawn.delete(key);
      }
    }
  }

  /**
   * Settles what confirmed writes drew on one document of a collection the
   * store holds none of, by a read of it, under [settleOverlay]'s rule
   * ([caughtUp]) with the version read in place of one kept; `null` is a read
   * that found no document this reader may hold, which settles every one.
   */
  private settledByRead(collection: string, id: string, version: number | null): void {
    for (const drawn of [this.overlay, this.adding]) {
      for (const [key, entry] of drawn) {
        const [c, doc] = key.split("\u0000") as [string, string];
        if (c !== collection || doc !== id) continue;
        if (version === null ? entry.until > 0 : caughtUp(entry, version)) drawn.delete(key);
      }
    }
  }

  /**
   * The engine's body for one document was just read, or for every document
   * of a collection: what a write nobody could confirm drew there gives way.
   */
  private gaveWay(collection: string, doc?: string): void {
    for (const drawn of [this.overlay, this.adding]) {
      for (const [key, entry] of drawn) {
        if (!entry.unconfirmed) continue;
        const [c, id] = key.split("\u0000") as [string, string];
        if (c === collection && (doc === undefined || id === doc)) drawn.delete(key);
      }
    }
  }

  // ---- writing -----------------------------------------------------------

  /**
   * A sheet's edits as one write: each cell a `merge` of its one field, a
   * cleared cell a null (which removes the field). Past the engine's ops in
   * one write (a large paste), the edits go as several writes, each all or
   * nothing, in order.
   */
  async edit(collection: string, edits: readonly SheetEdit[]): Promise<void> {
    const byDoc = new Map<string, Record<string, unknown>>();
    const drafted = new Set<string>();
    for (const edit of edits) {
      const draft = this.drafts.get(`${collection}\u0000${edit.rowId}`);
      if (draft) {
        if (edit.value === null) delete draft.fields[edit.field];
        else draft.fields[edit.field] = edit.value;
        drafted.add(edit.rowId);
        continue;
      }
      const fields = byDoc.get(edit.rowId) ?? {};
      fields[edit.field] = edit.value;
      byDoc.set(edit.rowId, fields);
    }
    if (drafted.size > 0) {
      this.emit();
      for (const doc of drafted) void this.writeDraftWhenFilled(collection, doc);
    }
    // LONG TEXT IS WRITTEN GUARDED (D18): replacing a long-text value names
    // the version of the row the reader edited, so a concurrent edit is a
    // conflict they are told about rather than a paragraph silently lost.
    // Without it the engine refuses every such edit.
    const longText = new Set(
      (this.schemaAnswer?.collections.find((c) => c.name === collection)?.columns ?? [])
        .filter((c) => c.type === "longtext")
        .map((c) => c.key),
    );
    const versions = this.collections.get(collection)?.versions;
    const ops: DataOp[] = [...byDoc].map(([doc, fields]) => {
      const version = versions?.get(doc);
      const guarded =
        version !== undefined && Object.keys(fields).some((field) => longText.has(field));
      return {
        op: "merge",
        collection,
        doc,
        fields,
        ...(guarded ? { if_version: version } : {}),
      };
    });
    for (let i = 0; i < ops.length; i += DATA_BATCH_MAX_OPS) {
      await this.write(ops.slice(i, i + DATA_BATCH_MAX_OPS));
    }
  }

  /**
   * A new row, under an id this tab mints: written at once, or held as a draft
   * while a column the engine requires has no value. Resolves with its id as
   * soon as it is drawn.
   */
  addRow(collection: string): string {
    const id = rowID();
    const schema = this.schemaAnswer?.collections.find((c) => c.name === collection);
    const needs = schema
      ? requiredColumns(schema, this.schemaAnswer?.role ?? "").map((c) => c.key)
      : [];
    if (needs.length > 0) {
      this.drafts.set(`${collection}\u0000${id}`, { fields: {}, needs });
      this.emit();
      return id;
    }
    void this.writeRow(collection, id, {});
    return id;
  }

  /** Writes a draft whose required columns all hold a value. */
  private async writeDraftWhenFilled(collection: string, id: string): Promise<void> {
    const key = `${collection}\u0000${id}`;
    const draft = this.drafts.get(key);
    if (!draft || missingFrom(draft).length > 0) return;
    this.drafts.delete(key);
    const result = await this.writeRow(collection, id, draft.fields);
    if (isRefused(result)) {
      // BACK TO BEING A DRAFT: the refusal stands on its cells, over what they typed.
      this.drafts.set(key, draft);
      this.addNoticeText = null;
      this.emit();
    }
  }

  /**
   * A new row's one write. A row with no fields has no cell to carry a refusal,
   * so the store holds the reason for the sheet's strip: a refused write must
   * never read as saved.
   */
  private async writeRow(
    collection: string,
    id: string,
    fields: Record<string, unknown>,
  ): Promise<WriteResult> {
    const result = await this.write([{ op: "set", collection, doc: id, fields }]);
    if (isRefused(result)) {
      this.addNoticeText = result.reason;
      this.emit();
    }
    return result;
  }

  /** Remove rows: each a tombstone, so a client catching up sees the delete. */
  async deleteRows(collection: string, ids: readonly string[]): Promise<WriteResult | null> {
    let last: WriteResult | null = null;
    const ops: DataOp[] = ids.map((doc) => ({ op: "delete", collection, doc }));
    for (let i = 0; i < ops.length; i += DATA_BATCH_MAX_OPS) {
      last = await this.write(ops.slice(i, i + DATA_BATCH_MAX_OPS));
    }
    return last;
  }

  /**
   * One batch of ops, drawn at once and confirmed by the engine. Resolves with
   * how it ended; it rejects only for a write nobody sent.
   */
  async write(ops: DataOp[]): Promise<WriteResult> {
    const refs = (kind: DataOp["op"]) =>
      ops.filter((op) => op.op === kind).map((op) => ({ collection: op.collection, doc: op.doc }));
    return this.send_(
      {
        request: { ...writeData(this.artifact, ops, this.clientID, this.via), key: this.newKey() },
        cells: cellsOf(ops),
        rows: refs("set").filter((r) => !this.collections.get(r.collection)?.versions.has(r.doc)),
        deleted: refs("delete"),
        drawn: { cells: new Map(), rows: new Map() },
      },
      false,
    );
  }

  /** Every write kept for a Retry, drawn again and sent again exactly, under its own key. */
  async retry(): Promise<void> {
    const again = this.unsettled.splice(0);
    this.emit();
    for (const write of again) await this.send_(write, true);
  }

  /** Writes waiting on a Retry. */
  get unsettledCount(): number {
    return this.unsettled.length;
  }

  /**
   * Cells whose change nobody could confirm and no Retry will send, while
   * their mark stands: what a sheet's strip says are not confirmed, never not
   * saved.
   */
  get unconfirmedCount(): number {
    return this.unconfirmedMarks.size;
  }

  /**
   * Draws one write, sends it and settles what it drew by the answer. `again`
   * is a Retry, whose key went before: applied, it goes on no undo stack, and
   * refused, it is not reverted (the module doc says why).
   */
  private async send_(write: Write, again: boolean): Promise<WriteResult> {
    this.draw(write);
    const settles = write.cells.map((c) => this.pending.begin(c.doc, c.field));
    this.emit();
    const answer = await this.send(write.request);
    const result = resultOf(answer);
    if (this.stopped) return result;
    let said = result;
    switch (result.verdict) {
      case "applied":
        this.confirmed(write, result.position);
        for (const settle of settles) settle({ ok: true });
        if (!again) {
          this.undoable.push(result.seq);
          this.redoable.length = 0;
        }
        this.settleOverlay();
        this.confirmLater(write, result.position);
        // A DELETE IS DRAWN when the engine has it: a row that vanished on the
        // press and came back on a refusal reads as a glitch, and the confirmed
        // delete is the push that follows, or this read where none comes.
        for (const row of write.deleted) void this.refreshDoc(row.collection, row.doc);
        break;
      case "pending":
        // DURABLE, AND THE VERDICT IS ON ITS POSITION: the cells stay pending
        // until the store's history says what the applier decided.
        void this.verdictAt(write, settles, result.position, !again);
        break;
      case "unknown":
        // KEPT, VALUES AND ALL, for a Retry under the same key, which the
        // engine applies once whether or not the first attempt landed. Where
        // none is offered, the answer's own "Try again" would promise that
        // Retry, and sent again the write would be a new one.
        said = this.offersRetry ? result : { ...result, reason: NEW_IF_SENT_AGAIN };
        this.unconfirmed(write, settles, said.reason);
        this.keepForRetry(write);
        break;
      default:
        if (!again) {
          this.reverted(write);
          this.failed(write, settles, result.reason);
          break;
        }
        // THE KEY SENT AGAIN WAS REFUSED, which says nothing of an earlier
        // sending: kept for a Retry only past a spent budget, whose wait can
        // change the answer.
        this.unconfirmed(write, settles, retryRefused("This change", result));
        if (result.verdict === "rate_limited") this.keepForRetry(write);
        else this.letGo(write, retryRefused("A new row", result));
    }
    this.emit();
    return said;
  }

  /** Draws a write as out: its cells' values and the rows it adds, each an entry of its own. */
  private draw(write: Write): void {
    write.drawn = { cells: new Map(), rows: new Map() };
    for (const cell of write.cells) {
      const entry = { value: cell.value, until: 0, unconfirmed: false };
      const key = cellKey(cell.collection, cell.doc, cell.field);
      this.overlay.set(key, entry);
      write.drawn.cells.set(key, entry);
    }
    for (const row of write.rows) {
      const entry = { until: 0, unconfirmed: false };
      const key = docKey(row.collection, row.doc);
      this.adding.set(key, entry);
      write.drawn.rows.set(key, entry);
    }
  }

  /** A write the engine applied: what it drew stays until the documents reach its position. */
  private confirmed(write: Write, position: number): void {
    for (const entry of [...write.drawn.cells.values(), ...write.drawn.rows.values()])
      entry.until = position;
  }

  /** A write the engine refused: what it drew goes, and the cells show what the engine holds. */
  private reverted(write: Write): void {
    for (const [key, entry] of write.drawn.cells)
      if (this.overlay.get(key) === entry) this.overlay.delete(key);
    for (const [key, entry] of write.drawn.rows)
      if (this.adding.get(key) === entry) this.adding.delete(key);
  }

  /**
   * A write nobody could confirm, which may have landed: never reverted, what
   * it drew gives way to the next read of its documents, and its cells say
   * `message`.
   */
  private unconfirmed(
    write: Write,
    settles: ((outcome: SheetSettle) => void)[],
    message: string,
  ): void {
    for (const entry of [...write.drawn.cells.values(), ...write.drawn.rows.values()])
      entry.unconfirmed = true;
    this.failed(write, settles, message);
  }

  /**
   * A write's cells settled as not saved, or not confirmed, each marked with
   * `message` where the holder draws marks ([DataStoreOptions.offersRetry]),
   * and left unmarked where it draws none.
   */
  private failed(write: Write, settles: ((outcome: SheetSettle) => void)[], message: string): void {
    for (const settle of settles) settle({ ok: false, message });
    if (!this.offersRetry)
      for (const { doc, field } of write.cells) this.pending.dismiss(doc, field);
  }

  /**
   * An unconfirmed write whose Retry the engine refused for good: its cells
   * count on the strip that offered the Retry as not confirmed while their
   * marks stand, a new row with no cell is said there as `rowNotice`, and its
   * documents are read now, so the engine's body takes the place of what it
   * drew.
   */
  private letGo(write: Write, rowNotice: string): void {
    for (const { doc, field } of write.cells) {
      const message = this.pending.refusal(doc, field);
      if (message !== undefined)
        this.unconfirmedMarks.set(`${doc}\u0000${field}`, { doc, field, message });
    }
    const said = (row: DocRef) =>
      write.cells.some((c) => c.collection === row.collection && c.doc === row.doc);
    if (!write.rows.every(said)) this.addNoticeText = rowNotice;
    this.readBack(write);
  }

  /**
   * An unconfirmed write a Retry could settle: kept for one where the holder
   * offers it, else read back at once, since nothing will send it again under
   * its key and only the engine's body can settle what it drew. A holder with
   * no Retry draws no strip either, so nothing is counted for one.
   */
  private keepForRetry(write: Write): void {
    if (this.offersRetry) this.unsettled.push(write);
    else this.readBack(write);
  }

  /** Reads each document a write names, so the engine's body takes the place of what it drew. */
  private readBack(write: Write): void {
    for (const { collection, doc } of eachDoc([...write.cells, ...write.rows, ...write.deleted]))
      void this.refreshDoc(collection, doc);
  }

  /**
   * A confirmed write whose push has not come in a few seconds (a socket that
   * dropped as it was answered) reads the documents it wrote, so its overlay
   * gives way to the engine's body rather than standing in for it. In a
   * collection the store holds none of, which no push reaches, this read is
   * what settles it ([settledByRead]).
   */
  private confirmLater(write: Write, position: number): void {
    setTimeout(() => {
      if (this.stopped) return;
      for (const { collection, doc } of eachDoc([...write.cells, ...write.rows])) {
        const version = this.collections.get(collection)?.versions.get(doc) ?? 0;
        if (version < position) void this.refreshDoc(collection, doc);
      }
    }, CONFIRM_WAIT_MS);
  }

  /** The applier's verdict on a write accepted and not yet applied where it was answered. */
  private async verdictAt(
    write: Write,
    settles: ((outcome: SheetSettle) => void)[],
    position: number,
    record: boolean,
  ): Promise<void> {
    const opID = write.request.key ?? "";
    const first = write.cells[0] ?? write.rows[0];
    let wait = CONFIRM_WAIT_MS;
    for (let attempt = 0; attempt < VERDICT_ATTEMPTS && !this.stopped; attempt++) {
      await new Promise((resolve) => setTimeout(resolve, wait));
      wait = CONFIRM_WAIT_MS;
      if (this.stopped) return;
      let entry: DataHistoryEntry | undefined;
      try {
        const page = await this.socket.query("artifact_data_history", {
          id: this.artifact,
          ...(first ? { collection: first.collection, doc: first.doc } : {}),
          limit: 50,
        });
        entry = page.entries.find((e) => e.op_id === opID);
      } catch (err) {
        // THE HISTORY COULD NOT BE READ THIS TIME, and when it is asked again
        // is the engine's ([historyAgainAfter]); one no wait clears ends the
        // looking now, as the last attempt does.
        const again = historyAgainAfter(err);
        if (again === null) break;
        wait = again;
        continue;
      }
      if (!entry) continue;
      if (entry.verdict === "applied") {
        this.confirmed(write, position);
        for (const settle of settles) settle({ ok: true });
        if (record) {
          this.undoable.push(entry.seq);
          this.redoable.length = 0;
        }
        for (const { collection, doc } of eachDoc([...write.cells, ...write.rows]))
          void this.refreshDoc(collection, doc);
      } else {
        this.reverted(write);
        this.failed(write, settles, dataRefusalText(entry.verdict));
      }
      this.emit();
      return;
    }
    if (this.stopped) return;
    // NO VERDICT CAME BACK in the time this tab waits: the write is kept for
    // a Retry where one is offered, which the engine collapses onto the first
    // if it landed, and read back where none is.
    this.unconfirmed(
      write,
      settles,
      this.offersRetry ? "This change could not be confirmed. Retry it." : NEW_IF_SENT_AGAIN,
    );
    this.keepForRetry(write);
    this.emit();
  }

  /** Undo the reader's own last write on this store, by its place in the history. */
  async undo(): Promise<WriteResult | null> {
    const seq = this.undoable.pop();
    if (seq === undefined) return null;
    const result = resultOf(
      await this.send({
        ...undoData(this.artifact, seq, this.clientID, this.via),
        key: this.newKey(),
      }),
    );
    if (result.verdict === "applied") this.redoable.push(result.seq);
    // NOTHING WAS DECIDED, so the step is the reader's to take again.
    else if (undecided(result)) this.undoable.push(seq);
    this.refreshAll();
    return result;
  }

  /** Undo the reader's last undo. */
  async redo(): Promise<WriteResult | null> {
    const seq = this.redoable.pop();
    if (seq === undefined) return null;
    const result = resultOf(
      await this.send({
        ...undoData(this.artifact, seq, this.clientID, this.via),
        key: this.newKey(),
      }),
    );
    if (result.verdict === "applied") this.undoable.push(result.seq);
    else if (undecided(result)) this.redoable.push(seq);
    this.refreshAll();
    return result;
  }

  private refreshAll(): void {
    for (const name of this.collections.keys()) void this.catchUp(name);
  }

  // ---- listening ---------------------------------------------------------

  subscribe(listener: () => void): () => void {
    this.listeners.add(listener);
    return () => void this.listeners.delete(listener);
  }

  /**
   * Every push's [DataTouch], whether or not this store holds the
   * collections it names: a dashboard reads its store datasets through the
   * engine, as its viewer, and only needs to know when to read them again.
   */
  onTouch(listener: (touch: DataTouch) => void): () => void {
    this.touchListeners.add(listener);
    return () => void this.touchListeners.delete(listener);
  }

  private touched(push: ArtifactDataPush): void {
    if (this.touchListeners.size === 0) return;
    const collections = new Set<string>();
    for (const d of push.deltas ?? []) collections.add(d.collection);
    for (const k of push.keys ?? []) collections.add(k.collection);
    const touch: DataTouch = {
      collections,
      all: push.gone === true || push.resync === true || push.schema === true,
    };
    if (!touch.all && collections.size === 0) return;
    for (const listener of [...this.touchListeners]) listener(touch);
  }

  /** Stop: nothing read or written after this changes anything. */
  stop(): void {
    this.stopped = true;
    this.listeners.clear();
    this.touchListeners.clear();
  }

  private emit(): void {
    for (const listener of [...this.listeners]) listener();
  }
}

/** A write the engine decided nothing about: a spent budget, or an answer nobody could establish. */
function undecided(result: WriteResult): boolean {
  return result.verdict === "rate_limited" || result.verdict === "unknown";
}

/** How long a confirmed write waits for its push before reading what it wrote. */
const CONFIRM_WAIT_MS = 3_000;

/** How many times a pending write's verdict is looked for in the history before it is unconfirmed. */
const VERDICT_ATTEMPTS = 5;

/**
 * What a write nobody could confirm says where no Retry is offered: the same
 * ops sent again are a new write, which the engine applies again if the first
 * landed, never the Retry under the same key that it applies once.
 */
const NEW_IF_SENT_AGAIN = "This change could not be confirmed. Sending it again makes a new one.";

/**
 * How soon a history read that failed is asked again, or null for not at all.
 * One nobody answered, or an answer this tab could not read, keeps the
 * attempts' cadence; an `unavailable` waits what its frame named
 * (`unavailableRetryMs`, null for a zero); any other refusal is the engine's
 * decision, which asking again only repeats.
 */
function historyAgainAfter(err: unknown): number | null {
  if (!(err instanceof QueryError)) return CONFIRM_WAIT_MS;
  const code = queryErrorCode(err.message);
  if (code === "unavailable") return unavailableRetryMs(err.refusal);
  return code === "timeout" || code === "closed" ? CONFIRM_WAIT_MS : null;
}

/** The cells a batch of ops writes, with the value each draws until the engine answers. */
function cellsOf(ops: readonly DataOp[]): Cell[] {
  const out: Cell[] = [];
  for (const op of ops) {
    if ((op.op === "merge" || op.op === "set") && op.fields) {
      for (const [field, value] of Object.entries(op.fields)) {
        out.push({ collection: op.collection, doc: op.doc, field, value });
      }
    }
  }
  return out;
}

/** Each document `refs` name, once. */
function eachDoc(refs: readonly DocRef[]): DocRef[] {
  const out = new Map<string, DocRef>();
  for (const { collection, doc } of refs) out.set(docKey(collection, doc), { collection, doc });
  return [...out.values()];
}

/**
 * What `what` ("This change") says once the engine refused its Retry: that
 * it could not be confirmed and why, never "Not saved", since an earlier
 * sending may have landed, so the applier's verdict is said without that tag.
 */
function retryRefused(
  what: string,
  result: Exclude<WriteResult, { verdict: "applied" | "pending" | "unknown" }>,
): string {
  if (result.verdict === "rate_limited") return `${what} could not be confirmed. ${result.reason}`;
  const why =
    result.reason === dataRefusalText(result.verdict)
      ? dataRefusalReason(result.verdict)
      : result.reason;
  return `${what} could not be confirmed, and sending it again was refused. ${why}`;
}

/** A new row's id: random, and within the document grammar. */
export function rowID(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(12));
  return [...bytes].map((b) => b.toString(16).padStart(2, "0")).join("");
}

/** A keyed answer as the write it was. */
export function resultOf(answer: KeyedAnswer): WriteResult {
  if (answer.kind === "done") {
    const body = answer.body as Partial<DataWriteAnswer>;
    const position = packedPosition(body.position);
    if (answer.pending || body.verdict === "pending") return { verdict: "pending", position };
    return { verdict: "applied", seq: body.seq ?? 0, position };
  }
  if (answer.kind === "unknown") {
    const { text: reason, retryAfterMs } = answer;
    return { verdict: "unknown", reason, ...(retryAfterMs === undefined ? {} : { retryAfterMs }) };
  }
  const err = answer.error;
  if (!err) return { verdict: "invalid", reason: answer.text };
  if (err.status === 429) {
    const wait = throttledWaitMs(err.retryAfterSeconds);
    return {
      verdict: "rate_limited",
      reason: refusedReason(err, answer.text),
      ...(wait !== null ? { retryAfterMs: wait } : {}),
    };
  }
  // THE APPLIER'S VERDICT IN THE READER'S WORDS. Its own detail names the
  // rule for the agent tools (op indices, `if_version`, field keys), which a
  // person can act on none of; a refusal before the log keeps the sheet's
  // own sentence, or the dashboard's reading of the engine's code.
  const verdict = decidedVerdict(err);
  const reason =
    err.body.verdict !== undefined ? dataRefusalText(verdict) : refusedReason(err, answer.text);
  const conflict = Array.isArray(err.body.conflict) ? (err.body.conflict as DataDoc[]) : undefined;
  return { verdict, reason, ...(conflict ? { conflict } : {}) };
}

/** The decided verdicts, as the applier writes them. */
const DECIDED = ["conflict", "invalid", "forbidden", "quota", "gone"] as const;
type Decided = (typeof DECIDED)[number];

/**
 * The verdict a refusal is: the applier's own where the answer carries it,
 * else what the node's refusal before the log means. ONE ANSWER PER MEANING,
 * whichever side of the log decided it: a value the grammar refuses at the
 * edge and one the applier refuses are both `invalid`, so neither a page nor
 * the sheet handles the same refusal two ways. A refusal this build cannot
 * place is `invalid` with the engine's own words, which is how the contract
 * asks an unknown code to be taken.
 */
function decidedVerdict(err: RestError): Decided {
  const said = err.body.verdict;
  if (typeof said === "string" && (DECIDED as readonly string[]).includes(said))
    return said as Decided;
  switch (err.status) {
    case 401:
    case 403:
      return "forbidden";
    case 409:
      // ONE STATUS, FOUR MEANINGS, told apart by the code the engine gives
      // each: the company at its limit, an artifact in the trash (whose data
      // is not written until it is restored), an undo the history cannot
      // make, and somebody else's change.
      switch (err.code) {
        case "quota_exceeded":
          return "quota";
        case "artifact_trashed":
          return "gone";
        case "not_undoable":
          return "invalid";
        default:
          return "conflict";
      }
    case 410:
      return "gone";
    default:
      return "invalid";
  }
}

/**
 * What an undo or a redo the engine did not take says, or null for one it
 * took. Only a CONFLICT is somebody else's change overtaking it; every other
 * refusal (a spent budget, a write the history no longer holds, an answer
 * nobody could establish) says its own reason rather than blaming a
 * collaborator.
 */
export function stepRefusal(result: WriteResult, done: "undone" | "redone"): string | null {
  switch (result.verdict) {
    case "applied":
    case "pending":
      return null;
    case "conflict":
      return `That change was overtaken by another and cannot be ${done}.`;
    default:
      return result.reason;
  }
}

/** What a write refused before the log says on the cell. */
function refusedReason(err: RestError, fallback: string): string {
  if (err.status === 429) return "Too many changes at once. Wait a moment, then try again.";
  if (err.status === 403) return "You can view this but not change it.";
  // THE TRASH IS A STATE AND A PURGE IS FOR GOOD, and the engine answers them
  // apart (409 `artifact_trashed`, 410 `data_gone`): read as one, a person was
  // told a deleted sheet was in a trash nobody could restore it from.
  if (err.status === 409 && err.code === "artifact_trashed")
    return "This artifact is in the trash, so nothing can be changed.";
  if (err.status === 410) return "This artifact was deleted, so nothing can be changed.";
  return fallback;
}
