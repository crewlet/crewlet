/**
 * A seat's browser panel: the screen as its box reports it, its tabs as text,
 * and what it says of every answer and every stop.
 *
 * Mounted as a place mounts it, with its one watch (`watch.ts`), over the real
 * stream loop answering the engine's bodies and the real status read
 * answering from the case, on a faked clock. Object URLs are counted, never
 * made, and each picture is decoded as soon as it is asked (`standInDecode`),
 * since jsdom decodes none; a case that says otherwise answers each itself.
 * The control routes are an engine that takes the browser (`browserControl.ts`),
 * and the controls' code arrives the moment it is asked, each ask counted.
 */

import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { useLayoutEffect } from "react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { buildPageView } from "~/app/assistant/view.ts";
import { REDUCED_MOTION } from "~/components/time/SpanBar.tsx";
import { BROWSER_RUN_STATES, BROWSER_SUPERVISOR_PRESENCES } from "~/contract/browser.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { RUNS_POLL_MS } from "~/lib/runs.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { LiveSocket, Store, setTabReader } from "~/protocol/index.ts";
import type { BrowserView, ExecutorBrowserAnswer } from "~/protocol/index.ts";
import {
  browserView,
  end,
  fedBody,
  frame,
  hello,
  standInDecode,
  streamAnswer,
  view,
  type HeldDecode,
} from "~/test/browserStream.ts";
import { TAKEN, controlEngine, controlView, refusal } from "~/test/browserControl.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { withDerived } from "~/test/org.ts";
import { BrowserPanel } from "./BrowserPanel.tsx";
import * as controlCode from "./control/index.ts";
import { KEYS_HELP, PAUSED_WORDS, SINK_LABEL, TABS_LABEL } from "./control/pageWords.ts";
import {
  CONTROL_ACTIONS,
  NOTE_LABEL,
  TAKE_HELD,
  UNSEEN_TITLE,
  controllingWords,
  controlsLabel,
  endedWords,
  interruptedWords,
  plain,
  takingWords,
  unseenWords,
} from "./control/words.ts";
import { loadControlsForTest } from "./controls.ts";
import { useBrowserWatch, type BrowserWatch } from "./watch.ts";
import {
  ASKING_WORDS,
  CAUSE_WORDS,
  CONTROLS_FAILED_WORDS,
  HALTED_WORDS,
  KEPT_WORDS,
  LAUNCHING_WORDS,
  MALFORMED_WORDS,
  NO_BROWSER_WORDS,
  PANEL_ACTIONS,
  PANEL_PRESENCE_WORDS,
  PRESENCE_WORDS,
  REASON_CLAUSES,
  RECONNECTING_WORDS,
  RUN_STATE_WORDS,
  SILENT_BOX_WORDS,
  UNLEARNED_WORDS,
  UNREADABLE_ANSWER,
  belowFloorWords,
  notRunningWords,
  panelLabel,
  runStateSentence,
  silentOwnerSentence,
  supersededWords,
} from "./words.ts";

const TURN = "turn-7";
const LAUNCH = "6f2d9c1e-4b7a-4e3f-8a5d-1c9e7b3f2a60";
const AGENT = "Ada";
const JPEG = new Uint8Array([0xff, 0xd8, 1, 2, 3, 0xff, 0xd9]);

/** The reader, as the engine's `viewer` answers them, and the chart naming whoever has the browser. */
const READER = {
  login: "jane.founder",
  grants: ["admin"],
  admin: true,
  handle: "jane",
  owner: "jane",
};
const ORG = {
  name: "Acme",
  timezone: "UTC",
  roles: [
    { name: "Jane Founder", handle: "jane", kind: "human" },
    { name: "Sam Lee", handle: "sam", kind: "human" },
    { name: AGENT, handle: "ada", kind: "agent", role: "SRE" },
  ],
  units: [],
};

const { createObjectURL, revokeObjectURL } = URL;
const engine = controlEngine();
/** How often the controls' code was asked for. */
let loads: number;
let unloadControls: () => void;
let uninstall: () => void;
let restoreDecode: () => void;
/** The bodies the engine answered, one a request, fed by the case. */
let bodies: ReturnType<typeof fedBody>[];
/** What the next frames request is answered with, where not a stream. */
let refuse: (() => Response) | null;

beforeEach(() => {
  vi.useFakeTimers();
  let made = 0;
  Object.assign(URL, {
    createObjectURL: () => `blob:frame/${++made}`,
    revokeObjectURL: () => {},
  });
  restoreDecode = standInDecode();
  uninstall = setTabReader({
    current: () => "018f3a9c-0000-7000-8000-0000000000aa",
    moved: () => {},
  });
  bodies = [];
  refuse = null;
  engine.forget();
  engine.settle();
  loads = 0;
  unloadControls = loadControlsForTest(() => {
    loads++;
    return Promise.resolve(controlCode);
  });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit) => {
      if (/\/browser\/(control|input)/.test(new URL(url, location.href).pathname)) {
        return engine.fetch(url, init);
      }
      if (refuse) return refuse();
      const body = fedBody();
      bodies.push(body);
      return streamAnswer(body.stream);
    }),
  );
});

afterEach(async () => {
  // A hold a case left lets go as its panel goes, and is answered before the
  // next case, which shows the same job.
  engine.settle();
  cleanup();
  await vi.runOnlyPendingTimersAsync();
  unloadControls();
  Object.assign(URL, { createObjectURL, revokeObjectURL });
  restoreDecode();
  uninstall();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

/** A status answer for the job: a ready browser's view without its page, with what extra changes. */
function status(extra: Partial<ExecutorBrowserAnswer> = {}): ExecutorBrowserAnswer {
  const { tabs: _tabs, boot: _boot, rev: _rev, ...answer } = browserView(TURN, LAUNCH);
  return { ...answer, ...extra };
}

/** A ready view of the job, with what extra changes. */
const ready = (extra: Partial<BrowserView> = {}) => browserView(TURN, LAUNCH, extra);

/** A ready answer whose supervisor and run state are these. */
function supervised(supervisor: string, running = "running"): Partial<ExecutorBrowserAnswer> {
  return {
    checkin: { connected: true, supervisor, since: "2026-06-15T12:00:00Z" },
    running,
  } as unknown as Partial<ExecutorBrowserAnswer>;
}

/** A withheld browser's answer, for reason and cause. */
function withheld(reason: string, cause: string): ExecutorBrowserAnswer {
  return status({
    outcome: "withheld",
    running: "",
    checkin: null,
    relay_seen: null,
    browser: {
      ...status().browser!,
      state: "withheld",
      reason,
      cause,
      chromium: "",
      chromium_major: 0,
      build: "",
      sandbox: "",
    } as unknown as ExecutorBrowserAnswer["browser"],
  });
}

/** An ask the engine has not answered yet, and will not while the case runs. */
const PENDING = Symbol("pending");

/**
 * The panel as a place draws it: its one watch of LAUNCH, on a page with a box
 * card where `row` holds, whose status read answers each ask with answers'
 * next (the last again once they run out); an `Error` is a read the engine
 * refused with its message's code, and PENDING one it never answers.
 */
function mount(
  answers: (ExecutorBrowserAnswer | Error | typeof PENDING)[],
  {
    row = true,
    running = true,
    onReplaced,
  }: Partial<{ row: boolean; running: boolean; onReplaced: () => void }> = {},
) {
  const store = new Store();
  store.applyOrg(withDerived(ORG) as never);
  const socket = new LiveSocket(store);
  const asked: Record<string, unknown>[] = [];
  socket.query = ((what: string, params?: Record<string, unknown>) => {
    if (what === "viewer") return Promise.resolve(READER);
    if (what !== "executor_browser") return Promise.resolve({});
    asked.push(params ?? {});
    const answer = answers[Math.min(asked.length, answers.length) - 1];
    if (answer === PENDING) return new Promise(() => {});
    return answer instanceof Error ? Promise.reject(answer) : Promise.resolve(answer);
  }) as typeof socket.query;
  function Place({ launch }: { launch: string }) {
    const watch = useBrowserWatch(TURN, launch, { enabled: true, running, row, onReplaced });
    return <BrowserPanel watch={watch} agent={AGENT} />;
  }
  const page = (place: number, launch: string) => (
    <ClientContext.Provider value={{ store, socket }}>
      <ViewerProvider>
        <Place key={place} launch={launch} />
      </ViewerProvider>
    </ClientContext.Provider>
  );
  const { rerender } = render(page(0, LAUNCH));
  /** Draws the panel in a place of its own, the last one going in the same commit. */
  const move = (place: number) => act(() => rerender(page(place, LAUNCH)));
  /** The place follows launch, a later one of the run. */
  const follow = (launch: string) => act(() => rerender(page(0, launch)));
  return { asked, move, follow };
}

/** Let what the clock and the bodies started land. */
const settle = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms));

