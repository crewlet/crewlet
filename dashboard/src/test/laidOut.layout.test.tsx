/**
 * [laidOut], in a real browser: it returns once a page has done reacting to
 * what changed it, however many frames that takes, and never before; on a
 * page that never stops changing, it gives up at the suite's wait bound.
 */
import { expect, onTestFinished, test, vi } from "vitest";
import { WAIT_BOUND_MS } from "./bounds.ts";
import { laidOut } from "./laidOut.ts";

/** Resolves in the next frame, after every callback asked for before this one. */
const nextFrame = () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));

// A PAGE THAT ANSWERS ITS OWN LAYOUT A FRAME LATER, hop after hop, as the
// kit's packed grid places what a ResizeObserver reports in the next frame.
// Mutations: return after one quiet frame, or count from the call rather than
// from a frame, and the first hop is still to come; wait four frames, and the
// hops are still running.
test("a page that answers each layout a frame later is laid out once the last answer is drawn", async () => {
  const box = document.createElement("div");
  box.style.width = "200px";
  document.body.append(box);
  const widths: number[] = [];
  const watch = new ResizeObserver(([entry]) => {
    const width = entry!.contentRect.width;
    widths.push(width);
    if (width >= 200) return;
    requestAnimationFrame(() => {
      box.style.width = `${width + 20}px`;
    });
  });
  onTestFinished(() => {
    watch.disconnect();
    box.remove();
  });
  watch.observe(box);
  await laidOut();
  expect(widths).toEqual([200]);
  // IN A TASK, as a click, a viewport or a mount lands: [laidOut] returned
  // inside a frame, whose own layout would take the change before any wait.
  await new Promise<void>((resolve) => setTimeout(resolve));
  box.style.width = "100px";
  await laidOut();
  expect(widths).toEqual([200, 100, 120, 140, 160, 180, 200]);
});

// A BOX STILL MOVING, which no mutation shows: an animation the page ends five
// frames on, as the shell's rail ends its opening. Mutation: wait for no
// animation, and the box is measured on its way.
test("a page whose box is still moving is laid out once it stops", async () => {
  const box = document.createElement("div");
  box.style.width = "100px";
  document.body.append(box);
  onTestFinished(() => box.remove());
  // Longer than any wait: only the page ends it.
  const opening = box.animate([{ width: "100px" }, { width: "300px" }], {
    duration: 60_000,
    fill: "forwards",
  });
  let frames = 0;
  requestAnimationFrame(function tick() {
    if (++frames < 5) requestAnimationFrame(tick);
    else opening.finish();
  });
  await laidOut();
  expect(box.getBoundingClientRect().width).toBe(300);
});

// A PAGE THAT CHANGES IN EVERY FRAME never settles: [laidOut] gives up at the
// suite's wait bound and says why, rather than hang until the case's bound
// fails it in the runner's words. Only the clock its bound reads is faked,
// moved exactly once laidOut's first frame has armed the bound: laidOut still
// waits at the bound and has given up a millisecond past it. One frame shows
// each, since laidOut asks for its next frame before the case asks for its
// own, and a frame's callbacks run in the order asked for. Mutations: never
// give up, or give up at half the bound, and the case fails.
test("a page that changes in every frame is given up on at the wait bound, in laidOut's own words", async () => {
  vi.useFakeTimers({ toFake: ["performance"] });
  onTestFinished(() => {
    vi.useRealTimers();
  });
  const box = document.createElement("div");
  document.body.append(box);
  let redrawing = true;
  onTestFinished(() => {
    redrawing = false;
    box.remove();
  });
  let frames = 0;
  requestAnimationFrame(function redraw() {
    box.dataset.frame = String(++frames);
    if (redrawing) requestAnimationFrame(redraw);
  });
  let outcome: unknown = "waiting";
  laidOut().then(
    () => (outcome = "laid out"),
    (error: unknown) => (outcome = error),
  );
  await nextFrame();
  vi.advanceTimersByTime(WAIT_BOUND_MS);
  await nextFrame();
  expect(outcome).toBe("waiting");
  vi.advanceTimersByTime(1);
  await nextFrame();
  expect(outcome).toBeInstanceOf(Error);
  expect((outcome as Error).message).toMatch(/^laidOut: the page still changed or moved/);
  expect((outcome as Error).message).toContain(`after ${WAIT_BOUND_MS} ms (WAIT_BOUND_MS)`);
});
