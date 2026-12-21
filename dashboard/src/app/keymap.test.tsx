/**
 * The one keymap: every key the dashboard answers is a row of `keymap.ts`,
 * no two rows answer one press where both can be live, the legend is the
 * table, and a key waits while the reader is typing or a modal is open.
 */

import { useRef, type ReactNode } from "react";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";
import { DICTATION_SHORTCUT, LayerHost, Modal } from "@crewlethq/ui";
import {
  KEYMAP,
  KEY_SCOPES,
  ariaKeysOf,
  capsOf,
  isRowKey,
  keyRow,
  layerScoped,
  liveTogether,
  matchesRow,
  useKeymap,
  type KeyHandler,
  type KeyRow,
} from "./keymap.ts";
import { KeyLegend } from "./KeyLegend.tsx";
import { WORKSPACES } from "./nav.ts";
import { focusSearchTarget, useSearchTarget } from "./searchTarget.ts";
import { modules, parse, stringValue, walk, type Node } from "~/test/source.ts";
import { Shell } from "./Shell.tsx";
import { Router } from "./router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";

/** A company running every service built into Crewlet. */
const EVERY = { tracker: true, knowledge: true, chat: true, code: true } as const;

/**
 * EVERY ROW A COMPONENT BINDS, recorded as it binds it. `useKeymap` is passed
 * through untouched — every case below still exercises the real one — and the
 * ids it was handed are kept, which is the only way to know a row is bound:
 * the frame's go-rows are bound from a spread over `nav.ts`, which no reading
 * of the source can evaluate.
 */
const bound = vi.hoisted(() => new Set<string>());
vi.mock("./keymap.ts", async (importOriginal) => {
  const real = await importOriginal<typeof import("./keymap.ts")>();
  return {
    ...real,
    useKeymap: (handlers: Record<string, unknown>) => {
      for (const id of Object.keys(handlers)) bound.add(id);
      return real.useKeymap(handlers as Parameters<typeof real.useKeymap>[0]);
    },
  };
});

afterEach(cleanup);

function press(key: string, init: KeyboardEventInit = {}): KeyboardEvent {
  const e = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init });
  act(() => {
    window.dispatchEvent(e);
  });
  return e;
}

/** A press's identity: what `lib/keys.ts` compares. */
function signature(p: {
  key: string;
  mod?: boolean;
  alt?: boolean;
  shift?: boolean;
  after?: string;
}): string {
  return `${p.after ? `${p.after} then ` : ""}${p.mod ? "Mod+" : ""}${p.alt ? "Alt+" : ""}${p.shift ? "Shift+" : ""}${p.key}`;
}

