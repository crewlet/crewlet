// @vitest-environment node
/**
 * The node editor's form as values.
 *
 * What these protect: an untouched form applies nothing; each part names only
 * a field whose value changed from the form's start; an emptied field is the
 * field removed, never an empty value the base did not have; a model chain
 * keeps the shape the seat wrote; and the parts record as one edit that
 * applies what the form says.
 */

import { tokenBudgetError } from "~/lib/budget.ts";
import { describe, expect, test } from "vitest";
import type { ConfigRole } from "~/protocol/index.ts";
import { COMPANY_KEY } from "./model/keys.ts";
import { fixtureCompany } from "./model/testkit.ts";
import { locate } from "./model/draft.ts";
import { builderReducer } from "./model/reducer.ts";
import {
  companyForm,
  companyParts,
  editIntent,
  llmChain,
  renames,
  seatForm,
  placementLabelsError,
  wholeNumberError,
  holdCheckError,
  seatParts,
  tokenBudgetErrors,
  unitForm,
  unitParts,
} from "./editorForm.ts";
import { keyedState } from "./testState.ts";

const dev = (): ConfigRole => fixtureCompany().units![0]!.roles![1]!;

describe("an untouched form", () => {
  test("applies nothing, for the company, a unit and a seat", () => {
    const company = fixtureCompany();
    expect(companyParts(companyForm(company), companyForm(company))).toEqual([]);
    const unit = company.units![0]!;
    expect(
      unitParts("unit:engineering", unitForm(unit), unitForm(unit), { editableKey: false }),
    ).toEqual([]);
    const form = seatForm(dev(), undefined);
    expect(seatParts("seat:dev", dev(), form, form, { editableHandle: false })).toEqual([]);
  });

  // A RENAME COMES FROM THE BOX, NOT FROM THE MODEL'S TRIM. The model writes a
  // trimmed name, so a stored name with spaces around it differs from what a
  // rename would write, and asking only that question renamed such a node
  // whenever anything else in its form was applied. Renaming a unit re-keys
  // its schedules.
  test("a name the document stored with spaces is not a rename until somebody types", () => {
    const padded: ConfigRole = { name: " Dev ", goal: "Build" };
    const initial = seatForm(padded, undefined);
    expect(
      seatParts(
        "seat:dev",
        padded,
        initial,
        { ...initial, goal: "Ship" },
        { editableHandle: false },
      ),
    ).toEqual([
      { type: "updateSeat", target: "seat:dev", set: [{ path: ["goal"], value: "Ship" }] },
    ]);
    expect(renames(" Dev ", "Developer")).toBe(true);

    const unit = { name: " Engineering " };
    const unitInitial = unitForm(unit);
    expect(
      unitParts(
        "unit:e",
        unitInitial,
        { ...unitInitial, purpose: "Build" },
        { editableKey: false },
      ),
    ).toEqual([
      { type: "updateUnit", target: "unit:e", set: [{ path: ["purpose"], value: "Build" }] },
    ]);
    // And a box that gained nothing but a space is no rename either: the model
    // trims before it compares, so the part would only be refused.
    expect(renames("Dev", "Dev ")).toBe(false);
  });

  // THE COMPANY'S NAME IS THE ONE THAT COSTS MOST: an agent seat's id is
  // derived from it, so a phantom rename of a name stored with a space gives
  // every agent seat a new id over a form nobody typed in.
  test("a company whose name the document stored with spaces is not renamed by an untouched form", () => {
    const company = { ...fixtureCompany(), name: " Acme " };
    const initial = companyForm(company);
    expect(companyParts(initial, { ...initial })).toEqual([]);
    expect(companyParts(initial, { ...initial, name: "Acme Labs" })).toEqual([
      { type: "updateCompany", set: [{ path: ["name"], value: "Acme Labs" }] },
    ]);
  });

  // Every single-line value is written trimmed, so each of them had the same
  // phantom edit as the name: applying a goal wrote the trimmed email.
  test("a single-line value stored with spaces is written only when its box changes", () => {
    const padded: ConfigRole = {
      name: "Dev",
      email: "dev@example.com ",
      contact: { github_login: " dev" },
      project: "OPS ",
      space: " ENG",
    };
    const initial = seatForm(padded, undefined);
    expect(
      seatParts(
        "seat:dev",
        padded,
        initial,
        { ...initial, goal: "Ship" },
        { editableHandle: true },
      ),
    ).toEqual([
      { type: "updateSeat", target: "seat:dev", set: [{ path: ["goal"], value: "Ship" }] },
    ]);
    // Typing in the box is a change, written as the model writes it.
    expect(
      seatParts(
        "seat:dev",
        padded,
        initial,
        { ...initial, email: "dev@example.org " },
        { editableHandle: false },
      ),
    ).toEqual([
      {
        type: "updateSeat",
        target: "seat:dev",
        set: [{ path: ["email"], value: "dev@example.org" }],
      },
    ]);

    const unit = {
      name: "Ops",
      type: "team ",
      channel: " ops",
      project: " OPS",
    };
    const unitInitial = unitForm(unit);
    expect(
      unitParts(
        "unit:ops",
        unitInitial,
        { ...unitInitial, purpose: "Run it" },
        { editableKey: false },
      ),
    ).toEqual([
      { type: "updateUnit", target: "unit:ops", set: [{ path: ["purpose"], value: "Run it" }] },
    ]);
  });
});

