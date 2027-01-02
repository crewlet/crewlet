/**
 * The dashboard's own source, read as a syntax tree: the one walk of its
 * modules that every suite reading them shares.
 *
 * PARSED, NEVER GREPPED. The parser is Vite's own (`parseAst`, the one the
 * bundle is built with), so a gate reads exactly what ships: a comment that
 * explains a rule is free to name what the rule forbids, a string that says
 * `fetch(` is not a call, and prettier breaking a call over four lines changes
 * nothing. A pattern over the text gets all three wrong in one direction or the
 * other, and the wrong direction for a gate is the quiet one.
 *
 * ONE WALK OF `src/`'S MODULES. Fourteen suites carried their own, each
 * deciding for itself what a module is — which extensions, whether a suite is
 * excluded by `.test.` or by `.test.tsx?$` — and reporting paths relative to
 * whichever root it started from. A gate that disagreed about that
 * with its neighbours would certify a different tree while its name claimed
 * the same one. Every suite that reads the tree's code now takes it from
 * `modules()`, and one whose subject is a single directory or extension
 * narrows it by `path` rather than walking again. A STYLESHEET is not a
 * module, and the suites about the sheets list them themselves.
 *
 * Not a suite itself, and never imported by anything that ships: it reads the
 * filesystem, which a browser does not have.
 */

import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, posix, relative } from "node:path";
import { parseAst } from "vite";

/**
 * The source root. `process.cwd()` rather than `import.meta.url`: under the
 * jsdom environment a module's URL is the test server's rather than a file,
 * and Vitest runs from `dashboard/`.
 */
export const SRC = join(process.cwd(), "src");

/** How a module is parsed: TypeScript, TypeScript with JSX, or a declaration file. */
export type Lang = "ts" | "tsx" | "dts";

/** One module of the tree. */
export interface Module {
  /** Relative to `src/`, slash-separated: `protocol/rest.ts`. */
  path: string;
  text: string;
  lang: Lang;
}

let cached: { modules: Module[]; suites: Module[] } | null = null;

/**
 * Whether a file is one Vitest runs rather than one the dashboard is built
 * from: a suite (`.test.`), or a benchmark (`.bench.`), which `vitest bench`
 * runs as `vitest run` runs a suite. A benchmark ships no more than a suite
 * does, so a gate over what ships reads neither, and a gate over the suites
 * reads both: a case in either is the same `test`, though in a benchmark it
 * runs under the bound `bounds.ts` sizes for a bench.
 */
const isSuite = (name: string) => name.includes(".test.") || name.includes(".bench.");

/** The one walk: every `.ts` and `.tsx` file under `src/`, modules and suites apart, each sorted by path. */
function tree(): { modules: Module[]; suites: Module[] } {
  if (cached) return cached;
  const modules: Module[] = [];
  const suites: Module[] = [];
  (function walk(dir: string): void {
    for (const entry of readdirSync(dir)) {
      const full = join(dir, entry);
      if (statSync(full).isDirectory()) {
        walk(full);
        continue;
      }
      if (!/\.tsx?$/.test(entry)) continue;
      const lang: Lang = entry.endsWith(".d.ts") ? "dts" : entry.endsWith(".tsx") ? "tsx" : "ts";
      (isSuite(entry) ? suites : modules).push({
        path: relative(SRC, full).split("\\").join("/"),
        text: readFileSync(full, "utf8"),
        lang,
      });
    }
  })(SRC);
  const byPath = (a: Module, b: Module) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0);
  cached = { modules: modules.sort(byPath), suites: suites.sort(byPath) };
  return cached;
}

/**
 * Every `.ts` and `.tsx` module under `src/` that is not itself a suite, sorted
 * by path.
 *
 * The test kits (`testing.tsx`, the builder's `testkit.tsx`) are in it: they
 * are not suites, and the Go gates that read this tree through
 * `internal/clientsource` read them too. A rule that cannot hold of a test kit
 * says so in its own suite rather than here.
 */