describe("the table", () => {
  test("every row has one id", () => {
    const ids = KEYMAP.map((r) => r.id);
    expect(ids.filter((id, i) => ids.indexOf(id) !== i)).toEqual([]);
  });

  // THE PAGE'S SCOPES ARE LIVE TOGETHER — a list, with a peek open, on an
  // object with tabs, beside a chart — so a press two of them answer is a
  // press that does two things. The layer's rows — and the palette's, which
  // is a layer — are live only while every page key stands aside, so they
  // are their own namespace, shared with each other.
  //
  // TWO SCOPES NEVER LIVE TOGETHER may share a press, and only those the
  // table names (`SCOPES_APART`): a message box's Enter and a list's.
  test("no press is answered twice where both rows can be live", () => {
    for (const layer of [false, true]) {
      const seen = new Map<string, KeyRow[]>();
      const clashes: string[] = [];
      for (const row of KEYMAP.filter((r) => layerScoped(r.scope) === layer)) {
        for (const p of row.presses) {
          const sig = signature(p);
          const others = seen.get(sig) ?? [];
          for (const other of others) {
            if (liveTogether(other.scope, row.scope))
              clashes.push(`${sig}: ${other.id} and ${row.id}`);
          }
          seen.set(sig, [...others, row]);
        }
      }
      expect(clashes).toEqual([]);
    }
  });

  // A HELD BROWSER'S PICTURE KEEPS THE KEYBOARD in a field of its own and
  // claims every press a page key bound while typing answers (the capture's
  // suite holds it to this table), so its one row is live only while every
  // page key stands aside, and never beside a layer, which takes the keyboard
  // from it.
  //
  // Mutations: scope the row to the page, or let it be live beside a layer,
  // and the collision case above fails with this one.
  test("a held browser's way out is Escape, in a scope of its own, never live beside a layer", () => {
    const row = keyRow("browser.leave");
    expect([row.scope, row.presses, row.does]).toEqual([
      "browser",
      [{ key: "escape" }],
      "Hold Escape for 2 seconds to take your keys back from the page",
    ]);
    expect(layerScoped(row.scope)).toBe(true);
    expect(liveTogether(row.scope, "layer")).toBe(false);
  });

  test("a message box's Enter and a list's Enter share their press, and only because they are apart", () => {
    expect(signature(keyRow("compose.send").presses[0]!)).toBe(
      signature(keyRow("list.open").presses[0]!),
    );
    expect(liveTogether("compose", "list")).toBe(false);
    expect(liveTogether("compose", "peek")).toBe(true);
    expect(liveTogether("list", "frame")).toBe(true);
  });

  test("a create page's main action and the charter's Save share their press, and only because they are apart", () => {
    expect(signature(keyRow("create.start").presses[0]!)).toBe(
      signature(keyRow("charter.save").presses[0]!),
    );
    expect(liveTogether("create", "charter")).toBe(false);
    expect(liveTogether("create", "frame")).toBe(true);
  });

  test("every message box sends on one row: Enter, answered by the kit", () => {
    expect(keyRow("compose.send")).toMatchObject({
      presses: [{ key: "enter" }],
      by: "kit",
      whileTyping: true,
    });
    expect(
      KEYMAP.filter((r) => r.presses.some((p) => p.key === "enter" && !p.mod))
        .map((r) => r.id)
        .sort(),
    ).toEqual(["compose.send", "list.open"]);
  });

  test("every message box dictates on one row: the kit's own chord, from inside the field", () => {
    const row = keyRow("compose.dictate");
    expect(row).toMatchObject({ scope: "compose", by: "kit", whileTyping: true });
    expect(row.presses.map(capsOf)).toEqual([[...DICTATION_SHORTCUT]]);
    expect(ariaKeysOf(row.presses[0]!)).toBe("Meta+Shift+Space Control+Shift+Space");
  });

  test("a sequence's prefix is no key of its own", () => {
    // `g` arms a prefix and swallows the next key, so a row bound to a bare
    // `g` would never fire and the sequences would never start.
    const prefixes = new Set(KEYMAP.flatMap((r) => r.presses.map((p) => p.after).filter(Boolean)));
    const bare = KEYMAP.flatMap((r) =>
      r.presses.filter((p) => !p.after && !p.mod && prefixes.has(p.key)).map(() => r.id),
    );
    expect(bare).toEqual([]);
  });

  test("every workspace is a `g` sequence, derived from the one navigation table", () => {
    for (const ws of WORKSPACES) {
      expect(keyRow(`go.${ws.key}`).presses).toEqual([{ after: "g", key: ws.chord }]);
    }
  });

  // A ROW NOBODY BINDS IS A KEY THE LEGEND OFFERS AND NOTHING ANSWERS. The
  // collision check and the legend both read the table, so a row declared
  // and never bound passed both and did nothing when pressed. The frame's rows
  // are the ones that can be checked whole: they are bound by the frame alone
  // (the shell, and the sidebar inside it), which is mounted on every screen.
  test("every frame row the dashboard binds is bound by the frame", () => {
    class InertWebSocket {
      static CONNECTING = 0;
      static OPEN = 1;
      static CLOSED = 3;
      readyState = InertWebSocket.CONNECTING;
      send(): void {}
      close(): void {}
    }
    vi.stubGlobal("WebSocket", InertWebSocket);
    bound.clear();
    const store = new Store();
    render(
      <ClientContext.Provider value={{ store, socket: new LiveSocket(store) }}>
        <Router>
          <Shell>{null}</Shell>
        </Router>
      </ClientContext.Provider>,
    );
    vi.unstubAllGlobals();
    const frame = KEYMAP.filter((r) => r.scope === "frame" && r.by === "dashboard").map(
      (r) => r.id,
    );
    expect(frame).toContain("running");
    expect(frame.filter((id) => !bound.has(id))).toEqual([]);
  });

  // GO TO FILE IS A BARE t ON A PAGE WITH TABS, a key only where the company hosts code; a
  // focused chat message's t is apart from it. Mutation: scope it to the frame, and this fails.
  test("t is Go to file on a repository's page and a change's files, Gitlet's alone", () => {
    const row = keyRow("code.find");
    expect([row.presses, row.scope, row.service, row.does]).toEqual([
      [{ key: "t" }],
      "object",
      "code",
      "Go to a file",
    ]);
    const bare = KEYMAP.filter((r) =>
      r.presses.some((p) => p.key === "t" && !p.after && !p.mod && !p.alt && !p.shift),
    );
    expect(bare.map((r) => r.id).sort()).toEqual(["code.find", "message.thread"]);
    expect(liveTogether("object", "message")).toBe(false);
    expect(liveTogether("object", "list")).toBe(true);
  });

  test("every scope a row names has a heading in the legend", () => {
    const scopes = new Set(KEY_SCOPES.map((s) => s.scope));
    expect(KEYMAP.filter((r) => !scopes.has(r.scope)).map((r) => r.id)).toEqual([]);
  });

  test("the digits are one row that says which was pressed", () => {
    const fired = vi.fn();
    function Tabs() {
      useKeymap({ tab: { run: (_, i) => fired(i), when: (i) => i < 3 } });
      return null;
    }
    render(<Tabs />);
    press("2");
    expect(fired).toHaveBeenLastCalledWith(1);
    // Past the end of the strip, the digit is left for whatever else wants it.
    const e = press("7");
    expect(fired).toHaveBeenCalledTimes(1);
    expect(e.defaultPrevented).toBe(false);
  });
});

