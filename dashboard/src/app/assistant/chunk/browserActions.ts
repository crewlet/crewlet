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
 * files the step downloaded since the last report: on their page's field, held
 * for the plan's upload step, or left for Downloads. Never a file's bytes: those
 * went from the app to this tab (`app/desktopSteps.ts`) and nowhere else.
 *
 * # The step's scope
 *
 * It ends with the call that ends it (`browser.end`, a code the engine ends
 * the step on, a report window passed), and at once where the engine refuses
 * the call's report. A report nobody answered may have landed and resumed the
 * turn, so its scope is kept, noted unconfirmed with the call's step, until
 * the turn's next read (`session.ts`) shows that step moved on or still
 * waiting. A claim nobody answered notes nothing: inside the window its
 * landing moves no frame, so no read tells this tab's claim from another
 * tab's running in the scope, and the scope is left to the step's other ends.
 */

import {
  ASSISTANT_ACTION_REPORT_LINE_MAX_BYTES,
  ASSISTANT_BROWSER_CLAIM_WINDOW_MS,
  ASSISTANT_BROWSER_ENDING_CODES,
  ASSISTANT_BROWSER_FILE_NAME_MAX_BYTES,
  ASSISTANT_BROWSER_HANDOFF_WINDOW_MS,
  ASSISTANT_BROWSER_MAX_FILES,
  ASSISTANT_BROWSER_MAX_TABS,
  ASSISTANT_BROWSER_OUTLINE_MAX_BYTES,
  ASSISTANT_BROWSER_STEP_WINDOW_MS,
  type AssistantActionEvent,
  type AssistantActionReport,
  type AssistantBrowserCall,
  type AssistantBrowserReport,
  type AssistantBrowserTab,
} from "~/contract/assistant.ts";
import { clipUtf8 } from "~/lib/clip.ts";
import type { BrowserAction, BrowserTab, ValueSource } from "~/lib/desktop/bridge.ts";
import { bareAddress, hostKey } from "~/lib/desktop/front.ts";
import { hasDesktop, invokeDesktop, isDesktopError } from "~/lib/desktop/desktop.ts";
import {
  bindTurn,
  endScope,
  holdScope,
  noteFile,
  noteUnconfirmed,
  scopeEnded,
  scopeOf,
  scopesOfTurn,
  takeFiles,
  type FileList,
} from "~/lib/desktop/scopes.ts";
import { versioned } from "~/protocol/assistant.ts";
import { RestError } from "~/protocol/rest.ts";
import { notePageMoved, notePageRead } from "~/lib/desktop/pages.ts";
import { sendOnce, sendReport, tookNothing, Undecided } from "./pageActions.ts";

const CALLS: readonly AssistantBrowserCall[] = [
  "browser.read",
  "browser.act",
  "browser.handoff",
  "browser.end",
  "browser.request",
  "browser.useTab",
  "browser.tabs",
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
  /**
   * The turn the call belongs to, its conversation and the step that waits on
   * the call ("" where this tab saw none): a site the person allows
   * (`browser.request`) and the page in front they let it use
   * (`browser.useTab`) are each a scope this tab holds for that turn
   * ([bindAllowed]), and a report nobody answered is left to the turn's next
   * read of that step.
   */
  turn: { conversation: string; turn: string; step: string };
}

const sleep = (ms: number) => new Promise<void>((done) => setTimeout(done, ms));

/** The page's address and title as a report carries them. */
function page(url: string, title: string): Pick<AssistantBrowserReport, "url" | "title"> {
  return { url: clipUtf8(url, URL_MAX_BYTES), title: clipUtf8(title, TITLE_MAX_BYTES) };
}

/** The tab a call answered from, as a report carries it; nothing where the app named none. */
function inTab(tabId: string | null | undefined): Pick<AssistantBrowserReport, "tab_id"> {
  return typeof tabId === "string" && tabId !== "" ? { tab_id: tabId } : {};
}

/** The tab a call names (`tabId`, the engine's mapping of the model's handle), if any. */
function tabOf(payload: Record<string, unknown>): { tabId?: string } {
  return typeof payload.tabId === "string" ? { tabId: payload.tabId } : {};
}

