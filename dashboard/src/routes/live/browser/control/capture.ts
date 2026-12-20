/**
 * A person's keys, pointer and text on a held seat's browser, made into the
 * events its input route plays (docs/reference/api-endpoints.md,
 * `POST /executors/{turn_id}/browser/input`) and queued to its outbox.
 *
 * # Where it listens
 *
 * On the picture, through its element's props: the mouse's presses, moves and
 * let gos, each read on the frame drawn (`mapping.ts`), a press taking the
 * pointer so its let go comes back wherever it lands. A finger taps as the
 * mouse events its browser makes of a tap say, and one dragged past that
 * browser's tap ([TOUCH_SLOP_PX]) scrolls the page instead, as the wheel at
 * the point under it, by as far as it moved there: while it takes input the
 * picture claims a finger's pan (`touch-action`, in the controls' sheet), so
 * the dashboard does not scroll under it, and leaves a pinch, which zooms the
 * dashboard. A Mac's main button pressed under Control is its secondary click,
 * which opens a context menu: it goes as the right button with Control held,
 * and its let go as the right's, since Chromium on Linux opens the menu for
 * the right one alone, the main one under Control opening a link in a new tab
 * there. A middle let go is claimed, and its auxclick, since on Linux the
 * person's browser would paste their own selection into whatever holds the
 * focus, the sink among them, wherever on the picture it lands (Chromium at
 * the mouseup, Firefox at the auxclick); the box pastes none of its own
 * either. The wheel and the text an edit puts in are read by listeners of
 * their own, since React's wheel listener is passive, so the dashboard would
 * scroll too, and its `onBeforeInput` carries no `inputType`, so a phone's
 * Backspace would read as nothing. Keys and text are read on a sink, a hidden
 * text area a press on the picture focuses, so an input method composes in it;
 * it brings up no keyboard on a phone, whose words go through the text-input
 * mode's field. Every key it reads is claimed (`preventDefault`), so the
 * dashboard's chords, which skip a claimed key, stand aside, but those it
 * leaves to the browser: a character it types, a paste, every key while an
 * input method composes, and a key the box names nothing for pressed with no
 * shortcut's modifier (a keyboard's Copy and Cut keys among them, whose copy
 * and cut the sink then reads). It never joins the kit's layer stack, which
 * would cover the page and close its stream.
 *
 * Each event goes with when the person did it, as its DOM event says
 * (`timeStamp`), so the outbox counts a busy page's wait to read it: a button
 * let go off the page too, whose release goes with it, though one as their
 * hands leave goes with none, being nothing they did on the page. What the
 * sink was let make on a key, an edit or the browser's own copy or cut, goes
 * with that key's: a browser stamps it only as it makes it, after any such
 * wait.
 *
 * # As the picture moves
 *
 * What is drawn above the panel can move the picture where it cannot be kept
 * (`steady.ts`), and a press made on it before it has stood for half a second
 * where the person's screen shows it was aimed at a point it no longer shows.
 * Such a press goes nowhere, and is said; it takes the keyboard from the page
 * for the controls ([CaptureOptions.away]), where the keys still coming do
 * nothing (`ControlLayer.tsx`), since on the page they would go to what had
 * the focus before. A later press of a click that went goes only while the
 * picture still stood, and the rest of the click nowhere once one did not;
 * where none of it went, the first press made once the picture stood begins
 * the page's click, counted from it ([Capturer.clickOf]). A held button's
 * moves wait for it to stand, the page keeping the pointer where it last had
 * it, and its let go made before then goes there, said where a move was kept
 * from the page.
 *
 * # Keys and text
 *
 * A named key goes as itself, with the modifiers held, again as it repeats; a
 * key whose press went elsewhere (to the button that brought focus here, to an
 * input method) repeats nowhere, since the page was never given its press. A
 * bare modifier never goes alone, but rides the events it is held through,
 * and the box keeps it down until a later event names others. A key held with
 * Control or Meta, or with Alt off an Apple platform, a shortcut, goes by its
 * place (`code`) on the box's keyboard, a US layout: the key typing there what
 * the person's typed under the Shift they hold (a letter, a digit,
 * punctuation, Space or a keypad operator), so a German Control+- reaches the
 * page as Control+-, never as the US key in its place, Control+/ ([codeOf]).
 * The digit row goes by its place on every layout, its digits being there
 * (AZERTY's under Shift), where a page reads a shortcut by its digit: AZERTY's
 * Control+3 reaches the page so, though its key types a quote, and so does a
 * German Control+Shift+7, never as its slash, which only the keypad's slash
 * key sends. A key typing none of those goes by its own place, a Cyrillic
 * letter's by the Latin one there, and one with none (an ISO keyboard's extra
 * key) goes nowhere. AltGr's characters and a Mac's Option ones go as the
 * text they type (a Mac has no AltGr, though Firefox there reports Option as
 * one). A key an input method reports as 229 goes by what it does to the text.
 *
 * Command goes as Control, the box being Chromium on Linux, whose shortcuts
 * are Control's. Of a Mac's key bindings, which that Chromium binds otherwise
 * or not at all, Command's and Option's to a line's, the text's and a word's
 * ends and for deleting, Option's a page up and down, Shift and Option's with
 * Up and Down, by the paragraph, and Shift's with Home and End, to the text's
 * ends, go each as one Linux chord doing the same ([MAC_CHORDS]), and so does
 * each of Control's, after Emacs's (A to a line's start, B back a character, V
 * down a page), that a Linux chord does too. Home, End, Page Up and Page Down
 * alone, which scroll a Mac's field without moving its caret, as no Linux
 * chord does, go as themselves, and so do Option+Up and Down alone, which the
 * box's Chromium scrolls a page for, as a Mac does, and pages bind (an
 * editor's move of a line), though in a field they scroll where a Mac moves to
 * a paragraph's start or end. A page reading keys hears those Linux chords,
 * not the one pressed: a web terminal hears Home for Control+A, ArrowLeft for
 * B (tmux's prefix) and Delete for D, which ends no input; a code editor hears
 * Control+Shift+Home for Shift+Home and selects to the top of its text, where
 * on a Mac too it selects to the line's start (Monaco, CodeMirror), and
 * CodeMirror hears Control+Shift+Up for Shift+Option+Up, its copy of a line.
 * Sent as pressed, each would do Linux's binding in a field instead (Control+A
 * selects all, Option+Page Up does nothing), the route carrying keys alone,
 * never the Mac's editing command Chromium could run where the page takes no
 * key. Any other Control chord of a Mac's goes as Control with its key, so the
 * page hears the chord pressed, as a terminal hears Control+C; where Linux
 * binds it in a field (Control+X cuts there, Z undoes, Y redoes), that binding
 * acts. Two go otherwise: Control+Insert copies, as in Chrome on a Mac, and a
 * chord on a key with no code goes nowhere. Command and Control held together
 * go as Control, the box having one, and C, X and V under them are the
 * clipboard's, as under Command alone: a Mac binds the two to no caret or
 * text, and Control+V as keys would paste the box's own clipboard.
 *
 * No chord the person copies, cuts or pastes with goes as its keys alone,
 * which the box's Chromium would play on its own clipboard, never the person's
 * ([CLIPBOARD]): Mod+C and Control+Insert go through the outbox's copy, and so
 * do Mod+X and Shift+Delete, each with its own keys after the copy in its
 * batch; Mod+V, Mod+Shift+V, Shift+Insert and a Mac's Option+Shift+Command+V
 * ([MAC_PASTES]) are left to the browser, whose paste goes as text, and go
 * nowhere where it pastes nothing. A Mac's Mod is Command: its Control+C and X
 * copy and cut nothing there, so they go as their keys, which copy or cut the
 * page's selection into the box's clipboard, and none of its Control chords
 * pastes out of that clipboard, Control+V being a page down. A cut's keys
 * still cut into the box's clipboard, where the agent's next paste finds it:
 * Blink's cut is what fires the page's cut event and takes the selection out
 * as the page expects, and what it holds was the page's.
 *
 * The browser's own Copy and Cut (its Edit menu's, a keyboard's Copy and Cut
 * keys) go as Mod+C and Mod+X do, through the sink's copy and cut events, each
 * claimed, so no browser copies or takes out the sink's own words, nor beeps,
 * as Safari does, for a caret it has nothing to copy of. Over the sink's
 * caret, Chromium offers them always; Firefox where a copy or cut listener is
 * on the field's way up (Gecko's IsCopyCommandEnabled), as React's root holds
 * one; and Safari only where the page cancels beforecopy and beforecut
 * (WebKit's enabledCopy and enabledCut), which the sink does, so Safari greys
 * neither out there.
 *
 * Space and every other character go as the text the sink commits, an input
 * method's once, at its commit, since the engine names a key typing a
 * character only as a shortcut's. The box puts text into the field in focus;
 * where the focus takes keys alone (a page, a button, a video) it presses each
 * character as its key, once the outbox has the person's word for that page,
 * so Space scrolls and a page's own `/` or `j` works. It presses no paste
 * there, whose characters would be keys the person never pressed, so each text
 * says how it came (`source`). The text-input mode's goes as typed only where
 * all of it was ([edited]). A space the sink commits from a key pressed under
 * Shift says Shift, alone in its text, so the box presses it under Shift
 * where it goes as a key, and a page scrolls back up; Shift changes no
 * space's text but what a page reads of its key. Every other character goes
 * as the text Shift made of it, naming no modifier.
 *
 * # Leaving
 *
 * Escape held 2 s leaves capture, the browser's own way out of keyboard lock
 * (`browser.leave`, the one row of `app/keymap.ts` read here, as it goes down
 * and as it is let go); let go sooner, or cut short by another key, it reaches
 * the page. While the page asks something that holds its input up (a dialog,
 * the ask before typing), Tab and Shift+Tab go to the ask instead
 * ([CaptureOptions.asked]), the keyboard's one way from the picture to it, and
 * an answer hands focus back ([Capture.focus]). As the person's hands leave the
 * browser (the sink losing focus, the leave hold, the panel leaving view,
 * [Capture.leave]), what the box holds down, a button or a modifier an event
 * played with, is let go ([CaptureOutbox.release]). The panel coming down sends
 * nothing: the person's own end of the hold takes it down, and the box lets go
 * of everything at every end.
 *
 * Nothing a person types, pastes or copies is logged here.
 */

