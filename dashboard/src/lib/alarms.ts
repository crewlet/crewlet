/**
 * An engine alarm, said in words.
 *
 * # A rule, not a table
 *
 * The engine sends an alarm as its KIND, `backup_age`, which is the name its
 * log line, its gauge and the published alarm reference all use. Its name in
 * words is that identifier read as words, capitalised at the start ("Backup
 * age"), with the initialisms the vocabulary carries kept whole ("WAL", "LLM",
 * "MCP"). A table of titles here would be a second copy of the engine's alarm
 * vocabulary, and the copy that drifts is the one that names the next alarm by
 * nothing; the rule names every kind, today's and the next one's, the way the
 * engine's own log line does.
 *
 * # One alarm per kind, with its logs in it
 *
 * The report raises each kind once, so the kind IS the alarm's identity, as it
 * is on the gauge and in the log line. A condition that is a property of a log
 * names every log it stands on in `domains`, each with its own measurement,
 * rather than once per log with the log pasted into its sentence: that drew a
 * company with no backup as five alarms beside a count of two. So nothing here
 * reads a log's name out of a sentence.
 */

import { humanize } from "~/lib/format.ts";
import { sectionOf } from "~/app/nav.ts";
import { NOTICE_AFTER_MINUTES } from "~/contract/alarms.ts";
import { fleetSettingsLink } from "~/lib/fleetSettingsLink.ts";
import type { RetentionTermName } from "~/contract/retention.ts";
import type { RetentionAlarm } from "~/protocol/index.ts";

/** The initialisms in the engine's alarm vocabulary, which read as letters. */
const INITIALISMS = new Set(["wal", "llm", "mcp"]);

/** An alarm kind in words: `trim_blocked` is "Trim blocked". */
export function alarmKindTitle(kind: string): string {
  return humanize(kind)
    .split(" ")
    .map((word) => (INITIALISMS.has(word.toLowerCase()) ? word.toUpperCase() : word))
    .join(" ");
}

/** One alarm as a list names it: its kind, which is its identity, and its name. */
/** An alarm's title: the engine's words, or the kind read as words for one this build does not raise. */
export function alarmTitle(alarm: { kind: string; title?: string | undefined }): string {
  return alarm.title || alarmKindTitle(alarm.kind);
}

export interface NamedAlarm {
  key: string;
  title: string;
}

/**
 * The alarms a list names, the one that has stood LONGEST first.
 *
 * The report gives them in the engine's table order, which asserts no ranking;
 * the health push names the one that has gone unanswered longest (`worst`),
 * and that is the one a short list should lead with. The rest keep the
 * report's order.
 */
export function namedAlarms(
  alarms: readonly { kind: string; title?: string | undefined }[],
  worst: string | undefined,
): NamedAlarm[] {
  const named = alarms.map((alarm) => ({ key: alarm.kind, title: alarmTitle(alarm) }));
  return [...named.filter((a) => a.key === worst), ...named.filter((a) => a.key !== worst)];
}

/** One log a trim term holds, and what the engine measured on it. */
export interface AlarmLogMeasure {
  domain: string;
  /** The log's own sentence: what it keeps past its replay window. */
  detail: string;
}

/**
 * One line of the logs an alarm stands on: the logs one trim term is holding,
 * or one measurement and the logs it was taken on.
 */
export interface AlarmLogLine {
  /** The trim term holding these logs, where the alarm is about their trim. */
  term?: RetentionTermName;
  /** The logs, in the report's own order. */
  domains: string[];
  /** The earliest instant any of them stopped advancing. */
  since?: string;
  /** The logs' measurement, on a line no term holds. */
  detail?: string;
  /**
   * Every log the term holds with its own measurement, in the report's
   * order, on a line one term holds.
   */
  logs?: AlarmLogMeasure[];
}

/**
 * The logs an alarm stands on, as the lines a screen draws.
 *
 * LOGS ONE TERM HOLDS ARE ONE LINE. Four logs waiting on one backup are one
 * fact with four names in it, and a line each would say it four times; logs
 * held by different terms are different facts and keep a line each. What the
 * grouping must not lose is each held log's OWN measurement: a log is listed
 * under a held trim only once it keeps records past its replay window, and how
 * many is a fact about that log that the earliest `since` cannot carry, so
 * every log rides on the line in `logs` with its own sentence. A measurement
 * no term holds (a log nearing its ceiling, a missing backup) is
 * a line of its own, naming the logs the engine took it on: the engine carries
 * a sentence measured alike on several logs once, so this draws what it is
 * given rather than folding repeats of its own.
 */
