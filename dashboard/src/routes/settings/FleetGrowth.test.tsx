/**
 * The company's data kept on three servers, on the page of the nodes: who has it, what moving it takes
 * and what is in the way, how far it is, and calling it off.
 */

import { cleanup, fireEvent, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";

import type { FleetGrowth, FleetGrowthSaid } from "~/contract/fleet.ts";
import { SessionReading } from "~/lib/frameSession.ts";
import type { FleetNode } from "~/protocol/index.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { engineAnswer, mountSettings, stubEngine } from "~/test/settingsScreen.tsx";
import { toastText } from "~/testing.tsx";
import { Fleet } from "./Fleet.tsx";
import { fleetOf, type Reply } from "./nodeSettingsFixtures.ts";

const AT = "2027-01-02T12:00:00Z";

const node = (id: string, broker = "leaf", ...roles: string[]) =>
  ({
    id,
    broker,
    roles: roles.length > 0 ? roles : ["seats"],
    seats: 1,
    in_flight: 0,
    config_epoch: 3,
  }) as FleetNode;

const KEEPER = node("core-1", "member", "data", "ingress", "seats", "workers");

const growth = (over: Partial<FleetGrowth> = {}): FleetGrowth => ({
  id: "0192f0aa-61c2-7d1e-9b40-3c5d7e8f9a01",
  keeper: "core-1",
  servers: ["core-1", "box-b", "box-c"].map((id, i) => ({ node: id, address: `10.0.0.${i + 1}` })),
  port: 6222,
  now: false,
  by: "ada",
  by_kind: "human",
  at: AT,
  step: "preparing",
  since: AT,
  ...over,
});

const look = (over: Partial<FleetGrowthSaid> = {}): FleetGrowthSaid => ({
  ready: true,
  whys: [],
  warnings: ["The company stands still for about 4 minutes while its data, about 2 GiB, moves."],
  servers: growth().servers,
  port: 6222,
  bytes: 2 ** 31,
  still_seconds: 220,
  ...over,
});

/** The engine, which answers each request about a growth with the next of `replies`, and what it was asked. */
function engine(...replies: Reply[]): string[] {
  const asked: string[] = [];
  stubEngine(({ method, path }) => {
    if (!path.startsWith("/fleet/growth")) return engineAnswer({}, 404);
    const [status, answer] = replies[asked.push(`${method} ${decodeURIComponent(path)}`) - 1]!;
    return engineAnswer(answer, status);
  });
  return asked;
}

async function open(nodes: FleetNode[], last: FleetGrowth | null = null) {
  mountSettings(
    <SessionReading>
      <Fleet />
    </SessionReading>,
    { fleet: () => fleetOf([], { nodes, growth: last, this_node: "core-1" }) },
    { hash: "#/settings/nodes" },
  );
  await afterMicrotasks();
}

const button = (name: string, where: HTMLElement = document.body) =>
  within(where).getByRole("button", { name });
const dialog = () => screen.getByRole("dialog");

async function press(what: HTMLElement) {
  fireEvent.click(what);
  await afterMicrotasks();
}

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  location.hash = "";
});

