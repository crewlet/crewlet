/**
 * THE CONTROLS, LAID OUT, in every state they have: beside the picture where
 * the panel has the room, under it where not, never over it, and never wider
 * than a phone; each press a target a finger hits, and a double click on a
 * press that asks something landing on what it asks. Then what the sheet
 * keeps: a picture large enough to work in, a person's note as they wrote it,
 * a time on one line, and focus drawn where it lands.
 */
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { commands, page, userEvent } from "vitest/browser";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";

// The panel's sheet, which `BrowserPanel.tsx` brings to the page.
import "~/styles/browser.css";
import type { BrowserView } from "~/protocol/types.ts";
import { TAKEN, controlEngine, refusal, refusedAt } from "~/test/browserControl.ts";
import { eventually } from "~/test/settle.ts";
import {
  CONTROL_ORG,
  CONTROL_READER,
  CONTROL_STATES,
  PAGE_TABS,
  controlPage,
  driven,
  endedSo,
  held,
  hold,
  nextLaunch,
  pageDialog,
  pageSelect,
  take,
} from "./testkit.tsx";
import { INPUT_WORDS, PAGE_WROTE } from "./pageWords.ts";
import { SEEN_MS } from "./presses.ts";
import { LayoutClient, overflowing, sidewaysScrollers } from "~/test/layout.tsx";

const TURN = "0190a5c1-0000-7000-8000-00000000c0de";
const engine = controlEngine();

let host: HTMLElement;
let root: Root;