describe("a seat", () => {
  test("names only the fields that changed, and an emptied field removes it", () => {
    const initial = seatForm(dev(), undefined);
    const form = {
      ...initial,
      goal: "",
      backstory: "Came from ops",
      contact: { ...initial.contact },
      tokenBudget: { ...initial.tokenBudget, day: "5000" },
    };
    expect(seatParts("seat:dev", dev(), initial, form, { editableHandle: false })).toEqual([
      {
        type: "updateSeat",
        target: "seat:dev",
        set: [
          { path: ["goal"] },
          { path: ["backstory"], value: "Came from ops" },
          { path: ["token_budget", "day"], value: 5000 },
        ],
      },
    ]);
  });

  test("a rename, the manages list and a schedule toggle are their own parts", () => {
    const data: ConfigRole = {
      name: "Dev",
      manages: ["SRE"],
      schedules: [{ name: "digest", cron: "0 8 * * *", task: "Digest" }],
    };
    const initial = seatForm(data, undefined);
    const form = {
      ...initial,
      name: "Developer",
      manages: ["SRE", "Platform"],
      schedules: { digest: false },
    };
    expect(seatParts("seat:dev", data, initial, form, { editableHandle: false })).toEqual([
      { type: "renameSeat", target: "seat:dev", name: "Developer" },
      { type: "setManages", target: "seat:dev", manages: ["SRE", "Platform"] },
      { type: "setScheduleEnabled", target: "seat:dev", schedule: "digest", enabled: false },
    ]);
  });

  // ONE LINE, AS TYPED: a title is trimmed like a name, and emptying its box
  // removes the key, so a seat with no title has none in the document.
  test("a title is written trimmed, and an emptied title is removed", () => {
    const initial = seatForm(dev(), undefined);
    expect(initial.title).toBe("");
    const titled = { ...initial, title: "  Software Engineer " };
    expect(seatParts("seat:dev", dev(), initial, titled, { editableHandle: false })).toEqual([
      {
        type: "updateSeat",
        target: "seat:dev",
        set: [{ path: ["title"], value: "Software Engineer" }],
      },
    ]);
    const data: ConfigRole = { ...dev(), title: "Software Engineer" };
    const stored = seatForm(data, undefined);
    expect(stored.title).toBe("Software Engineer");
    const cleared = { ...stored, title: "" };
    expect(seatParts("seat:dev", data, stored, cleared, { editableHandle: false })).toEqual([
      { type: "updateSeat", target: "seat:dev", set: [{ path: ["title"] }] },
    ]);
  });

  test("an existing seat's handle is never written, however the form holds it", () => {
    const initial = seatForm(dev(), undefined);
    const form = { ...initial, handle: "renamed" };
    expect(seatParts("seat:dev", dev(), initial, form, { editableHandle: false })).toEqual([]);
    expect(seatParts("new:x", dev(), initial, form, { editableHandle: true })).toEqual([
      { type: "updateSeat", target: "new:x", set: [{ path: ["handle"], value: "renamed" }] },
    ]);
  });

  // ONE PART PER WINDOW, never the whole mapping, so a colleague's ceiling
  // on another window survives an update onto their revision; and a window
  // emptied is that key removed, which is how the engine spells "no ceiling".
  test("a token budget writes each window it changed, and an emptied window is removed", () => {
    const data: ConfigRole = { name: "Dev", token_budget: { day: 100, week: 700 } };
    const initial = seatForm(data, undefined);
    expect(initial.tokenBudget).toEqual({ day: "100", week: "700", month: "" });
    expect(
      seatParts(
        "seat:dev",
        data,
        initial,
        { ...initial, tokenBudget: { day: "", week: "700", month: "40000" } },
        { editableHandle: false },
      ),
    ).toEqual([
      {
        type: "updateSeat",
        target: "seat:dev",
        set: [{ path: ["token_budget", "day"] }, { path: ["token_budget", "month"], value: 40000 }],
      },
    ]);
  });

  // A STORED CEILING THIS FORM REFUSES IS SHOWN AND CAN BE REMOVED. The
  // engine holds an int64, so YAML can store a ceiling above 2^53-1, which
  // the reader refuses. Read as "no value" it would equal an emptied box, and
  // emptying the box could never remove it.
  test("a stored ceiling above 2^53-1 is shown, and emptying its box removes it", () => {
    const huge = 2 ** 60;
    const data: ConfigRole = { name: "Dev", token_budget: { month: huge } };
    const initial = seatForm(data, undefined);
    expect(initial.tokenBudget.month).toBe(String(huge));
    expect(
      seatParts(
        "seat:dev",
        data,
        initial,
        { ...initial, tokenBudget: { ...initial.tokenBudget, month: "" } },
        { editableHandle: false },
      ),
    ).toEqual([
      { type: "updateSeat", target: "seat:dev", set: [{ path: ["token_budget", "month"] }] },
    ]);
    // And left alone, it writes nothing.
    expect(seatParts("seat:dev", data, initial, initial, { editableHandle: false })).toEqual([]);
  });

  test("a ceiling of 0 or a malformed one is refused before Apply, naming the window", () => {
    // A typed 0 is refused before Apply, whatever the document holds:
    // whatever number it holds is shown, so it can be corrected.
    expect(seatForm({ name: "X", token_budget: { day: 0 } }, undefined).tokenBudget.day).toBe("0");
    expect(tokenBudgetError("day", "0")).toBe(
      "A ceiling of 0 is refused: leave it empty for no daily ceiling.",
    );
    expect(tokenBudgetError("week", "12.5")).toBe(
      "Give a whole number of tokens (40000000, or 40M), or leave it empty for no weekly ceiling.",
    );
    expect(tokenBudgetError("month", "-1")).not.toBeUndefined();
    // The ceiling is what a JSON number carries without rounding, and the
    // message names it rather than blaming the engine, which holds an int64.
    expect(tokenBudgetError("month", "99999999999999999999")).toBe(
      "Give a ceiling of at most 9007199254740991, or leave it empty for no monthly ceiling.",
    );
    expect(tokenBudgetError("day", " 42 ")).toBeUndefined();
    expect(tokenBudgetError("day", "")).toBeUndefined();
    expect(tokenBudgetErrors({ day: "0", week: "", month: "x" })).toEqual({
      day: "A ceiling of 0 is refused: leave it empty for no daily ceiling.",
      month:
        "Give a whole number of tokens (40000000, or 40M), or leave it empty for no monthly ceiling.",
    });
  });

  test("a model chain keeps the shape the seat wrote, and a per-phase mapping is not editable", () => {
    expect(llmChain(undefined)).toEqual([]);
    expect(llmChain("fast")).toEqual(["fast"]);
    expect(llmChain(["fast", "smart"])).toEqual(["fast", "smart"]);
    expect(llmChain({ default: "fast", review: ["smart"] })).toBeNull();

    const single: ConfigRole = { name: "A", llm: "fast" };
    const one = seatForm(single, undefined);
    expect(
      seatParts("seat:a", single, one, { ...one, llm: ["smart"] }, { editableHandle: false }),
    ).toEqual([{ type: "updateSeat", target: "seat:a", set: [{ path: ["llm"], value: "smart" }] }]);

    const listed: ConfigRole = { name: "A", llm: ["fast", "smart"] };
    const two = seatForm(listed, undefined);
    expect(
      seatParts("seat:a", listed, two, { ...two, llm: ["smart"] }, { editableHandle: false }),
    ).toEqual([
      { type: "updateSeat", target: "seat:a", set: [{ path: ["llm"], value: ["smart"] }] },
    ]);

    const mapped: ConfigRole = { name: "A", llm: { default: "fast" } };
    const form = seatForm(mapped, undefined);
    expect(seatParts("seat:a", mapped, form, form, { editableHandle: false })).toEqual([]);
  });

  // THE ENGINE REFUSES `fleet:` INSIDE A LIST, so a seat whose field was a
  // list keeps that shape for models and writes a fleet as the scalar it must be.
  test("a fleet is written alone, as a scalar, where the field was a list", () => {
    const listed: ConfigRole = { name: "A", llm: ["fast", "smart"], llm_review: ["smart"] };
    const form = seatForm(listed, undefined);
    expect(
      seatParts(
        "seat:a",
        listed,
        form,
        {
          ...form,
          llm: ["fleet:claude-opus"],
          phaseModels: { ...form.phaseModels, llm_review: ["fleet:claude-opus"] },
        },
        { editableHandle: false },
      ),
    ).toEqual([
      {
        type: "updateSeat",
        target: "seat:a",
        set: [
          { path: ["llm"], value: "fleet:claude-opus" },
          { path: ["llm_review"], value: "fleet:claude-opus" },
        ],
      },
    ]);
  });

  // THE PROJECT IS THE DOCUMENT'S OWN FIELD. No seat and no unit carries a
  // vendor's block for it: the engine refuses `integrations.jira` as an
  // unknown key, so a form that wrote one was refused on every check.
  test("the integration fields write inside the seat's own blocks, and what it owns beside them", () => {
    const initial = seatForm(dev(), undefined);
    const form = {
      ...initial,
      codeAccess: "review",
      githubRepos: ["acme/api"],
      project: " OPS ",
      space: "ENG",
    };
    expect(seatParts("seat:dev", dev(), initial, form, { editableHandle: false })).toEqual([
      {
        type: "updateSeat",
        target: "seat:dev",
        set: [
          { path: ["code", "access"], value: "review" },
          { path: ["integrations", "github", "repos"], value: ["acme/api"] },
          { path: ["project"], value: "OPS" },
          { path: ["space"], value: "ENG" },
        ],
      },
    ]);
  });

  // A seat's project and space are VENDOR-NEUTRAL keys at the top of the seat
  // (`config.Role.Project`, `config.Role.Space`): they name a container on
  // whichever tracker and knowledge base the company runs, the engine's own
  // included. Under `integrations:` they were a block the engine does not
  // have, so the box read empty over a seat's real project and a save that
  // wrote one was refused as an unknown key.
  test("a seat's project and space are read and written at the top of the seat", () => {
    const owner: ConfigRole = { name: "Dev", project: "OPS", space: "DOCS" };
    const initial = seatForm(owner, undefined);
    expect([initial.project, initial.space]).toEqual(["OPS", "DOCS"]);
    const form = { ...initial, project: " SUP ", space: "" };
    expect(seatParts("seat:dev", owner, initial, form, { editableHandle: false })).toEqual([
      {
        type: "updateSeat",
        target: "seat:dev",
        set: [{ path: ["project"], value: "SUP" }, { path: ["space"] }],
      },
    ]);

    // A unit's are the same two keys, at the top of the unit.
    const unit = { name: "Ops", id: "ops", project: "OPS", space: "RUN" };
    const unitInitial = unitForm(unit);
    expect([unitInitial.project, unitInitial.space]).toEqual(["OPS", "RUN"]);
    expect(
      unitParts("unit:ops", unitInitial, { ...unitInitial, space: "OPS" }, { editableKey: false }),
    ).toEqual([
      { type: "updateUnit", target: "unit:ops", set: [{ path: ["space"], value: "OPS" }] },
    ]);
  });

  // HOW AN AGENT IS DRAWN is written a half at a time, so a change of colour
  // leaves the character to whatever the document says, its default included.
  test("an agent's profile icon writes only the half that changed; a person has none", () => {
    // A SEAT THAT CHOSE NOTHING OPENS ON THE LOOK THE RUNNING SEAT IS SERVED.
    const served = { character: "conelet", color: "rose" } as const;
    const initial = seatForm(dev(), served);
    expect(initial.avatar).toEqual(served);
    // NOTHING SERVED AND NOTHING WRITTEN: no look yet, and nothing is written.
    expect(seatForm(dev(), undefined).avatar).toBeNull();
    const recoloured = {
      ...initial,
      avatar: { character: initial.avatar!.character, color: "amber" } as const,
    };
    expect(seatParts("seat:dev", dev(), initial, recoloured, { editableHandle: false })).toEqual([
      {
        type: "updateSeat",
        target: "seat:dev",
        set: [{ path: ["avatar", "color"], value: "amber" }],
      },
    ]);
    const redrawn = { ...initial, avatar: { character: "octlet", color: "blue" } as const };
    expect(seatParts("seat:dev", dev(), initial, redrawn, { editableHandle: false })).toEqual([
      {
        type: "updateSeat",
        target: "seat:dev",
        set: [
          { path: ["avatar", "character"], value: "octlet" },
          { path: ["avatar", "color"], value: "blue" },
        ],
      },
    ]);

    const person: ConfigRole = { name: "Dev", kind: "human", contact: { github_login: "dev" } };
    expect(seatForm(person, undefined).avatar).toBeNull();
  });

  // ONE PART PER CONNECTION, never the whole map: a colleague's account at another app
  // survives an update that only changed this one.
  test("an account at a connected app is written, and taken away, by itself", () => {
    const person: ConfigRole = {
      name: "Dev",
      kind: "human",
      contact: { accounts: { desk: " d-1", old: "o-1" } },
    };
    const initial = seatForm(person, undefined);
    expect(initial.accounts).toEqual({ desk: " d-1", old: "o-1" });
    const parts = (accounts: Record<string, string>) =>
      seatParts("seat:dev", person, initial, { ...initial, accounts }, { editableHandle: false });
    expect(parts({ ...initial.accounts })).toEqual([]);
    expect(parts({ ...initial.accounts, old: "", desk_eu: "d-2 " })).toEqual([
      {
        type: "updateSeat",
        target: "seat:dev",
        set: [
          { path: ["contact", "accounts", "old"], value: undefined },
          { path: ["contact", "accounts", "desk_eu"], value: "d-2" },
        ],
      },
    ]);
  });
});

