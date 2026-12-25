/**
 * A five-field cron expression, in English and as the instants it fires at.
 *
 * The schedules screen printed `0 9 * * 1-5` and nothing else. A reader who
 * knows cron reads it; a founder reads five numbers and a dash and has to
 * trust that somebody got it right — on the one screen that says when the
 * company wakes itself up.
 *
 * TWO ANSWERS, because they are read at different moments. [describe] is a
 * sentence for a cell in a list: "weekdays at 09:00". [nextFires] is the
 * actual instants, for the one schedule a reader has opened and is asking
 * "and when does that mean" about — the engine already sends ONE next fire,
 * and the fires after it are what say whether an expression means what its
 * author thought.
 *
 * IN-TREE for the reason the markdown renderer is: cron is a small closed
 * grammar, and a library for it brings a parser, its OWN timezone database and
 * a recurrence engine for the five fields a schedule actually uses — where
 * `Intl` already holds every zone's rules and is the one this file projects
 * through (`lib/format.ts`'s [zoneOffset]).
 *
 * THE ENGINE REMAINS THE AUTHORITY. `next_run` on a row is the engine's own
 * computation and is what the screen shows as "next"; this is a reading aid
 * beside it, never a second source for the same fact. Where the two disagree
 * the engine is right, and the disagreement is worth seeing — which is why
 * this is drawn beside the engine's answer rather than instead of it.
 */

import { CRON_FIELDS } from "~/contract/cron.ts";
import { zoneOffset } from "./format.ts";
import { knownZone } from "./formatters.ts";

/** One parsed field: the set of values it matches, ascending. */
type Field = number[];

interface Cron {
  minute: Field;
  hour: Field;
  day: Field;
  month: Field;
  weekday: Field;
  /** True when the day-of-month field is `*`, which changes how weekday reads. */
  anyDay: boolean;
  /** True when the weekday field is `*`. */
  anyWeekday: boolean;
}

const DAY_LABEL = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
const MONTH_LABEL = [
  "January",
  "February",
  "March",
  "April",
  "May",
  "June",
  "July",
  "August",
  "September",
  "October",
  "November",
  "December",
];

/** A field as an expression writes it: its key in the grammar and what a sentence calls it. */
const FIELDS: readonly { readonly key: keyof typeof CRON_FIELDS; readonly words: string }[] = [
  { key: "minute", words: "minute" },
  { key: "hour", words: "hour" },
  { key: "day-of-month", words: "day of the month" },
  { key: "month", words: "month" },
  { key: "day-of-week", words: "weekday" },
];

/**
 * Parse one field into the values it matches, or say what is wrong with it.
 *
 * THE ENGINE'S GRAMMAR, rule for rule (`internal/cron`'s parseField): terms
 * split on commas, a step after the first `/`, a range at the first `-` after
 * the term's first character, a bare value with a step running to the field's
 * end, and a name read only in the field that has it. The bounds and the names
 * are the engine's own ([CRON_FIELDS]). Day-of-week takes 0 to 7 and folds 7
 * onto Sunday AFTER the range is read, so `6-7` is the weekend it says rather
 * than a range that runs backwards.
 *
 * A REFUSAL NAMES THE FIELD. This answered null for any mistake, and the form
 * said "this is not a cron expression: five fields" of `61 25 * * *`, which
 * has five fields and one minute out of range.
 */
function parseField(raw: string, key: keyof typeof CRON_FIELDS, words: string): Field | string {
  const { min: lo, max: hi } = CRON_FIELDS[key];
  const out = new Set<number>();
  for (const part of raw.split(",")) {
    const term = part.trim();
    if (term === "") return `The ${words} has an empty entry between its commas.`;
    const slash = term.indexOf("/");
    const base = (slash < 0 ? term : term.slice(0, slash)).trim();
    let step = 1;
    if (slash >= 0) {
      const n = integer(term.slice(slash + 1));
      if (n === null || n < 1) {
        return `The ${words}’s step, after the “/”, must be a whole number above 0.`;
      }
      step = n;
    }
    let from: number;
    let to: number;
    if (base === "*") {
      from = lo;
      to = hi;
    } else if (base.slice(1).includes("-")) {
      // AT THE FIRST DASH, as the engine cuts it. The first character is
      // skipped only in deciding whether this IS a range: a leading `-` is a
      // negative value, refused as a value rather than as a range.
      const dash = base.indexOf("-");
      const first = value(base.slice(0, dash), key);
      const second = value(base.slice(dash + 1), key);
      if (first === null || second === null) return outside(key, words);
      if (second < first) {
        return `The ${words} range ${base} runs backwards. A range does not wrap, so write it as two ranges.`;
      }
      from = first;
      to = second;
    } else {
      const first = value(base, key);
      if (first === null) return outside(key, words);
      // A BARE VALUE WITH A STEP is a range to the end of the field
      // (`5/10` in the minute field is 5, 15, 25 and on), while a bare
      // value alone is only itself.
      from = first;
      to = slash < 0 ? first : hi;
    }
    // SUNDAY IS BOTH 0 AND 7, folded once the range is read: a schedule
    // written `0 9 * * 7` that silently matched nothing would be a schedule
    // that never fires with nothing on the screen to say why.
    for (let v = from; v <= to; v += step) out.add(key === "day-of-week" && v === 7 ? 0 : v);
  }
  return [...out].sort((a, b) => a - b);
}