/** The newest body answered, which a case feeds. */
const latest = () => bodies[bodies.length - 1]!;

/** Feed the newest body records, and let them land. */
async function say(...records: Parameters<ReturnType<typeof fedBody>["send"]>[0]) {
  latest().send(records);
  await settle();
}

/** The panel's root. */
const panel = () => document.querySelector<HTMLElement>(".browser-panel")!;
/** The frame's box, or null where none is drawn. */
const frameBox = () => document.querySelector<HTMLElement>(".browser-frame");
/** Whether the frame is drawn dimmed. */
const dimmed = () => frameBox()?.classList.contains("is-stale") ?? false;
/** The notice lines under the frame, as text. */
const notices = () =>
  [...document.querySelectorAll<HTMLElement>(".browser-notice")].map((n) => n.textContent ?? "");
/** What a screen reader is told. */
const spoken = () => panel().querySelector('[role="status"]')!.textContent ?? "";
/** A button of the panel's by its name, or null. */
const button = (name: string) => within(panel()).queryByRole("button", { name });

/** A stream open on a ready view with a fresh frame. */
async function watching(...answers: (ExecutorBrowserAnswer | Error)[]) {
  const mounted = mount(answers.length ? answers : [status()]);
  await settle();
  await say(hello(TURN, LAUNCH), view(ready()), frame(JPEG));
  return mounted;
}

// THE PICTURE IS THE BOX'S ACCOUNT, and the label says so.
test("labels the screen as its box reports it", async () => {
  await watching();
  expect(screen.getByText(panelLabel(AGENT))).toBeTruthy();
  expect(panelLabel(AGENT)).toBe("Ada's browser, as its box reports it");
  expect(panel().getAttribute("aria-label")).toBe(panelLabel(AGENT));
});

// A PAGE, A TITLE OR AN ADDRESS CAN SHOW A CREDENTIAL IN CLEAR, so nothing of
// the panel reaches the outline every Ask Crewlet question carries: not the
// page's words, not its controls, not its notices.
//
// Mutation: drop the attribute from the root and put the front tab's title in
// the status region, and the outline holds the title, the buttons and the
// notice.
test("is never part of the page outline Ask Crewlet is sent", async () => {
  mount([status()]);
  await settle();
  await say(
    hello(TURN, LAUNCH),
    view(
      ready({
        tabs: [
          {
            ...ready().tabs[0]!,
            title: "Payroll SECRET-TITLE",
            url: "https://secret-host.example/",
          },
        ],
      }),
    ),
    frame(JPEG),
    view(
      ready({ outcome: "helper_silent", tabs: [{ ...ready().tabs[0]!, title: "SECRET-TITLE" }] }),
    ),
  );
  const outline = JSON.stringify(buildPageView(document.body));
  for (const word of [
    "SECRET-TITLE",
    "secret-host",
    "Stop watching",
    panelLabel(AGENT),
    SILENT_BOX_WORDS.heard,
  ]) {
    expect(outline, word).not.toContain(word);
  }
});

// A TITLE AND AN ADDRESS ARE A PAGE'S WORDS, shown as text: never a link to
// follow, never an address in a tooltip, every title isolated so its direction
// marks cannot reorder the line around it.
//
// Mutation: draw the address as a link, or drop the title's `bdi`.
test("shows titles and addresses as text, never as links, each title isolated", async () => {
  mount([status()]);
  await settle();
  const rtl = "‮exe.txt";
  await say(
    hello(TURN, LAUNCH),
    view(
      ready({
        tabs: [
          { ...ready().tabs[0]!, id: "t1", front: false, title: rtl },
          {
            ...ready().tabs[0]!,
            id: "t2",
            front: true,
            title: "Example",
            url: "https://example.com/a",
          },
        ],
      }),
    ),
  );
  const tabs = [...panel().querySelectorAll(".browser-tab")];
  expect(tabs.map((t) => t.querySelector("bdi")?.textContent)).toEqual(["Example", rtl]);
  expect(panel().querySelector("a, [href]")).toBeNull();
  for (const el of panel().querySelectorAll("[title]")) {
    expect(el.getAttribute("title")).not.toContain("example.com");
  }
  expect(tabs[0]!.textContent).toContain("in front");
});

// THE PICTURE DIMS WHENEVER IT IS NOT LIVE, for every presence and run state
// the row words, looked up in the row's own tables.
//
// Mutations: dim on the outcome alone; compare with `absent`, `restarting`
// and `crashed_out` by name, and a presence the contract adds that the row
// words is drawn live.
test("dims the last frame while the record keeps the box, or it is silent, restarting, crashed out, its supervisor absent, reconnecting or stopped", async () => {
  await watching();
  expect(dimmed()).toBe(false);
  await say(view(ready(supervised("absent"))));
  expect(dimmed()).toBe(true);
  expect(notices()).toEqual([PANEL_PRESENCE_WORDS.absent]);
  for (const presence of BROWSER_SUPERVISOR_PRESENCES) {
    await say(view(ready(supervised(presence))));
    expect(dimmed(), presence).toBe(PRESENCE_WORDS[presence] !== "");
  }
  for (const state of BROWSER_RUN_STATES) {
    await say(view(ready(supervised("answering", state))));
    expect(dimmed(), state).toBe(RUN_STATE_WORDS[state] !== "");
  }
  for (const outcome of ["helper_silent", "owner_silent", "box_paused"] as const) {
    await say(view(ready({ outcome })));
    expect(dimmed(), outcome).toBe(true);
  }
  await say(view(ready()));
  expect(dimmed()).toBe(false);
  await say(end("draining"));
  expect(notices()).toEqual([RECONNECTING_WORDS]);
  expect(dimmed()).toBe(true);
  await settle(1_000);
  await say(hello(TURN, LAUNCH), view(ready()));
  expect(dimmed(), "no fresh frame of the new connection yet").toBe(true);
  await say(frame(JPEG));
  expect(dimmed()).toBe(false);
  fireEvent.click(button("Stop watching")!);
  await settle();
  expect(dimmed()).toBe(true);
});

