// @vitest-environment node
/**
 * The dashboard's sentences carry no em dash: every string, template and run
 * of JSX text any of its modules ships, read through the one walk every copy
 * gate shares (`shippedText`), so a comment is free to use one. The copy uses
 * commas, colons, parentheses and full stops instead.
 *
 * ONE GATE FOR THE WHOLE DASHBOARD. It was two, one for the Chatlet workspace
 * and one for Spend, and an em dash outside both shipped in a navigation hint,
 * the direct-message refusal, the org builder's contact help and a trace
 * tooltip with nothing to stop it.
 *
 * A TEXT THAT IS AN EM DASH AND NOTHING ELSE is a mark rather than a
 * sentence (a group's React key, a cell's empty value) and is not judged,
 * but only where it is WHOLE (`ShippedText.whole`): a string literal, a
 * template with nothing substituted, or JSX text that is its element's only
 * child. The constant part of a template beside a substitution (a space, the
 * dash and a space, then `${held}`) and JSX text beside an expression (the
 * dash, then `{count}`) trim to a lone dash too, and each is the joint of a
 * sentence: excused by its trimmed text alone, three such joints shipped in
 * the merge panel and Settings › Gitlet.
 */

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { expect, test } from "vitest";
import { modules, shippedText, type ShippedText } from "~/test/source.ts";

/** Spelled by its code point, so this file holds no em dash of its own. */
const EM_DASH = String.fromCodePoint(0x2014);

test("the dashboard's shipped sentences carry no em dash", () => {
  const read = modules().filter((m) => !m.path.startsWith("test/"));
  expect(read.length, "the gate read too few of the dashboard's modules").toBeGreaterThan(300);
  const found: string[] = [];
  for (const module of read) {
    for (const { text, line, whole } of shippedText(module)) {
      if (text.includes(EM_DASH) && !(whole && text.trim() === EM_DASH)) {
        found.push(`${module.path}:${line} ${text.trim()}`);
      }
    }
  }
  expect(found).toEqual([]);
});

/*
 * ONE SPELLING OF COLOUR in the dashboard's own words. Brand and its setup,
 * the inline colour reference, the artifact schema's field and every brand
 * sentence say "colour"; the seat form's picker and the note widget said
 * "Color", so adding a seat and setting the brand spelled one word two ways.
 * Only prose is judged (a text with a space, or one that starts with a
 * capital): a CSS property, a data key and a dotted path are the platform's
 * names, as is a font family's own name, and so is a property a stylesheet's
 * text declares (`color:`), which a page's own runtime ships as one string.
 */
const COLOR = /(?<![-.\w])colou?r(?:s|ed|ing)?(?![-.\w])(?!\s*:)/gi;
const FONT_NAMES = /\b(?:Apple|Noto|Segoe UI) Color Emoji\b/g;

test("the dashboard's shipped prose spells colour one way", () => {
  const read = modules().filter((m) => !m.path.startsWith("test/") && !/\.test\./.test(m.path));
  const found: string[] = [];
  for (const module of read) {
    for (const { text, line } of shippedText(module)) {
      const prose = text.replace(FONT_NAMES, "").trim();
      if (!/\s/.test(prose) && !/^[A-Z]/.test(prose)) continue;
      for (const [word] of prose.matchAll(COLOR)) {
        if (!/^colour/i.test(word)) found.push(`${module.path}:${line} ${word}`);
      }
    }
  }
  expect(found).toEqual([]);
});

/*
 * NOBODY WAITS FOR "THE ENGINE". A dialog whose write is out says why it cannot
 * close in the words `lib/waiting.ts` holds, which the dashboard's `Modal` and
 * `ConfirmModal` use unless a dialog waits for something of its own; forty-one
 * dialogs spelled "Waiting for the engine to answer" instead, naming a part of
 * the product a reader never sees, and saying it while a step-up was asking
 * the reader. And Chatlet's own sentences say Crewlet, the product a person
 * runs, where they said "the engine".
 */
test("no shipped sentence says a reader is waiting for the engine", () => {
  const found: string[] = [];
  for (const module of modules().filter(
    (m) => !/\.test\./.test(m.path) && !m.path.startsWith("test/"),
  )) {
    for (const { text, line } of shippedText(module)) {
      if (/waiting for the engine/i.test(text)) found.push(`${module.path}:${line} ${text.trim()}`);
    }
  }
  expect(found).toEqual([]);
});

