// @vitest-environment node
/**
 * One artifact's datastore on this tab: reads and pushes converge by version
 * whatever order they land in, and a reader's own edit is drawn at once and
 * settled honestly by what the engine answered (D23).
 */

import { afterEach, describe, expect, test, vi } from "vitest";
import {
  QueryError,
  RestError,
  type DataDoc,
  type DataDocPage,
  type LiveSocket,
} from "~/protocol/index.ts";
import { RETRY_AFTER_MAX_MS, UNAVAILABLE_RETRY_MS } from "~/contract/retry.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import type { KeyedAnswer, KeyedRequest } from "../keyedWrite.ts";
import {
  ArtifactDataStore,
  packedPosition,
  resultOf,
  stepRefusal,
  type DataStoreOptions,
} from "./datastore.ts";

afterEach(() => {
  vi.useRealTimers();
});

const actor = { name: "maya", kind: "human" };

function doc(
  id: string,
  version: number,
  fields: Record<string, unknown>,
  deleted = false,
): DataDoc {
  return {
    collection: "rows",
    id,
    fields,
    version,
    ...(deleted ? { deleted: true } : {}),
    created_by: actor,
    created_at: "2026-10-18T10:00:00Z",
    updated_by: actor,
    updated_at: "2026-10-18T10:00:00Z",
  };
}

function page(docs: DataDoc[], through: number): DataDocPage {
  return {
    docs,
    through,
    position: { stream: "data", generation: 0, seq: through },
    complete: true,
  };
}

/**
 * A store over a socket whose collection read answers `read`, a one-document
 * read `readDoc`, a history that holds no verdict, and a write the suite
 * decides; held, unless `holder` says otherwise, as a sheet holds it, offering
 * a Retry.
 */
function store(
  read: () => Promise<DataDocPage>,
  write: (req: KeyedRequest) => Promise<KeyedAnswer>,
  schema: unknown = {},
  readDoc: (id: string) => Promise<DataDoc> = async () => {
    throw new Error("not asked in this suite");
  },
  holder: Pick<DataStoreOptions, "offersRetry"> = { offersRetry: true },
) {
  const query = vi.fn(async (kind: string, params?: { doc?: string }) => {
    if (kind === "artifact_data") return read();
    if (kind === "artifact_data_schema") return schema;
    if (kind === "artifact_data_doc") return readDoc(params?.doc ?? "");
    if (kind === "artifact_data_history") return { entries: [] };
    return {};
  });
  const sent: KeyedRequest[] = [];
  let n = 0;
  const s = new ArtifactDataStore({
    artifact: "a1",
    socket: { query } as unknown as LiveSocket,
    via: { via: "dashboard" },
    clientID: "client-1",
    newKey: () => `key-${++n}`,
    write: async (req) => {
      sent.push(req);
      return write(req);
    },
    ...holder,
  });
  return { s, sent, query };
}

/** The documents a store read one by one, in the order it asked. */
const docReads = (query: ReturnType<typeof store>["query"]) =>
  query.mock.calls.filter(([kind]) => kind === "artifact_data_doc").map(([, p]) => p?.doc);

const applied = (seq: number, position: number): KeyedAnswer => ({
  kind: "done",
  pending: false,
  body: { verdict: "applied", seq, position: { generation: 0, seq: position } },
});

const fieldsOf = (s: ArtifactDataStore, id: string) =>
  s.docsOf("rows").find((d) => d.doc.id === id);

describe("a new row", () => {
  const SCHEMA = {
    role: "editor",
    collections: [
      {
        name: "rows",
        create: "contributor",
        columns: [
          { key: "task", label: "Task", type: "text", required: true },
          { key: "state", label: "State", type: "text", required: true, default: "open" },
          { key: "note", label: "Note", type: "text" },
        ],
      },
    ],
  };
  const refusedInvalid = (detail: string): KeyedAnswer => ({
    kind: "refused",
    text: "Refused",
    stale: false,
    error: new RestError(422, { error: "invalid", detail }),
  });

  test("with a required column empty writes nothing until the column holds a value", async () => {
    const { s, sent } = store(
      async () => page([], 1),
      async () => applied(2, 2),
      SCHEMA,
    );
    await s.loadSchema();
    await s.load("rows");
    const id = s.addRow("rows");
    // Drawn at once, nothing sent: the engine would refuse it.
    expect(fieldsOf(s, id)?.fields).toEqual({});
    expect(s.draftsOf("rows")).toEqual([{ id, missing: ["task"] }]);
    await s.edit("rows", [{ rowId: id, field: "note", value: "typed first" }]);
    expect(sent).toHaveLength(0);
    expect(fieldsOf(s, id)?.fields).toEqual({ note: "typed first" });
    // A column with a default is the engine's to fill, so this completes it.
    await s.edit("rows", [{ rowId: id, field: "task", value: "Write it" }]);
    await afterMicrotasks();
    expect(sent).toHaveLength(1);
    expect(s.draftsOf("rows")).toEqual([]);
    expect(fieldsOf(s, id)?.fields).toEqual({ note: "typed first", task: "Write it" });
    s.stop();
  });

  test("whose filled-in write is refused goes back to being a draft, values and reason kept", async () => {
    const { s, sent } = store(
      async () => page([], 1),
      async () => refusedInvalid("task is too long"),
      SCHEMA,
    );
    await s.loadSchema();
    await s.load("rows");
    const id = s.addRow("rows");
    await s.edit("rows", [{ rowId: id, field: "task", value: "Write it" }]);
    await afterMicrotasks();
    expect(sent).toHaveLength(1);
    expect(s.isDraft("rows", id)).toBe(true);
    expect(fieldsOf(s, id)?.fields).toEqual({ task: "Write it" });
    expect(s.pending.sync(false).refused).toBe(1);
    s.stop();
  });

  test("with nothing required is written at once, and a refusal is held, never read as saved", async () => {
    const { s, sent } = store(
      async () => page([], 1),
      async () => ({
        kind: "refused",
        text: "Refused",
        stale: false,
        error: new RestError(409, {
          error: "quota_exceeded",
          verdict: "quota",
          detail: "This sheet is full.",
        }),
      }),
      { role: "editor", collections: [{ name: "rows", create: "contributor", columns: [] }] },
    );
    await s.loadSchema();
    await s.load("rows");
    const id = s.addRow("rows");
    expect(sent).toHaveLength(1);
    await afterMicrotasks();
    expect(s.addNotice).not.toBeNull();
    // The row it drew goes, and the reason stays until the reader dismisses it.
    expect(fieldsOf(s, id)).toBeUndefined();
    expect(s.addNotice).toMatch(/^Not saved: /);
    s.dismissAddNotice();
    expect(s.addNotice).toBeNull();
    s.stop();
  });

  test("a draft is let go with no write", async () => {
    const { s, sent } = store(
      async () => page([], 1),
      async () => applied(2, 2),
      SCHEMA,
    );
    await s.loadSchema();
    await s.load("rows");
    const id = s.addRow("rows");
    s.discardDraft("rows", id);
    expect(fieldsOf(s, id)).toBeUndefined();
    expect(sent).toHaveLength(0);
    s.stop();
  });
});

