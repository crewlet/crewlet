// @vitest-environment node
/**
 * Saves, and settling a save whose answer never arrived.
 *
 * What these protect: an unanswered save (status 0 or a 5xx), or a 409 or 412
 * right after one, is never taken as somebody else's write until the line of
 * revisions back to the draft's base has been read; the write landed exactly
 * when a revision in that line has the base as its parent and the write id in
 * its summary, even under a colleague's later save; and a conflicted draft is
 * updated only onto the conflict's revision or a descendant of it, with the
 * engine's derivation of that document.
 */

import { describe, expect, test } from "vitest";
import { fixtureCompany, fixtureDerived } from "./testkit.ts";
import type { ConfigRequest, ConfigTransport, HttpAnswer } from "./transport.ts";
import {
  UPDATE_ANCESTRY_LIMIT,
  classifySave,
  isRevisionOfWrite,
  newWriteId,
  readyToUpdate,
  settleUnknownWrite,
  signedSummary,
  summaryCarries,
  type SaveAttempt,
} from "./writes.ts";

const EDIT: SaveAttempt = {
  writeId: "w1234567",
  mode: "edit",
  baseRevision: "base",
  scope: null,
};
const CREATE: SaveAttempt = {
  writeId: "w7654321",
  mode: "create",
  baseRevision: null,
  scope: null,
};
const signal = new AbortController().signal;

/** Answers `GET /config`, each revision by id, and dry runs, from a script; records every call. */
class Engine implements ConfigTransport {
  calls: string[] = [];
  constructor(
    private readonly script: {
      current?: HttpAnswer;
      revisions?: Record<string, HttpAnswer>;
      send?: HttpAnswer;
    },
  ) {}
  async current(): Promise<HttpAnswer> {
    this.calls.push("current");
    return this.script.current ?? { status: 0, body: null, fromEngine: false };
  }
  async revision(id: string): Promise<HttpAnswer> {
    this.calls.push(`revision ${id}`);
    return (
      this.script.revisions?.[id] ?? { status: 404, body: { error: "not_found" }, fromEngine: true }
    );
  }
  async send(request: ConfigRequest): Promise<HttpAnswer> {
    this.calls.push(
      `${request.method} ${JSON.stringify(request.query)} ${JSON.stringify(request.headers)}`,
    );
    return this.script.send ?? { status: 0, body: null, fromEngine: false };
  }
}

const revision = (parent: string | undefined, summary: string): HttpAnswer => ({
  status: 200,
  body: {
    revision_id: "x",
    summary,
    source: "api",
    created_by: "op",
    created_by_kind: "operator",
    created_at: "t",
    ...(parent ? { parent_revision_id: parent } : {}),
    payload: {},
  },
  fromEngine: true,
});

describe("signing a save", () => {
  test("a write id is a bounded token, and the summary carries it where no sentence does", () => {
    expect(newWriteId({ next: () => "abcdefgh" })).toBe("abcdefgh");
    expect(() => newWriteId({ next: () => "short" })).toThrow(RangeError);
    const summary = signedSummary(" Moved Dev to Sales ", "abcdefgh");
    expect(summary).toBe("Moved Dev to Sales (write abcdefgh)");
    expect(summaryCarries(summary, "abcdefgh")).toBe(true);
    expect(summaryCarries("Mentioned (write abcdefgh) in passing", "abcdefgh")).toBe(false);
    expect(summaryCarries(summary, "abcdefgX")).toBe(false);
  });

  test("the revision of a write has the draft's base as its parent and the write id in its summary", () => {
    const signed = signedSummary("Edit", EDIT.writeId);
    expect(isRevisionOfWrite({ parent_revision_id: "base", summary: signed }, EDIT)).toBe(true);
    expect(isRevisionOfWrite({ parent_revision_id: "other", summary: signed }, EDIT)).toBe(false);
    expect(
      isRevisionOfWrite({ parent_revision_id: "base", summary: "A colleague's save" }, EDIT),
    ).toBe(false);
    expect(isRevisionOfWrite({ summary: signedSummary("Create", CREATE.writeId) }, CREATE)).toBe(
      true,
    );
  });
});

