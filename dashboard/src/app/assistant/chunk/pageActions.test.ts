// @vitest-environment node

/**
 * A page action is carried out exactly once: claimed on the server before
 * the screen applies anything, applied only by the tab it was meant for, and
 * reported on the same claim.
 *
 * WHAT NEVER HAPPENS is the case each test below guards: a screen applying a
 * change another tab claimed, a change applied on a claim nobody confirmed,
 * a change applied twice because its frame was read twice, and a tab on
 * another page claiming a change and answering `stale` for the tab that
 * would have applied it.
 */

import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import {
  ASSISTANT_ACTION_REPORT_LINE_MAX_BYTES,
  type AssistantActionEvent,
  type AssistantActionReport,
} from "~/contract/assistant.ts";
import { bytesOf } from "~/lib/clip.ts";
import { RestError } from "~/protocol/rest.ts";
import {
  pageSnapshot,
  registerPage,
  resetPageContextForTest,
  setFramePage,
  undoPageAction,
  type FramePage,
  type PageActionSpec,
} from "../context.ts";
import {
  resetPageActionsForTest,
  takeAction,
  type ActionDeps,
  type ActionLocal,
} from "./pageActions.ts";

const PAGE: FramePage = {
  screen: "worklet-tasks",
  title: "Worklet › Tasks",
  path: ["worklet", "tasks"],
  params: {},
  query: {},
};

let applied: string[];
let shown: string | null;

/** A screen whose one action sets `blocked`, and puts it back while nothing moved it since. */
const spec: PageActionSpec<string> = {
  scope: "Worklet list filters (not saved)",
  args: { type: "object" },
  parse: (raw) =>
    raw && typeof raw === "object" && typeof (raw as { blocked?: unknown }).blocked === "string"
      ? { ok: true, value: (raw as { blocked: string }).blocked }
      : { ok: false, reason: "Not a set of filters." },
  preview: (v) => [{ field: "Blocked", next: v, current: shown }],
  blocked: () => null,
  apply: (v) => {
    applied.push(v);
    shown = v;
  },
  undo: (v) => {
    const before = shown;
    return () => {
      if (shown !== v) return false;
      shown = before;
      return true;
    };
  },
};

function action(over: Partial<AssistantActionEvent> = {}): AssistantActionEvent {
  return {
    action_id: "5950210a-8478-5ed3-b6ed-a28d04417faa",
    name: "work.filter.apply",
    proposal_id: "9035513c-6cd1-5b25-bbe2-c39df0a5a786",
    source_revision: pageSnapshot()!.context.source_revision,
    payload: { blocked: "true" },
    confirm: "approve",
    ...over,
  };
}

/** The reports a take sends, and what each is answered with. */
function harness(answers: ((body: AssistantActionReport) => unknown)[] = []) {
  const reports: AssistantActionReport[] = [];
  const keys: string[] = [];
  const settled: ActionLocal[] = [];
  const deps: ActionDeps = {
    settle: (local) => settled.push(local),
    report: async (_id, body, opKey) => {
      reports.push(body);
      keys.push(opKey);
      const answer = answers.shift();
      if (answer) return answer(body);
      return { action_id: "x", state: body.state };
    },
  };
  return { reports, keys, settled, deps };
}

const noWait = () => Promise.resolve();

/** The engine's `503` for a request it could not decide, naming `after` seconds to wait. */
const undecided = (after: number | null) => () => {
  throw new RestError(503, { error: "unavailable", outcome: "unknown" }, after, true);
};

/** A wait that resolves at once and records what it was asked to wait. */
function waits() {
  const asked: number[] = [];
  return { asked, wait: (ms: number) => (asked.push(ms), Promise.resolve()) };
}

beforeEach(() => {
  applied = [];
  shown = null;
  setFramePage(PAGE);
  registerPage({ actions: { "work.filter.apply": spec } });
});

afterEach(() => {
  vi.useRealTimers();
  resetPageContextForTest();
  resetPageActionsForTest();
});

