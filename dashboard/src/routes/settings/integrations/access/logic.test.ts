/**
 * The Agents tab's readings, held one by one: a row's status word, which
 * actions a seat can take, the sentence an off seat reads as, and the
 * vendor's words for what a seat holds.
 */

import { afterEach, describe, expect, test, vi } from "vitest";
import {
  CONFLUENCE_LANE,
  PAGER_LANE,
  GOOGLE_CLOUD_LANE,
  JIRA_LANE,
  HARBOR_LANE,
  NEUTRAL_LANE,
  CLOUD_LANE,
  PAGER,
  pagerAnswer,
  harborAnswer,
  neutralAnswer,
  offLane,
  onLane,
  robotsGrantsAnswer,
} from "./fixtures.ts";
import {
  accessHold,
  accessWords,
  availableActions,
  emptyScopeHint,
  joinLevels,
  levelName,
  boxSettings,
  boxSettingsFact,
  ceilingNote,
  changeSummary,
  clockValue,
  credentialNote,
  noToolRemedy,
  onlyScope,
  productOnly,
  refusedLevel,
  refusedScope,
  reviewWords,
  scopeApplies,
  offSentence,
  sameDesired,
  scopeChoices,
  scopeUnavailable,
  scopeWords,
  statusOf,
  takesAccessAway,
  toolWords,
  grantExpiry,
  lanesOf,
  withGrant,
  withIdentity,
  withLevel,
  withoutGrant,
  type Lane,
} from "./logic.ts";
import type { AccessLaneStatus, AccessSeatLane, AccessStep } from "~/contract/access.ts";
import { laneWords } from "./words.ts";
import { grantReach, newGrant } from "~/lib/grants.ts";

afterEach(() => {
  vi.useRealTimers();
});

const sre = () => pagerAnswer().seats.find((s) => s.handle === "sre")!.lanes[PAGER]!;

describe("a row's status", () => {
  test("a draft reads Not saved before anything the engine said", () => {
    expect(statusOf(PAGER_LANE, { ...sre(), status: "refused" }, true).label).toBe("Not saved");
  });

  // THE RULE IS THE ENGINE'S (`status`); the tab only words it and picks its tone.
  test("each status the engine sends reads in the tab's words and tone", () => {
    const cases: [AccessLaneStatus, string, string][] = [
      ["syncing", "Syncing", "info"],
      ["refused", "Refused", "danger"],
      ["changed_at_vendor", "Changed at Pager", "warning"],
      ["needs_you", "Needs you", "warning"],
      ["next_sync", "Next sync", "info"],
      ["in_sync", "In sync", "success"],
      ["off_account_kept", "Off, account kept", "neutral"],
      ["off", "Off", "neutral"],
      ["departed", "Agent left", "warning"],
    ];
    for (const [status, label, tone] of cases) {
      expect(statusOf(PAGER_LANE, { ...sre(), status }, false)).toMatchObject({ label, tone });
    }
    expect(statusOf(PAGER_LANE, { ...sre(), status: "syncing" }, false).busy).toBe(true);
    expect(statusOf(PAGER_LANE, offLane(), false).label).toBe("Off");
  });

  // A NEWER OR OLDER ENGINE may send a status this bundle has no words for, or
  // none: the row reads the engine's own label, neutral, and the tab still draws.
  test("a status the tab does not know reads the engine's label, neutral", () => {
    const unknown = { ...sre(), status: "quarantined", status_label: "Quarantined" };
    expect(statusOf(PAGER_LANE, unknown as unknown as AccessSeatLane, false)).toEqual({
      label: "Quarantined",
      tone: "neutral",
    });
    const missing: Partial<AccessSeatLane> = { ...sre() };
    delete missing.status;
    delete missing.status_label;
    expect(statusOf(PAGER_LANE, missing as unknown as AccessSeatLane, false)).toEqual({
      label: "Status unknown",
      tone: "neutral",
    });
  });
});

