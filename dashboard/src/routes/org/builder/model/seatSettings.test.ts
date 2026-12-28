/**
 * The settings outside the chart that name a seat or a unit, through the edits
 * that take one away or give it another name (`seatSettings.ts`).
 */

import { describe, expect, test } from "vitest";
import type { CompanyDocument, SeatSetting } from "~/protocol/index.ts";
import { deriveChanges } from "./changes.ts";
import { buildPatch, fromDocument, toDocument } from "./document.ts";
import type { Draft } from "./draft.ts";
import { getPath } from "./json.ts";
import { COMPANY_KEY } from "./keys.ts";
import { apply, evaluate, intentOf, record, type Intent } from "./operations.ts";
import { isOperation } from "./persistence.ts";
import { fixtureDerived } from "./testkit.ts";

const row = (
  path: SeatSetting["path"],
  holds: SeatSetting["holds"],
  needs: number,
  list = true,
): SeatSetting => ({
  path,
  per_seat: false,
  subject: "S",
  label: path.join("."),
  holds,
  needs,
  list,
});

const SEATS = ["mcp_servers", 0, "access", "seats"];
const UNITS = ["mcp_servers", 0, "access", "units"];
const APPROVERS = ["integrations", "desk", "approvers"];
const DELEGATES = ["delegated_decisions", "rules", 0, "delegates"];
const OWNER = ["code", "repos", 0, "owner", "unit"];

const ROWS = [
  row(SEATS, "agent", 0),
  row(UNITS, "unit", 0),
  row(APPROVERS, "human", 0),
  row(DELEGATES, "agent", 2),
  row(OWNER, "unit", 1, false),
];

const company = (): CompanyDocument => ({
  name: "X",
  integrations: { desk: { approvers: ["pat", "kim"] } },
  mcp_servers: [{ name: "docs", access: { seats: ["ada"], units: ["web"] } }],
  delegated_decisions: { rules: [{ delegates: ["ada", "bob"] }] },
  code: { repos: [{ name: "site", owner: { unit: "Web Team" } }] },
  roles: [
    { name: "Ada", handle: "ada" },
    { name: "Cleo", handle: "cleo" },
    { name: "Pat", handle: "pat", kind: "human" },
    { name: "Kim", handle: "kim", kind: "human" },
  ],
  units: [
    { name: "Web Team", id: "web", roles: [{ name: "Bob", handle: "bob" }] },
    { name: "Ops", id: "ops" },
  ],
});

const run = (draft: Draft, intent: Intent) => {
  const answer = record(draft, intent);
  if (!answer.ok) throw new Error(answer.message);
  return { op: answer.op, ...apply(draft, answer.op) };
};
const at = (draft: Draft, path: SeatSetting["path"]) => getPath(toDocument(draft).document, path);
const loaded = (doc = company()) => fromDocument(doc, ROWS);

describe("a removal", () => {
  test("takes the seat off a list that can do without it, and reports it", () => {
    const { draft, report } = run(loaded(), { type: "remove", target: "seat:pat" });
    expect(at(draft, APPROVERS)).toEqual(["kim"]);
    expect(report.cleared).toEqual([
      {
        kind: "setting",
        subject: "S: integrations.desk.approvers",
        holder: COMPANY_KEY,
        from: "pat",
      },
    ]);
  });

  // An absent `access` is every agent, so what a removal empties stays.
  test("leaves an emptied list where it stands", () => {
    const reassign = [{ holder: COMPANY_KEY, path: DELEGATES, from: "ada", handle: "cleo" }];
    const { draft } = run(loaded(), { type: "remove", target: "seat:ada", reassign });
    expect(at(draft, ["mcp_servers", 0])).toEqual({
      name: "docs",
      access: { seats: [], units: ["web"] },
    });
    expect(at(draft, DELEGATES)).toEqual(["cleo", "bob"]);
  });

  test("keeps a name nobody took over where the setting can't do without it", () => {
    const { draft, report } = run(loaded(), { type: "remove", target: "seat:bob" });
    expect(at(draft, DELEGATES)).toEqual(["ada", "bob"]);
    expect(report.cleared).toEqual([]);
  });

  test("takes a unit as it takes a seat, by its key and by its name", () => {
    const { draft } = run(loaded(), {
      type: "remove",
      target: "unit:web",
      reassign: [
        { holder: COMPANY_KEY, path: DELEGATES, from: "bob" },
        { holder: COMPANY_KEY, path: OWNER, from: "Web Team", handle: "ops" },
      ],
    });
    expect(at(draft, UNITS)).toEqual([]);
    expect(at(draft, DELEGATES)).toEqual(["ada"]);
    expect(at(draft, OWNER)).toBe("ops");
  });

  test("is recorded again from its intent as it was", () => {
    const reassign = [{ holder: COMPANY_KEY, path: DELEGATES, from: "bob", handle: "cleo" }];
    const { op } = run(loaded(), { type: "remove", target: "seat:bob", reassign });
    expect(run(loaded(), intentOf(op)).op).toEqual(op);
  });

  test("is saved as what it changed, kept with its draft, and reviewed once", () => {
    const base = loaded();
    const { draft, op, report } = run(base, {
      type: "remove",
      target: "seat:bob",
      reassign: [{ holder: COMPANY_KEY, path: DELEGATES, from: "bob", handle: "cleo" }],
    });
    const patch = buildPatch(company(), toDocument(draft));
    expect(Object.keys(patch).sort()).toEqual(["delegated_decisions", "units"]);
    expect(isOperation(JSON.parse(JSON.stringify(op)))).toBe(true);
    expect(report.cleared).toEqual([]);

    const gone = run(base, { type: "remove", target: "seat:pat" });
    const changes = deriveChanges({
      base: { draft: base, derived: fixtureDerived(company()) },
      next: { draft: gone.draft, derived: fixtureDerived(toDocument(gone.draft).document) },
      ops: [gone.op],
      reports: [gone.report],
    });
    expect(changes.clearedReferences).toEqual([]);
    expect(changes.seatSettings).toEqual([
      { subject: "S: integrations.desk.approvers", before: "@pat, @kim", after: "@kim" },
    ]);
  });

  test("applies to a list others joined since, and conflicts once the name has gone from it", () => {
    const reassign = [{ holder: COMPANY_KEY, path: DELEGATES, from: "bob", handle: "cleo" }];
    const { op } = run(loaded(), { type: "remove", target: "seat:bob", reassign });
    const since = (delegates: string[]) => {
      const doc = company();
      doc.delegated_decisions = { rules: [{ delegates }] };
      return loaded(doc);
    };
    expect(evaluate(since(["bob", "ada"]), op)).toEqual({ kind: "applies" });
    expect(evaluate(since(["ada"]), op)).toMatchObject({
      kind: "conflict",
      conflicts: [{ base: "bob", theirs: "ada", mine: "cleo" }],
    });
  });
});

describe("another identity", () => {
  test("a replaced seat's new handle takes its place in every list", () => {
    const { draft } = run(loaded(), {
      type: "replaceSeat",
      target: "seat:ada",
      key: "new:a",
      handle: "ada-two",
    });
    expect(at(draft, SEATS)).toEqual(["ada-two"]);
    expect(at(draft, DELEGATES)).toEqual(["ada-two", "bob"]);
  });

  test("a renamed unit is still what a setting that held its name names", () => {
    const { draft } = run(loaded(), { type: "renameUnit", target: "unit:web", name: "Site" });
    expect(at(draft, OWNER)).toBe("web");
    expect(at(draft, UNITS)).toEqual(["web"]);
  });
});