beforeEach(() => {
  vi.useFakeTimers({
    toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "performance", "Date"],
  });
  // A WEB BROWSER STAMPS AN EVENT BY ITS OWN CLOCK, and the suite's is faked:
  // each is stamped by the suite's as it is read, as a page reading it at once
  // would, so a press is timed on the clock its ask stood by (`presses.ts`).
  vi.spyOn(Event.prototype, "timeStamp", "get").mockImplementation(() => performance.now());
  engine.forget();
  engine.settle();
  vi.stubGlobal("fetch", engine.fetch);
  host = document.createElement("div");
  host.style.container = "page / inline-size";
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  engine.settle();
  document.documentElement.style.fontSize = "";
  flushSync(() => root.unmount());
  window.dispatchEvent(new Event("pagehide"));
  await vi.runAllTimersAsync();
  host.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

/** A panel in a page this wide, with a picture a screen's shape, as a case drives it. */
async function mounted(width: number) {
  await page.viewport(Math.max(width, 320), 900);
  host.style.width = `${width}px`;
  const screen = document.createElement("canvas");
  [screen.width, screen.height] = [1280, 800];
  const { Page, show } = controlPage(TURN, nextLaunch());
  flushSync(() =>
    root.render(
      <LayoutClient answers={{ viewer: CONTROL_READER }} org={CONTROL_ORG}>
        <Page picture={screen.toDataURL("image/jpeg")} />
      </LayoutClient>,
    ),
  );
  const at = driven(host, show, engine, flushSync, (ms) => vi.advanceTimersByTimeAsync(ms));
  await at.pass();
  await document.fonts.ready;
  return at;
}

const box = (selector: string) => host.querySelector(selector)!.getBoundingClientRect();
const button = (name: string) =>
  [...host.querySelectorAll("button")].find((el) => el.textContent === name)!;

/**
 * Waits until the web browser has painted what is committed now: its next
 * frame, then a task after it, as `presses.ts` knows a paint. A press counts
 * its wait from that paint by the suite's faked clock, so a case awaits it
 * before passing the clock on.
 */
const painted = () =>
  new Promise<void>((resolve) =>
    requestAnimationFrame(() => {
      const { port1, port2 } = new MessageChannel();
      port1.onmessage = () => {
        port1.close();
        resolve();
      };
      port2.postMessage(null);
    }),
  );

/** What stands over the picture: the first thing found at points across it that is not its own. */
function overThePicture(): Element | null {
  const frame = host.querySelector<HTMLElement>(".browser-frame")!;
  frame.scrollIntoView({ block: "start" });
  const { left, top, width, height } = frame.getBoundingClientRect();
  for (let across = 1; across < 20; across++) {
    for (let down = 1; down < 12; down++) {
      const [x, y] = [left + (width * across) / 20, top + (height * down) / 12];
      const hit = document.elementFromPoint(x, y);
      if (hit && !frame.contains(hit)) return hit;
    }
  }
  return null;
}

// Mutation: a fixed two-column grid, the layer laid over the frame's corner, a
// row that does not wrap, a name that does not, or a word that does not break.
test.each(Object.entries(CONTROL_STATES))("%s: beside, under, never over", async (_name, reach) => {
  const at = await mounted(1100);
  await reach(at);
  await at.pass();

  // Beside it, at a column's width, the picture taking what is left.
  const beside = [box(".browser-frame"), box(".browser-control-layer")] as const;
  expect(beside[1].left).toBeGreaterThanOrEqual(beside[0].right + 8);
  expect(beside[1].top).toBe(beside[0].top);
  expect(beside[1].width).toBeGreaterThanOrEqual(320);
  expect(beside[1].width).toBeLessThan(330);
  expect(beside[0].width).toBeGreaterThan(740);
  expect(overThePicture()).toBeNull();

  for (const width of [700, 390, 320]) {
    await page.viewport(width, 900);
    host.style.width = `${width}px`;
    const [frame, layer] = [box(".browser-frame"), box(".browser-control-layer")];
    // Under it, the picture the panel's whole width.
    expect([width, layer.top >= frame.bottom + 8, frame.width]).toEqual([width, true, width]);
    expect([width, overThePicture()]).toEqual([width, null]);
    expect([width, overflowing(host), sidewaysScrollers(host)]).toEqual([width, [], []]);
    // Every press, and every answer by its whole row, 24px each way at least: all
    // but the mic, which the kit draws alike in every composer.
    for (const target of host.querySelectorAll(
      ".browser-control-layer :is(button:not(.crewlet-dictation *), label:has(input))",
    )) {
      const { width: wide, height: tall } = target.getBoundingClientRect();
      expect([width, target.textContent, Math.min(wide, tall) >= 24]).toEqual([
        width,
        target.textContent,
        true,
      ]);
    }
  }
  // Text at twice its size, as a phone set to large text draws it: the row wraps.
  document.documentElement.style.fontSize = "200%";
  expect([overflowing(host), sidewaysScrollers(host)]).toEqual([[], []]);
});

// Mutation: keep the picture's width for controls that draw nothing.
test("a browser nobody can take leaves the picture the whole panel", async () => {
  const at = await mounted(1100);
  at.show({ view: { control: null, may_control: false } });
  expect(host.querySelector(".browser-control-layer")).toBeNull();
  expect(box(".browser-frame").width).toBe(1100);
});

// Mutation: let a row of the panel's grow to its longest word, as a wrapped row does.
test("the panel's own rows stay as wide as the panel, whatever they say", async () => {
  const at = await mounted(390);
  at.show({ notice: "w".repeat(200) });
  expect(box(".browser-notice").width).toBe(390);
});

// A DOUBLE CLICK NEVER CONFIRMS: what a press asks is drawn above the row, so
// its second click lands on words. Mutation: draw the warning under the row.
test.each([1100, 390])(
  "at %ipx a double click on a press that asks confirms nothing",
  async (width) => {
    const at = await mounted(width);
    await userEvent.dblClick(button("Take control"));
    await at.pass();
    expect(host.querySelector(".browser-control-ask")?.textContent).toContain("Take control of");
    expect(engine.sent).toEqual([]);

    at.press("Cancel");
    await take(at);
    at.show({ view: held() });
    await at.pass();
    engine.forget();
    await userEvent.dblClick(button("Hand back"));
    await at.pass();
    expect(host.querySelector(".browser-control-ask")?.textContent).toContain("Hand Ada's");
    expect(host.querySelector("input:checked")).toBeNull();
    expect(engine.sent).toEqual([]);
  },
);

// Mutation: hand back on Enter anywhere in the form.
test("Enter on an answer sends nothing, and the arrow keys choose one", async () => {
  const at = await mounted(1100);
  await CONTROL_STATES["the form"]!(at);
  await userEvent.keyboard("{ArrowDown}{Enter}");
  await at.pass();
  expect(host.querySelector("input:checked")?.closest("label")?.textContent).toBe("Couldn't");
  expect(engine.of("handBack")).toEqual([]);
});

/** Sets the panel this wide, its page as wide. */
async function widen(width: number) {
  await page.viewport(Math.max(width, 320), 900);
  host.style.width = `${width}px`;
}

// Mutation: a least width for the picture under 640px, at which a page 1280px
// wide is drawn at less than half its size.
test("beside the controls, the picture is never drawn under 640px wide", async () => {
  await mounted(1100);
  for (let width = 900; width <= 1100; width += 2) {
    await widen(width);
    const [frame, layer] = [box(".browser-frame"), box(".browser-control-layer")];
    const beside = layer.top < frame.bottom;
    expect([width, beside ? frame.width >= 640 : frame.width === width]).toEqual([width, true]);
  }
});

// Mutation: let the controls grow with the panel once they are under the
// picture, or stand what follows them as close as the panel's rows.
test("under the picture, the controls keep a reading width and stand apart from what follows", async () => {
  await mounted(700);
  const [frame, layer, notice] = [
    box(".browser-frame"),
    box(".browser-control-layer"),
    box(".browser-notice"),
  ];
  expect(layer.top).toBeGreaterThan(frame.bottom);
  expect(layer.width).toBeLessThan(700);
  const ownGap = getComputedStyle(host.querySelector(".browser-control-layer")!).rowGap;
  expect(`${notice.top - layer.bottom}px`).toBe(ownGap);
});

// Mutation: stretch the picture to the height of the controls beside it.
test("beside controls taller than it, the picture keeps its shape", async () => {
  const at = await mounted(1100);
  await CONTROL_STATES["the form, its note too long"]!(at);
  const [frame, layer] = [box(".browser-frame"), box(".browser-control-layer")];
  expect(layer.height).toBeGreaterThan(frame.height);
  expect(Math.abs(frame.width / frame.height - 1280 / 800)).toBeLessThan(0.01);
});

// Mutation: run the note's lines together, or give every line the first one's
// direction.
test("a note kept keeps its lines, each in its own words' direction", async () => {
  const at = await mounted(1100);
  await hold(at);
  at.press("Hand back");
  at.write("تم الدخول.\nThe invoice is open.");
  at.engine.answer("renew", refusal(409, "control_not_held", { ended_by: "lapsed" }));
  await at.pass(TAKEN.renew_every_ms);
  await endedSo(at, "lapsed");
  const text = host.querySelector(".browser-control-note-words")!.firstChild as Text;
  const span = (from: number, to: number) => {
    const range = document.createRange();
    range.setStart(text, from);
    range.setEnd(text, to);
    return range.getBoundingClientRect();
  };
  const second = text.data.indexOf("The");
  const [opening, first, stop] = [
    span(0, 1),
    span(second, second + 3),
    span(text.data.length - 1, text.data.length),
  ];
  expect(first.top).toBeGreaterThanOrEqual(opening.bottom);
  // Its own line reads left to right, its stop at its end.
  expect(stop.left).toBeGreaterThan(first.right);
  // The first reads right to left.
  expect(opening.right).toBeGreaterThan(span(1, 2).right);
});

// Mutation: set the person's words off from Crewlet's by nothing.
test("a note kept is set apart by a rule, its words kept off it", async () => {
  const at = await mounted(1100);
  await CONTROL_STATES["lapsed, a note unsent"]!(at);
  const words = host.querySelector(".browser-control-note-words")!;
  const rule = getComputedStyle(words);
  const width = parseFloat(rule.borderLeftWidth);
  expect([rule.borderLeftStyle, width > 0]).toEqual(["solid", true]);
  const range = document.createRange();
  range.setStart(words.firstChild!, 0);
  range.setEnd(words.firstChild!, 1);
  const edge = words.getBoundingClientRect().left;
  expect(range.getBoundingClientRect().left).toBeGreaterThanOrEqual(edge + width + 4);
});

// Mutation: let a time break between its figures.
test("a time waited is never broken across lines", async () => {
  const at = await mounted(320);
  await CONTROL_STATES["taking"]!(at);
  await at.pass(63_000);
  const elapsed = host.querySelector(".browser-control-elapsed")!;
  expect(elapsed.textContent).toMatch(/^1m \d+s$/);
  document.documentElement.style.fontSize = "200%";
  for (let width = 320; width <= 480; width += 2) {
    await widen(width);
    expect([width, elapsed.getClientRects().length]).toEqual([width, 1]);
  }
});

// Mutation: draw no ring, or another one, where focus lands by itself.
test("where focus lands, a key's press shows it with the panel's own ring", async () => {
  const at = await mounted(1100);
  const panel = host.querySelector<HTMLElement>(".browser-panel")!;
  const ring = (el: Element) => {
    const style = getComputedStyle(el);
    return [style.outlineStyle, style.outlineWidth, style.outlineColor, style.outlineOffset];
  };
  const pressedByKey = async (name: string) => {
    button(name).focus();
    await userEvent.keyboard("{Enter}");
    await at.pass();
  };
  await pressedByKey("Take control");
  const ask = host.querySelector(".browser-control-ask")!;
  expect([document.activeElement === ask, ask.matches(":focus-visible")]).toEqual([true, true]);
  const asked = ring(ask);
  panel.focus();
  expect(asked).toEqual(ring(panel));

  await pressedByKey("Take control");
  at.show({ view: held() });
  await at.pass();
  await pressedByKey("Let go");
  const layer = host.querySelector(".browser-control-layer")!;
  expect([document.activeElement === layer, layer.matches(":focus-visible")]).toEqual([true, true]);
  const ended = ring(layer);
  panel.focus();
  expect(ended).toEqual(ring(panel));
});

/** The page a hold shows: its tabs every case's, and what more says. */
const showing = (more: Partial<BrowserView>) => ({
  view: held(undefined, { tabs: PAGE_TABS, ...more }),
});
/** A dialog's message of so many lines. */
const linesOf = (n: number) => Array.from({ length: n }, (_, i) => `Line ${i + 1}`).join("\n");

// A DOUBLE CLICK ANSWERS ONE ASK: its second click lands on what is drawn in
// the place of the ask it answered, and answers nothing there. Another tab's
// dialog, waiting behind the box's ask, is worded so its answers stand where
// Let it through did. Mutation: take any press of an ask.
test.each([1100, 390])(
  "at %ipx the second click of a double click answers nothing it lands on",
  async (width) => {
    const at = await mounted(width);
    await hold(at);
    const ask = () => host.querySelector<HTMLElement>(".browser-control-page-ask")!;
    /** How far down the ask the middle of its press so named stands. */
    const down = (name: string) => {
      const { top, height } = button(name).getBoundingClientRect();
      return top + height / 2 - ask().getBoundingClientRect().top;
    };
    const behind = (lines: number) =>
      showing({ dialogs: [pageDialog("d1", "confirm", linesOf(lines), { tab: "t2" })] });
    at.show(behind(1));
    await at.pass();
    const first = down("OK");
    at.show(behind(2));
    await at.pass();
    const line = down("OK") - first;

    engine.answer("input", refusedAt("text", "unknown_field", { field: "f1" }));
    at.write("hello");
    at.press("Send");
    await at.until("the ask before typing", (shown) =>
      (shown.textContent ?? "").includes("Let it through"),
    );
    const lines = 1 + Math.round((down("Let it through") - first) / line);
    at.show(behind(lines));
    await painted();
    await at.pass(SEEN_MS);
    const { left, top, width: wide, height } = button("Let it through").getBoundingClientRect();
    engine.forget();
    await userEvent.dblClick(button("Let it through"));
    await at.pass();

    expect(engine.batches()).toEqual([
      [
        { kind: "confirm_field", field: "f1" },
        { kind: "text", text: "hello", source: "typed" },
      ],
    ]);
    // Where the second click landed: an answer of the dialog, which it did not give.
    const landed = document.elementFromPoint(left + wide / 2, top + height / 2);
    expect(landed?.closest(".browser-control-answers button")?.textContent).toMatch(
      /^(OK|Cancel)$/,
    );
    expect(ask().textContent).toContain("Line 1");
  },
);

// AN ASK THAT MOVES TAKES A PRESS ONLY ONCE IT HAS STOOD WHERE IT IS: the
// line saying why the rest waits, drawn above it as the picture stops being
// live, draws it lower, where a press aimed at what stood there lands on it.
// Mutation: count from when the ask's answers came live, wherever it stands.
test("an ask that moves takes a press only once it has stood where it is", async () => {
  const at = await mounted(1100);
  await hold(at);
  at.show(showing({ dialogs: [pageDialog("d1", "confirm", "Go on?")] }));
  await painted();
  await at.pass(SEEN_MS);
  const before = button("OK").getBoundingClientRect().top;
  at.show({ live: false });
  await at.pass();
  expect(button("OK").getBoundingClientRect().top).toBeGreaterThan(before);
  engine.forget();
  await userEvent.click(button("OK"));
  await at.pass();
  expect(engine.batches()).toEqual([]);
  await painted();
  await at.pass(SEEN_MS);
  await userEvent.click(button("OK"));
  await at.pass();
  expect(engine.batches()).toEqual([[{ kind: "dialog", dialog: "d1", action: "accept" }]]);
});

// AN ASK STANDS FROM THE FRAME THAT SHOWS IT, not its commit: a press made in
// the task that drew it, the clock SEEN_MS on, comes before any frame could
// paint it, as one made while a busy page has yet to paint it does.
// Mutation: count from the commit.
test("a press made before the frame that shows an ask was painted answers nothing", async () => {
  const at = await mounted(1100);
  await hold(at);
  engine.forget();
  at.show(showing({ dialogs: [pageDialog("d1", "confirm", "Go on?")] }));
  vi.advanceTimersByTime(SEEN_MS);
  button("OK").dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
  button("OK").dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 1 }));
  await at.pass();
  expect(engine.batches()).toEqual([]);
  await painted();
  await at.pass(SEEN_MS);
  await userEvent.click(button("OK"));
  await at.pass();
  expect(engine.batches()).toEqual([[{ kind: "dialog", dialog: "d1", action: "accept" }]]);
});