describe("a row's clocks", () => {
  const now = Date.parse("2026-11-10T12:00:00Z");
  const at = (minutes: number) => new Date(now - minutes * 60_000).toISOString();

  // TWO CLOCKS IN ONE VALUE: Check now moves the first and never the second, so
  // a row just checked is never read as just applied.
  test("a lane says when it was checked and when a sync last applied it", () => {
    const lane = {
      ...sre(),
      observed_at: at(1),
      sync: { at: at(10), outcome: "ok" as const, steps: [] },
    };
    expect(clockValue(lane, now)).toBe("Checked 1 minute ago, last applied 10 minutes ago");
    const refused = { ...lane, sync: { ...lane.sync, outcome: "failed" as const } };
    expect(clockValue(refused, now)).toBe("Checked 1 minute ago, refused 10 minutes ago");
    const waiting = { ...lane, sync: { ...lane.sync, outcome: "waiting" as const } };
    expect(clockValue(waiting, now)).toBe(
      "Checked 1 minute ago, waiting on a person since 10 minutes ago",
    );
    const { sync: _, ...unsynced } = lane;
    expect(clockValue(unsynced, now)).toBe("Checked 1 minute ago, never applied");
  });

  test("a lane no pass has checked says so, or what its last sync did", () => {
    const { observed_at: _o, sync: _s, ...never } = sre();
    expect(clockValue(never, now)).toBe("Not checked yet");
    const { observed_at: _, ...applied } = {
      ...sre(),
      sync: { at: at(10), outcome: "ok" as const, steps: [] },
    };
    expect(clockValue(applied, now)).toBe("Last applied 10 minutes ago");
  });
});

describe("what the app holds past the grant", () => {
  const qa = () => harborAnswer().seats[0]!.lanes.harbor!;
  const withCeiling = (ceiling: Record<string, "read" | "write">) => ({
    ...qa().observed,
    ceiling,
  });

  test("a permission the app holds and the grant lacks is one the agent does not use", () => {
    const want = qa().desired;
    expect(
      ceilingNote(HARBOR_LANE, want, withCeiling({ ...want.permissions, workflows: "write" })),
    ).toBe("The app also holds Workflows; this agent does not use it.");
    expect(
      ceilingNote(
        HARBOR_LANE,
        { enabled: true, permissions: { issues: "write" } },
        withCeiling({ issues: "write", workflows: "write", deployments: "read" }),
      ),
    ).toBe("The app also holds Deployments and Workflows; this agent does not use them.");
  });

  test("a level the app holds above the grant names the level the agent uses", () => {
    const want = qa().desired;
    expect(
      ceilingNote(HARBOR_LANE, want, withCeiling({ ...want.permissions, contents: "write" })),
    ).toBe("The app also holds Contents Read and write; this agent uses Read-only.");
    expect(
      ceilingNote(
        HARBOR_LANE,
        { enabled: true, permissions: { contents: "read", checks: "read" } },
        withCeiling({ contents: "write", checks: "write" }),
      ),
    ).toBe(
      "The app also holds Contents and Checks Read and write; this agent uses them Read-only.",
    );
  });

  test("nothing past the grant, an off agent or another vendor says nothing", () => {
    const want = qa().desired;
    expect(ceilingNote(HARBOR_LANE, want, withCeiling({ ...want.permissions }))).toBeNull();
    expect(ceilingNote(HARBOR_LANE, want, { ...qa().observed, ceiling: undefined })).toBeNull();
    expect(
      ceilingNote(HARBOR_LANE, { ...want, enabled: false }, withCeiling({ workflows: "write" })),
    ).toBeNull();
    expect(ceilingNote(PAGER_LANE, sre().desired, withCeiling({ workflows: "write" }))).toBeNull();
  });
});

describe("the actions a seat can take", () => {
  test("an on seat with a key can rotate it, and cannot be removed", () => {
    expect(availableActions(PAGER_LANE, sre(), false, false)).toEqual(["rotate"]);
  });

  test("an off seat whose account is kept can be removed", () => {
    const kept = { ...offLane(), observed: { exists: true, enabled: false } };
    expect(availableActions(PAGER_LANE, kept, false, false)).toEqual(["remove"]);
  });

  test("nothing is offered to a reader who may not change it, or while a sync runs", () => {
    expect(availableActions(PAGER_LANE, sre(), true, false)).toEqual([]);
    expect(availableActions(PAGER_LANE, sre(), false, true)).toEqual([]);
  });

  test("a vendor whose tokens are minted per use offers no rotation", () => {
    const harbor = onLane({ variable: "HARBOR_KEY_QA" });
    expect(availableActions(HARBOR_LANE, harbor, false, false)).toEqual([]);
  });
});

