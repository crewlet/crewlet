/**
 * A wait started inside an open `act` is refused every time (`setup.ts`),
 * rather than only when a state change lands while it has the act environment
 * off.
 *
 * Mutation: let such a wait through in `setup.ts`, and each row passes its act.
 */

import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";

afterEach(cleanup);

test.each([
  ["a query's", () => screen.findByText("here")],
  ["a plain", () => waitFor(() => screen.getByText("here"))],
])("%s wait is refused inside act, and answered outside it", async (_whose, wait) => {
  render(<p>here</p>);
  await expect(
    (async () => {
      await act(async () => {
        await wait();
      });
    })(),
  ).rejects.toThrow("inside act()");
  expect(await wait()).toBe(screen.getByText("here"));
});
