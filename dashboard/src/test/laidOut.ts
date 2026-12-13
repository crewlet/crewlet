/**
 * Waiting for a page in a real browser to finish laying itself out, rather
 * than counting frames.
 *
 * What a layout case measures is drawn over several frames. A frame lays the
 * page out and hands the sizes to its ResizeObservers, and what they change is
 * drawn after it: by a React commit in a task, or in the next frame, by a
 * callback an observer deferred to `requestAnimationFrame` (the kit's packed
 * grid). A COUNT OF FRAMES guessed how many that takes: right on the machine
 * it was counted on, and short on a loaded one, where a commit lands a frame
 * later, so a case measured a page still reacting to what it had changed.
 *
 * [laidOut] waits instead until TWO WHOLE FRAMES IN A ROW CHANGE NOTHING IN THE
 * DOCUMENT AND NOTHING IN IT MOVES, after the frame that lays out what last
 * changed it. A change is what a MutationObserver over the whole document
 * records: a commit, and a style the kit writes itself, which no React
 * profiler sees. What moves is a transition or an animation with an end,
 * still running, which moves a box with no mutation at all (the shell's rail
 * opening, a sheet's entrance). The first quiet frame says that what its
 * layout reported changed nothing; the second, that nothing deferred to that
 * frame did either, as Playwright holds an element stable once its box stays
 * put through two frames. An ordering, not a sleep: a loaded machine only
 * makes the frames come later.
 *
 * NOT COVERED, as `settle.ts` covers no timer: work a page defers past a frame
 * that changes nothing (a timer, a request in flight, a font loading). A case
 * waits for what that work draws (`eventually`, `document.fonts.ready`). An
 * animation with no end (a spinner) is not waited for. A page that changes in
 * every frame never settles: the wait gives up at the suite's wait bound and
 * says so, rather than at the case's with the runner's words.
 */

import { WAIT_BOUND_MS } from "./bounds.ts";

/** Every mutation of the document since this module loaded, before any case mounted. */
let changes = 0;
const watcher = new MutationObserver((records) => {
  changes += records.length;
});
watcher.observe(document, {
  subtree: true,
  childList: true,
  attributes: true,
  characterData: true,
});

/** The mutations so far, those recorded but not yet delivered included. */
function changed(): number {
  changes += watcher.takeRecords().length;
  return changes;
}

/** Whether a transition or an animation with an end is still running anywhere in the document. */
function moving(): boolean {
  return document.getAnimations().some((animation) => {
    const end = animation.effect?.getComputedTiming().endTime;
    return animation.playState === "running" && typeof end === "number" && Number.isFinite(end);
  });
}

const frame = () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));

/**
 * Waits until the page has done reacting to what last changed it: a mount, a
 * viewport, a press. Measured from the first frame's callbacks on, so each
 * frame compared holds a layout, its observers' callbacks and the commits they
 * ask for.
 */
export async function laidOut(): Promise<void> {
  await frame();
  const giveUp = performance.now() + WAIT_BOUND_MS;
  for (let seen = changed(), quiet = 0; quiet < 2;) {
    if (performance.now() > giveUp) {
      throw new Error(
        `laidOut: the page still changed or moved in every frame or two after ${WAIT_BOUND_MS} ms ` +
          "(WAIT_BOUND_MS): something redraws it for ever, a render loop or an animation a script drives",
      );
    }
    await frame();
    const now = changed();
    quiet = now === seen && !moving() ? quiet + 1 : 0;
    seen = now;
  }
}
