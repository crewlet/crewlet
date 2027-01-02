/**
 * Where a vendor keeps a seat's harness memory, and what of it waits, as the
 * mounted panel reads them: off the `seat_harness_memory` answer, never off the
 * seat's model entries, which only an admin is sent.
 *
 * Its own file because it mocks the screen's query hook.
 */

import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { Router } from "~/app/router.tsx";
import type { Seat } from "~/lib/seats.ts";
import { HarnessMemory } from "./HarnessMemory.tsx";

const KEPT = "What GitHub Copilot CLI saves with its memory tool is on GitHub, not here.";
const answer = vi.hoisted(() => ({
  kept: [] as string[],
  waiting: { runs: 0, since: null, unread: 0 } as {
    runs: number;
    since: string | null;
    unread: number;
  } | null,
  /** How often the panel last asked for its listing to be read again. */
  pollMs: undefined as number | undefined,
}));

vi.mock("~/lib/useQuery.ts", () => ({
  useQuery: (what: string, _params: unknown, options?: { pollMs?: number }) => {
    const ok = (data: unknown) => ({ data, loading: false, error: null, refusal: null });
    if (what === "seat_harness_memory") {
      answer.pollMs = options?.pollMs;
      return ok({
        handle: "ana",
        harnesses: [],
        vendor_kept: answer.kept,
        waiting: answer.waiting,
        read_level: "local",
      });
    }
    // THE MODEL ENTRIES NAME A COPILOT ONE, which the panel must not read.
    if (what === "llm_entries") return ok({ entries: [{ key: "gh", harness: "copilot" }] });
    return ok(null);
  },
  withFloor: (_what: string, key: string) => JSON.parse(key) as Record<string, unknown>,
}));

vi.mock("~/lib/store-hooks.ts", () => ({
  useClient: () => ({ socket: { query: vi.fn() } }),
}));

afterEach(() => {
  cleanup();
  answer.kept = [];
  answer.waiting = { runs: 0, since: null, unread: 0 };
  answer.pollMs = undefined;
});

/** A seat as a reader without admin is sent it: no model entries in its raw document. */
const seat = { handle: "ana", raw: {} } as unknown as Seat;

/** The same seat as an admin is sent it, its chain naming the Copilot entry. */
const adminSeat = { handle: "ana", raw: { llm: { execute: ["gh"] } } } as unknown as Seat;

// A READER WITHOUT ADMIN IS TOLD WHERE A VENDOR KEEPS THE SEAT'S MEMORY: the
// words come with the answer every reader of the panel gets.
test("a reader without admin is told where a vendor keeps the seat's memory", () => {
  answer.kept = [KEPT];
  render(
    <Router>
      <HarnessMemory seat={seat} now={0} />
    </Router>,
  );
  expect(screen.getByText(KEPT, { exact: false })).toBeTruthy();
});

// AN ENTRY ON A PROVIDER OF ITS OWN IS OFFERED NO VENDOR MEMORY, which the
// engine judges and the answer says by sending none: the chain's Copilot
// entry, read off the seat, says nothing here.
test("a seat whose Copilot entry is offered no vendor memory says nothing of one", () => {
  render(
    <Router>
      <HarnessMemory seat={adminSeat} now={0} />
    </Router>,
  );
  expect(screen.getByText("No harness has kept memory yet")).toBeTruthy();
  expect(screen.queryByText(/GitHub/)).toBeNull();
});

// MEMORY THAT WAITS IS SAID WHERE NO SET IS KEPT YET, a seat's first run ending
// with no data node to apply it: the panel is empty, and not for want of memory.
//
// Mutation: say what waits beside a set's files alone.
test("a seat with no set yet is still told that memory waits", () => {
  answer.waiting = { runs: 1, since: new Date(0).toISOString(), unread: 0 };
  render(
    <Router>
      <HarnessMemory seat={seat} now={2 * 60 * 60 * 1000} />
    </Router>,
  );
  expect(screen.getByText("Memory not applied yet")).toBeTruthy();
  expect(screen.getByText(/What 1 run saved waits for a data node/)).toBeTruthy();
  expect(screen.getByText("No harness has kept memory yet")).toBeTruthy();
});

// WHAT WAITS IS READ AGAIN UNTIL NOTHING DOES: no push says a node applied it, so
// an open page would warn of it until its reader came back. A record that never
// reads is no reason to: nothing will apply it. An answer that could not say
// whether any waits is, or one the store missed would end the reading for good.
//
// Mutations, each red: never poll; stop where it is not known; poll where nothing waits, or for ever once
// something did; poll for what cannot be read.
test("the panel reads again every minute while memory waits, and stops after", () => {
  const panel = () => (
    <Router>
      <HarnessMemory seat={seat} now={0} />
    </Router>
  );
  answer.waiting = { runs: 0, since: null, unread: 2 };
  const { rerender } = render(panel());
  expect(answer.pollMs).toBeUndefined();
  answer.waiting = { runs: 1, since: new Date(0).toISOString(), unread: 0 };
  rerender(panel());
  expect(answer.pollMs).toBe(60_000);
  answer.waiting = null;
  rerender(panel());
  expect(answer.pollMs).toBe(60_000);
  answer.waiting = { runs: 0, since: null, unread: 0 };
  rerender(panel());
  expect(answer.pollMs).toBeUndefined();
});
