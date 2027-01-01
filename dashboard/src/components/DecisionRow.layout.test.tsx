/**
 * A DECISION'S WORDS KEEP THE ROW, whatever its answers say: beside long
 * answers the words once wrapped every few words in a sliver of the row. The
 * answers sit beside the words only while both fit, under them otherwise; no
 * answer's label breaks; the item a row quotes is held to two lines; and the
 * question behind an approving choice is shown whole in its dialog.
 */
import "~/test/layout.tsx";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { InertWebSocket, LayoutClient, actsApplied, overflowing } from "~/test/layout.tsx";
import { laidOut } from "~/test/laidOut.ts";
import type { DecisionSubject } from "~/lib/decisions.ts";
import { eventually } from "~/test/settle.ts";
import type { WorkAskRow } from "~/protocol/index.ts";
import { DecisionList } from "./DecisionRow.tsx";

const VIEWER = {
  login: "U0FOUNDER",
  grants: ["admin", "worklet"],
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  kind: "human",
  acts: ["comment_on_work_item", "update_work_item"],
};

/** An ask put to the reader by `by`, with a recommendation, so it offers Accept and Change. */
function ask(n: number, by: string, over: Partial<WorkAskRow> = {}): DecisionSubject {
  const at = new Date(Date.now() - n * 60_000).toISOString();
  return {
    kind: "ask",
    at,
    ask: {
      id: `t-${n}`,
      key: `ENG-${n}`,
      project: "ENG",
      title: `Item ${n}`,
      type: "task",
      status: "todo",
      comment: `c-${n}`,
      asked_by: by,
      asked_at: at,
      body: "",
      decision: {
        question: `Ship change ${n} to every host tonight, or wait for staging?`,
        options: [
          { id: "ship", label: "Ship it tonight" },
          { id: "wait", label: "Wait for staging" },
        ],
        recommended: "ship",
        role: "approver",
      },
      answer_with: "",
      ...over,
    },
  } as unknown as DecisionSubject;
}

const ORG = {
  name: "Acme",
  timezone: "UTC",
  roles: [
    { name: "Jane Founder", handle: "jane", kind: "human" },
    { name: "Product Manager", handle: "pm", kind: "agent" },
    { name: "QA Engineer", handle: "qa", kind: "agent" },
    { name: "Senior App Engineer", handle: "app", kind: "agent" },
  ],
  units: [],
};

const WORDS =
  "GP-748 comment: Build: swap FlashcardIcon for the spec's line icon in the Library and Learning decks headers, then delete it, and keep the old icon until the release notes go out (frontend)";

/** A run parked on a question put to the reader, quoting [WORDS] as its question. */
const RUN = {
  kind: "run",
  at: new Date().toISOString(),
  run: {
    turn_id: "run-1",
    launch_id: "l-1",
    asked_in: "l-1",
    agent_handle: "qa",
    status: "awaiting_clarification",
    question_waits: true,
    question: WORDS,
    question_context: "",
    paused_at: new Date().toISOString(),
    updated_at: new Date().toISOString(),
    pause_ttl_seconds: 3_600,
    needs_you: true,
    may_answer: true,
    work_item: { backend: "native", id: "t-708", key: "ENG-708", project: "ENG" },
  },
} as unknown as DecisionSubject;

let root: Root | null = null;
let host: HTMLElement | null = null;

beforeEach(() => {
  vi.stubGlobal("WebSocket", InertWebSocket);
  vi.stubGlobal("fetch", actsApplied());
});

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.unstubAllGlobals();
});

async function mount(width: number) {
  host = document.createElement("div");
  host.style.width = `${width}px`;
  document.body.append(host);
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <LayoutClient answers={{}} org={ORG}>
        <DecisionList subjects={[RUN]} decider={{ handle: "jane" }} now={Date.now()} />
      </LayoutClient>,
    ),
  );
  await document.fonts.ready;
  await laidOut();
  const row = host.querySelector<HTMLElement>(".decision-item")!;
  const words = row.querySelector<HTMLElement>(".decision-text")!;
  const sub = row.querySelector<HTMLElement>(".decision-sub")!;
  const buttons = Array.from(row.querySelectorAll<HTMLElement>(".decision-actions button"));
  const box = (el: Element) => el.getBoundingClientRect();
  const inner = box(row).width - parseFloat(getComputedStyle(row).paddingLeft) * 2;
  return { row, words, sub, buttons, box, inner };
}

// A phone-narrow row: the words' reading width and the answer do not both fit.
test("in a row too narrow for words and answers, the answers go under the words, which take the row", async () => {
  const { words, buttons, box, inner } = await mount(360);
  expect(buttons).toHaveLength(1);
  expect(box(words).width).toBeGreaterThan(inner - 1);
  for (const b of buttons) expect(box(b).top).toBeGreaterThanOrEqual(box(words).bottom);
});