describe("the legend", () => {
  test("renders every row of the table, grouped by where it is live", () => {
    render(
      <LayerHost>
        <KeyLegend runs={EVERY} onClose={() => {}} />
      </LayerHost>,
    );
    const dialog = screen.getByRole("dialog", { name: "Keyboard shortcuts" });
    const drawn = [...dialog.querySelectorAll("[data-key-row]")].map((el) =>
      el.getAttribute("data-key-row"),
    );
    expect(drawn.sort()).toEqual(KEYMAP.map((r) => r.id).sort());
    for (const row of KEYMAP) {
      const el = dialog.querySelector(`[data-key-row="${CSS.escape(row.id)}"]`)!;
      expect(el.textContent).toContain(row.does);
      // Under its scope's heading, which is what says where it works.
      const title = KEY_SCOPES.find((s) => s.scope === row.scope)!.title;
      const group = el.closest("section")!;
      expect(within(group).getByRole("heading").textContent).toBe(title);
    }
  });

  // A KEY TO A PLACE THE COMPANY DOES NOT RUN IS NOT LISTED: the jumps to
  // Worklet and My work, and the project switcher, where it runs no Worklet
  // and hosts no code (My work stays for its Reviews where it hosts code).
  test("leaves out the keys to a service the company does not run", () => {
    render(
      <LayerHost>
        <KeyLegend
          runs={{ tracker: false, knowledge: true, chat: true, code: false }}
          onClose={() => {}}
        />
      </LayerHost>,
    );
    const has = (id: string) => document.querySelector(`[data-key-row="${id}"]`) !== null;
    expect(has("go.worklet")).toBe(false);
    expect(has("go.me")).toBe(false);
    expect(has("project")).toBe(false);
    expect(has("code.find")).toBe(false);
    expect(has("go.doclet")).toBe(true);
    expect(has("go.inbox")).toBe(true);
  });

  // MY WORK'S JUMP IS A KEY WHERE ITS ROW IS: where the company tracks work elsewhere
  // but the engine hosts the code, My work is a row for its Reviews, and `g m`
  // is listed with it. Mutation: list a jump by the service it names, and
  // `g m` is listed in a company offered no My work, or missing from this one.
  test("lists My work's jump where only Gitlet runs", () => {
    render(
      <LayerHost>
        <KeyLegend
          runs={{ tracker: false, knowledge: true, chat: true, code: true }}
          onClose={() => {}}
        />
      </LayerHost>,
    );
    const has = (id: string) => document.querySelector(`[data-key-row="${id}"]`) !== null;
    expect(has("go.me")).toBe(true);
    expect(has("go.worklet")).toBe(false);
  });

  test("draws a key in words a screen reader can say", () => {
    render(
      <LayerHost>
        <KeyLegend runs={EVERY} onClose={() => {}} />
      </LayerHost>,
    );
    const palette = document.querySelector('[data-key-row="palette"]')!;
    expect(palette.textContent).toMatch(/(Command|Control) plus K/);
    const go = document.querySelector('[data-key-row="go.home"]')!;
    expect(go.textContent).toMatch(/G.*then.*H/);
  });
});