describe("a unit and the company", () => {
  // A UNIT'S KEY IS ITS IDENTITY: a unit the company holds keeps the one it
  // has, so its form never writes one, while a unit this draft created is
  // given its key until the save.
  test("a key is written only for a unit this draft created", () => {
    const initial = unitForm({ name: "Ops", id: "ops" });
    expect(initial.id).toBe("ops");
    const typed = { ...initial, id: "operations" };
    expect(unitParts("unit:ops", initial, typed, { editableKey: false })).toEqual([]);
    expect(unitParts("new:u1", initial, typed, { editableKey: true })).toEqual([
      { type: "updateUnit", target: "new:u1", set: [{ path: ["id"], value: "operations" }] },
    ]);
  });

  test("a unit's rename, fields, lead and schedule toggle are its parts; clearing the lead names none", () => {
    const unit = fixtureCompany().units![0]!;
    const initial = unitForm(unit);
    expect(initial.schedules).toEqual({ standup: true });
    const form = {
      ...initial,
      name: "Product Engineering",
      purpose: "Build it",
      lead: "",
      space: "ENG",
      schedules: { standup: false },
    };
    expect(unitParts("unit:engineering", initial, form, { editableKey: false })).toEqual([
      { type: "renameUnit", target: "unit:engineering", name: "Product Engineering" },
      {
        type: "updateUnit",
        target: "unit:engineering",
        set: [
          { path: ["purpose"], value: "Build it" },
          { path: ["space"], value: "ENG" },
        ],
      },
      { type: "setLead", target: "unit:engineering" },
      {
        type: "setScheduleEnabled",
        target: "unit:engineering",
        schedule: "standup",
        enabled: false,
      },
    ]);
  });

  // THE PRINCIPLES ARE WRITTEN ON COMPANY › PRINCIPLES: the company's form
  // holds its name alone, so no Apply here can carry a mission, a vision or a
  // policy, a stale copy of one included.
  test("the company's form holds its name and none of its principles", () => {
    const company = {
      ...fixtureCompany(),
      mission: "Make things.",
      vision: "Everywhere",
      policies: ["Be kind."],
    };
    const initial = companyForm(company);
    expect(initial).toEqual({ name: "Acme" });
    expect(companyParts(initial, { name: "Acme Labs" })).toEqual([
      { type: "updateCompany", set: [{ path: ["name"], value: "Acme Labs" }] },
    ]);
  });
});