describe("reading", () => {
  test("a push newer than the read wins, and a stale one never brings a deleted row back", async () => {
    let release: (p: DataDocPage) => void = () => {};
    const { s } = store(
      () => new Promise((resolve) => (release = resolve)),
      async () => applied(1, 1),
    );
    const loading = s.load("rows");
    // A PUSH LANDS WHILE THE READ IS OUT: r1 moved to version 5.
    s.applyPush({
      artifact: "a1",
      deltas: [
        {
          collection: "rows",
          doc: "r1",
          version: 5,
          body: { name: "Pushed" },
          read: "all",
          created_by: "maya",
          updated_by: actor,
          updated_at: "2026-10-18T10:01:00Z",
        },
      ],
    });
    release(page([doc("r1", 3, { name: "Read" }), doc("r2", 4, { name: "Two" })], 4));
    await loading;
    expect(fieldsOf(s, "r1")?.fields).toEqual({ name: "Pushed" });

    // r2 IS DELETED at 6, and an older delta for it arrives after.
    s.applyPush({
      artifact: "a1",
      deltas: [
        {
          collection: "rows",
          doc: "r2",
          version: 6,
          deleted: true,
          read: "all",
          created_by: "maya",
          updated_by: actor,
          updated_at: "2026-10-18T10:02:00Z",
        },
      ],
    });
    s.applyPush({
      artifact: "a1",
      deltas: [
        {
          collection: "rows",
          doc: "r2",
          version: 4,
          body: { name: "Two" },
          read: "all",
          created_by: "maya",
          updated_by: actor,
          updated_at: "2026-10-18T10:00:00Z",
        },
      ],
    });
    expect(fieldsOf(s, "r2")).toBeUndefined();
  });

  test("a paged read adopts its through only once the last page is in, and the lowest one", async () => {
    const answers: (DataDocPage | Error)[] = [
      // A WHOLE READ OF TWO PAGES: the second was read later, at 12.
      { ...page([doc("r1", 3, { name: "One" })], 10), after: "p2" },
      page([doc("r2", 11, { name: "Two" })], 12),
      // A CATCH-UP FROM 10 whose second page fails.
      { ...page([doc("r3", 13, { name: "Three" })], 13), after: "p2" },
      new Error("the socket dropped"),
      // AND THE NEXT ONE.
      page([], 15),
    ];
    const asked: Record<string, unknown>[] = [];
    const query = vi.fn(async (kind: string, params: Record<string, unknown>) => {
      if (kind !== "artifact_data") return {};
      asked.push(params);
      const next = answers.shift();
      if (!next || next instanceof Error) throw next ?? new Error("not scripted");
      return next;
    });
    const s = new ArtifactDataStore({
      artifact: "a1",
      socket: { query } as unknown as LiveSocket,
      via: { via: "dashboard" },
      clientID: "client-1",
      newKey: () => "key",
      write: async () => applied(1, 1),
      offersRetry: true,
    });
    await s.load("rows");
    await s.catchUp("rows");
    expect(asked[2]).toMatchObject({ since: 10 });
    await s.catchUp("rows");
    expect(asked[4]).toMatchObject({ since: 10 });
    expect(asked[4]).not.toHaveProperty("cursor");
    expect(fieldsOf(s, "r3")?.fields).toEqual({ name: "Three" });
  });

  test("a refused read says it failed; a fault of the dashboard's own also reaches the console", async () => {
    const refused = store(
      async () => {
        throw new QueryError("query_failed");
      },
      async () => applied(1, 1),
    );
    await refused.s.load("rows");
    expect(refused.s.view("rows")).toMatchObject({ status: "failed" });
    // A page the dashboard cannot read (a `docs` that came back null) is no
    // refusal of the engine's: the view says the read failed, and the fault
    // is not swallowed.
    const broken = store(
      async () => ({ ...page([], 1), docs: null }) as unknown as DataDocPage,
      async () => applied(1, 1),
    );
    await expect(broken.s.load("rows")).rejects.toThrow(TypeError);
    expect(broken.s.view("rows")).toMatchObject({ status: "failed" });
  });

  test("the packed position is the generation above the sequence", () => {
    expect(packedPosition({ stream: "data", generation: 2, seq: 7 })).toBe(2 * 2 ** 40 + 7);
    expect(packedPosition(undefined)).toBe(0);
  });
});

/**
 * WHERE A PENDING WRITE'S VERDICT IS LOOKED FOR: a write the engine took and
 * has not applied where it answered settles on the store's history, read
 * every three seconds, five times. A read the node refused is asked again on
 * the engine's wait, never the cadence: one it could not answer yet after the
 * wait its frame named, and a refusal no wait clears not at all, the write
 * then offered for a Retry. One nobody answered keeps the cadence.
 */
