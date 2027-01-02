/** What a node's settings are called and how each value reads, held to the settings that the engine has. */

import { describe, expect, test } from "vitest";
import { engineFile } from "~/test/engineFiles.ts";
import { REDACTED } from "./format.ts";
import {
  fileGives,
  goSeconds,
  OTHER_SETTINGS,
  SETTING_GROUPS,
  settingCard,
  settingCards,
  settingCounts,
  settingLabel,
  settingUnit,
  settingWords,
  sizeIn,
  sourceWords,
} from "./nodeSettings.ts";

interface Shape {
  $ref?: string;
  anyOf?: Shape[];
  properties?: Record<string, Shape>;
}

/** The path of every setting the engine's file has a place for: a list or a map is one. */
function engineSettings(): string[] {
  const schema = engineFile<Shape & { $defs: Record<string, Shape> }>(
    "schema/bootstrap.schema.json",
  );
  const arms = (shape: Shape): Shape[] => {
    const at = shape.$ref ? schema.$defs[shape.$ref.split("/").at(-1)!]! : shape;
    return at.anyOf ? at.anyOf.flatMap(arms) : at.$ref ? arms(at) : [at];
  };
  const walk = (shape: Shape, path: string[]): string[] => {
    const block = arms(shape).find((arm) => arm.properties)?.properties;
    return block
      ? Object.entries(block).flatMap(([name, held]) => walk(held, [...path, name]))
      : [path.join(".")];
  };
  return walk(schema, []);
}

const LABELS = SETTING_GROUPS.flatMap((group) => Object.entries(group.labels));

describe("the names of the settings", () => {
  // BOTH WAYS: a setting without a name is drawn by its path in a card of its own, and a name
  // without a setting is one that nobody ever sees.
  // Mutation: take a label out, or name a setting that the engine hasn't.
  test("are for every setting that a node's file can hold, and for no other", () => {
    expect(LABELS.map(([path]) => path).sort()).toEqual(engineSettings().sort());
  });

  // A change is looked at as a list of names, with no page around it that says which is which.
  // Mutation: give two settings one name.
  test("are each one setting's", () => {
    const names = LABELS.map(([, label]) => label);
    expect(names.filter((name, i) => names.indexOf(name) !== i)).toEqual([]);
  });

  test("stand on one card each, and a setting of a newer engine by its path on the last", () => {
    for (const { title, labels } of SETTING_GROUPS) {
      for (const path of Object.keys(labels)) expect(settingCard(path), path).toBe(title);
    }
    expect([settingCard("node.shoe_size"), settingLabel("node.shoe_size")]).toEqual([
      OTHER_SETTINGS,
      "node.shoe_size",
    ]);
  });

  // Mutations: keep a card with nothing on it; draw them in the order they came.
  test("are drawn in the page's order, on no card that has none of them", () => {
    const paths = ["node.shoe_size", "stream.event_retention_hours", "stream.replicas", "node.id"];
    expect(settingCards(paths).map(({ title, paths }) => [title, ...paths])).toEqual([
      ["Node", "node.id"],
      ["Broker", "stream.replicas", "stream.event_retention_hours"],
      [OTHER_SETTINGS, "node.shoe_size"],
    ]);
  });
});

