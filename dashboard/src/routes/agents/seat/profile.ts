/**
 * What a seat's profile derives from what the engine sent — PURE, so each
 * reading is pinned by a test that names what it protects rather than by a
 * render that happens to exercise it.
 */

import type { ServicesRun } from "~/lib/services.ts";
import { BUDGET_WINDOWS } from "~/contract/config.ts";
import { PERIOD_WORDS } from "~/lib/budget.ts";
import { fmtBytes, fmtCores, fmtCount, fmtSetting, plural, tsKey } from "~/lib/format.ts";
import { callWords } from "~/lib/turnsteps.ts";
import { callOf, callOfTurn } from "~/lib/seatturn.ts";
import { isOwnSeat, leadsInLine, roundOf, type OrgIndex, type Seat } from "~/lib/seats.ts";
import type { ViewerState } from "~/lib/viewer.ts";
import type {
  AgentRow,
  BudgetWindow,
  ConfigRole,
  SeatActivityDay,
  ScheduleRow,
  SeatActivityRow,
  SeatLastRuns,
  TokenBudget,
  TurnRow,
} from "~/protocol/index.ts";

// ---------------------------------------------------------------------------
// The tabs
// ---------------------------------------------------------------------------

/**
 * FIVE TABS, EACH A GROUP OF SECTIONS. Overview says who the seat is and what
 * it is doing; Work holds its tasks, then its changes and reviews on Gitlet
 * (Code); Activity holds its Turns, its Meets, then its Memory and sessions;
 * Mail holds its email; Settings holds its setup, then its Schedules, its
 * Access and the repository configs it trusts. Eight tabs were
 * a strip a phone folded half away, and three of them were a single card.
 *
 * THE KIND DECIDES THE SET. Turns, Meets, Memory, email, Schedules, Access and
 * repository configs are properties
 * of a RUNTIME, and a human seat has none (it is addressable and never
 * spawned), so a person's page has no Activity and no Mail tab and no Schedules
 * or Access section. WORK IS ON BOTH: a person has tasks and changes as a seat does.
 */
export const AGENT_TABS = ["overview", "work", "activity", "mail", "settings"] as const;
export const HUMAN_TABS = ["overview", "work", "settings"] as const;
export type SeatTab = (typeof AGENT_TABS)[number];

/** A section of a tab: what a `tab=` naming it lands on, scrolled to it. */
export type SeatSection =
  | "code"
  | "tokens"
  | "turns"
  | "transcripts"
  | "meets"
  | "memory"
  | "sessions"
  | "schedules"
  | "access"
  | "repo-configs";

/**
 * The tab each section is drawn on. A `tab=` that names a section (a link a
 * colleague pasted, `tab=memory`) lands on its tab, scrolled to it.
 */
export const SECTION_TABS: Readonly<Record<SeatSection, SeatTab>> = {
  code: "work",
  tokens: "activity",
  turns: "activity",
  transcripts: "activity",
  meets: "activity",
  memory: "activity",
  sessions: "activity",
  schedules: "settings",
  access: "settings",
  "repo-configs": "settings",
};

/** The element id a section is scrolled to by. */
export function seatSectionId(section: SeatSection): string {
  return `seat-section-${section}`;
}

/**
 * The Activity tab's sections, in the order they are drawn, as its jump row
 * names them. A busy seat's tab runs to many screens, and without these the
 * only way to its Sessions was to scroll past everything above them.
 */
export const ACTIVITY_JUMPS: readonly { section: SeatSection; label: string }[] = [
  { section: "tokens", label: "Tokens" },
  { section: "turns", label: "Turns" },
  { section: "transcripts", label: "Transcripts" },
  { section: "meets", label: "Meets" },
  { section: "memory", label: "Memory" },
  { section: "sessions", label: "Sessions" },
];

/**
 * The tabs a seat's page draws for a company running `runs`: its kind's,
 * without Work where the company runs neither Worklet nor Gitlet, since
 * every task on it is Worklet's and every change Gitlet's, and without Mail
 * but for a reader who is shown it (`mail/useSeatMail.ts`).
 */