test("Chatlet's shipped prose never calls Crewlet the engine", () => {
  const chat = modules().filter(
    (m) => m.path.startsWith("routes/chatlet/") && !/\.test\./.test(m.path),
  );
  expect(chat.length, "the gate read too few of Chatlet's modules").toBeGreaterThan(30);
  const found: string[] = [];
  for (const module of chat) {
    for (const { text, line } of shippedText(module)) {
      const prose = text.trim();
      if (/\s/.test(prose) && /\bengine\b/i.test(prose))
        found.push(`${module.path}:${line} ${prose}`);
    }
  }
  expect(found).toEqual([]);
});

/*
 * THE DASHBOARD SAYS WHAT `docs/reference/words.md` SAYS. Its table names the
 * word for each thing and, under "Held", the older ones a machine can judge
 * (a seat, a unit, a box, the company), each also in the plural. What stands in
 * an element is always read by somebody. Any other text is judged where it is
 * prose, with a space (" seats" after a number has one) or a capital, and not a
 * class name, which goes through `cx` or a `className`. An identifier in it is
 * none: a path, a file, a flag, a selector, a stylesheet's property, and what
 * stands in a `<code>`.
 *
 * WHAT THERE WAS IS COUNTED, AND THE COUNT ONLY SHRINKS: `copy.words.txt` beside
 * this has a line for each file with such a word, and how many it has. More is
 * refused, fewer is a number to lower in the same change, and a file without a
 * line has none. Text that moves takes its number along. No test can tell a
 * sentence that was always there from a new one in its place, so a reviewer
 * refuses a number that grows.
 */
const WORDS_PAGE = "docs/reference/words.md";
const COUNTS = "src/app/copy.words.txt";