/** Where a typed value was read, as the engine recorded it (`from`), if it says. */
function sourceOf(payload: Record<string, unknown>): { from?: ValueSource } {
  const from = payload.from as Partial<ValueSource> | undefined;
  return typeof from?.tabId === "string" && typeof from.url === "string"
    ? { from: { tabId: from.tabId, url: from.url } }
    : {};
}

/**
 * The tabs the app listed, as a report carries them: each address bare and
 * every value within the engine's bounds, at most the browser's cap in all.
 */
function tabsOf(tabs: readonly BrowserTab[], others: number): AssistantBrowserReport {
  const listed: AssistantBrowserTab[] = [];
  for (const tab of tabs.slice(0, ASSISTANT_BROWSER_MAX_TABS)) {
    const url = bareAddress(tab.url);
    if (url === null) continue;
    listed.push({
      tab_id: tab.tabId,
      url: clipUtf8(url, URL_MAX_BYTES),
      ...(tab.title !== "" ? { title: clipUtf8(tab.title, TITLE_MAX_BYTES) } : {}),
      ...(tab.active ? { active: true } : {}),
      ...(tab.openedBy === "person" ? { person: true } : {}),
    });
  }
  const other = Math.min(Math.max(0, others), ASSISTANT_BROWSER_MAX_TABS - listed.length);
  return { tabs: listed, ...(other > 0 ? { other_tabs: other } : {}) };
}

/**
 * The scope the app allowed for `turn`: held by this tab and bound to the
 * turn, its earlier scope over, since another site is another scope. The app
 * answers a live scope again without asking: it stays held as it is, with the
 * files it noted for its next report, and is never ended here.
 */
function bindAllowed(scopeId: string, turn: BrowserActionDeps["turn"]): void {
  if (scopeOf(scopeId) === null) holdScope({ scopeId, kind: "", upload: null });
  for (const earlier of scopesOfTurn(turn.turn)) if (earlier !== scopeId) void endScope(earlier);
  bindTurn(scopeId, turn.conversation, turn.turn);
}

/**
 * How long a claimed call may take before this tab ends the step and reports
 * it `cancelled`: the engine's report window, longer than the app's own
 * two-minute question to the person, so it ends only a call the app never
 * answers, or a hand-off the person never finished.
 */
function windowOf(call: AssistantBrowserCall): number {
  // THE PERSON'S OWN ANSWER, a hand-off's Continue or a site's Allow, takes
  // the person's window.
  return call === "browser.handoff" || call === "browser.request" || call === "browser.useTab"
    ? ASSISTANT_BROWSER_HANDOFF_WINDOW_MS
    : ASSISTANT_BROWSER_STEP_WINDOW_MS;
}

/** The app's answer, or null once `ms` pass with none. */
async function withinWindow(
  answer: Promise<AssistantBrowserReport>,
  ms: number,
): Promise<AssistantBrowserReport | null> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const late = new Promise<null>((done) => {
    timer = setTimeout(() => done(null), ms);
  });
  try {
    return await Promise.race([answer, late]);
  } finally {
    clearTimeout(timer);
  }
}

/**
 * Run `call` through the bridge in `scopeId`, answering what the report
 * carries; `late` says its report window has passed, and its report with it.
 */