import { isApplePlatform, isComposing } from "@crewlethq/ui";
import {
  useEffect,
  useState,
  type ChangeEvent,
  type ClipboardEvent,
  type CompositionEvent,
  type FormEvent,
  type KeyboardEvent,
  type MouseEvent,
  type PointerEvent,
} from "react";
import { isRowKey, matchesRow } from "~/app/keymap.ts";
import {
  BROWSER_KEY_CHARACTERS,
  BROWSER_KEY_CODES,
  BROWSER_MAX_CLICKS,
  BROWSER_MODIFIERS,
  BROWSER_NAMED_KEYS,
  BROWSER_SHIFT_SPACE,
  BROWSER_WHEEL_MAX,
} from "~/contract/browser.ts";
import type {
  BrowserFrameMeta,
  BrowserFrameRef,
  BrowserInputEvent,
  BrowserModifier,
} from "~/protocol/types.ts";
import { contentBox, pagePoint } from "./mapping.ts";
import type { CopyAnswer } from "./outbox.ts";

/**
 * Where the capture's events go: the launch's outbox ([outboxOf]), as the
 * capture uses it, each with the instant the person did it ([Outbox.push]).
 */
export interface CaptureOutbox {
  accepting(): boolean;
  push(events: BrowserInputEvent[], at: number): boolean;
  copy(after: BrowserInputEvent[], at: number): Promise<CopyAnswer>;
  /**
   * Lets go of what the box holds down, sending nothing where it holds
   * nothing: as the person's hands leave, or for a button they let go off the
   * page at at.
   */
  release(at?: number): void;
  /**
   * A press or a drag's let go missed where it was aimed, the picture having
   * moved: said, until an act queued after it is applied (`outbox.ts`).
   */
  moved(): void;
}

