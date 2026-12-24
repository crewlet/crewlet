/**
 * The capture over recorded event sequences: each case drives the picture and
 * the sink as a browser reports a person's mouse, keyboard and input method,
 * in the order that browser does, and reads what went to the outbox and what
 * the page's own chords saw.
 */

import { isModalLayerOpen, layerCount } from "@crewlethq/ui";
import { act, cleanup, createEvent, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { KEYMAP, layerScoped, useKeymap, type Press } from "~/app/keymap.ts";
import { BROWSER_WHEEL_MAX } from "~/contract/browser.ts";
import type { BrowserFrameMeta, BrowserInputEvent, BrowserModifier } from "~/protocol/types.ts";
import { useCapture, type CaptureOutbox } from "./capture.ts";
import type { CopyAnswer } from "./outbox.ts";

const BOOT = "0123456789abcdef";

/** A frame of a 1280 by 800 viewport at zoom 1, which the picture draws at half size from its top left. */
const FRAME: BrowserFrameMeta = {
  v: 1,
  boot: BOOT,
  seq: 3,
  tab: "t1",
  capture: "screencast",
  at_ms: 0,
  width: 1280,
  height: 800,
  device_width: 1280,
  device_height: 800,
  offset_top: 0,
  page_scale: 1,
  bytes: 1,
};
const REF = { boot: BOOT, seq: 3 };

/**
 * What reached the outbox: each push, the events after each copy asked, each
 * one's instant and a release's where it has one, and the releases.
 */
let pushed: BrowserInputEvent[][];
let copies: BrowserInputEvent[][];
let instants: number[];
let releases: number;
/** How many times the capture said a press did not reach the page, the picture having moved. */
let said: number;
let accepting: boolean;
const answer: Promise<CopyAnswer> = Promise.resolve({ kind: "copied", text: "a", cut: false });
const onCopy = vi.fn<(answer: Promise<CopyAnswer>) => void>();
const onLeave = vi.fn<() => void>();
/** Whether the page asks something that holds its input up, which the panel draws as the case's ask. */
let asking: boolean;
/** Whether the picture had stood where the screen shows it when a press began, and each instant asked. */
let standing: boolean;
let began: number[];
const stood = (at: number) => {
  began.push(at);
  return standing;
};
const asked = () => (asking ? document.querySelector<HTMLElement>("[data-ask]") : null);

const outbox: CaptureOutbox = {
  accepting: () => accepting,
  push: (events, at) => {
    if (!accepting) return false;
    pushed.push(events);
    instants.push(at);
    return true;
  },
  copy: (after, at) => {
    copies.push(after);
    instants.push(at);
    return answer;
  },
  release: (at) => {
    releases++;
    if (at !== undefined) instants.push(at);
  },
  moved: () => {
    said++;
  },
};

/** Where a press that went nowhere hands the keyboard: the controls, which the panel draws. */
const away = () => document.querySelector<HTMLElement>("[data-controls]")?.focus();

/** A held browser's picture, its sink and the text-input mode's field, as a panel lays them out. */
function Held() {
  const capture = useCapture({ outbox, frame: () => FRAME, onCopy, onLeave, asked, stood, away });
  return (
    <>
      <img alt="the page" {...capture.picture} />
      <textarea aria-label="keys" {...capture.sink} />
      <textarea aria-label="words" {...capture.field} />
      <button type="button" onClick={capture.leave}>
        Leave
      </button>
      <div data-ask tabIndex={-1} role="group" aria-label="the page's question">
        <button type="button" onClick={capture.focus}>
          Answer
        </button>
      </div>
      <div data-controls tabIndex={-1} role="group" aria-label="the controls" />
    </>
  );
}

/** The page's chords that fire from inside a field, each counting its presses. */
const chords = {
  palette: vi.fn(),
  "assistant.open": vi.fn(),
  sidebar: vi.fn(),
  "peek.close": vi.fn(),
};
function Chords() {
  useKeymap({
    palette: () => chords.palette(),
    "assistant.open": () => chords["assistant.open"](),
    sidebar: () => chords.sidebar(),
    "peek.close": () => chords["peek.close"](),
  });
  return null;
}

function mount() {
  const view = render(
    <>
      <Chords />
      <Held />
    </>,
  );
  const picture = screen.getByAltText("the page");
  vi.spyOn(picture, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 640, 400));
  const sink = screen.getByLabelText<HTMLTextAreaElement>("keys");
  act(() => sink.focus());
  return { view, picture, sink };
}

/** A key pressed on the sink as a browser reports it; whether it was claimed, kept from the page. */
function press(sink: Element, init: KeyboardEventInit & { keyCode?: number }): boolean {
  return !fireEvent.keyDown(sink, init);
}

/** An edit the sink is about to take, as `beforeinput` reports it; whether it was claimed. */
function edit(sink: Element, inputType: string, data: string | null = null, isComposing = false) {
  const e = new InputEvent("beforeinput", {
    inputType,
    data,
    isComposing,
    bubbles: true,
    cancelable: true,
  });
  return !sink.dispatchEvent(e);
}

/** e, as a browser stamps it at ms. */
function at<E extends Event>(e: E, ms: number): E {
  Object.defineProperty(e, "timeStamp", { value: ms });
  return e;
}

const key = (name: string, modifiers?: BrowserModifier[]) => ({
  kind: "key",
  action: "press",
  key: name,
  ...(modifiers ? { modifiers } : {}),
});
const code = (place: string, modifiers: BrowserModifier[]) => ({
  kind: "key",
  action: "press",
  code: place,
  modifiers,
});
const text = (words: string, source: string) => ({ kind: "text", text: words, source });

/** Makes navigator say it is a Mac, as Safari and Chrome on one do. */
function onAMac() {
  Object.defineProperty(navigator, "platform", { value: "MacIntel", configurable: true });
}

beforeEach(() => {
  pushed = [];
  copies = [];
  instants = [];
  releases = 0;
  said = 0;
  accepting = true;
  asking = false;
  standing = true;
  began = [];
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.clearAllMocks();
  delete (navigator as { platform?: string }).platform;
});

// EVERY KEY THE CAPTURE TAKES IS CLAIMED, so the dashboard's chords, which
// skip a claimed press, stand aside: the four that fire from inside a field
// would otherwise open search, the assistant or the sidebar, or close the
// peek, under a person typing into the page. A shortcut the box takes no
// place for is claimed and goes nowhere. The keys it leaves to the browser
// are the module doc's.
//
// Mutation: leave a shortcut unclaimed, or Escape, and a page chord acts on it.
test("every captured key is claimed, and no page chord acts on it", () => {
  const { sink } = mount();
  const claimed = [
    press(sink, { key: "k", code: "KeyK", ctrlKey: true }),
    press(sink, { key: ".", code: "Period", ctrlKey: true }),
    press(sink, { key: "\\", code: "Backslash", ctrlKey: true }),
    press(sink, { key: "§", code: "IntlBackslash", ctrlKey: true }),
    press(sink, { key: "Escape", code: "Escape" }),
    !fireEvent.keyUp(sink, { key: "Escape", code: "Escape" }),
    press(sink, { key: "Tab", code: "Tab", shiftKey: true }),
    press(sink, { key: "ArrowDown", code: "ArrowDown" }),
    press(sink, { key: "F5", code: "F5" }),
    press(sink, { key: "Control", code: "ControlLeft", ctrlKey: true }),
  ];
  expect(claimed).toEqual(claimed.map(() => true));
  for (const chord of Object.values(chords)) expect(chord).not.toHaveBeenCalled();
  expect(pushed).toEqual([
    [code("KeyK", ["Control"])],
    [code("Period", ["Control"])],
    [code("Backslash", ["Control"])],
    [key("Escape")],
    [key("Tab", ["Shift"])],
    [key("ArrowDown")],
    [key("F5")],
  ]);
});

/**
 * What a browser reports of each key but a letter that a page key bound while
 * typing is on, by the keymap's name of it: its key, and its place on a US
 * keyboard.
 */
const REPORTED: Record<string, { key: string; code: string }> = {
  escape: { key: "Escape", code: "Escape" },
  enter: { key: "Enter", code: "Enter" },
  arrowup: { key: "ArrowUp", code: "ArrowUp" },
  arrowdown: { key: "ArrowDown", code: "ArrowDown" },
  ".": { key: ".", code: "Period" },
  "\\": { key: "\\", code: "Backslash" },
  "/": { key: "/", code: "Slash" },
  " ": { key: " ", code: "Space" },
};

/** A press of the keymap's as a browser reports it, Command or Control its command key. */
function pressOf(p: Press, apple: boolean): KeyboardEventInit {
  const letter = /^[a-z]$/.test(p.key) ? { key: p.key, code: `Key${p.key.toUpperCase()}` } : null;
  const reported = letter ?? REPORTED[p.key];
  if (!reported) throw new Error(`no report of "${p.key}": add it to REPORTED`);
  return {
    ...reported,
    ctrlKey: Boolean(p.mod) && !apple,
    metaKey: Boolean(p.mod) && apple,
    altKey: Boolean(p.alt),
    shiftKey: Boolean(p.shift),
  };
}

// EVERY PRESS A PAGE KEY BOUND WHILE TYPING ANSWERS IS CLAIMED, the table's
// whole list on a Mac and elsewhere: the sink is a field, where no other page
// key hears a press, so none of the dashboard's keys acts while the picture
// has the keyboard, and the keymap keeps the held browser's scope apart from
// every page's (`app/keymap.ts`). A row bound to a press the capture leaves
// to the browser, a character's or a paste's, fails here: unclaimed, or, as
// one of the four the frame binds while typing (bound here as the frame does),
// claimed by its own handler, which runs.
//
// Mutations: bind a row bound while typing to a paste's press, Mod+V, or to a
// character's.
test("every press a page key bound while typing answers is claimed", () => {
  const rows = KEYMAP.filter((row) => row.whileTyping && !layerScoped(row.scope));
  expect(rows.map((row) => row.id)).toContain("palette");
  for (const apple of [false, true]) {
    if (apple) onAMac();
    const { view, sink } = mount();
    for (const row of rows) {
      for (const p of row.presses) {
        const init = pressOf(p, apple);
        expect(press(sink, init), `${row.id} ${JSON.stringify(p)}, apple ${apple}`).toBe(true);
        fireEvent.keyUp(sink, init);
      }
    }
    for (const [id, chord] of Object.entries(chords)) {
      expect(chord, `${id}, apple ${apple}`).not.toHaveBeenCalled();
    }
    view.unmount();
  }
});

