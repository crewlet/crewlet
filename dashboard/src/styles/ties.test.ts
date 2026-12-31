// @vitest-environment node
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { expect, test } from "vitest";

import { sheetRules, splitSelectors, type SheetRule } from "../test/sheets.ts";
import {
  childrenOf,
  lineOf,
  modules,
  parse,
  SRC,
  stringValue,
  walk,
  type Node,
} from "../test/source.ts";

/**
 * A SCREEN'S OWN RULE LOSES EVERY TIE WITH THE APP'S. A built page links the
 * app's sheet at the end of the body, after each screen's (`vite.config.ts`'s
 * `appSheetsToBodyEnd`), so a class of `access.css` written beside `.t-caption`
 * never has a colour of its own, and neither sheet shows it. A screen's class
 * says all it needs, and stands beside no app class that says otherwise.
 *
 * It reads the classes one `className` writes together. A class handed on in a
 * variable, and those a kit component draws, are the layout suites' to see.
 */

/** The classes an expression can write, and the pairs it can write at once. */
interface Written {
  classes: string[];
  pairs: [string, string][];
}

const either = (parts: Written[]): Written => ({
  classes: parts.flatMap((p) => p.classes),
  pairs: parts.flatMap((p) => p.pairs),
});

function atOnce(parts: Written[]): Written {
  const all = either(parts);
  parts.forEach((a, i) => {
    for (const b of parts.slice(i + 1))
      for (const x of a.classes) for (const y of b.classes) all.pairs.push([x, y]);
  });
  return all;
}

const words = (text: string): Written =>
  atOnce(
    text
      .split(/\s+/)
      .filter(Boolean)
      .map((name) => ({ classes: [name], pairs: [] })),
  );

function written(node: Node): Written {
  const text = stringValue(node);
  if (text !== null) return words(text);
  switch (node.type) {
    case "ConditionalExpression":
      return either([written(node.consequent as Node), written(node.alternate as Node)]);
    case "LogicalExpression":
      return node.operator === "&&"
        ? written(node.right as Node)
        : either([written(node.left as Node), written(node.right as Node)]);
    case "TemplateElement":
      return words(String((node.value as { raw: string }).raw));
    default:
      return atOnce(childrenOf(node).map(written));
  }
}

/** What a class says when it is a rule's whole selector: each property, with every value it is given. */
function saidBy(rules: SheetRule[]): Map<string, Map<string, Set<string>>> {
  const said = new Map<string, Map<string, Set<string>>>();
  for (const rule of rules)
    for (const selector of splitSelectors(rule.selector)) {
      const name = /^\.([\w-]+)$/.exec(selector)?.[1];
      if (!name) continue;
      const own = said.get(name) ?? new Map<string, Set<string>>();
      said.set(name, own);
      for (const declaration of rule.body.split(";")) {
        const at = declaration.indexOf(":");
        if (at < 0 || declaration.includes("!important")) continue;
        const property = declaration.slice(0, at).trim();
        const values = own.get(property) ?? new Set<string>();
        own.set(property, values.add(declaration.slice(at + 1).trim()));
      }
    }
  return said;
}

const SHORTHAND =
  /^(margin|padding|border|font|background|outline|inset|flex|overflow|text-decoration|grid-(column|row)|border-(top|right|bottom|left|inline|block|color|style|width))$/;
/** Named like a part of a shorthand, and none. */
const APART =
  /^(border-(collapse|spacing|([a-z-]+-)?radius)|flex-(direction|wrap|flow)|overflow-(wrap|anchor))$/;
const partOf = (property: string, whole: string) =>
  SHORTHAND.test(whole) && property.startsWith(`${whole}-`) && !APART.test(property);

/** Every property a screen's class says and an app class beside it says otherwise. */
function lost(source: string, rules: SheetRule[], entry: ReadonlySet<string>): string[] {
  const app = saidBy(rules.filter((r) => entry.has(r.file)));
  const own = saidBy(rules.filter((r) => !entry.has(r.file)));
  const found: string[] = [];
  const line = lineOf(source);
  walk(parse(source, "tsx"), (node) => {
    if (node.type !== "JSXAttribute" || (node.name as Node).name !== "className" || !node.value)
      return;
    for (const [a, b] of written(node.value as Node).pairs)
      for (const [mine, theirs] of [
        [a, b],
        [b, a],
      ] as const)
        for (const [property, values] of own.get(mine) ?? [])
          for (const [over, wins] of app.get(theirs) ?? []) {
            if (property !== over && !partOf(property, over) && !partOf(over, property)) continue;
            if (values.size === 1 && wins.size === 1 && [...values][0] === [...wins][0]) continue;
            found.push(`${line(node.start)}: .${mine}'s ${property} loses to .${theirs}'s ${over}`);
          }
  });
  return found;
}

const APP_SHEETS = new Set(
  [
    ...readFileSync(join(SRC, "main.tsx"), "utf8").matchAll(
      /^import "\.\/styles\/([\w-]+\.css)";/gm,
    ),
  ].map((m) => m[1]!),
);

test("no class of a screen's own sheet stands beside an app class that overrides it", () => {
  const rules = sheetRules();
  expect(APP_SHEETS).toContain("base.css");
  expect(rules.some((r) => !APP_SHEETS.has(r.file))).toBe(true);
  const found = modules()
    .filter((m) => m.lang === "tsx")
    .flatMap((m) => lost(m.text, rules, APP_SHEETS).map((at) => `${m.path}:${at}`));
  expect(
    found,
    "the app's sheet is linked after a screen's, so these never apply: say it all in the " +
      "screen's class and leave the app's off, or drop what the screen's class says",
  ).toEqual([]);
});

test("a tie is found however the classes are written together, and only then", () => {
  const rules: SheetRule[] = [
    { file: "base.css", selector: ".app", body: "color: grey; font-size: 12px; margin: 0" },
    { file: "screen.css", selector: ".mine", body: "color: red; font-size: 12px" },
    { file: "screen.css", selector: ".apart", body: "margin-top: 4px" },
    { file: "screen.css", selector: ".fine", body: "display: grid; font-size: 12px" },
  ];
  const at = (className: string) =>
    lost(`const x = <p className=${className} />;`, rules, new Set(["base.css"]));
  const colour = ["1: .mine's color loses to .app's color"];
  expect(at('"app mine"')).toEqual(colour);
  expect(at('{on ? "app mine" : "app"}')).toEqual(colour);
  expect(at('{"app" + (on ? " mine" : "")}')).toEqual(colour);
  expect(at("{`app ${on && `mine`}`}")).toEqual(colour);
  expect(at('{cx("mine", on && "app")}')).toEqual(colour);
  expect(at('"app apart"')).toEqual(["1: .apart's margin-top loses to .app's margin"]);
  expect(at('{on ? "mine" : "app"}')).toEqual([]);
  expect(at('"app fine"')).toEqual([]);
});