export function modules(): Module[] {
  return tree().modules;
}

/**
 * Every suite under `src/` — a file whose name carries `.test.`, or `.bench.`
 * for a benchmark — sorted by path, from the same walk: what a gate over the
 * suites themselves reads.
 */
export function suites(): Module[] {
  return tree().suites;
}

/** An ESTree node as `parseAst` returns it. */
export interface Node {
  type: string;
  start: number;
  end: number;
  [key: string]: unknown;
}

export function isNode(value: unknown): value is Node {
  return (
    typeof value === "object" &&
    value !== null &&
    typeof (value as { type?: unknown }).type === "string"
  );
}

/**
 * Every `Program` this worker has parsed, by language and text.
 *
 * ONE PARSE OF A MODULE PER SUITE, not one per gate. A suite holding three
 * gates over the tree parsed all of it three times — `parseAst` hands its tree
 * across as JSON, and decoding that is most of what a gate costs — and the
 * gates are CPU-bound work inside the runner's per-test budget, so a gate that
 * re-parsed the tree was a gate that ran out of time on a loaded machine
 * (measured as the CPU each case spent, from before its first `beforeEach` to
 * after its last `afterEach`, over the 411 cases of the 24 suites that parsed
 * at the time, one run each way in a four-core runner slot with nothing else
 * running in it: 41.8 s before, 26.2 s after). The key is the text itself, so
 * a gate parsing its own snippet gets its own tree, and a module that is
 * edited between runs is a new key. No gate writes to a tree it was handed,
 * which is what makes sharing one between the gates of a suite sound.
 */
const parsed: Record<Lang, Map<string, Node>> = { ts: new Map(), tsx: new Map(), dts: new Map() };

/** Parses one module's text into its `Program`, once per worker. */
export function parse(text: string, lang: Lang): Node {
  const known = parsed[lang].get(text);
  if (known) return known;
  const program = parseAst(text, { lang }) as unknown as Node;
  parsed[lang].set(text, program);
  return program;
}

/**
 * A node's direct children with the field each is held under, in source order.
 *
 * SORTED ONLY WHEN THE FIELDS ARE NOT ALREADY IN ORDER. ESTree lists a node's
 * fields in the order their text appears for almost every node, so the
 * children come out in source order as they are read; a node whose fields do
 * not (a template literal lists all its quasis before all its substitutions,
 * which interleave in the text) is sorted, stably, which is exactly what
 * sorting every node did — without paying for the sort on the four hundred
 * thousand nodes a gate over the tree visits.
 */
function fieldsOf(node: Node): { child: Node; key: string }[] {
  const out: { child: Node; key: string }[] = [];
  let ordered = true;
  let last = -Infinity;
  const take = (child: Node, key: string) => {
    if (child.start < last) ordered = false;
    last = child.start;
    out.push({ child, key });
  };
  for (const key in node) {
    if (key === "type" || key === "start" || key === "end") continue;
    const value = node[key];
    if (Array.isArray(value)) {
      for (const item of value) if (isNode(item)) take(item, key);
    } else if (isNode(value)) {
      take(value, key);
    }
  }
  return ordered ? out : out.sort((a, b) => a.child.start - b.child.start);
}

/** A node's direct children, in source order. */
export function childrenOf(node: Node): Node[] {
  return fieldsOf(node).map(({ child }) => child);
}

/**
 * Visits every node under `root`, depth first and in source order, with the
 * node that holds it and the field it is held under — which is what tells the
 * `fetch` in `fetch(url)` from the one in `loader.fetch()`. Returning `false`
 * from `visit` skips that node's children.
 */
export function walk(
  root: Node,
  visit: (node: Node, parent: Node | null, key: string) => boolean | void,
): void {
  const step = (node: Node, parent: Node | null, key: string): void => {
    if (visit(node, parent, key) === false) return;
    for (const { child, key: field } of fieldsOf(node)) step(child, node, field);
  };
  step(root, null, "");
}

