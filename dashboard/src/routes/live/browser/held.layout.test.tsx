/**
 * A SEAT'S BROWSER HELD FROM ITS PANEL, as a person acts in it with the
 * browser's own mouse and keyboard (`~/test/realInput.ts`), in each place the
 * panel is drawn, on a phone and a laptop: where a press on the picture lands
 * on the page, what the panel draws round the picture, where each key goes,
 * and how the keyboard is given back. The engine takes the browser
 * (`browserControl.ts`) and plays every batch it is sent, each kept as sent.
 */
import { createRoot } from "react-dom/client";
import { flushSync } from "react-dom";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { commands, page } from "vitest/browser";

import { useKeymap } from "~/app/keymap.ts";
import { setTabReader } from "~/protocol/index.ts";
import type { BrowserInputBody, BrowserInputEvent } from "~/protocol/index.ts";
import { TAKEN, controlEngine, controlView } from "~/test/browserControl.ts";
import { browserView, fedBody, frame, hello, streamAnswer, view } from "~/test/browserStream.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { InertWebSocket } from "~/test/layout.tsx";
import { eventually } from "~/test/settle.ts";
import { KEYS_PRESS, SINK_LABEL } from "./control/pageWords.ts";
import { CONTROL_ACTIONS, IDLE_TITLE } from "./control/words.ts";
import {
  BROWSER_PLACES,
  PLACE_TURN,
  drawnAbove,
  jpeg,
  mountPlace,
  pictured,
  unmountPlaces,
  type BrowserPlace,
} from "./placesTestkit.tsx";

declare module "vitest/browser" {
  interface BrowserCommands {
    realClick: (x: number, y: number) => Promise<void>;
    realKey: (action: "down" | "up" | "press", key: string) => Promise<void>;
    realCompose: (steps: string[], commit: string) => Promise<void>;
    realSwipe: (x: number, y: number, dx: number, dy: number) => Promise<void>;
    realWheel: (x: number, y: number, dy: number) => Promise<void>;
  }
}

/**
 * The seat the places draw, as the chart names it: a short name, whose label
 * shares its line with Stop watching where a long one would wrap either way.
 */
const SEAT = "Ada";
/** A phone's page, twice as tall as it is wide, at the frame's greatest height: letterboxed in every panel's box. */
const TALL = { width: 400, height: 800 };
/** A laptop's page, as a box's browser shows one. */
const WIDE = { width: 1280, height: 800 };
/** A browser nobody holds, which the reader may take. */
const FREE = { control: controlView("free"), may_control: true } as const;
/** What the page's selection reads, as a copy's answer names it. */
const COPIED = "the page's selection";

const engine = controlEngine();
/** Each batch of input the engine was sent, in order. */
let batches: BrowserInputBody[] = [];
let bodies: ReturnType<typeof fedBody>[] = [];
let uninstall: () => void = () => {};
let launches = 0;
/** A job no case has used: the control store keeps one state for each. */
const nextLaunch = () => `0190a5c1-0000-7000-8000-${String(++launches).padStart(12, "0")}`;

beforeEach(() => {
  vi.stubGlobal("WebSocket", InertWebSocket);
  engine.forget();
  engine.settle();
  bodies = [];
  batches = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit = {}) => {
      const path = new URL(url, location.href).pathname;
      if (path.endsWith("/browser/control")) return engine.fetch(url, init);
      if (path.endsWith("/browser/input")) {
        const batch = JSON.parse(String(init.body)) as BrowserInputBody;
        batches.push(batch);
        const copied = batch.events.some((e) => e.kind === "copy") ? { copied: COPIED } : {};
        const played = { result: "applied", applied: batch.events.length, copied_cut: false };
        return engineJson({ ...played, ...copied }, 200);
      }
      if (!path.endsWith("/browser/frames")) return new Response(null, { status: 404 });
      const body = fedBody();
      bodies.push(body);
      return streamAnswer(body.stream);
    }),
  );
  uninstall = setTabReader({
    current: () => "018f3a9c-0000-7000-8000-0000000000aa",
    moved: () => {},
  });
});

afterEach(async () => {
  unmountPlaces();
  // The hold lets go with its last panel, and is answered before the stub goes.
  await eventually(() => expect(engine.of("release").length).toBe(engine.of("take").length));
  uninstall();
  vi.unstubAllGlobals();
  location.hash = "";
});

