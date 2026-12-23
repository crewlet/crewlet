// @vitest-environment node
/**
 * The issue drafted for a likely bug in Crewlet: a report in the project's own
 * shape, whose outside words can do nothing on GitHub but be read, and a link
 * GitHub's sign-in passes on whole.
 */

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, test } from "vitest";
import { repoRoot } from "~/test/engineFiles.ts";
import { defectDraft, issueDraft, issueLink, issuesAbout, lookDraft } from "./issueDraft.ts";
import type { StepMark } from "./phases.ts";

const mark = (over: Partial<StepMark> = {}): StepMark => ({
  tool: "mcp__crewlet__work_update",
  call: '{"key":"ENG-12"}',
  made: 3,
  failed: 3,
  worked: false,
  first: "internal error: no such column: held_by",
  last: "exit code 1",
  harness: "claude-code",
  release: "2.1.300",
  runIn: "container",
  cause: "crewlet",
  why: "The engine's own tool failed on its own database.",
  ...over,
});

const VERSION = "v0.2.0";

/** `body` as GitHub reads it: what stands in its code blocks, and what stands outside them. */
function read(body: string): { inside: string; outside: string } {
  const inside: string[] = [];
  const outside: string[] = [];
  let fence = "";
  for (const line of body.split("\n")) {
    const ticks = /^`{3,}/.exec(line)?.[0] ?? "";
    if (fence === "" && ticks !== "") fence = ticks;
    else if (fence !== "" && ticks.length >= fence.length && line === ticks) fence = "";
    else (fence === "" ? outside : inside).push(line);
  }
  expect(fence, "a code block was left open").toBe("");
  return { inside: inside.join("\n"), outside: outside.join("\n") };
}

/** The title and body a link opens GitHub's form with. */
function opened(href: string): Record<string, string> {
  const url = new URL(href);
  expect(url.origin + url.pathname).toBe("https://github.com/crewlet/crewlet/issues/new");
  return Object.fromEntries(url.searchParams);
}

/** How long a link is once GitHub's sign-in has encoded it again, `!'()*` with the rest. */
const signedOut = (href: string) => encodeURIComponent(href).replace(/[!'()*]/g, "%00").length;

/** The most of `char` whose link holds it whole. */
function longest(char: string): number {
  let [low, high] = [0, 9_000];
  while (low < high) {
    const middle = Math.ceil((low + high) / 2);
    if (issueLink({ title: "t", body: char.repeat(middle) }).whole) low = middle;
    else high = middle - 1;
  }
  return low;
}

describe("the text", () => {
  // A MAINTAINER READS ONE SHAPE OF REPORT, so a draft stands under the headings
  // of the project's own form, in its order.
  //
  // Mutations, each red: rename a heading; put the logs before the environment;
  // leave out the harness's release; leave out the box.
  test("is the project's bug report, with what ran the step", () => {
    const form = readFileSync(join(repoRoot(), ".github/ISSUE_TEMPLATE/bug_report.md"), "utf8");
    const headings = (text: string) => text.split("\n").filter((l) => l.startsWith("## "));
    const { title, body } = issueDraft(mark(), { version: VERSION });
    expect(headings(body)).toHaveLength(3);
    expect(headings(form).filter((h) => headings(body).includes(h))).toEqual(headings(body));
    expect(title).toBe("mcp__crewlet__work_update: exit code 1");
    const { inside, outside } = read(body);
    expect(inside.split("\n")).toEqual([
      'Step: mcp__crewlet__work_update: {"key":"ENG-12"}',
      "Result: Failed all 3 times",
      "Reviewer: The engine's own tool failed on its own database.",
      "internal error: no such column: held_by",
      "exit code 1",
    ]);
    expect(outside).toContain("the turn's reviewer marked it as a likely bug in Crewlet");
    expect(outside.split("\n").filter((l) => l.startsWith("- "))).toEqual([
      "- Crewlet version: v0.2.0, when this was drafted",
      "- Coding harness: Claude Code 2.1.300",
      "- Where the agent ran (`run_in`): container",
    ]);
  });

  // WHAT IS NOT KNOWN IS LEFT OUT, never an empty line to fill.
  //
  // Mutation: draw a section whatever it holds.
  test("leaves out what nobody knows", () => {
    const { title, body } = issueDraft(
      mark({ call: "", first: "", last: "", harness: "", release: "", runIn: "", why: "" }),
      { version: "" },
    );
    expect(title).toBe("mcp__crewlet__work_update: failed all 3 times");
    expect(body.split("\n").filter((l) => l.startsWith("## "))).toEqual(["## What happened"]);
    expect(read(body).inside).toBe("Step: mcp__crewlet__work_update\nResult: Failed all 3 times");
  });

  // A FINDING'S ISSUE SAYS HOW OFTEN, and how many reviewers blamed Crewlet
  // where not all of them did: a maintainer weighs a split verdict otherwise.
  //
  // Mutation: say all of them did.
  test("says how often its finding's turns met the step", () => {
    const said = (turns: number, crewlet: number) =>
      issueDraft(mark(), { version: VERSION, counted: { turns, agents: 2, crewlet } }).body;
    expect(said(4, 3)).toContain(
      "In 7 days the same step went wrong in 4 turns of 2 agents. The reviewers of 3 of those " +
        "turns marked it as a likely bug in Crewlet. The newest:",
    );
    expect(said(4, 4)).toContain("Their reviewers marked it as a likely bug in Crewlet.");
  });

  // A REASON GIVEN FOR ANOTHER CAUSE ARGUES AGAINST THE ISSUE it would stand in.
  //
  // Mutation: quote the reason whatever the mark's cause.
  test("quotes no reviewer who blamed something else", () => {
    const { body } = issueDraft(mark({ cause: "setup", why: "The token has expired." }), {
      version: VERSION,
      counted: { turns: 3, agents: 1, crewlet: 2 },
    });
    expect(body).not.toContain("expired");
    expect(body).not.toContain("Reviewer:");
  });

  // WHAT A TOOL PRINTED CAN ONLY BE READ. Outside a code block a line of it calls
  // a person or closes an issue, as whoever files this.
  //
  // Mutations, each red: hold every block with three backticks; write the step's
  // own words outside one; write the reviewer's outside one.
  test("holds every outside word in a code block it can't end", () => {
    const words = ["@octocat", "Closes #1", "<img src=x>"].map((w) => `\`\`\`\` ${w}`);
    const { body } = issueDraft(
      mark({ call: words[0]!, first: words[1]!, last: "`````", why: words[2]! }),
      { version: VERSION },
    );
    const { inside, outside } = read(body);
    for (const word of ["@octocat", "Closes #1", "<img"]) {
      expect(outside).not.toContain(word);
      expect(inside).toContain(word);
    }
    expect(inside).toContain("`````");
  });

  // Mutation: cut at a code unit, and the last character is half of one.
  test("cuts a long title at a whole character", () => {
    const { title } = issueDraft(mark({ tool: "Bash", last: "🧨".repeat(200) }), { version: "" });
    expect(Array.from(title)).toHaveLength(120);
    expect(title).toBe(`Bash: ${"🧨".repeat(113)}…`);
  });
});

/** A panic's report with every frame it may carry, as the engine keeps it. */
const PANIC = {
  schema: 2,
  class: "engine.panicked",
  fingerprint: "5f4589b203b76f08d230db1f3e70e728fc4bf3afda9ba7596118a7906b697382",
  component: "internal/agent/toolloop",
  site: "internal/agent/toolloop.(*dispatcher).execute",
  site_file: "internal/agent/toolloop/dispatcher.go",
  engine: {
    version: "v0.2.0",
    commit: "4fa80e3b".repeat(5),
    go: "go1.27.2",
    os: "linux",
    arch: "arm64",
  },
  topology: { nodes: "2-3", stream: "embedded", coordination: "nats", sandbox: "container" },
  occurrence: { count: 3, first_seen: "2026-11-06T07:00:00Z", last_seen: "2026-11-06T09:00:00Z" },
  frames: Array.from({ length: 5 }, (_, i) => ({
    function: "internal/agent/toolloop.(*dispatcher).execute.func1",
    file: "internal/agent/toolloop/dispatcher.go",
    line: 1141 + i,
  })),
  facts: { scope: "tool_call", panic_kind: "nil_dereference" },
};

describe("a bug the engine found in itself", () => {
  // THE ENGINE'S REPORT IS THE ISSUE, whole and as it was kept: a maintainer reads
  // the build and the frames in it, and finds another company's by its fingerprint.
  // The widest it writes still opens GitHub's form with its text.
  //
  // Mutations, each red: leave a field out; print it indented through, past what a
  // link holds; leave the place out of the title, so every panic reads alike.
  test("is drafted from the engine's own report, whole", () => {
    const draft = defectDraft({ title: "The engine panicked", payload: PANIC });
    expect(draft.title).toBe("The engine panicked: internal/agent/toolloop.(*dispatcher).execute");
    const { inside, outside } = read(draft.body);
    expect(JSON.parse(inside)).toEqual(PANIC);
    expect(outside).toContain("## What happened");
    expect(outside).toContain("holds nothing of the company that runs it");
    expect(issueLink(draft).whole).toBe(true);
    expect(new URL(issuesAbout(PANIC.fingerprint)).searchParams.get("q")).toBe(
      `is:issue ${PANIC.fingerprint}`,
    );
  });

  // Mutation: read a field of it as if it had to be there.
  test("is drafted from a report this build knows nothing of", () => {
    expect(defectDraft({ title: "Something new", payload: null })).toEqual({
      title: "Something new",
      body: expect.stringContaining("```json\n{\n}\n```"),
    });
  });
});

describe("a finding the Advisor's model put down to a bug in Crewlet", () => {
  const found = {
    title: "Crewlet keeps hitting the same error.",
    named: "store_write_failed",
    counted: ["Times in the last hour: 14", "Servers: 2"],
    cause: "A write that fails is tried for ever.",
  };

  // THE MODEL'S WORDS CAN DO NOTHING ON GITHUB BUT BE READ: they stand in a code block, with
  // what the engine counted, and the title opens on the error's own name, by which the
  // issues about one error are found.
  //
  // Mutations, each red: put the cause outside the block; leave the name out of the title;
  // leave the numbers out; leave the version out.
  test("is drafted from its numbers and the model's words, in a code block", () => {
    const draft = lookDraft(
      { ...found, cause: "A write is tried for ever, says @someone. Closes #1." },
      { version: VERSION },
    );
    expect(draft.title).toBe(
      "store_write_failed: A write is tried for ever, says @someone. Closes #1.",
    );
    const { inside, outside } = read(draft.body);
    expect(inside.split("\n")).toEqual([
      "Found: Crewlet keeps hitting the same error: store_write_failed",
      "Times in the last hour: 14",
      "Servers: 2",
      "Cause: A write is tried for ever, says @someone. Closes #1.",
    ]);
    expect(outside).toContain("## What happened");
    expect(outside).toContain(`- Crewlet version: ${VERSION}, when this was drafted`);
    expect(outside).not.toMatch(/@|#1/);
  });

  // Mutation: say a name, a cause or a version nobody gave as an empty line.
  test("leaves out what nobody knows", () => {
    const draft = lookDraft({ ...found, named: "", cause: "", counted: [] }, { version: "" });
    expect(draft.title).toBe("Crewlet keeps hitting the same error.");
    expect(read(draft.body).inside).toBe("Found: Crewlet keeps hitting the same error");
    expect(draft.body).not.toContain("## Environment");
  });
});

describe("the link", () => {
  // GITHUB SENDS A READER WHO IS NOT SIGNED IN to its sign-in page with the link
  // encoded again inside that page's address, and past about 6,980 characters of
  // that the text is lost. A longer text's link holds the title alone.
  //
  // Mutations, each red: hold the link itself to the limit, encoded once; put
  // the limit at 8,000; count a `*` as one character, which GitHub writes as
  // three; leave the title off a long text's link.
  test("holds the text only where GitHub's sign-in passes it on whole", () => {
    const draft = issueDraft(mark(), { version: VERSION });
    const short = issueLink(draft);
    expect(short.whole).toBe(true);
    expect(opened(short.href)).toEqual({ title: draft.title, body: draft.body });
    for (const char of ["a", "\n", "é", "🧨", "*"]) {
      const text = { title: "t", body: char.repeat(longest(char)) };
      expect(text.body.length, char).toBeGreaterThan(300);
      expect(opened(issueLink(text).href)).toEqual(text);
      expect(signedOut(issueLink(text).href)).toBeLessThanOrEqual(6_971);
      const over = issueLink({ title: "t", body: text.body + char });
      expect(over.whole).toBe(false);
      expect(opened(over.href)).toEqual({ title: "t" });
    }
  });

  // A TITLE GITHUB WOULD REFUSE never reaches it, and however long the title is
  // its own link still fits.
  //
  // Mutation: hand the title over as it stands.
  test("holds a title GitHub takes", () => {
    const { href } = issueLink({ title: "🧨".repeat(400), body: "a".repeat(9_000) });
    expect(Array.from(opened(href).title!)).toHaveLength(256);
    expect(signedOut(href)).toBeLessThanOrEqual(6_971);
  });

  // Mutation: encode it with `encodeURIComponent`, which throws, and the page that
  // draws it breaks.
  test("holds a text cut through a character", () => {
    const { href } = issueLink({ title: "cut \ud83e", body: "\udde8 cut" });
    expect(opened(href)).toEqual({ title: "cut \ufffd", body: "\ufffd cut" });
  });
});
