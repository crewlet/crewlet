/**
 * Formatting, and the ordering rules that go with it.
 *
 * The ordering half is load-bearing. Timestamps arrive in two encodings —
 * aware (`…+00:00`) and naive — often for the same instant, and Go's
 * `RFC3339Nano` trims trailing zeros, so a raw string compare puts `…:07Z`
 * before `…:07.42Z` by comparing `'Z'` (0x5A) against `'.'` (0x2E) and orders
 * the LATER instant first. Store rows are additionally microsecond-truncated
 * while live rows keep nanoseconds. Every list in this product therefore sorts
 * through `tsKey`, never through `<` on the string.
 */

// THE MARK AN ABSENT VALUE WEARS IS THE DESIGN SYSTEM'S, not a literal here.
// This file owns how a value is SPELLED, and "there is no value" is one of
// those spellings — written as a local EMPTY_VALUE it was a SECOND mark beside
// `EmptyValue`'s en dash, and the work trash screen drew both at once: a 12px
// em dash in the table's DUE column and a 6px en dash in the activity feed's
// object column, one fact and two glyphs in one viewport. Importing the
// constant rather than the component keeps this module free of React, which is
// what lets it stay a leaf every screen and every test can reach.
import { EMPTY_VALUE } from "@crewlethq/ui";
import { dateTimeFormat, numberFormat, type DateShape } from "./formatters.ts";
import { zone } from "./prefs.ts";
import { isWholeReference } from "./references.ts";

/**
 * Parse an ISO timestamp, tolerating a naive one (the engine emits both).
 *
 * AN INSTANT AT OR BEFORE THE UNIX EPOCH IS NO INSTANT: it is an unset time
 * spelled as a value (Go's zero time, or a store column's default of 0), and
 * formatted it read "Dec 31, 1969" on a skipped fire. Null, so every caller
 * draws the empty value.
 */
export function parseUTC(ts: string | null | undefined): Date | null {
  if (!ts) return null;
  let s = String(ts);
  if (!/[zZ]|[+-]\d\d:?\d\d$/.test(s)) s += "Z";
  const d = new Date(s);
  const at = d.getTime();
  return Number.isNaN(at) || at <= 0 ? null : d;
}

/** The ONE ordering key for a timestamp: epoch ms, or 0 when unparseable. */
export function tsKey(ts: string | null | undefined): number {
  const at = parseUTC(ts);
  return at ? at.getTime() : 0;
}

/**
 * Descending `(instant, id)` comparator — feed order.
 *
 * The id tiebreak is not optional: burst writes share a timestamp at
 * microsecond resolution, and a merge keyed on a non-unique value drops or
 * duplicates whatever collided with it. Returns 0 for genuinely equal rows, so
 * the sort stays transitive and a stable sort can do its job.
 */
export function newestFirst(
  a: { timestamp?: string; id?: string },
  b: { timestamp?: string; id?: string },
): number {
  const at = tsKey(a?.timestamp);
  const bt = tsKey(b?.timestamp);
  if (at !== bt) return bt - at;
  const ai = String(a?.id ?? "");
  const bi = String(b?.id ?? "");
  return ai < bi ? 1 : ai > bi ? -1 : 0;
}

/** Ascending `(instant, id)` comparator — trace and transcript order. */
export function oldestFirst(
  a: { timestamp?: string; id?: string },
  b: { timestamp?: string; id?: string },
): number {
  return -newestFirst(a, b);
}

// ---------------------------------------------------------------------------
// Time
// ---------------------------------------------------------------------------

/**
 * The zone every formatter below renders in, and the date's shape: the
 * browser's own zone and its locale's own spelling of a date.
 *
 * THE ZONE IS READ FROM THE MODULE rather than taken as an argument, which is
 * the one place this file departs from its own "pass what you need" rule: a
 * suite pins it (`pinZoneForTest`) to reach a date-line edge, and threading it
 * through three hundred call sites would let the ones that forgot render in a
 * different zone from the ones beside them.
 *
 * EVERY FORMATTER COMES FROM `formatters.ts`, built once per shape and zone:
 * a `toLocaleString` with options built one on every call, so a list built
 * one or two a row on every render. Every shape here is a frozen constant,
 * which the cache reads its key from once rather than on every ask.
 */
const DATE_PARTS: DateShape = Object.freeze({ year: "numeric", month: "short", day: "2-digit" });

const TIME: DateShape = Object.freeze({
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hour12: false,
});
const DATE_TIME: DateShape = Object.freeze({ ...DATE_PARTS, ...TIME });
const DATE_MINUTE: DateShape = Object.freeze({
  ...DATE_PARTS,
  hour: "2-digit",
  minute: "2-digit",
  hour12: false,
});

export function fmtTime(ts: string | null | undefined): string {
  const d = parseUTC(ts);
  if (!d) return "";
  return dateTimeFormat(undefined, zone(), TIME).format(d);
}

/**
 * An instant as a person names a time in a sentence, in the reader's zone on
 * the 24-hour clock every other time here is written in ("16:30"), with the
 * day named when it is not the reader's today ("Wed 02:00"): "Agents resume
 * at 16:30". Not for a log line, whose seconds are part of the answer
 * ([fmtTime]).
 */
export function fmtClock(ts: string | null | undefined, now: number): string {
  const d = parseUTC(ts);
  if (!d) return "";
  const time = dateTimeFormat(undefined, zone(), CLOCK).format(d);
  if (readerDay(d) === readerDay(now)) return time;
  const day = dateTimeFormat(undefined, zone(), WEEKDAY).format(d);
  return `${day} ${time}`;
}

// THE SAME HOUR CYCLE AS [TIME] and [DATE_MINUTE]: left to the locale, an
// en-US reader got "10:23 AM" in a pane whose byline said "since 04:23".
const CLOCK: DateShape = Object.freeze({ hour: "2-digit", minute: "2-digit", hour12: false });
const WEEKDAY: DateShape = Object.freeze({ weekday: "short" });

/**
 * A moment a person plans by or looks back on, to the minute: the time alone
 * on the reader's today ("05:37"), else the weekday and date with it ("Sat,
 * Nov 7, 00:00"), the year only when it is not this one. Never seconds: a
 * budget's reset or a snooze's return is read as a time of day.
 */