/** Every event the engine was sent, in order. */
const sent = (): BrowserInputEvent[] => batches.flatMap((b) => b.events);
/** A press of the panel's by its words. */
const press = (panel: HTMLElement, name: string) =>
  [...panel.querySelectorAll("button")].find((b) => b.textContent === name) ?? null;

/**
 * A place's panel, its browser taken from it and held, its picture shown's
 * (TALL's unless said), live, under what stands above the place that tall;
 * the take answered with taken's figures.
 */
async function held(
  place: BrowserPlace,
  width: number,
  { taken = TAKEN, shown = TALL, above = 0 } = {},
) {
  engine.answer("take", engineJson(taken, 202));
  const launch = nextLaunch();
  const panel = await mountPlace(place, width, { launch, seat: SEAT, answer: FREE, above });
  await eventually(() => expect(bodies.length, place.name).toBe(1));
  const figures = { ...shown, device_width: shown.width, device_height: shown.height };
  bodies[0]!.send([
    hello(PLACE_TURN, launch),
    view(browserView(PLACE_TURN, launch, FREE)),
    frame(await jpeg(shown.width, shown.height), figures),
  ]);
  const picture = await pictured(panel, shown.width);
  // THE PICTURE IN THE MIDDLE OF THE SCREEN, where the pointer can reach all of
  // it: scrolled there before the hold, which takes any scroll but the
  // person's for a move of the picture (`control/steady.ts`).
  picture.scrollIntoView({ block: "center" });
  /** The picture's place in its panel, whatever a press scrolled into view. */
  const frameTop = () =>
    panel.querySelector(".browser-frame")!.getBoundingClientRect().top -
    panel.getBoundingClientRect().top;
  const before = frameTop();
  for (const step of ["the press", "the confirmation"]) {
    const take = await eventually(() => {
      const found = press(panel, CONTROL_ACTIONS.take);
      expect(found, `${place.name}: ${step}`).not.toBeNull();
      return found!;
    });
    take.click();
  }
  await eventually(() => expect(engine.of("take")).toHaveLength(1));
  bodies[0]!.send([
    view(browserView(PLACE_TURN, launch, { ...FREE, control: controlView("held") })),
  ]);
  await eventually(() => expect(press(panel, CONTROL_ACTIONS.handBack), place.name).not.toBeNull());
  /** How far the take moved the picture: the label's row giving up Stop watching. */
  const moved = frameTop() - before;
  const sink = await eventually(() => {
    const found = panel.querySelector<HTMLTextAreaElement>("textarea.browser-control-sink");
    expect(found?.getAttribute("aria-label"), place.name).toBe(SINK_LABEL);
    return found!;
  });
  return { panel, picture, sink, moved };
}

/**
 * The client point of the page point (x, y) on picture: the frame drawn whole
 * and centred in the element's content box, as `object-fit: contain` draws it,
 * reckoned here apart from the mapping it checks.
 */
function clientPointOf(picture: HTMLImageElement, x: number, y: number) {
  const box = picture.getBoundingClientRect();
  const style = getComputedStyle(picture);
  const inset = (side: string) =>
    parseFloat(style.getPropertyValue(`padding-${side}`)) +
    parseFloat(style.getPropertyValue(`border-${side}-width`));
  const left = box.left + inset("left");
  const top = box.top + inset("top");
  const width = box.width - inset("left") - inset("right");
  const height = box.height - inset("top") - inset("bottom");
  const scale = Math.min(width / TALL.width, height / TALL.height);
  return {
    x: left + (width - TALL.width * scale) / 2 + x * scale,
    y: top + (height - TALL.height * scale) / 2 + y * scale,
    /** How many of the page's pixels one client pixel spans. */
    step: 1 / scale,
    /** A point in the band beside the picture, on no page. */
    band: { x: left + (width - TALL.width * scale) / 4, y: top + height / 2 },
  };
}

/** Whether two boxes share any area. */
const overlaps = (a: DOMRect, b: DOMRect) =>
  a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom;

