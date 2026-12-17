/**
 * THE CONTROLS, LAID OUT, in every state they have: beside the picture where
 * the panel has the room, under it where not, never over it, and never wider
 * than a phone; each press a target a finger hits, and a double click on a
 * press that asks something landing on what it asks. Then what the sheet
 * keeps: a picture large enough to work in, a person's note as they wrote it,
 * a time on one line, and focus drawn where it lands.
 */
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";

// The panel's sheet, which `BrowserPanel.tsx` brings to the page.
import "~/styles/browser.css";
import { TAKEN, controlEngine, refusal } from "~/test/browserControl.ts";
import {
  CONTROL_ORG,
  CONTROL_READER,
  CONTROL_STATES,
  controlPage,
  driven,
  endedSo,
  held,
  hold,
  nextLaunch,
  take,
} from "./testkit.tsx";
import { LayoutClient, overflowing, sidewaysScrollers } from "~/test/layout.tsx";

const TURN = "0190a5c1-0000-7000-8000-00000000c0de";
const engine = controlEngine();

let host: HTMLElement;
let root: Root;

beforeEach(() => {
  vi.useFakeTimers({
    toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "performance", "Date"],
  });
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
