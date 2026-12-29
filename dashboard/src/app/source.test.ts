// @vitest-environment node

/**
 * Rules about the source that no type and no runtime check catches.
 *
 * There is no ESLint in this tree — the gates are prettier, `tsc` and this
 * suite — so a rule that would be a lint elsewhere is a test here, written the
 * way `styles/classes.test.ts` is: read the source, apply the rule, name the
 * file and line.
 */

import { describe, expect, test } from "vitest";

import {
  type Lang,
  type Module,
  type Node,
  declarations,
  isLocalSource,
  lineOf,
  memberName,
  modules,
  parse,
  stringValue,
  walk,
} from "../test/source.ts";
import { peelPunctuation } from "@crewlethq/ui";
import { ACTIONS } from "~/contract/actions.ts";
import { AGENT_TABS, SECTION_TABS } from "~/routes/agents/seat/profile.ts";
import { CHANGE_TABS } from "~/routes/gitlet/paths.ts";
import { FRAMELESS, WORKSPACES } from "./nav.ts";
import { resolves } from "./routes.ts";

/** Every source file of the given extensions, excluding the suites. */
function sources(exts: string[] = [".tsx"]): { path: string; text: string }[] {
  return modules().filter(({ path }) => exts.some((ext) => path.endsWith(ext)));
}

/**
 * A NUMBER IS NOT A GUARD.
 *
 * `{rows.length && <Panel/>}` renders the string "0" when the list is empty,
 * because `0 && x` is `0` and React renders a zero. It is the one JSX mistake
 * that produces no error, no warning and no type failure — the page simply
 * grows a stray digit, unlabelled, in the middle of the content.
 *
 * It shipped: the fleet screen drew a bare `0` beneath its panels whenever
 * nothing was unplaceable, which on a screen an operator reads *looking for a
 * number that is wrong* is the worst possible place for one.
 *
 * The rule is `> 0`, or a ternary. This scans for the guard shapes that are
 * numeric by their own text — anything ending in `.length`, and the count-ish
 * fields this wire format actually carries.
 */