/** The name an import or export specifier spells, as an identifier or a string. */
export function spelled(node: Node): string {
  return String(node.type === "Identifier" ? node.name : node.value);
}

/** Maps an offset in `text` to its 1-based line. */
export function lineOf(text: string): (offset: number) => number {
  const starts = [0];
  for (let i = 0; i < text.length; i++) if (text[i] === "\n") starts.push(i + 1);
  return (offset) => {
    let lo = 0;
    let hi = starts.length - 1;
    while (lo < hi) {
      const mid = (lo + hi + 1) >> 1;
      if ((starts[mid] ?? 0) <= offset) lo = mid;
      else hi = mid - 1;
    }
    return lo + 1;
  };
}

/**
 * The value a node holds when it is a CONSTANT string — a string literal, or a
 * template with nothing substituted — and null when it is anything else.
 *
 * Exactly what `internal/clientsource` accepts as a literal, so a rule that
 * holds a call to a constant name here holds it to one the Go gates can read.
 */
export function stringValue(node: Node | undefined): string | null {
  if (!node) return null;
  if (node.type === "Literal") return typeof node.value === "string" ? node.value : null;
  if (node.type === "TemplateLiteral" && (node.expressions as Node[]).length === 0) {
    const value = (node.quasis as Node[])[0]?.value as
      { cooked?: string | null; raw: string } | undefined;
    return value?.cooked ?? value?.raw ?? "";
  }
  return null;
}

/**
 * The name a member expression reads: `b` in `a.b`, and in `a["b"]` too,
 * because a computed key that is a constant string names a property just as
 * surely. Null for anything else.
 */
export function memberName(node: Node): string | null {
  if (node.type !== "MemberExpression") return null;
  const property = node.property as Node;
  if (!node.computed) return property.type === "Identifier" ? String(property.name) : null;
  return stringValue(property);
}

/**
 * Whether an import names a module of this tree rather than a package: a
 * relative path, or the `~` alias for `src/`.
 */
export function isLocalSource(source: string): boolean {
  return source.startsWith("./") || source.startsWith("../") || source.startsWith("~/");
}

/** One piece of text a module ships, and the line it starts on. */
export interface ShippedText {
  text: string;
  line: number;
  /**
   * Whether the text is ALL its expression shows: a string literal, a
   * template with nothing substituted, or a run of JSX text that is its
   * element's only child. A constant part of a template that substitutes
   * something, and a run of JSX text beside an expression, are not whole:
   * each is a piece of a sentence whose other pieces are computed, so a gate
   * that excuses a text by what it is alone (a lone mark) excuses only a
   * whole one.
   */
  whole: boolean;
  /**
   * What the text is for, where its place says so: `page` is JSX text, which a
   * person always reads, `code` is such text in a `<code>`, a name as it is
   * written somewhere, and `class` is a class name, which nobody reads (in a
   * `className`, a prop that ends so, or a call of `cx`).
   */
  place: "page" | "code" | "class" | "other";
}

/** Whether a node is an element that shows a name as it is written. */
function isCode(node: Node | null): boolean {
  const tag = (node?.openingElement as Node | undefined)?.name as Node | undefined;
  return tag?.name === "code" || tag?.name === "InlineCode";
}

/** Whether what stands inside a node is class names. */
function holdsClasses(node: Node): boolean {
  if (node.type === "JSXAttribute")
    return /^(?:class|className|\w+ClassName)$/.test(String((node.name as Node).name));
  return node.type === "CallExpression" && (node.callee as Node).name === "cx";
}

/**
 * Every piece of text a module SHIPS: each string literal, each constant part
 * of a template and each run of JSX text, in source order — and no comment,
 * which is free to say anything.
 *
 * ONE WALK FOR EVERY COPY GATE. Each workspace that holds its sentences to a
 * rule (no em dash, say) reads them through this rather than through a node
 * switch of its own, so two gates cannot disagree about what counts as copy:
 * one that forgot JSX text, or read a template's cooked value where the other
 * read its raw one, would pass a sentence the other refused.
 */