test("an off seat reads as one sentence about what turning it on does", () => {
  expect(offSentence(PAGER_LANE, offLane())).toBe(
    "Off. Turning it on has Crewlet make its account here.",
  );
  const kept = { ...offLane(), observed: { exists: true, enabled: false } };
  expect(offSentence(PAGER_LANE, kept)).toMatch(/^Off\. Its account is disabled and kept/);
});

test("the tool reads as one value", () => {
  expect(toolWords(PAGER_LANE, sre())).toBe("Live, Called by Crewlet itself");
  expect(toolWords(PAGER_LANE, { ...sre(), tool: "no_server" })).toBe(
    "Not set up: no pager tool server is declared",
  );
  expect(toolWords(PAGER_LANE, { ...sre(), tool: "server_off" })).toBe(
    "Not running: the pager tool server is turned off",
  );
});

test("what the vendor holds is said in the vendor's words", () => {
  expect(accessWords(PAGER_LANE, sre().observed)).toBe("Admin");
  expect(
    accessWords(HARBOR_LANE, {
      exists: true,
      enabled: true,
      permissions: { contents: "write", issues: "read" },
    }),
  ).toBe("Contents: Read and write, Issues: Read-only");
});

test("two desired states are the same whatever order their scope is in", () => {
  expect(
    sameDesired(
      HARBOR_LANE,
      { enabled: true, scope: ["a", "b"] },
      { enabled: true, scope: ["b", "a"] },
    ),
  ).toBe(true);
  expect(
    sameDesired(HARBOR_LANE, { enabled: true, permissions: { issues: "read" } }, { enabled: true }),
  ).toBe(false);
});

test("a credential provided externally is never rotated by Crewlet", () => {
  const external = sre();
  external.observed.credential = {
    variable: "V",
    minted_at: new Date().toISOString(),
    source: "external",
  };
  expect(availableActions(PAGER_LANE, external, false, false)).toEqual([]);
});

test("an agent that left the company reads as such, whatever its sync", () => {
  expect(statusOf(PAGER_LANE, { ...sre(), status: "departed" }, true)).toMatchObject({
    label: "Agent left",
    tone: "warning",
  });
});

test("an operator-written document holds only a reader who is not an admin; any other managed one holds all", () => {
  const line = "Access settings are managed by the operator through each agent's Seat object.";
  expect(accessHold("Managed by the operator.", true, line)).toBeUndefined();
  expect(accessHold("Managed by the operator.", false, line)).toBe(
    "Admins change an agent's access.",
  );
  expect(accessHold("Managed by GitOps.", true, undefined)).toBe("Managed by GitOps.");
  expect(accessHold(null, true, undefined)).toBeUndefined();
});

describe("a lane of sets (Confluence by operation)", () => {
  test("stores the chosen ids sorted, once each, and the empty level as nothing", () => {
    expect(joinLevels(CONFLUENCE_LANE, ["read:space", "create:page", "read:space"])).toBe(
      "create:page read:space",
    );
    expect(joinLevels(CONFLUENCE_LANE, [""])).toBe("");
    expect(joinLevels(CONFLUENCE_LANE, [])).toBe("");
  });

  test("any choice brings the level the engine requires, and none brings nothing", () => {
    expect(joinLevels(CONFLUENCE_LANE, ["create:page"])).toBe("create:page read:space");
    // A LANE THE ENGINE REQUIRES NOTHING OF stores what was chosen.
    expect(joinLevels({ ...CONFLUENCE_LANE, required_level: undefined }, ["create:page"])).toBe(
      "create:page",
    );
  });

  test("a set without the required level is held, in the engine's words", () => {
    expect(refusedLevel(CONFLUENCE_LANE, { enabled: true, level: "create:page" })).toBe(
      "Confluence grants nothing else without View. Add it to the set.",
    );
    expect(
      refusedLevel(CONFLUENCE_LANE, { enabled: true, level: "create:page read:space" }),
    ).toBeNull();
  });

  test("names the set in the vendor's order, and the empty set as product access only", () => {
    expect(levelName(CONFLUENCE_LANE, "create:page read:space")).toBe("View, Add pages");
    expect(levelName(CONFLUENCE_LANE, "")).toBe("Product access only");
  });

  test("the same set in another order is no change", () => {
    expect(
      sameDesired(
        CONFLUENCE_LANE,
        { enabled: true, level: "read:space create:page" },
        { enabled: true, level: "create:page read:space" },
      ),
    ).toBe(true);
  });

  test("product access only is valid, and refused only together with a space list", () => {
    expect(refusedLevel(CONFLUENCE_LANE, { enabled: true, level: "" })).toBeNull();
    expect(refusedLevel(CONFLUENCE_LANE, { enabled: true, level: "", scope: ["ENG"] })).toMatch(
      /takes no spaces/,
    );
    expect(refusedLevel(CONFLUENCE_LANE, { enabled: false })).toBeNull();
    expect(refusedLevel(CONFLUENCE_LANE, { enabled: true, level: "read:space" })).toBeNull();
  });
});

