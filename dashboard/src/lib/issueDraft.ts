/**
 * An issue for Crewlet's own tracker, about a step a review marked as a likely
 * bug in Crewlet, one the engine found in itself, or a finding the Advisor's model
 * put down to one: the text a person starts from, and the link that opens it in
 * GitHub's form (ADR-2996).
 *
 * NOTHING HERE SENDS IT. The tracker is public and a step's words are a tool's:
 * a path, a host, somebody's message. No filter tells which of them are private,
 * so a person reads the text, changes it and files it. What the engine found in
 * itself has no field for anybody's words (`internal/issuereport`), and it sends
 * that only for a company that chose so (ADR-0101): for any other a person does.
 *
 * WHAT THE PAGE KNOWS AND THE ISSUE LEAVES OUT: whose turn it was, the turn's id,
 * the company and this dashboard's address. None helps a maintainer, and each
 * names the company; a mark carries none of them, so none is taken here.
 */

import { HARNESS_PRODUCTS } from "~/contract/models.ts";
import type { IssueReportRow } from "~/protocol/issueReports.ts";
import { plural } from "./format.ts";
import { stepCounts, type StepMark } from "./phases.ts";
import { STORAGE_KEYS } from "./storage.ts";

/** Crewlet's tracker. */
const ISSUES = "https://github.com/crewlet/crewlet/issues";

/** GitHub's form for a new issue on it. */
const NEW_ISSUE = `${ISSUES}/new`;

/** Where a security problem goes instead: the project's private report (SECURITY.md). */
export const PRIVATE_REPORT = "https://github.com/crewlet/crewlet/security/advisories/new";

/** The longest title GitHub takes, in characters. */
const TITLE_LIMIT = 256;

/** The longest title a draft starts with: GitHub's list shows about a line of it. */
const DRAFT_TITLE = 120;

/**
 * How long a link may be ONCE ENCODED A SECOND TIME ([encodedAgain]): GitHub
 * sends a reader who is not signed in to its sign-in page with the whole link
 * encoded inside that page's address. Measured signed out: 6,971 kept its text
 * and 6,987 came back as an error.
 */
const LINK_LIMIT = 6_900;

/** An issue's two texts, as GitHub's form has them. */
export interface IssueText {
  title: string;
  body: string;
}

/** How often a finding's turns met the step, over the week it was counted in. */
export interface StepsCounted {
  turns: number;
  agents: number;
  /** The turns whose reviews called it a bug in Crewlet. */
  crewlet: number;
}

/**
 * The issue about `mark`: what went wrong and how often, on what, and what was
 * printed, under the headings of the project's bug report. `version` is the
 * Crewlet running now, "" where it is not known.
 *
 * A REASON GIVEN FOR ANOTHER CAUSE IS LEFT OUT: a finding may rest on a step
 * whose own review put it down to the setup, which argues against the issue it
 * would stand in.
 */
export function issueDraft(
  mark: StepMark,
  { version, counted }: { version: string; counted?: StepsCounted | undefined },
): IssueText {
  const what = mark.last || mark.first || lowered(stepCounts(mark));
  const step = [
    `Step: ${mark.call ? `${mark.tool}: ${mark.call}` : mark.tool}`,
    `Result: ${stepCounts(mark)}`,
    ...(mark.cause === "crewlet" && mark.why ? [`Reviewer: ${mark.why}`] : []),
  ];
  // THE ENGINE'S OWN WORDS, and a release it held to digits and dots, so these
  // need no code block.
  const harness = [HARNESS_PRODUCTS[mark.harness] ?? mark.harness, mark.release]
    .filter(Boolean)
    .join(" ");
  const environment = [
    ...(version ? [`- Crewlet version: ${version}, when this was drafted`] : []),
    ...(harness ? [`- Coding harness: ${harness}`] : []),
    ...(mark.runIn ? [`- Where the agent ran (\`run_in\`): ${mark.runIn}`] : []),
  ];
  const printed = [mark.first, mark.last].filter(Boolean);
  const sections = [
    `## What happened\n\n${metAs(counted)}\n\n${fenced(step)}`,
    ...(environment.length > 0 ? [`## Environment\n\n${environment.join("\n")}`] : []),
    ...(printed.length > 0 ? [`## Logs\n\n${fenced(printed)}`] : []),
  ];
  return {
    title: cut(`${mark.tool}: ${what}`, DRAFT_TITLE),
    body: `${sections.join("\n\n")}\n`,
  };
}

/**
 * The issue about a bug the engine found in itself: its own report, whole. That
 * says all a maintainer asks of an engine (its version, how it runs, where in the
 * source and how often), and its fingerprint is this bug's on every engine, so
 * the issues of two companies are seen to be one.
 */
export function defectDraft({
  title,
  payload,
}: Pick<IssueReportRow, "title" | "payload">): IssueText {
  const report = (payload ?? {}) as Record<string, unknown>;
  // A LINE FOR EACH FIELD, as the guide prints one: indented through, a panic's
  // frames alone would outgrow the link that carries it.
  const lines = Object.entries(report).map(([key, value], i, all) => {
    const comma = i < all.length - 1 ? "," : "";
    return `  ${JSON.stringify(key)}: ${JSON.stringify(value)}${comma}`;
  });
  return {
    title: cut(typeof report.site === "string" ? `${title}: ${report.site}` : title, DRAFT_TITLE),
    body:
      "## What happened\n\nCrewlet found this bug in its own code. Its report of it, which holds " +
      `nothing of the company that runs it:\n\n${fenced(["{", ...lines, "}"], "json")}\n`,
  };
}

