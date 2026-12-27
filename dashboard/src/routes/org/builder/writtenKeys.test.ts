// @vitest-environment node
/**
 * Every key the builder writes is one the engine takes.
 *
 * The engine refuses a document holding a key it does not know, so a key it
 * drops while a card here still writes it leaves a draft nobody can save. Each
 * case changes ONE field, sends what a save would send, and holds its keys
 * against the schema the engine generates. The changed forms are whole typed
 * values, so a new field does not compile until it is changed here too.
 */

import { describe, expect, test } from "vitest";
import type { CompanyDocument } from "~/protocol/index.ts";
import {
  companyForm,
  companyParts,
  editIntent,
  seatForm,
  seatParts,
  unitForm,
  unitParts,
  type CompanyForm,
  type SeatForm,
  type UnitForm,
} from "./editorForm.ts";
import { buildPatch, toDocument } from "./model/document.ts";
import { locate } from "./model/draft.ts";
import { COMPANY_KEY, type NodeKey } from "./model/keys.ts";
import type { EditPartIntent, Intent } from "./model/operations.ts";
import { INITIAL_BUILDER, recordIntent, type BuilderState } from "./model/reducer.ts";
import { templateIntent, type TemplateOptions } from "./model/templates.ts";
import { countingKeys, TRIAGE } from "./model/testkit.ts";
import { keysRefused } from "./schemaKeys.ts";
import { keyedState, run } from "./testState.ts";

const base = (): CompanyDocument => ({
  name: "Acme",
  integrations: {
    github: {},
    gitlab: { provisioning: {} },
    desk: { settings: { triage: "seat" } },
  },
});
const SCHEDULE = { name: "digest", cron: "0 8 * * *", task: "Digest" };
const SEAT: NodeKey = "new:seat";
const UNIT: NodeKey = "new:unit";

function recorded(state: BuilderState, intent: Intent): BuilderState {
  const answer = recordIntent(state, intent);
  if (!answer.ok) throw new Error(`${intent.type}: ${answer.message}`);
  return run(state, { type: "record", intent });
}

/** A draft with a new unit and a new seat, whose handle and key may still change. */
const start = (): BuilderState => {
  const placement = { parent: COMPANY_KEY, after: null };
  const withUnit = recorded(keyedState(base()), {
    type: "addUnit",
    key: UNIT,
    placement,
    data: { name: "Unit", id: "unit", schedules: [SCHEDULE] },
  });
  return recorded(withUnit, {
    type: "addSeat",
    key: SEAT,
    placement,
    data: { name: "Seat", handle: "seat", schedules: [SCHEDULE] },
  });
};

/** What a save of `state` sends, held against the schema. */
const refusedOf = (state: BuilderState): string[] =>
  keysRefused(buildPatch(base(), toDocument(state.draft).document));

const COMPANY: CompanyForm = { name: "Acme Labs" };

const CHANGED_UNIT: UnitForm = {
  name: "Platform",
  id: "platform",
  type: "team",
  purpose: "Run it",
  lead: "seat",
  goals: ["Stay up"],
  channel: "C0PLATFORM",
  knowledge: ["Runbooks"],
  project: "PLAT",
  space: "PLAT",
  schedules: { digest: false },
};

const CHANGED_SEAT: SeatForm = {
  name: "Developer",
  title: "Engineer",
  handle: "developer",
  email: "dev@example.com",
  goal: "Ship",
  backstory: "Joined early",
  responsibilities: ["Build"],
  guidelines: ["Be kind"],
  manages: ["unit"],
  contact: {
    slack_user_id: "U0FOUNDER",
    atlassian_account_id: "account",
    github_login: "dev",
    gitlab_username: "dev",
  },
  accounts: { desk: "d-1" },
  availability: "Weekdays",
  avatar: { character: "octlet", color: "blue" },
  llm: ["fast", "smart"],
  tokenBudget: { day: "1M", week: "2M", month: "3M" },
  schedules: { digest: false },
  codeAccess: "review",
  githubRepos: ["acme/backend"],
  project: "DEV",
  space: "DEV",
  phaseModels: { llm_review: ["smart"], llm_intake: ["fast"] },
  placementNode: "node-1",
  placementLabels: ["zone=eu"],
  pauseTTL: "60",
  maxTurns: "40",
  holdCheck: "120",
  maxRuns: "3",
  concurrency: "auto",
};

