/**
 * A seat's browser's screen while its panel is seen: one stream open while it
 * serves somebody looking, its frames as pictures typed here, each shown once
 * decoded and never more than two held, and every stop kept as long as it
 * should be.
 *
 * The loop is the real one (`protocol/browserStream.ts`), over `fetch`
 * answering the engine's bodies as the suites' encoder writes them, on a
 * faked clock; object URLs are counted, never made, and each picture's decode
 * is answered by the case (`standInDecode`).
 */

import { act, cleanup, render, renderHook } from "@testing-library/react";
import { useEffect, useLayoutEffect } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import { BROWSER_LATENCY_MAX_SAMPLES } from "~/contract/browser.ts";
import { setTabReader } from "~/protocol/signin.ts";
import type { BrowserBatchTag } from "~/protocol/types.ts";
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
  type StreamRecord,
} from "~/test/browserStream.ts";
import { eventually } from "~/test/settle.ts";
import { useBrowserStream, type BrowserPaint, type BrowserScreen } from "./useBrowserStream.ts";

const TURN = "turn-7";
const LAUNCH = "6f2d9c1e-4b7a-4e3f-8a5d-1c9e7b3f2a60";
const NEXT = "1c9e7b3f-2a60-4e3f-8a5d-6f2d9c1e4b7a";
const JPEG = new Uint8Array([0xff, 0xd8, 1, 2, 3, 0xff, 0xd9]);

const { createObjectURL, revokeObjectURL } = URL;
/** Every picture made, by its URL, and every URL revoked. */
let made: Map<string, Blob>;
let revoked: string[];
let uninstall: () => void;
/** The bodies the engine answered, one a request, fed by the case. */
let bodies: ReturnType<typeof fedBody>[];
/** Each decode the hook asked, in order, which the case answers. */
let decodes: HeldDecode[];
let restoreDecode: () => void;

beforeEach(() => {
  vi.useFakeTimers();
  made = new Map();
  revoked = [];
  decodes = [];
  restoreDecode = standInDecode(decodes);
  Object.assign(URL, {
    createObjectURL: (blob: Blob) => {
      const url = `blob:frame/${made.size + 1}`;
      made.set(url, blob);
      return url;
    },
    revokeObjectURL: (url: string) => revoked.push(url),
  });
  uninstall = setTabReader({
    current: () => "018f3a9c-0000-7000-8000-0000000000aa",
    moved: () => {},
  });
  bodies = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => {
      const body = fedBody();
      bodies.push(body);
      return streamAnswer(body.stream);
    }),
  );
});

afterEach(() => {
  // UNMOUNTED FIRST, under the case's own stand-ins: a hook left mounted keeps
  // its stream open into the next cases, where it dials their fetch.
  cleanup();
  Object.assign(URL, { createObjectURL, revokeObjectURL });
  restoreDecode();
  uninstall();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

interface Props {
  launchId: string;
  visible: boolean;
  mayOpen: boolean;
  startHalted: boolean;
}

/** The hook, mounted on LAUNCH, seen and allowed unless props say otherwise. */
function mount(props: Partial<Props> = {}) {
  const initialProps: Props = {
    launchId: LAUNCH,
    visible: true,
    mayOpen: true,
    startHalted: false,
    ...props,
  };
  return renderHook(({ launchId, ...opts }: Props) => useBrowserStream(TURN, launchId, opts), {
    initialProps,
  });
}

/** Let what the clock and the bodies started land. */
const settle = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms));

/** The newest body answered, which a case feeds. */
const latest = () => bodies[bodies.length - 1]!;

/** Feed the newest body a hello and records, and let them land. */
async function say(...records: Parameters<ReturnType<typeof fedBody>["send"]>[0]) {
  latest().send(records);
  await settle();
}

/** Answer the decode asked of url's picture, decoded or refused, and let it land. */
async function decode(url: string, answer: "decoded" | "refused" = "decoded") {
  const asked = decodes.find((d) => d.url === url);
  expect(asked, `a decode of ${url}`).toBeDefined();
  asked![answer]();
  await settle();
}

/** The URLs made and not revoked: the pictures held. */
const held = () => [...made.keys()].filter((url) => !revoked.includes(url));