for (const [width, height] of [
  [390, 844],
  [1440, 900],
] as const) {
  // A PRESS ON THE PICTURE LANDS WHERE IT IS DRAWN, in each place on each
  // screen, the picture letterboxed: the browser's own hit test finds the
  // picture under the pointer, and the page is pressed at the point drawn
  // there, to within the page's pixels a client pixel spans. The band beside
  // the picture is on no page, and a press there sends nothing; nothing of the
  // controls is drawn over the picture. Taking it moves nothing, in a place
  // whose label wraps beside Stop watching as in one that folds it onto a line
  // of its own: the label's row keeps its lines.
  //
  // Mutations: read the point on the element rather than the picture drawn
  // in it; draw the controls over the frame; let the label's row change as
  // Stop watching goes.
  test(`a press on a letterboxed picture lands on its point of the page, on a ${width}px screen`, async () => {
    await page.viewport(width, height);
    for (const place of BROWSER_PLACES) {
      const { panel, picture, sink, moved } = await held(place, width);
      expect(Math.abs(moved), `${place.name}: the picture moved`).toBeLessThan(0.5);
      const frameBox = panel.querySelector(".browser-frame")!.getBoundingClientRect();
      const drawn = [
        ...panel.querySelectorAll<HTMLElement>(".browser-control-layer, .browser-control-layer *"),
      ]
        .filter((el) => !el.closest(".sr-only, .browser-control-sink") && el.checkVisibility())
        .filter((el) => overlaps(el.getBoundingClientRect(), frameBox));
      expect(drawn, place.name).toEqual([]);

      const at = clientPointOf(picture, 150, 600);
      expect(at.band.x, `${place.name}: a band beside the picture`).toBeGreaterThan(frameBox.left);
      await commands.realClick(at.band.x, at.band.y);
      await eventually(() => expect(document.activeElement, place.name).toBe(sink));
      await commands.realClick(at.x, at.y);
      const down = await eventually(() => {
        const found = sent().find((e) => e.kind === "mouse" && e.action === "down");
        expect(found, place.name).toBeDefined();
        return found as Extract<BrowserInputEvent, { kind: "mouse" }>;
      });
      expect(Math.abs(down.x - 150), `${place.name}: x`).toBeLessThanOrEqual(at.step);
      expect(Math.abs(down.y - 600), `${place.name}: y`).toBeLessThanOrEqual(at.step);
      expect(sent().filter((e) => e.kind === "mouse" && e.action === "down")).toHaveLength(1);

      unmountPlaces();
      await eventually(() => expect(engine.of("release")).toHaveLength(engine.of("take").length));
      bodies = [];
      batches = [];
      engine.forget();
    }
  });
}

/** Waits for the web browser to run its next frames, a held picture kept in place by each. */
const frames = async (count: number) => {
  for (let i = 0; i < count; i++) await new Promise((done) => requestAnimationFrame(done));
};

/**
 * A place's panel held on a laptop's screen, under what the page column draws
 * above it, with more of the column below it, each that tall: so what scrolls
 * it can go either way.
 */
async function heldAmid(place: BrowserPlace, { above = 1000, below = 1000 } = {}) {
  await page.viewport(1440, 900);
  const { panel, picture } = await held(place, 1440, { above });
  const drawn = drawnAbove();
  const scroller = drawn.parentElement!;
  const after = document.createElement("div");
  after.style.height = `${below}px`;
  scroller.append(after);
  await frames(3);
  return {
    panel,
    picture,
    above: drawn,
    below: after,
    scroller,
    top: () => picture.getBoundingClientRect().top,
  };
}

/** Lets go of the place's hold and takes it down, for the next place. */
async function letGo() {
  unmountPlaces();
  await eventually(() => expect(engine.of("release")).toHaveLength(engine.of("take").length));
  bodies = [];
  batches = [];
  engine.forget();
}

/** A point of the page the picture shows in view: the middle of what of it the screen shows. */
function inViewPoint(picture: HTMLImageElement) {
  const origin = clientPointOf(picture, 0, 0);
  const top = Math.max(origin.y, 0);
  const bottom = Math.min(origin.y + TALL.height / origin.step, innerHeight);
  return { x: TALL.width / 2, y: Math.round(((top + bottom) / 2 - origin.y) * origin.step) };
}

