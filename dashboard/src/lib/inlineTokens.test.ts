/**
 * The inline tokens: what operator-facing prose names, read out of its words.
 *
 * Its failure modes are the two directions of a guess. Too eager, and an
 * issue number grows a swatch, a hashtag turns yellow, a hex word becomes a
 * commit and a key inside a URL becomes a second link. Too trusting, and a
 * link whose words say "github.com" is drawn as GitHub wherever it goes, or a
 * look-alike host earns a vendor's mark. Every case below is one of those.
 */

import { describe, expect, test } from "vitest";
import { CHANNEL_NAME_PATTERN } from "~/contract/chat.ts";
import { MAX_LOGIN, SEAT_HANDLE } from "~/contract/identity.ts";
import type { LinkHost } from "~/contract/integrations.ts";
import { LINEAR_BOUND, growth } from "../test/growth.ts";
import {
  codeColour,
  codeRoom,
  describeLink,
  inlineTokens,
  messageScope,
  NO_ROOMS,
  NO_SCOPE,
  type RoomSet,
} from "./inlineTokens.ts";
import { githubHost } from "~/test/codeHost.ts";

/** What a run's tokens are, as `kind:text`, read under `owners`. */
function said(text: string, owners: readonly string[] = []): string[] {
  return inlineTokens(text, new Set(owners)).map((t) => `${t.kind}:${t.text}`);
}

const GHE = githubHost(undefined, "https://github.example.com");
const FORGE: LinkHost = {
  url: "https://forge.example.com",
  owners: ["acme"],
  app: {
    title: "Acme Forge",
    logo: "<svg/>",
    forms: [
      {
        address: "https://forge.example.com/{repository}/issues/{number}",
        shown: "{repository}#{number}",
        change: false,
      },
      {
        address: "https://forge.example.com/{repository}/changes/{number}",
        shown: "{repository}!{number}",
        change: true,
      },
      { address: "https://forge.example.com/{repository}", shown: "{repository}", change: false },
    ],
  },
};
const TRACKER: LinkHost = {
  url: "https://tracker.example.com/acme/issue",
  app: {
    title: "Acme Tracker",
    logo: "<svg/>",
    forms: [
      { address: "https://tracker.example.com/acme/issue/{key}", shown: "{key}", change: false },
    ],
  },
};
/** A module's tracker whose items are at `/browse/<key>` under its own address. */
const browsed = (url: string): LinkHost => ({
  url,
  app: {
    title: "Acme Tracker",
    logo: "<svg/>",
    forms: [{ address: `${url}/browse/{key}`, shown: "{key}", change: false }],
  },
});

describe("colours", () => {
  test("a colour in prose has a digit and a letter, so an issue and a hashtag are words", () => {
    expect(said("Ship #ffe100 over #0b0b0f and #3a7.")).toEqual([
      "colour:#ffe100",
      "colour:#0b0b0f",
      "colour:#3a7",
    ]);
    expect(said("See #123, #456789, #facade, #bad and #beaded.")).toEqual([]);
  });

  test("a colour is six or three digits at word boundaries, never alpha and never inside a word", () => {
    expect(said("#ffe10080 #ffe1 x#ffe100 #ffe100x &#123a;")).toEqual([]);
  });

  test("a colour's swatch takes the six-digit lowercase form", () => {
    expect(inlineTokens("#3A7")).toMatchObject([{ kind: "colour", hex: "#33aa77" }]);
  });

  test("a code span that IS a colour is one whatever its digits, and one that holds more is code", () => {
    expect(codeColour("#fff")).toBe("#ffffff");
    expect(codeColour(" #DEBE42 ")).toBe("#debe42");
    expect(codeColour("rgb(255, 225, 0)")).toBe("#ffe100");
    expect(codeColour("rgb(255 225 0)")).toBe("#ffe100");
    expect(codeColour("rgb(256, 0, 0)")).toBeNull();
    expect(codeColour("color: #fff;")).toBeNull();
    expect(codeColour("ffe100")).toBeNull();
    expect(codeColour("#ffe10080")).toBeNull();
  });
});

