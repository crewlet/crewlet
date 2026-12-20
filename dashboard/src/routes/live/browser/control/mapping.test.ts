/**
 * A point on a seat's browser's picture, read as a point on its page: through
 * the picture the `<img>` contains, at the frame's own device size, offset and
 * zoom, and nothing for a point on no page.
 */

import { afterEach, expect, test, vi } from "vitest";

import { BROWSER_MAX_DEVICE_SIZE } from "~/contract/browser.ts";

import { contentBox, pagePoint, type ClientBox, type FrameFigures } from "./mapping.ts";

/** A frame of the box's whole viewport, at zoom 1. */
const VIEWPORT: FrameFigures = {
  width: 1280,
  height: 800,
  device_width: 1280,
  device_height: 800,
  offset_top: 0,
  page_scale: 1,
};

/** The point at a share of picture's width and height. */
function at(picture: ClientBox, across: number, down: number): [number, number] {
  return [picture.left + picture.width * across, picture.top + picture.height * down];
}

afterEach(() => {
  vi.restoreAllMocks();
  document.body.replaceChildren();
});

// THE POINT IS READ ON THE PICTURE, never on the element: where the frame's
// ratio and its box's differ the picture is letterboxed, and the element's own
// ratio would stretch the page along one side. A tenth of the way across the
// picture is a tenth of the way across the page, however the picture sits in
// its box and whatever size the device is, a frame smaller than its device
// included.
//
// Mutation: map through the element's box rather than the picture it
// contains, and the letterboxed cases land elsewhere.
test("a point maps through the contained picture, letterboxing ignored", () => {
  const cases: { what: string; meta: FrameFigures; box: ClientBox; picture: ClientBox }[] = [
    {
      what: "a box wider than the frame, banded left and right",
      meta: VIEWPORT,
      box: { left: 100, top: 50, width: 1000, height: 400 },
      picture: { left: 280, top: 50, width: 640, height: 400 },
    },
    {
      what: "a box taller than the frame, banded above and below",
      meta: VIEWPORT,
      box: { left: 0, top: 0, width: 1000, height: 1000 },
      picture: { left: 0, top: 187.5, width: 1000, height: 625 },
    },
    {
      what: "a box of the frame's own ratio",
      meta: VIEWPORT,
      box: { left: 20, top: 30, width: 640, height: 400 },
      picture: { left: 20, top: 30, width: 640, height: 400 },
    },
    {
      what: "a frame smaller than its device, as a screencast fits one",
      meta: { ...VIEWPORT, width: 640, height: 400 },
      box: { left: 100, top: 50, width: 1000, height: 400 },
      picture: { left: 280, top: 50, width: 640, height: 400 },
    },
  ];
  for (const { what, meta, box, picture } of cases) {
    expect(pagePoint(meta, box, ...at(picture, 0.1, 0.1)), what).toEqual({
      x: expect.closeTo(128, 6),
      y: expect.closeTo(80, 6),
    });
    expect(pagePoint(meta, box, ...at(picture, 0, 0)), what).toEqual({ x: 0, y: 0 });
    expect(pagePoint(meta, box, ...at(picture, 0.75, 0.5)), what).toEqual({
      x: expect.closeTo(960, 6),
      y: expect.closeTo(400, 6),
    });
  }
  const portrait = { ...VIEWPORT, width: 450, height: 800, device_width: 450, device_height: 800 };
  const box = { left: 0, top: 0, width: 1000, height: 400 };
  const picture = { left: 387.5, top: 0, width: 225, height: 400 };
  expect(pagePoint(portrait, box, ...at(picture, 0.5, 0.25))).toEqual({
    x: expect.closeTo(225, 6),
    y: expect.closeTo(200, 6),
  });
});