describe("a pending write's verdict", () => {
  /** Every three seconds, the store's cadence between looks. */
  const LOOK_MS = 3_000;
  const landed = { op_id: "key-1", verdict: "applied", seq: 12 };

  /**
   * A store whose write comes back pending, and whose nth history read
   * answers `history(n)`; held as a sheet holds it, offering a Retry.
   */
  function pendingStore(history: (n: number) => unknown) {
    let reads = 0;
    const query = vi.fn(async (kind: string) => {
      if (kind === "artifact_data") return page([doc("r1", 3, { name: "Old" })], 3);
      if (kind === "artifact_data_history") {
        const answer = history(reads++);
        if (answer instanceof Error) throw answer;
        return { entries: [answer], floor: 0, position: { generation: 0, seq: 12 } };
      }
      return {};
    });
    const s = new ArtifactDataStore({
      artifact: "a1",
      socket: { query } as unknown as LiveSocket,
      via: { via: "dashboard" },
      clientID: "client-1",
      newKey: () => "key-1",
      write: async () => ({
        kind: "done",
        pending: true,
        body: { position: { generation: 0, seq: 9 } },
      }),
      offersRetry: true,
    });
    return { s, reads: () => reads };
  }

  /** The node's `unavailable`, naming `retryAfter` seconds as its frame does, or nothing. */
  const notYet = (retryAfter: number | null) =>
    new QueryError(
      "unavailable",
      retryAfter === null ? null : { code: null, detail: null, retryAfter },
    );

  /** Writes a cell that comes back pending, and runs the time given. */
  async function writePending(s: ArtifactDataStore, ms: number) {
    await s.load("rows");
    await s.edit("rows", [{ rowId: "r1", field: "name", value: "New" }]);
    await vi.advanceTimersByTimeAsync(ms);
  }

  // THE NODE'S WAIT, NOT THE CADENCE. Mutation: look again on the three
  // seconds after an `unavailable` and the second read goes early.
  test.each([
    ["seven seconds named", notYet(7), 7_000],
    ["a backlog's two minutes, bounded", notYet(120), RETRY_AFTER_MAX_MS],
    ["no wait named at all", notYet(null), UNAVAILABLE_RETRY_MS],
  ])("is looked for again after %s", async (_what, refused, wait) => {
    vi.useFakeTimers();
    const { s, reads } = pendingStore((n) => (n === 0 ? refused : landed));
    await writePending(s, LOOK_MS);
    expect(reads()).toBe(1);
    await vi.advanceTimersByTimeAsync(wait - 1);
    expect(reads()).toBe(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(reads()).toBe(2);
    await afterMicrotasks();
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "New" }, pending: false });
    s.stop();
  });

  // A REFUSAL NO WAIT CLEARS IS NOT ASKED AGAIN: a zero, or a decision such
  // as a grant taken away, offers the write for a Retry at once. Mutation:
  // read every failed read as the cadence and four more reads go out.
  test.each([
    ["the node saying no wait will help", notYet(0)],
    ["a refusal on authority", new QueryError("unauthorized")],
  ])("is offered for a Retry at once on %s", async (_what, refused) => {
    vi.useFakeTimers();
    const { s, reads } = pendingStore(() => refused);
    await writePending(s, LOOK_MS);
    await vi.advanceTimersByTimeAsync(10 * LOOK_MS);
    expect(reads()).toBe(1);
    expect(s.unsettledCount).toBe(1);
    expect(s.pending.refusal("r1", "name")).toBe("This change could not be confirmed. Retry it.");
    s.stop();
  });

  // ONE NOBODY ANSWERED keeps the cadence: the socket's own deadline says
  // nothing of the node. Mutation: stop on it and the second read never goes.
  test("is looked for again on the cadence after a read nobody answered", async () => {
    vi.useFakeTimers();
    const { s, reads } = pendingStore((n) => (n === 0 ? new QueryError("timeout") : landed));
    await writePending(s, LOOK_MS);
    await vi.advanceTimersByTimeAsync(LOOK_MS - 1);
    expect(reads()).toBe(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(reads()).toBe(2);
    s.stop();
  });
});

describe("an edit", () => {
  test("is drawn at once, pending, and gives way to the engine's body once it catches up", async () => {
    vi.useFakeTimers();
    let answer: (a: KeyedAnswer) => void = () => {};
    const { s, sent } = store(
      async () => page([doc("r1", 3, { name: "Old" })], 3),
      () => new Promise((resolve) => (answer = resolve)),
    );
    await s.load("rows");
    const writing = s.edit("rows", [{ rowId: "r1", field: "name", value: "New" }]);
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "New" }, pending: true });
    expect(sent[0]).toMatchObject({ key: "key-1" });

    answer(applied(11, 9));
    await writing;
    // CONFIRMED, and still drawn over the old body until the document reaches the write.
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "New" }, pending: false });
    s.applyPush({
      artifact: "a1",
      deltas: [
        {
          collection: "rows",
          doc: "r1",
          version: 9,
          body: { name: "New, as stored" },
          read: "all",
          created_by: "maya",
          updated_by: actor,
          updated_at: "2026-10-18T10:03:00Z",
        },
      ],
    });
    expect(fieldsOf(s, "r1")?.fields).toEqual({ name: "New, as stored" });
    s.stop();
  });

  test("the engine refused reverts the cell and says why on it", async () => {
    const { s } = store(
      async () => page([doc("r1", 3, { name: "Old" })], 3),
      async () => ({
        kind: "refused",
        text: "Refused",
        stale: false,
        error: new RestError(409, {
          error: "write_refused",
          verdict: "forbidden",
          detail: "Only the reviewer sets this.",
        }),
      }),
    );
    await s.load("rows");
    await s.edit("rows", [{ rowId: "r1", field: "name", value: "New" }]);
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "Old" }, pending: false });
    expect(s.pending.refusal("r1", "name")).toBe("Not saved: you cannot change this.");
  });

  test("of long text names the version it edited, which the engine requires", async () => {
    const { s, sent } = store(
      async () => page([doc("r1", 3, { name: "Gate", notes: "Old" })], 3),
      async () => applied(4, 4),
      {
        collections: [
          {
            name: "rows",
            columns: [
              { key: "name", label: "Name", type: "text" },
              { key: "notes", label: "Notes", type: "longtext" },
            ],
          },
        ],
      },
    );
    await s.loadSchema();
    await s.load("rows");
    await s.edit("rows", [{ rowId: "r1", field: "notes", value: "New" }]);
    await s.edit("rows", [{ rowId: "r1", field: "name", value: "Renamed" }]);
    const ops = sent.map((req) => (req.body as { ops: { if_version?: number }[] }).ops[0]);
    expect(ops[0]).toMatchObject({ op: "merge", doc: "r1", if_version: 3 });
    // A SHORT VALUE IS NOT GUARDED: the engine merges it field by field.
    expect(ops[1]).not.toHaveProperty("if_version");
    s.stop();
  });

  // EACH WRITE SETTLES ONLY WHAT IT DREW: an earlier edit of a cell, refused
  // or applied with its push in, leaves a later edit's value drawn while
  // that one is out.
  // Mutation: settle whatever is drawn at the earlier write's cells, and the
  // cell reads "Old" after the refusal, or "A" after the push, under the
  // later edit's pending mark.
  test.each([
    [
      "refused",
      {
        kind: "refused",
        text: "Refused",
        stale: false,
        error: new RestError(422, { error: "invalid", verdict: "invalid" }),
      } as KeyedAnswer,
    ],
    ["applied", applied(4, 4)],
  ])("%s, leaves a later edit of the same cell drawn", async (_, earlier) => {
    const answers: ((a: KeyedAnswer) => void)[] = [];
    const { s } = store(
      async () => page([doc("r1", 3, { name: "Old" })], 3),
      () => new Promise((resolve) => answers.push(resolve)),
    );
    await s.load("rows");
    vi.useFakeTimers();
    const a = s.edit("rows", [{ rowId: "r1", field: "name", value: "A" }]);
    const b = s.edit("rows", [{ rowId: "r1", field: "name", value: "B" }]);
    answers[0]?.(earlier);
    await a;
    if (earlier.kind === "done") {
      s.applyPush({
        artifact: "a1",
        deltas: [
          {
            collection: "rows",
            doc: "r1",
            version: 4,
            body: { name: "A" },
            read: "all",
            created_by: "maya",
            updated_by: actor,
            updated_at: "2026-10-18T10:03:00Z",
          },
        ],
      });
    }
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "B" }, pending: true });
    answers[1]?.(applied(5, 5));
    await b;
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "B" }, pending: false });
    s.stop();
  });

  test("whose outcome nobody knows is kept, and Retry sends exactly it again", async () => {
    const answers: KeyedAnswer[] = [
      { kind: "unknown", key: "key-1", text: "The engine could not be reached." },
    ];
    const { s, sent } = store(
      async () => page([doc("r1", 3, { name: "Old" })], 3),
      async () => answers.shift() ?? applied(12, 10),
    );
    await s.load("rows");
    vi.useFakeTimers();
    await s.edit("rows", [{ rowId: "r1", field: "name", value: "New" }]);
    expect(s.unsettledCount).toBe(1);
    expect(fieldsOf(s, "r1")?.fields).toEqual({ name: "New" });
    await s.retry();
    expect(s.unsettledCount).toBe(0);
    expect(sent).toHaveLength(2);
    expect(sent[1]).toBe(sent[0]);
    s.stop();
  });
});