export function shippedText(module: Module): ShippedText[] {
  const line = lineOf(module.text);
  const out: ShippedText[] = [];
  const classes: Node[] = [];
  walk(parse(module.text, module.lang), (node: Node, parent: Node | null) => {
    if (holdsClasses(node)) classes.push(node);
    const text =
      node.type === "Literal"
        ? typeof node.value === "string"
          ? node.value
          : ""
        : node.type === "TemplateElement"
          ? String((node.value as { raw: string }).raw)
          : node.type === "JSXText"
            ? String(node.value)
            : "";
    if (text === "") return;
    const inClasses = classes.some((held) => held.start <= node.start && node.end <= held.end);
    const place =
      node.type === "JSXText" ? (isCode(parent) ? "code" : "page") : inClasses ? "class" : "other";
    out.push({ text, line: line(node.start), whole: isWhole(node, parent), place });
  });
  return out;
}

/**
 * Whether a text node is all its expression shows (`ShippedText.whole`): a
 * template's part only where the template substitutes nothing, and a run of
 * JSX text only where its element has no other child.
 */
function isWhole(node: Node, parent: Node | null): boolean {
  switch (node.type) {
    case "TemplateElement":
      return parent?.type === "TemplateLiteral" && (parent.expressions as Node[]).length === 0;
    case "JSXText":
      return (
        (parent?.type === "JSXElement" || parent?.type === "JSXFragment") &&
        (parent.children as Node[]).length === 1
      );
    default:
      return true;
  }
}

/**
 * The lines where a module's shipped text holds `name` as a whole class token,
 * however it is composed (a literal, a template part, JSX text).
 */
export function classWrites(module: Module, name: string): number[] {
  const token = new RegExp(`(?<![\\w-])${name.replace(/[-]/g, "\\-")}(?![\\w-])`);
  return shippedText(module)
    .filter((piece) => token.test(piece.text))
    .map((piece) => piece.line);
}

/**
 * Where a local import from the module at `from` points, as a path under
 * `src/` (`routes/gitlet/ui.tsx`); null for a package.
 */
export function resolveSource(from: string, source: string): string | null {
  if (source.startsWith("~/")) return posix.normalize(source.slice(2));
  if (!isLocalSource(source)) return null;
  return posix.normalize(posix.join(posix.dirname(from), source));
}

/** One local module an import or re-export declaration brings in, as `staticImports` reads it. */
export interface StaticImport {
  /** What the declaration spells: `./ui.tsx`, `~/lib/words.ts`. */
  source: string;
  /** Where it lands, as a path under `src/` ([resolveSource]). */
  to: string;
  /** Whether it is a re-export, which hands the module on to the importer's own importers. */
  reexport: boolean;
}

/**
 * Each local module `m` imports or re-exports that the BUNDLE KEEPS: every
 * declaration but one written `import type` or `export type`, which is erased.
 * One whose specifiers are all inline `type` is kept, since
 * `verbatimModuleSyntax` (tsconfig.json) leaves it an import of the module. A
 * dynamic `import()` is not among them: it is a chunk of its own.
 *
 * THE ONE READING OF WHAT A MODULE PULLS IN, for every gate that follows the
 * static graph (the entry's in `app/lazy.test.tsx`, Home's widgets' in
 * `routes/home/board/registry.test.ts`), so two gates cannot disagree about it.
 */
export function staticImports(m: Module): StaticImport[] {
  const out: StaticImport[] = [];
  for (const statement of parse(m.text, m.lang).body as Node[]) {
    const reexport =
      statement.type === "ExportNamedDeclaration" || statement.type === "ExportAllDeclaration";
    if (!reexport && statement.type !== "ImportDeclaration") continue;
    if (statement.importKind === "type" || statement.exportKind === "type") continue;
    const source = stringValue(statement.source as Node | undefined);
    const to = source === null ? null : resolveSource(m.path, source);
    if (source !== null && to !== null) out.push({ source, to, reexport });
  }
  return out;
}