/** A value of the field, by its number or its name, or null outside the field. */
function value(raw: string, key: keyof typeof CRON_FIELDS): number | null {
  const { min, max, names } = CRON_FIELDS[key];
  const token = raw.trim().toLowerCase();
  const named = (names as readonly string[]).indexOf(token);
  if (named >= 0) return min + named;
  const n = integer(token);
  if (n === null || n < min || n > max) return null;
  return n;
}

/** A whole number as the engine's `strconv.Atoi` reads one, or null. */
function integer(raw: string): number | null {
  const text = raw.trim();
  if (!/^[+-]?\d+$/.test(text)) return null;
  const n = Number(text);
  return Number.isSafeInteger(n) ? n : null;
}

/** What a field takes, as the sentence that refuses anything else. */
function outside(key: keyof typeof CRON_FIELDS, words: string): string {
  const { min, max, names } = CRON_FIELDS[key];
  const named =
    names.length > 0
      ? `, or ${names[0]!.toUpperCase()} to ${names[names.length - 1]!.toUpperCase()}`
      : "";
  return `The ${words} must be ${min} to ${max}${named}.`;
}

/** A whole expression read, or what is wrong with it, field by field in order. */
function readCron(expression: string): Cron | string {
  const parts = (expression ?? "").trim().split(/\s+/).filter(Boolean);
  if (parts.length !== FIELDS.length) {
    return `A cron expression has five fields: minute, hour, day of the month, month and weekday. This one has ${parts.length}.`;
  }
  const read: Field[] = [];
  for (const [i, { key, words }] of FIELDS.entries()) {
    const field = parseField(parts[i] as string, key, words);
    if (typeof field === "string") return field;
    read.push(field);
  }
  const [minute, hour, day, month, weekday] = read as [Field, Field, Field, Field, Field];
  return {
    minute,
    hour,
    day,
    month,
    weekday,
    anyDay: parts[2] === "*",
    anyWeekday: parts[4] === "*",
  };
}

/**
 * Parse a whole expression, or null when it is not one the engine reads.
 *
 * Returns null rather than a guess: the engine is what runs the schedule, so a
 * reading aid that could not parse an expression must say so, and inventing a
 * reading would put a sentence on the screen that the engine does not act on.
 */
export function parseCron(expression: string): Cron | null {
  const read = readCron(expression);
  return typeof read === "string" ? null : read;
}

/**
 * What is wrong with an expression, in a sentence naming the field ("The
 * minute must be 0 to 59."), or null when the engine reads it.
 */
export function cronProblem(expression: string): string | null {
  const read = readCron(expression);
  return typeof read === "string" ? read : null;
}

/**
 * The expression as a sentence, or null when it cannot be read.
 *
 * A SENTENCE FOR THE COMMON SHAPES and a fallback for the rest: the point is
 * that a founder can read the schedules their company actually has, not that
 * every expression cron admits gets prose. An expression this does not have a
 * phrase for still renders — as its own text, beside the engine's next fire.
 */
export function describe(expression: string): string | null {
  const cron = parseCron(expression);
  if (!cron) return null;

  const when = timeOf(cron);
  // A TIME THAT RECURS THROUGH THE DAY already says "every day": every hour,
  // or every Nth, is a sentence that has no day it skips. Appended anyway it
  // read "every 20 minutes every day" and "every 4 hours at :00 past every
  // day" — the second one not English — on the header of the one page about
  // the schedule, where the sentence is drawn whole.
  const recurs = cron.hour.length === 24 || stepOf(cron.hour, 0, 23) > 0;
  const days = daysOf(cron);
  const months = monthsOf(cron);
  return [when, recurs && days === "every day" ? "" : days, months].filter(Boolean).join(" ");
}

