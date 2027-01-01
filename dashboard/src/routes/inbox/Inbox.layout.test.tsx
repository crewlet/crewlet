/**
 * THE INBOX, LAID OUT: an answer's advance opens the next item at its head, the
 * open item's title fills its first line, and a held call and a form of several
 * questions stay in the column.
 */
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { Inbox } from "./Inbox.tsx";
import {
  InertWebSocket,
  LayoutClient,
  actsApplied,
  firstLineRoom,
  overflowing,
} from "~/test/layout.tsx";
import { eventually } from "~/test/settle.ts";
import heldWords from "../../../../internal/agent/builtin/testdata/ssh_operate_held.json";

const VIEWER = {
  login: "U0FOUNDER",
  grants: ["admin", "worklet"],
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  kind: "human",
  acts: ["comment_on_work_item", "update_work_item", "mark_inbox", "answer_executor"],
};

const ORG = {
  name: "Acme",
  timezone: "UTC",
  roles: [
    { name: "Jane Founder", handle: "jane", kind: "human" },
    { name: "Site Reliability Engineer", handle: "sre", kind: "agent" },
  ],
  units: [],
};

const CONTEXT =
  "The worker restarted cleanly and has held for a day; the volume is mounted where it should be. ".repeat(
    40,
  );

/** An ask put to the reader, with a long context to scroll through. */
function ask(n: number, question: string) {
  return {
    kind: "ask",
    at: new Date(Date.now() - n * 60_000).toISOString(),
    ask: {
      id: `t-${n}`,
      key: `ENG-${n}`,
      project: "ENG",
      title: `Restart loop on host ${n}`,
      type: "task",
      status: "todo",
      comment: `c-${n}`,
      asked_by: "sre",
      asked_at: new Date(Date.now() - n * 60_000).toISOString(),
      body: CONTEXT,
      decision: {
        question,
        options: [
          { id: "keep", label: `Confirmed, keep host ${n} done` },
          { id: "reopen", label: "Reopen it" },
        ],
        recommended: "keep",
        rationale: CONTEXT,
        role: "approver",
      },
      answer_with: "",
    },
  };
}

const FIRST = "Is host 1 stable after the restart?";
const SECOND =
  "Should the restart loop fix ship to every host tonight, or wait until the volume reset is confirmed on staging?";

const ANSWERS: Record<string, unknown> = {
  viewer: VIEWER,
  decisions: { handle: "jane", items: [ask(1, FIRST), ask(2, SECOND)], total: 2, capped: false },
  inbox: {
    handle: "jane",
    notices: [],
    sources: [{ name: "tracker", primary_reasons: [] }],
    unread: 0,
    primary: 0,
  },
  answered_decisions: { handle: "jane", items: [] },
  work_person: {
    handle: "jane",
    version: 1,
    held: true,
    complete: true,
    max_snooze_ahead: 30 * 86_400,
  },
  work_comments: { item: "t-1", key: "ENG-1", title: "Restart loop on host 1", comments: [] },
  work_items: { items: [], total_hint: 0 },
  executors: { runs: [] },
};

let root: Root | null = null;
let host: HTMLElement | null = null;

beforeEach(() => {
  vi.stubGlobal("WebSocket", InertWebSocket);
  vi.stubGlobal("fetch", actsApplied());
  location.hash = "#/inbox/ask/c-1";
});

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.unstubAllGlobals();
  location.hash = "";
});

async function mount(width: number, answers = ANSWERS) {
  host = document.createElement("div");
  host.style.cssText = `display: flex; flex-direction: column; width: ${width}px; height: 720px;`;
  document.body.append(host);
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <LayoutClient answers={answers} org={ORG}>
        <Inbox />
      </LayoutClient>,
    ),
  );
  await eventually(() => expect(title()?.textContent).toBe(FIRST));
  await document.fonts.ready;
}

const title = () => document.querySelector(".crewlet-reading-pane__title");
const scroller = () => document.querySelector<HTMLElement>(".inbox-pane");

// THE PHONE'S WAY BACK SITS AT THE COLUMN'S START, no wider than its words: the column is a grid,
// whose inline axis `justify-self` sets. Mutation: place it with `align-self` alone, and it
// stretches across the column with its words centred.
test("on a phone an item's way back sits at the pane's start", async () => {
  await page.viewport(390, 844);
  await mount(390);
  const back = await eventually(() => {
    const found = document.querySelector<HTMLElement>(".inbox-pane-back");
    expect(found).not.toBeNull();
    return found!;
  });
  const column = back.parentElement!.getBoundingClientRect();
  const inset = parseFloat(getComputedStyle(back.parentElement!).paddingLeft) || 0;
  const box = back.getBoundingClientRect();
  expect(Math.abs(box.left - column.left - inset)).toBeLessThan(2);
  expect(box.width).toBeLessThan(column.width / 2);
});