// WHAT A CONFIRMED WRITE DREW STANDS UNTIL THE ENGINE'S DOCUMENT REACHES IT:
// the version the store keeps, where it holds the collection; where it holds
// none of it (a page that writes rows it never subscribed to, a form), no push
// it applies reaches it, so the read the write makes a few seconds on settles
// it instead, rather than leaving every field and row a page wrote held until
// its frame goes.
describe("a confirmed write", () => {
  const set = (id: string) =>
    ({ op: "set", collection: "rows", doc: id, fields: { name: id } }) as const;
  const gone = async (): Promise<DataDoc> => {
    throw new QueryError("not_found");
  };

  // Seen through a read of the collection started afterwards, which draws a
  // row the store still holds while that read is out. Mutation: settle only by
  // a version the store keeps, and every row the page wrote is still drawn.
  test("in a collection the store holds none of, is held by nobody once read at it", async () => {
    vi.useFakeTimers();
    const answers = [applied(11, 9), applied(12, 10), applied(13, 11)];
    const found: Record<string, () => Promise<DataDoc>> = {
      // AT ITS POSITION, AND NONE THE READER MAY HOLD: each settles it.
      r1: async () => doc("r1", 9, { name: "r1" }),
      r2: gone,
      // BELOW IT, a node that has not applied the write: it stands.
      r3: async () => doc("r3", 8, { name: "before" }),
    };
    let first: (found: DataDocPage) => void = () => {};
    const { s } = store(
      () => new Promise((resolve) => (first = resolve)),
      async () => answers.shift() ?? applied(14, 12),
      {},
      (id) => found[id]!(),
      { offersRetry: false },
    );
    for (const id of ["r1", "r2", "r3"]) await s.write([set(id)]);
    await vi.advanceTimersByTimeAsync(3_000);
    await afterMicrotasks();
    const loading = s.load("rows");
    expect(s.docsOf("rows").map((d) => d.doc.id)).toEqual(["r3"]);
    first(page([], 11));
    await loading;
    s.stop();
  });

  // Mutation: settle a held collection's writes by a read as well, and the
  // new row vanishes on a read that found nothing before the engine has it.
  test("in a collection the store holds, still stands until the version it keeps reaches it", async () => {
    vi.useFakeTimers();
    const answers = [applied(11, 9), applied(12, 10)];
    const found: Record<string, () => Promise<DataDoc>> = {
      r1: async () => doc("r1", 3, { name: "Old" }),
      r2: gone,
    };
    const { s } = store(
      async () => page([doc("r1", 3, { name: "Old" })], 3),
      async () => answers.shift() ?? applied(13, 11),
      {},
      (id) => found[id]!(),
      { offersRetry: false },
    );
    await s.load("rows");
    await s.write([{ op: "merge", collection: "rows", doc: "r1", fields: { name: "New" } }]);
    await s.write([set("r2")]);
    await vi.advanceTimersByTimeAsync(3_000);
    await afterMicrotasks();
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "New" }, pending: false });
    expect(fieldsOf(s, "r2")).toMatchObject({ fields: { name: "r2" }, pending: true });
    const delta = (id: string, version: number, body: Record<string, unknown>) => ({
      collection: "rows",
      doc: id,
      version,
      body,
      read: "all" as const,
      created_by: "maya",
      updated_by: actor,
      updated_at: "2026-10-18T10:03:00Z",
    });
    s.applyPush({
      artifact: "a1",
      deltas: [delta("r1", 9, { name: "New, as stored" }), delta("r2", 10, { name: "r2" })],
    });
    expect(fieldsOf(s, "r1")?.fields).toEqual({ name: "New, as stored" });
    expect(fieldsOf(s, "r2")).toMatchObject({ doc: { version: 10 }, pending: false });
    s.stop();
  });
});