export function fmtAt(ts: string | null | undefined, now: number): string {
  const d = parseUTC(ts);
  if (!d) return EMPTY_VALUE;
  if (readerDay(d) === readerDay(now)) return dateTimeFormat(undefined, zone(), CLOCK).format(d);
  const shape = calendarYear(d) === calendarYear(new Date(now)) ? AT_DAY : AT_DAY_YEAR;
  return dateTimeFormat(undefined, zone(), shape).format(d);
}

const AT_DAY: DateShape = Object.freeze({
  weekday: "short",
  month: "short",
  day: "numeric",
  ...CLOCK,
});
const AT_DAY_YEAR: DateShape = Object.freeze({ ...AT_DAY, year: "numeric" });

export function fmtDateTime(ts: string | null | undefined): string {
  const d = parseUTC(ts);
  if (!d) return EMPTY_VALUE;
  return dateTimeFormat(undefined, zone(), DATE_TIME).format(d);
}

/**
 * An instant named in full, for a hint with room to say it: the weekday, the
 * date and the time to the second ("Saturday, November 7, 2026 at 09:41:07").
 */
export function fmtDateTimeFull(ts: string | null | undefined): string {
  const d = parseUTC(ts);
  if (!d) return EMPTY_VALUE;
  return dateTimeFormat(undefined, zone(), DATE_TIME_FULL).format(d);
}

// `h23` for the reason [WALL] gives.
const DATE_TIME_FULL: DateShape = Object.freeze({
  dateStyle: "full",
  timeStyle: "medium",
  hourCycle: "h23",
});

export function fmtDate(ts: string | null | undefined): string {
  const d = parseUTC(ts);
  if (!d) return EMPTY_VALUE;
  return dateTimeFormat(undefined, zone(), DATE_PARTS).format(d);
}

/**
 * A timestamp to the MINUTE — no seconds.
 *
 * For a value a reader CHOSE at minute resolution, where the seconds are
 * always `:00` and are therefore fourteen characters of noise per window in a
 * label that has to sit in a page bar beside everything else. Distinct from
 * [fmtDateTime], which renders an instant the ENGINE recorded and where the
 * second is a real part of the answer.
 */
export function fmtMinute(ts: string | null | undefined): string {
  const d = parseUTC(ts);
  if (!d) return EMPTY_VALUE;
  return dateTimeFormat(undefined, zone(), DATE_MINUTE).format(d);
}

/**
 * A date with the year dropped when it is the reader's OWN year.
 *
 * For a column of dates — a list of due dates, a calendar's own cells — the
 * year is the same four characters on almost every row, and the one date that
 * is NOT in this year is the only one the reader has to notice. Repeating it
 * everywhere is how that one hides.
 *
 * `now` is a required argument for the reason [relTime]'s is: every date on a
 * screen has to agree about which year is the current one, and a function
 * that read the clock itself would decide that separately per render.
 */
export function fmtDateCompact(ts: string | null | undefined, now: number): string {
  const d = parseUTC(ts);
  if (!d) return EMPTY_VALUE;
  // BOTH YEARS READ IN [zone], and the date rendered in it. This read the
  // machine's calendar on both counts while every other formatter in this file
  // rendered through [zone], so wherever the two differ (a suite pinning a
  // zone, a zone the preference once set) a due date drew one day earlier here
  // than in the tooltip beside it — and, for thirteen hours a year, a year
  // earlier.
  const thisYear = calendarYear(new Date(now));
  return dateTimeFormat(
    undefined,
    zone(),
    calendarYear(d) === thisYear ? MONTH_DAY : MONTH_DAY_YEAR,
  ).format(d);
}

const MONTH_DAY: DateShape = Object.freeze({ month: "short", day: "2-digit" });
const MONTH_DAY_YEAR: DateShape = Object.freeze({ ...MONTH_DAY, year: "numeric" });

/**
 * A CIVIL DATE (`2026-11-30`) in the shapes [fmtDate] and [fmtDateCompact]
 * draw an instant in: in full, or with the year dropped when it is `thisYear`.
 *
 * A DATE IS NOT AN INSTANT, so no zone reads it: it is placed at noon UTC and
 * formatted in UTC, the way [companyDateLabel] draws its labels, and every
 * reader sees the date that was written. Handed to [fmtDate] instead, a bare
 * date parses as UTC midnight and reads as the day before west of Greenwich.
 * The value as it came where it is not a date.
 */
export function fmtCivilDay(day: string, thisYear?: string): string {
  if (!day) return EMPTY_VALUE;
  const at = Date.parse(`${day}T12:00:00Z`);
  if (!/^\d{4}-\d{2}-\d{2}$/.test(day) || !Number.isFinite(at)) return day;
  return dateTimeFormat(
    undefined,
    "UTC",
    thisYear === undefined
      ? DATE_PARTS
      : day.startsWith(`${thisYear}-`)
        ? MONTH_DAY
        : MONTH_DAY_YEAR,
  ).format(at);
}

/**
 * "Sep 9", from a COMPANY DATE LABEL (`2026-09-09`) — a day the engine cut on
 * the company's clock, drawn as that date rather than re-derived from an
 * instant on this browser's: read at noon UTC and formatted in UTC, so no
 * reader's zone moves it to the day before. The label as it came where it is
 * not a date.
 *
 * ONE COPY. Home's completed chart, its projects' target dates and a seat's
 * turns-per-day chart each wrote this privately, which is how three charts
 * come to label one day three ways.
 */
export function companyDateLabel(date: string): string {
  const at = Date.parse(`${date}T12:00:00Z`);
  if (!Number.isFinite(at)) return date;
  // ONE WORD TO THE LINE BREAKER: a sentence carrying a date ("the month on
  // Dec 1.") broke inside it at a tablet's width, leaving "1." alone on the
  // next line. The parts are joined with no-break spaces.
  return dateTimeFormat(undefined, "UTC", COMPANY_DAY).format(at).replace(/ /g, "\u00a0");
}

const COMPANY_DAY: DateShape = Object.freeze({ month: "short", day: "numeric" });

/**
 * "September", from a COMPANY MONTH LABEL (`2026-09`) — a month the engine cut
 * on the company's clock, named from the label for the reason
 * [companyDateLabel] names a day from its own: read at noon UTC of its first
 * day and formatted in UTC, so no clock is read and no zone moves it. Named
 * from the month's first instant instead, it needs the company's zone, which
 * a browser whose own time-zone data predates the name cannot read (the
 * engine admits any name Go's database holds); and read in UTC, that instant
 * falls in the month before for a company east of Greenwich. The label as it
 * came where it is not a month.
 */
