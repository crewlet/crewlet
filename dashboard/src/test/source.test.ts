/**
 * The one walk of the tree every source gate shares, held to what each gate
 * relies on it for.
 *
 * Two promises, each of which a gate depends on without saying so: a module is
 * parsed once however many gates in a suite read it (a gate over the tree is
 * CPU-bound work inside the runner's per-test budget, and one that parsed the
 * tree again ran out of it on a loaded machine), and a node's children come
 * out in SOURCE order whatever order its fields are listed in — the order a
 * gate reports offenders in, and the order `money.test.tsx` assembles a run of
 * text by. And what a chunk keeps of each module ([reach]) and what that
 * weighs ([weight]), which Home's gate (`routes/home/board/registry.test.ts`)
 * turns on: a name read is followed through a namespace's members and every
 * re-export, and a weight is code alone.
 */

import { expect, test } from "vitest";

import {
  LOADED,
  childrenOf,
  modules,
  parse,
  reach,
  suites,
  walk,
  weight,
  type Module,
  type Node,
} from "./source.ts";

test("a module is parsed once however many gates read it", () => {
  const { text, lang } = modules()[0]!;
  expect(parse(text, lang)).toBe(parse(text, lang));
  // The key is the text, so a different text is a different tree, and the same
  // text read as another language is parsed as that language.
  expect(parse(`${text}\n`, lang)).not.toBe(parse(text, lang));
  expect(parse("const a = 1;", "ts")).not.toBe(parse("const a = 1;", "tsx"));
});

// A BENCHMARK IS RUN, NOT SHIPPED: read as a module, `lib/syntax/syntax.bench.ts`
// would be held to every rule over the code a reader's browser runs, and
// left out of the gates over the suites, whose budgets bind its cases too.
test("a benchmark is read with the suites, never as a module that ships", () => {
  const paths = (list: readonly { path: string }[]) => list.map(({ path }) => path);
  expect(paths(suites())).toContain("lib/syntax/syntax.bench.ts");
  expect(paths(modules())).not.toContain("lib/syntax/syntax.bench.ts");
  expect(paths(modules())).toContain("lib/syntax/index.ts");
});

/** A node whose fields are listed in the opposite order to their text. */
function backwards(): Node {
  const node = (type: string, start: number): Node => ({ type, start, end: start + 1 });
  return {
    type: "Outer",
    start: 0,
    end: 30,
    late: node("Late", 20),
    many: [node("Middle", 10), node("Later", 25)],
    early: node("Early", 1),
  };
}

test("a node's children come out in source order whatever order its fields are listed in", () => {
  expect(childrenOf(backwards()).map((child) => child.type)).toEqual([
    "Early",
    "Middle",
    "Late",
    "Later",
  ]);
  // And with the field each is held under, which is what tells a callee from an
  // argument: the walk hands both on in the same order.
  const visited: string[] = [];
  walk(backwards(), (child, _parent, key) => void visited.push(`${key}:${child.type}`));
  expect(visited).toEqual([":Outer", "early:Early", "many:Middle", "late:Late", "many:Later"]);
});

test("a node whose fields are already in order keeps that order", () => {
  const program = parse("const first = 1;\nfunction second(a: number) { return a; }\n", "ts");
  const kinds = childrenOf(program).map((child) => child.type);
  expect(kinds).toEqual(["VariableDeclaration", "FunctionDeclaration"]);
});

/** A tree of probe modules, by the name each is written under in `probe/`. */
function probes(files: Record<string, string>): Map<string, Module> {
  return new Map(
    Object.entries(files).map(([name, text]) => {
      const path = `probe/${name}`;
      return [path, { path, text, lang: name.endsWith(".tsx") ? "tsx" : "ts" }];
    }),
  );
}

/** What [reach] keeps of each probe from `home.tsx`, by name, sorted, its load-time code aside. */
function reached(files: Record<string, string>, lazy = false): Record<string, string[]> {
  const out: Record<string, string[]> = {};
  for (const [path, names] of reach(["probe/home.tsx"], probes(files), { lazy })) {
    const own = [...names].filter((name) => name !== LOADED).sort();
    if (own.length > 0) out[path.slice("probe/".length)] = own;
  }
  return out;
}

/** Two components, a constant and the helpers each component calls. */
const LIB = `
export function Badge() { return <b>{mark()}</b>; }
export function Column() { return <div>{rows()}</div>; }
export const POLL_MS = 5_000;
function mark() { return "*"; }
function rows() { return []; }
`;

