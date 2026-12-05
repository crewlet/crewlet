/**
 * A seat's browser panel: the screen as its box reports it, its tabs as text,
 * and what it says of every answer and every stop.
 *
 * Mounted as a place mounts it, with its one watch (`watch.ts`), over the real
 * stream loop answering the engine's bodies and the real status read
 * answering from the case, on a faked clock. Object URLs are counted, never
 * made, and each picture is decoded as soon as it is asked (`standInDecode`),
 * since jsdom decodes none; a case that says otherwise answers each itself.
 */

import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { useLayoutEffect } from "react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { buildPageView } from "~/app/assistant/view.ts";
import { REDUCED_MOTION } from "~/components/time/SpanBar.tsx";
import { BROWSER_RUN_STATES, BROWSER_SUPERVISOR_PRESENCES } from "~/contract/browser.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { RUNS_POLL_MS } from "~/lib/runs.ts";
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
import { engineJson } from "~/test/engineAnswer.ts";
import { BrowserPanel } from "./BrowserPanel.tsx";
import { useBrowserWatch, type BrowserWatch } from "./watch.ts";
import {
  ASKING_WORDS,
  CAUSE_WORDS,
  HALTED_WORDS,
  KEPT_WORDS,
  LAUNCHING_WORDS,
  MALFORMED_WORDS,
  NO_BROWSER_WORDS,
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

const { createObjectURL, revokeObjectURL } = URL;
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
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => {
      if (refuse) return refuse();
      const body = fedBody();
      bodies.push(body);
      return streamAnswer(body.stream);
    }),
  );
});

afterEach(() => {
  cleanup();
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
  const socket = new LiveSocket(store);
  const asked: Record<string, unknown>[] = [];
  socket.query = ((what: string, params?: Record<string, unknown>) => {
    if (what !== "executor_browser") return Promise.resolve({});
    asked.push(params ?? {});
    const answer = answers[Math.min(asked.length, answers.length) - 1];
    if (answer === PENDING) return new Promise(() => {});
    return answer instanceof Error ? Promise.reject(answer) : Promise.resolve(answer);
  }) as typeof socket.query;
  function Place() {
    const watch = useBrowserWatch(TURN, LAUNCH, { enabled: true, running, row, onReplaced });
    return <BrowserPanel watch={watch} agent={AGENT} />;
  }
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Place />
    </ClientContext.Provider>,
  );
  return { asked };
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