// A MAC'S COMMAND IS CONTROL on the box, whose Chromium runs on Linux, where
// a shortcut is Control's: Command A selects all there as it does here.
// Option, a Mac's way to type a character, types it.
//
// Mutation: send Command as Meta, and a Mac's shortcuts reach the page as the
// Super key.
test("Cmd is sent as Control on a Mac", () => {
  onAMac();
  const { sink, picture } = mount();
  expect(press(sink, { key: "a", code: "KeyA", metaKey: true })).toBe(true);
  expect(press(sink, { key: "Enter", code: "Enter", metaKey: true, shiftKey: true })).toBe(true);
  fireEvent.mouseDown(picture, { button: 0, detail: 1, clientX: 100, clientY: 50, metaKey: true });
  expect(press(sink, { key: "ß", code: "KeyS", altKey: true })).toBe(false);
  expect(edit(sink, "insertText", "ß")).toBe(true);
  expect(pushed).toEqual([
    [code("KeyA", ["Control"])],
    [key("Enter", ["Control", "Shift"])],
    [
      {
        kind: "mouse",
        action: "down",
        x: 200,
        y: 100,
        button: "left",
        clicks: 1,
        modifiers: ["Control"],
        frame: REF,
      },
    ],
    [text("ß", "typed")],
  ]);
});

// A MAC'S CARET AND DELETION CHORDS do on the box what they do on the Mac,
// whose Chromium on Linux binds them otherwise: each goes as the Linux chord
// doing the same, Shift beside an arrow kept and beside a deletion dropped,
// as a Mac reads it. A chord Linux has none for, and one of more modifiers,
// goes as the Mac's keys do elsewhere.
//
// Mutation: send Command with an arrow as Control's, and the caret moves a
// word on the box where the person meant the line's end; drop Shift beside an
// arrow, and a selection is never made; or keep it beside a deletion, and
// Shift with Delete cuts there, and Option with Shift and Backspace does
// nothing.
test("a Mac's caret and deletion chords go as Linux's that do the same", () => {
  onAMac();
  const { sink } = mount();
  const macChords: [string, KeyboardEventInit][] = [
    ["ArrowLeft", { metaKey: true }],
    ["ArrowRight", { metaKey: true, shiftKey: true }],
    ["ArrowUp", { metaKey: true }],
    ["ArrowDown", { metaKey: true, shiftKey: true }],
    ["ArrowLeft", { altKey: true }],
    ["ArrowRight", { altKey: true, shiftKey: true }],
    ["Backspace", { altKey: true }],
    ["Delete", { altKey: true }],
    ["Backspace", { metaKey: true }],
    ["Delete", { metaKey: true }],
    ["ArrowUp", { altKey: true }],
    ["Delete", { shiftKey: true }],
    ["Backspace", { shiftKey: true }],
    ["Backspace", { altKey: true, shiftKey: true }],
    ["Delete", { altKey: true, shiftKey: true }],
    ["Backspace", { metaKey: true, shiftKey: true }],
    ["ArrowLeft", { metaKey: true, altKey: true }],
  ];
  for (const [name, held] of macChords) {
    expect(press(sink, { key: name, code: name, ...held })).toBe(true);
  }
  expect(copies).toEqual([]);
  expect(pushed).toEqual([
    [key("Home")],
    [key("End", ["Shift"])],
    [key("Home", ["Control"])],
    [key("End", ["Control", "Shift"])],
    [key("ArrowLeft", ["Control"])],
    [key("ArrowRight", ["Control", "Shift"])],
    [key("Backspace", ["Control"])],
    [key("Delete", ["Control"])],
    [key("Backspace", ["Control", "Shift"])],
    [key("Delete", ["Control"])],
    [key("ArrowUp", ["Alt"])],
    [key("Delete")],
    [key("Backspace")],
    [key("Backspace", ["Control"])],
    [key("Delete", ["Control"])],
    [key("Backspace", ["Control", "Shift"])],
    [key("ArrowLeft", ["Alt", "Control"])],
  ]);

  // Off a Mac, the same keys go as they are.
  delete (navigator as { platform?: string }).platform;
  pushed = [];
  expect(press(sink, { key: "ArrowLeft", code: "ArrowLeft", altKey: true })).toBe(true);
  expect(press(sink, { key: "Backspace", code: "Backspace", metaKey: true })).toBe(true);
  expect(pushed).toEqual([[key("ArrowLeft", ["Alt"])], [key("Backspace", ["Meta"])]]);
});

// A MAC'S OTHER BINDINGS WHOSE SHIFT FORM IS THEIR OWN do on the box what they
// do on the Mac: Shift+Home and End select to the text's ends (Linux's
// Control+Shift+Home and End), Home and End alone, which scroll a Mac's field
// leaving its caret, going as themselves; Option+Page Up and Down move the
// caret a page, Shift or not (Linux's Page Up and Down); and Shift+Option+Up
// and Down go by the paragraph (Linux's Control+Shift+Up and Down), Option+Up
// and Down alone going as themselves, which the box scrolls a page for and
// pages bind. Page Up and Down go as themselves, and off a Mac each as pressed.
//
// Mutation: read a binding's Shift form as its own with Shift added, and
// Shift+Home selects to the line's start; drop Option+Page Up's binding; or
// play Option+Up alone as a move, and a page jumps to its top.
test("a Mac's other bindings go as Linux's chords doing the same, their Shift form their own", () => {
  onAMac();
  const { sink } = mount();
  const bindings: [string, KeyboardEventInit, ReturnType<typeof key>][] = [
    ["Home", {}, key("Home")],
    ["Home", { shiftKey: true }, key("Home", ["Control", "Shift"])],
    ["End", {}, key("End")],
    ["End", { shiftKey: true }, key("End", ["Control", "Shift"])],
    ["PageUp", { altKey: true }, key("PageUp")],
    ["PageUp", { altKey: true, shiftKey: true }, key("PageUp")],
    ["PageDown", { altKey: true }, key("PageDown")],
    ["PageDown", { altKey: true, shiftKey: true }, key("PageDown")],
    ["ArrowUp", { altKey: true }, key("ArrowUp", ["Alt"])],
    ["ArrowUp", { altKey: true, shiftKey: true }, key("ArrowUp", ["Control", "Shift"])],
    ["ArrowDown", { altKey: true }, key("ArrowDown", ["Alt"])],
    ["ArrowDown", { altKey: true, shiftKey: true }, key("ArrowDown", ["Control", "Shift"])],
    ["PageUp", {}, key("PageUp")],
    ["PageDown", { shiftKey: true }, key("PageDown", ["Shift"])],
  ];
  for (const [name, held, sent] of bindings) {
    pushed = [];
    const claimed = press(sink, { key: name, code: name, ...held });
    expect({ name, held, claimed, pushed }).toEqual({
      name,
      held,
      claimed: true,
      pushed: [[sent]],
    });
  }
  expect(copies).toEqual([]);

  delete (navigator as { platform?: string }).platform;
  pushed = [];
  press(sink, { key: "Home", code: "Home", shiftKey: true });
  press(sink, { key: "ArrowUp", code: "ArrowUp", altKey: true, shiftKey: true });
  press(sink, { key: "PageUp", code: "PageUp", altKey: true, shiftKey: true });
  expect(pushed).toEqual([
    [key("Home", ["Shift"])],
    [key("ArrowUp", ["Alt", "Shift"])],
    [key("PageUp", ["Alt", "Shift"])],
  ]);
});

// A MAC'S BINDING GOES WITH WHEN ITS KEY WENT DOWN, as its DOM event says,
// whatever Linux chord it goes as, a named key's (Shift+Home, Option+Page Up,
// Shift+Option+Up) as a letter's (Control+A): the outbox counts a busy page's
// wait to read it from there.
//
// Mutation: push a binding's chord with no instant, or with the one its
// handler runs at, and its batch dates from nothing the person did.
test("a Mac's binding goes with when its key went down", () => {
  onAMac();
  const { sink } = mount();
  const bindings: [number, KeyboardEventInit, ReturnType<typeof key>][] = [
    [5, { key: "Home", code: "Home", shiftKey: true }, key("Home", ["Control", "Shift"])],
    [9, { key: "PageUp", code: "PageUp", altKey: true }, key("PageUp")],
    [
      14,
      { key: "ArrowUp", code: "ArrowUp", altKey: true, shiftKey: true },
      key("ArrowUp", ["Control", "Shift"]),
    ],
    [20, { key: "a", code: "KeyA", ctrlKey: true }, key("Home")],
  ];
  for (const [ms, held] of bindings) fireEvent(sink, at(createEvent.keyDown(sink, held), ms));
  expect(pushed).toEqual(bindings.map(([, , sent]) => [sent]));
  expect(instants).toEqual([5, 9, 14, 20]);
});

// A MAC'S CONTROL BINDINGS, after Emacs's, do on the box what they do on the
// Mac, though the box's Chromium on Linux binds them otherwise (Control+A
// selects all, B bolds, V pastes) or not at all: each goes as the Linux chord
// doing the same, and none through the clipboard. Each is pressed with Shift
// too: Shift goes with the Linux chord where the Mac's Shift form extends the
// selection, is dropped where the Mac reads it as the same, and the chord goes
// as its keys where the Mac binds nothing to it. Off a Mac, Control's chords
// are Linux's own.
//
// Mutation: read a Mac's Control as Command, and each goes as its keys, V
// pasting; change any binding's Shift form, and its pair goes red; or look the
// bindings up off a Mac, and Control+A selects nothing there.
test("a Mac's Control bindings go as Linux's chords that do the same", () => {
  onAMac();
  const { sink } = mount();
  type Sent = ReturnType<typeof key> | ReturnType<typeof code>;
  // The key pressed under Control, what goes for it, and what goes with Shift held too.
  const bindings: [{ key: string; code: string; altKey?: boolean }, Sent, Sent][] = [
    [{ key: "a", code: "KeyA" }, key("Home"), key("Home", ["Shift"])],
    [{ key: "e", code: "KeyE" }, key("End"), key("End", ["Shift"])],
    [{ key: "b", code: "KeyB" }, key("ArrowLeft"), key("ArrowLeft", ["Shift"])],
    [{ key: "f", code: "KeyF" }, key("ArrowRight"), key("ArrowRight", ["Shift"])],
    [{ key: "p", code: "KeyP" }, key("ArrowUp"), key("ArrowUp", ["Shift"])],
    [{ key: "n", code: "KeyN" }, key("ArrowDown"), key("ArrowDown", ["Shift"])],
    [{ key: "v", code: "KeyV" }, key("PageDown"), key("PageDown", ["Shift"])],
    [{ key: "h", code: "KeyH" }, key("Backspace"), code("KeyH", ["Control", "Shift"])],
    [{ key: "d", code: "KeyD" }, key("Delete"), code("KeyD", ["Control", "Shift"])],
    [{ key: "ArrowLeft", code: "ArrowLeft" }, key("Home"), key("Home", ["Shift"])],
    [{ key: "ArrowRight", code: "ArrowRight" }, key("End"), key("End", ["Shift"])],
    [{ key: "ArrowUp", code: "ArrowUp" }, key("PageUp"), key("PageUp")],
    [{ key: "ArrowDown", code: "ArrowDown" }, key("PageDown"), key("PageDown")],
    [{ key: "Backspace", code: "Backspace" }, key("Backspace"), key("Backspace")],
    [
      { key: "∫", code: "KeyB", altKey: true },
      key("ArrowLeft", ["Control"]),
      key("ArrowLeft", ["Control", "Shift"]),
    ],
    [
      { key: "ƒ", code: "KeyF", altKey: true },
      key("ArrowRight", ["Control"]),
      key("ArrowRight", ["Control", "Shift"]),
    ],
    [
      { key: "Backspace", code: "Backspace", altKey: true },
      key("Backspace", ["Control"]),
      key("Backspace", ["Control"]),
    ],
  ];
  for (const [held, plain, shifted] of bindings) {
    pushed = [];
    const typed = held.key.length === 1 ? held.key.toUpperCase() : held.key;
    const claimed = [
      press(sink, { ...held, ctrlKey: true }),
      press(sink, { ...held, key: typed, ctrlKey: true, shiftKey: true }),
    ];
    expect({ held, claimed, pushed }).toEqual({
      held,
      claimed: [true, true],
      pushed: [[plain], [shifted]],
    });
  }
  expect(copies).toEqual([]);

  delete (navigator as { platform?: string }).platform;
  pushed = [];
  expect(press(sink, { key: "a", code: "KeyA", ctrlKey: true })).toBe(true);
  expect(press(sink, { key: "ArrowUp", code: "ArrowUp", ctrlKey: true, shiftKey: true })).toBe(
    true,
  );
  expect(press(sink, { key: "v", code: "KeyV", ctrlKey: true })).toBe(false);
  expect(pushed).toEqual([[code("KeyA", ["Control"])], [key("ArrowUp", ["Control", "Shift"])]]);
});

