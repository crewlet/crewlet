/**
 * THE CONTRIBUTION GATE: every widget a section offers for Home is well formed.
 *
 * A section offers widgets in a `home.widgets.tsx` beside its screens, found
 * at build time, and `defineWidgets` leaves out a contribution that fails its
 * check rather than taking Home down with it. That is right for a reader and
 * wrong for a pull request: a widget that names a page the navigation does not
 * have would ship missing, and nobody would see it go. So this suite loads
 * every contribution and fails on any refusal, and holds what the tray and the
 * board rely on: unique keys, a real page behind each, the sidebar's order and
 * its locks. It also holds what Home fetches: the registry loads every widget
 * module with Home, so a widget whose code reaches a screen's module brings
 * that screen's chunk with it, and every module Home's chunk fetches brings
 * every component and hook the app reaches of it, whoever draws them.
 */

import { posix } from "node:path";
import { describe, expect, test, vi } from "vitest";
import { HashGlyph } from "@crewlethq/icons/glyphs";
import { DESTINATIONS, WORKSPACES } from "~/app/nav.ts";
import {
  declarations,
  importChain,
  modules,
  parse,
  reach,
  resolveSource,
  staticClosure,
  staticImports,
  stringValue,
  walk,
  weight,
  type Declaration,
  type Module,
  type Node,
} from "~/test/source.ts";
import { AREAS, WIDGETS, canUse } from "./registry.tsx";
import {
  WIDGET_PROBLEMS,
  defineWidgets,
  destinationOf,
  pageOpens,
  type WidgetDef,
} from "./kit.tsx";

const ADMIN = ["admin"];
const MEMBER = ["worklet", "doclet"];

describe("every contribution", () => {
  test("passes its check: nothing a section offers is left out", () => {
    expect(WIDGETS.size).toBeGreaterThan(0);
    expect(WIDGET_PROBLEMS).toEqual([]);
  });

  test("has a key of its own, starting with its page's workspace", () => {
    const keys = [...WIDGETS.values()].map((d) => d.key);
    expect(new Set(keys).size).toBe(keys.length);
    for (const def of WIDGETS.values()) {
      const dest = destinationOf(def.from)!;
      expect(def.key.startsWith(`${dest.workspace}.`), def.key).toBe(true);
    }
  });

  test("names a page the navigation has", () => {
    const pages = new Set(DESTINATIONS.map((d) => d.key));
    for (const def of WIDGETS.values()) expect(pages.has(def.from), def.key).toBe(true);
  });
});

describe("the tray's sections", () => {
  test("follow the sidebar's order, one per workspace that offers widgets", () => {
    const order = WORKSPACES.map((w) => w.key);
    const areas = AREAS.map((a) => a.key);
    expect(areas).toEqual([...areas].sort((a, b) => order.indexOf(a) - order.indexOf(b)));
    for (const key of [
      "home",
      "inbox",
      "me",
      "org",
      "schedules",
      "integrations",
      "budgets",
      "worklet",
      "chatlet",
      "live",
      "doclet",
      "settings",
    ] as const) {
      expect(areas, key).toContain(key);
    }
  });

  test("carry the sidebar's own name and sentence for each workspace", () => {
    for (const area of AREAS) {
      const row = WORKSPACES.find((w) => w.key === area.key)!;
      expect(area.label).toBe(row.label);
      expect(area.hint).toBe(row.hint);
      for (const def of area.widgets) expect(destinationOf(def.from)?.workspace).toBe(area.key);
    }
  });
});

