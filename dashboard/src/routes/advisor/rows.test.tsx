/** What a finding's records open. */

import { expect, test } from "vitest";
import { githubHost, groupedHost } from "~/test/codeHost.ts";
import { recordLink } from "./rows.tsx";

const HOSTS = [githubHost(["acme"]), groupedHost(["acme"])];

// A CHANGE OPENS AT THE CODE HOST IT IS AT, whichever the company has, under the name its
// people write; one at a host the company does not have opens nothing.
//
// Mutation: read a change's address by one vendor's pattern, and the other's opens nothing.
test("a change is linked at any of the company's code hosts", () => {
  const change = (id: string) => recordLink({ kind: "change", id }, HOSTS);
  expect(change("https://github.com/acme/web/pull/42")).toEqual({
    href: "https://github.com/acme/web/pull/42",
    label: "acme/web#42",
    external: true,
  });
  expect(change("https://git.example.com/acme/apps/web/-/merge_requests/7")).toEqual({
    href: "https://git.example.com/acme/apps/web/-/merge_requests/7",
    label: "acme/apps/web!7",
    external: true,
  });
  expect(change("https://elsewhere.example.net/acme/web/pull/42")).toBeNull();
  expect(change("web!42")).toMatchObject({ label: "web!42" });
  expect(change("web!42")?.external).toBeUndefined();
});