// A STREAM IS A WATCH THE ENGINE RECORDS, so none is asked for a panel nobody
// sees, or one not allowed to open, and leaving ends it at once. Mutation:
// open regardless of `visible`.
test("asks for frames only while seen and allowed to open; leaving cancels the body", async () => {
  const { result, rerender } = mount({ visible: false });
  await settle(60_000);
  expect(bodies).toHaveLength(0);
  rerender({ launchId: LAUNCH, visible: true, mayOpen: false, startHalted: false });
  await settle(60_000);
  expect(bodies).toHaveLength(0);
  rerender({ launchId: LAUNCH, visible: true, mayOpen: true, startHalted: false });
  await settle();
  expect(bodies).toHaveLength(1);
  expect(result.current.state).toBe("live");
  rerender({ launchId: LAUNCH, visible: false, mayOpen: true, startHalted: false });
  await settle();
  expect(latest().cancelled).toBe(true);
  expect(result.current.state).toBe("closed");
  await settle(60_000);
  expect(bodies).toHaveLength(1);
});

// A BOX ITS RECORD KEEPS IS NO REASON TO END A WATCH, and none to open one:
// being allowed gates only a new stream. Mutations: close the stream once it
// may not open one; open one when the panel is seen again.
test("an open stream stays open through box_paused, and box_paused never opens one", async () => {
  const { result, rerender } = mount();
  await say(hello(TURN, LAUNCH), view(browserView(TURN, LAUNCH)));
  rerender({ launchId: LAUNCH, visible: true, mayOpen: false, startHalted: false });
  await say(view(browserView(TURN, LAUNCH, { outcome: "box_paused" })));
  expect(latest().cancelled).toBe(false);
  expect(result.current.view?.outcome).toBe("box_paused");
  rerender({ launchId: LAUNCH, visible: false, mayOpen: false, startHalted: false });
  await settle();
  rerender({ launchId: LAUNCH, visible: true, mayOpen: false, startHalted: false });
  await settle(60_000);
  expect(bodies).toHaveLength(1);
  expect(result.current.state).toBe("closed");
});

// A PICTURE IS TYPED HERE, never by what the stream says it carries.
// Mutation: type it by the response.
test("each frame is typed image/jpeg here, whatever the stream says", async () => {
  const { result } = mount();
  await say(hello(TURN, LAUNCH), frame(JPEG));
  await decode("blob:frame/1");
  const picture = made.get(result.current.frame!.url)!;
  expect(picture.type).toBe("image/jpeg");
  expect(new Uint8Array(await picture.arrayBuffer())).toEqual(JPEG);
  expect(result.current.frame?.meta.width).toBe(1280);
});

// A FRAME IS SHOWN ONLY ONCE DECODED, and two are held at most: the one
// shown, which stays until a newer one has decoded, and the newest decoding,
// which a newer frame overtakes at once. An `<img>` keeps its picture only
// until the next one loads, and may paint its box before that one decodes.
// Mutations: show each frame as it comes; revoke the one shown before the
// next has decoded; show an overtaken frame its decode answers; keep every
// URL.
test("a frame is shown only once decoded, the one shown staying until then, and at most two are held", async () => {
  const { result } = mount();
  await say(hello(TURN, LAUNCH), frame(JPEG));
  expect(result.current.frame, "a frame still decoding").toBeNull();
  await decode("blob:frame/1");
  expect(result.current.frame?.url).toBe("blob:frame/1");
  await say(frame(JPEG));
  expect(result.current.frame?.url, "while the next decodes").toBe("blob:frame/1");
  expect(revoked).toEqual([]);
  await say(frame(JPEG));
  expect(revoked, "the frame decoding, overtaken").toEqual(["blob:frame/2"]);
  expect(held()).toEqual(["blob:frame/1", "blob:frame/3"]);
  await decode("blob:frame/2");
  expect(result.current.frame?.url, "an overtaken frame, decoded").toBe("blob:frame/1");
  expect(revoked).toEqual(["blob:frame/2"]);
  await decode("blob:frame/3");
  expect(result.current.frame?.url).toBe("blob:frame/3");
  expect(revoked).toEqual(["blob:frame/2", "blob:frame/1"]);
  expect(held()).toEqual(["blob:frame/3"]);
});

// A FRAME THAT CANNOT BE DECODED NEVER BLANKS THE PICTURE: it is revoked, and
// the one shown stays until a later frame decodes. Mutations: show a frame
// whose decode is refused; keep its URL; drop the picture shown with it.
test("a frame whose decode is refused is revoked, and the picture shown stays", async () => {
  const { result } = mount();
  await say(hello(TURN, LAUNCH), frame(JPEG));
  await decode("blob:frame/1");
  await say(frame(JPEG));
  await decode("blob:frame/2", "refused");
  expect(result.current.frame?.url).toBe("blob:frame/1");
  expect(revoked).toEqual(["blob:frame/2"]);
  await say(frame(JPEG));
  await decode("blob:frame/3");
  expect(result.current.frame?.url).toBe("blob:frame/3");
  expect(revoked).toEqual(["blob:frame/2", "blob:frame/1"]);
});

