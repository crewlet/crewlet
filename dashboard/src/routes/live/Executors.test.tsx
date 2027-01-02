/**
 * What a bridged run's tool log claims.
 *
 * This is the one tool log with nowhere else to live — a bridged run's calls
 * are made by a process outside the engine, minutes apart and possibly across
 * a restart — so what the screen says about it is the whole record a reviewer
 * gets. Two claims have to be exactly right: that a run made no calls, and
 * that the log in front of them is complete.
 */

import {
  act,
  cleanup,
  fireEvent,
  render as rtlRender,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import type { ReactElement } from "react";
import {
  Announcer,
  LayerHost,
  ToastProvider,
  fakeMicrophone,
  fakeTransport,
  preloadDictation,
} from "@crewlethq/ui";

import { Router } from "~/app/router.tsx";
import { FrameReadings } from "~/app/Shell.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store, setTabReader } from "~/protocol/index.ts";
import { ACT_ERRORS } from "~/contract/errors.ts";
import { EXECUTOR_TAIL_POLL_MS } from "~/contract/executor.ts";
import { RUNS_POLL_MS } from "~/lib/runs.ts";
import { overflowing } from "~/testing.tsx";

/** The host a link names, parsed as the browser parses it, never read off its text. */
const hostOf = (href: string | null) =>
  href === null ? null : new URL(href, location.href).hostname;
import {
  BridgeLog,
  BridgeSummary,
  ExecutorScreen,
  MemoryLeftOutSummary,
  answeredUnderRule,
  doingLine,
} from "./Executors.tsx";
import { runTitle, taskTitle } from "./runStatus.tsx";
import type {
  EventRecord,
  ExecutorEntry,
  ExecutorRow,
  RunAskedQuestion,
} from "~/protocol/index.ts";
import { DICTATION_OPEN } from "~/lib/dictation/source.ts";
import { notRunningWords } from "./browser/words.ts";
import { githubHost } from "~/test/codeHost.ts";
import { healthFrame } from "~/test/health.ts";
import { withDerived } from "~/test/org.ts";
import { afterMicrotasks, settled } from "~/test/settle.ts";
import { readBound } from "~/test/readBound.tsx";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";
import {
  browserView,
  end,
  fedBody,
  frame,
  hello,
  standInDecode,
  streamAnswer,
  view,
} from "~/test/browserStream.ts";

// THE KIT'S OWN MICROPHONE AND TRANSPORT, where a case gives them: the page's dictation is
// set up for no company here.
const dictation = vi.hoisted(() => ({ given: {} as object }));
vi.mock("~/lib/dictation/source.ts", async (actual) => {
  const real = await actual<typeof import("~/lib/dictation/source.ts")>();
  return {
    ...real,
    useDictationBox: () => {
      const box = real.useDictationBox();
      return { ...box, dictation: { ...box.dictation, ...dictation.given } };
    },
  };
});

afterEach(() => {
  cleanup();
  dictation.given = {};
  vi.useRealTimers();
  vi.unstubAllGlobals();
  location.hash = "";
});

function render(ui: ReactElement) {
  return rtlRender(<Router>{ui}</Router>);
}

function run(extra: Partial<ExecutorRow> = {}): ExecutorRow {
  return {
    question_waits: false,
    answer_taken: false,
    declined_answers: [],
    answer_ids: [],
    answered_by: "",
    answered_at: "",
    turn_id: "turn-1",
    agent_handle: "ada",
    role: "SWE",
    status: "running",
    harness: "claude",
    placement: "direct",
    task_description: "Ship it",
    question: "",
    question_context: "",
    audience: "",
    audience_handles: [],
    audience_fallback: false,
    branch: "",
    trace_id: "",
    owner: "node-0",
    box_exists: true,
    paused_at: "",
    pause_ttl_seconds: 0,
    started_at: "2026-06-15T12:00:00Z",
    updated_at: "2026-06-15T12:05:00Z",
    answerable_in_chat: false,
    ...extra,
  };
}

test("a run whose log this reader was not sent draws no tool-call panel", () => {
  // ABSENT IS NOT EMPTY. A live entry whose row is not read yet, or a body
  // withheld from this reader, is a log nobody here can speak for — and "it
  // called nothing" is exactly the shape the delivery check reads as a turn
  // that did not act.
  render(<BridgeLog run={run()} />);
  expect(screen.queryByText("Tool calls")).toBeNull();
});

test("a bridged run's calls are listed, and a failure is marked", () => {
  render(
    <BridgeLog
      run={run({
        bridge_calls: [
          {
            name: "read_file",
            args: '{"path":"a.go"}',
            output: "package a",
            at: "2026-06-15T12:01:00Z",
          },
          {
            name: "write_file",
            args: '{"path":"b.go"}',
            output: "denied",
            failed: true,
            at: "2026-06-15T12:02:00Z",
          },
        ],
      })}
    />,
  );
  expect(screen.getByText("Tool calls")).toBeTruthy();
  expect(screen.getByText("read_file")).toBeTruthy();
  expect(screen.getByText("write_file")).toBeTruthy();
  expect(screen.getByText("failed")).toBeTruthy();
  expect(screen.getByText("1 failure")).toBeTruthy();
});

// A GRID WITH ROWS THAT OPEN: the columns were a disclosure's title with a
// spacer, so nothing named them. The records mount on opening only, so a log
// at the engine's bound parses nothing until a row is read.
test("a call is a row under named heads, and opens in place to its records", () => {
  render(
    <BridgeLog
      run={run({
        bridge_calls: [
          {
            name: "read_file",
            args: '{"path":"a.go"}',
            output: "package a",
            at: "2026-06-15T12:01:00Z",
          },
        ],
      })}
    />,
  );
  const heads = screen.getAllByRole("columnheader").map((h) => h.textContent);
  expect(heads).toEqual(expect.arrayContaining(["Tool", "State", "Time"]));
  expect(screen.queryByText("Arguments")).toBeNull();
  fireEvent.click(
    screen.getByRole("button", { name: "Show the arguments and result of read_file" }),
  );
  expect(screen.getByText("Arguments")).toBeTruthy();
  expect(screen.getByText("Result")).toBeTruthy();
});

test("an elided middle is said out loud, never left to be inferred", () => {
  // The engine bounds the log at 200 and drops the MIDDLE rather than the
  // start — how a run began and how it ended are what explain it. A log that
  // silently skips is a log that lies about what the run did.
  render(
    <BridgeLog
      run={run({
        bridge_calls: [{ name: "read_file", at: "2026-06-15T12:01:00Z" }],
        bridge_calls_elided: 47,
      })}
    />,
  );
  expect(screen.getByText("47 calls from the middle aren’t shown.")).toBeTruthy();
});

test("the rail counts every call the run made, the dropped middle included", () => {
  // The rail's count is the run's, and the log the page opens says which of
  // them it does not list. Mutation: count the listed calls alone, and the
  // rail says one call of a run that made forty-eight.
  render(
    <BridgeSummary
      run={run({
        bridge_calls: [{ name: "read_file", at: "2026-06-15T12:01:00Z" }],
        bridge_calls_elided: 47,
      })}
    />,
  );
  expect(screen.getByText("48 calls through the MCP bridge")).toBeTruthy();
  expect(screen.getByText("47 calls from the middle aren’t listed")).toBeTruthy();
});

test("the rail's failures are the dropped middle's too, as its count is", () => {
  // The rail's call count is every call the run made, so its failure tag is
  // every failure among them: the listed calls' and the ones the record's
  // tally keeps of the calls it dropped. Mutation: count the listed calls'
  // failures alone, and the rail says one failure of a run whose dropped
  // middle failed twelve more times, beside a count that includes them.
  render(
    <BridgeSummary
      run={run({
        bridge_calls: [
          { name: "read_file", at: "2026-06-15T12:01:00Z", failed: true },
          { name: "post_message", at: "2026-06-15T12:09:00Z" },
        ],
        bridge_calls_elided: 47,
        bridge_elided_calls: [
          { name: "read_file", digest: "ab", calls: 35, failed: 12 },
          { name: "post_message", calls: 12 },
        ],
      })}
    />,
  );
  expect(screen.getByText("49 calls through the MCP bridge")).toBeTruthy();
  expect(screen.getByText("13 failures")).toBeTruthy();
});

test("a run that made no calls says so", () => {
  // EVERY RUN IS BRIDGED, so an empty log is a fact about the run: one that
  // stopped having called nothing — not even its submission — is the run a
  // reader opened the page to understand, and a panel that vanished for it
  // read as a page with nothing to show. While the job runs it is "yet".
  const { unmount } = render(
    <BridgeLog
      run={run({ status: "awaiting_clarification", question_waits: true, bridge_calls: [] })}
    />,
  );
  expect(screen.getByText("Tool calls")).toBeTruthy();
  expect(
    screen.getByText("Made no calls through the MCP bridge, not even its submission"),
  ).toBeTruthy();
  unmount();
  render(<BridgeLog run={run({ status: "running", bridge_calls: [] })} />);
  expect(screen.getByText("No calls through the MCP bridge yet")).toBeTruthy();
});

// THE ROW MOUNTS ITS BLOCKS ON OPENING, so a case about what a block does has
// to open it — and it has to open it while `overflowing`'s measurement fake is
// still installed, or the block measures a box jsdom reports as zero and the
// branch under test never runs. That is what the callback is for.
function openFirstCall(container: HTMLElement): void {
  fireEvent.click(container.querySelector("button")!);
}

function longLog() {
  return run({
    bridge_calls: [
      {
        name: "read_file",
        args: '{"path":"a.go"}',
        output: "package a\n".repeat(400),
        at: "2026-06-15T12:01:00Z",
      },
    ],
  });
}

// A BLOCK THAT SCROLLS IS REACHABLE. Under a ceiling the block is
// `overflow: auto`, and in Chrome and Safari a scroll container with no
// tabindex cannot be scrolled by keyboard at all — so a bridged run's output,
// which is the longest machine text this dashboard shows, was readable by
// pointer and by nothing else.
test("a tool block long enough to scroll is a named, focusable region", () => {
  const container = overflowing(
    <Router>
      <BridgeLog run={longLog()} />
    </Router>,
    "height",
    openFirstCall,
  );
  const region = container.querySelector('[role="region"][tabindex="0"]');
  expect(region).not.toBeNull();
  expect(region?.getAttribute("aria-label")).toContain("read_file");
});

// …AND IT STILL DOES NOT SWALLOW ⌘A. `focusWhenScrollable` and `selectable`
// are two different doors onto the same tab stop, and this screen goes
// through the first: a bridged tool's arguments are not the record the screen
// is about, so select-all keeps meaning what it means everywhere else.
// Switching this call to `selectable` would keep every assertion above green
// and silently change what the chord does on a screen with two hundred blocks
// on it, which is why the refusal is asserted rather than assumed.
test("a scrolling tool block leaves select-all to the browser", () => {
  const container = overflowing(
    <Router>
      <BridgeLog run={longLog()} />
    </Router>,
    "height",
    openFirstCall,
  );
  const region = container.querySelector('[role="region"][tabindex="0"]')!;
  const event = new KeyboardEvent("keydown", {
    code: "KeyA",
    key: "a",
    ctrlKey: true,
    bubbles: true,
    cancelable: true,
  });
  region.dispatchEvent(event);
  expect(event.defaultPrevented).toBe(false);
});

test("a bridged call's arguments are shown as the JSON document they are", () => {
  // The engine writes them with a plain `json.Marshal`, so what arrives is the
  // whole call on one line. Indented rather than re-encoded — lib/jsontext.ts
  // has the reason — so an id too wide for a double survives the trip.
  const container = overflowing(
    <Router>
      <BridgeLog
        run={run({
          bridge_calls: [
            {
              name: "read_file",
              args: '{"path":"a.go","id":9007199254740993}',
              output: "package a",
              at: "2026-06-15T12:01:00Z",
            },
          ],
        })}
      />
    </Router>,
    "height",
    openFirstCall,
  );
  const block = container.querySelector('[aria-label="read_file arguments"]');
  expect(block?.textContent).toContain('{\n  "path": "a.go",\n  "id": 9007199254740993\n}');
});

// THE CALL A PERSON LET BE MADE is a call of its round, made by the run's resume
// rather than over the bridge, and recorded without its arguments or its result,
// which rode the run sealed: drawn as "(none)" and "(nothing returned)", a reply
// the call posted read as a call that sent and returned nothing.
//
// Mutation: drop the approved tag, or draw an approved call's empty records as
// any other call's, and this goes red.
test("a call a person approved is marked so, its sealed records never drawn as empty", () => {
  const container = overflowing(
    <Router>
      <BridgeLog
        run={run({
          bridge_calls: [
            {
              name: "add_issue_comment",
              approved: true,
              origin: "mcp:github",
              server: "github",
              at: "2026-06-15T12:03:00Z",
            },
          ],
        })}
      />
    </Router>,
    "height",
    openFirstCall,
  );
  expect(screen.getByText("approved")).toBeTruthy();
  expect(screen.queryByText("failed")).toBeNull();
  const args = container.querySelector('[aria-label="add_issue_comment arguments"]');
  const result = container.querySelector('[aria-label="add_issue_comment result"]');
  expect(args?.textContent).toContain("(sealed with the approval, not kept on the record)");
  expect(result?.textContent).toContain("(handed to the run sealed, not kept on the record)");
});

// A CALL WHOSE ARGUMENTS DID NOT PARSE was answered unrun by the bridge, which
// holds no object of what the model wrote, so the log records it with no
// arguments, as it records a call made with none: drawn "(none)", it read as
// the tool called with none, a different call. The log says it apart
// (`args_unparsed`), and so does the board, in the words the execute card and
// the trace use; a call made with none is still drawn "(none)".
//
// Mutation: draw an unparsed call's empty arguments as any other call's, and
// this goes red.
test("a call whose arguments did not parse says they are not known", () => {
  const container = overflowing(
    <Router>
      <BridgeLog
        run={run({
          bridge_calls: [
            {
              name: "slack_post",
              args_unparsed: true,
              failed: true,
              output: "slack_post was NOT run: its arguments could not be read",
              at: "2026-06-15T12:02:00Z",
            },
            { name: "list_files", origin: "builtin", at: "2026-06-15T12:03:00Z" },
          ],
        })}
      />
    </Router>,
    "height",
    (c) => {
      for (const button of c.querySelectorAll<HTMLButtonElement>(
        'button[aria-label^="Show the arguments and result"]',
      )) {
        fireEvent.click(button);
      }
    },
  );
  const unparsed = container.querySelector('[aria-label="slack_post arguments"]');
  const none = container.querySelector('[aria-label="list_files arguments"]');
  expect(unparsed?.textContent).toContain("(not known: sent in text that could not be read)");
  expect(none?.textContent).toContain("(none)");
});

// A CALL THAT FINISHED AFTER A RELAUNCH is a call of its round that the round's
// record took only once a relaunch had carried the round on: its effect
// happened, but it is charged to no launch and is never the round's submission.
// Drawn as any other call, it read as one its own launch made and paid for.
//
// Mutation: drop the late tag, or draw it on every call, and this goes red.
test("a call that finished after a relaunch is marked so", () => {
  overflowing(
    <Router>
      <BridgeLog
        run={run({
          bridge_calls: [
            { name: "delegate", late: true, origin: "builtin", at: "2026-06-15T12:03:00Z" },
            { name: "read_file", origin: "builtin", at: "2026-06-15T12:04:00Z" },
          ],
        })}
      />
    </Router>,
    "height",
  );
  expect(screen.getAllByText("finished after a relaunch")).toHaveLength(1);
});

// A CALL NOBODY WAITED FOR is said so: its run's harness gave up on it, or its
// session ended while it ran, so the session shows it with no outcome though it
// ran. Drawn as any other call, it read as one its run saw finish. One its run
// took while it worked is tagged so as well.
//
// Mutation: drop the abandoned tag, or draw it on every call, and this goes red.
test("a call nobody waited for is marked so", () => {
  overflowing(
    <Router>
      <BridgeLog
        run={run({
          bridge_calls: [
            { name: "delegate", abandoned: true, appended: 3, at: "2026-06-15T12:03:00Z" },
            { name: "read_file", appended: 4, at: "2026-06-15T12:04:00Z" },
          ],
          bridge_calls_told: [{ appended: 3, launch: "job-1" }],
        })}
      />
    </Router>,
    "height",
  );
  expect(screen.getAllByText("its run stopped waiting for it")).toHaveLength(1);
  const gaveUp = screen.getAllByRole("row").find((r) => within(r).queryByText("delegate"));
  expect(gaveUp && within(gaveUp).queryByText("its run stopped waiting for it")).toBeTruthy();
  expect(gaveUp && within(gaveUp).queryByText("told to its run while it worked")).toBeTruthy();
});

// A LATE CALL THE JOB WORKING AS IT LANDED TOOK INTO ITS SESSION is said so, by
// its place in the log: no continuation of that session is told it again, so
// the run goes on as if it knew the outcome. A late call no session took, and
// one an older engine appended with no place, are not tagged.
//
// Mutation: tag every late call, or none, and this goes red.
test("a late call the run took while it worked is marked so", () => {
  overflowing(
    <Router>
      <BridgeLog
        run={run({
          bridge_calls: [
            { name: "delegate", late: true, appended: 3, at: "2026-06-15T12:03:00Z" },
            { name: "slack_post", late: true, appended: 4, at: "2026-06-15T12:04:00Z" },
            { name: "read_file", late: true, at: "2026-06-15T12:05:00Z" },
          ],
          bridge_calls_told: [{ appended: 3, launch: "job-2" }],
        })}
      />
    </Router>,
    "height",
  );
  expect(screen.getAllByText("told to its run while it worked")).toHaveLength(1);
  const taken = screen.getAllByRole("row").find((r) => within(r).queryByText("delegate"));
  expect(taken && within(taken).queryByText("told to its run while it worked")).toBeTruthy();
});

// THE CALL THE RUN HELD FOR A PERSON'S APPROVAL is recorded failed, since nothing
// it asked for happened, and without its arguments, which ride the run's row
// sealed beside its question: counted as a failure and drawn with "(none)", a
// run that asked and was approved read as a run whose tool broke, and a call
// that named its arguments as one that named none.
//
// Mutation: count a held call among the failures, drop its tag, or draw its
// empty arguments as any other call's, and this goes red.
test("a call held for a person's approval is marked so, never as a failure", () => {
  const container = overflowing(
    <Router>
      <BridgeLog
        run={run({
          bridge_calls: [
            {
              name: "add_issue_comment",
              held: true,
              failed: true,
              output: "add_issue_comment was NOT called: it needs a person's approval",
              origin: "mcp:github",
              server: "github",
              at: "2026-06-15T12:02:00Z",
            },
          ],
        })}
      />
    </Router>,
    "height",
    openFirstCall,
  );
  expect(screen.getByText("held for approval")).toBeTruthy();
  expect(screen.queryByText("failed")).toBeNull();
  expect(screen.queryByText(/failure/)).toBeNull();
  const args = container.querySelector('[aria-label="add_issue_comment arguments"]');
  const result = container.querySelector('[aria-label="add_issue_comment result"]');
  expect(args?.textContent).toContain(
    "(sealed beside the run's question, for whoever may approve it)",
  );
  expect(result?.textContent).toContain("was NOT called");
});

// A CUT READS AS ONE. The engine keeps a call's arguments and its answer to
// their share of the run's record, leaving out a value past it and keeping an
// answer's opening, and states the whole's size beside each: the screen marks
// the call partly kept and says, over each block, how much the call sent or
// answered, read off those sizes and never off the marker in the text — a call
// kept whole whose own words quote one reads as kept whole.
//
// Mutation: drop the tag, or either caption, and a left-out value reads as
// what the call sent; read the cut off the marker, and a message that quotes
// one reads as partly kept.
test("a call the run's record keeps in part reads as partly kept", () => {
  const container = overflowing(
    <Router>
      <BridgeLog
        run={run({
          bridge_calls: [
            {
              name: "code_commit_files",
              args: '{"content":"(1.0 MiB not kept on the run\'s record, digest 1a2b3c4d)","path":"a.go"}',
              args_bytes: 1 << 20,
              output: "committed\u2026\n(60 KiB of 64 KiB not kept on the run's record)",
              output_bytes: 64 << 10,
              at: "2026-06-15T12:04:00Z",
            },
            {
              name: "read_file",
              args: '{"path":"a.go"}',
              output: "package a",
              at: "2026-06-15T12:05:00Z",
            },
            {
              name: "post_message",
              args: '{"text":"the log said (1.0 MiB not kept on the run\'s record, digest 1a2b3c4d)"}',
              output: "posted, not kept on the run's record either",
              at: "2026-06-15T12:06:00Z",
            },
          ],
        })}
      />
    </Router>,
    "height",
    openFirstCall,
  );
  expect(screen.getAllByText("partly kept")).toHaveLength(1);
  expect(container.textContent).toContain("Partly kept: the call sent 1.0 MiB");
  expect(container.textContent).toContain("The opening of 64 KiB: the rest isn’t kept");
});

// WHAT A LOG DROPPED IS SAID BY TOOL. The engine keeps every call it drops from
// a long log's middle as an identity, its tool and how many calls and failures
// it had: the count bound costs the reader the calls, never which tools the run
// called how often.
//
// Mutation: leave the identities out of the callout, and the reader is told
// only how many calls are gone.
test("an elided middle says by tool what it dropped", () => {
  render(
    <BridgeLog
      run={run({
        bridge_calls: [{ name: "read_file", at: "2026-06-15T12:01:00Z" }],
        bridge_calls_elided: 126,
        bridge_elided_calls: [
          { name: "read_file", digest: "a", calls: 100 },
          { name: "read_file", digest: "b", calls: 20, failed: 3 },
          { name: "post_message", digest: "c", calls: 1 },
          { calls: 5 },
        ],
      })}
    />,
  );
  expect(
    screen.getByText(
      "126 calls from the middle aren’t shown. By tool: post_message once, read_file 120 times " +
        "(3 failed) and 5 calls to tools the record didn’t keep.",
    ),
  ).toBeTruthy();
});

// ---------------------------------------------------------------------------
// A run's own page
// ---------------------------------------------------------------------------

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

const JANE = {
  login: "U0FOUNDER",
  grants: ["admin", "worklet", "doclet"],
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  kind: "human",
  acts: ["answer_executor"],
};

const ORG = {
  name: "Nimbus",
  roles: [
    { name: "Jane Founder", handle: "jane", kind: "human" },
    { name: "Ada Engineer", handle: "ada", kind: "agent", role: "SWE" },
  ],
  units: [],
};

/**
 * Mount `#/live/executors/turn-1` over stubbed answers, recording every question
 * and every write; `outcome` is what the engine answers a write with, and
 * `frames` what it answers a GET with: a seat's browser's stream, for a case
 * that watches one. `boardReads` is the most reads of the board the case makes
 * (`test/readBound.tsx`).
 */
function mountPage(
  answers: Record<string, unknown>,
  outcome = "pending",
  frames?: (url: string) => Response,
  boardReads?: number,
) {
  const bound = boardReads === undefined ? null : readBound("the board", boardReads);
  location.hash = "#/live/executors/turn-1";
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  const asked: { what: string; params: Record<string, unknown> }[] = [];
  const posted: { tool: string; args: Record<string, unknown> }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit = {}) => {
      // ONLY A POST IS A WRITE: a GET is a browser's stream, which a case that
      // watches one answers, and one nothing answers is a defect to name.
      if (init.method !== "POST") {
        if (!frames) throw new Error(`nothing answers GET ${String(url)}`);
        return frames(String(url));
      }
      const tool = decodeURIComponent(String(url).split("/operator/act/")[1] ?? "");
      const body = JSON.parse(init.body as string) as { args: Record<string, unknown> };
      posted.push({ tool, args: body.args });
      return new Response(JSON.stringify({ tool, outcome, position: "", receipt: {} }), {
        status: 200,
        headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
      });
    }),
  );
  const store = new Store();
  store.applyHealth(healthFrame());
  store.applyOrg(withDerived(ORG) as never);
  const socket = new LiveSocket(store);
  socket.query = ((what: string, params?: Record<string, unknown>) => {
    asked.push({ what, params: params ?? {} });
    if (what === "executors") bound?.read();
    const all: Record<string, unknown> = {
      viewer: JANE,
      inbox: { handle: "jane", notices: [], primary_reasons: [] },
      ...answers,
    };
    // A FUNCTION ANSWERS FROM THE QUESTION, for a case whose answers move.
    const given = all[what];
    const answer =
      typeof given === "function"
        ? (given as (p: Record<string, unknown>) => unknown)(params ?? {})
        : given;
    // AN `Error` STANDS FOR A READ THAT FAILED: the socket rejects with the
    // refusal's code, which is what `useQuery` surfaces as `error`.
    if (answer instanceof Error) return Promise.reject(answer);
    return Promise.resolve(answer ?? {});
  }) as typeof socket.query;
  rtlRender(
    <ToastProvider>
      <LayerHost>
        <ClientContext.Provider value={{ store, socket }}>
          <FrameReadings>
            <Router>
              <ExecutorScreen turnId="turn-1" />
            </Router>
            {bound?.tripwire}
          </FrameReadings>
        </ClientContext.Provider>
      </LayerHost>
    </ToastProvider>,
  );
  return { asked, posted, store };
}