// A KEY ANSWERS AS A BUTTON'S WOULD, in a web browser: Enter as it goes down,
// and Space as it is let go.
// Mutation: answer only by the web browser's own click, which a key's press
// of an answer no longer makes.
test.each(["{Enter}", "{Space}"])("%s answers an ask", async (key) => {
  const at = await mounted(1100);
  await hold(at);
  at.show(showing({ dialogs: [pageDialog("d1", "confirm", "Go on?")] }));
  await painted();
  await at.pass(SEEN_MS);
  engine.forget();
  button("Cancel").focus();
  await userEvent.keyboard(key);
  await at.pass();
  expect(engine.batches()).toEqual([[{ kind: "dialog", dialog: "d1", action: "dismiss" }]]);
});

// WHAT STANDS BELOW WHAT COMES BY ITSELF takes a pointer's press only once it
// has stood where it is: an ask drawn above Send or a tab moves it under a
// press aimed at what stood there. The ask stands above them, near the picture.
// Mutation: take any press of Send or a tab, or draw the ask below them.
test.each(["Send", "a tab"])(
  "%s takes a press only once it has stood where it is",
  async (name) => {
    const at = await mounted(1100);
    await hold(at);
    at.show(showing({}));
    await painted();
    await at.pass(SEEN_MS);
    at.write("hello");
    const target = () =>
      name === "Send"
        ? button("Send")
        : host.querySelector<HTMLElement>(".browser-control-tab:not([aria-current])")!;
    const before = target().getBoundingClientRect().top;
    at.show(showing({ dialogs: [pageDialog("d1", "alert", "Saved.")] }));
    await at.pass();
    expect(target().getBoundingClientRect().top).toBeGreaterThan(before);
    expect(box(".browser-control-page-ask").bottom).toBeLessThan(
      target().getBoundingClientRect().top,
    );
    engine.forget();
    await userEvent.click(target());
    await at.pass();
    expect(engine.batches()).toEqual([]);
    await painted();
    await at.pass(SEEN_MS);
    await userEvent.click(target());
    await at.pass();
    expect(engine.batches()).toEqual([
      [
        name === "Send"
          ? { kind: "text", text: "hello", source: "typed" }
          : { kind: "tab", tab: "t2" },
      ],
    ]);
  },
);