/** What is right as it is, each with its reason: a new one passes. */
const KEPT: readonly { said: RegExp; why: string }[] = [
  {
    said: /\b(?:text|search|check|tick|dialog|input|message) ?box(?:es)?\b/gi,
    why: "a part of a page that one types in or ticks",
  },
  {
    said: /\boutside (?:of )?(?:the|your|this) company\b/gi,
    why: "a real company, and who is not in it",
  },
  {
    said: /\bcompany['’]s own domain\b/gi,
    why: "a real company's, which its people have their addresses at",
  },
  {
    said: /\b(?:border|content|padding)-box\b|\bbox-(?:shadow|sizing)\b/g,
    why: "a stylesheet's own words",
  },
];

/** The older words, each with what one says now, from the page's table. */
function heldWords(): Map<string, string[]> {
  const page = readFileSync(join(process.cwd(), "..", WORDS_PAGE), "utf8");
  const [, table = ""] = page.split("\n| Word | What it is | Not | Held |\n");
  const held = new Map<string, string[]>();
  for (const row of table.split("\n").slice(1)) {
    if (!row.startsWith("|")) break;
    const cells = row.split("|").map((cell) => cell.trim());
    for (const old of (cells[4] ?? "").split(",").map((word) => word.trim())) {
      if (old !== "") held.set(old, [...(held.get(old) ?? []), cells[1] ?? ""]);
    }
  }
  return held;
}

/** A word's plural, made as `internal/words/wordstest` makes it. */
const plural = (word: string) =>
  word.endsWith("y") ? `${word.slice(0, -1)}ies` : /[xs]$/.test(word) ? `${word}es` : `${word}s`;

/**
 * Whether a run of characters without a space is a name and no words: a path
 * (`/seats`, `~/lib/seat.ts`), a file (`company.yaml`), an address, a flag
 * (`-seat`) or a selector (`.seat-row`, `[data-seat]`). "Seat/agent" is two words.
 */
const isName = (run: string) =>
  /^[("'`]*(?:[~.]*\/|-|[.#]\w|\[\w+[-=])/.test(run) || /\w\.\w/.test(run);

/** Every older word a text says, each as what to say instead. */
function oldWords(
  text: string,
  held: Map<string, string[]>,
  place: ShippedText["place"] = "other",
): string[] {
  if (place === "class" || place === "code") return [];
  if (place !== "page" && !/\s/.test(text) && !/^[A-Z]/.test(text)) return [];
  let prose = text;
  for (const { said } of KEPT) prose = prose.replace(said, "");
  prose = prose
    .split(/(\s+)/)
    .filter((run) => !isName(run))
    .join("");
  const found: string[] = [];
  for (const [old, now] of held) {
    for (const { 0: hit, index } of prose.matchAll(
      new RegExp(`\\b(?:${old}|${plural(old)})\\b`, "gi"),
    )) {
      const joined = prose[index - 1] === "-" || prose[index + hit.length] === "-";
      const hint = joined && place === "other" ? " (a class name goes through cx)" : "";
      found.push(`say ${now.join(" or ")}, not ${hit}${hint}`);
    }
  }
  return found;
}

test("the dashboard's prose says what the page of words says", () => {
  const held = heldWords();
  expect(held.size, `${WORDS_PAGE} has no table of words that this can read`).toBeGreaterThan(3);
  const lines = readFileSync(join(process.cwd(), COUNTS), "utf8")
    .split("\n")
    .filter((line) => line !== "" && !line.startsWith("#"));
  expect(lines, `${COUNTS} is in order, a file a line`).toEqual([...new Set(lines)].sort());
  expect(
    lines.filter((line) => !/^\S+ [1-9]\d*$/.test(line)),
    `a line of ${COUNTS} is a file and how many older words it has`,
  ).toEqual([]);
  const allowed = new Map(
    lines.map((line) => [line.split(" ")[0] ?? "", Number(line.split(" ")[1])]),
  );
  const faults: string[] = [];
  let read = 0;
  for (const module of modules().filter((m) => !m.path.startsWith("test/"))) {
    read++;
    const found = shippedText(module).flatMap(({ text, line, place }) =>
      oldWords(text, held, place).map(
        (say) =>
          `  ${module.path}:${line} ${say}: ${text.trim().replace(/\s+/g, " ").slice(0, 120)}`,
      ),
    );
    const most = allowed.get(module.path) ?? 0;
    allowed.delete(module.path);
    if (found.length > most) {
      faults.push(
        `${module.path} says an older word ${found.length} times and may ${most} (${WORDS_PAGE}):`,
        ...found,
      );
    } else if (found.length < most) {
      faults.push(
        `${module.path} says an older word ${found.length} times now: write that in ${COUNTS} for ${most}`,
      );
    }
  }
  for (const path of allowed.keys())
    faults.push(`${COUNTS} names ${path}, which is gone: take its line out`);
  expect(read, "the gate read too few of the dashboard's modules").toBeGreaterThan(300);
  expect(faults.join("\n")).toBe("");
});

test("an older word counts in prose, and in no identifier", () => {
  const held = new Map([
    ["seat", ["agent", "person"]],
    ["box", ["sandbox"]],
    ["company", ["platform"]],
  ]);
  for (const [text, want] of [
    ["Pause this seat", 1],
    ["Seats", 1],
    ["No per-seat credentials in the box", 2],
    ["Company-wide", 1],
    ["seat", 0],
    ["Your inbox, and the community", 0],
    ["See /config/seats/ and company.yaml", 0],
    ["Run crewlet iam create -seat", 0],
    ["a { box-sizing: border-box; }", 0],
    ["Type in the search box", 0],
    ["Somebody outside the company", 0],
    ["an address at the company's own domain", 0],
    [" seats", 1],
    ["the per-seat limit", 1],
    ["the company-wide default", 1],
    ["open the seat/agent page", 1],
    ["Edit /config/company, then ~/lib/seat.ts", 0],
    ["a seat/agent/person list", 1],
    [".seat-row .chip", 0],
    ["[data-seat] button", 0],
    ["[company] name", 1],
  ] as const) {
    expect(oldWords(text, held).length, text).toBe(want);
  }
  expect(oldWords("boxes", held, "page"), "a word alone in an element").toHaveLength(1);
  expect(oldWords("unit", held, "code"), "a key shown as it is written").toHaveLength(0);
  expect(oldWords("row seat-chip", held, "class"), "a class name").toHaveLength(0);
  expect(oldWords("row seat-chip", held).join(), "one in a constant").toContain("through cx");
  expect(oldWords("Pause this seat", held)).toEqual(["say agent or person, not seat"]);
});