describe("binding a row", () => {
  function Bound({
    handlers,
    children,
  }: {
    handlers: Record<string, KeyHandler>;
    children?: ReactNode;
  }) {
    useKeymap(handlers);
    return (
      <>
        <input aria-label="field" />
        {children}
      </>
    );
  }

  test("fires on the table's key, and not on another", () => {
    const next = vi.fn();
    render(<Bound handlers={{ "list.next": next }} />);
    press("k");
    expect(next).not.toHaveBeenCalled();
    press("j");
    expect(next).toHaveBeenCalledTimes(1);
  });

  // ONE LETTER, TWO ROWS: an artifact's Comments panel bare, Comment mode
  // with Shift. Mutation: drop either row's `shift` and one press does both.
  test("an artifact's comments take c, and Comment mode Shift with it", () => {
    const panel = vi.fn();
    const place = vi.fn();
    render(<Bound handlers={{ "artifact.comments": panel, "artifact.comment": place }} />);
    press("c");
    expect(panel).toHaveBeenCalledTimes(1);
    expect(place).not.toHaveBeenCalled();
    press("C", { shiftKey: true });
    expect(place).toHaveBeenCalledTimes(1);
    expect(panel).toHaveBeenCalledTimes(1);
  });

  // A JUMP MAY TAKE ITS PREFIX'S OWN LETTER: Gitlet's is `g g`, the one
  // letter of its name no other chord holds (`nav.ts`). The prefix in flight
  // takes the next key whatever it is, so the second `g` is the jump and
  // never a second prefix, and the third starts over. Mutation: arm the
  // prefix again on its own letter, and Gitlet has no key at all.
  test("a jump on its prefix's own letter fires on the second press, and the prefix is spent", () => {
    expect(keyRow("go.gitlet").presses).toEqual([{ after: "g", key: "g" }]);
    const go = vi.fn();
    render(<Bound handlers={{ "go.gitlet": go }} />);
    press("g");
    expect(go).not.toHaveBeenCalled();
    press("g");
    expect(go).toHaveBeenCalledTimes(1);
    press("g");
    expect(go).toHaveBeenCalledTimes(1);
    press("g");
    expect(go).toHaveBeenCalledTimes(2);
  });

  test("a bare key waits while the reader is typing; a row that says so does not", () => {
    const next = vi.fn();
    const close = vi.fn();
    render(<Bound handlers={{ "list.next": next, "peek.close": close }} />);
    act(() => screen.getByLabelText("field").focus());
    press("j");
    expect(next).not.toHaveBeenCalled();
    press("Escape");
    expect(close).toHaveBeenCalledTimes(1);
  });

  test("every page key waits while a modal is open", () => {
    const next = vi.fn();
    const close = vi.fn();
    render(
      <LayerHost>
        <Bound handlers={{ "list.next": next, "peek.close": close }}>
          <Modal open title="Over the page" onClose={() => {}}>
            body
          </Modal>
        </Bound>
      </LayerHost>,
    );
    press("j");
    press("Escape");
    expect(next).not.toHaveBeenCalled();
    expect(close).not.toHaveBeenCalled();
  });

  test("a press somebody already answered, or one an input method is composing, is not a key", () => {
    const open = vi.fn();
    render(<Bound handlers={{ "list.open": open }} />);
    const answered = new KeyboardEvent("keydown", {
      key: "Enter",
      bubbles: true,
      cancelable: true,
    });
    answered.preventDefault();
    act(() => {
      window.dispatchEvent(answered);
    });
    press("Enter", { isComposing: true });
    expect(open).not.toHaveBeenCalled();
    press("Enter");
    expect(open).toHaveBeenCalledTimes(1);
  });

  test("a row the design system binds is refused, and so is one nobody declared", () => {
    expect(() => render(<Bound handlers={{ "canvas.fit": () => {} }} />)).toThrow(/design system/);
    expect(() => render(<Bound handlers={{ "list.nxet": () => {} }} />)).toThrow(/no row/);
  });

  // ALT IS READ BY THE PHYSICAL KEY, because Option+A on a Mac types `å`: a
  // row matched by `key` alone would never fire there. And never without the
  // Alt — the bare letter is a letter of the palette's query.
  test("an Alt row matches Option on a Mac's layout, and never the bare letter", () => {
    const mac = new KeyboardEvent("keydown", { key: "å", code: "KeyA", altKey: true });
    const bare = new KeyboardEvent("keydown", { key: "a", code: "KeyA" });
    expect(matchesRow("search.assign", mac)).toBe(true);
    expect(matchesRow("search.assign", bare)).toBe(false);
    expect(matchesRow("search.create", mac)).toBe(false);
    // And a row that names no Alt refuses one: Alt+Z is not undo.
    const altZ = new KeyboardEvent("keydown", { key: "z", ctrlKey: true, altKey: true });
    expect(matchesRow("draft.undo", altZ)).toBe(false);
  });

  test("an Alt row cannot be a window chord", () => {
    expect(() => render(<Bound handlers={{ "search.assign": () => {} }} />)).toThrow(/Alt/);
  });

  test("the builder's undo reads its presses from the table, Shift and a non-Latin layout included", () => {
    const undo = new KeyboardEvent("keydown", { key: "z", ctrlKey: true });
    const redo = new KeyboardEvent("keydown", { key: "Z", ctrlKey: true, shiftKey: true });
    const russian = new KeyboardEvent("keydown", { key: "я", code: "KeyZ", metaKey: true });
    expect(matchesRow("draft.undo", undo)).toBe(true);
    expect(matchesRow("draft.redo", undo)).toBe(false);
    expect(matchesRow("draft.redo", redo)).toBe(true);
    expect(matchesRow("draft.undo", redo)).toBe(false);
    expect(matchesRow("draft.undo", russian)).toBe(true);
    expect(matchesRow("draft.undo", new KeyboardEvent("keydown", { key: "z" }))).toBe(false);
  });

  // A ROW'S KEY, WHATEVER IS HELD WITH IT: a key let go after a modifier went
  // down beside it is still that key, and a press claimed with any modifier
  // is read off the table too.
  //
  // Mutation: compare the modifiers, as a press of the row does.
  test("a row's key is its key whatever is held with it", () => {
    for (const held of [{}, { ctrlKey: true }, { altKey: true }, { metaKey: true }]) {
      expect(
        isRowKey("browser.leave", new KeyboardEvent("keyup", { key: "Escape", ...held })),
      ).toBe(true);
    }
    expect(isRowKey("browser.leave", new KeyboardEvent("keyup", { key: "Enter" }))).toBe(false);
    expect(isRowKey("draft.undo", new KeyboardEvent("keyup", { key: "я", code: "KeyZ" }))).toBe(
      true,
    );
  });
});