/**
 * Every module `start` reaches through [staticImports], each with the module
 * that first imports it (empty for a start): what the bundle puts in front of
 * a reader with `start`, and the chain a failure prints ([importChain]). Given
 * several starts, it is what a chunk loading all of them holds.
 */
export function staticClosure(
  start: string | readonly string[],
  byPath: ReadonlyMap<string, Module>,
): Map<string, string> {
  const starts = typeof start === "string" ? [start] : start;
  const from = new Map<string, string>(starts.map((s) => [s, ""]));
  const queue = [...starts];
  for (let path = queue.shift(); path !== undefined; path = queue.shift()) {
    const m = byPath.get(path);
    if (!m) continue;
    for (const { to } of staticImports(m)) {
      if (from.has(to)) continue;
      from.set(to, path);
      queue.push(to);
    }
  }
  return from;
}

/** How a [staticClosure] reached `path`: `main.tsx > app/App.tsx > path`. */
export function importChain(closure: ReadonlyMap<string, string>, path: string): string {
  const from = closure.get(path);
  return from ? `${importChain(closure, from)} > ${path}` : path;
}

/** A name one module takes from another, as [declarations] reads an import or a re-export. */
export interface Binding {
  /** The module it comes from, as a path under `src/` ([resolveSource]). */
  to: string;
  /** What that module exports it as: a name, `default`, or `*` for its namespace. */
  name: string;
}

/** One top-level declaration a module ships, as [declarations] reads it. */
export interface Declaration {
  /** The code it ships: two names one destructuring declares share a node. */
  nodes: readonly Node[];
  /**
   * Each name its code reads, by name rather than by scope, to the members it
   * reads off that name where that is all it does with it (`Column.Badge`,
   * `<Column.Badge>`, `const { Badge } = Column`), and to null where the name
   * itself is read ([membersRead]): a namespace is taken only as far as its
   * members are read.
   */
  reads: ReadonlyMap<string, ReadonlySet<string> | null>;
  /** Each module an `import()` in its code loads, as a chunk of its own. */
  lazy: readonly string[];
}

/** What a module ships at its top level, and what it takes from other modules and hands on. */
export interface Declared {
  /**
   * Each function, class, enum, `const` and `let`, by the name it declares,
   * and under [LOADED] the statements the module runs as it loads. A type is
   * erased, so it is none of them.
   */
  declared: Map<string, Declaration>;
  /** Each name it exports from its own scope, to the local name behind it: a declaration or an import. */
  exported: Map<string, string>;
  /** Each name an import binds, to what it takes. An import of a type is erased, so it binds none. */
  imports: Map<string, Binding>;
  /** Each name it exports straight from another module: `export { a as b } from`, `export * as b from`. */
  reexported: Map<string, Binding>;
  /** Each module whose named exports it hands on as its own (`export * from`). */
  exportAll: string[];
}

/** Where [declarations] files the statements a module runs as it loads, which ship with any of it. */
export const LOADED = "(loaded)";

/** A value in a type assertion: its `expression` is code, and the rest is erased. */
const ASSERTIONS = [
  "TSAsExpression",
  "TSSatisfiesExpression",
  "TSNonNullExpression",
  "TSTypeAssertion",
  "TSInstantiationExpression",
];

/** TypeScript's syntax that holds code: an assertion, a constructor's parameter property, an enum. */
const CODE_IN_TS = new Set([
  ...ASSERTIONS,
  "TSParameterProperty",
  "TSEnumDeclaration",
  "TSEnumBody",
  "TSEnumMember",
]);

/** Whether a node is a type, which the build erases: any of TypeScript's syntax but [CODE_IN_TS]. */
function isType(node: Node): boolean {
  return node.type.startsWith("TS") && !CODE_IN_TS.has(node.type);
}

/**
 * The members code reads off a name it holds, where that is all it does with
 * it: `Badge` in `Column.Badge`, `<Column.Badge>` and `Column["Badge"]`, and
 * `Badge` and `Row` in `const { Badge, Row: R } = Column`. Null where the name
 * itself is read: passed, spread, destructured with a rest or a computed key.
 */
