/**
 * What a pressed notification does to the tab the worker brought forward.
 */

import { afterEach, expect, test } from "vitest";
import { openWhatIsPressed } from "./pressed.ts";

/** A tab listening to a worker that says `data`. */
function told(data: unknown): void {
  const worker = new EventTarget();
  openWhatIsPressed(worker as ServiceWorkerContainer);
  worker.dispatchEvent(new MessageEvent("message", { data }));
}

afterEach(() => {
  history.replaceState(null, "", "/");
});

// THROUGH THE ADDRESS, as a pressed link goes, so a page holding unsaved work is
// asked first. Mutation: a history entry written without the browser's own event.
test("the tab goes to what was pressed, as a link goes there", async () => {
  const moved = new Promise((resolve) => {
    window.addEventListener("hashchange", resolve, { once: true });
  });
  told({ open: "#/inbox/ask/ENG-42" });
  await moved;
  expect(location.hash).toBe("#/inbox/ask/ENG-42");
});

test("a page of another site is never opened", () => {
  told({ open: "https://elsewhere.example.net/#/inbox" });
  expect(location.hash).toBe("#/");
});

test("a message that opens nothing moves nothing", () => {
  history.replaceState(null, "", "/#/worklet");
  told(null);
  told({ hello: "there" });
  expect(location.hash).toBe("#/worklet");
});

// `navigator.serviceWorker` IS ABSENT outside https, on a page that has to work.
test("a page whose browser has no workers still starts", () => {
  expect(navigator.serviceWorker).toBeUndefined();
  expect(() => openWhatIsPressed()).not.toThrow();
});
