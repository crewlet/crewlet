/**
 * The Advisor's questions and presses, as its page reads and moves them. The
 * reads are the engine's questions (`advisor_findings`, `advisor_finding`,
 * `advisor_run`); every press is one request whose answer the page reads
 * again after.
 */

import { pathSegment, rest, RestError } from "~/protocol/rest.ts";
import type { AdvisorDecision, AdvisorKeptFinding } from "~/protocol/advisorFindings.ts";
import { useQuery } from "~/lib/useQuery.ts";

/**
 * How often the open findings are read at rest. The duty re-derives each
 * class on its own cadence, the fastest every 15 minutes, so a minute shows a
 * finding a run raised or closed while the page was open without asking for
 * what has not moved.
 */
export const FINDINGS_POLL_MS = 60_000;

/** How often a run somebody started is read while it runs: a run takes seconds. */
export const RUN_POLL_MS = 5_000;

/** The largest page of findings the engine answers. */
export const FINDINGS_PAGE = 100;

/** The findings in `state`, a page at `cursor`, with the open ones counted and the latest run. */
export function useFindings(state: "open" | "closed", cursor: string | null = null) {
  return useQuery(
    "advisor_findings",
    { state, limit: FINDINGS_PAGE, ...(cursor ? { cursor } : {}) },
    state === "open" ? { pollMs: FINDINGS_POLL_MS, refetchOnFocus: true } : {},
  );
}

/** One finding, its history and its earlier episodes. */
export function useFinding(id: string) {
  return useQuery("advisor_finding", { id }, { pollMs: FINDINGS_POLL_MS });
}

/**
 * The steps a repeated step's finding rests on, off the turns it names
 * (`advisor_finding_steps`), asked only where `enabled` and once more when
 * `turns`, the turns it names, change.
 */
export function useFindingSteps(id: string, turns: string, enabled: boolean) {
  return useQuery("advisor_finding_steps", enabled ? { id } : undefined, {
    enabled,
    refetchOnMove: turns,
  });
}

/** The engine's record of the bugs it found in itself, where a finding rests on one. */
export function useIssueReports() {
  return useQuery("issue_reports", undefined, { pollMs: FINDINGS_POLL_MS });
}

/** What the live nodes logged at error in the last hour, where a finding rests on one. */
export function useEngineErrors() {
  return useQuery("engine_errors", undefined, { pollMs: FINDINGS_POLL_MS });
}

/** Which alarms each live node says it has, where a finding is about one. */
export function useFleetAlarms() {
  return useQuery("fleet", undefined, { pollMs: FINDINGS_POLL_MS });
}

/** An alarm as any of these answers carries it: what it says of each thing it stands on. */
export interface EntryAlarm {
  kind: string;
  entries?: readonly { key: string; detail: string; since?: string | null }[];
}

/**
 * What each alarm says of each model, tool server or node, where a finding is about one of
 * them (`about`, its subject's kind): each asked of the answer its own page is drawn from.
 */
export function useEntryAlarms(about: string) {
  const of = (kind: string) => ({ pollMs: FINDINGS_POLL_MS, enabled: about === kind });
  const models = useQuery("llm_entries", undefined, of("model"));
  const servers = useQuery("mcp_servers_status", undefined, of("tool_server"));
  const nodes = useQuery("retention", undefined, of("node"));
  const read = { model: models, tool_server: servers, node: nodes }[about] ?? models;
  const { data } = read;
  // A MEMBER'S READING OF THE FIRST TWO CARRIES NO ALARM, and nobody else has a finding open.
  const alarms: readonly EntryAlarm[] =
    (data && (!("reading" in data) || data.reading === "admin") ? data.alarms : null) ?? [];
  return { ...read, alarms };
}

/** What changed in the day before an instant, the engine's own default span. */
export function useChangesBefore(until: string) {
  return useQuery("changes", { until });
}

/** Weeks a page of the Reports tab asks for. */
export const REPORTS_PAGE = 26;

/** A page of the weekly reports, the newest first (`advisor_reports`). */
export function useReports(cursor: string | null = null) {
  return useQuery("advisor_reports", { limit: REPORTS_PAGE, ...(cursor ? { cursor } : {}) });
}

/** One week's report, by its ISO week (`advisor_report`), asked only where `enabled`. */
export function useReport(week: string, enabled = true) {
  return useQuery("advisor_report", enabled ? { week } : undefined, { enabled });
}

/** The latest run, read every few seconds while `watching` (a run this page started). */
export function useLatestRun(watching: boolean) {
  return useQuery("advisor_run", undefined, watching ? { pollMs: RUN_POLL_MS } : {});
}

/**
 * Run the Advisor now: every check, then the deep investigation where none
 * concluded lately. A run already going is the one this asked for.
 */
export async function runNow(): Promise<void> {
  try {
    await rest.request("POST", "/advisor/runs", { body: {} });
  } catch (err) {
    // THE ENGINE'S `409 conflict` ALONE is a run already going: a gateway's
    // says nothing of one ([RestError.unanswered]), nor does the engine's
    // `reader_changed`, a 409 any route answers, and each is the failure it is.
    if (
      err instanceof RestError &&
      !err.unanswered &&
      err.status === 409 &&
      err.code === "conflict"
    ) {
      return;
    }
    throw err;
  }
}

/** A person's answer to a finding: snooze it, dismiss it with a reason, reopen it, or mark it useful. */
export async function decide(id: string, decision: AdvisorDecision): Promise<AdvisorKeptFinding> {
  const answer = await rest.request("POST", `/advisor/findings/${pathSegment(id)}/decision`, {
    body: decision,
  });
  return answer.body as AdvisorKeptFinding;
}
