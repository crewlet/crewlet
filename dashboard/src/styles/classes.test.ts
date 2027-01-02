// @vitest-environment node
import { readdirSync, readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, test } from "vitest";

import { sheetRules, splitSelectors } from "../test/sheets.ts";
import { importChain, modules, resolveSource, staticClosure } from "../test/source.ts";

/**
 * The stylesheets and the tree agree about every class name, in BOTH
 * directions.
 *
 * # Why this is a test and not a convention
 *
 * The stylesheet is one global namespace and `className` is a bare string, so
 * nothing connects the two: a class nobody declared is not an error, not a
 * warning, and not a visual difference a reviewer would notice in a diff. It
 * is silent, and it stays silent for as long as nobody opens that screen.
 *
 * Twelve of them had accumulated when this test was written. `dim` (23 sites)
 * was the muted-text class on two whole screens and had never once set a
 * colour — `.muted` is its real name. `gap-2` (21 sites) asked for the one rung
 * a scale of 1/3/4/6 was missing. `comment` gave a thread its blocks and was
 * never declared, so a work item's comments ran together as one paragraph.
 * `toast-close` left the dismiss X as the browser's grey chrome box. And
 * `stack`, the worst of them, DID exist — as a six-pixel segmented chart bar
 * with `overflow: hidden` — so the work item screen rendered its entire body,
 * every panel, inside a six-pixel strip.
 *
 * That last one is why the check is "declared", not "spelled like a class":
 * the failure was a name that resolved to the wrong component, and the only
 * thing that catches it is reading both sides.
 *
 * # THE OTHER DIRECTION, which is the one that let a rewrite rot
 *
 * For a long time only "used implies declared" was checked, and the inverse —
 * declared implies used — was not checked at all. A recipe whose last writer
 * was deleted is invisible in exactly the way an undeclared class is: no
 * error, no warning, and nothing in the diff, because the diff is in a FILE
 * NOBODY TOUCHED. Porting the dashboard onto `@crewlethq/ui` deleted fifteen
 * components in one pass and left sixty-four dead recipes behind — Panel,
 * Button, Badge, Chip, Avatar, Empty, Banner, Disclosure, Skeleton, Stat,
 * StatRow, Tabs, SearchInput, Select, Toast and the chart parts — roughly
 * fifteen per cent of everything the product declared, all of it still being
 * parsed by every reader's browser and, worse, still being read by the next
 * person looking for the recipe a screen actually uses.
 *
 * Two things make the inverse harder than it looks.
 *
 * THE COLLECTOR HAS TO READ SELECTORS, NOT THE FILE. A regex for `.name` over
 * a whole stylesheet also matches the extension inside `url(…/inter.woff2)`
 * and `src:`, so a crude inverse reports `css`, `ts`, `tsx`, `txt` and `woff2`
 * as orphaned classes — and it matches a class named in a COMMENT, which is
 * how `.kv`, `.screen-head`, `.stack`, `.topbar` and `.work-grid` looked like
 * live recipes here when every one of them had already been deleted and only
 * the prose remembering them was left. Harmless in the forward direction,
 * where an extra declared name only widens what is allowed; fatal in the
 * inverse, where it is the answer. So `declaredIn` walks the structure —
 * comments blanked, at-rule preludes skipped, declarations dropped at their
 * `;` — and reads class names out of SELECTORS alone.
 *
 * AN INTERPOLATED CLASS HAS NO LITERAL. `` cx("wl-bar", `is-${tone}`) `` writes
 * `is-caution` with the string `is-caution` appearing nowhere. Where the
 * collector can see the interpolation it does, and that is better than a list
 * somebody has to maintain: a template literal in a CLASS POSITION contributes
 * its STEM, and a stem covers a declared class when the stem, minus its
 * trailing separators, is itself a class this tree writes literally. That is
 * what carries `int-seat-tier--full_access` and `int-seat-tier--review`, from
 * `` `int-seat-tier int-seat-tier--${seat.tier}` `` — the modifier's own block
 * is right there in the same expression. It deliberately does NOT carry
 * `is-`: `is` is nobody's class, and honouring a bare `is-` would hide a dead
 * `.is-open`, `.is-add` or `.is-destructive` for ever. A class written that
 * way falls to `ALLOWED` instead, which is an entry with a reason each, never
 * a count and never a prefix.
 *
 * # What each side cannot see
 *
 * THE FORWARD SIDE reads class POSITIONS only — a `className` attribute, a
 * `className:` property holding a string, and the arguments of a `cx(…)`
 * inside an attribute — and inside `cx` only two positions are a class: a bare
 * string argument, and the right-hand side of a `&&` guard. A string that is
 * being COMPARED is not one: `cx("avatar", size !== "md" && size)` names
 * `avatar`, while `md` is the default it is testing for and `size` is the
 * variant it yields. Reading every quoted string in the call would report `md`
 * as undeclared for ever, and a check that cries wolf is one somebody switches
 * off.
 *
 * THE PROPERTY FORM IS HERE BECAUSE IT WAS MISSED, and the thing it hid was
 * real. `lib/markdown.ts` builds its blocks with `createElement`, so every
 * class it writes is `className: "…"` in a props object rather than an
 * attribute — and one of them, the fenced block's, named two classes this
 * stylesheet declares for something else and nothing declared for a `pre`. It
 * therefore had no recipe at all: no surface, no padding, and a `pre`'s own
 * `white-space: pre` with `overflow: visible`, so one long line pushed the
 * page 678px past its viewport. The forward check read every one of that
 * file's siblings — `md-table`, `md-tasks`, `md-task-body` — as covered,
 * because they happened to be declared, and said nothing about the one that
 * was not. A `className:` property with a string literal is as unambiguous a
 * class position as the attribute is; what it does NOT cover is a property
 * whose value is a call or a variable, which no file in this tree writes.
 *
 * THE INVERSE SIDE cannot afford that restraint, because a name it fails to
 * see is a recipe somebody deletes. A class reaches the DOM through more than
 * a `className` attribute — `containerClassName` on a uilet Input, a `cx(…)`
 * whose result is assigned to a variable, a `className:` in a `createElement`
 * props object, a bare `"caution"` returned from a helper and handed to
 * `cx("dot", tone)` — so it reads EVERY string literal in the tree, with
 * comments stripped on this side too. It is a floor rather than a proof, and
 * the cost is stated: a class whose name is also an ordinary word survives on
 * a string that has nothing to do with it. `.panel`, `.banner` and `.degraded`
 * were all dead and all invisible here, kept alive by `aria-label="Resize the
 * detail panel"`, `layout="banner"` and `case "degraded":`. Two of those three
 * are now caught — a string that is the value of a NAMED slot which is not a
 * className is not a class — and the third is not, and will not be.
 */

const SRC = fileURLToPath(new URL("..", import.meta.url));
const require_ = createRequire(import.meta.url);

interface Sheet {
  name: string;
  text: string;
}

