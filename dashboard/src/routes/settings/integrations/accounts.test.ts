/** What a disconnect does to the accounts Crewlet made, read before the question is asked. */

import { renderHook, waitFor } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { engineJson } from "~/test/engineAnswer.ts";
import { useAccountsThere } from "./accounts.ts";

afterEach(() => vi.unstubAllGlobals());

// Mutation: say nothing of a reading that failed, and the question waits for it.
test("accounts that can't be read are taken to be there", async () => {
  vi.stubGlobal("fetch", () =>
    Promise.resolve(engineJson({ error: "unavailable", detail: "not now" }, 503)),
  );
  const { result } = renderHook(() => useAccountsThere("acme"));
  expect(result.current).toBe("reading");
  await waitFor(() => expect(result.current).toEqual({ made: true }));
});

test("a connection whose accounts are not Crewlet's is not read", () => {
  const asked = vi.fn();
  vi.stubGlobal("fetch", asked);
  expect(renderHook(() => useAccountsThere(undefined)).result.current).toBeUndefined();
  expect(asked).not.toHaveBeenCalled();
});