// AN OVERTAKEN FRAME'S REFUSAL LEAVES THE NEWEST IN ITS PLACE: two frames in
// one chunk revoke the first before its picture is fetched, so Chromium
// refuses its decode while the newest decodes. Mutation: let a refusal clear
// the place of the frame that overtook it.
test("a frame overtaken in its chunk, its decode refused, leaves the newest to be shown", async () => {
  const { result } = mount();
  await say(hello(TURN, LAUNCH), frame(JPEG));
  await decode("blob:frame/1");
  await say(frame(JPEG), frame(JPEG));
  expect(revoked, "the first of the chunk, overtaken").toEqual(["blob:frame/2"]);
  await decode("blob:frame/2", "refused");
  await decode("blob:frame/3");
  expect(result.current.frame?.url, "the newest frame, decoded").toBe("blob:frame/3");
  expect(held()).toEqual(["blob:frame/3"]);
});

// NO PICTURE OUTLIVES ITS PANEL OR ITS JOB, and none goes while shown: every
// URL is revoked in the commit that drops it, before a decode can answer, so
// one answering after touches nothing. Mutations: revoke in an effect after
// that commit, and a decode answering in between shows the last launch's
// picture with its URL revoked; show whatever a decode answers; revoke on
// unmount only.
test("every URL is revoked in the commit that drops the launch or the panel, and a decode answering after touches nothing", async () => {
  /** What was revoked as each commit's layout effects ran, after the hook's. */
  const committed: string[][] = [];
  let screen!: BrowserScreen;
  function Watched({ launchId }: { launchId: string }) {
    screen = useBrowserStream(TURN, launchId, { visible: true, mayOpen: true, startHalted: false });
    return null;
  }
  function Witness(_: { launchId: string; on: boolean }) {
    useLayoutEffect(() => {
      committed.push([...revoked].sort());
    });
    return null;
  }
  const tree = (launchId: string, on: boolean) => (
    <>
      {on && <Watched launchId={launchId} />}
      <Witness launchId={launchId} on={on} />
    </>
  );
  const { rerender } = render(tree(LAUNCH, true));
  await settle();
  await say(hello(TURN, LAUNCH), frame(JPEG));
  await decode("blob:frame/1");
  await say(frame(JPEG));
  expect(revoked, "the one shown and the one decoding").toEqual([]);
  committed.length = 0;
  rerender(tree(NEXT, true));
  expect(committed[0], "the commit naming the next launch").toEqual([
    "blob:frame/1",
    "blob:frame/2",
  ]);
  expect(screen.frame).toBeNull();
  await decode("blob:frame/2");
  expect(screen.frame, "the last launch's frame, decoded after it went").toBeNull();
  expect(revoked).toHaveLength(2);
  await say(hello(TURN, NEXT), frame(JPEG));
  await decode("blob:frame/3");
  await say(frame(JPEG));
  expect(screen.frame?.url).toBe("blob:frame/3");
  expect(revoked).toHaveLength(2);
  committed.length = 0;
  rerender(tree(NEXT, false));
  expect(committed[0], "the commit unmounting the panel").toEqual([...made.keys()].sort());
  await decode("blob:frame/4");
  expect(revoked).toHaveLength(4);
});

/** The hook's screen as a commit drew it, by the render's mark. */
interface Drawn {
  launchId: string;
  mark: number;
  screen: BrowserScreen;
}

/** Runs steps outside `act`, where React schedules its work as a browser does. */
async function outsideAct(steps: () => Promise<void>) {
  const env = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
  const was = env.IS_REACT_ACT_ENVIRONMENT;
  env.IS_REACT_ACT_ENVIRONMENT = false;
  try {
    await steps();
  } finally {
    env.IS_REACT_ACT_ENVIRONMENT = was;
  }
}

/**
 * The hook in a root of its own, set up in `act` and rendered outside it as a
 * push or a read landing renders it, at the default priority: React commits
 * in one task and runs passive effects in a later one. The network beside it
 * hands a stream records in the next commit, after the hook's layout effects,
 * and notes whether they land before that commit's passive pass.
 */
