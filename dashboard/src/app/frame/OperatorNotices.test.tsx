/**
 * The notices whatever runs the engine sets (ADR-0198). The invariants: every
 * open notice is a banner in the engine's order, its tone from its severity;
 * one whose end has passed is not drawn, even before the next read; nobody can
 * dismiss one; and no answer draws nothing.
 */

import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { MegaphoneGlyph, WrenchGlyph } from "@crewlethq/icons/glyphs";
import type { OperatorNoticeKind, OperatorNoticeSeverity } from "~/contract/operatorNotices.ts";
import { OperatorNotices, noticeGlyph, noticeTone } from "./OperatorNotices.tsx";

const query = vi.hoisted(() => vi.fn());
vi.mock("~/lib/useQuery.ts", async (original) => ({
  ...(await original<typeof import("~/lib/useQuery.ts")>()),
  useQuery: query,
}));

afterEach(() => {
  cleanup();
  query.mockReset();
});

const HOUR = 3_600_000;

test("every open notice is a banner in the engine's order, and none can be dismissed", () => {
  query.mockReturnValue({
    data: {
      notices: [
        { id: "billing", kind: "billing", severity: "critical", title: "Payment failed" },
        {
          id: "maint",
          kind: "maintenance",
          severity: "warning",
          title: "Maintenance tonight",
          body: "Expect a short pause.",
          ends_at: new Date(Date.now() + HOUR).toISOString(),
        },
        {
          id: "ended",
          kind: "general",
          severity: "info",
          title: "Already over",
          ends_at: new Date(Date.now() - HOUR).toISOString(),
        },
      ],
    },
  });
  render(<OperatorNotices />);
  const region = screen.getByRole("region", { name: /whoever runs this engine/ });
  const text = region.textContent ?? "";
  expect(text.indexOf("Payment failed")).toBeLessThan(text.indexOf("Maintenance tonight"));
  expect(text).toContain("Expect a short pause.");
  expect(text).toContain("Until");
  // Mutation: draw every notice the answer carries, and the ended one shows.
  expect(text).not.toContain("Already over");
  expect(screen.queryByRole("button", { name: /dismiss|close/i })).toBeNull();
});

test("no answer, or no open notice, draws nothing", () => {
  query.mockReturnValue({ data: undefined });
  const { container } = render(<OperatorNotices />);
  expect(container.innerHTML).toBe("");
  cleanup();
  query.mockReturnValue({ data: { notices: [] } });
  const again = render(<OperatorNotices />);
  expect(again.container.innerHTML).toBe("");
});

test("a severity this build cannot name is drawn as a warning, never as the least", () => {
  expect(noticeTone("critical")).toBe("danger");
  expect(noticeTone("info")).toBe("info");
  expect(noticeTone("warning")).toBe("warning");
  expect(noticeTone("severe" as OperatorNoticeSeverity)).toBe("warning");
});

test("a kind this build cannot name wears the general mark", () => {
  expect(noticeGlyph("maintenance")).toBe(WrenchGlyph);
  expect(noticeGlyph("outage" as OperatorNoticeKind)).toBe(MegaphoneGlyph);
});
