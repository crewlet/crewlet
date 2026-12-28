/**
 * Every vendor role is shown with what it allows and what Crewlet offers
 * through it, the held one marked; every connection with who Crewlet is
 * there, the roles it holds and each account whole.
 */

import { cleanup, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import type { GrowthConnection, GrowthLevel, GrowthRoleOffer } from "~/contract/growth.ts";
import { GrowthConnections, accountStateWords, breakable } from "./GrowthConnections.tsx";
import { GrowthRoles, levelsWords } from "./GrowthRoles.tsx";

afterEach(cleanup);

const ROLES: GrowthRoleOffer[] = [
  {
    id: "viewer",
    name: "Viewer",
    note: "Sees reports and settings.",
    classes: ["read"],
    levels: ["read"],
  },
  {
    id: "marketer",
    name: "Marketer",
    note: "Edits audiences, key events and conversions.",
    classes: ["read", "operate"],
    levels: ["read", "operate"],
  },
  {
    id: "admin",
    name: "Administrator",
    note: "Manages users and the property.",
    classes: ["admin"],
    levels: ["administer"],
  },
  { id: "none", name: "No role", note: "No access to the property.", classes: [], levels: [] },
];

// COMPACT: the roles that back a level are the table, one line each, the held
// one marked; the rest fold away under one line. Mutation: draw every role in
// one table, and the unused one is a row of it.
test("each role Crewlet uses is one line with what it allows and the level it backs; the rest fold", () => {
  render(<GrowthRoles product="Google Analytics" roles={ROLES} held={["marketer"]} />);
  const used = screen.getByRole("table", { name: "Google Analytics roles Crewlet uses" });
  const rows = within(used).getAllByRole("row").slice(1);
  expect(rows).toHaveLength(3);
  expect(within(rows[1]!).getByText("Held")).toBeTruthy();
  expect(within(rows[0]!).queryByText("Held")).toBeNull();
  // The levels by what they let an agent do, the same names every growth product uses.
  expect(within(rows[1]!).getByText("View, Manage")).toBeTruthy();
  expect(within(rows[2]!).getByText("Administer, each act a decision")).toBeTruthy();
  expect(within(used).queryByText("No role")).toBeNull();
  expect(screen.getByText("Roles Crewlet does not use (1)")).toBeTruthy();
  expect(levelsWords([])).toBe("Not used by Crewlet");
});

const CONNECTIONS: GrowthConnection[] = [
  {
    id: "main",
    name: "Nimbus team",
    identity: "crewlet-growth-ab12cd@identity.example.com",
    state: "connected",
    roles_held: ["marketer"],
    accounts: [
      {
        product: "google_analytics",
        account: "123456789",
        account_name: "Nimbus web",
        currency: "EUR",
        time_zone: "Europe/Berlin",
        state: "serving",
      },
      {
        product: "google_analytics",
        account: "987654321",
        account_name: "",
        currency: "JPY",
        time_zone: "Asia/Tokyo",
        state: "suspended",
      },
    ],
    open: false,
  },
  {
    id: "eu",
    name: "",
    identity: "key 2X9R4HXF34",
    state: "connecting",
    roles_held: [],
    accounts: [],
    open: false,
  },
];

test("each connection says who Crewlet is there, the roles it holds and every account it reaches", () => {
  render(<GrowthConnections product="Google Analytics" connections={CONNECTIONS} roles={ROLES} />);
  const main = screen.getByRole("region", { name: "Nimbus team" });
  expect(within(main).getByText("crewlet-growth-ab12cd@identity.example.com")).toBeTruthy();
  expect(within(main).getByText("Marketer")).toBeTruthy();
  expect(within(main).getByText("Nimbus web")).toBeTruthy();
  expect(within(main).getAllByText("987654321")).toHaveLength(1);
  expect(within(main).getByText("Suspended by the vendor")).toBeTruthy();
  // Where each connection stands, in the engine's words.
  expect(within(main).getByText("connected")).toBeTruthy();
  const eu = screen.getByRole("region", { name: "eu" });
  expect(within(eu).getByText("connecting")).toBeTruthy();
  // NO ROLE READ IS NOTHING SAID, never that it holds none.
  expect(eu.querySelector(".growth-connection__roles")).toBeNull();
  expect(within(eu).getByText("Reaches no account yet.")).toBeTruthy();
  expect(accountStateWords("serving")).toBe("Serving");
  expect(accountStateWords("frozen")).toBe("frozen");
});

test("a product with no connection says so", () => {
  render(<GrowthConnections product="Meta Ads" connections={[]} roles={[]} />);
  expect(screen.getByText("Meta Ads has no connection yet.")).toBeTruthy();
});

test("an identity too long for a phone may break after its own @, dots and dashes, and reads whole", () => {
  const { container } = render(<span>{breakable("crewlet-lead-ab12cd@id.example.com")}</span>);
  expect(container.textContent).toBe("crewlet-lead-ab12cd@id.example.com");
  expect(container.querySelectorAll("wbr")).toHaveLength(5);
});

test("a level this build does not know is said as sent, never left blank", () => {
  expect(levelsWords(["read", "supervise" as GrowthLevel])).toBe(
    `${levelsWords(["read"])}, supervise`,
  );
});