describe("classifySave", () => {
  test("a 201 is saved, with what the engine said about it", () => {
    const derived = fixtureDerived(fixtureCompany());
    expect(
      classifySave(
        {
          status: 201,
          body: { revision_id: "r2", epoch: 7, warnings: null, derived },
          fromEngine: true,
        },
        EDIT,
        false,
      ),
    ).toEqual({
      kind: "saved",
      revisionId: "r2",
      base: "r2",
      epoch: 7,
      warnings: [],
      derived,
    });
  });

  // A LEAD'S NEXT WRITE STANDS ON THE UNIT'S TAG, which the write answers: the
  // company's revision is no precondition on a unit, and taken for one, every
  // check after a lead's save was refused as a conflict.
  test("a lead's 201 leaves the draft on the unit's tag it answered", () => {
    expect(
      classifySave(
        {
          status: 201,
          body: { revision_id: "r2", epoch: 7, warnings: null, derived: null },
          etag: '"units-2f"',
          fromEngine: true,
        },
        { ...EDIT, baseRevision: "units-1a", scope: "eng" },
        false,
      ),
    ).toMatchObject({ kind: "saved", revisionId: "r2", base: "units-2f" });
  });

  test("no answer is unknown, and so is a 409 or 412 right after no answer", () => {
    expect(classifySave({ status: 0, body: null, fromEngine: false }, EDIT, false)).toEqual({
      kind: "unknown",
      currentRevisionId: null,
      detail: "",
    });
    expect(
      classifySave(
        {
          status: 409,
          body: { error: "revision_advanced", current_revision_id: "r2" },
          fromEngine: true,
        },
        EDIT,
        true,
      ),
    ).toEqual({
      kind: "unknown",
      currentRevisionId: "r2",
      detail: "",
    });
    expect(
      classifySave(
        {
          status: 412,
          body: { error: "already_configured", current_revision_id: "r1" },
          fromEngine: true,
        },
        CREATE,
        true,
      ),
    ).toEqual({
      kind: "unknown",
      currentRevisionId: "r1",
      detail: "",
    });
  });

  test("a 5xx is unknown, because the engine stores a revision before it activates it, except a refusal made before storing", () => {
    // A failure after the revision was stored, and a gateway that gave up
    // waiting, both leave a write that may be active.
    for (const answer of [
      {
        status: 500,
        body: { error: "internal_error", detail: "activate the config: timeout" },
        fromEngine: true,
      },
      { status: 502, body: null, fromEngine: true },
      { status: 504, body: "Gateway Timeout", fromEngine: true },
    ]) {
      expect(classifySave(answer, EDIT, false), String(answer.status)).toMatchObject({
        kind: "unknown",
        currentRevisionId: null,
      });
    }
    expect(
      classifySave(
        { status: 500, body: { error: "internal_error", detail: "boom" }, fromEngine: true },
        EDIT,
        false,
      ),
    ).toMatchObject({ detail: "boom" });
    // THE ENGINE'S WORDS ALONE: its sentence where it named no detail, and
    // nothing of a gateway's body, nor a bare code. Mutation: take the detail
    // or the code whoever wrote the answer, and the gateway's words or the
    // code ride as what the answer said.
    expect(
      classifySave(
        {
          status: 500,
          body: { error: "internal_error", message: "The engine failed." },
          fromEngine: true,
        },
        EDIT,
        false,
      ),
    ).toMatchObject({ detail: "The engine failed." });
    expect(
      classifySave(
        {
          status: 504,
          body: { error: "timeout", detail: "Upstream timed out." },
          fromEngine: false,
        },
        EDIT,
        false,
      ),
    ).toMatchObject({ detail: "" });
    // So the next 409 is settled rather than taken for a colleague's save.
    expect(
      classifySave(
        {
          status: 409,
          body: { error: "revision_advanced", current_revision_id: "mine" },
          fromEngine: true,
        },
        EDIT,
        true,
      ),
    ).toMatchObject({ kind: "unknown", currentRevisionId: "mine" });
    // A DRAIN IS THE ONE CERTAIN 5xx, so it is NOT unknown: the drain gate
    // refuses a write before the handler runs, so nothing was stored and
    // there is nothing to settle. Classifying it unknown locked the builder
    // into "the outcome of the last save is not known" and sent it reading
    // the revision chain back for a write that never happened.
    expect(
      classifySave(
        { status: 503, body: { error: "draining", detail: "restarting" }, fromEngine: true },
        EDIT,
        false,
      ),
    ).toMatchObject({ kind: "refused" });
    // AND SO IS A STARTING NODE'S, and one's whose engine is down: its
    // listener refuses every route before the node serves, so the save was
    // never read. Settling it read the revision chain of a node that had not
    // started for a write that never happened.
    for (const error of ["starting", "engine_failed", "engine_stopped"]) {
      expect(
        classifySave({ status: 503, body: { error, detail: "" }, fromEngine: true }, EDIT, false),
      ).toMatchObject({ kind: "refused" });
    }
    // Every other 5xx stays unknown: the engine stores the revision before it
    // activates it, so a failure after that point may have landed.
    expect(
      classifySave(
        { status: 500, body: { error: "internal_error" }, fromEngine: true },
        EDIT,
        false,
      ),
    ).toMatchObject({ kind: "unknown" });
  });

  // THE ENGINE'S `unreadable_body` REFUSED THE SAVE: its body did not reach
  // the engine whole, so no revision was stored and there is nothing to
  // settle. A body the reader could not read leaves the save unknown, under
  // the engine's mark or not ([ConfigAnswer.unread]).
  // Mutation: read the code as the reader's own state, and the refusal is a
  // save settled by reading the revision chain.
  test("the engine's unreadable_body refused the save; a body nobody could read is unknown", () => {
    expect(
      classifySave(
        {
          status: 400,
          body: {
            error: "unreadable_body",
            message: "The request body did not arrive in full. Send it again.",
          },
          fromEngine: true,
        },
        EDIT,
        false,
      ),
    ).toMatchObject({ kind: "refused" });
    expect(
      classifySave(
        {
          status: 400,
          body: {
            detail: "a 400 came back but could not be read, so nothing here knows what it said",
          },
          fromEngine: true,
          unread: true,
        },
        EDIT,
        false,
      ),
    ).toEqual({ kind: "unknown", currentRevisionId: null, detail: "" });
  });

  test("a 409 on a first attempt is a conflict, and a refused document its problems", () => {
    expect(
      classifySave(
        {
          status: 409,
          body: { error: "revision_advanced", current_revision_id: "r2" },
          fromEngine: true,
        },
        EDIT,
        false,
      ),
    ).toEqual({
      kind: "refused",
      outcome: { status: "conflict", reason: "revision_advanced", currentRevisionId: "r2" },
    });
    expect(
      classifySave(
        { status: 400, body: { error: "validation_error", detail: "bad" }, fromEngine: true },
        EDIT,
        true,
      ),
    ).toMatchObject({
      kind: "refused",
      outcome: { status: "problems" },
    });
  });
});