test("Jira's empty level is product access only, which has no scope", () => {
  expect(productOnly(JIRA_LANE, "")).toBe("Product access only");
  expect(productOnly(JIRA_LANE, undefined)).toBe("Product access only");
  expect(productOnly(JIRA_LANE, "10003")).toBeNull();
  expect(productOnly(PAGER_LANE, "")).toBeNull();
  expect(productOnly(CONFLUENCE_LANE, "")).toBe("Product access only");
  expect(levelName(JIRA_LANE, "")).toBe("Product access only");
  expect(scopeApplies(JIRA_LANE, { enabled: true, level: "" })).toBe(false);
  expect(scopeApplies(JIRA_LANE, { enabled: true, level: "10003" })).toBe(true);
  // A LIST HELD WITH IT is offered, so it can be cleared.
  expect(scopeApplies(JIRA_LANE, { enabled: true, level: "", scope: ["ENG"] })).toBe(true);
});

test("a lane with roles and no empty level refuses an agent that is on with none", () => {
  expect(refusedLevel(PAGER_LANE, { enabled: true })).toBe(
    "Choose a role at Pager for every agent that is on.",
  );
  expect(refusedLevel(PAGER_LANE, { enabled: true, level: "r-ro" })).toBeNull();
  expect(refusedLevel(PAGER_LANE, { enabled: false })).toBeNull();
  // Harbor has permissions rather than levels, and Jira an empty level of its own.
  expect(refusedLevel(HARBOR_LANE, { enabled: true })).toBeNull();
  expect(refusedLevel(JIRA_LANE, { enabled: true, level: "" })).toBeNull();
});

test("an agent that left the company reads as such when its details open, not as off", () => {
  const kept = { ...offLane(), observed: { exists: true, enabled: false } };
  expect(offSentence(PAGER_LANE, kept, true)).toBe(
    "This agent left the company. Its account is kept, disabled, until you remove it.",
  );
  expect(offSentence(PAGER_LANE, offLane(), true)).toBe(
    "This agent left the company and has no account here.",
  );
});

// A SCOPE ENTRY IS STORED BY ITS IDENTIFIER AND READ BY ITS NAME: where the
// vendor names it apart from its ID, the picker labels it by name with the ID
// beneath, and every sentence names it. One the seat holds and the connection
// no longer reaches is still offered, by its ID, so a person can clear it.
describe("a scope entry's name", () => {
  const named: Lane = {
    ...JIRA_LANE,
    scope_names: { ENG: "Engineering", OPS: "Operations" },
  };

  test("labels the picker by name, with the identifier beneath", () => {
    expect(scopeChoices(named, ["ENG"])).toEqual([
      { value: "ENG", label: "Engineering", description: "ENG" },
      { value: "OPS", label: "Operations", description: "OPS" },
    ]);
    expect(scopeChoices(JIRA_LANE, [])).toEqual([
      { value: "ENG", label: "ENG" },
      { value: "OPS", label: "OPS" },
    ]);
  });

  test("adds the vendor's second identifier to the quiet line, as an app's bundle ID", () => {
    const apps: Lane = {
      ...JIRA_LANE,
      scope: ["111", "222", "333"],
      scope_names: { "111": "Notes", "222": "Maps" },
      scope_details: { "111": "com.example.notes", "333": "com.example.bare" },
    };
    expect(scopeChoices(apps, [])).toEqual([
      { value: "111", label: "Notes", description: "111 · com.example.notes" },
      { value: "222", label: "Maps", description: "222" },
      { value: "333", label: "333", description: "com.example.bare" },
    ]);
  });

  test("keeps an entry the connection no longer reaches, by its identifier", () => {
    expect(scopeChoices(named, ["ENG", "GONE"]).at(-1)).toEqual({ value: "GONE", label: "GONE" });
  });

  test("names the entries in every sentence", () => {
    expect(scopeWords(named, ["OPS", "ENG"])).toBe("Operations and Engineering");
    expect(scopeWords(named, ["ENG", "OPS", "GONE"])).toBe("Engineering, Operations and GONE");
    expect(scopeWords(JIRA_LANE, ["ENG"])).toBe("ENG");
  });
});

