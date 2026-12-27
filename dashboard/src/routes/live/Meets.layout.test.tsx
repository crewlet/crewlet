/**
 * A MEET'S PAGE, LAID OUT: whose words each message is and the way to its
 * writer's transcript are read at every width. On a phone nothing runs past the
 * page, and a link that does not fit beside a name goes under it, never over it.
 */
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import {
  InertWebSocket,
  LayoutClient,
  ellipsed,
  overflowing,
  sidewaysScrollers,
} from "~/test/layout.tsx";
import { laidOut } from "~/test/laidOut.ts";
import { eventually } from "~/test/settle.ts";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import type { MeetAnswer, MeetMessage, MeetParticipant } from "~/protocol/index.ts";
import { MeetScreen } from "./Meets.tsx";

const ID = "6f1d2c3b-0a9e-4c8d-9b7a-1e2f3a4b5c6d";
const AT = "2026-12-20T10:00:00Z";

// A phone's row holds each name, and "Senior App Engineer" not beside its link.
const ORG = {
  name: "Acme",
  timezone: "UTC",
  roles: [
    { name: "Product Manager", handle: "pm", kind: "agent" },
    { name: "Senior App Engineer", handle: "app", kind: "agent" },
    { name: "QA Engineer", handle: "qa", kind: "agent" },
  ],
  units: [],
};

const called = (seat: string, over: Partial<MeetParticipant> = {}): MeetParticipant => ({
  seat,
  run: "",
  needed: true,
  state: "joined",
  how: "run",
  reason: "",
  at: AT,
  waiting: "",
  turn_id: `t-${seat}`,
  launch_id: `l-${seat}`,
  done: false,
  ...over,
});

const said = (seq: number, from: string, over: Partial<MeetMessage> = {}): MeetMessage => ({
  seq,
  at: AT,
  from,
  to: [],
  words: "Keep the old icon until the release notes go out, and take it out after.",
  asks_answer: false,
  kind: "",
  event_id: `e-${seq}`,
  turn_id: `t-${from}`,
  ...over,
});

const ANSWER: MeetAnswer = {
  meet: {
    id: ID,
    summary: "Settle the launch date",
    depth: 1,
    caller: { seat: "pm", turn_id: "t-pm", launch_id: "l-pm", works_for: "founder" },
    participants: [called("app"), called("qa"), called("pm", { run: "t-other" })],
    status: "open",
    budget: 16,
    used: 4,
    outcome: { seq: 2, by: "pm/t-other", at: AT },
    closed_by: "",
    close_reason: "",
    opened_at: AT,
    last_at: AT,
    closed_at: "",
  },
  available: true,
  // THE WIDEST A HEADING GETS: one writer to one reader with both marks; and a
  // message that is not here, whose line is a list's plain item.
  messages: [
    said(1, "pm", { asks_answer: true }),
    said(2, "app", { to: ["qa"], asks_answer: true, kind: "missing" }),
    said(4, "qa"),
  ],
  cut: false,
  coverage: { nodes: [], complete: true },
};

let root: Root | null = null;
let host: HTMLElement | null = null;

beforeEach(() => {
  vi.stubGlobal("WebSocket", InertWebSocket);
});

afterEach(() => {
  flushSync(() => root?.unmount());
  root = null;
  host?.remove();
  host = null;
  vi.unstubAllGlobals();
});

/** The meet's page in a column `width` wide, once its messages are drawn in the page's own type. */
async function draw(width: number): Promise<HTMLElement> {
  host = document.createElement("div");
  host.className = "app";
  host.style.cssText = `width: ${width}px`;
  document.body.append(host);
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <LayoutClient answers={{ meet: ANSWER, viewer: ADMIN_VIEWER }} org={ORG}>
        <MeetScreen id={ID} />
      </LayoutClient>,
    ),
  );
  await eventually(() => expect(host!.querySelectorAll("[data-seq]")).toHaveLength(3));
  await document.fonts.ready;
  await laidOut();
  return host;
}

/** Each link to a transcript, with the name its row opens with. */
const links = (box: HTMLElement) =>
  [...box.querySelectorAll<HTMLElement>('a[aria-label*="transcript"]')].map((link) => ({
    link,
    name: link.parentElement!.firstElementChild as HTMLElement,
  }));

// Mutation: take `wrap` from a message's heading, and its time runs past the page;
// from a seat's cell, and the seat's name is cut to make room for the link; give the
// list its own indent back, and its words start past the page's own edge.
test("a meet's page is read whole at 390 px", async () => {
  await page.viewport(390, 900);
  const box = await draw(358);
  expect(links(box)).toHaveLength(6);
  for (const { link, name } of links(box)) {
    expect(ellipsed(name), `${name.textContent} is cut`).toBe(false);
    expect(ellipsed(link)).toBe(false);
  }
  const words = box.querySelector<HTMLElement>(".meet-words")!;
  const cards = [...box.querySelectorAll<HTMLElement>(".crewlet-card")];
  expect(cards.filter((card) => card.contains(words))).toHaveLength(1);
  for (const at of [words, ...cards]) {
    expect(overflowing(at)).toEqual([]);
    expect(sidewaysScrollers(at)).toEqual([]);
  }
  const missing = [...words.children].find((li) => li.textContent?.startsWith("Message 3"))!;
  for (const li of [missing, words.querySelector("[data-seq]")!]) {
    expect(li.getBoundingClientRect().left).toBe(words.getBoundingClientRect().left);
  }
  expect(getComputedStyle(missing).listStyleType).toBe("none");
  expect(words.getBoundingClientRect().left).toBe(
    words.parentElement!.getBoundingClientRect().left +
      parseFloat(getComputedStyle(words.parentElement!).paddingInlineStart),
  );
});

// Mutation: put the link in a column of its own again, and it stands past every other.
test("the way to a transcript stands beside its name at 1440 px", async () => {
  await page.viewport(1440, 900);
  const box = await draw(1180);
  expect(links(box)).toHaveLength(6);
  for (const { link, name } of links(box)) {
    const [at, by] = [link.getBoundingClientRect(), name.getBoundingClientRect()];
    expect(at.left - by.right, `${name.textContent}’s link is apart from it`).toBeLessThan(16);
    expect(at.top).toBeLessThan(by.bottom);
    expect(at.bottom).toBeGreaterThan(by.top);
  }
});