export function seatTabs(human: boolean, runs: ServicesRun, mail: boolean): readonly SeatTab[] {
  const tabs: readonly SeatTab[] = human ? HUMAN_TABS : AGENT_TABS;
  return tabs.filter((t) => (t !== "work" || runs.tracker || runs.code) && (t !== "mail" || mail));
}

/** Each tab's word, in the order the strip draws them. */
export const TAB_LABELS: Readonly<Record<SeatTab, string>> = {
  overview: "Overview",
  work: "Work",
  activity: "Activity",
  mail: "Mail",
  settings: "Settings",
};

// ---------------------------------------------------------------------------
// Which seat
// ---------------------------------------------------------------------------

/**
 * The seat a handle names, resolved the ONE way.
 *
 * Three lookups rather than one, because a handle reaches this screen spelled
 * three ways: a link built from the roster carries the handle, a link built
 * from a config field carries the ROLE NAME (`seatPath` addresses a document
 * entry that declares no handle by name), and a pasted URL carries whatever
 * somebody typed.
 */
export function findSeat(index: OrgIndex, handle: string): Seat | null {
  return (
    index.byHandle.get(handle) ??
    index.byName.get(handle) ??
    [...index.byHandle.values()].find((s) => s.handle.toLowerCase() === handle.toLowerCase()) ??
    null
  );
}

/**
 * Whether this page asks for a person's own record — their inbox, the order
 * they mean to work in, the claims on their plate — which the engine answers
 * to a WORKLET holder who owns it, leads them or is an admin.
 *
 * THE APP FIRST: every one of those questions is Worklet's, so a reader
 * without Worklet is asked nothing, whoever they lead. THEN THE LEAD, on the
 * chart's own reading of who is in their line, the rule My work reads a
 * report's day by. Asked only on Admin and the owner, a lead opening a
 * report's page was told the record needs Admin "or leading them" about
 * somebody they lead, and their day was never drawn.
 */
export function mayReadRecord(
  viewer: Pick<ViewerState, "admin" | "worklet" | "handle">,
  index: OrgIndex,
  handle: string,
): boolean {
  if (!viewer.worklet) return false;
  if (viewer.admin) return true;
  if (isOwnSeat(viewer, handle)) return true;
  return leadsInLine(index, viewer.handle, handle);
}

/**
 * Whether this page asks for an agent seat's TRAIL — its turns, its phases,
 * its memory, the body of a call it is making — which the engine answers to
 * an admin and to whoever leads the seat (`audit.seat.read`), and to nobody
 * else: everybody reads a seat's STATUS, never its transcript.
 *
 * Decided on the chart's reading of the line, as [mayReadRecord]'s lead is,
 * so the page asks only what it will be answered and draws the rest locked,
 * saying so ([TRAIL_WORDS]), rather than as a refusal.
 */
export function mayReadTrail(
  viewer: Pick<ViewerState, "admin" | "handle">,
  index: OrgIndex,
  handle: string,
): boolean {
  if (viewer.admin) return true;
  if (isOwnSeat(viewer, handle)) return true;
  return leadsInLine(index, viewer.handle, handle);
}

/**
 * Whether this reader is shown an agent's email, which the engine answers to an
 * admin and to whoever leads the agent (`email.read`), and to nobody else.
 *
 * NOT THE TRAIL'S RULE, whose reader may also be the seat's own: an email is a
 * stranger's, and its agent gets it once the checks have let it through.
 */
export function mayReadMail(
  viewer: Pick<ViewerState, "admin" | "handle">,
  index: OrgIndex,
  handle: string,
): boolean {
  return viewer.admin || leadsInLine(index, viewer.handle, handle);
}

/**
 * The other way to a seat's trail, said after the access that opens it
 * (`GrantRequired`'s `also`): leading the seat.
 */
export const TRAIL_WORDS = "This seat’s lead can see it too.";

/**
 * The live row for a seat: the roster row whose `id` — the seat's handle — is
 * the one the route named, or the resolved seat's own handle. Never by NAME,
 * which two seats may share.
 */
