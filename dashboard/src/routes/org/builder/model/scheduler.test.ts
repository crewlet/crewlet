// @vitest-environment node
/**
 * The dry-run check: its requests, what an answer means, the state machine,
 * the save rules, and the driver under a fake clock and a scripted engine.
 *
 * What these protect: a check sends exactly the write a save would, without a
 * summary; only the answer for the current generation is used; a superseded
 * request is aborted and its late answer dropped; a burst of changes sends one
 * check; an unchecked draft is asked again on the engine's own wait, or with
 * growing delays where the engine never answered, which changes do not
 * shortcut; a conflict, a refused token and a read-only process stop
 * checking until a reset; and saving is refused, held or allowed per status.
 */

import { describe, expect, test } from "vitest";
import { RETRY_AFTER_MAX_MS } from "~/contract/retry.ts";
import type { CompanyDocument } from "~/protocol/index.ts";
import { fromDocument, toDocument, type IndexedDocument } from "./document.ts";
import { ManualClock } from "./testkit.ts";
import {
  CHECK_BACKOFF_BASE_MS,
  CHECK_BACKOFF_MAX_MS,
  CHECK_DEBOUNCE_MS,
  CheckRunner,
  INITIAL_CHECK,
  backoffDelay,
  checkRetry,
  classifyCheck,
  isCurrentAnswer,
  saveRules,
  uncheckedSentence,
  transition,
  type CheckState,
  type SettledCheck,
} from "./scheduler.ts";
import {
  checkRequest,
  etagOfRevision,
  revisionOfEtag,
  saveRequest,
  type ConfigRequest,
  type ConfigTransport,
  type HttpAnswer,
} from "./transport.ts";
import { fixtureCompany, fixtureDerived } from "./testkit.ts";

/** The reader's own sentences for an answer it could not read ([RestError.unread]). */
const MARKED_502 = "a 502 came back but could not be read, so nothing here knows what it said";
const MARKED_403 = "a 403 came back but could not be read, so nothing here knows what it said";
const PROXY_502 = "a 502 came back without the engine's JSON, so something in front of it answered";
const PROXY_504 = "a 504 came back without the engine's JSON, so something in front of it answered";

describe("requests", () => {
  const base = fixtureCompany();
  const draftDoc = (): IndexedDocument => {
    const changed: CompanyDocument = { ...base, name: "Changed" };
    return toDocument(fromDocument(changed));
  };

  test("an edit-mode check is the merge patch a save sends, conditional on the base, without a summary", () => {
    const sent = draftDoc();
    const check = checkRequest({ mode: "edit", baseRevision: "rev-1", base, sent, scope: null });
    expect(check).toEqual({
      method: "PATCH",
      path: "/config",
      query: { dry_run: "true" },
      contentType: "application/merge-patch+json",
      headers: { "If-Match": '"rev-1"' },
      body: { name: "Changed" },
    });
    const save = saveRequest(
      { mode: "edit", baseRevision: "rev-1", base, sent, scope: null },
      "Rename the company (write abc)",
    );
    expect(save).toEqual({
      ...check,
      query: {},
      body: { name: "Changed", _summary: "Rename the company (write abc)" },
    });
  });

  test("a create-mode check puts the whole document, only where no company exists", () => {
    const sent = toDocument(fromDocument({ name: "New", roles: [{ name: "A" }] }));
    expect(
      checkRequest({ mode: "create", baseRevision: null, base: null, sent, scope: null }),
    ).toEqual({
      method: "PUT",
      path: "/config",
      query: { dry_run: "true" },
      contentType: "application/json",
      headers: { "If-None-Match": "*" },
      body: { name: "New", roles: [{ name: "A" }] },
    });
  });

  test("an edit-mode request without its base is a defect", () => {
    expect(() =>
      checkRequest({ mode: "edit", baseRevision: null, base: null, sent: draftDoc(), scope: null }),
    ).toThrow(RangeError);
  });

  test("entity tags name revisions the way the engine matches them", () => {
    expect(etagOfRevision("abc")).toBe('"abc"');
    expect(revisionOfEtag('"abc"')).toBe("abc");
    expect(revisionOfEtag('W/"abc"')).toBe("abc");
    expect(revisionOfEtag("abc")).toBe("abc");
    expect(revisionOfEtag('""')).toBeNull();
    expect(revisionOfEtag(null)).toBeNull();
  });
});

