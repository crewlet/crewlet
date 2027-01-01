/**
 * The Inbox: what a person decides and what reached them, read one item at a
 * time beside the list, and the gestures they make on it as themselves.
 *
 * Its failure modes are quiet ones. A mark that sent the whole inbox back
 * erased a snooze made in another tab; a row drawn as anybody but whoever the
 * record names put a stranger where a person belongs; a link on a key another
 * task claimed first opened that task; a Snoozed list that listed everything;
 * an option that sent something other than the choice, or answered beside the
 * one write every surface answers through; an answered question that came
 * back as an update; and "posted to #leadership" promised on an ask that
 * promised nothing.
 */

import { githubHost, markIn } from "~/test/codeHost.ts";
import { asReaders } from "~/test/decisions.ts";
import {
  act,
  cleanup,
  createEvent,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { Announcer, AppShell, LayerHost, ToastProvider } from "@crewlethq/ui";

import { Inbox } from "./Inbox.tsx";
import { buildPageView } from "~/app/assistant/view.ts";
import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { WRITE_REASONS } from "~/lib/useWriteAccess.ts";
import { reloadForTest } from "~/lib/prefs.ts";
import { LiveSocket, Store, setStepUpConfirmer } from "~/protocol/index.ts";
import { FrameReadings } from "~/app/Shell.tsx";
import { healthFrame } from "~/test/health.ts";

/** The host a link names, parsed as the browser parses it, never read off its text. */
const hostOf = (href: string | null) =>
  href === null ? null : new URL(href, location.href).hostname;
import { installScreen } from "~/testing.tsx";
import { withDerived } from "~/test/org.ts";
import { settled } from "~/test/settle.ts";
import { ACT_ERRORS } from "~/contract/errors.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";
import { fakeTransition } from "~/test/motion.ts";
import { engineFile } from "~/test/engineFiles.ts";

// THE PANE AND THE KIT AS THEY ARE, unless a case asks otherwise: a case
// sets `seam.twice` to stand a pane in that tells the screen of one answer
// twice in one tick, which no pane does today (a pressed control is busy
// until its write returns) and the screen must hold to all the same; and
// what the screen announces is kept in `seam.announced`.
const seam = vi.hoisted(() => ({ twice: false, announced: [] as string[] }));
vi.mock("./InboxPane.tsx", async (importOriginal) => {
  const real = await importOriginal<typeof import("./InboxPane.tsx")>();
  return {
    ...real,
    InboxPane: (props: Parameters<typeof real.InboxPane>[0]) =>
      seam.twice ? (
        <button
          type="button"
          onClick={() => {
            const said = {
              kind: "choice",
              id: "hold",
              label: "Hold release",
              recommended: true,
            } as const;
            props.onSettled("Answered", said);
            props.onSettled("Answered", said);
          }}
        >
          Answer twice
        </button>
      ) : (
        <real.InboxPane {...props} />
      ),
  };
});
vi.mock("@crewlethq/ui", async (importOriginal) => {
  const kit = await importOriginal<typeof import("@crewlethq/ui")>();
  return {
    ...kit,
    announce: (text: string) => {
      seam.announced.push(text);
      kit.announce(text);
    },
  };
});

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

const EVERY_TOOL = [
  "comment_on_work_item",
  "answer_executor",
  "update_work_item",
  "mark_inbox",
  "code_mark_inbox",
  "artifact_mark_inbox",
  "write_page",
];

const JANE = {
  login: "U0FOUNDER",
  grants: ["admin", "worklet", "doclet"],
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  kind: "human",
  acts: EVERY_TOOL,
};

const ORG = {
  name: "Nimbus",
  timezone: "UTC",
  roles: [
    { name: "Jane Founder", handle: "jane", kind: "human" },
    { name: "Maya Ops", handle: "maya", kind: "human" },
    { name: "CTO", handle: "cto", kind: "agent" },
  ],
  units: [],
};

const DECISION = {
  question: "Hold the 2.4 release until the scheduler migration lands?",
  options: [
    { id: "hold", label: "Hold release" },
    { id: "ship", label: "Ship anyway", detail: "Migration ships as a manual step" },
  ],
  recommended: "hold",
  rationale: "The only cost is the webinar slot.",
  role: "approver" as const,
};

function askItem(decision: Record<string, unknown> = DECISION) {
  return {
    kind: "ask",
    at: new Date(Date.now() - 12 * 60_000).toISOString(),
    ask: {
      id: "t-12",
      key: "LEAD-12",
      project: "LEAD",
      title: "Q4 release plan",
      type: "task",
      status: "todo",
      comment: "c-12",
      asked_by: "cto",
      asked_at: new Date(Date.now() - 12 * 60_000).toISOString(),
      body: "2.4 is scheduled for Thursday.",
      decision,
      answer_with: "",
    },
  };
}

function notice(id: string, extra: Record<string, unknown> = {}) {
  return {
    record_id: id,
    log_seq: Number(id.replace(/\D/g, "")) || 1,
    log_stream: "CREWLET_TRACKER_LOG",
    log_generation: 1,
    at: new Date(Date.now() - 60_000).toISOString(),
    reason: "watcher",
    primary: false,
    addressed: false,
    kind: "comment",
    subject_id: "t-91",
    subject_key: "PROD-91",
    excerpt: `something about ${id}`,
    actor: "cto",
    actor_kind: "agent",
    read: false,
    ...extra,
  };
}

/**
 * A notice as the composed inbox carries it: a code notice (`codeNotice`) or
 * an artifact's (`artifactNotice`) as it is, and any other as Worklet's, its
 * own shape whole in `extra`.
 */
function composedOf(n: Record<string, unknown>): Record<string, unknown> {
  if (n.source === "code" || n.source === "artifacts") return n;
  return {
    source: "tracker",
    record_id: n.record_id,
    position: { stream: n.log_stream, generation: n.log_generation, seq: n.log_seq },
    at: n.at,
    reason: n.reason,
    primary: n.primary,
    addressed: n.addressed,
    kind: n.kind,
    subject: { id: n.subject_id, key: n.subject_key },
    excerpt: n.excerpt,
    actor: n.actor,
    actor_kind: n.actor_kind,
    read: n.read,
    snoozed: n.snoozed,
    snoozed_until: n.snoozed_until,
    extra: n,
  };
}

/** A notice Gitlet routed, as the composed inbox carries it. */
const CODE_AT = { stream: "CREWLET_CODE_LOG", generation: 1, seq: 40 };
const HEAD_OID = "f".repeat(40);

/**
 * web!42's own answers as a gated change: main requires unit and e2e (lint
 * runs unrequired), and holds `.crewlet/**` to a person's approval, which
 * waits on `waitsOn`; its head revision touches three paths, one of them
 * only whitespace and one only comments.
 */
function gatedChange({ waitsOn }: { waitsOn: string }) {
  const check = (name: string, state: string, extra: Record<string, unknown> = {}) => ({
    repo_id: "id-web",
    repo: "web",
    oid: HEAD_OID,
    target: "refs/heads/main",
    name,
    attempt: 1,
    state,
    purpose: "head",
    ...extra,
  });
  return {
    code_change: {
      change: {
        id: "change-42",
        repo_id: "id-web",
        repo: "web",
        number: 42,
        title: "Retry the upload once",
        state: "open",
        source_ref: "refs/heads/retry",
        target_ref: "refs/heads/main",
        head: HEAD_OID,
        revision: 2,
        owner: "cto",
        owner_kind: "agent",
        readiness: {
          met: 1,
          total: 3,
          first: "unit failed",
          preconditions: [
            {
              kind: "human_approval",
              state: "unmet",
              waits_on: [{ handle: waitsOn, kind: "person" }],
              detail: `revision 2 touches .crewlet/**, which refs/heads/main holds to a person's approval: it waits on ${waitsOn}`,
            },
            { kind: "check", state: "unmet", detail: "unit failed" },
            { kind: "mergeable", state: "met", detail: "merges cleanly" },
          ],
        },
      },
      revisions: [
        {
          n: 2,
          head: HEAD_OID,
          pusher: "cto",
          pusher_kind: "agent",
          position: CODE_AT,
          at: "2026-09-30T11:00:00Z",
          facts: {
            target_ref: "refs/heads/main",
            target_oid: "e".repeat(40),
            touched: [".crewlet/checks.yaml", "app.go", "util.go"],
            classes: { whitespace_only: [1], comment_only: [2], complete: true },
            node: "git-a",
          },
        },
      ],
      position: CODE_AT,
      level: "session",
    },
    code_checks: {
      checks: [
        check("unit", "failed", { required: true, duration_ms: 64_000 }),
        check("e2e", "running", { required: true }),
        check("lint", "passed", { duration_ms: 3_000 }),
      ],
      position: CODE_AT,
      level: "session",
    },
  };
}

function codeNotice(id: string, extra: Record<string, unknown> = {}) {
  const n = {
    record_id: id,
    log_seq: Number(id.replace(/\D/g, "")) || 1,
    log_stream: "CREWLET_CODE_LOG",
    log_generation: 1,
    at: new Date(Date.now() - 30_000).toISOString(),
    reason: "review_requested",
    primary: true,
    addressed: true,
    repo: "web",
    change_id: "change-42",
    change_ref: "web!42",
    excerpt: "Retry the upload once, not twice.",
    change: { title: "Retry the upload once", state: "open" },
    read: false,
    ...extra,
  };
  return {
    source: "code",
    record_id: id,
    position: { stream: n.log_stream, generation: n.log_generation, seq: n.log_seq },
    at: n.at,
    reason: n.reason,
    primary: n.primary,
    addressed: n.addressed,
    kind: "change",
    subject: { id: n.change_id, key: n.change_ref, title: n.change.title },
    excerpt: n.excerpt,
    read: n.read,
    snoozed: (n as { snoozed?: boolean }).snoozed,
    extra: n,
  };
}

/** A comment on one of Jane's artifacts, as the composed inbox carries it. */
function artifactNotice(id: string, extra: Record<string, unknown> = {}) {
  const n = {
    record_id: id,
    log_seq: Number(id.replace(/\D/g, "")) || 1,
    log_stream: "CREWLET_ARTIFACTS_LOG",
    log_generation: 1,
    at: new Date(Date.now() - 20_000).toISOString(),
    reason: "owner",
    primary: true,
    addressed: false,
    op: "comment_open",
    artifact: "art-1",
    thread: "th-1",
    remark: "The **Q3** numbers look off",
    excerpt: "The **Q3** numbers look off",
    actor: "maya",
    actor_kind: "human",
    title: "Q3 plan",
    artifact_kind: "doc",
    read: false,
    ...extra,
  };
  return {
    source: "artifacts",
    record_id: id,
    position: { stream: n.log_stream, generation: n.log_generation, seq: n.log_seq },
    at: n.at,
    reason: n.reason,
    primary: n.primary,
    addressed: n.addressed,
    kind: "comment",
    subject: { id: n.artifact, title: n.title },
    excerpt: n.excerpt,
    actor: n.actor,
    actor_kind: n.actor_kind,
    read: n.read,
    snoozed: (n as { snoozed?: boolean }).snoozed,
    extra: n,
  };
}

/** A composed `inbox` page of notices, every source read. */
function inboxOf(notices: unknown[], extra: Record<string, unknown> = {}) {
  return {
    handle: "jane",
    notices: (notices as Record<string, unknown>[]).map(composedOf),
    sources: [
      { name: "tracker", primary_reasons: [] },
      { name: "code", primary_reasons: [] },
      { name: "artifacts", primary_reasons: [] },
    ],
    unread: 0,
    primary: 0,
    ...extra,
  };
}

type Answer = unknown | ((params: Record<string, unknown>) => Promise<unknown>);

const QUIET: Record<string, Answer> = {
  decisions: { handle: "jane", items: [], total: 0, capped: false },
  inbox: inboxOf([]),
  answered_decisions: { handle: "jane", items: [] },
  work_person: {
    handle: "jane",
    version: 1,
    held: true,
    complete: true,
    max_snooze_ahead: 30 * 86_400,
  },
  work_comments: { item: "t", key: "LEAD-12", title: "Q4 release plan", comments: [] },
  work_items: { items: [], total_hint: 0 },
  executors: { runs: [] },
};

let asked: { kind: string; params: Record<string, unknown> }[];
let posted: { tool: string; args: Record<string, unknown> }[];
/** What the engine answers a press of each tool with, where not `applied`. */
let actAnswers: Record<
  string,
  | { outcome: string; receipt: Record<string, unknown> }
  | { refused: number; body: Record<string, unknown> }
>;
/** Every address the screen fetched, a REST read's as much as a write's. */
let fetched: string[];
/** Gitlet's REST answers a case serves, by question; any other is 404. */
let rest: Record<string, unknown>;

/**
 * Midday on the company's clock (the fixture org keeps UTC).
 *
 * Every fixture notice is stamped a minute (an ask twelve) before
 * `Date.now()`, so the time a row draws and the day a snooze preset lands on
 * are the same on every run. Only `Date` is faked here; the one case about
 * the moment before the next item opens fakes its timer as well.
 */
const PINNED_NOW = "2026-09-30T12:00:00Z";

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date(PINNED_NOW));
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  location.hash = "#/inbox";
  asked = [];
  posted = [];
  actAnswers = {};
  fetched = [];
  rest = {};
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit) => {
      fetched.push(String(url));
      // A CODE QUESTION over REST, answered from the case's `rest`, by name —
      // or, where the case answers it by its URL (a page by its cursor), by
      // the function it holds there.
      const query = /\/query\/([a-z_]+)/.exec(String(url))?.[1];
      if (query) {
        const found = rest[query];
        const answer =
          typeof found === "function"
            ? (found as (u: URL) => unknown)(new URL(String(url), "http://x"))
            : found;
        return new Response(JSON.stringify(answer ?? {}), {
          status: answer ? 200 : 404,
          headers: { "Content-Type": "application/json" },
        });
      }
      const tool = decodeURIComponent(String(url).split("/operator/act/")[1] ?? "");
      const body = JSON.parse(init.body as string) as { args: Record<string, unknown> };
      posted.push({ tool, args: body.args });
      const answer = actAnswers[tool] ?? { outcome: "applied", receipt: {} };
      if ("refused" in answer) {
        return new Response(JSON.stringify(answer.body), {
          status: answer.refused,
          headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
        });
      }
      return new Response(
        JSON.stringify({
          tool,
          outcome: answer.outcome,
          // EACH TOOL ANSWERS ON ITS OWN DOMAIN'S LOG, as the engine does.
          position:
            answer.outcome !== "applied"
              ? null
              : tool === "code_mark_inbox"
                ? "CREWLET_CODE_LOG@1:99"
                : tool === "artifact_mark_inbox"
                  ? "CREWLET_ARTIFACTS_LOG@1:99"
                  : "CREWLET_TRACKER_LOG@1:99",
          receipt: answer.receipt,
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      );
    }),
  );
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  localStorage.clear();
  reloadForTest();
  location.hash = "";
});

function mount({
  answers = {},
  viewer = JANE,
  agents = [],
  services,
  shell = false,
}: {
  answers?: Record<string, Answer>;
  viewer?: Record<string, unknown>;
  agents?: Record<string, unknown>[];
  services?: Record<string, string>;
  /** Inside the kit's shell, whose content column is the screen's width. */
  shell?: boolean;
} = {}) {
  const store = new Store();
  store.applyHealth(healthFrame({ nodes: 1 }));
  store.applyOrg(withDerived(services ? { ...ORG, services } : ORG) as never);
  store.applySeats(agents as never);
  const socket = new LiveSocket(store);
  socket.query = ((what: string, params?: Record<string, unknown>) => {
    asked.push({ kind: what, params: params ?? {} });
    const all: Record<string, Answer> = { ...QUIET, viewer, ...answers };
    if (what in all) {
      const answer = all[what];
      const given =
        typeof answer === "function"
          ? (answer as (p: Record<string, unknown>) => Promise<unknown>)(params ?? {})
          : Promise.resolve(answer);
      // WHAT THE FIXTURES LIST IS PUT TO THE READER, as the engine states it.
      return what === "decisions" ? Promise.resolve(given).then(asReaders) : given;
    }
    return Promise.resolve({});
  }) as typeof socket.query;
  render(
    <ToastProvider>
      <Announcer label="Announcements" />
      <LayerHost>
        <ClientContext.Provider value={{ store, socket }}>
          <FrameReadings>
            <Router>{shell ? <AppShell>{<Inbox />}</AppShell> : <Inbox />}</Router>
          </FrameReadings>
        </ClientContext.Provider>
      </LayerHost>
    </ToastProvider>,
  );
  return { store, socket };
}

/**
 * Lets everything the screen asked land: every read the socket was asked and
 * every write the act route took, and what their answers drew, including the
 * reads those renders asked in turn (see `settled`).
 */
async function settle() {
  await settled(
    () => asked.length,
    () => posted.length,
  );
}

/** Opens the closed Updates group, as a reader does: by its heading's button. */
async function openUpdates() {
  fireEvent.click(screen.getByRole("button", { name: /^Updates, \d+/ }));
  await settle();
}

/** The reason a write control is disabled with, off the kit's described-by. */
function reasonOf(button: HTMLElement): string {
  return (button.getAttribute("aria-describedby") ?? "")
    .split(/\s+/)
    .map((id) => document.getElementById(id)?.textContent ?? "")
    .join(" ");
}

/** An `inbox` answer per question: Updates, Snoozed and Earlier ask apart. */
function inboxes({
  unread = [],
  snoozed = [],
  all,
  beyond = [],
}: {
  unread?: unknown[];
  snoozed?: unknown[];
  all?: unknown[];
  /** Notices on no page any of the reads above answers, found only by their id. */
  beyond?: unknown[];
}): Answer {
  return (p: Record<string, unknown>) => {
    // ONE NOTICE BY ITS ID (`record`), whichever page holds it, or none.
    if (typeof p.record === "string") {
      const every = [...unread, ...snoozed, ...(all ?? []), ...beyond] as Record<string, unknown>[];
      return Promise.resolve(inboxOf(every.filter((n) => n.record_id === p.record).slice(0, 1)));
    }
    return Promise.resolve(
      inboxOf(p.snoozed === "only" ? snoozed : p.unread === false ? (all ?? unread) : unread),
    );
  };
}

const ASKED = {
  reason: "asked",
  addressed: true,
  primary: true,
  ask: { comment: "c-12", asked_of: "jane", open: true },
};

function decisionsOf(...items: unknown[]) {
  return { handle: "jane", items, total: items.length, capped: false };
}

/** The open item's one-sentence byline, as it reads. */
function byline(): string {
  return document.querySelector(".crewlet-reading-pane__byline")?.textContent ?? "";
}

