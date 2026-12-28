/**
 * The frame's hold on its desktop half (`app/desktop.ts`), loaded only once
 * the frame sees the app's bridge, so a reader in a plain browser downloads
 * none of it.
 */

import type { DesktopFrame } from "./desktop.ts";

/** The frame's desktop half, as [hearDesktop] loads it. */
type DesktopHalf = Pick<typeof import("./desktop.ts"), "listenToDesktop">;

/**
 * Load the frame's desktop half and hear the app for `frame`; returns the
 * function that stops listening. A half that cannot load hears nothing: what
 * this tab last knew of the app's files stands.
 */
export function hearDesktop(
  frame: DesktopFrame,
  load: () => Promise<DesktopHalf> = () => import("./desktop.ts"),
): () => void {
  let live = true;
  let stop = () => {};
  load().then(
    (half) => {
      if (live) stop = half.listenToDesktop(frame);
    },
    () => {},
  );
  return () => {
    live = false;
    stop();
  };
}