describe("classifyCheck", () => {
  const derived = fixtureDerived(fixtureCompany());

  test("a dry run on the draft's base is clean, carrying its warnings and derivation", () => {
    expect(
      classifyCheck(
        {
          status: 200,
          body: { valid: true, base_revision_id: "r1", warnings: null, derived },
          fromEngine: true,
        },
        "edit",
        "r1",
        null,
      ),
    ).toEqual({ status: "clean", warnings: [], derived });
  });

  test("a dry run that validated against another base is a conflict", () => {
    expect(
      classifyCheck(
        { status: 200, body: { valid: true, base_revision_id: "r2" }, fromEngine: true },
        "edit",
        "r1",
        null,
      ),
    ).toEqual({
      status: "conflict",
      reason: "base_moved",
      currentRevisionId: "r2",
    });
    expect(
      classifyCheck(
        { status: 200, body: { valid: true, base_revision_id: "r2" }, fromEngine: true },
        "create",
        null,
        null,
      ),
    ).toMatchObject({
      status: "conflict",
      reason: "already_configured",
    });
    expect(
      classifyCheck(
        { status: 200, body: { valid: true, base_revision_id: "" }, fromEngine: true },
        "create",
        null,
        null,
      ),
    ).toMatchObject({
      status: "clean",
    });
  });

  // A LEAD'S DRAFT STANDS ON ITS UNIT'S TAG, and the engine holds the check
  // to it (If-Match, refused 412 when the unit moved); the answer's
  // base_revision_id names the company's revision, which never equals it.
  // Compared, every lead's first check read "The configuration changed".
  test("a lead's dry run that passed its unit's precondition is clean", () => {
    expect(
      classifyCheck(
        {
          status: 200,
          body: { valid: true, base_revision_id: "r7", warnings: null, derived },
          fromEngine: true,
        },
        "edit",
        "units-1a",
        "engineering",
      ),
    ).toEqual({ status: "clean", warnings: [], derived });
  });

  test("refusals map to the states that halt, and failures to unchecked, each said apart by why", () => {
    const cases: [HttpAnswer, unknown][] = [
      [
        { status: 401, body: { error: "unauthorized" }, fromEngine: true },
        { status: "guarded", code: "unauthorized" },
      ],
      [
        // NO CODE UNDER THE ENGINE'S MARK, as the reader reads it: unread.
        { status: 403, body: { detail: MARKED_403 }, fromEngine: true, unread: true },
        { status: "unchecked", why: "unread", answerStatus: 403, detail: MARKED_403 },
      ],
      [
        // A PROXY'S 403 in the engine's shape, without the engine's mark: no
        // grant of anybody's, and its code no word of the engine's.
        { status: 403, body: { error: "unauthorized" }, fromEngine: false },
        { status: "unchecked", why: "unanswered", answerStatus: 403, detail: "" },
      ],
      [
        { status: 413, body: { error: "body_too_large" }, fromEngine: false },
        { status: "unchecked", why: "unanswered", answerStatus: 413, detail: "" },
      ],
      // A seat-holder read waiting clears is asked about again, never a
      // problem that keeps Save off until the draft changes.
      [
        {
          status: 503,
          body: { error: "seat_holders_unavailable", detail: "try again", seats: ["sre"] },
          retryHint: 2,
          fromEngine: true,
        },
        { status: "unchecked", why: "unavailable", answerStatus: 503, detail: "try again" },
      ],
      [
        { status: 503, body: { error: "draining", detail: "restarting" }, fromEngine: true },
        { status: "unchecked", why: "draining", answerStatus: 503, detail: "restarting" },
      ],
      [
        { status: 503, body: { error: "starting", detail: "recovering" }, fromEngine: true },
        { status: "unchecked", why: "starting", answerStatus: 503, detail: "recovering" },
      ],
      [
        { status: 503, body: { error: "engine_failed", detail: "in the log" }, fromEngine: true },
        { status: "unchecked", why: "engine_failed", answerStatus: 503, detail: "in the log" },
      ],
      [
        { status: 503, body: { error: "engine_stopped", detail: "since noon" }, fromEngine: true },
        { status: "unchecked", why: "engine_stopped", answerStatus: 503, detail: "since noon" },
      ],
      // NOTHING THE ENGINE WROTE: the reader's own words where it has any,
      // never a code standing in for them. What came back under its mark and
      // could not be read is its own why, never an engine that did not answer.
      [
        { status: 0, body: {}, fromEngine: false },
        { status: "unchecked", why: "unanswered", answerStatus: 0, detail: "" },
      ],
      [
        { status: 502, body: { detail: PROXY_502 }, fromEngine: false, unread: true },
        { status: "unchecked", why: "unanswered", answerStatus: 502, detail: PROXY_502 },
      ],
      [
        { status: 502, body: { detail: MARKED_502 }, fromEngine: true, unread: true },
        { status: "unchecked", why: "unread", answerStatus: 502, detail: MARKED_502 },
      ],
      [
        {
          status: 500,
          body: { error: "internal", detail: "the store could not commit" },
          fromEngine: true,
        },
        {
          status: "unchecked",
          why: "failed",
          answerStatus: 500,
          detail: "the store could not commit",
        },
      ],
      [
        {
          status: 409,
          body: { error: "revision_advanced", current_revision_id: "r9" },
          fromEngine: true,
        },
        { status: "conflict", reason: "revision_advanced", currentRevisionId: "r9" },
      ],
      [
        {
          status: 412,
          body: { error: "already_configured", current_revision_id: "r3" },
          fromEngine: true,
        },
        { status: "conflict", reason: "already_configured", currentRevisionId: "r3" },
      ],
      [
        { status: 409, body: { error: "no_active_revision" }, fromEngine: true },
        { status: "conflict", reason: "no_active_revision", currentRevisionId: null },
      ],
    ];
    for (const [answer, expected] of cases)
      expect(classifyCheck(answer, "edit", "r1", null), JSON.stringify(answer)).toEqual(expected);
  });

  // A PART REFUSED IS A PROBLEM ONLY WITH A LEAD'S DRAFT. Drafting the whole
  // company without Admin is leading no unit, and every write of it is
  // refused whole — the engine names the unchanged document first — which is
  // a grant the reader lacks rather than a problem with each edit.
  test("a refused part is a lead's draft's problem, and a grant the whole company's reader lacks", () => {
    const answer: HttpAnswer = {
      status: 403,
      body: {
        error: "unauthorized",
        reason: "no_grant",
        grants: ["admin"],
        refused: [{ kind: "document", id: "", place: "", why: "unchanged", reason: "no_grant" }],
      },
      fromEngine: true,
    };
    expect(classifyCheck(answer, "edit", "r1", null)).toEqual({
      status: "guarded",
      code: "unauthorized",
    });
    expect(classifyCheck(answer, "edit", "r1", "engineering")).toMatchObject({
      status: "problems",
      code: "unauthorized",
    });
  });

  // A MANAGED DOCUMENT IS NOBODY'S MISSING GRANT (ADR-0030): its refusal is a
  // 403 as well, and read by the whole-company shortcut above it would send a
  // reader who holds every grant to ask an administrator for one. Whoever
  // drafts — the company or a lead's unit — it halts as managed. Mutation:
  // ask the shortcut before the managed reading and the first case is guarded.
  test("a managed document halts as managed, whoever drafts", () => {
    const answer: HttpAnswer = {
      status: 403,
      body: { error: "config_managed", managed_by: ["gitops"] },
      fromEngine: true,
    };
    for (const scope of [null, "engineering"]) {
      expect(classifyCheck(answer, "edit", "r1", scope), String(scope)).toEqual({
        status: "managed",
        managedBy: ["gitops"],
      });
    }
  });

  test("a refused document carries its problems, and a refusal without any is given one from its detail", () => {
    const problem = {
      path: "roles[0].name",
      segments: ["roles", 0, "name"],
      kind: "missing",
      message: "role 0: name is required",
    };
    expect(
      classifyCheck(
        {
          status: 400,
          body: {
            error: "validation_error",
            detail: "x",
            hint: "fix it",
            problems: [problem],
            derived,
          },
          fromEngine: true,
        },
        "edit",
        "r1",
        null,
      ),
    ).toEqual({
      status: "problems",
      problems: [problem],
      derived,
      code: "validation_error",
      hint: "fix it",
    });
    expect(
      classifyCheck(
        {
          status: 413,
          body: { error: "body_too_large", detail: "the body is over the limit" },
          fromEngine: true,
        },
        "edit",
        "r1",
        null,
      ),
    ).toEqual({
      status: "problems",
      problems: [
        { path: "", segments: null, kind: "invalid", message: "the body is over the limit" },
      ],
      derived: null,
      code: "body_too_large",
      hint: "",
    });
  });
});

