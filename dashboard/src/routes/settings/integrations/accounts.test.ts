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

// AN ACCOUNT THAT ANOTHER APP USES TOO IS NOT AMONG THIS APP'S OWN, which a person is told to
// delete, nor is one that nobody could look up. One known to be used elsewhere is kept, whatever
// else is unread. Mutation: read nothing of the other apps, or take an unread one for a known one.
test("an account that another app uses is told apart from this app's own", async () => {
  const answer = cloudAnswer();
  const [pm, sre] = answer.seats;
  const use = (name: string, unread: boolean) => ({ kind: name.toLowerCase(), name, unread });
  const of = (name: string, also_at?: ReturnType<typeof use>[]) => ({
    ...sre!,
    handle: name.toLowerCase(),
    name,
    lanes: {
      cloud: { ...sre!.lanes["cloud"]!, observed: { exists: true, enabled: true }, also_at },
    },
  });
  answer.seats = [
    pm!,
    of("Ada"),
    of("Ben", [use("Wiki", false)]),
    of("Cy", [use("Mail", true), use("Wiki", false)]),
    of("Dan", [use("Mail", true), use("Wiki", true)]),
  ];
  vi.stubGlobal("fetch", () => Promise.resolve(engineJson(answer, 200)));
  expect(await accountsThere("cloud", false)).toEqual({
    made: true,
    who: ["Ada"],
    shared: [
      { who: ["Ben", "Cy"], at: ["Wiki"], unread: false },
      { who: ["Dan"], at: ["Mail", "Wiki"], unread: true },
    ],
  });
  answer.seats = [of("Ben", [use("Wiki", false)])];
  expect(await accountsThere("cloud", false)).toMatchObject({ made: true, who: [] });
});

test("a connection whose accounts are not Crewlet's is not read", () => {
  const asked = vi.fn();
  vi.stubGlobal("fetch", asked);
  expect(renderHook(() => useAccountsThere(undefined)).result.current).toBeUndefined();
  expect(asked).not.toHaveBeenCalled();
});
