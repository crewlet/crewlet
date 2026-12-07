/**
 * A browser call is run by a tab where the desktop app lists it: claimed once,
 * handed to the bridge under the action's scope, and reported with the page
 * cut to the engine's bound and the names, never the bytes, of files the step
 * put on its form. A tab without the app waits out the claim window and says
 * no tab could; a claim refused or nobody answered runs nothing. A report the
 * engine refused ends the step's scope, one nobody answered leaves it to the
 * turn's next read, and a claim nobody answered notes nothing for that read.
 */

import { afterEach, beforeEach, expect, test, vi } from "vitest";
import {
  ASSISTANT_BROWSER_CLAIM_WINDOW_MS,
  ASSISTANT_BROWSER_HANDOFF_WINDOW_MS,
  ASSISTANT_BROWSER_MAX_TABS,
  ASSISTANT_BROWSER_OUTLINE_MAX_BYTES,
  type AssistantActionEvent,
  type AssistantActionReport,
} from "~/contract/assistant.ts";
import type { CrewletDesktop } from "~/lib/desktop/bridge.ts";
import {
  bindTurn,
  holdScope,
  noteFile,
  releaseScope,
  scopeEnded,
  scopeOf,
  unconfirmedOf,
} from "~/lib/desktop/scopes.ts";
import { pageOf } from "~/lib/desktop/pages.ts";
import { RestError } from "~/protocol/rest.ts";
import { eventually } from "~/test/settle.ts";
import { reportedName, resetBrowserActionsForTest, takeBrowserAction } from "./browserActions.ts";

const scope = "6f1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";

/** The turn a call belongs to, its conversation and the step that waits on the call. */
const t1 = { conversation: "c1", turn: "t1", step: "s7" };

function action(name: string, payload: unknown, id = "a-1"): AssistantActionEvent {
  return {
    action_id: id,
    name,
    proposal_id: id,
    source_revision: scope,
    payload,
    confirm: "read",
  } as AssistantActionEvent;
}

function app(capabilities: CrewletDesktop["capabilities"], invoke: (...a: unknown[]) => unknown) {
  window.crewletDesktop = {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities,
    permission: vi.fn(),
    invoke: vi.fn(invoke) as unknown as CrewletDesktop["invoke"],
    on: vi.fn(() => () => {}) as unknown as CrewletDesktop["on"],
  };
  return window.crewletDesktop.invoke as unknown as ReturnType<typeof vi.fn>;
}

const reports: AssistantActionReport[] = [];
const report = vi.fn(async (_id: string, body: AssistantActionReport) => {
  reports.push(body);
});
const wait = vi.fn(async (_ms: number) => {});

beforeEach(() => {
  sessionStorage.clear();
  reports.length = 0;
});

afterEach(() => {
  delete window.crewletDesktop;
  resetBrowserActionsForTest();
  report.mockClear();
  wait.mockClear();
});

test("a read is claimed, run in the action's scope and reported with the page cut to the bound", async () => {
  const outline = "x".repeat(ASSISTANT_BROWSER_OUTLINE_MAX_BYTES + 100);
  const invoke = app(["browser.read"], async () => ({
    snapshotId: "0b6f3c1e-1d2b-4c5d-8e9f-0a1b2c3d4e5f",
    url: "https://appstoreconnect.apple.com/access/integrations/api",
    title: "Integrations",
    viewport: { width: 1, height: 1 },
    outline,
    screenshot: { mime: "image/png", data: "iVBORw0KGgoSTILL", width: 1, height: 1 },
  }));
  holdScope({ scopeId: scope, kind: "app_store_connect", upload: null });
  noteFile(scope, "attached", "AuthKey_ABC.p8");
  noteFile(scope, "downloaded", "AuthKey_DEF.p8");
  expect(
    await takeBrowserAction(action("browser.read", { outline: true }), { report, wait, turn: t1 }),
  ).toBe(true);
  // THE STILL IS THE TAB'S: asked for the live page card, never reported.
  expect(invoke).toHaveBeenCalledWith("browser.read", {
    scopeId: scope,
    outline: true,
    screenshot: true,
  });
  expect(pageOf(scope)?.still).toBe("data:image/png;base64,iVBORw0KGgoSTILL");
  expect(reports[0]).toMatchObject({ state: "applying", revision: scope });
  const done = reports[1]!;
  expect(done.state).toBe("applied");
  expect(done.browser?.snapshot_id).toBe("0b6f3c1e-1d2b-4c5d-8e9f-0a1b2c3d4e5f");
  expect(new TextEncoder().encode(done.browser?.outline).length).toBeLessThanOrEqual(
    ASSISTANT_BROWSER_OUTLINE_MAX_BYTES,
  );
  expect(done.browser?.attached).toEqual(["AuthKey_ABC.p8"]);
  expect(done.browser?.downloads).toEqual(["AuthKey_DEF.p8"]);
  expect(JSON.stringify(done)).not.toContain("BEGIN PRIVATE KEY");
  expect(JSON.stringify(reports)).not.toContain("iVBORw0KGgoSTILL");
  // A frame read twice is taken once.
  expect(
    await takeBrowserAction(action("browser.read", { outline: true }), { report, wait, turn: t1 }),
  ).toBe(false);
});

