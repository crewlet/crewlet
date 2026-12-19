/**
 * Where a person's pointer lands on the page of a seat's browser: a point on
 * the picture the panel draws, in client pixels, to the page's viewport in the
 * CSS pixels a mouse or wheel event names (docs/reference/api-endpoints.md,
 * `POST /executors/{turn_id}/browser/input`).
 *
 * # The picture is contained
 *
 * The frame's `<img>` fits it whole inside the element's content box and
 * centres it (`object-fit: contain`, `styles/browser.css`), and the box is
 * held under a share of the window's height, so where the two ratios differ
 * the picture is letterboxed. A point is read on that picture, never on the
 * element: the bands beside it are on no page, and the element's own ratio
 * would stretch the page along one side.
 *
 * # The frame's own figures
 *
 * Each frame names the device it shows (`device_width`, `device_height`), the
 * top of the page within it (`offset_top`) and the page's zoom
 * (`page_scale`), as Chromium's screencast metadata defines them; the box's
 * captures name their viewport the same way. A point's share of the picture is
 * that share of the device, less the offset, over the zoom: CSS pixels of the
 * viewport. Each point is read on the frame it was made on, never on a fixed
 * size, since the agent can resize the viewport.
 *
 * # What maps to nothing
 *
 * A point off the picture, above the page's top, past the engine's bound on a
 * point (`BROWSER_MAX_DEVICE_SIZE`, which a small zoom can pass), or on a
 * frame whose figures name no picture, is on no page the box would act on: the
 * box refuses a point past its frame's viewport (`out_of_view`), and the engine
 * refuses a batch holding one past its bound whole.
 */

import { BROWSER_MAX_DEVICE_SIZE } from "~/contract/browser.ts";
import type { BrowserFrameMeta } from "~/protocol/types.ts";

/** A rectangle in client pixels, as `getBoundingClientRect` gives one. */
export interface ClientBox {
  left: number;
  top: number;
  width: number;
  height: number;
}

/** A point on a seat's browser's page, in CSS pixels of its viewport. */
export interface PagePoint {
  x: number;
  y: number;
}

/** The figures of a frame the mapping reads. */
export type FrameFigures = Pick<
  BrowserFrameMeta,
  "width" | "height" | "device_width" | "device_height" | "offset_top" | "page_scale"
>;

/** Whether value is a finite number above 0. */
function positive(value: number): boolean {
  return Number.isFinite(value) && value > 0;
}

/**
 * The picture meta's frame draws in box, an element's content box: the frame
 * scaled to fit whole and centred, as `object-fit: contain` draws it; null
 * where the box or the frame has no area, or the frame's figures name no
 * device to map onto.
 */
export function pictureIn(meta: FrameFigures, box: ClientBox): ClientBox | null {
  const figures = [meta.width, meta.height, meta.device_width, meta.device_height, meta.page_scale];
  const offset = meta.offset_top;
  if (!figures.every(positive) || !(Number.isFinite(offset) && offset >= 0)) return null;
  if (!positive(box.width) || !positive(box.height)) return null;
  const scale = Math.min(box.width / meta.width, box.height / meta.height);
  const width = meta.width * scale;
  const height = meta.height * scale;
  return {
    left: box.left + (box.width - width) / 2,
    top: box.top + (box.height - height) / 2,
    width,
    height,
  };
}

/**
 * Where the client point (clientX, clientY) lands on the page meta's frame
 * shows, drawn in box (the `<img>`'s content box, [contentBox]); null where
 * it lands on no page: off the picture, above the page's top, or past the
 * engine's bound on a point.
 */
export function pagePoint(
  meta: FrameFigures,
  box: ClientBox,
  clientX: number,
  clientY: number,
): PagePoint | null {
  const picture = pictureIn(meta, box);
  if (picture === null) return null;
  const across = (clientX - picture.left) / picture.width;
  const down = (clientY - picture.top) / picture.height;
  // The far edges are the next pixel's: the box refuses a point at its
  // viewport's width or height.
  if (!(across >= 0 && across < 1 && down >= 0 && down < 1)) return null;
  const x = (across * meta.device_width) / meta.page_scale;
  const y = (down * meta.device_height - meta.offset_top) / meta.page_scale;
  if (y < 0 || x > BROWSER_MAX_DEVICE_SIZE || y > BROWSER_MAX_DEVICE_SIZE) return null;
  return { x, y };
}

/** A length of computed style, in pixels; 0 for none. */
function pixels(value: string): number {
  const n = Number.parseFloat(value);
  return Number.isFinite(n) ? n : 0;
}

/**
 * The content box of el in client pixels: its border box less its borders and
 * padding, where `object-fit` fits a picture.
 */
export function contentBox(el: Element): ClientBox {
  const border = el.getBoundingClientRect();
  const style = getComputedStyle(el);
  const left = pixels(style.borderLeftWidth) + pixels(style.paddingLeft);
  const right = pixels(style.borderRightWidth) + pixels(style.paddingRight);
  const top = pixels(style.borderTopWidth) + pixels(style.paddingTop);
  const bottom = pixels(style.borderBottomWidth) + pixels(style.paddingBottom);
  return {
    left: border.left + left,
    top: border.top + top,
    width: Math.max(0, border.width - left - right),
    height: Math.max(0, border.height - top - bottom),
  };
}
