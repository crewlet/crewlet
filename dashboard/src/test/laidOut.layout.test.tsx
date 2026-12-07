/**
 * [laidOut], in a real browser: it returns once a page has done reacting to
 * what changed it, however many frames that takes, and never before.
 */
import { expect, onTestFinished, test } from "vitest";
import { laidOut } from "./laidOut.ts";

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
