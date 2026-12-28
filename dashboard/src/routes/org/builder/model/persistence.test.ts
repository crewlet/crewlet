// @vitest-environment node
/**
 * Keeping the operation log across a reload.
 *
 * What these protect: only the log is kept, under one key; everything this
 * build records reads back, and anything else (a wrong version, an unknown or
 * reshaped operation, an edit written around its own operation's rules, a
 * template in edit mode) is discarded whole; storage that refuses is reported
 * rather than thrown; a draft over the cap is not kept; and what a restored
 * draft offers depends on the mode and revision it meets.
 */

import { describe, expect, test } from "vitest";
import { EMPTY_DRAFT, type Draft } from "./draft.ts";
import { fromDocument } from "./document.ts";
import { apply, record, OPERATIONS_VERSION, type Intent, type Operation } from "./operations.ts";
import { EMPTY_LOG } from "./history.ts";
import {
  DRAFT_STORAGE_KEY,
  MAX_KEPT_OPERATIONS,
  clearDraft,
  isOperation,
  keepDraft,
  keptScope,
  markPendingWrite,
  parseKeptDraft,
  persistencePlan,
  restoreDraft,
  restoreOffer,
  type DraftStorage,
  type KeptDraft,
} from "./persistence.ts";
import { templateIntent } from "./templates.ts";
import { countingKeys, fixtureCompany, fixtureSeatSettings, TRIAGE } from "./testkit.ts";

class MemoryStorage implements DraftStorage {
  readonly items = new Map<string, string>();
  getItem(key: string) {
    return this.items.get(key) ?? null;
  }
  setItem(key: string, value: string) {
    this.items.set(key, value);
  }
  removeItem(key: string) {
    this.items.delete(key);
  }
}

class RefusingStorage implements DraftStorage {
  getItem(): string | null {
    throw new DOMException("The operation is insecure.", "SecurityError");
  }
  setItem(): void {
    throw new DOMException("The quota has been exceeded.", "QuotaExceededError");
  }
  removeItem(): void {
    throw new DOMException("The operation is insecure.", "SecurityError");
  }
}

/**
 * One operation of every type this build records, from the fixture company.
 * A renamed node keeps its key, so the later operations on `seat:dev` and
 * `unit:sales` address the renamed seat and unit.
 */
function everyOperation(): Operation[] {
  const doc = fixtureCompany();
  let draft: Draft = fromDocument(doc, fixtureSeatSettings(doc));
  const ops: Operation[] = [];
  const intents: Intent[] = [
    {
      type: "addUnit",
      key: "new:u1",
      placement: { parent: "company", after: null },
      data: { name: "Legal", id: "legal" },
    },
    {
      type: "addSeat",
      key: "new:s1",
      placement: { parent: "new:u1", after: null },
      data: { name: "Counsel", handle: "counsel" },
    },
    { type: "renameSeat", target: "seat:dev", name: "Developer" },
    { type: "renameUnit", target: "unit:sales", name: "Revenue" },
    {
      type: "move",
      target: "seat:designer",
      to: { parent: "unit:platform", after: null },
      clearLeads: [],
    },
    { type: "reorder", target: "seat:dev", to: { parent: "unit:engineering", after: null } },
    {
      type: "updateSeat",
      target: "seat:sre",
      set: [{ path: ["goal"], value: "Automate" }],
    },
    { type: "updateUnit", target: "unit:platform", set: [{ path: ["purpose"], value: "Run it" }] },
    { type: "setLead", target: "unit:sales", lead: "account-executive" },
    { type: "setManages", target: "seat:ceo", manages: ["engineering"] },
    { type: "setScheduleEnabled", target: "unit:engineering", schedule: "standup", enabled: false },
    { type: "updateCompany", set: [{ path: ["name"], value: "Acme Labs" }] },
    {
      type: "edit",
      target: "seat:sre",
      intents: [
        { type: "renameSeat", target: "seat:sre", name: "Reliability Engineer" },
        { type: "updateSeat", target: "seat:sre", set: [{ path: ["goal"], value: "Automate it" }] },
      ],
    },
    {
      type: "remove",
      target: "seat:sre",
      reassign: [{ holder: "company", path: TRIAGE, from: "sre", handle: "dev" }],
    },
    { type: "remove", target: "unit:sales" },
    { type: "replaceSeat", target: "seat:dev", key: "new:s2", handle: "developer" },
  ];
  for (const intent of intents) {
    const result = record(draft, intent);
    if (!result.ok) throw new Error(`${intent.type}: ${result.message}`);
    ops.push(result.op);
    draft = apply(draft, result.op).draft;
  }
  return ops;
}

