/**
 * An alarm in words: the kind read as words with its initialisms kept whole,
 * one name per kind, and the logs an alarm stands on as the lines a screen
 * draws.
 */

import { describe, expect, test } from "vitest";

import {
  alarmHome,
  alarmKindTitle,
  alarmLogLines,
  alarmPlace,
  alarmPlaceWords,
  namedAlarms,
} from "./alarms.ts";

describe("an alarm kind is read as words", () => {
  // EVERY KIND THE ENGINE'S TABLE RAISES TODAY (`statelog.Kinds`), so the rule
  // is held to the whole vocabulary rather than to the two it was written
  // for. A kind the engine adds later is still named by the rule; this list
  // is what says the rule reads every one of today's well.
  test.each([
    ["apply_lag", "Apply lag"],
    ["log_stopped", "Log stopped"],
    ["log_truncated", "Log truncated"],
    ["read_refusals", "Read refusals"],
    ["barrier_slow", "Barrier slow"],
    ["log_headroom", "Log headroom"],
    ["backup_age", "Backup age"],
    ["trim_blocked", "Trim blocked"],
    ["deferred_old", "Deferred old"],
    ["floor_unknown", "Floor unknown"],
    ["search_slow", "Search slow"],
    ["search_scoped", "Search scoped"],
    ["history_partial", "History partial"],
    ["records_gated", "Records gated"],
    ["records_malformed", "Records malformed"],
    ["feed_unreadable", "Feed unreadable"],
    ["feed_dead_lettered", "Feed dead lettered"],
    ["inbound_dead_lettered", "Inbound dead lettered"],
    ["volume_low", "Volume low"],
    ["wal_large", "WAL large"],
    ["pool_starved", "Pool starved"],
    ["census_drift", "Census drift"],
    ["objects_missing", "Objects missing"],
    ["objects_bucket_near_ceiling", "Objects bucket near ceiling"],
    ["objective_burn", "Objective burn"],
    ["feed_stopped", "Feed stopped"],
    ["log_ceiling_short", "Log ceiling short"],
    ["fleet_setting_waits", "Fleet setting waits"],
    ["fleet_setting_not_set", "Fleet setting not set"],
    ["fleet_key_waits", "Fleet key waits"],
    ["llm_credential_expiring", "LLM credential expiring"],
    ["llm_credential_expires_soon", "LLM credential expires soon"],
    ["llm_sign_in_refused", "LLM sign in refused"],
    ["llm_limit", "LLM limit"],
    ["llm_limit_waiting", "LLM limit waiting"],
    ["llm_no_server", "LLM no server"],
    ["mcp_server_failing", "MCP server failing"],
    ["mcp_server_partial", "MCP server partial"],
    ["mcp_server_waiting_long", "MCP server waiting long"],
    ["mcp_tools_refused", "MCP tools refused"],
    ["mcp_approval_waiting", "MCP approval waiting"],
    ["mcp_tools_changed", "MCP tools changed"],
    ["email_not_taken", "Email not taken"],
    ["email_not_sent", "Email not sent"],
    ["email_lock_open", "Email lock open"],
    ["email_system_stopped", "Email system stopped"],
    ["email_space_near_limit", "Email space near limit"],
  ])("%s is %s", (kind, title) => {
    expect(alarmKindTitle(kind)).toBe(title);
  });

  test("a kind this build has never seen is still named by the rule", () => {
    expect(alarmKindTitle("shard_skew")).toBe("Shard skew");
  });
});

// THE FIRST PRESS LANDS WHERE THE ALARM IS ANSWERED, on the view of that section that draws it.
// Mutation: leave out a family, or the view of the one that has one.
test("an alarm is at home in the section that answers it", () => {
  const nodes = { path: ["settings", "nodes"], label: "Nodes" };
  expect(alarmHome("node_gone")).toEqual(nodes);
  expect(alarmHome("fleet_setting_waits")).toEqual({ ...nodes, query: { view: "settings" } });
  expect(alarmHome("email_not_sent")).toEqual({
    path: ["company", "integrations", "email"],
    label: "Email",
  });
  expect(alarmHome("wal_large")).toEqual({
    path: ["settings", "backups"],
    label: "Backups & retention",
  });
});

describe("a list of alarms", () => {
  const report = [{ kind: "trim_blocked" }, { kind: "backup_age" }, { kind: "volume_low" }];

  test("leads with the one that has stood longest, and keeps the report's order after it", () => {
    expect(namedAlarms(report, "backup_age").map((a) => a.title)).toEqual([
      "Backup age",
      "Trim blocked",
      "Volume low",
    ]);
    // With nothing named as the longest-standing, the report's order stands.
    expect(namedAlarms(report, undefined).map((a) => a.title)).toEqual([
      "Trim blocked",
      "Backup age",
      "Volume low",
    ]);
  });

  // THE KIND IS THE IDENTITY: the engine raises each one once, with its logs
  // in it, so a list keyed on it draws every alarm it was given.
  test("keys each alarm by its kind", () => {
    expect(namedAlarms(report, undefined).map((a) => a.key)).toEqual([
      "trim_blocked",
      "backup_age",
      "volume_low",
    ]);
  });
});