// THE PANEL SAYS A PRESENCE EXACTLY WHERE THE ROW WORDS ONE, in a sentence of
// its own, and the picture dims exactly there.
//
// Mutations: word `answering` in the panel's table, and it is said over a
// live picture; word `absent` "", and the picture dims unexplained.
test("a presence is said, and dims the frame, exactly where S6b's row words it", async () => {
  await watching();
  for (const presence of BROWSER_SUPERVISOR_PRESENCES) {
    expect(PANEL_PRESENCE_WORDS[presence] === "", presence).toBe(PRESENCE_WORDS[presence] === "");
    await say(view(ready(supervised(presence))));
    expect(notices(), presence).toEqual(
      PRESENCE_WORDS[presence] ? [PANEL_PRESENCE_WORDS[presence]] : [],
    );
    expect(dimmed(), presence).toBe(PRESENCE_WORDS[presence] !== "");
  }
});

// EVERY STREAM IS A WATCH THE ENGINE RECORDS, so none is opened for a job the
// status says has nothing to watch.
//
// Mutation: open a stream whatever the status says.
test("opens no stream where the status says there is nothing to watch", async () => {
  const nothing: ExecutorBrowserAnswer[] = [
    withheld("web_denied", ""),
    status({ outcome: "live_view_unavailable", floor: 160 }),
    status({ outcome: "no_browser", browser: null }),
    status({ outcome: "not_running", status: "ended" }),
    status({ outcome: "box_paused" }),
  ];
  for (const answer of nothing) {
    mount([answer]);
    await settle(RUNS_POLL_MS * 2);
    expect(bodies, answer.outcome).toHaveLength(0);
    cleanup();
  }
});

// AN ANSWER DECIDES ONLY WHETHER A STREAM OPENS: an open one ends only by its
// own end, a stall, leaving, Stop watching or a new launch, whatever its views
// say of the job.
//
// Mutation: close the stream once an answer names an outcome no stream serves.
test("an answer never closes an open stream", async () => {
  await watching();
  await say(view(ready({ outcome: "box_paused" })));
  await say(view(ready({ outcome: "not_running", status: "ended" })));
  expect(latest().cancelled).toBe(false);
  expect(button("Stop watching")).toBeTruthy();
});

// A STOP THE PERSON CAN READ IS AN OUTCOME, NEVER A FAILURE: a 409 or an end
// naming the job's outcome is said in that outcome's words, with no banner,
// and a later launch is followed at once, before the state asked as the
// stream closes answers, which these cases never do.
//
// Mutations: draw the stop through QueryState, and it reads as a failed read;
// never carry the stop's outcome into the answer, and the last view is said.
test("a 409 or an end saying not_running or no_browser is drawn as its outcome, and replaced calls onReplaced at once, with no failure banner", async () => {
  const onReplaced = vi.fn();
  refuse = () =>
    engineJson({ error: "not_running", status: "replaced", message: "Not running." }, 409);
  const by409 = mount([status(), PENDING], { onReplaced });
  await settle();
  expect(by409.asked).toHaveLength(2);
  expect(onReplaced).toHaveBeenCalledTimes(1);
  expect(notices()).toEqual([notRunningWords("replaced")]);
  expect(panel().querySelector(".crewlet-callout")).toBeNull();
  cleanup();

  refuse = null;
  const byEnd = mount([status(), PENDING]);
  await settle();
  const envelope = {
    error: "no_browser",
    message: "No browser.",
    outcome: "withheld",
    reason: "web_denied",
    cause: "",
    floor: 153,
    chromium_major: 0,
  };
  await say(hello(TURN, LAUNCH), end("no_browser", envelope, 409));
  expect(byEnd.asked).toHaveLength(2);
  expect(notices()).toEqual([
    `This box cannot run the agent's browser: ${REASON_CLAUSES.web_denied}.`,
  ]);
  expect(panel().querySelector(".crewlet-callout")).toBeNull();
});

// EVERY OTHER REFUSAL IS THE ENGINE'S, drawn as every screen draws one, with
// the panel's own Watch again beside it: the shared Try again asks only the
// reads that registered for it, which the stream is not.
//
// Mutation: drop `ownRetry`, and a Try again that asks nothing is drawn.
test("a refusal is drawn by QueryState with the panel's own Watch again, never the shared Try again", async () => {
  refuse = () => engineJson({ error: "conflict", message: "Try later." }, 409);
  mount([status()]);
  await settle();
  expect(panel().querySelector(".crewlet-callout")).toBeTruthy();
  expect(button("Try again")).toBeNull();
  expect(button("Watch again")).toBeTruthy();
  refuse = null;
  fireEvent.click(button("Watch again")!);
  await settle();
  expect(bodies).toHaveLength(1);
});

// A REFUSAL SOMETHING IN FRONT OF THE ENGINE WROTE IS NO MISSING JOB, NO
// MALFORMED REQUEST AND NO SESSION THE ENGINE REFUSED: its status says nothing
// of any (`RestError.unanswered`), so the panel offers its Watch again beside
// it, as it does not beside the engine's.
// Mutation: read the status alone, and a gateway's 404, 400 or 401 offers no
// press.
test("a gateway's 404, 400 or 401 to the stream offers Watch again, and the engine's 404 does not", async () => {
  for (const [what, answer, offered] of [
    [
      "a gateway's 404",
      () => new Response(JSON.stringify({ error: "not_found" }), { status: 404 }),
      true,
    ],
    [
      "a gateway's 400",
      () => new Response(JSON.stringify({ error: "bad_request" }), { status: 400 }),
      true,
    ],
    [
      "an auth proxy's 401",
      () => new Response("<html>Sign in to the proxy</html>", { status: 401 }),
      true,
    ],
    [
      "the engine's 404",
      () => engineJson({ error: "not_found", message: "No such job." }, 404),
      false,
    ],
  ] as const) {
    refuse = answer;
    mount([status()]);
    await settle();
    expect(panel().querySelector(".crewlet-callout"), what).toBeTruthy();
    expect(button("Watch again") !== null, what).toBe(offered);
    cleanup();
  }
});

// NO INSTANT IS WORDED: the holder heard the relay by its own clock, which the
// viewer's is never compared with, so "just now" would contradict the dim.
//
// Mutation: word it with how long ago `relay_seen` was.
test("helper_silent's words hold no instant", async () => {
  vi.setSystemTime(Date.parse("2026-06-15T12:00:35Z"));
  await watching();
  for (const seen of ["2026-06-15T12:00:04Z", "2026-06-15T12:01:35Z"]) {
    await say(view(ready({ outcome: "helper_silent", relay_seen: seen })));
    expect(notices(), seen).toEqual([SILENT_BOX_WORDS.heard]);
  }
  await say(view(ready({ outcome: "helper_silent", relay_seen: null })));
  expect(notices()).toEqual([SILENT_BOX_WORDS.unheard]);
});

// A PICTURE THAT UPDATES ON ITS OWN CAN BE STOPPED: Stop watching ends the
// watch the engine records, keeps the last picture dimmed, and Watch opens
// another.
//
// Mutation: leave the stream open on Stop watching.
test("Stop watching ends the fetch and keeps the last picture, dimmed; Watch opens it again", async () => {
  await watching();
  fireEvent.click(button("Stop watching")!);
  await settle();
  expect(latest().cancelled).toBe(true);
  expect(frameBox()?.querySelector("img")?.getAttribute("src")).toBe("blob:frame/1");
  expect(dimmed()).toBe(true);
  expect(notices()).toEqual([HALTED_WORDS.person]);
  fireEvent.click(button("Watch")!);
  await settle();
  expect(bodies).toHaveLength(2);
  expect(button("Stop watching")).toBeTruthy();
});