describe("who may add what", () => {
  const settings = AREAS.find((a) => a.key === "settings")!.widgets;

  // SETTINGS IS ADMIN'S BUT FOR SPEND'S READINGS, which every reader reads:
  // its widgets follow its sections.
  test("a reader without admin is offered of Settings' widgets only Spend's readings, the models and the MCP servers", () => {
    expect(settings.length).toBeGreaterThan(0);
    for (const def of settings) {
      // Expensive tasks names its tasks by the tracker's keys, which MEMBER holds;
      // each model's condition is every member's (`llm_entries`' member reading),
      // and so is each MCP server's (`mcp_servers_status`' member reading).
      const open =
        def.from === "settings-spend" ||
        def.from === "settings-spend-tasks" ||
        def.key === "settings.models" ||
        def.key === "settings.mcp-servers";
      expect(canUse(def, MEMBER), def.key).toBe(open);
    }
  });

  // A PAGE EVERY READER OPENS, A WIDGET AN ADMIN'S: Integrations shows every
  // reader Crewlet's own services, while its widget counts the connected
  // apps, which only an Admin reads. Mutation: drop the widget's `grants` and
  // a reader without Admin is offered a card the engine refuses.
  test("the Integrations page opens for every reader and its widget stays an Admin's", () => {
    const def = WIDGETS.get("integrations.connected")!;
    expect(pageOpens(destinationOf(def.from)!, MEMBER)).toBe(true);
    expect(canUse(def, MEMBER)).toBe(false);
    expect(canUse(def, ADMIN)).toBe(true);
  });

  test("an admin is offered every widget", () => {
    for (const def of WIDGETS.values()) expect(canUse(def, ADMIN), def.key).toBe(true);
  });

  test("a reader without Chatlet is offered none of Chatlet's widgets", () => {
    const chat = AREAS.find((a) => a.key === "chatlet")!.widgets;
    expect(chat.length).toBeGreaterThan(0);
    for (const def of chat) {
      expect(canUse(def, MEMBER), def.key).toBe(false);
      expect(canUse(def, ["chatlet"]), def.key).toBe(true);
    }
  });

  test("a reader without Worklet is offered none of Worklet's widgets", () => {
    for (const key of ["me", "worklet"] as const) {
      for (const def of AREAS.find((a) => a.key === key)!.widgets) {
        expect(canUse(def, ["doclet"]), def.key).toBe(false);
        expect(canUse(def, ["worklet"]), def.key).toBe(true);
      }
    }
  });

  // THE INBOX IS EVERY SIGNED-IN READER'S: its notices are composed from
  // every native domain, each read under its own permission on the engine's
  // side, so a reader without Worklet still hears about the changes they
  // are asked to review. Mutation: give its widget Worklet's service
  // back and a reader holding nothing is offered no Updates.
  test("a reader holding no app is offered the inbox's widgets", () => {
    for (const def of AREAS.find((a) => a.key === "inbox")!.widgets) {
      expect(canUse(def, []), def.key).toBe(true);
      expect(canUse(def, ["doclet"]), def.key).toBe(true);
    }
  });
});

describe("a contribution that fails its check", () => {
  const def = (over: Partial<WidgetDef>): WidgetDef => ({
    key: "home.example",
    from: "home",
    label: "Example",
    description: "An example widget",
    icon: HashGlyph,
    hue: "blue",
    size: { w: 4, minW: 2, minH: 4, vertical: true },
    Component: () => null,
    ...over,
  });

  test("is reported and left out, and the rest of its file is kept", () => {
    const before = WIDGET_PROBLEMS.length;
    // Said to the console too, for whoever is watching a build that left one out.
    const said = vi.spyOn(console, "error").mockImplementation(() => {});
    try {
      const kept = defineWidgets([
        def({}),
        def({ key: "home.lost", from: "nowhere" }),
        def({ key: "worklet.misfiled", from: "home" }),
        def({ key: "home.tiny", size: { w: 1, minW: 1, minH: 1, vertical: true } }),
        def({
          key: "home.twice",
          params: [
            { key: "a", label: "A", useChoices: () => ({ options: [], loading: false }) },
            { key: "a", label: "A", useChoices: () => ({ options: [], loading: false }) },
          ],
        }),
      ]);
      expect(kept.map((d) => d.key)).toEqual(["home.example"]);
      const reported = WIDGET_PROBLEMS.slice(before).join("\n");
      expect(reported).toContain('home.lost: "nowhere" is not a page in the navigation.');
      expect(reported).toContain("worklet.misfiled: its key starts with its page's workspace");
      expect(reported).toContain("home.tiny: 2 <= minW <= w <= 12.");
      expect(reported).toContain('home.twice: param "a" is a unique lowercase key.');
      expect(said).toHaveBeenCalledTimes(4);
    } finally {
      WIDGET_PROBLEMS.length = before;
      said.mockRestore();
    }
  });
});

