/** Moving a seat to another model asks the engine three times, and only the last one moves it. */

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { LayerHost } from "@crewlethq/ui";
import { modelEntry, modelsData, modelsDoc } from "~/routes/settings/models/fixtures.ts";
import { engineAnswer, stubEngine, validAnswer } from "~/test/settingsScreen.tsx";
import { SeatMoveDialog } from "./SeatMove.tsx";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const NOTHING = "The engine did not answer. Nothing was saved. Try again.";

// ONLY THE SAVE CAN HAVE MOVED THE SEAT. Mutation: say of all three that it may have moved, and a
// reader goes to look for a move that nobody sent.
test.each([
  ["the reading of the document", 0, NOTHING],
  ["the check", 1, NOTHING],
  [
    "the save",
    2,
    "The engine did not answer. The seat may or may not have moved; reload the page to see.",
  ],
] as const)("where the answer to %s is lost, the foot says what that leaves", async (...of) => {
  const [, lost, says] = of;
  const doc = modelsDoc({ big: {}, other: {} });
  const answers = [() => engineAnswer(doc, 200, { ETag: '"r1"' }), () => validAnswer()];
  const calls = stubEngine(() => {
    if (calls.length > lost) throw new TypeError("Failed to fetch");
    return answers[calls.length - 1]!();
  });
  render(
    <LayerHost>
      <SeatMoveDialog
        ask={{ seat: "pm", jobs: "all", value: "other", from: { all: "big" }, to: "other" }}
        data={modelsData({
          entries: [modelEntry({ key: "big" }), modelEntry({ key: "other" })],
          doc,
        })}
        onClose={() => {}}
      />
    </LayerHost>,
  );
  fireEvent.click(screen.getByRole("button", { name: "Move" }));
  const foot = document.querySelector(".modal-outcome")!;
  await waitFor(() => expect(foot.textContent).toBe(says));
  expect(calls).toHaveLength(lost + 1);
});