function templateOperation(): Operation {
  const built = templateIntent({ template: "new_company", name: "Acme" }, countingKeys());
  if (!built.ok) throw new Error(built.message);
  const result = record(EMPTY_DRAFT, built.intent);
  if (!result.ok) throw new Error(result.message);
  return result.op;
}

const companyEdit = everyOperation().find((op) => op.type === "updateCompany")!;

const kept = (overrides: Partial<KeptDraft> = {}): KeptDraft => ({
  v: OPERATIONS_VERSION,
  mode: "edit",
  baseRevision: "rev-1",
  ops: [],
  undone: [],
  savedAt: 1_700_000_000_000,
  ...overrides,
});

describe("isOperation", () => {
  test("accepts every operation type this build records, after a trip through JSON", () => {
    const ops = [...everyOperation(), templateOperation()];
    const types = new Set(ops.map((op) => op.type));
    expect(types.size).toBe(16);
    for (const op of ops) expect(isOperation(JSON.parse(JSON.stringify(op))), op.type).toBe(true);
  });

  test("refuses anything reshaped", () => {
    const [addUnit, addSeat] = everyOperation();
    expect(isOperation({ ...addUnit, extra: 1 })).toBe(false);
    expect(isOperation({ ...addSeat, key: "seat:not-minted" })).toBe(false);
    expect(isOperation({ ...addSeat, placement: { parent: "company" } })).toBe(false);
    expect(isOperation({ type: "renameEverything" })).toBe(false);
    // An edit holds only the changes an editor makes, each in its own shape.
    const edit = everyOperation().find((op) => op.type === "edit")!;
    const remove = everyOperation().find((op) => op.type === "remove")!;
    expect(isOperation({ ...edit, ops: [remove, remove] })).toBe(false);
    expect(isOperation({ ...edit, ops: [edit, edit] })).toBe(false);
    expect(isOperation({ ...edit, ops: [{ ...addSeat, key: "seat:x" }] })).toBe(false);
    expect(isOperation(null)).toBe(false);
  });
});

