/**
 * A browser call the engine sent (ADR-0186): one step of a plan worked in the
 * desktop app's browser, run by the tab that can, through the app's bridge.
 *
 * # Which tab runs it
 *
 * Any tab where the app lists the call claims it at once (`PUT
 * /assistant/actions/{id}`, `applying`, exactly once across tabs) and hands it
 * to the bridge under the scope the action carries; the app is the judge of
 * whether that scope is its own and asks the person before any risky step. A
 * tab without the app cannot run it: it waits out the engine's claim window
 * and then says so (`unanswered`), which the engine takes only once the
 * window has closed and no tab claimed it, so the turn is told to guide the
 * person in words instead.
 *
 * # What the report carries
 *
 * The page as the app answered it (its address, title, snapshot and outline,
 * cut to the engine's bound), or the app's refusal code, and the names of the
 * files the step put on its form since the last report. Never a file's bytes:
 * those went from the app to the form (`app/desktop.ts`) and nowhere else.
 */

import {
  ASSISTANT_ACTION_REPORT_LINE_MAX_BYTES,
  ASSISTANT_BROWSER_CLAIM_WINDOW_MS,
  ASSISTANT_BROWSER_FILE_NAME_MAX_BYTES,
  ASSISTANT_BROWSER_HANDOFF_WINDOW_MS,
  ASSISTANT_BROWSER_MAX_FILES,
  ASSISTANT_BROWSER_OUTLINE_MAX_BYTES,
  ASSISTANT_BROWSER_STEP_WINDOW_MS,
  type AssistantActionEvent,
  type AssistantActionReport,
  type AssistantBrowserCall,
  type AssistantBrowserReport,
} from "~/contract/assistant.ts";
import { clipUtf8 } from "~/lib/clip.ts";
import type { BrowserAction } from "~/lib/desktop/bridge.ts";
import { hasDesktop, invokeDesktop, isDesktopError } from "~/lib/desktop/desktop.ts";
import { noteFile, releaseScope, scopesOfTurn, takeFiles } from "~/lib/desktop/scopes.ts";
import { versioned } from "~/protocol/assistant.ts";
import { RestError } from "~/protocol/rest.ts";
import { sendOnce, sendReport } from "./pageActions.ts";

const CALLS: readonly AssistantBrowserCall[] = [
  "browser.read",
  "browser.act",
  "browser.handoff",
  "browser.end",
];

/** Whether an action names a browser call. */
export function isBrowserCall(name: string): name is AssistantBrowserCall {
  return (CALLS as readonly string[]).includes(name);
}

/**
 * How long past the engine's claim window a tab without the app waits before
 * it says nobody answered: two seconds, more than a report's round trip, so
 * its word reaches the engine after the window it is judged against.
 */
const UNANSWERED_MARGIN_MS = 2_000;

/** The longest page address and title a report carries, in bytes: the bridge's own bounds. */
const URL_MAX_BYTES = 4096;
const TITLE_MAX_BYTES = 512;

/** A downloaded file's name as a report carries it: its base name, one line, bounded. */
export function reportedName(name: string): string {
  const base = name.split(/[\\/]/).pop() ?? "";
  const line = base.replace(/[\r\n]/g, " ").trim() || "download";
  return clipUtf8(line, ASSISTANT_BROWSER_FILE_NAME_MAX_BYTES);
}

/** The browser call ids this tab has taken, so a frame read twice is taken once. */
const taken = new Set<string>();

/** The requests a browser call makes, replaced in a test. */
export interface BrowserActionDeps {
  report?: (actionId: string, body: AssistantActionReport, opKey: string) => Promise<unknown>;
  wait?: (ms: number) => Promise<void>;
}

const sleep = (ms: number) => new Promise<void>((done) => setTimeout(done, ms));

/** The page's address and title as a report carries them. */
function page(url: string, title: string): Pick<AssistantBrowserReport, "url" | "title"> {
  return { url: clipUtf8(url, URL_MAX_BYTES), title: clipUtf8(title, TITLE_MAX_BYTES) };
}

/**
 * How long a claimed call may take before this tab reports it failed: the
 * engine's report window, longer than the app's own two-minute question to
 * the person, so it ends only a call the app never answers.
 */
function windowOf(call: AssistantBrowserCall): number {
  return call === "browser.handoff"
    ? ASSISTANT_BROWSER_HANDOFF_WINDOW_MS
    : ASSISTANT_BROWSER_STEP_WINDOW_MS;
}

/** The app's answer, or `failed` once `ms` pass with none. */
async function withinWindow(
  answer: Promise<AssistantBrowserReport>,
  ms: number,
): Promise<AssistantBrowserReport> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const late = new Promise<AssistantBrowserReport>((done) => {
    timer = setTimeout(() => done({ code: "failed" }), ms);
  });
  try {
    return await Promise.race([answer, late]);
  } finally {
    clearTimeout(timer);
  }
}

