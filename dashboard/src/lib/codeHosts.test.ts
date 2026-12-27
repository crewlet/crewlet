/**
 * The company's code hosts: which page an address is, and where a written
 * reference opens.
 *
 * Its failure modes are the two directions of a guess. Too trusting, and a
 * link opens under an owner nobody at the company named, or a page is labelled
 * as a repository it is not. Too strict, and a module's own code host reads as
 * a stranger's.
 */

import { describe, expect, test } from "vitest";
import type { LinkForm, LinkHost } from "~/contract/integrations.ts";
import {
  codeHostOwners,
  codeHosts,
  drawnPage,
  pageAt,
  referenceTarget,
  repositoryTarget,
  type LinkedApp,
} from "./codeHosts.ts";

const GITHUB: LinkHost = { kind: "github", url: "https://github.com", owners: ["acme"] };
const GITLAB: LinkHost = { kind: "gitlab", url: "https://code.example.com/scm", owners: ["g"] };
const ONGITHUB: LinkedApp = { name: "GitHub", vendor: "github" };
const ONGITLAB: LinkedApp = { name: "GitLab", vendor: "gitlab" };

/** A module's code host whose people write its pages so, under its own address. */
function moduleHost(
  title: string,
  owners: string[],
  forms: readonly [path: string, shown: string][],
): LinkHost {
  const url = `https://${title.toLowerCase()}.example.com/code`;
  const at = ([path, shown]: readonly [string, string]): LinkForm => ({
    address: `${url}/${path}`,
    shown,
  });
  return {
    kind: "module",
    url,
    owners,
    app: { title, logo: `<svg id="${title}"/>`, forms: forms.map(at) },
  };
}

/** One with groups, a change written `!7`, and pages told from a repository by a word alone. */
const FORGE = moduleHost(
  "Forge",
  ["acme", "labs/web"],
  [
    ["{repository}/issues/{number}", "{repository}#{number}"],
    ["{repository}/changes/{number}", "{repository}!{number}"],
    ["{repository}/commits/{commit}", "{repository}@{commit}"],
    ["{repository}", "{repository}"],
  ],
);
const ONFORGE: LinkedApp = { name: "Forge", vendor: null, logo: '<svg id="Forge"/>' };

/** One with owners and names, whose people write a change as no other host's do. */
const DEPOT = moduleHost(
  "Depot",
  ["acme"],
  [
    ["{owner}/{name}/review/{number}", "{repository} review {number}"],
    ["{owner}/{name}", "{repository}"],
  ],
);
const ONDEPOT: LinkedApp = { name: "Depot", vendor: null, logo: '<svg id="Depot"/>' };

describe("which page an address is", () => {
  /** What a host draws an address as, and where that opens; null for none of its pages. */
  function drawn(host: LinkHost, address: string): string | null {
    const [at] = codeHosts([host]);
    const page = pageAt(at!, new URL(address));
    if (page === null) return null;
    const { label, href } = drawnPage(at!, page);
    return href === null ? label : `${label} at ${href.replace(host.url, "")}`;
  }

  test.each([
    ["acme/web/issues/7", "acme/web#7 at /acme/web/issues/7"],
    ["acme/web/changes/41", "acme/web!41 at /acme/web/changes/41"],
    // BELOW A CHANGE IT IS THAT CHANGE'S, and what was asked of the page is dropped.
    ["acme/web/changes/41/files?token=SECRET#line-3", "acme/web!41 at /acme/web/changes/41"],
    ["acme/ops/web/site/changes/41", "acme/ops/web/site!41 at /acme/ops/web/site/changes/41"],
    [
      "acme/web/commits/0B8105039F0b8105039f0b8105039f0b8105039f0b8105039f0b8105039f0b81",
      "acme/web@0B81050 at /acme/web/commits/0B8105039F0b8105039f0b8105039f0b8105039f0b8105039f0b8105039f0b81",
    ],
    ["acme/web", "acme/web at /acme/web"],
    ["acme/web.git", "acme/web at /acme/web"],
    ["acme/ops/web/", "acme/ops/web at /acme/ops/web"],
    // A FOLDER THAT IS NAMED LIKE A PAGE is a repository all the same.
    ["acme/web/changes", "acme/web/changes at /acme/web/changes"],
    ["acme/web/commits/tools", "acme/web/commits/tools at /acme/web/commits/tools"],
    // SOMEBODY ELSE'S is named and opens nowhere.
    ["stranger/web/changes/41", "stranger/web!41"],
    ["labs/api", "labs/api"],
    ["labs/web/api", "labs/web/api at /labs/web/api"],
    // ONE GROUP ALONE, a step up, a part that is two and a dash name nothing.
    ["acme", null],
    ["acme/%2E%2E/web", null],
    ["acme/a%2Fb", null],
    ["acme/web/-/changes/41", null],
    ["", null],
  ])("at a host with groups, %s", (path, want) => {
    expect(drawn(FORGE, `${FORGE.url}/${path}`)).toBe(want);
  });

  test.each([
    ["acme/web/review/7", "acme/web review 7 at /acme/web/review/7"],
    ["Acme/Web/REVIEW/7/diff", "Acme/Web review 7 at /Acme/Web/review/7"],
    ["acme/web", "acme/web at /acme/web"],
    ["acme/ops/web", null],
    ["acme/web/review", null],
    ["acme/web/review/0", null],
    ["acme/web/review/new", null],
  ])("at a host with owners and names, %s", (path, want) => {
    expect(drawn(DEPOT, `${DEPOT.url}/${path}`)).toBe(want);
  });

  test("an address is a host's by its host, port and path, never by what it holds", () => {
    for (const address of [
      "https://forge.example.com/acme/web",
      "https://forge.example.com/coded/acme/web",
      "https://forge.example.com:8443/code/acme/web",
      "https://forge.example.com.example.net/code/acme/web",
      "https://example.net/forge.example.com/code/acme/web",
    ]) {
      expect(drawn(FORGE, address), address).toBeNull();
    }
  });
});