describe("a value in words", () => {
  // THE UNIT IS THE ENGINE'S, at the end of the setting's name. A size that nobody chose is said to a
  // tenth, never more than there is.
  // Mutations: round such a size up, or say it as the round one beside it.
  test("is said in the unit that its setting is in", () => {
    for (const [path, value, words] of [
      ["stream.store_max_bytes", 10 * 1024 ** 3, "10 GiB"],
      ["stream.store_max_bytes", 1536 * 1024 ** 2, "1.5 GiB"],
      ["stream.pages_log_max_bytes", 13_743_895_347, "12.8 GiB"],
      ["stream.pages_log_max_bytes", 13_743_895_346, "12.7 GiB"],
      ["stream.pages_log_max_bytes", 10 * 1024 ** 3 + 1, "10.0 GiB"],
      ["stream.pages_log_max_bytes", 1025, "1,025 bytes"],
      ["node.boxes.max_memory_mib", 6144, "6 GiB"],
      ["logging.file.max_size_mb", 100, "100 MiB"],
      ["api.port", 18080, "18080"],
      ["stream.event_retention_hours", 168, "7 days"],
      ["coordination.lease_ttl_seconds", 45, "45s"],
      ["backup.interval", "6h", "6 hours"],
      ["backup.interval", "${EVERY}", "${EVERY}"],
      ["node.max_concurrent", 12000, (12000).toLocaleString()],
      ["node.max_concurrent", 0, "0"],
      ["logging.stderr", true, "On"],
      ["logging.stderr", false, "Off"],
      ["node.roles", ["data", "seats"], "data, seats"],
      ["node.roles", [], "None"],
      ["node.labels", { zone: "eu", disk: "fast" }, "zone=eu, disk=fast"],
      ["api.auth.tokens", [{ id: "founder", token: REDACTED }], "founder"],
      ["api.host", "", "Empty"],
      ["api.host", undefined, "Not set"],
      ["platform_mail.key", REDACTED, "Set, not shown"],
    ] as const) {
      expect(settingWords(path, value), `${path}: ${JSON.stringify(value)}`).toBe(words);
    }
  });

  // A CHANGE OF A FEW BYTES reads as from one size to another.
  // Mutation: round the size to a unit, as a reading of a disk is.
  test("says a size to the byte", () => {
    expect(sizeIn(10 * 1024 ** 3 + 1)).toEqual({ count: 10 * 1024 ** 3 + 1, unit: "bytes" });
    expect(sizeIn(1)).toEqual({ count: 1, unit: "byte" });
  });

  test("reads a length of time as the file writes one", () => {
    for (const [text, seconds] of [
      ["90m", 5400],
      ["1h30m", 5400],
      ["1.5h", 5400],
      ["250ms", 0.25],
      ["7d", null],
      ["always", null],
      ["", null],
    ] as const) {
      expect(goSeconds(text), text).toBe(seconds);
    }
    expect(settingUnit("api.auth.limits.max_step_up")).toBe("duration");
  });

  // Mutation: say what a size counts beside a field where that is typed.
  test("says what a number counts where that isn't typed with it", () => {
    for (const [path, counts] of [
      ["node.boxes.max_memory_mib", "MiB"],
      ["store.busy_timeout_seconds", "seconds"],
      ["stream.event_retention_hours", "hours"],
      ["stream.store_max_bytes", ""],
      ["api.port", ""],
      ["node.max_concurrent", ""],
    ] as const) {
      expect(settingCounts(path), path).toBe(counts);
    }
  });
});

test("what gives a setting is said with the flag or the variable, and one that nobody gives is the default", () => {
  const from = (from: string, by?: string) =>
    sourceWords({ path: "node.id", value: "a", from, by });
  expect([
    from("file"),
    from("flag", "-node"),
    from("environment", "CREWLET_NODE_ID"),
    from("fleet"),
    from("default"),
    sourceWords(undefined),
    from("console"),
  ]).toEqual([
    "Node configuration file",
    "Command line (-node)",
    "Environment (CREWLET_NODE_ID)",
    "Set for all nodes",
    "Default",
    "Default",
    "console",
  ]);
});

test("what the file gives is read down its blocks, and is nothing where one is missing or no block", () => {
  const file = { node: { labels: { zone: "eu" }, id: null }, api: "${API}" };
  expect(fileGives(file, "node.labels")).toEqual({ zone: "eu" });
  expect(fileGives(file, "node.id")).toBeNull();
  expect(fileGives(file, "node.roles")).toBeUndefined();
  expect(fileGives(file, "api.port")).toBeUndefined();
  expect(fileGives(file, "node.constructor")).toBeUndefined();
  expect(fileGives(null, "node.labels")).toBeUndefined();
});
