import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import { KeyedRefused } from "./KeyedRefused.tsx";
import { Refused } from "./Refused.tsx";
import { ConfigRefused } from "./ConfigRefused.tsx";

afterEach(cleanup);

/** What stands there, and that it interrupts as a refusal or as a warning. */
function said() {
  const alert = screen.queryByRole("alert");
  return alert && [alert.classList.contains("crewlet-callout--warning"), alert.textContent];
}

test("a refusal without words draws nothing, so a dialog's place for it stays closed", () => {
  const { container } = render(<Refused title="Nothing was saved">{false}</Refused>);
  expect(container.innerHTML).toBe("");
});

// WHAT MAY HAVE BEEN DONE IS NEVER CALLED REFUSED: the reader looks before they press again.
// Mutation: draw a lost answer as a refusal.
test.each([
  [null, null],
  [{ kind: "done" }, null],
  [{ kind: "refused", text: "It moved." }, [false, "It moved."]],
  [{ kind: "unknown", text: "No answer came." }, [true, "Not confirmedNo answer came."]],
] as const)("a keyed write's answer %j is said as what it is", (answer, words) => {
  render(<KeyedRefused answer={answer} />);
  expect(said()).toEqual(words);
});

test.each([
  [{ message: "It is taken.", reload: false }, [false, "Nothing was savedIt is taken."]],
  [
    { message: "No answer came.", reload: true, unconfirmed: true },
    [true, "Couldn’t confirm the saveNo answer came."],
  ],
] as const)("a change of the company's document is said as what it came to: %j", (words, drawn) => {
  render(<ConfigRefused words={words} />);
  expect(said()).toEqual(drawn);
});