export function liveRow(
  agents: readonly AgentRow[],
  handle: string,
  seat: Seat | null,
): AgentRow | undefined {
  const wanted = seat?.handle || handle;
  return agents.find((a) => a.id === wanted);
}

/**
 * The executor a seat has in flight, by its handle alone: the entry's
 * `agent_handle` names one seat, and every entry carries one — a launch is
 * made under the seat's own lease. The role name is never read. Matched on the
 * role, a sibling's executor parked on a question was drawn on this seat's
 * profile and peek as THIS seat's question.
 */
export function seatRun<T extends { agent_handle: string }>(
  runs: readonly T[],
  seat: Pick<Seat, "handle">,
): T | null {
  return runs.find((s) => s.agent_handle === seat.handle) ?? null;
}

// ---------------------------------------------------------------------------
// The header
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// The figures
// ---------------------------------------------------------------------------

/**
 * The tokens tile: the seat's CAPPED window where it has one, so the figure
 * and its ceiling ("2.1M of 3M budget") are one window's — else the week the
 * other tiles count, with no ceiling to name.
 *
 * WHICH WINDOW, when several are capped: the one nearest its ceiling — the
 * highest share of its limit used — because that is the one that refuses the
 * seat first; a tie goes to the shorter period, which resets sooner and so is
 * the one a person watches. A meter per window is the peek's; a tile has room
 * for one number.
 */
export function tokensTile(
  windows: readonly BudgetWindow[] | undefined,
  weekTokens: number | undefined,
): { window: BudgetWindow | null; label: string; value: number | undefined; of: number | null } {
  const capped = (windows ?? []).filter((w) => typeof w.limit === "number" && w.limit > 0);
  const order = BUDGET_WINDOWS.map((w) => w.period as string);
  const nearest = capped.reduce<BudgetWindow | null>((best, w) => {
    if (!best) return w;
    const share = w.used / (w.limit ?? 1);
    const bestShare = best.used / (best.limit ?? 1);
    if (share !== bestShare) return share > bestShare ? w : best;
    return order.indexOf(w.period) < order.indexOf(best.period) ? w : best;
  }, null);
  if (nearest) {
    return {
      window: nearest,
      label: `Tokens · ${PERIOD_WORDS[nearest.period]}`,
      value: nearest.used,
      of: nearest.limit ?? null,
    };
  }
  return { window: null, label: "Tokens · 7 days", value: weekTokens, of: null };
}

/** A window as a rate after a ceiling: "60M/day" — a tile's line has room
 *  for two of them, where "60M a day and 900M a month" stood four lines
 *  tall in a phone's tile. */
const PER_PERIOD: Readonly<Record<BudgetWindow["period"], string>> = {
  day: "/day",
  week: "/week",
  month: "/month",
};

/**
 * The company's own ceilings — the ones that bound every seat, including one
 * that writes none of its own — as the sentence that NAMES them: "the
 * company's 60M/day applies", "the company's 60M/day and 900M/month
 * apply", or "" where the company caps nothing. `org.token_budget` is
 * the budget AS WRITTEN on the public chart; a window with no key has no
 * ceiling.
 *
 * NAMED, NOT POINTED AT: "the company's applies" left out the noun and the
 * number, while the Settings tab one click away said "the company's 60M
 * applies" of the same ceiling.
 */
export function companyCeilings(budget: TokenBudget | undefined): string {
  const caps = BUDGET_WINDOWS.flatMap(({ period }) => {
    const limit = budget?.[period];
    return typeof limit === "number" ? [`${fmtCount(limit)}${PER_PERIOD[period]}`] : [];
  });
  if (caps.length === 0) return "";
  const list = caps.length === 1 ? caps[0]! : `${caps.slice(0, -1).join(", ")} and ${caps.at(-1)!}`;
  return `the company's ${list} ${caps.length === 1 ? "applies" : "apply"}`;
}