describe("settleUnknownWrite", () => {
  test("landed when the revision a conflict named is this write's", async () => {
    const engine = new Engine({
      revisions: { r2: revision("base", signedSummary("Edit", EDIT.writeId)) },
    });
    expect(await settleUnknownWrite(engine, EDIT, "r2", signal)).toEqual({
      kind: "landed",
      revisionId: "r2",
      activeRevisionId: "r2",
      base: "r2",
    });
    expect(engine.calls).toEqual(["revision r2"]);
  });

  test("landed when a colleague's save already built on it, found by reading back towards the base", async () => {
    const engine = new Engine({
      revisions: {
        r3: revision("r2", "A colleague's save (write zzzzzzzz)"),
        r2: revision("base", signedSummary("Edit", EDIT.writeId)),
      },
    });
    expect(await settleUnknownWrite(engine, EDIT, "r3", signal)).toEqual({
      kind: "landed",
      revisionId: "r2",
      activeRevisionId: "r3",
      base: "r2",
    });
    expect(engine.calls).toEqual(["revision r3", "revision r2"]);

    // A create that landed and was edited since is the first revision of all.
    const created = new Engine({
      revisions: {
        r2: revision("r1", "An edit"),
        r1: revision(undefined, signedSummary("Create", CREATE.writeId)),
      },
    });
    expect(await settleUnknownWrite(created, CREATE, "r2", signal)).toEqual({
      kind: "landed",
      revisionId: "r1",
      activeRevisionId: "r2",
      base: "r1",
    });
  });

  test("not landed once the walk reaches the base without meeting the write, and unknown past the limit", async () => {
    const colleague = new Engine({
      revisions: {
        r3: revision("r2", "Another save"),
        r2: revision("base", "A colleague's save (write zzzzzzzz)"),
      },
    });
    expect(await settleUnknownWrite(colleague, EDIT, "r3", signal)).toEqual({
      kind: "not_landed",
      currentRevisionId: "r3",
    });
    // The base is never read: nothing before it can be this write.
    expect(colleague.calls).toEqual(["revision r3", "revision r2"]);

    const revisions: Record<string, HttpAnswer> = {};
    for (let i = 0; i <= UPDATE_ANCESTRY_LIMIT; i++) {
      revisions[`r${i}`] = revision(`r${i + 1}`, "Somebody else");
    }
    const long = new Engine({ revisions });
    expect(await settleUnknownWrite(long, EDIT, "r0", signal)).toMatchObject({ kind: "unknown" });
    expect(long.calls).toHaveLength(UPDATE_ANCESTRY_LIMIT);
  });

  test("not landed when that revision is a colleague's", async () => {
    const engine = new Engine({
      revisions: { r2: revision("base", "A colleague's save (write zzzzzzzz)") },
    });
    expect(await settleUnknownWrite(engine, EDIT, "r2", signal)).toEqual({
      kind: "not_landed",
      currentRevisionId: "r2",
    });
  });

  test("without a named revision, reads the active one first", async () => {
    const landed = new Engine({
      current: { status: 200, body: {}, etag: '"r3"', fromEngine: true },
      revisions: { r3: revision("base", signedSummary("Edit", EDIT.writeId)) },
    });
    expect(await settleUnknownWrite(landed, EDIT, null, signal)).toEqual({
      kind: "landed",
      revisionId: "r3",
      activeRevisionId: "r3",
      base: "r3",
    });
    expect(landed.calls).toEqual(["current", "revision r3"]);

    const still = new Engine({
      current: { status: 200, body: {}, etag: '"base"', fromEngine: true },
    });
    expect(await settleUnknownWrite(still, EDIT, null, signal)).toEqual({
      kind: "not_landed",
      currentRevisionId: "base",
    });
    expect(still.calls).toEqual(["current"]);
  });

  test("a create that did not land finds no company", async () => {
    const engine = new Engine({
      current: { status: 404, body: { error: "no_active_revision" }, fromEngine: true },
    });
    expect(await settleUnknownWrite(engine, CREATE, null, signal)).toEqual({
      kind: "not_landed",
      currentRevisionId: null,
    });
  });

  test("stays unknown while the engine cannot be asked or does not hold the revision yet", async () => {
    expect(await settleUnknownWrite(new Engine({}), EDIT, null, signal)).toMatchObject({
      kind: "unknown",
    });
    expect(await settleUnknownWrite(new Engine({}), EDIT, "r9", signal)).toEqual({
      kind: "unknown",
      detail: "This node does not hold the active revision yet.",
    });
  });

  // A READ SOMETHING IN FRONT OF THE ENGINE ANSWERED is said as the config
  // surface says one (`unsettledSentence`), never as the engine answering, nor
  // in the gateway's own words; the engine's own refusal keeps its detail.
  // Mutation: word the read from its body alone, as the settle did, and the
  // gateway's 504 reads "The engine answered with status 504."
  test("a settling read a gateway answered is not said as the engine's answer", async () => {
    const gateway = new Engine({
      current: { status: 504, body: { message: "Endpoint request timed out" }, fromEngine: false },
    });
    expect(await settleUnknownWrite(gateway, EDIT, null, signal)).toEqual({
      kind: "unknown",
      detail: "The engine did not answer.",
    });
    const refused = new Engine({
      current: {
        status: 409,
        body: { error: "unreadable_revision", detail: "sealed under a key this node lacks" },
        fromEngine: true,
      },
    });
    expect(await settleUnknownWrite(refused, EDIT, null, signal)).toEqual({
      kind: "unknown",
      detail: "sealed under a key this node lacks",
    });
  });

  // A 404 SOMETHING IN FRONT OF THE ENGINE WROTE names no company and no
  // revision: its code is no word of the engine's ([engineWrote]), so neither
  // settles the write, and the engine's 404 for a route it does not serve
  // holds no revision either. Mutation: read the 404 or its code without the
  // mark, and a gateway's settles a create as not landed, or says this node
  // does not hold the revision.
  test("a settling read a gateway answered 404 settles nothing", async () => {
    const gateway = (error: string) => ({
      status: 404,
      body: { error },
      fromEngine: false,
    });
    expect(
      await settleUnknownWrite(
        new Engine({ current: gateway("no_active_revision") }),
        CREATE,
        null,
        signal,
      ),
    ).toEqual({ kind: "unknown", detail: "The engine did not answer." });
    for (const [what, answer] of [
      ["a gateway's 404", gateway("not_found")],
      [
        "the engine's 404 for a route it does not serve",
        {
          status: 404,
          body: { error: "no_route", message: "Nothing here serves that." },
          fromEngine: true,
        },
      ],
    ] as const) {
      expect(
        await settleUnknownWrite(new Engine({ revisions: { r9: answer } }), EDIT, "r9", signal),
        what,
      ).toEqual({
        kind: "unknown",
        detail: answer.fromEngine ? "Nothing here serves that." : "The engine did not answer.",
      });
    }
  });
});