export interface CaptureOptions {
  outbox: CaptureOutbox;
  /** The frame drawn now, null with none: a point is read on its figures, and names it. */
  frame: () => BrowserFrameMeta | null;
  /**
   * A copy asked, its answer to come: called within the person's key press or
   * the browser's copy or cut, as a clipboard write must be.
   */
  onCopy: (answer: Promise<CopyAnswer>) => void;
  /** The leave hold ended capture: the panel takes focus. */
  onLeave: () => void;
  /** What the page asks that holds its input up, where Tab goes from the sink; null with none. */
  asked: () => HTMLElement | null;
  /**
   * Whether a press begun at an instant (its event's `timeStamp`) came once
   * the picture stood where the person's screen shows it (`steady.ts`).
   */
  stood: (began: number) => boolean;
  /** A press went nowhere: the keyboard leaves the page for the controls. */
  away: () => void;
}

/**
 * How long Escape is held to leave capture. TWO SECONDS: as long as Chrome has
 * a person hold it to leave keyboard lock, so a person may know it already.
 */
const LEAVE_HOLD_MS = 2_000;

/** A wheel's line, in CSS pixels: Blink's own step, so a mouse scrolling by lines (Firefox's) scrolls as far. */
const WHEEL_LINE_PX = 40;

/**
 * How far a finger moves on the picture, in CSS pixels, before it scrolls the
 * page rather than tapping it. FIFTEEN, the farthest Chromium lets a finger
 * move and still tap, as measured on the pinned one (15 px clicks, 16 does
 * not): there a touch the browser clicks with never scrolls, and one that
 * scrolls never clicks. A browser that ends a tap sooner leaves a shorter
 * move doing neither, which is safer than a click no one meant.
 */
const TOUCH_SLOP_PX = 15;

type Kind<K extends BrowserInputEvent["kind"]> = Extract<BrowserInputEvent, { kind: K }>;
type NamedKey = NonNullable<Kind<"key">["key"]>;
type KeyCode = NonNullable<Kind<"key">["code"]>;
type MouseButton = NonNullable<Kind<"mouse">["button"]>;

const NAMED = new Set<string>(BROWSER_NAMED_KEYS);
const CODES = new Set<string>(BROWSER_KEY_CODES);
/** The modifiers as keys of their own, which go only as the modifiers of another event. */
const BARE = new Set<string>(BROWSER_MODIFIERS);

/** The mouse's buttons by a DOM event's `button`; its back and forward buttons are none of the box's. */
const BUTTONS: Partial<Record<number, MouseButton>> = { 0: "left", 1: "middle", 2: "right" };

/** The box's button for a press of e's: a Mac's main one under Control is its secondary click, the right. */
function buttonOf(e: { button: number; ctrlKey: boolean }): MouseButton | undefined {
  return e.button === 0 && e.ctrlKey && isApplePlatform() ? "right" : BUTTONS[e.button];
}

/** How an edit's `inputType` says it only typed, corrected or took away words, bringing none in from elsewhere. */
const TYPING =
  /^(insert(Text|ReplacementText|LineBreak|Paragraph|Transpose|CompositionText|FromComposition)$|delete)/;

/** What an edit reported by its `beforeinput` alone (a key an input method calls 229) does, as a named key. */
const EDITS: Partial<Record<string, NamedKey>> = {
  insertLineBreak: "Enter",
  insertParagraph: "Enter",
  deleteContentBackward: "Backspace",
  deleteContentForward: "Delete",
};

/** The modifier keys a DOM event says are held. */
interface Held {
  altKey: boolean;
  ctrlKey: boolean;
  metaKey: boolean;
  shiftKey: boolean;
}

/** The modifiers e holds as the box names them, in its order: Command as Control on an Apple platform. */
function modifiersOf(e: Held): BrowserModifier[] {
  const apple = isApplePlatform();
  const held: Record<BrowserModifier, boolean> = {
    Alt: e.altKey,
    Control: e.ctrlKey || (apple && e.metaKey),
    Meta: !apple && e.metaKey,
    Shift: e.shiftKey,
  };
  return BROWSER_MODIFIERS.filter((m) => held[m]);
}

/** A named key as the box presses it, with the modifiers held. */
interface Chord {
  key: NamedKey;
  modifiers?: BrowserModifier[];
}

/** key pressed with modifiers, as the box takes it: in their order, left out with none. */
function chord(key: NamedKey, ...modifiers: BrowserModifier[]): Chord {
  return { key, ...holding(BROWSER_MODIFIERS.filter((m) => modifiers.includes(m))) };
}

/**
 * What a Mac's binding of one chord does, as the Linux chord doing the same:
 * with the chord alone (`plain`), and with Shift held beside it (`shifted`),
 * each left out where the chord goes as its keys.
 */
interface MacBinding {
  plain?: Chord;
  shifted?: Chord;
}

/** A binding moving the caret, whose Shift form extends the selection, as Shift beside the Linux chord does. */
function moves(key: NamedKey, ...modifiers: BrowserModifier[]): MacBinding {
  return { plain: chord(key, ...modifiers), shifted: chord(key, ...modifiers, "Shift") };
}

/** A binding Shift beside it leaves as it is. */
function ignoresShift(key: NamedKey, ...modifiers: BrowserModifier[]): MacBinding {
  return { plain: chord(key, ...modifiers), shifted: chord(key, ...modifiers) };
}

/** A binding with no Shift form. */
function noShift(key: NamedKey, ...modifiers: BrowserModifier[]): MacBinding {
  return { plain: chord(key, ...modifiers) };
}

/**
 * A Mac's key bindings (Cocoa's standard ones, which a Mac's browsers act on
 * in a field, but where an entry says otherwise) that the box's Chromium on
 * Linux binds otherwise or not at all, by the Mac's own modifiers held but
 * Shift (Command as `Meta`, Option as `Alt`) and the key, as the chord doing
 * the same there, as measured on it ([MacBinding]), which a page reading keys
 * hears. Every other binding in Playwright's copy of Cocoa's does the same in
 * Blink's Linux key table or has no Linux chord, and goes as its keys, Command
 * as Control. A Mac reads Shift beside Backspace or Delete as the chord
 * without it ([namedKey]), so Shift+Delete deletes forward there, not cuts.
 */
