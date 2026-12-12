/**
 * A feature whatever runs the engine withholds (ADR-0209). The invariants: a
 * screen learns it from the notices every tab reads, and says nothing on a
 * guess before they are read; the notice links to the plan page with what was
 * asked, outside the dashboard; and with no plan page it links nowhere.
 */

import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { useWithheld, WithheldNotice, withheldTitle } from "./WithheldNotice.tsx";

const query = vi.hoisted(() => vi.fn());
vi.mock("~/lib/useQuery.ts", async (original) => ({
  ...(await original<typeof import("~/lib/useQuery.ts")>()),
  useQuery: query,
}));

afterEach(() => {
  cleanup();
  query.mockReset();
});

function AuditProbe() {
  const held = useWithheld("audit_log");
  if (held === null) return <p>unknown</p>;
  return held.withheld ? (
    <WithheldNotice feature="audit_log" planPage={held.planPage} />
  ) : (
    <p>the audit log</p>
  );
}

test("a withheld feature is told with a link to its plan page carrying what was asked", () => {
  query.mockReturnValue({
    data: {
      notices: [],
      withheld: [
        { feature: "audit_log", plan_page: "https://console.example.com/plan?want=audit_log" },
      ],
    },
  });
  render(<AuditProbe />);
  expect(screen.getByText(withheldTitle("audit_log"))).toBeTruthy();
  const link = screen.getByRole("link", { name: /See the plan/ });
  // Mutation: link the page without `want`, or inside the dashboard.
  expect(link.getAttribute("href")).toBe("https://console.example.com/plan?want=audit_log");
  expect(link.getAttribute("target")).toBe("_blank");
});

test("nothing is said before the notices are read, and a feature not withheld is offered", () => {
  query.mockReturnValue({ data: null });
  render(<AuditProbe />);
  expect(screen.getByText("unknown")).toBeTruthy();
  cleanup();
  query.mockReturnValue({ data: { notices: [], withheld: [{ feature: "approvals" }] } });
  render(<AuditProbe />);
  expect(screen.getByText("the audit log")).toBeTruthy();
  // NOTICES THAT COULD NOT BE READ hold no screen back: the engine still
  // refuses a use. Mutation: answer null on an error, and the screen waits for ever.
  cleanup();
  query.mockReturnValue({ data: null, error: "unavailable" });
  render(<AuditProbe />);
  expect(screen.getByText("the audit log")).toBeTruthy();
});

test("with no plan page set the notice links nowhere and says who decides", () => {
  render(<WithheldNotice feature="approvals" />);
  expect(screen.queryByRole("link")).toBeNull();
  expect(screen.getByText(/Whoever runs this engine decides/)).toBeTruthy();
  // A feature a later engine adds is said as a feature.
  expect(withheldTitle("sso")).toBe("This feature isn’t part of this company’s plan");
});