export function alarmLogLines(alarm: Pick<RetentionAlarm, "domains">): AlarmLogLine[] {
  const lines: AlarmLogLine[] = [];
  for (const d of alarm.domains ?? []) {
    if (!d.term) {
      lines.push({ domains: [...d.domains], detail: d.detail });
      continue;
    }
    const measured = d.domains.map((domain) => ({ domain, detail: d.detail }));
    const line = lines.find((l) => l.term === d.term);
    if (!line) {
      lines.push({ term: d.term, domains: [...d.domains], since: d.since, logs: measured });
      continue;
    }
    line.domains.push(...d.domains);
    (line.logs ??= []).push(...measured);
    if (d.since && (!line.since || Date.parse(d.since) < Date.parse(line.since))) {
      line.since = d.since;
    }
  }
  return lines;
}

/** Where an alarm is drawn with what fixes it. */
export interface AlarmHome {
  path: string[];
  /** The view of the section that draws it, where it isn't the one that opens. */
  query?: Record<string, string>;
  /** The section's name, as the Settings column says it. */
  label: string;
}

/** How the kinds over what all nodes have one value of begin. */
export const FLEET_SETTING_ALARMS = "fleet_setting_";

/** How the kinds about agents' email begin. */
export const EMAIL_ALARMS = "email_";

/**
 * THE SECTION THAT DRAWS AN ALARM, by its kind's family: the engine names its
 * model, MCP, Gitlet and email kinds, those about another node and those over
 * what all nodes have one value of `llm_`, `mcp_`, `code_`, `email_`, `node_`
 * and `fleet_setting_`, and Models, MCP & tools, Gitlet, Email and Nodes each
 * draw theirs with the actions that answer them. Every other kind (the state log's, the
 * store's, the answering node's own) is Backups & retention's, the console's
 * alarm list.
 */
const FAMILY_HOMES: readonly {
  prefix: string;
  path: string[];
  query?: Record<string, string>;
}[] = [
  { prefix: "llm_", path: ["settings", "models"] },
  { prefix: "mcp_", path: ["settings", "mcp-tools"] },
  { prefix: "code_", path: ["settings", "gitlet"] },
  { prefix: "node_", path: ["settings", "nodes"] },
  { prefix: EMAIL_ALARMS, path: ["company", "integrations", "email"] },
  { prefix: FLEET_SETTING_ALARMS, ...fleetSettingsLink() },
];
const BACKUPS_PATH = ["settings", "backups"];

export function alarmHome(kind: string): AlarmHome {
  const { path, query } = FAMILY_HOMES.find((h) => kind.startsWith(h.prefix)) ?? {
    path: BACKUPS_PATH,
  };
  const label = sectionOf(path)?.label ?? humanize(path.at(-1) ?? "");
  return query ? { path, query, label } : { path, label };
}

/** Whether Backups & retention is where this alarm is drawn. */
export function drawnOnBackups(kind: string): boolean {
  return alarmHome(kind).path === BACKUPS_PATH;
}

/**
 * The value of `at` that lands Settings › Backups & retention on its alarm
 * list, which is where the console lists the alarms: that screen reads it and
 * brings the list into view.
 */
export const ALARMS_AT = "alarms";

/** The address of the alarm list, as a path and its query. */
export function alarmsLink(): { path: string[]; query: Record<string, string> } {
  return { path: ["settings", "backups"], query: { at: ALARMS_AT } };
}

/**
 * Where a standing alarm is for a reader, beside the count the engine's status
 * says: in their Inbox's Needs you, put off there on this browser, or not
 * there (yet, or for this reader at all).
 *
 * THE STATUS COUNTS THIS NODE'S ALARM TABLE AS IT FIRES NOW, and Needs you
 * lists the platform notices: an alarm that has stood for the deferral grace,
 * merged across the fleet, to an administrator (ADR-0116). Two honest counts
 * of two things, which read as three disagreeing numbers until the panel says
 * which alarm is which.
 */
export type AlarmPlace = "needs" | "put-off" | "waiting" | "unseen";

export function alarmPlace(
  kind: string,
  places: { needs: readonly string[]; putOff: readonly string[] } | null,
): AlarmPlace {
  if (places === null) return "unseen";
  if (places.needs.includes(kind)) return "needs";
  if (places.putOff.includes(kind)) return "put-off";
  return "waiting";
}

/** An alarm's place, as the panel says it under its name. */
export function alarmPlaceWords(place: AlarmPlace): string {
  switch (place) {
    case "needs":
      return "In your Inbox, under Needs you";
    case "put-off":
      return "Put off in your Inbox on this browser";
    case "waiting":
      return `Reaches your Inbox once it has stood ${NOTICE_AFTER_MINUTES} minutes`;
    case "unseen":
      return "";
  }
}