// STOP WATCHING IS THERE WHENEVER A WATCH IS OPEN, a kept box included, and a
// press that would open nothing is never offered: a halted or superseded
// panel says the answer's words until a stream can serve.
//
// Mutations: draw the label row's button by the answer alone, and a kept box
// has no Stop watching; draw Watch or Watch here while the box is kept.
test("an open loop keeps Stop watching through box_paused, and a halted or superseded panel offers no Watch while no stream can serve, saying the answer's words", async () => {
  const kept = status({ outcome: "box_paused", running: "", checkin: null, relay_seen: null });
  await watching(status(), kept, status());
  await say(view(ready({ outcome: "box_paused" })));
  expect(button("Stop watching")).toBeTruthy();
  fireEvent.click(button("Stop watching")!);
  await settle();
  expect(button("Watch")).toBeNull();
  expect(notices()).toEqual([KEPT_WORDS.picture]);
  await settle(RUNS_POLL_MS);
  expect(button("Watch")).toBeTruthy();
  expect(notices()).toEqual([HALTED_WORDS.person]);
  cleanup();

  await watching(status(), kept, status());
  await say(end("superseded"));
  expect(button("Watch here")).toBeNull();
  expect(notices()).toEqual([KEPT_WORDS.picture]);
  await settle(RUNS_POLL_MS);
  expect(button("Watch here")).toBeTruthy();
  expect(notices()).toEqual([supersededWords(AGENT) + "Watch here"]);
});

// A DEVICE ASKING FOR LESS MOTION opens the panel stopped, one press from
// watching, and no watch is recorded until then.
//
// Mutation: ignore the setting, and the stream opens on its own.
test("under reduced motion it opens stopped, one press from watching", async () => {
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: query === REDUCED_MOTION,
    media: query,
    addEventListener: () => {},
    removeEventListener: () => {},
  }));
  mount([status()]);
  await settle(RUNS_POLL_MS);
  expect(bodies).toHaveLength(0);
  expect(notices()).toEqual([HALTED_WORDS.motion]);
  fireEvent.click(button("Watch")!);
  await settle();
  expect(bodies).toHaveLength(1);
});

// WATCH BECOMES STOP WATCHING IN PLACE: the press that opens a stream keeps
// its control's node, so the focus it holds stays on it, where a panel that
// opened stopped has no other way to watch.
//
// Mutation: say closed until the stream itself is connecting, and the node,
// with its focus, goes for a render.
test("Watch becomes Stop watching in place, keeping its focus", async () => {
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: query === REDUCED_MOTION,
    media: query,
    addEventListener: () => {},
    removeEventListener: () => {},
  }));
  mount([status()]);
  await settle();
  const watch = button("Watch")!;
  watch.focus();
  fireEvent.click(watch);
  await settle();
  expect(button("Stop watching")).toBe(watch);
  expect(document.activeElement).toBe(watch);
});

// FOCUS NEVER FALLS OUT OF THE PANEL, AND MOVES FOR NOTHING ELSE: a control
// that goes while it holds focus hands it to the control in its place (Watch
// here's line goes as Stop watching comes; Stop watching goes as Watch here
// comes), else to the panel (a kept box, which no stream serves); focus that
// left the panel first is never pulled back.
//
// Mutations: hand nothing over, and focus falls to the page; keep what held
// focus once it left, and the stream's end pulls focus back.
test("a control that goes while it holds focus hands it to the one in its place, else to the panel", async () => {
  await watching();
  await say(end("superseded"));
  const here = button("Watch here")!;
  here.focus();
  fireEvent.click(here);
  await settle();
  expect(document.activeElement, "Watch here's focus").toBe(button("Stop watching"));
  await say(hello(TURN, LAUNCH), end("superseded"));
  expect(document.activeElement, "Stop watching's focus").toBe(button("Watch here"));
  cleanup();

  await watching(status(), status({ outcome: "box_paused", running: "", checkin: null }));
  await say(view(ready({ outcome: "box_paused" })));
  button("Stop watching")!.focus();
  fireEvent.click(button("Stop watching")!);
  await settle();
  expect(button("Watch")).toBeNull();
  expect(document.activeElement, "focus with no control in its place").toBe(panel());
  cleanup();

  await watching();
  button("Stop watching")!.focus();
  button("Stop watching")!.blur();
  await say(end("superseded"));
  expect(document.activeElement, "focus the person took away").toBe(document.body);
});

// FOCUS IS KEPT WHILE THE WINDOW IS BEHIND: another app in front blurs the
// control holding focus, which the document keeps, so a stream that ends
// meanwhile still hands Stop watching's focus to Watch here, for the person's
// return.
//
// Mutation: forget focus at any blur nothing in the panel is related to, and
// focus falls to the page.
test("a control that goes while the window is behind still hands its focus on", async () => {
  const { blurWindow } = await import("~/test/windowFocus.ts");
  await watching();
  button("Stop watching")!.focus();
  blurWindow();
  await say(end("superseded"));
  expect(button("Stop watching")).toBeNull();
  expect(document.activeElement).toBe(button("Watch here"));
});