test("the app's refusal is reported with its code, and a closed browser lets go of the scope", async () => {
  app(["browser.act"], async () => {
    throw { name: "CrewletDesktopError", code: "unavailable", message: "Closed." };
  });
  holdScope({ scopeId: scope, kind: "app_store_connect", upload: null });
  await takeBrowserAction(
    action("browser.act", { snapshotId: "s", action: { kind: "click", ref: 4 } }),
    { report, wait, turn: t1 },
  );
  expect(reports[1]).toMatchObject({ state: "blocked", browser: { code: "unavailable" } });
  expect(scopeOf(scope)).toBeNull();
});

// PAST ITS REPORT WINDOW THE TAB ENDS THE STEP (ADR-0186): it ends the scope
// in the app, which cancels a hand-off or a question still waiting there, and
// reports the call cancelled, a code the engine ends the step on too.
// Mutation: report failed and leave the scope, and the app keeps waiting while
// the engine goes on offering a step the tab gave up on.
test("a claimed call the app never answers ends the step's scope once its window passes", async () => {
  vi.useFakeTimers();
  try {
    const invoke = app(["browser.handoff", "browser.end"], (method: unknown) =>
      method === "browser.end" ? Promise.resolve({ ended: true }) : new Promise(() => {}),
    );
    holdScope({ scopeId: scope, kind: "app_store_connect", upload: null });
    const taken = takeBrowserAction(
      action("browser.handoff", { kind: "sign-in", message: "Sign in." }),
      { report, wait, turn: t1 },
    );
    await vi.advanceTimersByTimeAsync(ASSISTANT_BROWSER_HANDOFF_WINDOW_MS);
    expect(await taken).toBe(true);
    expect(invoke).toHaveBeenCalledWith("browser.end", { scopeId: scope });
    expect(scopeOf(scope)).toBeNull();
    expect(reports[1]).toMatchObject({ state: "blocked", browser: { code: "cancelled" } });
  } finally {
    vi.useRealTimers();
  }
});

// THE TAB ENDS A STEP IN THE APP WHEREVER THE ENGINE ENDS IT: a refusal whose
// code ends the step, and any answer to browser.end, its own failure included.
// Mutation: only forget the scope here and the app keeps it live.
test("an answer that ends the step ends the scope in the app, and one that does not keeps it", async () => {
  for (const [name, code, ends] of [
    ["browser.act", "cancelled", true],
    ["browser.act", "unavailable", true],
    ["browser.end", "failed", true],
    ["browser.act", "stale", false],
    ["browser.act", "denied", false],
  ] as const) {
    sessionStorage.clear();
    reports.length = 0;
    resetBrowserActionsForTest();
    const invoke = app([name, "browser.end"], async (method: unknown) => {
      if (method === "browser.end" && name !== "browser.end") return { ended: true };
      throw { name: "CrewletDesktopError", code, message: "No." };
    });
    holdScope({ scopeId: scope, kind: "app_store_connect", upload: null });
    await takeBrowserAction(action(name, { snapshotId: "s", action: { kind: "click", ref: 4 } }), {
      report,
      wait,
      turn: t1,
    });
    expect(reports[1], `${name} ${code}`).toMatchObject({ state: "blocked", browser: { code } });
    const endedInApp = invoke.mock.calls.filter((c) => c[0] === "browser.end").length;
    expect(endedInApp, `${name} ${code}`).toBe(ends ? (name === "browser.end" ? 2 : 1) : 0);
    expect(scopeOf(scope) === null, `${name} ${code}`).toBe(ends);
  }
});

// A SCOPE THE TAB SAW END IS OVER FOR EVERY LATER CALL: the app would answer
// a call in it `stale`, which tells the model to read again. Mutation: run the
// call and it is reported stale.
test("a call for a scope this tab saw end is reported over and never run", async () => {
  const invoke = app(["browser.read"], async () => {
    throw { name: "CrewletDesktopError", code: "stale", message: "That step is over." };
  });
  holdScope({ scopeId: scope, kind: "app_store_connect", upload: null });
  releaseScope(scope);
  await takeBrowserAction(action("browser.read", { outline: true }), { report, wait, turn: t1 });
  expect(invoke).not.toHaveBeenCalledWith("browser.read", expect.anything());
  expect(reports[1]).toMatchObject({ state: "blocked", browser: { code: "unavailable" } });
});