/**
 * The company's ceiling in a tile's one line: its FIRST window — the day's
 * where one is set, the tightest a founder writes — as "company cap
 * 60M/day", with "and n more" for the others. The whole sentence
 * ([companyCeilings], and that the seat has no cap of its own) is the tile's
 * title: at 1440 "no seat cap · the company's 60M/day and 900M/month apply"
 * wrapped to three lines and stood the whole KPI row 150px tall against the
 * artboard's one-line "of 3M budget", and even "no seat cap · company 60M/day
 * +1" took two in a quarter of the Overview's main column. The others are
 * COUNTED IN WORDS: a bare "+1" beside a cap read as an unexplained number.
 */
export function companyCeilingShort(budget: TokenBudget | undefined): string {
  const caps = BUDGET_WINDOWS.flatMap(({ period }) => {
    const limit = budget?.[period];
    return typeof limit === "number" ? [`${fmtCount(limit)}${PER_PERIOD[period]}`] : [];
  });
  if (caps.length === 0) return "";
  return `company cap ${caps[0]!}${caps.length > 1 ? ` and ${caps.length - 1} more` : ""}`;
}

/** A signed change for a delta: "+9", "−3", "±0". */
export function signed(n: number): string {
  if (n > 0) return `+${n.toLocaleString()}`;
  if (n < 0) return `−${Math.abs(n).toLocaleString()}`;
  return "±0";
}

/**
 * The fortnight the Turns-per-day chart draws: the previous window's days and
 * then this window's, oldest first — both off the ONE answer the KPIs read, so
 * the chart and the "+n vs last week" beside it are the same days.
 */
export function fortnight(row: SeatActivityRow | undefined): SeatActivityDay[] {
  if (!row) return [];
  return [...(row.previous?.per_day ?? []), ...row.per_day];
}

/** How many of those days' turns failed. */
export function failedIn(days: readonly SeatActivityDay[]): number {
  return days.reduce((n, d) => n + d.failed, 0);
}

// ---------------------------------------------------------------------------
// The current turn's calls
// ---------------------------------------------------------------------------

/** One row of the current turn's call feed. */
export interface FeedRow {
  key: string;
  /** When the call was handed to the tool; "" where nothing timed it. */
  at: string;
  name: string;
  /** Its arguments as a person reads them. */
  words: string;
  /** How long it took, finished; absent while it runs or where nothing timed it. */
  tookMs?: number;
  failed: boolean;
  /** The call running now. */
  running: boolean;
}

/**
 * How many rows the card's call feed holds, the running call's included — a
 * screenful of the phase's newest work, which is what "what is it doing" asks;
 * the whole ledger is the turn's own page.
 */
export const FEED_ROWS = 5;

/**
 * The calls the turn's phase in flight has made, newest last, with the ones
 * running now at the foot — every time and duration the engine's own
 * (`started_at`, `duration_ms`, `running_calls[].started_at`), never a gap
 * between two pushes measured here. At most `limit` rows, the running ones
 * counted: they are the rows the card exists for, so an answered call is cut
 * before any of them — and where more run side by side than the card holds,
 * the newest of them are the ones it shows, as everywhere else in a feed.
 */
export function feedRows(row: AgentRow, limit = FEED_ROWS): FeedRow[] {
  const call = callOf(row);
  if (!call) return [];
  const running = (call.running_calls ?? []).slice(-limit);
  const room = Math.max(0, limit - running.length);
  const done: FeedRow[] = (call.tool_executions ?? []).map((ex, i) => ({
    key: ex.call_id ? `call-${ex.call_id}` : `done-${ex.round}-${i}`,
    at: ex.started_at ?? "",
    name: ex.name,
    words: callWords(ex.arguments),
    ...(typeof ex.duration_ms === "number" ? { tookMs: ex.duration_ms } : {}),
    // The rule `toolCalls` reads a failure by: a failed call always carries
    // `success: false`, and `error` only when it said something.
    failed: ex.success === false || Boolean(ex.error),
    running: false,
  }));
  const shown = room > 0 ? done.slice(-room) : [];
  running.forEach((c, i) => {
    shown.push({
      // THE CALL'S OWN ID where it has one, which its answered row keys by
      // too — one row for the call's whole life.
      key: c.id ? `call-${c.id}` : `running-${c.round}-${c.name}-${i}`,
      at: c.started_at,
      name: c.name,
      words: callWords(c.arguments),
      failed: false,
      running: true,
    });
  });
  return shown;
}