const MAC_CHORDS: Partial<Record<string, MacBinding>> = {
  // Command: to a line's ends and the text's, and deleting to the line's start.
  "Meta ArrowLeft": moves("Home"),
  "Meta ArrowRight": moves("End"),
  "Meta ArrowUp": moves("Home", "Control"),
  "Meta ArrowDown": moves("End", "Control"),
  "Meta Backspace": noShift("Backspace", "Control", "Shift"),
  // Option, and Control and Option with B, F or Backspace: by the word.
  "Alt ArrowLeft": moves("ArrowLeft", "Control"),
  "Alt ArrowRight": moves("ArrowRight", "Control"),
  "Alt Backspace": noShift("Backspace", "Control"),
  "Alt Delete": noShift("Delete", "Control"),
  "Alt+Control KeyB": moves("ArrowLeft", "Control"),
  "Alt+Control KeyF": moves("ArrowRight", "Control"),
  "Alt+Control Backspace": noShift("Backspace", "Control"),
  // Option with Up and Down alone go as their keys, which the box's Chromium scrolls a page for,
  // as a Mac does, and pages bind (an editor's move of a line). With Shift, Chromium on a Mac
  // runs Blink's own move by the paragraph, Linux's Control's.
  "Alt ArrowUp": { shifted: chord("ArrowUp", "Control", "Shift") },
  "Alt ArrowDown": { shifted: chord("ArrowDown", "Control", "Shift") },
  // Option with Page Up and Page Down: the caret a page, Shift or not, as Linux's keys alone.
  "Alt PageUp": ignoresShift("PageUp"),
  "Alt PageDown": ignoresShift("PageDown"),
  // Home and End alone scroll on a Mac, leaving the caret, as no Linux chord does, so go as
  // themselves; with Shift they select to the text's ends, as Linux's do under Control.
  Home: { shifted: chord("Home", "Control", "Shift") },
  End: { shifted: chord("End", "Control", "Shift") },
  // Control: back, forward, up and down a character or a line; to a line's ends, which for A
  // and E are a paragraph's on a Mac, Linux's Home and End stopping where a line wraps; and V
  // down a page, never a paste.
  "Control KeyB": moves("ArrowLeft"),
  "Control KeyF": moves("ArrowRight"),
  "Control KeyP": moves("ArrowUp"),
  "Control KeyN": moves("ArrowDown"),
  "Control KeyA": moves("Home"),
  "Control KeyE": moves("End"),
  "Control ArrowLeft": moves("Home"),
  "Control ArrowRight": moves("End"),
  "Control KeyV": moves("PageDown"),
  // Scrolling a page, as Safari and Firefox on a Mac do, Chrome there doing nothing, and as
  // Linux's keys do, which in a field move the caret with it.
  "Control ArrowUp": ignoresShift("PageUp"),
  "Control ArrowDown": ignoresShift("PageDown"),
  // Deleting a character: back with H or Backspace, forward with D. Backspace's binding would
  // first take an accent off the character, which Chromium does not; Firefox on a Mac does
  // nothing with it.
  "Control KeyH": noShift("Backspace"),
  "Control KeyD": noShift("Delete"),
  "Control Backspace": noShift("Backspace"),
  // No Linux chord kills to a paragraph's end (K) or yanks it back (Y), and the box's Chromium
  // keeps nothing it kills, Blink keeping a kill ring on a Mac alone; transposes (T); opens a
  // line (O), an Enter pressed for it being the field's own, which may submit a form or send a
  // message; or centres the selection (L), which Chrome and Firefox on a Mac do not do either.
  // Each goes as its keys, which the page hears, as a terminal binding them would; of them
  // Linux binds only Y in a field, to redo. So does a quote under Control, typed straight on a
  // Mac but by no Chromium, which types nothing on the box either.
};

/** The Linux chord a Mac's binding of the key named goes as ([MAC_CHORDS]); null for any other. */
function macChord(name: NamedKey | KeyCode, e: Held): Chord | null {
  if (!isApplePlatform()) return null;
  const own: Record<BrowserModifier, boolean> = {
    Alt: e.altKey,
    Control: e.ctrlKey,
    Meta: e.metaKey,
    Shift: false,
  };
  const held = BROWSER_MODIFIERS.filter((m) => own[m]);
  const mac = MAC_CHORDS[held.length > 0 ? `${held.join("+")} ${name}` : name];
  return (e.shiftKey ? mac?.shifted : mac?.plain) ?? null;
}

/**
 * A named key's event as the box takes it: a Mac's binding ([MAC_CHORDS]) as
 * Linux's chord, Shift beside a Mac's deletion dropped, and any other key with
 * the modifiers e holds.
 */
function namedKey(key: NamedKey, e: Held): Chord {
  const deletion = isApplePlatform() && (key === "Backspace" || key === "Delete");
  const read: Held = {
    altKey: e.altKey,
    ctrlKey: e.ctrlKey,
    metaKey: e.metaKey,
    shiftKey: e.shiftKey && !deletion,
  };
  return macChord(key, read) ?? { key, ...holding(modifiersOf(read)) };
}

/**
 * A shortcut's event as the box takes it: a Mac's binding ([MAC_CHORDS]) as
 * Linux's chord, and any other by its key's place ([codeOf]), with the
 * modifiers e holds.
 */
function shortcutKey(
  code: KeyCode,
  e: Held,
): Chord | { code: KeyCode; modifiers: BrowserModifier[] } {
  return macChord(code, e) ?? { code, modifiers: modifiersOf(e) };
}

/** An event's modifiers member: left out with none held. */
function holding(modifiers: BrowserModifier[]): { modifiers?: BrowserModifier[] } {
  return modifiers.length > 0 ? { modifiers } : {};
}

/**
 * The chords the box's Chromium plays on its own clipboard, by the modifiers
 * and the key it would play them with: Blink's key bindings on Linux, the
 * chords a browser on Windows or Linux copies, cuts and pastes with. The
 * module doc says where each goes instead.
 */