test("no JSX guard is a bare number", () => {
  // `{ <expr> && (` or `{ <expr> && <`, where <expr> ends in a numeric-looking
  // member. `> 0`, `=== 0`, `!== 0` and `> 1` are all fine and excluded by the
  // absence of a comparison in the captured text.
  const guard =
    /\{\s*\(?[^}<>=!]*?\.(length|count|calls|rounds|seats|total|used|unread|primary)\s*(\)\s*)?&&/g;
  const offenders: string[] = [];
  for (const { path, text } of sources()) {
    // COMMENTS BLANKED, LINE NUMBERS KEPT. A comment quoting the bad shape in
    // order to explain why the line beneath it avoids one is not the bad shape
    // — and this gate caught exactly that, so the only way to keep the rule was
    // to stop writing down what it is for.
    const lines = text
      .replace(/\/\*[\s\S]*?\*\//g, (m) => m.replace(/[^\n]/g, " "))
      .replace(/(^|[^:])\/\/[^\n]*/g, (m, lead) => lead + " ".repeat(m.length - lead.length))
      .split("\n");
    lines.forEach((line, i) => {
      guard.lastIndex = 0;
      if (!guard.test(line)) return;
      // A comparison anywhere in the guard makes it a boolean.
      if (/[<>]=?\s*\d|===|!==/.test(line.slice(0, line.indexOf("&&")))) return;
      offenders.push(`${path}:${i + 1} — ${line.trim().slice(0, 90)}`);
    });
  }
  expect(
    offenders,
    'these render the string "0" when the count is zero: compare with `> 0` or use a ternary',
  ).toEqual([]);
});

/**
 * A HANDLE IS PRINTED THROUGH `handleLabel`, NEVER AS A BARE `@`.
 *
 * `@{seat.handle}` in markup prints a lone `@` for a seat the engine reported
 * no handle for — a claim that the seat HAS a handle and it is empty, which is
 * a statement about the seat rather than about what this client was told. It
 * shipped twice (a common chip and the seat peek) before `lib/seats.ts` grew
 * `handleLabel`, which prints `@pm` or nothing, and the only thing that kept
 * the next one out was memory.
 *
 * Read off the syntax tree, in both spellings markup has: JSX text ending in
 * `@` directly before an expression (`@{handle}`), and a template literal
 * inside a JSX expression whose text before a substitution ends in `@`
 * (`` title={`@${handle}`} ``). A template built OUTSIDE markup — a mention
 * the composer inserts into a draft, a sentence a dialog assembles — is not
 * this rule's subject: it is text a person edits or a value with its own
 * guard, and it never reaches a reader as a lone character in a layout.
 */
function bareAts(text: string, lang: Lang): number[] {
  // A SET, because a template inside a container nested in another container
  // is reached from both, and one offence is one line of the report.
  const out = new Set<number>();
  walk(parse(text, lang), (n) => {
    if (n.type === "JSXElement" || n.type === "JSXFragment") {
      const children = n.children as Node[];
      children.forEach((child, i) => {
        const next = children[i + 1];
        if (
          child.type === "JSXText" &&
          String(child.value).endsWith("@") &&
          next?.type === "JSXExpressionContainer"
        ) {
          out.add(child.end - 1);
        }
      });
    }
    if (n.type === "JSXExpressionContainer") {
      walk(n, (inner) => {
        if (inner.type !== "TemplateLiteral") return;
        const quasis = inner.quasis as Node[];
        quasis.forEach((q, i) => {
          if (i === quasis.length - 1) return;
          const value = q.value as { cooked?: string | null; raw: string };
          if ((value.cooked ?? value.raw).endsWith("@")) out.add(q.end - 1);
        });
      });
    }
  });
  return [...out].sort((a, b) => a - b);
}

test("no markup prints a handle behind a bare @", () => {
  const offenders: string[] = [];
  for (const mod of modules()) {
    if (mod.lang !== "tsx") continue;
    const line = lineOf(mod.text);
    for (const at of bareAts(mod.text, mod.lang)) offenders.push(`${mod.path}:${line(at)}`);
  }
  expect(offenders, "print a handle with handleLabel from lib/seats.ts").toEqual([]);
});

test("the bare-@ reading sees both markup spellings and nothing outside markup", () => {
  const count = (text: string) => bareAts(text, "tsx").length;
  expect(count("const a = <span>@{seat.handle}</span>;")).toBe(1);
  expect(count("const a = <a title={`@${handle}`}>x</a>;")).toBe(1);
  expect(count("const a = <a title={t ?? `@${handle}`}>x</a>;")).toBe(1);
  // Markup INSIDE an expression is still markup, and a template nested two
  // containers deep is one offence, not two.
  expect(count("const a = <div>{open && <span>@{handle}</span>}</div>;")).toBe(1);
  expect(count("const a = <div>{open && <b title={`@${h}`} />}</div>;")).toBe(1);
  // THE CONTROLS: a handle printed through the label, an address that merely
  // contains an @, and a mention a composer builds outside any markup.
  expect(count("const a = <span>{handleLabel(seat.handle)}</span>;")).toBe(0);
  expect(count("const a = <span>ops@example.com</span>;")).toBe(0);
  expect(count("const draft = text.replace(/@\\w*$/, `@${handle} `);")).toBe(0);
});

/**
 * EVERY INTERNAL LINK NAMES A LIVE ROUTE.
 *
 * `href(["seats", handle])` compiles, renders, and takes the reader to a
 * screen that says "there is no such screen" — a dead link with no error, no
 * warning and no type failure, and the only way to find one is to click it.
 *
 * Nine files carried them after the routes moved: an event's link from a phase
 * card, a seat's from a colleague chip, a page's from a search hit, a turn's
 * from an item's history, a project's from an item. Every one of them
 * is a way OUT of the screen a reader is on, which is the half of navigation
 * the sidebar cannot provide.
 *
 * The check is on the FIRST SEGMENT, because that is what route dispatch
 * switches on: a literal that names a segment no workspace owns cannot reach
 * a screen whatever follows it.
 *
 * EVERY SPELLING AND BOTH EXTENSIONS. A link is written as `href([...])`, as
 * `nav.to([...])` for one a control performs rather than one a reader points
 * at, or as a bare `path: [...]` on a value some other component turns into
 * one — and the last lives in plain `.ts`, which is how the ENTIRE attention
 * queue kept pointing at `spend`, `fleet`, `runs`, `config` and `seats` after
 * every one of those moved. That is the Inbox's "needs a person" band: ten
 * rows, all of them dead, in a file this gate was not reading.
 *
 * THEN THE SAME THING HAPPENED AGAIN THROUGH THE SPELLING THIS GATE DID NOT
 * READ. `nav.to` was outside the pattern, so the workspace move left eighteen
 * of them behind — every "Trace" button in the product, every "the turn" from
 * an event, a run and a seat's own list, "Its seat" from a turn and a phase,
 * "the run" from a seat, "spend" from Live now and "back to people" from two
 * screens. Each rendered normally and each landed on Not Found, because the
 * failure of a moved route is a screen that says nothing is there rather than
 * a build that says the link is wrong.
 *
 * AND `path:` IS NOT ONLY A ROUTE. It is also the ENGINE's word for a pointer
 * into the company document — `ConfigProblem.path`, `ConfigWarning.path`,
 * `ConfigReference.path` all carry it, and the org builder's model writes the
 * same shape for a field it sets or forbids: `{ path: ["llm"], credential:
 * false }`, `set: [{ path: ["goal"], value }]`. Those heads are FIELD names
 * and can never be route segments, so reading them here reports twenty-two
 * dead links that are not links at all — and a gate that cries wolf is one
 * somebody switches off, which costs the eighteen real ones above.
 *
 * The two are told apart by what the pointer is FOR, which is on the line:
 * a document pointer names the `value` it sets or marks itself a `credential`
 * field, and a route never does either. The exemption is asserted in both
 * directions below rather than trusted — it has to still fire, and a real nav
 * row has to still be read — because an exemption nobody checks is how a gate
 * quietly stops covering the thing it was written for.
 */

/** Whether a `path:` on this line points into the company document, not at a screen. */
const documentPointer = (line: string) => /\bvalue:|\bcredential:/.test(line);

/**
 * A route written as a literal array, in every spelling one is written in.
 *
 * `href(` and `nav.to(` MAKE a link; a bare `path:` hands one to a component
 * that will; and `useIsCurrent(` and `samePath(` COMPARE against one — which
 * is the spelling that stayed behind when the event log moved under Live: a
 * phase card's "am I on my own event's page" guard kept asking about
 * `["events", id]`, never matched, and drew "event →" to the page it was on.
 * A comparison against an address nothing resolves is a dead link turned
 * inside out, and it hides the same way: no error, no warning, no type
 * failure. `samePath` takes the literal in either position.
 */
const LINK_LITERAL =
  /(?:href\(|nav\.to\(|useIsCurrent\(|samePath\((?:[\w.?!]+\s*,\s*)?|\bpath:\s*)\[\s*"([a-z0-9_-]+)"([^\]]*)\]/g;

test("the link pattern reads every spelling a route literal is written in", () => {
  const heads = (line: string) => [...line.matchAll(LINK_LITERAL)].map((m) => m[1]);
  expect(heads('<a href={href(["live", "turns"])}>')).toEqual(["live"]);
  expect(heads('nav.to(["company", "org", "roster"])')).toEqual(["company"]);
  expect(heads('  path: ["settings", "config"],')).toEqual(["settings"]);
  expect(heads('const here = useIsCurrent(["events", record.eventId]);')).toEqual(["events"]);
  expect(heads('samePath(route.path, ["events", id])')).toEqual(["events"]);
  expect(heads('samePath(["events", id], route.path)')).toEqual(["events"]);
});

/** Every link in one module's text that reaches no screen, as `line — #/path`. */
function deadLinks(text: string): string[] {
  // A SIGN-IN SCREEN IS OUTSIDE THE FRAME, so no workspace owns it — and it is
  // still a screen a link may name.
  const owned = new Set<string>([...WORKSPACES.map((w) => w.path[0] ?? ""), ...FRAMELESS]);
  const literal = new RegExp(LINK_LITERAL.source, LINK_LITERAL.flags);
  const whole = /^(?:\s*,\s*"[^"]*")*\s*,?\s*$/;
  const dead: string[] = [];
  text.split("\n").forEach((line, i) => {
    literal.lastIndex = 0;
    let m: RegExpExecArray | null;
    while ((m = literal.exec(line))) {
      const head = m[1]!;
      const tail = m[2] ?? "";
      // `href(` and `nav.to(` are unambiguous; only the bare `path:`
      // spelling collides with the document pointer.
      if (m[0].startsWith("path") && documentPointer(line)) continue;
      if (!owned.has(head)) {
        dead.push(`${i + 1} — #/${head}`);
        continue;
      }
      // A PATH WRITTEN WHOLLY IN LITERALS is checked against the resolver
      // itself, because a known head is not a known route: `["live",
      // "traces"]` has one and drew the turns list under a traces title.
      if (whole.test(tail)) {
        const segs = [head, ...[...tail.matchAll(/"([^"]*)"/g)].map((x) => x[1]!)];
        if (!resolves(segs)) dead.push(`${i + 1} — #/${segs.join("/")}`);
      }
    }
  });
  return dead;
}

test("every link names a segment a workspace owns, and a whole literal path resolves", () => {
  const dead: string[] = [];
  for (const { path, text } of sources([".tsx", ".ts"])) {
    for (const hit of deadLinks(text)) dead.push(`${path}:${hit}`);
  }
  expect(dead, "these links go to a screen that does not exist").toEqual([]);
});

/**
 * A LINK TO A HEAD NO ROUTE OWNS IS DEAD, AND THE RULE SAYS SO.
 *
 * Every workspace lives under one head: the event log under `#/live/events`,
 * spend under `#/settings/spend`, the fleet, the runs, the configuration and
 * the seats under Settings, Live and Company, and pages under
 * `#/doclet/pages`. A link
 * written against a plausible head beside one of those — `#/activity`,
 * `#/cost`, `#/pages` — resolves to nothing, and the rule above is only as good
 * as its reading of that — so each such head is fed through it here, beside the
 * live address, which has to come back clean. A rule that stopped reporting
 * the dead head, or started reporting the live one, fails here rather than
 * letting a whole family of dead links through.
 */
test("a link to a head no route owns is reported, and the live address is not", () => {
  const moves: [dead: string, current: string][] = [
    ['href(["activity"])', 'href(["live", "events"])'],
    ['href(["cost"])', 'href(["settings", "spend"])'],
    ['nav.to(["fleet"])', 'nav.to(["settings", "nodes"])'],
    ['nav.to(["runs"])', 'nav.to(["live", "executors"])'],
    ['  path: ["config"],', '  path: ["settings", "config"],'],
    ['href(["seats", handle])', 'href(["company", "org", "seats", handle])'],
    ['href(["pages", id])', 'href(["doclet", "pages", id])'],
    ['href(["agents"])', 'href(["company", "org"])'],
    ['href(["admin"])', 'href(["settings", "models"])'],
  ];
  for (const [dead, current] of moves) {
    expect(deadLinks(dead), dead).toHaveLength(1);
    expect(deadLinks(current), current).toEqual([]);
  }
});

/**
 * A LINK'S FILTERS ARE READ BY THE SCREEN IT OPENS.
 *
 * A link that names a live route and carries a query the screen there never
 * reads resolves, renders, and silently drops what it was for. Three did after
 * the event log moved from `#/activity` to `#/live/events`: "Its events" on a
 * seat, "In the log" on a trace and Live's own "Event log" button were
 * rewritten to the workspace's head, `#/live` — which is Live's landing
 * screen, not the log — so each opened the running seats with its filter
 * thrown away.
 *
 * Held for the screens whose every parameter is read in ONE module, which is
 * what makes "reads" exact rather than a guess over an import graph: the table
 * names the module, and the parameters are its own `useParam("…")` literals,
 * or its `query.get("…")` literals where the module reads an address it was
 * handed (Chatlet's `placeOf`).
 */
const READS_ITS_PARAMS: { path: string[]; module: string }[] = [
  { path: ["live"], module: "routes/live/LiveNow.tsx" },
  { path: ["live", "events"], module: "routes/live/Activity.tsx" },
  // A SEAT'S DIRECT MESSAGE opens the bare `#/chatlet` with the seat chosen,
  // and every Chatlet address, the bare one included, is read into its place
  // in one function, `placeOf`.
  { path: ["chatlet"], module: "routes/chatlet/places.ts" },
];

/** Every link written as a literal path with a literal query, in one module. */
function linksWithQuery(
  text: string,
  lang: Lang,
): { path: string[]; keys: string[]; at: number }[] {
  const out: { path: string[]; keys: string[]; at: number }[] = [];
  walk(parse(text, lang), (n) => {
    if (n.type !== "CallExpression") return;
    const callee = n.callee as Node;
    const named =
      (callee.type === "Identifier" && callee.name === "href") ||
      (memberName(callee) === "to" && (callee.object as Node).type === "Identifier");
    if (!named) return;
    const [first, second] = n.arguments as Node[];
    if (first?.type !== "ArrayExpression") return;
    const path = (first.elements as Node[]).map((e) => stringValue(e));
    if (path.some((seg) => seg === null)) return;
    const keys =
      second?.type === "ObjectExpression"
        ? (second.properties as Node[]).flatMap((prop) => {
            if (prop.type !== "Property") return [];
            const key = prop.key as Node;
            return key.type === "Identifier" ? [String(key.name)] : [stringValue(key) ?? ""];
          })
        : [];
    out.push({ path: path as string[], keys, at: n.start });
  });
  return out;
}

test("a link's query names only what the screen it opens reads", () => {
  const byPath = new Map(
    READS_ITS_PARAMS.map((row) => {
      const mod = modules().find((m) => m.path === row.module);
      expect(mod, `${row.module} is not in the tree — this row is asserting nothing`).toBeDefined();
      const read = [...(mod?.text ?? "").matchAll(/(?:useParam|query\.get)\(\s*"([^"]+)"/g)].map(
        (m) => m[1]!,
      );
      return [row.path.join("/"), new Set(read)] as const;
    }),
  );
  const dropped: string[] = [];
  let held = 0;
  for (const mod of modules()) {
    if (mod.lang === "dts") continue;
    const line = lineOf(mod.text);
    for (const link of linksWithQuery(mod.text, mod.lang)) {
      const reads = byPath.get(link.path.join("/"));
      if (!reads) continue;
      held++;
      for (const key of link.keys) {
        if (!reads.has(key)) {
          dropped.push(
            `${mod.path}:${line(link.at)} — #/${link.path.join("/")} never reads ${key}=`,
          );
        }
      }
    }
  }
  expect(dropped, "these links carry a filter the screen they open throws away").toEqual([]);
  // NOT VACUOUS: the table's screens are linked to with a query somewhere.
  expect(held).toBeGreaterThan(0);
});

test("the query reading sees both link spellings", () => {
  const read = (text: string) => linksWithQuery(text, "tsx").map((l) => [l.path, l.keys]);
  expect(read('const a = href(["live"], { actor: who });')).toEqual([[["live"], ["actor"]]]);
  expect(read('nav.to(["live", "events"], { q: id, "category": "meet" });')).toEqual([
    [
      ["live", "events"],
      ["q", "category"],
    ],
  ]);
  // A path that is not wholly literal is not read, rather than guessed at.
  expect(read("href(pathOf(ref), { actor: who });")).toEqual([]);
});

/*
 * BOTH SIDES OF THAT EXEMPTION. It must still let a document pointer through
 * — otherwise it has stopped mattering and the next reader deletes it — and
 * it must NOT swallow a nav destination, which is the failure that would make
 * the check above silently cover less than it claims.
 */
test("the document-pointer exemption fires, and spares no real link", () => {
  // The shapes routes/org/builder/model writes.
  expect(documentPointer('  { path: ["llm"], credential: false },')).toBe(true);
  expect(documentPointer('    set: [{ path: ["goal"], value: "Ship" }],')).toBe(true);
  // The shapes a nav destination is written in, across all four tables.
  expect(documentPointer('      path: ["settings", "config"],')).toBe(false);
  expect(documentPointer('        { label: "Worklet", path: ["worklet"] },')).toBe(false);
  expect(documentPointer('    path: ["live", "turns"],')).toBe(false);
  expect(documentPointer('      href(["company", "org", "seats", handle])')).toBe(false);
});

test("something in the tree is actually exempted, so the rule is not dead weight", () => {
  const exempted = sources([".tsx", ".ts"]).flatMap(({ path, text }) =>
    text
      .split("\n")
      .map((line, i) => ({ line, at: `${path}:${i + 1}` }))
      .filter(({ line }) => /\bpath:\s*\[\s*"/.test(line) && documentPointer(line)),
  );
  expect(
    exempted.length,
    "nothing writes a document pointer any more — delete documentPointer and read the `path:` spelling straight",
  ).toBeGreaterThan(0);
});

/**
 * Every `<Tag …/>` element's own source text, tag to closing `/>`.
 *
 * BRACE-COUNTED rather than line-matched, because the captions this exists for
 * are multi-line ternaries: a per-line scan reads `sub={` and `.join(` as
 * unrelated lines and reports none of them.
 */
function elements(text: string, tag: string): { at: number; text: string }[] {
  const out: { at: number; text: string }[] = [];
  let i = 0;
  while ((i = text.indexOf(`<${tag}`, i)) >= 0) {
    // `<StatCardish` is not `<StatCard`.
    if (!/[\s/>]/.test(text[i + tag.length + 1] ?? "")) {
      i += 1;
      continue;
    }
    let depth = 0;
    let j = i + tag.length + 1;
    for (; j < text.length; j++) {
      const c = text[j];
      if (c === "{") depth++;
      else if (c === "}") depth--;
      else if (depth === 0 && c === "/" && text[j + 1] === ">") {
        j += 2;
        break;
      } else if (depth === 0 && c === ">") {
        j += 1;
        break;
      }
    }
    out.push({ at: i, text: text.slice(i, j) });
    i = j;
  }
  return out;
}

/**
 * A STAT TILE'S CAPTION QUALIFIES ITS NUMBER; IT NEVER LISTS.
 *
 * `StatCard`'s `sub` is ONE line — the design system draws it `white-space:
 * nowrap` with `text-overflow: ellipsis` — so what goes there has to be short by
 * CONSTRUCTION, not short in today's data. Four tiles joined names a founder
 * writes: the goals screen's at-risk tile, both of the schedules screen's, and
 * Live now's "working now". The goals one shipped reading "Console reads
 * honestly under uncertainty, Console reads hon…" — cut mid-word, naming an
 * outcome that does not exist, beside neighbours reading "not archived" and
 * "across every goal on screen". (That screen left with goals; the gate is
 * what stops the next tile repeating it.)
 *
 * BOUNDING THE COUNT IS THE WRONG FIX and is why this is a gate rather than four
 * corrected lines: a name a founder writes is bounded at 256 characters
 * (`worklet.MaxTitle`), so ONE of them overflows a third-of-a-column tile and
 * "first two, +N more" keeps the same cut. The caption has to be a derived
 * qualifier — a split, a relative time, a pointer at the list that does hold the
 * names — which is what the other fifty-odd tiles in this tree write.
 */
test("no stat tile builds its caption by joining a list", () => {
  const offenders: string[] = [];
  let seen = 0;
  for (const { path, text } of sources()) {
    for (const el of elements(text, "StatCard")) {
      seen++;
      if (!el.text.includes(".join(")) continue;
      const line = text.slice(0, el.at).split("\n").length;
      offenders.push(`${path}:${line} — ${el.text.split("\n")[2]?.trim() ?? ""}`);
    }
  }
  expect(
    offenders,
    "a `sub` is one ellipsized line: say what the number counts, not which rows are in it",
  ).toEqual([]);
  // THE OTHER SIDE. A renamed component or a broken scan makes this rule vacuous
  // while still reporting a pass — the failure `skipgate` exists to stop
  // elsewhere. Fifty-odd tiles today; a runaway parse collapses to one per file
  // and a rename to zero, so thirty separates both from reality.
  expect(
    seen,
    "nothing here reads as a StatCard any more — this rule covers nothing",
  ).toBeGreaterThan(30);
});

/**
 * A MENU'S GLYPH IS ITS ICON, NEVER PART OF ITS LABEL.
 *
 * `Menu` hands `icon` to its button as the leading icon, which sits a gap away
 * from the word. A glyph written into `trigger` beside the word is label text
 * instead, drawn flush against it: the knowledge outline's "+Create", the
 * search page's "+Filter" and its ranking picker's chevron all shipped that
 * way. A glyph after the words is `trailingIcon`.
 */
test("no menu trigger carries its glyph inside the label", () => {
  const offenders: string[] = [];
  let seen = 0;
  for (const { path, text } of sources()) {
    for (const el of elements(text, "Menu")) {
      seen++;
      if (!/trigger=\{\s*<>[\s\S]*?Glyph[\s\S]*?<\/>\s*\}/.test(el.text)) continue;
      const line = text.slice(0, el.at).split("\n").length;
      offenders.push(`${path}:${line}`);
    }
  }
  expect(
    offenders,
    "pass the words as `trigger` and the glyph as `icon` or `trailingIcon`",
  ).toEqual([]);
  // THE OTHER SIDE: a rename or a broken scan reads no menus at all.
  expect(seen, "nothing here reads as a Menu any more: this rule covers nothing").toBeGreaterThan(
    10,
  );
});

/*
 * AND THE SCANNER ACTUALLY READS THE SHAPE THE RULE IS FOR. A gate that only
 * ever saw single-line props would pass a reverted multi-line ternary — which is
 * three of the four captions above.
 */
/**
 * A QUERYSTATE HANDED A FAILURE IS HANDED WHY.
 *
 * `QueryState` turns an `unauthorized` into the grant that would admit the
 * reader, and an `unavailable` the state log will not lift into that fact —
 * but only from the `refusal` beside the code, which `useQuery`, `useRest` and
 * `usePaged` answer and a screen has to pass on. Twenty-nine did not, so a
 * reader refused a seat's turns or the tool servers' status was shown the
 * generic banner where the engine had named the grant that would admit them.
 * Nothing else catches it: `refusal` is optional because a surface with no
 * query behind it has none, so an omission type-checks and renders.
 *
 * `error={null}` is exempt, being no failure at all.
 */
test("every QueryState handed an error is handed its refusal", () => {
  const offenders: string[] = [];
  let seen = 0;
  for (const { path, text } of sources()) {
    for (const el of elements(text, "QueryState")) {
      const error = /\berror=\{([^}]*)\}/.exec(el.text);
      if (!error || error[1]!.trim() === "null") continue;
      seen++;
      if (/\brefusal=\{/.test(el.text)) continue;
      const line = text.slice(0, el.at).split("\n").length;
      offenders.push(`${path}:${line} — error={${error[1]!.trim()}}`);
    }
  }
  expect(offenders, "pass the read's `refusal` beside its `error`").toEqual([]);
  // THE OTHER SIDE: a renamed component or a broken scan makes the rule
  // vacuous and still green.
  expect(seen, "nothing here reads as a QueryState any more").toBeGreaterThan(40);
});

test("the element scanner reads a multi-line prop", () => {
  const src =
    '<StatCard\n  label="x"\n  sub={\n    a.length ? a.map((x) => x.n).join(", ") : "none"\n  }\n/>\n<StatCard label="y" sub="fixed" />';
  const found = elements(src, "StatCard");
  expect(found.length).toBe(2);
  expect(found[0]?.text.includes(".join(")).toBe(true);
  expect(found[1]?.text.includes(".join(")).toBe(false);
});

/**
 * A `label:` line that gives a column its word: a non-empty string literal,
 * or the NAME of one, since a column built per item of a table of words (By
 * job's one column per category) labels itself from that table, which a
 * literal cannot. An empty literal of either quote, a template literal of any
 * kind, and a bare `undefined` or `null` are refused: the first and the last
 * are nothing to read, and the second cannot be told from nothing by its
 * spelling. A name is trusted to hold a word, so
 * the tables it reads hold that themselves (`CATEGORY_WORDS` refuses an empty
 * word at the typecheck, and the seats' grid's suite reads every head's name).
 */
function namesALabel(line: string): boolean {
  return /^\s*label:\s*((["'])(?!\2)\S|(?!(?:undefined|null)\b)[A-Za-z_$][\w$.[\]]*,?$)/.test(line);
}

test("a label line names a word, or the table one comes from, and never nothing", () => {
  for (const line of [
    '        label: "Coding",',
    "        label: 'Coding',",
    "        label: word,",
    "        label: CATEGORY_WORDS[c].label,",
    "        label: words.coding.label",
    "        label: nullable.word,",
    "        label: undefinedWords[c],",
  ])
    expect(namesALabel(line), line).toBe(true);
  for (const line of [
    '        label: "",',
    "        label: '',",
    "        label: ``,",
    "        label: `${word}`,",
    '        label: " ",',
    "        label: undefined ?? word,",
    "        label: undefined,",
    "        label: null,",
    "        label: null",
  ])
    expect(namesALabel(line), line).toBe(false);
});

/**
 * A COLUMN WHOSE HEAD IS A GLYPH STILL HAS A NAME.
 *
 * `GridColumn.header` is drawn in the head row, so a column twenty pixels wide
 * carries a mark or nothing at all: a work item's type, a row's actions, a
 * pair of state tags. That is right for the wide table and wrong for the card a
 * grid becomes below the phone breakpoint (640px, `breakpoint.phone`), where
 * the head is gone and every value draws its own name beside it: a cell with no name draws none, and the card gets a bare
 * mark floating on a line of its own between two labelled ones. Measured on the
 * tracker at 390px, it reads as a rendering fault rather than as a value.
 *
 * So the column says the word separately, in `label`. NOTHING ELSE CATCHES
 * THIS: the field is optional by necessity (a column with a real head must not
 * repeat it), so a new glyph column type-checks, renders, and is wrong only on
 * a phone, which no suite in this tree has a viewport for.
 *
 * EXCEPT A COLUMN OF ROW ACTIONS, which says `action: true` instead: its cell
 * is a button that names itself, so the card draws no name beside it, and a
 * `label` this rule had demanded there printed the word twice, `SIGN OUT  Sign
 * out` on every session of the Account page.
 *
 * THE SIBLINGS ARE FOUND BY INDENTATION, which is a real invariant here rather
 * than a guess: prettier is a gate (`make dashboard-lint`), so a literal's own
 * properties share a column and everything nested under one is indented past
 * it. Brace-counting would be the obvious alternative and is the worse one: a
 * cell is JSX with children, template strings and comments in it, and a counter
 * walking through those answers confidently and wrongly. `typescript` is not
 * the alternative either: at 7.x the package exports its syntax tree only under
 * `unstable/`, and a permanent gate does not rest on that.
 */
test("a column with no word in its head declares one", () => {
  const offenders: string[] = [];
  let seen = 0;
  for (const { path, text } of sources([".tsx"])) {
    const lines = text.split("\n");
    for (let at = 0; at < lines.length; at++) {
      // A PROPERTY, NOT A TYPE MEMBER. `GridColumn`'s own `header: ReactNode;`
      // declares the contract rather than filling it in, and prettier ends one
      // in a semicolon and the other in a comma.
      const head = /^(\s*)header:\s*(.*[^;])$/.exec(lines[at]!);
      if (!head) continue;
      seen++;
      // A WORD IS A NON-EMPTY STRING LITERAL. `""`, a glyph and any expression
      // are all the same thing to `attr()`: nothing to read.
      if (/^(["'])(?!\1)\S/.test(head[2]!)) continue;
      const indent = head[1]!;
      const siblings: string[] = [];
      for (const step of [-1, 1]) {
        for (let n = at + step; n >= 0 && n < lines.length; n += step) {
          const line = lines[n]!;
          if (!line.trim()) continue;
          if (!line.startsWith(indent)) break;
          if (line[indent.length] === " ") continue;
          siblings.push(line);
        }
      }
      if (siblings.some(namesALabel)) continue;
      if (siblings.some((line) => /^\s*action:\s*true,?$/.test(line))) continue;
      offenders.push(`${path}:${at + 1}`);
    }
  }
  expect(
    offenders,
    "a glyph or empty head leaves the phone's card layout an unnamed line: add `label`, or `action: true` for a column of self-naming buttons",
  ).toEqual([]);
  // THE OTHER SIDE, as above: a renamed field or a broken scan makes the rule
  // vacuous and still green. Well over a hundred columns today.
  expect(seen, "nothing here declares a column head any more").toBeGreaterThan(80);
});

/**
 * EVERY READ NAMES ITS QUESTION.
 *
 * The first argument of a call that asks the engine something — `useQuery(`,
 * `useSearchQuery(`, `useCodeQuery(` (a code question, asked over REST),
 * `useNodeLook(` (one of a node about itself, over REST too) and `query(`,
 * bare or as a method — is a string literal: never a variable, an expression,
 * or a template with something substituted into it.
 *
 * THE ENGINE'S GATES READ THESE CALLS BY NAME, and a call they cannot read is
 * one they do not see. `internal/api/queries` holds this tree against the
 * registry in both directions — `TestEveryQueryARoomMakesIsAnswered` and
 * `TestEveryQueryThisServerAnswersHasAReader` — and takes the kinds it asks
 * from `clientsource.Calls`, which reads a first argument only when it is a
 * constant string. So a kind passed through a variable is a question neither
 * gate knows about: the engine could stop answering it and the build would
 * stay green, and a kind whose last literal reader became a variable would be
 * reported unread and deleted from under the screen that still asks it. Held
 * here, that blindness costs nothing, because there is nothing for it to miss.
 *
 * `useQuery` AND `query` ARE READ BY SPELLING, because that is how
 * `clientsource.Calls` reads them: any call to either name, bare or as a
 * method, whatever it is bound to. Reading less than that here would leave a
 * call both sides skip — `const { query } = socket; query(kind)` is a bare
 * call to the socket's method, and a rule that knew only `.query(` passed it
 * while the Go reader, finding no literal, dropped it. Reading the same set is
 * what makes "the Go gates can read every kind" a fact rather than a hope.
 * And a method named by a computed key (`socket["query"](…)`) is refused even
 * with a literal kind, because `Calls` reads a NAME, and a string in brackets
 * is not one.
 *
 * `act` AND `useAct` ARE READ BY BINDING: the functions imported from a
 * module of this tree. React's own `act`, which the test kits call with a
 * callback, is a different function that shares the spelling. `act` is the
 * write surface's entry (`protocol/act.ts`) and `useAct` the hook every
 * screen reaches it through (`lib/useAct.ts`); each names a TOOL the way a
 * query names a kind, and `internal/api/operator` holds the tools the
 * dashboard may name (`contract/actions.ts`) against the engine's catalogue.
 * An ALIAS of any of them is refused (`import { useQuery as ask }`), because
 * every call behind it is invisible to a reader that looks for the name.
 *
 * TWO CALLS FORWARD A KIND, and each is named in `FORWARDS` with its reason
 * rather than exempted by its shape. An entry that stops matching is stale and
 * fails, because an exemption nobody checks is how a gate quietly stops
 * covering what it was written for.
 */

/** Names the engine's gates read by spelling: `clientsource.Calls` is asked for exactly these. */
const SPELLED = new Set(["useQuery", "query", "useSearchQuery", "useCodeQuery", "useNodeLook"]);
/** Names held by binding, imported from this tree, because a package exports one of the same spelling. */
const BOUND = new Set(["act", "useAct"]);

/** The sites that hand on a kind somebody else named, and why. */
const FORWARDS: readonly { path: string; callee: string; argument: string; why: string }[] = [
  {
    path: "lib/useQuery.ts",
    callee: "query",
    argument: "what",
    why: "useQuery's own body sends the socket the kind its caller named, and every caller is held to a literal here",
  },
  {
    path: "lib/useSearchQuery.ts",
    callee: "useQuery",
    argument: "what",
    why: "useSearchQuery's own body asks the ranked search its caller named, after the search bound, and every useSearchQuery( is held to a literal here",
  },
  {
    path: "lib/useAct.ts",
    callee: "act",
    argument: "tool",
    why: "useAct's own body sends the tool its caller named, and every useAct( is held to a literal here",
  },
  {
    path: "routes/org/builder/testkit.tsx",
    callee: "query",
    argument: "what",
    why: "the builder test kit's stub socket answers whatever kind a screen asks it, through the fixture the suite supplies; every screen asking is held to a literal here",
  },
];

interface NamedCall {
  line: number;
  callee: string;
  /** The kind the call names, or null when the engine's gates cannot read one. */
  name: string | null;
  /** The call as written, up to its first argument, for the report. */
  written: string;
  /** The first argument as written. */
  argument: string;
}

interface Alias {
  line: number;
  imported: string;
  local: string;
}

/**
 * Every call in one module that names a question, and every import that
 * renames one.
 */
function namedCalls(source: string, lang: Lang): { calls: NamedCall[]; aliases: Alias[] } {
  const line = lineOf(source);
  const program = parse(source, lang);
  const bound = new Map<string, string>();
  const namespaces = new Set<string>();
  const aliases: Alias[] = [];
  for (const statement of program.body as Node[]) {
    if (statement.type !== "ImportDeclaration" || statement.importKind === "type") continue;
    if (!isLocalSource(String((statement.source as Node).value))) continue;
    for (const spec of statement.specifiers as Node[]) {
      const local = String((spec.local as Node).name);
      if (spec.type === "ImportNamespaceSpecifier") namespaces.add(local);
      if (spec.type !== "ImportSpecifier" || spec.importKind === "type") continue;
      const imported = spec.imported as Node;
      const name = String(imported.type === "Identifier" ? imported.name : imported.value);
      if (!SPELLED.has(name) && !BOUND.has(name)) continue;
      bound.set(local, name);
      if (local !== name) aliases.push({ line: line(spec.start), imported: name, local });
    }
  }
  const calls: NamedCall[] = [];
  walk(program, (node) => {
    if (node.type !== "CallExpression") return;
    const callee = node.callee as Node;
    // What the call is to, and whether the engine's gates can read that NAME
    // at all: a computed key names the method in a string they do not read.
    let named: string | null = null;
    let readable = true;
    if (callee.type === "Identifier") {
      const name = String(callee.name);
      named = SPELLED.has(name) ? name : (bound.get(name) ?? null);
    } else {
      const member = memberName(callee);
      const object = callee.object as Node | undefined;
      if (member !== null && SPELLED.has(member)) {
        named = member;
        readable = !callee.computed;
      } else if (
        member !== null &&
        BOUND.has(member) &&
        object?.type === "Identifier" &&
        namespaces.has(String(object.name))
      ) {
        named = member;
      }
    }
    if (named === null) return;
    const first = (node.arguments as Node[])[0];
    calls.push({
      line: line(node.start),
      callee: named,
      name: readable ? stringValue(first) : null,
      written: source.slice(callee.start, first ? first.start : node.end).replace(/\s+/g, " "),
      argument: first ? source.slice(first.start, first.end) : "",
    });
  });
  return { calls, aliases };
}

/** Whether a call is the named forward in `FORWARDS`. */
const forwarded = (path: string, call: NamedCall) =>
  FORWARDS.some((f) => f.path === path && f.callee === call.callee && f.argument === call.argument);

describe("every read names its question", () => {
  const tree = modules().map((m) => ({ path: m.path, ...namedCalls(m.text, m.lang) }));

  test("with a string literal, which is what the engine's gates can read", () => {
    const offenders = tree.flatMap(({ path, calls }) =>
      calls
        .filter((call) => call.name === null && !forwarded(path, call))
        .map((call) => `${path}:${call.line} — ${call.written}${call.argument}`),
    );
    expect(
      offenders,
      "write the kind as a string literal, to a call by its own name: internal/api/queries " +
        "reads it there, and a kind it cannot read is one it cannot hold against the registry",
    ).toEqual([]);
  });

  test("under its own name, never an alias", () => {
    const renamed = tree.flatMap(({ path, aliases }) =>
      aliases.map((a) => `${path}:${a.line} — ${a.imported} as ${a.local}`),
    );
    expect(renamed, "import it as itself: the engine's gates find these calls by name").toEqual([]);
  });

  test("and the rule reads the tree, so it cannot pass by reading nothing", () => {
    // Over a hundred `useQuery` calls today and a pager's `socket.query` in three
    // screens. A parser that stopped seeing calls, or a hook that was renamed,
    // collapses both counts, and the rule above would pass over nothing.
    const literal = (callee: string) =>
      tree.flatMap(({ calls }) => calls).filter((c) => c.callee === callee && c.name !== null)
        .length;
    expect(literal("useQuery")).toBeGreaterThan(80);
    expect(literal("query")).toBeGreaterThanOrEqual(2);
    expect(literal("useAct")).toBeGreaterThanOrEqual(4);
    expect(literal("useSearchQuery")).toBeGreaterThanOrEqual(8);
    // THE GITLET WORKSPACE'S: its Repositories and its Pushes, each asked
    // through the REST hook.
    expect(literal("useCodeQuery")).toBeGreaterThanOrEqual(3);
    // A NODE'S PAGE: what it logged, what runs on it and what its engine does.
    expect(literal("useNodeLook")).toBeGreaterThanOrEqual(3);
  });

  // A RANKED SEARCH IS ASKED THROUGH ITS HOOK, OR NOT AT ALL. The engine
  // refuses a phrase past its search bound as `bad_params`, and
  // `useSearchQuery` is where that bound is applied and said: two pickers that
  // asked `work_search` through `useQuery` sent a pasted description, had it
  // refused and listed "No task matches". A new picker cannot skip the bound,
  // because this is where it would have to.
  test("and every ranked search goes through the search bound", () => {
    const ranked = new Set(["work_search", "knowledge", "chat_search"]);
    const bypassing = tree
      .filter(({ path }) => !/\.test\.tsx?$/.test(path))
      .flatMap(({ path, calls }) =>
        calls
          .filter((c) => c.callee !== "useSearchQuery" && c.name !== null && ranked.has(c.name))
          .map((c) => `${path}:${c.line} — ${c.written}${c.argument}`),
      );
    expect(
      bypassing,
      "ask work_search, knowledge and chat_search with useSearchQuery (lib/useSearchQuery.ts), which sends " +
        "nothing past the engine's search bound and says why",
    ).toEqual([]);
  });

  // THE WRITE VOCABULARY IS EXACTLY WHAT THE SCREENS PRESS. `ACTIONS` is
  // held against the engine's catalogue by a Go gate, and that gate can only
  // certify a row's arguments as ones the tool TAKES — never that a control
  // sends them. A row no control uses is a certified write nothing makes, and
  // a control naming a tool with no row does not compile; so the rows are
  // held to the useAct( literals outside the suites, both ways.
  test("and every write the vocabulary allows is one a screen makes", () => {
    const pressed = new Set(
      tree
        .filter(({ path }) => !/\.test\.tsx?$/.test(path))
        .flatMap(({ calls }) => calls)
        .filter((c) => c.callee === "useAct" && c.name !== null)
        .map((c) => c.name!),
    );
    expect(
      Object.keys(ACTIONS).sort(),
      "contract/actions.ts carries a row per tool a control presses, and no other: " +
        "add the row with the control that sends it",
    ).toEqual([...pressed].sort());
  });

  test("and every forward it names still forwards", () => {
    const stale = FORWARDS.filter(
      (f) =>
        !tree.some(
          ({ path, calls }) =>
            path === f.path && calls.some((call) => call.name === null && forwarded(path, call)),
        ),
    ).map((f) => `${f.path} — ${f.callee}(${f.argument}`);
    expect(stale, "this forward is gone: delete its FORWARDS entry").toEqual([]);
  });

  // THE RULE'S RED HALF: every way a kind stops being readable, each of which
  // must come back as a call with no name.
  const USE_QUERY = 'import { useQuery } from "~/lib/useQuery.ts";\n';
  test.each([
    ["a variable", `${USE_QUERY}const kind = "work_item";\nuseQuery(kind, { id });`],
    ["a template", `${USE_QUERY}useQuery(\`work_\${shape}\`, {});`],
    ["a concatenation", `${USE_QUERY}useQuery("work_" + shape, {});`],
    ["a conditional", `${USE_QUERY}useQuery(mine ? "work_my_work" : "work_items");`],
    ["no argument at all", `${USE_QUERY}useQuery();`],
    ["a relative import", 'import { useQuery } from "./useQuery.ts";\nuseQuery(kind);'],
    ["a namespace import", 'import * as q from "~/lib/useQuery.ts";\nq.useQuery(kind);'],
    ["a socket's method", "socket.query(kind, params);"],
    ["an optional call", "client?.socket.query(kind);"],
    // The shape a rule that knew only `.query(` passed and the Go reader
    // dropped: the socket's method, taken off it and called bare.
    ["a method taken off the socket", "const { query } = socket;\nvoid query(kind);"],
    ["a bare call of any binding", "function query(what: string) {}\nquery(what);"],
    [
      "a hook of the same name from a package",
      'import { useQuery } from "@tanstack/react-query";\nuseQuery(key);',
    ],
    // A literal kind the engine still cannot read, because the method is named
    // in a string rather than by a name.
    ["a computed key", 'socket["query"]("events", params);'],
    ["the write surface", 'import { act } from "~/protocol/act.ts";\nact(tool, { args });'],
    ["the write hook", 'import { useAct } from "~/lib/useAct.ts";\nuseAct(tool);'],
  ])("the rule catches %s", (_name, source) => {
    const { calls } = namedCalls(source, "tsx");
    expect(calls.length, `nothing read in ${source}`).toBe(1);
    expect(calls[0]?.name).toBeNull();
  });

  test.each([
    ["useQuery", 'import { useQuery as ask } from "~/lib/useQuery.ts";\nask("work_item");'],
    ["act", 'import { act as write } from "~/protocol/act.ts";\nwrite("set_pins", {});'],
    ["useAct", 'import { useAct as change } from "~/lib/useAct.ts";\nchange("set_pins");'],
  ])("the rule catches an alias of %s", (name, source) => {
    const { aliases, calls } = namedCalls(source, "tsx");
    expect(aliases.map((a) => a.imported)).toEqual([name]);
    // And the call behind it is still held to a literal, under the name it renames.
    expect(calls.map((c) => c.callee)).toEqual([name]);
  });

  // AND ITS GREEN HALF: the shapes the tree writes, which must read as named,
  // and the calls that share a name without being one of these.
  test.each([
    ["a literal", `${USE_QUERY}useQuery("work_item", { id });`, "work_item"],
    [
      "a literal prettier broke over lines",
      `${USE_QUERY}const a = useQuery(\n  "work_project",\n  key ? { key } : undefined,\n  { enabled: key !== "" },\n);`,
      "work_project",
    ],
    ["a template with nothing in it", `${USE_QUERY}useQuery(\`fleet\`);`, "fleet"],
    ["type arguments", `${USE_QUERY}useQuery<"fleet">("fleet");`, "fleet"],
    ["a pager's own call", 'const page = await socket.query("events", params);', "events"],
    ["a bare call", 'const { query } = socket;\nvoid query("events");', "events"],
    ["an optional call", 'client?.socket.query?.("events");', "events"],
    [
      "the write surface",
      'import { act } from "~/protocol/act.ts";\nact("set_pins", {});',
      "set_pins",
    ],
    [
      "the write hook",
      'import { useAct } from "~/lib/useAct.ts";\nconst pin = useAct("set_pins");',
      "set_pins",
    ],
  ])("the rule reads %s", (_name, source, name) => {
    expect(namedCalls(source, "tsx").calls.map((c) => c.name)).toEqual([name]);
  });

  test.each([
    ["React's own act", 'import { act } from "@testing-library/react";\nact(() => {});'],
    ["a local function", "function ask(what: string) {}\nask(kind);"],
    ["a type-only import", 'import type { act } from "~/protocol/act.ts";\nact(tool);'],
    ["a namespace's own act", 'import * as rtl from "@testing-library/react";\nrtl.act(() => {});'],
    ["a method of another name", "const hits = el.querySelector(selector);"],
  ])("the rule leaves %s alone", (_name, source) => {
    expect(namedCalls(source, "tsx").calls).toEqual([]);
  });
});

/**
 * A LINK TO A SEAT NAMES A TAB, OR A SECTION, THE PROFILE HAS.
 *
 * `tab=` is a string off a URL, and a profile resolves one it does not have to
 * Overview rather than to a blank page (`useTab`) — which is exactly why a
 * stale one is invisible: the Model activity screen and the attention queue
 * went on sending readers to `tab=model` and `tab=cost` for a whole rewrite,
 * and every one of those links quietly opened the wrong tab.
 *
 * Both spellings a seat link is written in are read: `href`/`nav.to` over a
 * literal `["company", "org", "seats", …]` path with a literal query, and a row's
 * `{ path: ["company", "org", "seats", …], query: { tab } }`.
 */
function seatTabLinks(text: string, lang: Lang): { tab: string; at: number }[] {
  const out: { tab: string; at: number }[] = [];
  const toSeats = (node: Node | undefined): boolean => {
    if (node?.type !== "ArrayExpression") return false;
    const [a, b, c] = node.elements as Node[];
    return stringValue(a) === "company" && stringValue(b) === "org" && stringValue(c) === "seats";
  };
  const tabOf = (node: Node | undefined): void => {
    if (node?.type !== "ObjectExpression") return;
    for (const prop of node.properties as Node[]) {
      if (prop.type !== "Property") continue;
      const key = prop.key as Node;
      const name = key.type === "Identifier" ? String(key.name) : stringValue(key);
      const value = stringValue(prop.value as Node);
      if (name === "tab" && value !== null) out.push({ tab: value, at: prop.start });
    }
  };
  walk(parse(text, lang), (n) => {
    if (n.type === "CallExpression") {
      const callee = n.callee as Node;
      const named =
        (callee.type === "Identifier" && callee.name === "href") || memberName(callee) === "to";
      const [first, second] = n.arguments as Node[];
      if (named && toSeats(first)) tabOf(second);
    }
    if (n.type === "ObjectExpression") {
      const props = (n.properties as Node[]).filter((p) => p.type === "Property");
      const field = (name: string) =>
        props.find((p) => {
          const key = p.key as Node;
          return (key.type === "Identifier" ? String(key.name) : stringValue(key)) === name;
        })?.value as Node | undefined;
      if (toSeats(field("path"))) tabOf(field("query"));
    }
  });
  return out;
}

// A SECTION'S WORD IS AN ADDRESS TOO: `tab=memory` lands on the tab holding
// Memory, scrolled to it (`SECTION_TABS`), so a link may name a tab or a
// section, and nothing else.
test("every link to a seat names a tab or a section its profile has", () => {
  const tabs = new Set<string>([...AGENT_TABS, ...Object.keys(SECTION_TABS)]);
  const stale: string[] = [];
  let links = 0;
  for (const mod of modules()) {
    if (mod.lang === "dts") continue;
    const line = lineOf(mod.text);
    for (const link of seatTabLinks(mod.text, mod.lang)) {
      links++;
      if (!tabs.has(link.tab)) stale.push(`${mod.path}:${line(link.at)} — tab=${link.tab}`);
    }
  }
  expect(stale, "these links open a tab or section no seat has, which lands on Overview").toEqual(
    [],
  );
  // NOT VACUOUS: seats are linked to on a named tab somewhere.
  expect(links).toBeGreaterThan(0);
});

test("the seat-tab reading sees both link spellings", () => {
  const read = (text: string) => seatTabLinks(text, "tsx").map((l) => l.tab);
  expect(read('href(["company", "org", "seats", h], { tab: "memory" });')).toEqual(["memory"]);
  expect(read('nav.to(["company", "org", "seats", r.role], { tab: "model" });')).toEqual(["model"]);
  expect(
    read('const row = { path: ["company", "org", "seats", h], query: { tab: "cost" } };'),
  ).toEqual(["cost"]);
  // Another object's tab is not a seat's.
  expect(read('href(["worklet", key], { tab: "turns" });')).toEqual([]);
});

/** Each `tab` literal a change link names: `changeHref(r, n, { tab })` or `href(changePath(…), { tab })`. */
function changeTabLinks(text: string, lang: Lang): { tab: string; at: number }[] {
  const out: { tab: string; at: number }[] = [];
  const tabOf = (node: Node | undefined): void => {
    if (node?.type !== "ObjectExpression") return;
    for (const prop of node.properties as Node[]) {
      if (prop.type !== "Property") continue;
      const key = prop.key as Node;
      const name = key.type === "Identifier" ? String(key.name) : stringValue(key);
      const value = stringValue(prop.value as Node);
      if (name === "tab" && value !== null) out.push({ tab: value, at: prop.start });
    }
  };
  const named = (node: Node | undefined, name: string) =>
    node?.type === "CallExpression" &&
    (node.callee as Node).type === "Identifier" &&
    (node.callee as Node).name === name;
  walk(parse(text, lang), (n) => {
    if (n.type !== "CallExpression") return;
    const args = n.arguments as Node[];
    if (named(n, "changeHref")) tabOf(args[2]);
    if (named(n, "href") && named(args[0], "changePath")) tabOf(args[1]);
  });
  return out;
}

// A CHANGE'S PAGE LANDS AN UNKNOWN TAB ON ITS CONVERSATION (`useTab`), so a stale key is silent.
test("every link to a change names a tab its page has", () => {
  const tabs = new Set<string>(CHANGE_TABS);
  const stale: string[] = [];
  let links = 0;
  for (const mod of modules()) {
    if (mod.lang === "dts") continue;
    const line = lineOf(mod.text);
    for (const link of changeTabLinks(mod.text, mod.lang)) {
      links++;
      if (!tabs.has(link.tab)) stale.push(`${mod.path}:${line(link.at)}: tab=${link.tab}`);
    }
  }
  expect(stale, "these links open a tab no change has, which lands on Conversation").toEqual([]);
  // NOT VACUOUS: changes are linked to on a named tab somewhere.
  expect(links).toBeGreaterThan(0);
});

test("the change-tab reading sees both link spellings", () => {
  const read = (text: string) => changeTabLinks(text, "tsx").map((l) => l.tab);
  expect(read('changeHref(repo, n, { tab: "files", rev: 2 });')).toEqual(["files"]);
  expect(read('href(changePath(repo, n), { tab: "commits" });')).toEqual(["commits"]);
  // A repository's tab is not a change's.
  expect(read('repoHref(repo, { tab: "commits" });')).toEqual([]);
  expect(read('href(repoPath(repo), { tab: "commits" });')).toEqual([]);
});

// THE PAGE BAR'S CONTROLS ARE ONE SIZE. Invite person, Add service account
// and Add secret were the kit's medium buttons, 30px, in a bar whose every
// other control is a 26px small one, so the bar changed height between
// Settings sections. Every kit button written straight into `PageActions` says
// `size="small"`; the product's own buttons (New task and the rest) set it
// themselves. Mutation: drop one and this names it.
test("every kit button in the page bar is the bar's small size", () => {
  const KIT = new Set(["Button", "ButtonLink", "SplitButton"]);
  const offenders: string[] = [];
  for (const m of modules()) {
    if (m.lang !== "tsx") continue;
    walk(parse(m.text, m.lang), (node) => {
      if (node.type !== "JSXElement") return;
      const open = node.openingElement as Node;
      if ((open.name as Node & { name?: string }).name !== "PageActions") return;
      walk(node, (inner) => {
        if (inner.type !== "JSXOpeningElement") return;
        const name = (inner.name as Node & { name?: string }).name ?? "";
        if (!KIT.has(name)) return;
        const size = (inner.attributes as Node[]).find(
          (a) => (a.name as (Node & { name?: string }) | undefined)?.name === "size",
        );
        const value = (size?.value as (Node & { value?: unknown }) | undefined)?.value;
        if (value !== "small") {
          offenders.push(`${m.path}:${lineOf(m.text)(inner.start)} ${name}`);
        }
      });
      return false;
    });
  }
  expect(offenders).toEqual([]);
});

/**
 * Where a node builds an `Intl` date or number formatter, or a collator: `new
 * Intl.DateTimeFormat(…)`, `Intl.NumberFormat(…)` or `Intl.Collator(…)` called
 * bare, a `toLocaleString`, `toLocaleDateString` or `toLocaleTimeString` handed
 * a locale or options, or a `localeCompare` handed one beside the string it
 * compares with, each of which builds one on every call. Null for anything
 * else — a call with no locale and no options reads the runtime's own cached
 * default and builds nothing.
 */
function formatterBuild(node: Node): string | null {
  if (node.type === "NewExpression" || node.type === "CallExpression") {
    const callee = node.callee as Node;
    const name = memberName(callee);
    if (
      (name === "DateTimeFormat" || name === "NumberFormat" || name === "Collator") &&
      (callee.object as Node).type === "Identifier" &&
      (callee.object as Node).name === "Intl"
    ) {
      return `Intl.${name}`;
    }
    if (
      node.type === "CallExpression" &&
      (name === "toLocaleString" ||
        name === "toLocaleDateString" ||
        name === "toLocaleTimeString") &&
      (node.arguments as Node[]).length > 0
    ) {
      return `${name}(…)`;
    }
    if (
      node.type === "CallExpression" &&
      name === "localeCompare" &&
      (node.arguments as Node[]).length > 1
    ) {
      return "localeCompare(…)";
    }
  }
  return null;
}

/** Every formatter build in a module's text, as `path:line what`. */
function formatterBuilds(path: string, text: string, lang: Lang): string[] {
  const line = lineOf(text);
  const found: string[] = [];
  walk(parse(text, lang), (node) => {
    const what = formatterBuild(node);
    if (what) found.push(`${path}:${line(node.start)} ${what}`);
  });
  return found;
}

// ONE PLACE BUILDS A FORMATTER, `lib/formatters.ts`, once per locale, zone and
// shape. Building one is the expensive half of writing a date or a number, and
// a `toLocaleString` with options, or an `Intl.DateTimeFormat` built where it is
// used, builds one on every call: a list built one or two a row on every
// render, and reading the zone each was written in built another. A
// `localeCompare` with options builds a collator on every comparison of a
// sort. The only other build is `lib/prefs.ts`'s read of the browser's zone,
// made once and kept. Mutations: a date drawn with `toLocaleDateString(undefined,
// …)`, or the folders sorted with `localeCompare` and options, in any module is
// named here.
test("every date and number formatter, and every collator, is built through lib/formatters.ts", () => {
  const allowed: Record<string, number> = {
    // The cache's own three constructions.
    "lib/formatters.ts": 3,
    // The browser's zone, read once and kept.
    "lib/prefs.ts": 1,
  };
  const offenders = modules().flatMap(({ path, text, lang }) => {
    const found = formatterBuilds(path, text, lang);
    return found.length === (allowed[path] ?? 0) ? [] : found;
  });
  expect(
    offenders,
    "build a date or number formatter or a collator through dateTimeFormat, numberFormat or collator (lib/formatters.ts)",
  ).toEqual([]);
});

test("the formatter reading sees every way to build one, and nothing that builds none", () => {
  const snippet = [
    'new Intl.DateTimeFormat("en-US", { timeZone: "UTC" });',
    "Intl.NumberFormat(undefined, { maximumFractionDigits: 1 });",
    'at.toLocaleDateString(undefined, { month: "short" });',
    'at.toLocaleString("en-GB");',
    "at.toLocaleTimeString(undefined, {});",
    "new Intl.Collator(undefined, { numeric: true });",
    'a.localeCompare(b, undefined, { sensitivity: "base" });',
    "n.toLocaleString();",
    "at.toLocaleDateString();",
    "a.localeCompare(b);",
    "dateTimeFormat(undefined, zone, shape).format(at);",
    "collator(undefined, order).compare(a, b);",
  ].join("\n");
  expect(formatterBuilds("x.ts", snippet, "ts")).toEqual([
    "x.ts:1 Intl.DateTimeFormat",
    "x.ts:2 Intl.NumberFormat",
    "x.ts:3 toLocaleDateString(…)",
    "x.ts:4 toLocaleString(…)",
    "x.ts:5 toLocaleTimeString(…)",
    "x.ts:6 Intl.Collator",
    "x.ts:7 localeCompare(…)",
  ]);
});

/**
 * A CLOCK READING BECOMES A WINDOW'S EDGE ONLY WHERE IT IS BRANDED.
 *
 * A code question keyed on an instant the clock moves is a new question every
 * time it moves, and a new question shows nothing until it answers: the list
 * blinked to its placeholder on the hour or at the reader's midnight. So such
 * an instant is a `ClockEdge` (`lib/range.ts`), which a code question's
 * parameters refuse by type and only its window takes. The brand is minted
 * where an instant is formatted, [EDGE_PRODUCERS] (`routes/gitlet/when.ts`
 * through `edgeAt`); an instant a screen formats itself carries none, and
 * passes the type. So a module that asks a code question formats no instant to
 * a string. Mutation: `since` minted inline in Checks with `toISOString()` is
 * named here.
 */
const EDGE_PRODUCERS: readonly string[] = ["lib/range.ts", "routes/gitlet/activity.tsx"];

/** The calls that make a code question: its first page, a later page, a pager over them. */
const asksACodeQuestion = (node: Node): boolean => {
  if (node.type !== "CallExpression") return false;
  const callee = node.callee as Node;
  if (callee.type === "Identifier")
    return callee.name === "useCodeQuery" || callee.name === "usePaged";
  const object = callee.object as Node | undefined;
  return (
    callee.type === "MemberExpression" &&
    object?.type === "Identifier" &&
    object.name === "codeRest"
  );
};

/** An instant written as a string: the ways a `Date` is formatted to one. */
const formatsAnInstant = (node: Node): boolean => {
  if (node.type !== "CallExpression") return false;
  const name = memberName(node.callee as Node);
  return name === "toISOString" || name === "toJSON" || name === "toUTCString";
};

function instantsFormattedBesideACodeQuestion(path: string, text: string, lang: Lang): string[] {
  const line = lineOf(text);
  let asks = false;
  const formats: string[] = [];
  walk(parse(text, lang), (node) => {
    if (asksACodeQuestion(node)) asks = true;
    if (formatsAnInstant(node)) formats.push(`${path}:${line(node.start)}`);
  });
  return asks ? formats : [];
}

test("no module that asks a code question formats an instant itself", () => {
  const offenders = modules()
    .filter(({ path }) => !EDGE_PRODUCERS.includes(path))
    .flatMap(({ path, text, lang }) => instantsFormattedBesideACodeQuestion(path, text, lang));
  expect(
    offenders,
    "an instant a code question is asked at is a ClockEdge (lib/range.ts's edgeAt, routes/gitlet/when.ts, routes/gitlet/activity.tsx), handed to its window",
  ).toEqual([]);
});

test("the edge reading sees each way to ask and to format, and reads the tree", () => {
  const asked = [
    'useCodeQuery("code_log", params);',
    "const a = new Date(0).toISOString();",
    'codeRest.query("code_log", p);',
    "const b = at.toUTCString();",
    "usePaged(first, params, page, pick, id, after);",
    "const c = at.toJSON();",
  ].join("\n");
  expect(instantsFormattedBesideACodeQuestion("x.ts", asked, "ts")).toEqual([
    "x.ts:2",
    "x.ts:4",
    "x.ts:6",
  ]);
  expect(instantsFormattedBesideACodeQuestion("y.ts", "const a = at.toISOString();", "ts")).toEqual(
    [],
  );
  // THE PRODUCERS FORMAT, AND SCREENS ASK: the rule has something to read on both sides.
  const byPath = new Map(modules().map((m) => [m.path, m]));
  for (const path of EDGE_PRODUCERS) {
    const m = byPath.get(path);
    expect(m, path).toBeDefined();
    let formats = false;
    walk(parse(m!.text, m!.lang), (node) => {
      if (formatsAnInstant(node)) formats = true;
    });
    expect(formats, `${path} mints an edge`).toBe(true);
  }
  expect(
    modules().filter(({ text, lang }) => {
      let asks = false;
      walk(parse(text, lang), (node) => {
        if (asksACodeQuestion(node)) asks = true;
      });
      return asks;
    }).length,
  ).toBeGreaterThan(10);
});

/**
 * EVERY DIALOG OPENS THROUGH THE DASHBOARD'S `Modal` (`components/Modal.tsx`).
 *
 * A dialog's head and foot are rows of controls, and the dashboard's `Modal`
 * keeps the place above the foot where a write control there draws what it
 * was refused. A dialog opened on the kit's `Modal` itself has no such place,
 * and the first refusal of a control in its foot breaks the foot: the primary
 * action and the refusal dropped onto lines of their own, Cancel left alone.
 *
 * Mutation: import `Modal` from "@crewlethq/ui" in any screen.
 */
function kitModalImports(path: string, text: string, lang: Lang): string[] {
  const line = lineOf(text);
  const found: string[] = [];
  for (const statement of parse(text, lang).body as Node[]) {
    if (statement.type !== "ImportDeclaration") continue;
    if ((statement.source as Node).value !== "@crewlethq/ui") continue;
    for (const spec of statement.specifiers as Node[]) {
      if (spec.type !== "ImportSpecifier") continue;
      const imported = spec.imported as Node;
      const name = String(imported.type === "Identifier" ? imported.name : imported.value);
      if (name === "Modal" || name === "ConfirmModal") found.push(`${path}:${line(spec.start)}`);
    }
  }
  return found;
}

const MODAL_SOURCE = modules().find(({ path }) => path === "components/Modal.tsx")?.text ?? "";

test("every dialog opens through the dashboard's Modal, never the kit's", () => {
  const offenders = modules()
    .filter(({ path }) => path !== "components/Modal.tsx")
    .flatMap(({ path, text, lang }) => kitModalImports(path, text, lang));
  expect(
    offenders,
    'import Modal from "~/components/Modal.tsx": it keeps the place where a write control in the dialog\'s foot draws its refusal',
  ).toEqual([]);
  // AND THE RULE READS THE TREE: the dashboard's Modal itself opens the kit's two.
  expect(kitModalImports("components/Modal.tsx", MODAL_SOURCE, "tsx")).toHaveLength(2);
});

/** A run of JSX text as React renders it: each line trimmed where it meets a break. */
function jsxText(raw: string): string {
  const lines = raw.split(/\r\n|\n|\r/);
  return lines
    .map((line, i) => {
      let t = line.replace(/\t/g, " ");
      if (i > 0) t = t.replace(/^ +/, "");
      if (i < lines.length - 1) t = t.replace(/ +$/, "");
      return t;
    })
    .filter((t) => t !== "")
    .join(" ");
}

/**
 * Every code chip in a sentence whose punctuation is written beside it as
 * text, with what the kit peels off either side (`peelPunctuation`).
 */
function loosePunctuation(path: string, text: string, lang: Lang): string[] {
  const line = lineOf(text);
  const found: string[] = [];
  walk(parse(text, lang), (node) => {
    if (node.type !== "JSXElement" && node.type !== "JSXFragment") return;
    const kids = node.children as Node[];
    kids.forEach((kid, i) => {
      if (kid.type !== "JSXElement") return;
      const name = (kid.openingElement as Node).name as Node;
      if (name.type !== "JSXIdentifier" || name.name !== "InlineCode") return;
      const side = (at: Node | undefined) =>
        at?.type === "JSXText" ? jsxText(text.slice(at.start, at.end)) : "";
      const { open, close } = peelPunctuation(side(kids[i - 1]), side(kids[i + 1]));
      if (open || close) found.push(`${path}:${line(kid.start)} ${open}…${close}`);
    });
  });
  return found;
}

/*
 * A CODE CHIP TAKES THE PUNCTUATION AROUND IT AS `open` AND `close`, the kit's
 * own props: its ground then gives up its inset on that side and the marks stay
 * on its line. Written as the text beside it ("<InlineCode>…</InlineCode>."),
 * the chip's inset read as a space before the full stop ("crewlet secrets set
 * .") and a line could break between the two. `marked()` peels a sentence's
 * marks for its chips at run time; this holds the written ones to the same
 * rule, read with the same function.
 *
 * Mutation: write `<InlineCode>x</InlineCode>.` in any screen.
 */
test("a code chip in a sentence takes the punctuation around it as open and close", () => {
  const offenders = modules()
    .filter(({ path, lang }) => lang === "tsx" && !/\.test\./.test(path))
    .flatMap(({ path, text, lang }) => loosePunctuation(path, text, lang));
  expect(offenders, 'pass it as <InlineCode open="(" close=").">').toEqual([]);
});

test("the punctuation reading sees text on either side, across a line break, and no apostrophe", () => {
  const read = (jsx: string) => loosePunctuation("x.tsx", `const x = <p>${jsx}</p>;`, "tsx");
  expect(read("Run <InlineCode>a</InlineCode>.")).toHaveLength(1);
  expect(read("Run (\n  <InlineCode>a</InlineCode>\n  ) now")).toHaveLength(1);
  expect(read("Run <InlineCode>a</InlineCode>\n  , then b")).toHaveLength(1);
  expect(read("Run <InlineCode>a</InlineCode>'s owner")).toEqual([]);
  expect(read('Run <InlineCode close=".">a</InlineCode> Then b')).toEqual([]);
  expect(read("Run <InlineCode>a</InlineCode> . b")).toEqual([]);
});

/*
 * A CONFIRMATION SAYS ITS CONSEQUENCES AND CHANGES WITH THE KIT: `ConsequenceList` and `ChangeGroups`, or
 * `ConfirmModal`'s `consequences` and `changes` (the kit README's "Confirmation dialogs"). Mutation: a
 * `<Checkbox tone="danger">` or a "was → now" string in any module that opens a dialog.
 */
const DIALOG_PATTERN =
  'use ConfirmModal consequences/changes, or ConsequenceList and ChangeGroups inside a Modal: see "Confirmation dialogs" in @crewlethq/ui\'s README';

/** Dialogs another change is moving onto the pattern now; each leaves this list with its conversion. */
const CONVERTING: Record<string, string> = {
  "routes/settings/mcp-tools/flows/DriftDialog.tsx": "owned by another change",
};

/** A consequence checkbox (danger, framed or an "I ..." acknowledgement) or "was → now" text in a dialog module. */
function handBuiltConfirmations(path: string, text: string, lang: Lang): string[] {
  const tree = parse(text, lang);
  const opensADialog = (tree.body as Node[]).some(
    (s) =>
      s.type === "ImportDeclaration" &&
      (s.source as Node).value === "~/components/Modal.tsx" &&
      (s.specifiers as Node[]).some((spec) => {
        const imported = spec.imported as Node | undefined;
        return imported?.type === "Identifier" && /^(Confirm)?Modal$/.test(String(imported.name));
      }),
  );
  if (!opensADialog) return [];
  const line = lineOf(text);
  const found: string[] = [];
  const arrow = /\S\s*→\s*\S/;
  walk(tree, (node) => {
    if (node.type === "JSXOpeningElement") {
      const name = node.name as Node;
      if (name.type !== "JSXIdentifier" || name.name !== "Checkbox") return;
      const consequence = (node.attributes as Node[]).some((a) => {
        if (a.type !== "JSXAttribute") return false;
        const prop = String((a.name as Node).name);
        const value = stringValue(a.value as Node);
        return (
          prop === "framed" ||
          (prop === "tone" && value === "danger") ||
          // AN ACKNOWLEDGEMENT is a consequence too: "I understand ...", "I compared ...".
          (prop === "label" && /^I\s/.test(value ?? ""))
        );
      });
      if (consequence) found.push(`${path}:${line(node.start)} consequence checkbox`);
      return;
    }
    const words =
      node.type === "JSXText"
        ? text.slice(node.start, node.end)
        : node.type === "TemplateLiteral"
          ? // Each interpolation stands for a value, so "${b} → ${c}" reads as "• → •".
            (node.quasis as Node[])
              .map((q) => String((q.value as { cooked?: string }).cooked ?? ""))
              .join("•")
          : node.type === "Literal" || node.type === "StringLiteral"
            ? typeof node.value === "string"
              ? node.value
              : ""
            : "";
    // A LONE ARROW STRING sits between two values written beside it: `{was}{" → "}{now}`.
    if (
      arrow.test(words) ||
      ((node.type === "Literal" || node.type === "StringLiteral") && words.trim() === "→")
    )
      found.push(`${path}:${line(node.start)} before → after text`);
  });
  return found;
}

test("a dialog says its consequences and changes with the kit's lists, never by hand", () => {
  const offenders = modules()
    .filter(({ path }) => !/\.test\./.test(path) && !(path in CONVERTING))
    .flatMap(({ path, text, lang }) => handBuiltConfirmations(path, text, lang));
  expect(offenders, DIALOG_PATTERN).toEqual([]);
  // A CONVERTED DIALOG LEAVES THE LIST: an entry that no longer offends is stale.
  const byPath = new Map(modules().map((m) => [m.path, m]));
  const stale = Object.keys(CONVERTING).filter((path) => {
    const m = byPath.get(path);
    return !m || handBuiltConfirmations(path, m.text, m.lang).length === 0;
  });
  expect(stale, "remove these from CONVERTING: they follow the pattern now").toEqual([]);
});

test("the confirmation reading sees each hand-built shape, and only in a module that opens a dialog", () => {
  const dialog = (body: string) =>
    handBuiltConfirmations(
      "x.tsx",
      `import { Modal } from "~/components/Modal.tsx";\nconst x = ${body};`,
      "tsx",
    );
  expect(dialog(`<Checkbox tone="danger" label="Remove it" />`)).toHaveLength(1);
  expect(dialog(`<Checkbox framed label="I understand" />`)).toHaveLength(1);
  expect(dialog(`<Checkbox label="I compared each fingerprint" />`)).toHaveLength(1);
  expect(dialog(`<Checkbox label="Notify me" />`)).toEqual([]);
  expect(dialog("`${a}: ${b} → ${c}`")).toHaveLength(1);
  expect(dialog(`"default → haiku"`)).toHaveLength(1);
  expect(dialog(`<dd>{was}{" → "}{now}</dd>`)).toHaveLength(1);
  expect(dialog(`<p>Open the change →</p>`)).toEqual([]);
  expect(
    handBuiltConfirmations("x.tsx", `const x = <Checkbox tone="danger" label="a" />;`, "tsx"),
  ).toEqual([]);
});

/*
 * WHAT A DIALOG'S BUTTON CAME TO STANDS ON ITS FOOT, as `Modal`'s and `ConfirmModal`'s `outcome`: a body
 * scrolls, and nobody looks at its end for the reason that nothing was saved. Read are a question's
 * `message` and what the file draws between its dialogs' tags, its own components followed: an element
 * named or classed for a refusal or an outcome, an alert, a danger callout, and an answer's words drawn
 * bare. Mutation: a `<Refused>` or a `<Callout variant="danger">` between a dialog's tags.
 */

/** The elements that say what a press came to, by name. */
const ANSWERS_A_PRESS = /Refus|Outcome|WriteStatus$|^StartNote$/;

/** An expression that hands on such words: `refusal`, `answer.text`, `outcome.message`. */
const ANSWERED_WORDS = /^[\w.!?]*(refus|outcome|answer)[\w.!?]*$/i;

/**
 * What stands in a dialog's body and answers no press of its foot, by the file and the title or the first
 * 48 characters it opens with, and why it is there.
 */
const NO_ANSWER: Record<string, Record<string, string>> = {
  "components/advisorFix.tsx": {
    "This change can't be made as it is": "found as the dialog opened",
    "This access can't be granted as asked": "found as the dialog opened",
  },
  "components/growth/GrowthDecisionReview.tsx": {
    "{refusal}": "beside its own buttons, which the body holds",
  },
  "components/requestGrant.tsx": {
    "This request can't be granted now": "found as the dialog opened",
    "This agent is not on the integration's Agents tab": "found as the dialog opened",
  },
  "routes/agents/ScheduleControls.tsx": {
    "Couldn’t read this schedule": "found as the dialog opened",
  },
  "routes/agents/seat/mail/EraseDialog.tsx": {
    "<Outcome answer={done} />": "what went, once nothing is left to press",
  },
  "routes/brand/AdoptDialog.tsx": {
    '{missing ? "Draft, not ready to publish" : "This': "why it cannot be published yet",
  },
  "routes/brand/ReviewAdopt.tsx": {
    "{refusalText(read.error)}": "the version could not be read",
  },
  "routes/gitlet/repo/FileWrites.tsx": {
    "The file could not be read at this commit. Close": "found as the dialog opened",
  },
  "routes/org/builder/AddNodeDialog.tsx": {
    '{form.missingParent && "That unit is no longer i': "the draft lost it while this stood open",
  },
  "routes/org/builder/AfterSaveStrip.tsx": {
    "{state.detail}": "the revision could not be read",
  },
  "routes/org/builder/DeleteDialog.tsx": {
    "{!preview.ok && preview.message}": "nothing can be deleted while the chart stands as it does",
    "{`${subject} names ${who}, and no other ${HELD_W":
      "one of the choices, with nothing to choose",
  },
  "routes/org/builder/ReviewSaveDialog.tsx": {
    '{ status === "problems" && problemCount > 0 ? `T': "what the check of the draft found",
  },
  "routes/settings/GateDialog.tsx": {
    "<GateOutcome result={gesture.answer} evict={evic": "each log's answer, in place of the form",
  },
  "routes/settings/NodeSettingsReview.tsx": {
    "<OrderRefusal refused={why} />": "the changes could not be looked at",
  },
  "routes/settings/RemoveSecretDialog.tsx": {
    '<span className="col" style={{ gap: 4 }}> <span>': "all its dialog holds, once it is removed",
  },
  "routes/settings/SettingSheet.tsx": {
    "{words.unopened}": "found as the sheet opened",
  },
  "routes/settings/mcp-tools/flows/RemoveDialog.tsx": {
    "The removal could not be checked": "found as the dialog opened",
  },
  "routes/settings/mcp-tools/flows/TestDialog.tsx": {
    "No node answered the test": "the test's own result",
    "{words.title}": "the test's own result",
    "The test did not run": "the test's own result",
  },
  "routes/settings/models/flows/DeviceDialog.tsx": {
    "The sign-in could not start": "where the sign-in stands",
    "{DEVICE[session.status].label}": "where the sign-in stands",
    "This sign-in can no longer be followed": "where the sign-in stands",
  },
  "routes/settings/models/flows/RemoveDialog.tsx": {
    "The removal could not be prepared": "found as the dialog opened",
  },
  "routes/settings/models/flows/TestDialog.tsx": {
    "The test could not run": "the test's own result",
    '{ reading.answer.ok ? "Every check passed" : hea': "the test's own result",
  },
  "routes/signin/SecondFactor.tsx": {
    "{unread} Nothing was set up.": "the key could not be read, with its own way to try again",
    "{refusal} Couldn’t create recovery codes.": "in place of the codes",
  },
  "routes/worklet/NewProject.tsx": {
    '{access.block === "no_grant" && <KeyGlyph size="': "why the reader may not add one",
    "Couldn’t load the org. Close this and try again.": "found as the dialog opened",
  },
};

/** What `m`'s dialogs say in their bodies or their question that a press was answered with, by offset. */
function saidInTheBody(m: Module): Map<number, string> {
  const found = new Map<number, string>();
  if (!/<(Confirm)?Modal\b/.test(m.text)) return found;
  const own = declarations(m).declared;
  const written = (from: Node, to = from) =>
    m.text.slice(from.start, to.end).replace(/\s+/g, " ").trim();
  const tag = (element: Node) => String(((element.openingElement as Node).name as Node).name ?? "");
  const isDialog = (node: Node) =>
    node.type === "JSXElement" && /^(Confirm)?Modal$/.test(tag(node));
  const given = (element: Node, name: RegExp) =>
    ((element.openingElement as Node).attributes as Node[]).find(
      (a) => a.type === "JSXAttribute" && name.test(String((a.name as Node).name)),
    )?.value as Node | undefined;
  const says = (element: Node, name: RegExp, what: RegExp) => {
    const value = given(element, name);
    return value !== undefined && what.test(written(value));
  };
  const answers = (element: Node) =>
    ANSWERS_A_PRESS.test(tag(element)) ||
    says(element, /^(role|live|aria-live)$/, /\b(alert|assertive)\b/) ||
    says(element, /^className$/, /refus/i) ||
    (tag(element) === "Callout" && says(element, /^variant$/, /danger/));
  const opensWith = (element: Node) => {
    const title = given(element, /^title$/);
    const held = (element.children as Node[]).filter((child) => written(child) !== "");
    const from = title ?? held[0] ?? element;
    return stringValue(from) ?? written(from, title ?? held.at(-1) ?? element).slice(0, 48);
  };
  const read = (root: Node, drawn: readonly string[]): void =>
    walk(root, (node, parent) => {
      if (isDialog(node)) return false;
      if (node.type === "JSXExpressionContainer" && parent?.type !== "JSXAttribute") {
        if (ANSWERED_WORDS.test(written(node.expression as Node)))
          found.set(node.start, written(node));
      }
      if (node.type !== "JSXElement") return;
      if (answers(node)) {
        found.set(node.start, opensWith(node));
        return false;
      }
      if (drawn.includes(tag(node))) return;
      for (const code of own.get(tag(node))?.nodes ?? []) read(code, [...drawn, tag(node)]);
    });
  walk(parse(m.text, m.lang), (dialog) => {
    if (!isDialog(dialog)) return;
    for (const child of dialog.children as Node[]) read(child, []);
    const message = given(dialog, /^message$/);
    if (message)
      walk(message, (node, parent) => {
        // What a call is handed is not what it says.
        if (parent?.type === "CallExpression" || !/^(Identifier|Member)/.test(node.type)) return;
        if (ANSWERED_WORDS.test(written(node))) found.set(message.start, written(message));
      });
  });
  return found;
}

test("what a dialog's button came to is said on its foot, never in its body", () => {
  const offenders: string[] = [];
  const excused = new Set<string>();
  for (const m of modules()) {
    const line = lineOf(m.text);
    for (const [at, words] of saidInTheBody(m)) {
      const one = `${m.path} ${words}`;
      // ONE ENTRY EXCUSES ONE PLACE: another dialog of its file may say the same of its press.
      if (NO_ANSWER[m.path]?.[words] && !excused.has(one)) excused.add(one);
      else offenders.push(`${m.path}:${line(at)} ${words}`);
    }
  }
  expect(offenders, "hand it to the dialog as its `outcome`").toEqual([]);
  // AN ENTRY WITH NOTHING LEFT TO EXCUSE would excuse the next one.
  const stale = Object.entries(NO_ANSWER)
    .flatMap(([path, said]) => Object.keys(said).map((words) => `${path} ${words}`))
    .filter((one) => !excused.has(one));
  expect(stale, "remove these from NO_ANSWER").toEqual([]);
});

test("the reading of a dialog's body sees each way a press is answered, and only there", () => {
  const read = (jsx: string, around = "") => [
    ...saidInTheBody({
      path: "x.tsx",
      text: `${around}\nexport const X = () => ${jsx};`,
      lang: "tsx",
    }).values(),
  ];
  expect(read(`<Modal><RefusalNote write={w} /></Modal>`)).toEqual(["<RefusalNote write={w} />"]);
  expect(read(`<Modal>{bad && <OrderRefusal refused={bad} />}</Modal>`)).toHaveLength(1);
  expect(read(`<Modal><KeyedRefused answer={a} /></Modal>`)).toHaveLength(1);
  expect(read(`<ConfirmModal><div><SettingWriteStatus /></div></ConfirmModal>`)).toHaveLength(1);
  expect(read(`<Modal>{bad && <Text role="alert">No</Text>}</Modal>`)).toEqual(["No"]);
  expect(read(`<Modal><p role={bad ? "alert" : undefined}>No</p></Modal>`)).toHaveLength(1);
  expect(read(`<Modal><Callout live="assertive">No</Callout></Modal>`)).toHaveLength(1);
  expect(read(`<Modal><Callout variant="danger" title="Not saved">{e}</Callout></Modal>`)).toEqual([
    "Not saved",
  ]);
  expect(read(`<Modal><p className="artifact-refusal">{e}</p></Modal>`)).toEqual(["{e}"]);
  expect(read(`<Modal>{refusal}</Modal>`)).toEqual(["{refusal}"]);
  expect(read(`<Modal><Callout>{outcome.message} Try again.</Callout></Modal>`)).toHaveLength(1);
  expect(read(`<ConfirmModal message={g.answer ? g.answer.text : "Sure?"} />`)).toHaveLength(1);
  expect(read(`<Modal><Body /></Modal>`, `const Body = () => <Refused>{e}</Refused>;`)).toEqual([
    "{e}",
  ]);
  expect(read(`<Modal outcome={<RefusalNote write={w} />}><p>Ask</p></Modal>`)).toEqual([]);
  expect(read(`<ConfirmModal message={asked(answer)} />`)).toEqual([]);
  expect(read(`<Modal><Grid refusal={read.refusal} loading={false} /></Modal>`)).toEqual([]);
  expect(read(`<Modal><p role="status">Reading</p></Modal>`)).toEqual([]);
  expect(read(`<Modal><ReadOnlyNote reason={held} /></Modal>`)).toEqual([]);
  expect(read(`<div role="alert"><RefusalNote write={w} /></div>`)).toEqual([]);
});

/**
 * A PUSH ASKS ITS READING AGAIN AS A MOVE (`useQuery`'s `moved`), never
 * through `refetch`, which gives up the read out: while pushes came faster
 * than a read's round trip, no answer landed at all. Read here are the tasks
 * the hooks that run on a push are handed (`useCoalesced`, `useChatFrames`)
 * and an artifact room's `onChanged` hint: none may hand on or call a
 * `refetch`. A paged reading's first page is its question's own to move; the
 * pager's `refresh` asks it through `refetch` (`lib/usePaged.ts`).
 */
const PUSH_TASKS: Record<string, { argument: number; option?: string }> = {
  useCoalesced: { argument: 1 },
  useChatFrames: { argument: 1 },
  useArtifactRoom: { argument: 2, option: "onChanged" },
};

function refetchesOnPush(path: string, text: string, lang: Lang): string[] {
  const found: string[] = [];
  const line = lineOf(text);
  walk(parse(text, lang), (node) => {
    if (node.type !== "CallExpression") return;
    const callee = node.callee as Node;
    const name = callee.type === "Identifier" ? String(callee.name) : memberName(callee);
    const rule = name === null ? undefined : PUSH_TASKS[name];
    let task = rule && (node.arguments as Node[])[rule.argument];
    if (task && rule?.option) {
      const held = task.type === "ObjectExpression" ? (task.properties as Node[]) : [];
      const keyOf = (key: Node) =>
        key.type === "Identifier" ? String(key.name) : stringValue(key);
      task = held.find((p) => p.type === "Property" && keyOf(p.key as Node) === rule.option)
        ?.value as Node | undefined;
    }
    if (!task) return;
    walk(task, (inner, holder, key) => {
      const member = memberName(inner) === "refetch";
      const bare =
        inner.type === "Identifier" &&
        inner.name === "refetch" &&
        !(holder?.type === "MemberExpression" && key === "property");
      if (member || bare) found.push(`${path}:${line(inner.start)} ${name}`);
      return !member;
    });
  });
  return found;
}

test("a push asks its reading again as a move, never through refetch", () => {
  const offenders = modules().flatMap(({ path, text, lang }) => refetchesOnPush(path, text, lang));
  expect(offenders).toEqual([]);
});

test("the push reading sees a refetch handed on or called, and a move or a press is none", () => {
  const read = (body: string) => refetchesOnPush("x.tsx", body, "tsx");
  expect(read("useCoalesced(activity, feed.refetch);")).toHaveLength(1);
  expect(read("useCoalesced(activity, refetch, window);")).toHaveLength(1);
  expect(read("useChatFrames(room, () => detail.refetch());")).toHaveLength(1);
  expect(
    read("useArtifactRoom(id, live, { onChanged: () => { detail.refetch(); } });"),
  ).toHaveLength(1);
  expect(read("useCoalesced(activity, feed.moved);")).toEqual([]);
  expect(read("useChatFrames(room, () => detail.moved());")).toEqual([]);
  expect(read("useArtifactRoom(id, live, { onData: () => store.refetch() });")).toEqual([]);
  expect(read("<Button onClick={() => detail.refetch()} />")).toEqual([]);
});
