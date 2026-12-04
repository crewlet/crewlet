/**
 * A plan step's scope as the tab that started it holds it, in session
 * storage: a report nobody answered is noted beside its scope until the
 * turn's next read decides it, and anything storage holds that is not a note
 * for a scope held is none.
 */

import { beforeEach, expect, test } from "vitest";
import { STORAGE_KEYS } from "~/lib/storage.ts";
import {
  bindTurn,
  holdScope,
  noteConfirmed,
  noteUnconfirmed,
  releaseScope,
  unconfirmedOf,
} from "./scopes.ts";

const scope = "6f1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";

/** Hold `scopeId` for the turn `t1`, as a plan step's start does. */
function holdForT1(scopeId = scope): void {
  holdScope({ scopeId, kind: "app_store_connect", upload: null });
  bindTurn(scopeId, "c1", "t1");
}

/** What session storage holds of the tab's scopes, as written. */
function stored(): { held: Record<string, unknown>; unconfirmed?: Record<string, unknown> } {
  return JSON.parse(sessionStorage.getItem(STORAGE_KEYS.desktopScopes) ?? "{}");
}

beforeEach(() => sessionStorage.clear());

// THE NOTE GOES WITH ITS SCOPE: kept in session storage so a reload's read
// decides it, dropped once the engine moved the call's step on (and only for
// that step), once the scope is let go, and by a new hold of the same id. A
// call whose step the tab never saw is no note. Storage is untrusted: a note
// for a scope not held, and a step or a map that is not one, read as none.
// Mutation: keep the note when the scope is released, and a later hold of
// the scope is read as a report nobody answered.
test("a scope's unconfirmed note goes with the scope, and storage that is not one is none", () => {
  holdForT1();
  noteUnconfirmed(scope, "s7");
  expect(unconfirmedOf("t1")).toEqual([{ scopeId: scope, step: "s7" }]);
  expect(stored().unconfirmed).toEqual({ [scope]: "s7" });
  expect(unconfirmedOf("t2")).toEqual([]);

  noteConfirmed(scope, "s9");
  expect(unconfirmedOf("t1")).toEqual([{ scopeId: scope, step: "s7" }]);
  noteConfirmed(scope, "s7");
  expect(unconfirmedOf("t1")).toEqual([]);

  noteUnconfirmed(scope, "");
  expect(stored().unconfirmed).toEqual({});

  noteUnconfirmed(scope, "s7");
  releaseScope(scope);
  expect(stored().unconfirmed).toEqual({});
  holdForT1();
  expect(unconfirmedOf("t1")).toEqual([]);

  noteUnconfirmed(scope, "s7");
  holdScope({ scopeId: scope, kind: "app_store_connect", upload: null });
  bindTurn(scope, "c1", "t1");
  expect(unconfirmedOf("t1")).toEqual([]);

  noteUnconfirmed("ad1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f", "s3");
  expect(stored().unconfirmed).toEqual({});

  const held = stored().held;
  for (const unconfirmed of [
    { "ad1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f": "s3" },
    { [scope]: "" },
    { [scope]: 7 },
    { [scope]: null },
    ["s7"],
    "s7",
  ]) {
    sessionStorage.setItem(
      STORAGE_KEYS.desktopScopes,
      JSON.stringify({ held, ended: [], unconfirmed }),
    );
    expect(unconfirmedOf("t1"), JSON.stringify(unconfirmed)).toEqual([]);
  }
  sessionStorage.setItem(
    STORAGE_KEYS.desktopScopes,
    JSON.stringify({ held, ended: [], unconfirmed: { [scope]: "s0" } }),
  );
  expect(unconfirmedOf("t1")).toEqual([{ scopeId: scope, step: "s0" }]);
});
