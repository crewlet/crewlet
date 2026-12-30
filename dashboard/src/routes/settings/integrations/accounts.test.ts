/** What a disconnect does to the accounts Crewlet made, read before the question is asked. */

import { renderHook, waitFor } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { engineJson } from "~/test/engineAnswer.ts";
import { cloudAnswer } from "./access/fixtures.ts";
import { accountsThere, useAccountsThere } from "./accounts.ts";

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

// WHO HAS AN ACCOUNT THERE IS SAID BY WHAT THE APP CALLS IT, one that is off included, and an
// app that is to do nothing more is asked for no plan. Mutation: name those alone that are on, or
// plan all the same, and it waits for an app that does not answer.
test("each agent whose account is there is named with it", async () => {
  const answer = cloudAnswer();
  answer.seats[0]!.lanes["cloud"]!.observed = { exists: true, enabled: false };
  const asked: string[] = [];
  vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) => {
    asked.push(`${init?.method ?? "GET"} ${new URL(String(input), "http://engine.test").pathname}`);
    return Promise.resolve(engineJson(answer, 200));
  });
  expect(await accountsThere("cloud", false)).toEqual({
    made: true,
    who: ["PM", "SRE (crewlet-acme-sre)"],
  });
  expect(asked).toEqual(["GET /setup/integrations/cloud/access"]);
});

test("a connection whose accounts are not Crewlet's is not read", () => {
  const asked = vi.fn();
  vi.stubGlobal("fetch", asked);
  expect(renderHook(() => useAccountsThere(undefined)).result.current).toBeUndefined();
  expect(asked).not.toHaveBeenCalled();
});