function membersRead(parent: Node | null, key: string): string[] | null {
  if (!parent) return null;
  if (key === "object") {
    const member =
      parent.type === "JSXMemberExpression"
        ? String((parent.property as Node).name)
        : memberName(parent);
    return member === null ? null : [member];
  }
  const pattern = parent.id as Node | undefined;
  if (key !== "init" || parent.type !== "VariableDeclarator" || pattern?.type !== "ObjectPattern")
    return null;
  const names: string[] = [];
  for (const property of pattern.properties as Node[]) {
    // A rest element takes whatever the others leave, which is the namespace.
    if (property.type !== "Property") return null;
    const named = property.key as Node;
    const name =
      !property.computed && named.type === "Identifier" ? String(named.name) : stringValue(named);
    if (name === null) return null;
    names.push(name);
  }
  return names;
}

/**
 * What the code under `roots` reads and loads ([Declaration]): identifiers and
 * JSX element names, but not a property after a dot, an object's key, a JSX
 * attribute's name or anything a type spells, since none of those reaches a
 * declaration when the code runs.
 */
function readsOf(roots: readonly Node[], from: string): Omit<Declaration, "nodes"> {
  const reads = new Map<string, Set<string> | null>();
  const lazy: string[] = [];
  for (const root of roots) {
    walk(root, (node, parent, key) => {
      if (isType(node)) return false;
      if (node.type === "ImportExpression") {
        const source = stringValue(node.source as Node);
        const to = source === null ? null : resolveSource(from, source);
        if (to !== null) lazy.push(to);
      }
      if (node.type !== "Identifier" && node.type !== "JSXIdentifier") return;
      if (key === "property" && parent && !parent.computed) return;
      if (key === "key" && parent && !parent.computed) return;
      if (parent?.type === "JSXAttribute" || parent?.type === "JSXNamespacedName") return;
      const name = String(node.name);
      const members = membersRead(parent, key);
      const known = reads.get(name);
      if (members === null) reads.set(name, null);
      else if (known === undefined) reads.set(name, new Set(members));
      else for (const member of members) known?.add(member);
    });
  }
  return { reads, lazy };
}

/** The names a binding pattern declares: `a` in `const a`, `a` and `b` in `const { a, b: [b] }`. */
function bound(pattern: Node): string[] {
  switch (pattern.type) {
    case "Identifier":
      return [String(pattern.name)];
    case "ObjectPattern":
      return (pattern.properties as Node[]).flatMap((p) =>
        bound((p.type === "RestElement" ? p.argument : p.value) as Node),
      );
    case "ArrayPattern":
      return (pattern.elements as (Node | null)[]).flatMap((e) => (e ? bound(e) : []));
    case "AssignmentPattern":
      return bound(pattern.left as Node);
    case "RestElement":
      return bound(pattern.argument as Node);
    default:
      return [];
  }
}

/**
 * Each module's [Declared] with the text it was read from, by path, read once
 * per worker as [parse] reads a module. By path, not text alone: an import
 * resolves against the module's own directory.
 */
const declaredOf = new Map<string, { text: string; declared: Declared }>();

/**
 * What `m` ships at its top level and how it names what it takes from other
 * modules and hands on ([Declared]): what [reach] follows and [weight] weighs.
 */