export function companyMonthLabel(month: string): string {
  const at = Date.parse(`${month}-01T12:00:00Z`);
  if (!Number.isFinite(at)) return month;
  return dateTimeFormat(undefined, "UTC", MONTH).format(at);
}

const MONTH: DateShape = Object.freeze({ month: "long" });

/** Which calendar year an instant falls in, IN THE VIEWER'S ZONE. */
function calendarYear(at: Date): string {
  return dateTimeFormat("en-US", zone(), YEAR).format(at);
}

const YEAR: DateShape = Object.freeze({ year: "numeric" });

/**
 * "4m ago", "2h ago", "just now".
 *
 * `now` is a REQUIRED argument rather than a call to the clock inside. Every
 * relative time on a screen has to agree with every other, and a component
 * that read the clock itself would re-render on its own schedule and disagree
 * with the row above it. The shell ticks one clock (see `lib/clock.ts`) and
 * passes the instant down — which is also what makes these strings actually
 * advance, instead of freezing at whatever they were when an unrelated push
 * last happened to re-render them.
 */
export function relTime(ts: string | null | undefined, now: number): string {
  const at = tsKey(ts);
  if (!at) return EMPTY_VALUE;
  const secs = Math.round((now - at) / 1000);
  // UNDER FIVE SECONDS EITHER WAY IS "JUST NOW". Behind, a clock that ticks
  // once a second cannot tell 1 from 4; ahead, a stamp the engine wrote a
  // moment after this tab's last tick, or on a clock a little ahead of the
  // browser's, is something that has just happened, never "in 1s".
  if (Math.abs(secs) < 5) return "just now";
  if (secs < 0) return inTime(ts, now);
  if (secs < 60) return `${secs}s ago`;
  const mins = Math.floor(secs / 60);
  if (mins < 60) return `${mins}m ago`;
  const hours = Math.floor(mins / 60);
  if (hours < 24) return `${hours}h ago`;
  const days = Math.floor(hours / 24);
  if (days < 30) return `${days}d ago`;
  return fmtDate(ts);
}

/**
 * "in 4m" — the same steps as [relTime], forward, to the nearest unit rather
 * than below it, INCLUDING ITS TERMINUS.
 *
 * That last clause is what this did not have, while the comment above it claimed
 * it did. Backwards, a relative reading stops counting days at thirty and prints
 * the date; forwards it ran on for ever, so "in 341d" was the whole of what a
 * yearly schedule's next run said and a task due next quarter had no date on its
 * screen at all.
 *
 * A relative time is the better answer only while the reader can still hold the
 * interval: past a month it is a subtraction against a calendar they cannot see,
 * and the absolute date is both shorter and exact. The threshold is [relTime]'s
 * own thirty days rather than a second number — a forward reading and a backward
 * one that changed shape at different points would put two clocks on one screen.
 */
export function inTime(ts: string | null | undefined, now: number): string {
  const at = tsKey(ts);
  if (!at) return EMPTY_VALUE;
  const secs = Math.round((at - now) / 1000);
  if (secs <= 0) return "due";
  if (secs < 60) return `in ${secs}s`;
  // TO THE NEAREST UNIT, where [relTime] floors. Floored, a reading forward
  // drops whatever is left of its last unit: an invitation good for seven days
  // read "in 6d" the second it was issued. Backward, "3h ago" for three and a
  // half hours says no more than is so.
  const mins = Math.round(secs / 60);
  if (mins < 60) return `in ${mins}m`;
  const hours = Math.round(secs / 3600);
  if (hours < 24) return `in ${hours}h`;
  const days = Math.round(secs / 86_400);
  if (days < 30) return `in ${days}d`;
  return fmtDate(ts);
}

/**
 * "in 1h 20m" — [inTime] with a second unit, for instants that are read
 * against EACH OTHER in a series.
 *
 * `inTime` rounds to one unit, which is the right answer for one instant a
 * reader holds in their head and the wrong one for a list whose rows are
 * compared: a schedule firing every twenty minutes read "in 1h", "in 1h" for
 * the fires at 20:40 and 21:00, on the one list whose whole point is the
 * spacing between its rows. Two units tell apart any two instants a minute or
 * more apart inside a day. The terminus is [inTime]'s, for the reason given
 * there.
 */
export function inTimeExact(ts: string | null | undefined, now: number): string {
  const at = tsKey(ts);
  if (!at) return EMPTY_VALUE;
  const secs = Math.round((at - now) / 1000);
  if (secs < 60 * 60) return inTime(ts, now);
  const mins = Math.floor(secs / 60);
  const hours = Math.floor(mins / 60);
  if (hours < 24) return mins % 60 ? `in ${hours}h ${mins % 60}m` : `in ${hours}h`;
  const days = Math.floor(hours / 24);
  if (days < 30) return hours % 24 ? `in ${days}d ${hours % 24}h` : `in ${days}d`;
  return fmtDate(ts);
}

/**
 * A WAIT a person is told to sit out, from the seconds the engine said to wait
 * (a `Retry-After`, an assistant's busy window): "in 45s", "in 4m",
 * "in 22h 33m", "in 2d 3h".
 *
 * THE ONE WAY A WAIT IS SAID. The assistant printed the engine's count as it
 * came, "ask again in 81155 seconds", which is a number to divide rather than
 * a time to plan by. Two units past an hour, as [inTimeExact] reads an instant,
 * and ROUNDED UP at every magnitude, never to the nearest: a wait that says
 * "in 4m" when four and a half remain sends the reader back to a refusal.
 *
 * A WAIT WITH NO NUMBER IS SAID WITHOUT ONE: an unknown or unbounded wait
 * (not finite) is "later", never a made-up "in 1s", and one already over
 * is "now".
 */