// A WRITE IS KEPT FOR A RETRY ONLY WHERE ITS HOLDER OFFERS ONE. A page's
// bridge offers none (its host mints a key for every call), so a page's write
// nobody could confirm is kept for nobody: its documents are read at once,
// and the page is told that sent again it would be a new write.
describe("a write nobody could confirm", () => {
  const lost: KeyedAnswer = {
    kind: "unknown",
    key: "k",
    text: "Try again. It won’t happen twice.",
  };
  const NEW_IF_SENT_AGAIN = "This change could not be confirmed. Sending it again makes a new one.";
  const edit = { op: "merge", collection: "rows", doc: "r1", fields: { name: "New" } } as const;

  // Mutation: read it back whoever holds the store, and the sheet's drawn
  // value is read away under the Retry it offers.
  test("where its holder offers a Retry, is kept for it, drawn, and read back by nothing", async () => {
    const answers = [lost];
    const { s, sent, query } = store(
      async () => page([doc("r1", 3, { name: "Old" })], 3),
      async () => answers.shift() ?? applied(12, 10),
      {},
      async () => doc("r1", 3, { name: "Old" }),
    );
    await s.load("rows");
    vi.useFakeTimers();
    expect(await s.write([{ ...edit }])).toEqual({ verdict: "unknown", reason: lost.text });
    expect(s.pending.refusal("r1", "name")).toBe(lost.text);
    expect(s.unsettledCount).toBe(1);
    await afterMicrotasks();
    expect(docReads(query)).toEqual([]);
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "New" }, pending: true });
    await s.retry();
    expect(sent.map((r) => r.key)).toEqual(["key-1", "key-1"]);
    expect(s.unsettledCount).toBe(0);
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "New" }, pending: false });
    s.stop();
  });

  // Mutation: keep it for a Retry whoever holds the store, and a page's write
  // waits on one forever, its drawn value pending over the engine's "Old";
  // or pass the answer's own words on, and the page is told to try again as
  // if that were the same write.
  test("where its holder offers none, is kept for nobody: read at once, and said new if sent again", async () => {
    const reads = new Map<string, (found: DataDoc) => void>();
    const { s, sent } = store(
      async () => page([doc("r1", 3, { name: "Old" })], 3),
      async () => lost,
      {},
      (id) => new Promise((resolve) => reads.set(id, resolve)),
      { offersRetry: false },
    );
    await s.load("rows");
    vi.useFakeTimers();
    const said = { verdict: "unknown", reason: NEW_IF_SENT_AGAIN };
    expect(await s.write([{ ...edit }])).toEqual(said);
    const added = { op: "set", collection: "rows", doc: "r2", fields: { name: "Two" } } as const;
    expect(await s.write([{ ...added }])).toEqual(said);
    expect(s.unsettledCount).toBe(0);
    expect(s.unconfirmedCount).toBe(0);
    expect(s.addNotice).toBeNull();
    expect(s.pending.refusal("r1", "name")).toBeUndefined();
    // NEVER REVERTED: what each drew stands, pending, until its read lands.
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "New" }, pending: true });
    expect(fieldsOf(s, "r2")).toMatchObject({ fields: { name: "Two" }, pending: true });
    expect([...reads.keys()]).toEqual(["r1", "r2"]);
    // THE EDIT DID NOT LAND AND THE ROW DID: each is drawn as the engine holds it.
    reads.get("r1")?.(doc("r1", 3, { name: "Old" }));
    reads.get("r2")?.(doc("r2", 5, { name: "Two" }));
    await afterMicrotasks();
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "Old" }, pending: false });
    expect(fieldsOf(s, "r2")).toMatchObject({ doc: { version: 5 }, pending: false });
    await s.retry();
    expect(sent).toHaveLength(2);
    s.stop();
  });

  // A MARK IS KEPT ONLY FOR A HOLDER THAT DRAWS ONE: the sheet and the Data
  // panel say a failed cell's reason beside the Retry they offer, until the
  // reader dismisses it. A page draws no mark and dismisses none, so one kept
  // for it would stand per failed cell for as long as the frame does.
  // Mutation: mark the cells whoever holds the store, and the page's store
  // holds a refusal for each.
  test("where its holder offers none, keeps no mark of a write that failed", async () => {
    const noAccess: KeyedAnswer = {
      kind: "refused",
      text: "Refused.",
      stale: false,
      error: new RestError(403, { error: "forbidden" }),
    };
    const answers = [noAccess, lost];
    const { s } = store(
      async () => page([doc("r1", 3, { name: "Old" })], 3),
      async () => answers.shift()!,
      {},
      async () => doc("r1", 3, { name: "Old" }),
      { offersRetry: false },
    );
    await s.load("rows");
    vi.useFakeTimers();
    expect((await s.write([{ ...edit }])).verdict).not.toBe("applied");
    const other = { op: "merge", collection: "rows", doc: "r1", fields: { owner: "ada" } } as const;
    expect(await s.write([{ ...other }])).toEqual({
      verdict: "unknown",
      reason: NEW_IF_SENT_AGAIN,
    });
    expect(s.pending.refusal("r1", "name")).toBeUndefined();
    expect(s.pending.refusal("r1", "owner")).toBeUndefined();
    expect(s.pending.sync().refused).toBe(0);
    s.stop();
  });

  // A PAGE MAY WRITE ROWS IT NEVER SUBSCRIBED TO, so the store holds none of
  // their collection: what the write drew there gives way once read back all
  // the same, rather than standing until a read nobody makes.
  // Mutation: give way only in a collection the store holds, and a read
  // started later draws the row the write added while that read is out.
  test("where its holder offers none, gives way once read back in a collection it holds none of", async () => {
    let first: (found: DataDocPage) => void = () => {};
    const { s } = store(
      () => new Promise((resolve) => (first = resolve)),
      async () => lost,
      {},
      async (id) => doc(id, 5, { name: "Two" }),
      { offersRetry: false },
    );
    vi.useFakeTimers();
    await s.write([{ op: "set", collection: "rows", doc: "r2", fields: { name: "Two" } }]);
    await afterMicrotasks();
    const loading = s.load("rows");
    expect(s.docsOf("rows")).toEqual([]);
    first(page([doc("r2", 5, { name: "Two" })], 5));
    await loading;
    expect(fieldsOf(s, "r2")).toMatchObject({ doc: { version: 5 }, pending: false });
    s.stop();
  });

  // Mutation: keep it, or read it back, whoever holds the store, and the
  // other holder's case turns red.
  test.each([
    {
      holder: "a sheet",
      offersRetry: true,
      kept: 1,
      says: "This change could not be confirmed. Retry it.",
      reads: [],
      drawn: { fields: { name: "New" }, pending: true },
    },
    {
      holder: "a page",
      offersRetry: false,
      kept: 0,
      // NO MARK: a page draws none (see "keeps no mark of a write that failed").
      says: undefined,
      reads: ["r1"],
      drawn: { fields: { name: "Old" }, pending: false },
    },
  ])(
    "whose verdict the history never shows, held by $holder, is kept for a Retry only where one is offered",
    async ({ offersRetry, kept, says, reads, drawn }) => {
      const accepted: KeyedAnswer = {
        kind: "done",
        pending: true,
        body: { position: { generation: 0, seq: 9 } },
      };
      const { s, query } = store(
        async () => page([doc("r1", 3, { name: "Old" })], 3),
        async () => accepted,
        {},
        async () => doc("r1", 3, { name: "Old" }),
        { offersRetry },
      );
      await s.load("rows");
      vi.useFakeTimers();
      expect(await s.write([{ ...edit }])).toEqual({ verdict: "pending", position: 9 });
      // EVERY ATTEMPT THE TAB MAKES, on the clock it waits by.
      await vi.advanceTimersByTimeAsync(5 * 3_000);
      await afterMicrotasks();
      expect(query.mock.calls.filter(([kind]) => kind === "artifact_data_history")).toHaveLength(5);
      expect(s.unsettledCount).toBe(kept);
      expect(s.pending.refusal("r1", "name")).toBe(says);
      expect(docReads(query)).toEqual(reads);
      expect(fieldsOf(s, "r1")).toMatchObject(drawn);
      s.stop();
    },
  );
});