test("the next item after an answer opens at its head, wherever the last one was scrolled to", async () => {
  await page.viewport(1440, 900);
  await mount(1200);
  const pane = scroller()!;
  pane.scrollTop = pane.scrollHeight;
  expect(pane.scrollTop).toBeGreaterThan(0);
  [...document.querySelectorAll("button")]
    .find((b) => b.textContent?.includes("Confirmed, keep host 1 done"))!
    .click();
  await eventually(() => expect(title()?.textContent).toBe(SECOND));
  expect(pane.scrollTop).toBe(0);
  const head = title()!.getBoundingClientRect();
  const view = pane.getBoundingClientRect();
  expect(head.top).toBeGreaterThanOrEqual(view.top);
  expect(head.bottom).toBeLessThanOrEqual(view.bottom);
});

test("the open item's title fills its first line to within one word, at every width", async () => {
  await page.viewport(1440, 900);
  location.hash = "#/inbox/ask/c-2";
  const loose: string[] = [];
  for (let width = 760; width <= 1240; width += 40) {
    ANSWERS.decisions = {
      handle: "jane",
      items: [ask(2, SECOND), ask(1, FIRST)],
      total: 2,
      capped: false,
    };
    host = document.createElement("div");
    host.style.cssText = `display: flex; flex-direction: column; width: ${width}px; height: 720px;`;
    document.body.append(host);
    root = createRoot(host);
    flushSync(() =>
      root!.render(
        <LayoutClient answers={ANSWERS} org={ORG}>
          <Inbox />
        </LayoutClient>,
      ),
    );
    await eventually(() => expect(title()?.textContent).toBe(SECOND));
    await document.fonts.ready;
    const room = firstLineRoom(title()!);
    if (room !== null) loose.push(`${width}px (gap ${room})`);
    flushSync(() => root?.unmount());
    host.remove();
  }
  ANSWERS.decisions = {
    handle: "jane",
    items: [ask(1, FIRST), ask(2, SECOND)],
    total: 2,
    capped: false,
  };
  expect(loose, "widths where the first line left room for the next two words").toEqual([]);
});

// A LONG ANSWER IN WORDS STOPS AT THREE LINES IN ITS ROW, cut where it is
// laid out: its paragraphs and its list are drawn, and the row does not grow
// with them. Mutation: drop the row's clamp, and the line runs to every block.
test("a long answer in words stops at three lines in its row", async () => {
  await page.viewport(1440, 900);
  const at = new Date(Date.now() - 60 * 60_000).toISOString();
  const reply = [
    "**Pass**, with conditions:",
    ...Array.from({ length: 8 }, (_, i) => `- Condition ${i + 1} holds before the release ships`),
    "",
    "The changelog still needs the migration note.",
  ].join("\n");
  const answered = {
    at,
    ask: { ...ask(3, "Is the release a go?").ask, open: false, answer_with: undefined },
    answer: { by: "jane", by_kind: "human", at, comment: "c-31", body: reply },
  };
  host = document.createElement("div");
  host.style.cssText = "display: flex; flex-direction: column; width: 1200px; height: 720px;";
  document.body.append(host);
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <LayoutClient
        answers={{ ...ANSWERS, answered_decisions: { handle: "jane", items: [answered] } }}
        org={ORG}
      >
        <Inbox />
      </LayoutClient>,
    ),
  );
  await eventually(() => expect(title()?.textContent).toBe(FIRST));
  [...document.querySelectorAll("button")].find((b) => b.textContent === "Answered, 1")!.click();
  const said = await eventually(() => {
    const found = document.querySelector<HTMLElement>(
      ".inbox-list .crewlet-inbox-row__outcome-text",
    );
    expect(found?.querySelector("ul")).toBeTruthy();
    return found!;
  });
  await document.fonts.ready;
  const line = parseFloat(getComputedStyle(said).lineHeight);
  const items = said.querySelectorAll("li");
  expect(items).toHaveLength(8);
  const box = said.getBoundingClientRect();
  expect(box.height).toBeLessThanOrEqual(3 * line + 1);
  // CUT, not short: the last condition is drawn below what is shown.
  expect(items[7]!.getBoundingClientRect().top).toBeGreaterThanOrEqual(box.bottom);
});