function scheduled() {
  const drawn: Drawn[] = [];
  let hand: (() => void) | null = null;
  let passes = 0;
  let early: boolean | null = null;
  function Watched({ launchId, mark }: { launchId: string; mark: number }) {
    const screen = useBrowserStream(TURN, launchId, {
      visible: true,
      mayOpen: true,
      startHalted: false,
    });
    useLayoutEffect(() => {
      drawn.push({ launchId, mark, screen });
    });
    return null;
  }
  function Network(_: { launchId: string; mark: number }) {
    useLayoutEffect(() => {
      const send = hand;
      hand = null;
      if (send === null) return;
      const before = passes;
      send();
      queueMicrotask(() => {
        early = passes === before;
      });
    });
    useEffect(() => {
      passes++;
    });
    return null;
  }
  const host = document.body.appendChild(document.createElement("div"));
  const root = createRoot(host);
  const tree = (launchId: string, on: boolean, mark: number) => (
    <>
      {on && <Watched launchId={launchId} mark={mark} />}
      <Network launchId={launchId} mark={mark} />
    </>
  );
  return {
    drawn,
    mount: (launchId: string) => act(async () => root.render(tree(launchId, true, 0))),
    /**
     * Renders outside `act`, the network handing body records in that commit
     * while its reader still reads it, until the commit's passive pass ran.
     */
    async handing(
      launchId: string,
      on: boolean,
      body: ReturnType<typeof fedBody>,
      records: StreamRecord[],
    ) {
      hand = () => {
        if (!body.cancelled) body.send(records);
      };
      const before = passes;
      root.render(tree(launchId, on, 1));
      await eventually(() => expect(passes).toBeGreaterThan(before));
      expect(early, "records handed in that commit land before its passive pass").toBe(true);
    },
    /** Renders the panel again outside `act`, marked, until that render is drawn. */
    async drawAgain(launchId: string, mark: number) {
      root.render(tree(launchId, true, mark));
      await eventually(() => expect(drawn.at(-1)?.mark).toBe(mark));
    },
    unmount: async () => {
      await act(async () => root.unmount());
      host.remove();
    },
  };
}

// NOTHING A STREAM READS AFTER THE COMMIT THAT DROPS ITS PANEL OR ITS JOB
// TOUCHES THE SCREEN, though React closes the stream a task later: a frame
// read in between would be a picture nobody revokes, or the next launch's,
// with the view and the stop read beside it. Mutations: let the stream act,
// or its stops or views, until its cleanup; keep the job on screen once the
// panel goes; set it in the passive pass.
test("a frame read after the commit that drops the panel holds no picture", async () => {
  const at = scheduled();
  try {
    await at.mount(LAUNCH);
    await say(hello(TURN, LAUNCH), frame(JPEG));
    await decode("blob:frame/1");
    const last = latest();
    await outsideAct(() => at.handing(LAUNCH, false, last, [frame(JPEG)]));
    expect(held(), "pictures nobody will revoke").toEqual([]);
  } finally {
    await at.unmount();
  }
});

test("a new launch draws nothing the last launch's stream read after the commit naming it", async () => {
  const at = scheduled();
  try {
    await at.mount(LAUNCH);
    await say(hello(TURN, LAUNCH), view(browserView(TURN, LAUNCH)), frame(JPEG));
    await decode("blob:frame/1");
    const last = latest();
    const late = [view(browserView(TURN, LAUNCH, { rev: 2 })), frame(JPEG), end("superseded")];
    at.drawn.length = 0;
    await outsideAct(async () => {
      await at.handing(NEXT, true, last, late);
      await eventually(() => expect(bodies, "the new launch's own stream").toHaveLength(2));
      // EVERY DECODE ASKED ANSWERED, as a browser answers a late one.
      for (const asked of decodes) asked.decoded();
      await at.drawAgain(NEXT, 2);
    });
    const next = at.drawn.filter((d) => d.launchId === NEXT).map((d) => d.screen);
    const pictures = next.flatMap((s) => (s.frame ? [s.frame.url] : []));
    const views = next.flatMap((s) => (s.received ? [s.received.launch_id] : []));
    const stops = next.flatMap((s) => (s.stop ? [s.stop] : []));
    expect(pictures, "the last launch's pictures").toEqual([]);
    expect(views, "the last launch's views").toEqual([]);
    expect(stops, "the last launch's stops").toEqual([]);
  } finally {
    await at.unmount();
  }
});