export function fmtWait(seconds: number): string {
  if (!Number.isFinite(seconds)) return "later";
  if (seconds <= 0) return "now";
  const s = Math.ceil(seconds);
  if (s < 60) return `in ${s}s`;
  const mins = Math.ceil(s / 60);
  if (mins < 60) return `in ${mins}m`;
  const hours = Math.floor(mins / 60);
  if (hours < 24) return mins % 60 ? `in ${hours}h ${mins % 60}m` : `in ${hours}h`;
  const hoursUp = Math.ceil(mins / 60);
  const days = Math.floor(hoursUp / 24);
  return hoursUp % 24 ? `in ${days}d ${hoursUp % 24}h` : `in ${days}d`;
}

/**
 * A duration in ms as the shortest honest string.
 *
 * UNIT LETTERS WITH NO SPACE AT EVERY MAGNITUDE — "340ms", "1.2s", "45s",
 * "1m 2s", "2h 3m" — which is how [fmtElapsed] and a waterfall's axis
 * (`tickLabel`) write one too. This wrote "340 ms" and "1.2 s" under a minute
 * and "1m 2s" above it, so a trace's duration column and the ruler over it
 * read as three conventions on one screen.
 *
 * NO ZERO FIELD — "30m", "24h", never "30m 0s" — because a finished span has
 * no second hand to keep steady, and "inside the 30m 0s window" read as a
 * measurement to the second of a setting nobody wrote that way. And ONE
 * ROUNDING PER MAGNITUDE, split afterwards, so 59.6s is "1m" and 1h 59m 45s is
 * "2h" rather than "60s" and "1h 60m" — the carry `attention.ts` documents.
 * The engine's alarm sentences spell a duration by the same rule
 * (`internal/statelog`'s `spoken`), so a figure and the sentence beside it
 * agree.
 */
export function fmtDuration(ms: number | null | undefined): string {
  if (ms == null || !Number.isFinite(ms) || ms < 0) return EMPTY_VALUE;
  const pair = (a: number, au: string, b: number, bu: string) =>
    b === 0 ? `${a}${au}` : `${a}${au} ${b}${bu}`;
  if (Math.round(ms) < 1000) return `${Math.round(ms)}ms`;
  const tenths = Math.round(ms / 100);
  if (tenths < 100)
    return `${Number.isInteger(tenths / 10) ? tenths / 10 : (tenths / 10).toFixed(1)}s`;
  const secs = Math.round(ms / 1000);
  if (secs < 60) return `${secs}s`;
  if (secs < 3600) return pair(Math.floor(secs / 60), "m", secs % 60, "s");
  const mins = Math.round(ms / 60_000);
  return pair(Math.floor(mins / 60), "h", mins % 60, "m");
}

/**
 * A SETTING's duration, written in whole seconds, as a person would write it:
 * in the largest whole unit that divides it ("7 days", "12 hours", "5
 * minutes"), else as [fmtDuration] measures it. A session that lives 604800
 * seconds is "7 days", never "168h", which is a reading nobody configured.
 */
export function fmtSetting(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return EMPTY_VALUE;
  if (seconds > 0 && seconds % 86_400 === 0) return plural(seconds / 86_400, "day");
  if (seconds > 0 && seconds % 3_600 === 0) return plural(seconds / 3_600, "hour");
  if (seconds > 0 && seconds % 60 === 0) return plural(seconds / 60, "minute");
  return fmtDuration(seconds * 1000);
}

/**
 * How long something has been running, for a clock that reruns every second.
 *
 * Distinct from [fmtDuration], which measures a FINISHED span and is free to
 * be precise: sub-second milliseconds and a tenth of a second are meaningful
 * for a call that took 340 ms. On a live counter they are noise — the number
 * churns through "0 ms", "1.4 s", "1.9 s" and reads as a glitch rather than a
 * clock. Whole seconds from the first tick, and never below zero, because a
 * seat's clock and the browser's disagree by a few hundred milliseconds and a
 * "-1 s" or an "in 1s" is the one reading that is certainly wrong.
 */
export function fmtElapsed(ms: number | null | undefined): string {
  if (ms == null || !Number.isFinite(ms)) return EMPTY_VALUE;
  const s = Math.max(0, Math.floor(ms / 1000));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${s % 60}s`;
  const h = Math.floor(m / 60);
  return `${h}h ${m % 60}m`;
}

/**
 * How long a process has been up, said coarsely: seconds under a minute,
 * minutes under an hour, hours and minutes under a day, and whole days after
 * that ("2 days"). A panel that reads it reruns every second, and past the
 * first minute a second ticking by is motion with nothing to say. Never below
 * zero, for [fmtElapsed]'s reason: a start a moment in the future is two
 * clocks disagreeing.
 */
export function fmtUptime(ms: number | null | undefined): string {
  if (ms == null || !Number.isFinite(ms)) return EMPTY_VALUE;
  const s = Math.max(0, Math.floor(ms / 1000));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m`;
  const h = Math.floor(m / 60);
  if (h < 24) return m % 60 === 0 ? `${h}h` : `${h}h ${m % 60}m`;
  return plural(Math.floor(h / 24), "day");
}

/** Elapsed between two ISO stamps, or null when either is missing. */
export function elapsedMs(from?: string | null, to?: string | null): number | null {
  const a = tsKey(from);
  const b = tsKey(to);
  if (!a || !b) return null;
  return b - a;
}

// ---------------------------------------------------------------------------
// Days
// ---------------------------------------------------------------------------

/**
 * The `YYYY-MM-DD` an instant falls on IN THE READER'S ZONE — the one
 * [zone] names, which is the browser's until the reader picks another.
 *
 * ONE DEFINITION. The calendar's cell keys (`lib/work.ts`) and the timeline
 * axis's (`lib/timeline.ts`) both come from here, which is the shape this
 * repository keeps paying for when it is not (`textcut`, `whsec`,
 * `httpjson`): two copies of one rule, agreeing today, and nothing that
 * notices the day one of them changes. A bar and a calendar cell disagreeing
 * about which day a task is due is a silent wrong answer, not a broken screen.
 *
 * THE SAME ZONE EVERY TIMESTAMP IS DRAWN IN. It used to be the machine's own
 * calendar (`getFullYear`/`getDate`) while every spelling went through
 * [zone], which held only while the two could not differ: when a zone
 * preference existed, a reader in Berlin who chose `Asia/Tokyo` saw a task
 * stamped "Sep 23" filed in the cell for the 22nd.
 */
export function readerDay(at: Date | number): string {
  const p = wallParts(typeof at === "number" ? at : at.getTime(), zone());
  return `${p.year}-${p.month}-${p.day}`;
}