/** Every stylesheet in the tree. */
function sheets(): Sheet[] {
  const dir = join(SRC, "styles");
  return readdirSync(dir)
    .filter((f) => f.endsWith(".css"))
    .map((name) => ({ name, text: readFileSync(join(dir, name), "utf8") }));
}

/** Every stylesheet in the tree, concatenated. */
function stylesheets(): string {
  return sheets()
    .map((s) => s.text)
    .join("\n");
}

/**
 * Class names the stylesheets declare, read out of SELECTORS and nothing else.
 *
 * EXPORTED SO THE MUTATION TEST BELOW RUNS THE SAME CODE, and written as a
 * walk rather than a regex because a regex is what the crude version was — see
 * the note above on `woff2`.
 *
 * The value is where it was first declared, so a failure names a line rather
 * than a word.
 */
export function declaredIn(all: Sheet[]): Map<string, string> {
  const names = new Map<string, string>();
  for (const { name: file, text } of all) {
    // Blanked rather than removed, so the line numbers stay true.
    const css = text.replace(/\/\*[\s\S]*?\*\//g, (m) => m.replace(/[^\n]/g, " "));
    let prelude = "";
    let at = 0;
    // Where the prelude's first NON-SPACE character is, so a selector on its
    // own line is reported at that line rather than at the newline before it.
    let started = false;
    for (let i = 0; i < css.length; i++) {
      const c = css[i]!;
      if (c === "{") {
        const sel = prelude.trim();
        // An at-rule's prelude is a condition, not a selector: `@media
        // (min-width: 861px)` has no class in it and `@supports` can carry one
        // that nothing is ever styled by.
        if (sel && !sel.startsWith("@")) {
          const line = css.slice(0, at).split("\n").length;
          for (const m of sel.matchAll(/\.(-?[_a-zA-Z][-\w]*)/g)) {
            if (!names.has(m[1]!)) names.set(m[1]!, `${file}:${line}`);
          }
        }
        prelude = "";
        at = i + 1;
        started = false;
      } else if (c === "}" || c === ";") {
        // A declaration ends at its `;`, which is what keeps `src:
        // url(inter.woff2)` and `clip-path: inset(50%)` out of the answer.
        prelude = "";
        at = i + 1;
        started = false;
      } else {
        if (!started && !/\s/.test(c)) {
          at = i;
          started = true;
        }
        prelude += c;
      }
    }
  }
  return names;
}

interface Use {
  name: string;
  where: string;
}

/** The balanced span opened by `text[from]`, without its delimiters. */
function balanced(text: string, from: number, open: string, close: string): string | null {
  let depth = 0;
  for (let i = from; i < text.length; i++) {
    if (text[i] === open) depth++;
    else if (text[i] === close) {
      depth--;
      if (depth === 0) return text.slice(from + 1, i);
    }
  }
  return null;
}

/** An argument list split on its own top-level commas. */
function args(list: string): string[] {
  const out: string[] = [];
  let depth = 0;
  let cur = "";
  for (const ch of list) {
    if ("([{".includes(ch)) depth++;
    if (")]}".includes(ch)) depth--;
    if (ch === "," && depth === 0) {
      out.push(cur);
      cur = "";
      continue;
    }
    cur += ch;
  }
  out.push(cur);
  return out;
}

/**
 * Class names a source file hard-codes in a class POSITION.
 *
 * BALANCED RATHER THAN LINE-BY-LINE, which is the one thing this grew. The
 * reader it replaced matched `className={cx(` and then took `[^)]*` on that
 * one line, so every `cx(` prettier had broken across lines — `crewlet-data-grid__th`,
 * `crewlet-data-grid__row`, `phase-card`, `tool-row` and a hundred others — contributed
 * NOTHING, while the doc claimed "anything a screen hard-codes is covered".
 * Ten more names are checked now and none of them was undeclared, which is
 * luck rather than evidence: nothing had been looking.
 */
export function usesIn(file: string, text: string): Use[] {
  const found: Use[] = [];
  const add = (raw: string, index: number) => {
    const line = text.slice(0, index).split("\n").length;
    for (const name of raw.split(/\s+/).filter(Boolean)) {
      found.push({ name, where: `${file}:${line}` });
    }
  };
  // A `className:` PROPERTY, which is how `createElement` spells the
  // attribute — `lib/markdown.ts` writes every one of its block classes this
  // way. Only a string literal: a `className: cx(…)` would need the argument
  // reading the attribute arm below does, and nothing in this tree writes one.
  for (const m of text.matchAll(/\bclassName:\s*"([^"]*)"/g)) add(m[1]!, m.index);
  for (const m of text.matchAll(/className=(?:"([^"]*)"|\{)/g)) {
    if (m[1] !== undefined) {
      add(m[1], m.index);
      continue;
    }
    const body = balanced(text, m.index + m[0].length - 1, "{", "}");
    if (body === null) continue;
    let sawCx = false;
    for (const call of body.matchAll(/(?:^|[^\w.])cx\(/g)) {
      sawCx = true;
      const list = balanced(body, call.index + call[0].length - 1, "(", ")");
      if (list === null) continue;
      for (const arg of args(list)) {
        const bare = /^\s*"([^"]*)"\s*$/.exec(arg);
        if (bare) {
          add(bare[1]!, m.index);
          continue;
        }
        const guarded = /&&\s*"([^"]*)"\s*$/.exec(arg);
        if (guarded) add(guarded[1]!, m.index);
      }
    }
    // A plain string or a ternary over plain strings — `className={open ? "a
    // on" : "a"}`. Only where there is no `cx` to read instead, because inside
    // one the comparison operands are not classes.
    if (!sawCx) for (const s of body.matchAll(/"([^"]*)"/g)) add(s[1]!, m.index);
  }
  return found;
}

interface Written {
  /** Every token of every string literal the tree holds. */
  literal: Map<string, string>;
  /** The literal head of a template interpolation in a class position. */
  stems: Map<string, string>;
}