describe("addresses", () => {
  test("a bare web address ends where the sentence takes over", () => {
    expect(
      said("Report: https://grafana.example.com/d/api-latency. Then (https://x.test/a_(b))."),
    ).toEqual([
      "address:https://grafana.example.com/d/api-latency",
      "address:https://x.test/a_(b)",
    ]);
  });

  test("an address swallows every key, colour and reference spelled inside it", () => {
    expect(said("https://github.com/acme/backend/pull/14#issuecomment-GP-66 #ffe100")).toEqual([
      "address:https://github.com/acme/backend/pull/14#issuecomment-GP-66",
      "colour:#ffe100",
    ]);
  });

  test("a scheme no browser should follow is not an address", () => {
    expect(said("javascript:alert(1) ftp://files.example.com/x")).toEqual([]);
  });
});

describe("references and commits", () => {
  test("a reference names an issue, a merge request or a commit by its path", () => {
    expect(said("PR acme/backend#14, group/sub/app!7 and acme/backend@7f3c2a91.")).toEqual([
      "reference:acme/backend#14",
      "reference:group/sub/app!7",
      "reference:acme/backend@7f3c2a91",
    ]);
  });

  test("a reference is never the tail of a path or an address", () => {
    expect(said("/srv/acme/backend#14 ./a/b#2 x@a/b#3")).toEqual([]);
  });

  test("a commit is a SHA the prose calls one, after a reference or the word commit", () => {
    expect(said("acme/backend#14 at b5362d2, then at head b5362d22aa")).toEqual([
      "reference:acme/backend#14",
      "commit:b5362d2",
      "commit:b5362d22aa",
    ]);
    expect(inlineTokens("acme/backend#14 at b5362d2")[1]).toMatchObject({
      after: { path: "acme/backend", sep: "#" },
    });
    expect(said("Fixed in commit 9fceb02d0ae598e95dc970b74767f19372d61af8.")).toEqual([
      "commit:9fceb02d0ae598e95dc970b74767f19372d61af8",
    ]);
  });

  test("a hex word with no reference before it is a word", () => {
    expect(said("deadbeef1 at 1234567 at abcdefa head b5362d2 at B5362D2")).toEqual([]);
    // All digits, or all letters, is a number or a word even after a reference.
    expect(said("a/b#1 at 1234567 at deadbee")).toEqual(["reference:a/b#1"]);
  });
});

describe("keys and mentions", () => {
  test("a key stands alone, and a slash between two keys delimits them", () => {
    expect(said("GP-66, GP-10/GP-11 and (GP-7).")).toEqual([
      "key:GP-66",
      "key:GP-10",
      "key:GP-11",
      "key:GP-7",
    ]);
    expect(said("GP-660x aGP-1 GP-1-b gp-1 GP-1_x")).toEqual([]);
  });

  test("a key inside a path is part of the path", () => {
    expect(said("worklet/GP-11 /worklet/GP-12 ./GP-13")).toEqual([]);
  });

  test("a mention is a handle after @, and an email address is never one", () => {
    expect(said("@morgan, ask @backend-engineer. ops@acme.example @Morgan")).toEqual([
      "mention:@morgan",
      "mention:@backend-engineer",
    ]);
  });

  // A MENTION IS EXACTLY A SEAT'S HANDLE, as the engine holds one
  // (`SEAT_HANDLE` and `MAX_LOGIN`, held to `iam.ValidSeatHandle`): a handle
  // the engine takes is never left as words, and nothing it refuses is drawn
  // as a seat.
  test("a mention is a handle by the engine's grammar and width", () => {
    const handle = new RegExp(SEAT_HANDLE);
    for (const name of HANDLES) {
      const engine = handle.test(name) && name.length <= MAX_LOGIN;
      expect(said(`ask @${name} now`), name).toEqual(engine ? [`mention:@${name}`] : []);
    }
  });
});

/** Names on both sides of the handle's and the room name's grammars and widths. */
const HANDLES = [
  "qa",
  "3d-artist",
  "a",
  "0",
  "vp-eng-",
  "sre_bot",
  "launch_v2",
  "x".repeat(MAX_LOGIN - 1),
  "x".repeat(MAX_LOGIN),
  "x".repeat(MAX_LOGIN + 1),
];

