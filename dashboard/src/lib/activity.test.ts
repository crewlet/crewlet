import { describe, expect, it } from "vitest";
import { activityEntries, parseActivityLine, toolLabel } from "./activity.ts";

const transcript = [
  "I'll check the PR state first.",
  '[tool 1] mcp__crewlet__get_work_item: {"item":"ENG-12"}',
  "[ok 1 40ms]",
  "[tool 2] Bash: python3 - <<'EOF' (+3 more line(s))",
  "[input 2] python3 - <<'EOF'",
  "[input 2] import json",
  "[input 2]   print(1)",
  "[ok 2 2400ms]",
  "[tool 3] Read: /repo/a.jsx",
  "[failed 3 12ms] File does not exist.",
  "All 363 pass.",
  "Now checking the base.",
  "[note] 3 line(s) of output not read",
  "[tool 4] Grep: TODO",
].join("\n");

describe("parseActivityLine", () => {
  it("reads every tag as the engine writes it", () => {
    expect(parseActivityLine("[tool 2] Bash: python3 - <<'EOF' (+3 more line(s))")).toEqual({
      tag: "tool",
      seq: 2,
      tool: "Bash",
      who: "",
      text: "python3 - <<'EOF'",
      more: 3,
      tookMs: null,
    });
    expect(parseActivityLine("[input 2]   print(1)").text).toBe("  print(1)");
    expect(parseActivityLine("[input 2]").text).toBe("");
    expect(parseActivityLine("[ok 2 2400ms]")).toMatchObject({ tag: "ok", seq: 2, tookMs: 2400 });
    expect(parseActivityLine("[failed 2400ms] denied")).toMatchObject({
      tag: "failed",
      seq: 0,
      tookMs: 2400,
      text: "denied",
    });
    expect(parseActivityLine("[tool 1] mcp__crewlet__get_work_item")).toMatchObject({
      tool: "mcp__crewlet__get_work_item",
      text: "",
    });
    expect(parseActivityLine("[heard 2 qa/turn-5ms] keep it")).toMatchObject({
      tag: "heard",
      seq: 2,
      who: "qa/turn-5ms",
      text: "keep it",
      tookMs: null,
    });
    expect(parseActivityLine("[heard 3] ops left")).toMatchObject({ seq: 3, who: "" });
  });

  it("reads anything malformed as the agent's words, whole", () => {
    for (const line of [
      "[x] done",
      "[tool] Bash: go test",
      "[tool 0] Bash",
      "[tool 2]",
      "[input] a",
      "[ok 2 fastms]",
      "[note 2] a",
      "[ok 2",
      "[heard] a",
      "[heard lead] a",
      "[heard 5ms] a",
      "[heard 2 lead twice] a",
    ]) {
      expect(parseActivityLine(line)).toMatchObject({ tag: null, text: line });
    }
  });
});

describe("toolLabel", () => {
  it("keeps a harness's tools and humanises an MCP server's", () => {
    expect(toolLabel("Bash")).toBe("Bash");
    expect(toolLabel("read")).toBe("Read");
    expect(toolLabel("mcp__crewlet__get_work_item")).toBe("Crewlet · Get work item");
    expect(toolLabel("mcp__my-server__listOpenIssues")).toBe("My Server · List open issues");
  });
});