// A PICKER WITH NOTHING TO OFFER SAYS WHY: the list could not be read, which
// says nothing about what exists, or it was read and holds nothing. An open
// connection takes typed entries, so it always has something to offer.
test("a scope picker with nothing to offer says whether the list was read", () => {
  const empty: Lane = { ...HARBOR_LANE, scope: undefined };
  expect(scopeUnavailable({ ...empty, scope_live: false }, [])).toEqual({
    words: "Crewlet could not read your repositories",
  });
  expect(scopeUnavailable(empty, [])).toEqual({ words: "No repositories to choose from" });
  expect(scopeUnavailable({ ...empty, scope_open: true }, [])).toBeNull();
  expect(scopeUnavailable({ ...empty, scope_live: false }, ["acme/backend"])).toBeNull();
  expect(scopeUnavailable(HARBOR_LANE, [])).toBeNull();
});

// A LANE WHERE AN EMPTY SCOPE REACHES NOTHING refuses an agent that is on with
// none, as the engine would, and says so under the row before the review.
test("a lane whose empty scope reaches nothing refuses an agent that is on with none", () => {
  const required: Lane = { ...HARBOR_LANE, scope_required: true };
  expect(refusedScope(required, { enabled: true, scope: [] }, "SRE")).toBe(
    "Choose at least one repository for SRE: an agent in no repository can reach nothing.",
  );
  expect(refusedScope(required, { enabled: true, scope: ["acme/backend"] }, "SRE")).toBeNull();
  expect(refusedScope(required, { enabled: false }, "SRE")).toBeNull();
  expect(refusedScope(HARBOR_LANE, { enabled: true, scope: [] }, "SRE")).toBeNull();
  expect(emptyScopeHint(required, { enabled: true })).toBe(
    "Not in any repository yet, so it can reach nothing. Choose its repositories.",
  );
  expect(emptyScopeHint(required, { enabled: false })).toBeNull();
  expect(emptyScopeHint(required, { enabled: true, scope: ["acme/backend"] })).toBeNull();
  expect(emptyScopeHint(HARBOR_LANE, { enabled: true })).toBeNull();
});

// A LANE THAT IS NOT SCOPED offers no scope, whatever an answer lists.
test("a scope is offered only on a lane that narrows by scope", () => {
  expect(scopeApplies(HARBOR_LANE, { enabled: true })).toBe(true);
  expect(scopeApplies({ ...HARBOR_LANE, scoped: false }, { enabled: true })).toBe(false);
});

// THE ONLY ENTRY THERE IS: on a lane where an empty scope reaches nothing, a
// seat turned on takes the one entry a list read just now holds, and nowhere
// else: not on a lane without the rule, not from several entries or a list
// that could not be read, and never for a seat that is already on.
test("a seat turned on takes the only entry there is, and only then", () => {
  const one: Lane = { ...HARBOR_LANE, scope: ["acme/backend"], scope_required: true };
  expect(onlyScope(one, { enabled: false })).toEqual(["acme/backend"]);
  expect(onlyScope({ ...one, scope_required: false }, { enabled: false })).toBeUndefined();
  expect(onlyScope({ ...one, scope_live: false }, { enabled: false })).toBeUndefined();
  expect(onlyScope({ ...one, scope: ["a/b", "a/c"] }, { enabled: false })).toBeUndefined();
  expect(onlyScope(one, { enabled: true })).toBeUndefined();
  expect(onlyScope(one, { enabled: false, scope: ["acme/backend"] })).toBeUndefined();
});

// A SEAT WITH NO TOOL IS TOLD ONLY ABOUT A TOOL SERVER: what its box holds is
// Crewlet's to set, so no remedy ever names a sandbox.env line.
test("the no-tool remedy names the tool server alone", () => {
  const boxed = { ...sre(), tool: "no_server" as const };
  expect(toolWords(PAGER_LANE, boxed)).toBe("Not set up: no pager tool server is declared");
  expect(noToolRemedy(PAGER_LANE)).toBe(
    "the company declares no pager tool server. Add it under Settings › MCP & tools as one instance per agent, and each agent's own credential is sent with it.",
  );
  // A LANE THAT NAMES NO SERVER is told to add one, and never a sandbox.env line.
  expect(toolWords(NEUTRAL_LANE, boxed)).toBe("Not set up: no tool server is declared");
  expect(noToolRemedy(NEUTRAL_LANE)).toBe(
    "the company declares no tool server for it. Add one under Settings › MCP & tools as one instance per agent, and each agent's own credential is sent with it.",
  );
});