/** Where a `/` opens a regex literal rather than dividing. */
function regexPosition(prev: string): boolean {
  const p = prev.trimEnd();
  if (p === "") return true;
  if (/[([{,;:=!&|?+\-*%~^<>]$/.test(p)) return true;
  return /\b(return|typeof|case|in|of|do|else|yield|await|new|delete|void)$/.test(p);
}

interface Found {
  literals: { name: string; line: number; named: boolean }[];
  stems: { stem: string; line: number }[];
}

/**
 * Every string literal in one source file, and the class-position stems.
 *
 * A LEXER RATHER THAN A REGEX, and each rule in it is a bug it had:
 *
 *  - REGEX LITERALS ARE SKIPPED WHOLE. `lib/markdown.ts` alone holds a dozen
 *    carrying a backtick or a quote, and reading one as a string swallowed
 *    every real literal after it — which is how `md-table`, `md-tasks` and
 *    `md-task-body` first read as orphans.
 *  - A `'` OR `"` THAT DOES NOT CLOSE ON ITS OWN LINE IS NOT A STRING. It is
 *    an apostrophe in JSX text, and swallowing to the next one of its kind
 *    ate whole screens' worth of names.
 *  - A TEMPLATE'S `${…}` IS CODE, re-entered rather than blanked, because the
 *    classes in `` `work-cal-cell${cell.today ? " today" : ""}` `` are inside
 *    it. Blanking the interpolation is right for the forward direction, where
 *    a lost use costs a check; here it invents an orphan.
 *  - COMMENTS ARE STRIPPED, so prose naming a class it no longer writes
 *    cannot keep the recipe alive. Five of the dead names above survived a
 *    crude scan on nothing but a sentence remembering them.
 */
function scan(text: string, forced = false): Found {
  const literals: Found["literals"] = [];
  const stems: Found["stems"] = [];
  const stack: { klass: boolean }[] = [];
  let i = 0;
  let line = 1;
  let prev = "";
  const n = text.length;
  const classPosition = (at: number): boolean => {
    const before = text.slice(Math.max(0, at - 60), at);
    return forced || stack.some((e) => e.klass) || /[A-Za-z]*[Cc]lassName\s*[:=]\s*$/.test(before);
  };
  // A string that is the value of a NAMED slot which is not a className is not
  // a class: `layout="banner"`, `variant="brand"`, `aria-label="… panel"`. It
  // is what stops a component's prop vocabulary keeping a dead recipe alive.
  const namedSlot = (at: number): boolean => {
    const before = text.slice(Math.max(0, at - 60), at);
    const m = /([A-Za-z_$][\w$-]*)(=|:\s*)$/.exec(before);
    return m !== null && !/[Cc]lassName$/.test(m[1]!);
  };
  while (i < n) {
    const c = text[i]!;
    if (c === "\n") {
      line++;
      i++;
      prev = "";
      continue;
    }
    if (c === "/" && text[i + 1] === "/") {
      while (i < n && text[i] !== "\n") i++;
      continue;
    }
    if (c === "/" && text[i + 1] === "*") {
      i += 2;
      while (i < n && !(text[i] === "*" && text[i + 1] === "/")) {
        if (text[i] === "\n") line++;
        i++;
      }
      i += 2;
      continue;
    }
    if (c === "/" && regexPosition(prev)) {
      let j = i + 1;
      let inClass = false;
      let closed = false;
      while (j < n && text[j] !== "\n") {
        if (text[j] === "\\") {
          j += 2;
          continue;
        }
        if (inClass) {
          if (text[j] === "]") inClass = false;
        } else if (text[j] === "[") inClass = true;
        else if (text[j] === "/") {
          closed = true;
          j++;
          break;
        }
        j++;
      }
      if (closed) {
        i = j;
        prev = "/";
        continue;
      }
    }
    if (c === '"' || c === "'") {
      const quote = c;
      const at = line;
      const named = namedSlot(i);
      let j = i + 1;
      let body = "";
      let closed = false;
      while (j < n) {
        if (text[j] === "\\") {
          body += text[j + 1] ?? "";
          j += 2;
          continue;
        }
        if (text[j] === "\n") break;
        if (text[j] === quote) {
          closed = true;
          j++;
          break;
        }
        body += text[j];
        j++;
      }
      if (!closed) {
        i++;
        prev += c;
        continue;
      }
      i = j;
      prev = "s";
      for (const t of body.split(/\s+/).filter(Boolean))
        literals.push({ name: t, line: at, named });
      continue;
    }
    if (c === "`") {
      const klass = classPosition(i);
      const named = namedSlot(i);
      i++;
      let chunk = "";
      const flush = () => {
        for (const t of chunk.split(/\s+/).filter(Boolean)) literals.push({ name: t, line, named });
        chunk = "";
      };
      while (i < n && text[i] !== "`") {
        if (text[i] === "\\") {
          chunk += text[i + 1] ?? "";
          i += 2;
          continue;
        }
        if (text[i] === "$" && text[i + 1] === "{") {
          const stem = /(^|\s)([-\w]*[-_])$/.exec(chunk);
          if (stem && klass) stems.push({ stem: stem[2]!, line });
          // The partial token in front of the interpolation is a stem, never a
          // name: emitting it would report `is-` as an undeclared class.
          if (stem) chunk = chunk.slice(0, chunk.length - stem[2]!.length);
          flush();
          i += 2;
          let depth = 1;
          const sub: string[] = [];
          while (i < n && depth > 0) {
            const d = text[i]!;
            if (d === "\n") line++;
            if (d === "{") depth++;
            else if (d === "}") {
              depth--;
              if (depth === 0) {
                i++;
                break;
              }
            }
            sub.push(d);
            i++;
          }
          const inner = scan(sub.join(""), klass);
          for (const l of inner.literals) literals.push({ name: l.name, line, named: l.named });
          for (const s of inner.stems) stems.push({ stem: s.stem, line });
          continue;
        }
        if (text[i] === "\n") line++;
        chunk += text[i];
        i++;
      }
      i++;
      prev = "s";
      flush();
      continue;
    }
    if (c === "{" || c === "(" || c === "[") {
      const before = text.slice(Math.max(0, i - 40), i);
      stack.push({
        klass:
          (c === "{" && /[A-Za-z]*[Cc]lassName\s*=\s*$/.test(before)) ||
          (c === "(" && /\bcx\s*$/.test(before)),
      });
      i++;
      prev += c;
      continue;
    }
    if (c === "}" || c === ")" || c === "]") {
      stack.pop();
      i++;
      prev += c;
      continue;
    }
    prev += c;
    i++;
  }
  return { literals, stems };
}

/** Everything the tree writes, for the inverse direction. */
export function writtenIn(files: { name: string; text: string }[]): Written {
  const literal = new Map<string, string>();
  const stems = new Map<string, string>();
  for (const { name, text } of files) {
    const found = scan(text);
    for (const l of found.literals) {
      if (l.named) continue;
      if (!literal.has(l.name)) literal.set(l.name, `${name}:${l.line}`);
    }
    for (const s of found.stems) if (!stems.has(s.stem)) stems.set(s.stem, `${name}:${s.line}`);
  }
  return { literal, stems };
}

/**
 * A declared class with no literal writer that is nonetheless written.
 *
 * ONE ENTRY PER NAME, WITH A REASON, in the spirit of
 * `internal/skipgate/allowed.go`: a count goes green the moment one is fixed
 * and another appears, and a prefix hides the next dead recipe that happens to
 * start with the same word. It is two-sided — an entry naming a class no
 * stylesheet declares is stale and fails — so the list cannot outlive what it
 * excuses.
 */
interface Allowed {
  name: string;
  /** What writes it, and why no literal can be found. */
  why: string;
  /**
   * For a class the DESIGN SYSTEM owns: the installed stylesheet that must
   * still declare it. A uilet class is written by uilet, so this tree can
   * only ever style it from the outside — and a bump that renames it would
   * otherwise leave our rule pointing at nothing, silently.
   */
  pkg?: string;
}

const ALLOWED: Allowed[] = [
  {
    name: "crewlet-prose",
    why: "uilet's Prose writes it on its root and sizes its own measure there. styles/screens.css names it only to leave it out of the dashboard's `.prose` measure, which, later in the cascade, overrode the measure every caller of Prose chose (an Ask Crewlet answer ran at 78ch). A rule about OUR class, kept off the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-modal__body",
    why: "uilet's Modal writes it on a dialog's body, and always has one to draw, since the dashboard's Modal keeps the place for what its press came to in it (`.modal-outcome`). styles/screens.css leaves the body out while that place is all there is in it.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-modal__body--sheet",
    why: "uilet's Modal writes it on the body of a dialog that is a sheet, whose inset is wider. The dashboard's Modal keeps what its press came to on the foot, over the body's inset, and styles/screens.css says there which inset that is (`.modal-outcome`), since the kit has no variable for it. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-modal__body--flush",
    why: "uilet's Modal writes it on a body without an inset. Paired with the sheet's rule above.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-modal--prompt",
    why: "uilet's Modal writes it on a dialog that asks one thing, whose inset is a sheet's. Paired with the sheet's rule above.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-modal__footer",
    why: "uilet's Modal writes it on a dialog's foot, with a rule above it, which a prompt draws without a band. The place for what its press came to ends there where the buttons begin, and styles/screens.css puts the foot over it, or the place cuts the ring of the focused button. It takes the rule off where the body above is left out (`crewlet-modal__body`), or the rule would stand right under the head's own.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-modal__lead",
    why: "uilet's Modal writes it on a sheet's subtitle, which it draws as the first line of the body at the body's own inset. A flush body has none, so styles/screens.css gives the line one there.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-fact-list__row",
    why: "uilet's FactList writes it on each row, and shares the row by content with a value that can shrink to a word, so in the node editor a long value squeezed its label into a narrow wrapped column. styles/screens.css lets the row wrap, so a long value takes the next line. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-fact-list__value",
    why: "uilet's FactList writes it on each value, right-aligned, which left a value wrapped onto its own line with a ragged left edge. styles/screens.css keeps a short value at the row's end by its margin and starts a long one at the line's start. Paired with the row's rule above.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-list__content",
    why: "uilet's List writes it on a row's words, no wider than they are. A server that joins (`.node-join`) keeps its buttons among its words, so that they go under them on a phone, and styles/screens.css lets the words take the row, so that the buttons stand at its end on a wide screen. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-disclosure",
    why: "uilet's Disclosure writes it on its root. The question before an install is a list of them (`.int-asks`), each a sentence that can take two lines where the kit's title is one, and styles/screens.css lets the sentence wrap, keeps its chevron and glyph on its first line and stands what it opens to under its words. Named with its children (`>`), so that what is folded inside keeps the kit's own look. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-disclosure__bar",
    why: "uilet's Disclosure writes it inside its root. Paired with the root's rule above.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-disclosure__title",
    why: "uilet's Disclosure writes it inside its root. Paired with the root's rule above.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-disclosure__chevron",
    why: "uilet's Disclosure writes it inside its root. Paired with the root's rule above.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-disclosure__panel",
    why: "uilet's Disclosure writes it inside its root. Paired with the root's rule above.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-select__menu",
    why: "uilet's Select writes it on its listbox panel, which it portals out of the field. styles/screens.css raises the panel's height for My work's whose-day picker (`.whose-day-menu`, the Select's `menuClassName`), whose options are two lines each where the kit sizes the panel for six one-line rows — at 1440×900 it showed three people and cut a group heading in half. The kit's variable is declared on the panel itself, so only a rule on the panel can set it. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-tag__label",
    why: "uilet's Tag writes it on a chip's words, and ChipField draws its chips as Tags with no monospace option. styles/frame.css sets Gitlet › Changes' query bar chips (`.code-query__field`) in the mono face, since each is a qualifier the reader types; the shell's sheet, since a lazy one may carry no kit rule. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-popover",
    why: "uilet's Popover writes it on its panel, and caps the panel at 360px with a scroll. styles/screens.css raises that cap for Company › Budgets' ceiling editor (`.ceiling-pop`, the Popover's `className`), whose check can answer a paragraph of the engine's own warning, under the kit's cap it scrolled Save anyway below the fold of the panel. Paired with the kit's class so it wins whichever stylesheet a lazy chunk loads last. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-combobox__panel",
    why: "uilet's Combobox writes it on its completion list. styles/screens.css lets the Agents page bar's Find a seat (`.agents-find`) list grow to its content, leftward from the field's end, because the kit spans it across the field and at a search field's width that left a seat's name no room; and it lays the Assign task dialog's matches out in the dialog's flow (`.assign-seat-find`), because the kit's anchored panel, inside a dialog body that scrolls, was clipped to two and a half of eight rows. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-combobox__label",
    why: "uilet's Combobox writes it on an option's name. styles/screens.css gives it a line of its own in Find a seat (`.agents-find`) and lets it wrap, so a match says its whole name over where it sits. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-listbox__option",
    why: "uilet's Listbox writes it on a row of Combobox's list. styles/screens.css wraps it in Find a seat (`.agents-find`), so a match's name and hint each take a line.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-text--caption",
    why: "uilet's Text writes it on TableTwoLineCell's second line, at a fixed step. styles/screens.css has it inherit the cell's size in the Structure table (`.btable-value`), whose column draws its values a step smaller, so the second line is not larger than the first.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-listbox__hint",
    why: "uilet's Listbox writes it on an option's hint. styles/screens.css gives it a line of its own in Find a seat (`.agents-find`) and lets it wrap, where on the name's line it was cut partway through a seat's team. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-listbox__heading",
    why: "uilet's Listbox writes it on a group's heading, which is what the CommandPalette draws over each group of results. styles/frame.css sets it in sentence case at the small label step inside the palette (`.palette`), as the approved palette writes its group names, where the listbox's own register is the uppercase micro-label. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-app-shell__main",
    why: "uilet's AppShell writes it on the page column's one scroller. styles/frame.css turns smooth scrolling off on it (the router restores a position per history entry, and a smooth restore animates every Back) and publishes `--sticky-top` from it when a screen draws a toolbar. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-diff-view__body",
    why: "uilet's DiffView writes it on the box its lines sit in. styles/frame.css drops its border and rounding where a change's file card holds the diff (`.code-file__diff`, the DiffView's `className`), so the lines run flush under the file's head; the shell's sheet, since a lazy one may carry no kit rule. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-app-shell__content",
    why: "uilet's AppShell writes it on the content column. styles/frame.css lifts its prose-width cap, because this product's screens are tables, boards and charts and a cap throws away the width a wide window bought, and names its gap as `--toolbar-host-gap`, which a toolbar in the column hands back below itself. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-section-frame__body",
    why: "uilet's SectionFrame writes it on a settings section's body. styles/frame.css names its gap as `--toolbar-host-gap`, so a toolbar in a section (the Audit log's) hands it back below itself rather than standing in it. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-stack",
    why: "uilet's Stack writes it on every stack. styles/frame.css names the stack's own gap (`--crewlet-layout-gap`) as `--toolbar-host-gap`, so a toolbar in a stack (a repository's or a change's files) hands it back below itself. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-peek-rail__body",
    why: "uilet's PeekRail writes it on the peek's own scroller, a size container of its own. styles/frame.css declares the record ceiling and the grid's sticky offset on it beside `main`, because a custom property resolves where it is declared and a record inside a peek is bounded by what the peek shows. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-app-shell__rail-foot",
    why: "uilet's AppShell writes it on the sidebar's foot. styles/frame.css takes the gutter off the Settings navigation inside it, which the foot already stands on. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-sidebar-nav",
    why: "uilet's SidebarNav writes it. styles/frame.css takes its gutter off inside the sidebar's foot, where the foot's own gutter would otherwise be doubled. See crewlet-app-shell__rail-foot.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-settings-table",
    why: "uilet's SettingsTable writes it on its root. styles/components.css names it with the row (`crewlet-settings-table__row`), whose columns it outranks there on a narrow table.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-settings-table__row",
    why: "uilet's SettingsTable writes it on a setting's row. styles/components.css caps the source's column where OUR second line stands under the name, or a long source leaves a held setting's reason a few words to a line on a phone.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-data-grid",
    why: "uilet's DataGrid writes it on every list's root. styles/screens.css composes Spend's two phone tables inside it (`.spend-tasks`, `.spend-agents`): a task's compact row reads along its title's baseline and its key is a column, and a seat's day bar steps aside on the compact row. Rules about OUR composition of the package's component; the grid itself is untouched.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-data-grid__row",
    why: "uilet's DataGrid writes it on every row. styles/screens.css sets a task's compact phone row on its baseline (`.spend-tasks`). A rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-data-grid__foot-group",
    why: "uilet's DataGrid writes it on the grid's foot, which spans every track, so the note of what was hidden widened the column floored at its content (the node, in Settings › Nodes) and hid the columns after it. styles/screens.css gives the note no width of its own. The kit's own rule to have, and this one goes with it.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-data-grid__cell",
    why: "uilet's DataGrid writes it on every cell. styles/frame.css lets a turn's summary and its item key wrap inside a phone card's cell (`.turn-what`), and styles/screens.css sets a revision's author line inside one. Rules about OUR cells' content inside the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-card__header",
    why: "uilet's Card writes it on a card's head. styles/screens.css lets Home's Recent activity head WRAP on a phone (`.home-feed`), so the title and its four filters take the whole width and 'Full event log' the line under them; unwrapped, the filter was squeezed into what the link left and its last option sat behind a scroll. And on a narrow screen every head holding both a subtitle and actions wraps, so the subtitle takes a line of its own (Configuration's Active revision drew 'Active' over 'revision' beside a cut subtitle). Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-card__subtitle",
    why: "uilet's Card writes it on the head's subtitle, beside the title. styles/screens.css gives it a line of its own at every width in the heads the approved artboards draw stacked (`.card-head-stacked`: a chart's key such as 'Last 14 days' under 'Turns per day'). Another rule about OUR composition of the package's component; a narrow card's own wrap is the kit's.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-card__header-main",
    why: "uilet's Card writes it on the head's title group. See crewlet-card__header: on a phone Home's feed head gives this group the whole first line.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-stacked-columns__slot",
    why: "uilet's StackedColumns writes it on each column's slot, oldest first. styles/screens.css paints the LAST slot's segment in the accent on Home's Tasks completed chart (`.home-chart`), because that column is today and the chart is ONE series: drawn as two series so the kit could colour today, the split leaked into the tooltip as a second 'Completed today' row on every column. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-stacked-columns__segment",
    why: "uilet's StackedColumns writes it on each part of a column. See crewlet-stacked-columns__slot: it is the element whose paint Home's chart overrides on today's column.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-card__title",
    why: "uilet's Card.Title writes it. styles/screens.css makes it ellipse rather than clip, which the package cannot do for itself: the title is a flex container and text-overflow only reaches a block one. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },

  {
    name: "crewlet-inline-code",
    why: "uilet's InlineCode writes it. styles/screens.css draws a model key that is a link (`.prof-chain-model`) in the link ink and underlines it under the pointer, which the chip cannot know it is inside. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-empty-state",
    why: "uilet's EmptyState writes it, and a DataGrid writes it for its own empty body. styles/screens.css centres it in a Token spend card that its row stretches to a taller neighbour's height (`.spend-card`), where By agent's empty state stood at the top of about 390px of blank. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-card__header-main",
    why: 'uilet\'s Card.Header writes it. styles/screens.css takes the name block out of the shrink where the head holds no actions or panel controls, because the kit\'s 100-to-1 subtitle shrink is proportional and still took a fraction of a pixel off the title — enough, with our ellipsis, to draw "When" as "Wh…" beside a whole subtitle on a phone. Another rule about OUR composition of the package\'s component.',
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-table-cell__entity",
    why: "uilet's TableEntityCell writes it on a seat's badge and name. styles/screens.css reads its presence on Spend › By agent's phone rows (`.spend-agents`): a lead cell that is NOT the seat (the figures) keeps its own width, so the seat's name takes the first line's room. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-table-cell__key",
    why: "uilet's TableKeyCell writes it on an identifier. styles/screens.css gives the work item key on Settings › Token spend › Expensive tasks' phone rows (`.spend-tasks`) a seven-character floor, so every title on the compact row starts at one x rather than at an indent set by each key's own width. Another rule about OUR composition of the package's component.",
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-card__header-actions",
    why: 'uilet\'s Card.Header writes it. styles/screens.css takes the name block out of the shrink where the head holds no actions or panel controls, because the kit\'s 100-to-1 subtitle shrink is proportional and still took a fraction of a pixel off the title, enough, with our ellipsis, to draw "When" as "Wh…" beside a whole subtitle on a phone. Another rule about OUR composition of the package\'s component.',
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-card__header-chrome",
    why: 'uilet\'s Card.Header writes it. styles/screens.css takes the name block out of the shrink where the head holds no actions or panel controls, because the kit\'s 100-to-1 subtitle shrink is proportional and still took a fraction of a pixel off the title — enough, with our ellipsis, to draw "When" as "Wh…" beside a whole subtitle on a phone. Another rule about OUR composition of the package\'s component.',
    pkg: "@crewlethq/ui/styles.css",
  },
  {
    name: "crewlet-disclosure__trigger",
    why: "uilet's Disclosure writes it. styles/screens.css widens its gap inside a .tool-row, which is a rule about OUR composition of the package's component — the one kind of class this tree declares and never writes.",
    pkg: "@crewlethq/ui/styles.css",
  },
];

/**
 * A class a screen writes that NO stylesheet declares, deliberately.
 *
 * THE MIRROR OF [ALLOWED], and it needs its own list for the same reason that
 * one does: the honest cases are few, each has a reason, and a blanket prefix
 * would hide the next `stack`. A handle is the one honest case — a name on an
 * element so a suite can find it, where the drawing is somebody else's and a
 * rule here would be this tree quietly restating the package's own.
 *
 * TWO-SIDED, like everything else in this file. An entry fails when nothing
 * writes the name any more (the handle went, the excuse outlived it) and when
 * a stylesheet DOES declare it (the excuse is a lie, and the rule it now
 * carries is unreviewed). So the list cannot drift away from what it excuses
 * in either direction.
 */
interface Handle {
  name: string;
  /** What finds it, and why nothing draws it. */
  why: string;
}

const HANDLES: Handle[] = [
  {
    name: "task-watching",
    why: "routes/worklet/item/Rail.tsx puts it on the rail's Watching section so routes/worklet/item/thread.layout.test.tsx can find it among the rail's sections. The section draws as every other `.task-rail-section`; its one row is `.task-watching-row`.",
  },
  {
    name: "btable-name",
    why: "routes/org/builder/TableView.tsx puts it on the design system's OrgTableName so four suites can find a builder row by its NAME cell rather than by whichever cell happens to mention a name. The package's own `.crewlet-org-label--row` already declares every property it would carry, byte for byte, and routes/org/builder/builderStyles.test.ts asserts this tree adds nothing on top.",
  },
  {
    name: "btable-label",
    why: "The name span inside that cell, for the same suites. `min-width: 0` on it was inert — the span is not a flex item and the ellipsis lives on the package's `__name`. See btable-name.",
  },
  {
    name: "btable-caption",
    why: "routes/org/builder/TableView.tsx puts it on the caption it hands OrgTableName (\"agent · @pm\", a team's seat count), so routes/org/builder/TableView.test.tsx can read a row's caption apart from its name. The package's `.crewlet-org-label__caption` draws and cuts it.",
  },
];

/** Every declared class with nothing in the tree that writes it. */
export function orphans(
  declared: Map<string, string>,
  written: Written,
  allowed: Allowed[],
): string[] {
  const excused = new Set(allowed.map((a) => a.name));
  // A stem covers a class only when the stem, minus its trailing separators,
  // is itself a class this tree writes literally — `int-seat-tier--` is the
  // modifier form of `int-seat-tier`, and `is-` is the modifier form of
  // nothing at all.
  const owned = [...written.stems.keys()].filter((s) =>
    written.literal.has(s.replace(/[-_]+$/, "")),
  );
  const out: string[] = [];
  for (const [name, where] of declared) {
    if (written.literal.has(name)) continue;
    if (excused.has(name)) continue;
    if (owned.some((s) => name.startsWith(s) && name.length > s.length)) continue;
    out.push(`${name} — ${where}`);
  }
  return out.sort();
}

describe("every class the dashboard names", () => {
  const css = declaredIn(sheets());
  const files = modules().map(({ path, text }) => ({ name: path, text }));
  const all = files.flatMap((f) => usesIn(f.name, f.text));

  test("is declared by a stylesheet, or is a handle that says it is not", () => {
    const handles = new Set(HANDLES.map((h) => h.name));
    const missing = all.filter((u) => !css.has(u.name) && !handles.has(u.name));
    expect(missing.map((u) => `${u.name} — ${u.where}`)).toEqual([]);
  });

  // BOTH WAYS ON THE EXCUSES THEMSELVES. A handle whose element went is an
  // excuse with nothing left to excuse, and a handle a stylesheet has since
  // picked up is a rule that got in without being read.
  test("every handle is still written, and still drawn by nothing", () => {
    const written = new Set(all.map((u) => u.name));
    expect(
      HANDLES.filter((h) => !written.has(h.name)).map((h) => h.name),
      "these are excused as handles and nothing writes them — delete the entry",
    ).toEqual([]);
    expect(
      HANDLES.filter((h) => css.has(h.name)).map((h) => h.name),
      "these are excused as drawing nothing and a stylesheet now declares them — " +
        "delete the entry, and read the rule it let in",
    ).toEqual([]);
  });

  test("is found at all, so the scan cannot pass by reading nothing", () => {
    // The check above is vacuous if `usesIn` returns an empty list, which is
    // exactly what a changed `className=` spelling or a moved source root
    // would do to it. These two are the shapes the tree actually writes.
    expect(all.length).toBeGreaterThan(500);
    expect(all.some((u) => u.name === "spacer")).toBe(true);
    expect(all.some((u) => u.name === "muted")).toBe(true);
  });

  // AND THE OTHER WAY. See the note at the top: this is the direction nothing
  // was checking while a rewrite left sixty-four recipes behind it.
  //
  // The suite's slowest case, and what the case bound in `test/bounds.ts` is
  // sized against: `writtenIn` walks every `.ts` and `.tsx` under `src` a
  // character at a time — the collector has to track whether it is inside a
  // `className=` brace, so there is no regex short cut.
  test("and every class a stylesheet declares is written by something", () => {
    expect(
      orphans(css, writtenIn(files), ALLOWED),
      "these recipes are declared and nothing in the tree writes them — delete " +
        "them, or, if one is written through something this scan cannot see, " +
        "add it to ALLOWED with the reason",
    ).toEqual([]);
  });

  test("the inverse can tell — a recipe nothing writes is caught", () => {
    // THE MUTATION, run against the functions the test above calls rather
    // than against a re-spelling of them: tokens.test.ts learned that lesson
    // first, where the "it can tell" case inlined its own regexes and so
    // stayed green through every possible break in the real check.
    const declared = declaredIn([
      {
        name: "fake.css",
        // `.woff2` and `.tsx` are inside a declaration and a url, which is
        // where the crude collector found its five phantom classes.
        text: [
          "@font-face {",
          "  src: url(/static/dashboard/fonts/inter.woff2) format('woff2');",
          "}",
          "/* .ghost-in-a-comment is not a declaration */",
          "@media (min-width: 861px) {",
          "  .kept { color: red; }",
          "}",
          ".kept { color: red; }",
          ".dropped { color: blue; }",
          ".wl-bar.is-caution { color: amber; }",
          ".int-seat-tier--review { color: grey; }",
        ].join("\n"),
      },
    ]);
    expect([...declared.keys()].sort()).toEqual([
      "dropped",
      "int-seat-tier--review",
      "is-caution",
      "kept",
      "wl-bar",
    ]);

    const written = writtenIn([
      {
        name: "fake.tsx",
        text: [
          "// .dropped is only remembered in a comment, and `.ghost-in-a-comment` too.",
          'const a = <div className="kept" />;',
          'const b = <div className={cx("wl-bar", `is-${tone}`)} />;',
          "const c = <div className={`int-seat-tier int-seat-tier--${tier}`} />;",
        ].join("\n"),
      },
    ]);
    // THE EXCUSE AN INTERPOLATED TONE TAKES, as an entry of ALLOWED would.
    const excused: Allowed[] = [
      { name: "is-caution", why: "fake.tsx writes it as `is-${tone}`, and `is-` is not a class." },
    ];
    expect(orphans(declared, written, excused)).toEqual(["dropped — fake.css:9"]);

    // Both excuses carry their weight, and neither is a prefix: the stem
    // covers the tier because `int-seat-tier` is written beside it, and the
    // entry covers `is-caution` because `is-` is not a class.
    expect(orphans(declared, written, [])).toEqual([
      "dropped — fake.css:9",
      "is-caution — fake.css:10",
    ]);
  });

  test("every excuse in ALLOWED still has something to excuse", () => {
    // AN ENTRY THAT STOPPED APPLYING IS STALE, and a stale excuse is how a
    // list like this rots into a blanket. Two-sided in both senses a list
    // here can be: the class must still be declared by this tree, and a
    // package-owned one must still be declared by the package.
    const gone = ALLOWED.filter((a) => !css.has(a.name));
    expect(
      gone.map((a) => a.name),
      "ALLOWED names a class no stylesheet declares",
    ).toEqual([]);
    expect(ALLOWED.filter((a) => a.why.trim() === "").map((a) => a.name)).toEqual([]);
    for (const entry of ALLOWED) {
      if (!entry.pkg) continue;
      const text = readFileSync(require_.resolve(entry.pkg), "utf8");
      expect(
        text.includes(`.${entry.name}`),
        `${entry.pkg} no longer declares .${entry.name}, so the rule styling it from here matches nothing`,
      ).toBe(true);
    }
  });

  // THE TAB PANEL CARRIES A COLUMN, and nothing else in the suite can see it.
  //
  // A screen's switched sections used to be direct children of the page's
  // content column — a flex column with a gap — and took their vertical
  // rhythm from it.
  // Giving the tab widget a real `role="tabpanel"` put one plain element
  // between the column and them, so without these three declarations every
  // panel on the Seat screen renders with its cards butted together.
  //
  // It fails in the one way nothing catches: the markup stays correct, the
  // roles stay correct, every case in groups.test.tsx stays green, and jsdom
  // computes no layout to assert against. A reader would find it by opening
  // the screen. This is a properties assertion rather than a rendered one for
  // exactly that reason — it is the only place the rule can be checked at all.
  test("the tab panel keeps the column its children lost", () => {
    const block = /\.tabpanel\s*\{([^}]*)\}/.exec(stylesheets());
    expect(block, ".tabpanel is not declared at all").not.toBeNull();
    const body = block![1]!;
    expect(body).toMatch(/display:\s*flex/);
    expect(body).toMatch(/flex-direction:\s*column/);
    // THE GAP IS THE COLUMN'S OWN, not merely a rung of the scale. What this
    // test claims is that the panel KEEPS the rhythm its children lost, and
    // `var(--spacing-\d+)` accepts every rung there is: set to `--spacing-1` the
    // cards on every tabbed screen sit 4px apart instead of 24 and the shape
    // assertion stays green, which is the butted-together failure the rule
    // exists to prevent, just less obviously.
    //
    // So it is read off the page column these panels were lifted out of —
    // the kit's `.crewlet-app-shell__content` now — rather than written here
    // as a literal. Self-maintaining in both directions: a kit bump that moves
    // the column's rhythm fails here until the panel follows, which is exactly
    // and only what this test says.
    const kit = readFileSync(require_.resolve("@crewlethq/ui/styles.css"), "utf8");
    const column = /(?:^|\n|\})\s*\.crewlet-app-shell__content\s*\{([^}]*)\}/.exec(kit);
    expect(column, "the kit's content column is not declared at all").not.toBeNull();
    const rhythm = /gap:\s*(var\(--spacing-\d+\))/.exec(column![1]!);
    expect(rhythm, "the kit's content column declares no gap to inherit").not.toBeNull();
    expect(body, "the panel's rhythm must be the column's").toMatch(
      new RegExp(`gap:\\s*${rhythm![1]!.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}`),
    );
  });
});

// AND EVERY STYLESHEET REACHES THE BROWSER.
//
// The gate above proves a class is DECLARED somewhere under `styles/`. It
// cannot prove the declaration is loaded — and a stylesheet nothing imports is
// invisible to the bundler, so the rules in it never ship. That is exactly how
// the frame's own stylesheet came to pass every check while the application
// rendered with none of it: `frame.css` existed, declared every class the rail,
// the sidebar and the page bar use, and `main.tsx` did not import it, so the
// dashboard loaded with a 1440px rail and a stacked page bar.
//
// A missing import has no other symptom: nothing errors, nothing warns, and
// the page renders — just wrongly, and only where somebody looks.
//
// A SHEET MAY BE A SCREEN'S OWN, imported by that screen's module so it
// arrives with the screen's chunk rather than in the first paint: `create.css`,
// the create pages', `charter.css`, the Principles editor's, `brand.css`, the
// brand's (Company › Brand, a kit's view and its gallery cover),
// `folders.css`, the folders' (their tiles, dialogs, row and fact),
// `comments.css`, the comments' (the pin layer, Comment mode and the panel),
// `models.css`, Settings › Models & Fleets' (its one page, model page and wizard),
// `integrations.css`, Company › Integrations' (the directory's detail, an
// app's tabs, its setup form and disconnect dialog), `access.css`, the
// agents' access table an integration's Agents tab and an agent's Access tab
// share, `chatlet-frame.css`, Chatlet's frame (its grid, top bar and Rooms
// panel), `chatlet-room.css`, a Chatlet room's transcript and composer,
// `chatlet-panes.css`, Chatlet's panes, dialogs and views, `atlas.css`,
// Company › Atlas's (its map's box, lists, hops and claims), `advisor.css`,
// the Advisor's (its page's head, rows, reports and a week's measures), `gitlet.css`,
// the Gitlet workspace's (a repository's code, history and settings, a
// change's conversation and files, the listings), which every module drawing
// a `code-` class imports — Home's changes waiting on a person and Settings ›
// Gitlet among them; `gitlet-code.css`, code coloured by kind in Gitlet, which
// `routes/gitlet/syntax.tsx` imports; `browser.css`, a seat's browser
// panel (a run's page, a parked turn's Executor card and an open launch span)
// and who held the browser on a turn's trace, which
// `routes/live/browser/BrowserPanel.tsx` and `routes/live/trace/BrowserHolds.tsx`
// import; `browser-control.css`, the controls a person takes that browser
// by, which `routes/live/browser/control/ControlLayer.tsx` imports; and
// `exact.css`, a text that somebody approves by reading it, which
// `components/ExactText.tsx` imports. Each stays
// once it has come, so each of its rules must select a class of the screen it
// arrives with, or other screens would change from the moment a reader first
// opened that one. Beside an app class it loses every tie (`ties.test.ts`).
const LAZY_SHEETS: Readonly<Record<string, { importer: string; owns: RegExp }>> = {
  "create.css": {
    importer: "routes/artifacts/new/CreateShell.tsx",
    owns: /\.(?:[a-z]+-create|artifact-who)\b/,
  },
  "charter.css": {
    importer: "routes/settings/principles/edit/useCharterEditing.tsx",
    owns: /\.charter-edit__[a-z-]+\b/,
  },
  "brand.css": {
    importer: "routes/brand/BrandPreview.tsx",
    owns: /\.(?:brand-[a-z-]+|artifacts-preview-brand)\b/,
  },
  "models.css": {
    importer: "routes/settings/models/Models.tsx",
    owns: /\.models-[a-z_-]+\b/,
  },
  "integrations.css": {
    importer: "routes/settings/integrations/parts.tsx",
    owns: /\.int-[a-z0-9-]+\b/,
  },
  "access.css": {
    importer: "routes/settings/integrations/access/AgentsAccess.tsx",
    owns: /\.agent-access(?:-[a-z-]+)?\b/,
  },
  "growth.css": {
    importer: "components/growth/GrowthDecisionCard.tsx",
    owns: /\.growth-[a-z_-]+\b/,
  },
  "chatlet-frame.css": {
    importer: "routes/chatlet/Chat.tsx",
    owns: /\.chat-[a-z_-]+\b/,
  },
  "chatlet-room.css": {
    importer: "routes/chatlet/Room.tsx",
    owns: /\.chat-[a-z-]+\b/,
  },
  "chatlet-panes.css": {
    importer: "routes/chatlet/Pane.tsx",
    owns: /\.chat-[a-z_-]+\b/,
  },
  "mcp.css": {
    importer: "routes/settings/mcp-tools/McpTools.tsx",
    owns: /\.mcp-[a-z_-]+\b/,
  },
  "surface.css": {
    importer: "ui/surface.tsx",
    owns: /\.surface-[a-z-]+\b/,
  },
  "comments.css": {
    importer: "routes/artifacts/comments/state.tsx",
    owns: /\.artifact-(?:comments?(?:-[a-z-]+)?|frame-stage)\b/,
  },
  "folders.css": {
    importer: "routes/artifacts/MoveDialog.tsx",
    owns: /\.(?:artifacts-(?:folders?|folder-[a-z-]+|move(?:-[a-z]+)?|selection|empty-actions)|artifact-folder-fact)\b/,
  },
  "atlas.css": {
    importer: "routes/atlas/parts.tsx",
    owns: /\.atlas-[a-z_-]+\b/,
  },
  "advisor.css": {
    importer: "routes/advisor/index.ts",
    owns: /\.advisor-[a-z_-]+\b/,
  },
  "gitlet.css": {
    importer: "routes/gitlet/ui.tsx",
    owns: /\.code-[a-z_-]+\b/,
  },
  "gitlet-code.css": {
    importer: "routes/gitlet/syntax.tsx",
    owns: /\.code-syn-[a-z]+(?![\w-])/,
  },
  "mail.css": {
    importer: "routes/agents/seat/mail/Mail.tsx",
    owns: /\.mail-[a-z-]+\b/,
  },
  "browser.css": {
    importer: "routes/live/browser/BrowserPanel.tsx",
    owns: /\.browser-[a-z-]+\b/,
  },
  "browser-control.css": {
    importer: "routes/live/browser/control/ControlLayer.tsx",
    owns: /\.browser-control-[a-z-]+\b/,
  },
  "exact.css": {
    importer: "components/ExactText.tsx",
    owns: /\.exact-text(?:__[a-z-]+)?\b/,
  },
};

test("every stylesheet is imported by the entry point, or by the screen it belongs to", () => {
  const entry = readFileSync(join(SRC, "main.tsx"), "utf8");
  const found = readdirSync(join(SRC, "styles"))
    .filter((f) => f.endsWith(".css"))
    .sort();
  expect(found.length).toBeGreaterThan(0);
  const missing = found.filter((f) => {
    const lazy = LAZY_SHEETS[f];
    if (!lazy) return !entry.includes(`./styles/${f}`);
    return (
      entry.includes(`styles/${f}`) ||
      !readFileSync(join(SRC, lazy.importer), "utf8").includes(`import "~/styles/${f}";`)
    );
  });
  expect(
    missing,
    "these stylesheets are not imported where they belong: by main.tsx, or, for " +
      "a screen's own sheet, by its screen's module and not by main.tsx",
  ).toEqual([]);
});

test("a screen's own sheet selects only that screen's classes", () => {
  for (const [file, { owns }] of Object.entries(LAZY_SHEETS)) {
    const rules = sheetRules().filter((r) => r.file === file);
    expect(rules.length, `${file} holds no rules`).toBeGreaterThan(0);
    const foreign = rules
      .flatMap((r) => splitSelectors(r.selector))
      .filter((selector) => !owns.test(selector));
    expect(
      foreign,
      `${file} stays once its screen has opened, so these selectors, which name ` +
        "no class of its screen, would change other screens from then on",
    ).toEqual([]);
  }
});

/**
 * A CHUNK BRINGS THE SHEET OF EVERY CLASS IT DRAWS. A screen's own sheet arrives with the modules
 * that import it, so a part of that screen drawn out of another chunk (the model picker on an
 * integration's page, an app's set-up on an agent's) has no style until the reader happens to
 * have opened the screen itself. A class that more than one sheet declares is covered by any.
 */
test("every chunk brings the sheet of each screen's class it draws", () => {
  const byPath = new Map(modules().map((m) => [m.path, m]));
  const loaders = byPath.get("app/lazyScreen.ts")!;
  const chunks = [...loaders.text.matchAll(/\(\) => import\("([^"]+)"\)/g)].map((m) =>
    resolveSource(loaders.path, m[1]!)!,
  );
  expect(chunks, "lazyScreen.ts no longer spells its chunks as this reads them").toContain(
    "routes/settings/index.ts",
  );
  const declared = sheets().map((s) => ({
    sheet: `styles/${s.name}`,
    lazy: s.name in LAZY_SHEETS,
    names: declaredIn([s]),
  }));
  const drawn = new Map([...byPath].map(([path, m]) => [path, usesIn(path, m.text)]));
  const bare = new Set<string>();
  for (const chunk of chunks) {
    const held = staticClosure(chunk, byPath);
    for (const { name, where } of [...held.keys()].flatMap((path) => drawn.get(path) ?? [])) {
      const by = declared.filter(({ names }) => names.has(name));
      if (by.length === 0 || by.some(({ sheet, lazy }) => !lazy || held.has(sheet))) continue;
      const path = where.slice(0, where.lastIndexOf(":"));
      bare.add(`${path} needs ${by[0]!.sheet} (${importChain(held, path)})`);
    }
  }
  expect(
    [...bare].sort(),
    "these modules draw a screen's classes out of a chunk that never brings the screen's sheet: " +
      "import the sheet in the module",
  ).toEqual([]);
});