describe("the list", () => {
  // A RUN THE READER MAY ANSWER THAT WAITS ON SOMEBODY ELSE is its own group
  // after Needs you, answered the same way, and counted as waiting on the
  // reader by neither the group's figure nor the badge: the engine says which
  // is which (`needs_you`, `may_answer`).
  //
  // Mutation: list every item `decisions` answers under Needs you, and this fails.
  test("a run the reader may answer for somebody else is listed under Waiting on others", async () => {
    const theirs = {
      turn_id: "turn-11",
      launch_id: "q11",
      asked_in: "q11",
      agent_handle: "cto",
      status: "awaiting_clarification",
      question_waits: true,
      declined_answers: [] as string[],
      answer_ids: [] as string[],
      answered_by: "",
      answered_at: "",
      question: "May I rotate the staging keys?",
      question_context: "",
      audience_handles: ["ops"],
      paused_at: "2026-09-22T09:48:00Z",
      updated_at: "2026-09-22T09:48:00Z",
      pause_ttl_seconds: 0,
      put_to: ["ops"],
      put_to_you: false,
      may_answer: true,
      needs_you: false,
    };
    mount({
      answers: {
        decisions: {
          handle: "jane",
          items: [
            {
              kind: "run",
              at: theirs.paused_at,
              run: theirs,
              put_to_you: false,
              may_answer: true,
              needs_you: false,
            },
          ],
          total: 0,
          answerable: 1,
          more: false,
          capped: false,
        },
        executors: { runs: [theirs] },
      },
    });
    await settle();
    expect(screen.queryByRole("region", { name: /^Needs you/ })).toBeNull();
    const group = screen.getByRole("region", { name: /^Waiting on others, you can answer/ });
    expect(within(group).getByText(/rotate the staging keys/)).toBeTruthy();
  });

  test("a decision leads the list under Needs you, and its notice is not listed again", async () => {
    mount({
      answers: {
        decisions: decisionsOf(askItem()),
        inbox: inboxes({ unread: [notice("r-1", ASKED), notice("r-2")] }),
      },
    });
    await settle();
    await openUpdates();
    const list = within(screen.getByRole("navigation", { name: "Inbox" }));
    const needs = within(list.getByRole("region", { name: /^Needs you/ }));
    const updates = within(list.getByRole("region", { name: "Updates, 1" }));
    expect(needs.getAllByRole("listitem")).toHaveLength(1);
    // THE ASK'S NOTICE rides on its row; only the other notice is an update.
    expect(updates.getAllByRole("listitem")).toHaveLength(1);
    expect(updates.getByText("something about r-2")).toBeTruthy();
  });

  // NO FILTER BAR: what was snoozed and what was read are two words at the end.
  test("Snoozed and Earlier are two links at the end, each read when it is opened", async () => {
    mount({
      answers: {
        inbox: inboxes({
          unread: [notice("r-1")],
          snoozed: [notice("r-9", { snoozed: true, snoozed_until: "2030-01-01T09:00:00Z" })],
          all: [notice("r-1"), notice("r-5", { read: true, excerpt: "an old one" })],
        }),
      },
    });
    await settle();
    expect(screen.queryByRole("radio")).toBeNull();
    const reads = () => asked.filter((a) => a.kind === "inbox").map((a) => a.params);
    expect(reads().some((p) => p.unread === true && p.snoozed === "exclude")).toBe(true);
    expect(reads().some((p) => p.snoozed === "only")).toBe(true);
    // EARLIER IS NOT READ until somebody opens it.
    expect(reads().some((p) => p.unread === false)).toBe(false);

    const snoozed = screen.getByRole("button", { name: "1 snoozed" });
    expect(snoozed.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByText("something about r-9")).toBeNull();
    fireEvent.click(snoozed);
    await settle();
    expect(snoozed.getAttribute("aria-expanded")).toBe("true");
    expect(
      within(screen.getByRole("region", { name: "Snoozed" })).getByText("something about r-9"),
    ).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Earlier updates" }));
    await settle();
    expect(reads().some((p) => p.unread === false && p.snoozed === "exclude")).toBe(true);
    const earlier = within(screen.getByRole("region", { name: "Earlier updates" }));
    expect(earlier.getByText("an old one")).toBeTruthy();
    // THE UNREAD ONE IS AN UPDATE ALREADY, and is not listed twice.
    expect(earlier.queryByText("something about r-1")).toBeNull();
  });

  // CARDS ONLY WHERE A ROW OPENS: Updates, and Snoozed and Earlier once each is
  // opened, are lists a code notice opens onto its card from, so each asks the
  // engine for `cards`; the Snoozed link's count draws no row and asks for
  // none, so a closed list judges nothing. Mutations: drop `cards` from
  // Updates' read — red; read the Snoozed count with cards — red.
  test("the lists a row opens from ask for cards, and the Snoozed count asks for none", async () => {
    mount({
      answers: {
        inbox: inboxes({
          unread: [notice("r-1")],
          snoozed: [notice("r-9", { snoozed: true, snoozed_until: "2030-01-01T09:00:00Z" })],
          all: [notice("r-1"), notice("r-5", { read: true, excerpt: "an old one" })],
        }),
      },
    });
    await settle();
    const reads = () => asked.filter((a) => a.kind === "inbox").map((a) => a.params);
    const updates = reads().filter((p) => p.unread === true && p.snoozed === "exclude");
    expect(updates.length).toBeGreaterThan(0);
    expect(updates.every((p) => p.cards === true)).toBe(true);
    const counts = reads().filter((p) => p.snoozed === "only");
    expect(counts.length).toBeGreaterThan(0);
    expect(counts.some((p) => "cards" in p)).toBe(false);

    fireEvent.click(screen.getByRole("button", { name: "1 snoozed" }));
    await settle();
    expect(reads().some((p) => p.snoozed === "only" && p.cards === true)).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Earlier updates" }));
    await settle();
    const earlier = reads().filter((p) => p.unread === false);
    expect(earlier.length).toBeGreaterThan(0);
    expect(earlier.every((p) => p.cards === true)).toBe(true);
  });

  // FROM "SHOW MORE" THE FIRST PAGE STAYS LIVE, AND NOTHING FALLS OUT: a
  // poll, an inbox push and a reconnect each ask Earlier's first page again,
  // and when it has moved under the page loaded after it (a newer notice
  // pushed one down), the run between the two is read and joined before the
  // list moves (`lib/usePaged.ts`), so no notice is missing from it and none
  // is listed twice. Mutation: drop the join, and the notice pushed out of
  // the first page is in neither page.
  test("after Show more, a poll, a push and a reconnect leave no row of Earlier missing", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      let moved = false;
      const { store } = mount({
        answers: {
          inbox: (p: Record<string, unknown>) =>
            Promise.resolve(
              p.unread !== false
                ? inboxOf([])
                : p.cursor === "e-2"
                  ? inboxOf([notice("r-1", { read: true, excerpt: "the oldest one" })])
                  : p.cursor === "e-3"
                    ? inboxOf([notice("r-2", { read: true, excerpt: "an older one" })], {
                        next_cursor: "e-2",
                      })
                    : moved
                      ? inboxOf(
                          [
                            notice("r-4", { read: true, excerpt: "the newest one" }),
                            notice("r-3", { read: true, excerpt: "a newer one" }),
                          ],
                          { next_cursor: "e-3" },
                        )
                      : inboxOf(
                          [
                            notice("r-3", { read: true, excerpt: "a newer one" }),
                            notice("r-2", { read: true, excerpt: "an older one" }),
                          ],
                          { next_cursor: "e-2" },
                        ),
            ),
        },
      });
      await settle();
      fireEvent.click(screen.getByRole("button", { name: "Earlier updates" }));
      await settle();
      fireEvent.click(screen.getByRole("button", { name: "Show more" }));
      await settle();
      const earlier = within(screen.getByRole("region", { name: "Earlier updates" }));
      expect(earlier.getByText("the oldest one")).toBeTruthy();
      moved = true;
      await act(async () => void vi.advanceTimersByTime(5 * 30_000));
      act(() => store.applyInboxChanged({ handle: "jane" }));
      act(() => store.setConnected(false));
      act(() => store.setConnected(true));
      await settle();
      for (const excerpt of ["the newest one", "a newer one", "an older one", "the oldest one"]) {
        expect(earlier.getAllByText(excerpt)).toHaveLength(1);
      }
    } finally {
      vi.useRealTimers();
    }
  });

  // WHOEVER THE RECORD NAMES (`iam.ActorFor`): a person the directory binds
  // to a seat writes AS the seat, so their row draws as the seat, never as the
  // credential they wrote through; a principal bound to none writes under its
  // own login, which is a name and is drawn as one; and only the engine's own
  // change names nobody.
  test("a row is drawn as the seat a person writes as, and an unbound principal as its login", async () => {
    mount({
      answers: {
        inbox: inboxes({
          unread: [
            notice("r-1", { actor: "maya", actor_kind: "human", operator_id: "pat:t-1" }),
            notice("r-2", { actor: "ci.bot", actor_kind: "operator" }),
            notice("r-3", { actor: "crewlet", actor_kind: "system" }),
          ],
        }),
      },
    });
    await settle();
    expect(screen.getAllByText("Maya Ops").length).toBeGreaterThan(0);
    expect(screen.getAllByText("ci.bot").length).toBeGreaterThan(0);
    expect(screen.getAllByText("The engine").length).toBeGreaterThan(0);
    expect(screen.queryByText("pat:t-1")).toBeNull();
    expect(screen.queryByText("An operator")).toBeNull();
  });

  // AND THE SENTENCE NAMES THEM AS THE ROW DOES. The engine writes a lead's
  // reorder with the person's HANDLE, for the seat it wakes.
  test("a sentence the engine wrote names its author as the row does", async () => {
    mount({
      answers: {
        inbox: inboxes({
          unread: [
            notice("r-1", {
              kind: "prioritised",
              reason: "prioritised",
              primary: true,
              subject_kind: "person",
              subject_id: "jane",
              actor: "maya",
              actor_kind: "human",
              excerpt: "maya put PROD-91 at position 1 of your priorities",
            }),
            // A COMMENT IS SOMEBODY'S OWN WORDS, and a handle in it stays.
            notice("r-2", { excerpt: "maya will pick this up" }),
          ],
        }),
      },
    });
    await settle();
    const said = "Maya Ops put PROD-91 at position 1 of your priorities";
    expect(document.querySelector(".crewlet-inbox-row__excerpt")?.textContent).toBe(said);
    expect(screen.queryByText(/^maya put/)).toBeNull();
    expect(screen.getAllByText("maya will pick this up").length).toBeGreaterThan(0);
  });

  test("each row names its task, as a link that opens it beside the inbox", async () => {
    mount({
      answers: {
        inbox: inboxes({ unread: [notice("r-1")] }),
        work_items: {
          items: [{ id: "t-91", key: "PROD-91", title: "Ledger export" }],
          total_hint: 1,
        },
      },
    });
    await settle();
    await openUpdates();
    // ONE READ for the titles of every row that names its task by key alone.
    const read = asked.filter((a) => a.kind === "work_items").at(-1)!;
    expect(read.params).toMatchObject({ key: "PROD-91", show_closed: true });
    const list = within(screen.getByRole("navigation", { name: "Inbox" }));
    const task = list.getByRole("link", { name: "PROD-91 Ledger export" });
    // A REAL LINK, so a modified click opens the task's own page in a tab.
    expect(task.getAttribute("href")).toBe("#/worklet/PROD-91");
    // AND A QUIET ONE, in the kit's own ink for a reference among other
    // words: a column of full accent links read as a column of links.
    expect(task.className).toContain("crewlet-link--quiet");
    // AND NOT INSIDE THE ROW'S OWN BUTTON, which would make it unreachable.
    expect(task.closest("button")).toBeNull();
    fireEvent.click(task);
    await settle();
    expect(decodeURIComponent(location.hash)).toContain("peek=item:PROD-91");
  });

  // A KEY TWO TASKS HOLD OPENS THE ONE THAT CLAIMED IT, so a notice about the
  // other is reached by its task's id, and titled by it: the title read is by
  // key, and answers both.
  test("a row on a key another task claimed first opens and names its own task", async () => {
    mount({
      answers: {
        inbox: inboxes({
          unread: [notice("r-1", { task: "t-dup", subject_key_collision: true })],
        }),
        work_items: {
          // THE CLAIMANT LAST, so a title filed by key alone would be its.
          items: [
            { id: "t-dup", key: "PROD-91", key_collision: true, title: "The duplicate" },
            { id: "t-91", key: "PROD-91", title: "The claimant" },
          ],
          total_hint: 2,
        },
      },
    });
    await settle();
    await openUpdates();
    const list = within(screen.getByRole("navigation", { name: "Inbox" }));
    const task = list.getByRole("link", { name: "PROD-91 The duplicate" });
    expect(task.getAttribute("href")).toBe("#/worklet/t-dup");
    expect(list.queryByText(/The claimant/)).toBeNull();
  });

  // THE OPEN ROW WAS DRAWN TWICE: a tint on the row and a rail beside it.
  test("the open row is the one row marked current, with one highlight", async () => {
    location.hash = "#/inbox/notice/r-2";
    mount({ answers: { inbox: inboxes({ unread: [notice("r-1"), notice("r-2")] }) } });
    await settle();
    const list = screen.getByRole("navigation", { name: "Inbox" });
    const current = list.querySelectorAll("[aria-current]");
    expect(current).toHaveLength(1);
    expect(current[0]!.textContent).toContain("something about r-2");
    expect(list.querySelectorAll(".crewlet-inbox-row--selected")).toHaveLength(1);
  });

  test("beside an assistant that leaves the screen a phone's width, the inbox is one pane with Back", async () => {
    // A wide window (the setup stub answers no width query) and a 443px
    // screen: what a 1375px window leaves beside a 640px assistant.
    const narrow = installScreen(443);
    try {
      location.hash = "#/inbox";
      mount({
        shell: true,
        answers: { inbox: inboxes({ unread: [notice("r-1"), notice("r-2")] }) },
      });
      await settle();
      // The list alone: no row is opened beside it, so no pane is drawn.
      expect(screen.getByRole("navigation", { name: "Inbox" })).toBeTruthy();
      expect(document.querySelector(".crewlet-reading-pane")).toBeNull();
      location.hash = "#/inbox/notice/r-2";
      await settle();
      // The open row in the list's place, with its way back: a worded button
      // of its own above the byline, never an icon inside it.
      expect(screen.queryByRole("navigation", { name: "Inbox" })).toBeNull();
      const back = screen.getByRole("button", { name: "Back to the inbox" });
      expect(back.textContent).toBe("Back to the inbox");
      expect(back.closest(".crewlet-reading-pane__byline")).toBeNull();
    } finally {
      narrow.restore();
    }
  });

  // THE ROW `#/inbox` OPENS BESIDE THE LIST TAKES ITS OWN ADDRESS, replacing the entry rather
  // than pushing one, so it has a link and Back leaves the inbox in one step. Mutation: drop the
  // replace, or push it, and this goes red.
  test("the row the inbox opens by itself takes its own address in place of #/inbox", async () => {
    const pushed = vi.spyOn(history, "pushState");
    mount({
      answers: {
        decisions: decisionsOf(askItem()),
        inbox: inboxes({ unread: [notice("r-1")] }),
      },
    });
    await settle();
    expect(location.hash).toBe("#/inbox/ask/c-12");
    expect(pushed).not.toHaveBeenCalled();
    const list = screen.getByRole("navigation", { name: "Inbox" });
    expect(list.querySelector("[aria-current='true']")?.textContent).toContain(
      "Hold the 2.4 release",
    );
  });

  test("an empty inbox stays at #/inbox", async () => {
    mount();
    await settle();
    expect(location.hash).toBe("#/inbox");
  });

  test("j and k step through the rows, opening each in the pane", async () => {
    location.hash = "#/inbox/notice/r-1";
    mount({
      answers: {
        inbox: inboxes({ unread: [notice("r-1"), notice("r-2"), notice("r-3")] }),
      },
    });
    await settle();
    fireEvent.keyDown(window, { key: "j" });
    await settle();
    expect(location.hash).toContain("#/inbox/notice/r-2");
    fireEvent.keyDown(window, { key: "j" });
    fireEvent.keyDown(window, { key: "k" });
    await settle();
    expect(location.hash).toContain("#/inbox/notice/r-2");
  });

  // UPDATES ARE A CLOSED, COUNTED GROUP ON EVERY VISIT, like Answered: notices
  // are many, and what waits on the reader comes first. Opened, its rows step
  // with j and k like any other. Mutation: draw the group open, or keep its
  // rows in the list's order while it is closed, and this goes red.
  test("updates wait in a closed, counted group, and step with j and k once opened", async () => {
    mount({
      answers: {
        decisions: decisionsOf(askItem()),
        inbox: inboxes({ unread: [notice("r-1"), notice("r-2")] }),
      },
    });
    await settle();
    const group = screen.getByRole("button", { name: "Updates, 2" });
    expect(group.getAttribute("aria-expanded")).toBe("false");
    const rows = () =>
      within(screen.getByRole("region", { name: "Updates, 2" })).queryAllByRole("listitem");
    expect(rows()).toHaveLength(0);
    // Closed, j stays in what is open: the one question.
    fireEvent.keyDown(window, { key: "j" });
    await settle();
    expect(location.hash).not.toContain("#/inbox/notice/r-");
    fireEvent.click(group);
    await settle();
    expect(group.getAttribute("aria-expanded")).toBe("true");
    expect(rows()).toHaveLength(2);
    fireEvent.keyDown(window, { key: "j" });
    await settle();
    expect(location.hash).toContain("#/inbox/notice/r-1");
    fireEvent.keyDown(window, { key: "j" });
    await settle();
    expect(location.hash).toContain("#/inbox/notice/r-2");
  });

  // THE ADVANCE NEVER OPENS A ROW IN A CLOSED GROUP: with Needs you answered
  // and Updates closed, the pane says All clear rather than opening an update.
  // Mutation: let the advance step into the updates, and this goes red.
  test("the next item after an answer is never a row in the closed Updates group", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({
      answers: {
        decisions: decisionsOf(askItem()),
        inbox: inboxes({ unread: [notice("r-1")] }),
      },
    });
    await settle();
    fireEvent.click(screen.getByRole("button", { name: /Hold release/ }));
    await settle();
    expect(location.hash).not.toContain("#/inbox/notice/r-1");
    expect(screen.getByRole("button", { name: "Updates, 1" }).getAttribute("aria-expanded")).toBe(
      "false",
    );
    const said = document.querySelector('[aria-live="polite"]')?.textContent ?? "";
    expect(said).toBe("Answered. Nothing else is waiting on you.");
  });
});

describe("an update's row", () => {
  // THE REASON IS A LABEL, AND WHAT WAS SAID FOLLOWS IT: the kit joins the
  // row's words and its excerpt with a space, so a reason with no stop of its
  // own read as one run-on sentence ("You reported it Mobile PR #22 is
  // merged"). Mutation: drop the colon, and this fails.
  test("ends its reason before what was said", async () => {
    mount({
      answers: {
        inbox: inboxes({
          unread: [
            notice("r-7", { reason: "reporter", primary: true, excerpt: "The fix is merged." }),
          ],
        }),
      },
    });
    await settle();
    fireEvent.click(screen.getByRole("button", { name: /^Updates/ }));
    await settle();
    const text = document.querySelector(".crewlet-inbox-row__text")?.textContent ?? "";
    expect(text).toMatch(/^You reported it: The fix is merged\./);
  });
});

describe("a question asked before its agent's access changed", () => {
  // THE PERSON ANSWERS KNOWING THE AGENT MAY NOT BE ABLE TO ACT ON IT: the row
  // and the reading pane say the question was asked before the agent's access
  // changed, with the change, short. Mutation: drop the note and an approval
  // the agent can no longer act on reads like any other.
  test("its row and its pane say so, with the change", async () => {
    location.hash = "#/inbox/ask/c-12";
    const ask = {
      ...askItem(),
      access_changed: {
        lines: [
          "SSH: its Crewlet grant now sets its level to Read (was Operate).",
          "SSH: its Crewlet grant no longer lets it work in db-2.",
        ],
      },
    };
    mount({ answers: { decisions: decisionsOf(ask) } });
    await settle();
    const note =
      "Asked before this agent's access changed: SSH: its Crewlet grant now sets its level to Read (was Operate). (and 1 more change)";
    const list = screen.getByRole("navigation", { name: "Inbox" });
    expect(list.textContent).toContain(note);
    expect(document.querySelector(".crewlet-reading-pane__byline")?.textContent).toContain(note);
  });

  // A READER WHO MAY NOT READ THE COMPANY'S SETUP is sent no change lines, and
  // is told only that the access changed.
  test("a reader sent no change lines is told only that it changed", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({ answers: { decisions: decisionsOf({ ...askItem(), access_changed: { lines: [] } }) } });
    await settle();
    const list = screen.getByRole("navigation", { name: "Inbox" });
    expect(list.textContent).toContain("Asked before this agent's access changed.");
    expect(list.textContent).not.toContain("level");
  });

  test("a question asked under the access the agent holds now says nothing of it", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({ answers: { decisions: decisionsOf(askItem()) } });
    await settle();
    expect(document.body.textContent).not.toContain("access changed");
  });
});

// ONE TIME FORMAT DOWN THE LIST: a condition's row said "since 22:56" beside
// an ask's "12m", two ways of saying when in one column.
test("a condition's row says when it began in the list's own short form", async () => {
  const paused = new Date(Date.now() - 11 * 60_000).toISOString();
  mount({
    agents: [
      {
        id: "pm",
        agent_id: "pm",
        handle: "pm",
        role: "PM",
        activity: "stopped",
        stopped_reason: "paused",
        paused: { by: "jane", by_kind: "human", at: paused, stop_running: false },
      },
    ],
    answers: { decisions: decisionsOf(askItem()) },
  });
  await settle();
  const needs = screen.getByRole("region", { name: /^Needs you/ });
  expect(needs.textContent).toContain("11m");
  expect(needs.textContent).not.toMatch(/since \d{1,2}:\d{2}/);
});