/** "round 7 of 25", or "" before the first round. */
export function roundWords(row: AgentRow): string {
  const call = callOf(row);
  const round = roundOf(call);
  if (round <= 0) return "";
  return call?.max_rounds ? `round ${round} of ${call.max_rounds}` : `round ${round}`;
}

/**
 * The tokens the turn in flight has spent so far: every phase the store has
 * recorded for it — its row among the seat's newest, one for each turn it is
 * on — and the phase still running, which no row holds until it completes.
 *
 * NULL UNTIL THE ROWS ARE ANSWERED. Newest rows that name only OTHER turns are
 * an answer — this turn has recorded no phase yet — but no answer at all is not
 * a zero, and a figure that jumped from the running phase's share to the
 * turn's when the read landed would be a number that changed its meaning.
 */
export function turnTokens(
  turnId: string,
  newest: readonly TurnRow[] | undefined,
  answered: boolean,
  row: AgentRow,
): number | null {
  if (!answered || !turnId) return null;
  const recorded = newest?.find((t) => t.turn_id === turnId)?.total_tokens ?? 0;
  const call = callOfTurn(row, turnId);
  const running = call && call.in_progress && call.turn_id === turnId ? call.total_tokens : 0;
  return recorded + running;
}

// ---------------------------------------------------------------------------
// The setup card
// ---------------------------------------------------------------------------

/**
 * What a seat sets for the box its executor runs in, in a reader's words:
 * "The catalogue's defaults", or what its own `sandbox` block adds — "2 setup
 * steps · 3 variables · a browser · up to 40 turns".
 *
 * NOT WHERE THE BOX IS, and never "not offered": every agent seat's executor
 * is its harness's own run in a box, placed by the `run_in` of whichever
 * model entry launches it, which the seat's own block does not say — so this
 * says only what the block does, and "a browser" is the block asking for one,
 * which a launch whose box cannot run it withholds. Every value on the setup
 * card starts the line it stands on, so each is written with its capital, as
 * "No provider configured" beside it is.
 */
export function sandboxWords(role: ConfigRole): string {
  const box = (role.sandbox ?? {}) as {
    setup?: unknown[];
    env?: Record<string, unknown>;
    mcp?: { servers?: unknown[] };
    browser?: boolean;
    max_turns?: number;
    hold_check_seconds?: number;
    max_concurrent_runs?: number;
    concurrency?: string;
  };
  const count = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;
  const parts: string[] = [];
  const steps = Array.isArray(box.setup) ? box.setup.length : 0;
  if (steps > 0) parts.push(count(steps, "setup step", "setup steps"));
  const vars = box.env && typeof box.env === "object" ? Object.keys(box.env).length : 0;
  if (vars > 0) parts.push(count(vars, "variable", "variables"));
  const servers = Array.isArray(box.mcp?.servers) ? box.mcp.servers.length : 0;
  if (servers > 0) parts.push(count(servers, "tool server", "tool servers"));
  if (box.browser === true) parts.push("a browser");
  if (typeof box.max_turns === "number") {
    parts.push(box.max_turns === 0 ? "no turn cap" : `up to ${box.max_turns} turns`);
  }
  if (typeof box.hold_check_seconds === "number") {
    parts.push(`held runs checked every ${fmtSetting(box.hold_check_seconds)}`);
  }
  if (typeof box.max_concurrent_runs === "number") {
    parts.push(count(box.max_concurrent_runs, "run at a time", "runs at once"));
  }
  if (box.concurrency === "auto") parts.push("decides what it takes on");
  if (parts.length === 0) return "The catalogue's defaults";
  const [first, ...rest] = parts;
  return [first!.charAt(0).toUpperCase() + first!.slice(1), ...rest].join(" · ");
}