describe("a Retry", () => {
  const unknown: KeyedAnswer = { kind: "unknown", key: "k", text: "Try again." };
  const refused = (status: number, body: Record<string, unknown>, wait?: number): KeyedAnswer => ({
    kind: "refused",
    text: "Refused.",
    stale: false,
    error: new RestError(status, body, wait),
  });
  const overBudget = refused(429, { error: "write_budget" }, 1);
  const noAccess = refused(403, { error: "forbidden" });
  /** A sheet a row is added to at once, no column required. */
  const OPEN = {
    role: "editor",
    collections: [{ name: "rows", create: "contributor", columns: [] }],
  };

  /**
   * An edit of r1 and a new row, each answered unknown: two writes kept for a
   * Retry, whose answers follow in `answers`.
   */
  async function unconfirmedPair(
    answers: (KeyedAnswer | Promise<KeyedAnswer>)[],
    readDoc?: (id: string) => Promise<DataDoc>,
  ) {
    const made = store(
      async () => page([doc("r1", 3, { name: "Old" })], 3),
      async () => (await answers.shift()) ?? applied(99, 99),
      OPEN,
      readDoc,
    );
    await made.s.loadSchema();
    await made.s.load("rows");
    vi.useFakeTimers();
    await made.s.edit("rows", [{ rowId: "r1", field: "name", value: "New" }]);
    const id = made.s.addRow("rows");
    await afterMicrotasks();
    expect(made.s.unsettledCount).toBe(2);
    return { ...made, id };
  }

  // A REFUSAL OF THE KEY SENT AGAIN SAYS NOTHING OF AN EARLIER SENDING: the
  // engine takes the write budget before it looks the key up. So the edit
  // and the row that may have landed stay drawn, not confirmed, and a spent
  // budget's wait can change the answer, so Retry is offered again.
  // Mutation: revert a refused Retry as a refused first sending, and the
  // cell reads "Old" again and the row is gone.
  test("refused for a spent write budget is still unconfirmed and offered again, never reverted", async () => {
    const answers = [unknown, unknown, overBudget, overBudget, applied(12, 10), applied(13, 11)];
    const { s, sent, query, id } = await unconfirmedPair(answers);
    await s.retry();
    expect(sent.map((r) => r.key)).toEqual(["key-1", "key-2", "key-1", "key-2"]);
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "New" }, pending: true });
    expect(fieldsOf(s, id)).toMatchObject({ pending: true });
    expect(s.unsettledCount).toBe(2);
    expect(s.pending.refusal("r1", "name")).toBe(
      "This change could not be confirmed. Too many changes at once. Wait a moment, then try again.",
    );
    expect(s.unconfirmedCount).toBe(0);
    expect(s.addNotice).toBeNull();
    expect(query.mock.calls.filter(([kind]) => kind === "artifact_data_doc")).toEqual([]);
    // A RETRY THE ENGINE THEN APPLIES confirms both, under the same keys.
    await s.retry();
    expect(sent.slice(4).map((r) => r.key)).toEqual(["key-1", "key-2"]);
    expect(s.unsettledCount).toBe(0);
    expect(s.pending.refusal("r1", "name")).toBeUndefined();
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "New" }, pending: false });
    expect(fieldsOf(s, id)).toBeDefined();
    s.stop();
  });

  // ASKING AGAIN CANNOT CHANGE A REFUSAL ON ACCESS, so no Retry is offered;
  // the write may still have landed, so nothing is reverted, and the store
  // reads its documents, drawing the engine's body as each read lands.
  // Mutation: revert it as a refused first sending, and the cell reads "Old"
  // before any read and the row is gone; keep it for Retry, and the Retry is
  // offered again; or read nothing, and "New" stands over the engine's "Old".
  test("refused on access lets the write go unconfirmed, never reverted, and draws the engine's body once read", async () => {
    const reads = new Map<string, (found: DataDoc | null) => void>();
    const { s, id } = await unconfirmedPair(
      [unknown, unknown, noAccess, noAccess],
      (doc) =>
        new Promise((resolve, reject) =>
          reads.set(doc, (found) => (found ? resolve(found) : reject(new QueryError("not_found")))),
        ),
    );
    await s.retry();
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "New" }, pending: true });
    expect(fieldsOf(s, id)).toMatchObject({ pending: true });
    expect(s.unsettledCount).toBe(0);
    expect(s.pending.refusal("r1", "name")).toBe(
      "This change could not be confirmed, and sending it again was refused. You can view this but not change it.",
    );
    expect(s.unconfirmedCount).toBe(1);
    expect(s.addNotice).toBe(
      "A new row could not be confirmed, and sending it again was refused. You can view this but not change it.",
    );
    expect([...reads.keys()].sort()).toEqual([id, "r1"].sort());
    // NEITHER LANDED: the cell is drawn as the engine holds it, and the row,
    // which it holds none of, goes.
    reads.get("r1")?.(doc("r1", 3, { name: "Old" }));
    reads.get(id)?.(null);
    await afterMicrotasks();
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "Old" }, pending: false });
    expect(fieldsOf(s, id)).toBeUndefined();
    // THE MARK STAYS UNTIL THE READER DISMISSES IT, and the count with it.
    expect(s.unconfirmedCount).toBe(1);
    s.pending.dismissAll();
    expect(s.unconfirmedCount).toBe(0);
    s.stop();
  });

  // THE APPLIER'S VERDICT ON THE KEY SENT AGAIN IS SAID, never as "Not saved":
  // the retry rule takes every refusal of a key sent again as unconfirmed.
  // Mutation: say the refusal's own reason, and the cell says "Not saved".
  test("refused by the applier says why without saying it was not saved", async () => {
    const conflict = refused(409, { error: "stale_version", verdict: "conflict" });
    const { s } = await unconfirmedPair([unknown, unknown, conflict, conflict], async () =>
      doc("r1", 3, { name: "Old" }),
    );
    await s.retry();
    expect(s.pending.refusal("r1", "name")).toBe(
      "This change could not be confirmed, and sending it again was refused. It changed since it was read.",
    );
    expect(s.unsettledCount).toBe(0);
    s.stop();
  });

  // WHAT A WRITE NOBODY COULD CONFIRM DREW GIVES WAY TO THE ENGINE'S BODY as
  // soon as it is read, by a push or a whole read, while the write is still
  // offered for Retry; the Retry draws it again as it goes.
  // Mutation: keep it over a push, and "New" stands over "Theirs"; over a
  // whole read, and the row the engine holds none of stays; or send a Retry
  // without drawing it, and "Theirs" is drawn while the Retry is out.
  test("gives way to the engine's body once read, and a Retry draws it again", async () => {
    let answer: (a: KeyedAnswer) => void = () => {};
    const out = new Promise<KeyedAnswer>((resolve) => (answer = resolve));
    const { s, id } = await unconfirmedPair([unknown, unknown, out, applied(13, 11)]);
    s.applyPush({
      artifact: "a1",
      deltas: [
        {
          collection: "rows",
          doc: "r1",
          version: 5,
          body: { name: "Theirs" },
          read: "all",
          created_by: "maya",
          updated_by: actor,
          updated_at: "2026-10-18T10:03:00Z",
        },
      ],
    });
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "Theirs" }, pending: false });
    expect(fieldsOf(s, id)).toBeDefined();
    await s.load("rows");
    expect(fieldsOf(s, id)).toBeUndefined();
    expect(s.unsettledCount).toBe(2);
    const retrying = s.retry();
    await afterMicrotasks();
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "New" }, pending: true });
    answer(applied(12, 10));
    await retrying;
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "New" }, pending: false });
    expect(fieldsOf(s, id)).toBeDefined();
    s.stop();
  });

  // AN APPLIED RETRY CONFIRMS WHAT IT DREW, as an applied first sending does:
  // it stands until its document reaches the Retry's position, a version
  // below it included, and gives way to what the engine holds from then on.
  // Mutation: confirm nothing of a Retry the engine applied, and "New" stands
  // over "Theirs" for as long as the store lives.
  test("applied, confirms what it drew, which gives way once its document reaches it", async () => {
    const { s } = await unconfirmedPair([unknown, unknown, applied(12, 10), applied(13, 11)]);
    await s.retry();
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "New" }, pending: false });
    const push = (version: number, name: string) =>
      s.applyPush({
        artifact: "a1",
        deltas: [
          {
            collection: "rows",
            doc: "r1",
            version,
            body: { name },
            read: "all",
            created_by: "maya",
            updated_by: actor,
            updated_at: "2026-10-18T10:03:00Z",
          },
        ],
      });
    push(9, "Older");
    expect(fieldsOf(s, "r1"), "below the Retry's position").toMatchObject({
      fields: { name: "New" },
    });
    push(10, "Theirs");
    expect(fieldsOf(s, "r1"), "at the Retry's position").toMatchObject({
      fields: { name: "Theirs" },
      pending: false,
    });
    s.stop();
  });

  // A FINISHED CATCH-UP READS EVERY DOCUMENT OF ITS COLLECTION: what it
  // carries is the engine's body, and what it leaves out is unchanged. Here
  // the new row landed and the edit did not, and each is drawn so.
  // Mutation: keep what an unconfirmed write drew over a catch-up that left
  // its document out, and "New" stands over the engine's "Old".
  test("gives way to a finished catch-up, carried or not", async () => {
    let read = page([doc("r1", 3, { name: "Old" })], 3);
    const answers = [unknown, unknown];
    const { s } = store(
      async () => read,
      async () => answers.shift() ?? applied(99, 99),
      OPEN,
    );
    await s.loadSchema();
    await s.load("rows");
    vi.useFakeTimers();
    await s.edit("rows", [{ rowId: "r1", field: "name", value: "New" }]);
    const id = s.addRow("rows");
    await afterMicrotasks();
    read = page([doc(id, 5, {})], 5);
    await s.catchUp("rows");
    expect(fieldsOf(s, "r1")).toMatchObject({ fields: { name: "Old" }, pending: false });
    expect(fieldsOf(s, id)).toMatchObject({ doc: { version: 5 }, pending: false });
    expect(s.unsettledCount).toBe(2);
    s.stop();
  });

  // A DELETE IS DRAWN WHEN THE ENGINE HAS IT, a Retry's as a first sending's:
  // the push for a delete whose answer was lost may never come.
  // Mutation: read a deleted row back only after a first sending, and the
  // row a Retry deleted stays drawn.
  test("applied, draws the delete it confirmed", async () => {
    const answers = [unknown, applied(12, 10)];
    const { s } = store(
      async () => page([doc("r1", 3, { name: "Old" })], 3),
      async () => answers.shift() ?? applied(99, 99),
      {},
      async () => {
        throw new QueryError("not_found");
      },
    );
    await s.load("rows");
    vi.useFakeTimers();
    await s.deleteRows("rows", ["r1"]);
    expect(fieldsOf(s, "r1")).toBeDefined();
    await s.retry();
    await afterMicrotasks();
    expect(fieldsOf(s, "r1")).toBeUndefined();
    s.stop();
  });
});