// EVERY OTHER CONTROL CHORD ON A MAC GOES AS ITS KEYS, so the page hears the
// chord pressed, as a web terminal hears Control+C: a Mac copies, cuts and
// pastes with Command, so its Control+C and X are not the clipboard's, nor is
// Control with Option, Shift and V. So go the bindings Linux has no chord for
// (kill and yank, transpose, open line, centre), chords the Mac binds nothing
// to, and Control with Command, bound to no caret or text there. Command's
// chords are the clipboard's, Control held or not, and so is Control+Insert.
//
// Mutation: read a Mac's Control+C as Command's, and a terminal's interrupt
// copies instead; drop a chord Linux has no binding for, and the page never
// hears it; or read Command with Control as Control's, and its V plays the
// box's own paste.
test("a Mac's other Control chords go as their keys, its clipboard's being Command's and Insert's", () => {
  onAMac();
  const { sink } = mount();
  const keys: [KeyboardEventInit & { code: string }, BrowserModifier[]][] = [
    [{ key: "c", code: "KeyC", ctrlKey: true }, ["Control"]],
    [{ key: "x", code: "KeyX", ctrlKey: true }, ["Control"]],
    [{ key: "k", code: "KeyK", ctrlKey: true }, ["Control"]],
    [{ key: "y", code: "KeyY", ctrlKey: true }, ["Control"]],
    [{ key: "t", code: "KeyT", ctrlKey: true }, ["Control"]],
    [{ key: "o", code: "KeyO", ctrlKey: true }, ["Control"]],
    [{ key: "l", code: "KeyL", ctrlKey: true }, ["Control"]],
    [{ key: "z", code: "KeyZ", ctrlKey: true }, ["Control"]],
    [
      { key: "◊", code: "KeyV", ctrlKey: true, altKey: true, shiftKey: true },
      ["Alt", "Control", "Shift"],
    ],
    [{ key: "a", code: "KeyA", ctrlKey: true, metaKey: true }, ["Control"]],
  ];
  const claimed = keys.map(([held]) => press(sink, held));
  claimed.push(press(sink, { key: "ArrowLeft", code: "ArrowLeft", ctrlKey: true, metaKey: true }));
  claimed.push(press(sink, { key: "Delete", code: "Delete", ctrlKey: true }));
  expect(claimed).toEqual([...keys.map(() => true), true, true]);
  expect(copies).toEqual([]);
  expect(pushed).toEqual([
    ...keys.map(([held, modifiers]) => [code(held.code, modifiers)]),
    [key("ArrowLeft", ["Control"])],
    [key("Delete", ["Control"])],
  ]);

  pushed = [];
  const clipboard = [
    press(sink, { key: "c", code: "KeyC", metaKey: true }),
    press(sink, { key: "x", code: "KeyX", metaKey: true, ctrlKey: true }),
    press(sink, { key: "v", code: "KeyV", metaKey: true, ctrlKey: true }),
    press(sink, { key: "Insert", code: "Insert", ctrlKey: true }),
  ];
  expect(clipboard).toEqual([true, true, false, true]);
  expect(copies).toEqual([[], [code("KeyX", ["Control"])], []]);
  expect(pushed).toEqual([]);
});

// A MAC'S CONTROL-CLICK IS ITS SECONDARY CLICK: its browser reports the main
// button under Control and opens a context menu for it, which Chromium on
// Linux opens for the right button alone, the main one under Control opening a
// link in a new tab there. It goes as the right button, Control held as the
// Mac's own context menu event says, Command held too or not, and its let go
// as the right's, though Control went up first. Under Command alone, and off a
// Mac, the main button is the left.
//
// Mutation: send a Mac's Control-click as the left button, and a link opens in
// a new tab where the person asked for its menu; or read a let go by its own
// modifiers, and the right button stays down in the page.
test("a Mac's Control-click goes as the right button", () => {
  onAMac();
  const { picture } = mount();
  const at = { clientX: 100, clientY: 50, button: 0 };
  const mouse = (action: string, button: string, modifiers?: BrowserModifier[]) => ({
    kind: "mouse",
    action,
    x: 200,
    y: 100,
    button,
    ...(action === "down" ? { clicks: 1 } : {}),
    ...(modifiers ? { modifiers } : {}),
    frame: REF,
  });
  fireEvent.mouseDown(picture, { ...at, detail: 1, ctrlKey: true });
  fireEvent.mouseUp(picture, at);
  fireEvent.mouseDown(picture, { ...at, detail: 1, ctrlKey: true, metaKey: true });
  fireEvent.mouseUp(picture, { ...at, ctrlKey: true, metaKey: true });
  fireEvent.mouseDown(picture, { ...at, detail: 1, metaKey: true });
  fireEvent.mouseUp(picture, { ...at, metaKey: true });
  delete (navigator as { platform?: string }).platform;
  fireEvent.mouseDown(picture, { ...at, detail: 1, ctrlKey: true });
  fireEvent.mouseUp(picture, { ...at, ctrlKey: true });
  expect(pushed).toEqual([
    [mouse("down", "right", ["Control"])],
    [mouse("up", "right")],
    [mouse("down", "right", ["Control"])],
    [mouse("up", "right", ["Control"])],
    [mouse("down", "left", ["Control"])],
    [mouse("up", "left", ["Control"])],
    [mouse("down", "left", ["Control"])],
    [mouse("up", "left", ["Control"])],
  ]);
});

// OFF A MAC, Alt with a letter is a shortcut, sent by the key's place, and
// AltGr, which Windows reports as Control and Alt together, types its
// character: a German `@` reaches the page as `@`, not as Control+Alt+Q.
//
// Mutation: read AltGr as the two modifiers it reports, and `@` never types.
test("Alt with a letter is a shortcut off a Mac, and AltGr types its character", () => {
  const { sink } = mount();
  expect(press(sink, { key: "s", code: "KeyS", altKey: true })).toBe(true);
  expect(press(sink, { key: "a", code: "KeyA", metaKey: true })).toBe(true);
  const altGr = { key: "@", code: "KeyQ", ctrlKey: true, altKey: true, modifierAltGraph: true };
  expect(press(sink, altGr)).toBe(false);
  expect(edit(sink, "insertText", "@")).toBe(true);
  expect(pushed).toEqual([[code("KeyS", ["Alt"])], [code("KeyA", ["Meta"])], [text("@", "typed")]]);
});

// A MAC HAS NO ALTGR, though Firefox there reports Option as one: a chord
// with Option goes as in Safari and Chrome there, Control+Option+B and F by
// the word, Control+Option+Shift+V and Command+Option+J as their keys, and
// Option alone types its character.
//
// Mutation: read AltGr on a Mac, and in Firefox there Control+Option+B never
// moves by the word and Command+Option's shortcuts are left to the browser.
test("a Mac's Option is no AltGr, though Firefox there reports it as one", () => {
  onAMac();
  const { sink } = mount();
  const option = { altKey: true, modifierAltGraph: true };
  const claimed = [
    press(sink, { key: "∫", code: "KeyB", ctrlKey: true, ...option }),
    press(sink, { key: "Ï", code: "KeyF", ctrlKey: true, shiftKey: true, ...option }),
    press(sink, { key: "◊", code: "KeyV", ctrlKey: true, shiftKey: true, ...option }),
    press(sink, { key: "∆", code: "KeyJ", metaKey: true, ...option }),
    press(sink, { key: "ß", code: "KeyS", ...option }),
  ];
  expect(edit(sink, "insertText", "ß")).toBe(true);
  expect(claimed).toEqual([true, true, true, true, false]);
  expect(copies).toEqual([]);
  expect(pushed).toEqual([
    [key("ArrowLeft", ["Control"])],
    [key("ArrowRight", ["Control", "Shift"])],
    [code("KeyV", ["Alt", "Control", "Shift"])],
    [code("KeyJ", ["Alt", "Control"])],
    [text("ß", "typed")],
  ]);
});