/** Presses the page at its point (x, y), and the press the page was sent. */
async function pressed(picture: HTMLImageElement, x: number, y: number) {
  const at = clientPointOf(picture, x, y);
  await commands.realClick(at.x, at.y);
  const down = await eventually(() => {
    const found = sent().find((e) => e.kind === "mouse" && e.action === "down");
    expect(found).toBeDefined();
    return found as Extract<BrowserInputEvent, { kind: "mouse" }>;
  });
  return { down, step: at.step };
}

// WHAT IS DRAWN ABOVE A HELD PANEL MOVES ITS PICTURE NOWHERE ON THE SCREEN, in
// each place: a run's live output growing as the agent works on would move
// the picture under the pointer, and a press aimed at one point of the page
// land on another. What scrolls it scrolls as far instead, before the move is
// painted, so a press made at once lands where it was aimed; growing or
// shrinking, so long as what scrolls it can go that far.
//
// Mutation: keep nothing in place.
test("what is drawn above a held panel moves its picture nowhere on the screen", async () => {
  for (const place of BROWSER_PLACES) {
    const { picture, above, top } = await heldAmid(place);
    const before = top();
    above.style.height = "1120px";
    expect(top() - before, `${place.name}: the growth moves it`).toBeCloseTo(120, 0);
    await eventually(() => expect(Math.abs(top() - before), place.name).toBeLessThan(1));
    const { down, step } = await pressed(picture, 150, 600);
    expect(Math.abs(down.x - 150), `${place.name}: x`).toBeLessThanOrEqual(step);
    expect(Math.abs(down.y - 600), `${place.name}: y`).toBeLessThanOrEqual(step);

    above.style.height = "1000px";
    await eventually(() => expect(Math.abs(top() - before), place.name).toBeLessThan(1));
    await letGo();
  }
});

// WHAT WOULD PUSH THE PICTURE OUT OF VIEW IS UNDONE AS WELL: it is kept where
// the frame before showed it, wherever the move would take it.
//
// Mutation: keep it only where the move leaves it in view.
test("what would push a held picture out of view leaves it where it was", async () => {
  const { above, top } = await heldAmid(BROWSER_PLACES[0]!, { below: 2000 });
  const before = top();
  above.style.height = `${1000 + innerHeight}px`;
  await eventually(() => expect(Math.abs(top() - before)).toBeLessThan(1));
});

// A MOVE TOO SLOW TO SHOW IN ANY ONE FRAME IS UNDONE ALL THE SAME: each is
// measured from where the picture was kept, never from the frame before, so
// half a pixel a frame cannot carry it off a pixel at a time.
//
// Mutation: measure each frame's move from the frame before.
test("a held picture stays put as what is above it grows by half a pixel a frame", async () => {
  const { above, top } = await heldAmid(BROWSER_PLACES[0]!);
  const before = top();
  for (let grown = 0.5; grown <= 120; grown += 0.5) {
    above.style.height = `${1000 + grown}px`;
    await frames(1);
  }
  expect(Math.abs(top() - before)).toBeLessThan(1);
});

// AT THE END OF WHAT SCROLLS IT, the web browser puts the scroll at the new end
// as what it holds shrinks there: shrinking above the picture, that kept it
// where it was, and nothing scrolls it again, so a press made at once lands
// where it was aimed; shrinking below, that moved it, and nothing can scroll
// it back.
//
// Mutation: scroll the picture back where the web browser's own scroll put it
// already.
test("at the end of what scrolls it, a held picture moves only where what shrinks there moves it", async () => {
  for (const place of BROWSER_PLACES) {
    const { picture, above, below, scroller, top } = await heldAmid(place, { below: 120 });
    const { band } = clientPointOf(picture, 0, 0);
    await commands.realWheel(band.x, band.y, 5000);
    const end = () => scroller.scrollHeight - scroller.clientHeight;
    await eventually(() =>
      expect(scroller.scrollTop, place.name).toBeGreaterThanOrEqual(end() - 1),
    );
    await frames(3);
    const before = top();
    above.style.height = "880px";
    expect(top() - before, `${place.name}: kept at the end`).toBeCloseTo(0, 0);
    await frames(3);
    expect(Math.abs(top() - before), `${place.name}: scrolled again`).toBeLessThan(1);
    const aim = inViewPoint(picture);
    const { down, step } = await pressed(picture, aim.x, aim.y);
    expect(Math.abs(down.y - aim.y), `${place.name}: y`).toBeLessThanOrEqual(step);
    below.style.height = "0px";
    await frames(3);
    expect(top() - before, `${place.name}: what shrinks below moves it`).toBeCloseTo(120, 0);
    await letGo();
  }
});