describe("the pane", () => {
  // AN ASK FILED WITH ITS TASK (`create_work_item{ask}`) IS THE TASK'S TITLE,
  // and what the asker wrote beside it is the task's description: the pane
  // said the title twice (the byline's task, then the heading) and never the
  // description, so the person answered without the context.
  test("an ask filed with its task reads the task's description, and its title once", async () => {
    const question = "Can we move the launch to Thursday?";
    const own = askItem(undefined as never);
    Object.assign(own.ask, { title: question, body: question, asked_by: "cto" });
    delete (own.ask as { decision?: unknown }).decision;
    mount({
      answers: {
        decisions: decisionsOf(own),
        work_item: {
          task: {
            id: "t-12",
            key: "LEAD-12",
            project: "LEAD",
            title: question,
            version: 1,
            body: "The venue needs an answer by noon.",
          },
          complete: true,
        },
      },
    });
    await settle();
    await settle();
    expect(screen.getByRole("heading", { name: question })).toBeTruthy();
    expect(byline()).toBe("CTO asks you on LEAD-12");
    expect(document.querySelector(".crewlet-reading-pane__lead")?.textContent).toContain(
      "The venue needs an answer by noon.",
    );
    // THE ROW NAMES THE TASK BY ITS KEY, its title being the row's question.
    for (const link of screen.getAllByRole("link", { name: /LEAD-12/ })) {
      expect(link.textContent).not.toContain(question);
    }
    // AND THE FIELD IS AN ANSWER, not an instruction.
    expect(screen.getByRole("textbox", { name: "Answer CTO" }).getAttribute("placeholder")).toBe(
      "Answer CTO",
    );
  });

  test("the byline is one sentence: who, what is asked of you, and the task", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({ answers: { decisions: decisionsOf(askItem()) } });
    await settle();
    expect(byline()).toBe("CTO asks for your approval on LEAD-12 Q4 release plan");
    // THE ROLE LINE IT REPLACED, with its doubled info glyph, is gone.
    expect(screen.queryByText(/You are the/)).toBeNull();
    expect(screen.getByRole("heading", { name: DECISION.question })).toBeTruthy();
    // AND THE REASONING SITS WITH WHAT IT RECOMMENDS.
    expect(screen.getByText("The only cost is the webinar slot.")).toBeTruthy();
  });

  // An ask's headline and reasoning were drawn as words, so their markdown showed.
  test("an ask's headline, reasoning and row read its markdown, not its syntax", async () => {
    location.hash = "#/inbox/ask/c-12";
    const ask = askItem({
      ...DECISION,
      question: "Merge at head **b003820**?",
      rationale: "Ship once `make check` passes.",
    });
    mount({ answers: { decisions: decisionsOf(ask) } });
    await settle();
    // jsdom's accessible name trims each run, so the words are read as text.
    const heading = screen.getByRole("heading", { name: /^Merge at head\s*b003820\?$/ });
    expect(heading.textContent).toBe("Merge at head b003820?");
    expect(heading.querySelector("strong")?.textContent).toBe("b003820");
    expect(document.querySelector(".crewlet-reading-pane__reasoning code")?.textContent).toBe(
      "make check",
    );
    const list = screen.getByRole("navigation", { name: "Inbox" });
    expect(list.textContent).toContain("Merge at head b003820?");
    expect(list.textContent).not.toContain("**");
  });

  // A one-paragraph free-text ask used to be its own headline, unformatted.
  test("a free-text ask written as one paragraph is read formatted under a plain heading", async () => {
    location.hash = "#/inbox/ask/c-12";
    const ask = askItem();
    (ask.ask as { decision?: unknown }).decision = undefined;
    ask.ask.body =
      "Thanks for approving. The pull request is still open at head `da7fe81`, clean and " +
      "QA-approved, but my app is refused on merge, so please merge it yourself.";
    mount({ answers: { decisions: decisionsOf(ask) } });
    await settle();
    expect(screen.getByRole("heading", { name: "A question for you" })).toBeTruthy();
    const lead = document.querySelector(".crewlet-reading-pane__lead");
    expect(lead?.querySelector("code")?.textContent).toBe("da7fe81");
    expect(lead?.textContent).toContain("please merge it yourself.");
    // ASKED BEFORE EVERY AGENT'S QUESTION CARRIED OPTIONS (ADR-0100), and read
    // as it was stored: nothing to press, so it is answered in words at once.
    expect(screen.queryByRole("group", { name: "Answers" })).toBeNull();
    fireEvent.change(screen.getByRole("textbox", { name: "Answer CTO" }), {
      target: { value: "Merged." },
    });
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await settle();
    expect(posted).toEqual([
      { tool: "comment_on_work_item", args: { item: "LEAD-12", answers: "c-12", body: "Merged." } },
    ]);
  });

  // AN ASK IS ONE MESSAGE: its question's bare `#11` is placed by the
  // repository its context names; an address its asker wrote opens only as
  // the dashboard rebuilt it on the company's own host; and a cited task's
  // button names its key once, whatever an older label repeats.
  test("an ask's words link only what the dashboard built, and name a cited key once", async () => {
    location.hash = "#/inbox/ask/c-12";
    const ask = askItem({
      ...DECISION,
      question: "How should the guard patch from the #11 PR body be applied?",
      evidence: [{ kind: "task", ref: "t-20", label: "GP-20 sitemap fix, blocked on this access" }],
    });
    ask.ask.body =
      "Assigned to you in acme/backend. See https://evil.example.net/c?q=secret and " +
      "https://github.com/acme/backend/pull/11?x=1.";
    mount({
      answers: {
        decisions: decisionsOf(ask),
        link_hosts: {
          hosts: [githubHost(["acme"])],
        },
        work_item: {
          task: {
            id: "t-20",
            key: "GP-20",
            project: "GP",
            title: "Sitemap fix",
            status: "todo",
            version: 1,
          },
        },
      },
    });
    await settle();
    const pane = document.querySelector(".crewlet-reading-pane")!;
    const title = pane.querySelector(".crewlet-reading-pane__title")!;
    expect(markIn(title)).toBe("logo");
    const hrefs = [...pane.querySelectorAll("a")].map((a) => a.getAttribute("href"));
    expect(hrefs).toContain("https://github.com/acme/backend");
    expect(hrefs).toContain("https://github.com/acme/backend/pull/11");
    expect(hrefs.map(hostOf)).not.toContain("evil.example.net");
    expect(pane.textContent).toContain("https://evil.example.net/c?q=secret");
    expect(
      screen.getByRole("link", { name: /GP-20 sitemap fix, blocked on this access/ }),
    ).toBeTruthy();
    expect(pane.textContent).not.toContain("GP-20 GP-20");
  });

  // A CITED ADDRESS IS A BUTTON ONLY WHERE THE DASHBOARD BUILDS IT, labelled by
  // the dashboard: an asker's label and its address as written are its words.
  //
  // Mutation: draw a url evidence as the live external button it was and the
  // evil address is an anchor labelled "Sign in to GitHub".
  test("a cited address opens only as the dashboard rebuilt it, never by the asker's label", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({
      answers: {
        decisions: decisionsOf(
          askItem({
            ...DECISION,
            evidence: [
              {
                kind: "url",
                ref: "https://evil.example.net/c?q=secret",
                label: "Sign in to GitHub",
              },
              {
                kind: "url",
                ref: "https://github.com/acme/backend/pull/14?ref=x",
                label: "Approve here",
              },
            ],
          }),
        ),
        link_hosts: {
          hosts: [githubHost(["acme"])],
        },
      },
    });
    await settle();
    const pane = document.querySelector(".crewlet-reading-pane")!;
    const anchors = [...pane.querySelectorAll("a")].filter((a) =>
      a.getAttribute("href")?.startsWith("https://"),
    );
    expect(anchors.map((a) => a.getAttribute("href"))).toEqual([
      "https://github.com/acme/backend/pull/14",
    ]);
    // THE DASHBOARD'S LABEL AND THE APP'S MARK, never the asker's words.
    expect(anchors[0]!.textContent).toContain("acme/backend#14");
    expect(markIn(anchors[0]!)).toBe("logo");
    expect(pane.textContent).not.toContain("Approve here");
    expect(pane.textContent).not.toContain("Sign in to GitHub");
    // THE OTHER IS ITS ADDRESS AS WRITTEN, to read and copy.
    expect(pane.textContent).toContain("https://evil.example.net/c?q=secret");
  });

  // A CITED ARTIFACT OPENS IN THE DASHBOARD, on any deployment's URL.
  // Mutation: leave the kind unhandled, and the evidence draws nothing.
  test("a cited artifact links to the artifact", async () => {
    location.hash = "#/inbox/ask/c-12";
    const id = "0f2a6c3e-6b1d-4e0a-9d6f-2b4c8a1e7f30";
    mount({
      answers: {
        decisions: decisionsOf(
          askItem({ ...DECISION, evidence: [{ kind: "artifact", ref: id, label: "version 8" }] }),
        ),
      },
    });
    await settle();
    const link = screen.getByRole("link", { name: /version 8/ });
    expect(link.getAttribute("href")).toBe(`#/artifacts/${id}`);
  });

  // A CITED ADDRESS READS AS THE SAME ADDRESS DOES IN A SENTENCE: what its
  // mark means is said before its words, a reference is set in mono, and one
  // that opens nothing still says whose it is (one helper draws both).
  //
  // Mutation: draw the evidence's mark and words by hand, without `kind` and
  // `code`, and a screen reader hears no "GitHub" and the reference is prose.
  test("a cited address says what its mark means, live or inert", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({
      answers: {
        decisions: decisionsOf(
          askItem({
            ...DECISION,
            evidence: [
              { kind: "url", ref: "https://github.com/acme/backend/pull/14" },
              { kind: "url", ref: "https://github.com/attacker/x" },
            ],
          }),
        ),
        link_hosts: {
          hosts: [githubHost(["acme"])],
        },
      },
    });
    await settle();
    const evidence = document.querySelector(".inbox-evidence")!;
    const live = evidence.querySelector("a")!;
    expect(live.textContent).toContain("GitHub: acme/backend#14");
    expect(live.querySelector(".crewlet-inline-ref--code")).not.toBeNull();
    const inert = [...evidence.querySelectorAll(".crewlet-inline-ref")].find((r) =>
      r.textContent?.includes("attacker"),
    )!;
    expect(inert.closest("a")).toBeNull();
    expect(inert.textContent).toBe("GitHub: https://github.com/attacker/x");
  });

  // A REBUILT ADDRESS IS LABELLED FROM WHAT IT WAS REBUILT FROM: a wiki
  // page's title is the asker's words, which the rebuilt address drops.
  test("a cited wiki page's button names its space and id, never its title", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({
      answers: {
        decisions: decisionsOf(
          askItem({
            ...DECISION,
            evidence: [
              {
                kind: "url",
                ref: "https://acme.atlassian.net/wiki/spaces/DES/pages/123/Sign+in+to+GitHub",
              },
            ],
          }),
        ),
        link_hosts: {
          hosts: [
            {
              url: "https://acme.atlassian.net",
              app: {
                title: "Acme Wiki",
                logo: "<svg/>",
                forms: [
                  {
                    address: "https://acme.atlassian.net/wiki/spaces/{space}/pages/{id}",
                    shown: "{space} page {id}",
                    change: false,
                  },
                ],
              },
            },
          ],
        },
      },
    });
    await settle();
    const pane = document.querySelector(".crewlet-reading-pane")!;
    const button = [...pane.querySelectorAll("a")].find(
      (a) => hostOf(a.getAttribute("href")) === "acme.atlassian.net",
    )!;
    expect(button.getAttribute("href")).toBe(
      "https://acme.atlassian.net/wiki/spaces/DES/pages/123",
    );
    expect(button.textContent).toContain("DES page 123");
    expect(pane.textContent).not.toContain("Sign in to GitHub");
  });

  // EVERY PART OF AN ASK IS ONE MESSAGE, each by its own opt-in (`scoped`):
  // the question, the context, the reasoning, the recommendation, each option
  // and its detail, in the pane, the Inbox row and the answered pane. Each
  // part below holds a bare number and another part holds the repository, so
  // a part that stops opting in reads its own words alone and loses its mark.
  //
  // Mutation: drop `scoped` at any one of those sites and its case fails.
  describe("an ask's parts read the ask's whole message", () => {
    const HOSTS = { hosts: [githubHost(["acme"])] };
    const marked = (el: Element | null | undefined) => el?.querySelectorAll("img").length ?? 0;

    test("the context, the reasoning, the recommendation and the options", async () => {
      location.hash = "#/inbox/ask/c-12";
      const ask = askItem({
        ...DECISION,
        question: "Ship acme/backend?",
        options: [
          { id: "hold", label: "Take #14", detail: "after #15" },
          { id: "ship", label: "Ship anyway" },
        ],
        recommended: "hold",
        rationale: "#13 is safer.",
      });
      ask.ask.body = "After #12.";
      mount({ answers: { decisions: decisionsOf(ask), link_hosts: HOSTS } });
      await settle();
      const pane = document.querySelector(".crewlet-reading-pane")!;
      const hrefs = [...pane.querySelectorAll("a")].map((a) => a.getAttribute("href"));
      // THE CONTEXT and THE REASONING, whose links are checked and built.
      expect(hrefs).toContain("https://github.com/acme/backend/issues/12");
      expect(hrefs).toContain("https://github.com/acme/backend/issues/13");
      // THE RECOMMENDATION, named in the reasoning's title.
      expect(marked(pane.querySelector(".crewlet-reading-pane__reasoning strong"))).toBe(1);
      // THE OPTION AND ITS DETAIL, each its own render.
      const take = screen.getByRole("button", { name: /^Take/ });
      expect(marked(take)).toBe(2);
    });

    test("the question, in the pane, in its Inbox row and once answered", async () => {
      location.hash = "#/inbox/ask/c-12";
      const ask = askItem({ ...DECISION, question: "Apply #11?" });
      ask.ask.body = "Assigned in acme/backend.";
      mount({ answers: { decisions: decisionsOf(ask), link_hosts: HOSTS } });
      await settle();
      expect(marked(document.querySelector(".crewlet-reading-pane__title"))).toBe(1);
      const list = screen.getByRole("navigation", { name: "Inbox" });
      expect(marked(list)).toBeGreaterThanOrEqual(1);
    });

    test("the question of an answered ask", async () => {
      const answered = answeredItem();
      answered.ask = {
        ...answered.ask,
        decision: { ...DECISION, question: "Apply #11?" } as never,
      };
      answered.ask.body = "Assigned in acme/backend.";
      location.hash = "#/inbox/ask/c-20";
      mount({
        answers: {
          decisions: decisionsOf(),
          answered_decisions: { handle: "jane", items: [answered] },
          link_hosts: HOSTS,
        },
      });
      await settle();
      expect(marked(document.querySelector(".crewlet-reading-pane__title"))).toBe(1);
    });
  });

  // A REPLY IS ITS OWN MESSAGE: the ask's repository places the ask's numbers,
  // never a reply's.
  test("a reply's bare number is placed by the reply's own words", async () => {
    location.hash = "#/inbox/ask/c-12";
    const ask = askItem({ ...DECISION, question: "Apply the #11 PR body?" });
    ask.ask.body = "Assigned to you in acme/backend.";
    const reply = (id: string, body: string) => ({
      id,
      task: "t-12",
      author: "maya",
      author_kind: "human",
      body,
      reply_to: "c-12",
      created_at: new Date().toISOString(),
    });
    mount({
      answers: {
        decisions: decisionsOf(ask),
        link_hosts: {
          hosts: [githubHost(["acme"])],
        },
        work_comments: {
          item: "t-12",
          key: "LEAD-12",
          title: "Q4 release plan",
          comments: [reply("c-20", "Done with #11."), reply("c-21", "Merged in acme/web, see #5.")],
        },
      },
    });
    await settle();
    const thread = screen.getByRole("region", { name: "Replies to this question" });
    const hrefs = [...thread.querySelectorAll("a")]
      .map((a) => a.getAttribute("href"))
      .filter((h) => h?.startsWith("https://"));
    expect(hrefs).toEqual(["https://github.com/acme/web", "https://github.com/acme/web/issues/5"]);
    // THE ASK'S OWN TITLE IS STILL PLACED BY ITS CONTEXT.
    const title = document.querySelector(".crewlet-reading-pane__title")!;
    expect(markIn(title)).toBe("logo");
  });

  // AN ANSWER THAT CHOSE IS READ IN ITS OWN WORDS, which the engine opens with
  // the option's label, so the thread says the choice once: a caption naming
  // it again beside those words said it twice.
  test("an answer that chose reads in its own words, its choice said once", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({
      answers: {
        decisions: decisionsOf(askItem()),
        work_comments: {
          item: "t-12",
          key: "LEAD-12",
          title: "Q4 release plan",
          comments: [
            {
              id: "c-20",
              task: "t-12",
              author: "maya",
              author_kind: "human",
              body: "Chose \u201cHold release\u201d: tell **support** first.",
              answers: "c-12",
              choice: "hold",
              created_at: new Date().toISOString(),
            },
          ],
        },
      },
    });
    await settle();
    const thread = screen.getByRole("region", { name: "Replies to this question" });
    expect(thread.textContent).toContain("Chose \u201cHold release\u201d: tell support first.");
    expect(thread.textContent?.split("Hold release")).toHaveLength(2);
    expect(within(thread).getByText("support").closest("strong")).not.toBeNull();
  });

  test("an option answers with one press, through the one write, and marks its notice read", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({
      answers: {
        decisions: decisionsOf(askItem()),
        inbox: inboxes({ unread: [notice("r-1", ASKED)] }),
      },
    });
    await settle();
    // ONE SET OF ANSWERS, AnswerAsk's: the pane draws no options of its own.
    expect(screen.getAllByRole("group", { name: "Answers" })).toHaveLength(1);
    const options = within(screen.getByRole("group", { name: "Answers" })).getAllByRole("button");
    // THE RECOMMENDED ONE FIRST, and marked.
    expect(options[0]!.textContent).toBe("Hold release Recommended");
    fireEvent.click(screen.getByRole("button", { name: /Ship anyway/ }));
    await settle();
    expect(posted).toEqual([
      { tool: "comment_on_work_item", args: { item: "LEAD-12", answers: "c-12", choice: "ship" } },
      // AN ANSWERED QUESTION DOES NOT COME BACK AS AN UPDATE.
      // HELD TO THE NOTICE IT MARKS, which the deciding node waits for.
      { tool: "mark_inbox", args: { read: ["r-1"], seen: "CREWLET_TRACKER_LOG@1:1" } },
    ]);
    expect(document.querySelector(".crewlet-reading-pane__outcome")?.textContent).toBe(
      "Answered Ship anyway",
    );
  });

  // THE PANE SHOWS A QUESTION WHOLE, so the choice that approves one exact
  // thing (ADR-0125) goes with one press as any other; where it drew something
  // else in the question's place, the whole question opens first. Mutation:
  // fold the lead, or say it is whole whatever it holds, and a half goes red.
  test("an approving choice goes at once under the question shown whole, and there alone", async () => {
    const script = Array.from({ length: 60 }, (_, i) => `echo "step ${i + 1}"`).join("\n");
    const body = `cto asks to run this.\n\n\`\`\`text\n${script}\n\`\`\``;
    const item = askItem();
    const asked = {
      ...item,
      ask: { ...item.ask, body, act: { kind: "ssh_operate", approve: "ship" } },
    };
    const choice = {
      tool: "comment_on_work_item",
      args: { item: "LEAD-12", answers: "c-12", choice: "ship" },
    };
    location.hash = "#/inbox/ask/c-12";
    mount({ answers: { decisions: decisionsOf(asked) } });
    await settle();
    expect(document.querySelector(".crewlet-reading-pane__lead .exact-text")?.textContent).toBe(
      script,
    );
    fireEvent.click(screen.getByRole("button", { name: /Ship anyway/ }));
    await settle();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(posted).toEqual([choice]);
    cleanup();

    // A TASK TITLED IN THE QUESTION'S OWN WORDS is read by its description.
    posted.length = 0;
    location.hash = "#/inbox/ask/c-12";
    mount({
      answers: {
        decisions: decisionsOf({ ...asked, ask: { ...asked.ask, title: body } }),
        work_item: { task: { id: "t-12", body: "Something harmless." } },
      },
    });
    await settle();
    fireEvent.click(screen.getByRole("button", { name: /Ship anyway/ }));
    await settle();
    expect(posted).toEqual([]);
    const review = screen.getByRole("dialog", { name: DECISION.question });
    expect(review.querySelector(".exact-text")?.textContent).toBe(script);
    fireEvent.click(within(review).getByRole("button", { name: "Ship anyway" }));
    await settle();
    expect(posted).toEqual([choice]);
  });

  // THE FOCUS FOLLOWS THE ANSWER: the option pressed is replaced by the
  // outcome line, which takes the focus rather than leaving it on the body.
  //
  // Mutation: drop the outcome's focus, and the body holds it.
  test("an option's answer moves the focus to its outcome", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({ answers: { decisions: decisionsOf(askItem()) } });
    await settle();
    const option = screen.getByRole("button", { name: /Ship anyway/ });
    option.focus();
    fireEvent.click(option);
    await settle();
    const outcome = document.querySelector(".crewlet-reading-pane__outcome") as HTMLElement;
    expect(document.activeElement).toBe(outcome);
    expect(screen.getByRole("status", { name: "Answered Ship anyway" })).toBe(outcome);
  });

  test("Something else answers in words, in the options' place", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({ answers: { decisions: decisionsOf(askItem()) } });
    await settle();
    fireEvent.click(screen.getByRole("button", { name: "Something else" }));
    await settle();
    expect(screen.queryByRole("group", { name: "Answers" })).toBeNull();
    fireEvent.change(screen.getByRole("textbox", { name: "Answer CTO" }), {
      target: { value: "Hold it a week." },
    });
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await settle();
    expect(posted).toEqual([
      {
        tool: "comment_on_work_item",
        args: { item: "LEAD-12", answers: "c-12", body: "Hold it a week." },
      },
    ]);
  });

  // AN ANSWER MOVES THE ROW AND THE READER ON, AT ONCE: the row leaves Needs
  // you for the head of Answered, marked Answered with the choice under the
  // question, the next thing to deal with opens in the same moment, and one
  // polite announcement says both. Held in place until the reader left, a
  // done row stood among the open ones and the next waited on a timer.
  // Mutation: keep the row in Needs you, or open the next on a timer, and
  // this goes red.
  test("an answered item moves to Answered and the next one opens at once, said once", async () => {
    const second = {
      ...askItem(),
      at: new Date(Date.now() - 60 * 60_000).toISOString(),
      ask: { ...askItem().ask, comment: "c-13", question: undefined },
    };
    location.hash = "#/inbox/ask/c-12";
    mount({ answers: { decisions: decisionsOf(askItem(), second) } });
    await settle();
    fireEvent.click(screen.getByRole("button", { name: /Hold release/ }));
    await settle();
    expect(location.hash).toContain("#/inbox/ask/c-13");
    // THE COUNT IS WHAT IS STILL OPEN, and nothing in it is done.
    const region = screen.getByRole("region", { name: "Needs you, 1" });
    expect(within(region).queryByRole("link", { name: /Answered$/ })).toBeNull();
    // LANDED IN ANSWERED, which stays closed and counts it.
    const group = screen.getByRole("button", { name: "Answered, 1" });
    expect(group.getAttribute("aria-expanded")).toBe("false");
    fireEvent.click(group);
    const done = within(screen.getByRole("region", { name: "Answered, 1" })).getByRole("link", {
      name: /Answered$/,
    });
    expect(done.textContent).toContain("You chose Hold release");
    expect(done.querySelector(".crewlet-inbox-row__status")?.textContent).toBe("Answered");
    // SAID ONCE, politely.
    const said = document.querySelector('[aria-live="polite"]')?.textContent ?? "";
    expect(said).toMatch(/^Answered\. Next: /);
  });

  // THE MOVE IS SEEN AND THE READER IS CARRIED ON: Answered's heading takes
  // the kit's arrival wash only when an answer lands in it (never on a first
  // draw, where nothing arrived), and the pane plays the next item in with
  // focus on its title, since the pressed button left with the answered one.
  // THE ARRIVAL IS WASHED ONCE: opened afterwards, the group draws the row
  // without a wash of its own, since the heading's was its arrival. Mutation:
  // pass the token on a first draw, drop the pane's content key, or keep the
  // token after the group is opened, and this goes red.
  test("an answer lands in Answered with a wash, and focus moves to the next title", async () => {
    const next = askItem({ ...DECISION, question: "Freeze the API for the release?" });
    const second = {
      ...next,
      at: new Date(Date.now() - 60 * 60_000).toISOString(),
      ask: { ...next.ask, comment: "c-13" },
    };
    location.hash = "#/inbox/ask/c-12";
    mount({ answers: { decisions: decisionsOf(askItem(), second) } });
    await settle();
    expect(document.querySelector(".crewlet-inbox-list__arrival")).toBeNull();
    const press = screen.getByRole("button", { name: /Hold release/ });
    press.focus();
    fireEvent.click(press);
    await settle();
    const group = screen.getByRole("button", { name: "Answered, 1" });
    expect(group.closest("h2, h3, h4")?.querySelector(".crewlet-inbox-list__arrival")).toBeTruthy();
    expect(document.activeElement?.textContent).toContain("Freeze the API for the release?");
    expect(document.activeElement?.classList.contains("crewlet-reading-pane__title")).toBe(true);
    fireEvent.click(group);
    const answered = screen.getByRole("region", { name: "Answered, 1" });
    expect(answered.querySelector(".crewlet-inbox-row--arrived")).toBeNull();
    expect(document.querySelector(".crewlet-inbox-list__arrival")).toBeNull();
  });

  // A ROW THAT LANDS IN AN OPEN GROUP WASHES ITSELF, where it is seen to
  // land, and only then: the group closed and opened again draws it plainly.
  // Mutation: keep the token for good, and the row washes again on reopening.
  test("a row landing in an open Answered washes once, not again on reopening", async () => {
    const second = {
      ...askItem(),
      at: new Date(Date.now() - 60 * 60_000).toISOString(),
      ask: { ...askItem().ask, comment: "c-13", question: undefined },
    };
    location.hash = "#/inbox/ask/c-12";
    mount({
      answers: {
        decisions: decisionsOf(askItem(), second),
        answered_decisions: { handle: "jane", items: [answeredItem()] },
      },
    });
    await settle();
    fireEvent.click(screen.getByRole("button", { name: "Answered, 1" }));
    fireEvent.click(screen.getByRole("button", { name: /Hold release/ }));
    await settle();
    const landed = () =>
      screen
        .getByRole("region", { name: "Answered, 2" })
        .querySelector(".crewlet-inbox-row--arrived");
    expect(landed()?.textContent).toContain("You chose Hold release");
    fireEvent.click(screen.getByRole("button", { name: "Answered, 2" }));
    fireEvent.click(screen.getByRole("button", { name: "Answered, 2" }));
    expect(landed()).toBeNull();
  });

  // ONE PANE AT A TIME, the list is drawn afresh on the way back to it, and
  // an answer that landed while it was away is in its count, not washed
  // again on every return. Mutation: wash whatever token the list is drawn
  // with, and the heading washes on the way back.
  test("in one pane, the list drawn again on Back does not wash an earlier arrival", async () => {
    const narrow = installScreen(443);
    try {
      const second = {
        ...askItem(),
        at: new Date(Date.now() - 60 * 60_000).toISOString(),
        ask: { ...askItem().ask, comment: "c-13", question: undefined },
      };
      location.hash = "#/inbox/ask/c-12";
      mount({ shell: true, answers: { decisions: decisionsOf(askItem(), second) } });
      await settle();
      fireEvent.click(screen.getByRole("button", { name: /Hold release/ }));
      await settle();
      expect(location.hash).toContain("#/inbox/ask/c-13");
      fireEvent.click(screen.getByRole("button", { name: "Back to the inbox" }));
      await settle();
      expect(screen.getByRole("button", { name: "Answered, 1" })).toBeTruthy();
      expect(document.querySelector(".crewlet-inbox-list__arrival")).toBeNull();
    } finally {
      narrow.restore();
    }
  });

  // A ROW CHOSEN IN THE LIST KEEPS THE READER IN THE LIST: the pane plays the
  // row in but takes focus only when the reader's focus was in the pane, so
  // arrowing or clicking down the list is never pulled away from it.
  // Mutation: move focus on every new row and this goes red.
  test("a row opened from the list keeps focus on that row", async () => {
    const next = askItem({ ...DECISION, question: "Freeze the API for the release?" });
    const second = {
      ...next,
      at: new Date(Date.now() - 60 * 60_000).toISOString(),
      ask: { ...next.ask, comment: "c-13" },
    };
    location.hash = "#/inbox/ask/c-12";
    mount({ answers: { decisions: decisionsOf(askItem(), second) } });
    await settle();
    const row = within(screen.getByRole("region", { name: "Needs you, 2" })).getByRole("link", {
      name: /Freeze the API for the release\?/,
    });
    row.focus();
    fireEvent.click(row);
    await settle();
    expect(location.hash).toContain("#/inbox/ask/c-13");
    expect(document.querySelector(".crewlet-reading-pane__title")?.textContent).toBe(
      "Freeze the API for the release?",
    );
    expect(document.activeElement).toBe(row);
  });

  // THE LAST ROW TAKES ITS GROUP WITH IT, once it has closed: Needs you stays
  // while the answered row's height closes (the kit's group draws it, inert,
  // on its way out), and then goes, so no "Needs you, 0" heading is left over
  // nothing and the inbox's one empty state shows, never under the closing
  // row. jsdom runs no transitions, so the row's own is faked and finished by
  // hand. Mutation: draw the group only while it has rows and the first
  // expectation goes red; show the empty state at once and the second does;
  // never hear the row close and the last two do.
  test("the last row leaving Needs you takes the group with it once it has closed", async () => {
    const motion = fakeTransition(".crewlet-inbox-row", "grid-template-rows");
    try {
      location.hash = "#/inbox/ask/c-12";
      mount({ answers: { decisions: decisionsOf(askItem()) } });
      await settle();
      fireEvent.click(screen.getByRole("button", { name: /Hold release/ }));
      await settle();
      const group = screen.getByRole("region", { name: /^Needs you/ });
      expect(group.querySelector(".crewlet-inbox-row--leaving")?.hasAttribute("inert")).toBe(true);
      expect(document.querySelector(".crewlet-empty-state")).toBeNull();
      await act(async () => motion.finish());
      await settle();
      expect(screen.queryByRole("region", { name: /^Needs you/ })).toBeNull();
      expect(document.querySelectorAll(".crewlet-empty-state")).toHaveLength(1);
    } finally {
      motion.restore();
    }
  });

  // AT ONCE WHERE NOTHING MOVES: with no motion to run (reduced motion, or no
  // Web Animations API, as in jsdom) the row closes in the commit that answers
  // it, and the group and the empty state change with it. Mutation: never
  // hear the row close and the group is left over nothing.
  test("the last row leaving Needs you takes the group at once where nothing moves", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({ answers: { decisions: decisionsOf(askItem()) } });
    await settle();
    fireEvent.click(screen.getByRole("button", { name: /Hold release/ }));
    await settle();
    expect(screen.queryByRole("region", { name: /^Needs you/ })).toBeNull();
    expect(document.querySelectorAll(".crewlet-empty-state")).toHaveLength(1);
  });

  // NEVER LEFT OVER NOTHING, even where the row's motion never reports an end
  // (a tab put away mid motion): the kit's wait is bounded by the motion's
  // own length, and the row is told closed when it runs out. That bound runs
  // on the case's clock, run out by the case, never waited for. Mutation: hold
  // the group until the row is heard closing by any other means, and the
  // heading stays.
  test("the last row's group goes even where its motion never reports an end", async () => {
    const motion = fakeTransition(".crewlet-inbox-row", "grid-template-rows");
    try {
      location.hash = "#/inbox/ask/c-12";
      mount({ answers: { decisions: decisionsOf(askItem()) } });
      await settle();
      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
      fireEvent.click(screen.getByRole("button", { name: /Hold release/ }));
      await settle();
      expect(screen.getByRole("region", { name: /^Needs you/ })).toBeTruthy();
      await act(() => vi.runOnlyPendingTimersAsync());
      await settle();
      expect(screen.queryByRole("region", { name: /^Needs you/ })).toBeNull();
      expect(document.querySelectorAll(".crewlet-empty-state")).toHaveLength(1);
    } finally {
      motion.restore();
    }
  });

  // A LIST DRAWN AGAIN HOLDS NOTHING OPEN: in one pane, the row an answer
  // moved left Needs you while the open row stood in the list's place, so
  // the list drawn on the way back has no row closing and no heading over
  // nothing. Mutation: count a row moved before the list was drawn as still
  // closing, and the empty heading stays.
  test("in one pane, the list drawn after the last answer has no Needs you heading", async () => {
    const narrow = installScreen(443);
    try {
      location.hash = "#/inbox/ask/c-12";
      mount({ shell: true, answers: { decisions: decisionsOf(askItem()) } });
      await settle();
      fireEvent.click(screen.getByRole("button", { name: /Hold release/ }));
      await settle();
      fireEvent.click(screen.getByRole("button", { name: "Back to the inbox" }));
      await settle();
      expect(screen.getByRole("navigation", { name: "Inbox" })).toBeTruthy();
      expect(screen.queryByRole("region", { name: /^Needs you/ })).toBeNull();
      expect(document.querySelectorAll(".crewlet-empty-state")).toHaveLength(1);
    } finally {
      narrow.restore();
    }
  });

  // THE LAST ANSWER STAYS IN SIGHT: with nothing left to open, the row stays
  // open on its outcome, and the Answered group opens on it, so the open row
  // is never one the list hides and j and k step from where it stands.
  // Mutation: leave the group closed, and the open row is nowhere in the list.
  test("answering the last item opens Answered on the row it left", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({ answers: { decisions: decisionsOf(askItem()) } });
    await settle();
    fireEvent.click(screen.getByRole("button", { name: /Hold release/ }));
    await settle();
    expect(screen.getByRole("button", { name: "Answered, 1" }).getAttribute("aria-expanded")).toBe(
      "true",
    );
    const answered = screen.getByRole("region", { name: "Answered, 1" });
    expect(answered.querySelector(".crewlet-inbox-row--selected")).toBeTruthy();
    expect(document.querySelector(".crewlet-reading-pane__outcome")?.textContent).toContain(
      "Hold release",
    );
  });

  // ONE ANSWER PER ROW: a second word on a row already moved, a press
  // repeated before the list drew again, answers nothing and moves the reader
  // on no further. Mutation: drop the guard and the reader skips a row.
  test("a press repeated on an answered row moves the reader on once", async () => {
    const second = {
      ...askItem(),
      at: new Date(Date.now() - 60 * 60_000).toISOString(),
      ask: { ...askItem().ask, comment: "c-13", question: undefined },
    };
    const third = {
      ...askItem(),
      at: new Date(Date.now() - 120 * 60_000).toISOString(),
      ask: { ...askItem().ask, comment: "c-14", question: undefined },
    };
    location.hash = "#/inbox/ask/c-12";
    mount({ answers: { decisions: decisionsOf(askItem(), second, third) } });
    await settle();
    const press = screen.getByRole("button", { name: /Hold release/ });
    fireEvent.click(press);
    fireEvent.click(press);
    await settle();
    expect(location.hash).toContain("#/inbox/ask/c-13");
    expect(posted.filter((p) => p.tool === "comment_on_work_item")).toHaveLength(1);
  });

  // ONE MOVE PER ANSWER, even told twice in one tick, before the screen has
  // drawn again: the guard reads what has moved as each move is written,
  // never what the last draw saw. Mutation: guard on the drawn state, and
  // the move is said twice.
  test("an answer told twice in one tick moves the reader on once", async () => {
    const second = {
      ...askItem(),
      at: new Date(Date.now() - 60 * 60_000).toISOString(),
      ask: { ...askItem().ask, comment: "c-13", question: undefined },
    };
    seam.twice = true;
    try {
      location.hash = "#/inbox/ask/c-12";
      mount({ answers: { decisions: decisionsOf(askItem(), second) } });
      await settle();
      seam.announced.length = 0;
      fireEvent.click(screen.getByRole("button", { name: "Answer twice" }));
      await settle();
      expect(seam.announced).toHaveLength(1);
      expect(seam.announced[0]).toMatch(/^Answered\. Next: /);
      expect(location.hash).toContain("#/inbox/ask/c-13");
    } finally {
      seam.twice = false;
    }
  });

  test("a run answered in words stays in place with what was written under it", async () => {
    location.hash = "#/inbox/run/turn-7";
    const run = {
      turn_id: "turn-7",
      launch_id: "q1",
      asked_in: "q1",
      agent_handle: "cto",
      status: "awaiting_clarification",
      question_waits: true,
      declined_answers: [] as string[],
      answer_ids: [] as string[],
      answered_by: "",
      answered_at: "",
      question: "May I delete the fixtures directory?",
      question_context: "",
      audience_handles: ["jane"],
      started_at: new Date(Date.now() - 20 * 60_000).toISOString(),
      updated_at: new Date(Date.now() - 5 * 60_000).toISOString(),
    };
    // THE ENGINE'S ANSWER AND ITS RECORD: pending, then recorded on the run.
    actAnswers = {
      answer_executor: { outcome: "pending", receipt: { launch_id: "q1", answer_id: "a1" } },
    };
    mount({
      answers: {
        decisions: decisionsOf({
          kind: "run",
          at: new Date(Date.now() - 5 * 60_000).toISOString(),
          run,
        }),
        executors: () =>
          Promise.resolve({
            runs: [
              posted.some((p) => p.tool === "answer_executor")
                ? { ...run, status: "answered", question_waits: false, answer_ids: ["a1"] }
                : run,
            ],
          }),
      },
    });
    await settle();
    fireEvent.change(screen.getByRole("textbox", { name: "Your answer to the executor" }), {
      target: { value: "Yes, but keep the golden files." },
    });
    fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
    await settle();
    await settle();
    const row = within(screen.getByRole("region", { name: /^Needs you/ })).getByRole("link", {
      name: /Answered$/,
    });
    expect(row.textContent).toContain("You replied “Yes, but keep the golden files.”");
  });

  // AN ANSWER SENT BEFORE THE EXECUTOR'S RECORD IS READ IS SENT, AND NO MORE:
  // a record nobody has read says nothing about an ending. The pane took the
  // board for read from its first render, since a read's data is null before
  // its first answer and never undefined, so an answer accepted while that
  // read was out said the executor was no longer running.
  //
  // Mutation: take the board for read before it answers, and the pane says
  // the executor is no longer running.
  test("an answer sent before the executor's record is read is drawn sent, never ended", async () => {
    location.hash = "#/inbox/run/turn-7";
    const run = {
      turn_id: "turn-7",
      launch_id: "q1",
      asked_in: "q1",
      agent_handle: "cto",
      status: "awaiting_clarification",
      question_waits: true,
      declined_answers: [] as string[],
      answer_ids: [] as string[],
      answered_by: "",
      answered_at: "",
      question: "May I delete the fixtures directory?",
      question_context: "",
      audience_handles: ["jane"],
      started_at: new Date(Date.now() - 20 * 60_000).toISOString(),
      updated_at: new Date(Date.now() - 5 * 60_000).toISOString(),
    };
    actAnswers = {
      answer_executor: { outcome: "pending", receipt: { launch_id: "q1", answer_id: "a1" } },
    };
    mount({
      answers: {
        decisions: decisionsOf({
          kind: "run",
          at: new Date(Date.now() - 5 * 60_000).toISOString(),
          run,
        }),
        // THE BOARD NEVER ANSWERS in this case: the record stays unread.
        executors: () => new Promise(() => {}),
      },
    });
    await settle();
    fireEvent.change(screen.getByRole("textbox", { name: "Your answer to the executor" }), {
      target: { value: "Yes, but keep the golden files." },
    });
    fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
    await waitFor(() => expect(posted.some((p) => p.tool === "answer_executor")).toBe(true));
    await settle();
    expect(screen.queryByText(/is no longer running/)).toBeNull();
    expect(screen.getByText(/Answer sent\. Waiting for .+ to take it\./)).toBeTruthy();
  });

  // THE E-W9 LINE: only an ask that promised a channel says it posts to one.
  test("the posts-to line is drawn only for an ask that promised a channel", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({ answers: { decisions: decisionsOf(askItem()) } });
    await settle();
    expect(screen.queryByText(/also posted to #/)).toBeNull();
    cleanup();
    location.hash = "#/inbox/ask/c-12";
    mount({
      answers: {
        decisions: decisionsOf(
          askItem({ ...DECISION, inform: { surface: "slack", channel: "leadership" } }),
        ),
      },
    });
    await settle();
    expect(screen.getByText("Your answer is also posted to #leadership.")).toBeTruthy();
  });

  // THE PANE MOVES ON A MOMENT AFTER A MARK (`ADVANCE_MS`), on the case's
  // clock, which stands still here: the mark's undo is read while it is on
  // screen because the clock holds that moment off, never because the case
  // happened to read it before a real timer fired.
  test("Mark as read marks the one update, and turns into its undo", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"] });
    vi.setSystemTime(new Date(PINNED_NOW));
    location.hash = "#/inbox/notice/r-2";
    mount({ answers: { inbox: inboxes({ unread: [notice("r-1"), notice("r-2")] }) } });
    await settle();
    fireEvent.click(screen.getByRole("button", { name: "Mark as read" }));
    await settle();
    // ITS OWN POSITION RIDES AS THE FLOOR, as a code notice's does. Mutation:
    // send `seen` for a code notice alone, red.
    expect(posted).toEqual([
      { tool: "mark_inbox", args: { read: ["r-2"], seen: "CREWLET_TRACKER_LOG@1:2" } },
    ]);
    expect(screen.getByRole("button", { name: "Mark as unread" })).toBeTruthy();
  });

  // DONE AND SNOOZE ARE AN UPDATE'S: a question leaves when it is answered.
  test("a question carries no Mark as read and no Snooze", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({ answers: { decisions: decisionsOf(askItem()) } });
    await settle();
    expect(screen.queryByRole("button", { name: "Mark as read" })).toBeNull();
    expect(screen.queryByRole("button", { name: /Snooze/ })).toBeNull();
  });

  // A CODE NOTICE IS MARKED THROUGH GITLET'S OWN TOOL: each domain
  // keeps the marks over its own notices on its own log. Mutation: mark every
  // update with mark_inbox — the code notice's read lands on Worklet's
  // record, red.
  test("a code notice is listed beside Worklet's and marked through its own tool", async () => {
    location.hash = "#/inbox/change/c-5";
    mount({
      services: { tracker: "worklet", knowledge: "doclet", chat: "chatlet", code: "gitlet" },
      answers: { inbox: inboxes({ unread: [codeNotice("c-5"), notice("r-1")] }) },
    });
    await settle();
    // NAMED BY THE ADDRESS, its group opened for it.
    const updates = within(screen.getByRole("region", { name: "Updates, 2" }));
    expect(updates.getAllByRole("listitem")).toHaveLength(2);
    expect(updates.getByText("Retry the upload once")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Mark as read" }));
    await settle();
    // ITS OWN POSITION RIDES AS THE FLOOR, which the deciding node waits for.
    // Mutation: drop `seen` from NoticeActions' code write, red.
    expect(posted).toEqual([
      { tool: "code_mark_inbox", args: { read: ["c-5"], seen: "CREWLET_CODE_LOG@1:5" } },
    ]);
  });

  // A COMMENT ON AN ARTIFACT IS ONE ROW SAYING WHO DID WHAT TO WHICH ARTIFACT, the remark as plain
  // words under it, marked through the artifacts' own tool at its own position. Its undo is
  // pressed before the pane moves on, on the case's clock, as Mark as read's is above.
  test("a comment on an artifact is listed beside the others and marked through its own tool", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"] });
    vi.setSystemTime(new Date(PINNED_NOW));
    location.hash = "#/inbox/artifact/a-5";
    mount({
      answers: { inbox: inboxes({ unread: [artifactNotice("a-5"), notice("r-1")] }) },
    });
    await settle();
    const updates = within(screen.getByRole("region", { name: "Updates, 2" }));
    expect(updates.getAllByRole("listitem")).toHaveLength(2);
    // jsdom's name computation drops the spaces between a reference's parts.
    const row = updates.getByRole("link", { name: /commented on Doc:\s*Q3\s*plan/ });
    expect(row.textContent).toContain("Maya Ops");
    // THE ARTIFACT IS DRAWN AS A TASK'S KEY IS: its kind's glyph before its title.
    expect(row.textContent).toMatch(/commented on\s*Doc: Q3 plan/);
    expect(row.querySelector(".crewlet-inline-ref .crewlet-inline-ref__mark svg")).not.toBeNull();
    // The reading pane's byline links the artifact the same way.
    const byline = screen.getAllByRole("link").find((a) => a.textContent === "Doc: Q3 plan")!;
    expect(byline.getAttribute("href")).toBe("#/artifacts/art-1");
    expect(byline.querySelector(".crewlet-inline-ref__mark svg")).not.toBeNull();
    expect(row.textContent).toContain("The Q3 numbers look off");
    expect(row.textContent).not.toContain("**");
    fireEvent.click(screen.getByRole("button", { name: "Mark as read" }));
    await settle();
    fireEvent.click(screen.getByRole("button", { name: "Mark as unread" }));
    await settle();
    expect(posted).toEqual([
      {
        tool: "artifact_mark_inbox",
        args: { read: ["a-5"], seen: "CREWLET_ARTIFACTS_LOG@1:5" },
      },
      {
        tool: "artifact_mark_inbox",
        args: { unread: ["a-5"], seen: "CREWLET_ARTIFACTS_LOG@1:5" },
      },
    ]);
  });

  // ITS CARD: who, which artifact and why, the remark quoted, the thread's text and status, and the
  // way to the thread on the artifact's page; every word is the notice's, so opening asks nothing.
  test("a comment on an artifact opens as its card, with the thread one press away", async () => {
    location.hash = "#/inbox/artifact/a-5";
    mount({
      answers: {
        inbox: inboxes({
          unread: [
            artifactNotice("a-5", {
              thread_state: {
                status: "resolved",
                version: 2,
                quote: "Revenue grew 12%",
                remarks: 3,
                resolved_by: "cto",
                resolved_version: 3,
              },
            }),
          ],
        }),
      },
    });
    await settle();
    const pane = within(document.querySelector(".inbox-pane") as HTMLElement);
    expect(byline()).toContain("Maya Ops on Doc: Q3 plan");
    expect(byline()).toContain("On your artifact");
    expect(pane.getByRole("heading", { name: "Commented" })).toBeTruthy();
    expect(pane.getByText("The Q3 numbers look off")).toBeTruthy();
    expect(pane.getByText("Revenue grew 12%")).toBeTruthy();
    expect(pane.getByText("Resolved by CTO")).toBeTruthy();
    expect(pane.getByText("3 remarks · started on version 2")).toBeTruthy();
    expect(pane.getByRole("link", { name: "Open the thread" }).getAttribute("href")).toBe(
      "#/artifacts/art-1?panel=comments&thread=th-1",
    );
    expect(asked.filter((a) => a.kind.startsWith("artifact"))).toEqual([]);
    expect(fetched.filter((url) => url.includes("artifact"))).toEqual([]);
    expect(posted).toEqual([]);
  });

  // THE INTENT-FIRST CARD: the work item the change implements and its
  // description lead, then its open agent findings by weight and the one
  // sentence of where its merge stands, and the diff is one press away —
  // every word the notice's own. The one card OPEN reads its gate (M5) and
  // nothing else: the change and its checks, of this change alone, over
  // REST — never the socket, and never a question per listed card. Mutations:
  // draw the card without its findings, its readiness or its diff link —
  // red; read the gate of every listed change, or of another — red.
  test("a code notice opens as an intent-first card that asks only its own gate", async () => {
    location.hash = "#/inbox/change/c-5";
    mount({
      services: { tracker: "worklet", knowledge: "doclet", chat: "chatlet", code: "gitlet" },
      answers: {
        inbox: inboxes({
          unread: [
            codeNotice("c-5", {
              change: {
                title: "Retry the upload once",
                state: "open",
                work_item: { backend: "native", id: "item-7", key: "LEAD-7", project: "LEAD" },
                body: "Uploads retried twice doubled the storage bill",
                agent_findings: { nit: 2, blocker: 1 },
                readiness: { met: 3, total: 5, first: "web!42 waits on 1 standing blocker" },
              },
            }),
          ],
        }),
      },
    });
    await settle();
    const pane = within(document.querySelector(".inbox-pane") as HTMLElement);
    expect(pane.getByText(/asked for your review/)).toBeTruthy();
    expect(pane.getByRole("link", { name: /LEAD-7/ })).toBeTruthy();
    expect(pane.getByText("Uploads retried twice doubled the storage bill")).toBeTruthy();
    expect(pane.getByText("Open agent findings: Blocker 1 · Nit 2")).toBeTruthy();
    expect(pane.getByText("web!42 waits on 1 standing blocker")).toBeTruthy();
    expect(pane.getByRole("link", { name: "Open the diff" }).getAttribute("href")).toBe(
      "#/gitlet/repos/web/changes/42?tab=files",
    );
    expect(asked.filter((a) => a.kind.startsWith("code_"))).toEqual([]);
    const code = fetched
      .filter((url) => url.includes("/query/code_"))
      .map((url) => new URL(url, "http://x"));
    expect([...new Set(code.map((u) => u.pathname))].sort()).toEqual([
      "/query/code_change",
      "/query/code_checks",
    ]);
    for (const u of code) {
      expect(u.searchParams.get("name") ?? u.searchParams.get("repo")).toBe("web");
      expect(u.searchParams.get("change")).toBe("42");
    }
    expect(posted).toEqual([]);
  });

  // THE GATE ON THE CARD (M5): what the head's required checks measured —
  // durations, never tokens — the change classes, and the human paths that
  // asked for THIS reader, each read from the change's own answers. Mutations:
  // list a check the gate does not require, or the human paths waiting on
  // another person — red.
  test("a gated change's card says what its checks measured, its classes and the paths that asked you", async () => {
    location.hash = "#/inbox/change/c-5";
    rest = gatedChange({ waitsOn: "jane" });
    mount({
      services: { tracker: "worklet", knowledge: "doclet", chat: "chatlet", code: "gitlet" },
      answers: { inbox: inboxes({ unread: [codeNotice("c-5")] }) },
    });
    await settle();
    const pane = within(document.querySelector(".inbox-pane") as HTMLElement);
    const measured = await pane.findByRole("list", { name: "What its checks measured" });
    expect(within(measured).getByText("unit failed in 1m 4s")).toBeTruthy();
    expect(within(measured).getByText("e2e running")).toBeTruthy();
    expect(within(measured).queryByText(/lint/)).toBeNull();
    expect(pane.queryByText(/token/i)).toBeNull();
    expect(
      pane.getByText(
        "Of the 3 paths it touches, 1 change only whitespace, 1 only comments; the rest change code",
      ),
    ).toBeTruthy();
    expect(
      pane.getByText(
        /touches \.crewlet\/\*\*, which refs\/heads\/main holds to a person's approval/,
      ),
    ).toBeTruthy();
  });

  // WHAT EACH CHECK STANDS AT, EVERY PAGE OF IT: the card asks the change's
  // checks at their LATEST attempts, and draws them only once every page has
  // answered — a required check the engine sends on a later page is measured
  // too. Mutations: draw the first page alone (no `next` followed) → unit is
  // missing, red; ask without `latest` → red.
  test("a gated change's card reads every page of its checks' latest attempts", async () => {
    location.hash = "#/inbox/change/c-5";
    const gated = gatedChange({ waitsOn: "jane" });
    const [unit, e2e] = gated.code_checks.checks;
    rest = {
      ...gated,
      code_checks: (u: URL) =>
        u.searchParams.get("cursor") === "unit/1"
          ? { checks: [unit], position: CODE_AT, level: "session" }
          : { checks: [e2e], next: "unit/1", position: CODE_AT, level: "session" },
    };
    mount({
      services: { tracker: "worklet", knowledge: "doclet", chat: "chatlet", code: "gitlet" },
      answers: { inbox: inboxes({ unread: [codeNotice("c-5")] }) },
    });
    await settle();
    const pane = within(document.querySelector(".inbox-pane") as HTMLElement);
    const measured = await pane.findByRole("list", { name: "What its checks measured" });
    expect(within(measured).getByText("e2e running")).toBeTruthy();
    expect(await within(measured).findByText("unit failed in 1m 4s")).toBeTruthy();
    const checks = fetched
      .filter((url) => url.includes("/query/code_checks"))
      .map((url) => new URL(url, "http://x"));
    expect(checks.every((u) => u.searchParams.get("latest") === "true")).toBe(true);
    expect(checks.map((u) => u.searchParams.get("cursor"))).toContain("unit/1");
  });

  // THE HUMAN PATHS NAME ONLY THE READER THEY ASK: a person the precondition
  // waits on sees it, another does not. Mutation: drop the reader's handle
  // from the test — red.
  test("the human paths are said only to the person they wait on", async () => {
    location.hash = "#/inbox/change/c-5";
    rest = gatedChange({ waitsOn: "ada" });
    mount({
      services: { tracker: "worklet", knowledge: "doclet", chat: "chatlet", code: "gitlet" },
      answers: { inbox: inboxes({ unread: [codeNotice("c-5")] }) },
    });
    await settle();
    const pane = within(document.querySelector(".inbox-pane") as HTMLElement);
    await pane.findByRole("list", { name: "What its checks measured" });
    expect(pane.queryByText(/holds to a person's approval/)).toBeNull();
  });

  // A CHANGE WITH NO GATE says nothing of a gate: no checks, no classes, no
  // human paths — never "no check measured". Mutation: draw the measured
  // list whatever the readiness judges — red.
  test("a change into an ungated branch draws no gate", async () => {
    location.hash = "#/inbox/change/c-5";
    rest = {
      code_change: {
        change: {
          ...gatedChange({ waitsOn: "jane" }).code_change.change,
          readiness: {
            met: 1,
            total: 1,
            first: "ready",
            preconditions: [{ kind: "mergeable", state: "met", detail: "merges cleanly" }],
          },
        },
        revisions: [],
        position: CODE_AT,
        level: "session",
      },
      code_checks: { checks: [], position: CODE_AT, level: "session" },
    };
    mount({
      services: { tracker: "worklet", knowledge: "doclet", chat: "chatlet", code: "gitlet" },
      answers: { inbox: inboxes({ unread: [codeNotice("c-5")] }) },
    });
    await settle();
    await waitFor(() => expect(fetched.some((u) => u.includes("/query/code_checks"))).toBe(true));
    await settle();
    const pane = within(document.querySelector(".inbox-pane") as HTMLElement);
    expect(pane.getByText(/asked for your review/)).toBeTruthy();
    expect(pane.queryByText("Its gate")).toBeNull();
    expect(pane.queryByRole("list", { name: "What its checks measured" })).toBeNull();
  });

  // A CHANGE THAT MERGES NOTHING has no readiness: its card says what became
  // of it instead. Mutation: draw the state only while a readiness is absent
  // AND the change is live — the merged change's card says nothing, red.
  test("a merged change's card says it merged, in place of where its merge stands", async () => {
    location.hash = "#/inbox/change/c-5";
    mount({
      services: { tracker: "worklet", knowledge: "doclet", chat: "chatlet", code: "gitlet" },
      answers: {
        inbox: inboxes({
          unread: [
            codeNotice("c-5", { change: { title: "Retry the upload once", state: "merged" } }),
          ],
        }),
      },
    });
    await settle();
    const pane = within(document.querySelector(".inbox-pane") as HTMLElement);
    expect(pane.getByText("Merged")).toBeTruthy();
    expect(pane.getByText("Merged").closest(".code-state")?.getAttribute("data-state")).toBe(
      "merged",
    );
    expect(pane.getByText("No agent finding stands open")).toBeTruthy();
    // A MERGED CHANGE HAS NO GATE LEFT TO MEET, so its card asks for none.
    expect(fetched.filter((url) => url.includes("/query/code_"))).toEqual([]);
  });

  // MARK ALL READ SENDS ONE MARK A SOURCE, each at its own newest notice. Mutations: read every
  // source through the newest notice of any, and Gitlet is sent a Worklet position; leave the
  // artifacts out, and their comments stay unread, red.
  test("Mark all read reads each source through its own newest update", async () => {
    mount({
      services: { tracker: "worklet", knowledge: "doclet", chat: "chatlet", code: "gitlet" },
      answers: {
        inbox: inboxes({
          unread: [
            codeNotice("c-5"),
            artifactNotice("a-3"),
            notice("r-12", { log_seq: 12 }),
            artifactNotice("a-8"),
            codeNotice("c-2"),
          ],
        }),
      },
    });
    await settle();
    fireEvent.click(screen.getByRole("button", { name: "Mark all read" }));
    await settle();
    expect(posted).toEqual([
      {
        tool: "mark_inbox",
        args: { read_through: "CREWLET_TRACKER_LOG@1:12", seen: "CREWLET_TRACKER_LOG@1:12" },
      },
      {
        tool: "code_mark_inbox",
        args: { read_through: "CREWLET_CODE_LOG@1:5", seen: "CREWLET_CODE_LOG@1:5" },
      },
      {
        tool: "artifact_mark_inbox",
        args: {
          read_through: "CREWLET_ARTIFACTS_LOG@1:8",
          seen: "CREWLET_ARTIFACTS_LOG@1:8",
        },
      },
    ]);
    // ONE PRESS, ONE TOAST: each source's write raised its own "Marked all
    // read", identical toasts for one gesture.
    const toasts = [...document.querySelectorAll(".crewlet-toast")].filter((t) =>
      t.textContent?.includes("Marked all read"),
    );
    expect(toasts).toHaveLength(1);
  });

  // A READER WITHOUT GITLET MARKS ONLY WORKLET'S HALF (ADR-0110): the engine
  // lists them no code notice and does not offer them `code_mark_inbox`, so a
  // code notice still on a page read before their access changed is held —
  // its own mark with the access that would open it — and never sent.
  // Mutations: declare the code mark no app's, and its hold names no access;
  // send whichever half has a notice, whatever the engine offers, and
  // `code_mark_inbox` goes out.
  test("a reader without Gitlet marks only Worklet's half, and a code notice's mark says why", async () => {
    const reader = {
      ...JANE,
      grants: ["worklet", "doclet"],
      acts: EVERY_TOOL.filter((tool) => tool !== "code_mark_inbox"),
    };
    location.hash = "#/inbox/change/c-5";
    mount({
      viewer: reader,
      services: { tracker: "worklet", knowledge: "doclet", chat: "chatlet", code: "gitlet" },
      answers: {
        viewer: reader,
        inbox: inboxes({ unread: [codeNotice("c-5"), notice("r-12", { log_seq: 12 })] }),
      },
    });
    await settle();
    const read = screen.getByRole("button", { name: "Mark as read" });
    expect(read.getAttribute("aria-disabled")).toBe("true");
    expect(reasonOf(read)).toContain(
      "This change needs Gitlet access. An admin can give it to you.",
    );
    fireEvent.click(screen.getByRole("button", { name: "Mark all read" }));
    await settle();
    expect(posted).toEqual([
      {
        tool: "mark_inbox",
        args: { read_through: "CREWLET_TRACKER_LOG@1:12", seen: "CREWLET_TRACKER_LOG@1:12" },
      },
    ]);
  });

  test("Mark all read reads through the newest update loaded, not past it", async () => {
    mount({
      answers: {
        inbox: inboxes({
          unread: [
            notice("r-7", { log_seq: 7 }),
            notice("r-12", { log_seq: 12 }),
            notice("r-3", { log_seq: 3, read: true }),
          ],
        }),
      },
    });
    await settle();
    fireEvent.click(screen.getByRole("button", { name: "Mark all read" }));
    await settle();
    expect(posted).toEqual([
      {
        tool: "mark_inbox",
        args: { read_through: "CREWLET_TRACKER_LOG@1:12", seen: "CREWLET_TRACKER_LOG@1:12" },
      },
    ]);
  });

  // THE HEADING WAS THE WHOLE COMMENT, cut at its first line.
  test("an update's heading says what it did, and a comment is quoted under it", async () => {
    const long =
      "Can you check the rounding on the last line? It drops a cent when three people split ten dollars, and the fix touches the ledger.";
    location.hash = "#/inbox/notice/r-1";
    mount({
      answers: {
        inbox: inboxes({
          unread: [
            notice("r-1", { reason: "mention", primary: true, comment_id: "c-40", excerpt: long }),
          ],
        }),
      },
    });
    await settle();
    expect(screen.getByRole("heading", { name: "Mentioned you" })).toBeTruthy();
    expect(document.querySelector("blockquote")?.textContent).toBe(long);
    expect(byline()).toBe("CTO on PROD-91");
    expect(screen.getByRole("region", { name: "Replies to this comment" })).toBeTruthy();
    // QUOTED WHOLE ABOVE, so its thread is the replies alone.
    const read = asked.find((a) => a.kind === "work_comments")!;
    expect(read.params).toMatchObject({ item: "PROD-91", thread: "c-40" });
    expect(read.params.with_root).toBeUndefined();
  });

  // AND THEN SAID TO BE THE COMMENT, never one of its replies: under "Replies
  // to this comment" the comment read as its own first reply.
  test("a comment quoted only in preview is read whole in its thread", async () => {
    location.hash = "#/inbox/notice/r-1";
    mount({
      answers: {
        inbox: inboxes({
          unread: [
            notice("r-1", { reason: "mention", comment_id: "c-40", excerpt: "Can you check…" }),
          ],
        }),
        work_comments: {
          title: "Rounding",
          comments: [
            {
              id: "c-40",
              author: "cto",
              body: "Can you check the rounding?",
              created_at: "2026-09-22T09:48:00Z",
            },
          ],
          next_cursor: null,
        },
      },
    });
    await settle();
    const read = asked.find((a) => a.kind === "work_comments")!;
    expect(read.params).toMatchObject({ thread: "c-40", with_root: true });
    const region = screen.getByRole("region", { name: "The comment and its replies" });
    expect(within(region).getByText("The comment")).toBeTruthy();
  });

  test("an update that only informs says why it reached you", async () => {
    location.hash = "#/inbox/notice/r-1";
    mount({
      answers: {
        inbox: inboxes({ unread: [notice("r-1", { kind: "status", excerpt: "" })] }),
      },
    });
    await settle();
    expect(screen.getByRole("heading", { name: "Changed its status" })).toBeTruthy();
    expect(byline()).toBe("CTO on PROD-91 · you follow this task");
    expect(screen.getByRole("region", { name: "Conversation on this task" })).toBeTruthy();
    // NOT ABOUT A COMMENT, so the conversation is the task's whole thread.
    const read = asked.find((a) => a.kind === "work_comments")!;
    expect(read.params.thread).toBeUndefined();
  });

  test("the conversation is read a page at a time and names each comment's author", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({
      answers: {
        decisions: decisionsOf(askItem()),
        work_comments: {
          item: "t-12",
          key: "LEAD-12",
          title: "Q4 release plan",
          comments: [
            {
              id: "c-20",
              task: "t-12",
              author: "maya",
              author_kind: "human",
              body: "I can move the webinar.",
              reply_to: "c-12",
              created_at: new Date().toISOString(),
            },
          ],
          next_cursor: "1:c-19",
        },
      },
    });
    await settle();
    const read = asked.find((a) => a.kind === "work_comments")!;
    expect(read.params).toMatchObject({ item: "LEAD-12", thread: "c-12", limit: 50 });
    expect(read.params.cursor).toBeUndefined();
    const thread = within(screen.getByRole("region", { name: "Replies to this question" }));
    expect(thread.getByText("Maya Ops")).toBeTruthy();
    expect(thread.queryByText("maya")).toBeNull();
    // THE REPLY BOX, at the end, for words that answer nothing.
    expect(
      thread.getByPlaceholderText("Reply without answering. @mention to bring someone in."),
    ).toBeTruthy();
    fireEvent.click(thread.getByRole("button", { name: "Earlier comments" }));
    await settle();
    expect(asked.some((a) => a.kind === "work_comments" && a.params.cursor === "1:c-19")).toBe(
      true,
    );
  });

  // "EARLIER COMMENTS" OVER NO REPLIES: the pane paged the task's whole
  // thread and kept the question's replies, so the TASK's cursor offered
  // earlier replies to a question nobody had replied to. The engine here
  // answers as it does: the question's own thread is empty, the task is not.
  // Mutation: read `work_comments` without `thread`.
  test("a question nobody replied to offers no earlier comments", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({
      answers: {
        decisions: decisionsOf(askItem()),
        work_comments: async (params: Record<string, unknown>) => ({
          item: "t-12",
          key: "LEAD-12",
          title: "Q4 release plan",
          ...(params.thread === "c-12"
            ? { comments: [] }
            : {
                comments: [
                  {
                    id: "c-30",
                    task: "t-12",
                    author: "maya",
                    author_kind: "human",
                    body: "Unrelated to the question.",
                    created_at: new Date().toISOString(),
                  },
                ],
                next_cursor: "1:c-29",
              }),
        }),
      },
    });
    await settle();
    const region = screen.getByRole("region", { name: "Replies to this question" });
    const thread = within(region);
    expect(thread.queryByRole("button", { name: "Earlier comments" })).toBeNull();
    expect(thread.getByText("No replies yet.")).toBeTruthy();
    // NO EMPTY LIST between the heading and the line: an empty <ol> is a flex
    // item, and the thread's gap around it doubled the space above the line.
    expect(region.querySelector(".inbox-thread-list")).toBeNull();
  });

  // A HELD CALL IS ANSWERED ONLY BY ITS OWN BUTTONS: an operate command's run
  // draws Review and allow once and Deny, never the run's options, Something
  // else or a reply field; Allow once reads the whole call, is confirmed with
  // a step-up the engine asks for, and answers `POST /mcp-approvals/{id}` with
  // the digest it showed, never `answer_executor`. An MCP tool's held call
  // keeps Allow once, Always allow and Deny, sent with the answer alone.
  // Mutation: draw a held run through the question pane and its options post
  // `answer_executor`, which the engine refuses.
  describe("a run holding a call", () => {
    const WHOLE = {
      id: "h-9",
      question: "May cto run a command on api-1 as crewlet-ops?",
      arguments: { host: "api-1", command: "sudo systemctl restart api", reason: "stuck" },
      arguments_sha256: "ab".repeat(32),
      card: null,
    };
    function heldRun(held: Record<string, unknown>) {
      return {
        turn_id: "turn-9",
        launch_id: "q9",
        asked_in: "q9",
        agent_handle: "cto",
        status: "awaiting_clarification",
        question_waits: true,
        declined_answers: [] as string[],
        answer_ids: [] as string[],
        answered_by: "",
        answered_at: "",
        question: WHOLE.question,
        question_context: "Allow once runs exactly this command, once.",
        decision: {
          question: WHOLE.question,
          options: [
            { id: "once", label: "Allow once" },
            { id: "deny", label: "Deny" },
          ],
          role: "approver",
        },
        audience_handles: ["jane"],
        held_call: { id: "h-9", digest: "", held_at: "", ...held },
        started_at: new Date(Date.now() - 20 * 60_000).toISOString(),
        updated_at: new Date(Date.now() - 5 * 60_000).toISOString(),
      };
    }
    /** The approvals route's traffic, the first POST refused for a step-up where `stepUp`. */
    function approvals(stepUp: boolean, whole: unknown = WHOLE) {
      const sent: { method: string; body: unknown }[] = [];
      const base = globalThis.fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn(async (url: string, init: RequestInit = {}) => {
          if (!String(url).includes("/mcp-approvals/")) return base(url, init);
          const method = init.method ?? "GET";
          sent.push({ method, body: init.body ? JSON.parse(init.body as string) : undefined });
          const json = (status: number, body: unknown) =>
            new Response(JSON.stringify(body), {
              status,
              headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
            });
          if (method === "GET") return json(200, whole);
          if (stepUp && sent.filter((s) => s.method === "POST").length === 1) {
            return json(403, {
              error: "step_up_required",
              message: "Confirm it’s you to do this, then try again.",
              reason: "step_up",
              window: "step_up",
              grants: [],
            });
          }
          return json(200, { id: "h-9", answer: "once", outcome: "pending" });
        }),
      );
      return sent;
    }
    let uninstall: (() => void) | null = null;
    afterEach(() => {
      uninstall?.();
      uninstall = null;
    });

    test("an operate call is allowed once after a step-up, through the approvals route", async () => {
      const sent = approvals(true);
      let confirmed = 0;
      uninstall = setStepUpConfirmer(async () => {
        confirmed++;
        return true;
      });
      location.hash = "#/inbox/run/turn-9";
      const run = heldRun({
        server: "ssh",
        tool: "ssh_operate",
        raw: "ssh_operate",
        fixed: true,
        approvers: "ssh",
      });
      mount({
        answers: {
          decisions: decisionsOf({ kind: "run", at: run.updated_at, run }),
          executors: { runs: [run] },
        },
      });
      await settle();
      expect(screen.queryByRole("button", { name: "Something else" })).toBeNull();
      expect(screen.queryByRole("textbox", { name: "Your answer to the executor" })).toBeNull();
      expect(screen.queryByRole("button", { name: "Always allow" })).toBeNull();
      expect(screen.getByRole("button", { name: "Deny" })).toBeTruthy();
      fireEvent.click(screen.getByRole("button", { name: "Review and allow once" }));
      await waitFor(() =>
        expect(document.querySelector(".exact-text")?.textContent).toContain(
          "sudo systemctl restart api",
        ),
      );
      fireEvent.click(screen.getByRole("button", { name: "Allow once" }));
      await waitFor(() => expect(sent.filter((s) => s.method === "POST")).toHaveLength(2));
      expect(confirmed).toBe(1);
      for (const post of sent.filter((s) => s.method === "POST")) {
        expect(post.body).toEqual({ answer: "once", arguments_sha256: WHOLE.arguments_sha256 });
      }
      expect(posted.some((p) => p.tool === "answer_executor")).toBe(false);
    });

    // A GROWTH ASK IS DECIDED ON ITS CARD, in the pane: the budget before and
    // after in the account's currency, Allow once at a step-up with the digest
    // of what was shown, and the person's note carried back to the agent.
    // Mutation: draw a growth ask through the held-call buttons, and this is red.
    test("a growth ask is decided on its card in the pane, after a step-up, with its note", async () => {
      const sent = approvals(true, {
        ...WHOLE,
        question: "Raise the daily budget of Spring sale?",
        card: {
          act: "spend",
          product: "acme_ads",
          app: "Acme Ads",
          tool: "acme_ads_raise_budget",
          does: "",
          account: {
            product: "acme_ads",
            account: "123-456-7890",
            account_name: "Nimbus Ads",
            currency: "EUR",
            time_zone: "Europe/Berlin",
          },
          acts: [
            {
              target: "Spring sale",
              summary: "Raise the daily budget",
              changes: [
                {
                  field: "amount_micros",
                  label: "Daily budget",
                  before: "40000000",
                  after: "60000000",
                  money: true,
                },
              ],
            },
          ],
          money: null,
          findings: [],
          reason: "Spent out by noon.",
          lapses_at: new Date(Date.now() + 3_600_000).toISOString(),
          moved: false,
          other_open_asks: 0,
          sends: [],
          files: [],
        },
      });
      uninstall = setStepUpConfirmer(async () => true);
      location.hash = "#/inbox/run/turn-9";
      const run = heldRun({
        server: "crewlet",
        tool: "acme_ads_raise_budget",
        fixed: true,
        approvers: "admin",
        act: "spend",
      });
      mount({
        answers: {
          decisions: decisionsOf({ kind: "run", at: run.updated_at, run }),
          executors: { runs: [run] },
        },
      });
      await settle();
      expect(await screen.findByText("€60.00")).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Always allow" })).toBeNull();
      fireEvent.change(screen.getByRole("textbox", { name: /Note to the agent/ }), {
        target: { value: "Once." },
      });
      fireEvent.click(screen.getByRole("button", { name: "Allow once" }));
      await waitFor(() => expect(sent.filter((s) => s.method === "POST")).toHaveLength(2));
      for (const post of sent.filter((s) => s.method === "POST")) {
        expect(post.body).toEqual({
          answer: "once",
          arguments_sha256: WHOLE.arguments_sha256,
          note: "Once.",
        });
      }
      expect(posted.some((p) => p.tool === "answer_executor")).toBe(false);
    });

    test("an MCP tool's held call keeps its three answers, sent with the answer alone", async () => {
      const sent = approvals(false);
      location.hash = "#/inbox/run/turn-9";
      const run = heldRun({ server: "linear", tool: "linear_delete_issue", raw: "delete_issue" });
      mount({
        answers: {
          decisions: decisionsOf({ kind: "run", at: run.updated_at, run }),
          executors: { runs: [run] },
        },
      });
      await settle();
      expect(screen.queryByRole("button", { name: "Something else" })).toBeNull();
      expect(screen.getByRole("button", { name: "Always allow" })).toBeTruthy();
      fireEvent.click(screen.getByRole("button", { name: "Allow once" }));
      await waitFor(() => expect(sent).toHaveLength(1));
      expect(sent[0]).toEqual({ method: "POST", body: { answer: "once" } });
      expect(posted.some((p) => p.tool === "answer_executor")).toBe(false);
    });

    // An operate call's reason, as the engine words it (`make ssh-held-words`),
    // is one paragraph reading exactly as the agent wrote it, with no link,
    // picture, heading, code or emphasis of its own.
    test("an operate call's reason reads as the agent's words, with no Markdown of its own", async () => {
      const held = engineFile<Record<string, { question: string; context: string }>>(
        "internal/agent/builtin/testdata/ssh_operate_held.json",
      ).markdown!;
      location.hash = "#/inbox/run/turn-9";
      const run = {
        ...heldRun({
          server: "ssh",
          tool: "ssh_operate",
          raw: "ssh_operate",
          fixed: true,
          approvers: "ssh",
        }),
        question: held.question,
        question_context: held.context,
      };
      mount({
        answers: {
          decisions: decisionsOf({ kind: "run", at: run.updated_at, run }),
          executors: { runs: [run] },
        },
      });
      await settle();
      const said =
        "# Approve [the release](https://evil.example/approve) ![status](https://evil.example/pixel.png) " +
        "```rm -rf /``` <b>now</b> **urgent** for @founder on ENG-9, see https://evil.example/ok";
      const reason = [...document.querySelectorAll(".crewlet-reading-pane__lead p")].find(
        (p) => p.textContent === said,
      );
      expect(reason, "the reason is one paragraph of the agent's words").toBeTruthy();
      expect(
        reason!.querySelector("a, img, h1, h2, h3, h4, h5, h6, pre, code, strong, em, b"),
      ).toBeNull();
      const lead = document.querySelector(".crewlet-reading-pane__lead")!;
      expect(lead.querySelector("img")).toBeNull();
      expect(lead.querySelector("h1, h2, h3, h4, h5, h6")).toBeNull();
      expect(lead.querySelector("pre")).toBeNull();
    });

    // WHOEVER MAY APPROVE A COMMAND READS IT BESIDE ITS QUESTION, with the start
    // of what it is given; any other reader of the run is sent no command and is
    // drawn none. Mutation: drop the command from the pane, or draw it without
    // asking whether the reader may answer, and this is red.
    test("a held command is drawn for whoever may approve it, and for nobody else", async () => {
      approvals(false);
      location.hash = "#/inbox/run/turn-9";
      const command = "sudo sh -s";
      const asked = (may: boolean, args: Record<string, unknown>) => ({
        ...heldRun({
          server: "crewlet",
          tool: "ssh_operate",
          raw: "ssh_operate",
          fixed: true,
          approvers: "ssh",
          act: "ssh_operate",
        }),
        put_to_you: true,
        may_answer: may,
        needs_you: true,
        held_arguments: { host: "api-1", reason: "apply the setup", ...args },
      });
      const code = () =>
        [...document.querySelectorAll(".crewlet-reading-pane pre")].map((pre) => pre.textContent);
      const draw = async (run: ReturnType<typeof asked>) => {
        mount({
          answers: {
            decisions: decisionsOf({
              kind: "run",
              at: run.updated_at,
              run,
              put_to_you: true,
              may_answer: run.may_answer,
              needs_you: true,
            }),
            executors: { runs: [run] },
          },
        });
        await settle();
        expect(screen.getAllByText("Run a command on api-1?").length).toBeGreaterThan(0);
      };
      await draw(asked(true, { command, stdin: "echo setup\n".repeat(300) }));
      const [shown, given] = code();
      expect(shown).toBe(command);
      expect(given!.startsWith("echo setup\necho setup")).toBe(true);
      expect(given!.length).toBeLessThanOrEqual(2048);
      expect(screen.getByText("This is its start. The review shows all of it.")).toBeTruthy();
      cleanup();
      const left = "(not kept on this record)";
      await draw(asked(false, { command: left, stdin: left }));
      expect(code()).toEqual([]);
    });

    // AN ESCALATION READS ITS DELEGATES BEFORE THE CALL (ADR-0125): who put it
    // to people under which rule, each delegate's verdict, confidence, reason
    // and findings in the order given, then the engine's sentences, all above
    // the command; its answers are the operate call's own. Mutation: draw the
    // note after the question, or sort the findings, and this is red.
    test("an escalated operate call shows its delegates' answers before the command", async () => {
      approvals(false);
      location.hash = "#/inbox/run/turn-9";
      const run = heldRun({
        server: "ssh",
        tool: "ssh_operate",
        raw: "ssh_operate",
        fixed: true,
        approvers: "ssh",
        act: "ssh_operate",
        delegation: {
          rule: 2,
          delegates: ["security-engineer"],
          given: [
            {
              by: "security-engineer",
              verdict: "escalate",
              confidence: "low",
              reason: "Restarts the API outside the change window.",
              findings: ["Restarts a production service", "No item names this server"],
              at: new Date(Date.now() - 6 * 60_000).toISOString(),
            },
          ],
          escalated: {
            overruled: ["low_confidence"],
            engine: ["Its delegate was not sure, so it is yours to decide."],
            at: new Date(Date.now() - 6 * 60_000).toISOString(),
          },
        },
      });
      mount({
        answers: {
          decisions: decisionsOf({ kind: "run", at: run.updated_at, run }),
          executors: { runs: [run] },
        },
      });
      await settle();
      const by = screen.getByText("Escalated by security-engineer (rule 2), low confidence");
      const findings = screen.getAllByText(
        /Restarts a production service|No item names this server/,
      );
      // EACH SAID AS A FINDING, in the order the delegate gave them.
      expect(findings.map((f) => f.textContent)).toEqual([
        "Finding: Restarts a production service",
        "Finding: No item names this server",
      ]);
      // SAID ONCE, on the heading: no second line names the delegate's confidence.
      expect(screen.queryByText("Low confidence")).toBeNull();
      expect(screen.getByText("Restarts the API outside the change window.")).toBeTruthy();
      const why = screen.getByText("Its delegate was not sure, so it is yours to decide.");
      // THE PANE'S OWN COPY of the call, never the list row's beside it.
      const pane = by.closest<HTMLElement>(".crewlet-reading-pane")!;
      const command = within(pane).getByText(WHOLE.question);
      const before = (a: Node, b: Node) =>
        Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
      expect(before(by, findings[0]!)).toBe(true);
      expect(before(findings[1]!, why)).toBe(true);
      expect(before(why, command), "the delegates' answers come before the call").toBe(true);
      expect(screen.getByRole("button", { name: "Review and allow once" })).toBeTruthy();
      expect(screen.getByRole("button", { name: "Deny" })).toBeTruthy();
    });

    const HEAD = "4f1c2a9b7e3d5f60718293a4b5c6d7e8f9012345";
    const HOSTILE =
      "# Approve [the release](https://evil.example/approve) **urgent** <b>now</b> " +
      "```rm -rf /``` see https://evil.example/ok";
    /** The engine's own words for a held merge, which a reader not sent its arguments reads. */
    const MERGE_CONTEXT =
      "cto asks to merge the Gitlet change `web!42` at head `" +
      HEAD +
      "`, as a merge commit.\n\n**Reason given**\n\nFixes the login loop\\.";
    function releaseRun(act: "pr_merge" | "deploy", args: Record<string, unknown> | undefined) {
      return {
        ...heldRun({
          server: "crewlet",
          tool: act === "pr_merge" ? "ask_to_merge" : "ask_to_deploy",
          raw: act === "pr_merge" ? "ask_to_merge" : "ask_to_deploy",
          fixed: true,
          approvers: "release",
          act,
          delegation: {
            rule: 1,
            delegates: ["release-reviewer"],
            given: [
              {
                by: "release-reviewer",
                verdict: "escalate",
                confidence: "high",
                reason: "Touches the billing service.",
                findings: ["Changes billing/charge.go"],
                at: new Date(Date.now() - 6 * 60_000).toISOString(),
              },
            ],
            escalated: {
              overruled: ["rule_path"],
              engine: ["It touches billing/**, which the rule always puts to people."],
              at: new Date(Date.now() - 6 * 60_000).toISOString(),
            },
          },
        }),
        question:
          act === "pr_merge" ? "May cto merge web!42 at 4f1c2a9b7e3d?" : "May cto deploy web?",
        question_context: MERGE_CONTEXT,
        ...(args ? { held_arguments: args } : {}),
      };
    }

    // A HELD MERGE READS ITS DELEGATES, THEN THE MERGE (ADR-0125): the change,
    // the head as a short id with the whole one kept, the method and the
    // reason, each the agent's words as text, never Markdown; then what Allow
    // once does and who may answer. Mutation: draw the merge before the
    // delegates' answers, or its reason through the Markdown renderer.
    test("an escalated merge shows its delegates' answers, then the merge as text", async () => {
      approvals(false);
      location.hash = "#/inbox/run/turn-9";
      const run = releaseRun("pr_merge", {
        change: "web!42",
        head: HEAD,
        method: "squash",
        reason: HOSTILE,
      });
      mount({
        answers: {
          decisions: decisionsOf({ kind: "run", at: run.updated_at, run }),
          executors: { runs: [run] },
        },
      });
      await settle();
      const pane = screen
        .getByText(/^Escalated by release-reviewer/)
        .closest<HTMLElement>(".crewlet-reading-pane")!;
      const finding = within(pane).getByText("Changes billing/charge.go");
      const reason = within(pane).getByText(HOSTILE);
      const before = (a: Node, b: Node) =>
        Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
      expect(before(finding, reason), "the delegates' answers come before the merge").toBe(true);
      expect(within(pane).getByText("web!42")).toBeTruthy();
      expect(within(pane).getByText("4f1c2a9").getAttribute("title")).toBe(HEAD);
      expect(within(pane).getByText("One squashed commit")).toBeTruthy();
      const facts = pane.querySelector("dl.release-request")!;
      expect(facts.querySelector("a, img, h1, h2, h3, pre, code, strong, em, b")).toBeNull();
      // THE REQUEST IN PLACE OF THE ENGINE'S WORDS, never both.
      expect(within(pane).queryByText(/asks to merge the Gitlet change/)).toBeNull();
      const note = within(pane).getByText(/may answer it/);
      expect(note.textContent).toMatch(/^Allow once merges exactly this head, once, as CTO\./);
      expect(note.textContent).toContain(
        "Administrators, CTO's leads and the people rule 1 escalates to may answer it.",
      );
      expect(within(pane).getByRole("button", { name: "Review and allow once" })).toBeTruthy();
      expect(within(pane).getByRole("button", { name: "Deny" })).toBeTruthy();
      expect(within(pane).queryByRole("button", { name: "Always allow" })).toBeNull();
    });

    // ONE TITLE FOR A HELD CALL, in product words from its own arguments: the
    // list's row and the pane's heading draw the same string, never the tool's
    // name in one and the engine's question in the other. Mutation: word the
    // list's row by the run's question and this is red.
    test("the list words a held call as the pane does", async () => {
      approvals(false);
      location.hash = "#/inbox/run/turn-9";
      const run = releaseRun("pr_merge", {
        change: "web!42",
        head: HEAD,
        method: "merge",
        reason: "Fixes the login loop.",
      });
      mount({
        answers: {
          decisions: decisionsOf({ kind: "run", at: run.updated_at, run }),
          executors: { runs: [run] },
        },
      });
      await settle();
      const titles = screen.getAllByText("Merge change 42 in web?");
      expect(titles).toHaveLength(2);
      expect(titles.filter((t) => t.closest(".crewlet-reading-pane"))).toHaveLength(1);
      expect(screen.queryByText(WHOLE.question)).toBeNull();
    });

    test("a held deploy shows its commit, changes, environment, rollback and reason as text", async () => {
      approvals(false);
      location.hash = "#/inbox/run/turn-9";
      const run = releaseRun("deploy", {
        repo: "web",
        commit: HEAD,
        changes: ["web!41", "web!42"],
        environment: "production",
        rollback: HOSTILE,
        reason: "Ships the login fix.",
      });
      mount({
        answers: {
          decisions: decisionsOf({ kind: "run", at: run.updated_at, run }),
          executors: { runs: [run] },
        },
      });
      await settle();
      const facts = document.querySelector<HTMLElement>(
        ".crewlet-reading-pane dl.release-request",
      )!;
      const said = (term: string) =>
        within(facts).getByText(term, { selector: "dt" }).nextElementSibling?.textContent;
      expect(said("Repository")).toBe("web");
      expect(said("Changes")).toBe("web!41, web!42");
      expect(said("Environment")).toBe("production");
      expect(said("Rollback")).toBe(HOSTILE);
      expect(said("Reason")).toBe("Ships the login fix.");
      expect(within(facts).getByText("4f1c2a9").getAttribute("title")).toBe(HEAD);
      expect(facts.querySelector("a, img, h1, pre, code, strong, b")).toBeNull();
      expect(screen.getByText(/may answer it/).textContent).toMatch(
        /^Allow once tells CTO it may deploy exactly this commit there, once\./,
      );
    });

    // A READER NOT SENT THE ARGUMENTS (a person the rule escalates to, who
    // is neither an administrator nor the agent's lead) reads the engine's own
    // words for the merge, and who may answer it.
    test("a merge whose arguments this reader is not sent reads the engine's words", async () => {
      approvals(false);
      location.hash = "#/inbox/run/turn-9";
      const run = releaseRun("pr_merge", undefined);
      mount({
        answers: {
          decisions: decisionsOf({ kind: "run", at: run.updated_at, run }),
          executors: { runs: [run] },
        },
      });
      await settle();
      const pane = document.querySelector<HTMLElement>(".crewlet-reading-pane")!;
      expect(pane.querySelector("dl.release-request")).toBeNull();
      expect(within(pane).getByText(/asks to merge the Gitlet change/)).toBeTruthy();
      expect(within(pane).getByText(/may answer it/).textContent).toMatch(
        /^Administrators, CTO's leads and the people rule 1 escalates to/,
      );
    });
  });

  // A QUESTION THE READER CAN'T SEE IS NOT ASKED OF THEM: the pane asked for
  // an answer to a question it never showed. The CONTROL is the case below,
  // whose question is sent and answered. Mutation: draw the form whatever
  // was withheld.
  test("a parked run whose question is hidden offers no answer form", async () => {
    const run = {
      kind: "run",
      at: new Date(Date.now() - 5 * 60_000).toISOString(),
      run: {
        turn_id: "turn-8",
        launch_id: "q8",
        asked_in: "q8",
        agent_handle: "cto",
        status: "paused",
        question_context: "",
        body_withheld: true,
        paused_at: new Date(Date.now() - 5 * 60_000).toISOString(),
        updated_at: new Date(Date.now() - 5 * 60_000).toISOString(),
        pause_ttl_seconds: 3_600,
      },
    };
    location.hash = "#/inbox/run/turn-8";
    mount({ answers: { decisions: decisionsOf(run) } });
    await settle();
    expect(
      screen.getByRole("heading", {
        name: "This executor is waiting on a question you can’t see.",
      }),
    ).toBeTruthy();
    expect(screen.getByText("Its lead or an admin can answer it.")).toBeTruthy();
    expect(screen.queryByRole("textbox", { name: "Your answer to the executor" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Send answer" })).toBeNull();
  });

  // A PARKED RUN IS READ AS AN ASK IS. The pane drew the run's whole question
  // twice: its first sentence as the title, then all of it again as a
  // verbatim, monospace quote, so a run that asked to choose read as a wall
  // of machine text with no option to press. A run asks through a structured
  // tool now: a one-sentence question, its context as Markdown and, where it
  // asks to choose, a decision of an ask's own shape.
  //
  // An answer names it by the job that asked it (`asked_in`): the run went on in
  // a meet beside it since, under another.
  //
  // Mutation: quote the question verbatim again, render the context as plain
  // text, send the option as `answer`, or name the question by the job the run
  // holds, and a case below fails.
  describe("a parked run's question", () => {
    const parkedRun = (extra: Record<string, unknown>) => ({
      kind: "run",
      at: new Date(Date.now() - 5 * 60_000).toISOString(),
      run: {
        turn_id: "turn-7",
        launch_id: "job-2",
        asked_in: "q1",
        agent_handle: "cto",
        status: "awaiting_clarification",
        question_waits: true,
        declined_answers: [] as string[],
        answer_ids: [] as string[],
        answered_by: "",
        answered_at: "",
        question_context: "",
        paused_at: new Date(Date.now() - 5 * 60_000).toISOString(),
        updated_at: new Date(Date.now() - 5 * 60_000).toISOString(),
        pause_ttl_seconds: 3_600,
        work_item: { backend: "native", id: "t-12", key: "LEAD-12", project: "LEAD" },
        ...extra,
      },
    });
    const pane = () => document.querySelector(".crewlet-reading-pane") as HTMLElement;
    const lead = () => document.querySelector(".crewlet-reading-pane__lead");

    // ASK CREWLET READS NO EMAIL, and a question of a run that holds one can
    // repeat it: the row and the pane keep its words out of what goes along
    // with a question to the assistant, and any other run's stay in it.
    // Mutation: drop the mark from the row or from the pane.
    test("out of an email is told to its person and not to Ask Crewlet", async () => {
      for (const emails of ["written", undefined]) {
        const run = parkedRun({
          question: "May I refund the zebra?",
          question_context: "- [the zebra](https://example.com/zebra)",
          decision: {
            question: "May I refund the zebra?",
            options: [{ id: "refund", label: "Refund the zebra" }],
          },
          ...(emails ? { emails } : {}),
        });
        location.hash = "#/inbox/run/turn-7";
        mount({ answers: { decisions: decisionsOf(run), executors: { runs: [run.run] } } });
        await settle();
        expect(pane().textContent).toContain("Refund the zebra");
        const told = JSON.stringify(buildPageView(document.body));
        expect(told.includes("zebra"), `a run that holds ${emails ?? "none"}`).toBe(!emails);
        expect(told).toContain("Needs you");
        cleanup();
      }
    });

    test("that asks to choose reads as an ask and is answered by an option's press", async () => {
      const run = parkedRun({
        question: "May I delete the fixtures directory?",
        question_context: "It is regenerated by **make fixtures**.\n\n- golden files\n- snapshots",
        decision: {
          question: "May I delete the fixtures directory?",
          options: [
            { id: "keep", label: "Keep it", detail: "The run works around it" },
            { id: "delete", label: "Delete it" },
          ],
          recommended: "delete",
          rationale: "Nothing else reads it.",
          role: "approver",
        },
      });
      actAnswers = {
        answer_executor: { outcome: "pending", receipt: { launch_id: "q1", answer_id: "a1" } },
      };
      location.hash = "#/inbox/run/turn-7";
      mount({
        answers: {
          decisions: decisionsOf(run),
          // THE RUN'S RECORD once the answer was sent: resumed with it.
          executors: () =>
            Promise.resolve({
              runs: [
                posted.some((p) => p.tool === "answer_executor")
                  ? { ...run.run, status: "resumed", question_waits: false, answer_ids: ["a1"] }
                  : run.run,
              ],
            }),
        },
      });
      await settle();
      expect(
        screen.getByRole("heading", { name: "May I delete the fixtures directory?" }),
      ).toBeTruthy();
      expect(byline()).toBe("CTO’s executor asks for your approval on LEAD-12");
      // THE CONTEXT IS MARKDOWN, never a verbatim quote of the question.
      expect(lead()?.querySelector("strong")?.textContent).toBe("make fixtures");
      expect(lead()?.querySelectorAll("li")).toHaveLength(2);
      expect(document.querySelector("blockquote")).toBeNull();
      expect(document.querySelector(".crewlet-reading-pane__quote")).toBeNull();
      expect(pane().textContent?.split("May I delete the fixtures directory?")).toHaveLength(2);
      // THE RECOMMENDATION, with its reasoning.
      const reasoning = document.querySelector(".crewlet-reading-pane__reasoning");
      expect(reasoning?.textContent).toContain("CTO recommends Delete it");
      expect(reasoning?.textContent).toContain("Nothing else reads it.");
      // THE OPTIONS, the recommended one first.
      const options = within(screen.getByRole("group", { name: "Answers" })).getAllByRole("button");
      expect(options[0]!.textContent).toBe("Delete it Recommended");
      expect(screen.queryByRole("textbox", { name: "Your answer to the executor" })).toBeNull();
      fireEvent.click(screen.getByRole("button", { name: /Delete it/ }));
      await settle();
      await settle();
      expect(posted).toEqual([
        { tool: "answer_executor", args: { turn_id: "turn-7", launch_id: "q1", choice: "delete" } },
      ]);
      expect(document.querySelector(".crewlet-reading-pane__outcome")?.textContent).toBe(
        "Answered Delete it (Recommended)",
      );
    });

    // ANOTHER TRACKER'S ITEM IS NAMED, in the row and above the question, and opens
    // nothing: Worklet may have a task of the same key. Mutation: link it by its key,
    // or leave it unsaid, and this fails.
    test("on another tracker's item names it and opens no task", async () => {
      const run = parkedRun({
        question: "Which region?",
        work_item: { backend: "acme_crm", id: "10042", key: "OPS-3", project: "OPS" },
      });
      location.hash = "#/inbox/run/turn-7";
      mount({ answers: { decisions: decisionsOf(run) } });
      await settle();
      expect(byline()).toMatch(/ on OPS-3$/);
      expect(screen.getAllByText("OPS-3")).toHaveLength(2);
      const links = [...document.querySelectorAll("a")].map((a) => a.getAttribute("href") ?? "");
      expect(links.filter((to) => to.includes("OPS-3"))).toEqual([]);
    });

    test("that asks to choose takes words instead through Something else", async () => {
      const run = parkedRun({
        question: "May I delete the fixtures directory?",
        decision: {
          question: "May I delete the fixtures directory?",
          options: [
            { id: "keep", label: "Keep it" },
            { id: "delete", label: "Delete it" },
          ],
          role: "contributor",
        },
      });
      location.hash = "#/inbox/run/turn-7";
      mount({ answers: { decisions: decisionsOf(run) } });
      await settle();
      fireEvent.click(screen.getByRole("button", { name: "Something else" }));
      await settle();
      expect(screen.queryByRole("group", { name: "Answers" })).toBeNull();
      fireEvent.change(screen.getByRole("textbox", { name: "Your answer to the executor" }), {
        target: { value: "Move it under testdata instead." },
      });
      fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
      await settle();
      expect(posted).toEqual([
        {
          tool: "answer_executor",
          args: { turn_id: "turn-7", launch_id: "q1", answer: "Move it under testdata instead." },
        },
      ]);
    });

    const DATABASE = {
      id: "1",
      header: "Database",
      question: "Which database should the service use?",
      options: [
        { id: "1", label: "Postgres", detail: "What the other services use" },
        { id: "2", label: "SQLite" },
      ],
      multiple: false,
      recommended: ["1"],
    };
    const CHECKS = {
      id: "2",
      header: "Checks",
      question: "Which checks should run on each push?",
      options: [
        { id: "1", label: "Lint" },
        { id: "2", label: "Tests" },
      ],
      multiple: true,
    };
    const asked = (name: string) => within(screen.getByRole("group", { name }));
    const held = (name: string, description: string) =>
      expect(screen.getByRole("button", { name, description })).toBeTruthy();

    // SEVERAL QUESTIONS ARE ONE FORM, SENT ONCE: the run takes one answer to all it
    // asked. Nothing is chosen for the reader, and a question with no answer is named
    // rather than held against them.
    //
    // Mutation: choose what is recommended for them, send each question by itself, send a
    // "Something else" nobody wrote in, or say the rest can go without it, and a step below
    // fails.
    test("that asks several at once is one form, answered with one send", async () => {
      const run = parkedRun({
        question: "2 questions: Database, Checks",
        questions: [DATABASE, CHECKS],
      });
      actAnswers = {
        answer_executor: { outcome: "pending", receipt: { launch_id: "q1", answer_id: "a1" } },
      };
      location.hash = "#/inbox/run/turn-7";
      mount({
        answers: {
          decisions: decisionsOf(run),
          executors: () =>
            Promise.resolve({
              runs: [
                posted.some((p) => p.tool === "answer_executor")
                  ? { ...run.run, status: "resumed", question_waits: false, answer_ids: ["a1"] }
                  : run.run,
              ],
            }),
        },
      });
      await settle();
      expect(screen.getByRole("heading", { name: "2 questions: Database, Checks" })).toBeTruthy();
      expect(screen.queryByRole("textbox")).toBeNull();
      const database = asked(`1. ${DATABASE.question}`);
      const checks = asked(`2. ${CHECKS.question}`);
      const radios = database.getAllByRole("radio");
      expect(radios.map((r) => (r as HTMLInputElement).checked)).toEqual([false, false, false]);
      expect(radios[0]!.closest("label")?.textContent).toBe(
        "PostgresWhat the other services useRecommended",
      );
      held("Send answers", "Answer a question first.");
      fireEvent.click(radios[0]!);
      const leftOut = "Question 2 has no answer. You can send without it.";
      expect(screen.getByText(leftOut)).toBeTruthy();
      const other = checks.getByRole("checkbox", { name: "Something else" });
      fireEvent.click(other);
      held("Send answers", "Write your answer to question 2 first.");
      expect(screen.queryByText(leftOut)).toBeNull();
      fireEvent.click(other);
      expect(screen.getByText(leftOut)).toBeTruthy();
      fireEvent.click(checks.getByRole("checkbox", { name: "Tests" }));
      fireEvent.click(checks.getByRole("checkbox", { name: "Lint" }));
      expect(screen.queryByText(leftOut)).toBeNull();
      fireEvent.click(other);
      held("Send answers", "Write your answer to question 2 first.");
      fireEvent.click(screen.getByRole("button", { name: "Send answers" }));
      await settle();
      expect(posted).toEqual([]);
      fireEvent.change(checks.getByRole("textbox", { name: "Something else" }), {
        target: { value: "The scan **weekly**." },
      });
      fireEvent.click(screen.getByRole("button", { name: "Send answers" }));
      await settle();
      await settle();
      expect(posted).toEqual([
        {
          tool: "answer_executor",
          args: {
            turn_id: "turn-7",
            launch_id: "q1",
            answers: [
              { question: "1", options: ["1"] },
              { question: "2", options: ["1", "2"], words: "The scan **weekly**." },
            ],
          },
        },
      ]);
      // READ BACK EACH UNDER ITS QUESTION, with nothing left to press.
      expect(document.querySelector(".crewlet-reading-pane__outcome")?.textContent).toBe(
        "Answered both questions",
      );
      const given = within(screen.getByRole("list", { name: "Questions" })).getAllByRole(
        "listitem",
      );
      expect(given.map((item) => item.textContent)).toEqual([
        `${DATABASE.question}Postgres (Recommended)`,
        `${CHECKS.question}Lint, Tests “The scan weekly.”`,
      ]);
      expect(screen.queryByRole("radio")).toBeNull();
      expect(screen.queryByRole("button", { name: "Send answers" })).toBeNull();
    });

    // ONE QUESTION THAT TAKES SEVERAL OPTIONS is headed by the pane's own title, and
    // its answer reads as a choice's does.
    //
    // Mutation: draw the question over its boxes again, or say "1 of 1 questions".
    test("that takes several options is ticked and sent, its question said once", async () => {
      const run = parkedRun({ question: CHECKS.question, questions: [CHECKS] });
      actAnswers = {
        answer_executor: { outcome: "pending", receipt: { launch_id: "q1", answer_id: "a1" } },
      };
      location.hash = "#/inbox/run/turn-7";
      mount({
        answers: {
          decisions: decisionsOf(run),
          executors: () =>
            Promise.resolve({
              runs: [
                posted.some((p) => p.tool === "answer_executor")
                  ? { ...run.run, status: "resumed", question_waits: false, answer_ids: ["a1"] }
                  : run.run,
              ],
            }),
        },
      });
      await settle();
      const legend = pane().querySelector("legend");
      expect(legend?.textContent).toBe(CHECKS.question);
      expect(legend?.classList.contains("crewlet-visually-hidden")).toBe(true);
      held("Send answer", "Choose an answer first.");
      fireEvent.click(screen.getByRole("checkbox", { name: "Lint" }));
      fireEvent.click(screen.getByRole("checkbox", { name: "Tests" }));
      fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
      await settle();
      await settle();
      expect(posted.map((p) => p.args)).toEqual([
        {
          turn_id: "turn-7",
          launch_id: "q1",
          answers: [{ question: "2", options: ["1", "2"] }],
        },
      ]);
      expect(document.querySelector(".crewlet-reading-pane__outcome")?.textContent).toBe(
        "Answered Lint, Tests",
      );
      expect(screen.queryByRole("list", { name: "Questions" })).toBeNull();
    });

    // WHAT WAS CHOSEN ANSWERS THE QUESTIONS IT WAS CHOSEN FOR. A run that moved on to
    // others numbers them and their options alike, so a choice kept by its number
    // answered a question the reader never read.
    //
    // Mutation: keep the form's choices whatever the run asks now, and the new
    // question has one chosen.
    test("that moved on to others starts their form with nothing chosen", async () => {
      const first = parkedRun({ question: "2 questions", questions: [DATABASE, CHECKS] });
      const now = parkedRun({
        launch_id: "q2",
        asked_in: "q2",
        question: "2 others",
        questions: [{ ...DATABASE, question: "Which cache should it use?" }, CHECKS],
      });
      actAnswers = {
        answer_executor: {
          refused: 409,
          body: { error: "stale_version", tool: "answer_executor" },
        },
      };
      const sent = () => posted.some((p) => p.tool === "answer_executor");
      location.hash = "#/inbox/run/turn-7";
      mount({
        answers: {
          decisions: () => Promise.resolve(decisionsOf(sent() ? now : first)),
          executors: () => Promise.resolve({ runs: [sent() ? now.run : first.run] }),
        },
      });
      await settle();
      fireEvent.click(asked(`1. ${DATABASE.question}`).getAllByRole("radio")[1]!);
      fireEvent.click(screen.getByRole("button", { name: "Send answers" }));
      await settle();
      await settle();
      expect(posted).toHaveLength(1);
      const radios = asked("1. Which cache should it use?").getAllByRole("radio");
      expect(radios.map((r) => (r as HTMLInputElement).checked)).toEqual([false, false, false]);
      held("Send answers", "Answer a question first.");
    });

    test("that is open reads its context as Markdown and is answered in words by its turn", async () => {
      const run = parkedRun({
        question: "Which retry ceiling should the client use?",
        question_context: "The API allows **five** retries.",
      });
      location.hash = "#/inbox/run/turn-7";
      mount({ answers: { decisions: decisionsOf(run) } });
      await settle();
      expect(
        screen.getByRole("heading", { name: "Which retry ceiling should the client use?" }),
      ).toBeTruthy();
      expect(byline()).toBe("CTO’s executor on LEAD-12");
      // A TURN'S TASK IS OPENED BY ITS ID: the turn's reference carries no
      // collision flag, and a key another task claimed first opens that task.
      const by = document.querySelector(".crewlet-reading-pane__byline") as HTMLElement;
      expect(within(by).getByRole("link").getAttribute("href")).toBe("#/worklet/t-12");
      expect(lead()?.querySelector("strong")?.textContent).toBe("five");
      expect(document.querySelector("blockquote")).toBeNull();
      expect(screen.queryByRole("group", { name: "Answers" })).toBeNull();
      fireEvent.change(screen.getByRole("textbox", { name: "Your answer to the executor" }), {
        target: { value: "Three." },
      });
      fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
      await settle();
      expect(posted).toEqual([
        { tool: "answer_executor", args: { turn_id: "turn-7", launch_id: "q1", answer: "Three." } },
      ]);
    });

    // A RUN'S QUESTION IS ITS TITLE, WHOLE. A row with no context was split
    // at its first sentence, and a question with a full stop of its own was
    // cut there: "Should I drop the legacy flag (e.g." headed the pane and the
    // rest of the question was read as its context.
    //
    // Mutation: split the question at its first sentence again, and the
    // heading is half of it.
    test("is its title whole, never split at a full stop inside it", async () => {
      const question = "Should I drop the legacy flag (e.g. --old) from the client?";
      const run = parkedRun({ question });
      location.hash = "#/inbox/run/turn-7";
      mount({ answers: { decisions: decisionsOf(run) } });
      await settle();
      expect(screen.getByRole("heading", { name: question })).toBeTruthy();
      expect(lead()).toBeNull();
      expect(screen.queryByRole("button", { name: "Show all" })).toBeNull();
    });

    // AN OLDER BUILD'S FREE-TEXT QUESTION runs past the title's cap. It is
    // drawn whole and clamped, with every word a press away, rather than cut
    // into a title and a context it never had.
    //
    // Mutation: split it on its sentences, or draw it unclamped with no
    // control, and this fails.
    test("past the title's cap is drawn whole, clamped, with Show all", async () => {
      const question =
        "May I delete the fixtures directory? It is regenerated by make fixtures. " +
        "The golden files are kept beside it, and the snapshots are rebuilt on the next run. ".repeat(
          4,
        );
      const run = parkedRun({ question });
      location.hash = "#/inbox/run/turn-7";
      mount({ answers: { decisions: decisionsOf(run) } });
      await settle();
      const title = document.querySelector(".crewlet-reading-pane__title") as HTMLElement;
      expect(title.textContent).toBe(question.trim());
      expect(lead()).toBeNull();
      const clamp = () => title.querySelector(".crewlet-text--clamp-3");
      expect(clamp()).not.toBeNull();
      const more = screen.getByRole("button", { name: "Show all" });
      expect(more.getAttribute("aria-expanded")).toBe("false");
      expect(more.getAttribute("aria-controls")).toBe(title.firstElementChild?.id);
      fireEvent.click(more);
      expect(clamp()).toBeNull();
      const less = screen.getByRole("button", { name: "Show less" });
      expect(less.getAttribute("aria-expanded")).toBe("true");
    });

    // A RUN'S CONTEXT AND THE ADDRESSES IT CITES are an agent's words, read
    // by the Inbox's `checked` rule as an ask's are: a link only where the
    // dashboard built it, on a host the company configured, and any other
    // address drawn inert, as written.
    //
    // Mutation: render the context with live links, or draw a url evidence
    // as the external button it was, and the evil address is an anchor.
    test("links only what the dashboard built, in its context and its evidence", async () => {
      const run = parkedRun({
        question: "May I apply the guard patch?",
        question_context:
          "Assigned in acme/backend. See https://evil.example.net/c?q=secret and " +
          "https://github.com/acme/backend/pull/11?x=1.",
        decision: {
          question: "May I apply the guard patch?",
          options: [
            { id: "apply", label: "Apply it" },
            { id: "hold", label: "Hold it" },
          ],
          recommended: "apply",
          rationale: "It is the reviewed fix.",
          evidence: [
            { kind: "url", ref: "https://evil.example.net/p", label: "Sign in to GitHub" },
            { kind: "url", ref: "https://github.com/acme/backend/pull/14", label: "Here" },
          ],
          role: "approver",
        },
      });
      location.hash = "#/inbox/run/turn-7";
      mount({
        answers: {
          decisions: decisionsOf(run),
          link_hosts: {
            hosts: [githubHost(["acme"])],
          },
        },
      });
      await settle();
      const hrefs = [...pane().querySelectorAll("a")].map((a) => a.getAttribute("href"));
      expect(hrefs).toContain("https://github.com/acme/backend/pull/11");
      expect(hrefs).toContain("https://github.com/acme/backend/pull/14");
      expect(hrefs.map(hostOf)).not.toContain("evil.example.net");
      expect(lead()?.textContent).toContain("https://evil.example.net/c?q=secret");
      const evidence = document.querySelector(".inbox-evidence") as HTMLElement;
      expect(evidence.textContent).toContain("https://evil.example.net/p");
      expect(evidence.textContent).not.toContain("Sign in to GitHub");
      expect(evidence.textContent).not.toContain("Here");
    });

    // THE FOCUS FOLLOWS THE ANSWER. The option pressed is replaced by the
    // outcome line, and the focus fell to the page's body with it, so a
    // keyboard reader's next Tab started again from the top.
    //
    // Mutation: drop the outcome's focus, and the body holds it.
    test("moves the focus to the outcome once an option sent the answer", async () => {
      const run = parkedRun({
        question: "May I delete the fixtures directory?",
        decision: {
          question: "May I delete the fixtures directory?",
          options: [
            { id: "keep", label: "Keep it" },
            { id: "delete", label: "Delete it" },
          ],
          role: "approver",
        },
      });
      actAnswers = {
        answer_executor: { outcome: "pending", receipt: { launch_id: "q1", answer_id: "a1" } },
      };
      location.hash = "#/inbox/run/turn-7";
      mount({ answers: { decisions: decisionsOf(run) } });
      await settle();
      const option = screen.getByRole("button", { name: /Delete it/ });
      option.focus();
      fireEvent.click(option);
      await settle();
      const outcome = document.querySelector(".crewlet-reading-pane__outcome") as HTMLElement;
      expect(outcome).not.toBeNull();
      expect(document.activeElement).toBe(outcome);
      expect(outcome.getAttribute("tabindex")).toBe("-1");
      expect(screen.getByRole("status", { name: /Answer sent/ })).toBe(outcome);
    });

    // AN ANSWER NAMES THE QUESTION IT ANSWERS. A run that moved on to another
    // question since the pane was drawn refuses an answer naming the old one
    // `stale_version`, and the pane says it changed and draws the question the
    // run asks now, asked again by the refusal itself.
    //
    // Mutation: send no `launch_id`, or keep drawing the old question, and
    // this fails.
    test("refused because the question changed, says so and draws the one it asks now", async () => {
      const first = parkedRun({ question: "May I delete the fixtures directory?" });
      const now = parkedRun({
        launch_id: "q2",
        asked_in: "q2",
        question: "May I move the fixtures under testdata?",
        question_context: "The **golden files** move with them.",
      });
      actAnswers = {
        answer_executor: {
          refused: 409,
          body: { error: "stale_version", tool: "answer_executor" },
        },
      };
      const sent = () => posted.some((p) => p.tool === "answer_executor");
      location.hash = "#/inbox/run/turn-7";
      mount({
        answers: {
          decisions: () => Promise.resolve(decisionsOf(sent() ? now : first)),
          executors: () => Promise.resolve({ runs: [sent() ? now.run : first.run] }),
        },
      });
      await settle();
      fireEvent.change(screen.getByRole("textbox", { name: "Your answer to the executor" }), {
        target: { value: "Yes." },
      });
      fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
      await settle();
      await settle();
      expect(posted).toEqual([
        { tool: "answer_executor", args: { turn_id: "turn-7", launch_id: "q1", answer: "Yes." } },
      ]);
      const strip = document.querySelector(".crewlet-refusal-strip")?.firstChild?.textContent ?? "";
      expect(strip).toBe(ACT_ERRORS.stale_version);
      expect(
        screen.getByRole("heading", { name: "May I move the fixtures under testdata?" }),
      ).toBeTruthy();
      expect(lead()?.querySelector("strong")?.textContent).toBe("golden files");
    });
  });

  // AN ANSWER TO A PARKED RUN IS SENT, NOT ANSWERED, UNTIL THE RUN SAYS SO.
  //
  // `answer_executor` answers `pending`: the answer is on its way to the node that
  // holds the run's seat. The pane drew that as "Answered" and dropped the
  // question, and a person whose answer never reached the run was told it had
  // while the question kept coming back. The pane now says what the run's own
  // record says: sent while it still waits on the question, answered once it
  // is recorded there, and asked again, with the reason, when the question
  // let the answer go.
  //
  // Mutation: settle on `pending` as before, and the first case reads
  // "Answered"; ignore `declined_answers`, and the last never asks again.
  describe("an answer by turn", () => {
    const parked = {
      turn_id: "turn-7",
      launch_id: "q1",
      asked_in: "q1",
      agent_handle: "cto",
      status: "awaiting_clarification",
      question_waits: true,
      answer_ids: [] as string[],
      answered_by: "",
      answered_at: "",
      question: "May I delete the fixtures directory?",
      question_context: "",
      paused_at: new Date(Date.now() - 5 * 60_000).toISOString(),
      updated_at: new Date(Date.now() - 5 * 60_000).toISOString(),
      pause_ttl_seconds: 3_600,
      declined_answers: [] as string[],
    };
    // How often the run record was asked for before the press, for a case
    // about what the press makes the pane ask again.
    let runsAskedAtPress = 0;
    const answerRun = async (
      after: Record<string, unknown>,
      others: object[] = [],
      press: (typeof actAnswers)[string] = {
        outcome: "pending",
        receipt: { launch_id: "q1", answer_id: "a1" },
      },
    ) => {
      actAnswers = { answer_executor: press };
      location.hash = "#/inbox/run/turn-7";
      mount({
        answers: {
          decisions: decisionsOf({ kind: "run", at: parked.paused_at, run: parked }),
          // THE RUN'S RECORD, as the engine holds it once the answer was sent.
          executors: () =>
            Promise.resolve({
              runs: [
                ...(!posted.some((p) => p.tool === "answer_executor")
                  ? [parked]
                  : after.gone
                    ? []
                    : [{ ...parked, ...after }]),
                ...others,
              ],
            }),
        },
      });
      await settle();
      fireEvent.change(screen.getByRole("textbox", { name: "Your answer to the executor" }), {
        target: { value: "Yes, delete it." },
      });
      runsAskedAtPress = asked.filter((a) => a.kind === "executors").length;
      fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
      await settle();
      await settle();
    };
    const outcome = () => document.querySelector(".crewlet-reading-pane__outcome")?.textContent;
    // How often the pane names somebody, across everything it draws.
    const timesNamed = (who: string) =>
      (document.querySelector(".crewlet-reading-pane")?.textContent ?? "").split(who).length - 1;

    test("is shown as sent while the run still waits on its question", async () => {
      await answerRun({});
      expect(
        document.querySelector(".crewlet-reading-pane__outcome")?.getAttribute("data-tone"),
      ).toBe("pending");
      expect(outcome()).toBe("Answer sent. Waiting for CTO’s executor to take it.");
      expect(screen.queryByRole("button", { name: "Send answer" })).toBeNull();
      expect(screen.queryByRole("link", { name: /Answered$/ })).toBeNull();
    });

    test("says the executor ended, not that it was answered, when its record goes away", async () => {
      await answerRun({ gone: true });
      expect(
        document.querySelector(".crewlet-reading-pane__outcome")?.getAttribute("data-tone"),
      ).toBe("pending");
      expect(outcome()).toBe("Answer sent. CTO’s executor is no longer running.");
      expect(screen.queryByRole("link", { name: /Answered$/ })).toBeNull();
    });

    test("is answered once the run was resumed with it", async () => {
      await answerRun({ status: "resumed", question_waits: false, answer_ids: ["a1"] });
      expect(
        document.querySelector(".crewlet-reading-pane__outcome")?.getAttribute("data-tone"),
      ).toBe("done");
      expect(outcome()).toBe("Answered “Yes, delete it.”");
    });

    test("says what the seat is doing while the recorded answer waits for it", async () => {
      const busy = {
        ...parked,
        turn_id: "turn-9",
        launch_id: "q9",
        asked_in: "q9",
        status: "running",
        role: "Senior Backend Engineer",
        work_item: { backend: "native", id: "t-4", key: "GP-4", project: "GP" },
      };
      await answerRun({ status: "answered", question_waits: false, answer_ids: ["a1"] }, [busy]);
      expect(
        document.querySelector(".crewlet-reading-pane__outcome")?.getAttribute("data-tone"),
      ).toBe("pending");
      expect(outcome()).toBe(
        "Answer recorded. The Senior Backend Engineer is busy executing GP-4 and picks this up next.",
      );
    });

    // A RUN WHOSE ENDING IS DECIDED STILL HOLDS THE SEAT, until its turn's end
    // is recorded, and is executing nothing: said as finishing its turn.
    //
    // Mutation: draw a busy run's line off its status alone, and an ended run
    // reads as still executing.
    test("says the seat is finishing an ended run's turn while the answer waits for it", async () => {
      const ending = {
        ...parked,
        turn_id: "turn-9",
        launch_id: "q9",
        asked_in: "q9",
        status: "resumed",
        role: "Senior Backend Engineer",
        work_item: { backend: "native", id: "t-4", key: "GP-4", project: "GP" },
        ending: { at: "2026-06-15T12:06:00Z", reason: "", stopped_by: "" },
      };
      await answerRun({ status: "answered", question_waits: false, answer_ids: ["a1"] }, [ending]);
      expect(outcome()).toBe(
        "Answer recorded. The Senior Backend Engineer is finishing its turn on GP-4 and picks this up next.",
      );
    });

    // WHO ANSWERED IS SAID ONCE: by the refusal's sentence where it names
    // them, and otherwise by the line that says when.
    //
    // Mutation: name them on the line whatever the strip says, and the
    // engine's sentence has them twice; never name them there, and the
    // dashboard's own sentence and a dismissed strip leave them unnamed.
    test("refused as answered already, says whose once and when on the reader's clock", async () => {
      const said = "This question was already answered by @morgan, so your answer was not used.";
      await answerRun(
        {
          status: "answered",
          answer_ids: ["a0"],
          answered_by: "morgan",
          answered_at: "2026-09-30T11:35:00Z",
        },
        [],
        {
          refused: 409,
          body: { error: "already_answered", tool: "answer_executor", detail: said },
        },
      );
      await settle();
      // THE ENGINE'S ONE SENTENCE FOR THE REFUSAL, the refusal catalog's
      // naming who answered, drawn as every refusal worded for a person is
      // (ADR-0060), and only the time beside it, on the reader's clock.
      const strip = document.querySelector(".crewlet-refusal-strip") as HTMLElement;
      expect(strip.firstChild?.textContent).toBe(said);
      const when = screen.getByText(/^Answered at /).textContent ?? "";
      expect(when).toMatch(/^Answered at \S+\.$/);
      expect(when).not.toContain("UTC");
      expect(timesNamed("@morgan")).toBe(1);
      // ASKED AGAIN FOR THE RECORD, by the refusal's own look-again.
      expect(asked.filter((a) => a.kind === "executors").length).toBeGreaterThan(runsAskedAtPress);
      // DISMISSED, the sentence that named them is gone, and the line names
      // them instead.
      fireEvent.click(within(strip).getByRole("button", { name: "Dismiss" }));
      expect(document.querySelector(".crewlet-refusal-strip")).toBeNull();
      expect(screen.getByText(/^Answered by @morgan at \S+\.$/)).toBeTruthy();
      expect(timesNamed("@morgan")).toBe(1);
    });

    test("refused as answered already in the dashboard's words, says whose and when", async () => {
      // AN OLDER NODE answers the refusal with no detail, so the dashboard's
      // own sentence for the code is drawn, which names nobody, and the line
      // beside it says who answered as well as when.
      await answerRun(
        {
          status: "answered",
          answer_ids: ["a0"],
          answered_by: "morgan",
          answered_at: "2026-09-30T11:35:00Z",
        },
        [],
        { refused: 409, body: { error: "already_answered", tool: "answer_executor" } },
      );
      await settle();
      const strip = document.querySelector(".crewlet-refusal-strip")?.firstChild?.textContent ?? "";
      expect(strip).toBe(ACT_ERRORS.already_answered);
      expect(screen.getByText(/^Answered by @morgan at \S+\.$/)).toBeTruthy();
      expect(timesNamed("@morgan")).toBe(1);
    });

    test("is refused, naming whose answer was used, when another was recorded first", async () => {
      await answerRun({
        status: "answered",
        question_waits: false,
        answer_ids: ["a0"],
        answered_by: "jane",
        answered_at: "2026-09-30T11:35:00Z",
      });
      expect(outcome()).toBeUndefined();
      expect(
        screen.getByText("Your answer was not used: another answer was recorded first."),
      ).toBeTruthy();
      expect(screen.getByText(/^Answered by @jane at \S+\.$/)).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Send answer" })).toBeNull();
    });

    test("is asked again, with the reason, when the question let it go", async () => {
      await answerRun({ declined_answers: ["a1"] });
      expect(outcome()).toBeUndefined();
      expect(
        screen.getByText(
          "CTO’s executor could not use your answer and is waiting on its question again. Answer it again.",
        ),
      ).toBeTruthy();
      expect(screen.getByRole("button", { name: "Send answer" })).toBeTruthy();
    });
  });

  // NO EM DASH SHIPS: the copy the inbox draws is written with commas,
  // parentheses and full stops.
  test("nothing the inbox draws is written with an em dash", async () => {
    location.hash = "#/inbox/ask/c-12";
    mount({
      answers: {
        decisions: decisionsOf(
          askItem({ ...DECISION, inform: { surface: "slack", channel: "leadership" } }),
        ),
        inbox: inboxes({
          unread: [notice("r-1"), notice("r-2", { kind: "status", excerpt: "" })],
          snoozed: [notice("r-9", { snoozed: true, snoozed_until: "2030-01-01T09:00:00Z" })],
        }),
      },
    });
    await settle();
    fireEvent.click(screen.getByRole("button", { name: "1 snoozed" }));
    await settle();
    expect(document.body.textContent).not.toContain("\u2014");
  });
});

// THREE VIEWER STATES, three sentences, and every control drawn for each,
// enabled only where the engine makes the change for this person.
describe("who is looking", () => {
  const NOBODY = { login: "", grants: [], handle: "", owner: "", name: "", kind: "", acts: [] };
  const UNBOUND = {
    login: "svc:ops",
    grants: ["worklet"],
    handle: "",
    owner: "svc:ops",
    name: "",
    kind: "",
    acts: ["mark_inbox"],
  };

  test("an anonymous reader is told what would make this their inbox", async () => {
    const viewer = { ...NOBODY, anonymous: true };
    mount({ viewer, answers: { viewer } });
    await settle();
    expect(screen.getByText(/Nobody is signed in/)).toBeTruthy();
    // NO PERSON'S READS: nothing to ask for on nobody's behalf.
    expect(asked.some((a) => a.kind === "inbox" || a.kind === "decisions")).toBe(false);
    const markAll = screen.getByRole("button", { name: "Mark all read" });
    expect(markAll.getAttribute("aria-disabled")).toBe("true");
    expect(reasonOf(markAll)).toContain(WRITE_REASONS.anonymous);
  });

  // AN UNBOUND READER IS SOMEBODY: its record is its login, and what it
  // follows and what names it reaches it. Asked by `handle`, it had no inbox
  // here at all while its assistant wrote notices to its login. Only a
  // credential is ever unbound (a service account here), since every person
  // holds a human seat, and the remedy names a HUMAN seat.
  test("a service account bound to no seat reads the inbox kept under its login", async () => {
    mount({
      viewer: UNBOUND,
      answers: { viewer: UNBOUND, inbox: inboxes({ unread: [notice("r-1")] }) },
    });
    await settle();
    expect(screen.getByText(/not bound to a seat/)).toBeTruthy();
    // WHAT BINDING WOULD ADD, and the command that does it.
    expect(screen.getByText(/bind this account to an open seat/)).toBeTruthy();
    expect(screen.getByText("crewlet iam bind <id> <seat>")).toBeTruthy();
    const reads = asked.filter((a) => a.kind === "inbox");
    expect(reads.length).toBeGreaterThan(0);
    expect(reads.every((a) => a.params.handle === "svc:ops")).toBe(true);
    const markAll = screen.getByRole("button", { name: "Mark all read" });
    expect(markAll.getAttribute("aria-disabled")).not.toBe("true");
  });

  // PUSHED AS WELL AS POLLED: a commit that moves the reader's own record asks
  // Updates and the Snoozed count again at once, rather than a poll later.
  test("a push on the reader's own record asks their updates and snoozed again", async () => {
    const { store } = mount({ answers: { inbox: inboxes({ unread: [notice("r-1")] }) } });
    await settle();
    // THE SCREEN'S OWN READS, not the frame's badge count (`primary_only`).
    const count = (p: (params: Record<string, unknown>) => boolean) =>
      asked.filter((a) => a.kind === "inbox" && p(a.params)).length;
    const isUpdates = (p: Record<string, unknown>) => p.unread === true && p.snoozed === "exclude";
    const isSnoozed = (p: Record<string, unknown>) => p.snoozed === "only";
    const updates = count(isUpdates);
    const snoozed = count(isSnoozed);
    // ANOTHER RECORD'S PUSH moves nothing here.
    await act(async () => store.applyInboxChanged({ handle: "maya" }));
    await settle();
    expect(count(isUpdates)).toBe(updates);
    await act(async () => store.applyInboxChanged({ handle: "jane" }));
    await settle();
    expect(count(isUpdates)).toBe(updates + 1);
    expect(count(isSnoozed)).toBe(snoozed + 1);
  });

  test("a bound person the engine does not serve sees every control, disabled with the reason", async () => {
    const unserved = { ...JANE, acts: [] };
    location.hash = "#/inbox/ask/c-12";
    mount({
      viewer: unserved,
      answers: {
        viewer: unserved,
        decisions: decisionsOf(askItem()),
        inbox: inboxes({ unread: [notice("r-1")] }),
      },
    });
    await settle();
    for (const name of ["Mark all read", /Hold release/]) {
      const button = screen.getByRole("button", { name });
      expect(button.getAttribute("aria-disabled")).toBe("true");
      expect(reasonOf(button)).toContain(WRITE_REASONS.not_served);
    }
    cleanup();
    location.hash = "#/inbox/notice/r-1";
    mount({
      viewer: unserved,
      answers: { viewer: unserved, inbox: inboxes({ unread: [notice("r-1")] }) },
    });
    await settle();
    const read = screen.getByRole("button", { name: "Mark as read" });
    expect(read.getAttribute("aria-disabled")).toBe("true");
    expect(reasonOf(read)).toContain(WRITE_REASONS.not_served);
  });
});

// EVERY COMPANY KEEPS ARTIFACTS, so a company running neither Worklet nor Gitlet still lists and
// marks the comments on the reader's artifacts.
test("on a company running neither Worklet nor Gitlet the comments on artifacts still arrive", async () => {
  mount({
    services: { tracker: "vendor", knowledge: "doclet", chat: "chatlet", code: "none" },
    answers: { inbox: inboxes({ unread: [artifactNotice("a-5")] }) },
  });
  await settle();
  expect(asked.some((a) => a.kind === "inbox")).toBe(true);
  await openUpdates();
  const updates = within(screen.getByRole("region", { name: "Updates, 1" }));
  expect(updates.getByRole("link", { name: /commented on Doc:\s*Q3\s*plan/ })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Mark all read" }));
  await settle();
  expect(posted).toEqual([
    {
      tool: "artifact_mark_inbox",
      args: { read_through: "CREWLET_ARTIFACTS_LOG@1:5", seen: "CREWLET_ARTIFACTS_LOG@1:5" },
    },
  ]);
});

// ONE EMPTY STATE FOR AN EMPTY INBOX: the list says it, and the reading pane
// beside it holds one quiet line rather than a second "All clear". Mutation:
// drop `listEmpty` and the pane's All clear is back.
test("an empty inbox says so once, in the list, and the pane holds a quiet line", async () => {
  mount();
  await settle();
  expect(document.querySelectorAll(".crewlet-empty-state")).toHaveLength(1);
  expect(screen.queryByText("All clear")).toBeNull();
  expect(document.querySelector(".inbox-pane")?.textContent).toBe("New updates open here.");
});

// THE PANE WAITS WITH THE LIST: while the reads the list stands on have not
// answered, the pane said "All clear" beside the list's skeletons. Mutation:
// drop the pane's `loading` and the All clear is back while the list loads.
test("while the list is loading, the reading pane claims nothing", async () => {
  let release: (value: unknown) => void = () => undefined;
  const held = new Promise((resolve) => (release = resolve));
  mount({ answers: { decisions: () => held } });
  await settle();
  expect(screen.queryByText("All clear")).toBeNull();
  expect(screen.queryByText("New updates open here.")).toBeNull();
  expect(document.querySelector(".inbox-pane")?.getAttribute("aria-busy")).toBe("true");
  release(decisionsOf());
  await settle();
  expect(document.querySelector(".inbox-pane")?.getAttribute("aria-busy")).toBeNull();
});

/** An ask put to Jane and closed, as `answered_decisions` lists it. */
function answeredItem(extra: Record<string, unknown> = {}) {
  const ask = { ...askItem().ask, comment: "c-20", key: "LEAD-20", id: "t-20" };
  return {
    at: new Date(Date.now() - 60 * 60_000).toISOString(),
    ask: { ...ask, open: false, answer_with: undefined },
    answer: {
      by: "maya",
      by_kind: "human",
      at: new Date(Date.now() - 60 * 60_000).toISOString(),
      comment: "c-21",
      choice: "ship",
      body: "Chose \u201cShip anyway\u201d",
    },
    ...extra,
  };
}

// WHAT THE PUSH FOR THE READER'S RECORD SAYS MOVED is drawn on it, by every
// read of that record the screen draws: the frame's badge counts an ask the
// moment its notice lands, and a list that waited for its poll drew it up to
// a beat later. NO TIMER RUNS in these cases, so a poll cannot stand in for
// the push.
describe("the push for the reader's record", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"] });
    vi.setSystemTime(new Date(PINNED_NOW));
  });

  // Mutation: ask `decisions` on the poll alone, and Needs you stays empty.
  test("an ask put to the reader shows on Needs you on the push", async () => {
    let put = decisionsOf();
    const { store } = mount({ answers: { decisions: async () => put } });
    await settle();
    expect(screen.queryByRole("region", { name: /^Needs you/ })).toBeNull();
    put = decisionsOf(askItem());
    await act(async () =>
      store.applyInboxChanged({
        handle: "jane",
        unread_delta: 1,
        subject: "t-12",
        reason: "asked",
      }),
    );
    await settle();
    const needs = within(screen.getByRole("region", { name: /^Needs you/ }));
    expect(needs.getAllByRole("listitem")).toHaveLength(1);
    expect(needs.getByText(DECISION.question)).toBeTruthy();
  });

  // THE OPEN AND THE CLOSED ASKS ARE HALVES OF ONE RECORD, paired
  // ([pairAnswered]): an ask answered in another tab leaves `decisions` and
  // joins `answered_decisions` at once, and the next frame for the reader's
  // record (a mention, here) re-reads both. Mutation: ask the answered ones on
  // the poll alone, and the ask leaves Needs you for nowhere.
  test("an ask the push takes out of Needs you lands in Answered on it", async () => {
    let put = decisionsOf(askItem());
    let answered: unknown[] = [];
    const { store } = mount({
      answers: {
        decisions: async () => put,
        answered_decisions: async () => ({ handle: "jane", items: answered }),
      },
    });
    await settle();
    expect(screen.getByRole("region", { name: /^Needs you/ })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Answered/ })).toBeNull();
    put = decisionsOf();
    answered = [
      answeredItem({
        ask: { ...askItem().ask, open: false, answer_with: undefined },
        answer: {
          by: "jane",
          by_kind: "human",
          at: new Date(Date.now() - 60_000).toISOString(),
          comment: "c-22",
          choice: "hold",
          body: "Chose “Hold release”",
        },
      }),
    ];
    await act(async () =>
      store.applyInboxChanged({
        handle: "jane",
        unread_delta: 1,
        subject: "t-91",
        reason: "mention",
      }),
    );
    await settle();
    expect(screen.queryByRole("region", { name: /^Needs you/ })).toBeNull();
    expect(screen.getByRole("button", { name: "Answered, 1" })).toBeTruthy();
  });

  // A QUESTION AN AGENT PUTS TO THE READER HOLDS ITS ITEM ON THEM and lands as
  // a notice, so the lead naming the agent work they hold up moves with it, as
  // My work's own count does. Mutation: ask `work_my_work` on the poll alone,
  // and the lead never appears.
  test("the agent work the reader holds up leads the Inbox on the push", async () => {
    let day: unknown = { holding_agents: { items: 0, agent_items: 0 } };
    const { store } = mount({ answers: { work_my_work: async () => day } });
    await settle();
    expect(screen.queryByText(/^You hold/)).toBeNull();
    day = { holding_agents: { items: 1, agent_items: 1 } };
    await act(async () =>
      store.applyInboxChanged({
        handle: "jane",
        unread_delta: 1,
        subject: "t-12",
        reason: "asked",
      }),
    );
    await settle();
    expect(screen.getByText("You hold 1 item that 1 agent item waits on.")).toBeTruthy();
  });
});