/** The panel's newest frame, of the held view's boot: a laptop's page, drawn whole. */
const PICTURE = {
  url: "data:,",
  meta: {
    v: 1,
    boot: "0123456789abcdef",
    seq: 3,
    tab: "t1",
    capture: "screencast",
    at_ms: 0,
    width: 1280,
    height: 800,
    device_width: 1280,
    device_height: 800,
    offset_top: 0,
    page_scale: 1,
    bytes: 1,
  },
} as const;

// WHAT IS DRAWN ABOVE THE PANEL MOVES THE PICTURE WHERE NOTHING SCROLLS IT
// BACK, as here, where the page cannot scroll up past its top: a press of the
// picture, or of what moved with it, is taken only once the picture has stood
// where it is (`steady.ts`), as a press of what the idle warning moves is.
// Mutations: send a press on the picture whatever it did; judge a control's
// press by its own place alone.
test.each(["the picture", "Send"])(
  "%s takes a press only once the picture has stood where it is",
  async (name) => {
    const above = document.createElement("div");
    above.style.height = "120px";
    host.before(above);
    try {
      const at = await mounted(1100);
      await hold(at);
      at.show({ ...showing({}), frame: PICTURE });
      await painted();
      await at.pass(SEEN_MS);
      at.write("hello");
      const target = () =>
        name === "Send" ? button("Send") : host.querySelector<HTMLElement>(".browser-frame img")!;
      const pressed = () =>
        engine
          .batches()
          .flat()
          .filter((e) => (e.kind === "mouse" && e.action === "down") || e.kind === "text");
      const before = target().getBoundingClientRect().top;
      above.style.height = "0px";
      await painted();
      expect(target().getBoundingClientRect().top).toBeCloseTo(before - 120, 0);
      engine.forget();
      await userEvent.click(target());
      await at.pass();
      expect(pressed()).toEqual([]);
      await painted();
      await at.pass(SEEN_MS);
      await userEvent.click(target());
      await at.pass();
      expect(pressed()).toEqual([
        name === "Send"
          ? { kind: "text", text: "hello", source: "typed" }
          : expect.objectContaining({ kind: "mouse", action: "down", button: "left", clicks: 1 }),
      ]);
    } finally {
      above.remove();
    }
  },
);