test("the parts record as one edit that applies what the form says", () => {
  const state = keyedState(fixtureCompany());
  const initial = seatForm(dev(), undefined);
  const form = { ...initial, name: "Developer", goal: "Ship", manages: ["SRE"] };
  const next = builderReducer(state, {
    type: "record",
    intent: editIntent(
      "seat:dev",
      seatParts("seat:dev", dev(), initial, form, { editableHandle: false }),
    ),
  });
  expect(next.log.ops).toHaveLength(1);
  const found = locate(next.draft, "seat:dev");
  expect(found?.kind === "seat" && found.node.data).toMatchObject({
    name: "Developer",
    goal: "Ship",
    manages: ["SRE"],
  });
  expect(editIntent(COMPANY_KEY, [])).toEqual({ type: "edit", target: COMPANY_KEY, intents: [] });
});

// THE ADVANCED FACTS, as the seat's own keys: each written only when its box
// changed, removed when emptied, and a 0 in the executor box kept as the
// setting it is.
describe("a seat's advanced settings", () => {
  test("each is written as the document spells it, and only when it changed", () => {
    const data = { ...dev(), llm_review: "fast" };
    const initial = seatForm(data, undefined);
    expect(initial.phaseModels.llm_review).toEqual(["fast"]);
    expect(seatParts("seat:dev", data, initial, initial, { editableHandle: false })).toEqual([]);
    const form = {
      ...initial,
      phaseModels: { ...initial.phaseModels, llm_review: ["fast", "smart"] },
      placementNode: "node-a",
      placementLabels: ["region=eu", "tier = gpu"],
      pauseTTL: "0",
      maxTurns: "30",
      holdCheck: "3600",
      maxRuns: "2",
      concurrency: "auto",
    };
    const [part] = seatParts("seat:dev", data, initial, form, { editableHandle: false });
    expect(part).toEqual({
      type: "updateSeat",
      target: "seat:dev",
      set: [
        { path: ["llm_review"], value: ["fast", "smart"] },
        { path: ["placement", "node"], value: "node-a" },
        { path: ["placement", "labels"], value: { region: "eu", tier: "gpu" } },
        { path: ["sandbox", "pause_ttl_seconds"], value: 0 },
        { path: ["sandbox", "max_turns"], value: 30 },
        { path: ["sandbox", "hold_check_seconds"], value: 3600 },
        { path: ["sandbox", "max_concurrent_runs"], value: 2 },
        { path: ["sandbox", "concurrency"], value: "auto" },
      ],
    });
  });

  test("a chain written as a per-phase mapping is shown and never written", () => {
    const data = { ...dev(), llm_review: { plan: "smart" } } as unknown as ConfigRole;
    const initial = seatForm(data, undefined);
    expect(initial.phaseModels.llm_review).toBeNull();
    expect(seatParts("seat:dev", data, initial, initial, { editableHandle: false })).toEqual([]);
  });

  test("a label that is not key=value, or names a key twice, and a number that is not whole are refused", () => {
    expect(placementLabelsError(["region=eu"])).toBeUndefined();
    expect(placementLabelsError(["region"])).toMatch(/write it as key=value/);
    expect(placementLabelsError(["a=1", "a=2"])).toMatch(/named twice/);
    expect(wholeNumberError("")).toBeUndefined();
    expect(wholeNumberError("0")).toBeUndefined();
    expect(wholeNumberError("1.5")).toMatch(/whole number/);
    expect(holdCheckError("")).toBeUndefined();
    expect(holdCheckError("60")).toBeUndefined();
    expect(holdCheckError("86400")).toBeUndefined();
    expect(holdCheckError("59")).toMatch(/from 60 to 86400/);
    expect(holdCheckError("0")).toMatch(/from 60 to 86400/);
    expect(holdCheckError("86401")).toMatch(/from 60 to 86400/);
  });
});
