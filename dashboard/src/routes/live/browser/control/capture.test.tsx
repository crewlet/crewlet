/**
 * The capture over recorded event sequences: each case drives the picture and
 * the sink as a browser reports a person's mouse, keyboard and input method,
 * in the order that browser does, and reads what went to the outbox and what
 * the page's own chords saw.
 */

import { isModalLayerOpen, layerCount } from "@crewlethq/ui";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { useKeymap } from "~/app/keymap.ts";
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

/** What reached the outbox: each push, the events after each copy asked, and the releases. */
let pushed: BrowserInputEvent[][];
let copies: BrowserInputEvent[][];
let releases: number;
let accepting: boolean;
const answer: Promise<CopyAnswer> = Promise.resolve({ kind: "copied", text: "a", cut: false });
const onCopy = vi.fn<(answer: Promise<CopyAnswer>) => void>();
const onLeave = vi.fn<() => void>();

const outbox: CaptureOutbox = {
  accepting: () => accepting,
  push: (events) => {
    if (!accepting) return false;
    pushed.push(events);
    return true;
  },
  copy: (after = []) => {
    copies.push(after);
    return answer;
  },
  release: () => {
    releases++;
  },
};

/** A held browser's picture, its sink and the text-input mode's field, as a panel lays them out. */
function Held() {
  const capture = useCapture({ outbox, frame: () => FRAME, onCopy, onLeave });
  return (
    <>
      <img alt="the page" {...capture.picture} />
      <textarea aria-label="keys" {...capture.sink} />
      <textarea aria-label="words" {...capture.field} />
      <button type="button" onClick={capture.leave}>
        Leave
      </button>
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
  releases = 0;
  accepting = true;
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
    [key("Escape")],
    [key("Tab", ["Shift"])],
    [key("ArrowDown")],
    [key("F5")],
  ]);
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
    ["ArrowLeft", { ctrlKey: true }],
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
    [key("ArrowLeft", ["Control"])],
  ]);

  // Off a Mac, the same keys go as they are.
  delete (navigator as { platform?: string }).platform;
  pushed = [];
  expect(press(sink, { key: "ArrowLeft", code: "ArrowLeft", altKey: true })).toBe(true);
  expect(press(sink, { key: "Backspace", code: "Backspace", metaKey: true })).toBe(true);
  expect(pushed).toEqual([[key("ArrowLeft", ["Alt"])], [key("Backspace", ["Meta"])]]);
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
// is one after a Shift+Space the capture claims (Control held), and a plain
// Space's after one an input method took, committing nothing.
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

// THE BROWSER'S OWN COPY AND CUT go as Mod+C and Mod+X do, its menu's or a
// keyboard's Copy key, since the sink holds nothing for them to copy.
//
// Mutation: drop either listener, and the menu's Copy copies nothing; or cut
// with no keys after the copy, and the page keeps what the person cut.
test("the browser's own Copy and Cut go as Mod+C and Mod+X do", () => {
  const { sink } = mount();
  fireEvent.copy(sink);
  fireEvent.cut(sink);
  expect(copies).toEqual([[], [code("KeyX", ["Control"])]]);
  expect(onCopy).toHaveBeenCalledTimes(2);
  expect(pushed).toEqual([]);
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