describe("a screen's search", () => {
  function Screen({ enabled = true }: { enabled?: boolean }) {
    const box = useRef<HTMLInputElement>(null);
    useSearchTarget(box, enabled);
    return <input aria-label="screen search" ref={box} defaultValue="old" />;
  }

  test("is focused, its text selected to type over", () => {
    render(<Screen />);
    expect(focusSearchTarget()).toBe(true);
    const box = screen.getByLabelText<HTMLInputElement>("screen search");
    expect(document.activeElement).toBe(box);
    expect(box.selectionStart).toBe(0);
    expect(box.selectionEnd).toBe(3);
  });

  test("is not there once the screen is gone, or while it is withdrawn", () => {
    const view = render(<Screen />);
    view.unmount();
    expect(focusSearchTarget()).toBe(false);
    render(<Screen enabled={false} />);
    expect(focusSearchTarget()).toBe(false);
  });

  test("the one mounted last wins", () => {
    render(<Screen />);
    const opened = vi.fn();
    function Later() {
      useSearchTarget(opened);
      return null;
    }
    render(<Later />);
    expect(focusSearchTarget()).toBe(true);
    expect(opened).toHaveBeenCalledTimes(1);
    expect(document.activeElement).not.toBe(screen.getByLabelText("screen search"));
  });
});