describe("keeping and restoring", () => {
  test("only the log is kept, under one key, and reads back whole", () => {
    const storage = new MemoryStorage();
    const ops = everyOperation();
    const value = kept({ ops: ops.slice(0, 5), undone: ops.slice(5, 7) });
    expect(keepDraft(storage, value)).toBe("kept");
    expect([...storage.items.keys()]).toEqual([DRAFT_STORAGE_KEY]);
    expect(Object.keys(JSON.parse(storage.items.get(DRAFT_STORAGE_KEY)!)).sort()).toEqual([
      "baseRevision",
      "mode",
      "ops",
      "savedAt",
      "undone",
      "v",
    ]);
    expect(restoreDraft(storage)).toEqual({ kind: "restored", kept: value });
    expect(clearDraft(storage)).toBe("cleared");
    expect(restoreDraft(storage)).toEqual({ kind: "none" });
  });

  test("anything this build cannot replay is discarded whole and removed", () => {
    const cases: [string, unknown][] = [
      ["not JSON", "{"],
      ["another version", kept({ v: OPERATIONS_VERSION + 1 })],
      // Version 2 could hold a change to the company's principles, which
      // only Company › Principles writes now.
      ["an older version", kept({ v: OPERATIONS_VERSION - 1 })],
      [
        "a change to the principles",
        kept({ ops: [{ type: "updateCompany", changes: [{ path: ["mission"], after: "x" }] }] }),
      ],
      ["an unknown mode", { ...kept(), mode: "merge" }],
      ["an edit without its revision", kept({ baseRevision: null })],
      ["a create with a revision", kept({ mode: "create", baseRevision: "rev-1" })],
      ["an extra key", { ...kept(), document: { name: "leaked" } }],
      ["a template in edit mode", kept({ ops: [templateOperation()] })],
      [
        "a rename written as an edit",
        kept({
          ops: [
            {
              type: "updateSeat",
              target: "seat:dev",
              changes: [{ path: ["name"], after: "X" }],
            },
          ],
        }),
      ],
      [
        "over the cap",
        kept({ ops: Array.from({ length: MAX_KEPT_OPERATIONS + 1 }, () => companyEdit) }),
      ],
    ];
    for (const [label, value] of cases) {
      const storage = new MemoryStorage();
      storage.setItem(DRAFT_STORAGE_KEY, typeof value === "string" ? value : JSON.stringify(value));
      expect(restoreDraft(storage), label).toEqual({ kind: "discarded" });
      expect(storage.items.size, label).toBe(0);
    }
    expect(
      parseKeptDraft(kept({ mode: "create", baseRevision: null, ops: [templateOperation()] })),
    ).toBeDefined();
  });

  test("a draft over the cap is not kept, and a kept one it replaces is removed", () => {
    const storage = new MemoryStorage();
    keepDraft(storage, kept({ ops: everyOperation().slice(0, 1) }));
    const big = kept({ ops: Array.from({ length: MAX_KEPT_OPERATIONS + 1 }, () => companyEdit) });
    expect(keepDraft(storage, big)).toBe("too_large");
    expect(storage.items.size).toBe(0);
  });

  test("storage that refuses is reported, never thrown, and missing storage says so", () => {
    const refusing = new RefusingStorage();
    expect(keepDraft(refusing, kept())).toBe("refused");
    expect(restoreDraft(refusing)).toEqual({ kind: "refused" });
    expect(clearDraft(refusing)).toBe("refused");
    expect(keepDraft(null, kept())).toBe("unavailable");
    expect(restoreDraft(null)).toEqual({ kind: "unavailable" });
  });
});

// THE UNIT A KEPT DRAFT WAS MADE OF is read before the builder knows which
// unit to open, and decides nothing: an unreadable draft stays stored for the
// restore that discards it and says so.
describe("keptScope", () => {
  test("names a lead's unit, nothing for a company's, and leaves an unreadable draft alone", () => {
    const storage = new MemoryStorage();
    keepDraft(storage, kept({ scope: "ops" }));
    expect(keptScope(storage)).toBe("ops");
    keepDraft(storage, kept());
    expect(keptScope(storage)).toBeNull();
    storage.setItem(DRAFT_STORAGE_KEY, "{");
    expect(keptScope(storage)).toBeNull();
    expect(storage.items.get(DRAFT_STORAGE_KEY)).toBe("{");
    expect(keptScope(new RefusingStorage())).toBeNull();
    expect(keptScope(null)).toBeNull();
  });
});