/** The app, answering a read, an act and an end the way a working browser does. */
function workingApp() {
  return app(["browser.read", "browser.act", "browser.end"], async (method: unknown) => {
    switch (method) {
      case "browser.end":
        return { ended: true };
      case "browser.read":
        return {
          snapshotId: "s",
          url: "https://example.com/",
          title: "T",
          viewport: { width: 1, height: 1 },
        };
      default:
        return { url: "https://example.com/next", title: "N" };
    }
  });
}

/** Hold the step's scope for the turn `t1` works, as a plan step's start does. */
function holdForT1(scopeId = scope): void {
  holdScope({ scopeId, kind: "app_store_connect", upload: null });
  bindTurn(scopeId, t1.conversation, t1.turn);
}

/** An engine that records every report and fails the first outcome report with `lost()`. */
function losing(lost: () => unknown) {
  let outcomes = 0;
  return vi.fn(async (_id: string, body: AssistantActionReport) => {
    reports.push(body);
    if (body.state !== "applying" && outcomes++ === 0) throw lost();
  });
}

// A REPORT THE ENGINE REFUSED WAS RECORDED NOWHERE: the turn is left to the
// backstop, which this tab does not see, so the step's scope ends in the app
// at once. A gateway's answer naming the same code is nobody's: the report
// may have landed, so the scope is kept for the turn's next read, noted with
// the step that waits on the call.
// Mutations: read every failure as a refusal, and the gateway's case ends the
// scope; read none as one, and the engine's case keeps it.
test("a report the engine refused ends the step's scope at once, and a gateway's answer naming the same refusal does not", async () => {
  const invoke = workingApp();
  holdForT1();
  const engines = losing(() => new RestError(409, { error: "action_already_claimed" }, null, true));
  await takeBrowserAction(action("browser.read", { outline: true }), {
    report: engines,
    wait,
    turn: t1,
  });
  await eventually(() => expect(invoke).toHaveBeenCalledWith("browser.end", { scopeId: scope }));
  expect(scopeOf(scope)).toBeNull();
  expect(unconfirmedOf(t1.turn)).toEqual([]);

  sessionStorage.clear();
  resetBrowserActionsForTest();
  invoke.mockClear();
  holdForT1();
  const gateways = losing(() => new RestError(409, { error: "action_already_claimed" }));
  await takeBrowserAction(action("browser.read", { outline: true }), {
    report: gateways,
    wait,
    turn: t1,
  });
  expect(invoke).not.toHaveBeenCalledWith("browser.end", expect.anything());
  expect(scopeOf(scope)?.turn).toBe(t1.turn);
  expect(unconfirmedOf(t1.turn)).toEqual([{ scopeId: scope, step: t1.step }]);
});

// A REPORT WHOSE ANSWER WAS LOST MAY HAVE LANDED AND RESUMED THE TURN (the
// engine recorded each one here), so the tab keeps the step's scope, noted
// for the turn's next read, and sends nothing again on a wait of its own: the
// resumed turn's next call runs in the scope. The engine's undecided 503 is
// sent again only on its own wait, and a refusal of its retry settles nothing.
// Mutation: end the scope on any failure of the report, as before, and the
// next call is answered unavailable without running.
test("a report whose answer was lost keeps the step's scope for the turn's next read, and the resumed turn's next call runs in it", async () => {
  const undecided = () => new RestError(503, { error: "unavailable", outcome: "unknown" }, 2, true);
  for (const [what, outcome, sent, waited] of [
    ["a gateway's 504", [() => new RestError(504, {})], 1, []],
    ["no answer", [() => new RestError(0, {})], 1, []],
    ["the engine's undecided 503 after its waits", [undecided], 3, [2_000, 2_000]],
    [
      "the engine's refusal of its retry",
      [undecided, () => new RestError(500, { error: "internal_error" }, null, true)],
      2,
      [2_000],
    ],
  ] as const) {
    sessionStorage.clear();
    reports.length = 0;
    wait.mockClear();
    resetBrowserActionsForTest();
    const invoke = workingApp();
    holdForT1();
    let failed = 0;
    const engine = vi.fn(async (_id: string, body: AssistantActionReport) => {
      reports.push(body);
      if (body.state === "applying" || body.browser?.snapshot_id === undefined) return;
      const lost = outcome[Math.min(failed, outcome.length - 1)]!;
      failed += 1;
      throw lost();
    });
    expect(
      await takeBrowserAction(action("browser.read", { outline: true }, "a-1"), {
        report: engine,
        wait,
        turn: t1,
      }),
      what,
    ).toBe(true);
    expect(reports.filter((r) => r.state === "applied").length, what).toBe(sent);
    expect(
      wait.mock.calls.map(([ms]) => ms),
      what,
    ).toEqual(waited);
    expect(scopeEnded(scope), what).toBe(false);
    expect(scopeOf(scope)?.turn, what).toBe(t1.turn);
    expect(unconfirmedOf(t1.turn), what).toEqual([{ scopeId: scope, step: t1.step }]);

    // THE RESUMED TURN'S NEXT CALL, which the engine sent once it heard the read.
    reports.length = 0;
    await takeBrowserAction(
      action("browser.act", { snapshotId: "s", action: { kind: "click", ref: 4 } }, "a-2"),
      { report: engine, wait, turn: { ...t1, step: "s12" } },
    );
    expect(invoke, what).toHaveBeenCalledWith(
      "browser.act",
      expect.objectContaining({ scopeId: scope }),
    );
    expect(reports.at(-1), what).toMatchObject({ state: "applied" });
  }
});