// THE LAST PICTURE IS OLD UNTIL THE NEW STREAM SENDS ONE: its hello and its
// view say nothing of the screen. Mutation: set `fresh` on hello.
test("a frame from before a reopening is shown dimmed until a fresh one comes", async () => {
  const { result, rerender } = mount();
  await say(hello(TURN, LAUNCH), frame(JPEG));
  await decode("blob:frame/1");
  expect(result.current.fresh).toBe(true);
  rerender({ launchId: LAUNCH, visible: false, mayOpen: true, startHalted: false });
  await settle();
  expect(result.current.fresh).toBe(false);
  rerender({ launchId: LAUNCH, visible: true, mayOpen: true, startHalted: false });
  await settle();
  await say(hello(TURN, LAUNCH), view(browserView(TURN, LAUNCH)));
  expect(result.current.frame).not.toBeNull();
  expect(result.current.fresh).toBe(false);
  await say(frame(JPEG));
  expect(result.current.fresh).toBe(true);
});

// THE PERSON'S OTHER TAB TOOK THE WATCH; Watch here takes it back. Mutation:
// `again()` does nothing.
test("Watch here opens a superseded stream again", async () => {
  const { result } = mount();
  await say(hello(TURN, LAUNCH), end("superseded"));
  expect(result.current.stop).toEqual({ code: "superseded" });
  await settle(60_000);
  expect(bodies).toHaveLength(1);
  act(() => result.current.again());
  await settle();
  expect(bodies).toHaveLength(2);
  expect(result.current.stop).toBeNull();
  expect(result.current.state).toBe("live");
});

// STOP WATCHING IS THE PERSON'S CHOICE ABOUT THIS PANEL: the stream ends at
// once, the last picture stays, a new launch keeps the choice, and only Watch
// lifts it. Mutations: drop the picture on `halt()`; open again when the
// panel is seen again.
test("Stop watching closes the loop at once and keeps the last picture; Watch opens a new one; the person's stop holds across a new launch", async () => {
  const { result, rerender } = mount();
  await say(hello(TURN, LAUNCH), frame(JPEG));
  await decode("blob:frame/1");
  const picture = result.current.frame;
  expect(picture).not.toBeNull();
  act(() => result.current.halt());
  expect(latest().cancelled).toBe(true);
  expect(result.current.frame).toEqual(picture);
  expect(result.current.stop).toEqual({ code: "halted", motion: false });
  expect(result.current.state).toBe("closed");
  rerender({ launchId: LAUNCH, visible: false, mayOpen: true, startHalted: false });
  await settle();
  rerender({ launchId: LAUNCH, visible: true, mayOpen: true, startHalted: false });
  await settle(60_000);
  expect(bodies).toHaveLength(1);
  rerender({ launchId: NEXT, visible: true, mayOpen: true, startHalted: false });
  await settle(60_000);
  expect(bodies).toHaveLength(1);
  expect(result.current.stop).toEqual({ code: "halted", motion: false });
  act(() => result.current.again());
  await settle();
  expect(bodies).toHaveLength(2);
  expect(result.current.state).toBe("live");
});

// A DEVICE ASKING FOR LESS MOTION opens the panel one press from watching.
// Mutation: ignore `startHalted`.
test("a hook started halted opens nothing until Watch", async () => {
  const { result } = mount({ startHalted: true });
  await settle(60_000);
  expect(bodies).toHaveLength(0);
  expect(result.current.stop).toEqual({ code: "halted", motion: true });
  act(() => result.current.again());
  await settle();
  expect(bodies).toHaveLength(1);
});

// A STREAM ABOUT TO OPEN IS ALREADY CONNECTING: no render between a press of
// Watch and the stream says closed, so the panel's control keeps its node, and
// its person's focus, as Watch becomes Stop watching. Mutation: say closed
// until the stream itself says it is connecting.
test("a stream about to open is already connecting, from the render that lifts the stop", async () => {
  const states: string[] = [];
  const { result } = renderHook(() => {
    const screen = useBrowserStream(TURN, LAUNCH, {
      visible: true,
      mayOpen: true,
      startHalted: true,
    });
    states.push(screen.state);
    return screen;
  });
  await settle();
  expect(states.at(-1)).toBe("closed");
  states.length = 0;
  act(() => result.current.again());
  await settle();
  expect(states[0]).toBe("connecting");
  expect(states, "a render that says closed before the stream").not.toContain("closed");
  expect(states.at(-1)).toBe("live");
});