declare module "vitest/browser" {
  interface BrowserCommands {
    realWheel: (x: number, y: number, dy: number) => Promise<void>;
  }
}

/**
 * A held panel showing PICTURE in a column that scrolls, as the shell's own
 * does (the document never scrolls: `styles/base.css`), under what is drawn
 * above it and over what is drawn below it, each that tall, the picture
 * having stood; how to press it, and the presses the page was sent.
 */
async function heldAmid({ above = 400, below = 1200 } = {}) {
  const scroller = document.createElement("div");
  scroller.style.cssText = "height: 100dvh; overflow-y: auto;";
  const before = document.createElement("div");
  before.style.height = `${above}px`;
  const after = document.createElement("div");
  after.style.height = `${below}px`;
  document.body.append(scroller);
  scroller.append(before, host, after);
  const at = await mounted(1100);
  await hold(at);
  at.show({ ...showing({}), frame: PICTURE });
  await painted();
  await painted();
  await at.pass(SEEN_MS);
  const picture = host.querySelector<HTMLElement>(".browser-frame img")!;
  return {
    at,
    above: before,
    below: after,
    scroller,
    picture,
    pressed: () =>
      engine
        .batches()
        .flat()
        .filter((e) => e.kind === "mouse" && e.action === "down"),
    done: () => scroller.remove(),
  };
}

const DOWN = expect.objectContaining({ kind: "mouse", action: "down", clicks: 1 });

/**
 * Turns the person's wheel by dy at the client point (x, y), and waits for the
 * scroll it began in scroller to end, as the web browser says (`scrollend`): a
 * wait that looks again on a timer moves this file's faked clock, which a
 * press made next is judged by.
 */
async function wheeled(scroller: HTMLElement, x: number, y: number, dy: number) {
  const ended = new Promise((done) => scroller.addEventListener("scrollend", done, { once: true }));
  await commands.realWheel(x, y, dy);
  await ended;
}

// A SCROLL NOBODY'S INPUT BEGAN MOVES THE PICTURE where the person did not
// make it go, as the dashboard's own does: a press of it is taken only once
// it has stood where it is. The person's own, their wheel beside it, moves it
// where they see it go, and a press made at once is taken.
// Mutations: take every scroll for the person's; take none for theirs.
test("a scroll the person's input did not begin holds a press of the picture until it stood", async () => {
  const { at, picture, scroller, pressed, done } = await heldAmid();
  try {
    const before = picture.getBoundingClientRect().top;
    const beside = host.querySelector(".browser-control-layer")!.getBoundingClientRect();
    await wheeled(scroller, beside.left + 4, beside.top + 4, 200);
    expect(picture.getBoundingClientRect().top).toBeCloseTo(before - 200, 0);
    await painted();
    engine.forget();
    await userEvent.click(picture);
    await at.pass();
    expect(pressed()).toEqual([DOWN]);

    scroller.scrollBy({ top: -100, behavior: "instant" });
    await painted();
    engine.forget();
    await userEvent.click(picture);
    await at.pass();
    expect(pressed()).toEqual([]);
    await painted();
    await at.pass(SEEN_MS);
    await userEvent.click(picture);
    await at.pass();
    expect(pressed()).toEqual([DOWN]);
  } finally {
    done();
  }
});