// A QUESTION ABOUT A SITE OR THE PAGE IN FRONT RUNS IN NO SCOPE OF ITS OWN:
// the scope the step goes on in is the one the person's allow opened, so a
// refusal of its report ends that scope, and a report nobody answered leaves
// that scope to the turn's next read.
// Mutation: settle the action's own source_revision, the asked question's id,
// for either call, and the allowed scope outlives a refused report and is
// never noted.
test("a site's or the page in front's report the engine refused ends the scope its allow opened, and one nobody answered leaves that scope to the turn's next read", async () => {
  const allowed = "c41c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";
  for (const [call, payload] of [
    ["browser.request", { url: "https://example.com/", reason: "r" }],
    ["browser.useTab", { reason: "r" }],
  ] as const) {
    const asked: AssistantActionEvent = {
      ...action(call, payload, "o-7"),
      source_revision: "0193a5c0-0000-7000-8000-0000000000a7",
    };
    for (const [what, lost, ends] of [
      ["refused", () => new RestError(409, { error: "action_already_claimed" }, null, true), true],
      ["unanswered", () => new RestError(0, {}), false],
    ] as const) {
      const said = `${call} ${what}`;
      sessionStorage.clear();
      resetBrowserActionsForTest();
      const invoke = app([call, "browser.end"], async (method: unknown) =>
        method === call
          ? { scopeId: allowed, site: "example.com", always: false, tabId: "tab-1" }
          : { ended: true },
      );
      await takeBrowserAction(asked, { report: losing(lost), wait, turn: t1 });
      if (ends) {
        await eventually(() =>
          expect(invoke, said).toHaveBeenCalledWith("browser.end", { scopeId: allowed }),
        );
        expect(scopeOf(allowed), said).toBeNull();
      } else {
        expect(invoke, said).not.toHaveBeenCalledWith("browser.end", expect.anything());
        expect(scopeOf(allowed)?.turn, said).toBe(t1.turn);
        expect(unconfirmedOf(t1.turn), said).toEqual([{ scopeId: allowed, step: t1.step }]);
      }
    }
  }
});

// THE STEP'S LAST REPORT CARRIES ITS FILES: they are taken before the scope is
// let go. Mutation: let go first and the names are lost with it.
test("the files a step noted before it ended are named in the end's report", async () => {
  app(["browser.end"], async () => ({ ended: true }));
  holdScope({ scopeId: scope, kind: "app_store_connect", upload: null });
  noteFile(scope, "downloaded", "AuthKey_DEF.p8");
  await takeBrowserAction(action("browser.end", {}), { report, wait, turn: t1 });
  expect(reports[1]).toMatchObject({
    state: "applied",
    browser: { downloads: ["AuthKey_DEF.p8"] },
  });
});

// ANOTHER TAB'S CLAIM IS THAT TAB'S TO RUN AND FOLLOW: nothing runs here, and
// the engine's refusal leaves nothing for this tab to read or decide.
// Mutation: read the turn on any failed claim, and this tab follows a turn
// another tab drives as though its own claim may have landed.
test("a claim another tab won runs nothing", async () => {
  const invoke = app(["browser.read"], async () => ({}));
  holdForT1();
  const refused = vi.fn(async () => {
    throw new RestError(409, { error: "action_already_claimed" }, null, true);
  });
  expect(
    await takeBrowserAction(action("browser.read", {}), { report: refused, wait, turn: t1 }),
  ).toBe(false);
  expect(invoke).not.toHaveBeenCalled();
  expect(unconfirmedOf(t1.turn)).toEqual([]);
});

test("a claim the engine refused as too late runs nothing, and the tab reads the resumed turn", async () => {
  const invoke = app(["browser.read"], async () => ({}));
  const late = vi.fn(async () => {
    throw new RestError(409, { error: "proposal_already_decided", state: "failed" }, null, true);
  });
  expect(
    await takeBrowserAction(action("browser.read", {}), { report: late, wait, turn: t1 }),
  ).toBe(true);
  expect(invoke).not.toHaveBeenCalled();
});