/** Run `call` through the bridge in `scopeId`, answering what the report carries. */
async function run(
  call: AssistantBrowserCall,
  scopeId: string,
  payload: Record<string, unknown>,
): Promise<AssistantBrowserReport> {
  try {
    switch (call) {
      case "browser.read": {
        const snap = await invokeDesktop("browser.read", { scopeId, outline: true });
        return {
          ...page(snap.url, snap.title),
          snapshot_id: snap.snapshotId,
          ...(snap.outline
            ? { outline: clipUtf8(snap.outline, ASSISTANT_BROWSER_OUTLINE_MAX_BYTES) }
            : {}),
        };
      }
      case "browser.act": {
        const moved = await invokeDesktop("browser.act", {
          scopeId,
          snapshotId: String(payload.snapshotId),
          action: payload.action as BrowserAction,
        });
        return page(moved.url, moved.title);
      }
      case "browser.handoff":
        await invokeDesktop("browser.handoff", {
          scopeId,
          kind: payload.kind as "sign-in" | "verify" | "other",
          message: String(payload.message),
        });
        return {};
      case "browser.end":
        await invokeDesktop("browser.end", { scopeId });
        return {};
    }
  } catch (err) {
    return { code: isDesktopError(err) ? err.code : "failed" };
  }
}

/**
 * Take a browser call the stream carried: run it where the app is here, or
 * say no tab could once its window has passed. Answers whether this tab
 * reported it, so the drawer reads the resumed turn.
 */
export async function takeBrowserAction(
  action: AssistantActionEvent,
  deps: BrowserActionDeps = {},
): Promise<boolean> {
  if (!isBrowserCall(action.name) || taken.has(action.action_id)) return false;
  taken.add(action.action_id);
  const report = deps.report ?? sendReport;
  const wait = deps.wait ?? sleep;
  const scopeId = action.source_revision ?? "";
  if (!hasDesktop(action.name)) {
    await wait(ASSISTANT_BROWSER_CLAIM_WINDOW_MS + UNANSWERED_MARGIN_MS);
    // A WINDOW THE ENGINE STILL SEES OPEN (`action_not_due`, a clock or a
    // stream behind) is asked again a little later, a few times.
    for (let attempt = 0; ; attempt++) {
      try {
        await sendOnce(
          action.action_id,
          { ...versioned, state: "unanswered", revision: "" },
          report,
          wait,
        );
        return true;
      } catch (err) {
        if (
          !(err instanceof RestError && !err.unanswered && err.code === "action_not_due") ||
          attempt === 2
        ) {
          // THE APP'S TAB TOOK IT, or the engine already settled it: either
          // way it is not this tab's to say. Nor is a window still open on a
          // gateway's word: only the engine's names it ([RestError.unanswered]).
          return false;
        }
        await wait(UNANSWERED_MARGIN_MS);
      }
    }
  }
  try {
    await sendOnce(
      action.action_id,
      { ...versioned, state: "applying", revision: scopeId },
      report,
      wait,
    );
  } catch (err) {
    // A CLAIM PAST THE WINDOW settles the call and resumes the turn on this
    // tab's request, so this tab reads the turn again; another tab's claim
    // is that tab's to follow. A gateway's answer naming the code settled
    // nothing anybody here knows of ([RestError.unanswered]).
    return err instanceof RestError && !err.unanswered && err.code === "proposal_already_decided";
  }
  const payload =
    typeof action.payload === "object" && action.payload !== null
      ? (action.payload as Record<string, unknown>)
      : {};
  const answer = await withinWindow(run(action.name, scopeId, payload), windowOf(action.name));
  if (
    action.name === "browser.end" ||
    answer.code === "unavailable" ||
    answer.code === "cancelled"
  ) {
    releaseScope(scopeId);
  }
  // AT MOST WHAT ONE REPORT CARRIES; the rest wait for the next report.
  const files = takeFiles(scopeId);
  const named = [
    ...files.attached.map((n) => ["attached", reportedName(n)] as const),
    ...files.downloaded.map((n) => ["downloaded", reportedName(n)] as const),
  ];
  for (const [list, name] of named.slice(ASSISTANT_BROWSER_MAX_FILES))
    noteFile(scopeId, list, name);
  const sent = named.slice(0, ASSISTANT_BROWSER_MAX_FILES);
  const attached = sent.filter(([list]) => list === "attached").map(([, n]) => n);
  const downloads = sent.filter(([list]) => list === "downloaded").map(([, n]) => n);
  const browser: AssistantBrowserReport = {
    ...answer,
    ...(attached.length > 0 ? { attached } : {}),
    ...(downloads.length > 0 ? { downloads } : {}),
  };
  // THE APP'S ANSWER IS ITS OWN STATEMENT; a report the engine never heard
  // leaves the turn waiting until the call's own expiry.
  await sendOnce(
    action.action_id,
    {
      ...versioned,
      state: answer.code ? "blocked" : "applied",
      revision: scopeId,
      ...(answer.code
        ? {
            reason: clipUtf8(
              `The browser answered ${answer.code}.`,
              ASSISTANT_ACTION_REPORT_LINE_MAX_BYTES,
            ),
          }
        : {}),
      browser,
    },
    report,
    wait,
  ).catch(() => {});
  return true;
}

/**
 * End the desktop scopes a stopped turn worked in, so the app's browser stops
 * with the turn. A refusal (no app, a scope already over) leaves nothing more
 * to end.
 */
export async function endScopesOf(turn: string): Promise<void> {
  for (const scopeId of scopesOfTurn(turn)) {
    releaseScope(scopeId);
    try {
      await invokeDesktop("browser.end", { scopeId });
    } catch {
      // UNSUPPORTED, STALE OR ALREADY OVER: the scope is not this app's to end now.
    }
  }
}

/** Test seam: a tab that has taken nothing. */
export function resetBrowserActionsForTest(): void {
  taken.clear();
}