/** What the seat's last runs used at most, and how many they are. */
export function lastRunsWords(used: SeatLastRuns): { most: string; over: string } {
  const { count, cores, most_cores: mostCores, most_memory_bytes: memory } = used;
  const most = [
    memory && fmtBytes(memory),
    mostCores && `${fmtCores(mostCores)} ${fmtCores(mostCores) === "1" ? "core" : "cores"}`,
  ].filter(Boolean);
  return {
    most: `Up to ${most.join(" and ")}${cores ? `, ${fmtCores(cores)} on average` : ""}`,
    over: count === 1 ? "its last run" : `its last ${plural(count, "run", "runs")}`,
  };
}

/**
 * Which nodes may hold a seat, as its placement says: pinned to one node,
 * limited to nodes carrying labels, or any node that runs seats.
 */
export function placementWords(role: ConfigRole): string {
  const place = role.placement as { node?: string; labels?: Record<string, string> } | undefined;
  if (place?.node) return `Only ${place.node}`;
  const labels = Object.entries(place?.labels ?? {});
  if (labels.length) return `Nodes labelled ${labels.map(([k, v]) => `${k}=${v}`).join(", ")}`;
  return "Any node";
}

// ---------------------------------------------------------------------------
// The recurring work
// ---------------------------------------------------------------------------

/**
 * The schedules that wake a seat, from the RESOLVED rows every reader is
 * pushed: its own (`scope_type` role) and every unit schedule whose fire
 * reaches it (`runners`, the engine's answer to whose day a unit schedule
 * lands in). Soonest first, and a schedule that cannot fire — no `next_run` —
 * last, so the card's head is what happens next.
 *
 * NOT the `schedules:` a seat AUTHORED in the company document: that is an
 * operator read, carries no effective zone, next run or problem, and never
 * sees a unit schedule at all — so the rows that actually wake a seat were
 * the ones an authored read could not find.
 */
export function seatSchedules(rows: readonly ScheduleRow[], handle: string): ScheduleRow[] {
  return rows
    .filter(
      (row) =>
        (row.scope_type === "role" && row.scope_name === handle) || row.runners.includes(handle),
    )
    .sort((a, b) => {
      const at = tsKey(a.next_run) || Infinity;
      const bt = tsKey(b.next_run) || Infinity;
      return at === bt ? a.name.localeCompare(b.name) : at - bt;
    });
}

/**
 * The line under "Approved first pass": what the rate is OF, in the engine's
 * own counts, with the reviews that sent work back only where there were any.
 * Alone, "0 sent back" under a 0% read as a contradiction for turns reviewed
 * and neither approved first time nor sent back. Null with nothing reviewed.
 */
export function firstPassLine(
  row: Pick<SeatActivityRow, "first_pass" | "reviewed" | "sent_back">,
): { line: string; whole: string } | null {
  if (row.reviewed <= 0) return null;
  const counts = `${row.first_pass.toLocaleString()} of ${row.reviewed.toLocaleString()}`;
  const passed = `${counts} reviewed turns approved first time`;
  if (row.sent_back <= 0) return { line: `${counts} reviewed`, whole: `${passed}.` };
  const back = `${row.sent_back.toLocaleString()} sent back`;
  return { line: `${counts} · ${back}`, whole: `${passed}; reviews ${back} work.` };
}

/**
 * A person's line as a sentence: their own full stop kept, one added where
 * they wrote none — so a reason ending "lands." is not followed by a second.
 */
export function sentence(text: string): string {
  const t = text.trim();
  return /[.!?…]$/.test(t) ? t : `${t}.`;
}

/**
 * How a seat's last turn ended, as the line under "Not on a turn" says it.
 *
 * A PERSON'S STOP IS ITS OWN WORD: a turn somebody ended by pausing the seat
 * did not fail, and "ended" alone would hide that anybody stopped it.
 */
export function lastTurnEnded(outcome: "completed" | "failed" | "stopped"): string {
  switch (outcome) {
    case "failed":
      return "failed";
    case "stopped":
      return "was stopped";
    default:
      return "ended";
  }
}