// WHEN A CHECK IS ASKED AGAIN, read off the answer: the engine's own wait for
// one it gave, bounded and never for a zero or none, and the backoff only for
// one it never gave. Mutations: read every unchecked answer as the backoff, or
// drop the bound, or give a zero a wait.
test.each([
  [
    "a draining node's thirty seconds",
    { status: 503, body: { error: "draining" }, fromEngine: true, retryHint: 30 },
    30_000,
  ],
  [
    "a starting node's two seconds",
    { status: 503, body: { error: "starting" }, fromEngine: true, retryHint: 2 },
    2_000,
  ],
  [
    "a seat-holder read's wait",
    {
      status: 503,
      body: { error: "seat_holders_unavailable", detail: "try again" },
      fromEngine: true,
      retryHint: 4,
    },
    4_000,
  ],
  [
    "a backlog's two minutes, bounded",
    { status: 503, body: { error: "unavailable" }, fromEngine: true, retryHint: 120 },
    RETRY_AFTER_MAX_MS,
  ],
  [
    "a 503 naming no wait",
    { status: 503, body: { error: "unavailable" }, fromEngine: true, retryHint: 0 },
    null,
  ],
  [
    "the engine's own 500",
    { status: 500, body: { error: "internal_error" }, fromEngine: true, retryHint: null },
    null,
  ],
  ["no answer", { status: 0, body: {}, fromEngine: false }, "backoff"],
  [
    "an answer under the engine's mark it could not read",
    { status: 502, body: { detail: MARKED_502 }, fromEngine: true, unread: true },
    "backoff",
  ],
  [
    "a gateway's 503 naming a wait",
    { status: 503, body: { error: "unavailable" }, fromEngine: false, retryHint: null },
    "backoff",
  ],
] as const)(
  "a check met by %s is asked again on the wait its answer earns",
  (_what, answer, retry) => {
    const outcome = classifyCheck(answer, "edit", "r1", null);
    expect(outcome.status).toBe("unchecked");
    expect(checkRetry(answer, outcome)).toBe(retry);
  },
);