// THE PERSON'S OWN SCROLL MOVES THE PICTURE WITH THE PAGE, where they see it
// go, and a press made at once lands where it was aimed: their wheel, beside
// the picture, which takes no wheel there. A scroll nobody's input began, as
// the dashboard's own, is not undone either (the press is held:
// `ControlLayer.layout.test.tsx`).
//
// Mutations: undo every scroll; take no scroll for the person's.
test("the person's wheel moves a held picture with the page, and a press at once lands", async () => {
  const { picture, scroller, top } = await heldAmid(BROWSER_PLACES[0]!);
  const before = top();
  const { band } = clientPointOf(picture, 0, 0);
  await commands.realWheel(band.x, band.y, 300);
  await eventually(() => expect(top() - before).toBeCloseTo(-300, 0));
  await frames(3);
  expect(top() - before, "undone").toBeCloseTo(-300, 0);
  const { down, step } = await pressed(picture, 150, 600);
  expect(Math.abs(down.y - 600)).toBeLessThanOrEqual(step);
  scroller.scrollBy({ top: -200, behavior: "instant" });
  await frames(3);
  expect(top() - before, "the dashboard's own scroll").toBeCloseTo(-100, 0);
});

// A SCROLL UNDER WAY GOES ITS WHOLE WAY, what is drawn above growing meanwhile
// going with it: a scroll made against it would cut it short.
//
// Mutation: undo a move in a frame that scrolled.
test("a scroll under way goes its whole way as what is above a held picture grows", async () => {
  const { above, scroller } = await heldAmid(BROWSER_PLACES[0]!, { below: 2000 });
  const start = scroller.scrollTop;
  const ended = new Promise((done) => scroller.addEventListener("scrollend", done, { once: true }));
  scroller.scrollBy({ top: 300, behavior: "smooth" });
  await frames(2);
  above.style.height = "1120px";
  await ended;
  expect(scroller.scrollTop - start).toBeCloseTo(300, 0);
});

// WITH THE PICTURE OUT OF VIEW, WHAT THE PERSON READS STAYS PUT, above it or
// below: the picture is kept only while it is on the screen, and the web
// browser's own anchoring, off only meanwhile, keeps what they read, as it
// does with nothing held. The hold's end gives the anchoring back.
//
// Mutations: keep the picture in place out of view; keep anchoring off for
// the whole hold; never give it back.
test("with a held picture out of view, what the person reads stays put", async () => {
  const { panel, picture, above, below, scroller } = await heldAmid(BROWSER_PLACES[0]!, {
    below: 3000,
  });
  expect(scroller.style.overflowAnchor, "in view").toBe("none");
  const reading = document.createElement("p");
  reading.textContent = "what the person reads";
  below.prepend(reading);
  const { band } = clientPointOf(picture, 0, 0);
  await commands.realWheel(band.x, band.y, picture.getBoundingClientRect().bottom + 100);
  await eventually(() => expect(picture.getBoundingClientRect().bottom).toBeLessThan(0));
  await frames(3);
  const read = reading.getBoundingClientRect().top;
  above.style.height = "1120px";
  await frames(3);
  expect(reading.getBoundingClientRect().top - read, "what they read below it").toBeCloseTo(0, 0);
  expect(scroller.style.overflowAnchor, "out of view").toBe("");

  const back = 100 - picture.getBoundingClientRect().top;
  await commands.realWheel(innerWidth / 2, innerHeight / 2, -back);
  await eventually(() => expect(picture.getBoundingClientRect().top).toBeGreaterThan(0));
  await frames(1);
  expect(scroller.style.overflowAnchor, "in view again").toBe("none");

  scroller.scrollTo({ top: 0, behavior: "instant" });
  await frames(3);
  expect(picture.getBoundingClientRect().top, "below the screen").toBeGreaterThan(innerHeight);
  above.style.height = "1220px";
  await frames(3);
  expect(scroller.scrollTop, "what they read above it").toBe(0);
  picture.scrollIntoView({ block: "center" });
  await frames(3);
  expect(scroller.style.overflowAnchor, "in view to the end").toBe("none");
  press(panel, CONTROL_ACTIONS.letGo)!.click();
  await eventually(() => expect(scroller.style.overflowAnchor, "let go").toBe(""));
});