// WHAT SHRINKS AT THE END OF WHAT SCROLLS THE PICTURE moves it there, the web
// browser putting the scroll at the new end, and nothing can scroll it back:
// a press of it is taken only once it has stood where it is, though the
// person's own act set it off, as the idle warning under the picture goes
// once they act.
// Mutation: take the web browser's own scroll for a scroll.
test("what shrinks below at the end of what scrolls it holds a press of the picture", async () => {
  const { at, picture, below, scroller, pressed, done } = await heldAmid({
    above: 600,
    below: 150,
  });
  try {
    scroller.scrollTo({ top: scroller.scrollHeight, behavior: "instant" });
    await painted();
    await painted();
    await at.pass(SEEN_MS);
    const before = picture.getBoundingClientRect().top;
    expect([before >= 0, picture.getBoundingClientRect().bottom + 120 <= innerHeight]).toEqual([
      true,
      true,
    ]);
    const act = { bubbles: true, cancelable: true };
    host
      .querySelector(".browser-control-layer")!
      .dispatchEvent(new PointerEvent("pointerdown", act));
    below.style.height = "30px";
    await painted();
    expect(picture.getBoundingClientRect().top - before).toBeCloseTo(120, 0);
    engine.forget();
    await userEvent.click(picture);
    await at.pass();
    expect(pressed()).toEqual([]);
    await painted();
    await at.pass(SEEN_MS);
    await userEvent.click(picture);
    await at.pass();
    expect(pressed()).toEqual([DOWN]);
  } finally {
    done();
  }
});

// A MOVE OF THE PICTURE OUT OF VIEW, before and after, moved nothing on the
// person's screen: once their own scroll brings it back, a press made at once
// is taken.
// Mutation: hold a press for any move of the picture.
test("a move of the picture out of view holds no press once the person scrolls it back", async () => {
  const { at, above, picture, scroller, pressed, done } = await heldAmid({ above: 1500 });
  try {
    scroller.scrollTo({ top: 0, behavior: "instant" });
    await painted();
    await painted();
    await at.pass(SEEN_MS);
    expect(picture.getBoundingClientRect().top).toBeGreaterThan(innerHeight);
    above.style.height = "1620px";
    await painted();
    expect(picture.getBoundingClientRect().top).toBeGreaterThan(innerHeight);
    await wheeled(
      scroller,
      innerWidth / 2,
      innerHeight / 2,
      picture.getBoundingClientRect().top - 100,
    );
    expect(picture.getBoundingClientRect().top).toBeLessThan(200);
    await painted();
    engine.forget();
    await userEvent.click(picture);
    await at.pass();
    expect(pressed()).toEqual([DOWN]);
  } finally {
    done();
  }
});

// A PRESS THE PICTURE'S MOVE KEPT FROM THE PAGE IS SAID, and takes the
// keyboard from the page for the controls, so what is typed next reaches no
// field the page had in focus before; once the picture stood, a press goes
// and gives the page the keyboard again.
// Mutations: say nothing; leave the keyboard with the page; keep it from the
// page once a press goes; drop a key typed while a batch is out.
test("a press the picture's move kept from the page is said, and takes the keyboard from it", async () => {
  const { at, above, picture, pressed, done } = await heldAmid({ above: 200 });
  try {
    const typed = () =>
      engine
        .batches()
        .flat()
        .flatMap((e) => (e.kind === "text" ? [e.text] : []))
        .join("");
    await userEvent.click(picture);
    await at.pass();
    const sink = host.querySelector(".browser-control-sink");
    expect(document.activeElement).toBe(sink);
    above.style.height = "180px";
    await painted();
    engine.forget();
    await userEvent.click(picture);
    await userEvent.keyboard("hi");
    await at.pass();
    expect([pressed(), typed()]).toEqual([[], ""]);
    expect(document.activeElement).toBe(host.querySelector(".browser-control-layer"));
    expect(host.querySelector(".browser-control-page")?.textContent).toContain(INPUT_WORDS.moved);
    await painted();
    await at.pass(SEEN_MS);
    await userEvent.click(picture);
    await userEvent.keyboard("hi");
    expect(document.activeElement).toBe(sink);
    // A click and two keys may take one batch more than the job's bucket
    // holds (`outbox.ts`), the last sent once the faked clock refills it:
    // `eventually` moves that clock on as it looks, until the page has both.
    await eventually(() => expect([pressed(), typed()]).toEqual([[DOWN], "hi"]));
  } finally {
    done();
  }
});

