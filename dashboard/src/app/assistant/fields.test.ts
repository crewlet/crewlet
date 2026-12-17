/** Where a ring falls: on the fields a change names, or the section it shows in. */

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

// A RING GOES BY THE NAMES THE OUTLINE SAYS, the ones a plan and a person have:
// a heading's is what it lists before its text, and one that is hidden is no
// heading of the section. Mutation: take a section's first heading by its text.
test("a section is rung by the name the outline gives it or its heading", () => {
  document.body.innerHTML = `
    <main>
      <p id="spend">Spend</p>
      <section id="by-id"><h3 aria-labelledby="spend">Monthly</h3></section>
      <section id="by-text"><h3 hidden>Old</h3><h3>Seats<b>12</b> <i aria-hidden="true">up</i></h3></section>
      <fieldset id="by-legend"><legend aria-label="Key">Key, once a year</legend><h3>Rotation</h3></fieldset>
    </main>`;
  const main = document.querySelector("main")!;
  const rung = (name: string) => sectionsNamed(main, [name]).map((el) => el.id);
  expect(["Spend", "Seats 12", "Key"].map(rung)).toEqual([["by-id"], ["by-text"], ["by-legend"]]);
  expect(["Monthly", "Old", "Seats12 up", "Key, once a year", "Rotation", " "].map(rung)).toEqual(
    Array.from({ length: 6 }, () => []),
  );
});

// Mutation: ring what is named without asking whether it is drawn.
test("what is not drawn is never rung", () => {
  document.body.innerHTML = `
    <main>
      <label>Seat name <input hidden></label>
      <label>Seat name <input style="display: none"></label>
      <div inert><label>Seat name <input></label></div>
      <section hidden><h3>Monthly ceiling</h3></section>
      <div aria-hidden="true"><section><h3>Monthly ceiling</h3></section></div>
    </main>`;
  const main = document.querySelector("main")!;
  expect(fieldsNamed(main, ["Seat name"])).toEqual([]);
  expect(sectionsNamed(main, ["Monthly ceiling"])).toEqual([]);
});

// A RING IS NAMED AS THE OUTLINE NAMES: nothing in a private subtree is rung,
// and a label, an id or a heading in one names nothing around it, where what
// else names that field or section still does. Mutation: take one unasked, and
// it rings by PRIVATE.
test("what a private subtree says names no field and no section", () => {
  document.body.innerHTML = `
    <main>
      <section>
        <div data-assistant-private>
          <h3>PRIVATE ceiling</h3>
          <div><label for="seat">PRIVATE seat</label><p id="who">PRIVATE account</p></div>
          <section aria-label="PRIVATE box"><input aria-label="PRIVATE key"></section>
        </div>
        <h3>Daily ceiling <span data-assistant-private>PRIVATE</span></h3>
        <label for="seat">Seat name</label><input id="seat">
        <input id="account" aria-labelledby="who" aria-label="Account">
      </section>
    </main>`;
  const main = document.querySelector("main")!;
  const at = (selector: string) => main.querySelector(selector);
  expect(fieldsNamed(main, ["PRIVATE seat Seat name", "PRIVATE account", "PRIVATE key"])).toEqual(
    [],
  );
  expect(sectionsNamed(main, ["PRIVATE ceiling", "PRIVATE box", "Daily ceiling PRIVATE"])).toEqual(
    [],
  );
  expect(fieldsNamed(main, ["Seat name", "Account"])).toEqual([at("#seat"), at("#account")]);
  expect(sectionsNamed(main, ["Daily ceiling"])).toEqual([at("section")]);
});
