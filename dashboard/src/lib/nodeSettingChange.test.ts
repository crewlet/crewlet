/** Typing a change of a node's settings, and what a set of them comes to. */

import { describe, expect, test } from "vitest";
import type { NodeSetting, NodeSettingMove } from "~/contract/nodeSettings.ts";
import {
  addressAfter,
  patchOf,
  readCredential,
  readEntries,
  readLength,
  readNumber,
  readPairs,
  readSize,
  readText,
  settingKind,
  sizeText,
  stage,
  type Staged,
} from "./nodeSettingChange.ts";

const setting = (path: string, over: Partial<NodeSetting> = {}): NodeSetting => ({
  path,
  class: "open",
  person: over.class === "person",
  type: "integer",
  minimum: null,
  maximum: null,
  secret: false,
  fleet_wide: false,
  description: "",
  ...over,
});

const MAX = setting("node.max_concurrent", { minimum: 1, maximum: 100 });
const ROOM = setting("stream.store_max_bytes", { minimum: 6 * 1024 ** 3, maximum: 64 * 1024 ** 4 });

describe("how a setting is typed", () => {
  test("goes by what it takes", () => {
    for (const [is, held, kind] of [
      [MAX, 4, "number"],
      [ROOM, undefined, "size"],
      [setting("logging.stderr", { type: "boolean" }), true, "switch"],
      [setting("logging.level", { type: "string", enum: ["debug", "info"] }), "info", "choice"],
      [setting("api.host", { type: "string" }), "0.0.0.0", "text"],
      [setting("backup.interval", { type: "string" }), "6h", "duration"],
      [setting("platform_mail.key", { type: "string", secret: true }), "${KEY}", "credential"],
      [setting("node.roles", { type: "array", items: "string", enum: ["data"] }), [], "choices"],
      [setting("api.trusted_proxies", { type: "array", items: "string" }), [], "list"],
      [setting("node.labels", { type: "object", items: "string" }), {}, "pairs"],
      [setting("api.auth.tokens", { type: "array", items: "object" }), [], null],
    ] as const) {
      expect(settingKind(is, held), is.path).toBe(kind);
    }
  });

  // THE FILE HOLDS THE NAME, whatever the setting takes, and a field for a number would lose it.
  // Mutation: go by the setting's type alone.
  test("is as text where the file names a variable", () => {
    for (const is of [MAX, ROOM, setting("logging.level", { type: "string", enum: ["info"] })]) {
      expect(settingKind(is, "${FROM_THE_NODE}"), is.path).toBe("text");
    }
  });
});