// A LET GO THE PICTURE'S MOVE KEPT FROM WHERE IT WAS AIMED IS SAID until an
// act done after it is applied: the let go is what the words are of, so the
// box applying it, where the page last had the pointer, leaves them standing.
// Mutation: say it before the let go is queued.
test("a let go the picture's move kept from its aim is said until a later act is applied", async () => {
  const { at, above, picture, done } = await heldAmid({ above: 200 });
  try {
    const said = () =>
      host.querySelector(".browser-control-page")?.textContent?.includes(INPUT_WORDS.moved);
    /** Each batch's pointer events, by what they did. */
    const sent = () =>
      engine.batches().map((batch) => batch.map((e) => (e.kind === "mouse" ? e.action : e.kind)));
    const { left, top, width, height } = picture.getBoundingClientRect();
    const aim = { clientX: left + width / 2, clientY: top + height / 2, bubbles: true };
    const aside = { ...aim, clientX: aim.clientX + 40 };
    engine.forget();
    picture.dispatchEvent(
      new MouseEvent("mousedown", { ...aim, button: 0, buttons: 1, detail: 1 }),
    );
    await at.pass();
    above.style.height = "180px";
    await painted();
    picture.dispatchEvent(new MouseEvent("mousemove", { ...aside, buttons: 1 }));
    picture.dispatchEvent(new MouseEvent("mouseup", { ...aside, button: 0, detail: 1 }));
    await eventually(() => expect(sent()).toEqual([["down"], ["up"]]));
    // The pointer moving on is no act of the person's, and goes in a batch of
    // its own once the let go's is answered: the sign the box applied it.
    picture.dispatchEvent(new MouseEvent("mousemove", { ...aim, buttons: 0 }));
    await eventually(() => expect(sent()).toEqual([["down"], ["up"], ["move"]]));
    expect(said()).toBe(true);
    await painted();
    await at.pass(SEEN_MS);
    pressNow(picture);
    await eventually(() => expect(said()).toBe(false));
    expect(sent().flat()[3]).toBe("down");
  } finally {
    done();
  }
});

// KEYS TYPED ON AFTER A PRESS THE PICTURE'S MOVE KEPT FROM THE PAGE do
// nothing on the controls that took them: Space, Page Down, End and the
// arrows would scroll the dashboard, taking the picture from where the
// person is asked to look again. Tab still moves on, so the keyboard is never
// caught there.
// Mutations: leave such keys to the web browser; take Tab too.
test("keys typed on after a press the picture's move kept from the page scroll nothing", async () => {
  const { at, above, picture, scroller, done } = await heldAmid({ above: 200 });
  const keys: [string, boolean][] = [];
  const heard = (e: KeyboardEvent) => keys.push([e.key, e.defaultPrevented]);
  addEventListener("keydown", heard);
  try {
    await userEvent.click(picture);
    await at.pass();
    above.style.height = "180px";
    await painted();
    await userEvent.click(picture);
    await at.pass();
    expect(document.activeElement).toBe(host.querySelector(".browser-control-layer"));
    const where = () => [scroller.scrollTop, picture.getBoundingClientRect().top];
    const before = where();
    await userEvent.keyboard("a /{PageDown}{End}{ArrowDown}");
    // A key's scroll shows by the second frame after it (`steady.ts`).
    for (let frame = 0; frame < 3; frame++) await painted();
    expect(where()).toEqual(before);
    expect(keys).toEqual(["a", " ", "/", "PageDown", "End", "ArrowDown"].map((k) => [k, true]));
    keys.length = 0;
    await userEvent.keyboard("{Tab}");
    expect([keys, document.activeElement]).toEqual([[["Tab", false]], button("Hand back")]);
  } finally {
    removeEventListener("keydown", heard);
    done();
  }
});

/** Presses the middle of el in the task this runs in, as a press the page reads at once. */
function pressNow(el: HTMLElement) {
  const { left, top, width, height } = el.getBoundingClientRect();
  const at = { clientX: left + width / 2, clientY: top + height / 2, bubbles: true };
  el.dispatchEvent(new MouseEvent("mousedown", { ...at, button: 0, detail: 1, cancelable: true }));
  el.dispatchEvent(new MouseEvent("mouseup", { ...at, button: 0, detail: 1, cancelable: true }));
}

// A PRESS STANDS FROM THE FRAME THAT SHOWS THE PICTURE WHERE IT IS: one made
// as it moved, before any frame showed it moved, is held; so is one made after
// the frame that saw the move, before its paint; and one SEEN_MS after that
// frame, but less after its paint, which a busy page puts off.
// Mutations: judge a press by when the picture last moved alone; stamp the
// move only once painted; stamp it only as the frame sees it.
test("a press of the picture is held from a move to SEEN_MS after the frame that shows it", async () => {
  const { at, above, picture, pressed, done } = await heldAmid();
  try {
    const shrink = (px: number) => {
      above.style.height = `${parseFloat(above.style.height) - px}px`;
    };
    engine.forget();
    shrink(20);
    pressNow(picture);
    await at.pass();
    expect(pressed(), "before any frame").toEqual([]);
    await painted();
    await at.pass(SEEN_MS);

    shrink(20);
    await new Promise<void>((seen) =>
      requestAnimationFrame(() => {
        pressNow(picture);
        seen();
      }),
    );
    await at.pass();
    expect(pressed(), "the frame that saw it").toEqual([]);
    await painted();
    await at.pass(SEEN_MS);

    shrink(20);
    await new Promise<void>((seen) =>
      requestAnimationFrame(() => {
        vi.advanceTimersByTime(SEEN_MS);
        seen();
      }),
    );
    await painted();
    pressNow(picture);
    await at.pass();
    expect(pressed(), "SEEN_MS after the frame, less after its paint").toEqual([]);
    await painted();
    await at.pass(SEEN_MS);
    pressNow(picture);
    await at.pass();
    expect(pressed()).toEqual([DOWN]);
  } finally {
    done();
  }
});