/*
 * A DAY KEY IS A CIVIL DATE, and arithmetic over one is zone-free. Only the
 * step from an INSTANT to a key needs a zone ([readerDay]); stepping a key by
 * days, counting days between two, or laying a month out on a grid is
 * calendar arithmetic, done here at UTC midnight where no day is 23 or 25
 * hours long and no reader's zone can move a cell. The browser's own `Date`
 * setters would bring the browser's DST back into it.
 */

/** A `YYYY-MM-DD` key as the UTC midnight that starts it, or null. */
export function civilAt(key: string): number | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(key);
  if (!m) return null;
  const at = Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3]));
  return Number.isNaN(at) ? null : at;
}

/** The civil `YYYY-MM-DD` of a UTC-midnight instant — [civilAt]'s inverse. */
export function civilKey(at: number): string {
  const d = new Date(at);
  const y = String(d.getUTCFullYear()).padStart(4, "0");
  const m = String(d.getUTCMonth() + 1).padStart(2, "0");
  const day = String(d.getUTCDate()).padStart(2, "0");
  return `${y}-${m}-${day}`;
}

// ---------------------------------------------------------------------------
// Numbers
// ---------------------------------------------------------------------------

/**
 * A count, abbreviated once it stops being readable in full.
 *
 * The threshold is 10,000 rather than 1,000: a four-digit token count is
 * something an operator reads exactly, and rounding it to "1.2k" throws away
 * the digit they were looking at.
 *
 * ONE RULE AT EVERY MAGNITUDE: at most one decimal, and none that is zero.
 * Billions took two, so three ceilings side by side read "2.50B", "2.90B"
 * and "3B" beside readings of "31.1M".
 */
export function fmtCount(n: number | null | undefined): string {
  if (n == null || !Number.isFinite(n)) return EMPTY_VALUE;
  const abs = Math.abs(n);
  if (abs < 10_000) return n.toLocaleString();
  if (abs < 1_000_000) return `${whole((n / 1000).toFixed(abs < 100_000 ? 1 : 0))}k`;
  if (abs < 1_000_000_000) return `${whole((n / 1_000_000).toFixed(1))}M`;
  return `${whole((n / 1_000_000_000).toFixed(1))}B`;
}

/**
 * A count for a place four characters wide (the figure inside a ring): whole
 * under a thousand, then shortened as [fmtCount] shortens, a step sooner
 * ("2k", "2.4k", "12k"). The whole number is said beside it.
 */
export function fmtCountShort(n: number): string {
  if (!Number.isFinite(n) || Math.abs(n) < 1000) return fmtCount(n);
  if (Math.abs(n) < 10_000) return `${whole((n / 1000).toFixed(1))}k`;
  return fmtCount(Math.abs(n) < 1_000_000 ? Math.round(n / 1000) * 1000 : n);
}

/** A shortened figure that is whole at its precision says so: `60M`, not
 *  `60.0M`. The `.0` was a digit carrying nothing, on the ceilings a founder
 *  writes as round numbers above all ("60.0M/day and 900.0M/month"). */
const whole = (fixed: string) => fixed.replace(/\.0+$/, "");

/** Always the exact figure, grouped. For a cell a reader is comparing. */
export function fmtExact(n: number | null | undefined): string {
  return n == null || !Number.isFinite(n) ? EMPTY_VALUE : n.toLocaleString();
}

export function fmtPct(part: number, whole: number, digits = 0): string {
  if (!whole) return EMPTY_VALUE;
  return `${((part / whole) * 100).toFixed(digits)}%`;
}

/**
 * How many UTF-8 BYTES a string takes — the unit every engine text cap is
 * counted in. `length` counts UTF-16 code units, which agree with it only for
 * ASCII: a title in Japanese reaches a 256-byte cap at about 85 characters.
 */
export function utf8Bytes(s: string): number {
  return encoder.encode(s).length;
}

const encoder = new TextEncoder();

/**
 * How near its cap a text is before its field starts counting — the last
 * fifth. Earlier than that a counter is a number a reader is not deciding
 * anything with; at the cap it is too late to plan the sentence.
 */
const COUNT_FROM = 0.8;

/** What one text field says about its size against its cap. */
export interface TextBudget {
  bytes: number;
  limit: number;
  /** Past the cap: the engine would refuse it. */
  over: boolean;
  /** How far past it, for a sentence of the form's own; absent under the cap. */
  overBy: string | undefined;
  /** The line under the field: a count near the cap, the refusal past it. */
  line: string | undefined;
}

/**
 * How far a text is past a cap, in the unit a person counts.
 *
 * THE ENGINE'S CAPS ARE BYTES AND NOBODY COUNTS IN THEM, so the figure a reader
 * sees is characters, scaled by what this text's characters take. "About" where
 * they take more than a byte, since the scaling is then an estimate.
 */
export function overWords(value: string, limit: number): string {
  const bytes = utf8Bytes(value);
  const characters = [...value].length;
  const over = Math.ceil(((bytes - limit) * characters) / bytes);
  return `${bytes === characters ? "" : "about "}${plural(over, "character")} too long`;
}

/** As [overWords], for a whole a form has measured only in bytes: several fields sent as one. */
export function bytesOverWords(bytes: number, limit: number): string {
  return `about ${plural(bytes - limit, "character")} too long`;
}

/** Whether a size has reached the share of its cap worth counting down from. */
export function nearCap(bytes: number, limit: number): boolean {
  return bytes >= limit * COUNT_FROM;
}

/**
 * A text's size against the engine's cap, in the engine's unit (UTF-8 bytes,
 * of what is sent: the trimmed value).
 *
 * THE ONE WAY A FORM HOLDS A TEXT TO A CAP: measured and SAID, before the
 * press, and never cut. A field's `maxLength` is the cut — the browser drops
 * what a paste carries past it, silently, in characters rather than the
 * engine's bytes — and a prefill sliced to a length is the same cut made on
 * the reader's behalf. `remedy` is what the line past the cap tells them to
 * do, which is the field's to say.
 */
