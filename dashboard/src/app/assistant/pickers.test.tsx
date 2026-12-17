/**
 * What the outline says of the design system's own pickers, drawn by it, so a
 * release that draws one another way is met here: the trigger is a button whose
 * text is what was chosen, or the placeholder while nothing is.
 */

import { cleanup, render } from "@testing-library/react";
import { afterEach, describe, expect, test } from "vitest";
import { Callout, FormField, Select } from "@crewlethq/ui";
import { fieldsNamed } from "./fields.ts";
import { buildPageView } from "./view.ts";

afterEach(cleanup);

const OPTIONS = [
  { value: "eu", label: "Europe" },
  { value: "us", label: "United States" },
];

// A PICKER IS A FIELD, searched or not: it is named by its label, and what it
// holds is a value, which nothing that names or surrounds it may say.
//
// Mutation: know a picker by its role alone, which one that is searched leaves
// to its search box; read its text as its label's or its callout's; or call its
// placeholder a value.
describe.each([false, true])("a picker, searchable: %s", (searchable) => {
  test.each([
    [undefined, false],
    ["eu", true],
  ])("holding %s is a field by its label, and says only whether it is filled", (value, filled) => {
    const picker = (id?: string) => (
      <Select
        {...(id === undefined ? {} : { id })}
        searchable={searchable}
        options={OPTIONS}
        value={value}
        placeholder="Pick one"
        onChange={() => {}}
      />
    );
    const { container } = render(
      <main>
        <FormField label="Region">{(field) => picker(field.id)}</FormField>
        <label>Group by {picker()}</label>
        <Callout>
          <label htmlFor="where">Runs in</label> {picker("where")}
        </Callout>
      </main>,
    );
    const main = container.querySelector("main")!;
    const entry = (name: string) => ({ role: "field", name, field: "choice", filled });
    expect(buildPageView(main).nodes).toEqual([
      entry("Region"),
      entry("Group by"),
      { role: "notice", name: "Runs in" },
      entry("Runs in"),
    ]);
    expect(fieldsNamed(main, ["Region"])).toEqual([main.querySelector("button")]);
  });
});