// A POINT ON NO PAGE IS NO EVENT: the bands beside a letterboxed picture,
// anywhere off the element, and the picture's far edges, which are the next
// pixel's and which the box refuses as out of its viewport. Nor is a point
// past the engine's bound on one, which a page zoomed far out can reach, since
// the engine refuses a batch holding one whole; nor one on a frame whose
// figures name no picture.
//
// Mutation: let a point at the far edge through, or drop the bound, and the
// cases at the edge and past the bound map to a point.
test("a point outside the picture is not sent", () => {
  const box = { left: 100, top: 50, width: 1000, height: 400 };
  const picture = { left: 280, top: 50, width: 640, height: 400 };
  for (const [what, x, y] of [
    ["the band on the left", 200, 250],
    ["the band on the right", 1000, 250],
    ["above the element", 600, 40],
    ["below the element", 600, 451],
    ["the far right edge", picture.left + picture.width, 250],
    ["the bottom edge", 600, picture.top + picture.height],
  ] as const) {
    expect(pagePoint(VIEWPORT, box, x, y), what).toBeNull();
  }
  const last = pagePoint(VIEWPORT, box, picture.left + picture.width - 0.01, 250);
  expect(last?.x).toBeLessThan(VIEWPORT.device_width);

  const zoomedOut = { ...VIEWPORT, device_width: 8_000, device_height: 5_000, page_scale: 0.1 };
  const bound = BROWSER_MAX_DEVICE_SIZE / 80_000;
  expect(pagePoint(zoomedOut, box, ...at(picture, bound * 0.99, 0.01))).toEqual({
    x: expect.closeTo(BROWSER_MAX_DEVICE_SIZE * 0.99, 6),
    y: expect.closeTo(500, 6),
  });
  expect(pagePoint(zoomedOut, box, ...at(picture, bound * 1.01, 0.01))).toBeNull();
  expect(pagePoint(zoomedOut, box, ...at(picture, 0.01, 0.5))).toBeNull();

  for (const [what, meta] of [
    ["no zoom", { ...VIEWPORT, page_scale: 0 }],
    ["a device of no width", { ...VIEWPORT, device_width: 0 }],
    ["a device of no number", { ...VIEWPORT, device_height: Number.NaN }],
    ["an offset below the top", { ...VIEWPORT, offset_top: -10 }],
    ["a frame of no height", { ...VIEWPORT, height: 0 }],
  ] as const) {
    expect(pagePoint(meta, box, 600, 250), what).toBeNull();
  }
  expect(pagePoint(VIEWPORT, { ...box, width: 0 }, 100, 250)).toBeNull();
});

// THE PAGE STARTS `offset_top` DOWN THE DEVICE, AND ITS CSS PIXELS ARE THE
// DEVICE'S OVER ITS ZOOM, as Chromium's screencast metadata defines both: a
// point is that share of the device, less the offset, over `page_scale`, and
// one above the page's top is on no page.
//
// Mutation: leave out the offset or the zoom, and the point lands elsewhere.
test("`offset_top` and `page_scale` are applied", () => {
  const meta = { ...VIEWPORT, offset_top: 100, page_scale: 2 };
  const box = { left: 0, top: 0, width: 640, height: 400 };
  expect(pagePoint(meta, box, ...at(box, 0.5, 0.5))).toEqual({ x: 320, y: 150 });
  expect(pagePoint(meta, box, ...at(box, 0.25, 0.125))).toEqual({ x: 160, y: 0 });
  expect(pagePoint(meta, box, ...at(box, 0.25, 0.1))).toBeNull();
  const zoomedIn = { ...VIEWPORT, page_scale: 1.25 };
  expect(pagePoint(zoomedIn, box, ...at(box, 0.5, 0.5))).toEqual({ x: 512, y: 320 });
});

// THE PICTURE IS FITTED TO THE CONTENT BOX, as `object-fit` fits it: an
// element's borders and padding hold none of it, so a point is read inside
// them.
//
// Mutation: read the element's border box, and the box is the padding's
// width too wide and too far left.
test("the picture is fitted to the element's content box", () => {
  const img = document.createElement("img");
  img.style.border = "2px solid black";
  img.style.padding = "10px 6px";
  document.body.append(img);
  vi.spyOn(img, "getBoundingClientRect").mockReturnValue(new DOMRect(40, 30, 668, 424));
  expect(contentBox(img)).toEqual({ left: 48, top: 42, width: 652, height: 400 });
});