/** Records each of the frame's chords that ran: Escape's close among them, as a peek binds it. */
function frameChords(): { fired: string[]; unbind: () => void } {
  const fired: string[] = [];
  function Chords() {
    useKeymap({
      palette: () => fired.push("palette"),
      "assistant.open": () => fired.push("assistant.open"),
      sidebar: () => fired.push("sidebar"),
      "peek.close": () => fired.push("peek.close"),
    });
    return null;
  }
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  flushSync(() => root.render(<Chords />));
  return {
    fired,
    unbind: () => {
      flushSync(() => root.unmount());
      host.remove();
    },
  };
}

// WITH THE KEYBOARD IN THE PICTURE, NONE OF THE DASHBOARD'S CHORDS RUNS: the
// search, Ask Crewlet and the sidebar's chords and a peek's Escape stand
// aside, each claimed by the picture, and reach the page, Ask Crewlet's and
// the sidebar's on punctuation as those keys of the box's keyboard. A short
// Escape reaches the page as it is let go.
//
// Mutations: read the keys on the picture without claiming them, and the
// frame's chords run; send no shortcut on punctuation, and the page never
// hears Control+Period or Control+Backslash.
test("with the keyboard in the picture, the dashboard's chords open nothing, and their keys reach the page", async () => {
  await page.viewport(1440, 900);
  const { picture, sink } = await held(BROWSER_PLACES[0]!, 1440);
  const chords = frameChords();
  try {
    const at = clientPointOf(picture, 300, 300);
    await commands.realClick(at.x, at.y);
    await eventually(() => expect(document.activeElement).toBe(sink));
    for (const key of ["Control+KeyK", "Control+Period", "Control+Backslash", "Escape"]) {
      await commands.realKey("press", key);
    }
    await eventually(() =>
      expect(sent().filter((e) => e.kind === "key")).toEqual([
        { kind: "key", action: "press", code: "KeyK", modifiers: ["Control"] },
        { kind: "key", action: "press", code: "Period", modifiers: ["Control"] },
        { kind: "key", action: "press", code: "Backslash", modifiers: ["Control"] },
        { kind: "key", action: "press", key: "Escape" },
      ]),
    );
    expect(chords.fired).toEqual([]);
    expect(document.activeElement).toBe(sink);
  } finally {
    chords.unbind();
  }
});

// ESCAPE HELD TWO SECONDS GIVES THE KEYBOARD BACK, as the browser's own
// keyboard lock is left: focus lands on the held page's way back in, the page
// is sent no Escape, and nothing round the panel closes.
//
// Mutation: leave focus nowhere as the hold ends capture.
test("Escape held two seconds leaves the picture for the way back in, sending the page nothing", async () => {
  await page.viewport(1440, 900);
  const { panel, picture, sink } = await held(BROWSER_PLACES[1]!, 1440);
  const keys = press(panel, KEYS_PRESS)!;
  const chords = frameChords();
  try {
    const at = clientPointOf(picture, 300, 300);
    await commands.realClick(at.x, at.y);
    await eventually(() => expect(document.activeElement).toBe(sink));
    const from = performance.now();
    await commands.realKey("down", "Escape");
    await eventually(() => expect(document.activeElement).toBe(keys));
    expect(performance.now() - from).toBeGreaterThanOrEqual(2_000);
    await commands.realKey("up", "Escape");
    expect(sent().filter((e) => e.kind === "key")).toEqual([]);
    expect(chords.fired).toEqual([]);
  } finally {
    chords.unbind();
  }
});

