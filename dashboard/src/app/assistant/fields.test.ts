/** Where a ring falls when a change names no field the screen draws. */

import { afterEach, expect, test } from "vitest";
import { fieldsNamed, sectionsNamed } from "./fields.ts";

afterEach(() => {
  document.body.innerHTML = "";
});

// A CHANGE WITH NO FIELD ON ITS SCREEN RINGS ITS SECTION: the innermost
// section named as the change names what it changed, never a private one, and
// a screen that draws the field rings the field. Mutation: ring the outer
// section, or a private one, and this fails.
test("a change with no field on its screen rings the section that shows it", () => {
  document.body.innerHTML = `
    <main>
      <section aria-label="Budgets">
        <section><h3>Monthly ceiling</h3><p>2,000,000 tokens</p></section>
        <section data-assistant-private><h3>Daily ceiling</h3></section>
      </section>
      <label>Seat name <input name="seat"></label>
    </main>`;
  const main = document.querySelector("main")!;
  expect(fieldsNamed(main, ["Monthly ceiling"])).toEqual([]);
  const rung = sectionsNamed(main, ["Budgets", "Monthly ceiling", "Daily ceiling"]);
  expect(rung).toHaveLength(1);
  expect(rung[0]?.querySelector("h3")?.textContent).toBe("Monthly ceiling");
  expect(fieldsNamed(main, ["Seat name"])).toHaveLength(1);
});
