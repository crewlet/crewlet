import { describe, expect, test } from "vitest";

import { FLEET_GROWTH_STEPS, type FleetGrowth } from "~/contract/fleet.ts";
import type { FleetAnswer, FleetNode } from "~/protocol/index.ts";
import { couldKeepIt, growthSentence, isGrowing, keptAloneBy } from "./fleetGrowth.ts";

const node = (id: string, broker: string, ...roles: string[]) =>
  ({ id, broker, roles, seats: 0 }) as FleetNode;

const KEEPER = node("core-1", "member", "data", "ingress", "seats", "workers");

const fleet = (nodes: FleetNode[], removed: [node: string, step: string][] = []) =>
  ({ nodes, removals: removed.map(([node, step]) => ({ node, step })) }) as unknown as FleetAnswer;

const GROWTH: FleetGrowth = {
  id: "0192f0aa-61c2-7d1e-9b40-3c5d7e8f9a01",
  keeper: "core-1",
  servers: [
    { node: "core-1", address: "10.0.0.1" },
    { node: "box-b", address: "10.0.0.2" },
    { node: "box-c", address: "10.0.0.3" },
  ],
  port: 6222,
  now: false,
  by: "ada",
  by_kind: "human",
  at: "2027-01-02T12:00:00Z",
  step: "preparing",
  since: "2027-01-02T12:00:00Z",
};

describe("who has the company's data", () => {
  // ONE SERVER HAS IT ALONE only where no other keeps any, and where the broker is its own.
  //
  // Mutations: count the servers that run; take the first of several; take one on a broker of the
  // company's own.
  test("is one server alone, or nobody", () => {
    expect(keptAloneBy(fleet([KEEPER, node("box-b", "leaf", "seats")]))?.id).toBe("core-1");
    expect(keptAloneBy(fleet([KEEPER, node("core-2", "member", "data")]))).toBeNull();
    expect(keptAloneBy(fleet([node("core-1", "client", "data", "seats")]))).toBeNull();
    expect(keptAloneBy(fleet([node("box-b", "leaf", "seats")]))).toBeNull();
  });

  // ONLY A SERVER THAT RUNS AGENTS AND KEEPS NOTHING CAN JOIN IT, and none that somebody removes.
  //
  // Mutations: offer the one that has it; offer one that is being removed; hold one back that somebody
  // has back.
  test("can be kept by those that only run agents", () => {
    const nodes = ["box-b", "box-c", "box-d"].map((id) => node(id, "leaf", "seats"));
    expect(
      couldKeepIt(
        fleet(
          [KEEPER, ...nodes, node("edge-1", "client", "ingress")],
          [
            ["box-c", "moving"],
            ["box-d", "returning"],
          ],
        ),
      ),
    ).toEqual(["box-b", "box-d"]);
  });
});

describe("the company's data on its way", () => {
  // EACH STEP SAYS WHETHER THE COMPANY WORKS MEANWHILE, and what is waited for.
  //
  // Mutations: leave a step without words; say of two the same; leave out what it waits for, or why
  // nothing came of it.
  test("is said step by step", () => {
    const said = FLEET_GROWTH_STEPS.map((step) =>
      growthSentence({
        ...GROWTH,
        step,
        ...(isGrowing({ step }) && { waits: "box-b gets ready" }),
        ...(step === "failed" && { why: "called off by ada" }),
      }),
    );
    expect(said).toEqual([
      "box-b and box-c get ready first, and the company works on. box-b gets ready.",
      "core-1 goes down for the data to move, and the company stands still until all three have it. box-b gets ready.",
      "The company’s data is on core-1, box-b and box-c.",
      "The company’s data stayed on core-1 alone: called off by ada.",
    ]);
    expect(growthSentence({ ...GROWTH, step: "shrinking" })).toBe("");
  });
});