// WHAT CREWLET PUTS IN THE BOX FOR A CLI names its files too, after its
// variables, so a token file a CLI reads is said where it lives.
test("the settings Crewlet puts in a box name its files after its variables", () => {
  const sre = neutralAnswer().seats[1]!.lanes[NEUTRAL_LANE.key]!;
  expect(boxSettings(sre)).toBe("VENDOR_TOKEN_FILE and .config/crewlet/token");
  expect(boxSettings({ ...sre, box: { env: [], files: sre.box!.files } })).toBe(
    ".config/crewlet/token",
  );
  // A FILE GIT SIGNS IN WITH is said by the host it is for: its path tells nobody anything.
  const git = {
    path: ".crewlet/apps/git-sign-in/forge",
    value: "",
    rewritten: true,
    git: "git.example.com",
  };
  expect(boxSettings({ ...sre, box: { env: [], files: [git] } })).toBe(
    "git's sign-in to git.example.com",
  );
});

// A LANE WHOSE CLI MUST COME WITH THE BOX IMAGE says so beside what Crewlet
// sets there, and a lane with nothing set says nothing at all.
test("the settings Crewlet sets carry the lane's note on them, and nothing without settings", () => {
  const sre = neutralAnswer().seats[1]!.lanes[NEUTRAL_LANE.key]!;
  const words = laneWords(NEUTRAL_LANE);
  expect(boxSettingsFact(NEUTRAL_LANE, sre)).toEqual({
    settings: "VENDOR_TOKEN_FILE and .config/crewlet/token",
  });
  expect(
    boxSettingsFact(NEUTRAL_LANE, sre, { ...words, boxNote: "the CLI must be in the box image" }),
  ).toEqual({
    settings: "VENDOR_TOKEN_FILE and .config/crewlet/token",
    note: "the CLI must be in the box image",
  });
  expect(
    boxSettingsFact(NEUTRAL_LANE, offLane(), {
      ...words,
      boxNote: "the CLI must be in the box image",
    }),
  ).toBeNull();
});

// A CREDENTIAL CREWLET ISSUES AT USE has no time any node shares, so it reads
// as how it is issued, for as long as its lane says one lasts; a minted one
// keeps its time, and one provided from outside says so.
test("a credential reads as issued at use, minted when, or provided externally", () => {
  // A fixed instant: a day back reads "yesterday" on the reader's calendar.
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-11-10T12:00:00Z"));
  const now = Date.now();
  const issued = neutralAnswer().seats[1]!.lanes[NEUTRAL_LANE.key]!.observed;
  const words = laneWords(NEUTRAL_LANE);
  expect(credentialNote(NEUTRAL_LANE, issued, now)).toBe(", issued at use");
  expect(credentialNote(NEUTRAL_LANE, issued, now, { ...words, issued: "15 minutes" })).toBe(
    ", issued for 15 minutes at a time, at use",
  );
  const minted = {
    ...issued,
    credential: onLane({ variable: "VENDOR_TOKEN_SRE" }).observed.credential!,
  };
  expect(credentialNote(NEUTRAL_LANE, minted, now)).toBe(", minted yesterday");
  expect(
    credentialNote(
      NEUTRAL_LANE,
      { ...minted, credential: { ...minted.credential, source: "external" } },
      now,
    ),
  ).toBe(", provided externally");
});

// A WAIT THE ENGINE CAN NAME says whose it is, so a vendor still applying a
// grant is never read as a credential somebody owes, nor as Needs you.
test("a tool waiting with the engine's reason says the reason", () => {
  const sre = neutralAnswer().seats[1]!.lanes[NEUTRAL_LANE.key]!;
  const waiting = { ...sre, tool: "waiting" as const };
  expect(
    toolWords(NEUTRAL_LANE, { ...waiting, tool_reason: "the vendor is still applying the grant" }),
  ).toBe("Waiting: the vendor is still applying the grant, Called by Crewlet itself");
  expect(toolWords(NEUTRAL_LANE, waiting)).toBe(
    "Waiting for the credential, Called by Crewlet itself",
  );
  expect(statusOf(NEUTRAL_LANE, waiting, false).label).toBe("In sync");
});