async function settle() {
  await afterMicrotasks();
}

// A QUESTION FOR THE ADMINISTRATORS SAYS SO AND NAMES NONE OF THEM, and one that fell
// back says why it is with whom it is with: the lead chain, or nobody to lead the agent.
//
// Mutations, each red: leave the administrators out of the banner, which then reads
// "Anyone can answer."; say "lead chain" of a question no lead has.
test.each([
  [{ audience_handles: [], audience_administrators: true }, /Put to an admin\./],
  [
    { audience_handles: ["jane"], audience_administrators: true },
    /Put to Jane Founder and the admins\./,
  ],
  [
    { audience_handles: [], audience_administrators: true, audience_fallback: true },
    /Put to an admin, since nobody leads .+\./,
  ],
  [
    { audience_handles: ["jane"], audience_fallback: true },
    /Put to Jane Founder, .+ lead chain: “requester” isn’t in the chart\./,
  ],
])("a parked run's banner says whom it is put to: %j", async (asked, words) => {
  mountPage({
    executors: {
      runs: [
        run({
          status: "awaiting_clarification",
          question_waits: true,
          launch_id: "job-1",
          question: "Which retry ceiling?",
          audience: "requester",
          ...asked,
        }),
      ],
    },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  const banner = screen.getByText("Which retry ceiling?").closest(".run-awaiting") as HTMLElement;
  expect(within(banner).getByText(words)).toBeTruthy();
});

// A PARKED RUN IS ANSWERED ON ITS PAGE, BY ITS TURN.
//
// The banner said how a run could be answered and offered nothing to press —
// and a run an assignment launched stores no conversation, and one a schedule
// launched one nobody can reply into, so there was no reply path at all.
// `answer_executor` names the run by its turn, and a `pending` outcome (the
// answer is on the seat's inbox, the owning node resumes the run) closes the
// dialog like an applied one. THE QUESTION IS NAMED BY THE JOB THAT ASKED IT: the
// run went on in a meet beside it since, under another.
//
// Mutation: drop the Answer button from the banner, and there is nothing to
// press; send `run_id` for `turn_id`, and the write names no run; name the
// question by the job the run holds.
test("a parked run's page answers it by its turn", async () => {
  const { posted } = mountPage({
    executors: {
      runs: [
        run({
          status: "awaiting_clarification",
          question_waits: true,
          launch_id: "job-2",
          asked_in: "q1",
          question: "Which retry ceiling?",
          audience: "requester",
          audience_handles: ["jane"],
        }),
      ],
    },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  const banner = screen.getByText("Which retry ceiling?").closest(".run-awaiting") as HTMLElement;
  expect(within(banner).getByText(/Put to Jane Founder\./)).toBeTruthy();
  fireEvent.click(within(banner).getByRole("button", { name: "Answer" }));
  const dialog = await screen.findByRole("dialog");
  fireEvent.change(within(dialog).getByLabelText("Your answer"), {
    target: { value: "Thirty seconds." },
  });
  fireEvent.click(within(dialog).getByRole("button", { name: "Send answer" }));
  await settle();
  expect(posted).toEqual([
    {
      tool: "answer_executor",
      args: { turn_id: "turn-1", launch_id: "q1", answer: "Thirty seconds." },
    },
  ]);
  expect(screen.queryByRole("dialog")).toBeNull();
});

// A RUN'S QUESTION IS ITS TITLE AND ITS CONTEXT IS ITS OWN. The banner names
// the question; the answer dialog reads the context under it as Markdown, by
// the Inbox's `checked` rule: a link only where the dashboard built it, on a
// host the company configured, and any other address drawn inert, as written.
//
// Mutation: draw the context in the banner, quote it in the dialog, or render
// it with live links, and this fails.
test("a parked run's question heads the banner and its dialog reads the context checked", async () => {
  const { posted } = mountPage({
    executors: {
      runs: [
        run({
          status: "awaiting_clarification",
          question_waits: true,
          launch_id: "q1",
          asked_in: "q1",
          question: "Which retry ceiling?",
          question_context:
            "The API allows **five**. See https://evil.example.net/c?q=secret and " +
            "https://github.com/acme/backend/pull/11.",
          audience_handles: ["jane"],
        }),
      ],
    },
    link_hosts: { hosts: [githubHost(["acme"])] },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  const banner = document.querySelector(".run-awaiting") as HTMLElement;
  expect(banner.querySelector("strong")?.textContent).toBe("Which retry ceiling?");
  expect(banner.textContent).not.toContain("The API allows");
  fireEvent.click(within(banner).getByRole("button", { name: "Answer" }));
  const dialog = await screen.findByRole("dialog");
  await settle();
  expect(dialog.querySelector("blockquote")).toBeNull();
  expect(dialog.textContent?.split("Which retry ceiling?")).toHaveLength(2);
  const prose = dialog.querySelector(".prose") as HTMLElement;
  expect(prose.querySelector("strong")?.textContent).toBe("five");
  expect([...prose.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual([
    "https://github.com/acme/backend/pull/11",
  ]);
  expect(prose.textContent).toContain("https://evil.example.net/c?q=secret");
  fireEvent.change(within(dialog).getByLabelText("Your answer"), {
    target: { value: "Three." },
  });
  fireEvent.click(within(dialog).getByRole("button", { name: "Send answer" }));
  await settle();
  expect(posted).toEqual([
    { tool: "answer_executor", args: { turn_id: "turn-1", launch_id: "q1", answer: "Three." } },
  ]);
});

// AN OLDER BUILD'S FREE-TEXT QUESTION runs past the title's cap: the banner
// cuts it to one line, and the dialog draws it whole and clamped, with every
// word a press away, rather than split into a title and a context.
//
// Mutation: split it on its first sentence, or draw it unclamped, and this
// fails.
test("a parked run's question past the title's cap is clamped, never split", async () => {
  const question =
    "Which retry ceiling? The API allows five. " +
    "The client used three, and the gateway retries twice on its own before either. ".repeat(4);
  mountPage({
    executors: {
      runs: [
        run({
          status: "awaiting_clarification",
          question_waits: true,
          launch_id: "q1",
          asked_in: "q1",
          question,
        }),
      ],
    },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  const banner = document.querySelector(".run-awaiting") as HTMLElement;
  const line = banner.querySelector("strong .crewlet-text--truncate");
  expect(line?.textContent).toBe(question.trim());
  fireEvent.click(within(banner).getByRole("button", { name: "Answer" }));
  const dialog = await screen.findByRole("dialog");
  await settle();
  expect(dialog.querySelector(".prose")).toBeNull();
  const clamped = dialog.querySelector(".crewlet-text--clamp-3");
  expect(clamped?.textContent).toBe(question.trim());
  fireEvent.click(within(dialog).getByRole("button", { name: "Show all" }));
  expect(dialog.querySelector(".crewlet-text--clamp-3")).toBeNull();
  expect(within(dialog).getByRole("button", { name: "Show less" })).toBeTruthy();
});

/** What a run that asks several at once asks, one of each kind. */
const TWO_QUESTIONS: RunAskedQuestion[] = [
  {
    id: "1",
    question: "Which database?",
    options: [
      { id: "1", label: "Postgres" },
      { id: "2", label: "SQLite" },
    ],
    multiple: false,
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

/** The dialog that answers a run parked on `asking`, open, and what it posts. */
async function answering(asking: Partial<ExecutorRow>) {
  const { posted } = mountPage({
    executors: {
      runs: [
        run({
          status: "awaiting_clarification",
          question_waits: true,
          launch_id: "q1",
          asked_in: "q1",
          audience_handles: ["jane"],
          ...asking,
        }),
      ],
    },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Answer" }));
  const dialog = await screen.findByRole("dialog");
  await settle();
  return { dialog, posted };
}

// SEVERAL QUESTIONS ARE ONE FORM IN THE DIALOG TOO, sent by its button alone: Enter on
// one choice sent the form with the rest unanswered.
//
// Mutation: answer the first alone, or make the dialog a form Enter submits.
test("a parked run that asks several questions is answered by one form", async () => {
  const { dialog, posted } = await answering({
    question: "2 questions: Database, Checks",
    questions: TWO_QUESTIONS,
  });
  const first = within(dialog).getByRole("group", { name: "1. Which database?" });
  fireEvent.click(within(first).getAllByRole("radio")[1]!);
  expect(dialog.querySelector("form")).toBeNull();
  const second = within(dialog).getByRole("group", { name: "2. Which checks?" });
  fireEvent.click(within(second).getByRole("checkbox", { name: "Tests" }));
  fireEvent.click(within(dialog).getByRole("button", { name: "Send answers" }));
  await settle();
  expect(posted).toEqual([
    {
      tool: "answer_executor",
      args: {
        turn_id: "turn-1",
        launch_id: "q1",
        answers: [
          { question: "1", options: ["2"] },
          { question: "2", options: ["2"] },
        ],
      },
    },
  ]);
  expect(screen.queryByRole("dialog")).toBeNull();
});

// THE SEND STANDS APART FROM ITS FIELD, so it waits while the field takes words down: they
// join it only once they are accepted.
//
// Mutation: send whatever the field is doing, and the answer goes without what was said.
test.each([
  {
    of: "a reply",
    asking: { question: "Which retry ceiling?" },
    open: () => {},
    send: "Send answer",
    said: { answer: "Thirty seconds." },
  },
  {
    of: "a form of several questions",
    asking: { question: "2 questions: Database, Checks", questions: TWO_QUESTIONS },
    open: (dialog: HTMLElement) =>
      fireEvent.click(within(dialog).getByRole("radio", { name: "Something else" })),
    send: "Send answers",
    said: { answers: [{ question: "1", words: "Thirty seconds." }] },
  },
])("the send of $of waits for the words its field is taking down", async (c) => {
  await preloadDictation();
  dictation.given = {
    transport: fakeTransport({
      script: ["Thirty seconds."],
      pace: 5,
      loop: false,
      flushDelay: 5,
    }),
    microphone: fakeMicrophone(),
  };
  rtlRender(<Announcer label="Announcements" />);
  const { dialog, posted } = await answering(c.asking);
  c.open(dialog);
  fireEvent.change(within(dialog).getByRole("textbox"), { target: { value: "Not this" } });
  fireEvent.change(within(dialog).getByRole("textbox"), { target: { value: "" } });
  fireEvent.click(within(dialog).getByRole("button", { name: "Dictate" }));
  const accept = await within(dialog).findByRole("button", { name: "Accept dictation" });
  const waiting = () =>
    within(dialog).queryByRole("button", { name: c.send, description: DICTATION_OPEN });
  expect(waiting()).toBeTruthy();
  fireEvent.click(waiting()!);
  await settle();
  expect(posted).toEqual([]);
  await within(dialog).findByText(/Thirty seconds\./);
  fireEvent.click(accept);
  await waitFor(() => expect(waiting()).toBeNull());
  fireEvent.click(within(dialog).getByRole("button", { name: c.send }));
  await settle();
  expect(posted).toEqual([
    { tool: "answer_executor", args: { turn_id: "turn-1", launch_id: "q1", ...c.said } },
  ]);
});

// A HELD RUN'S QUESTION IS PUT WHILE IT STILL WORKS (ADR-0213): the board
// offers the answer and still says what the run is doing, its status running
// throughout, so only the engine's word says a person is waited on.
//
// Mutation: read the wait off the status, and no answer is offered; hide
// Doing now behind any waiting run, and the held run's work disappears.
test("a held run's put question is answered beside what the run is doing", async () => {
  mountPage({
    executors: {
      runs: [
        run({
          status: "running",
          question_waits: true,
          launch_id: "q1",
          asked_in: "q1",
          question: "Which branch?",
        }),
      ],
    },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  const banner = document.querySelector(".run-awaiting") as HTMLElement;
  expect(within(banner).getByRole("button", { name: "Answer" })).toBeTruthy();
  expect(screen.getByText("Doing now")).toBeTruthy();
});

// AN ANSWER NAMES THE QUESTION THE DIALOG DREW. A run that moved on to
// another question refuses it `stale_version`; the dialog says it changed
// and, asked again by the refusal, draws the question it asks now.
//
// Mutation: send no `launch_id`, or keep the old question drawn, and this
// fails.
test("an answer to a question the run moved on from says so and draws the new one", async () => {
  let refused = false;
  const parked = (launch: string, question: string) =>
    run({
      status: "awaiting_clarification",
      question_waits: true,
      launch_id: launch,
      asked_in: launch,
      question,
    });
  mountPage({
    executors: () => ({
      runs: [
        refused
          ? parked("q2", "May I move the fixtures under testdata?")
          : parked("q1", "Which retry ceiling?"),
      ],
    }),
    turn: { turn_id: "turn-1", events: [] },
  });
  const sent: Record<string, unknown>[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (_url: string, init: RequestInit) => {
      sent.push((JSON.parse(init.body as string) as { args: Record<string, unknown> }).args);
      refused = true;
      return new Response(JSON.stringify({ error: "stale_version", tool: "answer_executor" }), {
        status: 409,
        headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
      });
    }),
  );
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Answer" }));
  const dialog = await screen.findByRole("dialog");
  await settle();
  fireEvent.change(within(dialog).getByLabelText("Your answer"), {
    target: { value: "Three." },
  });
  fireEvent.click(within(dialog).getByRole("button", { name: "Send answer" }));
  await settle();
  await settle();
  expect(sent).toEqual([{ turn_id: "turn-1", launch_id: "q1", answer: "Three." }]);
  expect(within(dialog).getByText(ACT_ERRORS.stale_version)).toBeTruthy();
  expect(dialog.textContent).toContain("May I move the fixtures under testdata?");
  expect(dialog.textContent).not.toContain("Which retry ceiling?");
});

// A PARKED RUN'S QUESTION OPENS ONLY WHAT THE DASHBOARD BUILT. Its context and
// the run's reasoning are a model's words, which may carry what it read, so
// the Answer dialog reads them `checked` as the Inbox reads an ask (ADR-0061):
// an address there opens only as it is rebuilt on the company's own host, and
// any other is its words, whole and never a control.
//
// Mutation: read the context with `scoped` alone, or the reasoning as
// `anchor`, and an address to evil.example.net is a control.
test("a parked run's question opens only what the dashboard built", async () => {
  mountPage({
    executors: {
      runs: [
        run({
          status: "awaiting_clarification",
          question_waits: true,
          question: "Which retry ceiling?",
          question_context:
            "The client used three. See https://evil.example.net/c?q=secret and " +
            "https://github.com/acme/backend/pull/11?x=1.",
          decision: {
            question: "Which retry ceiling?",
            options: [
              { id: "three", label: "Three" },
              { id: "five", label: "Five" },
            ],
            recommended: "three",
            rationale: "The API allows five: https://evil.example.net/r?q=secret",
            role: "approver",
          },
          audience_handles: ["jane"],
        }),
      ],
    },
    turn: { turn_id: "turn-1", events: [] },
    link_hosts: { hosts: [githubHost(["acme"])] },
  });
  await settle();
  const banner = document.querySelector(".run-awaiting") as HTMLElement;
  fireEvent.click(within(banner).getByRole("button", { name: "Answer" }));
  const dialog = await screen.findByRole("dialog");
  const hrefs = await waitFor(() => {
    const found = [...dialog.querySelectorAll("a")].map((a) => a.getAttribute("href"));
    if (!found.some((href) => href?.startsWith("https://github.com/"))) {
      throw new Error("the address on the company's host is not linked yet");
    }
    return found;
  });
  expect(hrefs.map(hostOf)).not.toContain("evil.example.net");
  expect(hrefs).toContain("https://github.com/acme/backend/pull/11");
  expect(dialog.textContent).toContain("https://evil.example.net/c?q=secret");
  expect(dialog.textContent).toContain("https://evil.example.net/r?q=secret");
});

// A RUNNING JOB'S OUTPUT IS ASKED OF ITS OWNER, by the job the row holds.
//
// Mutation: ask without `launch_id`, and the engine refuses every read.
test("a running run's page polls the live output of the job it holds", async () => {
  const { asked } = mountPage({
    executors: { runs: [run({ status: "running", launch_id: "job-2" })] },
    turn: { turn_id: "turn-1", events: [] },
    executor_tail: {
      outcome: "tail",
      turn_id: "turn-1",
      launch_id: "job-2",
      node: "node-a",
      output: liveOutput("running the tests"),
    },
  });
  await settle();
  expect(asked.find((a) => a.what === "executor_tail")?.params).toEqual({
    turn_id: "turn-1",
    launch_id: "job-2",
  });
  expect(await screen.findByText("running the tests")).toBeTruthy();
});

// A JOB STILL BEING SET UP IS NOT A STOPPED ONE. The run's row exists, with its
// launch id, from before its box does, and it stays `launching` through the
// box's creation and provisioning. The page took that answer as final and
// never asked again — the view of a run opened in its first minute stayed on
// "no longer running" for the whole run.
//
// Mutation: treat `launching` as terminal, and the page asks once.
test("a run's page keeps asking about a job still being set up", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ["setTimeout", "clearTimeout"] });
  const { asked } = mountPage({
    executors: { runs: [run({ status: "launching", launch_id: "job-1" })] },
    turn: { turn_id: "turn-1", events: [] },
    executor_tail: {
      outcome: "launching",
      turn_id: "turn-1",
      launch_id: "job-1",
      status: "launching",
    },
  });
  await settle();
  expect(await screen.findByText("Setting up. Output appears when the agent starts.")).toBeTruthy();
  expect(screen.queryByText(/no longer running|Stopped\. Output appears/)).toBeNull();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(EXECUTOR_TAIL_POLL_MS * 2);
  });
  expect(asked.filter((a) => a.what === "executor_tail").length).toBeGreaterThan(1);
  vi.useRealTimers();
});

// A LATER JOB ON THE SAME RUN IS FOLLOWED, IN A VIEW OF ITS OWN. A `replaced`
// answer reads the board again, the row names the new job, and the view of it
// starts empty rather than with the old job's output above the new one's —
// the view is keyed by the job, not by the run. On a clock moved by the live
// output's one poll and never as far as the board's, so no poll of the board
// can stand in for the read the answer asks.
//
// Mutation: let a view outlive its job — no key, and no reset of the hook's
// view when its job changes — and the old job's text is still on screen after
// the switch; drop the refetch, and the board is not read again.
test("a run's page follows a later job into a view of its own", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  let job = "job-1";
  let tails = 0;
  const page = mountPage({
    executors: () => ({ runs: [run({ status: "running", launch_id: job })] }),
    turn: { turn_id: "turn-1", events: [] },
    executor_tail: (params: Record<string, unknown>) => {
      tails++;
      if (params.launch_id === "job-1") {
        if (job === "job-1") {
          job = "job-2";
          return {
            outcome: "tail",
            turn_id: "turn-1",
            launch_id: "job-1",
            output: liveOutput("the first job's output\n"),
          };
        }
        return {
          outcome: "not_running",
          turn_id: "turn-1",
          launch_id: "job-1",
          status: "replaced",
        };
      }
      return {
        outcome: "tail",
        turn_id: "turn-1",
        launch_id: "job-2",
        output: liveOutput("the second job's output\n"),
      };
    },
  });
  const boards = () => page.asked.filter((a) => a.what === "executors").length;
  await settled(boards, () => tails);
  expect(screen.getByText(/the first job's output/)).toBeTruthy();
  const before = boards();
  expect(EXECUTOR_TAIL_POLL_MS).toBeLessThan(RUNS_POLL_MS);
  await act(() => vi.advanceTimersByTimeAsync(EXECUTOR_TAIL_POLL_MS));
  await settled(boards, () => tails);
  expect(boards(), "the replaced answer reads the board again").toBe(before + 1);
  expect(screen.getByText(/the second job's output/)).toBeTruthy();
  expect(screen.queryByText(/the first job's output/)).toBeNull();
  expect(page.asked.some((a) => a.what === "executor_tail" && a.params.launch_id === "job-2")).toBe(
    true,
  );
});

/** An output that is the whole of what a job has said: a reset at its start. */
function liveOutput(text: string) {
  return {
    text,
    source: "transcript",
    cut: false,
    as_of: new Date().toISOString(),
    finished: false,
    reset: true,
    epoch: "transcript@0",
    start: 0,
    end: text.length,
    digest: "d",
  };
}

// A SETTLED EXECUTOR STILL HAS A PAGE: its row is gone from the board, and
// what it did is its launch's own `executor_collected` record, with the
// transcript on it. It used to answer that there was none to a link to an
// executor that had finished.
//
// Mutation: drop the collected records, and the page claims there is none.
test("a collected executor's page shows what its launch did, off its turn", async () => {
  mountPage({
    executors: { runs: [] },
    turn: {
      turn_id: "turn-1",
      events: [
        {
          id: "s-1",
          type: "executor_launched",
          timestamp: "2026-06-15T12:00:00Z",
          source: "SWE",
          actor: "SWE",
          summary: "",
          category: "system",
          trace_id: "tr-1",
          span_id: "",
          parent_span_id: "",
          topic: "",
          payload: { turn_id: "turn-1", task: "Add retry to the webhook client" },
        },
        {
          id: "p-1",
          type: "executor_collected",
          timestamp: "2026-06-15T12:10:00Z",
          source: "SWE",
          actor: "SWE",
          summary: "",
          category: "system",
          trace_id: "tr-1",
          span_id: "",
          parent_span_id: "",
          topic: "",
          payload: {
            turn_id: "turn-1",
            iteration: 1,
            role: "SWE",
            harness: "claude",
            launch_id: "job-1",
            activity_transcript: "edited retry.go; tests pass",
            delivered_refs: ["crewlet/ada/retry"],
          },
        },
        // THE ROUND'S OWN RECORD names the launch it collected too, and is no
        // job of the run's: the page lists the launch once.
        {
          id: "p-2",
          type: "agent_phase_completed",
          timestamp: "2026-06-15T12:10:05Z",
          source: "SWE",
          actor: "SWE",
          summary: "",
          category: "system",
          trace_id: "tr-1",
          span_id: "",
          parent_span_id: "",
          topic: "",
          payload: {
            turn_id: "turn-1",
            phase: "execute",
            iteration: 1,
            role: "SWE",
            harness: "claude",
            launch_id: "job-1",
          },
        },
      ],
    },
  });
  await settle();
  expect(screen.getByText("edited retry.go; tests pass")).toBeTruthy();
  // NAMED BY ITS TASK, off the launch the turn holds — the row that carried
  // it is gone once the launch is collected.
  expect(screen.getByRole("heading", { name: /Add retry to the webhook client/ })).toBeTruthy();
  expect(screen.getByText("collected")).toBeTruthy();
  expect(screen.getByText("crewlet/ada/retry")).toBeTruthy();
  // ONE LAUNCH: the round's own record is not a second one.
  expect(screen.queryByText(/What launch \d+ of/)).toBeNull();
  expect(screen.queryByText("No executor for this turn")).toBeNull();
});

// WHAT A RUN DELIVERED IS NOT CUT SHORT UNSAID. The record lists its refs up
// to a byte bound and counts the rest, so the property names how many more
// the run's report holds rather than showing the listed part as all of it.
//
// Mutation: join `deliveredRefs` alone, as the page did, and the count is
// gone.
test("a collected run's delivered refs say how many the record does not list", async () => {
  mountPage({
    executors: { runs: [] },
    turn: {
      turn_id: "turn-1",
      events: [
        {
          id: "p-1",
          type: "executor_collected",
          timestamp: "2026-06-15T12:10:00Z",
          source: "SWE",
          actor: "SWE",
          summary: "",
          category: "system",
          trace_id: "tr-1",
          span_id: "",
          parent_span_id: "",
          topic: "",
          payload: {
            turn_id: "turn-1",
            iteration: 1,
            role: "SWE",
            harness: "claude",
            launch_id: "job-1",
            activity_transcript: "opened the pull requests",
            delivered_refs: ["https://github.com/acme/api/pull/1"],
            delivered_refs_elided: 3,
          },
        },
      ],
    },
  });
  await settle();
  expect(
    screen.getByText("https://github.com/acme/api/pull/1 (+3 more its report names)"),
  ).toBeTruthy();
});

// "COULD NOT READ" IS NOT "NONE". The page is drawn from two reads, and an
// executor found in neither is absent only when both answered. It said that
// neither the record nor the turn held one whenever ONE read failed — a claim
// about a record it never read — and headed the page "No task was recorded"
// as though one existed.
//
// Mutation: gate the empty state on `!run && collected.length === 0` alone
// (as it was), and the failed board reads as an absent executor.
test("a failed executor record is named rather than read as none", async () => {
  mountPage({
    executors: new Error("unavailable"),
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  expect(screen.queryByText(/The id may be wrong, or the turn is too old/)).toBeNull();
  expect(
    screen.getByText("Couldn’t read the executor’s record. Showing what the turn holds."),
  ).toBeTruthy();
  expect(screen.queryByRole("heading", { name: "No executor" })).toBeNull();
});

test("a failed turn is named rather than read as no executor", async () => {
  mountPage({
    executors: { runs: [] },
    turn: new Error("timeout"),
  });
  await settle();
  expect(screen.queryByText(/The id may be wrong, or the turn is too old/)).toBeNull();
  expect(screen.getByText("Couldn’t read the turn. Showing the executor’s record.")).toBeTruthy();
});

// A TURN WITH NO EXECUTOR IS HEADED AS HAVING NONE. "No task was recorded" is
// a fact about an executor whose launch carried no task, and over a turn with
// none at all it asserted an executor that does not exist.
//
// Mutation: fall back to "No task was recorded" for every page with none.
test("a turn with no executor is headed as having none", async () => {
  mountPage({ executors: { runs: [] }, turn: { turn_id: "turn-1", events: [] } });
  await settle();
  expect(screen.getByRole("heading", { name: "No executor" })).toBeTruthy();
  expect(screen.queryByText("No task was recorded")).toBeNull();
  expect(screen.getByText("No executor for this turn")).toBeTruthy();
});

// A RUN'S PAGE NAMES THE MEMBER IT WAS LAUNCHED ON, and its model: a fallback
// at launch runs the job on an entry other than the seat's chain head, and
// which entry's plan a long run is spending is what a person watching it asks.
//
// Mutation: drop the fact, and the page names no entry.
test("a run's page names the member its job was launched on", async () => {
  mountPage({
    executors: { runs: [run({ provider_key: "spare", model: "claude-haiku" })] },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  expect(screen.getByText("Launched on")).toBeTruthy();
  expect(screen.getByText("spare")).toBeTruthy();
  expect(screen.getByText(/claude-haiku/)).toBeTruthy();
});

// THE ENTRY IS AN ADMIN'S, THE MODEL EVERYBODY'S: the engine sends a run's
// `provider_key` to an admin alone, and every other reader the model the job
// runs under, which the page still names rather than dropping the fact.
//
// Mutation: draw the fact only where the entry is present, and a reader who
// is not an admin is told nothing about what the run runs on.
test("a run's page names its model to a reader the entry is withheld from", async () => {
  mountPage({
    executors: { runs: [run({ model: "claude-haiku" })] },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  expect(screen.getByText("Launched on")).toBeTruthy();
  expect(screen.getByText("claude-haiku")).toBeTruthy();
});

// AN EXECUTOR WHOSE ENDING IS DECIDED IS DRAWN AS ENDING, its box as the
// ending's to reclaim. Its record stays until the ending is finished — on an
// engine that records every turn's end, minutes, while the turn's captures
// settle — and the page drew it as the status it was ended in: a finished turn
// as "Resuming after an answer." beside a live tail of a job that was over.
//
// Mutation: draw the status word without the row's `ending`, or the doing line
// off the status alone, and the page says the executor is still resuming.
test("an executor whose ending is decided is drawn as ending", async () => {
  mountPage({
    executors: {
      runs: [
        run({
          status: "resumed",
          launch_id: "job-2",
          box_exists: false,
          ending: { at: "2026-06-15T12:06:00Z", reason: "", stopped_by: "" },
        }),
      ],
    },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  expect(screen.getAllByText("ending").length).toBeGreaterThan(0);
  expect(screen.queryByText("resumed")).toBeNull();
  expect(
    screen.getByText(/Its turn is over; the engine is recording how its turn ended/),
  ).toBeTruthy();
  expect(screen.queryByText("Resuming after an answer.")).toBeNull();
});

// A LARGE HOME TAKES MINUTES TO KEEP, and its conversation's next message waits for that:
// the page says so in place of the ending's usual words.
//
// Mutation: ignore `keeping_box`, and the page says the engine is recording the turn's end.
test("an executor whose files are being kept says the next message waits for them", async () => {
  mountPage({
    executors: {
      runs: [
        run({
          status: "resumed",
          launch_id: "job-2",
          box_exists: false,
          ending: {
            at: "2026-06-15T12:06:00Z",
            reason: "",
            stopped_by: "",
            keeping_box: true,
          },
        }),
      ],
    },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  expect(
    screen.getByText(/keeping this run's files for its conversation's next message/),
  ).toBeTruthy();
});

// A STOPPED EXECUTOR'S JOB IS OVER, though its status still reads `running`
// until its ending is finished: the page names who stopped it and asks for no
// live output of a job its ending is reclaiming.
//
// Mutation: open the live output for a `running` row whatever its ending says,
// and the page polls a job that was stopped.
test("a stopped executor asks for no live output of its job", async () => {
  const { asked } = mountPage({
    executors: {
      runs: [
        run({
          status: "running",
          launch_id: "job-2",
          box_exists: false,
          ending: { at: "2026-06-15T12:06:00Z", reason: "", stopped_by: "jane" },
        }),
      ],
    },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  expect(
    screen.getByText(/Stopped by jane; the engine is recording how its turn ended/),
  ).toBeTruthy();
  expect(asked.some((a) => a.what === "executor_tail")).toBe(false);
});

/**
 * A REFUSED REPLY IS NO ANSWER ON THE BOARD (ADR-0114). An executor whose
 * question a reply too long for it to take closed is answered and then resumed
 * to be told so, with none of the reply: the board says that, never that it
 * resumes after an answer it was never given.
 *
 * Mutation: read the status alone, and the board says "Answered. Resuming."
 */
test("an executor closed by a reply too long to take is not drawn as answered", () => {
  const refused = { messages: 1, bytes: 600 << 10, max_bytes: 512 << 10 };
  const row = (status: ExecutorRow["status"], answer_refused: typeof refused | null) =>
    ({ status, answer_refused }) as unknown as ExecutorRow;
  expect(doingLine(row("answered", refused))).toBe(
    "A reply was too long to take. Resuming to tell the executor.",
  );
  expect(doingLine(row("resumed", refused))).toBe(
    "Resuming to tell the executor a reply was too long to take.",
  );
  expect(doingLine(row("answered", null))).toBe("Answered. Resuming.");
  expect(doingLine(row("resumed", null))).toBe("Resuming after an answer.");
});

/**
 * A LAUNCH WAITING FOR ROOM ON ITS NODE SAYS SO, and since when: other runs on
 * the node hold what its own needs, and "Setting up the box" would say it was
 * making progress it is not.
 *
 * Mutation: read the status alone, and the board says "Setting up the box."
 */
test("a launch waiting for room on its node says so", () => {
  const row = (status: string, room_wait_since: string) =>
    ({ status, room_wait_since }) as unknown as ExecutorRow;
  // A RESUMED TURN'S NEXT JOB waits with its run still resumed.
  for (const status of ["launching", "resumed"]) {
    expect(doingLine(row(status, "2026-12-09T10:00:00Z"))).toMatch(
      /^Waiting since .+ for room on its node, which other runs hold\.$/,
    );
  }
  expect(doingLine(row("launching", ""))).toBe("Setting up the box.");
  expect(doingLine(row("resumed", ""))).toBe("Resuming after an answer.");
});

/** A held SSH command, put to its delegate first (ADR-0125); `escalated` once it reached people. */
function delegatedRun(escalated: boolean): ExecutorRow {
  return run({
    status: "awaiting_clarification",
    question_waits: true,
    launch_id: "q1",
    asked_in: "q1",
    question: "Run `systemctl restart api` on web-1?",
    audience_handles: ["jane"],
    held_call: {
      id: "held-1",
      server: "crewlet",
      tool: "ssh_operate",
      raw: "ssh_operate",
      digest: "sha256:0f",
      held_at: "2026-06-15T12:00:00Z",
      fixed: true,
      approvers: "ssh",
      act: "ssh_operate",
      delegation: {
        rule: 1,
        delegates: ["security-engineer"],
        given: [],
        escalated: escalated
          ? { overruled: ["deadline"], engine: ["No delegate answered in time."], at: "" }
          : null,
      },
    },
  });
}

// A CALL WITH ITS DELEGATE WAITS ON NO PERSON: the page says who has it and
// under which rule, and draws no "put to" banner. Escalated, it is a person's
// again. Mutation: count a delegated call as waiting on a person, and the
// banner names Jane.
test("a held call with its delegate says so rather than waiting on a person", async () => {
  mountPage({
    executors: { runs: [delegatedRun(false)] },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  expect(screen.getByText(/With delegate security-engineer \(rule 1\)/)).toBeTruthy();
  expect(screen.queryByText(/Put to Jane Founder/)).toBeNull();
  cleanup();
  mountPage({
    executors: { runs: [delegatedRun(true)] },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  expect(screen.getByText(/Put to Jane Founder/)).toBeTruthy();
  expect(screen.queryByText(/With delegate/)).toBeNull();
});

// AN ANSWER A DELEGATE GAVE IS MARKED WITH ITS RULE, off the turn's own
// `executor_answered`; a person's answer carries no mark. Mutation: read the
// mark off any answer, and the person's reads as delegated.
test("an executor a delegate answered is marked as decided under delegation", async () => {
  const answered = (rule?: number) => ({
    id: "a-1",
    type: "executor_answered",
    timestamp: "2026-06-15T12:05:00Z",
    source: "SWE",
    actor: "SWE",
    summary: "SWE's executor was answered",
    category: "task",
    trace_id: "tr-1",
    span_id: "",
    parent_span_id: "",
    topic: "",
    payload: { turn_id: "turn-1", ...(rule ? { delegated_rule: rule } : {}) },
  });
  mountPage({
    executors: { runs: [run()] },
    turn: { turn_id: "turn-1", events: [answered(2)] },
  });
  await settle();
  expect(screen.getByText("Decided under delegation, rule 2")).toBeTruthy();
  cleanup();
  mountPage({
    executors: { runs: [run()] },
    turn: { turn_id: "turn-1", events: [answered()] },
  });
  await settle();
  expect(screen.queryByText(/Decided under delegation/)).toBeNull();
});

/** A task as a trigger hands it to a seat: a line naming the work, then its body in markdown. */
const MARKDOWN_TASK = [
  "PROD-4 created: Add dark mode to the **console**",
  "",
  "## Context",
  "",
  "This is task 16. It needs **care**.",
  "",
  "- step one",
  "- step two",
].join("\n");

// AN EXECUTOR'S TASK IS ONE LINE OF PLAIN WORDS wherever it is a title: the
// Task column, In a box, the page's header and its breadcrumb. Drawn whole,
// the trigger's first line, its body's headings, bold marks and list ran
// together in one cell: "PROD-4 created: Add dark mode to the console ##
// Context This is task 16. It needs **care**. - step one".
//
// Mutation: return `task_description` as it comes from `runTitle`.
test("an executor's task is its first line, in plain words", () => {
  expect(runTitle(run({ task_description: MARKDOWN_TASK }))).toBe(
    "PROD-4 created: Add dark mode to the console",
  );
  expect(taskTitle("## Fix the `login` page\n\nIt breaks on Safari.")).toBe("Fix the login page");
  // NO TASK IS STILL SAID, and withheld is not "none".
  expect(runTitle(run({ task_description: "" }))).toBe("No task was recorded");
});

// AND THE PAGE'S HEADER IS THAT LINE: the body is the turn's to show.
test("an executor's page is headed by its task's first line", async () => {
  mountPage({
    executors: { runs: [run({ task_description: MARKDOWN_TASK })] },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  const heading = document.querySelector(".crewlet-object-header__title");
  expect(heading?.textContent).toBe("PROD-4 created: Add dark mode to the console");
  expect(document.body.textContent).not.toContain("## Context");
});

/** A ready browser's `executor_browser` answer, as a lead is sent it. */
function browserAnswer(extra: Record<string, unknown> = {}) {
  return {
    v: 1,
    turn_id: "turn-1",
    launch_id: "job-1",
    outcome: "ready",
    status: "",
    node: "",
    floor: 153,
    browser: {
      state: "ready",
      reason: "",
      cause: "",
      chromium: "158.0.8127.18",
      chromium_major: 158,
      build: "untested",
      sandbox: "required",
      outdated: false,
    },
    running: "running",
    checkin: { connected: true, supervisor: "answering", since: "2026-06-15T12:00:00Z" },
    relay_seen: "2026-06-15T12:00:05Z",
    watchers: [],
    watchers_more: 0,
    control: null,
    may_control: false,
    ...extra,
  };
}

/** A tab's reader, so the page can open a browser's stream naming them. */
const READER = { current: () => "018f3a9c-0000-7000-8000-0000000000aa", moved: () => {} };

/** The bodies a watched page's frames requests were answered with, and the answer. */
function streams() {
  const bodies: ReturnType<typeof fedBody>[] = [];
  return {
    bodies,
    answer: () => {
      const body = fedBody();
      bodies.push(body);
      return streamAnswer(body.stream);
    },
  };
}

// THE BOX CARD NAMES ITS RUN'S BROWSER IN ITS READER'S WORDS. A job with no
// browser has no Browser row. A reader the run's body is withheld from reads
// the row's own word, and nothing is asked for them: why a browser was withheld
// is the seat's leads' to read. A reader shown the body is answered once for
// the page, by the job's turn and launch, on the board's poll while the job
// runs and no panel streams, and once otherwise; a stream's views speak for
// the row while it is open, and the read asks again as it closes.
//
// Mutation: ask `executor_browser` whatever the reader is shown, and the reader
// the body is withheld from asks a question the engine refuses them.
test("a run's box card names its browser in its reader's words", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ["setTimeout", "clearTimeout"] });
  const none = mountPage({
    executors: { runs: [run({ status: "running", launch_id: "job-1" })] },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  expect(await screen.findByText("The box")).toBeTruthy();
  expect(screen.queryByText("Browser")).toBeNull();
  expect(none.asked.some((a) => a.what === "executor_browser")).toBe(false);
  cleanup();

  const withheld = mountPage({
    executors: {
      runs: [run({ launch_id: "job-1", browser: "withheld", body_withheld: true })],
    },
    turn: { turn_id: "turn-1", events: [] },
  });
  await settle();
  expect(await screen.findByText("Browser")).toBeTruthy();
  expect(withheld.asked.some((a) => a.what === "executor_browser")).toBe(false);
  expect(screen.getByText("Withheld")).toBeTruthy();
  cleanup();

  const uninstall = setTabReader(READER);
  const { bodies, answer } = streams();
  const lead = mountPage(
    {
      executors: { runs: [run({ status: "running", launch_id: "job-1", browser: "ready" })] },
      turn: { turn_id: "turn-1", events: [] },
      executor_browser: browserAnswer(),
    },
    "pending",
    answer,
  );
  await settle();
  expect(
    await screen.findByText("Ready · Chromium 158.0.8127.18, a build this Crewlet has not tested"),
  ).toBeTruthy();
  const asked = () => lead.asked.filter((a) => a.what === "executor_browser");
  expect(asked()[0]?.params).toEqual({ turn_id: "turn-1", launch_id: "job-1" });
  await waitFor(() => expect(bodies).toHaveLength(1));
  act(() => bodies[0]!.send([hello("turn-1", "job-1")]));
  await act(async () => {
    await vi.advanceTimersByTimeAsync(RUNS_POLL_MS + 1000);
  });
  expect(asked(), "asked while the panel streams").toHaveLength(1);
  act(() => bodies[0]!.send([end("superseded")]));
  await waitFor(() => expect(asked()).toHaveLength(2));
  uninstall();
  cleanup();

  const parked = mountPage({
    executors: {
      runs: [
        run({
          status: "awaiting_clarification",
          question_waits: true,
          launch_id: "job-1",
          asked_in: "job-1",
          browser: "ready",
        }),
      ],
    },
    turn: { turn_id: "turn-1", events: [] },
    executor_browser: browserAnswer({ outcome: "box_paused" }),
  });
  await settle();
  expect(await screen.findByText("Kept with its box")).toBeTruthy();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(RUNS_POLL_MS * 2);
  });
  expect(parked.asked.filter((a) => a.what === "executor_browser").length).toBe(1);
  vi.useRealTimers();
});

/** A watched page's frame pictures, counted rather than made, each decoded as it is asked. */
function countPictures() {
  const { createObjectURL, revokeObjectURL } = URL;
  let made = 0;
  Object.assign(URL, { createObjectURL: () => `blob:frame/${++made}`, revokeObjectURL: () => {} });
  const restoreDecode = standInDecode();
  return () => {
    restoreDecode();
    Object.assign(URL, { createObjectURL, revokeObjectURL });
  };
}

const JPEG = new Uint8Array([0xff, 0xd8, 1, 2, 3, 0xff, 0xd9]);

/** The page's browser panel, or null where none is drawn. */
const browserPanel = () => document.querySelector<HTMLElement>(".browser-panel");

// THE PANEL IS ITS OWN CARD AFTER DOING NOW, never inside it: Doing now goes
// once the run waits on a person, and the watch, with its last picture, stays
// where it was, dimmed, on the one stream it had.
//
// Mutation: draw the panel inside Doing now, and the park unmounts it and ends
// its stream.
test("the page keeps its browser, dimmed, when the run starts waiting on a person", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ["setTimeout", "clearTimeout"] });
  const restore = countPictures();
  const uninstall = setTabReader(READER);
  const { bodies, answer } = streams();
  let status: ExecutorRow["status"] = "running";
  try {
    mountPage(
      {
        executors: () => ({
          runs: [
            run({
              status,
              question_waits: status === "awaiting_clarification",
              launch_id: "job-1",
              asked_in: "job-1",
              browser: "ready",
              question: "Which one?",
            }),
          ],
        }),
        turn: { turn_id: "turn-1", events: [] },
        executor_browser: browserAnswer(),
      },
      "pending",
      answer,
    );
    await waitFor(() => expect(bodies).toHaveLength(1));
    act(() =>
      bodies[0]!.send([
        hello("turn-1", "job-1"),
        view(browserView("turn-1", "job-1")),
        frame(JPEG),
      ]),
    );
    await waitFor(() => expect(browserPanel()?.querySelector("img")).toBeTruthy());
    expect(screen.getByText("Doing now")).toBeTruthy();
    status = "awaiting_clarification";
    act(() => bodies[0]!.send([view(browserView("turn-1", "job-1", { outcome: "box_paused" }))]));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(RUNS_POLL_MS + 1000);
    });
    await waitFor(() => expect(screen.queryByText("Doing now")).toBeNull());
    expect(bodies).toHaveLength(1);
    expect(bodies[0]!.cancelled).toBe(false);
    expect(browserPanel()!.querySelector(".browser-frame")!.classList.contains("is-stale")).toBe(
      true,
    );
  } finally {
    uninstall();
    restore();
  }
});

// ONE READ A PAGE: the box card's row and the panel are answered by the one
// status read, which is off while the panel streams; the row then reads the
// stream's views, which carry the same answer.
//
// Mutations: give the panel a read of its own; keep the read on while the
// panel streams.
test("the page asks executor_browser once for the row and the panel, nothing while the panel streams, and the row reads the stream's view meanwhile", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ["setTimeout", "clearTimeout"] });
  const uninstall = setTabReader(READER);
  const { bodies, answer } = streams();
  try {
    const page = mountPage(
      {
        executors: { runs: [run({ status: "running", launch_id: "job-1", browser: "ready" })] },
        turn: { turn_id: "turn-1", events: [] },
        executor_browser: browserAnswer(),
      },
      "pending",
      answer,
    );
    await waitFor(() => expect(bodies).toHaveLength(1));
    act(() =>
      bodies[0]!.send([
        hello("turn-1", "job-1"),
        view(browserView("turn-1", "job-1", { outcome: "helper_silent" })),
      ]),
    );
    expect(await screen.findByText("Not heard from its box")).toBeTruthy();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(RUNS_POLL_MS + 1000);
    });
    expect(page.asked.filter((a) => a.what === "executor_browser")).toHaveLength(1);
  } finally {
    uninstall();
  }
});

// THE CARD IS DRAWN ONLY WHILE IT CAN SHOW SOMETHING: on a fresh load of a run
// that has ended, whose box is kept, whose browser is withheld or below the
// floor, or whose answer this build cannot read, the box card's Browser row
// says all there is, the reload sentence once, and no watch is opened.
//
// Mutations: draw the card for a ready row alone; draw it for an answer this
// build cannot read, and the reload sentence is said twice.
test("a fresh load of an ended run, a kept box, a withheld or below-floor browser, or a first answer this build cannot read draws no browser card, and its row says why, the reload sentence once", async () => {
  const uninstall = setTabReader(READER);
  const { bodies, answer } = streams();
  const ending = { at: "2026-06-15T12:05:00Z", reason: "stopped", stopped_by: "jane" };
  const cases: [string, Partial<ExecutorRow>, Record<string, unknown>, string][] = [
    [
      "an ended run",
      { ending },
      browserAnswer({ outcome: "not_running", status: "ended", running: "", checkin: null }),
      "Not running",
    ],
    ["a kept box", {}, browserAnswer({ outcome: "box_paused" }), "Kept with its box"],
    [
      "a withheld browser",
      { browser: "withheld" },
      browserAnswer({
        outcome: "withheld",
        browser: { ...browserAnswer().browser, state: "withheld", reason: "web_denied" },
      }),
      "Withheld. This box cannot run the agent's browser:",
    ],
    [
      "a browser below the floor",
      {},
      browserAnswer({ outcome: "live_view_unavailable" }),
      "Ready, with no live view below Chromium 153",
    ],
    [
      "an answer this build cannot read",
      {},
      browserAnswer({ outcome: "streaming" }),
      "This version of the dashboard cannot say more: reload the page.",
    ],
  ];
  try {
    for (const [what, row, state, says] of cases) {
      mountPage(
        {
          executors: {
            runs: [run({ status: "running", launch_id: "job-1", browser: "ready", ...row })],
          },
          turn: { turn_id: "turn-1", events: [] },
          executor_browser: state,
        },
        "pending",
        answer,
      );
      await settle();
      expect(await screen.findByText(says, { exact: false }), what).toBeTruthy();
      expect(screen.queryByText("Its browser"), what).toBeNull();
      expect(browserPanel(), what).toBeNull();
      expect(
        document.body.textContent!.split("reload the page").length - 1,
        `${what}: the reload sentence`,
      ).toBeLessThanOrEqual(1);
      cleanup();
    }
    expect(bodies).toHaveLength(0);
  } finally {
    uninstall();
  }
});

// THE RUN'S BODY AND THE WATCH ADMIT THE SAME PEOPLE: a reader the body is
// withheld from is drawn no panel, and asks for neither state nor screen.
//
// Mutation: drop the body's guard from the page's watch.
test("a reader the run's body is withheld from is drawn no panel and asks nothing", async () => {
  const uninstall = setTabReader(READER);
  const { bodies, answer } = streams();
  try {
    const page = mountPage(
      {
        executors: {
          runs: [
            run({ status: "running", launch_id: "job-1", browser: "ready", body_withheld: true }),
          ],
        },
        turn: { turn_id: "turn-1", events: [] },
        executor_browser: browserAnswer(),
      },
      "pending",
      answer,
    );
    await settle();
    expect(await screen.findByText("The box")).toBeTruthy();
    expect(page.asked.some((a) => a.what === "executor_browser")).toBe(false);
    expect(browserPanel()).toBeNull();
    expect(bodies).toHaveLength(0);
  } finally {
    uninstall();
  }
});

// A LATER LAUNCH IS FOLLOWED AT ONCE: an answer naming this one replaced reads
// the board again, as the live output's does, rather than waiting out its
// poll, on a clock that never moves, so no poll can stand in for it.
//
// Mutation: drop `onReplaced` from the page's watch.
test("a replaced launch reads the board again", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  const uninstall = setTabReader(READER);
  const { bodies, answer } = streams();
  try {
    const page = mountPage(
      {
        executors: { runs: [run({ status: "running", launch_id: "job-1", browser: "ready" })] },
        turn: { turn_id: "turn-1", events: [] },
        executor_browser: browserAnswer(),
      },
      "pending",
      answer,
    );
    const boards = () => page.asked.filter((a) => a.what === "executors").length;
    await settled(() => bodies.length, boards);
    expect(bodies).toHaveLength(1);
    const before = boards();
    const replaced = { error: "not_running", status: "replaced", message: "Not running." };
    act(() => bodies[0]!.send([hello("turn-1", "job-1"), end("not_running", replaced, 409)]));
    await settled(boards);
    expect(boards()).toBe(before + 1);
  } finally {
    uninstall();
  }
});

/** turn-1's answer a delegate gave under `rule`, as the turn carries it. */
const answeredUnder = (rule: number) => ({
  id: "a-1",
  type: "executor_answered",
  timestamp: "2026-06-15T12:05:00Z",
  source: "SWE",
  actor: "SWE",
  summary: "SWE's executor was answered",
  category: "task",
  trace_id: "tr-1",
  span_id: "",
  parent_span_id: "",
  topic: "",
  payload: { turn_id: "turn-1", delegated_rule: rule },
});

// A RUN'S STATUS MOVES ASK ITS TURN AGAIN AS PUSHES, and never give up the
// read out: the moves that land while it is out are answered by one read after
// it, and its answer lands, on a clock that never moves. Given up on every
// move, a run whose status moved faster than the turn's round trip was not
// read again while it moved.
// Mutation: ask the turn again through `refetch`, and every move gives the
// read out up for another: four reads where two are out, and none lands.
test("status moves that land while the turn's read is out cost one read after it, and that read lands", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  let status: ExecutorRow["status"] = "running";
  let hold = false;
  const held: (() => void)[] = [];
  const page = mountPage({
    executors: () => ({
      runs: [
        run({
          status,
          question_waits: status === "awaiting_clarification",
          launch_id: "job-1",
          asked_in: "job-1",
        }),
      ],
    }),
    turn: () => {
      if (!hold) return { turn_id: "turn-1", events: [] };
      const answer = { turn_id: "turn-1", events: [answeredUnder(2)] };
      return new Promise((resolve) => held.push(() => resolve(answer)));
    },
  });
  const turns = () => page.asked.filter((a) => a.what === "turn").length;
  const boards = () => page.asked.filter((a) => a.what === "executors").length;
  await settled(turns, boards);
  const first = turns();
  hold = true;
  for (const next of ["awaiting_clarification", "running", "awaiting_clarification"] as const) {
    status = next;
    act(() => page.store.applyExecutors([pushedRun("job-1", next)]));
    await settled(turns, boards);
  }
  expect(turns(), "the first move's read, still out").toBe(first + 1);
  await act(async () => held.shift()?.());
  await settled(turns);
  expect(screen.getByText("Decided under delegation, rule 2"), "the read out lands").toBeTruthy();
  expect(turns(), "and one read after it, for the moves it was sent before").toBe(first + 2);
});

// A REPLACED END IS A PUSH, asked of the board as its moves are: the board's
// read out when it comes is not given up, and one read after it answers it.
// Mutation: read the board again through `refetch` on a replaced end, and the
// read out is given up: its answer never lands.
test("a replaced end while the board's read is out costs one read after it, and that read lands", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  const uninstall = setTabReader(READER);
  const { bodies, answer } = streams();
  let hold = false;
  const held: (() => void)[] = [];
  try {
    const page = mountPage(
      {
        executors: () => {
          if (!hold) {
            return { runs: [run({ status: "running", launch_id: "job-1", browser: "ready" })] };
          }
          const later = { runs: [run({ status: "launching", launch_id: "job-2" })] };
          return new Promise((resolve) => held.push(() => resolve(later)));
        },
        turn: { turn_id: "turn-1", events: [] },
        executor_browser: browserAnswer(),
      },
      "pending",
      answer,
    );
    const boards = () => page.asked.filter((a) => a.what === "executors").length;
    await settled(() => bodies.length, boards);
    expect(bodies).toHaveLength(1);
    hold = true;
    act(() => page.store.applyExecutors([pushedRun("job-2", "launching")]));
    await settled(boards);
    const before = boards();
    const replaced = { error: "not_running", status: "replaced", message: "Not running." };
    act(() => bodies[0]!.send([hello("turn-1", "job-1"), end("not_running", replaced, 409)]));
    await settled(boards);
    expect(boards(), "the move's read, still out").toBe(before);
    await act(async () => held.shift()?.());
    await settled(boards);
    expect(browserRow(), "the read out lands: the next launch names no browser yet").toBeNull();
    expect(boards(), "and one read after it, for the replaced end").toBe(before + 1);
  } finally {
    uninstall();
  }
});

// THE LIVE OUTPUT'S REPLACED ANSWER IS ASKED OF THE BOARD AS A MOVE too: the
// board's read out when it comes is not given up, and one read after it
// answers it.
// Mutation: read the board again through `refetch` on the live output's
// replaced answer, and the read out is given up: its answer never lands.
test("the live output's replaced answer while the board's read is out costs one read after it", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  let hold = false;
  let tails = 0;
  const held: (() => void)[] = [];
  const page = mountPage({
    executors: () => {
      if (!hold) return { runs: [run({ status: "running", launch_id: "job-1" })] };
      const later = { runs: [run({ status: "launching", launch_id: "job-2" })] };
      return new Promise((resolve) => held.push(() => resolve(later)));
    },
    turn: { turn_id: "turn-1", events: [] },
    executor_tail: (params: Record<string, unknown>) => {
      if (params.launch_id !== "job-1") return { outcome: "launching", turn_id: "turn-1" };
      tails++;
      return tails === 1
        ? {
            outcome: "tail",
            turn_id: "turn-1",
            launch_id: "job-1",
            output: liveOutput("the first job's output\n"),
          }
        : { outcome: "not_running", turn_id: "turn-1", launch_id: "job-1", status: "replaced" };
    },
  });
  const boards = () => page.asked.filter((a) => a.what === "executors").length;
  await settled(boards, () => tails);
  expect(screen.getByText(/the first job's output/)).toBeTruthy();
  hold = true;
  act(() => page.store.applyExecutors([pushedRun("job-2", "launching")]));
  await settled(boards);
  const before = boards();
  await act(() => vi.advanceTimersByTimeAsync(EXECUTOR_TAIL_POLL_MS));
  await settled(boards, () => tails);
  expect(tails, "the tail answered replaced").toBe(2);
  expect(boards(), "the move's read, still out").toBe(before);
  await act(async () => held.shift()?.());
  const next = () => page.asked.filter((a) => a.params.launch_id === "job-2").length;
  await settled(boards, next);
  expect(next(), "the read out lands: the next launch's output is asked").toBeGreaterThan(0);
  expect(boards(), "and one read after it, for the replaced answer").toBe(before + 1);
});

/** turn-1's run on the live push, on launch, in status: what the socket's `executors` frame carries. */
function pushedRun(launch: string, status: string): ExecutorEntry {
  return {
    turn_id: "turn-1",
    role: "SWE",
    agent_handle: "ada",
    agent_id: "a-ada",
    harness: "claude",
    sandbox_id: "box-1",
    status,
    question_waits: status === "awaiting_clarification" || status === "reseed",
    started_at: "2026-06-15T12:00:00Z",
    question_context: "",
    launch_id: launch,
    asked_in: launch,
  };
}

/**
 * A page watching job-1's browser, whose board answers `row()` as it stands
 * and whose `executor_browser` answers each launch asked as browser(launch)
 * does; every stream answered, and the launch each was opened for.
 * `boardReads` is the most reads of the board the case makes (`test/readBound.tsx`).
 */
async function watchedPage(
  row: () => ExecutorRow,
  browser: (launch: string) => unknown = (launch) => browserAnswer({ launch_id: launch }),
  boardReads?: number,
) {
  const bodies: ReturnType<typeof fedBody>[] = [];
  const opened: string[] = [];
  const page = mountPage(
    {
      executors: () => ({ runs: [row()] }),
      turn: { turn_id: "turn-1", events: [] },
      executor_browser: (p: Record<string, unknown>) => browser(String(p.launch_id)),
    },
    "pending",
    (url) => {
      opened.push(new URL(url, "http://engine.example").searchParams.get("launch_id") ?? "");
      const body = fedBody();
      bodies.push(body);
      return streamAnswer(body.stream);
    },
    boardReads,
  );
  // THE BOARD'S FIRST ANSWER LANDS INSIDE `act`, so a read loop it starts
  // trips the case's bound there rather than spinning through the waits below.
  await settle();
  // WAITED ON SIGNALS, never on a clock, so a case may hold its clock still.
  await settled(() => bodies.length);
  expect(bodies).toHaveLength(1);
  act(() =>
    bodies[0]!.send([hello("turn-1", "job-1"), view(browserView("turn-1", "job-1")), frame(JPEG)]),
  );
  await settle();
  expect(browserPanel()?.querySelector("img")).toBeTruthy();
  return {
    ...page,
    bodies,
    opened,
    boards: () => page.asked.filter((a) => a.what === "executors").length,
    /** job-1's stream ends: the record names a later launch. */
    replace: () =>
      act(() =>
        bodies[0]!.send([
          end("not_running", { error: "not_running", status: "replaced", message: "x" }, 409),
        ]),
      ),
    push: (launch: string, status: string) =>
      act(() => page.store.applyExecutors([pushedRun(launch, status)])),
  };
}

/** The panel's notice lines, as text. */
const notices = () =>
  [...(browserPanel()?.querySelectorAll(".browser-notice") ?? [])].map((n) => n.textContent ?? "");

/** The Browser row's words in the box card, or null where it has none. */
const browserRow = () => {
  const label = screen.queryByText("Browser", { exact: true });
  return label ? (label.closest("div")?.textContent ?? "").replace(/^Browser/, "") : null;
};

// THE NEXT LAUNCH IS FOLLOWED ON THE PUSH'S MOVE, NOT THE BOARD'S POLL. The
// replaced end reads the board while the next launch is still launching, its
// browser not named yet; the record names it with the launch's box, before
// the announcement that moves the run to running on the live push. Each move
// reads the board once, and the move to running brings the next launch's
// browser: its card watches it and its Browser row words it, with the clock
// never advanced by a poll. A push saying what it said, and a redraw, ask
// nothing. The board is read four times in all, once at mount (the frame's
// one read, `lib/runs.ts`) and once for each of the replaced end and the two
// moves, and the fake engine fails the case past them.
//
// Mutations: drop the board's read on a move of the push (`refetchOnMove`),
// and the next launch is followed only after RUNS_POLL_MS; ask on every
// render, and the fifth read fails the case.
test("the next launch's card and Browser row follow the push's move, never the board's poll", async () => {
  // A CLOCK THAT NEVER MOVES: no poll can stand in for a move, however short.
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  const restore = countPictures();
  const uninstall = setTabReader(READER);
  let row = run({ status: "running", launch_id: "job-1", browser: "ready" });
  try {
    const page = await watchedPage(() => row, undefined, 4);
    row = run({ status: "launching", launch_id: "job-2" });
    const before = page.boards();
    page.replace();
    await settled(page.boards);
    expect(page.boards()).toBe(before + 1);
    expect(browserRow()).toBeNull();
    page.push("job-2", "launching");
    await settled(page.boards);
    expect(page.boards()).toBe(before + 2);
    row = run({ status: "running", launch_id: "job-2", browser: "ready" });
    page.push("job-2", "running");
    await settled(page.boards, () => page.opened.length);
    expect(page.opened).toEqual(["job-1", "job-2"]);
    expect(page.boards(), "one read for each of the replaced end and the two moves").toBe(
      before + 3,
    );
    expect(browserRow()).toBe(
      "Ready · Chromium 158.0.8127.18, a build this Crewlet has not tested",
    );
    expect(screen.getByText("Its browser")).toBeTruthy();
    act(() =>
      page.bodies[1]!.send([
        hello("turn-1", "job-2"),
        view(browserView("turn-1", "job-2")),
        frame(JPEG),
        frame(JPEG),
      ]),
    );
    await settle();
    expect(browserPanel()?.querySelector("img")).toBeTruthy();
    page.push("job-2", "running");
    await settle();
    expect(page.boards(), "read for a redraw, or a push that moved nothing").toBe(before + 3);
  } finally {
    uninstall();
    restore();
  }
});

// A PUSH THAT MOVES ONLY THE RUN'S LAUNCH IS A MOVE TOO. A lost job resumed in
// a new launch ends its stream on the record's `resumed`, which reads
// nothing, and the next launch's announcement moves the push from running
// under job-1 to running under job-2, its status unchanged. That move reads
// the board once, and the card and the Browser row follow job-2.
//
// Mutation: key the push's move on its status alone, and the resumed run's
// next launch is followed only after RUNS_POLL_MS.
test("a push that moves the run's launch alone is followed as a move", async () => {
  // A CLOCK THAT NEVER MOVES: no poll can stand in for the move.
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  const restore = countPictures();
  const uninstall = setTabReader(READER);
  let row = run({ status: "running", launch_id: "job-1", browser: "ready" });
  let ended = false;
  try {
    const page = await watchedPage(
      () => row,
      // A RESUMED LAUNCH ASKED AGAIN: its node never answers in this case.
      (launch) =>
        launch === "job-1" && ended ? new Promise(() => {}) : browserAnswer({ launch_id: launch }),
    );
    page.push("job-1", "running");
    await settle();
    const before = page.boards();
    ended = true;
    const resumed = { error: "not_running", status: "resumed", message: "Not running." };
    act(() => page.bodies[0]!.send([end("not_running", resumed, 409)]));
    await settled(page.boards);
    expect(notices()).toEqual([notRunningWords("resumed")]);
    expect(page.boards(), "a resumed end reads nothing").toBe(before);
    row = run({ status: "running", launch_id: "job-2", browser: "ready" });
    page.push("job-2", "running");
    await settled(page.boards, () => page.opened.length);
    expect(page.opened).toEqual(["job-1", "job-2"]);
    expect(page.boards(), "one read for the launch's move").toBe(before + 1);
    expect(browserRow()).toBe(
      "Ready · Chromium 158.0.8127.18, a build this Crewlet has not tested",
    );
    expect(screen.getByText("Its browser")).toBeTruthy();
  } finally {
    uninstall();
    restore();
  }
});

// THE GAP HOLDS THE LAST PICTURE. Between the replaced end and the next
// launch's first answer the card stays where it was, the replaced launch's
// last picture dimmed and said to be replaced, no control beside it, while the
// box card has no Browser row until the record names the next launch's
// browser; the next launch's card then takes its place, the card never gone
// in between.
//
// Mutations: gate the card on the row's word alone, or key it by the launch,
// and the card goes for the gap or comes back anew; drop the replaced launch's
// picture as the place moves on, and the card goes until the next answer.
test("between the replaced end and the next launch's first answer, the card keeps the last picture, dimmed and said replaced", async () => {
  // A CLOCK THAT NEVER MOVES: no poll of the board can stand in for a move.
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  const restore = countPictures();
  const uninstall = setTabReader(READER);
  const removed: string[] = [];
  const watcher = new MutationObserver((records) => {
    for (const record of records) {
      for (const node of record.removedNodes) {
        if (!(node instanceof HTMLElement)) continue;
        if (node.matches(".browser-panel") || node.querySelector(".browser-panel")) {
          removed.push(node.className);
        }
      }
    }
  });
  let row = run({ status: "running", launch_id: "job-1", browser: "ready" });
  let release: (answer: unknown) => void = () => {};
  const held = new Promise((settled) => {
    release = settled;
  });
  try {
    const page = await watchedPage(
      () => row,
      (launch) => (launch === "job-1" ? browserAnswer({ launch_id: launch }) : held),
    );
    const picture = browserPanel()!.querySelector("img")!.getAttribute("src");
    watcher.observe(document.body, { childList: true, subtree: true });
    row = run({ status: "launching", launch_id: "job-2" });
    page.replace();
    await settled(page.boards);
    expect(browserRow()).toBeNull();
    page.push("job-2", "launching");
    await settled(page.boards);
    const gap = () => {
      const panel = browserPanel()!;
      expect(panel.querySelector("img")!.getAttribute("src")).toBe(picture);
      expect(panel.querySelector(".browser-frame")!.classList.contains("is-stale")).toBe(true);
      expect(notices()).toEqual([notRunningWords("replaced")]);
      expect(within(panel).queryAllByRole("button")).toHaveLength(0);
    };
    gap();
    // THE NEXT LAUNCH'S RECORD NAMES ITS BROWSER before the launch answers.
    row = run({ status: "running", launch_id: "job-2", browser: "ready" });
    page.push("job-2", "running");
    await settled(page.boards);
    expect(browserRow()).toBe("Ready");
    gap();
    expect(page.opened).toEqual(["job-1"]);
    await act(async () => {
      release(browserAnswer({ launch_id: "job-2" }));
      await held;
    });
    await settled(() => page.opened.length);
    expect(page.opened).toEqual(["job-1", "job-2"]);
    expect(notices()).not.toContain(notRunningWords("replaced"));
    expect(browserPanel()!.querySelector("img")).toBeNull();
    expect(browserPanel()!.querySelector(".browser-frame")).toBeTruthy();
    expect(removed, "the card went in the gap").toEqual([]);
  } finally {
    watcher.disconnect();
    uninstall();
    restore();
  }
});

// THE NEXT LAUNCH'S RECORD ENDS THE GAP EITHER WAY: a launch whose browser the
// record names withheld, or that names none, takes the card away, and the box
// card's row says what there is to say, the withheld rule or nothing.
//
// Mutation: hold the replaced picture until the next launch answers whatever
// its record names, and it stands over a launch that has no browser to watch.
test("a next launch whose record names its browser withheld, or none, ends the replaced picture", async () => {
  // A CLOCK THAT NEVER MOVES: no poll of the board can stand in for a move.
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  const restore = countPictures();
  const uninstall = setTabReader(READER);
  const withheld = browserAnswer({
    outcome: "withheld",
    running: "",
    checkin: null,
    browser: { ...browserAnswer().browser, state: "withheld", reason: "web_denied" },
  });
  try {
    for (const [what, next, says] of [
      ["withheld", { browser: "withheld" as const }, "Withheld. This box cannot run"],
      ["none", {}, null],
    ] as const) {
      let row = run({ status: "running", launch_id: "job-1", browser: "ready" });
      const page = await watchedPage(
        () => row,
        (launch) =>
          launch === "job-1"
            ? browserAnswer({ launch_id: launch })
            : { ...withheld, launch_id: launch },
      );
      row = run({ status: "launching", launch_id: "job-2" });
      page.replace();
      await settled(page.boards);
      expect(browserRow(), what).toBeNull();
      expect(browserPanel(), what).toBeTruthy();
      row = run({ status: "running", launch_id: "job-2", ...next });
      page.push("job-2", "running");
      await settled(page.boards, () => page.asked.length);
      expect(browserPanel(), what).toBeNull();
      if (says) expect(browserRow()?.startsWith(says), what).toBe(true);
      else expect(browserRow(), what).toBeNull();
      expect(page.opened, what).toEqual(["job-1"]);
      cleanup();
    }
  } finally {
    uninstall();
    restore();
  }
});

// THE PUSH CAN NAME THE NEXT LAUNCH BEFORE THE STREAM ENDS: the record names
// it at once, the replaced launch's stream ends within a renewal. The page
// follows the push, so the replaced launch's stream closes there and then and
// its last picture stays, dimmed, saying the launch was replaced rather than
// that the panel is asking.
//
// Mutation: say the replaced launch's words only when its own stream ended
// so, and a page that moved first says it is asking over the last picture.
test("a push naming the next launch before the stream ends closes it and says the picture's launch was replaced", async () => {
  // A CLOCK THAT NEVER MOVES: no poll of the board can stand in for the push.
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  const restore = countPictures();
  const uninstall = setTabReader(READER);
  let row = run({ status: "running", launch_id: "job-1", browser: "ready" });
  try {
    const page = await watchedPage(
      () => row,
      (launch) =>
        launch === "job-1" ? browserAnswer({ launch_id: launch }) : new Promise(() => {}),
    );
    act(() =>
      page.bodies[0]!.send([view(browserView("turn-1", "job-1", { outcome: "box_paused" }))]),
    );
    await settle();
    expect(notices()[0]).toMatch(/kept for what its run does next/);
    row = run({ status: "launching", launch_id: "job-2" });
    page.push("job-2", "launching");
    await settled(page.boards);
    expect(notices()).toEqual([notRunningWords("replaced")]);
    expect(page.bodies[0]!.cancelled).toBe(true);
    expect(browserPanel()!.querySelector(".browser-frame")!.classList.contains("is-stale")).toBe(
      true,
    );
    expect(page.opened).toEqual(["job-1"]);
  } finally {
    uninstall();
    restore();
  }
});

/**
 * WHAT A RUN'S MEMORY TAKE LEFT OUT IS NAMED ON ITS RAIL, file by file in
 * words, a setting by its name, and a take that left nothing out draws nothing.
 *
 * Mutation: render nothing for a named file, and an apply no data node took
 * is read only in a node's log; drop the size, and a store lost whole reads
 * like a note; drop the setting's name, and one setting reads as the whole file.
 */
test("a run's rail names what the take of its memory left out", () => {
  const files = [
    { path: "notes.md", why: "unapplied", size: null },
    { path: "state.sqlite", why: "store_refused", size: 38 * 1024 * 1024 },
    { path: ".claude/settings.json", entry: "env.HOME", why: "overrules_launch", size: null },
    { path: ".claude/settings.json", entry: "model", why: "overrules_launch", size: null },
  ];
  const { container } = render(
    <MemoryLeftOutSummary run={run({ memory_left_out: { files, more: 2 } })} />,
  );
  expect(container.textContent).toContain("state.sqlite: 38 MiB, a database that could not be");
  expect(container.textContent).toContain("notes.md: it could not be applied");
  expect(container.textContent).toContain("env.HOME in .claude/settings.json: it would decide how");
  expect(container.textContent).toContain("model in .claude/settings.json: it would decide how");
  expect(screen.getByText("and 2 files more")).toBeTruthy();
  cleanup();
  render(<MemoryLeftOutSummary run={run({ memory_left_out: null })} />);
  expect(screen.queryByText("Memory left out")).toBeNull();
});

// A QUESTION WITHDRAWN IS NO ANSWER (ADR-0213): the engine's withdrawal at the
// turn's cap names no delegate, and the newest answer stays the one given.
// Mutation: read every `executor_answered` as an answer, and a withdrawal
// newer than a delegate's answer drops its mark.
test("a withdrawn question is not the newest answer", () => {
  const answered = (id: string, timestamp: string, payload: Record<string, unknown>): EventRecord =>
    ({ id, type: "executor_answered", timestamp, payload }) as unknown as EventRecord;
  expect(
    answeredUnderRule([
      answered("a-1", "2026-06-15T12:00:00Z", { outcome: "resumed", delegated_rule: 2 }),
      answered("a-2", "2026-06-15T12:10:00Z", { outcome: "withdrawn" }),
    ]),
  ).toBe(2);
});