describe("the company's data on one server", () => {
  // WHOEVER HAS ONE SERVER HEARS WHAT THAT MEANS, and is offered the way out of it once there are
  // servers for it. Where several keep the data there is nothing to say.
  //
  // Mutations: offer it with one server beside; say nothing until there are two; say it of three that
  // keep it.
  test("is said, and can be changed once two more servers are there", async () => {
    engine();
    await open([KEEPER, node("box-b")]);
    expect(screen.getByText(/^core-1 has it alone: .* Add two servers first\.$/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Keep it on three servers" })).toBeNull();
    cleanup();
    await open([KEEPER, node("box-b"), node("box-c")]);
    expect(screen.getByText(/^core-1 has it alone: .* is away\.$/)).toBeTruthy();
    button("Keep it on three servers");
    cleanup();
    await open(["core-1", "core-2", "core-3"].map((id) => node(id, "member", "data")));
    expect(screen.queryByText(/has it alone/)).toBeNull();
  });

  // THE ENGINE IS ASKED WHAT IT TAKES BEFORE ANYTHING IS DONE, and begins once somebody has read that.
  //
  // Mutations: begin with the look; leave a warning out; ask about other servers; confirm with another
  // server's name.
  test("moves once somebody has read what that takes", async () => {
    const asked = engine([200, look()], [202, { growth: growth(), again: false, warnings: [], still_seconds: 220 }]);
    await open([KEEPER, node("box-b"), node("box-c")]);
    await press(button("Keep it on three servers"));
    expect(asked).toEqual(["GET /fleet/growth?with=box-b,box-c"]);
    expect(dialog().textContent).toContain("The company stands still for about 4 minutes");
    await press(within(dialog()).getByRole("checkbox", { name: /Don’t wait/ }));
    await press(button("Move the data", dialog()));
    expect(asked.slice(1)).toEqual(["POST /fleet/growth?with=box-b,box-c&confirm=core-1&now=true"]);
    expect(toastText()).toContain("box-b and box-c get ready first");
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  // WHAT IS IN THE WAY IS SAID, and nothing can be begun until that is right: where the servers don't
  // find each other, somebody says where they are, and they try again.
  //
  // Mutations: let it begin all the same; ask again with what was asked before; send an address that
  // nobody typed.
  test("doesn't move while something is in the way", async () => {
    const why = "box-c doesn’t reach box-b at port 6222: no route to host.";
    const asked = engine([200, look({ ready: false, whys: [why] })], [200, look()]);
    await open([KEEPER, node("box-b"), node("box-c")]);
    await press(button("Keep it on three servers"));
    expect(dialog().textContent).toContain(why);
    expect(dialog().textContent).not.toContain("stands still for about");
    await press(button("Move the data", dialog()));
    expect(asked).toHaveLength(1);

    fireEvent.change(screen.getByLabelText("Port"), { target: { value: "7000" } });
    fireEvent.change(screen.getByLabelText("Where the others reach box-b"), {
      target: { value: " b.example.com " },
    });
    for (const value of ["typed by mistake", ""]) {
      fireEvent.change(screen.getByLabelText("Where the others reach box-c"), { target: { value } });
    }
    await press(button("Look again", dialog()));
    expect(asked.slice(1)).toEqual([
      "GET /fleet/growth?with=box-b,box-c&port=7000&addresses=box-b=b.example.com",
    ]);
    expect(dialog().textContent).toContain("Nothing is in the way");
  });

  // WITH MORE SERVERS THAN IT TAKES SOMEBODY SAYS WHICH, exactly two.
  //
  // Mutations: take the first two; let three be chosen; look with one.
  test("goes onto the two that somebody chose", async () => {
    const asked = engine([200, look()]);
    await open([KEEPER, node("box-b"), node("box-c"), node("box-d")]);
    await press(button("Keep it on three servers"));
    const pick = (name: string) => within(dialog()).getByRole("checkbox", { name });
    await press(pick("box-d"));
    await press(button("Next", dialog()));
    expect(asked).toEqual([]);
    await press(pick("box-b"));
    expect((pick("box-c") as HTMLInputElement).disabled).toBe(true);
    await press(button("Next", dialog()));
    expect(asked).toEqual(["GET /fleet/growth?with=box-d,box-b"]);
  });

  // A REFUSAL IS SHOWN WHERE IT WAS ASKED FOR, and the dialog stays.
  test("says why the engine wouldn't begin", async () => {
    engine(
      [200, look()],
      [409, { error: "fleet_growth_refused", detail: "box-b isn’t running.", hint: "put that right first", whys: ["box-b isn’t running."] }],
    );
    await open([KEEPER, node("box-b"), node("box-c")]);
    await press(button("Keep it on three servers"));
    await press(button("Move the data", dialog()));
    expect(dialog().textContent).toContain("box-b isn’t running.");
  });
});

describe("the company's data on its way", () => {
  // IT IS FOLLOWED ON THE PAGE, AND CAN BE CALLED OFF THERE, asked before it is done.
  //
  // Mutations: leave the dialog once it is called off; offer to begin another meanwhile; say nothing of who
  // asked for it.
  test("is followed, and called off", async () => {
    const asked = engine([202, growth({ step: "failed", why: "called off by ada" })]);
    await open([KEEPER, node("box-b"), node("box-c")], growth({ waits: "box-b gets ready" }));
    const said = screen.getByText(/get ready first/).closest('[role="status"]')!;
    expect(said.textContent).toContain("box-b gets ready.");
    expect(said.textContent).toContain("Asked for by ada");
    expect(screen.queryByRole("button", { name: "Keep it on three servers" })).toBeNull();
    await press(button("Call it off"));
    expect(asked).toEqual([]);
    await press(button("Call it off", dialog()));
    expect(asked).toEqual(["DELETE /fleet/growth"]);
    expect(toastText()).toContain("stays on core-1 alone");
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  // WHAT CAME TO NOTHING SAYS WHY, beside the way to try it again.
  //
  // Mutation: leave the reason out.
  test("says why nothing came of it", async () => {
    engine();
    await open(
      [KEEPER, node("box-b"), node("box-c")],
      growth({ step: "failed", why: "the last backup failed: no space left on device" }),
    );
    expect(screen.getByText(/^The last try, .*no space left on device\.$/)).toBeTruthy();
    button("Keep it on three servers");
  });
});