// A LANE WHOSE ENTRIES A PERSON PREPARES AT THE VENDOR points an empty list at
// the docs section that says how, and only where the list was read: a list
// that could not be read says nothing about what exists.
test("an empty project list links to preparing one, only once the list was read", () => {
  const none: Lane = { ...GOOGLE_CLOUD_LANE, scope: [], scope_names: {} };
  expect(scopeUnavailable(none, [])).toEqual({
    words: "No projects are set up for Crewlet yet",
    link: {
      label: "Prepare a project",
      href: "https://docs.crewlet.com/engine/latest/integrations/google-cloud/#prepare-a-project-for-crewlet",
    },
  });
  expect(scopeUnavailable({ ...none, scope_live: false }, [])).toEqual({
    words: "Crewlet could not read your projects",
  });
  expect(scopeUnavailable(GOOGLE_CLOUD_LANE, [])).toBeNull();
});

// THE CHANGE IN A WORD heads each agent's card in the review: what a reader
// scanning several agents looks for first. One part that moved is named by
// the lane's own noun; two at once are "Access changed", and the card's rows
// say which. Mutation: name the level for every edit and the projects and
// Harbor's permissions are miscalled.
describe("a review card's change in a word", () => {
  const [prod, staging] = CLOUD_LANE.scope!;
  const on = { enabled: true, level: "read", scope: [prod!] };

  test("on and off are said as such, in the tones the card takes", () => {
    expect(changeSummary(CLOUD_LANE, { enabled: false }, on)).toEqual({
      label: "Turned on",
      tone: "success",
    });
    expect(changeSummary(CLOUD_LANE, on, { ...on, enabled: false })).toEqual({
      label: "Turned off",
      tone: "danger",
    });
  });

  test("one part that moved is named in the lane's words", () => {
    expect(changeSummary(CLOUD_LANE, on, { ...on, level: "administer" }).label).toBe(
      "Level changed",
    );
    expect(changeSummary(CLOUD_LANE, on, { ...on, scope: [prod!, staging!] }).label).toBe(
      "Projects changed",
    );
    expect(
      changeSummary(
        HARBOR_LANE,
        { enabled: true, permissions: { issues: "read" } },
        { enabled: true, permissions: { issues: "write" } },
      ).label,
    ).toBe("Permissions changed");
  });

  test("two parts at once are a change of access", () => {
    expect(changeSummary(CLOUD_LANE, on, { ...on, level: "operate", scope: [staging!] })).toEqual({
      label: "Access changed",
      tone: "info",
    });
  });
});

// A STEP THAT TAKES ACCESS AWAY takes the danger node in the review: a
// disable, revoke or delete done to turn an agent off, revoke its credential
// or remove its account. The revoke that retires a key a mint, a level change
// or a person's clean-up replaced leaves the agent working, and an off lane's
// narrowing of a shared token is a mint. Mutation: judge by the verb alone and
// the retiring revokes turn red.
test("only a step that takes an agent's access away is drawn as danger", () => {
  const step = (op: AccessStep["op"], verb: AccessStep["verb"]): AccessStep => ({
    op,
    verb,
    by: "crewlet",
    text: "A step",
  });
  expect(takesAccessAway(step("disable", "disable"))).toBe(true);
  expect(takesAccessAway(step("disable", "revoke"))).toBe(true);
  expect(takesAccessAway(step("revoke", "revoke"))).toBe(true);
  expect(takesAccessAway(step("remove", "remove"))).toBe(true);
  expect(takesAccessAway(step("disable", "mint"))).toBe(false);
  expect(takesAccessAway(step("mint", "revoke"))).toBe(false);
  expect(takesAccessAway(step("level", "revoke"))).toBe(false);
  expect(takesAccessAway(step("retire", "revoke"))).toBe(false);
  expect(takesAccessAway(step("enable", "revoke"))).toBe(false);
});

describe("reviewWords", () => {
  test("names the agent and its count, one and many", () => {
    expect(reviewWords(1, "Site Reliability Engineer")).toBe(
      "1 open item from Site Reliability Engineer was raised under its current access; it will review them after you save.",
    );
    expect(reviewWords(3, "Site Reliability Engineer")).toBe(
      "3 open items from Site Reliability Engineer were raised under its current access; it will review them after you save.",
    );
  });

  // A FLOOR SAYS SO: past the tracker's ceiling the count is the least it holds.
  test("says at least where the count is a floor", () => {
    expect(reviewWords(10000, "Site Reliability Engineer", true)).toBe(
      "At least 10,000 open items from Site Reliability Engineer were raised under its current access; it will review them after you save.",
    );
  });
});