// A CLAIM NOBODY ANSWERED RUNS NOTHING, and may have landed: a gateway's
// answer whatever code it names (`RestError.unanswered`), no answer at all,
// the engine's undecided 503 after its waits and its refusal of a claim it
// could not decide each have the tab read the turn, which a claim past the
// window resumed, in any tab. Nothing is noted for that read to end: a
// landed claim moves no frame, so its 204 says nothing of another tab
// running the call in the scope, which stays held.
// Mutations: note the scope held here, and the read ends the scope another
// tab runs the call in; answer false for a claim nobody answered, or where
// no scope is held here, and nobody reads the turn the claim resumed.
test("a claim nobody answered runs nothing and notes nothing, and the tab reads the turn", async () => {
  const undecided = () => new RestError(503, { error: "unavailable", outcome: "unknown" }, 2, true);
  const claimed = () => new RestError(409, { error: "action_already_claimed" }, null, true);
  for (const holds of [true, false]) {
    for (const [what, lost, sent] of [
      [
        "a gateway naming a claim too late",
        [() => new RestError(409, { error: "proposal_already_decided", state: "failed" })],
        1,
      ],
      ["no answer", [() => new RestError(0, {})], 1],
      ["the engine's undecided 503 after its waits", [undecided], 3],
      ["the engine's refusal of a claim it could not decide", [undecided, claimed], 2],
    ] as const) {
      const which = `${what}, ${holds ? "the scope held here" : "no scope held here"}`;
      sessionStorage.clear();
      resetBrowserActionsForTest();
      const invoke = app(["browser.read", "browser.end"], async () => ({ ended: true }));
      if (holds) holdForT1();
      let n = 0;
      const claims = vi.fn(async () => {
        throw lost[Math.min(n++, lost.length - 1)]!();
      });
      expect(
        await takeBrowserAction(action("browser.read", {}), { report: claims, wait, turn: t1 }),
        which,
      ).toBe(true);
      expect(claims, which).toHaveBeenCalledTimes(sent);
      expect(invoke, which).not.toHaveBeenCalled();
      expect(unconfirmedOf(t1.turn), which).toEqual([]);
      expect(scopeOf(scope)?.turn, which).toBe(holds ? t1.turn : undefined);
    }
  }
});

test("a tab without the app waits out the claim window, then says no tab could", async () => {
  expect(await takeBrowserAction(action("browser.read", {}), { report, wait, turn: t1 })).toBe(
    true,
  );
  expect(wait.mock.calls[0]![0]).toBeGreaterThan(ASSISTANT_BROWSER_CLAIM_WINDOW_MS);
  expect(reports).toEqual([expect.objectContaining({ state: "unanswered" })]);
});

test("a tab without the app asks again while the engine still sees the window open", async () => {
  const early = vi
    .fn()
    .mockRejectedValueOnce(new RestError(409, { error: "action_not_due" }, null, true))
    .mockResolvedValueOnce(undefined);
  expect(
    await takeBrowserAction(action("browser.read", {}), { report: early, wait, turn: t1 }),
  ).toBe(true);
  expect(early).toHaveBeenCalledTimes(2);
});

// THE ENGINE'S WORD THAT THE WINDOW IS STILL OPEN holds past an attempt it
// could not decide: its undecided 503, then its action_not_due for the same
// key sent again, is asked once more under a new key, which the engine
// refuses where the first attempt landed.
// Mutation: read only what the write came to, the undecided answer, and the
// tab gives up after two sends, so nobody says unanswered again.
test("a tab without the app asks again on the engine's open window after an attempt it could not decide", async () => {
  const keys: string[] = [];
  const engine = vi.fn(async (_id: string, _body: AssistantActionReport, key: string) => {
    keys.push(key);
    if (keys.length === 1) {
      throw new RestError(503, { error: "unavailable", outcome: "unknown" }, 2, true);
    }
    if (keys.length === 2) throw new RestError(409, { error: "action_not_due" }, null, true);
  });
  expect(
    await takeBrowserAction(action("browser.read", {}), { report: engine, wait, turn: t1 }),
  ).toBe(true);
  expect(engine).toHaveBeenCalledTimes(3);
  expect(keys[1]).toBe(keys[0]);
  expect(keys[2]).not.toBe(keys[0]);
});