describe("a keyed answer", () => {
  test("is read as the write it was", () => {
    expect(resultOf(applied(4, 9))).toEqual({ verdict: "applied", seq: 4, position: 9 });
    expect(
      resultOf({ kind: "done", pending: true, body: { position: { generation: 0, seq: 9 } } }),
    ).toEqual({ verdict: "pending", position: 9 });
    // THE BODY SAYS PENDING TOO, in the one field that says how a write ended.
    expect(
      resultOf({
        kind: "done",
        pending: false,
        body: { verdict: "pending", position: { generation: 0, seq: 9 } },
      }),
    ).toEqual({ verdict: "pending", position: 9 });
    expect(
      resultOf({
        kind: "refused",
        text: "Slow down",
        stale: false,
        error: new RestError(429, { error: "write_budget" }, 2),
      }),
    ).toEqual({
      verdict: "rate_limited",
      reason: "Too many changes at once. Wait a moment, then try again.",
      retryAfterMs: 2000,
    });
    expect(
      resultOf({
        kind: "refused",
        text: "Moved on",
        stale: true,
        error: new RestError(409, {
          error: "write_refused",
          verdict: "conflict",
          conflict: [doc("r1", 4, {})],
        }),
      }),
    ).toMatchObject({
      verdict: "conflict",
      reason: "Not saved: it changed since it was read.",
      conflict: [{ id: "r1" }],
    });
  });

  // AN UNDECIDED WRITE KEEPS THE ENGINE'S WAIT, the only one a caller may send
  // it again on, and carries none where the engine named none.
  // Mutation: drop the wait from the unknown verdict, and the new sheet's
  // batches can never be sent again on the engine's word.
  test("an unknown answer is unknown with the wait the engine named, and none where it named none", () => {
    expect(
      resultOf({ kind: "unknown", key: "k", text: "Try again.", retryAfterMs: 2_000 }),
    ).toEqual({ verdict: "unknown", reason: "Try again.", retryAfterMs: 2_000 });
    expect(resultOf({ kind: "unknown", key: "k", text: "Try again." })).toEqual({
      verdict: "unknown",
      reason: "Try again.",
    });
  });

  test("is the verdict a refusal before the log means, as the applier would say it", () => {
    const refused = (status: number, body: Record<string, unknown>) =>
      resultOf({
        kind: "refused",
        text: "Refused.",
        stale: false,
        error: new RestError(status, body),
      });
    expect(refused(422, { error: "invalid", detail: "score is a number" })).toEqual({
      verdict: "invalid",
      reason: "Refused.",
    });
    expect(refused(403, { error: "forbidden" })).toEqual({
      verdict: "forbidden",
      reason: "You can view this but not change it.",
    });
    expect(refused(409, { error: "artifact_trashed" })).toEqual({
      verdict: "gone",
      reason: "This artifact is in the trash, so nothing can be changed.",
    });
    expect(refused(410, { error: "data_gone" })).toEqual({
      verdict: "gone",
      reason: "This artifact was deleted, so nothing can be changed.",
    });
    // A QUOTA IS THE APPLIER'S VERDICT and the engine's one 409 for it, read
    // by its code where the verdict is missing — never a conflict.
    expect(refused(409, { error: "quota_exceeded", verdict: "quota" })).toMatchObject({
      verdict: "quota",
    });
    expect(refused(409, { error: "quota_exceeded" })).toMatchObject({ verdict: "quota" });
    expect(refused(409, { error: "stale_version" })).toMatchObject({ verdict: "conflict" });
    expect(refused(409, { error: "not_undoable" })).toMatchObject({ verdict: "invalid" });
    // THE APPLIER'S DETAIL IS NEVER SAID: it names op indices and protocol
    // terms for the agent tools, and the reader is told the verdict in words.
    expect(
      refused(422, {
        error: "invalid",
        verdict: "invalid",
        detail:
          "op 0: notes is long text, written whole only guarded: name the if_version you edited, or append",
      }),
    ).toEqual({
      verdict: "invalid",
      reason: "Not saved: the value does not fit this column.",
    });
  });
});