describe("where a bare reference points", () => {
  // A HOST LINKS ONLY UNDER AN OWNER IT NAMES, and one that names none
  // vouches for no owner at all: closed, never open.
  //
  // Mutation: let a host with no owners take any owner and the first case
  // links.
  test("a host that names no owners, or not this one, links no reference", () => {
    const bare: LinkHost = { kind: "github", url: "https://github.com" };
    const unlinked = { app: ONGITHUB, href: null };
    expect(referenceTarget("acme/backend", "#", "14", [bare])).toEqual(unlinked);
    expect(referenceTarget("other/backend", "#", "14", [GITHUB])).toEqual(unlinked);
    // AN OWNER IS A WHOLE PART, or several: `labs/web` is not `labs/website`.
    const href = (path: string) => referenceTarget(path, "!", "7", [FORGE])?.href;
    expect(href("labs/website/api")).toBeNull();
    expect(href("acmes/web")).toBeNull();
    expect(href("Labs/Web/api")).toBe("https://forge.example.com/code/Labs/Web/api/changes/7");
  });

  test("one code host links it there, GitHub's issue address standing for a pull request too", () => {
    expect(referenceTarget("acme/backend", "#", "14", [GITHUB])).toEqual({
      app: ONGITHUB,
      href: "https://github.com/acme/backend/issues/14",
    });
    expect(referenceTarget("g/sub/app", "!", "7", [GITLAB])).toEqual({
      app: ONGITLAB,
      href: "https://code.example.com/scm/g/sub/app/-/merge_requests/7",
    });
    expect(referenceTarget("g/app", "@", "b5362d2", [GITLAB])?.href).toBe(
      "https://code.example.com/scm/g/app/-/commit/b5362d2",
    );
    expect(referenceTarget("acme/web", "#", "7", [FORGE])).toEqual({
      app: ONFORGE,
      href: "https://forge.example.com/code/acme/web/issues/7",
    });
  });

  test("with no code host, the spelling names the vendor and nothing links", () => {
    expect(referenceTarget("a/b", "#", "1", [])).toEqual({ app: ONGITHUB, href: null });
    expect(referenceTarget("a/b", "!", "1", [])).toEqual({ app: ONGITLAB, href: null });
    expect(referenceTarget("a/b", "@", "b5362d2", [])).toBeNull();
  });

  test("with several, it is the one whose owner it is, and one either could own stays text", () => {
    expect(referenceTarget("a/b", "#", "1", [GITHUB, GITLAB])).toBeNull();
    expect(referenceTarget("a/b", "@", "b5362d2", [GITHUB, GITLAB])).toBeNull();
    expect(referenceTarget("a/b", "!", "1", [GITHUB, GITLAB])?.app).toEqual(ONGITLAB);
    expect(referenceTarget("g/app", "#", "1", [GITHUB, GITLAB])?.app).toEqual(ONGITLAB);
    // BOTH HOLD ACME.
    expect(referenceTarget("acme/web", "#", "1", [GITHUB, FORGE])).toBeNull();
    expect(referenceTarget("labs/web/api", "#", "1", [GITHUB, FORGE])?.app).toEqual(ONFORGE);
  });

  // HOW A HOST'S PEOPLE WRITE A PAGE IS THE HOST'S: a sign that none of the
  // company's hosts use is words there, and no other vendor's.
  test("a sign the company's own host does not write is no reference to it", () => {
    expect(referenceTarget("acme/web", "#", "7", [DEPOT])).toBeNull();
    expect(referenceTarget("acme/web", "@", "b5362d2", [DEPOT])).toBeNull();
    expect(referenceTarget("acme/web", "#", "7", [DEPOT, GITHUB])?.app).toEqual(ONGITHUB);
  });

  test("a path the host can't have is words", () => {
    expect(referenceTarget("acme/ops/web", "#", "7", [GITHUB])).toBeNull();
    expect(referenceTarget("acme/ops/web", "#", "7", [FORGE])?.href).toBe(
      "https://forge.example.com/code/acme/ops/web/issues/7",
    );
    // DOTS ALONE ARE A STEP, which a browser would take.
    expect(referenceTarget("acme/..", "#", "7", [FORGE])?.href).toBeNull();
  });
});

describe("where a repository points", () => {
  test("a repository goes to its owner's code host, and nowhere when two hosts name the owner", () => {
    expect(repositoryTarget("Acme", "backend", [GITHUB])).toEqual({
      app: ONGITHUB,
      href: "https://github.com/Acme/backend",
    });
    expect(repositoryTarget("acme", "web", [DEPOT])).toEqual({
      app: ONDEPOT,
      href: "https://depot.example.com/code/acme/web",
    });
    expect(
      repositoryTarget("acme", "backend", [GITHUB, { ...GITLAB, owners: ["acme"] }]),
    ).toBeNull();
    expect(repositoryTarget("other", "backend", [GITHUB])).toBeNull();
  });

  test("the owners are every code host's, a module's among them, and no other app's", () => {
    const tracker: LinkHost = { kind: "jira", url: "https://j.example.com" };
    expect(codeHostOwners([GITHUB, tracker, FORGE])).toEqual(new Set(["acme", "labs/web"]));
    expect(codeHosts([tracker, { kind: "module", url: "https://x.example.com" }])).toEqual([]);
  });
});