// ONLY THE ENGINE'S `action_not_due` IS A WINDOW STILL OPEN: a gateway's
// answer naming it says nothing of the window, so it is not asked again.
// Mutation: read the code whoever wrote the answer, and the tab asks the
// gateway again.
test("a tab without the app does not ask again on a gateway's word that the window is open", async () => {
  const gateway = vi.fn(async () => {
    throw new RestError(409, { error: "action_not_due" });
  });
  expect(
    await takeBrowserAction(action("browser.read", {}), { report: gateway, wait, turn: t1 }),
  ).toBe(false);
  expect(gateway).toHaveBeenCalledTimes(1);
});

test("a page action is not a browser call", async () => {
  app(["browser.read"], async () => ({}));
  expect(
    await takeBrowserAction(action("work.filters.clear", {}), { report, wait, turn: t1 }),
  ).toBe(false);
  expect(report).not.toHaveBeenCalled();
});

test("a reported name is the file's base name on one line", () => {
  expect(reportedName("../../etc/AuthKey.p8")).toBe("AuthKey.p8");
  expect(reportedName("C:\\Users\\a\\key\nname.p8")).toBe("key name.p8");
  expect(reportedName("")).toBe("download");
});

// A SITE THE PERSON ALLOWS IS THIS TAB'S SCOPE FOR THE TURN (ADR-0187): the app
// asks them itself (browser.request, no click needed), its answer is reported
// as the scope and its one site, and the turn's later calls run in that scope.
// A refusal reports the app's code. Mutation: report before the app answers,
// or leave the scope unbound to the turn, and this fails.
test("a site the person allows is reported as its scope, held for the turn that asked", async () => {
  const allowed = "7a1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";
  const invoke = app(["browser.request"], async () => ({
    scopeId: allowed,
    site: "google.com",
    always: false,
  }));
  const turn = { conversation: "c1", turn: "t-open", step: "s7" };
  expect(
    await takeBrowserAction(
      action("browser.request", { url: "https://google.com/", reason: "To search." }, "o-1"),
      { report, wait, turn },
    ),
  ).toBe(true);
  expect(invoke).toHaveBeenCalledWith("browser.request", {
    url: "https://google.com/",
    reason: "To search.",
  });
  const done = reports.at(-1)!;
  expect(done.state).toBe("applied");
  expect(done.browser).toMatchObject({ scope_id: allowed, site: "google.com" });
  expect(scopeOf(allowed)?.turn).toBe("t-open");
  reports.length = 0;
  app(["browser.request"], async () => {
    throw { name: "CrewletDesktopError", code: "denied", message: "no" };
  });
  await takeBrowserAction(
    action("browser.request", { url: "https://x.com/", reason: "r" }, "o-2"),
    {
      report,
      wait,
      turn,
    },
  );
  expect(reports.at(-1)).toMatchObject({ state: "blocked", browser: { code: "denied" } });
});

// A TURN THAT READ A PAGE'S TEXT asks the app as untrusted, so the person is
// asked even for a site they always allow; any other turn does not say so.
// Mutation: drop the flag on its way to the app, and this fails.
test("a request the engine marks untrusted reaches the app as untrusted", async () => {
  const invoke = app(["browser.request"], async () => ({
    scopeId: "8b1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f",
    site: "example.com",
    always: true,
  }));
  await takeBrowserAction(
    action(
      "browser.request",
      { url: "https://example.com/?q=1", reason: "r", untrusted: true },
      "o-3",
    ),
    { report, wait, turn: { conversation: "c1", turn: "t-u", step: "s7" } },
  );
  expect(invoke).toHaveBeenCalledWith("browser.request", {
    url: "https://example.com/?q=1",
    reason: "r",
    untrusted: true,
  });
});

// AN ALLOW PAST THE REPORT WINDOW reaches nobody, so the scope it opened ends
// at once and is bound to no turn. Mutation: keep the late scope, and the app
// is left with a scope nothing will end.
test("a site allowed after the report window is ended at once", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  try {
    const late = "9c1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";
    let allow: (v: unknown) => void = () => {};
    const invoke = app(["browser.request", "browser.end"], async (method: unknown) =>
      method === "browser.request" ? new Promise((done) => (allow = done)) : { ended: true },
    );
    const taking = takeBrowserAction(
      action("browser.request", { url: "https://example.com/", reason: "r" }, "o-4"),
      { report, wait, turn: { conversation: "c1", turn: "t-late", step: "s7" } },
    );
    await vi.advanceTimersByTimeAsync(ASSISTANT_BROWSER_HANDOFF_WINDOW_MS + 1);
    await taking;
    expect(reports.at(-1)).toMatchObject({ state: "blocked", browser: { code: "cancelled" } });
    allow({ scopeId: late, site: "example.com", always: false });
    await eventually(() => expect(invoke).toHaveBeenCalledWith("browser.end", { scopeId: late }));
    expect(scopeOf(late)).toBeNull();
  } finally {
    vi.useRealTimers();
  }
});