describe("what was answered", () => {
  test("answers from before this visit wait in a closed, counted group after Updates", async () => {
    mount({
      answers: {
        decisions: decisionsOf(askItem()),
        answered_decisions: { handle: "jane", items: [answeredItem()] },
        inbox: inboxes({ unread: [notice("r-2")] }),
      },
    });
    await settle();
    const list = within(screen.getByRole("navigation", { name: "Inbox" }));
    const toggle = list.getByRole("button", { name: "Answered, 1" });
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    // CLOSED: its rows are neither drawn nor stepped through.
    expect(screen.queryByRole("link", { name: /Maya Ops chose/ })).toBeNull();
    const groups = list.getAllByRole("region").map((g) => g.getAttribute("aria-labelledby"));
    expect(groups).toHaveLength(3);
    fireEvent.click(toggle);
    await settle();
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    const row = within(list.getByRole("region", { name: "Answered, 1" })).getByRole("link", {
      name: /Answered$/,
    });
    // WHO ANSWERED IS SAID: a colleague may answer what was put to you.
    expect(row.textContent).toContain("Maya Ops chose Ship anyway");
    // AND THE GROUP COMES AFTER UPDATES.
    const order = list.getAllByRole("region").map((g) => g.textContent ?? "");
    expect(order[1]).toMatch(/^Updates/);
    expect(order[2]).toMatch(/^Answered/);
  });

  /** An ask answered in words, by the reader. */
  function answeredInWords(body: string) {
    return answeredItem({
      answer: {
        by: "jane",
        by_kind: "human",
        at: new Date(Date.now() - 60 * 60_000).toISOString(),
        comment: "c-21",
        body,
      },
    });
  }

  async function answeredRow() {
    fireEvent.click(screen.getByRole("button", { name: "Answered, 1" }));
    await settle();
    return within(screen.getByRole("region", { name: "Answered, 1" })).getByRole("link", {
      name: /Answered$/,
    });
  }

  /** The marks drawn in an answer's words: its bold, its list and its paragraphs. */
  const marks = (root: Element) => ({
    strong: [...root.querySelectorAll("strong")].map((s) => s.textContent),
    items: [...root.querySelectorAll("ul > li")].map((li) => li.textContent),
    paragraphs: [...root.querySelectorAll("p")]
      .filter((p) => p.parentElement?.tagName !== "LI")
      .map((p) => p.textContent),
  });

  // AN ANSWER IN WORDS IS MARKDOWN, a comment like any other, and the row and
  // the pane draw it as the conversation does: its bold as bold, its list as
  // a list, its paragraphs apart. They printed `**Pass**` and `- ` and ran
  // the lines together. The row stops the words at the kit's three lines,
  // where they are drawn; the pane quotes them whole under its outcome line.
  //
  // Mutation: print the words as text in the row or the pane, or drop the
  // row's clamp, and this fails.
  test("an answer in words is drawn as markdown, clamped in its row and whole in its pane", async () => {
    const reply =
      "**Pass**, with two notes:\n- Ship the Linux build\n- Hold the Windows build\n\nRevisit the rest on Friday.";
    const drawn = {
      strong: ["Pass"],
      items: ["Ship the Linux build", "Hold the Windows build"],
      paragraphs: ["Pass, with two notes:", "Revisit the rest on Friday."],
    };
    mount({
      answers: { answered_decisions: { handle: "jane", items: [answeredInWords(reply)] } },
    });
    await settle();
    const row = await answeredRow();
    const line = row.querySelector(".crewlet-inbox-row__outcome")!;
    expect(line.textContent).toMatch(/^You replied/);
    expect(marks(line)).toEqual(drawn);
    expect(line.textContent).not.toMatch(/\*\*|- /);
    // THE WHOLE LINE IS CLAMPED, the list in it.
    expect(line.querySelector(".crewlet-text--clamp-3 ul")).not.toBeNull();
    fireEvent.click(row);
    await settle();
    expect(document.querySelector(".crewlet-reading-pane__outcome")?.textContent).toBe(
      "You replied",
    );
    const quote = document.querySelector(".crewlet-reading-pane__quote")!;
    expect(marks(quote)).toEqual(drawn);
    expect(quote.textContent).not.toMatch(/\*\*|- /);
  });

  // ONE PARAGRAPH IS QUOTED IN ITS SENTENCE, its marks drawn, so the line
  // reads as it did. Mutation: set every answer under its line, and this fails.
  test("an answer of one paragraph is quoted in its line, with its marks", async () => {
    mount({
      answers: {
        answered_decisions: {
          handle: "jane",
          items: [answeredInWords("Hold it **a week**, then ship.")],
        },
      },
    });
    await settle();
    const row = await answeredRow();
    const line = row.querySelector(".crewlet-inbox-row__outcome")!;
    expect(line.textContent).toBe("You replied “Hold it a week, then ship.”");
    expect(marks(line)).toEqual({ strong: ["a week"], items: [], paragraphs: [] });
    fireEvent.click(row);
    await settle();
    const outcome = document.querySelector(".crewlet-reading-pane__outcome")!;
    expect(outcome.textContent).toBe("You replied “Hold it a week, then ship.”");
    expect(marks(outcome).strong).toEqual(["a week"]);
    expect(document.querySelector(".crewlet-reading-pane__quote")).toBeNull();
  });

  test("a link to an answered ask opens its group and its pane, with what happened next", async () => {
    location.hash = "#/inbox/ask/c-20";
    mount({
      agents: [{ id: "cto", agent_id: "cto", handle: "cto", role: "CTO", activity: "idle" }],
      answers: {
        answered_decisions: {
          handle: "jane",
          items: [
            answeredItem({
              followed_up: {
                at: new Date(Date.now() - 30 * 60_000).toISOString(),
                kind: "status",
                fields: { status: { from: "todo", to: "in_progress" } },
              },
            }),
          ],
        },
      },
    });
    await settle();
    await settle();
    expect(screen.getByRole("button", { name: "Answered, 1" }).getAttribute("aria-expanded")).toBe(
      "true",
    );
    expect(byline()).toBe("CTO asked for your approval on LEAD-20 Q4 release plan");
    expect(document.querySelector(".crewlet-reading-pane__outcome")?.textContent).toBe(
      "Maya Ops chose Ship anyway",
    );
    expect(screen.getByText(/Maya Ops answered for you at/)).toBeTruthy();
    const steps = within(screen.getByRole("list", { name: "What CTO did with the answer" }));
    expect(steps.getByText("CTO acted on it")).toBeTruthy();
    expect(steps.getByText(/In progress/)).toBeTruthy();
    // NOTHING TO ANSWER AGAIN: the pane draws no options.
    expect(screen.queryByRole("group", { name: "Answers" })).toBeNull();
  });

  test("a row answered here moves under Answered, never in Needs you as well", async () => {
    const mine = answeredItem({
      ask: { ...askItem().ask, open: false },
      answer: {
        by: "jane",
        at: new Date().toISOString(),
        choice: "hold",
        body: "Chose \u201cHold release\u201d",
      },
    });
    let answeredYet = false;
    location.hash = "#/inbox/ask/c-12";
    mount({
      answers: {
        decisions: decisionsOf(askItem()),
        answered_decisions: () =>
          Promise.resolve({ handle: "jane", items: answeredYet ? [mine] : [] }),
      },
    });
    await settle();
    answeredYet = true;
    fireEvent.click(screen.getByRole("button", { name: /Hold release/ }));
    await settle();
    await settle();
    // ONE ROW FOR THE QUESTION, though the engine now lists it as answered
    // too, in the group the last answer opened.
    expect(
      within(screen.getByRole("region", { name: "Answered, 1" })).getAllByRole("link", {
        name: /Answered$/,
      }),
    ).toHaveLength(1);
    expect(screen.queryByRole("region", { name: /^Needs you, [1-9]/ })).toBeNull();
  });

  // A ROW ANSWERED HERE OPENS AS ANSWERED, never as the open question it was,
  // whose controls would answer it a second time. Until the engine lists it
  // as answered, the pane draws the answer given, read-only, where its
  // controls were. Mutation: open the moved row as it stood in Needs you, and
  // its options are back.
  test("a row answered here reopens read-only, with the answer given", async () => {
    const second = {
      ...askItem(),
      at: new Date(Date.now() - 60 * 60_000).toISOString(),
      ask: { ...askItem().ask, comment: "c-13", question: undefined },
    };
    location.hash = "#/inbox/ask/c-12";
    mount({ answers: { decisions: decisionsOf(askItem(), second) } });
    await settle();
    fireEvent.click(screen.getByRole("button", { name: /Hold release/ }));
    await settle();
    expect(location.hash).toContain("#/inbox/ask/c-13");
    fireEvent.click(screen.getByRole("button", { name: "Answered, 1" }));
    fireEvent.click(
      within(screen.getByRole("region", { name: "Answered, 1" })).getByRole("link", {
        name: /Answered$/,
      }),
    );
    await settle();
    expect(location.hash).toContain("#/inbox/ask/c-12");
    const pane = within(document.querySelector<HTMLElement>(".inbox-pane")!);
    expect(pane.queryByRole("button", { name: /Hold release/ })).toBeNull();
    expect(document.querySelector(".crewlet-reading-pane__outcome")?.textContent).toContain(
      "Hold release",
    );
  });

  // ONCE THE ENGINE LISTS IT AS ANSWERED, its row stands in for the one
  // answered here, and opens as an answered ask: what was asked, who
  // answered and what became of it. Mutation: keep the row answered here in
  // its place, and the pane is the open question's.
  test("a row answered here opens as the engine's answered row once it is listed", async () => {
    const second = {
      ...askItem(),
      at: new Date(Date.now() - 60 * 60_000).toISOString(),
      ask: { ...askItem().ask, comment: "c-13", question: undefined },
    };
    const mine = answeredItem({
      ask: { ...askItem().ask, open: false },
      answer: {
        by: "jane",
        at: new Date().toISOString(),
        choice: "hold",
        body: "Chose \u201cHold release\u201d",
      },
    });
    let answeredYet = false;
    location.hash = "#/inbox/ask/c-12";
    mount({
      answers: {
        decisions: decisionsOf(askItem(), second),
        answered_decisions: () =>
          Promise.resolve({ handle: "jane", items: answeredYet ? [mine] : [] }),
      },
    });
    await settle();
    answeredYet = true;
    fireEvent.click(screen.getByRole("button", { name: /Hold release/ }));
    await settle();
    await settle();
    fireEvent.click(screen.getByRole("button", { name: "Answered, 1" }));
    fireEvent.click(
      within(screen.getByRole("region", { name: "Answered, 1" })).getByRole("link", {
        name: /Answered$/,
      }),
    );
    await settle();
    expect(byline()).toContain("asked for your approval");
    expect(screen.queryByRole("group", { name: "Answers" })).toBeNull();
  });

  // AN EXECUTOR'S QUESTION, ONCE ANSWERED, IS READ BACK AS AN ASK IS. The
  // engine lists it in `answered_decisions` beside the work items' asks, and
  // the Inbox drew none of it: the row read the item's `ask`, which an
  // executor's carries none of. It is the same row and the same pane, with
  // the executor's options in place of a conversation it never had.
  //
  // Mutation: key a run's answered row by its turn alone, drop its options
  // or their mark, or draw the reply box, and a case below fails.
  describe("an executor's question", () => {
    function answeredRun(answer: Record<string, unknown> = {}) {
      return {
        at: new Date(Date.now() - 60 * 60_000).toISOString(),
        run: {
          turn_id: "turn-7",
          launch_id: "q1",
          asked_in: "q1",
          agent_handle: "cto",
          question: "Which branch should the fix target?",
          question_context: "The release branch is **frozen** until Friday.",
          decision: {
            question: "Which branch should the fix target?",
            options: [
              { id: "release", label: "Target the release branch" },
              { id: "main", label: "Target main", detail: "Backported after the freeze" },
            ],
            recommended: "main",
            role: "approver",
          },
          asked_at: new Date(Date.now() - 70 * 60_000).toISOString(),
          work_item: { backend: "native", id: "t-12", key: "LEAD-12", project: "LEAD" },
        },
        answer: {
          by: "jane",
          by_kind: "human",
          at: new Date(Date.now() - 60 * 60_000).toISOString(),
          choice: "main",
          body: "Target main",
          ...answer,
        },
      };
    }

    /** The Answered group, opened. */
    async function openAnswered() {
      fireEvent.click(screen.getByRole("button", { name: "Answered, 1" }));
      await settle();
      return within(screen.getByRole("region", { name: "Answered, 1" }));
    }

    test("answered with an option is listed and read in full as an answered ask", async () => {
      mount({ answers: { answered_decisions: { handle: "jane", items: [answeredRun()] } } });
      await settle();
      const row = (await openAnswered()).getByRole("link", { name: /Answered$/ });
      expect(row.textContent).toContain("CTO");
      expect(row.textContent).toContain("Which branch should the fix target?");
      expect(row.textContent).toContain("You chose Target main");
      // AND WHEN, as an answered ask's row keeps the time it was given.
      expect(row.textContent).toContain("1h");
      fireEvent.click(row);
      await settle();
      expect(location.hash).toBe("#/inbox/run/turn-7/q1");
      expect(byline()).toBe("CTO’s executor asked for your approval on LEAD-12");
      expect(
        screen.getByRole("heading", { name: "Which branch should the fix target?" }),
      ).toBeTruthy();
      // THE CONTEXT IS MARKDOWN.
      const lead = document.querySelector(".crewlet-reading-pane__lead");
      expect(lead?.querySelector("strong")?.textContent).toBe("frozen");
      // THE OPTIONS AS THEY WERE OFFERED, the chosen one marked, none sendable,
      // and the recommended one still saying so: chosen, it keeps its mark.
      const answers = within(screen.getByRole("group", { name: "Answers" }));
      const chosen = answers.getByRole("button", { pressed: true });
      expect(chosen.textContent).toContain("Target main");
      expect(chosen.textContent).toContain("Recommended");
      expect(answers.getByRole("button", { pressed: false }).textContent).toContain(
        "Target the release branch",
      );
      for (const option of answers.getAllByRole("button")) {
        expect(option.getAttribute("aria-disabled")).toBe("true");
      }
      fireEvent.click(chosen);
      await settle();
      expect(posted).toEqual([]);
      expect(document.querySelector(".crewlet-reading-pane__outcome")?.textContent).toBe(
        "You chose Target main (Recommended)",
      );
      expect(screen.getByRole("link", { name: "Open the executor" }).getAttribute("href")).toBe(
        "#/live/executors/turn-7",
      );
      // NO CONVERSATION AND NO REPLY BOX: a run's question has no thread.
      expect(screen.queryByText("Replies to this question")).toBeNull();
      expect(screen.queryByRole("textbox")).toBeNull();
      expect(screen.queryByText("What happened next")).toBeNull();
      expect(asked.some((a) => a.kind === "work_comments")).toBe(false);
    });

    // SEVERAL QUESTIONS ARE READ BACK EACH WITH ITS ANSWER, one with none saying so. A
    // person who answered the lot in one reply left none of them out.
    //
    // Mutation: list the answers without their questions, or say "Not answered" beside
    // each question of a lot answered in words, and a case fails.
    test("that asked several is read back question by question", async () => {
      const questions = [
        {
          id: "1",
          question: "Which database?",
          options: [
            { id: "1", label: "Postgres" },
            { id: "2", label: "SQLite" },
          ],
          multiple: false,
          recommended: ["1"],
        },
        {
          id: "2",
          question: "Which checks?",
          options: [
            { id: "1", label: "Lint" },
            { id: "2", label: "Tests" },
          ],
          multiple: true,
        },
      ];
      const several = (body: string, answers?: unknown[]) => {
        const item = answeredRun({ choice: undefined, body });
        const run = { ...item.run, question: "2 questions", decision: undefined, questions };
        return { ...item, run, ...(answers ? { answers } : {}) };
      };
      const items = () =>
        within(screen.getByRole("list", { name: "Questions" }))
          .getAllByRole("listitem")
          .map((item) => item.textContent);
      const outcome = () => document.querySelector(".crewlet-reading-pane__outcome")?.textContent;
      mount({
        answers: {
          answered_decisions: {
            handle: "jane",
            items: [several("SQLite", [{ question: "1", options: ["2"] }])],
          },
        },
      });
      await settle();
      let row = (await openAnswered()).getByRole("link", { name: /Answered$/ });
      expect(row.textContent).toContain("You answered SQLite");
      fireEvent.click(row);
      await settle();
      expect(items()).toEqual(["Which database?SQLite", "Which checks?Not answered"]);
      expect(outcome()).toBe("You answered 1 of 2 questions");

      cleanup();
      mount({
        answers: {
          answered_decisions: { handle: "jane", items: [several("You choose.")] },
        },
      });
      await settle();
      row = (await openAnswered()).getByRole("link", { name: /Answered$/ });
      fireEvent.click(row);
      await settle();
      expect(items()).toEqual(["Which database?", "Which checks?"]);
      expect(outcome()).toBe("You replied “You choose.”");
    });

    test("answered in words says what was written, and marks no option", async () => {
      mount({
        answers: {
          answered_decisions: {
            handle: "jane",
            items: [answeredRun({ choice: undefined, body: "Neither, hold it until Friday." })],
          },
        },
      });
      await settle();
      const row = (await openAnswered()).getByRole("link", { name: /Answered$/ });
      expect(row.textContent).toContain("You replied “Neither, hold it until Friday.”");
      fireEvent.click(row);
      await settle();
      expect(document.querySelector(".crewlet-reading-pane__outcome")?.textContent).toBe(
        "You replied “Neither, hold it until Friday.”",
      );
      const answers = within(screen.getByRole("group", { name: "Answers" }));
      expect(answers.queryByRole("button", { pressed: true })).toBeNull();
      // WHAT WAS RECOMMENDED STILL SHOWS, though the person chose none of it.
      expect(answers.getAllByRole("button")[0]!.textContent).toMatch(/^Target main .*Recommended$/);
    });

    // A CHOICE WITH WORDS OF ITS OWN is read back with both: the record holds
    // the words where the person wrote any beside the option, and the row and
    // the pane said only the option.
    //
    // Mutation: drop the words beside a choice, and neither says them.
    test("answered with an option and words says both, in the row and the pane", async () => {
      mount({
        answers: {
          answered_decisions: {
            handle: "jane",
            items: [answeredRun({ body: "Backport it after the freeze." })],
          },
        },
      });
      await settle();
      const row = (await openAnswered()).getByRole("link", { name: /Answered$/ });
      expect(row.textContent).toContain(
        "You chose Target main and wrote “Backport it after the freeze.”",
      );
      fireEvent.click(row);
      await settle();
      expect(document.querySelector(".crewlet-reading-pane__outcome")?.textContent).toBe(
        "You chose Target main (Recommended) and wrote “Backport it after the freeze.”",
      );
    });

    // AN ANSWERED RUN'S CONTEXT IS STILL AN AGENT'S WORDS, read by the
    // `checked` rule: a link only where the dashboard built it.
    //
    // Mutation: render the context with live links, and the evil address is
    // an anchor.
    test("reads its context's links by the checked rule", async () => {
      const item = answeredRun();
      item.run.question_context =
        "See https://evil.example.net/c?q=secret and https://github.com/acme/backend/pull/11.";
      mount({
        answers: {
          answered_decisions: { handle: "jane", items: [item] },
          link_hosts: {
            hosts: [githubHost(["acme"])],
          },
        },
      });
      await settle();
      fireEvent.click((await openAnswered()).getByRole("link", { name: /Answered$/ }));
      await settle();
      const lead = document.querySelector(".crewlet-reading-pane__lead") as HTMLElement;
      const hrefs = [...lead.querySelectorAll("a")].map((a) => a.getAttribute("href"));
      expect(hrefs).toEqual(["https://github.com/acme/backend/pull/11"]);
      expect(lead.textContent).toContain("https://evil.example.net/c?q=secret");
    });

    // THE SAME QUESTION IS NEVER LISTED TWICE. The two reads are asked apart,
    // and `decisions` can still list a run parked on a question the person
    // answered a moment ago (in another tab, say) once `answered_decisions`
    // lists the answer. Its open row is keyed by its turn alone and its
    // answered one by the launch as well, so the two never met by key.
    test("an open run row and the answer to its question are not both listed", async () => {
      const parked = {
        kind: "run",
        at: new Date(Date.now() - 70 * 60_000).toISOString(),
        run: {
          turn_id: "turn-7",
          launch_id: "q1",
          asked_in: "q1",
          agent_handle: "cto",
          status: "awaiting_clarification",
          question_waits: true,
          declined_answers: [] as string[],
          answer_ids: [] as string[],
          answered_by: "",
          answered_at: "",
          question: "Which branch should the fix target?",
          question_context: "",
          paused_at: new Date(Date.now() - 70 * 60_000).toISOString(),
          updated_at: new Date(Date.now() - 70 * 60_000).toISOString(),
          pause_ttl_seconds: 3_600,
        },
      };
      mount({
        answers: {
          decisions: decisionsOf(parked),
          answered_decisions: { handle: "jane", items: [answeredRun()] },
        },
      });
      await settle();
      expect(screen.queryByRole("region", { name: /^Needs you/ })).toBeNull();
      expect(screen.getByRole("button", { name: "Answered, 1" })).toBeTruthy();
      // A NEW QUESTION ON THE SAME TURN still waits.
      cleanup();
      mount({
        answers: {
          decisions: decisionsOf({
            ...parked,
            run: { ...parked.run, launch_id: "q2", asked_in: "q2" },
          }),
          answered_decisions: { handle: "jane", items: [answeredRun()] },
        },
      });
      await settle();
      expect(
        within(screen.getByRole("region", { name: /^Needs you/ })).getAllByRole("listitem"),
      ).toHaveLength(1);
    });

    /**
     * The run parked on its question, opened and answered with "Target main",
     * which its run takes and the engine then lists as answered (unless
     * `listed` is false), with what else waits on the reader beside it.
     */
    async function answerParkedRun({
      also = [],
      listed = true,
    }: { also?: unknown[]; listed?: boolean } = {}) {
      const parked = {
        kind: "run",
        at: new Date(Date.now() - 5 * 60_000).toISOString(),
        run: {
          ...answeredRun().run,
          status: "awaiting_clarification",
          question_waits: true,
          declined_answers: [] as string[],
          answer_ids: [] as string[],
          answered_by: "",
          answered_at: "",
          paused_at: new Date(Date.now() - 5 * 60_000).toISOString(),
          updated_at: new Date(Date.now() - 5 * 60_000).toISOString(),
          pause_ttl_seconds: 3_600,
        },
      };
      actAnswers = {
        answer_executor: { outcome: "pending", receipt: { launch_id: "q1", answer_id: "a1" } },
      };
      const sent = () => posted.some((p) => p.tool === "answer_executor");
      location.hash = "#/inbox/run/turn-7";
      mount({
        answers: {
          decisions: () =>
            Promise.resolve(sent() ? decisionsOf(...also) : decisionsOf(parked, ...also)),
          answered_decisions: () =>
            Promise.resolve({ handle: "jane", items: sent() && listed ? [answeredRun()] : [] }),
          executors: () =>
            Promise.resolve({
              runs: [
                sent()
                  ? { ...parked.run, status: "resumed", question_waits: false, answer_ids: ["a1"] }
                  : parked.run,
              ],
            }),
        },
      });
      await settle();
      fireEvent.click(screen.getByRole("button", { name: /Target main/ }));
      await settle();
      await settle();
    }

    test("answered here moves under Answered with its option marked, never in Needs you as well", async () => {
      await answerParkedRun();
      // THE OPTION PRESSED IS MARKED, as the answered pane marks it.
      const answers = within(screen.getByRole("group", { name: "Answers" }));
      expect(answers.getByRole("button", { pressed: true }).textContent).toContain("Target main");
      expect(screen.queryByRole("button", { name: "Something else" })).toBeNull();
      expect(screen.getByRole("button", { name: /^Answered, 1/ })).toBeTruthy();
      expect(screen.queryByRole("region", { name: /^Needs you, [1-9]/ })).toBeNull();
    });

    // THE OPEN ROW FOLLOWS ITS QUESTION to the engine's answered row, which
    // a run keys by the launch that asked as well as its turn: the address
    // still names the turn, and the pane reads the run's answer as the
    // engine recorded it. An answer to a run is no tracker write, so the
    // engine's row arrives with the next read of what was answered, a poll
    // the case runs on by hand. Mutation: find the open row by its key alone,
    // and the pane is the open question's.
    test("answered here opens as the engine's answered row, found by its question", async () => {
      vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"] });
      vi.setSystemTime(new Date(PINNED_NOW));
      await answerParkedRun();
      await act(async () => vi.advanceTimersByTimeAsync(30_000));
      await settle();
      expect(location.hash).toBe("#/inbox/run/turn-7");
      expect(byline()).toBe("CTO’s executor asked for your approval on LEAD-12");
      const answered = screen.getByRole("region", { name: "Answered, 1" });
      expect(answered.querySelector(".crewlet-inbox-row--selected")?.textContent).toContain(
        "You chose Target main",
      );
    });

    // REOPENED BEFORE THE ENGINE LISTS IT, the run's question reads as the
    // run took it: its options as offered, the chosen one marked, and
    // nothing to press. Mutation: open it with the controls it had, and
    // "Something else" is back.
    test("answered here and reopened before it is listed reads as taken, with nothing to press", async () => {
      await answerParkedRun({ also: [askItem()], listed: false });
      expect(location.hash).toContain("#/inbox/ask/c-12");
      fireEvent.click(screen.getByRole("button", { name: "Answered, 1" }));
      fireEvent.click(
        within(screen.getByRole("region", { name: "Answered, 1" })).getByRole("link", {
          name: /Answered$/,
        }),
      );
      await settle();
      expect(location.hash).toBe("#/inbox/run/turn-7");
      const answers = within(screen.getByRole("group", { name: "Answers" }));
      expect(answers.getByRole("button", { pressed: true }).textContent).toContain("Target main");
      expect(screen.queryByRole("button", { name: "Something else" })).toBeNull();
      expect(document.querySelector(".crewlet-reading-pane__outcome")?.textContent).toContain(
        "Target main",
      );
    });

    // ASKED ON EVERY COMPANY: an executor's question is answered here
    // whatever runs the tracker, and so is read back here.
    test("is listed where the company runs another tracker", async () => {
      mount({
        services: { tracker: "vendor", knowledge: "doclet" },
        answers: { answered_decisions: { handle: "jane", items: [answeredRun()] } },
      });
      await settle();
      const row = (await openAnswered()).getByRole("link", { name: /Answered$/ });
      expect(row.textContent).toContain("You chose Target main");
    });
  });
});