// A GRANT IS PART OF WHAT A SEAT ASKS FOR: a draft that adds or drops one is a
// change, the grant Add grant drafts carries no id or author, and its expiry
// is its length from now; its words say how long it has left, Permanent or
// Expired. Mutation: leave grants out of sameDesired and a removal is no change.
test("a grant is part of a seat's draft, with its length from now and its words", () => {
  const lane = lanesOf(robotsGrantsAnswer())[0]!;
  const seat = robotsGrantsAnswer().seats.find((s) => s.handle === "sre")!;
  const saved = seat.lanes.robots!.desired;
  expect(sameDesired(lane, saved, { ...saved, grants: [] })).toBe(false);
  const now = Date.parse("2026-11-15T09:00:00Z");
  const g = newGrant("builds.read", ["web"], 4, " read the rules ", now);
  expect(g).toEqual({
    permission: "builds.read",
    scope: ["web"],
    expires_at: "2026-11-15T13:00:00.000Z",
    reason: "read the rules",
  });
  expect(newGrant("builds.read", [], 0, "x", now).expires_at).toBeUndefined();
  const drafted = withGrant({}, seat, lane, g);
  expect(drafted.sre?.robots?.grants).toHaveLength(2);
  expect(withoutGrant(drafted, seat, lane, 1)).toEqual({});
  expect(grantExpiry(g, now)).toBe("Expires in 4h");
  expect(grantExpiry(g, now + 5 * 3_600_000)).toBe("Expired");
  expect(grantExpiry({ ...g, expires_at: undefined }, now)).toBe("Permanent");
  expect(grantReach(lane, { ...g, scope: undefined })).toBe("Every project it reaches");
});

// CREWLET ONLY SIGNS IN AT A MODULE, so an agent off there has no account of
// Crewlet's to keep, disable or remove: what it signed in with is forgotten.
test("an agent off at a module is forgotten, never an account to remove", () => {
  const person = { ...NEUTRAL_LANE, signed_in: true };
  const sre = neutralAnswer().seats[1]!.lanes[NEUTRAL_LANE.key]!;
  const off = { ...sre, desired: { enabled: false } };
  expect(availableActions(person, off, false, false)).toEqual([]);
  // Where the module makes the accounts, one of an agent that is off is there to remove.
  expect(availableActions(NEUTRAL_LANE, off, false, false)).toContain("remove");
  expect(offSentence(person, off)).toBe("Off. The next sync forgets what it signed in with.");
  expect(offSentence(person, off, true)).toBe(
    "This agent left the company. The next sync forgets what it signed in with.",
  );
  expect(offSentence(person, offLane())).toMatch(/^Off\. Turning it on lets it act here/);
});

// WHO AN AGENT WORKS AS is a setting of the draft where a company chooses it, and one that
// nobody chose stays unsaid through a change of something else. Elsewhere only its own route
// changes it, and no draft carries it.
test("an agent's account is chosen in the draft only where a company chooses it", () => {
  const shared: Lane = { ...PAGER_LANE, identity: "own" };
  const sre = pagerAnswer().seats[2]!;
  const at = (d: ReturnType<typeof withIdentity>) => d.sre?.[PAGER];
  const company = withIdentity({}, sre, shared, "company");
  expect(at(company)?.identity).toBe("company");
  expect(withIdentity(company, sre, shared, "own")).toEqual({});
  expect(changeSummary(shared, sre.lanes[PAGER]!.desired, at(company)!).label).toBe(
    "Account changed",
  );
  const levelled = at(withLevel(company, sre, shared, "r-ro"))!;
  expect(levelled).toMatchObject({ level: "r-ro", identity: "company" });
  expect(at(withLevel({}, sre, shared, "r-ro"))).not.toHaveProperty("identity");
  const elsewhere = pagerAnswer({
    desired: { enabled: true, level: "r-admin", identity: "own" },
  }).seats[2]!;
  expect(at(withLevel({}, elsewhere, PAGER_LANE, "r-ro"))).toEqual({
    enabled: true,
    level: "r-ro",
  });
});