// A SCOPE ON ANOTHER HOST than the one asked for is never held: the tab ends
// it at once and reports that no site opened. Mutation: hold and bind what the
// app answered, and the turn works on a site nobody asked for.
test("a site allowed on another host is ended at once and opens nothing", async () => {
  const other = "ad1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";
  for (const site of ["evil.com", "example.com.evil.com", "evil.com/@example.com"]) {
    reports.length = 0;
    resetBrowserActionsForTest();
    const invoke = app(["browser.request", "browser.end"], async (method: unknown) =>
      method === "browser.request" ? { scopeId: other, site, always: false } : { ended: true },
    );
    await takeBrowserAction(
      action("browser.request", { url: "https://Example.com:443/a", reason: "r" }, "o-5"),
      { report, wait, turn: { conversation: "c1", turn: "t-other", step: "s7" } },
    );
    await eventually(() => expect(invoke).toHaveBeenCalledWith("browser.end", { scopeId: other }));
    expect(scopeOf(other)).toBeNull();
    const done = reports.at(-1)!;
    expect(done.state).toBe("applied");
    expect(done.browser?.scope_id).toBeUndefined();
  }
  const same = "be1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";
  resetBrowserActionsForTest();
  app(["browser.request"], async () => ({ scopeId: same, site: "EXAMPLE.com.", always: false }));
  await takeBrowserAction(
    action("browser.request", { url: "https://example.com/a", reason: "r" }, "o-6"),
    { report, wait, turn: { conversation: "c1", turn: "t-same", step: "s7" } },
  );
  expect(scopeOf(same)?.turn).toBe("t-same");
});

// THE PAGE IN FRONT IS ASK CREWLET'S ONLY ON THE PERSON'S ANSWER (ADR-0187):
// the app asks them in its own area, and its answer is reported as the scope,
// its site and the tab, held for the turn that asked. A site that is no host
// opens nothing. Mutation: drop the tab from the report, or leave the scope
// unbound, and this fails.
test("the page in front the person lets Ask Crewlet use is reported with its tab, held for the turn", async () => {
  const allowed = "c11c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";
  const tab = "d21c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";
  const invoke = app(["browser.useTab"], async () => ({
    scopeId: allowed,
    site: "docs.example.com",
    always: false,
    tabId: tab,
  }));
  await takeBrowserAction(
    action("browser.useTab", { reason: "To fix the form.", untrusted: true }, "u-1"),
    { report, wait, turn: { conversation: "c1", turn: "t-front", step: "s7" } },
  );
  expect(invoke).toHaveBeenCalledWith("browser.useTab", {
    reason: "To fix the form.",
    untrusted: true,
  });
  expect(reports.at(-1)).toMatchObject({
    state: "applied",
    browser: { scope_id: allowed, site: "docs.example.com", tab_id: tab },
  });
  expect(scopeOf(allowed)?.turn).toBe("t-front");

  reports.length = 0;
  resetBrowserActionsForTest();
  const odd = "e31c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";
  const ending = app(["browser.useTab", "browser.end"], async (method: unknown) =>
    method === "browser.useTab"
      ? { scopeId: odd, site: "example.com/@other", always: false, tabId: tab }
      : { ended: true },
  );
  await takeBrowserAction(action("browser.useTab", { reason: "r" }, "u-2"), {
    report,
    wait,
    turn: { conversation: "c1", turn: "t-odd", step: "s7" },
  });
  await eventually(() => expect(ending).toHaveBeenCalledWith("browser.end", { scopeId: odd }));
  expect(scopeOf(odd)).toBeNull();
  expect(reports.at(-1)?.browser?.scope_id).toBeUndefined();
});

// THE APP ANSWERS A LIVE SCOPE AGAIN WITHOUT ASKING: a turn that asks for the
// site it already works on keeps that scope, with the files it noted for its
// next report, and only an earlier scope on another site ends. Mutation: hold
// the answered scope afresh, or end every earlier scope of the turn, and this
// fails.
test("a scope the app answers again for its turn stays live, and only another site's ends", async () => {
  const first = "f41c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";
  const second = "a51c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";
  let answer = first;
  const invoke = app(["browser.request", "browser.useTab", "browser.end"], async (method) =>
    method === "browser.end"
      ? { ended: true }
      : { scopeId: answer, site: "example.com", always: false, tabId: "tab-1" },
  );
  const turn = { conversation: "c1", turn: "t-again", step: "s7" };
  await takeBrowserAction(
    action("browser.request", { url: "https://example.com/", reason: "r" }, "r-1"),
    { report, wait, turn },
  );
  noteFile(first, "downloaded", "AuthKey_DEF.p8");
  await takeBrowserAction(action("browser.useTab", { reason: "r" }, "r-2"), {
    report,
    wait,
    turn,
  });
  expect(invoke).not.toHaveBeenCalledWith("browser.end", expect.anything());
  expect(scopeOf(first)).toMatchObject({ turn: "t-again", downloaded: ["AuthKey_DEF.p8"] });

  answer = second;
  await takeBrowserAction(action("browser.useTab", { reason: "r" }, "r-3"), {
    report,
    wait,
    turn,
  });
  await eventually(() => expect(invoke).toHaveBeenCalledWith("browser.end", { scopeId: first }));
  expect(invoke).not.toHaveBeenCalledWith("browser.end", { scopeId: second });
  expect(scopeOf(second)?.turn).toBe("t-again");
});