export function declarations(m: Module): Declared {
  const known = declaredOf.get(m.path);
  if (known?.text === m.text) return known.declared;
  const declared = new Map<string, Declaration>();
  const exported = new Map<string, string>();
  const imports = new Map<string, Binding>();
  const reexported = new Map<string, Binding>();
  const exportAll: string[] = [];
  const loaded: Node[] = [];
  const declare = (name: string, node: Node) =>
    declared.set(name, { nodes: [node], ...readsOf([node], m.path) });
  for (const statement of parse(m.text, m.lang).body as Node[]) {
    if (statement.importKind === "type" || statement.exportKind === "type") continue;
    const source = stringValue(statement.source as Node | undefined);
    const to = source === null ? null : resolveSource(m.path, source);
    if (statement.type === "ImportDeclaration") {
      for (const spec of to === null ? [] : (statement.specifiers as Node[])) {
        if (spec.importKind === "type") continue;
        const name =
          spec.type === "ImportDefaultSpecifier"
            ? "default"
            : spec.type === "ImportNamespaceSpecifier"
              ? "*"
              : spelled(spec.imported as Node);
        imports.set(String((spec.local as Node).name), { to: to!, name });
      }
      continue;
    }
    if (statement.type === "ExportAllDeclaration") {
      if (to === null) continue;
      if (statement.exported)
        reexported.set(spelled(statement.exported as Node), { to, name: "*" });
      else exportAll.push(to);
      continue;
    }
    if (statement.type === "ExportNamedDeclaration" && !statement.declaration) {
      for (const spec of statement.specifiers as Node[]) {
        if (spec.exportKind === "type") continue;
        const name = spelled(spec.exported as Node);
        if (source === null) exported.set(name, spelled(spec.local as Node));
        else if (to !== null) reexported.set(name, { to, name: spelled(spec.local as Node) });
      }
      continue;
    }
    const isExport =
      statement.type === "ExportNamedDeclaration" || statement.type === "ExportDefaultDeclaration";
    const node = isExport ? (statement.declaration as Node) : statement;
    if (isType(node) || node.declare) continue;
    const id = node.id as Node | null | undefined;
    if (node.type === "VariableDeclaration") {
      for (const each of node.declarations as Node[]) {
        for (const name of bound(each.id as Node)) {
          declare(name, each);
          if (isExport) exported.set(name, name);
        }
      }
    } else if (id?.type === "Identifier") {
      const name = String(id.name);
      declare(name, node);
      if (isExport) {
        exported.set(statement.type === "ExportDefaultDeclaration" ? "default" : name, name);
      }
    } else if (statement.type === "ExportDefaultDeclaration") {
      declare("default", node);
      exported.set("default", "default");
    } else {
      loaded.push(statement);
    }
  }
  if (loaded.length > 0) declared.set(LOADED, { nodes: loaded, ...readsOf(loaded, m.path) });
  const out = { declared, exported, imports, reexported, exportAll };
  declaredOf.set(m.path, { text: m.text, declared: out });
  return out;
}

/**
 * What a chunk loading `starts` runs of each module, by path: every module the
 * starts import, however deep, runs its load-time code ([LOADED]); each start
 * is drawn whole; and every declaration a reached one reads is reached in
 * turn, by name into the module an import takes it from and on through
 * re-exports, a namespace (`import * as`, `export * as`) only as far as its
 * members are read. With `lazy`, each `import()` a reached declaration makes
 * loads that module too, as the app does when it fetches that chunk.
 *
 * WHAT THE BUNDLE KEEPS OF A MODULE: its other declarations ship only for
 * whoever else reaches them, and not at all where nobody does.
 */