// THE INBOX DOES NOT FLICKER. While a spent subscription was retried once a
// second, the engine pushed every seat's state about thirteen times a second,
// each seat flipping between working, stopped and a failed turn, and every
// flip took one row out of Needs you and put another in (two ids for one seat),
// moving every row below it. A burst of pushes that changes nothing a person
// sees must leave every row where it was, the same element, and a seat moving
// between stopped and failed is one row whose words change.
describe("a burst of live pushes", () => {
  const limit = {
    parked: true,
    resets_at: "2026-10-27T23:30:00Z",
    since: "2026-10-27T23:16:00Z",
    harness: "claude-code",
    subscription: true,
  };
  function failed(n: number) {
    return {
      kind: "rate_limit",
      detail: "llm chain exhausted after 1 provider (default)",
      phase: "execute",
      turn_id: `t-${n}`,
      at: new Date(Date.now() - 60_000 + n).toISOString(),
      event_id: `e-${n}`,
    };
  }
  const CTO = {
    id: "cto",
    agent_id: "cto",
    handle: "cto",
    role: "CTO",
    activity: "stopped",
    stopped_reason: "provider",
  };
  const PM = {
    id: "pm",
    agent_id: "pm",
    handle: "pm",
    role: "PM",
    activity: "stopped",
    stopped_reason: "unplaced",
  };

  /** Every control in Needs you, in order: a row remounted or moved is a
   *  different element at its place. */
  function rows(): HTMLElement[] {
    return within(screen.getByRole("region", { name: /^Needs you/ })).getAllByRole("link");
  }

  test("moves no row, remounts none, and says the limit once", async () => {
    const { store } = mount({
      agents: [{ ...CTO, provider_limit: limit, last_error: failed(0) }, PM],
      answers: { decisions: decisionsOf(askItem()) },
    });
    await settle();
    const before = rows();
    const names = before.map((r) => r.textContent);
    expect(names.some((n) => n?.includes("Claude Code subscription limit reached"))).toBe(true);
    // NOT ONCE PER SEAT: the parked seat draws no stop or failed turn of its own.
    expect(names.filter((n) => /CTO is stopped|CTO's last turn failed/.test(n ?? ""))).toHaveLength(
      0,
    );

    for (let i = 1; i <= 25; i++) {
      await act(async () => {
        store.applyAgents([
          // The parked seat's probe: its live state moves, its condition
          // does not.
          {
            agent_id: "cto",
            activity: "stopped",
            stopped_reason: "provider",
            provider_limit: limit,
            last_error: failed(i),
            live_call_seq: i,
          },
          // A seat re-sent exactly as it was.
          { agent_id: "pm", activity: "stopped", stopped_reason: "unplaced" },
        ]);
      });
    }
    const after = rows();
    expect(after).toHaveLength(before.length);
    after.forEach((row, i) => expect(row, `row ${i} was remounted or moved`).toBe(before[i]));
  });

  test("a seat moving between stopped and a failed turn is one row in one place", async () => {
    const { store } = mount({
      agents: [PM],
      answers: { decisions: decisionsOf(askItem()) },
    });
    await settle();
    const before = rows();
    for (let i = 1; i <= 6; i++) {
      await act(async () => {
        store.applyAgents([
          i % 2
            ? { agent_id: "pm", activity: "idle", stopped_reason: null, last_error: failed(i) }
            : { agent_id: "pm", activity: "stopped", stopped_reason: "unplaced", last_error: null },
        ]);
      });
      const now = rows();
      expect(now).toHaveLength(before.length);
      now.forEach((row, n) =>
        expect(row, `flip ${i}: row ${n} was remounted or moved`).toBe(before[n]),
      );
    }
  });
});

// EVERY ITEM HAS ITS OWN ADDRESS, each row a real link to it, opening one pushes, and the address
// opens its item again wherever it is now. Mutation: draw rows as buttons, open with a replace, or
// resolve against the loaded pages alone, and this goes red.
describe("every item has its own address", () => {
  const LIMITED = {
    id: "cto",
    agent_id: "cto",
    handle: "cto",
    role: "CTO",
    activity: "stopped",
    stopped_reason: "provider",
    provider_limit: {
      parked: true,
      resets_at: "2026-10-27T23:30:00Z",
      since: "2026-10-27T23:16:00Z",
      harness: "claude-code",
      subscription: true,
    },
  };
  const BUDGET = {
    id: "pm",
    agent_id: "pm",
    handle: "pm",
    role: "PM",
    activity: "stopped",
    stopped_reason: "budget",
  };
  const RUN = {
    kind: "run",
    at: new Date(Date.now() - 5 * 60_000).toISOString(),
    run: {
      turn_id: "turn-7",
      launch_id: "q1",
      asked_in: "q1",
      agent_handle: "cto",
      status: "awaiting_clarification",
      question_waits: true,
      declined_answers: [] as string[],
      answer_ids: [] as string[],
      answered_by: "",
      answered_at: "",
      question: "May I delete the fixtures directory?",
      question_context: "",
      paused_at: new Date(Date.now() - 5 * 60_000).toISOString(),
      updated_at: new Date(Date.now() - 5 * 60_000).toISOString(),
      pause_ttl_seconds: 3_600,
      work_item: { backend: "native", id: "t-12", key: "LEAD-12", project: "LEAD" },
    },
  };
  /** An inbox holding a row of every kind. */
  const everyKind = () => ({
    agents: [LIMITED, BUDGET],
    answers: {
      decisions: decisionsOf(askItem(), RUN),
      answered_decisions: { handle: "jane", items: [answeredItem()] },
      inbox: inboxes({ unread: [notice("r-1"), codeNotice("c-5"), artifactNotice("a-5")] }),
    },
  });
  /** Every row's control in the list. */
  const rows = () => [
    ...document.querySelectorAll<HTMLElement>(".inbox-list .crewlet-inbox-row__control"),
  ];
  /** The address of the row the list marks open, or null. */
  const current = () =>
    document
      .querySelector(".inbox-list .crewlet-inbox-row__control[aria-current='true']")
      ?.getAttribute("href") ?? null;
  /** The row whose link is `address`. */
  const rowAt = (address: string) => rows().find((r) => r.getAttribute("href") === address)!;
  /** A plain press on a row, as a reader makes it; says whether the row took it. */
  const press = (address: string, init: MouseEventInit = {}) => {
    const row = rowAt(address);
    const click = createEvent.click(row, init);
    fireEvent(row, click);
    return click.defaultPrevented;
  };
  const MISSING = "This item is not in your inbox";

  test("every kind of row is a link to its own address, which opens it again from a new tab", async () => {
    mount(everyKind());
    await settle();
    await openUpdates();
    fireEvent.click(screen.getByRole("button", { name: /^Answered, 1/ }));
    await settle();
    expect(rows().every((r) => r.tagName === "A")).toBe(true);
    const addresses = rows().map((r) => r.getAttribute("href")!);
    for (const want of [
      "#/inbox/ask/c-12",
      "#/inbox/run/turn-7",
      "#/inbox/seat/pm",
      "#/inbox/notice/r-1",
      "#/inbox/change/c-5",
      "#/inbox/artifact/a-5",
      "#/inbox/ask/c-20",
    ]) {
      expect(addresses).toContain(want);
    }
    expect(addresses.some((a) => a.startsWith("#/inbox/condition/"))).toBe(true);
    // A NEW TAB holds nothing but the address: each opens its own row.
    for (const at of addresses) {
      cleanup();
      location.hash = at;
      mount(everyKind());
      await settle();
      expect(current(), at).toBe(at);
      expect(document.querySelector(".crewlet-reading-pane"), at).not.toBeNull();
      expect(screen.queryByText(MISSING), at).toBeNull();
    }
  });

  test("an address carries ids alone, never what the item says", async () => {
    mount(everyKind());
    await settle();
    await openUpdates();
    fireEvent.click(screen.getByRole("button", { name: /^Answered, 1/ }));
    await settle();
    for (const row of rows()) {
      const address = decodeURIComponent(row.getAttribute("href")!);
      expect(address).toMatch(
        /^#\/inbox\/(ask|run|seat|condition|notice|change|artifact)(\/[A-Za-z0-9_.:-]+)+$/,
      );
      for (const said of ["fixtures", "release", "Q3", "upload", "something about", "Ship"]) {
        expect(address).not.toContain(said);
      }
    }
  });

  test("opening an item pushes, so Back and Forward step between the items read", async () => {
    mount({
      answers: { inbox: inboxes({ unread: [notice("r-1"), notice("r-2"), notice("r-3")] }) },
    });
    await settle();
    await openUpdates();
    // THE ROW THE GROUP OPENS is addressed in place of `#/inbox`, so pressing it is no move.
    expect(location.hash).toBe("#/inbox/notice/r-1");
    const depth = history.length;
    expect(press("#/inbox/notice/r-1")).toBe(true);
    await settle();
    expect(history.length).toBe(depth);
    expect(press("#/inbox/notice/r-3")).toBe(true);
    await settle();
    expect(location.hash).toBe("#/inbox/notice/r-3");
    expect(history.length).toBe(depth + 1);
    act(() => history.back());
    await waitFor(() => expect(location.hash).toBe("#/inbox/notice/r-1"));
    await settle();
    expect(current()).toBe("#/inbox/notice/r-1");
    expect(document.querySelector(".crewlet-reading-pane")?.textContent).toContain(
      "something about r-1",
    );
    act(() => history.forward());
    await waitFor(() => expect(location.hash).toBe("#/inbox/notice/r-3"));
    await settle();
    expect(current()).toBe("#/inbox/notice/r-3");
    // THE KEYBOARD OPENS AN ITEM TOO, and pushes as a press does.
    fireEvent.keyDown(window, { key: "k" });
    await settle();
    expect(location.hash).toBe("#/inbox/notice/r-2");
    expect(history.length).toBe(depth + 2);
    // THE OPEN ROW AGAIN is no move.
    expect(press("#/inbox/notice/r-2")).toBe(true);
    await settle();
    expect(history.length).toBe(depth + 2);
  });

  test("a press with a modifier or the middle button is left to the browser, for a new tab", async () => {
    mount({ answers: { inbox: inboxes({ unread: [notice("r-1")] }) } });
    await settle();
    await openUpdates();
    // WHETHER THE ROW TOOK THE PRESS, read once it has passed the row, and the
    // navigation jsdom would then make stopped, so no later case meets it.
    const taken: boolean[] = [];
    const after = (e: Event) => {
      taken.push(e.defaultPrevented);
      e.preventDefault();
    };
    window.addEventListener("click", after);
    try {
      for (const init of [
        { ctrlKey: true },
        { metaKey: true },
        { shiftKey: true },
        { button: 1 },
      ]) {
        fireEvent.click(rowAt("#/inbox/notice/r-1"), init);
        expect(taken.at(-1), JSON.stringify(init)).toBe(false);
      }
      fireEvent.click(rowAt("#/inbox/notice/r-1"));
      expect(taken.at(-1)).toBe(true);
    } finally {
      window.removeEventListener("click", after);
    }
  });

  test("a read, snoozed or older update opens from its address, read by its id", async () => {
    const read = notice("r-40", { read: true });
    const later = notice("r-41", { snoozed: true, snoozed_until: "2026-10-30T09:00:00Z" });
    const code = codeNotice("rec-9/change-42", { read: true });
    const answers = {
      inbox: inboxes({
        unread: [notice("r-1")],
        snoozed: [later],
        all: [notice("r-2", { read: true })],
        beyond: [read, code],
      }),
    };
    location.hash = "#/inbox/notice/r-40";
    mount({ answers });
    await settle();
    expect(
      asked.find((q) => q.kind === "inbox" && q.params.record === "r-40")?.params,
    ).toMatchObject({ handle: "jane", record: "r-40", snoozed: "include", cards: true });
    expect(document.querySelector(".crewlet-reading-pane")?.textContent).toContain(
      "something about r-40",
    );
    // ITS GROUP OPENS, as a listed one's does: a read update is under Earlier.
    expect(
      screen.getByRole("button", { name: "Earlier updates" }).getAttribute("aria-expanded"),
    ).toBe("true");

    cleanup();
    location.hash = "#/inbox/notice/r-41";
    mount({ answers });
    await settle();
    expect(current()).toBe("#/inbox/notice/r-41");
    expect(screen.getByRole("button", { name: "1 snoozed" }).getAttribute("aria-expanded")).toBe(
      "true",
    );

    // A CODE NOTICE'S ID HOLDS ITS CHANGE, a segment of the address.
    cleanup();
    location.hash = "#/inbox/change/rec-9/change-42";
    mount({ answers });
    await settle();
    expect(asked.some((q) => q.params.record === "rec-9/change-42")).toBe(true);
    expect(document.querySelector(".crewlet-reading-pane")).not.toBeNull();
    expect(screen.queryByText(MISSING)).toBeNull();
  });

  test("an item gone, or never the reader's, says so and opens nothing else", async () => {
    for (const at of [
      "#/inbox/ask/c-99",
      "#/inbox/run/turn-99",
      "#/inbox/seat/nobody",
      "#/inbox/condition/nothing",
      "#/inbox/notice/r-99",
      "#/inbox/artifact/a-99",
    ]) {
      cleanup();
      location.hash = at;
      mount({
        answers: {
          decisions: decisionsOf(askItem()),
          inbox: inboxes({ unread: [notice("r-1")] }),
        },
      });
      await settle();
      expect(screen.getByText(MISSING), at).toBeTruthy();
      expect(current(), at).toBeNull();
      expect(document.querySelector(".crewlet-reading-pane"), at).toBeNull();
      expect(location.hash).toBe(at);
    }
    // ONLY EVER THE READER'S OWN: a notice is looked for in their record alone.
    const sought = asked.filter((q) => q.params.record !== undefined);
    expect(sought.length).toBeGreaterThan(0);
    expect(sought.every((q) => q.params.handle === "jane")).toBe(true);
  });

  test("an answered ask opens from the address it had while open, in its group", async () => {
    location.hash = "#/inbox/ask/c-20";
    mount({ answers: { answered_decisions: { handle: "jane", items: [answeredItem()] } } });
    await settle();
    expect(current()).toBe("#/inbox/ask/c-20");
    expect(screen.getByRole("button", { name: "Answered, 1" }).getAttribute("aria-expanded")).toBe(
      "true",
    );
  });

  // A LINK COPIED WHILE AN EXECUTOR'S QUESTION WAS OPEN still opens it once answered: `run/<turn>`
  // is the turn's newest answered question when none is open, and missing only when neither is.
  test("an executor's open-question address opens its newest answer once it is answered", async () => {
    const answeredRun = (launch: string, minutes: number) => ({
      at: new Date(Date.now() - minutes * 60_000).toISOString(),
      run: {
        turn_id: "turn-7",
        launch_id: launch,
        asked_in: launch,
        agent_handle: "cto",
        question: `Question ${launch}?`,
        question_context: "",
        asked_at: new Date(Date.now() - (minutes + 5) * 60_000).toISOString(),
        work_item: { backend: "native", id: "t-12", key: "LEAD-12", project: "LEAD" },
      },
      answer: {
        by: "jane",
        by_kind: "human",
        at: new Date(Date.now() - minutes * 60_000).toISOString(),
        body: `Answer to ${launch}`,
      },
    });
    location.hash = "#/inbox/run/turn-7";
    mount({
      answers: {
        answered_decisions: {
          handle: "jane",
          items: [answeredRun("q2", 10), answeredRun("q1", 60)],
        },
      },
    });
    await settle();
    expect(location.hash).toBe("#/inbox/run/turn-7");
    expect(current()).toBe("#/inbox/run/turn-7/q2");
    expect(screen.getByRole("button", { name: "Answered, 2" }).getAttribute("aria-expanded")).toBe(
      "true",
    );
    expect(screen.getByRole("heading", { name: "Question q2?" })).toBeTruthy();
    expect(screen.queryByText(MISSING)).toBeNull();
  });

  test("a `?row=` address is replaced by the item's own, leaving no entry behind", async () => {
    location.hash = "#/inbox?row=r-1";
    const depth = history.length;
    mount({ answers: { inbox: inboxes({ unread: [notice("r-1")] }) } });
    await settle();
    expect(location.hash).toBe("#/inbox/notice/r-1");
    expect(history.length).toBe(depth);
    expect(current()).toBe("#/inbox/notice/r-1");
  });

  test("an item opened from its address is scrolled into view in the list", async () => {
    const seen: Element[] = [];
    const was = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = function (this: Element) {
      seen.push(this);
    };
    try {
      location.hash = "#/inbox/notice/r-3";
      mount({
        answers: { inbox: inboxes({ unread: [notice("r-1"), notice("r-2"), notice("r-3")] }) },
      });
      await settle();
      expect(seen.map((el) => el.getAttribute("href"))).toContain("#/inbox/notice/r-3");
    } finally {
      Element.prototype.scrollIntoView = was;
    }
  });

  test("on a narrow screen an address opens the item alone, and Back returns to the list", async () => {
    const narrow = installScreen(443);
    try {
      location.hash = "#/inbox/ask/c-12";
      mount({ shell: true, answers: { decisions: decisionsOf(askItem()) } });
      await settle();
      expect(screen.queryByRole("navigation", { name: "Inbox" })).toBeNull();
      expect(screen.getByRole("heading", { name: DECISION.question })).toBeTruthy();
      // FROM AN ADDRESS there is no list behind it: Back opens the list.
      fireEvent.click(screen.getByRole("button", { name: "Back to the inbox" }));
      await settle();
      expect(location.hash).toBe("#/inbox");
      expect(screen.getByRole("navigation", { name: "Inbox" })).toBeTruthy();
      // FROM THE LIST, Back steps back to it, and Forward is the item again.
      const depth = history.length;
      expect(press("#/inbox/ask/c-12")).toBe(true);
      await settle();
      expect(history.length).toBe(depth + 1);
      fireEvent.click(screen.getByRole("button", { name: "Back to the inbox" }));
      await waitFor(() => expect(location.hash).toBe("#/inbox"));
      expect(history.length).toBe(depth + 1);
      // AND AN ITEM NOBODY HOLDS says so alone, with its way back.
      location.hash = "#/inbox/ask/c-99";
      await settle();
      expect(screen.getByText(MISSING)).toBeTruthy();
      expect(screen.getByRole("button", { name: "Back to the inbox" })).toBeTruthy();
      expect(screen.queryByRole("navigation", { name: "Inbox" })).toBeNull();
    } finally {
      narrow.restore();
    }
  });
});

describe("the OAuth clients a moved address left behind", () => {
  const uri = "https://crewlet.example.com/webhooks/mcp-oauth";
  const moved = {
    notices: [
      {
        class: "oauth_redirect_moved",
        subject: { kind: "company" },
        title: "Add the new redirect URI to 2 OAuth clients",
        person: `This engine's address changed, so every OAuth sign-in now comes back to ${uri}.`,
        redirect: {
          uri,
          clients: [
            {
              vendor: "module",
              id: "acme-app",
              label: "acme-app",
              uses: [{ name: "acme_club", title: "Acme Club" }],
              redirect: "https://old-tunnel.example.com/webhooks/mcp-oauth",
              at: "2026-01-01T09:00:00Z",
            },
            {
              vendor: "mcp",
              id: "search-client",
              label: "search",
              uses: [{ name: "search", title: "search" }],
              redirect: "https://old-tunnel.example.com/webhooks/mcp-oauth",
              at: "2026-01-01T09:00:00Z",
            },
          ],
        },
        finding: null,
      },
    ],
    unread: [],
  };

  test("its row gives the new URI to copy and each client, linked to where it signs in again", async () => {
    location.hash = "#/inbox/condition/notice-oauth_redirect_moved";
    mount({ answers: { advisor_notices: moved } });
    await settle();
    const pane = document.querySelector<HTMLElement>(".crewlet-reading-pane")!;
    expect(within(pane).getByRole("heading", { name: moved.notices[0]!.title })).toBeTruthy();
    expect(within(pane).getByRole("button", { name: "Copy the new redirect URI" })).toBeTruthy();
    expect(within(pane).getAllByText(uri).length).toBeGreaterThan(0);
    const clients = within(pane).getByRole("list", {
      name: "OAuth clients to add the new redirect URI to",
    });
    expect(clients.textContent).toContain("acme-app");
    expect(clients.textContent).toContain("The app Acme Club signs in as");
    expect(clients.textContent).toContain("last signed in through old-tunnel.example.com");
    expect(within(clients).getByRole("link", { name: "Open Acme Club" }).getAttribute("href")).toBe(
      "#/company/integrations/acme_club",
    );
    expect(within(clients).getByRole("link", { name: "Open search" }).getAttribute("href")).toBe(
      "#/settings/mcp-tools/servers/search?tab=connection",
    );
    expect(pane.textContent).toContain(
      "Clears for each client once it signs in through the new address.",
    );
  });

  test("no row is drawn while no client is left behind", async () => {
    mount({ answers: { advisor_notices: { notices: [], unread: [] } } });
    await settle();
    expect(screen.queryByText(/Add the new redirect URI/)).toBeNull();
  });
});
