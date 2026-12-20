/**
 * A PERSON'S OWN MOUSE, KEYBOARD AND FINGER, for the layout suites: commands
 * run by the runner, which drive the browser through Playwright's devices and
 * its DevTools protocol, so every event is the browser's own, trusted, and hit
 * tested where the page lays it out. `userEvent` acts on an element named
 * beforehand, which proves nothing of where a point lands.
 *
 * A point is the test page's client point: the runner draws the test page in
 * a frame of its own page, maybe scaled, so each is carried through the
 * frame's place on that page.
 */

import type { BrowserCommand } from "vitest/node";
import type {} from "@vitest/browser-playwright";

/** Where the test frame's (0, 0) is on the runner's page, and how large a client pixel of it is there. */
async function frameOrigin(ctx: Parameters<BrowserCommand<[]>>[0]) {
  const box = await ctx.iframe.owner().boundingBox();
  if (box === null) throw new Error("realInput: the test frame is not drawn on the runner's page");
  const width = await (await ctx.frame()).evaluate(() => window.innerWidth);
  return { x: box.x, y: box.y, scale: box.width / width };
}

/** Presses and lets go of the main button at the test page's client point (x, y). */
const realClick: BrowserCommand<[x: number, y: number]> = async (ctx, x, y) => {
  const at = await frameOrigin(ctx);
  await ctx.page.mouse.click(at.x + x * at.scale, at.y + y * at.scale);
};

/** Presses key down, lets it go, or both, as Playwright names keys (`Control+KeyK`). */
const realKey: BrowserCommand<[action: "down" | "up" | "press", key: string]> = async (
  ctx,
  action,
  key,
) => {
  await ctx.page.keyboard[action](key);
};

/**
 * Composes as an input method does where the focus is: each of steps in turn
 * as the composition's text, then commit as the text it ends in.
 */
const realCompose: BrowserCommand<[steps: string[], commit: string]> = async (
  ctx,
  steps,
  commit,
) => {
  const session = await ctx.page.context().newCDPSession(ctx.page);
  try {
    for (const text of steps) {
      await session.send("Input.imeSetComposition", {
        text,
        selectionStart: text.length,
        selectionEnd: text.length,
      });
    }
    await session.send("Input.insertText", { text: commit });
  } finally {
    await session.detach();
  }
};

/** How many moves a finger's drag is reported in, as a touch screen reports one a frame or so. */
const SWIPE_STEPS = 12;

/**
 * Drags one finger from the test page's client point (x, y) by (dx, dy), as a
 * touch screen reports it, with the page's touches turned on for the drag.
 */
const realSwipe: BrowserCommand<[x: number, y: number, dx: number, dy: number]> = async (
  ctx,
  x,
  y,
  dx,
  dy,
) => {
  const at = await frameOrigin(ctx);
  const point = (step: number) => ({
    x: at.x + (x + (dx * step) / SWIPE_STEPS) * at.scale,
    y: at.y + (y + (dy * step) / SWIPE_STEPS) * at.scale,
  });
  const session = await ctx.page.context().newCDPSession(ctx.page);
  try {
    await session.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 1 });
    await session.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [point(0)] });
    for (let step = 1; step <= SWIPE_STEPS; step++) {
      await session.send("Input.dispatchTouchEvent", {
        type: "touchMove",
        touchPoints: [point(step)],
      });
    }
    await session.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
  } finally {
    await session.detach();
  }
};

/** Turns the wheel by dy, as a mouse's or a touchpad's, at the test page's client point (x, y). */
const realWheel: BrowserCommand<[x: number, y: number, dy: number]> = async (ctx, x, y, dy) => {
  const at = await frameOrigin(ctx);
  await ctx.page.mouse.move(at.x + x * at.scale, at.y + y * at.scale);
  await ctx.page.mouse.wheel(0, dy);
};

export const realInputCommands = { realClick, realKey, realCompose, realSwipe, realWheel };