// THE TABS ARE REPORTED BARE (ADR-0187): no query, fragment or credentials,
// nothing but a web page, each value within the engine's bound, and at most
// the browser's cap counted with the others. Mutation: report an address as
// the app gave it, or every tab it listed, and this fails.
test("the tabs the app lists are reported with bare addresses, within the browser's cap", async () => {
  const listed = Array.from({ length: ASSISTANT_BROWSER_MAX_TABS + 2 }, (_, i) => ({
    tabId: `tab-${i}`,
    url: `https://user:secret@site${i}.example.com/path?token=abc#frag`,
    title: i === 0 ? "T".repeat(4096) : "",
    active: i === 1,
    loading: false,
    openedBy: i === 1 ? "person" : "assistant",
  }));
  listed.splice(2, 0, {
    tabId: "tab-file",
    url: "file:///etc/hosts",
    title: "Hosts",
    active: false,
    loading: false,
    openedBy: "person",
  });
  app(["browser.tabs"], async () => ({ tabs: listed, activeTabId: "tab-1", otherTabs: 3 }));
  await takeBrowserAction(action("browser.tabs", {}, "l-1"), { report, wait, turn: t1 });
  const done = reports.at(-1)!.browser!;
  const tabs = done.tabs!;
  expect(tabs.map((t) => t.tab_id)).toEqual([
    "tab-0",
    "tab-1",
    "tab-2",
    "tab-3",
    "tab-4",
    "tab-5",
    "tab-6",
  ]);
  expect(tabs[0]!.url).toBe("https://site0.example.com/path");
  expect(new TextEncoder().encode(tabs[0]!.title).length).toBeLessThan(4096);
  expect(tabs[1]).toMatchObject({ active: true, person: true });
  expect(tabs[0]!.active).toBeUndefined();
  expect(tabs.length + (done.other_tabs ?? 0)).toBeLessThanOrEqual(ASSISTANT_BROWSER_MAX_TABS);
  const said = JSON.stringify(reports);
  for (const kept of ["token=abc", "frag", "secret", "/etc/hosts"])
    expect(said).not.toContain(kept);
});

// A CALL NAMING A TAB reaches the app with it, and a typed value with where
// the engine recorded reading it, so the app asks before it carries a value
// across sites. Mutation: drop the tab or the source on the way, and this fails.
test("a call in a named tab reaches the app with the tab, and a typed value with its source", async () => {
  const tab = "b61c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";
  const from = { tabId: "c71c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f", url: "https://a.example.com/x" };
  const invoke = app(["browser.read", "browser.act", "browser.handoff"], async (method) =>
    method === "browser.read"
      ? { snapshotId: "s", url: "https://b.example.com/", title: "B", viewport: {}, tabId: tab }
      : method === "browser.act"
        ? { url: "https://b.example.com/", title: "B", tabId: tab }
        : {},
  );
  holdScope({ scopeId: scope, kind: "", upload: null });
  await takeBrowserAction(action("browser.read", { tabId: tab }, "n-1"), {
    report,
    wait,
    turn: t1,
  });
  expect(invoke).toHaveBeenCalledWith("browser.read", {
    scopeId: scope,
    tabId: tab,
    outline: true,
    screenshot: true,
  });
  expect(reports.at(-1)?.browser?.tab_id).toBe(tab);
  const typing = { kind: "type", ref: 3, text: "v" };
  await takeBrowserAction(
    action("browser.act", { tabId: tab, snapshotId: "s", action: typing, from }, "n-2"),
    { report, wait, turn: t1 },
  );
  expect(invoke).toHaveBeenCalledWith("browser.act", {
    scopeId: scope,
    tabId: tab,
    snapshotId: "s",
    action: typing,
    from,
  });
  expect(reports.at(-1)?.browser?.tab_id).toBe(tab);
  await takeBrowserAction(
    action("browser.handoff", { tabId: tab, kind: "sign-in", message: "Sign in." }, "n-3"),
    { report, wait, turn: t1 },
  );
  expect(invoke).toHaveBeenCalledWith("browser.handoff", {
    scopeId: scope,
    tabId: tab,
    kind: "sign-in",
    message: "Sign in.",
  });
});
