/**
 * A team's panel, over Structure's Table: what a team is, found by its key.
 */

import { cleanup, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test } from "vitest";

import { UnitPeek } from "./UnitPeek.tsx";
import { ViewerProvider } from "~/lib/viewer.ts";
import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store, type AgentRow, type OrgProjection } from "~/protocol/index.ts";
import { healthFrame } from "~/test/health.ts";
import { afterMicrotasks } from "~/test/settle.ts";

/** A socket that never connects: these cases render, they do not fetch. */
class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

/** Engineering holds one seat of its own and a team of two under it — as the
 *  engine sends it: every seat with its handle and every unit with its key. */
const ORG: OrgProjection = {
  name: "Acme",
  roles: [],
  units: [
    {
      id: "engineering",
      name: "Engineering",
      type: "department",
      roles: [{ name: "VP Engineering", handle: "vpe" }],
      children: [
        {
          id: "backend",
          name: "Backend",
          type: "team",
          roles: [
            { name: "Dev A", handle: "dev-a", title: "Engineer" },
            { name: "Dev B", handle: "dev-b" },
          ],
        },
      ],
    },
  ],
  derived: {
    seats: [
      { handle: "vpe", name: "VP Engineering", kind: "agent" },
      { handle: "dev-a", name: "Dev A", kind: "agent" },
      { handle: "dev-b", name: "Dev B", kind: "agent" },
    ],
    units: [
      { id: "engineering", name: "Engineering", type: "department", seats: ["vpe"] },
      { id: "backend", name: "Backend", type: "team", seats: ["dev-a", "dev-b"] },
    ],
  },
} as unknown as OrgProjection;

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  location.hash = "#/company/org/table";
});

afterEach(() => {
  cleanup();
  location.hash = "";
});

/** One unit's panel, addressed by `id`, over a connected socket, the tracker filing Backend under BE. */
async function unitAt(id: string, org: OrgProjection = ORG, agents: Partial<AgentRow>[] = []) {
  const store = new Store();
  store.applyHealth(healthFrame());
  store.setConnected(true);
  store.applyOrg(org);
  store.applySeats(agents);
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what) =>
    Promise.resolve(
      what === "work_projects"
        ? {
            projects: [{ key: "BE", unit: { key: "backend", name: "Backend", resolved: true } }],
            total: 1,
          }
        : { login: "jane", owner: "jane", grants: ["worklet"], acts: [] },
    );
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <ViewerProvider>
        <Router>
          <UnitPeek id={id} />
        </Router>
      </ViewerProvider>
    </ClientContext.Provider>,
  );
  await afterMicrotasks();
}

/** What the panel says of one of its facts. */
function fact(label: string): HTMLElement {
  const term = [...document.querySelectorAll("dt")].find((el) => el.textContent?.trim() === label);
  expect(term, label).toBeTruthy();
  return term!.parentElement!.querySelector("dd")!;
}

// A UNIT IS FOUND BY ITS KEY, which is what every link to it writes
// (`unitPlace`), and never by its name, which two units may share. Mutation:
// look the unit up by name and both halves go red.
test("a unit's panel is found by its key, never by its name", async () => {
  await unitAt("backend");
  expect(screen.queryByText(/No team has the key/)).toBeNull();
  expect(screen.getAllByText("Backend").length).toBeGreaterThan(0);
  cleanup();

  await unitAt("Backend");
  expect(screen.getByText("No team has the key “Backend”")).toBeTruthy();
});

// WHO A UNIT REPORTS TO IS THE ENGINE'S, and an inherited lead says so: hiding
// the difference is how somebody concludes a team is unmanaged.
test("a unit reports to the engine's lead, and an inherited one is marked", async () => {
  await unitAt("backend", {
    ...ORG,
    derived: {
      ...(ORG as unknown as { derived: object }).derived,
      units: [
        { id: "engineering", name: "Engineering", type: "department", seats: ["vpe"], lead: "vpe" },
        {
          id: "backend",
          name: "Backend",
          type: "team",
          seats: ["dev-a", "dev-b"],
          lead: "vpe",
          lead_inherited: true,
        },
      ],
    },
  } as unknown as OrgProjection);
  expect(fact("Led by").textContent).toContain("VP Engineering");
  expect(screen.getByText("(inherited)")).toBeTruthy();
});

