/**
 * What a status says of a finding: only what the engine wrote. A gateway's
 * 409 or 412 is no target that moved, no finding to check again first and no
 * run already going.
 */

import { afterEach, expect, test, vi } from "vitest";

import { RestError } from "~/protocol/rest.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { runNow } from "./api.ts";
import {
  failureWords,
  MovedSinceRecheck,
  recheck,
  RecheckFirst,
  reportApplied,
  sendFix,
} from "./apply.ts";

afterEach(() => {
  vi.unstubAllGlobals();
});

/** Every request answered with `status`, the engine's mark on it or not. */
function answering(status: number, marked: boolean) {
  const body = { error: "conflict", message: "It moved." };
  vi.stubGlobal(
    "fetch",
    vi.fn(async () =>
      marked ? engineJson(body, status) : new Response(JSON.stringify(body), { status }),
    ),
  );
}

const send = { method: "PUT", path: "/config", headers: {}, body: {} } as never;

// A STATUS IS THE ENGINE'S ONLY WITH ITS MARK ([RestError.unanswered]): the
// gateway's is the failure it is, said as who answered, and the engine's is
// read as before.
// Mutation: read the status before asking whose answer it is, and the
// gateway's 412 reads as a moved target, its 409 as a finding to check first,
// a finding to read again and a run already going.
test("a gateway's 409 or 412 is no move, no re-check and no run going", async () => {
  answering(412, false);
  const sent: unknown = await sendFix(send).catch((err: unknown) => err);
  expect(sent).toBeInstanceOf(RestError);
  expect(failureWords(sent)).toBe("Something in front of the engine answered 412.");
  answering(409, false);
  await expect(reportApplied("f-1", "d")).rejects.toBeInstanceOf(RestError);
  const read = vi.fn();
  await expect(recheck("f-1", 0, read)).rejects.toBeInstanceOf(RestError);
  expect(read).not.toHaveBeenCalled();
  await expect(runNow()).rejects.toBeInstanceOf(RestError);

  answering(412, true);
  await expect(sendFix(send)).rejects.toBeInstanceOf(MovedSinceRecheck);
  answering(409, true);
  await expect(reportApplied("f-1", "d")).rejects.toBeInstanceOf(RecheckFirst);
  await expect(runNow()).resolves.toBeUndefined();
});

// AND ONLY ITS `conflict`: the engine answers every route 409 `reader_changed`
// for a tab whose browser changed hands, which says nothing of the finding or
// a run. Mutation: read the engine's 409 by its status alone, and the tab's
// hand-over reads as a moved finding, a re-check and a run already going.
test("the engine's reader_changed 409 is no move, no re-check and no run going", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () =>
      engineJson({ error: "reader_changed", message: "Someone else is here." }, 409),
    ),
  );
  const applied: unknown = await reportApplied("f-1", "d").catch((err: unknown) => err);
  expect(applied).toBeInstanceOf(RestError);
  expect(failureWords(applied)).toBe("Someone else is here.");
  const read = vi.fn();
  await expect(recheck("f-1", 0, read)).rejects.toBeInstanceOf(RestError);
  expect(read).not.toHaveBeenCalled();
  await expect(runNow()).rejects.toBeInstanceOf(RestError);
});