export function textBudget(
  value: string,
  limit: number,
  what: string,
  remedy = "Shorten it.",
): TextBudget {
  const text = value.trim();
  const bytes = utf8Bytes(text);
  const over = bytes > limit;
  const overBy = over ? overWords(text, limit) : undefined;
  const subject = what.replace(/^an? /, "This ");
  const line = over
    ? `${subject} is ${overBy}. ${remedy}`
    : nearCap(bytes, limit)
      ? charactersLeft(text, limit)
      : undefined;
  return { bytes, limit, over, overBy, line };
}

/** What a text near its cap has left, by the scale of [overWords]. */
function charactersLeft(text: string, limit: number): string {
  const bytes = utf8Bytes(text);
  const characters = [...text].length;
  const left = Math.floor(((limit - bytes) * characters) / bytes);
  return `${bytes === characters ? "" : "about "}${plural(left, "character")} left`;
}

/**
 * How many characters to cut from a text's end for it to fit a cap in bytes;
 * 0 for a text that fits. A BYTE COUNT MEANS NOTHING TO A PERSON and differs
 * from what they count outside ASCII, so the measure is the engine's and the
 * answer is the person's.
 */
export function charactersOver(text: string, limit: number): number {
  let bytes = utf8Bytes(text);
  const characters = Array.from(text);
  let cut = 0;
  while (bytes > limit) {
    cut += 1;
    bytes -= utf8Bytes(characters[characters.length - cut]!);
  }
  return cut;
}

/**
 * A size in bytes, in powers of 1024 and labelled as such: KiB, MiB, GiB, TiB.
 *
 * THE ENGINE'S LABELS, because the same size is printed by the CLI and said in
 * the node's own sentences (`8.0 GiB`), and the dashboard drew those powers of
 * 1024 as KB, MB and GB, so one banner read "Resizing 4.0 GB to 8.0 GB" over a
 * sentence about 8.0 GiB.
 */
export function fmtBytes(n: number | null | undefined): string {
  if (n == null || !Number.isFinite(n)) return EMPTY_VALUE;
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let v = n;
  let u = 0;
  while (v >= 1024 && u < units.length - 1) {
    v /= 1024;
    u++;
  }
  return `${v < 10 && u > 0 ? v.toFixed(1) : Math.round(v)} ${units[u]}`;
}

const TWO_FIGURES: Intl.NumberFormatOptions = Object.freeze({ maximumSignificantDigits: 2 });

/** A count of processors in use, to two figures: "3.1", "0.04", "12". */
export const fmtCores = (n: number) => numberFormat(undefined, TWO_FIGURES).format(n);

// ---------------------------------------------------------------------------
// Text
// ---------------------------------------------------------------------------

/**
 * Text as one line: a space for each run of white space and control characters,
 * none at its ends. What a title is sent as: a field keeps the tab a paste
 * brought, where nobody sees it, and the engine takes no title that holds one.
 */
export function oneLine(text: string): string {
  return text.replace(/[\s\p{Cc}]+/gu, " ").trim();
}

/**
 * A first word of PROSE is letters alone, with an apostrophe within. Any other
 * is a literal: an address (`http://localhost:5199`, `example.com`), a path, a
 * handle, a login (`token:review`), a node (`core-2`), an identifier
 * (`api.external_url`, `backup_age`) or anything quoted as code. Capitalised,
 * it is a different value: the sign-in screen read "Http://localhost:5199 isn't
 * an address for this deployment." The engine leaves the same words as they are
 * (`httpjson.Sentence`).
 */
const PROSE_WORD = /^\p{L}[\p{L}'’]*$/u;

/**
 * The engine's own words, opened as a sentence: the first letter capitalised,
 * unless the first word is a literal (no [PROSE_WORD]), which is written as the
 * engine wrote it. No full stop is added; see [asSentence] for that.
 */
export function openSentence(text: string): string {
  const s = text.trim();
  if (s === "") return s;
  const first = s.split(/\s/, 1)[0]!.replace(/[,;:.!?)]+$/, "");
  if (!PROSE_WORD.test(first)) return s;
  return s.charAt(0).toUpperCase() + s.slice(1);
}

/**
 * A clause as a sentence: its first letter capitalised ([openSentence]) and a
 * full stop after it. The engine writes a measurement as a clause, so its log
 * line can carry it after a colon ("backup_age: no verified backup
 * has been recorded"); a screen that prints it on its own line prints it as a
 * sentence.
 */
export function asSentence(clause: string): string {
  const head = openSentence(clause);
  if (head === "") return head;
  return /[.!?]$/.test(head) ? head : `${head}.`;
}

/** A human label from a snake_case or dotted engine identifier. */
export function humanize(key: string | null | undefined): string {
  if (!key) return "";
  return String(key)
    .replace(/[._]/g, " ")
    .replace(/\s+/g, " ")
    .trim()
    .replace(/^\w/, (c) => c.toUpperCase());
}

/**
 * A conversation key's two halves.
 *
 * The grammar is `{source}:{local}` — `jira:POC-7`, `slack:C9:1718.001`,
 * `github:acme/api#42` — and the local half may itself contain colons, so this
 * splits ONCE.
 */
export function splitConversationKey(key: string): { source: string; local: string } {
  const idx = (key ?? "").indexOf(":");
  if (idx < 0) return { source: "", local: key ?? "" };
  return { source: key.slice(0, idx), local: key.slice(idx + 1) };
}

/**
 * A clause said as a sentence of its own: its first letter capitalised, and a
 * full stop added where it ends without one.
 *
 * A HINT IS WRITTEN AS A CLAUSE — lower-case, unstopped: the engine's ("take
 * the backup again"), because its JSON body and the CLI print it alone, and
 * the route table's, which Not Found says. A screen that puts one before a
 * sentence of its own ran the two together: "…or from this one once it is
 * upgraded Whatever was written there…". A clause that already ends a
 * sentence keeps its own mark rather than gaining a second, and one with
 * nothing in it stays empty rather than becoming a lone full stop.
 */
export function sentence(clause: string): string {
  const s = clause.trim();
  if (!s) return "";
  const stopped = /[.!?…]$/.test(s) ? s : `${s}.`;
  return stopped.charAt(0).toUpperCase() + stopped.slice(1);
}

/**
 * A name made possessive: "PM's", and "Podcast Clips'" for a name ending in s,
 * since seat titles often end in a plural and "Clips's" reads as a mistake.
 */
export function possessive(name: string): string {
  return /s$/i.test(name) ? `${name}'` : `${name}'s`;
}