// ONE TABLE HOLDS ONLY IF NOTHING BINDS A KEY BESIDE IT. The mechanism in
// `lib/keys.ts` is called from the table's `useKeymap` alone, and a raw
// `keydown` listener is a binding the legend and the collision check cannot
// see — except the two that read the table themselves.
describe("the table is the only way a key is bound", () => {
  const LISTENERS: Record<string, string> = {
    "lib/keys.ts": "the mechanism useKeymap is built on",
    "lib/useUndoKeys.ts":
      "undo and redo of a draft, scoped to presses from inside its surface; it reads its keys with matchesRow",
    "routes/artifacts/ArtifactPage.tsx":
      "follow mode's stop, on the element of the artifact's body only: it binds nothing (no press is prevented, the browser's own scroll keys still scroll) and reads a navigation key as the reader moving the view themselves, as it reads a wheel, a touch drag or a press beside it",
    "runtime/runtime.ts":
      "the page runtime's Mod+Escape, inside an artifact's own document on its own origin, where no keymap of the frame's runs",
    "runtime/viewer.ts":
      "the page runtime's file viewer stepping between a page's own files with the arrow keys, on its own dialog inside an artifact's document on its own origin, where no keymap of the frame's runs; a player's own arrows still seek",
  };

  test("nothing but the table calls the mechanism", () => {
    const callers: string[] = [];
    for (const mod of modules()) {
      if (mod.path === "lib/keys.ts") continue;
      walk(parse(mod.text, mod.lang), (node) => {
        if (node.type === "CallExpression") {
          const callee = node.callee as Node & { name?: string };
          if (callee.type === "Identifier" && callee.name === "useKeyChords")
            callers.push(mod.path);
        }
      });
    }
    expect(callers).toEqual(["app/keymap.ts"]);
  });

  test("no module listens for keys at the window or the document but those that read the table", () => {
    const listening = new Set<string>();
    for (const mod of modules()) {
      walk(parse(mod.text, mod.lang), (node) => {
        if (node.type !== "CallExpression") return;
        const callee = node.callee as Node & { property?: Node & { name?: string } };
        if (callee.type !== "MemberExpression" || callee.property?.name !== "addEventListener")
          return;
        const first = (node.arguments as Node[])[0];
        if (stringValue(first) === "keydown") listening.add(mod.path);
      });
    }
    expect([...listening].sort()).toEqual(Object.keys(LISTENERS).sort());
    const undoKeys = modules().find((m) => m.path === "lib/useUndoKeys.ts")!;
    expect(undoKeys.text).toContain('matchesRow("draft.undo", e)');
    // A HELD BROWSER'S CAPTURE binds no key: it reads its way out from the
    // table, as it goes down and as it is let go, and so does the panel that
    // keeps that Escape from what is round it. Neither spells the key.
    for (const [reader, reads] of [
      [
        "routes/live/browser/control/capture.ts",
        ['matchesRow("browser.leave", ', 'isRowKey("browser.leave", '],
      ],
      ["routes/live/browser/BrowserPanel.tsx", ['isRowKey("browser.leave", ']],
    ] as const) {
      const text = modules().find((m) => m.path === reader)!.text;
      for (const read of reads) expect(text, reader).toContain(read);
      expect(text, reader).not.toMatch(/key\s*[!=]==?\s*["']Escape["']/);
    }
    for (const surface of ["routes/org/builder/Builder.tsx", "routes/home/Home.tsx"]) {
      expect(modules().find((m) => m.path === surface)!.text).toContain("useUndoKeys(");
    }
  });
});
