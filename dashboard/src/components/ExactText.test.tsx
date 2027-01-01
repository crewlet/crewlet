/** What a person approves is on the page whole, as it is, with every mark beside it. Its picture: the layout suite. */

import { cleanup, render } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import { ExactText } from "./ExactText.tsx";

afterEach(cleanup);

const COMMAND = 'set -e\n\n\n\nrm\u{200b} "/srv/a  b"\u{a0}#\tnow\n\nmv \u{5d0} 1\n';

// Mutation: write a mark into the text, drop a line's break, or fold two empty lines that part a script.
test("a text is drawn whole, its lines numbered and a run of empty ones told in one row", () => {
  const { container } = render(<ExactText text={COMMAND} />);
  expect(container.textContent).toBe(COMMAND);
  const rows = [...container.querySelectorAll<HTMLElement>("[data-line]")];
  expect(rows.map((row) => row.dataset.line)).toEqual(["1", "2", "5", "6", "7", "8"]);
  const says = [...container.querySelectorAll<HTMLElement>("[data-says]")];
  expect(says.map((mark) => mark.dataset.says)).toEqual(["3 empty lines", "\\u200b", "\\u00a0"]);
});