/** A run holding an ssh_operate call, worded as the engine words it (`make ssh-held-words`). */
function heldRun() {
  const at = new Date(Date.now() - 5 * 60_000).toISOString();
  return {
    turn_id: "turn-9",
    launch_id: "q9",
    asked_in: "q9",
    agent_handle: "sre",
    status: "awaiting_clarification",
    question_waits: true,
    question: heldWords.long.question,
    question_context: heldWords.long.context,
    decision: {
      question: heldWords.long.question,
      options: [
        { id: "once", label: "Allow once" },
        { id: "deny", label: "Deny" },
      ],
      role: "approver",
    },
    audience_handles: ["jane"],
    held_call: {
      id: "h-9",
      digest: "",
      held_at: at,
      server: "ssh",
      tool: "ssh_operate",
      raw: "ssh_operate",
      fixed: true,
      approvers: "ssh",
      // AS THE ENGINE SENDS IT: the act is what a held call's title is read by.
      act: "ssh_operate",
      delegation: null,
    },
    may_answer: true,
    held_arguments: {
      host: "api-1",
      command: `tar --create --file=${"/srv/releases/nightly-backup-volume".repeat(11)}.tar /srv/old`,
      stdin: `${"/srv/releases/2026-11-08/build-artifacts/".repeat(10)}\n`,
      reason: "The nightly backup fails without the room.",
    },
    started_at: at,
    updated_at: at,
  };
}

/** What the engine lists of a run that waits on the reader. */
function waiting(run: { updated_at: string }): Record<string, unknown> {
  const items = [{ kind: "run", at: run.updated_at, run }];
  return {
    decisions: { handle: "jane", items, total: 1, capped: false },
    executors: { runs: [run] },
  };
}

/**
 * What a run's pane draws past the reading column, past a box of it that `holds` names, or wide
 * enough to scroll it sideways, at a laptop's, a wide screen's and a phone's width. `ready` holds
 * once what is measured stands, `listed` is what the engine lists of the run, and `titled` the
 * pane's title, a held call's own where it is shown what the call would send.
 */
async function pastTheColumn(
  run: { turn_id: string; question: string; updated_at: string },
  holds: string,
  ready: () => void,
  listed = waiting(run),
  titled = run.question,
): Promise<string[]> {
  const answers = { ...ANSWERS, ...listed };
  location.hash = `#/inbox/run/${run.turn_id}`;
  const outside: string[] = [];
  for (const [width, height] of [
    [1440, 900],
    [2560, 1154],
    [390, 844],
  ] as const) {
    await page.viewport(width, height);
    host = document.createElement("div");
    host.style.cssText = `display: flex; flex-direction: column; width: ${width}px; height: ${height}px;`;
    document.body.append(host);
    root = createRoot(host);
    flushSync(() =>
      root!.render(
        <LayoutClient answers={answers} org={ORG}>
          <Inbox />
        </LayoutClient>,
      ),
    );
    await eventually(() => expect(title()?.textContent).toBe(titled));
    await eventually(ready);
    await document.fonts.ready;
    const column = document.querySelector(".crewlet-reading-pane__column")!;
    const inner =
      column.getBoundingClientRect().right - parseFloat(getComputedStyle(column).paddingRight);
    const blocks = document.querySelectorAll(
      ".crewlet-reading-pane__column > *, .crewlet-reading-pane__lead > *",
    );
    expect(blocks.length).toBeGreaterThan(3);
    for (const block of blocks) {
      const right = block.getBoundingClientRect().right;
      if (right > inner + 0.5) {
        outside.push(
          `${width}px: <${block.tagName.toLowerCase()}> ends ${Math.round(right - inner)}px past the column`,
        );
      }
    }
    for (const box of document.querySelectorAll(holds)) {
      for (const part of overflowing(box)) {
        outside.push(`${width}px: ${part} ends past its <${box.tagName.toLowerCase()}>`);
      }
    }
    const pane = scroller()!;
    if (pane.scrollWidth > pane.clientWidth) {
      outside.push(`${width}px: the pane scrolls by ${pane.scrollWidth - pane.clientWidth}px`);
    }
    flushSync(() => root?.unmount());
    host.remove();
    host = null;
    root = null;
  }
  return outside;
}