const CLIPBOARD: Partial<Record<string, "copy" | "cut" | "paste">> = {
  "Control KeyC": "copy",
  "Control Insert": "copy",
  "Control KeyX": "cut",
  "Shift Delete": "cut",
  "Control KeyV": "paste",
  "Control+Shift KeyV": "paste",
  "Shift Insert": "paste",
};

/**
 * The chords a Mac's browser pastes with that the box binds to nothing, by
 * the modifiers and the key the box would play: Option+Shift+Command+V, Paste
 * and Match Style in Safari and Firefox and Chrome's alternate for it.
 */
const MAC_PASTES = new Set(["Alt+Control+Shift KeyV"]);

/**
 * What the chord e pressed does to a clipboard, by key, its event as the box
 * would play it ([CLIPBOARD], [MAC_PASTES]). A Mac copies, cuts and pastes
 * with Command, so there a letter under Control without it is none of these:
 * a text binding, or the page's own, as a terminal's Control+C.
 */
function clipboardOf(key: Kind<"key">, e: Held): "copy" | "cut" | "paste" | undefined {
  const chord = `${key.modifiers?.join("+") ?? ""} ${key.key ?? key.code}`;
  if (!isApplePlatform()) return CLIPBOARD[chord];
  if (key.code && !e.metaKey) return undefined;
  return MAC_PASTES.has(chord) ? "paste" : CLIPBOARD[chord];
}

/** The box's keys typing a character but a letter or a digit, each with what it types, then under Shift. */
const CHARACTER_KEYS = Object.entries(BROWSER_KEY_CHARACTERS) as [KeyCode, string][];

/** Whether chars, a key's, holds char: as typed under shift, or either way where shift is left out. */
function types(chars: string, char: string, shift?: boolean): boolean {
  const [plain, shifted = plain] = [...chars];
  return shift === undefined
    ? char === plain || char === shifted
    : char === (shift ? shifted : plain);
}

/**
 * The key a shortcut names by its place on the box's US layout: the letter or
 * digit typed; else a digit row's key by its own place, whatever it types;
 * else the key typing the character typed, the person's own where it does
 * (the keypad's staying the keypad's), else one typing it under the Shift
 * they hold; else the key's own place, as where only the other Shift types
 * it, the key bearing it typing another character there. Shift stays as
 * held: the box presses no modifier the person did not.
 */
function codeOf(e: { key: string; code: string; shiftKey: boolean }): KeyCode | null {
  const typed = e.key.length === 1 ? e.key.toUpperCase() : "";
  if (/^[A-Z]$/.test(typed)) return `Key${typed}` as KeyCode;
  if (/^\d$/.test(typed)) return `Digit${typed}` as KeyCode;
  const own = CODES.has(e.code) ? (e.code as KeyCode) : null;
  if (/^Digit\d$/.test(e.code)) return own;
  const typing =
    CHARACTER_KEYS.find(([code, chars]) => code === e.code && types(chars, e.key)) ??
    CHARACTER_KEYS.find(([, chars]) => types(chars, e.key, e.shiftKey));
  return typing ? typing[0] : own;
}