// A SHORTCUT GOES BY THE BOX'S KEY TYPING WHAT THE PERSON'S TYPED UNDER THE
// SHIFT HELD, the box's keyboard being a US layout: a US keyboard's each by its
// own place, Shift kept; another layout's by the US key typing its character, a
// German Control+- as Control+-, the keypad's where only it does; a keypad
// digit by its digit; the digit row by its place on every layout, whatever it
// types; another key by its place, and one with none nowhere. A Mac's Control+'
// goes as Quote's, Chrome there typing nothing for it; punctuation typed, text.
//
// Mutation: read punctuation by its place alone, and a German Control+- goes as
// Control+/; the digit row by its character, and AZERTY's Control+3 and 4 both
// go as Control+'; skip the own key, and the keypad's minus goes as the main
// one; or match either Shift, and a French Control+: goes as Control+;.
test("a shortcut goes by the box's key typing what the person's key typed", () => {
  const { sink } = mount();
  const shortcuts: [KeyboardEventInit & { code: string }, ReturnType<typeof code> | null][] = [
    // A US keyboard's.
    [{ key: "/", code: "Slash", ctrlKey: true }, code("Slash", ["Control"])],
    [
      { key: "?", code: "Slash", ctrlKey: true, shiftKey: true },
      code("Slash", ["Control", "Shift"]),
    ],
    [{ key: "[", code: "BracketLeft", ctrlKey: true }, code("BracketLeft", ["Control"])],
    [{ key: "\\", code: "Backslash", ctrlKey: true }, code("Backslash", ["Control"])],
    [{ key: "'", code: "Quote", ctrlKey: true }, code("Quote", ["Control"])],
    [{ key: "`", code: "Backquote", ctrlKey: true }, code("Backquote", ["Control"])],
    [{ key: "=", code: "Equal", ctrlKey: true }, code("Equal", ["Control"])],
    [{ key: " ", code: "Space", ctrlKey: true }, code("Space", ["Control"])],
    [{ key: ".", code: "Period", altKey: true }, code("Period", ["Alt"])],
    [{ key: ",", code: "Comma", metaKey: true }, code("Comma", ["Meta"])],
    [
      { key: "*", code: "Digit8", ctrlKey: true, shiftKey: true },
      code("Digit8", ["Control", "Shift"]),
    ],
    [{ key: "+", code: "NumpadAdd", ctrlKey: true }, code("NumpadAdd", ["Control"])],
    [{ key: "-", code: "NumpadSubtract", ctrlKey: true }, code("NumpadSubtract", ["Control"])],
    [{ key: "/", code: "NumpadDivide", ctrlKey: true }, code("NumpadDivide", ["Control"])],
    [{ key: "7", code: "Numpad7", ctrlKey: true }, code("Digit7", ["Control"])],
    [{ key: ".", code: "NumpadDecimal", ctrlKey: true }, code("Period", ["Control"])],
    // A German keyboard's - and +, and its ü, which no US key types; its digit row's " and /.
    [{ key: "-", code: "Slash", ctrlKey: true }, code("Minus", ["Control"])],
    [{ key: "+", code: "BracketRight", ctrlKey: true }, code("NumpadAdd", ["Control"])],
    [{ key: "ü", code: "BracketLeft", ctrlKey: true }, code("BracketLeft", ["Control"])],
    [
      { key: '"', code: "Digit2", ctrlKey: true, shiftKey: true },
      code("Digit2", ["Control", "Shift"]),
    ],
    [
      { key: "/", code: "Digit7", ctrlKey: true, shiftKey: true },
      code("Digit7", ["Control", "Shift"]),
    ],
    // A French keyboard's comma where US has M; its digit row's ", ' and _; its colon where US
    // has a period, which US types only under Shift.
    [{ key: ",", code: "KeyM", ctrlKey: true }, code("Comma", ["Control"])],
    [{ key: '"', code: "Digit3", ctrlKey: true }, code("Digit3", ["Control"])],
    [{ key: "'", code: "Digit4", ctrlKey: true }, code("Digit4", ["Control"])],
    [{ key: "_", code: "Digit8", ctrlKey: true }, code("Digit8", ["Control"])],
    [{ key: ":", code: "Period", ctrlKey: true }, code("Period", ["Control"])],
    // A British backslash.
    [{ key: "\\", code: "IntlBackslash", ctrlKey: true }, code("Backslash", ["Control"])],
    // A key typing nothing a US key types under the Shift held, with no place there.
    [{ key: "§", code: "IntlBackslash", ctrlKey: true }, null],
    [{ key: "<", code: "IntlBackslash", ctrlKey: true }, null],
  ];
  for (const [held, sent] of shortcuts) {
    pushed = [];
    const claimed = press(sink, held);
    expect({ held, claimed, pushed }).toEqual({
      held,
      claimed: true,
      pushed: sent ? [[sent]] : [],
    });
  }

  pushed = [];
  expect(press(sink, { key: "/", code: "Slash" })).toBe(false);
  expect(edit(sink, "insertText", "/")).toBe(true);
  expect(press(sink, { key: "?", code: "Slash", shiftKey: true })).toBe(false);
  expect(edit(sink, "insertText", "?")).toBe(true);
  expect(pushed).toEqual([[text("/", "typed")], [text("?", "typed")]]);

  onAMac();
  pushed = [];
  expect(press(sink, { key: "'", code: "Quote", ctrlKey: true })).toBe(true);
  expect(press(sink, { key: "/", code: "Slash", metaKey: true })).toBe(true);
  expect(press(sink, { key: "÷", code: "Slash", metaKey: true, altKey: true })).toBe(true);
  expect(press(sink, { key: "*", code: "Digit8", metaKey: true, shiftKey: true })).toBe(true);
  expect(pushed).toEqual([
    [code("Quote", ["Control"])],
    [code("Slash", ["Control"])],
    [code("Slash", ["Alt", "Control"])],
    [code("Digit8", ["Control", "Shift"])],
  ]);
});

// A SHORTCUT ON PUNCTUATION, SPACE OR THE KEYPAD GOES WITH WHEN ITS KEY WENT
// DOWN, as its DOM event says, as a letter's does, whichever key of the box's
// it goes as: the outbox counts a busy page's wait to read it from there.
//
// Mutation: push a shortcut with no instant, or with the one its handler runs
// at, and its batch dates from nothing the person did.
test("a shortcut on punctuation, Space or the keypad goes with when its key went down", () => {
  const { sink } = mount();
  const shortcuts: [number, KeyboardEventInit, ReturnType<typeof code>][] = [
    [5, { key: "/", code: "Slash", ctrlKey: true }, code("Slash", ["Control"])],
    [9, { key: " ", code: "Space", ctrlKey: true }, code("Space", ["Control"])],
    [14, { key: "+", code: "NumpadAdd", ctrlKey: true }, code("NumpadAdd", ["Control"])],
    // A German keyboard's minus, on the key US has its slash on.
    [20, { key: "-", code: "Slash", ctrlKey: true }, code("Minus", ["Control"])],
  ];
  for (const [ms, held] of shortcuts) fireEvent(sink, at(createEvent.keyDown(sink, held), ms));
  expect(pushed).toEqual(shortcuts.map(([, , sent]) => [sent]));
  expect(instants).toEqual([5, 9, 14, 20]);
});

// SPACE IS A CHARACTER, typed as one: its key is left to the sink, which
// commits it as text, as every other character the person types. The box
// presses each as its key where the focus takes keys alone, so it scrolls a
// page the person let their typing into.
//
// Mutation: claim a character's key, and the browser never types it.
test("Space goes as text", () => {
  const { sink } = mount();
  expect(press(sink, { key: " ", code: "Space" })).toBe(false);
  expect(edit(sink, "insertText", " ")).toBe(true);
  expect(press(sink, { key: "a", code: "KeyA" })).toBe(false);
  expect(edit(sink, "insertText", "a")).toBe(true);
  expect(pushed).toEqual([[text(" ", "typed")], [text("a", "typed")]]);
  expect(sink.value).toBe("");
});

// A SPACE TYPED UNDER SHIFT SAYS SHIFT, alone in its text, since Shift
// changes no space's text but what a page reads of its key: under Shift it
// scrolls back up. Only the space committed by a key pressed under Shift says
// it: a letter under Shift goes as the text Shift made of it, a plain space
// as itself, an edit that commits more than the space as its text, and a
// space an edit commits with no key gone down for it (a phone's) is plain, as
// is one after a Shift+Space the capture sends as a shortcut (Control held),
// and a plain Space's after one an input method took, committing nothing.
//
// Mutation: send a space under Shift as a plain one; say Shift on whatever
// its key commits; mark a key the capture claims; keep the mark past the
// edit it was for, or the next key.
test("a space typed under Shift says Shift, and no other text does", () => {
  const { sink } = mount();
  const shiftSpace = { kind: "text", text: " ", source: "typed", modifiers: ["Shift"] };
  expect(press(sink, { key: "Shift", code: "ShiftLeft", shiftKey: true })).toBe(true);
  expect(press(sink, { key: " ", code: "Space", shiftKey: true })).toBe(false);
  expect(edit(sink, "insertText", " ")).toBe(true);
  expect(press(sink, { key: "J", code: "KeyJ", shiftKey: true })).toBe(false);
  expect(edit(sink, "insertText", "J")).toBe(true);
  expect(press(sink, { key: " ", code: "Space" })).toBe(false);
  expect(edit(sink, "insertText", " ")).toBe(true);
  expect(press(sink, { key: " ", code: "Space", shiftKey: true })).toBe(false);
  expect(edit(sink, "insertText", ". ")).toBe(true);
  expect(press(sink, { key: " ", code: "Space", shiftKey: true })).toBe(false);
  expect(edit(sink, "insertText", " ")).toBe(true);
  expect(edit(sink, "insertText", " ")).toBe(true);
  expect(press(sink, { key: " ", code: "Space", shiftKey: true, ctrlKey: true })).toBe(true);
  expect(edit(sink, "insertText", " ")).toBe(true);
  expect(press(sink, { key: " ", code: "Space", shiftKey: true })).toBe(false);
  expect(press(sink, { key: " ", code: "Space" })).toBe(false);
  expect(edit(sink, "insertText", " ")).toBe(true);
  expect(pushed).toEqual([
    [shiftSpace],
    [text("J", "typed")],
    [text(" ", "typed")],
    [text(". ", "typed")],
    [shiftSpace],
    [text(" ", "typed")],
    [code("Space", ["Control", "Shift"])],
    [text(" ", "typed")],
    [text(" ", "typed")],
  ]);
  expect(sink.value).toBe("");
});