// HOW BIG A TEAM IS counts everybody in it, the teams inside included, while the members listed
// are its own. Mutation: count `unit.seats`, or list `unit.allSeats`.
test("a team counts everybody inside it and lists its own members and teams", async () => {
  await unitAt("engineering");
  expect(fact("People").textContent).toBe("0");
  expect(fact("Agents").textContent).toBe("3");
  const names = (list: string) =>
    within(screen.getByRole("list", { name: list }))
      .getAllByRole("link")
      .map((a) => a.textContent);
  expect(names("Members")).toEqual(["VP Engineering"]);
  expect(names("Teams inside")).toEqual(["Backend"]);
  expect(screen.getByRole("link", { name: "Backend" }).getAttribute("href")).toContain(
    "peek=unit%3Abackend",
  );
});

test("a team's panel links the project its tasks are in and the team it is inside", async () => {
  await unitAt("backend");
  expect(within(fact("Tasks in")).getByRole("link", { name: "BE" }).getAttribute("href")).toBe(
    "#/worklet/BE",
  );
  expect(screen.getByRole("link", { name: "Engineering" })).toBeTruthy();
});

// WHAT A MEMBER DOES NOW stands under the name, amber only where the agent waits for a person: a
// stopped one is news too, and nobody's answer moves it.
test("a member that waits for somebody is amber, and no other is", async () => {
  await unitAt("backend", ORG, [
    { id: "dev-a", role: "Dev A", handle: "dev-a", activity: "needs" },
    { id: "dev-b", role: "Dev B", handle: "dev-b", activity: "idle" },
  ]);
  const [a, b] = within(screen.getByRole("list", { name: "Members" })).getAllByRole("listitem");
  expect(a!.querySelector(".surface-waits")?.textContent).toBe("Needs you");
  expect(within(a!).getByText("Engineer")).toBeTruthy();
  expect(b!.querySelector(".surface-waits")).toBeNull();
  expect(b!.querySelector(".surface-quiet")?.textContent).toBe("No turn yet");
});

// Mutations: say of every team that nobody wrote its purpose, or leave out who leads a team inside.
test("a team says what it is for, and who leads each team inside", async () => {
  const [top] = ORG.units as unknown as { children: object[] }[];
  await unitAt("engineering", {
    ...ORG,
    units: [{ ...top, purpose: "Builds the product" }],
    derived: {
      ...(ORG as unknown as { derived: object }).derived,
      units: [
        { id: "engineering", name: "Engineering", type: "department", seats: ["vpe"] },
        { id: "backend", name: "Backend", type: "team", seats: ["dev-a", "dev-b"], lead: "dev-b" },
      ],
    },
  } as unknown as OrgProjection);
  expect(screen.getByText("Builds the product")).toBeTruthy();
  expect(screen.queryByText(/Nobody has written/)).toBeNull();
  const inside = within(screen.getByRole("list", { name: "Teams inside" }));
  expect(inside.getByText("Dev B")).toBeTruthy();
  cleanup();

  await unitAt("backend");
  expect(screen.getByText(/Nobody has written/)).toBeTruthy();
});

// NOBODY OF ITS OWN IS NOT NOBODY. Mutation: say "Nobody is in this team" of both.
test("a team whose people are all in teams inside doesn't read as empty", async () => {
  const empty = (children: object[]) =>
    ({
      ...ORG,
      units: [{ id: "engineering", name: "Engineering", type: "department", roles: [], children }],
      derived: {
        ...(ORG as unknown as { derived: object }).derived,
        units: [
          { id: "engineering", name: "Engineering", type: "department", seats: [] },
          ...(children.length > 0
            ? [{ id: "backend", name: "Backend", type: "team", seats: ["dev-a", "dev-b"] }]
            : []),
        ],
      },
    }) as unknown as OrgProjection;
  const [top] = ORG.units as unknown as { children: object[] }[];
  await unitAt("engineering", empty(top!.children));
  expect(screen.getByText("Everybody in it is in one of the teams inside.")).toBeTruthy();
  expect(screen.queryByText(/Nobody is in this team/)).toBeNull();
  cleanup();

  await unitAt("engineering", empty([]));
  expect(screen.getByText(/Nobody is in this team/)).toBeTruthy();
});