describe("readyToUpdate", () => {
  const doc = fixtureCompany();
  const derived = fixtureDerived(doc);
  const dryRun: HttpAnswer = {
    status: 200,
    body: { valid: true, base_revision_id: "", warnings: null, derived },
    fromEngine: true,
  };

  test("behind while the node still serves the draft's base", async () => {
    const engine = new Engine({
      current: { status: 200, body: doc, etag: '"base"', fromEngine: true },
    });
    expect(
      await readyToUpdate(engine, { baseRevision: "base", conflictRevisionId: "r2" }, signal),
    ).toEqual({ kind: "behind" });
  });

  test("ready on the conflict's revision, with the engine's derivation of it from a dry run conditional on it", async () => {
    const engine = new Engine({
      current: { status: 200, body: doc, etag: '"r2"', fromEngine: true },
      send: dryRun,
    });
    expect(
      await readyToUpdate(engine, { baseRevision: "base", conflictRevisionId: "r2" }, signal),
    ).toEqual({
      kind: "ready",
      revisionId: "r2",
      document: doc,
      derived,
    });
    expect(engine.calls).toEqual(["current", 'PATCH {"dry_run":"true"} {"If-Match":"\\"r2\\""}']);
  });

  test("ready on a descendant of the conflict's revision, behind on a revision that does not descend from it", async () => {
    const descendant = new Engine({
      current: { status: 200, body: doc, etag: '"r4"', fromEngine: true },
      revisions: { r4: revision("r3", "later"), r3: revision("r2", "later") },
      send: dryRun,
    });
    expect(
      await readyToUpdate(descendant, { baseRevision: "base", conflictRevisionId: "r2" }, signal),
    ).toMatchObject({
      kind: "ready",
      revisionId: "r4",
    });

    const sibling = new Engine({
      current: { status: 200, body: doc, etag: '"s1"', fromEngine: true },
      revisions: { s1: revision("base", "raced") },
      send: dryRun,
    });
    expect(
      await readyToUpdate(sibling, { baseRevision: "base", conflictRevisionId: "r2" }, signal),
    ).toEqual({ kind: "behind" });
  });

  test("gives up after the ancestry limit rather than walking the whole history", async () => {
    const revisions: Record<string, HttpAnswer> = {};
    for (let i = 0; i < UPDATE_ANCESTRY_LIMIT + 5; i++)
      revisions[`n${i}`] = revision(`n${i + 1}`, "later");
    const engine = new Engine({
      current: { status: 200, body: doc, etag: '"n0"', fromEngine: true },
      revisions,
      send: dryRun,
    });
    expect(
      await readyToUpdate(engine, { baseRevision: "base", conflictRevisionId: "r2" }, signal),
    ).toEqual({ kind: "behind" });
    expect(engine.calls.filter((c) => c.startsWith("revision"))).toHaveLength(
      UPDATE_ANCESTRY_LIMIT,
    );
  });

  test("unknown when the document cannot be read or moved again while it was", async () => {
    expect(
      await readyToUpdate(
        new Engine({}),
        { baseRevision: "base", conflictRevisionId: "r2" },
        signal,
      ),
    ).toMatchObject({
      kind: "unknown",
    });
    const moved = new Engine({
      current: { status: 200, body: doc, etag: '"r2"', fromEngine: true },
      send: {
        status: 409,
        body: { error: "revision_advanced", current_revision_id: "r3" },
        fromEngine: true,
      },
    });
    expect(
      await readyToUpdate(moved, { baseRevision: "base", conflictRevisionId: "r2" }, signal),
    ).toMatchObject({
      kind: "unknown",
      detail: expect.stringContaining("changed again"),
    });
  });
});