// COPY, PASTE AND CUT cross between the person's clipboard and the page's:
// Mod+C asks the outbox for the page's selection within the key press, as a
// clipboard write must be; Mod+V is the browser's own paste, whose text goes
// as a paste, its line ends as line feeds and its other controls dropped; and
// Mod+X copies first, then cuts in the same batch. Mod+C is the C the
// person's layout types (Dvorak's), or the key where C sits where it types
// no Latin letter (a Russian layout's).
//
// Mutation: claim Mod+V, and the browser's paste never comes; send Mod+X as
// its key alone, and the cut text never reaches the clipboard; or read a
// shortcut by one of its letter and its place alone, and a layout's Mod+C
// copies nothing.
test("Mod+C copies, Mod+V pastes, and Mod+X cuts through copy", () => {
  const { sink } = mount();
  expect(press(sink, { key: "c", code: "KeyC", ctrlKey: true })).toBe(true);
  expect(copies).toEqual([[]]);
  expect(onCopy).toHaveBeenCalledWith(answer);
  expect(press(sink, { key: "v", code: "KeyV", ctrlKey: true })).toBe(false);
  const clipboardData = {
    getData: (type: string) => (type === "text/plain" ? "one\r\ntwo\u0007" : ""),
  };
  expect(fireEvent.paste(sink, { clipboardData })).toBe(false);
  expect(press(sink, { key: "x", code: "KeyX", ctrlKey: true })).toBe(true);
  expect(copies).toEqual([[], [code("KeyX", ["Control"])]]);
  expect(press(sink, { key: "C", code: "KeyC", ctrlKey: true, shiftKey: true })).toBe(true);
  expect(press(sink, { key: "c", code: "KeyI", ctrlKey: true })).toBe(true);
  expect(press(sink, { key: "с", code: "KeyC", ctrlKey: true })).toBe(true);
  expect(copies).toEqual([[], [code("KeyX", ["Control"])], [], []]);
  expect(onCopy).toHaveBeenCalledTimes(4);
  expect(pushed).toEqual([[text("one\ntwo", "paste")], [code("KeyC", ["Control", "Shift"])]]);
});

// THE BOX'S OTHER CLIPBOARD CHORDS GO AS THEIR MOD FORMS DO, since as their
// keys alone the box would copy into its own clipboard or paste out of it,
// never the person's: Control+Insert copies as Mod+C, Shift+Delete cuts as
// Mod+X with its own keys, and Shift+Insert is the browser's paste, as Mod+V,
// Mod+Shift+V and a Mac's Option+Shift+Command+V are, Command going as
// Control. A Mac's Shift+Delete deletes forward, and an Insert or a Delete
// the box binds to no clipboard goes as itself.
//
// Mutation: send Shift+Insert, Control+Insert or Shift+Delete as its keys,
// and the box's clipboard stands in for the person's; claim a Mac's paste, and
// it never comes; or match a chord loosely, and a key the box binds to no
// clipboard never reaches the page.
test("the box's other clipboard chords go as their Mod forms do, and a Mac's as its own", () => {
  const { sink } = mount();
  const beside: [string, KeyboardEventInit][] = [
    ["Insert", {}],
    ["Insert", { ctrlKey: true, shiftKey: true }],
    ["Delete", {}],
    ["Delete", { ctrlKey: true }],
    ["Delete", { ctrlKey: true, shiftKey: true }],
  ];
  for (const [name, held] of beside) {
    expect(press(sink, { key: name, code: name, ...held })).toBe(true);
  }
  expect(copies).toEqual([]);
  expect(pushed).toEqual([
    [key("Insert")],
    [key("Insert", ["Control", "Shift"])],
    [key("Delete")],
    [key("Delete", ["Control"])],
    [key("Delete", ["Control", "Shift"])],
  ]);

  const clipboardData = { getData: (type: string) => (type === "text/plain" ? "one" : "") };
  const platforms = [
    {
      platform: "elsewhere",
      mod: { ctrlKey: true },
      claimed: [true, true, false, false, true],
      copies: [[], [key("Delete", ["Shift"])]],
      pushed: [[code("KeyV", ["Alt", "Control", "Shift"])], [text("one", "paste")]],
    },
    {
      platform: "a Mac",
      mod: { metaKey: true },
      claimed: [true, true, false, false, false],
      copies: [[]],
      pushed: [[key("Delete")], [text("one", "paste")]],
    },
  ];
  for (const { platform, mod, ...want } of platforms) {
    if (platform === "a Mac") onAMac();
    pushed = [];
    copies = [];
    const claimed = [
      press(sink, { key: "Insert", code: "Insert", ...mod }),
      press(sink, { key: "Delete", code: "Delete", shiftKey: true }),
      press(sink, { key: "Insert", code: "Insert", shiftKey: true }),
      press(sink, { key: "V", code: "KeyV", shiftKey: true, ...mod }),
      press(sink, { key: "\u25ca", code: "KeyV", altKey: true, shiftKey: true, ...mod }),
    ];
    fireEvent.paste(sink, { clipboardData });
    expect({ platform, claimed, copies, pushed }).toEqual({ platform, ...want });
  }
});

// THE BROWSER'S OWN COPY AND CUT go as Mod+C and Mod+X do, its Edit menu's or
// a keyboard's Copy and Cut keys, offered over the sink's caret: the sink
// cancels beforecopy and beforecut, by which Safari's menu enables them where
// nothing is selected, and claims each copy and cut, so no browser copies or
// takes out the sink's own words, nor Safari beeps for its caret.
//
// Mutation: drop either listener, and the menu's Copy copies nothing; leave
// beforecopy uncancelled, and Safari greys Copy out; leave a copy unclaimed;
// or cut with no keys after the copy, and the page keeps what the person cut.
test("the browser's own Copy and Cut go as Mod+C and Mod+X do, offered over the sink's caret", () => {
  const { sink } = mount();
  const before = (type: string) =>
    !sink.dispatchEvent(new Event(type, { bubbles: true, cancelable: true }));
  expect([before("beforecopy"), before("beforecut")]).toEqual([true, true]);
  expect([fireEvent.copy(sink), fireEvent.cut(sink)]).toEqual([false, false]);
  expect(copies).toEqual([[], [code("KeyX", ["Control"])]]);
  expect(onCopy).toHaveBeenCalledTimes(2);
  expect(pushed).toEqual([]);
});

// A COPY OR A CUT GOES WITH WHEN THE PERSON ASKED FOR IT: Mod+C's and Mod+X's
// with their key's press; the browser's own, each claimed, with the press of
// the Copy or Cut key it was made on, since a browser stamps the copy only as
// it makes it, after any wait to read the key; and the Edit menu's, made on no
// key, with its own.
//
// Mutation: copy with no instant, or with the one the handler runs at; or take
// a Copy or Cut key's by the event it made, and the wait to read it goes
// uncounted.
test("a copy or a cut goes with when the person asked for it", () => {
  const { sink } = mount();
  const down = (ms: number, init: KeyboardEventInit) =>
    !fireEvent(sink, at(createEvent.keyDown(sink, init), ms));
  const up = (ms: number, init: KeyboardEventInit) =>
    fireEvent(sink, at(createEvent.keyUp(sink, init), ms));
  const copy = (ms: number) => !fireEvent(sink, at(createEvent.copy(sink), ms));
  const cut = (ms: number) => !fireEvent(sink, at(createEvent.cut(sink), ms));
  const copyKey = { key: "Copy", code: "Copy" };
  const cutKey = { key: "Cut", code: "Cut" };

  expect([
    down(5, { key: "c", code: "KeyC", ctrlKey: true }),
    down(8, { key: "x", code: "KeyX", ctrlKey: true }),
  ]).toEqual([true, true]);
  expect([down(10, copyKey), copy(16)]).toEqual([false, true]);
  up(17, copyKey);
  expect([down(20, cutKey), cut(27)]).toEqual([false, true]);
  up(28, cutKey);
  expect([copy(30), cut(35)]).toEqual([true, true]);
  const x = code("KeyX", ["Control"]);
  expect(copies).toEqual([[], [x], [], [x], [], [x]]);
  expect(instants).toEqual([5, 8, 10, 20, 30, 35]);
});

// AN INPUT METHOD'S WORDS GO ONCE, AT ITS COMMIT, never a keystroke of the
// composing: Safari commits before the Enter that chose the words, which it
// reports as 229; Chrome reports the Enter composing; and a phone's keyboard
// reports each key as 229, saying only through `beforeinput` what it did.
//
// Mutation: skip only a key flagged composing, and Safari's committing Enter
// reaches the page; or send a composition's update, and a word goes as each
// of its keystrokes.
test("an input method's composition is sent once, on its commit", () => {
  const { sink } = mount();
  const recorded: { browser: string; run: () => void; sent: unknown[][] }[] = [
    {
      browser: "Safari",
      run: () => {
        fireEvent.compositionStart(sink, { data: "" });
        press(sink, { key: "n", code: "KeyN", keyCode: 229, isComposing: true });
        fireEvent.compositionUpdate(sink, { data: "に" });
        sink.value = "日本";
        fireEvent.compositionUpdate(sink, { data: "日本" });
        fireEvent.compositionEnd(sink, { data: "日本" });
        expect(press(sink, { key: "Enter", code: "Enter", keyCode: 229 })).toBe(false);
        fireEvent.keyUp(sink, { key: "Enter", code: "Enter", keyCode: 13 });
      },
      sent: [[text("日本", "ime")]],
    },
    {
      browser: "Chrome",
      run: () => {
        fireEvent.compositionStart(sink, { data: "" });
        sink.value = "日本";
        fireEvent.compositionUpdate(sink, { data: "日本" });
        press(sink, { key: "Enter", code: "Enter", keyCode: 229, isComposing: true });
        fireEvent.compositionEnd(sink, { data: "日本" });
        fireEvent.keyUp(sink, { key: "Enter", code: "Enter", keyCode: 13 });
      },
      sent: [[text("日本", "ime")]],
    },
    {
      browser: "Android",
      run: () => {
        const unidentified = { key: "Unidentified", keyCode: 229 };
        press(sink, unidentified);
        fireEvent.compositionStart(sink, { data: "" });
        expect(edit(sink, "insertCompositionText", "h", true)).toBe(false);
        sink.value = "hi";
        fireEvent.compositionUpdate(sink, { data: "hi" });
        fireEvent.compositionEnd(sink, { data: "hi" });
        press(sink, unidentified);
        expect(edit(sink, "insertText", " ")).toBe(true);
        press(sink, unidentified);
        expect(edit(sink, "deleteContentBackward")).toBe(true);
        press(sink, unidentified);
        expect(edit(sink, "insertParagraph")).toBe(true);
      },
      sent: [[text("hi", "ime")], [text(" ", "typed")], [key("Backspace")], [key("Enter")]],
    },
  ];
  for (const { browser, run, sent } of recorded) {
    pushed = [];
    run();
    expect({ browser, pushed, left: sink.value }).toEqual({ browser, pushed: sent, left: "" });
  }
});