describe("what a field reads", () => {
  const value = (v: unknown) => ({ ok: true, value: v });
  const no = (error: string) => ({ ok: false, error });

  test("is a number inside the setting's bounds, and nothing where it is empty", () => {
    expect(readNumber(MAX, "4")).toEqual(value(4));
    expect(readNumber(MAX, " ")).toEqual(value(null));
    expect(readNumber(MAX, "four")).toEqual(no("Type a number."));
    expect(readNumber(MAX, "4.5")).toEqual(no("Type a whole number."));
    expect(readNumber(MAX, "0")).toEqual(no("It takes 1 to 100."));
    expect(
      readNumber(setting("node.boxes.max_cores", { type: "number", minimum: 0.5 }), "0"),
    ).toEqual(no("It takes 0.5 or more."));
  });

  // Mutations: read a size without its unit; count a unit by the thousand; say the bounds in bytes.
  test("is a size with its unit, or its bytes, and says its bounds as sizes", () => {
    expect(readSize(ROOM, "10 GiB")).toEqual(value(10 * 1024 ** 3));
    expect(readSize(ROOM, "7.5gib")).toEqual(value(7.5 * 1024 ** 3));
    expect(readSize(ROOM, String(8 * 1024 ** 3))).toEqual(value(8 * 1024 ** 3));
    expect(readSize(ROOM, "")).toEqual(value(null));
    expect(readSize(ROOM, "1 GiB")).toEqual(no("It takes 6 GiB to 64 TiB."));
    expect(readSize(ROOM, "10 GB")).toEqual(no("Type a size, such as 10 GiB."));
  });

  // WHAT A FIELD OPENS ON IS WHAT IT READS, whatever the reader's language does to a number.
  test("is the size it opened on", () => {
    for (const bytes of [10 * 1024 ** 3, 6.25 * 1024 ** 3, 64 * 1024 ** 4, 7_000_000_001]) {
      expect(readSize(ROOM, sizeText(bytes)), sizeText(bytes)).toEqual(value(bytes));
    }
  });

  // GO HAS NO DAYS, and the file would be refused.
  // Mutation: write a day as `1d`.
  test("is a length of time in the units that the file has", () => {
    for (const [amount, unit, held] of [
      ["7", "days", "168h"],
      ["36", "hours", "36h"],
      ["90", "minutes", "90m"],
      ["0", "minutes", "0s"],
      ["", "days", null],
    ] as const) {
      expect(readLength({ amount, unit }), `${amount} ${unit}`).toEqual(value(held));
    }
    expect(readLength({ amount: "soon", unit: "hours" })).toEqual(no("Type a number."));
  });

  // Mutation: send the text as it is, where the setting takes a number or a switch.
  test("is what a setting takes, typed over the variable that it named", () => {
    expect(readText(MAX, "${MAX}")).toEqual(value("${MAX}"));
    expect(readText(MAX, "8")).toEqual(value(8));
    expect(readText(ROOM, "10 GiB")).toEqual(value(10 * 1024 ** 3));
    expect(readText(setting("logging.stderr", { type: "boolean" }), "false")).toEqual(value(false));
    expect(readText(setting("logging.stderr", { type: "boolean" }), "no")).toEqual(
      no("Type true or false."),
    );
    expect(readText(setting("api.host", { type: "string" }), " 0.0.0.0 ")).toEqual(
      value("0.0.0.0"),
    );
    const level = setting("logging.level", { type: "string", enum: ["debug", "info"] });
    expect(readText(level, "debug")).toEqual(value("debug"));
    expect(readText(level, "loud")).toEqual(no("loud is none of debug, info."));
    const every = setting("backup.interval", { type: "string" });
    expect(readText(every, "1h30m")).toEqual(value("1h30m"));
    expect(readText(every, "7d")).toEqual(no("Type a length of time, such as 90s, 30m or 12h."));
  });

  // Mutations: take an entry that the setting has no place for, or a name without a value.
  test("is the entries of a list, and those of a map as name=value", () => {
    const roles = setting("node.roles", {
      type: "array",
      items: "string",
      enum: ["data", "seats"],
    });
    expect(readEntries(roles, ["seats"])).toEqual(value(["seats"]));
    expect(readEntries(roles, [])).toEqual(value(null));
    expect(readEntries(roles, ["data", "cook"])).toEqual(no("cook is none of data, seats."));
    const labels = setting("node.labels", { type: "object", items: "string" });
    expect(readEntries(labels, ["zone=eu", "at=a=b"])).toEqual(value({ zone: "eu", at: "a=b" }));
    expect(readEntries(labels, ["zone"])).toEqual(no("Write zone as name=value."));
  });

  // Mutation: take whatever is typed: a credential would be in the page, the request and the file.
  test("is the name of a credential, and never one", () => {
    expect(readCredential("${MAIL_KEY}")).toEqual(value("${MAIL_KEY}"));
    expect(readCredential("")).toEqual(value(null));
    for (const typed of ["hunter2", "MAIL_KEY", "a-${MAIL_KEY}"]) {
      expect(readCredential(typed).ok, typed).toBe(false);
    }
  });

  test("is a map without its empty rows, and with each name once", () => {
    const row = (key: string, value: string) => ({ id: key + value, key, value });
    expect(readPairs([row("zone", " eu "), row("", "")])).toEqual(value({ zone: "eu" }));
    expect(readPairs([row("", "")])).toEqual(value(null));
    expect(readPairs([row("", "eu")])).toEqual(no("Name the one set to eu."));
    expect(readPairs([row("zone", "eu"), row("zone ", "us")])).toEqual(no("zone is there twice."));
  });
});