describe("what an address is", () => {
  test("a code host's pull request, issue, commit and repository read as their references", () => {
    expect(describeLink("https://github.com/acme/backend/pull/14/files", [])).toEqual({
      app: { name: "GitHub", vendor: "github" },
      label: "acme/backend#14",
      code: true,
      // ON NO HOST OF THE COMPANY'S, nothing is rebuilt.
      canonical: null,
      place: { path: "acme/backend", number: "14" },
    });
    expect(describeLink("https://github.com/acme/backend/commit/b5362d22aa", [])?.label).toBe(
      "acme/backend@b5362d2",
    );
    expect(describeLink("https://github.com/acme/backend", [])?.label).toBe("acme/backend");
  });

  // A MODULE'S CODE HOST IS READ AS ITS FILE SAYS, and drawn with its own name
  // and logo; any other page of the app is still the app's.
  test("a page of a module's code host reads as its module writes it", () => {
    const app = { name: "Acme Forge", vendor: null, logo: "<svg/>" };
    expect(
      describeLink("https://forge.example.com/acme/web/changes/41?tab=files", [FORGE]),
    ).toEqual({
      app,
      label: "acme/web!41",
      code: true,
      canonical: "https://forge.example.com/acme/web/changes/41",
      // `!41` is no `#41`: a bare number in the same message is not this one.
      place: { path: "acme/web", number: null },
    });
    expect(describeLink("https://forge.example.com/acme/web/issues/7", [FORGE])).toMatchObject({
      label: "acme/web#7",
      place: { path: "acme/web", number: "7" },
    });
    expect(describeLink("https://forge.example.com/dashboard", [FORGE])).toEqual({
      app,
      label: "forge.example.com/dashboard",
      code: false,
      canonical: null,
      place: null,
    });
    expect(describeLink("https://forge.example.com/acme/web/changes/41", [])?.app).toBeNull();
  });

  // AN ITEM OF ANOTHER WORKSPACE IS NOT THE COMPANY'S, and is never drawn as one.
  test("an item of a module's tracker reads as its key, and opens with nothing else it carried", () => {
    const app = { name: "Acme Tracker", vendor: null, logo: "<svg/>" };
    const item = {
      app,
      label: "ENG-42",
      code: true,
      canonical: "https://tracker.example.com/acme/issue/ENG-42",
      place: null,
    };
    for (const url of [
      "https://tracker.example.com/acme/issue/ENG-42",
      "https://tracker.example.com/acme/issue/ENG-42/sign-in-here?next=evil#x",
    ]) {
      expect(describeLink(url, [FORGE, TRACKER])).toEqual(item);
    }
    for (const url of [
      "https://tracker.example.com/other/issue/ENG-42",
      "https://tracker.example.com/acme/issue",
      "https://tracker.example.com/acme/issue/a%2Fb",
      "https://tracker.example.com/acme/issue/Sign%20in",
      `https://tracker.example.com/acme/issue/${"a".repeat(37)}`,
      "https://tracker.example.com.evil.net/acme/issue/ENG-42",
    ]) {
      expect(describeLink(url, [FORGE, TRACKER]), url).toMatchObject({
        canonical: null,
        code: false,
      });
    }
  });

  // THE LABEL IS WHAT THE ADDRESS IS REBUILT FROM, never the title a writer put behind it.
  test("a page of a module's wiki reads as its space and id, and one without a space as its id", () => {
    const shelf = (address: string, shown: string): LinkHost => ({
      url: "https://acme.shelf.example.com",
      app: { title: "Acme Shelf", logo: "<svg/>", forms: [{ address, shown, change: false }] },
    });
    const spaced = shelf(
      "https://acme.shelf.example.com/s/{space}/pages/{id}",
      "{space} page {id}",
    );
    for (const [space, id] of [
      ["ENG", "7"],
      ["~5b10ac8d", "7f0c"],
    ]) {
      const page = `https://acme.shelf.example.com/s/${space}/pages/${id}`;
      expect(describeLink(`${page}/Sign+in+here?next=evil`, [spaced])).toEqual({
        app: { name: "Acme Shelf", vendor: null, logo: "<svg/>" },
        label: `${space} page ${id}`,
        code: false,
        canonical: page,
        place: null,
      });
    }
    for (const url of [
      "https://acme.shelf.example.com/s/ENG",
      "https://acme.shelf.example.com/s/Sign%20in/pages/7",
      "https://acme.shelf.example.com/s/ENG/pages/Sign%20in",
      "https://other.shelf.example.com/s/ENG/pages/7",
    ]) {
      expect(describeLink(url, [spaced]), url).toMatchObject({ canonical: null });
    }
    const flat = shelf("https://acme.shelf.example.com/p/{id}", "page {id}");
    expect(describeLink("https://acme.shelf.example.com/p/7", [flat])).toMatchObject({
      label: "page 7",
      canonical: "https://acme.shelf.example.com/p/7",
    });
  });

  test("a self-hosted app is the company's only where its own hosts say so, path prefix and all", () => {
    expect(describeLink("https://github.example.com/a/b/pull/2", [])?.app).toBeNull();
    expect(describeLink("https://github.example.com/a/b/pull/2", [GHE])?.label).toBe("a/b#2");
    const own = [browsed("https://work.example.com/tracker")];
    expect(describeLink("https://work.example.com/tracker/browse/MOB-12", own)).toMatchObject({
      app: { name: "Acme Tracker" },
      label: "MOB-12",
    });
    expect(describeLink("https://work.example.com/other/browse/MOB-12", own)?.app).toBeNull();
  });

  // TWO APPS AT ONE HOST: the code at its root, and others under a path of it.
  test("an address below another app's on a code host's own host is no repository of it", () => {
    const tracker = {
      ...browsed("https://forge.example.com/jira"),
      url: "https://forge.example.com/jira/browse",
    };
    const app = { name: "Acme Tracker", vendor: null, logo: "<svg/>" };
    for (const hosts of [
      [FORGE, tracker],
      [tracker, FORGE],
    ]) {
      expect(describeLink("https://forge.example.com/jira/browse/ENG-42", hosts)?.label).toBe(
        "ENG-42",
      );
      // Its other pages begin with less than its items do.
      for (const path of ["jira/browse", "jira/projects/ENG", "jira/boards/issues/7"]) {
        const url = `https://forge.example.com/${path}`;
        expect(describeLink(url, hosts), path).toEqual({
          app,
          label: `forge.example.com/${path}`,
          code: false,
          canonical: null,
          place: null,
        });
        // SO A BARE NUMBER BESIDE IT is no issue of a repository `jira/projects`.
        expect(messageScope([`See ${url}`], hosts), path).toBe(NO_SCOPE);
      }
      // Everything else there is the code host's still, another's repository too.
      for (const [path, label] of [
        ["acme/web/issues/7", "acme/web#7"],
        ["other/web", "other/web"],
        ["jirafans/web", "jirafans/web"],
      ]) {
        expect(describeLink(`https://forge.example.com/${path}`, hosts), path).toMatchObject({
          app: { name: "Acme Forge" },
          label,
          code: true,
        });
      }
    }
  });

  test("a tracker inside one of the company's own groups takes its own addresses alone", () => {
    const inside: LinkHost = {
      url: "https://forge.example.com/acme/web/tickets",
      app: {
        ...TRACKER.app,
        forms: [
          {
            address: "https://forge.example.com/acme/web/tickets/{key}",
            shown: "{key}",
            change: false,
          },
        ],
      },
    };
    const said = (path: string, hosts = [FORGE, inside]) =>
      describeLink(`https://forge.example.com/${path}`, hosts);
    expect(said("acme/web/tickets/ENG-42")?.label).toBe("ENG-42");
    expect(said("acme/web/tickets")?.app?.name).toBe("Acme Tracker");
    expect(said("acme/web")?.label).toBe("acme/web");
    expect(said("acme/web/changes/41")?.label).toBe("acme/web!41");
    // A host that names no owners can't tell a folder from a group.
    const unnamed = { ...FORGE, owners: [] };
    expect(said("acme/app", [unnamed, inside])?.label).toBe("acme/app");
  });

  test("the deepest of the apps at one host has an address, whatever they keep", () => {
    const at = (root: string, title: string, form: string, owners?: string[]): LinkHost => ({
      url: `https://work.example.com${root}`,
      owners,
      app: {
        title,
        logo: "<svg/>",
        forms: [
          {
            address: `https://work.example.com${root}/${form}`,
            shown: form.replace("/", " "),
            change: false,
          },
        ],
      },
    });
    const hosts = [
      at("", "Wiki", "{space}/{id}"),
      at("", "Forge", "{repository}", ["acme"]),
      at("/git", "Second forge", "{repository}", ["acme"]),
      at("/desk/item", "Desk", "{key}"),
      at("/desk/shelf", "Shelf", "{id}"),
    ];
    for (const order of [hosts, hosts.toReversed()]) {
      const name = (path: string) =>
        describeLink(`https://work.example.com/${path}`, order)?.app?.name;
      expect(name("git/acme/web")).toBe("Second forge");
      expect(name("desk/item/ENG-42")).toBe("Desk");
      // No item of either, and both begin with `/desk`: the one it is below.
      expect(name("desk/item")).toBe("Desk");
      expect(name("desk/shelf")).toBe("Shelf");
      expect(name("ENG/7")).toBe("Wiki");
    }
  });

  test("Slack and Atlassian Cloud are theirs on their own domains", () => {
    expect(
      describeLink("https://acme.slack.com/archives/C07LQ2V4K/p1729950000123456", []),
    ).toMatchObject({
      app: { name: "Slack", vendor: "slack" },
      label: "Message in acme",
    });
    expect(describeLink("https://acme.slack.com/archives/C07LQ2V4K", [])?.label).toBe(
      "Channel in acme",
    );
    // A TENANT ANYBODY CAN REGISTER says its host after the label, and opens
    // nothing; the company's own site is its module's, whose labels stand
    // alone. A PAGE IS
    // LABELLED BY ITS SPACE AND ID, never by the title its address carries.
    expect(describeLink("https://acme.atlassian.net/browse/GP-1", [])).toMatchObject({
      app: { name: "Jira", vendor: "atlassian" },
      label: "GP-1 (acme.atlassian.net)",
      code: false,
      canonical: null,
    });
    expect(
      describeLink("https://acme.atlassian.net/wiki/spaces/D/pages/2/Sign+in+to+GitHub", [])?.label,
    ).toBe("D page 2 (acme.atlassian.net)");
    // THE WRITER'S SEGMENT BEFORE THE SPACE, and an id that is no number, are no page.
    for (const path of ["x/spaces/D/pages/2/T", "spaces/D/pages/abc/T", "spaces/.../pages/2/T"]) {
      const url = `https://acme.atlassian.net/wiki/${path}`;
      expect(describeLink(url, []), path).toMatchObject({
        app: { name: "Confluence", vendor: "atlassian" },
        label: `acme.atlassian.net/wiki/${path}`,
      });
    }
    const own = [browsed("https://acme.atlassian.net")];
    expect(describeLink("https://acme.atlassian.net/browse/GP-1", own)).toMatchObject({
      app: { name: "Acme Tracker" },
      label: "GP-1",
      canonical: "https://acme.atlassian.net/browse/GP-1",
    });
  });

  test("a segment that decodes to a slash, or that no code host allows, labels nothing", () => {
    // `a%2Fevil` decoded read as two segments, labelling another repository.
    const spoof = describeLink("https://github.com/a%2Fevil/b/pull/1", []);
    expect(spoof?.label).not.toContain("a/evil");
    expect(spoof).toMatchObject({ app: { name: "GitHub", vendor: "github" }, code: false });
    expect(describeLink("https://github.com/a/b/commit/not-a-sha", [])?.label).toBe(
      "github.com/a/b/commit/not-a-sha",
    );
    expect(describeLink("https://forge.example.com/g%2Fx/app/issues/3", [FORGE])?.code).toBe(false);
  });

  test("a look-alike host, a credential before the host and a host by another port are nobody's", () => {
    for (const raw of [
      "https://github.com.login.example.net/acme/backend/pull/14",
      "https://github.com@login.example.net/acme/backend/pull/14",
      "https://login.example.net/github.com/acme/backend/pull/14",
      "https://slack.com.example.net/archives/C1/p1",
      "https://notatlassian.net/browse/GP-1",
      "https://github.example.com:8443/a/b/pull/2",
    ]) {
      expect(describeLink(raw, [GHE])?.app, raw).toBeNull();
    }
  });

  test("an address is shown as its host and path, cut, and anything that is no web address is nothing", () => {
    expect(describeLink("https://grafana.example.com/d/api-latency?orgId=1", [])).toEqual({
      app: null,
      label: "grafana.example.com/d/api-latency",
      code: false,
      canonical: null,
      place: null,
    });
    expect(describeLink(`https://example.com/${"a".repeat(80)}`, [])?.label).toHaveLength(48);
    expect(describeLink("javascript:alert(1)", [])).toBeNull();
    expect(describeLink("#/worklet/GP-1", [])).toBeNull();
    expect(describeLink("mailto:ops@example.com", [])).toBeNull();
  });
});