// A NAMESPACE IS ITS MEMBERS: the bundle keeps of `import * as Lib` what is read
// off it, so a gate counting the whole module as taken passed every carrier.
// Mutation: take a namespace whole however it is read.
test("a namespace is reached as far as its members are read, and whole where it is read itself", () => {
  expect(
    reached({
      "lib.tsx": LIB,
      "home.tsx":
        'import * as Lib from "./lib.tsx";\nexport function Home() { return <Lib.Badge />; }\n',
    }),
  ).toEqual({ "home.tsx": ["Home"], "lib.tsx": ["Badge", "mark"] });
  expect(
    reached({
      "lib.tsx": LIB,
      "home.tsx":
        'import * as Lib from "./lib.tsx";\nexport const poll = Lib["POLL_MS"];\n' +
        "export function Home() { const { Badge } = Lib; return <Badge />; }\n",
    }),
  ).toEqual({ "home.tsx": ["Home", "poll"], "lib.tsx": ["Badge", "POLL_MS", "mark"] });
  expect(
    reached({
      "lib.tsx": LIB,
      "home.tsx":
        'import * as Lib from "./lib.tsx";\nexport function Home() { return show(Lib); }\n' +
        "function show(what: unknown) { return what; }\n",
    }),
  ).toEqual({
    "home.tsx": ["Home", "show"],
    "lib.tsx": ["Badge", "Column", "POLL_MS", "mark", "rows"],
  });
});

// A RE-EXPORT HANDS ON THE NAMES ASKED OF IT, so a barrel between Home and a
// screen's module hides nothing. Mutation: take an export-all's whole module,
// or hand a default through one, asked for by name or with a whole namespace.
test("a re-export hands on only what is asked of it, and an export-all never a default", () => {
  const barrel = {
    "lib.tsx": `${LIB}export default function Card() { return null; }\n`,
    "parts.ts":
      'export * from "./lib.tsx";\nexport { Column as Row } from "./lib.tsx";\n' +
      'export * as lib from "./lib.tsx";\n',
  };
  expect(
    reached({
      ...barrel,
      "home.tsx":
        'import { Badge, Row } from "./parts.ts";\nexport function Home() { return [Badge, Row]; }\n',
    }),
  ).toEqual({ "home.tsx": ["Home"], "lib.tsx": ["Badge", "Column", "mark", "rows"] });
  expect(
    reached({
      ...barrel,
      "home.tsx":
        'import { lib } from "./parts.ts";\nexport function Home() { return <lib.Badge />; }\n',
    }),
  ).toEqual({ "home.tsx": ["Home"], "lib.tsx": ["Badge", "mark"] });
  expect(
    reached({
      ...barrel,
      "home.tsx": 'import Card from "./parts.ts";\nexport function Home() { return Card; }\n',
    }),
  ).toEqual({ "home.tsx": ["Home"] });
  expect(
    reached({
      "lib.tsx": barrel["lib.tsx"],
      "parts.ts": 'export * from "./lib.tsx";\n',
      "home.tsx":
        'import * as parts from "./parts.ts";\nexport function Home() { return parts; }\n',
    }),
  ).toEqual({
    "home.tsx": ["Home"],
    "lib.tsx": ["Badge", "Column", "POLL_MS", "mark", "rows"],
  });
});

// WHAT A DECLARATION READS SHIPS WITH IT, and nothing else of its module but
// what the module runs as it loads. Mutation: drop a module's load-time code,
// or load a module only a type is imported from.
test("a reached declaration reaches what it reads, and an imported module's load-time code runs", () => {
  expect(
    reached({
      "lib.tsx": `${LIB}register();\nfunction register() { return 1; }\n`,
      "side.ts": "announce();\nfunction announce() { return 2; }\nexport type Mark = string;\n",
      "home.tsx":
        'import { Badge } from "./lib.tsx";\nimport type { Mark } from "./side.ts";\n' +
        "export function Home(): Mark { return Badge(); }\n",
    }),
  ).toEqual({ "home.tsx": ["Home"], "lib.tsx": ["Badge", "mark", "register"] });
});

// AN `import()` IS A CHUNK OF ITS OWN: what one chunk runs leaves it out, and
// what the app keeps takes it in. Mutation: follow it without `lazy`.
test("an import() is followed for what the app keeps, and not for what one chunk runs", () => {
  const files = {
    "screen.tsx": "export function Screen() { return null; }\n",
    "home.tsx": 'export function Home() { return import("./screen.tsx"); }\n',
  };
  expect(reached(files)).toEqual({ "home.tsx": ["Home"] });
  expect(reached(files, true)).toEqual({ "home.tsx": ["Home"], "screen.tsx": ["Screen"] });
});

// A WEIGHT IS CODE: a comment, a type or prettier's layout moves no gate that
// weighs, and padding cannot buy a carrier room. Mutation: weigh a
// declaration's whole text.
test("a declaration weighs its code alone, and a string, a pattern or JSX text whole", () => {
  const weighed = (text: string) => weight({ path: "probe/weighed.tsx", text, lang: "tsx" }, ["A"]);
  const bare = 'function A(x){return <p title="a // b">{x}/* text */{/^\\/\\//.source}</p>;}';
  const laidOut = `/** A doc comment above it weighs nothing. */
function A(x: number): JSX.Element {
  // Nor does one inside it, a type, or the layout prettier gives it.
  return (
    <p title="a // b">{x}/* text */{/^\\/\\//.source}</p> /* after */
  );
}`;
  expect(weighed(laidOut)).toBe(weighed(bare) + "()".length);
  expect(weighed(bare)).toBe(bare.replace(/\s/g, "").length);
});