// A WHEEL SCROLLS THE PAGE AS FAR AS IT WOULD HERE: a line-mode wheel
// (Firefox's) by Blink's 40 px a line, a pixel one as it says and a page one
// by the viewport's height down and its width across, within the engine's
// bound; it is claimed only over the page, so elsewhere the dashboard scrolls.
//
// Mutation: scroll a line as a pixel, and Firefox's notch moves the page
// three pixels; or scroll a page across by its height.
test("a line-mode wheel scrolls 40 px a line", () => {
  const { picture } = mount();
  const at = { clientX: 100, clientY: 50 };
  expect(fireEvent.wheel(picture, { ...at, deltaMode: 1, deltaY: 3 })).toBe(false);
  expect(fireEvent.wheel(picture, { ...at, deltaMode: 0, deltaX: -12.5 })).toBe(false);
  expect(fireEvent.wheel(picture, { ...at, deltaMode: 2, deltaY: 1, shiftKey: true })).toBe(false);
  expect(fireEvent.wheel(picture, { ...at, deltaMode: 2, deltaX: -1 })).toBe(false);
  expect(fireEvent.wheel(picture, { ...at, deltaMode: 1, deltaY: 1_000 })).toBe(false);
  expect(fireEvent.wheel(picture, { clientX: 100, clientY: 450, deltaY: 3 })).toBe(true);
  accepting = false;
  expect(fireEvent.wheel(picture, { ...at, deltaY: 3 })).toBe(true);
  const wheel = (dx: number, dy: number, modifiers?: BrowserModifier[]) => ({
    kind: "wheel",
    x: 200,
    y: 100,
    dx,
    dy,
    ...(modifiers ? { modifiers } : {}),
    frame: REF,
  });
  expect(pushed).toEqual([
    [wheel(0, 120)],
    [wheel(-12.5, 0)],
    [wheel(0, 800, ["Shift"])],
    [wheel(-1280, 0)],
    [wheel(0, BROWSER_WHEEL_MAX)],
  ]);
});

// A FINGER TAPS AS THE MOUSE EVENTS ITS BROWSER MAKES OF A TAP SAY, and one
// dragged past a tap scrolls the page instead, by the page's pixels it moved
// over and at the point under it, so the page follows the finger. A second
// finger, which pinches the dashboard, scrolls nothing, nor does one let go
// or taken by the browser.
//
// Mutations: scroll from a finger's first move, within a tap; scroll against
// the finger; scroll by every finger, or by one the browser took.
test("a finger dragged past a tap scrolls the page with it, and a tap scrolls nothing", () => {
  const { picture } = mount();
  // jsdom knows of a mouse alone, and refuses to capture a finger.
  Object.assign(picture, { setPointerCapture: () => {} });
  const finger = { pointerId: 9, pointerType: "touch", isPrimary: true };
  const second = { pointerId: 10, pointerType: "touch", isPrimary: false };
  fireEvent.pointerDown(picture, { ...finger, clientX: 100, clientY: 300 });
  fireEvent.pointerMove(picture, { ...finger, clientX: 100, clientY: 285 });
  fireEvent.pointerUp(picture, { ...finger, clientX: 100, clientY: 285 });
  expect(pushed).toEqual([]);

  fireEvent.pointerDown(picture, { ...finger, clientX: 100, clientY: 300 });
  fireEvent.pointerMove(picture, { ...finger, clientX: 100, clientY: 280 });
  fireEvent.pointerMove(picture, { ...finger, clientX: 90, clientY: 230 });
  fireEvent.pointerDown(picture, { ...second, clientX: 300, clientY: 300 });
  fireEvent.pointerMove(picture, { ...second, clientX: 300, clientY: 200 });
  fireEvent.pointerCancel(picture, { ...finger, clientX: 90, clientY: 230 });
  fireEvent.pointerMove(picture, { ...finger, clientX: 90, clientY: 100 });
  // The page's pixels, as the mapping reckons them, to within a thousandth.
  const scrolled = pushed.map((events) =>
    events.map((e) =>
      e.kind === "wheel"
        ? { ...e, x: round(e.x), y: round(e.y), dx: round(e.dx), dy: round(e.dy) }
        : e,
    ),
  );
  const wheel = (x: number, y: number, dx: number, dy: number) => ({
    kind: "wheel",
    x,
    y,
    dx,
    dy,
    frame: REF,
  });
  expect(scrolled).toEqual([[wheel(200, 560, 0, 40)], [wheel(180, 460, 20, 100)]]);
});

const round = (n: number) => Math.round(n * 1000) / 1000;

// ESCAPE IS THE PAGE'S UNLESS HELD: let go within 2 s it reaches the page at
// its let go, and so it does where another key cuts its hold short, before
// that key; held 2 s it leaves capture, sending nothing, the sink losing focus
// and the panel taking it.
//
// Mutation: send Escape at its press, and the leave hold presses it on the
// page first; or leave on a shorter hold, and a slow Escape never reaches the
// page.
test("a short Escape is sent, a 2-second hold leaves", () => {
  vi.useFakeTimers();
  const { sink } = mount();
  press(sink, { key: "Escape" });
  act(() => vi.advanceTimersByTime(1_999));
  expect(pushed).toEqual([]);
  fireEvent.keyUp(sink, { key: "Escape" });
  expect(pushed).toEqual([[key("Escape")]]);

  press(sink, { key: "Escape" });
  press(sink, { key: "ArrowDown" });
  act(() => vi.advanceTimersByTime(2_000));
  fireEvent.keyUp(sink, { key: "Escape" });
  expect(pushed).toEqual([[key("Escape")], [key("Escape")], [key("ArrowDown")]]);
  expect(onLeave).not.toHaveBeenCalled();

  // Held with a modifier and let go sooner, it goes with it.
  pushed = [];
  press(sink, { key: "Escape", shiftKey: true });
  fireEvent.keyUp(sink, { key: "Escape", shiftKey: true });
  expect(pushed).toEqual([[key("Escape", ["Shift"])]]);

  pushed = [];
  press(sink, { key: "Escape" });
  for (let i = 0; i < 4; i++) {
    act(() => vi.advanceTimersByTime(500));
    if (i < 3) press(sink, { key: "Escape", repeat: true });
  }
  expect(onLeave).toHaveBeenCalledTimes(1);
  expect(document.activeElement).not.toBe(sink);
  fireEvent.keyUp(sink, { key: "Escape" });
  expect(pushed).toEqual([]);
});

// A HELD KEY REPEATS WHERE ITS PRESS WENT. The Enter that pressed a button
// which then brought focus to the sink is still down as it arrives, and so is
// the one that committed an input method's words: each repeats here, and the
// page would take every repeat as a press of its own, a form sent with nobody
// asking. A character's repeats are claimed too, so no text comes of them, and
// Escape's start no leave hold. A key pressed on the sink repeats as the
// page's, until the sink loses focus: a space under Shift saying Shift each
// time, though Shift went down before the sink had it.
//
// Mutation: take a repeat whatever pressed it, and the button's Enter is sent
// to the page; keep a key past a blur, and one held across it goes on; or keep
// only a named key's press, and a held space stops repeating.
test("a key held since before the sink had it repeats nowhere", () => {
  vi.useFakeTimers();
  const { sink } = mount();
  const enter = { key: "Enter", code: "Enter" };
  expect(press(sink, { ...enter, repeat: true })).toBe(true);
  expect(press(sink, { key: "a", code: "KeyA", repeat: true })).toBe(true);
  expect(press(sink, { key: "Escape", code: "Escape", repeat: true })).toBe(true);
  act(() => vi.advanceTimersByTime(2_000));
  fireEvent.keyUp(sink, { key: "Escape", code: "Escape" });
  fireEvent.keyUp(sink, enter);
  expect(pushed).toEqual([]);
  expect(onLeave).not.toHaveBeenCalled();

  press(sink, enter);
  press(sink, { ...enter, repeat: true });
  expect(pushed).toEqual([[key("Enter")], [key("Enter")]]);
  act(() => sink.blur());
  act(() => sink.focus());
  expect(press(sink, { ...enter, repeat: true })).toBe(true);
  fireEvent.keyUp(sink, enter);
  expect(pushed).toHaveLength(2);

  pushed = [];
  fireEvent.compositionStart(sink, { data: "" });
  press(sink, { ...enter, keyCode: 229, isComposing: true });
  fireEvent.compositionEnd(sink, { data: "日本" });
  press(sink, { ...enter, repeat: true });
  expect(pushed).toEqual([[text("日本", "ime")]]);

  pushed = [];
  const space = { key: " ", code: "Space", shiftKey: true };
  expect(press(sink, { key: "Shift", code: "ShiftLeft", shiftKey: true, repeat: true })).toBe(true);
  expect(press(sink, space)).toBe(false);
  edit(sink, "insertText", " ");
  expect(press(sink, { ...space, repeat: true })).toBe(false);
  edit(sink, "insertText", " ");
  const shiftSpace = { kind: "text", text: " ", source: "typed", modifiers: ["Shift"] };
  expect(pushed).toEqual([[shiftSpace], [shiftSpace]]);
});

// WHAT THE PAGE ASKS IS REACHED FROM THE PICTURE BY TAB while it holds the
// page's input up: the sink gives every other Tab to the page, so the keyboard
// would have no way to it but the leave hold. An answer hands focus back.
//
// Mutation: give Tab to the page whatever is asked, or leave focus on the
// answer once it is given.
test("Tab goes to what the page asks while it holds input up, and an answer comes back", () => {
  const { sink } = mount();
  expect(press(sink, { key: "Tab", code: "Tab" })).toBe(true);
  expect(pushed).toEqual([[key("Tab")]]);

  asking = true;
  const ask = screen.getByRole("group", { name: "the page's question" });
  expect(press(sink, { key: "Tab", code: "Tab" })).toBe(true);
  expect(document.activeElement).toBe(ask);
  act(() => sink.focus());
  expect(press(sink, { key: "Tab", code: "Tab", shiftKey: true })).toBe(true);
  expect(document.activeElement).toBe(ask);
  expect(pushed).toEqual([[key("Tab")]]);

  act(() => screen.getByRole("button", { name: "Answer" }).click());
  expect(document.activeElement).toBe(sink);
  // A chord with Tab is the page's still.
  press(sink, { key: "Tab", code: "Tab", ctrlKey: true });
  expect(pushed).toEqual([[key("Tab")], [key("Tab", ["Control"])]]);
});

