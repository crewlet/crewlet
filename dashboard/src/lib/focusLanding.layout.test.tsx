/**
 * A container that keeps the focus inside it (`useKeptFocus`), in a real
 * browser, over a control a commit keeps in place but leaves unable to hold
 * focus: Chromium lets go of it inside the commit where its tabindex goes,
 * where React dispatches no event, and a frame later where it is hidden,
 * disabled or made inert. jsdom moves no focus for any of them.
 */

import { afterEach, beforeEach, expect, test } from "vitest";
import { useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";

import { eventually } from "~/test/settle.ts";
import { focusOnPage, useKeptFocus } from "./focusLanding.ts";

/** How a commit leaves the control holding focus unable to hold it. */
type Loss = "its tabindex gone" | "hidden" | "disabled" | "inert";

/** Draws the container with its control left unable to hold focus. */
let lose: (how: Loss) => void = () => {};

function Container() {
  const kept = useKeptFocus();
  const landing = useRef<HTMLDivElement>(null);
  const [lost, setLost] = useState<Loss | null>(null);
  lose = setLost;
  useLayoutEffect(() => {
    if (kept.gone() && focusOnPage()) landing.current?.focus();
  });
  return (
    <div onFocus={kept.onFocus} onBlur={kept.onBlur}>
      <div hidden={lost === "hidden"} inert={lost === "inert"}>
        <span
          role="note"
          aria-label="Step"
          tabIndex={lost === "its tabindex gone" ? undefined : -1}
        >
          Step
        </span>
        <button type="button" disabled={lost === "disabled"}>
          Check now
        </button>
      </div>
      <div ref={landing} role="group" aria-label="Landing" tabIndex={-1} />
    </div>
  );
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  flushSync(() => root.render(<Container />));
});

afterEach(() => {
  flushSync(() => root.unmount());
  host.remove();
});

const step = () => host.querySelector<HTMLElement>('[aria-label="Step"]')!;
const checkNow = () => host.querySelector("button")!;
const landing = () => host.querySelector<HTMLElement>('[aria-label="Landing"]')!;

// A CONTROL LEFT IN PLACE UNABLE TO HOLD FOCUS HANDS IT TO THE LANDING, as
// one taken away does. Mutations: count it lost only where it left the
// document, and every row fails; forget it at the browser's blur, and all but
// the tabindex's do; take a disabled or an inert one for one that can hold
// focus, and its row does.
test.each([
  { how: "its tabindex gone", held: step },
  { how: "hidden", held: checkNow },
  { how: "disabled", held: checkNow },
  { how: "inert", held: checkNow },
] as const)("a control $how in place hands focus to the landing", async ({ how, held }) => {
  held().focus();
  expect(document.activeElement).toBe(held());
  flushSync(() => lose(how));
  await eventually(() => expect(document.activeElement).toBe(landing()));
});

// FOCUS THE PERSON MOVED TO THE PAGE STAYS THERE: the control they left can
// still hold focus, so its blur forgets it, and nothing the container draws
// since lands focus. Mutation: land focus at any blur nothing inside is
// related to, and the commit below pulls focus back.
test("focus the person moved to the page stays there", () => {
  checkNow().focus();
  checkNow().blur();
  expect(document.activeElement).toBe(document.body);
  flushSync(() => lose("hidden"));
  expect(document.activeElement).toBe(document.body);
});