describe("repositories", () => {
  const OWNERS = ["acme"];

  test("a bare owner/repo is a repository only under an owner the code hosts name", () => {
    expect(said("assigned to you in acme/backend.", OWNERS)).toEqual(["repository:acme/backend"]);
    expect(said("Acme/Backend", OWNERS)).toEqual(["repository:Acme/Backend"]);
    expect(said("assigned to you in acme/backend.")).toEqual([]);
  });

  test.each(["and/or", "src/app", "client/server", "2024/10", "1/2", "UI/UX"])(
    "%s is words: no company works under its first part",
    (text) => {
      expect(said(`read ${text} here`, OWNERS)).toEqual([]);
    },
  );

  test.each([
    "acme/backend/src",
    "/acme/backend",
    "./acme/backend",
    "~acme/backend",
    "acme/backend.py",
    "x.acme/backend",
    "https://example.com/acme/backend",
  ])("%s is a path or an address, not a repository", (text) => {
    expect(said(text, OWNERS).filter((t) => t.startsWith("repository:"))).toEqual([]);
  });

  test("a reference is a reference, not a repository and a number", () => {
    expect(said("acme/backend#11", OWNERS)).toEqual(["reference:acme/backend#11"]);
  });
});

describe("bare numbers", () => {
  const GH = [githubHost(["acme"])];
  /** A run's references as `path#id` for its text, read in a message of `texts`. */
  const placed = (text: string, texts: readonly string[] = [text]) =>
    inlineTokens(text, new Set(["acme"]), messageScope(texts, GH)).flatMap((t) =>
      t.kind === "reference" ? [`${t.text}=${t.path}${t.sep}${t.id}`] : [],
    );

  test.each([
    ["#7 in acme/frontend", "#7 in acme/frontend=acme/frontend#7"],
    ["#7 of acme/frontend.", "#7 of acme/frontend=acme/frontend#7"],
    ["acme/frontend PR #7", "acme/frontend PR #7=acme/frontend#7"],
    ["acme/frontend pull request #7", "acme/frontend pull request #7=acme/frontend#7"],
    ["acme/frontend issue #7", "acme/frontend issue #7=acme/frontend#7"],
    ["platform/api MR #7", "platform/api MR #7=platform/api!7"],
    ["other/widget #7", "other/widget #7=other/widget#7"],
  ])("the sentence binds %s", (text, want) => {
    expect(placed(text)).toEqual([want]);
  });

  test("the same number in full elsewhere in the message places it, and nothing else does", () => {
    const texts = ["Review on acme/backend#11 and acme/web#3.", "Then #11, not #3x or #4."];
    expect(placed(texts[1]!, texts)).toEqual(["#11=acme/backend#11"]);
  });

  test("a number under two repositories is a word", () => {
    const texts = ["acme/backend#11 and acme/web#11.", "Then #11."];
    expect(placed(texts[1]!, texts)).toEqual([]);
  });

  test("the message's one repository places a number, from an address too", () => {
    expect(placed("in acme/backend; start after #11")).toContain("#11=acme/backend#11");
    const texts = ["See https://github.com/acme/backend/pull/11/files.", "Then #12."];
    expect(placed(texts[1]!, texts)).toEqual(["#12=acme/backend#12"]);
  });

  test.each([
    "#011",
    "&#11;",
    "C#11",
    "a#11",
    "x/#11",
    "#11a",
    "#11-b",
    "#1.5",
    "https://example.com/#11",
    "/issues/#11",
  ])("%s is no bare number", (text) => {
    expect(placed(text, [text, "acme/backend"])).toEqual([]);
  });

  test("with nothing to place it, a number is a word", () => {
    expect(placed("Our #1 priority is #11.")).toEqual([]);
  });

  // THE CHOSEN TRADE-OFF, held so changing it is a decision: in a message that
  // names one repository, a rank and a heading's number are its issues too,
  // as GitHub's own autolinking reads them there.
  test("in a message naming one repository, a rank and a heading's number are placed too", () => {
    const texts = ["Assigned in acme/backend.", "Our #1 priority.", "#2 heading"];
    expect(placed(texts[1]!, texts)).toEqual(["#1=acme/backend#1"]);
    expect(placed(texts[2]!, texts)).toEqual(["#2=acme/backend#2"]);
  });
});