describe("an undo", () => {
  test("the engine decided nothing about is the reader's to take again", async () => {
    const answers: KeyedAnswer[] = [
      applied(4, 4),
      {
        kind: "refused",
        text: "Slow down",
        stale: false,
        error: new RestError(429, { error: "write_budget" }, 1),
      },
      applied(5, 5),
    ];
    const { s, sent } = store(
      async () => page([], 0),
      async () => answers.shift() ?? applied(9, 9),
    );
    await s.load("rows");
    await s.write([{ op: "merge", collection: "rows", doc: "r1", fields: { name: "New" } }]);
    expect(await s.undo()).toMatchObject({ verdict: "rate_limited" });
    // THE SAME STEP AGAIN, naming the same write: nothing was decided.
    expect(await s.undo()).toMatchObject({ verdict: "applied", seq: 5 });
    expect(sent.slice(1).map((r) => (r.body as { seq: number }).seq)).toEqual([4, 4]);
    expect(await s.undo()).toBeNull();
    s.stop();
  });

  test("says a collaborator overtook it only for a conflict", () => {
    expect(stepRefusal({ verdict: "applied", seq: 1, position: 1 }, "undone")).toBeNull();
    expect(stepRefusal({ verdict: "conflict", reason: "moved" }, "undone")).toBe(
      "That change was overtaken by another and cannot be undone.",
    );
    expect(stepRefusal({ verdict: "rate_limited", reason: "Wait a moment." }, "redone")).toBe(
      "Wait a moment.",
    );
    expect(stepRefusal({ verdict: "invalid", reason: "No longer in the history." }, "undone")).toBe(
      "No longer in the history.",
    );
  });
});
