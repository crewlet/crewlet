/**
 * Whether somebody is at this dashboard, told to the engine as they use it.
 *
 * What waits on a person is sent to their laptop or phone unless a dashboard is
 * already showing it to them, and an open tab does not say that it is: one stays
 * open all night. What they DO to the page says it.
 */

import { useEffect } from "react";
import type { LiveSocket } from "~/protocol/index.ts";

/**
 * What a person does to a page, and nothing a page does to itself: `scroll` is
 * left out because a chat that follows its newest message causes it.
 *
 * WHAT THEY DO INSIDE AN ARTIFACT'S FRAME IS NOT AMONG THEM, since the page is
 * never told of it. Taking a focused frame for use instead would keep somebody
 * who walked away from one at their dashboard for as long as it stays open.
 */
const USES = ["pointerdown", "pointermove", "keydown", "wheel", "touchmove"] as const;

/** Tells the engine, over [socket], each time its reader does something here. */
export function useInUse(socket: Pick<LiveSocket, "inUse">): void {
  useEffect(() => {
    const used = () => socket.inUse();
    // CAPTURED, so a control that keeps an event to itself hides nothing, and
    // PASSIVE, so a scroll never waits on this.
    const how = { capture: true, passive: true };
    for (const use of USES) window.addEventListener(use, used, how);
    return () => {
      for (const use of USES) window.removeEventListener(use, used, how);
    };
  }, [socket]);
}