/**
 * "1 seat", "2 seats" — a count and its noun, agreeing.
 *
 * A helper rather than a ternary at every call site: the previous product
 * printed "1 humans", "1 seats" and "1 phases loaded" on three different
 * screens, which is the kind of thing nobody fixes one at a time.
 */
export function plural(n: number, one: string, many?: string): string {
  return `${n.toLocaleString()} ${n === 1 ? one : (many ?? `${one}s`)}`;
}

// ---------------------------------------------------------------------------
// Wall clock
// ---------------------------------------------------------------------------

/**
 * An instant as `<input type="datetime-local">` carries it, and back.
 *
 * THROUGH [zone], NOT THE NAIVE PAIR. The naive `new Date(value)` /
 * `toISOString().slice()` pair reads a wall time as the machine's and writes
 * one back in UTC, so it is wrong wherever [zone] and UTC differ — which is
 * every reader outside UTC: one in `Asia/Tokyo` who typed 09:00 got a window
 * starting nine hours late. These two convert through the zone every timestamp
 * is drawn in, so what a reader types is what the heading above the rows says.
 */

/** The wall-clock reading of an instant, `YYYY-MM-DDTHH:mm`. */
export function toWall(at: number): string {
  const p = wallParts(at, zone());
  return `${p.year}-${p.month}-${p.day}T${p.hour}:${p.minute}`;
}

/**
 * The instant a wall-clock reading names, or null when it names none.
 *
 * TWO PASSES, because the offset is a function of the instant and the instant
 * is what is being solved for. Read the wall time as if it were UTC, subtract
 * the zone's offset AT THAT GUESS to land near the answer, then subtract the
 * offset at the answer — which is the correction that matters on the two days
 * a year the first guess straddles a DST change. Inside a skipped hour there
 * is no such instant and inside a repeated one there are two; both land on a
 * defensible reading rather than on an error nobody could act on.
 */
export function fromWall(wall: string): number | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})/.exec(wall.trim());
  if (!m) return null;
  const naive = Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3]), Number(m[4]), Number(m[5]));
  if (Number.isNaN(naive)) return null;
  const tz = zone();
  const near = naive - zoneOffset(naive, tz);
  return naive - zoneOffset(near, tz);
}

/**
 * How far ahead of UTC a zone is at one instant, in milliseconds.
 *
 * Derived by formatting rather than by a table: `Intl` already holds every
 * zone's rules including the ones that changed last year, and a second copy of
 * them here would be wrong the first time a government moved a date.
 *
 * EXPORTED for `lib/cron.ts`, which projects a walked UTC instant into a
 * SCHEDULE's zone rather than into the reader's and so cannot go through
 * [toWall]/[fromWall]. It throws on a zone `Intl` does not know — the caller
 * decides what to do about that, and cron's answer is to report that it cannot
 * read the schedule rather than to quietly evaluate it somewhere else.
 */
export function zoneOffset(at: number, tz: string): number {
  const p = wallParts(at, tz);
  const asUTC = Date.UTC(
    Number(p.year),
    Number(p.month) - 1,
    Number(p.day),
    Number(p.hour),
    Number(p.minute),
    Number(p.second),
  );
  return asUTC - at;
}

/** One instant's calendar fields in a zone, zero-padded. */
function wallParts(at: number, tz: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const part of wallFormatter(tz).formatToParts(new Date(at))) {
    if (part.type !== "literal") out[part.type] = part.value;
  }
  return out;
}

// One formatter per zone, through `formatters.ts`: a range picker rebuilds its
// two fields on every keystroke.
function wallFormatter(tz: string): Intl.DateTimeFormat {
  return dateTimeFormat("en-US", tz, WALL);
}

const WALL: DateShape = Object.freeze({
  // `hourCycle: "h23"` RATHER THAN `hour12: false`, which is the legacy
  // spelling and selects h24 in some engines: midnight comes back as "24", the
  // previous day's twenty-fourth hour, and fed to Date.UTC it rolls the day
  // forward and lands a whole day out. `h23` is the explicit 00–23 cycle, so
  // there is no reading to fold back — and `hour12` takes precedence over
  // `hourCycle` where both are given, so it is absent rather than set to false.
  hourCycle: "h23",
  year: "numeric",
  month: "2-digit",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
});

// ---------------------------------------------------------------------------
// Values read out of the company document
// ---------------------------------------------------------------------------

/**
 * The order the engine declares a seat's per-phase chains in
 * (`config.PhaseLLM`), so a mapping renders in the order its reader wrote it
 * against rather than in whatever order a JSON object happened to arrive.
 *
 * `LLM_` in the name deliberately: "phase" means an integration's reconcile
 * phase elsewhere in this tree, and an unqualified `PHASE_ORDER` is how one of
 * two unrelated orders gets changed in the other's name.
 */
const LLM_PHASE_ORDER = ["default", "review", "intake"];

/** One row of a seat's model setting: which phase, and the chain it runs on. */
export interface PhaseChain {
  /** The mapping key, or "" when one chain covers every phase. */
  phase: string;
  /** The provider keys, first choice first, joined for reading. */
  chain: string;
}

/**
 * A seat's `llm:` field as rows a person reads.
 *
 * THREE SHAPES, ONE READING. A key and a chain are one row covering every
 * phase; a per-phase mapping is one row per phase it names. The seat screen
 * used to render the field as a React child, which drew a chain as its keys
 * glued together and threw on the mapping, taking the whole page with it.
 *
 * A fallback chain reads as "first, then second": the order is the whole
 * meaning of a chain, and a bare comma list reads as a set.
 *
 * `unknown` in, because this is the one reader standing between a field a
 * newer engine may shape differently and a render that must not throw.
 */
export function formatPhaseLLM(llm: unknown): PhaseChain[] {
  const chain = (keys: unknown): string => {
    if (typeof keys === "string") return keys.trim();
    if (!Array.isArray(keys)) return "";
    return keys
      .filter((k): k is string => typeof k === "string" && k.trim() !== "")
      .map((k) => k.trim())
      .join(", then ");
  };
  if (typeof llm === "string" || Array.isArray(llm)) {
    const only = chain(llm);
    return only ? [{ phase: "", chain: only }] : [];
  }
  if (!llm || typeof llm !== "object") return [];
  const rank = (phase: string) => {
    const at = LLM_PHASE_ORDER.indexOf(phase);
    return at < 0 ? LLM_PHASE_ORDER.length : at;
  };
  return Object.entries(llm as Record<string, unknown>)
    .map(([phase, keys], i) => ({ phase, chain: chain(keys), i }))
    .filter((row) => row.chain !== "")
    .sort((a, b) => rank(a.phase) - rank(b.phase) || a.i - b.i)
    .map(({ phase, chain: joined }) => ({ phase, chain: joined }));
}