/** A finding the Advisor's model looked into, in what an issue may say of it. */
export interface LookedFinding {
  /** Its class's sentence, the same for every company. */
  title: string;
  /** The engine's own name for what it is about, an error's, "" where it has none. */
  named: string;
  /** Its numbers, each with what it counts. */
  counted: readonly string[];
  /** What the model said causes it. */
  cause: string;
}

/**
 * The issue about a finding the Advisor's model put down to a bug in Crewlet: what the
 * engine found, how often, and what the model made of it. WHOSE IT IS STAYS OUT, the
 * seats, the servers and the records it names among it; the cause can name one, being a
 * model's words, so it stands with the text a person is told to read first.
 */
export function lookDraft(
  { title, named, counted, cause }: LookedFinding,
  { version }: { version: string },
): IssueText {
  const what = [title.replace(/\.$/, ""), named].filter(Boolean).join(": ");
  const found = [`Found: ${what}`, ...counted, ...(cause ? [`Cause: ${cause}`] : [])];
  const sections = [
    "## What happened\n\nCrewlet's Advisor found this on a running engine, and its model " +
      `looked into what causes it:\n\n${fenced(found)}`,
    ...(version ? [`## Environment\n\n- Crewlet version: ${version}, when this was drafted`] : []),
  ];
  return {
    title: cut([named, cause || title].filter(Boolean).join(": "), DRAFT_TITLE),
    body: `${sections.join("\n\n")}\n`,
  };
}

/** Crewlet's issues that name `fingerprint`: whoever has reported that bug already. */
export const issuesAbout = (fingerprint: string) =>
  `${ISSUES}?${new URLSearchParams({ q: `is:issue ${fingerprint}` }).toString()}`;

/** How the step was met: by one turn, or counted over a finding's week. */
function metAs(counted: StepsCounted | undefined): string {
  const opinion = "marked it as a likely bug in Crewlet";
  if (!counted) {
    return `A step of an agent's run went wrong, and the turn's reviewer ${opinion}.`;
  }
  const { turns, agents, crewlet } = counted;
  const reviewers =
    crewlet < turns ? `The reviewers of ${crewlet} of those turns` : "Their reviewers";
  return (
    `In 7 days the same step went wrong in ${plural(turns, "turn")} of ` +
    `${plural(agents, "agent")}. ${reviewers} ${opinion}. The newest:`
  );
}

/**
 * Lines anybody may have written, in a code block they cannot end: a longer
 * fence than any run of backticks in them. Outside one, a line a tool printed
 * could call a person (`@name`) or close an issue (`Closes #1`) as whoever files
 * this.
 */
function fenced(lines: readonly string[], language = "text"): string {
  const text = lines.join("\n");
  const longest = Math.max(0, ...Array.from(text.matchAll(/`+/g), (run) => run[0].length));
  const fence = "`".repeat(Math.max(3, longest + 1));
  return `${fence}${language}\n${text}\n${fence}`;
}

/** `text` within `max` characters, cut at a whole one and marked where it is longer. */
function cut(text: string, max: number): string {
  const chars = Array.from(text);
  return chars.length <= max ? text : `${chars.slice(0, max - 1).join("")}…`;
}

const lowered = (s: string) => s.charAt(0).toLowerCase() + s.slice(1);

/**
 * The link that opens a text in GitHub's form, and whether it holds the whole of
 * it: past [LINK_LIMIT] it holds the title alone, which always fits, and the
 * person pastes the rest, which a longer link would lose at GitHub's sign-in.
 */
export function issueLink({ title, body }: IssueText): { href: string; whole: boolean } {
  const fields = { title: cut(title, TITLE_LIMIT) };
  const whole = formLink({ ...fields, body });
  return encodedAgain(whole) <= LINK_LIMIT
    ? { href: whole, whole: true }
    : { href: formLink(fields), whole: false };
}

/** GitHub's form with its fields filled in. */
const formLink = (fields: Record<string, string>) =>
  `${NEW_ISSUE}?${new URLSearchParams(fields).toString()}`;

/**
 * How long `link` is inside GitHub's sign-in address, which writes three
 * characters for every one that is not a letter, a digit or one of `_.-~`.
 */
const encodedAgain = (link: string) => link.replace(/[^\w.~-]/g, "%00").length;

/**
 * What somebody wrote in the draft about `about`, kept for the tab: leaving the
 * page it is on, or folding it away, loses none of it. Null where nobody
 * changed the draft, or where the browser refuses storage.
 */
export function keptIssue(about: string): IssueText | null {
  try {
    const kept: unknown = JSON.parse(sessionStorage.getItem(keptUnder(about)) ?? "null");
    const { title, body } = (kept ?? {}) as Partial<Record<keyof IssueText, unknown>>;
    return typeof title === "string" && typeof body === "string" ? { title, body } : null;
  } catch {
    return null;
  }
}

/** Keep what somebody wrote in the draft about `about`, or with null let it go. */
export function keepIssue(about: string, text: IssueText | null): void {
  try {
    if (text) sessionStorage.setItem(keptUnder(about), JSON.stringify(text));
    else sessionStorage.removeItem(keptUnder(about));
  } catch {
    // Refused: the draft is held for as long as it is on screen.
  }
}

const keptUnder = (about: string) => `${STORAGE_KEYS.issueDrafts}${about}`;