function timeOf(cron: Cron): string {
  const everyMinute = cron.minute.length === 60;
  const everyHour = cron.hour.length === 24;
  if (everyMinute && everyHour) return "every minute";
  if (everyMinute) return `every minute of ${list(cron.hour.map(hh))}`;
  const step = stepOf(cron.minute, 0, 59);
  if (step && everyHour) return `every ${step} minutes`;
  if (everyHour) return `${list(cron.minute.map(mm))} past every hour`;
  const hourStep = stepOf(cron.hour, 0, 23);
  if (hourStep && cron.minute.length === 1) {
    return `every ${hourStep} hours at ${mm(cron.minute[0] as number)} past`;
  }
  if (cron.minute.length === 1) {
    return `at ${list(cron.hour.map((h) => clock(h, cron.minute[0] as number)))}`;
  }
  return `at ${list(cron.minute.map(mm))} past ${list(cron.hour.map(hh))}`;
}

function daysOf(cron: Cron): string {
  // BOTH FIELDS RESTRICTED IS AN **OR** IN CRON, which is the one rule people
  // get wrong: `0 0 1 * 1` fires on the first of the month AND on every
  // Monday, not on a Monday that is the first.
  if (!cron.anyDay && !cron.anyWeekday) {
    return `on ${ordinals(cron.day)} and on ${weekdays(cron.weekday)}`;
  }
  if (!cron.anyDay) return `on ${ordinals(cron.day)}`;
  if (!cron.anyWeekday) return `on ${weekdays(cron.weekday)}`;
  return "every day";
}

function monthsOf(cron: Cron): string {
  if (cron.month.length === 12) return "";
  return `in ${list(cron.month.map((m) => MONTH_LABEL[m - 1] as string))}`;
}

function weekdays(days: Field): string {
  if (days.length === 5 && days.every((d) => d >= 1 && d <= 5)) return "weekdays";
  if (days.length === 2 && days.includes(0) && days.includes(6)) return "weekends";
  return list(days.map((d) => DAY_LABEL[d] as string));
}

function ordinals(days: Field): string {
  return list(days.map((d) => `the ${d}${suffix(d)}`));
}

function suffix(n: number): string {
  if (n % 100 >= 11 && n % 100 <= 13) return "th";
  return ["th", "st", "nd", "rd"][n % 10] ?? "th";
}

/** The step of an evenly spaced full-range field, or 0 when it is not one. */
function stepOf(field: Field, lo: number, hi: number): number {
  if (field.length < 2 || field[0] !== lo) return 0;
  const step = (field[1] as number) - lo;
  if (step < 2) return 0;
  for (let i = 0; i < field.length; i++) {
    if (field[i] !== lo + i * step) return 0;
  }
  // The last value must be the last one that fits, or the field is a list
  // that merely starts evenly.
  return (field[field.length - 1] as number) + step > hi ? step : 0;
}

function mm(m: number): string {
  return `:${String(m).padStart(2, "0")}`;
}

function hh(h: number): string {
  return `${String(h).padStart(2, "0")}:00`;
}

function clock(h: number, m: number): string {
  return `${String(h).padStart(2, "0")}:${String(m).padStart(2, "0")}`;
}

function list(items: string[]): string {
  if (items.length <= 2) return items.join(" and ");
  return `${items.slice(0, -1).join(", ")} and ${items[items.length - 1]}`;
}

/**
 * The next `count` instants this expression fires at, after `from`.
 *
 * IN THE SCHEDULE'S OWN ZONE, which is a REQUIRED argument because there is no
 * safe default for it. The engine evaluates a schedule in the zone its row
 * names (`internal/schedule/entries.go` resolves it, `Expr.FireTimes` takes the
 * `*time.Location`), so a reading aid that assumed UTC was not merely wrong
 * across a daylight-saving change — it was wrong by the zone's STANDING offset
 * on every row of every company that does not run in UTC. `0 9 * * 1-5` in
 * `Asia/Tokyo` fires at 00:00Z and this listed 09:00Z, nine hours late, for
 * ever. A parameter with a default would have kept that silent at the one call
 * site that forgot it, so the type refuses one.
 *
 * WALKED IN UTC AND MATCHED ON THE LOCAL PROJECTION, as the engine does
 * (`internal/cron`'s package doc): every UTC instant has exactly one local
 * reading, so an hour the clock skips holds no fire. Of two minutes it reads alike
 * only the first is one where the expression names hours; one of every hour is an
 * interval and goes on through both. Constructing local times instead — the obvious
 * way to skip whole days — has to invent an answer for the skipped hour.
 *
 * Minute by minute, capped: cron's own resolution is a minute, and an
 * expression that fires once a year would otherwise walk half a million
 * iterations. The cap returns what it found rather than throwing, and a
 * caller that got fewer than it asked for says so.
 */