describe("the logs an alarm stands on", () => {
  /** The engine's `trim_blocked` sentence for a log keeping `n` records past its window. */
  const kept = (n: number) =>
    `the trim has not advanced for 46h, and the log is keeping up to ${n} record(s) older than its 24h replay window`;

  // LOGS ONE TERM HOLDS ARE ONE LINE: four logs waiting on one backup are one
  // fact with four names in it, dated by the one held longest.
  test("logs held by one term are one line, from the earliest hold", () => {
    const lines = alarmLogLines({
      domains: [
        {
          domains: ["tracker"],
          detail: kept(1200),
          term: "backup_floor",
          since: "2031-04-02T01:00:00Z",
        },
        {
          domains: ["chat"],
          detail: kept(40),
          term: "backup_floor",
          since: "2031-04-01T22:00:00Z",
        },
        {
          domains: ["pages"],
          detail: kept(7),
          term: "backup_floor",
          since: "2031-04-02T02:00:00Z",
        },
      ],
    });
    expect(lines).toEqual([
      {
        term: "backup_floor",
        domains: ["tracker", "chat", "pages"],
        since: "2031-04-01T22:00:00Z",
        // EACH LOG KEEPS ITS OWN MEASUREMENT on the shared line, in the
        // report's order: what it keeps past its window is no date's to say.
        logs: [
          { domain: "tracker", detail: kept(1200) },
          { domain: "chat", detail: kept(40) },
          { domain: "pages", detail: kept(7) },
        ],
      },
    ]);
  });

  // DIFFERENT TERMS ARE DIFFERENT FACTS, each with its own line.
  test("logs held by different terms keep a line each, in the report's order", () => {
    const lines = alarmLogLines({
      domains: [
        { domains: ["tracker"], detail: "", term: "applied", since: "2031-04-02T01:00:00Z" },
        { domains: ["pages"], detail: "", term: "feed_ack_floor", since: "2031-04-02T03:00:00Z" },
        { domains: ["usage"], detail: "", term: "applied", since: "2031-04-02T00:00:00Z" },
      ],
    });
    expect(lines.map((l) => [l.term, l.domains])).toEqual([
      ["applied", ["tracker", "usage"]],
      ["feed_ack_floor", ["pages"]],
    ]);
    expect(lines.map((l) => l.logs?.map((m) => m.domain))).toEqual([
      ["tracker", "usage"],
      ["pages"],
    ]);
  });

  // A LOG WITH A MEASUREMENT OF ITS OWN AND NO TERM (a log nearing its
  // ceiling) is its own line, carrying that measurement.
  test("a log with its own measurement is a line of its own", () => {
    expect(
      alarmLogLines({
        domains: [
          { domains: ["chat"], detail: "3% of the log's byte ceiling is left" },
          { domains: ["usage"], detail: "8% of the log's byte ceiling is left" },
        ],
      }),
    ).toEqual([
      { domains: ["chat"], detail: "3% of the log's byte ceiling is left" },
      { domains: ["usage"], detail: "8% of the log's byte ceiling is left" },
    ]);
    // A node-wide alarm stands on no log at all.
    expect(alarmLogLines({})).toEqual([]);
  });

  // A MEASUREMENT THE ENGINE TOOK ALIKE ON SEVERAL LOGS is one line naming
  // them, as it arrives: a missing backup, on every log, was a
  // line per log under a headline that already said it.
  test("a measurement carried for several logs is one line naming them", () => {
    const missing = "no verified backup has been recorded";
    expect(
      alarmLogLines({
        domains: [
          { domains: ["tracker", "pages", "usage"], detail: missing },
          { domains: ["iam"], detail: "the newest verified backup is 30h old" },
        ],
      }),
    ).toEqual([
      { domains: ["tracker", "pages", "usage"], detail: missing },
      { domains: ["iam"], detail: "the newest verified backup is 30h old" },
    ]);
  });
});

// THE ENGINE'S COUNT AND NEEDS YOU COUNT TWO THINGS, and the panel says which
// alarm is which: the status counts this node's table as it fires now, Needs
// you an alarm once it has stood the grace. Read side by side they were three
// numbers that disagreed with nothing to say why.
describe("where a standing alarm is for a reader", () => {
  const places = { needs: ["census_drift"], putOff: ["objects_bucket_near_ceiling"] };
  test("in Needs you, put off, or not there yet", () => {
    expect(alarmPlace("census_drift", places)).toBe("needs");
    expect(alarmPlace("objects_bucket_near_ceiling", places)).toBe("put-off");
    expect(alarmPlace("backup_age", places)).toBe("waiting");
    expect(alarmPlaceWords("waiting")).toBe("Reaches your Inbox once it has stood 30 minutes");
  });
  test("a reader who is told no notice is told nothing about the Inbox", () => {
    expect(alarmPlace("census_drift", null)).toBe("unseen");
    expect(alarmPlaceWords("unseen")).toBe("");
  });
});
