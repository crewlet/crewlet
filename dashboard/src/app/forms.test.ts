// @vitest-environment node

/**
 * NO FORM IS DRAWN INSIDE ANOTHER, a dialog's among them.
 *
 * A dialog stands in a portal, so its form is nowhere near the page's in the
 * document. React hands an event up the tree that DREW it all the same: a
 * confirmation drawn inside a form gave its own submit to that form too, and
 * "Leave" in "Leave without saving?" saved what was typed.
 *
 * Read as syntax trees, through the components and the pieces of markup of
 * this tree that a form's own markup names, since the question is as often one
 * component down. What it can't see is markup handed in by a caller.
 */

import { expect, test } from "vitest";
import {
  type Module,
  type Node,
  lineOf,
  modules,
  parse,
  resolveSource,
  spelled,
  stringValue,
  walk,
} from "~/test/source.ts";

/** The kit's dialog that is always a form. */
const CONFIRMS = new Set(["ConfirmModal", "KitConfirmModal"]);
/** The kit's dialogs that are one where they are handed a submit. */
const DIALOGS = new Set(["Modal", "KitModal"]);

const nameOf = (element: Node): string => {
  const name = (element.openingElement as Node).name as Node;
  return name.type === "JSXIdentifier" ? String(name.name) : "";
};

const submits = (element: Node): boolean =>
  ((element.openingElement as Node).attributes as Node[]).some(
    (a) => a.type === "JSXAttribute" && (a.name as Node).name === "onSubmit",
  );

/** Whether an element is a form in the page: a form, or a dialog that is one. */
const isForm = (element: Node): boolean => {
  const name = nameOf(element);
  return name === "form" || CONFIRMS.has(name) || (DIALOGS.has(name) && submits(element));
};

/** What a module declares by name, at any depth, that holds markup; and where each import comes from. */
interface Names {
  drawn: Map<string, Node[]>;
  from: Map<string, { path: string; name: string }>;
}

function namesOf(m: Module): Names {
  const drawn: Names["drawn"] = new Map();
  const from: Names["from"] = new Map();
  const add = (id: Node | null | undefined, body: Node | null | undefined) => {
    if (id?.type !== "Identifier" || !body) return;
    drawn.set(String(id.name), [...(drawn.get(String(id.name)) ?? []), body]);
  };
  walk(parse(m.text, m.lang), (node) => {
    if (node.type === "FunctionDeclaration") add(node.id as Node, node.body as Node);
    if (node.type === "VariableDeclarator") add(node.id as Node, node.init as Node);
    if (node.type !== "ImportDeclaration" || node.importKind === "type") return;
    const path = resolveSource(m.path, stringValue(node.source as Node) ?? "");
    if (path === null) return;
    for (const s of node.specifiers as Node[]) {
      if (s.type !== "ImportSpecifier") continue;
      from.set(String((s.local as Node).name), { path, name: spelled(s.imported as Node) });
    }
  });
  return { drawn, from };
}

/** Every form drawn inside another, as `path:line`, each with the chain of names that leads to it. */
function nested(tree: readonly Module[]): string[] {
  const names = new Map(tree.map((m) => [m.path, namesOf(m)]));
  const known = new Map<string, string | null>();

  /** The way to a form from what `name` stands for in the module at `path`. */
  const named = (path: string, name: string): string | null => {
    const key = `${path} ${name}`;
    const held = known.get(key);
    if (held !== undefined) return held;
    known.set(key, null);
    const own = names.get(path);
    const bodies = own?.drawn.get(name);
    const there = own?.from.get(name);
    let way: string | null = null;
    if (bodies) {
      for (const body of bodies) way ??= within(path, body);
      if (way !== null) way = `${name} > ${way}`;
    } else if (there) {
      way = named(there.path, there.name);
    }
    known.set(key, way);
    return way;
  };

  /** The way to the first form at or under `root`. */
  const within = (path: string, root: Node): string | null => {
    let way: string | null = null;
    walk(root, (node, parent, field) => {
      if (way !== null) return false;
      // A handler is called, never drawn: `onGesture={gesture.open}`.
      if (node.type === "JSXAttribute" && /^on[A-Z]/.test(String((node.name as Node).name)))
        return false;
      if (node.type === "JSXElement") {
        if (isForm(node)) way = nameOf(node);
        else if (/^[A-Z]/.test(nameOf(node))) way = named(path, nameOf(node));
      } else if (
        // Markup kept in a name: `{form}`, `{open && question}`, `{question()}`, and what a hook
        // hands back, `{gesture.dialog}`.
        node.type === "Identifier" &&
        (parent?.type === "JSXExpressionContainer" ||
          parent?.type === "LogicalExpression" ||
          (parent?.type === "MemberExpression" && field === "object") ||
          parent?.type === "ConditionalExpression" ||
          (parent?.type === "CallExpression" && field === "callee"))
      ) {
        way = named(path, String(node.name));
      }
      return way === null;
    });
    return way;
  };

  const out: string[] = [];
  for (const m of tree) {
    const line = lineOf(m.text);
    walk(parse(m.text, m.lang), (node) => {
      if (node.type !== "JSXElement" || !isForm(node)) return;
      const parts = [
        ...((node.openingElement as Node).attributes as Node[]),
        ...(node.children as Node[]),
      ];
      for (const part of parts) {
        const way = within(m.path, part);
        if (way !== null) out.push(`${m.path}:${line(node.start)} ${nameOf(node)} > ${way}`);
      }
    });
  }
  return out;
}

const file = (path: string, text: string): Module => ({ path, text, lang: "tsx" });

test("no form is drawn inside another, a dialog's among them", () => {
  expect(nested(modules())).toEqual([]);
});

test("the reading sees a form at each remove, and none beside it", () => {
  const ask = file(
    "ask.tsx",
    `export function Ask() { return <ConfirmModal open title="Leave?" />; }`,
  );
  const page = (body: string) =>
    nested([ask, file("page.tsx", `import { Ask } from "./ask.tsx";\n${body}`)]);
  const under = (inner: string, before = "") =>
    page(`function P() { ${before} return <form onSubmit={go}>${inner}</form>; }`);
  expect(under(`<ConfirmModal open />`)).toEqual(["page.tsx:2 form > ConfirmModal"]);
  expect(under(`<div><Ask /></div>`)).toEqual(["page.tsx:2 form > Ask > ConfirmModal"]);
  expect(under(`{open && ask}`, `const ask = <Ask />;`)).toHaveLength(1);
  expect(under(`<Modal onSubmit={go} />`)).toHaveLength(1);
  expect(page(`function P() { return <Modal onSubmit={go} footer={<Ask />} />; }`)).toHaveLength(1);
  // A hook's handler draws nothing, and the same hook's dialog does.
  const hook = `const useAsk = () => ({ open: go, dialog: <Ask /> }); const held = useAsk();`;
  expect(under(`<Row onOpen={held.open} />`, hook)).toEqual([]);
  expect(under(`<Row extra={held.dialog} />`, hook)).toHaveLength(1);
  expect(under(`{held.dialog}`, hook)).toHaveLength(1);
  // A dialog that is no form hands nothing up, and one beside the form is where it belongs.
  expect(under(`<Modal open />`)).toEqual([]);
  expect(page(`function P() { return <><form onSubmit={go} /><Ask /></>; }`)).toEqual([]);
});