// AN INPUT METHOD'S WORDS GO ONCE, AS IT COMMITS THEM: none of what it
// composes on the way is sent.
//
// Mutation: send the sink's text as each composition step changes it.
test("an input method's composition is sent once, as it commits", async () => {
  await page.viewport(1440, 900);
  const { picture, sink } = await held(BROWSER_PLACES[2]!, 1440);
  const at = clientPointOf(picture, 300, 300);
  await commands.realClick(at.x, at.y);
  await eventually(() => expect(document.activeElement).toBe(sink));
  await commands.realCompose(["n", "に", "にほ", "にほん"], "日本");
  await eventually(() =>
    expect(sent().filter((e) => e.kind === "text")).toEqual([
      { kind: "text", text: "日本", source: "ime" },
    ]),
  );
  expect(sink.value).toBe("");
});

// A COPY LANDS ON THE PERSON'S CLIPBOARD once the engine answers what it read,
// within the press that asked it.
//
// Mutation: write the clipboard from the batch's answer outside the press.
test("a copy lands on the clipboard after its answer", async () => {
  await page.viewport(1440, 900);
  const { picture, sink } = await held(BROWSER_PLACES[0]!, 1440);
  await navigator.clipboard.writeText("what was there before");
  const at = clientPointOf(picture, 300, 300);
  await commands.realClick(at.x, at.y);
  await eventually(() => expect(document.activeElement).toBe(sink));
  await commands.realKey("press", "Control+KeyC");
  await eventually(async () => expect(await navigator.clipboard.readText()).toBe(COPIED));
  expect(sent().filter((e) => e.kind === "copy")).toHaveLength(1);
});

// A FINGER ON THE HELD PICTURE SCROLLS THE PAGE, NOT THE DASHBOARD: the
// picture claims a finger's pan while it takes input, and a drag past a tap
// goes as the wheel at the point under the finger, the page following it, as
// far as it moved over the page; the dashboard's column stays where it was.
//
// Mutations: leave the pan to the dashboard; read no finger on the picture.
test("a finger dragged on the held picture scrolls the page, and the dashboard stays", async () => {
  await page.viewport(390, 844);
  const { picture } = await held(BROWSER_PLACES[0]!, 390);
  expect(getComputedStyle(picture).touchAction).toBe("pinch-zoom");
  const box = picture.getBoundingClientRect();
  const from = { x: box.left + box.width / 2, y: box.top + box.height * 0.75 };
  const { step } = clientPointOf(picture, 0, 0);
  await commands.realSwipe(from.x, from.y, 0, -150);
  const scrolled = () =>
    sent()
      .filter((e): e is Extract<BrowserInputEvent, { kind: "wheel" }> => e.kind === "wheel")
      .reduce((sum, e) => sum + e.dy, 0);
  await eventually(() => expect(scrolled()).toBeCloseTo(150 * step, 0));
  expect(sent().some((e) => e.kind === "mouse")).toBe(false);
  expect(picture.getBoundingClientRect().top).toBeCloseTo(box.top, 0);
});

// THE IDLE WARNING IS IN VIEW WITH A LAPTOP PAGE'S PICTURE, on a phone, where
// the controls stand under the picture, and in a launch's span: it stands
// above the held page, the text field and the tabs, never under them.
//
// Mutation: draw the idle warning after the held page.
test("the idle warning stands in view with the picture, on a phone and in a launch's span", async () => {
  const taken = { ...TAKEN, idle_warn_ms: 500 };
  for (const [place, width, height] of [
    [BROWSER_PLACES[0]!, 390, 844],
    [BROWSER_PLACES[2]!, 1440, 900],
  ] as const) {
    await page.viewport(width, height);
    const { panel, picture } = await held(place, width, { taken, shown: WIDE });
    const warning = await eventually(() => {
      const found = [...panel.querySelectorAll<HTMLElement>(".browser-control-layer > *")].find(
        (el) => el.textContent?.includes(IDLE_TITLE),
      );
      expect(found, place.name).toBeDefined();
      return found!;
    });
    picture.scrollIntoView({ block: "center" });
    const seen = warning.getBoundingClientRect();
    expect(seen.top, `${place.name}: the warning's top`).toBeGreaterThanOrEqual(0);
    expect(seen.bottom, `${place.name}: the warning's bottom`).toBeLessThanOrEqual(
      window.innerHeight,
    );
    unmountPlaces();
    await eventually(() => expect(engine.of("release")).toHaveLength(engine.of("take").length));
    bodies = [];
    batches = [];
    engine.forget();
  }
});