/** Each field of `form` alone, over `initial`. */
const oneAtATime = <F extends object>(initial: F, form: F): [string, F][] =>
  (Object.keys(form) as (keyof F & string)[]).map((k) => [k, { ...initial, [k]: form[k] }]);

const dataOf = <K extends "seat" | "unit">(state: BuilderState, key: NodeKey, kind: K) => {
  const found = locate(state.draft, key);
  if (found?.kind !== kind) throw new Error(`no ${kind} ${key}`);
  return found.node.data;
};

/** The save after an edit whose parts are `parts`, which must say something. */
function editRefused(target: NodeKey, parts: readonly EditPartIntent[]): string[] {
  expect(parts, "changing the field writes nothing").not.toEqual([]);
  return refusedOf(recorded(start(), editIntent(target, parts)));
}

describe("every key the builder writes is in the company schema", () => {
  const seat = dataOf(start(), SEAT, "seat") as Parameters<typeof seatForm>[0];
  const seatStart = seatForm(seat, undefined);
  test.each(oneAtATime(seatStart, CHANGED_SEAT))("a seat's %s", (_, form) => {
    const parts = seatParts(SEAT, seat, seatStart, form, { editableHandle: true });
    expect(editRefused(SEAT, parts)).toEqual([]);
  });

  const unitStart = unitForm(dataOf(start(), UNIT, "unit") as Parameters<typeof unitForm>[0]);
  test.each(oneAtATime(unitStart, CHANGED_UNIT))("a unit's %s", (_, form) => {
    expect(editRefused(UNIT, unitParts(UNIT, unitStart, form, { editableKey: true }))).toEqual([]);
  });

  const companyStart = companyForm(base());
  test.each(oneAtATime(companyStart, COMPANY))("the company's %s", (_, form) => {
    expect(editRefused(COMPANY_KEY, companyParts(companyStart, form))).toEqual([]);
  });

  test("a setting that names a seat", () => {
    const state = recorded(start(), {
      type: "remove",
      target: SEAT,
      reassign: [{ holder: COMPANY_KEY, path: TRIAGE, handle: "none" }],
    });
    expect(buildPatch(base(), toDocument(state.draft).document).integrations).toBeDefined();
    expect(refusedOf(state)).toEqual([]);
  });

  const founder = { name: "Ada", identity: "github_login", value: "ada" } as const;
  const templates: TemplateOptions[] = [
    { template: "empty", name: "Acme", founder },
    { template: "new_company", name: "Acme", founder },
    { template: "established_company", name: "Acme", founder, leads: "people" },
    { template: "established_company", name: "Acme", founder, leads: "agents" },
  ];
  test.each(templates)("the template $template, leads $leads", (options) => {
    const built = templateIntent(options, countingKeys());
    if (!built.ok) throw new Error(built.message);
    const empty = run(INITIAL_BUILDER, {
      type: "load",
      mode: "create",
      document: null,
      revision: null,
    });
    const { document } = toDocument(recorded(empty, built.intent).draft);
    expect(document.roles?.length).toBeGreaterThan(0);
    expect(keysRefused(document)).toEqual([]);
  });
});

test("the check names a key the engine does not take, at any depth", () => {
  expect(
    keysRefused({
      nope: 1,
      integrations: { gitlab: { provisioning: { access_levels: { dev: "developer" } } } },
      units: [
        { name: "U", roles: [{ name: "S", nope: true, placement: { labels: { any: "x" } } }] },
      ],
    }),
  ).toEqual(["nope", "integrations.gitlab.provisioning.access_levels", "units.0.roles.0.nope"]);
});