test("a held call's 400-character command and reason stay inside the reading column, and nothing scrolls sideways", async () => {
  const code = ".crewlet-reading-pane__column pre";
  const run = heldRun();
  const outside = await pastTheColumn(
    run,
    code,
    () => expect(document.querySelectorAll(code)).toHaveLength(2),
    waiting(run),
    "Run a command on api-1?",
  );
  expect(outside).toEqual([]);
});

// THE PANE SENDS AN APPROVING CHOICE AT ONCE (ADR-0125), so what it approves is read there to its
// end: a command as long as one may be is one word to a line breaker. Mutation: draw the fence
// unwrapped, and its end is past the column.
test.each([390, 1440])(
  "at %ipx a question's 4 KiB command stays inside the column",
  async (width) => {
    await page.viewport(width, 720);
    const command = `tar --create --file=${"/srv/releases/nightly-backup-volume".repeat(115)}.tar`;
    const item = ask(1, FIRST);
    const body = `sre asks to run this.\n\n\`\`\`text\n${command}\n\`\`\``;
    const asked = {
      ...item,
      ask: { ...item.ask, body, act: { kind: "ssh_operate", approve: "keep" } },
    };
    const decisions = { handle: "jane", items: [asked], total: 1, capped: false };
    await mount(width, { ...ANSWERS, decisions });
    const code = document.querySelector(".crewlet-reading-pane__lead .exact-text")!;
    expect(code.textContent).toBe(command);
    expect(overflowing(code)).toEqual([]);
    expect(code.scrollHeight).toBeLessThanOrEqual(code.clientHeight);
    const pane = scroller()!;
    expect(pane.scrollWidth).toBeLessThanOrEqual(pane.clientWidth);
  },
);

/** A run asking two questions at once, each as long as one may be, with a path that has no break. */
function askingRun() {
  const at = new Date(Date.now() - 5 * 60_000).toISOString();
  const path = "internal/agent/builtin/testdata/recorded_answers_of_every_supported_harness.json";
  const long = "The recorded answers are read by four suites, and moving them changes each one. ";
  const options = [
    { id: "1", label: path, detail: long.repeat(6) },
    { id: "2", label: "Leave them where they are" },
  ];
  return {
    turn_id: "turn-8",
    launch_id: "q8",
    asked_in: "q8",
    agent_handle: "sre",
    status: "awaiting_clarification",
    question_waits: true,
    question: "2 questions: Where, Checks",
    question_context: "",
    questions: [
      {
        id: "1",
        header: "Where",
        question: `Where should they live? ${long.repeat(3)}`,
        options,
        multiple: false,
        recommended: ["1"],
      },
      { id: "2", header: "Checks", question: `Which of ${path} stay?`, options, multiple: true },
    ],
    audience_handles: ["jane"],
    started_at: at,
    updated_at: at,
  };
}

// SEVERAL QUESTIONS KEEP TO THE COLUMN with their longest words and their "Something else" open.
// Mutation: hold a question or an option to one line, and the path ends past it.
test("a form of several questions stays inside the reading column, its own fields open", async () => {
  const question = ".crewlet-form-section";
  const outside = await pastTheColumn(askingRun(), question, () => {
    const asked = document.querySelectorAll(question);
    expect(asked).toHaveLength(2);
    if (document.querySelector(`${question} textarea`) === null) {
      // Each question's last control is its "Something else".
      for (const one of asked) [...one.querySelectorAll("input")].at(-1)!.click();
    }
    expect(document.querySelectorAll(`${question} textarea`)).toHaveLength(2);
  });
  expect(outside).toEqual([]);
});

// AND SO DO THEIR ANSWERS, read back under them.
// Mutation: hold an answer to one line, and the path ends past it.
test("the answers to several questions stay inside the reading column", async () => {
  const run = { ...askingRun(), status: "resumed", question_waits: false };
  const list = '[aria-label="Questions"]';
  const answer = { by: "jane", by_kind: "human", at: run.updated_at, body: "" };
  const answers = [
    { question: "1", options: ["1"] },
    { question: "2", options: ["1", "2"] },
  ];
  const outside = await pastTheColumn(
    run,
    list,
    () => expect(document.querySelectorAll(`${list} strong`)).toHaveLength(3),
    {
      decisions: { handle: "jane", items: [], total: 0, capped: false },
      answered_decisions: {
        handle: "jane",
        items: [{ at: run.updated_at, run, answer, answers }],
      },
    },
  );
  expect(outside).toEqual([]);
});