export function reach(
  starts: readonly string[],
  byPath: ReadonlyMap<string, Module>,
  { lazy = false }: { lazy?: boolean } = {},
): Map<string, Set<string>> {
  const out = new Map<string, Set<string>>();
  const asked = new Set<string>();
  const ran = new Set<string>();
  const queue: [Module, Declaration][] = [];
  type Members = ReadonlySet<string> | null;
  // A name of `m`'s own scope: a declaration, or an import handed on.
  const own = (m: Module, name: string, members: Members): void => {
    const { declared, imports } = declarations(m);
    const declaration = declared.get(name);
    if (!declaration) {
      const binding = imports.get(name);
      if (binding) ask(binding.to, binding.name, members);
      return;
    }
    let names = out.get(m.path);
    if (!names) out.set(m.path, (names = new Set()));
    if (names.has(name)) return;
    names.add(name);
    queue.push([m, declaration]);
  };
  // A name `path` exports, `*` for its namespace, read whole or for `members`.
  const ask = (path: string, name: string, members: Members = null): void => {
    const m = byPath.get(path);
    const key = [path, name, ...(members ?? ["*"])].join("\0");
    if (!m || asked.has(key)) return;
    asked.add(key);
    const { exported, reexported, exportAll } = declarations(m);
    if (name === "*") {
      for (const each of members ?? namespaceOf(path)) ask(path, each);
    } else if (exported.has(name)) {
      own(m, exported.get(name)!, members);
    } else if (reexported.has(name)) {
      const binding = reexported.get(name)!;
      ask(binding.to, binding.name, members);
    } else if (name !== "default") {
      for (const to of exportAll) ask(to, name, members);
    }
  };
  // The names `path`'s namespace holds: its own exports and re-exports, and
  // each name an export-all hands on, which is never a default.
  const namespaceOf = (path: string, seen = new Set<string>()): Set<string> => {
    const names = new Set<string>();
    const m = byPath.get(path);
    if (!m || seen.has(path)) return names;
    seen.add(path);
    const { exported, reexported, exportAll } = declarations(m);
    for (const name of [...exported.keys(), ...reexported.keys()]) names.add(name);
    for (const to of exportAll) {
      for (const name of namespaceOf(to, seen)) if (name !== "default") names.add(name);
    }
    return names;
  };
  const load = (start: string): void => {
    const stack = [start];
    for (let path = stack.pop(); path !== undefined; path = stack.pop()) {
      const m = byPath.get(path);
      if (!m || ran.has(path)) continue;
      ran.add(path);
      own(m, LOADED, null);
      for (const { to } of staticImports(m)) stack.push(to);
    }
    ask(start, "*");
  };
  for (const start of starts) load(start);
  for (let next = 0; next < queue.length; next++) {
    const [m, { reads, lazy: chunks }] = queue[next]!;
    for (const [name, members] of reads) own(m, name, members);
    if (lazy) for (const to of chunks) load(to);
  }
  return out;
}

/** The node types whose text is code whatever it holds: a string, a number, a pattern, a template's text, JSX text. */
const TEXT = new Set(["Literal", "TemplateElement", "JSXText"]);

/** A comment, which only text outside [TEXT] can hold. */
const COMMENT = /\/\/[^\n]*|\/\*[\s\S]*?\*\//g;

/**
 * The characters of code under `root`: its text less every type, which the
 * build erases, every comment and all whitespace, so neither a comment nor
 * prettier moves a gate that weighs code. A string, a template's text and JSX
 * text count whole, a `//` in them included; anywhere else `//` and `/*` can
 * only open a comment, since every token that could hold them is one of those.
 */
function codeLength(text: string, root: Node): number {
  let total = 0;
  let at = root.start;
  const code = (end: number) => {
    total += text.slice(at, end).replace(COMMENT, "").replace(/\s/g, "").length;
  };
  walk(root, (node) => {
    const erased = isType(node) || node.type === "JSXEmptyExpression";
    if (!erased && !TEXT.has(node.type)) return;
    if (node.start >= at) {
      code(node.start);
      if (!erased) total += text.slice(node.start, node.end).replace(/\s/g, "").length;
      at = node.end;
    }
    return false;
  });
  code(root.end);
  return total;
}

/** Each declaration node's [codeLength], measured once. */
const lengthOf = new WeakMap<Node, number>();

/**
 * What declarations of `m` weigh: their characters of code ([codeLength]), a
 * node two names share counted once.
 */
export function weight(m: Module, names: Iterable<string>): number {
  const { declared } = declarations(m);
  const nodes = new Set<Node>();
  for (const name of names) for (const node of declared.get(name)?.nodes ?? []) nodes.add(node);
  let total = 0;
  for (const node of nodes) {
    let length = lengthOf.get(node);
    if (length === undefined) lengthOf.set(node, (length = codeLength(m.text, node)));
    total += length;
  }
  return total;
}