/** text as the box takes it: its line ends as line feeds, and no control but those and the tab. */
export function committed(text: string): string {
  return text.replace(/\r\n?/g, "\n").replace(/[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/g, "");
}

/** A wheel's delta within the engine's bound. */
function wheelDelta(delta: number): number {
  return Math.max(-BROWSER_WHEEL_MAX, Math.min(BROWSER_WHEEL_MAX, delta));
}

/** A point read on the picture: where it lands on the page, and the frame it was read on. */
interface Point {
  x: number;
  y: number;
  frame: BrowserFrameRef;
}

/** One picture's and its sink's listeners, made once a panel ([useCapture]) and reading its newest options. */
class Capturer {
  options!: CaptureOptions;
  private sinkEl: HTMLTextAreaElement | null = null;
  /** The buttons the person holds down on the picture, as sent, by the DOM's: a let go is its press's. */
  private readonly buttons = new Map<number, MouseButton>();
  /**
   * The click last pressed on the picture: whether a press of it went, whether
   * one was then kept from the page, which ends it there, and how many of its
   * presses went nowhere before any went, which the page never had.
   */
  private click = { went: false, cut: false, before: 0 };
  /**
   * Where the page last had the pointer while a button is down on it, and
   * whether a move was kept from it since, the picture having moved.
   */
  private drag: { at: Point; held: boolean } | null = null;
  /** Escape held: its modifiers, and whether another key cut its hold short and sent it. */
  private escape: { modifiers: BrowserModifier[]; sent: boolean } | null = null;
  private leaveTimer: ReturnType<typeof setTimeout> | undefined;
  /** The keys pressed on the sink and still down, by their place: only these repeat as the page's. */
  private readonly down = new Set<string>();
  /** An input method is composing in the sink, whose words stay there until it commits. */
  private composing = false;
  /**
   * The finger on the picture: its pointer, where it went down on the screen,
   * and, once it moved past a tap, the page's point it last scrolled from.
   */
  private finger: { id: number; x: number; y: number; from: Point | null } | null = null;
  /** Whether the key last gone down is a space under Shift left to the sink, whose text says so. */
  private shiftSpace = false;
  /**
   * When the person pressed the key the sink was let make an edit, a copy or a
   * cut on, until that takes it ([editedAt]), a key is let go or the sink loses
   * focus.
   */
  private keyAt: number | null = null;

  private point(el: Element, clientX: number, clientY: number): Point | null {
    const frame = this.options.frame();
    const p = frame && pagePoint(frame, contentBox(el), clientX, clientY);
    return p ? { x: p.x, y: p.y, frame: { boot: frame.boot, seq: frame.seq } } : null;
  }

  /** Focuses the sink, where keys go to the page. */
  readonly focus = (): void => {
    this.sinkEl?.focus({ preventScroll: true });
  };

  /** Lets go of what the box holds down, as the person's hands leave the browser. */
  private letGo(): void {
    this.buttons.clear();
    this.drag = null;
    this.options.outbox.release();
  }

  /**
   * How many presses of its click the page has had with one of detail clicks,
   * made where the picture had stood or not; null where it goes nowhere. So
   * no page reads a double click it never had the first of, and a person
   * whose press went nowhere and who presses again at once, which their
   * browser counts as the same click's, is not held off past the picture's
   * standing.
   */
  private clickOf(detail: number, stood: boolean): number | null {
    if (detail <= 1) this.click = { went: false, cut: false, before: 0 };
    const click = this.click;
    const press = Math.max(detail, 1);
    if (!stood || click.cut) {
      if (click.went) click.cut = true;
      else click.before = press;
      return null;
    }
    click.went = true;
    return press - click.before;
  }

  private sendEscape(modifiers: BrowserModifier[], at: number): void {
    this.options.outbox.push(
      [{ kind: "key", action: "press", key: "Escape", ...holding(modifiers) }],
      at,
    );
  }

  /** When the person made the edit, copy or cut e reports: as they pressed its key, where the sink was let make it on one. */
  private editedAt(e: { timeStamp: number }): number {
    const at = this.keyAt ?? e.timeStamp;
    this.keyAt = null;
    return at;
  }

  /**
   * Claims e and sends key, the box's for it (nothing where the box takes
   * none), but a clipboard's chord goes through the person's clipboard
   * ([clipboardOf]): a paste is left to the browser, unclaimed.
   */
  private sendKey(e: KeyboardEvent<HTMLTextAreaElement>, key: Kind<"key"> | null): void {
    const clip = key && clipboardOf(key, e);
    // The browser's own paste, whose text the paste event reads.
    if (clip === "paste") {
      this.keyAt = e.timeStamp;
      return;
    }
    e.preventDefault();
    if (!key) return;
    const { outbox } = this.options;
    if (clip) this.options.onCopy(outbox.copy(clip === "cut" ? [key] : [], e.timeStamp));
    else outbox.push([key], e.timeStamp);
  }

  /** Ends the leave hold, sending nothing. */
  readonly stop = (): void => {
    clearTimeout(this.leaveTimer);
    this.leaveTimer = undefined;
    this.escape = null;
  };

  /** Capture ends: focus leaves the sink, a finger scrolls no more, and what the box holds down is let go. */
  readonly leave = (): void => {
    this.stop();
    this.finger = null;
    // The sink's blur lets go (its onBlur); one without focus lets go here.
    if (this.sinkEl && this.sinkEl === document.activeElement) this.sinkEl.blur();
    else this.letGo();
  };

  private readonly leftByHold = (): void => {
    this.leave();
    this.options.onLeave();
  };

  private readonly wheel = (e: WheelEvent): void => {
    const frame = this.options.frame();
    const el = e.currentTarget;
    const at = el instanceof Element ? this.point(el, e.clientX, e.clientY) : null;
    if (!frame || !at || !this.options.outbox.accepting()) return;
    e.preventDefault();
    // A page across is the viewport's width, a page down its height, in CSS pixels.
    const unit = (page: number): number =>
      e.deltaMode === WheelEvent.DOM_DELTA_LINE
        ? WHEEL_LINE_PX
        : e.deltaMode === WheelEvent.DOM_DELTA_PAGE
          ? page / frame.page_scale
          : 1;
    const dx = wheelDelta(e.deltaX * unit(frame.device_width));
    const dy = wheelDelta(e.deltaY * unit(frame.device_height));
    if (dx === 0 && dy === 0) return;
    this.options.outbox.push(
      [{ kind: "wheel", ...at, dx, dy, ...holding(modifiersOf(e)) }],
      e.timeStamp,
    );
  };

  /** Safari's Edit menu offers Copy and Cut over the sink's caret only once these are cancelled. */
  private readonly offerClipboard = (e: Event): void => {
    e.preventDefault();
  };

  private readonly beforeInput = (e: InputEvent): void => {
    const shifted = this.shiftSpace;
    this.shiftSpace = false;
    if (e.isComposing) return;
    const key = EDITS[e.inputType];
    const text = e.inputType === "insertText" && e.data ? committed(e.data) : "";
    if (!key && !text) return;
    e.preventDefault();
    const at = this.editedAt(e);
    if (key) this.options.outbox.push([{ kind: "key", action: "press", key }], at);
    else if (shifted && text === BROWSER_SHIFT_SPACE.text) {
      const { modifiers } = BROWSER_SHIFT_SPACE;
      this.options.outbox.push(
        [{ kind: "text", ...BROWSER_SHIFT_SPACE, modifiers: [...modifiers] }],
        at,
      );
    } else this.options.outbox.push([{ kind: "text", text, source: "typed" }], at);
  };

  /** A finger let go of the picture, or taken by the browser for a pinch: it scrolls no more. */
  private readonly lift = (e: PointerEvent<HTMLElement>): void => {
    if (this.finger?.id === e.pointerId) this.finger = null;
  };

  readonly picture = {
    ref: (el: HTMLElement | null) => {
      el?.addEventListener("wheel", this.wheel, { passive: false });
      return () => el?.removeEventListener("wheel", this.wheel);
    },
    onPointerDown: (e: PointerEvent<HTMLElement>): void => {
      if (!this.options.outbox.accepting()) return;
      e.currentTarget.setPointerCapture?.(e.pointerId);
      if (e.pointerType === "touch" && e.isPrimary) {
        this.finger = { id: e.pointerId, x: e.clientX, y: e.clientY, from: null };
      }
    },
    // A FINGER DRAGGED SCROLLS THE PAGE, as a wheel turned where it is, by the
    // page's pixels it moved over: the page follows the finger.
    onPointerMove: (e: PointerEvent<HTMLElement>): void => {
      const finger = this.finger;
      if (finger?.id !== e.pointerId) return;
      const el = e.currentTarget;
      if (finger.from === null) {
        if (Math.hypot(e.clientX - finger.x, e.clientY - finger.y) <= TOUCH_SLOP_PX) return;
        finger.from = this.point(el, finger.x, finger.y);
      }
      const at = this.point(el, e.clientX, e.clientY);
      const from = finger.from;
      if (!at || !from || !this.options.outbox.accepting()) return;
      finger.from = at;
      const dx = wheelDelta(from.x - at.x);
      const dy = wheelDelta(from.y - at.y);
      if (dx === 0 && dy === 0) return;
      this.options.outbox.push([{ kind: "wheel", ...at, dx, dy }], e.timeStamp);
    },
    onPointerUp: this.lift,
    onPointerCancel: this.lift,
    onMouseDown: (e: MouseEvent<HTMLElement>): void => {
      const { outbox } = this.options;
      if (!outbox.accepting()) return;
      e.preventDefault();
      // A PRESS MADE AS THE PICTURE MOVED was aimed at a point it no longer
      // shows: it goes nowhere, said, and takes the keyboard from the page,
      // where what is typed next would go to what had the focus before.
      const click = this.clickOf(e.detail, this.options.stood(e.timeStamp));
      if (click === null) {
        outbox.moved();
        this.options.away();
        return;
      }
      this.sinkEl?.focus({ preventScroll: true });
      const button = buttonOf(e);
      const at = this.point(e.currentTarget, e.clientX, e.clientY);
      if (!button || !at) return;
      const clicks = Math.min(click, BROWSER_MAX_CLICKS);
      const held = holding(modifiersOf(e));
      if (
        outbox.push(
          [{ kind: "mouse", action: "down", ...at, button, clicks, ...held }],
          e.timeStamp,
        )
      ) {
        this.buttons.set(e.button, button);
        this.drag = { at, held: false };
      }
    },
    onMouseMove: (e: MouseEvent<HTMLElement>): void => {
      const at = this.point(e.currentTarget, e.clientX, e.clientY);
      if (!at || !this.options.outbox.accepting()) return;
      // A DRAG MADE AS THE PICTURE MOVED waits for it to stand, the page
      // keeping the pointer where it last had it.
      if (this.drag) {
        if (!this.options.stood(e.timeStamp)) {
          this.drag.held = true;
          return;
        }
        this.drag = { at, held: false };
      }
      this.options.outbox.push(
        [{ kind: "mouse", action: "move", ...at, ...holding(modifiersOf(e)) }],
        e.timeStamp,
      );
    },
    onMouseUp: (e: MouseEvent<HTMLElement>): void => {
      // No paste of the person's own selection, as the module doc says.
      if (e.button === 1) e.preventDefault();
      // As its press went: a Mac's secondary click's, Control let go first or not.
      const button = this.buttons.get(e.button);
      if (!button) return;
      this.buttons.delete(e.button);
      const drag = this.drag;
      if (this.buttons.size === 0) this.drag = null;
      // LET GO AS THE PICTURE MOVED, where the page last had the pointer: a
      // drag ends where it went while the person saw the picture stand.
      const stood = this.options.stood(e.timeStamp);
      const at = stood || !drag ? this.point(e.currentTarget, e.clientX, e.clientY) : drag.at;
      const up: BrowserInputEvent | null = at && { kind: "mouse", action: "up", ...at, button };
      // Let go off the page, or not taken, the press still ends.
      if (!up || !this.options.outbox.push([{ ...up, ...holding(modifiersOf(e)) }], e.timeStamp)) {
        this.options.outbox.release(e.timeStamp);
      }
      // SAID ONCE THE LET GO IS QUEUED, the act the words are of: said before
      // it, the box applying it would clear them at once.
      if (!stood && drag?.held) this.options.outbox.moved();
    },
    onAuxClick: (e: MouseEvent<HTMLElement>): void => {
      if (e.button === 1) e.preventDefault();
    },
    onContextMenu: (e: MouseEvent<HTMLElement>): void => {
      if (this.options.outbox.accepting()) e.preventDefault();
    },
  };

  readonly sink = {
    ref: (el: HTMLTextAreaElement | null) => {
      this.sinkEl = el;
      el?.addEventListener("beforeinput", this.beforeInput);
      el?.addEventListener("beforecopy", this.offerClipboard);
      el?.addEventListener("beforecut", this.offerClipboard);
      return () => {
        el?.removeEventListener("beforeinput", this.beforeInput);
        el?.removeEventListener("beforecopy", this.offerClipboard);
        el?.removeEventListener("beforecut", this.offerClipboard);
        if (this.sinkEl === el) this.sinkEl = null;
      };
    },
    onKeyDownCapture: (e: KeyboardEvent<HTMLTextAreaElement>): void => {
      this.shiftSpace = false;
      this.keyAt = null;
      if (isComposing(e)) {
        this.keyAt = e.timeStamp;
        return;
      }
      const place = e.code || e.key;
      if (e.repeat && !this.down.has(place)) {
        e.preventDefault();
        return;
      }
      this.down.add(place);
      const held = modifiersOf(e);
      if (matchesRow("browser.leave", e.nativeEvent)) {
        e.preventDefault();
        if (this.escape) return;
        this.escape = { modifiers: held, sent: false };
        this.leaveTimer = setTimeout(this.leftByHold, LEAVE_HOLD_MS);
        return;
      }
      if (this.escape && !this.escape.sent) {
        // Another key cuts the hold short: the person meant Escape, and it goes first.
        clearTimeout(this.leaveTimer);
        this.escape.sent = true;
        this.sendEscape(this.escape.modifiers, e.timeStamp);
      }
      const ask = e.key === "Tab" && !e.altKey && !e.ctrlKey && !e.metaKey && this.options.asked();
      if (ask) {
        e.preventDefault();
        ask.focus();
        return;
      }
      if (BARE.has(e.key)) {
        e.preventDefault();
        return;
      }
      if (NAMED.has(e.key)) {
        this.sendKey(e, { kind: "key", action: "press", ...namedKey(e.key as NamedKey, e) });
        return;
      }
      // AltGr types a character. A Mac has none, though Firefox there reports Option as one.
      const apple = isApplePlatform();
      const altGraph = !apple && e.getModifierState("AltGraph");
      const shortcut = !altGraph && (e.ctrlKey || e.metaKey || (!apple && e.altKey));
      // A character goes as the text the sink commits, a space under Shift saying so.
      if (!shortcut) {
        this.keyAt = e.timeStamp;
        if (e.key === " " && e.shiftKey) this.shiftSpace = true;
        return;
      }
      const code = codeOf(e);
      this.sendKey(e, code ? { kind: "key", action: "press", ...shortcutKey(code, e) } : null);
    },
    onKeyUp: (e: KeyboardEvent<HTMLTextAreaElement>): void => {
      this.down.delete(e.code || e.key);
      this.keyAt = null;
      const escape = this.escape;
      // The hold's key let go, whatever is held now: a modifier may have gone down since.
      if (!escape || !isRowKey("browser.leave", e.nativeEvent)) return;
      e.preventDefault();
      this.stop();
      if (!escape.sent) this.sendEscape(escape.modifiers, e.timeStamp);
    },
    onCompositionStart: (): void => {
      this.composing = true;
    },
    onCompositionEnd: (e: CompositionEvent<HTMLTextAreaElement>): void => {
      this.composing = false;
      e.currentTarget.value = "";
      const text = committed(e.data);
      if (!text) return;
      this.options.outbox.push([{ kind: "text", text, source: "ime" }], this.editedAt(e));
    },
    // The sink holds no words but a composition's, which an input method reads back.
    onInput: (e: FormEvent<HTMLTextAreaElement>): void => {
      if (!this.composing) e.currentTarget.value = "";
    },
    onPaste: (e: ClipboardEvent<HTMLTextAreaElement>): void => {
      e.preventDefault();
      const text = committed(e.clipboardData.getData("text/plain"));
      if (!text) return;
      this.options.outbox.push([{ kind: "text", text, source: "paste" }], this.editedAt(e));
    },
    // The browser's own Copy and Cut, claimed, as the outbox's copy does the
    // whole of each (the module doc). A key the capture claims runs neither.
    onCopy: (e: ClipboardEvent<HTMLTextAreaElement>): void => {
      e.preventDefault();
      this.options.onCopy(this.options.outbox.copy([], this.editedAt(e)));
    },
    onCut: (e: ClipboardEvent<HTMLTextAreaElement>): void => {
      e.preventDefault();
      const cut: BrowserInputEvent = {
        kind: "key",
        action: "press",
        code: "KeyX",
        modifiers: ["Control"],
      };
      this.options.onCopy(this.options.outbox.copy([cut], this.editedAt(e)));
    },
    onBlur: (): void => {
      this.down.clear();
      this.keyAt = null;
      this.stop();
      this.letGo();
    },
    inputMode: "none" as const,
    autoCapitalize: "off",
    autoComplete: "off",
    autoCorrect: "off",
    spellCheck: false,
  };
}

/** The text-input mode's draft. */
interface Draft {
  words: string;
  /** Whether any of words may have come in other than by typing. */
  pasted: boolean;
  /** Whether the field ever held such words, which an undo may bring back. */
  pastedBefore: boolean;
}

/**
 * The draft as an edit leaves it, holding words. An edit that is not typing (a
 * paste, a drop, one that does not say) may have brought words in; an undo or
 * a redo does not say whose words it brings back, so it may bring any the
 * field held. Words typed over the whole draft leave nothing of it; an input
 * method's may be a pasted word it took up again, so they clear nothing.
 */
function edited(draft: Draft, words: string, edit: Event): Draft {
  const { inputType, data } = edit instanceof InputEvent ? edit : { inputType: "", data: null };
  const undone = inputType === "historyUndo" || inputType === "historyRedo";
  const broughtIn = !undone && !TYPING.test(inputType);
  const pastedBefore = draft.pastedBefore || broughtIn;
  const typedOver = inputType === "insertText" && data === words;
  const pasted = undone ? pastedBefore : broughtIn || (draft.pasted && !typedOver);
  return { words, pasted: pasted && words !== "", pastedBefore };
}

/** The capture's props for the picture, its sink and the text-input mode's field, and its end. */
export interface Capture {
  /** Spread on the frame's `<img>`. */
  picture: Capturer["picture"];
  /** Spread on a visually hidden `<textarea>` beside it, where keys and text are read. */
  sink: Capturer["sink"];
  /**
   * The text-input mode's field, for input methods and phones: what it holds
   * goes as one text at Enter or [send], a paste where any of it may have come
   * in other than by typing, and stays where it is not taken.
   */
  field: {
    value: string;
    onChange: (e: ChangeEvent<HTMLTextAreaElement | HTMLInputElement>) => void;
    onKeyDown: (e: KeyboardEvent<HTMLTextAreaElement | HTMLInputElement>) => void;
  };
  /** Sends the field's words, at at, the `timeStamp` of the event that sent them. */
  send: (at: number) => void;
  /** Capture ends while the hold goes on, as the panel leaves view: what is held is let go. */
  leave: () => void;
  /** Focuses the sink, where keys go to the page, as an answer to what the page asked hands it back. */
  focus: () => void;
}

/** A held browser's capture of a person's input: made once a panel, and reading its newest options. */
export function useCapture(options: CaptureOptions): Capture {
  const [capturer] = useState(() => new Capturer());
  capturer.options = options;
  const [draft, setDraft] = useState<Draft>({ words: "", pasted: false, pastedBefore: false });
  // Coming down ends a leave hold, and sends nothing.
  useEffect(() => capturer.stop, [capturer]);
  const send = (at: number): void => {
    const text = committed(draft.words);
    const source = draft.pasted ? "paste" : "typed";
    if (text && options.outbox.push([{ kind: "text", text, source }], at)) {
      setDraft({ ...draft, words: "", pasted: false });
    }
  };
  return {
    picture: capturer.picture,
    sink: capturer.sink,
    field: {
      value: draft.words,
      onChange: (e) => {
        const words = e.target.value;
        const edit = e.nativeEvent;
        setDraft((d) => edited(d, words, edit));
      },
      onKeyDown: (e) => {
        if (e.key !== "Enter" || e.shiftKey || isComposing(e)) return;
        e.preventDefault();
        send(e.timeStamp);
      },
    },
    send,
    leave: capturer.leave,
    focus: capturer.focus,
  };
}