describe("rooms", () => {
  // THE COMPANY'S ROOMS, as the frame reads them: every one a name prose may
  // spell as a colour or an issue's number.
  const ROOMS = new Set(["e2e", "2fa", "b2b", "2026", "launch", "e2e-tests"]);
  const GH = [githubHost(["acme"])];
  /** A run's tokens as `kind:text`, read against `rooms` in a message of `texts`. */
  const read = (text: string, rooms: RoomSet = ROOMS, texts: readonly string[] = [text]) =>
    inlineTokens(text, new Set(["acme"]), messageScope(texts, GH), rooms).map(
      (t) => `${t.kind}:${t.text}`,
    );

  test("a room the reader may read is a room, where its name is spelled as a colour", () => {
    expect(read("#e2e has 4 unread messages and #2fa has 2.")).toEqual(["room:#e2e", "room:#2fa"]);
    expect(read("Shall I post the notes in #b2b?")).toEqual(["room:#b2b"]);
    // AND AS WORDS BY THEIR SHAPE WHERE THE READER HAS NO SUCH ROOM.
    expect(read("#e2e has 4 unread messages and #2fa has 2.", NO_ROOMS)).toEqual([
      "colour:#e2e",
      "colour:#2fa",
    ]);
  });

  test("a room spelled as an issue's number is the room, and a number the sentence binds is not", () => {
    const text = "Fixed in acme/backend#12, and I told #2026 about it.";
    expect(read(text)).toEqual(["reference:acme/backend#12", "room:#2026"]);
    expect(read(text, NO_ROOMS)).toEqual(["reference:acme/backend#12", "reference:#2026"]);
    // THE SENTENCE SAYS WHAT IT IS: a number bound to a repository is longer
    // than the room's name at the same place, and wins it.
    expect(read("See #2026 in acme/frontend.")).toEqual(["reference:#2026 in acme/frontend"]);
  });

  test("a room is a whole name, in any case, at a colour's boundaries", () => {
    expect(read("Ask #Launch, then #E2E.")).toEqual(["room:#Launch", "room:#E2E"]);
    expect(inlineTokens("#Launch", undefined, NO_SCOPE, ROOMS)).toMatchObject([
      { kind: "room", name: "launch" },
    ]);
    // A LONGER NAME IS ANOTHER ROOM, or none: never its first part.
    expect(read("#e2e-tests and #e2e-nightly")).toEqual(["room:#e2e-tests"]);
    expect(read("#launchpad, x#launch, &#launch, /#launch, ##launch")).toEqual([]);
    expect(read("in https://x.test/#launch")).toEqual(["address:https://x.test/#launch"]);
  });

  // A ROOM IS EXACTLY A ROOM'S NAME, as the engine holds one
  // (`CHANNEL_NAME_PATTERN`, held to `chatlet.ValidName`), in prose and in a
  // code span alike.
  test("a room is a name by the engine's grammar and width", () => {
    const room = new RegExp(CHANNEL_NAME_PATTERN);
    for (const name of HANDLES) {
      const engine = room.test(name);
      expect(read(`in #${name} now`, new Set([name])), name).toEqual(
        engine ? [`room:#${name}`] : [],
      );
      expect(codeRoom(`#${name}`, new Set([name])), name).toBe(engine);
    }
  });

  test("a code span holding just a room's name is code, and anything else is not a room", () => {
    expect(codeRoom("#e2e", ROOMS)).toBe(true);
    expect(codeRoom(" #E2E ", ROOMS)).toBe(true);
    expect(codeRoom("#e2e x", ROOMS)).toBe(false);
    expect(codeRoom("#fff", ROOMS)).toBe(false);
    expect(codeRoom("#e2e", NO_ROOMS)).toBe(false);
  });
});