// ONE VOCABULARY: a stream's state while one is open, `closed` while none is,
// and the stop saying why the last one ended for good. Mutation: report a
// state of its own while none is open.
test("the state is closed while no loop is open, and the stop says why", async () => {
  const { result } = mount({ visible: false });
  expect(result.current.state).toBe("closed");
  expect(result.current.stop).toBeNull();
  const { result: watched } = mount();
  await settle();
  expect(watched.current.state).toBe("live");
  await say(
    hello(TURN, LAUNCH),
    end("no_browser", {
      error: "no_browser",
      outcome: "no_browser",
      reason: "",
      cause: "",
      floor: 153,
      chromium_major: 0,
    }),
  );
  expect(watched.current.state).toBe("closed");
  expect(watched.current.stop).toMatchObject({ code: "ended", outcome: { outcome: "no_browser" } });
});

// A VIEW THIS BUILD CANNOT READ IS HELD APART: the last one read stays, and the
// one that came is handed on for a reader that words either.
test("a refused view keeps the last one read, and is handed on as it came", async () => {
  const { result } = mount();
  const ready = browserView(TURN, LAUNCH);
  const newer = { ...ready, outcome: "streaming" };
  await say(hello(TURN, LAUNCH), view(ready), view(newer));
  expect(result.current.view).toEqual(ready);
  expect(result.current.viewRefused).toBe(true);
  expect(result.current.received).toEqual(newer);
});

// EACH VIEW READ COMES WITH WHEN IT ARRIVED, on the page's clock, so a reader
// every panel of the job feeds (the controls' store) tells it from a newer
// one another panel heard; a refused view leaves it as it was.
//
// Mutation: hand each view on with no time, or a refused one's.
test("each view read is handed on with when it arrived, and a refused one changes nothing", async () => {
  const { result } = mount();
  const ready = browserView(TURN, LAUNCH);
  expect(result.current.viewedAt).toBe(0);
  const before = performance.now();
  await say(hello(TURN, LAUNCH), view(ready));
  const first = result.current.viewedAt;
  expect(first).toBeGreaterThanOrEqual(before);
  expect(first).toBeLessThanOrEqual(performance.now());
  await settle(5_000);
  await say(view({ ...ready, outcome: "streaming" }));
  expect(result.current.viewedAt).toBe(first);
  const later = performance.now();
  await say(view(ready));
  expect(result.current.viewedAt).toBeGreaterThanOrEqual(later);
});

// A NEW LAUNCH'S FIRST COMMITTED RENDER SHOWS NOTHING OF THE LAST ONE'S: no
// picture, view or stop of the job before it, but the person's own, beside the
// answer its place holds for the new launch. Mutation: drop the last launch's
// screen in an effect, and the render naming the new launch commits the old
// picture, view and stop.
test("the render that names a new launch commits none of the last launch's screen", async () => {
  const committed: { launchId: string; frame: unknown; view: unknown; stop: unknown }[] = [];
  const { rerender } = renderHook(
    ({ launchId }: { launchId: string }) => {
      const screen = useBrowserStream(TURN, launchId, {
        visible: true,
        mayOpen: true,
        startHalted: false,
      });
      useLayoutEffect(() => {
        committed.push({ launchId, frame: screen.frame, view: screen.view, stop: screen.stop });
      });
      return screen;
    },
    { initialProps: { launchId: LAUNCH } },
  );
  await settle();
  await say(hello(TURN, LAUNCH), view(browserView(TURN, LAUNCH)), frame(JPEG), end("superseded"));
  await decode("blob:frame/1");
  expect(committed.at(-1)).toMatchObject({ launchId: LAUNCH, stop: { code: "superseded" } });
  expect(committed.at(-1)!.frame).not.toBeNull();
  committed.length = 0;
  rerender({ launchId: NEXT });
  expect(committed[0]).toEqual({ launchId: NEXT, frame: null, view: null, stop: null });
});