describe("transition", () => {
  const T0 = 1_000;
  const loaded = transition(INITIAL_CHECK, { type: "reset", generation: 1, now: T0 });

  test("a reset checks at once, without waiting for the debounce", () => {
    expect(loaded.effects).toEqual([{ type: "send", generation: 1, request: 1 }]);
    expect(loaded.state).toMatchObject({
      generation: 1,
      status: "checking",
      inFlight: { generation: 1, request: 1 },
    });
  });

  test("a change aborts the superseded request and waits out the debounce", () => {
    const changed = transition(loaded.state, { type: "changed", generation: 2, now: T0 + 10 });
    expect(changed.effects).toEqual([
      { type: "abort", request: 1 },
      { type: "wake", at: T0 + 10 + CHECK_DEBOUNCE_MS },
    ]);
    expect(changed.state).toMatchObject({ generation: 2, inFlight: null, status: "checking" });

    const early = transition(changed.state, { type: "timer", now: T0 + 100 });
    expect(early.effects).toEqual([{ type: "wake", at: T0 + 10 + CHECK_DEBOUNCE_MS }]);
    const due = transition(changed.state, { type: "timer", now: T0 + 10 + CHECK_DEBOUNCE_MS });
    expect(due.effects).toEqual([{ type: "send", generation: 2, request: 2 }]);
    expect(due.state.inFlight).toEqual({ generation: 2, request: 2 });
  });

  test("an answer for a request that is no longer in flight is dropped", () => {
    const changed = transition(loaded.state, { type: "changed", generation: 2, now: T0 });
    const late = transition(changed.state, {
      type: "settled",
      request: 1,
      status: "clean",
      now: T0 + 5,
    });
    expect(late.state).toBe(changed.state);
  });

  test("a reset of the same generation replaces the request in flight, and the old answer is not the new one", () => {
    const again = transition(loaded.state, { type: "reset", generation: 1, now: T0 + 1 });
    expect(again.effects).toEqual([
      { type: "abort", request: 1 },
      { type: "send", generation: 1, request: 2 },
    ]);
    expect(isCurrentAnswer(again.state, 1)).toBe(false);
    expect(isCurrentAnswer(again.state, 2)).toBe(true);
    const old = transition(again.state, {
      type: "settled",
      request: 1,
      status: "guarded",
      now: T0 + 2,
    });
    expect(old.state).toBe(again.state);
  });

  test("the answer for the current generation settles the status", () => {
    const settled = transition(loaded.state, {
      type: "settled",
      request: 1,
      status: "problems",
      now: T0 + 5,
    });
    expect(settled.state).toMatchObject({
      status: "problems",
      inFlight: null,
      failures: 0,
      halted: false,
    });
    expect(settled.effects).toEqual([]);
  });

  test("a check the engine never answered is retried with doubling delays up to the cap, and changes ride the retry", () => {
    let state: CheckState = loaded.state;
    let now = T0;
    const delays: number[] = [];
    for (let failure = 1; failure <= 8; failure++) {
      const settled = transition(state, {
        type: "settled",
        request: state.inFlight!.request,
        status: "unchecked",
        now,
        retry: "backoff",
      });
      const wake = settled.effects.find((e) => e.type === "wake");
      if (wake?.type !== "wake") throw new Error("no retry scheduled");
      delays.push(wake.at - now);
      state = settled.state;
      expect(state.status).toBe("unchecked");

      const changed = transition(state, {
        type: "changed",
        generation: state.generation + 1,
        now: now + 1,
      });
      expect(changed.effects).toEqual([]);
      expect(changed.state.dueAt).toBe(wake.at);
      expect(changed.state.status).toBe("unchecked");
      state = changed.state;

      now = wake.at;
      const retried = transition(state, { type: "timer", now });
      expect(retried.effects).toEqual([
        { type: "send", generation: state.generation, request: state.requests + 1 },
      ]);
      state = retried.state;
    }
    expect(delays).toEqual([1_000, 2_000, 4_000, 8_000, 16_000, 30_000, 30_000, 30_000]);
    const recovered = transition(state, {
      type: "settled",
      request: state.inFlight!.request,
      status: "clean",
      now,
    });
    expect(recovered.state.failures).toBe(0);
  });

  // THE ENGINE'S WAIT, NOT THE BACKOFF: a drain names thirty seconds, and the
  // check asked a draining node at one, two and four first. Changes ride it.
  // Mutation: back off on every unchecked answer and the wake lands at one
  // second.
  test("an answer of the engine's is asked again after the wait it named, and changes ride it", () => {
    const settled = transition(loaded.state, {
      type: "settled",
      request: 1,
      status: "unchecked",
      now: T0,
      retry: 30_000,
    });
    expect(settled.effects).toEqual([{ type: "wake", at: T0 + 30_000 }]);
    expect(settled.state).toMatchObject({ status: "unchecked", failures: 0, dueAt: T0 + 30_000 });
    const changed = transition(settled.state, { type: "changed", generation: 2, now: T0 + 5 });
    expect(changed.effects).toEqual([]);
    expect(changed.state.dueAt).toBe(T0 + 30_000);
    expect(transition(changed.state, { type: "timer", now: T0 + 29_999 }).effects).toEqual([
      { type: "wake", at: T0 + 30_000 },
    ]);
    expect(transition(changed.state, { type: "timer", now: T0 + 30_000 }).effects).toEqual([
      { type: "send", generation: 2, request: 2 },
    ]);
  });

  // NO WAIT NAMED IS NO TIMER: a `503` with no `Retry-After`, or a `500`, is a
  // node no wait repairs, and the next change is a fresh question. Mutation:
  // give a null a wait of its own and a wake appears.
  test("an answer of the engine's naming no wait arms nothing, and the next change asks afresh", () => {
    const settled = transition(loaded.state, {
      type: "settled",
      request: 1,
      status: "unchecked",
      now: T0,
      retry: null,
    });
    expect(settled.effects).toEqual([]);
    expect(settled.state).toMatchObject({ status: "unchecked", failures: 0, dueAt: null });
    const changed = transition(settled.state, { type: "changed", generation: 2, now: T0 + 5 });
    expect(changed.effects).toEqual([{ type: "wake", at: T0 + 5 + CHECK_DEBOUNCE_MS }]);
    expect(changed.state.status).toBe("checking");
  });

  // AN ANSWER ENDS THE BACKOFF'S COUNT: the engine was reached, so its wait,
  // not the count of drops before it, times the next. Mutation: keep the count
  // and the next drop waits two seconds rather than one.
  test("an answer of the engine's ends the backoff's count", () => {
    const dropped = transition(loaded.state, {
      type: "settled",
      request: 1,
      status: "unchecked",
      now: T0,
      retry: "backoff",
    });
    const retried = transition(dropped.state, { type: "timer", now: T0 + CHECK_BACKOFF_BASE_MS });
    const answered = transition(retried.state, {
      type: "settled",
      request: 2,
      status: "unchecked",
      now: T0 + 2_000,
      retry: 3_000,
    });
    expect(answered.state.failures).toBe(0);
    const again = transition(answered.state, { type: "timer", now: T0 + 5_000 });
    const droppedAgain = transition(again.state, {
      type: "settled",
      request: 3,
      status: "unchecked",
      now: T0 + 6_000,
      retry: "backoff",
    });
    expect(droppedAgain.effects).toEqual([
      { type: "wake", at: T0 + 6_000 + CHECK_BACKOFF_BASE_MS },
    ]);
  });

  // A RETRY ONCE DUE IS RIDDEN, the backoff's as the engine's: a change that
  // aborted the backoff's retry in flight schedules the next, and a later
  // change rides it rather than pushing it back. Mutation: ride only while
  // unchecked and the second change moves the retry later.
  test("a second change rides the backoff's retry the first one scheduled", () => {
    const dropped = transition(loaded.state, {
      type: "settled",
      request: 1,
      status: "unchecked",
      now: T0,
      retry: "backoff",
    });
    const retried = transition(dropped.state, { type: "timer", now: T0 + CHECK_BACKOFF_BASE_MS });
    const first = transition(retried.state, { type: "changed", generation: 2, now: T0 + 1_500 });
    expect(first.effects).toEqual([
      { type: "abort", request: 2 },
      { type: "wake", at: T0 + 1_500 + CHECK_BACKOFF_BASE_MS },
    ]);
    const second = transition(first.state, { type: "changed", generation: 3, now: T0 + 2_000 });
    expect(second.effects).toEqual([]);
    expect(second.state.dueAt).toBe(T0 + 1_500 + CHECK_BACKOFF_BASE_MS);
  });

  test("a conflict and a refused token halt checking until a reset", () => {
    for (const status of ["conflict", "guarded"] as const) {
      const halted = transition(loaded.state, { type: "settled", request: 1, status, now: T0 });
      expect(halted.state.halted, status).toBe(true);
      const changed = transition(halted.state, { type: "changed", generation: 2, now: T0 + 1 });
      expect(changed.effects, status).toEqual([]);
      expect(changed.state.status, status).toBe(status);
      const reset = transition(changed.state, { type: "reset", generation: 3, now: T0 + 2 });
      expect(reset.effects, status).toEqual([{ type: "send", generation: 3, request: 2 }]);
      expect(reset.state.halted, status).toBe(false);
    }
  });

  test("backoffDelay is anchored to its constants", () => {
    expect(backoffDelay(1)).toBe(CHECK_BACKOFF_BASE_MS);
    expect(backoffDelay(2)).toBe(2 * CHECK_BACKOFF_BASE_MS);
    expect(backoffDelay(1_000)).toBe(CHECK_BACKOFF_MAX_MS);
  });
});