describe("the changes put together", () => {
  // Mutation: keep a change back to what the file holds, which would restart the node for nothing.
  test("hold what moves, and nothing for one typed back to what the file has", () => {
    let staged: Staged = stage({}, "node.max_concurrent", 8, 4);
    staged = stage(staged, "node.labels", { b: "2", a: "1" }, { a: "1" });
    expect(staged).toEqual({ "node.max_concurrent": 8, "node.labels": { b: "2", a: "1" } });
    staged = stage(staged, "node.labels", { b: "2", a: "1" }, { a: "1", b: "2" });
    staged = stage(staged, "node.max_concurrent", 4, 4);
    expect(staged).toEqual({});
    // One the file doesn't give: typed as nothing, and undone.
    expect(stage({}, "logging.level", null, undefined)).toStrictEqual({});
    const undone = stage({ "logging.level": "debug" }, "logging.level", undefined, undefined);
    expect(undone).toStrictEqual({});
  });

  // A MAP IS MERGED INTO THE FILE'S (RFC 7396): one entry left out of the patch stays.
  // Mutations: send the map as it is to be; send a path as one name.
  test("come to a merge patch that also takes the entries of a map out", () => {
    const file = { node: { labels: { zone: "eu", disk: "fast" }, roles: ["seats"] } };
    expect(
      patchOf(
        {
          "node.labels": { zone: "us" },
          "node.roles": ["data", "seats"],
          "logging.level": null,
          "api.auth.limits.max_step_up": "1h",
        },
        file,
      ),
    ).toEqual({
      node: { labels: { zone: "us", disk: null }, roles: ["data", "seats"] },
      logging: { level: null },
      api: { auth: { limits: { max_step_up: "1h" } } },
    });
    expect(patchOf({ "node.labels": null }, file)).toEqual({ node: { labels: null } });
    expect(patchOf({ "node.labels": { zone: "us" } }, null)).toEqual({
      node: { labels: { zone: "us" } },
    });
  });
});

describe("where the page is found after a change", () => {
  const move = (path: string, after: unknown): NodeSettingMove => ({
    path,
    class: "person",
    person: true,
    after,
  });
  const runs = (values: Record<string, unknown>) =>
    Object.entries(values).map(([path, value]) => ({ path, value, from: "file" }));
  const EXTERNAL = runs({ "api.external_url": "https://crew.example.com/ops/", "api.port": 8080 });
  const at = (address: string) => new URL(address);

  // Mutations: go by the origin alone, or by where the browser is and not by what the node's address is.
  test("is the node's new address where the browser is at the old one", () => {
    const here = at("https://crew.example.com/ops/dashboard/");
    const to = (after: unknown) => addressAfter([move("api.external_url", after)], EXTERNAL, here);
    expect(to("https://new.example.com/ops/")).toEqual({
      kind: "moved",
      address: "https://new.example.com/ops",
    });
    expect(to("https://crew.example.com/it")).toEqual({
      kind: "moved",
      address: "https://crew.example.com/it",
    });
    expect(to("https://crew.example.com/ops")).toEqual({ kind: "same" });
    expect(to("${NEW_ADDRESS}")).toEqual({ kind: "unknown" });
    expect(to(undefined)).toEqual({ kind: "unknown" });
  });

  // A PORT BEHIND A PROXY says nothing of where a browser goes.
  // Mutation: take every port that moves for the browser's.
  test("is the new port where the browser is at the node itself", () => {
    const port = [move("api.port", 9090)];
    expect(addressAfter(port, EXTERNAL, at("http://10.0.0.5:8080/dashboard/"))).toEqual({
      kind: "moved",
      address: "http://10.0.0.5:9090",
    });
    expect(addressAfter(port, EXTERNAL, at("https://crew.example.com/ops/dashboard/"))).toEqual({
      kind: "same",
    });
    expect(
      addressAfter([move("api.port", 0)], EXTERNAL, at("http://10.0.0.5:8080/dashboard/")),
    ).toEqual({ kind: "unknown" });
    expect(addressAfter(port, runs({ "api.port": 80 }), at("http://10.0.0.5/dashboard/"))).toEqual({
      kind: "moved",
      address: "http://10.0.0.5:9090",
    });
  });

  test("can't be told where the node listens somewhere else, and is the same for any other change", () => {
    const here = at("http://10.0.0.5:8080/dashboard/");
    expect(addressAfter([move("api.host", "127.0.0.1")], EXTERNAL, here)).toEqual({
      kind: "unknown",
    });
    expect(addressAfter([move("logging.level", "debug")], EXTERNAL, here)).toEqual({
      kind: "same",
    });
  });
});