describe("activityEntries", () => {
  it("reads a transcript into narration, calls with their results and notes", () => {
    const entries = activityEntries(transcript, false);
    expect(entries.map((e) => e.kind)).toEqual([
      "say",
      "call",
      "call",
      "call",
      "say",
      "note",
      "call",
    ]);
    expect(entries[0]).toMatchObject({ kind: "say", text: "I'll check the PR state first." });
    expect(entries[1]).toMatchObject({
      tool: "Crewlet · Get work item",
      status: "ok",
      durationMs: 40,
    });
    expect(entries[1]).not.toHaveProperty("input");
    expect(entries[2]).toMatchObject({
      tool: "Bash",
      detail: "python3 - <<'EOF'",
      input: "python3 - <<'EOF'\nimport json\n  print(1)",
      inputUnkept: 1,
      status: "ok",
      durationMs: 2400,
    });
    expect(entries[3]).toMatchObject({
      status: "error",
      error: "File does not exist.",
      durationMs: 12,
    });
    expect(
      activityEntries("[tool 1] Bash: npm test\n[failed 1 9ms] exit 1 (+2 more line(s))", false)[0],
    ).toMatchObject({ error: "exit 1…" });
    expect(entries[4]).toMatchObject({
      kind: "say",
      text: "All 363 pass.\nNow checking the base.",
    });
    expect(entries[6]).toMatchObject({ tool: "Grep", status: "unknown" });
  });

  it("reads a call by its last result", () => {
    // A command's harness may show it gone well before the run's record says it failed.
    const entries = activityEntries(
      "[tool 1] terminal: make test\n[ok 1]\nLooking at the log.\n[failed 1] exit code 2: one",
      false,
    );
    expect(entries).toHaveLength(2);
    expect(entries[0]).toMatchObject({ status: "error", error: "exit code 2: one" });
  });

  it("marks a call with no result running while the run is live", () => {
    expect(activityEntries(transcript, true).at(-1)).toMatchObject({ status: "running" });
  });

  it("cuts a file's path at its start and a command at its end", () => {
    const entries = activityEntries(transcript, false);
    expect(entries[3]).toMatchObject({ tool: "Read", detailCut: "start" });
    expect(entries[2]).toMatchObject({ tool: "Bash", detailCut: "end" });
  });

  it("folds lookups by tool and keeps commands apart", () => {
    const entries = activityEntries(transcript, false);
    expect(entries[1]).toMatchObject({ group: "Crewlet · Get work item" });
    expect(entries[3]).toMatchObject({ group: "Read" });
    expect(entries[2]).toMatchObject({ group: entries[2]!.key });
  });

  it("indents an MCP call's arguments when expanded", () => {
    const long = `{"item":"ENG-12","body":"${"x".repeat(200)}"}`;
    const [call] = activityEntries(
      `[tool 1] mcp__crewlet__comment: ${long.slice(0, 150)}…\n[input 1] ${long}`,
      false,
    );
    expect(call).toMatchObject({ kind: "call" });
    expect(call!.kind === "call" && call!.input?.split("\n").length).toBeGreaterThan(1);
  });

  it("keeps a failure whose call began before the view, and drops what else it cannot place", () => {
    const entries = activityEntries(
      "[input 9] rm -rf build\n[ok 9 5ms]\n[failed 8] exit status 1",
      true,
    );
    expect(entries).toEqual([
      {
        kind: "note",
        key: expect.any(String),
        tone: "danger",
        text: "A call failed: exit status 1",
      },
    ]);
  });

  // A MEET READS AS A SCRIPT: one row a message, whoever spoke named as the chart names
  // them, apart from their words. Mutation: a row a line, the writer's key in place of a
  // name, two messages of one writer run together, or a note's row, and a case fails.
  it("reads what the run heard in a meet as who said what, a row a message", () => {
    const names: Record<string, string> = { lead: "Lead Engineer", qa: "Quality" };
    const entries = activityEntries(
      [
        '[tool 1] mcp__crewlet__wait_in_meet: {"meet_id":"m-1"}',
        "[ok 1 237000ms]",
        "[heard 1 lead] Keep the flag.",
        "[heard 1 lead] ",
        "[heard 1 lead] It goes next release.",
        "[heard 2 lead] One more thing.",
        "[heard 3 qa/turn-9] Agreed.",
        "[heard 4] ops left the meet.",
        "Then I'll keep it.",
        "[heard 5 someone-gone] late",
      ].join("\n"),
      false,
      0,
      (handle) => names[handle] ?? handle,
    );
    expect(entries.slice(1).map(({ key: _, ...row }) => row)).toEqual([
      { kind: "heard", from: "Lead Engineer", text: "Keep the flag.\n\nIt goes next release." },
      { kind: "heard", from: "Lead Engineer", text: "One more thing." },
      { kind: "heard", from: "Quality (another run)", text: "Agreed." },
      { kind: "heard", from: "Crewlet", text: "ops left the meet." },
      { kind: "say", text: "Then I'll keep it." },
      { kind: "heard", from: "someone-gone", text: "late" },
    ]);
  });

  // WHOSE NOTE OR MESSAGE REACHED THE RUN is its harness's own words: a colleague's
  // message was called a person's note. Mutation: open every one with the same words.
  it("says what reached the run at work in the words of what handed it over", () => {
    const entries = activityEntries(
      "[steer] a note from ada reached the run\n[steer] ## A message from Lead Engineer about this work, sent while this turn was running",
      true,
    );
    expect(entries.map((e) => ("text" in e ? e.text : ""))).toEqual([
      "A note from ada reached the run",
      "A message from Lead Engineer about this work, sent while this turn was running",
    ]);
  });

  it("keys a row by where it stands in the run, so a view that drops its start keeps it", () => {
    const whole = "first\n[tool 1] Bash: ls\n[ok 1]\nsecond";
    const dropped = "first\n".length;
    const later = activityEntries(whole.slice(dropped), false, dropped);
    expect(later.map((e) => e.key)).toEqual(
      activityEntries(whole, false)
        .slice(1)
        .map((e) => e.key),
    );
  });
});