test("in a wide row the answers sit beside words that keep a reading width", async () => {
  const { words, buttons, box } = await mount(900);
  for (const b of buttons) expect(box(b).left).toBeGreaterThan(box(words).right);
  expect(box(words).width).toBeGreaterThanOrEqual(320);
});

test.each([360, 500, 900])(
  "at %ipx no answer's label breaks, and the quoted item holds two lines",
  async (width) => {
    const { sub, buttons } = await mount(width);
    for (const b of buttons) {
      // The label's own words, one line of them.
      const tops = new Set<number>();
      const texts = document.createTreeWalker(b, NodeFilter.SHOW_TEXT);
      for (let t = texts.nextNode(); t; t = texts.nextNode()) {
        const range = document.createRange();
        range.selectNodeContents(t);
        for (const r of range.getClientRects()) if (r.width > 0) tops.add(Math.round(r.top));
      }
      expect(tops.size, b.textContent ?? "").toBe(1);
    }
    const line = parseFloat(getComputedStyle(sub).lineHeight);
    expect(sub.getBoundingClientRect().height).toBeLessThanOrEqual(2 * line + 1);
    expect(sub.title).toBe(WORDS);
  },
);

// A FITTED LIST BEING ANSWERED IN: the options an ask opens grow its block,
// and fitted it was hidden mid-answer, its field and focus with it.
test("answering in a fitted list keeps the ask being answered in view, alone", async () => {
  host = document.createElement("div");
  host.style.cssText = "width: 520px; height: 240px; display: flex; flex-direction: column;";
  document.body.append(host);
  root = createRoot(host);
  const fits: number[] = [];
  flushSync(() =>
    root!.render(
      <LayoutClient answers={{ viewer: VIEWER }} org={ORG}>
        <DecisionList
          subjects={[ask(1, "pm"), ask(2, "qa"), ask(3, "app")]}
          decider={{ handle: "jane" }}
          now={Date.now()}
          onFit={(n) => fits.push(n)}
        />
      </LayoutClient>,
    ),
  );
  await document.fonts.ready;
  await laidOut();
  const change = await eventually(() => {
    const b = Array.from(host!.querySelectorAll("button")).find((x) => x.textContent === "Change");
    if (!b || b.hasAttribute("disabled") || b.getAttribute("aria-disabled") === "true")
      throw new Error("Change is not ready");
    return b;
  });
  change.click();
  await eventually(() => expect(host!.querySelector(".decision-answer.is-open")).not.toBeNull());
  const groups = host.querySelectorAll(".decision-group");
  expect(groups).toHaveLength(1);
  expect(getComputedStyle(groups[0]!).visibility).toBe("visible");
  expect(fits.at(-1)).toBe(1);
});

// WHAT A CHOICE APPROVES IS READ TO ITS END (ADR-0125): a command as long as one
// may be is one word to a line breaker. Mutation: draw the fence unwrapped, or
// hold the question to a height, and its end is past an edge of the dialog.
test.each([390, 1280])(
  "at %ipx the question behind an approving choice stands whole in its dialog",
  async (width) => {
    await page.viewport(width, 720);
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    const command = `tar --create --file=${"/srv/releases/nightly-backup-volume".repeat(115)}.tar`;
    const body = `app asks to run this.\n\n\`\`\`text\n${command}\n\`\`\`\n\nThe disk is full.`;
    const asked = ask(1, "app", { body, act: { kind: "ssh_operate", approve: "ship" } });
    flushSync(() =>
      root!.render(
        <LayoutClient answers={{ viewer: VIEWER }} org={ORG}>
          <DecisionList subjects={[asked]} decider={{ handle: "jane" }} now={Date.now()} />
        </LayoutClient>,
      ),
    );
    await document.fonts.ready;
    const dialog = await eventually(() => {
      const review = [...host!.querySelectorAll("button")].find(
        (b) => b.textContent === "Review and accept",
      );
      if (!document.querySelector('[role="dialog"]')) review?.click();
      const opened = document.querySelector('[role="dialog"]');
      if (!opened) throw new Error("the review is not open");
      return opened;
    });
    await laidOut();
    const code = dialog.querySelector(".exact-text")!;
    expect(code.textContent).toBe(command);
    expect(overflowing(dialog)).toEqual([]);
    expect(code.scrollWidth).toBeLessThanOrEqual(code.clientWidth);
    expect(code.scrollHeight).toBeLessThanOrEqual(code.clientHeight);
    // READ ON TO ITS LAST WORDS, they stand above the button that sends the choice.
    const last = [...dialog.querySelectorAll("p")].find(
      (p) => p.textContent === "The disk is full.",
    )!;
    last.scrollIntoView();
    await laidOut();
    const send = [...dialog.querySelectorAll("button")].find(
      (b) => b.textContent === "Ship it tonight",
    )!;
    const box = last.getBoundingClientRect();
    expect(box.bottom).toBeLessThanOrEqual(send.getBoundingClientRect().top);
    expect(document.elementFromPoint(box.left + 2, box.bottom - 2)).toBe(last);
  },
);