async function run(
  call: AssistantBrowserCall,
  scopeId: string,
  payload: Record<string, unknown>,
  turn: BrowserActionDeps["turn"],
  late: () => boolean,
): Promise<AssistantBrowserReport> {
  try {
    switch (call) {
      case "browser.request": {
        // THE APP ASKS THE PERSON, in its own area: allowed, its scope on the
        // one site is this tab's, for the turn that asked (ADR-0187). A turn
        // that read a page's text asks even for a site they always allow.
        const url = String(payload.url);
        const allowed = await invokeDesktop("browser.request", {
          url,
          reason: String(payload.reason),
          ...(payload.untrusted === true ? { untrusted: true } : {}),
        });
        // AN ALLOW PAST THE REPORT WINDOW reaches nobody: the engine settled
        // the call already, so the scope it opened ends at once.
        if (late()) {
          void endScope(allowed.scopeId);
          return { code: "cancelled" };
        }
        // A SCOPE ON ANOTHER HOST is not the site asked for: it ends at once,
        // and no site opened.
        const site = hostKey(allowed.site);
        if (site === null || site !== hostKey(url, true)) {
          void endScope(allowed.scopeId);
          return {};
        }
        bindAllowed(allowed.scopeId, turn);
        notePageMoved(allowed.scopeId, { url, title: allowed.site, loading: true });
        return {
          scope_id: allowed.scopeId,
          site: allowed.site,
          url: clipUtf8(url, URL_MAX_BYTES),
          ...inTab(allowed.tabId),
        };
      }
      case "browser.useTab": {
        // THE PAGE IN FRONT, the person's own tab: the app asks them in its own
        // area and loads nothing there (ADR-0187). Its answer names the
        // page's site, which the engine holds to the sites it uses.
        const allowed = await invokeDesktop("browser.useTab", {
          reason: String(payload.reason),
          ...(payload.untrusted === true ? { untrusted: true } : {}),
        });
        if (late()) {
          void endScope(allowed.scopeId);
          return { code: "cancelled" };
        }
        if (hostKey(allowed.site) === null) {
          void endScope(allowed.scopeId);
          return {};
        }
        bindAllowed(allowed.scopeId, turn);
        return { scope_id: allowed.scopeId, site: allowed.site, ...inTab(allowed.tabId) };
      }
      case "browser.tabs": {
        const listed = await invokeDesktop("browser.tabs", {});
        return tabsOf(listed.tabs, listed.otherTabs);
      }
      case "browser.read": {
        // THE STILL IS THE TAB'S, for the live page card: never in the report.
        const snap = await invokeDesktop("browser.read", {
          scopeId,
          ...tabOf(payload),
          outline: true,
          screenshot: true,
        });
        notePageRead(scopeId, snap);
        return {
          ...page(snap.url, snap.title),
          ...inTab(snap.tabId),
          snapshot_id: snap.snapshotId,
          ...(snap.outline
            ? { outline: clipUtf8(snap.outline, ASSISTANT_BROWSER_OUTLINE_MAX_BYTES) }
            : {}),
        };
      }
      case "browser.act": {
        const moved = await invokeDesktop("browser.act", {
          scopeId,
          ...tabOf(payload),
          snapshotId: String(payload.snapshotId),
          action: payload.action as BrowserAction,
          ...sourceOf(payload),
        });
        notePageMoved(scopeId, { url: moved.url, title: moved.title, loading: false });
        return { ...page(moved.url, moved.title), ...inTab(moved.tabId) };
      }
      case "browser.handoff":
        await invokeDesktop("browser.handoff", {
          scopeId,
          ...tabOf(payload),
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
 * say no tab could once its window has passed. Answers whether the drawer
 * reads the turn again: this tab reported the call, left a report nobody
 * answered to that read, or made a claim that may have resumed the turn.
 */
export async function takeBrowserAction(
  action: AssistantActionEvent,
  deps: BrowserActionDeps,
): Promise<boolean> {
  if (!isBrowserCall(action.name) || taken.has(action.action_id)) return false;
  taken.add(action.action_id);
  const report = deps.report ?? sendReport;
  const wait = deps.wait ?? sleep;
  const scopeId = action.source_revision ?? "";
  if (!hasDesktop(action.name)) {
    await wait(ASSISTANT_BROWSER_CLAIM_WINDOW_MS + UNANSWERED_MARGIN_MS);
    // A WINDOW THE ENGINE STILL SEES OPEN (`action_not_due`, a clock or a
    // stream behind) is asked again a little later, a few times, after an
    // attempt it could not decide too ([Undecided]): asked under a new key,
    // the engine refuses it where that attempt landed.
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
        const said = err instanceof Undecided ? err.retryRefusal : err;
        if (
          !(said instanceof RestError && !said.unanswered && said.code === "action_not_due") ||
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
    if (err instanceof RestError && !err.unanswered && err.code === "proposal_already_decided") {
      return true;
    }
    // A CLAIM NOBODY ANSWERED runs nothing here, and may have landed: past the
    // window it resumed the turn, which this tab reads again. It notes nothing
    // for that read to end: inside the window its landing moves no frame, so
    // the read answers alike whether this tab's claim landed, another tab's
    // runs in the scope, or none did (ADR-0186).
    return !tookNothing(err);
  }
  const payload =
    typeof action.payload === "object" && action.payload !== null
      ? (action.payload as Record<string, unknown>)
      : {};
  // A SCOPE THIS TAB SAW END is over for the engine too, never run again.
  let reported = false;
  const answered = scopeEnded(scopeId)
    ? { code: "unavailable" as const }
    : await withinWindow(
        run(action.name, scopeId, payload, deps.turn, () => reported),
        windowOf(action.name),
      );
  reported = true;
  // PAST THE REPORT WINDOW the tab ends the step's scope, which cancels a
  // hand-off or a question still waiting in the app, and reports that.
  const answer: AssistantBrowserReport = answered ?? { code: "cancelled" };
  // AT MOST WHAT ONE REPORT CARRIES, taken before the scope is let go; the
  // rest wait for the next report.
  const files = takeFiles(scopeId);
  const ended = answered === null || endsStep(action.name, answer);
  if (ended) void endScope(scopeId);
  // THE SCOPE THE STEP GOES ON IN: none once the call ended it, the one the
  // person's allow opened (a question about a site or the page in front names
  // no scope of its own), else the call's.
  const goesOn = ended
    ? null
    : action.name === "browser.request" || action.name === "browser.useTab"
      ? (answer.scope_id ?? null)
      : scopeId;
  const named = [
    ...files.attached.map((n) => ["attached", reportedName(n)] as const),
    ...files.ready.map((n) => ["ready", reportedName(n)] as const),
    ...files.downloaded.map((n) => ["downloaded", reportedName(n)] as const),
  ];
  for (const [list, name] of named.slice(ASSISTANT_BROWSER_MAX_FILES))
    noteFile(scopeId, list, name);
  const sent = named.slice(0, ASSISTANT_BROWSER_MAX_FILES);
  const listed = (list: FileList) => sent.filter(([l]) => l === list).map(([, n]) => n);
  const [attached, ready, downloads] = [listed("attached"), listed("ready"), listed("downloaded")];
  const browser: AssistantBrowserReport = {
    ...answer,
    ...(attached.length > 0 ? { attached } : {}),
    ...(ready.length > 0 ? { ready } : {}),
    ...(downloads.length > 0 ? { downloads } : {}),
  };
  // THE APP'S ANSWER IS ITS OWN STATEMENT. A report the engine refused is
  // recorded nowhere and leaves the turn to the backstop, unseen here, so
  // the step's scope ends; one nobody answered may have landed and resumed
  // the turn, so the turn's next read decides it ([tookNothing]).
  try {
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
    );
  } catch (err) {
    if (goesOn !== null) {
      if (tookNothing(err)) void endScope(goesOn);
      else noteUnconfirmed(goesOn, deps.turn.step);
    }
  }
  return true;
}

/**
 * Whether the step's scope is over after `call` answered `report`: any answer
 * to `browser.end`, or a refusal code the engine ends the step on
 * (`ASSISTANT_BROWSER_ENDING_CODES`), so the tab and the engine end it together.
 */
function endsStep(call: AssistantBrowserCall, report: AssistantBrowserReport): boolean {
  return (
    call === "browser.end" ||
    (report.code !== undefined &&
      (ASSISTANT_BROWSER_ENDING_CODES as readonly string[]).includes(report.code))
  );
}

/**
 * End the desktop scopes a turn worked in, so the app's browser stops with the
 * turn however it ended.
 */
export async function endScopesOf(turn: string): Promise<void> {
  await Promise.all(scopesOfTurn(turn).map(endScope));
}

/** Test seam: a tab that has taken nothing. */
export function resetBrowserActionsForTest(): void {
  taken.clear();
}
