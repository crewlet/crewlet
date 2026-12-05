/**
 * A container that keeps the focus inside it (`useKeptFocus`), as the plan
 * card and the browser panel do: a control a commit takes away while it holds
 * focus hands it to the container's landing.
 */

import { act, cleanup, render, screen } from "@testing-library/react";
import { useLayoutEffect, useRef, useState } from "react";
import { afterEach, expect, test } from "vitest";

import { blurWindow } from "~/test/windowFocus.ts";
import { focusOnPage, useKeptFocus } from "./focusLanding.ts";

afterEach(cleanup);

/** Takes the container's Check now away, as a commit does. */
let takeAway = () => {};

function Container() {
  const kept = useKeptFocus();
  const landing = useRef<HTMLDivElement>(null);
  const [shown, setShown] = useState(true);
  takeAway = () => setShown(false);
  useLayoutEffect(() => {
    if (kept.gone() && focusOnPage()) landing.current?.focus();
  });
  return (
    <>
      <div onFocus={kept.onFocus} onBlur={kept.onBlur}>
        {shown && <button type="button">Check now</button>}
        <div ref={landing} tabIndex={-1} aria-label="Landing" role="group" />
      </div>
      <input aria-label="Outside" />
    </>
  );
}

// THE WINDOW GOING BEHIND IS NO MOVE OFF THE CONTAINER: the document keeps
// the control as its active element, so one taken away meanwhile still hands
// focus to the landing, for the person's return; focus moved off within the
// page, to the page itself or a field outside, stays where it went. Mutations:
// forget at any blur nothing inside is related to, and the window's row fails;
// never forget, and the page's row pulls focus back.
test.each([
  { left: "the window going behind", away: blurWindow, lands: () => landing() },
  { left: "focus moved to the page", away: () => checkNow().blur(), lands: () => document.body },
  { left: "focus moved to a field outside", away: () => outside().focus(), lands: () => outside() },
])("a control taken away after $left", ({ away, lands }) => {
  render(<Container />);
  checkNow().focus();
  away();
  act(() => takeAway());
  expect(screen.queryByRole("button", { name: "Check now" })).toBeNull();
  expect(document.activeElement).toBe(lands());
});

const checkNow = () => screen.getByRole("button", { name: "Check now" });
const landing = () => screen.getByRole("group", { name: "Landing" });
const outside = () => screen.getByRole("textbox", { name: "Outside" });