// A TAB IN THE BACKGROUND SHOWS NOTHING, so its stream is a watch recorded of
// nobody: hiding the tab ends it, and the tab in front again opens another.
//
// Mutation: watch while the panel intersects the viewport alone.
test("a hidden tab ends the stream, and the tab in front opens it again", async () => {
  await watching();
  const shown = vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
  act(() => {
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await settle();
  expect(latest().cancelled).toBe(true);
  shown.mockReturnValue("visible");
  act(() => {
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await settle();
  expect(bodies).toHaveLength(2);
});

// A VIEW OR AN ANSWER THIS BUILD CANNOT READ is never drawn as one it can: the
// last readable stays, and the panel says, as the row does, to reload; so
// does a view record carrying no view at all.
//
// Mutations: draw the refused view, and its tabs replace the last ones; skip
// a view record that carried none.
test("a refused view and an unreadable status answer say to reload", async () => {
  await watching();
  await say(
    view({ ...ready({ tabs: [{ ...ready().tabs[0]!, title: "Refused" }] }), outcome: "streaming" }),
  );
  expect(screen.queryByText("Refused")).toBeNull();
  expect(screen.getByText("Example Domain")).toBeTruthy();
  expect(notices()).toEqual([UNREADABLE_ANSWER + "Reload"]);
  cleanup();

  await watching();
  await say(view(null));
  expect(screen.getByText("Example Domain")).toBeTruthy();
  expect(notices()).toEqual([UNREADABLE_ANSWER + "Reload"]);
  cleanup();

  bodies = [];
  mount([{ ...status(), outcome: "streaming" } as unknown as ExecutorBrowserAnswer]);
  await settle();
  expect(notices()).toEqual([UNREADABLE_ANSWER + "Reload"]);
  expect(bodies).toHaveLength(0);
});

// EVERY OUTCOME AND EVERY STOP IS SAID IN ITS OWN WORDS, a presence exactly
// where the row words one and in place of the run state, and `not_running`
// by the record's status, never every one as an ended run.
//
// Mutations: drop an outcome's words; word every `not_running` as ended; say
// a presence and the run state both; word `absent` "".
test("says every outcome and every stop in its own words", async () => {
  const said = async (answer: ExecutorBrowserAnswer) => {
    mount([answer]);
    await settle();
    const lines = notices();
    cleanup();
    return lines;
  };
  expect(await said(status({ outcome: "launching" }))).toEqual([LAUNCHING_WORDS]);
  expect(await said(status({ outcome: "owner_silent", node: "node-b" }))).toEqual([
    silentOwnerSentence("node-b"),
  ]);
  expect(await said(status({ outcome: "owner_silent", node: "" }))).toEqual([
    silentOwnerSentence(""),
  ]);
  expect(await said(status({ outcome: "helper_silent", relay_seen: null }))).toEqual([
    SILENT_BOX_WORDS.unheard,
  ]);
  expect(await said(status({ outcome: "box_paused" }))).toEqual([KEPT_WORDS.none]);
  expect(await said(status({ outcome: "no_browser", browser: null }))).toEqual([NO_BROWSER_WORDS]);
  expect(
    await said(
      status({
        outcome: "live_view_unavailable",
        floor: 160,
        browser: { ...status().browser!, chromium_major: 158 },
      }),
    ),
  ).toEqual([belowFloorWords(158, 160)]);
  for (const [state, words] of [
    ["replaced", "A later launch replaced this one."],
    ["ended", "This run has ended."],
    ["", "This run has ended."],
    ["resumed", "This launch is no longer running."],
  ] as const) {
    expect(await said(status({ outcome: "not_running", status: state })), state).toEqual([words]);
  }
  expect(await said(status(supervised("absent", "crashed_out")))).toEqual([
    PANEL_PRESENCE_WORDS.absent,
  ]);
  for (const presence of BROWSER_SUPERVISOR_PRESENCES) {
    expect(await said(status(supervised(presence))), presence).toEqual(
      PRESENCE_WORDS[presence] ? [PANEL_PRESENCE_WORDS[presence]] : [],
    );
  }
  for (const state of BROWSER_RUN_STATES) {
    expect(await said(status(supervised("answering", state))), state).toEqual(
      RUN_STATE_WORDS[state] ? [runStateSentence(state)] : [],
    );
  }

  // THE STOPS.
  const stopped = async (records: Parameters<typeof say>) => {
    await watching();
    await say(...records);
    const lines = notices();
    cleanup();
    return lines;
  };
  expect(await stopped([end("superseded")])).toEqual([supersededWords(AGENT) + "Watch here"]);
  const refusal = { error: "unauthorized", message: "No.", reason: "not_lead", grants: ["admin"] };
  const [refused] = await stopped([end("refused", refusal, 403)]);
  expect(refused, "a refusal on authority, which no press changes").toContain("not_lead");
  expect(refused).not.toContain("Watch again");
  mount([status()]);
  await settle();
  latest().sendBytes(new Uint8Array([0, 0, 0, 2, 0x7b, 0x7d]));
  await settle();
  expect(notices()).toEqual([MALFORMED_WORDS + "Watch again"]);
  cleanup();
  mount([status()]);
  await settle();
  await say(hello(TURN, LAUNCH, { v: 2 }));
  expect(notices()).toEqual([UNREADABLE_ANSWER + "Reload"]);
  cleanup();
  uninstall();
  bodies = [];
  mount([status()]);
  await settle();
  expect(bodies).toHaveLength(0);
  expect(notices()).toEqual([UNLEARNED_WORDS + "Reload"]);
});

// NOTHING OF CREWLET'S IS DRAWN OVER THE FRAME: a page can draw what looks
// like one of Crewlet's own dialogs, so the frame's box holds the picture
// alone.
//
// Mutation: draw a caption inside the frame's box.
test("draws nothing over the frame", async () => {
  await watching();
  await say(view(ready({ outcome: "helper_silent" })));
  const box = frameBox()!;
  expect([...box.children].map((c) => c.tagName)).toEqual(["IMG"]);
  expect(box.textContent).toBe("");
});

// THE <img> IS HANDED ONLY DECODED PICTURES, and asks for no decoding of its
// own: the last picture stays while the next decodes, and one that cannot be
// decoded never reaches it, so its box is never painted empty between frames.
//
// Mutations: hand the <img> each frame as it comes; mark it decoding="async".
test("the frame's <img> takes a picture only once it is decoded, and never one that cannot be", async () => {
  const held: HeldDecode[] = [];
  const restore = standInDecode(held);
  const answer = async (url: string, how: "decoded" | "refused") => {
    held.find((d) => d.url === url)![how]();
    await settle();
  };
  const img = () => frameBox()?.querySelector("img") ?? null;
  try {
    mount([status()]);
    await settle();
    await say(hello(TURN, LAUNCH), view(ready()), frame(JPEG));
    expect(frameBox(), "the box a first frame is expected in").not.toBeNull();
    expect(img(), "a first frame still decoding").toBeNull();
    await answer("blob:frame/1", "decoded");
    expect(img()?.getAttribute("src")).toBe("blob:frame/1");
    expect(img()?.hasAttribute("decoding")).toBe(false);
    await say(frame(JPEG));
    expect(img()?.getAttribute("src"), "while the next decodes").toBe("blob:frame/1");
    await answer("blob:frame/2", "refused");
    expect(img()?.getAttribute("src"), "after one that cannot be decoded").toBe("blob:frame/1");
    await say(frame(JPEG));
    await answer("blob:frame/3", "decoded");
    expect(img()?.getAttribute("src")).toBe("blob:frame/3");
  } finally {
    restore();
  }
});

// A SCREEN READER IS TOLD A CHANGE OF STATE, never a frame or the clock.
//
// Mutation: put a time in the status region, and it changes with the clock.
test("tells only a change of state to a screen reader", async () => {
  await watching();
  const live = spoken();
  expect(live).toBe("Showing the agent's browser.");
  await say(frame(JPEG));
  await settle(5_000);
  expect(spoken()).toBe(live);
  await say(view(ready({ outcome: "box_paused" })));
  expect(spoken()).toBe(KEPT_WORDS.picture);
  expect(spoken()).not.toMatch(/\d/);
});

// A WITHHELD BROWSER ON A TURN'S PAGE, which has no box card, says why in the
// row's own composition: the reason's clause, a full stop, then what to change.
//
// Mutations: frame the clause with a second literal; run the cause into it.
test("a withheld browser on a turn page says withheldWords and draws no frame", async () => {
  mount([withheld("playwright_missing", "npm_too_old")], { row: false });
  await settle();
  expect(frameBox()).toBeNull();
  expect(bodies).toHaveLength(0);
  expect(notices()).toEqual([
    `This box cannot run the agent's browser: ${REASON_CLAUSES.playwright_missing}. ${CAUSE_WORDS.npm_too_old}`,
  ]);
});

// BEFORE ANY ANSWER, a place with no box card says it is asking.
test("says it is asking before the first answer", () => {
  mount([withheld("web_denied", "")], { row: false });
  expect(notices()).toEqual([ASKING_WORDS]);
});

/** One committed render of the panel: its notice lines, what a screen reader was told, its buttons and its stop. */
interface Drawn {
  notices: string[];
  spoken: string;
  buttons: string[];
  stop: string;
}

/** Records the panel as each commit left it: drawn after the panel, it commits with every render of its place. */
function Commits({ watch, into }: { watch: BrowserWatch; into: Drawn[] }) {
  useLayoutEffect(() => {
    into.push({
      notices: notices(),
      spoken: spoken(),
      buttons: within(panel())
        .queryAllByRole("button")
        .map((b) => b.textContent ?? ""),
      stop: watch.screen.stop?.code ?? "",
    });
  });
  return null;
}

/** The panel of LAUNCH, its status read answering answers as `mount`'s does, and every commit it made. */
function mountCommits(answers: (ExecutorBrowserAnswer | typeof PENDING)[]) {
  const drawn: Drawn[] = [];
  const store = new Store();
  const socket = new LiveSocket(store);
  let asked = 0;
  socket.query = ((what: string) => {
    if (what !== "executor_browser") return Promise.resolve({});
    const answer = answers[Math.min(++asked, answers.length) - 1];
    return answer === PENDING ? new Promise(() => {}) : Promise.resolve(answer);
  }) as typeof socket.query;
  function Place() {
    const watch = useBrowserWatch(TURN, LAUNCH, { enabled: true, running: true, row: true });
    return (
      <>
        <BrowserPanel watch={watch} agent={AGENT} />
        <Commits watch={watch} into={drawn} />
      </>
    );
  }
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Place />
    </ClientContext.Provider>,
  );
  return drawn;
}

// ONE ANSWER, THE NEWEST BY ARRIVAL, IN EVERY RENDER THAT COMMITS: the render
// that draws a stream's end draws the outcome it named, never the older answer
// beside it. Drawn a render late, a stop after a ready view drew an empty
// notice line and an empty status, and a replaced launch said its kept box's
// words again with its buttons gone.
//
// Mutation: fold the stream's views and stop into the answer in an effect, and
// the first render with the stop draws the last view's words, or none.
test("the render that draws a stream's end says its outcome, never the answer before it", async () => {
  const ended = { error: "not_running", status: "ended", message: "Not running." };
  const replaced = { error: "not_running", status: "replaced", message: "Not running." };
  for (const [what, last, envelope, says] of [
    ["a stop after a ready view", ready(), ended, notRunningWords("ended")],
    [
      "replaced while the box is kept",
      ready({ outcome: "box_paused" }),
      replaced,
      notRunningWords("replaced"),
    ],
  ] as const) {
    const drawn = mountCommits([status(), PENDING]);
    await settle();
    await say(hello(TURN, LAUNCH), view(last), frame(JPEG));
    const from = drawn.length;
    await say(end("not_running", envelope, 409));
    const stopped = drawn.slice(from).filter((d) => d.stop === "ended");
    expect(stopped.length, what).toBeGreaterThan(0);
    for (const d of stopped) {
      expect(d, what).toEqual({ notices: [says], spoken: says, buttons: [], stop: "ended" });
    }
    expect(
      drawn.flatMap((d) => d.notices),
      `${what}: an empty notice line`,
    ).not.toContain("");
    cleanup();
  }
});

// A VIEW AND THE END AFTER IT, READ IN ONE CHUNK, ARE TAKEN IN THE STREAM'S
// ORDER: they land in one render, and every render that draws the stop says
// the end, never the view's words beside the stopped stream.
//
// Mutation: fold the stop before the view, and a kept box's words stand over
// a stream a later launch ended until the status read answers.
test("a view and the end the stream sent after it, read together, say the end", async () => {
  const replaced = { error: "not_running", status: "replaced", message: "Not running." };
  const says = notRunningWords("replaced");
  const drawn = mountCommits([status(), PENDING]);
  await settle();
  await say(hello(TURN, LAUNCH), view(ready()), frame(JPEG));
  const from = drawn.length;
  await say(view(ready({ outcome: "box_paused" })), end("not_running", replaced, 409));
  const stopped = drawn.slice(from).filter((d) => d.stop === "ended");
  expect(stopped.length).toBeGreaterThan(0);
  for (const d of stopped) {
    expect(d).toEqual({ notices: [says], spoken: says, buttons: [], stop: "ended" });
  }
});

/**
 * The panel's buttons, as text, in its order: its own and the controls', but
 * the held page's and the place Stop watching keeps, unseen, while held.
 */
const buttons = () =>
  [...panel().querySelectorAll("button:not(.browser-control-page *, [inert])")].map(
    (b) => b.textContent ?? "",
  );
/** The picture's attributes: a picture nobody acts in carries its own three alone. */
const pictureAttributes = () => frameBox()!.querySelector("img")!.getAttributeNames().sort();
/** The controls drawn in the panel, or null. */
const controls = () => within(panel()).queryByRole("group", { name: controlsLabel(AGENT) });
/** Who the controls say has the browser, wherever they are drawn. */
const who = () =>
  screen
    .queryByRole("group", { name: controlsLabel(AGENT) })
    ?.querySelector(".browser-control-who > span:last-child")?.textContent;
/** Presses a press of the controls by its words, wherever they are drawn. */
const pressing = async (name: string) => {
  act(() => screen.getByRole("button", { name }).click());
  await settle();
};

/** A browser nobody holds, which the reader may take. */
const FREE = { control: controlView("free"), may_control: true } as const;

/** A panel of a browser the reader takes, and holds by the view that says so. */
async function holding() {
  const mounted = mount([status(FREE)]);
  await settle();
  await say(hello(TURN, LAUNCH), view(ready(FREE)), frame(JPEG));
  // The press, then the warning's confirmation.
  await pressing(CONTROL_ACTIONS.take);
  await pressing(CONTROL_ACTIONS.take);
  await say(view(ready({ ...FREE, control: controlView("held") })));
  expect(who()).toBe(plain(controllingWords(AGENT)));
  return mounted;
}

// A PANEL WHOSE BROWSER CANNOT BE TAKEN, by anybody, is drawn as it always
// was: none of the controls' code is fetched for it, and nothing of theirs is
// on the panel or its picture.
//
// Mutation: fetch the controls whatever the answer says.
test("a panel whose answer carries no control loads none of the controls, and is drawn as before", async () => {
  await watching();
  await say(view(ready()));
  expect(loads).toBe(0);
  expect(controls()).toBeNull();
  expect(panel().querySelector("[class*='browser-control'], textarea")).toBeNull();
  expect(pictureAttributes()).toEqual(["alt", "draggable", "src"]);
  expect(buttons()).toEqual([PANEL_ACTIONS.stop]);
});

// EVERY READER OF A BROWSER THAT CAN BE TAKEN IS TOLD WHO HAS IT, one who may
// only watch among them: their controls say who, by the chart's name, and
// draw Take held with why they cannot take it, as every write control is
// drawn; the picture takes nothing. The code comes once for the page, however
// many views follow.
//
// Mutations: fetch the controls only where the answer offers the reader a
// take; leave Take out where they cannot take it.
test("a reader who may only watch is told who has the browser, and why they cannot take it", async () => {
  const sams = { control: controlView("held", { holder: "sam", you: false }), may_control: false };
  mount([status(sams)]);
  await settle();
  await say(hello(TURN, LAUNCH), view(ready(sams)), frame(JPEG));
  expect(who()).toBe("Sam Lee is controlling this browser.");
  expect(buttons()).toEqual([PANEL_ACTIONS.stop, CONTROL_ACTIONS.take]);
  const take = within(panel()).getByRole("button", {
    name: CONTROL_ACTIONS.take,
    description: TAKE_HELD.refused,
  });
  expect(take.getAttribute("aria-disabled")).toBe("true");
  expect(pictureAttributes()).toEqual(["alt", "draggable", "src"]);
  expect(panel().querySelector("textarea")).toBeNull();
  await say(view(ready(sams)), view(ready({ ...sams, control: controlView("free") })));
  expect(loads).toBe(1);
});

// WHILE THIS TAB HOLDS THE BROWSER, Stop watching gives way to the controls'
// ways out, since a hold without its picture is blind, and the picture takes
// the pointer, a press on it handing the keyboard to the sink its keys are
// read on. An Escape in the panel is claimed while it holds, whatever is held
// with it, so nothing round the panel closes it; let go, the panel is what it
// was.
//
// Mutations: draw Stop watching whatever the controls hold; leave the
// picture's handlers off it; drop the panel's claim of Escape, or claim only
// one with nothing held.
test("held, Stop watching gives way to Hand back, and the picture takes the pointer and the keyboard", async () => {
  await holding();
  expect(buttons()).toEqual([CONTROL_ACTIONS.handBack, CONTROL_ACTIONS.letGo]);
  expect(within(controls()!).getByText(KEYS_HELP)).toBeTruthy();
  const sink = within(panel()).getByRole("textbox", { name: SINK_LABEL });
  const picture = frameBox()!.querySelector("img")!;
  act(() => {
    fireEvent.mouseDown(picture, { button: 0, clientX: 4, clientY: 4 });
  });
  expect(document.activeElement).toBe(sink);
  const escape = (at: Element, held: KeyboardEventInit = {}) =>
    !fireEvent.keyDown(at, { key: "Escape", code: "Escape", ...held });
  expect(escape(button(CONTROL_ACTIONS.handBack)!)).toBe(true);
  for (const held of [{ ctrlKey: true }, { altKey: true }, { metaKey: true }, { shiftKey: true }]) {
    expect(escape(button(CONTROL_ACTIONS.handBack)!, held), JSON.stringify(held)).toBe(true);
  }

  act(() => button(CONTROL_ACTIONS.letGo)!.click());
  await settle();
  expect(engine.of("release")).toHaveLength(1);
  expect(buttons()).toContain(PANEL_ACTIONS.stop);
  expect(pictureAttributes()).toEqual(["alt", "draggable", "src"]);
  expect(escape(button(PANEL_ACTIONS.stop)!)).toBe(false);
});

// THE TABS ARE LISTED ONCE: while the controls draw them, as presses that put
// a tab in view, the panel's own list of them, as text, gives way, and it
// comes back as the hold ends.
//
// Mutation: draw the panel's list whatever the controls draw.
test("while this tab holds the browser, its tabs are listed once, as presses", async () => {
  await holding();
  const pressed = () => within(panel()).queryByRole("list", { name: TABS_LABEL });
  expect(pressed()).not.toBeNull();
  expect(panel().querySelector(".browser-tabs")).toBeNull();
  act(() => button(CONTROL_ACTIONS.letGo)!.click());
  await settle();
  expect(pressed()).toBeNull();
  expect(panel().querySelector(".browser-tabs")).not.toBeNull();
});

// FOCUS A PRESS OF THE CONTROLS MOVES STAYS IN THEM: the press that ends the
// hold lands it on their group, and Stop watching, drawn again in the same
// commit, takes none of it.
//
// Mutation: land nothing as control ends, and focus falls to the page, which
// the panel hands to Stop watching.
test("a press of the controls that ends the hold keeps focus in them", async () => {
  await holding();
  const letGo = button(CONTROL_ACTIONS.letGo)!;
  act(() => letGo.focus());
  act(() => letGo.click());
  await settle();
  expect(button(PANEL_ACTIONS.stop)).not.toBeNull();
  expect(document.activeElement).toBe(controls());
});

// A STREAM ANOTHER TAB TOOK OVER leaves this tab's hold without its picture:
// the controls stay, with no capture, beside the panel's Watch here that shows
// it again, and both ways out.
//
// Mutation: take the controls down with the stream, or leave the capture up.
test("a stream superseded while this tab holds the browser keeps its ways out, and no capture", async () => {
  await holding();
  await say(end("superseded"));
  expect(buttons()).toEqual([CONTROL_ACTIONS.handBack, CONTROL_ACTIONS.letGo, PANEL_ACTIONS.here]);
  expect(controls()?.textContent).toContain(`${UNSEEN_TITLE}${unseenWords(PANEL_ACTIONS.here)}`);
  expect(panel().querySelector("textarea")).toBeNull();
  expect(pictureAttributes()).toEqual(["alt", "draggable", "src"]);
  expect(engine.of("release")).toEqual([]);
});

// A PANEL MOVED WITHIN ONE SCREEN UPDATE, its place drawn anew, keeps the
// hold: the new panel shows the job's controls before any answer of its own,
// so the hold is never left with no panel showing it.
//
// Mutation: find the controls by the panel's answer alone, and the moved
// panel draws none until it is answered, the hold let go meanwhile.
test("a panel moved within one screen update keeps this tab's hold", async () => {
  const { move } = await holding();
  move(1);
  await settle();
  expect(who()).toBe(plain(controllingWords(AGENT)));
  expect(engine.of("release")).toEqual([]);
});

// STOP WATCHING GIVES WAY FROM THE CONFIRM UNTIL THE HAND-BACK IS ANSWERED:
// while the take is asked, while the hold is interrupted and while the
// hand-back is out, as while held, and an Escape in the panel is claimed
// throughout.
//
// Mutations: offer Stop watching, and leave Escape unclaimed, while the take
// is asked, interrupted, or handed back.
test("Stop watching gives way while this tab takes, is interrupted or hands the browser back", async () => {
  const away = (state: string) => {
    expect(buttons(), state).not.toContain(PANEL_ACTIONS.stop);
    expect(!fireEvent.keyDown(panel(), { key: "Escape", code: "Escape" }), state).toBe(true);
  };
  mount([status(FREE)]);
  await settle();
  await say(hello(TURN, LAUNCH), view(ready(FREE)), frame(JPEG));
  await pressing(CONTROL_ACTIONS.take);
  await pressing(CONTROL_ACTIONS.take);
  expect(who()).toBe(plain(takingWords(AGENT)));
  away("taking");
  await say(view(ready({ ...FREE, control: controlView("held") })));
  await say(view(ready({ ...FREE, control: controlView("taking") })));
  expect(who()).toBe(plain(interruptedWords(AGENT)));
  away("interrupted");
  await say(view(ready({ ...FREE, control: controlView("held") })));
  engine.answer("handBack", "hang");
  await pressing(CONTROL_ACTIONS.handBack);
  act(() => screen.getByRole("radio", { name: "Done" }).click());
  await pressing(CONTROL_ACTIONS.handBack);
  expect(engine.of("handBack")).toHaveLength(1);
  away("handing back");
});

// A HOLD KEEPS ITS CONTROLS AS THE RUN MOVES ON: the place follows a later
// launch, and until that one answers the panel shows the held launch's last
// picture, said replaced, with its controls, so nobody lets the hold go
// unannounced, and the end the engine then gives it is said there.
//
// Mutation: hand the controls the launch the place follows, rather than the
// one it shows.
test("a later launch keeps the held launch's controls until the hold's end is said", async () => {
  const { follow } = await holding();
  follow("0c4b1d2e-7f6a-4c3b-9e8d-5a2f1b0c9d8e");
  await settle(1_000);
  expect(notices()).toContain(notRunningWords("replaced"));
  expect(who()).toBe(plain(controllingWords(AGENT)));
  expect(engine.of("release")).toEqual([]);
  engine.answer("renew", refusal(409, "control_not_held", { ended_by: "job_ended" }));
  await settle(TAKEN.renew_every_ms);
  expect(controls()?.textContent).toContain(endedWords("job_ended", null, TAKEN));
});

// WHILE THIS TAB HOLDS THE BROWSER ITS TABS ARE LISTED ONCE, whatever the
// stream does: the held page draws the newest view's as presses, held with
// why the page takes nothing, as the stream reconnects, or as its newest view
// is one this build cannot read, which is said as such beside a picture still
// live, with what reloading the dashboard costs.
//
// Mutations: draw the held page's tabs only from a view of the stream live
// now; say a view this build cannot read is a picture not live.
test("while held, the tabs stay listed as held presses as the stream reconnects or sends a view this build cannot read", async () => {
  await holding();
  const second = { ...ready().tabs[0]!, id: "t2", title: "Invoices", front: false };
  const heldView = ready({ ...FREE, control: controlView("held") });
  const twoTabs = { ...heldView, tabs: [...heldView.tabs, second] };
  await say(view(twoTabs));
  const pressed = () => within(panel()).queryByRole("list", { name: TABS_LABEL });
  const listedOnce = (state: string) => {
    expect(pressed(), state).not.toBeNull();
    expect(panel().querySelector(".browser-tabs"), state).toBeNull();
    const other = within(pressed()!).getAllByRole("button")[1]!;
    expect(other.getAttribute("aria-disabled"), state).toBe("true");
  };
  await say(end("draining"));
  listedOnce("reconnecting");
  expect(controls()?.textContent).toContain(PAUSED_WORDS.waiting);
  await settle(1_000);
  await say(hello(TURN, LAUNCH), view(twoTabs), frame(JPEG));
  await say(view({ ...twoTabs, outcome: "streaming" } as unknown as BrowserView));
  expect(dimmed()).toBe(false);
  listedOnce("a view this build cannot read");
  expect(controls()?.textContent).toContain(PAUSED_WORDS.unreadable);
  expect(controls()?.textContent).not.toContain(PAUSED_WORDS.waiting);
});

// NOBODY TAKES OR ACTS IN A BROWSER THEY CANNOT SEE: while the picture is
// dimmed, its supervisor gone quiet, Take waits for it to be live, and a held
// picture takes neither the pointer nor the keys.
//
// Mutation: tell the controls the picture is live wherever one is drawn,
// dimmed or not.
test("a dimmed picture takes nothing, and Take waits for it to be live", async () => {
  const absent = supervised("absent") as Partial<BrowserView>;
  mount([status(FREE)]);
  await settle();
  await say(hello(TURN, LAUNCH), view(ready({ ...FREE, ...absent })), frame(JPEG));
  expect(dimmed()).toBe(true);
  const take = within(panel()).getByRole("button", {
    name: CONTROL_ACTIONS.take,
    description: TAKE_HELD.unseen,
  });
  expect(take.getAttribute("aria-disabled")).toBe("true");
  cleanup();
  await settle();

  bodies = [];
  await holding();
  const sink = () => panel().querySelector("textarea.browser-control-sink");
  expect(sink()).not.toBeNull();
  await say(view(ready({ ...FREE, ...absent, control: controlView("held") })));
  expect(dimmed()).toBe(true);
  expect(sink()).toBeNull();
  act(() => {
    fireEvent.mouseDown(frameBox()!.querySelector("img")!, { button: 0, clientX: 4, clientY: 4 });
  });
  await settle(1_000);
  expect(engine.of("input")).toEqual([]);
});

// A LOAD OF THE CONTROLS THAT FAILS IS SAID, on the page and to a screen
// reader, with Reload and Try again. Try again asks again, the panel taking
// its focus while the load is out, never Stop watching, whose next press
// would end the watch; and the failure goes with the last panel, so the next
// panel never says it before a load of its own fails.
//
// Mutations: never say a failure, or say it on the page alone; make Try
// again ask nothing; land its focus on Stop watching; keep a failure past the
// last panel.
test("a load of the controls that fails says so, asks again, and goes with the last panel", async () => {
  let next: "fail" | "load" | "wait" = "fail";
  const loader = () => {
    loads++;
    if (next === "fail") return Promise.reject(new Error("The controls' chunk did not load."));
    return next === "load"
      ? Promise.resolve(controlCode)
      : new Promise<typeof controlCode>(() => {});
  };
  const watched = async () => {
    bodies = [];
    mount([status(FREE)]);
    await settle();
    await say(hello(TURN, LAUNCH), view(ready(FREE)), frame(JPEG));
  };
  loadControlsForTest(loader);
  await watched();
  expect(notices()).toContain(
    `${CONTROLS_FAILED_WORDS}${PANEL_ACTIONS.reload}${PANEL_ACTIONS.retry}`,
  );
  expect(spoken()).toContain(CONTROLS_FAILED_WORDS);
  expect(controls()).toBeNull();
  const retry = button(PANEL_ACTIONS.retry)!;
  act(() => retry.focus());
  next = "load";
  fireEvent.click(retry);
  await settle();
  expect(controls()).not.toBeNull();
  expect(notices().join(" ")).not.toContain(CONTROLS_FAILED_WORDS);
  expect(document.activeElement).toBe(panel());
  expect(loads).toBe(2);
  cleanup();

  loadControlsForTest(loader);
  next = "fail";
  await watched();
  expect(spoken()).toContain(CONTROLS_FAILED_WORDS);
  cleanup();
  next = "wait";
  // Every node drawn from here on, kept as it was drawn: a notice drawn and
  // taken down at once is among them.
  const drawn: Node[] = [];
  const keep = (records: MutationRecord[]) => {
    for (const record of records) drawn.push(...record.addedNodes);
  };
  const watcher = new MutationObserver(keep);
  watcher.observe(document.body, { childList: true, subtree: true });
  await watched();
  keep(watcher.takeRecords());
  watcher.disconnect();
  expect(drawn.map((node) => node.textContent ?? "").join("\n")).not.toContain(
    CONTROLS_FAILED_WORDS,
  );
  expect(loads).toBe(4);
});

// THE CONTROLS AND THE HAND-BACK'S FORM ARE THE PANEL'S, never part of the
// page outline Ask Crewlet is sent: what a person writes the agent, and what
// they hold, stay out of every question, as the page in the picture does.
//
// Mutation: draw the controls beside the panel's root rather than inside it.
test("the controls and the hand-back's form are never part of the page outline Ask Crewlet is sent", async () => {
  await holding();
  await pressing(CONTROL_ACTIONS.handBack);
  const note = screen.getByRole("textbox", { name: NOTE_LABEL });
  fireEvent.change(note, { target: { value: "SECRET-NOTE for the agent" } });
  const outline = JSON.stringify(buildPageView(document.body));
  for (const word of [
    "SECRET-NOTE",
    NOTE_LABEL,
    CONTROL_ACTIONS.handBack,
    CONTROL_ACTIONS.keep,
    controlsLabel(AGENT),
    SINK_LABEL,
    KEYS_HELP,
    plain(controllingWords(AGENT)),
  ]) {
    expect(outline, word).not.toContain(word);
  }
});

// HOW FAST A HELD BROWSER SHOWS INPUT IS TIMED BY THE PANEL'S OWN PAINTS: the
// frame first to show a batch, once painted (the animation frame that draws
// it, then the task after it), gives the batch its sample, from the person's
// act to that paint, and the sample rides the next batch.
//
// Mutation: leave the outbox unfed by the panel's paints.
test("a held browser's batch is timed from the person's act to the paint first showing it", async () => {
  const draws: (() => void)[] = [];
  const tasks: (() => void)[] = [];
  vi.stubGlobal("requestAnimationFrame", (draw: () => void) => draws.push(draw));
  vi.stubGlobal("cancelAnimationFrame", () => {});
  vi.stubGlobal(
    "MessageChannel",
    class {
      port1 = { onmessage: () => {}, close: () => {} };
      port2 = { postMessage: () => tasks.push(() => this.port1.onmessage()) };
    },
  );
  await holding();
  /** Presses a press of the held page's at the instant its click says, on the panel's clock. */
  const pressAt = async (name: string) => {
    const click = new MouseEvent("click", { bubbles: true, cancelable: true });
    Object.defineProperty(click, "timeStamp", { value: performance.now() });
    act(() => void button(name)!.dispatchEvent(click));
    await settle();
    return click.timeStamp;
  };
  const pressed = await pressAt("Back");
  await say(frame(JPEG, { seq: 2, batch: { epoch: TAKEN.epoch, seqs: [1], box_ms: 90 } }));
  await settle(40);
  const painted = performance.now();
  act(() => {
    for (const draw of draws.splice(0)) draw();
    for (const task of tasks.splice(0)) task();
  });
  await pressAt("Forward");
  const [first, second] = engine.of("input").map((sent) => sent.body);
  expect(first).not.toHaveProperty("latency");
  expect(second?.latency).toEqual([{ seq: 1, key_to_paint_ms: Math.round(painted - pressed) }]);
});