// A PRESS IS READ ON THE PICTURE, with its button and its clicks, the third
// of a triple click at most; one off the page focuses the sink and sends
// nothing. A press takes the pointer while the browser is held, so its let
// go comes back to the picture wherever it lands, and one off the page still
// ends the press, as a release.
//
// Mutation: send a fourth click, and the engine refuses the batch; take no
// pointer, and a let go off the picture never comes back; or drop a let go
// off the page, and the button stays down in the page.
test("a press is read on the picture, and its let go anywhere ends it", () => {
  const { picture, sink } = mount();
  act(() => sink.blur());
  releases = 0;
  const taken = vi.fn<(id: number) => void>();
  Object.assign(picture, { setPointerCapture: taken });
  const at = { clientX: 100, clientY: 50 };
  fireEvent.pointerDown(picture, { ...at, pointerId: 7, button: 0 });
  expect(taken).toHaveBeenCalledWith(7);
  const mouse = (action: string, extra: Record<string, unknown> = {}) => ({
    kind: "mouse",
    action,
    x: 200,
    y: 100,
    ...extra,
    frame: REF,
  });
  expect(fireEvent.mouseDown(picture, { ...at, button: 0, detail: 1 })).toBe(false);
  expect(document.activeElement).toBe(sink);
  fireEvent.mouseMove(picture, { clientX: 300, clientY: 100 });
  fireEvent.mouseUp(picture, { ...at, button: 0 });
  fireEvent.mouseDown(picture, { ...at, button: 0, detail: 4 });
  fireEvent.mouseUp(picture, { ...at, button: 0 });
  fireEvent.mouseDown(picture, { ...at, button: 2, detail: 1 });
  expect(fireEvent.contextMenu(picture, at)).toBe(false);
  fireEvent.mouseUp(picture, { clientX: 700, clientY: 50, button: 2 });
  expect(fireEvent.mouseDown(picture, { clientX: 100, clientY: 450, button: 0 })).toBe(false);
  fireEvent.mouseUp(picture, { clientX: 100, clientY: 450, button: 0 });
  expect(pushed).toEqual([
    [mouse("down", { button: "left", clicks: 1 })],
    [{ ...mouse("move"), x: 600, y: 200 }],
    [mouse("up", { button: "left" })],
    [mouse("down", { button: "left", clicks: 3 })],
    [mouse("up", { button: "left" })],
    [mouse("down", { button: "right", clicks: 1 })],
  ]);
  expect(releases).toBe(1);
  accepting = false;
  fireEvent.pointerDown(picture, { ...at, pointerId: 8, button: 0 });
  expect(taken).toHaveBeenCalledTimes(1);
  expect(fireEvent.mouseDown(picture, { ...at, button: 0 })).toBe(true);
  expect(fireEvent.contextMenu(picture, at)).toBe(true);
});

// A PRESS MADE AS THE PICTURE MOVED GOES NOWHERE, judged by when it began: it
// is said, and takes the keyboard from the page for the controls, so what is
// typed next reaches no field the page had in focus. Where none of a click
// went, its first press made once the picture stood begins the page's click,
// counted from it; a later press of a click that went goes only while the
// picture still stood, and the rest of it nowhere once one did not.
//
// Mutations: send a press whatever the picture did; judge a click's later
// presses by its first alone; hold the rest of a click none of which went;
// count a click begun afresh from its first press; leave the keyboard with
// the page; say nothing.
test("a press goes only once the picture has stood where it is, and its click with it", () => {
  const { picture, sink } = mount();
  releases = 0;
  const at = { clientX: 100, clientY: 50 };
  const down = (detail: number) => ({
    kind: "mouse",
    action: "down",
    x: 200,
    y: 100,
    button: "left",
    clicks: detail,
    frame: REF,
  });
  const up = { kind: "mouse", action: "up", x: 200, y: 100, button: "left", frame: REF };
  standing = false;
  const moved = createEvent.mouseDown(picture, { ...at, button: 0, detail: 1 });
  fireEvent(picture, moved);
  expect(moved.defaultPrevented).toBe(true);
  expect(began).toEqual([moved.timeStamp]);
  expect(said).toBe(1);
  expect(document.activeElement?.getAttribute("aria-label")).toBe("the controls");
  expect(releases, "what the box held, let go as the keyboard left").toBe(1);
  fireEvent.mouseUp(picture, { ...at, button: 0 });
  fireEvent.keyDown(document.activeElement!, { key: "h", code: "KeyH" });
  expect(pushed).toEqual([]);

  standing = true;
  fireEvent.mouseDown(picture, { ...at, button: 0, detail: 2 });
  fireEvent.mouseUp(picture, { ...at, button: 0 });
  fireEvent.mouseDown(picture, { ...at, button: 0, detail: 3 });
  fireEvent.mouseUp(picture, { ...at, button: 0 });
  expect(document.activeElement).toBe(sink);
  expect(pushed).toEqual([[down(1)], [up], [down(2)], [up]]);

  pushed = [];
  fireEvent.mouseDown(picture, { ...at, button: 0, detail: 1 });
  fireEvent.mouseUp(picture, { ...at, button: 0 });
  standing = false;
  fireEvent.mouseDown(picture, { ...at, button: 0, detail: 2 });
  fireEvent.mouseUp(picture, { ...at, button: 0 });
  standing = true;
  fireEvent.mouseDown(picture, { ...at, button: 0, detail: 3 });
  fireEvent.mouseUp(picture, { ...at, button: 0 });
  expect(pushed).toEqual([[down(1)], [up]]);
  expect(said).toBe(3);
});

// A DRAG MADE AS THE PICTURE MOVED WAITS FOR IT TO STAND: its moves go
// nowhere until then, the page keeping the pointer where it last had it, and
// a let go made before then goes there too, said; once the picture stood,
// the drag goes on from where the pointer is. A click whose let go came
// before then, with no move kept from the page, goes whole where it was
// pressed, and nothing is said.
//
// Mutations: send a held button's moves whatever the picture did; let go
// where the pointer is; say nothing of it.
test("a drag waits for the picture to stand, and a let go before then goes where it last went", () => {
  const { picture } = mount();
  const mouse = (action: string, x: number, extra: Record<string, unknown> = {}) => ({
    kind: "mouse",
    action,
    x,
    y: 100,
    ...extra,
    frame: REF,
  });
  fireEvent.mouseDown(picture, { clientX: 100, clientY: 50, button: 0, detail: 1 });
  fireEvent.mouseMove(picture, { clientX: 110, clientY: 50, buttons: 1 });
  standing = false;
  fireEvent.mouseMove(picture, { clientX: 120, clientY: 50, buttons: 1 });
  fireEvent.mouseMove(picture, { clientX: 130, clientY: 50, buttons: 1 });
  standing = true;
  fireEvent.mouseMove(picture, { clientX: 140, clientY: 50, buttons: 1 });
  standing = false;
  fireEvent.mouseMove(picture, { clientX: 150, clientY: 50, buttons: 1 });
  fireEvent.mouseUp(picture, { clientX: 160, clientY: 50, button: 0 });
  expect(pushed).toEqual([
    [mouse("down", 200, { button: "left", clicks: 1 })],
    [mouse("move", 220)],
    [mouse("move", 280)],
    [mouse("up", 280, { button: "left" })],
  ]);
  expect(said).toBe(1);

  pushed = [];
  standing = true;
  fireEvent.mouseDown(picture, { clientX: 100, clientY: 50, button: 0, detail: 1 });
  standing = false;
  fireEvent.mouseUp(picture, { clientX: 100, clientY: 50, button: 0 });
  expect(pushed).toEqual([
    [mouse("down", 200, { button: "left", clicks: 1 })],
    [mouse("up", 200, { button: "left" })],
  ]);
  expect(said).toBe(1);
});

// A MIDDLE LET GO IS CLAIMED, and its auxclick, since on Linux the person's
// browser would paste their own selection into the focus, the sink among
// them: Chromium at the let go, Firefox at the auxclick. The press and its
// let go still reach the page, and another button's auxclick is left alone.
//
// Mutation: leave either unclaimed, and the person's selection goes to the
// page as a paste.
test("a middle let go pastes nothing of the person's", () => {
  const { picture } = mount();
  const at = { clientX: 100, clientY: 50 };
  const auxclick = (button: number) =>
    fireEvent(
      picture,
      new MouseEvent("auxclick", { ...at, button, bubbles: true, cancelable: true }),
    );
  const mouse = (action: string, extra: Record<string, unknown> = {}) => ({
    kind: "mouse",
    action,
    x: 200,
    y: 100,
    button: "middle",
    ...extra,
    frame: REF,
  });
  expect(fireEvent.mouseDown(picture, { ...at, button: 1, detail: 1 })).toBe(false);
  expect(fireEvent.mouseUp(picture, { ...at, button: 1 })).toBe(false);
  expect(auxclick(1)).toBe(false);
  expect(auxclick(2)).toBe(true);
  expect(pushed).toEqual([[mouse("down", { clicks: 1 })], [mouse("up")]]);
});

// A MOVE CARRIES THE MODIFIERS HELD, as every pointer event does: the box
// keeps a modifier down until an event names others, and a page reads one on
// a hover (a link's preview, a drag's copy).
//
// Mutation: send a move without its modifiers, and the box lets go of one
// the person still holds.
test("a move carries the modifiers held", () => {
  const { picture } = mount();
  fireEvent.mouseMove(picture, { clientX: 300, clientY: 100, shiftKey: true, ctrlKey: true });
  expect(pushed).toEqual([
    [
      {
        kind: "mouse",
        action: "move",
        x: 600,
        y: 200,
        modifiers: ["Control", "Shift"],
        frame: REF,
      },
    ],
  ]);
});

// AN EDIT REPORTED WHILE COMPOSING IS THE INPUT METHOD'S: its words go once,
// at the commit, so a `beforeinput` reported composing sends nothing.
//
// Mutation: read a composing edit's text or key, and the words go twice.
test("an edit reported while composing sends nothing", () => {
  const { sink } = mount();
  fireEvent.compositionStart(sink, { data: "" });
  expect(edit(sink, "insertText", "日本", true)).toBe(false);
  expect(edit(sink, "deleteContentBackward", null, true)).toBe(false);
  sink.value = "日本";
  fireEvent.compositionEnd(sink, { data: "日本" });
  expect(pushed).toEqual([[text("日本", "ime")]]);
});

// WHAT IS HELD IS LET GO as the person's hands leave the browser while the
// hold goes on: the sink losing focus or capture left, a button pressed or
// not, since the box keeps the modifiers an event played with down as well
// (the outbox sends nothing where it holds nothing). The panel coming down
// sends no release: the person's own end of the hold takes it down, and the
// box lets go of everything at every end, so a release would only hold the
// end back.
//
// Mutation: let go as the panel comes down, and the person's own end waits
// on a release; or let go only of a button held, and a modifier outlives the
// person's hands.
test("blur releases, and the person's own end sends no release", () => {
  const { picture, sink, view } = mount();
  const at = { clientX: 100, clientY: 50, button: 0 };
  fireEvent.mouseDown(picture, at);
  act(() => sink.blur());
  expect(releases).toBe(1);
  fireEvent.mouseDown(picture, at);
  fireEvent.mouseUp(picture, { ...at, shiftKey: true });
  act(() => sink.blur());
  expect(releases).toBe(2);
  fireEvent.mouseDown(picture, at);
  fireEvent.click(screen.getByRole("button", { name: "Leave" }));
  expect(releases).toBe(3);
  expect(document.activeElement).not.toBe(sink);
  // Left again, the sink not focused, it lets go of what went since.
  fireEvent.wheel(picture, { clientX: 100, clientY: 50, deltaY: 3, shiftKey: true });
  fireEvent.click(screen.getByRole("button", { name: "Leave" }));
  expect(releases).toBe(4);
  fireEvent.mouseDown(picture, at);
  view.unmount();
  expect(releases).toBe(4);
});

