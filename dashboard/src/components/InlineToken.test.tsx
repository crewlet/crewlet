/**
 * Inline tokens as every Markdown surface draws them: a swatch beside a
 * colour, a vendor's mark beside a link to that vendor, a repository linked
 * to its code host, a key with the task glyph and a handle as its words,
 * each linked to what it names.
 *
 * What a token becomes is decided by the company's own records, never by the
 * words: a link labelled "github.com" that goes elsewhere carries no GitHub
 * mark, a key whose project the company does not have is a word, a reference
 * links only to a code host the company configured, and nothing in a model's
 * prose or inside a control becomes a link at all.
 */

import { cleanup, render } from "@testing-library/react";
import { afterEach, describe, expect, test } from "vitest";
import type { ReactNode } from "react";
import { FrameReadings } from "~/app/Shell.tsx";
import { AddressLink, TokenScope } from "~/components/InlineToken.tsx";
import {
  CHAT_WORDS,
  CHECKED_WORDS,
  MODEL_WORDS,
  renderMarkdown,
  renderTokens,
  type RenderOptions,
} from "~/lib/markdown.ts";
import { chatHost, githubHost, markIn } from "~/test/codeHost.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { InertWebSocket } from "~/test/client.tsx";
import { withDerived } from "~/test/org.ts";
import { settled } from "~/test/settle.ts";
import type { LinkHost } from "~/contract/integrations.ts";

afterEach(cleanup);

const ORG = {
  name: "Acme",
  timezone: "UTC",
  roles: [
    { name: "Morgan", handle: "morgan", kind: "human" },
    { name: "Backend Engineer", handle: "backend-engineer", kind: "agent" },
  ],
  units: [],
};

const VIEWER = {
  login: "U0MILES",
  grants: ["worklet", "doclet"],
  handle: "morgan",
  owner: "morgan",
  name: "Morgan",
  kind: "human",
  acts: [],
};

/** A module's code host whose people write an issue as GitHub's do. */
const numbered = (owners?: string[]): LinkHost => ({
  url: "https://tickets.example.com",
  owners,
  app: {
    title: "Acme Tickets",
    logo: "<svg/>",
    forms: [
      {
        address: "https://tickets.example.com/{repository}/issues/{number}",
        shown: "{repository}#{number}",
        change: false,
      },
    ],
  },
});

/** Drawn as the frame draws it: inside the client and the frame's readings. */
async function draw(
  node: ReactNode,
  {
    hosts = [] as LinkHost[],
    projects = ["GP"],
    viewer = VIEWER as Record<string, unknown>,
    rooms = [] as { id: string; name: string; kind: string }[],
    frames = [] as Record<string, unknown>[],
    asked = [] as string[],
    services = undefined as Record<string, string> | undefined,
    artifacts = {} as Record<string, { kind: string; title: string }>,
  } = {},
) {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  const store = new Store();
  store.applyOrg(withDerived(services ? { ...ORG, services } : ORG) as never);
  for (const frame of frames) store.applyChatChange(frame as never);
  const socket = new LiveSocket(store);
  const answers: Record<string, unknown> = {
    viewer,
    // The frame's own readings, answered empty.
    inbox: { handle: "morgan", notices: [], sources: [], unread: 0, primary: 0, complete: true },
    link_hosts: { hosts },
    work_projects: {
      projects: projects.map((key) => ({ key, name: key })),
      total: projects.length,
    },
    chat_room_names: {
      read_level: "stale",
      complete: true,
      position: { stream: "CREWLET_CHAT_LOG", generation: 1, seq: 4 },
      rooms,
    },
  };
  socket.query = ((what: string, params?: Record<string, unknown>) => {
    asked.push(what);
    if (what === "artifact") {
      const found = artifacts[String(params?.["id"])];
      return found ? Promise.resolve(found) : Promise.reject(new Error("not_found"));
    }
    return Promise.resolve(answers[what] ?? {});
  }) as typeof socket.query;
  const view = render(
    <ClientContext.Provider value={{ store, socket }}>
      <FrameReadings>
        <div>{node}</div>
      </FrameReadings>
    </ClientContext.Provider>,
  );
  // EVERY READING THE FRAME ASKED HAS LANDED, and every one its answers
  // asked in turn: what a token becomes is decided by them, and a case
  // that says a reading was never asked says it once none can be.
  await settled(() => asked.length);
  return view.container;
}

const md = (source: string, options: RenderOptions = {}) => renderMarkdown(source, options);

/** GitHub with the company's organization, as `link_hosts` answers it. */
const ACME = [githubHost(["acme"])];

/** The colour a swatch is drawn in, or null. */
function swatch(el: Element | null): string | null {
  const chip = el?.querySelector<HTMLElement>(".crewlet-color-chip");
  return chip?.style.getPropertyValue("--crewlet-color-chip-value") || null;
}

