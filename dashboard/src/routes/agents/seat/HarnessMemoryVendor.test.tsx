/**
 * Where a vendor keeps a seat's harness memory, as the mounted panel reads it:
 * off the `seat_harness_memory` answer, never off the seat's model entries,
 * which only an admin is sent.
 *
 * Its own file because it mocks the screen's query hook.
 */

import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { Router } from "~/app/router.tsx";
import type { Seat } from "~/lib/seats.ts";
import { HarnessMemory } from "./HarnessMemory.tsx";

const KEPT = "GitHub Copilot CLI keeps its memory on GitHub, not here.";
const answer = vi.hoisted(() => ({ kept: [] as string[] | undefined }));

vi.mock("~/lib/useQuery.ts", () => ({
  useQuery: (what: string) => {
    const ok = (data: unknown) => ({ data, loading: false, error: null, refusal: null });
    if (what === "seat_harness_memory") {
      const kept = answer.kept === undefined ? {} : { vendor_kept: answer.kept };
      return ok({ handle: "ana", harnesses: [], ...kept, read_level: "local" });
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

// AN OLDER NODE'S ANSWER CARRIES NO vendor_kept while a fleet upgrades: the
// panel reads it as none and still shows its empty state.
test("an answer without vendor_kept reads as none", () => {
  answer.kept = undefined;
  render(
    <Router>
      <HarnessMemory seat={seat} now={0} />
    </Router>,
  );
  expect(screen.getByText("No harness has kept memory yet")).toBeTruthy();
  expect(screen.queryByText(/GitHub/)).toBeNull();
});
