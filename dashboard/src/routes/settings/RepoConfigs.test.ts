/**
 * Settings › Access › Repository configs' search.
 */

import { expect, test } from "vitest";

import { trustMatches } from "./RepoConfigs.tsx";
import type { RepoConfigTrust } from "~/contract/repoConfig.ts";

const WEB: RepoConfigTrust = {
  id: "s.1",
  handle: "cto",
  version: 1,
  seat: "s",
  repo_key: "gitlet:0192f00e-0000-7000-8000-000000000001",
  harness: "antigravity-cli",
  digest: "3f2a9c1b7d04".padEnd(64, "0"),
  repo: "web",
  roots: [{ path: ".agents", files: 1, bytes: 40 }],
  reason: "Reviewed the lint hook",
  by: "cto",
  at: "2026-12-01T09:00:00Z",
};

// THE SEARCH FINDS A TRUST BY WHAT A ROW SHOWS: its seat's name or handle, the
// repository, the harness, the digest's head or the seat's reason, in any case.
// Mutation: leave the seat's name out, and this is red.
test("the search finds a trust by its seat, repository, harness, digest or reason", () => {
  for (const q of ["", "Chief", "CTO", "web", "ANTIGRAVITY", "3f2a9c", "lint hook"]) {
    expect(trustMatches(WEB, "Chief Technology Officer", q), q).toBe(true);
  }
  expect(trustMatches(WEB, "Chief Technology Officer", "api")).toBe(false);
});