/**
 * The mask the engine writes in place of a credential it will not send.
 *
 * `config.Redacted` in Go. A redacted document carries this in every
 * credential field holding a literal; a field holding one whole `${VAR}`
 * reference carries the reference, which NAMES a secret rather than being one.
 */
export const REDACTED = "__redacted__";

/** How a value read from the redacted document may be shown. */
export type ConfigValueKind = "empty" | "hidden" | "reference" | "literal";

/**
 * What a value read from the redacted document is, for rendering.
 *
 * `hidden` is the mask: a literal is set and its value is not on the wire. A
 * `reference` is ONE whole `${NAME}`, the only form the engine sends unmasked
 * in a credential field. Anything else is a `literal`.
 *
 * `secret` says the value comes from a CREDENTIAL field, and there a literal
 * is `hidden` as well. The engine is meant never to send one, but its
 * redaction took any value CONTAINING `${` for a reference, so
 * `Bearer sk-live-${SUFFIX}` reached the wire with its literal half intact.
 * What this dashboard prints must not depend on every engine it talks to
 * having got that right: a credential field shows a whole reference or
 * nothing.
 */
export function configValueKind(
  value: string | null | undefined,
  { secret = false }: { secret?: boolean } = {},
): ConfigValueKind {
  if (value == null || value === "") return "empty";
  if (value === REDACTED) return "hidden";
  // The grammar and the trim are `envref.Whole`'s, so what this calls a
  // reference is exactly what the engine resolves as one.
  if (isWholeReference(value)) return "reference";
  return secret ? "hidden" : "literal";
}

/**
 * How many nodes the fleet has, as the health push counted them — or that the
 * count is not known.
 *
 * `nodes` is ABSENT when the engine could not read the fleet's presence; it
 * is never 0, because the node answering is itself one. So an absence is said as an absence rather than
 * guessed at: "0 nodes" beside a page this node is serving is false, and "1
 * node" is a guess that hides a coordination plane nobody can reach.
 */
export function nodeCountLabel(nodes: number | null | undefined): string {
  if (nodes == null || !Number.isFinite(nodes) || nodes <= 0) return "node count unavailable";
  return plural(nodes, "node");
}

/**
 * How far back the event log can be read, as a sentence, from what the engine
 * REPORTED.
 *
 * NOT A LITERAL. Three screens said "the store keeps 30 days" in their own
 * copy while `store.EventHistory` was the only thing that decided it, so a
 * change to the retention would have left all three lying with nothing to
 * catch it. Until the engine's health has been read — the socket is down, or
 * no frame has arrived — the floor is not known, and the sentence says so
 * rather than having a number guessed for it: an operator told the wrong
 * floor stops paging early.
 */
export function eventHistoryLabel(seconds: number | null | undefined): string {
  const span = historySpan(seconds);
  return span ? `the store keeps ${span}` : "how far back the log goes is not known yet";
}

/**
 * The span a read of the event log covers, as the tail of a sentence ("the last
 * 30 days"), from the floor the engine REPORTED — for a count or an empty state
 * that is bounded by that floor and must say by how much. The same rounding as
 * {@link eventHistoryLabel}, so the two can never name different spans; a
 * floor not known yet gets the window's name, not a guessed number.
 */
export function eventHistorySpan(seconds: number | null | undefined): string {
  const span = historySpan(seconds);
  return span ? `the last ${span}` : "the event log's window";
}

function historySpan(seconds: number | null | undefined): string | null {
  if (seconds == null || !Number.isFinite(seconds) || seconds <= 0) return null;
  const days = Math.round(seconds / 86_400);
  if (days >= 1) return plural(days, "day");
  return plural(Math.max(1, Math.round(seconds / 3_600)), "hour");
}

/**
 * The first line of a body that says anything — what a row or a picker shows
 * of a comment or a question when there is one line to show it in.
 *
 * ONE COPY. It was three: the Inbox's list, its composer (which imported it
 * from the list) and the Home decision row, which kept a private duplicate.
 */
export function firstLine(body: string): string {
  return (
    body
      .split("\n")
      .find((l) => l.trim())
      ?.trim() ?? ""
  );
}

/**
 * "Good morning, Jane", in the READER's clock, which is whose morning it is,
 * and with the first word of their name. A reader nobody named is greeted
 * without one rather than as "there" or as a token id.
 *
 * THE READER'S CLOCK IS THE BROWSER'S ZONE (`toWall`), the same one every
 * timestamp on the page is drawn in. Home greets with it, and so does the
 * assistant's home.
 */
export function greeting(now: number, name: string): string {
  const hour = Number(toWall(now).slice(11, 13));
  // THE SMALL HOURS NAME NO PART OF THE DAY: "Good evening" at 01:11 read as a
  // clock that was wrong, and "Good morning" at 02:00 is no better, so from
  // midnight until five the greeting is a plain "Hello", true at any hour.
  const salute =
    hour < 5 ? "Hello" : hour < 12 ? "Good morning" : hour < 18 ? "Good afternoon" : "Good evening";
  const first = name.trim().split(/\s+/)[0] ?? "";
  return first ? `${salute}, ${first}` : salute;
}

/**
 * Names or clauses in a sentence: "a", "a and b", "a, b, and c".
 *
 * THE OXFORD COMMA IS LOAD-BEARING: a clause can carry its own "and" ("the
 * company's and every seat's token budget", "reviewing and evaluations"), so
 * without it the last two run together and read as one item. Joined here
 * rather than by `Intl.ListFormat`, which joins in the BROWSER's locale and
 * would put "、" between words that are themselves English.
 */
export function listed(parts: readonly string[]): string {
  if (parts.length < 3) return parts.join(" and ");
  return `${parts.slice(0, -1).join(", ")}, and ${parts.at(-1) ?? ""}`;
}
