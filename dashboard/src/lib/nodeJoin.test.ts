import { describe, expect, test } from "vitest";

import { JOIN_STEPS, type JoinMachine, type NodeJoin } from "~/contract/fleet.ts";
import { joinName, joinSentence, machineWords } from "./nodeJoin.ts";

const MACHINE: JoinMachine = {
  name: "build-box",
  system: "linux",
  arch: "arm64",
  cores: 8,
  memory: 32 * 2 ** 30,
  version: "0.1.0",
};

const JOIN: NodeJoin = {
  id: "7k3m9qxv",
  step: "asked",
  by: "ada",
  by_kind: "human",
  at: "2026-12-24T12:00:00Z",
  until: "2026-12-25T12:00:00Z",
  machine: MACHINE,
  from: "203.0.113.7",
  asked_at: "2026-12-24T12:00:00Z",
  characters: "K7QF-2M9D",
  node: "build-box-2",
};

describe("a server that joins", () => {
  // IT TELLS WHAT IT COULD, and a figure that it couldn't is no machine with nothing in it.
  //
  // Mutations: say "0 cores" or "0 B"; say a system by Go's own name for it, or one that nobody knows
  // as nothing.
  test("is what its machine could tell of itself", () => {
    expect(machineWords(MACHINE)).toBe("Linux arm64, 8 cores, 32 GiB, Crewlet 0.1.0");
    expect(machineWords({ ...MACHINE, system: "darwin", cores: 0, memory: 0, version: "" })).toBe(
      "macOS arm64",
    );
    expect(machineWords({ ...MACHINE, system: "plan9", cores: 1 })).toMatch(
      /^plan9 arm64, 1 core,/,
    );
  });

  // WHILE IT WAITS IT HAS NO NAME BUT ITS OWN: the one proposed is only that until somebody lets it in.
  //
  // Mutations: call it by the proposed one; go on with its own once it was let in under another.
  test("goes by its own name until it was let in under another", () => {
    expect(joinName(JOIN)).toBe("build-box");
    expect(joinName({ ...JOIN, machine: { ...MACHINE, name: "" } })).toBe("a server with no name");
    expect(joinName({ ...JOIN, step: "approved" })).toBe("build-box-2");
    expect(joinName({ ...JOIN, step: "given" })).toBe("build-box-2");
    expect(joinName({ ...JOIN, step: "open", machine: undefined, node: undefined })).toBe(
      "A new server",
    );
  });

  // EVERY STEP THAT THE ENGINE NAMES HAS WORDS, and one that only a newer node knows says nothing wrong.
  test("has a sentence for each step", () => {
    const now = Date.parse("2026-12-24T12:05:00Z");
    const said = JOIN_STEPS.map((step) => joinSentence({ ...JOIN, step }, now));
    expect(new Set(said).size).toBe(JOIN_STEPS.length);
    expect(said).not.toContain("");
    expect(joinSentence(JOIN, now)).toBe(
      "It asked to join 5 minutes ago, from 203.0.113.7. Its own screen shows K7QF-2M9D.",
    );
    expect(joinSentence({ ...JOIN, step: "drifting" }, now)).toBe("");
  });
});