describe("cost", () => {
  // EVERY PATTERN IS LINEAR IN ITS RUN: a comment an agent wrote is rendered by
  // every reader, so a run that costs seconds freezes everybody.
  //
  // GROWTH, TIMED WITH ROOM TO SPARE (`test/growth.ts`): a call over a run
  // thirty-two times longer must take under 181 times as long, where a linear
  // pass takes about thirty-two and a quadratic one about a thousand. And it
  // must take more than four times as long, so a case that measured nothing
  // passes nothing.
  //
  // Mutation: count the brackets again per character trimmed, look every
  // reference up again for each commit, bring back a lazy run between a bound
  // number's repository and its number, or scan the text before every bound
  // number, and its case exceeds the bound.
  const OWNERS = new Set(["a", "gp"]);
  const holdsLinear = (ratio: number) => {
    expect(ratio, "the larger run took no longer, so this measured nothing").toBeGreaterThan(4);
    expect(ratio).toBeLessThan(LINEAR_BOUND);
  };

  // EACH CASE'S BASE RUN IS 1,000 characters, or more where a regression's
  // linear term would hide its quadratic one at that size. Looking every
  // reference up again for each commit read 121 to 137 at 1,000, under the
  // bound, and 471 to 780 at 8,000, while the linear pass reads 34 there.
  test.each<[string, (n: number) => string, number?]>([
    ["an address closed by brackets", (n) => `https://x.test/${")".repeat(n)}`],
    ["a word of brackets and a letter", (n) => `${")".repeat(n)}a`],
    ["slashes", (n) => `${"a/".repeat(n / 2)}b`],
    ["stops", (n) => "a.".repeat(n / 2)],
    ["numbers", (n) => "#1".repeat(n / 2)],
    ["keys between slashes", (n) => "GP-1/".repeat(n / 5)],
    ["handles", (n) => "@a".repeat(n / 2)],
    ["the word commit", (n) => "commit ".repeat(n / 7)],
    ["commits after references", (n) => "a/b#1 commit abcdef1 ".repeat(n / 21), 8_000],
    ["bound numbers", (n) => "#1 in a/b ".repeat(n / 10)],
    ["repositories before a number", (n) => "a/b PR ".repeat(n / 7)],
    ["repositories and numbers", (n) => "a/b #1 ".repeat(n / 7)],
  ])("%s read in linear time", (_, text, n = 1_000) => {
    holdsLinear(
      growth((size) => {
        const run = text(size);
        return () => inlineTokens(run, OWNERS);
      }, n),
    );
  });

  // A CODE SPAN IS AN AGENT'S TOO: `rgb(1`, a run of spaces and a letter.
  test("a colour's channels between runs of spaces read in linear time", () => {
    holdsLinear(
      growth((n) => {
        const code = `rgb(1${" ".repeat(n)}x`;
        return () => codeColour(code);
      }, 1_000),
    );
  });

  // A CONFIGURED HOST'S BASE, a run of slashes before its last part, read with
  // an address under it: the run is then read on both sides, so it, and not
  // a call's fixed work, is what grows. Beside an address elsewhere, a runner
  // with a fast URL parser read the base's growth under the 4x floor.
  test("a configured host's base path of slashes reads in linear time", () => {
    const base = (n: number) => `https://x.test${"/".repeat(n)}a`;
    const under = (n: number) => `${base(n)}/browse/GP-1`;
    const hosts = (n: number): LinkHost[] => [browsed(base(n))];
    expect(describeLink(under(1_000), hosts(1_000))?.label).toBe("GP-1");
    holdsLinear(
      growth((n) => {
        const address = under(n);
        const configured = hosts(n);
        return () => describeLink(address, configured);
      }, 1_000),
    );
  });

  // A RUN OF ROOMS, and of `#name`s longer than any room's, by growth like
  // every case here, never by the wall clock, which a loaded machine moves.
  // Both take 8,000 characters, where each regression reads about three times
  // the bound or more: settling each token against every one chosen read rooms
  // at 500 to 625 in sixteen runs of seventeen (and 328 under a load of 43 on
  // twelve cores), and lower-casing the rest of the run at each `#` read rooms
  // at 691 to 924 and names at 592 to 676. At 4,000 the settling read rooms at
  // 348 to 410, under twice the bound (the least `test/growth.ts` asks of a
  // base) in four runs of eleven, and lower-casing read names at 435 to 446.
  // The linear pass reads 28 to 35 for names and 24 to 61 for rooms, whose
  // tokens, one every five characters, outgrow V8's young generation over the
  // larger run and so cost more a character.
  test.each<[string, (n: number) => string]>([
    ["rooms", (n) => "#e2e ".repeat(n / 5)],
    ["names past a room's longest", (n) => `#${"a".repeat(80)} `.repeat(n / 82)],
  ])("%s read in linear time", (_, text) => {
    const rooms = new Set(["e2e", "a".repeat(64)]);
    holdsLinear(
      growth((size) => {
        const run = text(size);
        return () => inlineTokens(run, OWNERS, NO_SCOPE, rooms);
      }, 8_000),
    );
  });
});