// A LEAD READS NO REVISION HISTORY: their save is settled, and their draft
// updated, from the unit they edit alone (see the module doc).
describe("a lead's draft", () => {
  const LEAD: SaveAttempt = { ...EDIT, baseRevision: "units-base", scope: "eng" };
  const unit = (goal: string) => ({
    name: "Engineering",
    id: "eng",
    roles: [{ name: "Dev", goal }],
  });
  const sent = { name: "Acme", units: [unit("Ship")] };
  const read = (etag: string, goal: string): HttpAnswer => ({
    status: 200,
    body: { name: "Acme", units: [unit(goal)] },
    etag: `"${etag}"`,
    fromEngine: true,
  });

  test("a save is settled by reading its unit back, and never by the revision history", async () => {
    const still = new Engine({ current: read("units-base", "Build") });
    expect(await settleUnknownWrite(still, LEAD, null, signal, sent)).toEqual({
      kind: "not_landed",
      currentRevisionId: "units-base",
    });
    // FOUND BY ITS UNIT, it names no revision: the draft stands on the unit's
    // tag, and no revision is followed after it.
    const mine = new Engine({ current: read("units-2", "Ship") });
    expect(await settleUnknownWrite(mine, LEAD, "r2", signal, sent)).toEqual({
      kind: "landed",
      revisionId: null,
      activeRevisionId: null,
      base: "units-2",
    });
    const theirs = new Engine({ current: read("units-2", "Grow") });
    expect(await settleUnknownWrite(theirs, LEAD, "r2", signal, sent)).toEqual({
      kind: "not_landed",
      currentRevisionId: "units-2",
    });
    // A save a previous visit sent has no draft to compare: a newer company is
    // offered as an update rather than taken for the save.
    const resumed = new Engine({ current: read("units-2", "Ship") });
    expect(await settleUnknownWrite(resumed, LEAD, null, signal)).toEqual({
      kind: "not_landed",
      currentRevisionId: "units-2",
    });
    for (const engine of [still, mine, theirs, resumed]) {
      expect(engine.calls).toEqual(["current"]);
    }
  });

  test("an update stands on the unit the node serves, described by its dry run and walked by nothing", async () => {
    const derived = fixtureDerived({ name: "Acme", units: [unit("Grow")] });
    const engine = new Engine({
      current: read("units-3", "Grow"),
      // THE DRY RUN NAMES THE COMPANY'S REVISION, never the unit's tag.
      send: {
        status: 200,
        body: { valid: true, base_revision_id: "r3", derived },
        fromEngine: true,
      },
    });
    expect(
      await readyToUpdate(
        engine,
        { baseRevision: "units-base", conflictRevisionId: null },
        signal,
        "eng",
      ),
    ).toEqual({
      kind: "ready",
      revisionId: "units-3",
      document: { name: "Acme", units: [unit("Grow")] },
      derived,
    });
    expect(engine.calls).toEqual([
      "current",
      'PUT {"dry_run":"true"} {"If-Match":"\\"units-3\\""}',
    ]);
    const behind = new Engine({ current: read("units-base", "Build") });
    expect(
      await readyToUpdate(
        behind,
        { baseRevision: "units-base", conflictRevisionId: null },
        signal,
        "eng",
      ),
    ).toEqual({ kind: "behind" });
  });
});