describe("restoreOffer", () => {
  test("keep or discard on the same revision, update when it moved, discard when the mode changed", () => {
    const edit = { mode: "edit" as const, revision: "rev-1", scope: null };
    expect(restoreOffer(kept(), edit)).toEqual({ kind: "keep_or_discard" });
    expect(restoreOffer(kept(), { ...edit, revision: "rev-2" })).toEqual({
      kind: "update",
      from: "rev-1",
      to: "rev-2",
    });
    expect(restoreOffer(kept(), { mode: "create", revision: null, scope: null })).toEqual({
      kind: "discard_mode_changed",
      kept: "edit",
      loaded: "create",
    });
    expect(restoreOffer(kept({ mode: "create", baseRevision: null }), edit)).toMatchObject({
      kind: "discard_mode_changed",
    });
  });

  // A LEAD'S DRAFT IS ONE UNIT'S. Its log names that unit's nodes and was
  // recorded against that unit's document, so it is never replayed onto the
  // company's draft or another unit's.
  test("a draft of one unit is offered only for that unit", () => {
    const edit = { mode: "edit" as const, revision: "rev-1" };
    expect(restoreOffer(kept({ scope: "platform" }), { ...edit, scope: "platform" })).toEqual({
      kind: "keep_or_discard",
    });
    expect(restoreOffer(kept({ scope: "platform" }), { ...edit, scope: "tooling" })).toEqual({
      kind: "discard_scope_changed",
    });
    expect(restoreOffer(kept({ scope: "platform" }), { ...edit, scope: null })).toEqual({
      kind: "discard_scope_changed",
    });
    expect(restoreOffer(kept(), { ...edit, scope: "platform" })).toEqual({
      kind: "discard_scope_changed",
    });
  });
});

describe("persistencePlan", () => {
  test("keeps a log, and clears when there is none or the tab may have changed hands", () => {
    const ops = everyOperation().slice(0, 2);
    const state = {
      mode: "edit" as const,
      scope: null,
      baseRevision: "rev-1",
      log: { ops, undone: [] },
      keep: true,
      write: null,
    };
    expect(persistencePlan(state, 42)).toEqual({
      action: "keep",
      kept: kept({ ops, savedAt: 42 }),
    });
    expect(persistencePlan({ ...state, keep: false }, 42)).toEqual({ action: "clear" });
    expect(persistencePlan({ ...state, log: EMPTY_LOG }, 42)).toEqual({ action: "clear" });
    // A save of the log that is out travels with it.
    expect(persistencePlan({ ...state, write: "write-0001" }, 42)).toEqual({
      action: "keep",
      kept: kept({ ops, savedAt: 42, write: "write-0001" }),
    });
    // A lead's draft keeps the unit it is about.
    expect(persistencePlan({ ...state, scope: "platform" }, 42)).toEqual({
      action: "keep",
      kept: kept({ ops, savedAt: 42, scope: "platform" }),
    });
  });
});

describe("a save of the kept log whose answer may be lost", () => {
  test("is marked on the kept log before it goes, and the mark is cleared once it is known", () => {
    const storage = new MemoryStorage();
    const draft = kept({ ops: everyOperation().slice(0, 1) });
    expect(keepDraft(storage, draft)).toBe("kept");
    expect(markPendingWrite(storage, "write-0001")).toBe("kept");
    expect(restoreDraft(storage)).toEqual({
      kind: "restored",
      kept: { ...draft, write: "write-0001" },
    });
    expect(markPendingWrite(storage, null)).toBe("kept");
    expect(restoreDraft(storage)).toEqual({ kind: "restored", kept: draft });
  });

  // A log no storage holds is never offered again, so no lost answer could
  // replay it; storage that refuses says so rather than pretending.
  test("marks nothing where no draft is kept, and says when storage refuses", () => {
    expect(markPendingWrite(new MemoryStorage(), "write-0001")).toBe("cleared");
    expect(markPendingWrite(null, "write-0001")).toBe("unavailable");
    expect(markPendingWrite(new RefusingStorage(), "write-0001")).toBe("refused");
  });

  test("a mark that is not a write id is not a draft this build kept", () => {
    const storage = new MemoryStorage();
    storage.setItem(
      DRAFT_STORAGE_KEY,
      JSON.stringify({ ...kept({ ops: everyOperation().slice(0, 1) }), write: "not one" }),
    );
    expect(restoreDraft(storage)).toEqual({ kind: "discarded" });
  });
});