export function nextFires(expression: string, from: Date, zone: string, count = 5): Date[] {
  const cron = parseCron(expression);
  if (!cron || count <= 0) return [];
  const project = projector(zone);
  if (!project) return [];
  const out: Date[] = [];
  // Start at the next whole minute: a fire at the current minute has either
  // happened or is happening, and neither is "next".
  let at = Math.floor(from.getTime() / 60_000) * 60_000 + 60_000;
  if (!Number.isFinite(at)) return [];

  // Two years of minutes, which covers every expression a schedule can hold
  // — the coarsest is one day of one month.
  const limit = 366 * 2 * 24 * 60;
  // ONE reused Date for the projection. The walk allocates nothing per minute
  // that it does not return, because the full horizon is a million of them.
  const local = new Date(0);
  for (let i = 0; i < limit && out.length < count; i++) {
    local.setTime(project(at));
    if (matches(cron, local) && (cron.hour.length === 24 || !readBefore(at, zone))) {
      out.push(new Date(at));
    }
    at += 60_000;
  }
  return out;
}

/**
 * How far apart two looks at a zone's offset may be, in milliseconds.
 *
 * Six hours because two offset changes inside one window would go unseen, and no
 * zone in the modern database has two: the busiest is Morocco at four a year, whose
 * closest pair is weeks apart. It is not a guess about how a zone behaves at a
 * boundary — that is bisected to the minute — only about how often a government can
 * move a clock.
 */
const PROBE = 6 * 3_600_000;

/**
 * Whether the zone's clock had read this instant's minute once already when it was
 * turned back: the minute that read the same lies as far back as the clock was turned.
 */
function readBefore(at: number, zone: string): boolean {
  const before = zoneOffset(at - PROBE, zone);
  const back = before - zoneOffset(at, zone);
  return back > 0 && zoneOffset(at - back, zone) === before;
}

/**
 * A walked instant's LOCAL reading in `zone`, as an epoch this file can take
 * `getUTC…` off — or null when the runtime cannot read that zone at all.
 *
 * NOT AN `Intl` CALL PER MINUTE. Formatting each of the horizon's 1,054,080
 * minutes costs seconds, and the horizon is walked in full by exactly the
 * expression a reader is most likely to have mistyped — `0 0 31 2 *` fires
 * never. A zone's offset is instead piecewise constant with a handful of
 * breakpoints a year, so this measures it once per [PROBE] window and finds the
 * breakpoint EXACTLY, by bisection, on the rare window that straddles one.
 *
 * Returns a CLOSURE rather than a cache keyed on the zone, because the state
 * it holds is one walk's position and the next walk starts somewhere else.
 */
function projector(zone: string): ((at: number) => number) | null {
  // A ZONE THIS RUNTIME CANNOT READ IS NOT UTC. Falling back would put a list
  // of instants on the screen that the engine does not fire at, with nothing
  // saying so — the same trade [parseCron] already refuses for an expression
  // it cannot read. Asked once a zone (`formatters.ts`), so a list of
  // schedules in it builds nothing a row.
  if (knownZone(zone) === null) return null;
  let offset = 0;
  // The offset is known to hold on [_, until). `-Infinity` makes the first
  // call measure, whatever instant the walk starts at.
  let until = -Infinity;
  return (at) => {
    if (at >= until) {
      offset = zoneOffset(at, zone);
      until = at + PROBE;
      if (zoneOffset(until, zone) !== offset) until = changeover(at, until, offset, zone);
    }
    return at + offset;
  };
}

/**
 * The first whole minute in `(lo, hi]` whose offset is no longer `offset`.
 *
 * Both ends are minute-aligned and the walk is too, so the answer is exactly
 * the instant the walk must re-measure at — a half-hour zone (`Australia/
 * Lord_Howe` moves by thirty minutes) is no different from a whole-hour one.
 */
function changeover(lo: number, hi: number, offset: number, zone: string): number {
  while (hi - lo > 60_000) {
    const mid = Math.floor((lo + hi) / 2 / 60_000) * 60_000;
    if (mid <= lo || mid >= hi) break;
    if (zoneOffset(mid, zone) === offset) lo = mid;
    else hi = mid;
  }
  return hi;
}

/**
 * Whether `local` — a walked instant already PROJECTED into the schedule's
 * zone — is one this expression fires at.
 *
 * The `getUTC…` readers are how a projection is read back: the projection is
 * an epoch shifted by the zone's offset, so its UTC fields ARE the schedule's
 * wall clock. Reading the local ones instead would apply the browser's zone
 * on top of the schedule's.
 */
function matches(cron: Cron, local: Date): boolean {
  if (!cron.minute.includes(local.getUTCMinutes())) return false;
  if (!cron.hour.includes(local.getUTCHours())) return false;
  if (!cron.month.includes(local.getUTCMonth() + 1)) return false;
  const day = cron.day.includes(local.getUTCDate());
  const weekday = cron.weekday.includes(local.getUTCDay());
  // THE **OR** AGAIN, and it is the rule this whole file exists to make
  // visible: with both fields restricted a fire needs only one of them.
  if (!cron.anyDay && !cron.anyWeekday) return day || weekday;
  return day && weekday;
}