describe("saveRules", () => {
  test("refuses, holds or allows saving per status", () => {
    expect(saveRules("clean", true)).toEqual({
      review: true,
      save: true,
      waiting: false,
      reason: null,
    });
    expect(saveRules("unchecked", true)).toEqual({
      review: true,
      save: true,
      waiting: false,
      reason: null,
    });
    expect(saveRules("checking", true)).toEqual({
      review: true,
      save: false,
      waiting: true,
      reason: null,
    });
    expect(saveRules("problems", true)).toEqual({
      review: true,
      save: false,
      waiting: false,
      reason: "Fix the problems above first.",
    });
    for (const status of ["conflict", "guarded"] as const) {
      expect(saveRules(status, true), status).toMatchObject({ review: false, save: false });
    }
    expect(saveRules("clean", false)).toMatchObject({ review: false, save: false });
  });
});

// ---------------------------------------------------------------------------
// The driver
// ---------------------------------------------------------------------------

interface Pending {
  request: ConfigRequest;
  signal: AbortSignal;
  resolve: (answer: HttpAnswer) => void;
  reject: (err: unknown) => void;
}

class ScriptedTransport implements ConfigTransport {
  pending: Pending[] = [];
  send(request: ConfigRequest, signal: AbortSignal): Promise<HttpAnswer> {
    return new Promise((resolve, reject) => {
      this.pending.push({ request, signal, resolve, reject });
      signal.addEventListener("abort", () => reject(signal.reason));
    });
  }
  current(): Promise<HttpAnswer> {
    throw new Error("not used by the runner");
  }
  revision(): Promise<HttpAnswer> {
    throw new Error("not used by the runner");
  }
}