describe("colours", () => {
  test("a colour in prose and a code span that is one colour are drawn with a swatch of it", async () => {
    const el = await draw(md("Ship #ffe100 over `#0B0B0F`, not `color: #fff;` or #123."));
    const chips = [...el.querySelectorAll<HTMLElement>(".crewlet-color-chip")].map((c) =>
      c.style.getPropertyValue("--crewlet-color-chip-value"),
    );
    expect(chips).toEqual(["#ffe100", "#0b0b0f"]);
    // THE WORDS STAY: the value is read, never a colour alone.
    expect(el.textContent).toContain("#ffe100");
    expect(el.textContent).toContain("#0B0B0F");
    // The chip is decoration; the value beside it is what is read.
    expect(el.querySelector(".crewlet-color-chip")?.getAttribute("aria-hidden")).toBe("true");
  });
});

describe("addresses and links", () => {
  test("a bare address carries its app's mark, says the reference it is and links where it goes", async () => {
    const el = await draw(md("See https://github.com/acme/backend/pull/14 now."), { hosts: ACME });
    const link = el.querySelector("a")!;
    expect(link.getAttribute("href")).toBe("https://github.com/acme/backend/pull/14");
    expect(link.getAttribute("rel")).toBe("noopener noreferrer");
    // ITS NAME IS ITS WORDS, the app read before them and the tab after:
    // no aria-label replaces what a voice user sees (WCAG 2.5.3).
    expect(link.getAttribute("aria-label")).toBeNull();
    expect(link.textContent).toBe("GitHub: acme/backend#14 (opens in a new tab)");
    expect(link.getAttribute("title")).toBe("https://github.com/acme/backend/pull/14");
    expect(markIn(link)).toBe("logo");
    expect(el.textContent).toContain("acme/backend#14");
  });

  test("a labelled link carries the mark of where it goes, never of what its words say", async () => {
    const el = await draw(
      md(
        "[github.com/acme/backend](https://login.example.net/github) and [the spec](https://github.com/acme/web/pull/31)",
      ),
      { hosts: ACME },
    );
    const [spoof, real] = [...el.querySelectorAll("a")];
    expect(spoof!.getAttribute("href")).toBe("https://login.example.net/github");
    expect(markIn(spoof!)).toBeNull();
    expect(markIn(real!)).toBe("logo");
    expect(real!.textContent).toContain("the spec");
  });

  // A LONG ADDRESS BREAKS INSIDE ITS BOX: its mark and host are the run that
  // never parts, and the path wraps where the line ends. Drawn as one token it
  // ran past a pane's edge and widened whole lists. Mutation: drop `wrap` and
  // both expectations go red.
  test("a long address wraps after its host rather than running past the line", async () => {
    const address =
      "https://help.example.com/articles/a-long-path-that-would-run-past-a-narrow-column-of-text";
    const el = await draw(<AddressLink address={address} links="own" />);
    const ref = el.querySelector(".crewlet-inline-ref")!;
    expect(ref.classList.contains("crewlet-inline-ref--wrap")).toBe(true);
    expect(ref.querySelector(".crewlet-inline-ref__head")!.textContent).toBe(
      "https://help.example.com",
    );
    expect(ref.textContent).toContain(address);
  });

  test("a look-alike host earns no app's mark", async () => {
    const el = await draw(md("https://github.com.login.example.net/acme/backend/pull/14"), {
      hosts: ACME,
    });
    expect(markIn(el)).toBeNull();
    expect(el.textContent).toContain("github.com.login.example.net");
  });

  // A LABEL IS NEVER READ AS A TOKEN: only where a link goes says what it is.
  // Mutation: tokenise a label again and each case draws GitHub's mark on a
  // link to another host.
  test.each([
    ["an address", "[https://github.com/acme/backend/pull/14](https://evil.example.net/x)"],
    ["a reference", "[acme/backend#14](https://evil.example.net/x)"],
    ["a repository", "[acme/backend](https://evil.example.net/x)"],
  ])("a label that spells %s draws no mark on a link that goes elsewhere", async (_, source) => {
    for (const options of [{}, MODEL_WORDS, CHECKED_WORDS]) {
      const el = await draw(md(source, options), { hosts: ACME });
      expect(markIn(el)).toBeNull();
      expect(el.textContent).not.toContain("GitHub");
      // THE WORDS AS WRITTEN, never the reference a token would have said.
      expect(el.textContent).toContain(source.slice(1, source.indexOf("]")));
      cleanup();
    }
  });

  test("an address at an app nobody connected is its host and path, and no reference", async () => {
    const el = await draw(
      md("https://evil.atlassian.net/browse/GP-1 and https://github.com/acme/backend/pull/14"),
    );
    expect(el.textContent).toContain("evil.atlassian.net/browse/GP-1");
    expect(el.textContent).toContain("github.com/acme/backend/pull/14");
    expect(el.textContent).not.toContain("#14");
    expect(markIn(el)).toBeNull();
  });

  test("an autolink is an address like a bare one", async () => {
    const el = await draw(md("<https://github.com/acme/backend/pull/14>"), { hosts: ACME });
    expect(markIn(el)).toBe("logo");
    expect(el.querySelector("a")?.getAttribute("href")).toBe(
      "https://github.com/acme/backend/pull/14",
    );
  });
});