describe("how fast a person's input shows", () => {
  /** The animation frames asked for and neither drawn nor called off, and the tasks posted, as the case lets them come. */
  let draws: Map<number, () => void>;
  let tasks: (() => void)[];
  /** The picture the panel drew as each animation frame was asked for. */
  let asked: (string | null)[];
  /** Every paint told. */
  let told: BrowserPaint[];

  beforeEach(() => {
    draws = new Map();
    tasks = [];
    asked = [];
    told = [];
    vi.stubGlobal("requestAnimationFrame", (draw: () => void) => {
      asked.push(document.querySelector("img")?.getAttribute("src") ?? null);
      draws.set(asked.length, draw);
      return asked.length;
    });
    vi.stubGlobal("cancelAnimationFrame", (id: number) => draws.delete(id));
    vi.stubGlobal(
      "MessageChannel",
      class {
        port1 = { onmessage: () => {}, close: () => {} };
        port2 = { postMessage: () => tasks.push(() => this.port1.onmessage()) };
      },
    );
  });

  /** The browser draws its next animation frame. */
  const animationFrame = () => {
    const due = [...draws.values()];
    draws.clear();
    for (const draw of due) draw();
  };
  /** The browser runs the tasks posted. */
  const task = () => {
    for (const run of tasks.splice(0)) run();
  };
  const paint = () => {
    animationFrame();
    task();
  };
  const tag = (seqs: number[], epoch = 7): BrowserBatchTag => ({ epoch, seqs, box_ms: 90 });
  /** A frame tagged with seqs, the boot's n-th picture. */
  const tagged = (seqs: number[], meta: Record<string, unknown> = {}) =>
    frame(JPEG, { batch: tag(seqs), ...meta });
  const toldOf = () => told.map((t) => t.tag.seqs);

  let screen: BrowserScreen;
  /** The panel as it draws: its picture, the one the hook hands it. */
  function Panel({ launchId, visible }: { launchId: string; visible: boolean }) {
    screen = useBrowserStream(TURN, launchId, { visible, mayOpen: true, startHalted: false });
    return screen.frame ? <img alt="" src={screen.frame.url} /> : null;
  }
  /** The panel on the open stream of LAUNCH, its tags told to the case where it listens. */
  async function panel(listening = true) {
    const { rerender } = render(<Panel launchId={LAUNCH} visible />);
    await settle();
    await say(hello(TURN, LAUNCH));
    if (listening) screen.onPaint((p) => told.push(p));
    return {
      draw: (launchId: string, visible: boolean) =>
        rerender(<Panel launchId={launchId} visible={visible} />),
    };
  }

  // PAINTED IS ON SCREEN, not handed over: the picture's decode, the commit
  // that gives it to the `<img>` and the animation frame that draws it all
  // come before it, and the first task after that frame is when it is told,
  // once. Mutations: tell the tag as the frame comes, as it is decoded, in the
  // commit, or in the animation frame; tell it again at the next paint.
  test("a frame's tag is told once, after the commit, the animation frame and the task that follow its decode", async () => {
    await panel();
    await say(tagged([1, 2]));
    expect(asked, "while the picture decodes").toEqual([]);
    await decode("blob:frame/1");
    expect(asked, "the picture drawn as the animation frame is asked for").toEqual([
      "blob:frame/1",
    ]);
    await settle(5);
    animationFrame();
    await settle(3);
    expect(told, "before the task after the animation frame").toEqual([]);
    const at = performance.now();
    task();
    expect(told).toEqual([{ tag: tag([1, 2]), at, since: 0 }]);
    await say(frame(JPEG));
    await decode("blob:frame/2");
    paint();
    expect(told).toHaveLength(1);
  });

  // A TAG OUTLIVES ITS PICTURE: one never painted leaves its tag to the next
  // one that is, tagged or not, now the first to show those batches.
  // Mutations: drop the tag of a picture overtaken, or of one not decoded, or
  // of one replaced before the animation frame that would draw it; or tell
  // that last one's though it was never drawn.
  test("the tag of a picture never painted is told with the next one painted", async () => {
    await panel();
    await say(tagged([1]));
    await say(tagged([2]));
    await decode("blob:frame/2");
    paint();
    expect(toldOf(), "one overtaken").toEqual([[1], [2]]);
    await say(tagged([3]));
    await decode("blob:frame/3", "refused");
    await say(frame(JPEG));
    await decode("blob:frame/4");
    paint();
    expect(toldOf().slice(2), "one not decoded").toEqual([[3]]);
    await say(tagged([4]));
    await decode("blob:frame/5");
    await say(tagged([5]));
    await decode("blob:frame/6");
    expect(draws.size, "only the newest picture is still to be drawn").toBe(1);
    await settle(9);
    paint();
    expect(toldOf().slice(3), "one replaced before it was drawn").toEqual([[4], [5]]);
    expect(told.at(-2)!.at).toBe(told.at(-1)!.at);
  });

  // A PAINT TELLS WHAT IT SHOWS AND NO MORE: a newer frame still decoding
  // keeps its tag, and a picture drawn is told of at its own paint though
  // another took its place before the task after it. Mutations: tell every tag
  // held at any paint; call the report off with the picture.
  test("a paint tells the tags of its picture and those before it, never a newer frame's", async () => {
    await panel();
    await say(tagged([1]));
    await decode("blob:frame/1");
    await say(tagged([2]));
    paint();
    expect(toldOf()).toEqual([[1]]);
    await decode("blob:frame/2");
    animationFrame();
    await say(tagged([3]));
    await decode("blob:frame/3");
    await settle(4);
    const drawn = performance.now();
    task();
    expect(told.slice(1)).toEqual([{ tag: tag([2]), at: drawn, since: 0 }]);
    paint();
    expect(toldOf()).toEqual([[1], [2], [3]]);
  });

  // ONE BOOT'S PICTURE SHOWS NOTHING OF ANOTHER'S INPUT: the browser that took
  // it is gone. Mutation: tell a tag whatever boot the picture painted is of.
  test("a tag never painted goes with its boot", async () => {
    await panel();
    await say(tagged([1]));
    await say(tagged([2], { boot: "fedcba9876543210" }));
    await decode("blob:frame/2");
    paint();
    expect(toldOf()).toEqual([[2]]);
  });

  // ONE WHO ONLY WATCHES PAYS NOTHING: no animation frame is asked for, and no
  // tag kept for whoever listens later. Mutations: ask for an animation frame
  // at every picture; keep tags nobody asked for; go on telling a listener
  // that stopped.
  test("with nobody listening no animation frame is asked for and no tag is kept", async () => {
    await panel(false);
    await say(tagged([1]));
    await decode("blob:frame/1");
    expect(asked).toEqual([]);
    const stop = screen.onPaint((p) => told.push(p));
    await say(frame(JPEG));
    await decode("blob:frame/2");
    expect(asked, "for a picture that shows no batch").toEqual([]);
    await say(tagged([2]));
    await decode("blob:frame/3");
    paint();
    expect(toldOf()).toEqual([[2]]);
    stop();
    await say(tagged([3]));
    await decode("blob:frame/4");
    expect(asked).toHaveLength(1);
  });

  // WHAT NOBODY SAW SHOW IS NOT MEASURED: a panel that left view, and a launch
  // another replaced, take the tags they had not told with them, so a person
  // who comes back minutes later does not count as a slow screen. Mutations:
  // keep the tags of a panel out of view, or of the launch before.
  test("a panel out of view and a replaced launch tell nothing of what they held", async () => {
    const at = await panel();
    await say(tagged([1]));
    await decode("blob:frame/1");
    at.draw(LAUNCH, false);
    paint();
    at.draw(LAUNCH, true);
    await settle();
    paint();
    expect(told, "a panel out of view").toEqual([]);
    await say(hello(TURN, LAUNCH), tagged([2]));
    await decode("blob:frame/2");
    animationFrame();
    at.draw(NEXT, true);
    await settle();
    task();
    await say(hello(TURN, NEXT), frame(JPEG));
    await decode("blob:frame/3");
    paint();
    expect(told, "a replaced launch").toEqual([]);
  });

  // THE TIME A PERSON LOOKED AWAY IS NO SCREEN'S: the stream opened as they
  // come back begins with the newest frame there is, which may be the first to
  // show what they did before, so each paint says when its stream opened. A
  // redial is the same stream, since they waited through it. Mutations: say
  // when the panel's first stream opened; say when the last redial did.
  test("a paint says when its stream opened, a redial being the same stream", async () => {
    const at = await panel();
    await say(end("draining"));
    await settle(1_000);
    expect(bodies, "dialled again").toHaveLength(2);
    await say(hello(TURN, LAUNCH), tagged([1]));
    await decode("blob:frame/1");
    paint();
    expect(told).toEqual([{ tag: tag([1]), at: 1_000, since: 0 }]);
    at.draw(LAUNCH, false);
    await settle(8_000);
    at.draw(LAUNCH, true);
    await settle();
    expect(bodies, "opened again").toHaveLength(3);
    await settle(70);
    await say(hello(TURN, LAUNCH), tagged([2]));
    await decode("blob:frame/2");
    paint();
    expect(told.slice(1)).toEqual([{ tag: tag([2]), at: 9_070, since: 9_000 }]);
  });

  // NO MORE IS KEPT THAN ONE BATCH OF SAMPLES CARRIES, the newest, though no
  // picture is ever painted. Mutations: keep every tag; keep the oldest.
  test("the newest tags alone are kept while no picture is painted", async () => {
    await panel();
    const past = BROWSER_LATENCY_MAX_SAMPLES + 2;
    for (let n = 1; n <= past; n++) await say(tagged([n]));
    await decode(`blob:frame/${past}`);
    paint();
    expect(toldOf()).toEqual(
      Array.from({ length: BROWSER_LATENCY_MAX_SAMPLES }, (_, i) => [i + 3]),
    );
  });
});
