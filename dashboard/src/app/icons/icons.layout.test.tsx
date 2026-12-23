/**
 * THE PICTURES CREWLET IS KNOWN BY OUTSIDE ITS OWN PAGE: on a home screen, beside
 * a notification and in a phone's status bar. Each of those takes a picture in
 * pixels, never the mark's own drawing, so these are that drawing at the sizes
 * asked for, and this suite holds every one of them to it.
 *
 * A NEW MARK, OR A NEW GROUND, draws them again:
 *
 *     npm run test:layout -- src/app/icons -u
 */

import { afterEach, expect, test } from "vitest";
import { commands, server } from "vitest/browser";
import mark from "@crewlethq/icons/favicon/crewlet.svg?raw";
import "@crewlethq/tokens/css";
import "@crewlethq/tokens/css/themes";

interface Picture {
  name: string;
  side: number;
  /** What the mark stands on: a whole square, one with round corners, or nothing. */
  ground: "square" | "tile" | "none";
  /** The mark's frame, as a share of the side. */
  frame: number;
}

const PICTURES: readonly Picture[] = [
  // AN IPHONE CUTS THE CORNERS ITSELF, and paints whatever is clear black.
  { name: "app-180", side: 180, ground: "square", frame: 0.72 },
  { name: "app-192", side: 192, ground: "tile", frame: 0.72 },
  { name: "app-512", side: 512, ground: "tile", frame: 0.72 },
  // AN ANDROID PHONE CUTS ITS OWN SHAPE out of this one, so the mark is smaller.
  { name: "app-maskable-512", side: 512, ground: "square", frame: 0.62 },
  // A STATUS BAR DRAWS A BADGE'S SHAPE ALONE, in a colour of its own.
  { name: "badge-96", side: 96, ground: "none", frame: 1 },
];

const COMMITTED = import.meta.glob<string>("./*.png", {
  query: "?url",
  import: "default",
  eager: true,
});

/** What every cut leaves round the middle, as a share of the side: the manifest's rule for one. */
const SAFE_RADIUS = 0.4;

/** Whether this run draws the pictures rather than judging them. */
const DRAWING = server.config.snapshotOptions.updateSnapshot === "all";

afterEach(() => {
  document.documentElement.removeAttribute("data-theme");
});

/** The ground of the design system's dark theme, which the boot screen paints too. */
function darkGround(): string {
  document.documentElement.setAttribute("data-theme", "dark");
  const ground = getComputedStyle(document.documentElement)
    .getPropertyValue("--color-surface-background")
    .trim();
  if (!CSS.supports("color", ground)) throw new Error(`the dark ground reads "${ground}"`);
  return ground;
}

async function loaded(src: string): Promise<HTMLImageElement> {
  const image = new Image();
  image.src = src;
  await image.decode();
  return image;
}

function blank(side: number) {
  const canvas = document.createElement("canvas");
  canvas.width = side;
  canvas.height = side;
  const ctx = canvas.getContext("2d", { willReadFrequently: true });
  if (ctx === null) throw new Error("this browser draws no canvas");
  return { canvas, ctx };
}

/** One picture, drawn from the mark. */
async function draw({ side, ground, frame }: Picture): Promise<HTMLCanvasElement> {
  const { canvas, ctx } = blank(side);
  if (ground !== "none") {
    ctx.fillStyle = darkGround();
    ctx.beginPath();
    ctx.roundRect(0, 0, side, side, ground === "tile" ? side * 0.22 : 0);
    ctx.fill();
  }
  const from = (side * (1 - frame)) / 2;
  const drawing = await loaded(`data:image/svg+xml,${encodeURIComponent(mark)}`);
  ctx.drawImage(drawing, from, from, side * frame, side * frame);
  return canvas;
}

/** A picture's pixels, over white where `over` says so: clear and coloured compare alike there. */
function pixels(source: CanvasImageSource, side: number, over?: "white"): Uint8ClampedArray {
  const { ctx } = blank(side);
  if (over !== undefined) {
    ctx.fillStyle = over;
    ctx.fillRect(0, 0, side, side);
  }
  ctx.drawImage(source, 0, 0);
  return ctx.getImageData(0, 0, side, side).data;
}

const committed = (name: string) => {
  const src = COMMITTED[`./${name}.png`];
  if (src === undefined) throw new Error(`no ${name}.png beside this suite: draw it with -u`);
  return loaded(src);
};

// REDRAWN RATHER THAN COMPARED BYTE FOR BYTE: another build of the browser smooths
// an edge a step differently, which is not another mark. Mutation: another `frame`.
test.each(PICTURES)("$name is the mark as it is drawn today", async (picture) => {
  const fresh = await draw(picture);
  if (DRAWING) {
    const bytes = fresh.toDataURL("image/png").split(",")[1] ?? "";
    await commands.writeFile(`src/app/icons/${picture.name}.png`, bytes, "base64");
    return;
  }
  const kept = await committed(picture.name);
  expect([kept.naturalWidth, kept.naturalHeight]).toEqual([picture.side, picture.side]);
  const was = pixels(kept, picture.side, "white");
  const is = pixels(fresh, picture.side, "white");
  let off = 0;
  for (let i = 0; i < is.length; i += 4) {
    if ([0, 1, 2].some((c) => Math.abs((is[i + c] ?? 0) - (was[i + c] ?? 0)) > 24)) off++;
  }
  expect(off / (picture.side * picture.side)).toBeLessThan(0.005);
});

test.skipIf(DRAWING)("no picture stands here that nothing draws", () => {
  expect(Object.keys(COMMITTED).sort()).toEqual(PICTURES.map((p) => `./${p.name}.png`).sort());
});

test.skipIf(DRAWING)("a picture a phone cuts to its own shape is a whole square", async () => {
  for (const { name, side } of PICTURES.filter((p) => p.ground === "square")) {
    const data = pixels(await committed(name), side);
    let clear = 0;
    for (let i = 3; i < data.length; i += 4) if (data[i] !== 255) clear++;
    expect(clear, `${name}'s clear pixels`).toBe(0);
  }
});

// ANDROID MAY CUT A CIRCLE, and keeps what lies within the manifest's safe one.
// Mutation: the maskable picture's `frame` at 0.9.
test.skipIf(DRAWING)("the picture an Android phone cuts holds the whole mark", async () => {
  const side = 512;
  const data = pixels(await committed("app-maskable-512"), side);
  const corner = [data[0], data[1], data[2]];
  let outside = 0;
  for (let y = 0; y < side; y++) {
    for (let x = 0; x < side; x++) {
      if (Math.hypot(x + 0.5 - side / 2, y + 0.5 - side / 2) <= side * SAFE_RADIUS) continue;
      const at = (y * side + x) * 4;
      if (corner.some((c, i) => Math.abs((data[at + i] ?? 0) - (c ?? 0)) > 2)) outside++;
    }
  }
  expect(outside).toBe(0);
});
