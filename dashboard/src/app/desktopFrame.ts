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
 * function that stops listening. A HALF THAT CANNOT LOAD asks the app
 * nothing, so what this tab routes is final at once: a plan step waiting on
 * the app's list of what it holds says what it knows rather than wait.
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
    () =>
      void import("~/lib/desktop/handoff.ts").then(
        (handoff) => handoff.settleHeldList(),
        () => {},
      ),
  );
  return () => {
    live = false;
    stop();
  };
}