describe("references, keys and seats", () => {
  test("a bare reference links to the company's code host, and its commit after it too", async () => {
    const el = await draw(md("PR acme/backend#14 at b5362d2."), { hosts: ACME });
    const hrefs = [...el.querySelectorAll("a")].map((a) => a.getAttribute("href"));
    expect(hrefs).toEqual([
      "https://github.com/acme/backend/issues/14",
      "https://github.com/acme/backend/commit/b5362d2",
    ]);
  });

  test("with no code host a reference is words, linked nowhere", async () => {
    const el = await draw(md("PR acme/backend#14."), { hosts: [] });
    expect(el.querySelector("a")).toBeNull();
    expect(markIn(el)).toBeNull();
    expect(el.textContent).toContain("PR acme/backend#14.");
  });

  test("a bare repository under one of the company's owners links to its code host", async () => {
    const el = await draw(md("Assigned to you in acme/backend, and/or src/app or 2024/10."), {
      hosts: ACME,
    });
    const links = [...el.querySelectorAll("a")];
    expect(links.map((a) => a.getAttribute("href"))).toEqual(["https://github.com/acme/backend"]);
    expect(markIn(links[0]!)).toBe("logo");
    expect(el.textContent).toContain("and/or src/app or 2024/10");
  });

  test("a repository quoted in code is code", async () => {
    const el = await draw(md("Clone `acme/backend` first."), { hosts: ACME });
    expect(el.querySelector("a")).toBeNull();
    expect(markIn(el)).toBeNull();
  });

  test("with no owners a bare owner/repo is words", async () => {
    const el = await draw(md("Assigned to you in acme/backend."));
    expect(el.querySelector("a")).toBeNull();
    expect(markIn(el)).toBeNull();
  });

  test("with two code hosts a reference goes to the host whose owners hold it", async () => {
    const el = await draw(md("PR acme/backend#14 and platform/api#3."), {
      hosts: [githubHost(["acme"]), numbered(["platform"])],
    });
    expect([...el.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual([
      "https://github.com/acme/backend/issues/14",
      "https://tickets.example.com/platform/api/issues/3",
    ]);
  });

  test("with two code hosts a reference either could own is words", async () => {
    const el = await draw(md("PR acme/backend#14."), {
      hosts: [githubHost(), numbered()],
    });
    expect(el.querySelector("a")).toBeNull();
    expect(markIn(el)).toBeNull();
  });

  test("a key links to its work item with the task glyph only when its project is the company's", async () => {
    const el = await draw(md("GP-66 follows ISO-8601 and UTF-8."));
    const links = [...el.querySelectorAll("a")];
    expect(links.map((a) => a.getAttribute("href"))).toEqual(["#/worklet/GP-66"]);
    expect(links[0]!.querySelector(".crewlet-inline-ref__mark svg")).not.toBeNull();
    expect(links[0]!.textContent).toBe("Task: GP-66");
    expect(el.textContent).toContain("ISO-8601 and UTF-8");
  });

  test("a handle links to its seat as its words alone, and a handle the chart lacks is words", async () => {
    const el = await draw(md("@backend-engineer asked @nobody."));
    const links = [...el.querySelectorAll("a")];
    expect(links).toHaveLength(1);
    expect(links[0]!.getAttribute("href")).toBe("#/company/org/seats/backend-engineer");
    expect(links[0]!.getAttribute("title")).toBe("Backend Engineer");
    // NO FACE and nothing said before it.
    expect(links[0]!.querySelector(".crewlet-inline-ref__mark")).toBeNull();
    expect(links[0]!.textContent).toBe("@backend-engineer");
    expect(el.textContent).toContain("@nobody");
  });
});

describe("where nothing may be a link", () => {
  test("words inside a control carry their marks and swatches and never a link", async () => {
    const el = await draw(
      <button type="button">{renderTokens("Ship #ffe100 for acme/backend#14")}</button>,
      { hosts: ACME },
    );
    expect(el.querySelector("a")).toBeNull();
    expect(swatch(el)).toBe("#ffe100");
    expect(markIn(el)).toBe("logo");
  });

  test("a link's own label never holds a second link", async () => {
    const el = await draw(md("[see GP-66 and https://example.com/a](https://example.com/oncall)"));
    expect(el.querySelectorAll("a")).toHaveLength(1);
  });
});

describe("reading order", () => {
  test("a caller's prose reads first, and a token is read only in the words it left", async () => {
    const seen: string[] = [];
    const el = await draw(
      md("GP-66 then GP-66", {
        prose: (text, key) => {
          seen.push(text);
          const at = text.indexOf("GP-66");
          return at < 0
            ? text
            : [
                text.slice(0, at),
                <b key={key} data-chip="">
                  GP-66
                </b>,
                text.slice(at + 5),
              ];
        },
      }),
    );
    expect(seen).toEqual(["GP-66 then GP-66"]);
    expect(el.querySelector("[data-chip]")?.textContent).toBe("GP-66");
    // The second is the key's link, read in what the chip left.
    expect([...el.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual([
      "#/worklet/GP-66",
    ]);
  });

  test("a search's marks fall in the words around a token, never inside it", async () => {
    const el = await draw(md("backend ships acme/backend#14", { highlight: ["backend"] }));
    const marks = [...el.querySelectorAll("mark")].map((m) => m.textContent);
    expect(marks).toEqual(["backend"]);
  });
});

// LINKS IN WORDS AN AGENT OR A MODEL WROTE: the assistant's answers and a
// turn's prompts and transcript read `checked` (MODEL_WORDS), and so do the Inbox and an executor's question
// (CHECKED_WORDS), and the two are one rule. A link is live only where the
// dashboard built it, from checked parts, to the company's own place; any
// other address is its words, readable and copyable, and no control.
describe.each([
  ["a model's words", MODEL_WORDS],
  ["the Inbox", CHECKED_WORDS],
])("checked links, in %s", (_, options) => {
  const COMPANY: LinkHost[] = [
    githubHost(["acme"]),
    {
      url: "https://acme.atlassian.net",
      app: {
        title: "Acme Tracker",
        logo: "<svg/>",
        forms: [
          { address: "https://acme.atlassian.net/browse/{key}", shown: "{key}", change: false },
        ],
      },
    },
  ];
  const hrefs = (el: Element) => [...el.querySelectorAll("a")].map((a) => a.getAttribute("href"));

  test("a key, a handle, a reference and a repository link where they name", async () => {
    const el = await draw(
      md("GP-66 for @backend-engineer: acme/backend#14 in acme/web.", options),
      { hosts: COMPANY },
    );
    expect(hrefs(el)).toEqual([
      "#/worklet/GP-66",
      "#/company/org/seats/backend-engineer",
      "https://github.com/acme/backend/issues/14",
      "https://github.com/acme/web",
    ]);
  });

  // ONE TREATMENT FOR AN ADDRESS THAT OPENS NOTHING, bare or under a label.
  // Mutation: draw the labelled one's host in the link ink again and the two
  // disagree, one of them half-looking like a link.
  test("an inert address is drawn the same way bare and under a label, and neither is a link", async () => {
    const el = await draw(
      md("See https://evil.example/bare and [the notes](https://evil.example/notes).", options),
      { hosts: COMPANY },
    );
    expect(hrefs(el)).toEqual([]);
    // EACH ADDRESS WITH ITS MARK: the bare one as written, the labelled one's after its words.
    const addresses = [...el.querySelectorAll("[title^='https://evil.example/']")].filter(
      (node) => node.querySelector("svg") !== null,
    );
    expect(addresses.map((node) => node.textContent)).toEqual([
      "https://evil.example/bare",
      "evil.example/notes",
    ]);
    expect(new Set(addresses.map((node) => node.className)).size).toBe(1);
    expect(el.textContent).toContain("the notes (evil.example/notes)");
  });

  test("an address on a host the company configured opens as rebuilt, with nothing it carried", async () => {
    const el = await draw(
      md(
        "https://github.com/acme/backend/pull/14?ref=x#discussion_r1 and " +
          "[the task](https://acme.atlassian.net/browse/GP-1?atl=1)",
        options,
      ),
      { hosts: COMPANY },
    );
    expect(hrefs(el)).toEqual([
      "https://github.com/acme/backend/pull/14",
      "https://acme.atlassian.net/browse/GP-1",
    ]);
  });

  test("a wiki page's own canonical address opens where links are checked", async () => {
    const el = await draw(
      md("See https://acme.atlassian.net/wiki/spaces/ENG/pages/123.", options),
      {
        hosts: [
          {
            url: "https://acme.atlassian.net",
            app: {
              title: "Acme Wiki",
              logo: "<svg/>",
              forms: [
                {
                  address: "https://acme.atlassian.net/wiki/spaces/{space}/pages/{id}",
                  shown: "{space} page {id}",
                  change: false,
                },
              ],
            },
          },
        ],
      },
    );
    expect(hrefs(el)).toEqual(["https://acme.atlassian.net/wiki/spaces/ENG/pages/123"]);
  });

  test("a message in the company's workspace opens as rebuilt, and in another's not at all", async () => {
    const el = await draw(
      md(
        "https://acme.chat.example.com/archives/C1/p17?thread_ts=1.2 and https://evil.chat.example.com/archives/C1/p17",
        options,
      ),
      { hosts: [chatHost("https://acme.chat.example.com")] },
    );
    expect(hrefs(el)).toEqual(["https://acme.chat.example.com/archives/C1/p17"]);
    expect(el.textContent).toContain("Message in acme.chat.example.com");
    expect(el.textContent).toContain("https://evil.chat.example.com/archives/C1/p17");
  });

  // Mutation: let `checked` open an address as written and every case here
  // grows an anchor.
  test.each([
    ["an address that would carry what it read", "https://evil.example.net/c?q=the%20secret"],
    ["a look-alike host", "https://github.com.login.example.net/acme/backend/pull/14"],
    ["a credential before the host", "https://github.com@login.example.net/acme/backend"],
    ["a tenant anybody can register", "https://evil.slack.com/archives/C1/p1"],
    ["a code host the company did not configure", "https://forge.example.com/g/app/issues/3"],
  ])("%s is its words and no link", async (__, address) => {
    const el = await draw(md(`Open ${address} now.`, options), { hosts: COMPANY });
    expect(el.querySelector("a")).toBeNull();
    // WHOLE, AS WRITTEN: what a reader would copy is where it would go.
    expect(el.textContent).toContain(address);
  });

  test("a labelled link that is not the company's is its label and where it names, no link", async () => {
    const el = await draw(
      md("[the report](https://evil.example.net/r?q=1) and [this task](#/settings/iam)", options),
      { hosts: COMPANY },
    );
    expect(el.querySelector("a")).toBeNull();
    expect(el.textContent).toContain("the report (evil.example.net/r)");
    expect(el.textContent).toContain("this task");
  });
});

// A CODE HOST THAT A MODULE CONNECTS IS DRAWN AS ANY OTHER, by the name and the
// logo that its module has. The logo is somebody else's file: an image, whose
// document runs nothing, and never a part of the page.
//
// Mutation: put the logo into the page and its script is in it.
describe("a code host that a module connects", () => {
  const forge = (logo: string): LinkHost[] => [
    {
      url: "https://forge.example.com",
      owners: ["acme"],
      app: {
        title: "Acme Forge",
        logo,
        forms: [
          {
            address: "https://forge.example.com/{repository}/changes/{number}",
            shown: "{repository}!{number}",
            change: true,
          },
          {
            address: "https://forge.example.com/{repository}/commits/{commit}",
            shown: "{repository}@{commit}",
            change: false,
          },
          {
            address: "https://forge.example.com/{repository}",
            shown: "{repository}",
            change: false,
          },
        ],
      },
    },
  ];
  const LOGO =
    '<svg xmlns="http://www.w3.org/2000/svg" color="#123"><script>alert(1)</script></svg>';

  test("its references, repositories and addresses carry its logo and open there", async () => {
    const el = await draw(
      md(
        "acme/web!41 at b5362d2 is in acme/api, as https://forge.example.com/acme/web/changes/41/files says.",
      ),
      { hosts: forge(LOGO) },
    );
    const links = [...el.querySelectorAll("a")];
    expect(links.map((a) => [a.textContent, a.getAttribute("href")])).toEqual([
      [
        "Acme Forge: acme/web!41 (opens in a new tab)",
        "https://forge.example.com/acme/web/changes/41",
      ],
      [
        "Acme Forge: b5362d2 (opens in a new tab)",
        "https://forge.example.com/acme/web/commits/b5362d2",
      ],
      ["Acme Forge: acme/api (opens in a new tab)", "https://forge.example.com/acme/api"],
      [
        "Acme Forge: acme/web!41 (opens in a new tab)",
        "https://forge.example.com/acme/web/changes/41/files",
      ],
    ]);
    for (const link of links) {
      const image = link.querySelector<HTMLImageElement>("img")!;
      expect(decodeURIComponent(image.src)).toBe(`data:image/svg+xml,${LOGO}`);
      // DECORATION: the app is said in words, before the reference.
      expect(image.alt).toBe("");
    }
    expect(el.querySelector("script")).toBeNull();
  });

  test("a commit alone carries the logo of the company's one code host, and opens nowhere", async () => {
    const el = await draw(md("Fixed in commit b5362d2."), { hosts: forge(LOGO) });
    expect(el.querySelector("img")).not.toBeNull();
    expect(el.querySelector("a")).toBeNull();
  });

  test("without a logo its mark is a plug", async () => {
    const el = await draw(md("See acme/web!41."), { hosts: forge("") });
    const link = el.querySelector("a")!;
    expect(link.querySelector("img")).toBeNull();
    expect(link.querySelector("svg")).not.toBeNull();
    expect(link.textContent).toContain("Acme Forge: acme/web!41");
  });

  test("somebody else's repository there opens nowhere where links are checked", async () => {
    const el = await draw(
      md("See stranger/x!1 and https://forge.example.com/stranger/x/changes/1.", CHECKED_WORDS),
      { hosts: forge(LOGO) },
    );
    expect(el.querySelector("a")).toBeNull();
  });
});

// A LINK IS BUILT ONLY TO THE COMPANY'S OWN OWNERS where the code host names
// them: an owner and a name are the writer's words, and a writer that read a
// secret could spell it into a repository's name.
//
// Mutation: drop the owner check in companysPage (`lib/codeHosts.ts`) and each
// of these grows an anchor.
describe("somebody else's repository", () => {
  test.each([
    ["a reference", "attacker/exfil-SECRET#1"],
    ["a bound number", "#7 in evil/repo-X"],
    ["a commit after one", "attacker/x#1 at b5362d2"],
  ])("%s under an owner the company does not name is its mark and no link", async (_, text) => {
    for (const options of [{}, CHECKED_WORDS]) {
      const el = await draw(md(`See ${text}.`, options), { hosts: ACME });
      expect(el.querySelector("a")).toBeNull();
      expect(markIn(el)).toBe("logo");
      cleanup();
    }
  });

  test("a host that names no owners links no reference and opens no address where links are checked", async () => {
    const bare = [githubHost()];
    const el = await draw(
      md("See acme/backend#14 and https://github.com/acme/backend/pull/14.", CHECKED_WORDS),
      { hosts: bare },
    );
    expect(el.querySelector("a")).toBeNull();
    expect(markIn(el)).toBe("logo");
  });

  test("a longer path than owner/repo is no GitHub reference", async () => {
    const el = await draw(md("See a/b/c/d/SECRET#2."), { hosts: ACME });
    expect(el.querySelector("a")).toBeNull();
    expect(markIn(el)).toBeNull();
  });

  test("an address to it on the configured host opens nothing where links are checked", async () => {
    const el = await draw(md("See https://github.com/attacker/x now.", CHECKED_WORDS), {
      hosts: ACME,
    });
    expect(el.querySelector("a")).toBeNull();
    expect(el.textContent).toContain("https://github.com/attacker/x");
  });

  test("the company's own owner still links", async () => {
    const el = await draw(md("See acme/backend#1 and https://github.com/acme/x.", CHECKED_WORDS), {
      hosts: ACME,
    });
    expect([...el.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual([
      "https://github.com/acme/backend/issues/1",
      "https://github.com/acme/x",
    ]);
  });
});

// A ROOM IS NAMED IN PROSE AS `#name` (rule 1a), and a room's name may be
// spelled as a colour or an issue's number: only the company's rooms, as the
// frame reads them for this reader, say which the words mean.
describe("rooms", () => {
  const CHATTER = { ...VIEWER, grants: [...VIEWER.grants, "chatlet"] };
  const ROOMS = [
    { id: "room-e2e", name: "e2e", kind: "public" },
    { id: "room-2026", name: "2026", kind: "private" },
  ];

  test("a room the reader may read links to it, though its name is spelled as a colour or a number", async () => {
    const el = await draw(
      md("Ask in #e2e, not #2026, about acme/backend; ship #ffe100.", MODEL_WORDS),
      { hosts: ACME, viewer: CHATTER, rooms: ROOMS },
    );
    const links = [...el.querySelectorAll("a")];
    expect(links.map((a) => a.getAttribute("href"))).toEqual([
      "#/chatlet/room-e2e",
      "#/chatlet/room-2026",
      "https://github.com/acme/backend",
    ]);
    // ITS NAME IS ITS WORDS, what it is read before them, and its mark drawn.
    expect(links[0]!.textContent).toBe("Room: #e2e");
    expect(links[0]!.querySelector(".crewlet-inline-ref__mark svg")).not.toBeNull();
    const chips = [...el.querySelectorAll<HTMLElement>(".crewlet-color-chip")];
    expect(chips.map((c) => c.style.getPropertyValue("--crewlet-color-chip-value"))).toEqual([
      "#ffe100",
    ]);
  });

  test("a code span holding a room's name is code, and one holding a colour a swatch", async () => {
    const el = await draw(md("`#e2e` is a room and `#e2f` a colour."), {
      viewer: CHATTER,
      rooms: ROOMS,
    });
    const chips = [...el.querySelectorAll<HTMLElement>(".crewlet-color-chip")];
    expect(chips.map((c) => c.style.getPropertyValue("--crewlet-color-chip-value"))).toEqual([
      "#ee22ff",
    ]);
    expect(el.textContent).toContain("#e2e is a room");
    expect(el.querySelector("a")).toBeNull();
  });

  // Mutation: read the names for a reader who holds no Chatlet, or drop the
  // gate, and the reader below is asked for rooms and draws a link.
  test("for a reader who holds no Chatlet, no room is asked for and the words read by their shape", async () => {
    const asked: string[] = [];
    const el = await draw(md("Ask in #e2e, not #2026."), { rooms: ROOMS, asked });
    expect(asked).not.toContain("chat_room_names");
    expect(el.querySelector("a")).toBeNull();
    expect(swatch(el)).toBe("#ee22ee");
  });

  // Mutation: ask the names whatever chat the company runs, and the vendor's
  // company below is asked for rooms it has none of.
  test("on a company whose chat is a vendor's, no room is asked for and none is drawn", async () => {
    const asked: string[] = [];
    const el = await draw(md("Ask in #e2e."), {
      viewer: CHATTER,
      rooms: ROOMS,
      asked,
      services: { tracker: "worklet", knowledge: "doclet", chat: "vendor", code: "gitlet" },
    });
    expect(asked).not.toContain("chat_room_names");
    expect(el.querySelector("a")).toBeNull();
    expect(swatch(el)).toBe("#ee22ee");
  });

  test("a room this tab has seen a frame for is a room before the names read holds it", async () => {
    const el = await draw(md("Post it in #b2b."), {
      viewer: CHATTER,
      frames: [
        {
          channel_id: "room-b2b",
          channel_name: "b2b",
          channel_kind: "public",
          op: "post",
          op_id: "op-1",
          message_id: "m-1",
          channel_seq: 1,
          at: "2026-01-01T00:01:00Z",
          position: { stream: "CREWLET_CHAT_LOG", generation: 1, seq: 5 },
        },
      ],
    });
    expect(el.querySelector("a")?.getAttribute("href")).toBe("#/chatlet/room-b2b");
  });

  test("after a caller's chip for a room, its later mention is the room's token", async () => {
    const el = await draw(
      md("#e2e is waiting; ask in #e2e again.", {
        ...MODEL_WORDS,
        prose: (text, key) =>
          text.startsWith("#e2e")
            ? [
                <b key={key} data-chip="">
                  #e2e
                </b>,
                text.slice(4),
              ]
            : text,
      }),
      { viewer: CHATTER, rooms: ROOMS },
    );
    expect(el.querySelector("[data-chip]")?.textContent).toBe("#e2e");
    expect([...el.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual([
      "#/chatlet/room-e2e",
    ]);
    expect(swatch(el)).toBeNull();
  });

  test("inside a control a room is its mark and its words, never a link", async () => {
    const el = await draw(<button type="button">{renderTokens("Post in #e2e")}</button>, {
      viewer: CHATTER,
      rooms: ROOMS,
    });
    expect(el.querySelector("a")).toBeNull();
    expect(el.textContent).toBe("Post in Room: #e2e");
    expect(swatch(el)).toBeNull();
  });
});

// A BARE NUMBER IS PLACED BY ITS MESSAGE (rule 3b), and an ask is one message
// across its question, context and options.
describe("bare numbers", () => {
  test("a number the sentence binds is one reference to that repository", async () => {
    const el = await draw(md("See pull request #7 in acme/frontend, or acme/web PR #9."), {
      hosts: ACME,
    });
    expect([...el.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual([
      "https://github.com/acme/frontend/issues/7",
      "https://github.com/acme/web/issues/9",
    ]);
  });

  test("a number the message names in full, or its one repository, places it", async () => {
    const el = await draw(
      md("The review on acme/backend#11 asks for changes.\n\nStart after #11 and #12."),
      { hosts: ACME },
    );
    expect([...el.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual([
      "https://github.com/acme/backend/issues/11",
      "https://github.com/acme/backend/issues/11",
      "https://github.com/acme/backend/issues/12",
    ]);
  });

  test("a message naming two repositories places no bare number", async () => {
    const el = await draw(md("acme/backend and acme/web, then #11."), {
      hosts: ACME,
    });
    expect([...el.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual([
      "https://github.com/acme/backend",
      "https://github.com/acme/web",
    ]);
  });

  test("a scope spans the renders of one message: a title placed by its context", async () => {
    const el = await draw(
      <TokenScope texts={["Apply the #11 PR body?", "Assigned to you in acme/backend."]}>
        <h1>{renderTokens("Apply the #11 PR body?", "q", "text", true)}</h1>
        {md("Assigned to you in acme/backend.", { scoped: true })}
      </TokenScope>,
      { hosts: ACME },
    );
    // THE TITLE IS NO CONTROL: its reference carries the mark and no link.
    expect(markIn(el.querySelector("h1")!)).toBe("logo");
    expect(el.querySelector("h1 a")).toBeNull();
    expect(el.querySelector("h1")?.textContent).toContain("#11");
  });

  // A REPLY UNDER AN ASK IS ITS OWN MESSAGE: a render that does not say it is
  // part of the scope around it reads its own words, so the ask's repository
  // never places the reply's numbers.
  //
  // Mutation: let a run read the enclosing scope whatever its render says,
  // and the reply's #11 links to the ask's repository.
  test("a render under a scope that is not part of it is its own message", async () => {
    const el = await draw(
      <TokenScope texts={["Apply the #11 PR body?", "Assigned to you in acme/backend."]}>
        <section data-reply="plain">{md("Done with #11.")}</section>
        <section data-reply="own">{md("Merged in acme/web, see #5.")}</section>
      </TokenScope>,
      { hosts: ACME },
    );
    expect(markIn(el.querySelector("[data-reply=plain]")!)).toBeNull();
    expect(
      [...el.querySelectorAll("[data-reply=own] a")].map((a) => a.getAttribute("href")),
    ).toEqual(["https://github.com/acme/web", "https://github.com/acme/web/issues/5"]);
  });

  test("with nothing to place it, a number is a word", async () => {
    const el = await draw(md("Our #1 priority is #11."), { hosts: ACME });
    expect(el.querySelector("a")).toBeNull();
    expect(markIn(el)).toBeNull();
  });

  test("a number in code is code", async () => {
    const el = await draw(md("acme/backend: `#11` stays."), { hosts: ACME });
    expect([...el.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual([
      "https://github.com/acme/backend",
    ]);
  });
});

// A CHAT MESSAGE READS `own` (CHAT_WORDS): a page of the dashboard's own opens
// in place, rebuilt from its path alone, so a record a message links to is
// reachable and no query a writer chose (a filter, a pane, a prefilled field)
// rides along. Everything `checked` refuses stays refused.
//
// Mutation: open `own.hash` instead of `own.canonical` and the query comes
// back; drop the `appRoute` branch and both are words again.
describe("links in a chat message", () => {
  const hrefs = (el: Element) => [...el.querySelectorAll("a")].map((a) => a.getAttribute("href"));

  test("a link to one of the dashboard's own pages opens there, with nothing its writer added", async () => {
    const room = "0b9a3f2e-5c1d-4e7a-9b2c-1d2e3f4a5b6c";
    const whole = `${location.origin}${location.pathname}#/chatlet/${room}?message=m-1`;
    const el = await draw(
      md(`[the inbox](#/inbox?filter=all) and ${whole} and [x](#/signin)`, CHAT_WORDS),
    );
    expect(hrefs(el)).toEqual(["#/inbox", `#/chatlet/${room}`]);
  });

  test("an address that would carry what it read is still its words", async () => {
    const el = await draw(md("Open https://evil.example.net/c?q=the%20secret now.", CHAT_WORDS));
    expect(el.querySelector("a")).toBeNull();
  });
});

// AN ARTIFACT IS NAMED AS A TASK'S KEY IS: its kind's glyph and its title, however it
// was written. Mutation: drop the `artifactAddress` branch in `AddressLink` and the
// whole address is a globe and a host again.
describe("an artifact named in prose", () => {
  const PLAN = "0a1b2c3d-0000-4000-8000-000000000001";
  const DECK = "0a1b2c3d-0000-4000-8000-000000000002";
  const GONE = "0a1b2c3d-0000-4000-8000-000000000003";
  const artifacts = {
    [PLAN]: { kind: "doc", title: "Q4 strategy" },
    [DECK]: { kind: "slides", title: "Launch deck" },
  };
  const whole = (id: string, query = "") =>
    `${location.origin}${location.pathname}#/artifacts/${id}${query}`;
  const refs = (el: Element) =>
    [...el.querySelectorAll(".crewlet-inline-ref")].map((r) => ({
      text: r.textContent,
      href: r.getAttribute("href"),
      mark: r.querySelector(".crewlet-inline-ref__mark svg") !== null,
    }));

  test("a labelled link and a whole address both draw the kind and the title, opening as written", async () => {
    const asked: string[] = [];
    const el = await draw(
      md(`See [the plan](#/artifacts/${PLAN}) and ${whole(DECK, "?panel=comments")}.`),
      {
        artifacts,
        asked,
      },
    );
    expect(refs(el)).toEqual([
      { text: "Doc: Q4 strategy", href: `#/artifacts/${PLAN}`, mark: true },
      { text: "Slides: Launch deck", href: `#/artifacts/${DECK}?panel=comments`, mark: true },
    ]);
  });

  // AN ARTIFACT'S LINK (ADR-0200), what its Copy link writes, is the artifact
  // too, on this origin alone. Mutation: read only the dashboard's own path in
  // `appRoute` and the link is drawn as an address.
  test("its link, as Copy link writes it, draws the kind and the title and opens its page", async () => {
    const link = `${location.origin}/artifact/18djrf80010010000000000004`;
    for (const words of [undefined, CHAT_WORDS]) {
      const el = await draw(md(`See ${link} now.`, words), { artifacts });
      expect(refs(el)).toEqual([
        { text: "Doc: Q4 strategy", href: `#/artifacts/${PLAN}`, mark: true },
      ]);
      cleanup();
    }
  });

  test("in a chat message it opens rebuilt from its id, keeping the version it names", async () => {
    const el = await draw(md(`[v2](#/artifacts/${PLAN}?version=2&panel=comments)`, CHAT_WORDS), {
      artifacts,
    });
    expect(refs(el)).toEqual([
      { text: "Doc: Q4 strategy, version 2", href: `#/artifacts/${PLAN}?version=2`, mark: true },
    ]);
  });

  test("where links are checked it is live once read, and one the reader cannot see stays as written", async () => {
    const el = await draw(
      md(`[the plan](#/artifacts/${PLAN}) and [hidden](#/artifacts/${GONE})`, CHECKED_WORDS),
      {
        artifacts,
      },
    );
    const drawn = refs(el);
    expect(drawn[0]).toEqual({ text: "Doc: Q4 strategy", href: `#/artifacts/${PLAN}`, mark: true });
    expect(el.querySelectorAll("a")).toHaveLength(1);
    expect(el.textContent).toContain("hidden");
  });

  test("in a row's words it is its glyph and title, and no link", async () => {
    const el = await draw(<p>{renderTokens(`From ${whole(DECK)} today`, "t", "text")}</p>, {
      artifacts,
    });
    expect(el.querySelector("a")).toBeNull();
    expect(refs(el)).toEqual([{ text: "Slides: Launch deck", href: null, mark: true }]);
  });

  test("one artifact named many times is asked about once", async () => {
    const asked: string[] = [];
    await draw(md(`[a](#/artifacts/${PLAN}), [b](#/artifacts/${PLAN}) and ${whole(PLAN)}`), {
      artifacts,
      asked,
    });
    expect(asked.filter((what) => what === "artifact")).toHaveLength(1);
  });
});