describe("a page action", () => {
  test("is claimed before the screen applies it, and its outcome reported on the claim", async () => {
    const { reports, settled, deps } = harness([
      (body) => {
        // THE CLAIM GOES FIRST: nothing is applied until the engine took it.
        expect(applied).toEqual([]);
        return { action_id: "x", state: body.state };
      },
    ]);
    await takeAction(action(), true, deps, noWait);
    expect(reports.map((r) => r.state)).toEqual(["applying", "applied"]);
    expect(reports[1]).toMatchObject({ receipt: "Applied to Worklet › Tasks." });
    expect(applied).toEqual(["true"]);
    expect(settled).toEqual([
      { state: "applied", words: "Applied to Worklet › Tasks.", undoable: true },
    ]);
  });

  test("its outcome report carries the screen as the action left it", async () => {
    const { reports, deps } = harness();
    const after = { ...pageSnapshot()!.context, source_revision: "worklet-tasks@2" };
    await takeAction(action(), true, { ...deps, screen: async () => after }, noWait);
    expect(reports[0]).not.toHaveProperty("page_context");
    expect(reports[1]).toMatchObject({ state: "applied", page_context: after });
  });

  // THE SCREEN REPUBLISHES AFTER ITS SETTERS RAN, as a draft does once the
  // page re-renders: the report waits for it. On the case's clock, which the
  // case runs out: the republish lands inside the quiet window the report
  // waits out because the case put it there, not because real time passed.
  // Mutation: shorten the window past the republish, and the report carries
  // the page as the setters left it.
  test("the screen it reports is the one the page settled on after applying", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const { reports, deps } = harness();
    const republishing: PageActionSpec<string> = {
      ...spec,
      apply: (v) => {
        spec.apply(v);
        setTimeout(() => setFramePage({ ...PAGE, title: "Worklet › Blocked" }), 10);
      },
    };
    registerPage({ actions: { "work.filter.apply": republishing } });
    const taken = takeAction(action(), true, deps, noWait);
    await vi.runAllTimersAsync();
    expect(await taken).toBe(true);
    expect(reports[1]?.page_context?.title).toBe("Worklet › Blocked");
  });

  test("read twice is taken once", async () => {
    const { reports, deps } = harness();
    await takeAction(action(), true, deps, noWait);
    await takeAction(action(), true, deps, noWait);
    expect(applied).toEqual(["true"]);
    expect(reports).toHaveLength(2);
  });

  test("another tab claimed first: nothing is applied here", async () => {
    const { reports, settled, deps } = harness([
      () => {
        throw new RestError(409, { error: "action_already_claimed" }, null, true);
      },
    ]);
    await takeAction(action(), true, deps, noWait);
    expect(applied).toEqual([]);
    expect(reports).toHaveLength(1);
    expect(settled[0]?.state).toBe("elsewhere");
  });

  // A GATEWAY'S 409 IS NO CLAIM OF ANOTHER TAB'S: its body's code is not the
  // engine's (`RestError.unanswered`), so the claim is unconfirmed, never said
  // applied elsewhere. Mutation: read the code whoever wrote the answer, and
  // the card says "Applied in another tab of Crewlet."
  test("a gateway naming the claim taken is no other tab's claim: nothing is applied here", async () => {
    const { settled, deps } = harness([
      () => {
        throw new RestError(409, { error: "action_already_claimed" });
      },
    ]);
    await takeAction(action(), true, deps, noWait);
    expect(applied).toEqual([]);
    expect(settled[0]?.state).toBe("unconfirmed");
  });

  // NO ANSWER NAMES NO WAIT, and nothing asks again on one of its own: a lost
  // answer, an unvouched outcome (which carries no Retry-After) and a zero
  // each leave the claim unconfirmed after one request, and a claim the engine
  // could not decide three times over is left so too.
  // Mutation: send an unanswered claim again on a backoff of the client's
  // own, and it goes out more than once.
  test("a claim nobody answered, or the engine never decided, is not a claim: nothing is applied and nothing reported", async () => {
    const unanswered = () => {
      throw new RestError(0, {});
    };
    for (const [what, answers, sent] of [
      ["no answer", [unanswered], 1],
      ["an unvouched outcome", [undecided(null)], 1],
      ["a wait of zero", [undecided(0)], 1],
      ["three undecided answers", [undecided(2), undecided(2), undecided(2)], 3],
    ] as const) {
      resetPageActionsForTest();
      applied = [];
      const { reports, keys, settled, deps } = harness([...answers]);
      await takeAction(action(), true, deps, noWait);
      expect(applied, what).toEqual([]);
      expect(
        reports.map((r) => r.state),
        what,
      ).toEqual(Array(sent).fill("applying"));
      expect(new Set(keys).size, what).toBe(1);
      expect(settled[0], what).toMatchObject({ state: "unconfirmed", undoable: false });
    }
  });

  // A REFUSAL SETTLES NOTHING AN EARLIER ATTEMPT LEFT UNDECIDED: the engine
  // could not decide the first claim, and its refusal of the same key sent
  // again may be that claim's own effect, so the claim stays unconfirmed and
  // is never said another tab's. One the engine refused outright still is.
  // Mutation: throw the last attempt's refusal, and the change is said
  // applied in another tab.
  test("a claim refused after the engine could not decide it stays unconfirmed, never another tab's", async () => {
    const claimed = () => {
      throw new RestError(409, { error: "action_already_claimed" }, null, true);
    };
    const { reports, keys, settled, deps } = harness([undecided(2), claimed]);
    await takeAction(action(), true, deps, noWait);
    expect(applied).toEqual([]);
    expect(reports.map((r) => r.state)).toEqual(["applying", "applying"]);
    expect(new Set(keys).size).toBe(1);
    expect(settled[0]?.state).toBe("unconfirmed");

    resetPageActionsForTest();
    const outright = harness([claimed]);
    await takeAction(action(), true, outright.deps, noWait);
    expect(outright.settled[0]?.state).toBe("elsewhere");
  });

  // THE ENGINE COULD NOT DECIDE THE CLAIM and named when to ask: asked again
  // as the same claim after exactly that wait, and then applied.
  // Mutation: wait a backoff of the client's own, and the wait asked is not
  // the engine's two seconds.
  test("a claim the engine could not decide is asked again as the same claim after the wait it named, and then applied", async () => {
    const { reports, keys, deps } = harness([undecided(2)]);
    const { asked, wait } = waits();
    await takeAction(action(), true, deps, wait);
    expect(asked).toEqual([2_000]);
    expect(reports.map((r) => r.state)).toEqual(["applying", "applying", "applied"]);
    // THE SAME OPERATION for the claim and its retry, another for the report.
    expect(keys[0]).toBe(keys[1]);
    expect(keys[2]).not.toBe(keys[0]);
    expect(applied).toEqual(["true"]);
  });

  test("a claim the engine refused applies nothing, in the engine's words", async () => {
    const { settled, deps } = harness([
      () => {
        throw new RestError(
          410,
          { error: "proposal_expired", message: "This change expired." },
          null,
          true,
        );
      },
    ]);
    await takeAction(action(), true, deps, noWait);
    expect(applied).toEqual([]);
    expect(settled[0]).toMatchObject({ state: "unconfirmed", words: "This change expired." });
  });

  test("a tab on another page leaves it for the tab it was prepared in", async () => {
    const { reports, deps } = harness();
    await takeAction(action({ source_revision: "worklet-tasks@00000000" }), false, deps, noWait);
    expect(reports).toEqual([]);
    expect(applied).toEqual([]);
  });

  test("a tab on the very page it was prepared against takes it, though it did not approve it", async () => {
    const { reports, deps } = harness();
    await takeAction(action(), false, deps, noWait);
    expect(reports.map((r) => r.state)).toEqual(["applying", "applied"]);
  });

  test("the page this tab approved it on moved since: claimed and reported stale, nothing applied", async () => {
    const { reports, settled, deps } = harness();
    const prepared = action();
    setFramePage({ ...PAGE, query: { status: "open" } });
    await takeAction(prepared, true, deps, noWait);
    expect(applied).toEqual([]);
    expect(reports.map((r) => r.state)).toEqual(["applying", "stale"]);
    expect(settled[0]?.state).toBe("stale");
  });

  test("a screen's refusal is reported with the screen's own sentence", async () => {
    const { reports, settled, deps } = harness();
    await takeAction(action({ payload: 7 }), true, deps, noWait);
    expect(reports[1]).toMatchObject({ state: "invalid", reason: "Not a set of filters." });
    expect(settled[0]).toMatchObject({ state: "invalid", words: "Not a set of filters." });
  });

  // THE REPORT IS ONE SHORT LINE, as the engine takes it: a screen's sentence
  // or a page title past it is cut at a whole character and marked, never
  // sent whole for the engine to refuse, which would leave the turn waiting on
  // an outcome nobody heard. The tab still draws the screen's whole sentence.
  // Mutation: report the reason or the receipt as the screen wrote it, and its
  // report is past the line.
  test("reports a long reason or receipt within the engine's line, and draws it whole", async () => {
    const sentence = `Datadog offers SRE no level called “${"設".repeat(120)}”.`;
    registerPage({
      actions: {
        "work.filter.apply": { ...spec, parse: () => ({ ok: false, reason: sentence }) },
      },
    });
    const refused = harness();
    await takeAction(action(), true, refused.deps, noWait);
    const reason = refused.reports[1]?.reason ?? "";
    expect(bytesOf(sentence)).toBeGreaterThan(ASSISTANT_ACTION_REPORT_LINE_MAX_BYTES);
    expect(bytesOf(reason)).toBeLessThanOrEqual(ASSISTANT_ACTION_REPORT_LINE_MAX_BYTES);
    expect(reason).toMatch(/^Datadog offers SRE no level called “設+…$/);
    expect(refused.settled[0]).toMatchObject({ state: "invalid", words: sentence });

    resetPageActionsForTest();
    resetPageContextForTest();
    const title = `Knowledge › ${"設計".repeat(54)}`;
    setFramePage({ ...PAGE, title });
    registerPage({ actions: { "work.filter.apply": spec } });
    const applied = harness();
    await takeAction(action(), true, applied.deps, noWait);
    const receipt = applied.reports[1]?.receipt ?? "";
    expect(bytesOf(receipt)).toBeLessThanOrEqual(ASSISTANT_ACTION_REPORT_LINE_MAX_BYTES);
    expect(receipt).toMatch(/^Applied to Knowledge › (設計)+設?…$/);
  });

  test("an outcome report the engine could not decide is sent again after its wait, and one nobody answered, or the engine refused, is not", async () => {
    const unanswered = () => {
      throw new RestError(0, {});
    };
    const first = harness([(b) => ({ state: b.state }), undecided(3), undecided(3)]);
    const { asked, wait } = waits();
    await takeAction(action(), true, first.deps, wait);
    expect(first.reports.map((r) => r.state)).toEqual([
      "applying",
      "applied",
      "applied",
      "applied",
    ]);
    expect(asked).toEqual([3_000, 3_000]);

    resetPageActionsForTest();
    const lost = harness([(b) => ({ state: b.state }), unanswered]);
    await takeAction(action(), true, lost.deps, noWait);
    expect(lost.reports.map((r) => r.state)).toEqual(["applying", "applied"]);

    resetPageActionsForTest();
    const second = harness([
      (b) => ({ state: b.state }),
      () => {
        throw new RestError(404, { error: "not_found" }, null, true);
      },
    ]);
    await takeAction(action(), true, second.deps, noWait);
    expect(second.reports.map((r) => r.state)).toEqual(["applying", "applied"]);
  });

  test("the reserved context.invalidate is never claimed", async () => {
    const { reports, deps } = harness();
    await takeAction(
      {
        action_id: "7bee0329-e6f7-5a5f-b19e-b7038180e148",
        name: "context.invalidate",
        invalidate: { domain: "tracker", position: "CREWLET_TRACKER_LOG:1:4812" },
      },
      true,
      deps,
      noWait,
    );
    expect(reports).toEqual([]);
  });
});

describe("an undo", () => {
  test("puts the page back while nothing moved it since, and only once", async () => {
    const { deps } = harness();
    await takeAction(action(), true, deps, noWait);
    expect(undoPageAction(action().action_id)).toBe("undone");
    expect(shown).toBeNull();
    expect(undoPageAction(action().action_id)).toBe("gone");
  });

  test("changes nothing once the person changed the page since", async () => {
    const { deps } = harness();
    await takeAction(action(), true, deps, noWait);
    shown = "false";
    expect(undoPageAction(action().action_id)).toBe("moved");
    expect(shown).toBe("false");
  });

  test("goes with the screen that applied it", async () => {
    const { deps } = harness();
    await takeAction(action(), true, deps, noWait);
    setFramePage({ ...PAGE, screen: "worklet-projects", path: ["worklet", "projects"] });
    expect(undoPageAction(action().action_id)).toBe("gone");
  });
});