// THE TEXT-INPUT MODE'S WORDS GO WHOLE, AT ENTER, for an input method or a
// phone whose keys the sink cannot read: an Enter choosing a candidate or
// starting a new line keeps them, and so does an outbox that does not take
// them, so nothing the person wrote is lost.
//
// Mutation: empty the field whatever the outbox says, and words not taken are
// lost.
test("the text-input mode sends its words at Enter, and keeps those not taken", () => {
  mount();
  const field = screen.getByLabelText<HTMLTextAreaElement>("words");
  fireEvent.input(field, { target: { value: "héllo wörld" }, inputType: "insertText" });
  fireEvent.keyDown(field, { key: "Enter", keyCode: 229 });
  fireEvent.keyDown(field, { key: "Enter", shiftKey: true });
  expect(pushed).toEqual([]);
  accepting = false;
  fireEvent.keyDown(field, { key: "Enter" });
  expect(field.value).toBe("héllo wörld");
  accepting = true;
  fireEvent.keyDown(field, { key: "Enter" });
  expect(pushed).toEqual([[text("héllo wörld", "typed")]]);
  expect(field.value).toBe("");
});

// THE TEXT-INPUT MODE'S WORDS GO AS TYPED ONLY WHERE ALL OF THEM WERE: the box
// presses typed text as keys on a page the person let their typing into, and a
// paste never, whose every character would be a shortcut they never pressed.
// An undo does not say whose words it brings back, so in a field that ever held
// a paste they may be that paste's, a draft since sent among them.
//
// Mutation: take an edit that does not say how it came, or an undo, for typing;
// an undo for a paste in a field that held none; words typed over a paste for
// it; or a pasted word an input method takes up again for typed.
test("the text-input mode's words go as typed only where all of them were", () => {
  type Edit = [words: string, inputType: string | null, data?: string];
  const typedK: Edit = ["k", "insertText", "k"];
  const pastedJj: Edit = ["jj", "insertFromPaste"];
  const emptied: Edit = ["", "deleteContentBackward"];
  const undo = (words: string): Edit => [words, "historyUndo"];
  const redo = (words: string): Edit => [words, "historyRedo"];
  const composed = (words: string): Edit => [words, "insertCompositionText", words];
  const typed: Edit[][] = [
    [typedK, ["kj", "insertText", "j"], ["jk", "insertTranspose"]],
    [
      typedK,
      ["k\n", "insertLineBreak"],
      ["k\n\n", "insertParagraph"],
      ["k\n", "deleteContentBackward"],
    ],
    [
      ["teh", "insertText", "teh"],
      ["the", "insertReplacementText", "the"],
    ],
    [composed("に"), ["", "deleteCompositionText"], ["に", "insertFromComposition"]],
    [typedK, undo(""), redo("k")],
    [pastedJj, typedK],
    [pastedJj, emptied, composed("に")],
  ];
  const pasted: Edit[][] = [
    [pastedJj],
    [["jj", "insertFromDrop"]],
    [["jj", "insertFromYank"]],
    [["jj", "insertFromAKindNotKnown"]],
    // Set by an extension, say, which reports no edit.
    [["jj", null]],
    [typedK, ["kjj", "insertFromPaste"], ["jj", "deleteWordBackward"]],
    [pastedJj, ["jjk", "insertText", "k"]],
    [pastedJj, composed("jjk")],
    [pastedJj, undo(""), redo("jj")],
    [pastedJj, emptied, typedK, undo("jj")],
  ];
  for (const edits of [...typed, ...pasted]) {
    mount();
    const field = screen.getByLabelText<HTMLTextAreaElement>("words");
    for (const [value, inputType, data] of edits) {
      if (inputType === null) fireEvent.change(field, { target: { value } });
      else fireEvent.input(field, { target: { value }, inputType, data });
    }
    pushed = [];
    fireEvent.keyDown(field, { key: "Enter" });
    const words = edits.at(-1)![0];
    const source = typed.includes(edits) ? "typed" : "paste";
    expect(pushed, JSON.stringify(edits)).toEqual([[text(words, source)]]);
    cleanup();
  }
});

// A DRAFT NOT TAKEN STAYS THE PASTE IT WAS, and a field that held one remembers
// it past a send, since an undo may bring it back.
//
// Mutation: forget that a draft is a paste as it is not taken, or that the
// field held one as it is sent.
test("the text-input mode's paste stays one while it is not taken, and once brought back after it went", () => {
  mount();
  const field = screen.getByLabelText<HTMLTextAreaElement>("words");
  const fill = (value: string, inputType: string, data?: string) =>
    fireEvent.input(field, { target: { value }, inputType, data });
  const enter = () => fireEvent.keyDown(field, { key: "Enter" });
  fill("jj", "insertFromPaste");
  accepting = false;
  enter();
  accepting = true;
  enter();
  fill("k", "insertText", "k");
  enter();
  fill("jj", "historyUndo");
  enter();
  expect(pushed).toEqual([[text("jj", "paste")], [text("k", "typed")], [text("jj", "paste")]]);
});

// CAPTURE NEVER JOINS THE KIT'S LAYER STACK: a layer would cover the page and
// close its stream, and stand every page key aside as a dialog does.
//
// Mutation: hold the keyboard through a modal layer, and a layer is counted.
test("capture never opens a layer", () => {
  vi.useFakeTimers();
  const { picture, sink } = mount();
  const layers = () => [layerCount(), isModalLayerOpen()];
  fireEvent.mouseDown(picture, { clientX: 100, clientY: 50, button: 0 });
  expect(layers()).toEqual([0, false]);
  press(sink, { key: "k", code: "KeyK", ctrlKey: true });
  press(sink, { key: "Escape" });
  expect(layers()).toEqual([0, false]);
  act(() => vi.advanceTimersByTime(2_000));
  expect(onLeave).toHaveBeenCalledTimes(1);
  expect(layers()).toEqual([0, false]);
});

// EACH EVENT GOES WITH WHEN THE PERSON DID IT, as its DOM event says, so the
// outbox counts a busy page's wait to read it: a key, the mouse, the wheel and
// a button let go off the page by their own, the hands leaving by none; a
// character, a paste, an input method's words and the browser's own copy or
// cut by the key the sink was let make them on, stamped before the browser
// makes them; any of those no such key is down for by its own; Escape by its
// let go, since the person held it; and the field's words by their Enter.
//
// Mutations, each red: take every instant as the event is read; read an edit's
// own, or a space's under Shift; take a key claimed's, one let go or one down
// as the sink lost focus; take Escape, a commit, or what Ctrl+V, Copy or Cut
// made, by its own event; let go off the page with none, or leave with one.
test("each event goes with when its DOM event says the person did it", () => {
  const { sink, picture } = mount();
  const field = screen.getByLabelText<HTMLTextAreaElement>("words");
  const down = (ms: number, init: KeyboardEventInit & { keyCode?: number }, on: Element = sink) =>
    fireEvent(on, at(createEvent.keyDown(on, init), ms));
  const up = (ms: number, init: KeyboardEventInit & { keyCode?: number }) =>
    fireEvent(sink, at(createEvent.keyUp(sink, init), ms));
  const typed = (ms: number, data: string) =>
    sink.dispatchEvent(
      at(new InputEvent("beforeinput", { inputType: "insertText", data, bubbles: true }), ms),
    );
  const clipboardData = { getData: (type: string) => (type === "text/plain" ? "pasted" : "") };
  const paste = (ms: number) => fireEvent(sink, at(createEvent.paste(sink, { clipboardData }), ms));
  const point = { clientX: 100, clientY: 50 };
  const off = { clientX: 700, clientY: 50 };

  down(2, { key: " ", code: "Space", shiftKey: true });
  typed(6, " ");
  up(8, { key: " ", code: "Space", shiftKey: true });
  down(10, { key: "Tab", code: "Tab" });
  down(20, { key: "a", code: "KeyA" });
  typed(35, "a");
  up(40, { key: "a", code: "KeyA" });
  down(42, { key: "Dead", code: "Quote" });
  up(44, { key: "Dead", code: "Quote" });
  typed(50, "b");
  down(55, { key: "Shift", code: "ShiftLeft", shiftKey: true });
  paste(58);
  up(59, { key: "Shift", code: "ShiftLeft" });
  down(60, { key: "v", code: "KeyV", ctrlKey: true });
  paste(72);
  up(75, { key: "v", code: "KeyV", ctrlKey: true });
  down(76, { key: "Dead", code: "Quote" });
  act(() => sink.blur());
  act(() => sink.focus());
  paste(78);
  fireEvent.compositionStart(sink, { data: "" });
  down(80, { key: "Enter", code: "Enter", keyCode: 229, isComposing: true });
  fireEvent(sink, at(createEvent.compositionEnd(sink, { data: "日本" }), 95));
  up(97, { key: "Enter", code: "Enter", keyCode: 13 });
  fireEvent(picture, at(createEvent.mouseDown(picture, { ...point, button: 0, detail: 1 }), 100));
  fireEvent(picture, at(createEvent.mouseMove(picture, point), 105));
  fireEvent(picture, at(createEvent.mouseUp(picture, { ...point, button: 0 }), 110));
  picture.dispatchEvent(
    at(new WheelEvent("wheel", { ...point, deltaY: 3, cancelable: true }), 115),
  );
  fireEvent(picture, at(createEvent.mouseDown(picture, { ...point, button: 0, detail: 1 }), 116));
  fireEvent(picture, at(createEvent.mouseUp(picture, { ...off, button: 0 }), 117));
  down(120, { key: "Escape", code: "Escape" });
  up(300, { key: "Escape", code: "Escape" });
  down(310, { key: "c", code: "KeyC", ctrlKey: true });
  up(311, { key: "c", code: "KeyC", ctrlKey: true });
  down(312, { key: "Copy", code: "Copy" });
  fireEvent(sink, at(createEvent.copy(sink), 316));
  up(317, { key: "Copy", code: "Copy" });
  down(318, { key: "Cut", code: "Cut" });
  fireEvent(sink, at(createEvent.cut(sink), 321));
  up(322, { key: "Cut", code: "Cut" });
  fireEvent(sink, at(createEvent.cut(sink), 324));
  fireEvent.input(field, { target: { value: "words" }, inputType: "insertText" });
  down(330, { key: "Enter" }, field);
  expect(instants).toEqual([
    2, 10, 20, 50, 58, 60, 78, 80, 100, 105, 110, 115, 116, 117, 300, 310, 312, 318, 324, 330,
  ]);
  expect(pushed[0], "a space under Shift").toEqual([
    { kind: "text", text: " ", source: "typed", modifiers: ["Shift"] },
  ]);
});