describe("what Home fetches", () => {
  /** Where the screens' chunks are named, each by an `import()`. */
  const LAZY = "app/lazyScreen.ts";
  /** Home's own chunk, which holds the board: a widget reaching it costs nothing. */
  const HOME = "routes/home/index.ts";
  /** A section's widget module, as the registry's glob finds it. */
  const WIDGET_MODULE = /^routes\/[^/]+\/home\.widgets\.tsx$/;

  /**
   * Every module a screen's chunk holds as its own, with the chunk's
   * `import()` target: each module a target re-exports where the target is a
   * chunk's index, and the target itself where it is a module (an editor, a
   * wizard, the palette). Home's own chunk is left out.
   */
  function screenModules(byPath: ReadonlyMap<string, Module>): Map<string, string> {
    const lazy = byPath.get(LAZY);
    if (!lazy) throw new Error(`${LAZY} is not in the tree`);
    const targets: string[] = [];
    walk(parse(lazy.text, lazy.lang), (node) => {
      const source = node.type === "ImportExpression" ? stringValue(node.source as Node) : null;
      const to = source === null ? null : resolveSource(LAZY, source);
      if (to !== null) targets.push(to);
    });
    if (!targets.includes(HOME)) throw new Error(`${LAZY} no longer loads ${HOME}`);
    const screens = new Map<string, string>();
    for (const target of targets.filter((t) => t !== HOME)) {
      const m = byPath.get(target);
      if (!m) throw new Error(`${LAZY} loads ${target}, which is not in the tree`);
      if (posix.basename(target) !== "index.ts") screens.set(target, target);
      else for (const { to } of staticImports(m).filter((i) => i.reexport)) screens.set(to, target);
    }
    return screens;
  }

  // A WIDGET MODULE IS IN HOME'S CHUNK, so whatever its code imports
  // statically is fetched with every visit to Home: a helper taken from a
  // screen's module brings that whole screen. What a widget shares with a
  // screen lives in a module no chunk index re-exports.
  // Mutation: write the Settings widgets' two types from `Access.tsx` as
  // inline `type` specifiers again, and this names that chain.
  test("a Home widget's code reaches no screen's module", () => {
    const byPath = new Map(modules().map((m) => [m.path, m]));
    const screens = screenModules(byPath);
    const widgets = [...byPath.keys()].filter((path) => WIDGET_MODULE.test(path));
    // FLOORS: eleven sections offer widgets and the screens' chunks hold some
    // hundred modules, so a walk that finds far fewer is reading the wrong tree.
    expect(widgets.length, "the gate read too few widget modules").toBeGreaterThanOrEqual(11);
    expect(screens.size, "the gate found too few screens' modules").toBeGreaterThan(50);
    const reached: string[] = [];
    const unread: string[] = [];
    for (const widget of widgets) {
      const from = staticClosure(widget, byPath);
      const chain = (path: string) => importChain(from, path);
      for (const path of from.keys()) {
        if (screens.has(path)) reached.push(`${chain(path)} (${screens.get(path)})`);
        if (posix.extname(path) === "") unread.push(chain(path));
      }
    }
    expect(unread, "spell the module's extension, so the gate can follow it").toEqual([]);
    expect(reached, "move what the widget takes into a module no index re-exports").toEqual([]);
  });

  /** Where the app starts: what the first paint loads, and every chunk is fetched from. */
  const ENTRY = "main.tsx";

  /**
   * A part of a screen, by React's own naming: a component (`ChangeRows`,
   * `OAuthCard`, any capitalised name with a lowercase letter, which a
   * constant's `POLL_MS` has not) or a hook (`useSpaces`), and a module's
   * unnamed default function or class.
   */
  function isPart(name: string, declaration: Declaration): boolean {
    if (name === "default") return /Function|Class/.test(declaration.nodes[0]?.type ?? "");
    return /^use[A-Z0-9]/.test(name) || /^[A-Z][\w$]*[a-z]/.test(name);
  }

  // Mutation: tell a component by `[A-Z][a-z0-9]` again, and `OAuthCard` is none.
  test("a part is a component or a hook by its name, or an unnamed default, and a constant none", () => {
    const { declared } = declarations({
      path: "probe/parts.tsx",
      lang: "tsx",
      text: [
        "export function OAuthCard() { return null; }",
        "export function useSpaces() { return []; }",
        "export const POLL_MS = 5_000;",
        "export const GRANT_LABEL = 'Review';",
        "export default function () { return null; }",
      ].join("\n"),
    });
    const parts = [...declared].filter(([name, d]) => isPart(name, d)).map(([name]) => name);
    expect(parts).toEqual(["OAuthCard", "useSpaces", "default"]);
  });

  // A MODULE HOME'S CHUNK FETCHES is bundled, with everything anyone reaches
  // of it, into a chunk Home fetches: one Home takes a hook, a poll interval
  // or a badge from brings every other component and hook the app reaches of
  // it, and whatever those import. So the parts a module carries for other
  // screens may not outweigh what Home reaches of it, in characters of code
  // (`weight`), and past that what Home reaches moves to a module of its own.
  // A word map carries no part, and a row Home draws whole carries little
  // beside it, so neither is refused. Mutation: move Inbox's `Badge` back into
  // `InboxColumn.tsx`, and this names that chain.
  test("a module Home's chunk fetches carries no more of other screens' parts than Home reaches of it", () => {
    const byPath = new Map(modules().map((m) => [m.path, m]));
    const widgets = [...byPath.keys()].filter((path) => WIDGET_MODULE.test(path));
    const starts = [HOME, ...widgets];
    const fetched = staticClosure(starts, byPath);
    const entry = staticClosure(ENTRY, byPath);
    const home = reach(starts, byPath);
    // What the bundle keeps of a module: what the app reaches of it from the
    // entry, through every `import()`, and the widget modules the registry's
    // glob loads, which no `import` names.
    const kept = reach([ENTRY, ...widgets], byPath, { lazy: true });
    const weighed: string[] = [];
    const carriers: string[] = [];
    for (const path of fetched.keys()) {
      const m = byPath.get(path);
      if (!m || entry.has(path) || starts.includes(path)) continue;
      weighed.push(path);
      const { declared } = declarations(m);
      const mine = home.get(path) ?? new Set<string>();
      const carried = [...(kept.get(path) ?? [])].filter(
        (name) => !mine.has(name) && isPart(name, declared.get(name)!),
      );
      const takes = weight(m, mine);
      const rides = weight(m, carried);
      if (rides > takes) {
        carriers.push(
          `${importChain(fetched, path)}: Home reaches ${takes} characters of it, and ` +
            `${carried.join(", ")} (${rides}) ride along`,
        );
      }
    }
    // FLOORS: Home fetches some 150 modules beyond the entry, and the app
    // reaches into some 1,200, so a walk that finds far fewer of either is
    // reading the wrong tree.
    expect(weighed.length, "the gate weighed too few modules").toBeGreaterThan(100);
    expect(kept.size, "the app's reach found too few modules").toBeGreaterThan(1000);
    expect(
      carriers,
      "move what Home reaches into a module of its own, apart from the parts",
    ).toEqual([]);
  });
});