// THE CONTROLS' ROW MOVES WITH THE PICTURE where it cannot be kept, and stands
// under it on a phone, where a press aimed at the picture's foot would land on
// Let go: a pointer's press of it is taken only once the picture has stood
// where it is, as the held page's are.
// Mutation: take a press of the row whatever the picture did.
test("the controls' row takes a press only once the picture has stood where it is", async () => {
  const above = document.createElement("div");
  above.style.height = "120px";
  host.before(above);
  try {
    const at = await mounted(1100);
    await hold(at);
    at.show({ ...showing({}), frame: PICTURE });
    await painted();
    await painted();
    await at.pass(SEEN_MS);
    above.style.height = "0px";
    await painted();
    engine.forget();
    await userEvent.click(button("Let go"));
    await at.pass();
    expect(engine.of("release")).toEqual([]);
    await painted();
    await at.pass(SEEN_MS);
    await userEvent.click(button("Let go"));
    await at.pass();
    expect(engine.of("release")).toHaveLength(1);
  } finally {
    above.remove();
  }
});

// Mutation: draw what the page asks over the picture, or above it.
test.each([1100, 390])("at %ipx what the page asks moves no part of the picture", async (width) => {
  const at = await mounted(width);
  await hold(at);
  at.show(showing({}));
  await at.pass();
  const before = box(".browser-frame").toJSON();
  at.show(
    showing({
      dialogs: [
        pageDialog("d1", "confirm", linesOf(12)),
        pageDialog("d2", "alert", "Saved.", { tab: "t2" }),
      ],
      select: pageSelect(200, true),
      file_chooser: { tab: "t1", multiple: false },
    }),
  );
  await at.pass();
  expect(box(".browser-frame").toJSON()).toEqual(before);
  expect(overThePicture()).toBeNull();
});

// THE PAGE'S LIST SCROLLS DOWN, NEVER SIDEWAYS, whatever its labels hold.
// Mutation: keep a label on one line, or let the list grow with its options.
test("the page's list scrolls down within the panel, and never sideways", async () => {
  const at = await mounted(320);
  await hold(at);
  const select = pageSelect(200);
  select.options[1]!.label = "w".repeat(120);
  select.options[3]!.label = "يرجى اختيار الفاتورة المؤرشفة لهذا الحساب_الذي_لا_يمكن_استعادته";
  at.show(showing({ select }));
  await at.pass();
  const list = host.querySelector<HTMLElement>(".browser-control-options")!;
  expect(list.scrollHeight).toBeGreaterThan(list.clientHeight);
  expect(list.clientHeight).toBeLessThan(500);
  expect(list.scrollWidth).toBe(list.clientWidth);
  expect([overflowing(host), sidewaysScrollers(host)]).toEqual([[], []]);
});

// THE PAGE'S LIST IS SHOWN AS IT TAKES THE KEYS FROM THE PICTURE, as the
// list the person's press opened would be, though on a phone it stands below
// the fold of the page that scrolls the panel.
// Mutation: focus the list without showing it.
test("the page's list is shown as it opens from the picture on a phone", async () => {
  const at = await mounted(390);
  await hold(at);
  at.show(showing({}));
  await at.pass();
  Object.assign(host.style, { height: "420px", overflowY: "auto" });
  flushSync(() => button("Type into the page").click());
  at.show(showing({ select: pageSelect(5) }));
  await at.pass();
  const list = host.querySelector<HTMLElement>(".browser-control-options")!;
  expect(document.activeElement).toBe(list);
  // Within the fold, to the pixel a scroll comes to rest on: a list whose
  // edge stands at a fraction of one is scrolled to the whole pixel short of it.
  const fold = host.getBoundingClientRect();
  const { top, bottom } = list.getBoundingClientRect();
  expect([fold.top - top < 1, bottom - fold.bottom < 1]).toEqual([true, true]);
});

// A PAGE'S LONG MESSAGE SCROLLS WITHIN A THIRD OF THE VIEW, so its answers
// stay near it, and a keyboard reaches it there, named by whose words they
// are; a short one takes no tab stop.
// Mutation: let the message grow with its lines, or leave its scroller out of
// the tab order.
test("a page's long message scrolls near its answers, and a keyboard reaches it", async () => {
  const at = await mounted(320);
  await hold(at);
  const message = linesOf(200).slice(0, 1000);
  at.show(showing({ dialogs: [pageDialog("d1", "alert", message, { cut: true })] }));
  await at.pass();
  const quote = () => host.querySelector<HTMLElement>(".browser-control-page-quote")!;
  expect(quote().scrollHeight).toBeGreaterThan(quote().clientHeight);
  expect(quote().getBoundingClientRect().height).toBeLessThanOrEqual(window.innerHeight / 3 + 1);
  expect([quote().getAttribute("tabindex"), quote().getAttribute("role")]).toEqual(["0", "region"]);
  const name = document.getElementById(quote().getAttribute("aria-labelledby")!);
  expect(name?.textContent).toBe(PAGE_WROTE);

  at.show(showing({ dialogs: [pageDialog("d2", "alert", "Saved.")] }));
  await at.pass();
  expect([quote().getAttribute("tabindex"), quote().getAttribute("role")]).toEqual([null, null]);
  expect([overflowing(host), sidewaysScrollers(host)]).toEqual([[], []]);
});