/**
 * A TASK BOUNDARY, NOT A WAIT FOR TIME: the scripted transport answers with
 * resolved promises and the runner's handling of an answer is microtasks, all
 * of which have run once a zero-delay timer fires; the runner's own timers are
 * on the harness's ManualClock.
 */
const flush = () => new Promise((resolve) => setTimeout(resolve, 0));

function harness() {
  const clock = new ManualClock();
  const transport = new ScriptedTransport();
  const settled: SettledCheck[] = [];
  let generation = 0;
  const runner = new CheckRunner({
    clock,
    transport,
    prepare: (g) => {
      if (g !== generation) return null;
      const sent = toDocument(fromDocument({ name: `generation ${g}` }));
      return {
        request: checkRequest({
          mode: "create",
          baseRevision: null,
          base: null,
          sent,
          scope: null,
        }),
        sent,
        mode: "create",
        baseRevision: null,
        scope: null,
      };
    },
    onSettled: (s) => settled.push(s),
  });
  const change = () => runner.changed(++generation);
  const reset = () => runner.reset(++generation);
  return { clock, transport, settled, runner, change, reset };
}

describe("CheckRunner", () => {
  test("a burst of changes sends one check, for the last generation", async () => {
    const { clock, transport, settled, change, reset } = harness();
    reset();
    expect(transport.pending).toHaveLength(1);
    transport.pending[0]!.resolve({ status: 200, body: { valid: true }, fromEngine: true });
    await flush();
    expect(settled.map((s) => s.generation)).toEqual([1]);

    change();
    clock.advance(100);
    change();
    clock.advance(100);
    change();
    clock.advance(CHECK_DEBOUNCE_MS - 1);
    expect(transport.pending).toHaveLength(1);
    clock.advance(1);
    expect(transport.pending).toHaveLength(2);
    expect(transport.pending[1]!.request.body).toEqual({ name: "generation 4" });
  });

  test("a superseded check is aborted, and its answer never reaches the reducer", async () => {
    const { clock, transport, settled, change, reset } = harness();
    reset();
    const first = transport.pending[0]!;
    change();
    expect(first.signal.aborted).toBe(true);
    first.resolve({ status: 200, body: { valid: true }, fromEngine: true });
    await flush();
    expect(settled).toEqual([]);
    clock.advance(CHECK_DEBOUNCE_MS);
    transport.pending[1]!.resolve({
      status: 400,
      body: {
        error: "validation_error",
        problems: [{ path: "name", segments: ["name"], kind: "missing", message: "name" }],
      },
      fromEngine: true,
    });
    await flush();
    expect(settled).toHaveLength(1);
    expect(settled[0]).toMatchObject({ generation: 2, outcome: { status: "problems" } });
    expect(settled[0]!.sent.document).toEqual({ name: "generation 2" });
  });

  test("an engine that did not answer is retried after the backoff, not at the next change", async () => {
    const { clock, transport, runner, change, reset } = harness();
    reset();
    transport.pending[0]!.resolve({ status: 0, body: {}, fromEngine: false });
    await flush();
    expect(runner.state.status).toBe("unchecked");
    change();
    clock.advance(CHECK_BACKOFF_BASE_MS - 1);
    expect(transport.pending).toHaveLength(1);
    clock.advance(1);
    expect(transport.pending).toHaveLength(2);
    expect(transport.pending[1]!.request.body).toEqual({ name: "generation 2" });
  });

  // A DRAINING NODE IS ASKED AGAIN AT THE THIRTY SECONDS IT NAMES, not the
  // backoff's one. Mutation: drop the hint from the event and the second
  // request goes at one second.
  test("a draining node is asked again after the wait it named, and not before", async () => {
    const { clock, transport, runner, reset } = harness();
    reset();
    transport.pending[0]!.resolve({
      status: 503,
      body: { error: "draining", detail: "shutting down" },
      fromEngine: true,
      retryHint: 30,
    });
    await flush();
    expect(runner.state.status).toBe("unchecked");
    clock.advance(30_000 - 1);
    expect(transport.pending).toHaveLength(1);
    clock.advance(1);
    expect(transport.pending).toHaveLength(2);
  });

  // A NODE NO WAIT REPAIRS IS NOT ASKED AGAIN ON A TIMER; the next change is.
  test("an answer naming no wait is asked again at the next change, never on a timer", async () => {
    const { clock, transport, change, reset } = harness();
    reset();
    transport.pending[0]!.resolve({
      status: 503,
      body: { error: "unavailable", detail: "the log is full" },
      fromEngine: true,
      retryHint: 0,
    });
    await flush();
    clock.advance(10 * CHECK_BACKOFF_MAX_MS);
    expect(transport.pending).toHaveLength(1);
    change();
    clock.advance(CHECK_DEBOUNCE_MS);
    expect(transport.pending).toHaveLength(2);
  });

  test("a reset of the same generation, as a token change sends, never delivers the replaced answer", async () => {
    const { transport, settled, runner, reset } = harness();
    reset();
    const first = transport.pending[0]!;
    runner.reset(1);
    expect(first.signal.aborted).toBe(true);
    first.resolve({ status: 401, body: { error: "unauthorized" }, fromEngine: true });
    transport.pending[1]!.resolve({ status: 200, body: { valid: true }, fromEngine: true });
    await flush();
    expect(settled.map((s) => s.outcome.status)).toEqual(["clean"]);
  });

  test("a transport that rejects without an abort reports the check unanswered rather than stalling", async () => {
    const { clock, transport, settled, runner, reset } = harness();
    reset();
    transport.pending[0]!.reject(new Error("socket hang up"));
    await flush();
    expect(settled[0]).toMatchObject({
      outcome: { status: "unchecked", why: "unanswered", detail: "socket hang up" },
    });
    clock.advance(CHECK_BACKOFF_BASE_MS);
    expect(transport.pending).toHaveLength(2);
    runner.dispose();
    expect(transport.pending[1]!.signal.aborted).toBe(true);
  });
});

// WHAT A SAVE'S SETTLING READ SAYS when it could not read: "did not answer"
// only where the engine's answer never arrived, and what came back under its
// mark and could not be read in the reader's own sentence, which claims no
// engine that did not answer.
// Mutation: say an unread answer as one that never arrived, and its row reads
// "The engine did not answer."
test.each([
  ["unanswered", 0, "Failed to fetch", "The engine did not answer."],
  ["unanswered", 504, PROXY_504, "The engine did not answer."],
  [
    "unread",
    502,
    MARKED_502,
    "A 502 came back but could not be read, so nothing here knows what it said.",
  ],
  ["failed", 500, "store: disk full", "The engine failed: store: disk full."],
  ["failed", 500, "", "The engine failed with status 500."],
  ["draining", 503, "shutting down", "This node is draining."],
  ["starting", 503, "recovering", "This node is still starting."],
  ["engine_failed", 503, "in the log", "This node’s engine can’t run."],
  ["engine_stopped", 503, "since noon", "This node was stopped."],
] as const)(
  "an unchecked answer (%s, %i) is said as one sentence",
  (why, answerStatus, detail, said) => {
    expect(uncheckedSentence({ status: "unchecked", why, answerStatus, detail })).toBe(said);
  },
);
