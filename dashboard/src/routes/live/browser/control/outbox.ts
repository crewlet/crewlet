/**
 * A person's input to a seat's browser while they hold it: queued as the
 * capture makes it, sent a batch at a time at the engine's pace, each batch
 * sent again while a later try may be answered, and every answer read as the
 * route's reference has it (docs/reference/api-endpoints.md,
 * `POST /executors/{turn_id}/browser/input`).
 *
 * # One outbox a launch's store
 *
 * The box knows a batch again by its epoch and `seq` alone, so every panel
 * showing a launch sends through one outbox ([outboxOf]), kept beside the
 * launch's control store and numbering one sequence. It reads the store's
 * hold (its take, epoch, lease and phase) and the newest view's boot, and
 * tells the store what became of the input ([ControlStore.queued],
 * [ControlStore.recheck], [ControlStore.inputRefused]).
 *
 * # When a batch goes
 *
 * The moment nothing is in flight, the store holds the browser and is not
 * checking the hold, the boot is known, and the bucket has a token: a lone
 * click goes at once, and what the person does while a batch is out goes in
 * the next. The bucket mirrors the job's (`BROWSER_BATCH_RATE` a second,
 * `BROWSER_BATCH_BURST` beside them), every try paying, so the job's bucket
 * never refuses a batch; the node's may, and its wait is kept. A try pays as
 * its answer comes, the latest the job's bucket can have charged it, so a
 * try the network held longer than the next cannot leave the job's bucket
 * shorter than this one.
 *
 * # A batch is frozen at its first send
 *
 * A batch takes queued groups in order, whole (a copy and the cut after it),
 * at most `BROWSER_BATCH_MAX_EVENTS` events and `BROWSER_BATCH_MAX_BYTES` of
 * UTF-8, one copy, and the next `seq` of the epoch, from 1. Its body never
 * changes, since the box plays a `seq` once and answers it again from what it
 * did. It goes again as it was where a later try may be answered: after the
 * wait the engine names on a `503` (an outcome unknown among them); after the
 * wait any `429` names, a second at least, as the store reads it
 * ([namedWaitMs]); and on the backoff where nothing answered it (a gateway's
 * or a proxy's answer included) or its body did not reach the engine whole
 * (`400 unreadable_body`, which asks for it again).
 * `control_arming` holds it until the store is held. Nothing else goes again,
 * as no other refusal is asked again (docs/reference/dashboard-design.md, "A
 * retry is the engine's to schedule"): a `503` naming no wait is a node no
 * wait repairs, said with its refusal, and the engine's other `5xx` leaves
 * what became of the batch unknown. A refusal the engine made before the
 * seat's holder heard of the try (`400`, `403`, `413`, `415`, a `503` naming
 * no wait) frees its `seq` for the next, unless an earlier try may have
 * reached the holder (nothing answered it, or its outcome was unknown), which
 * keeps it used.
 *
 * # Input waits a lease at most
 *
 * What the person does meanwhile waits behind the batch in flight, and no act
 * of theirs is sent, or sent again, a lease (`ttl_ms`, as long as the engine
 * keeps a hold nobody renews) after they did it, or after the word that
 * vouched for it: the hold's renewals go on while the box answers no batch, so
 * the hold's end bounds nothing. An act that old is dropped with all they did
 * after it, which may rest on it (text typed after a click never played would
 * land elsewhere), and said `lost`: a batch holding one is given up, its `seq`
 * freed unless a try may have reached the holder, with the queue behind it,
 * and a queue is dropped from its first such act on. A move and a release are
 * no act of the person's: a move played late moves a pointer, and a release
 * must land.
 *
 * # Coalesced while queued, never once sent
 *
 * Moves in a row keep the last, wheels at one point sum within
 * `BROWSER_WHEEL_MAX`, and text of one source runs together up to
 * `BROWSER_TEXT_MAX_CHARS` characters; a text longer than that, a paste or a
 * commit, is not sent and the panel says so, since the panel never cuts a
 * person's words.
 *
 * # What is dropped is never replayed
 *
 * A refused event and those after it, a batch the box gave up
 * (`out_of_order`, after which a `release` goes numbered as the box expects),
 * a batch the engine refused or could not read, and input past its lease are
 * dropped, and the panel says so, with how many characters of a text refused
 * part way went first: a click played late could act on a page that has moved
 * on. A notice stands until another replaces it, or an act the person did
 * since is applied or asked about: what they had done before it says nothing
 * of it. A copy refused `no_selection` drops nothing, its answer saying it:
 * with nothing selected it copied nothing and changed nothing, so it clears a
 * notice as an act applied does, and what followed it in its batch, a cut's
 * keys among them, goes next, as the person's own browser would go on, ahead
 * of what they did since.
 *
 * # What needs the person's word waits for it
 *
 * Input the box cannot answer for it refuses `unknown_field`, naming an id
 * whose letter says what it asks about ([InputAsk]), and the person's input is
 * held, so none of it lands elsewhere first. On their word
 * ([Outbox.confirmAsk]) the id goes in a `confirm_field`, then what it did not
 * play: of a text only what it did not type, counted in code points (`typed`),
 * since sent whole its start would be typed twice, then what followed it in its
 * batch, ahead of what they did meanwhile. The box keeps the word a hold at
 * most, and while its id is among the last thousand it named: on a page, a
 * frame or a field in a document it read (a canvas) while that document is
 * there, a frame asking on its own, and where the typing may reach a document
 * it could not read (a frame it cannot enter) until any frame of the page
 * navigates or goes. A later batch is then refused under a new id, and asked
 * about again. The word vouches for what it asked about and for the
 * typing, text and keys, that runs on from it, which go within a lease of the
 * word; what they did from their first other act on keeps its age. A key typed
 * may move the focus or load another page, so the rest may be refused in turn,
 * and is asked about again or dropped. Kept out ([Outbox.dismissAsk]), all that
 * was held is dropped, and said, since what they did after it may rest on it: a
 * press on a form's button after the text kept out of it would send the form
 * without it. A copy held is answered once, as it plays or is dropped. A word
 * whose batch was lost is never given again unasked: the box may not have heard
 * it, so the next refusal asks again. An id of a letter this build does not
 * know is never asked about, since it could not say what the person would let
 * in: what it was refused for is dropped and said. A word answers the ask it
 * was given to alone, never one drawn after it.
 *
 * An answer to a page's dialog, a prompt's text with the word naming its
 * prompt, waits on no word asked, nor does a release in place of what was
 * dropped. The box plays none of the person's input on a page while a dialog
 * is open there, so what waits on a word could not play until the dialog is
 * answered, and rests on no answer: the answer goes ahead of it, and of what
 * the person did meanwhile, which waits with it, judged stale only once the
 * word comes, and kept where an answer ahead is dropped. What goes ahead goes
 * in batches of its own, before the word once it is given, since the box plays
 * nothing after an event it refuses. One ask waits at a time: an answer
 * refused for a word while another is asked is dropped and said.
 *
 * # What the box holds pressed
 *
 * The outbox keeps what the box holds down as the events it applied say: the
 * buttons and keys pressed and not let go, and the modifiers each pointer, key
 * or text event plays with (a text's none but a space's Shift), which the box
 * keeps down until a later one plays with others, a text typed only in part
 * among them; a release, or a tab put in view, lets go of all. Where events
 * dropped would have let go of any of it, a modifier included, or a batch
 * dropped may have pressed some, a `release` goes in their place; and
 * [Outbox.release] lets go of it as the person's hands leave.
 *
 * # A new boot
 *
 * A view naming another boot, or a batch refused `boot_changed`, means the
 * browser restarted: what is queued and asked against the old boot, whose
 * points, ids and fields were that boot's, is dropped, what the box held
 * pressed is forgotten as the box forgets it, and nothing more is sent until a
 * view of a new boot comes. A batch already sent is still answered, its copy
 * settled and its `seq` read as above, but it says nothing more: the restart
 * was said, and what it asks about was the old boot's. A browser never returns
 * to a boot it left, so a view naming one, from a stream behind another, is
 * not a new boot.
 *
 * # How fast the input shows
 *
 * Each batch is stamped with the instant of the first thing the person did of
 * it but move the pointer, as the DOM event the panel read it from says
 * ([actedAt]), so the wait of a page too busy to read the event at once counts;
 * what waited on their word, no earlier than the word, the time they took to
 * give it being theirs. What goes ahead of a word ([Group.ahead]) waited on
 * none, and keeps its own. A move, no act of the person's ("Input waits a lease
 * at most"), dates no batch, a button held or not: the box lists a batch on the
 * first frame showing a change drawn within 250 ms of it, so a move that draws
 * nothing, on its way to a click or to a button's let go, is listed on the
 * frame showing that, and would time the pointer's travel, not how fast input
 * shows. How fast hovering and dragging show goes unmeasured, even where a move
 * draws at once, as a slider's does. A release made as their hands leave, or in
 * place of what was dropped, is nothing they did on the page ([Group.theirs])
 * and dates no batch either; one for a button they let go off the page goes
 * with their let go. The panel says which batches a frame it painted shows, and
 * when ([Outbox.painted]), as the frame's tag lists them: those it is the first
 * to show the change of, which only the box knows. From stamp to paint is the
 * batch's sample, in whole milliseconds, taken once: numbers alone, never a
 * word of what it carried. It rides the next batch made, and one is made only
 * once the batch before it is answered or given up, so a sample goes once both
 * its batch's answer and its paint are known, in either order; it goes once,
 * whatever becomes of the batch carrying it. At most
 * `BROWSER_LATENCY_MAX_SAMPLES` ride one batch, the oldest dropped past that,
 * and only where they fit beside the person's events, else they wait for the
 * next. The engine refuses a batch whole for one sample it does not take, the
 * person's events with it, so a sample past `BROWSER_LATENCY_MAX_MS`, or of
 * another hold, is never sent. A batch no tag lists gives none: it changed
 * nothing on screen, or was refused. Nor does one holding nothing the person
 * did but move the pointer, one done before the stream showing it opened (the
 * person had looked away, and that wait is no screen's), nor a hold's last,
 * which no batch follows.
 *
 * Nothing a person types, pastes or copies is logged here.
 */

import {
  BROWSER_ASK_LETTERS,
  BROWSER_BATCH_BURST,
  BROWSER_BATCH_MAX_BYTES,
  BROWSER_BATCH_MAX_EVENTS,
  BROWSER_BATCH_RATE,
  BROWSER_BATCH_RESULTS,
  BROWSER_INPUT_REFUSALS,
  BROWSER_LATENCY_MAX_MS,
  BROWSER_LATENCY_MAX_SAMPLES,
  BROWSER_TEXT_MAX_CHARS,
  BROWSER_WHEEL_MAX,
} from "~/contract/browser.ts";
import type { BrowserPaint } from "~/lib/useBrowserStream.ts";
import { pathSegment, rest, RestError } from "~/protocol/rest.ts";
import type {
  BrowserInputBody,
  BrowserInputEvent,
  BrowserInputPlayed,
  BrowserLatencySample,
} from "~/protocol/types.ts";
import { namedWaitMs, type ControlState, type ControlStore } from "./store.ts";

/** Why a box refused an event, as its answer names it. */
export type InputRefusal = (typeof BROWSER_INPUT_REFUSALS)[number];

/**
 * What became of a copy: the text it read, `cut` where the box cut it to
 * fit; the box's refusal, its reason null for one this build does not know;
 * or `lost`, never played or played with nothing read back.
 */
export type CopyAnswer =
  | { kind: "copied"; text: string; cut: boolean }
  | { kind: "refused"; reason: InputRefusal | null }
  | { kind: "lost" };

/** What the box asks the person's word about, as its id's letter says. */
export type AskedAbout = "field" | "page" | "prompt";

/**
 * The person's word, asked before their input goes where the box cannot answer
 * for it: `field`, one field it could not read; `page`, a page's own key
 * listeners, or a frame's, which get their text as keys anywhere in that
 * document while the box keeps the word (the module doc's "What needs the
 * person's word waits for it"); `prompt`, a page's prompt, their text its
 * answer.
 */
export interface InputAsk {
  what: AskedAbout;
  /** The id their word names, another for another field, document or prompt. */
  id: string;
  /** How many characters of the text that waits went first, over every batch that carried some of it. */
  typed: number;
}

/**
 * What the panel says of the person's input, until another replaces it, or an
 * act of theirs ([acted]) done since is applied, asked about, or a copy of
 * nothing. `typed` is how many characters of the text dropped went first, as
 * [InputAsk] counts them, 0 for none.
 */
export type InputNotice =
  /**
   * The box refused an event, and it and those after it are dropped: the reason
   * null for one this build does not know, and `unknown_field` only where it
   * cannot tell what is asked about, or another word is asked.
   */
  | { kind: "refused"; reason: InputRefusal | null; typed: number }
  /** What the person kept out, dropped with all they had done since but an answer to a page's dialog. */
  | { kind: "kept_out"; typed: number }
  /**
   * Input the box gave up, whose answer could not be read or whose fate is
   * unknown; or which waited past its lease, with all done after it.
   */
  | { kind: "lost" }
  /** A batch refused before the browser saw it: a `403`, while the hold is checked, or a `503` naming no wait. */
  | { kind: "unplayed"; refusal: RestError }
  /** A batch the engine could not read. */
  | { kind: "unreadable" }
  /** A text past the bound, not sent. */
  | { kind: "too_long" }
  /** The browser restarted, what it had not played dropped. */
  | { kind: "restarted" }
  /**
   * A press, or a drag's let go, made as the picture moved where it could
   * not be kept (`steady.ts`), kept from the point of the page it was aimed
   * at.
   */
  | { kind: "moved" };

/** The person's input as the panel draws it. */
export interface OutboxState {
  /** The box plays no input for this hold (`control_unavailable`): Hand back is left. */
  unavailable: boolean;
  /**
   * The boot input goes under: the newest view's, never one the browser has
   * left, and "" before any and once it has left that. A dialog's or a
   * select's id names another in another boot.
   */
  boot: string;
  /** What waits on the person's word, the rest of their input behind it; null with nothing asked. */
  ask: InputAsk | null;
  notice: InputNotice | null;
}

/**
 * The input route's deadline. FOUR SECONDS, A JUDGMENT: the seat's holder
 * answers within its 2 s budget (`browser.InputBudget`), or the node answers
 * `503` with the outcome unknown, and 2 s more covers the person's own round
 * trip at the slow end; a measure of that round trip in use may move it. A
 * batch waits no longer, since every batch after it waits on its answer.
 */
const INPUT_TIMEOUT_MS = 4_000;

/** The input backoff's first step and its ceiling, in ms ([inputBackoffMs]). */
const INPUT_BACKOFF_FIRST_MS = 250;
const INPUT_BACKOFF_MAX_MS = 2_000;

/**
 * The wait before a batch goes again after `failed` tries in a row the engine
 * named no wait for: 250 ms doubling to 2 s, each drawn between half its step
 * and the step. Input seconds late is worth little, so the ceiling is the
 * holder's own budget for answering a batch, and the jitter keeps the panels a
 * node's restart failed together from sending in step.
 */
function inputBackoffMs(failed: number): number {
  const step = Math.min(INPUT_BACKOFF_FIRST_MS * 2 ** failed, INPUT_BACKOFF_MAX_MS);
  return step / 2 + (Math.random() * step) / 2;
}

/**
 * The wait before a batch err refused goes again as it was, or null where it
 * does not (the module doc's "A batch is frozen at its first send"); `failed`
 * counts the backoff's steps, one taken where it is used.
 */
function againAfter(err: RestError, failed: () => number): number | null {
  // Any 429, a proxy's before the backoff below: a second at least, as the
  // store waits every one ([namedWaitMs]).
  if (err.status === 429) return namedWaitMs(err);
  if (err.unanswered) return inputBackoffMs(failed());
  // The engine's own 503: its wait, and none where it named none.
  if (err.status === 503) return namedWaitMs(err);
  const again = err.code === "unreadable_body" || err.code === "control_arming";
  return again ? inputBackoffMs(failed()) : null;
}

/** How far below a whole token the bucket still counts one, for the float sums of its refill. */
const TOKEN_SLACK = 1e-9;

const encoder = new TextEncoder();

/** The bytes value takes as the JSON a batch's body writes it in. */
function jsonBytes(value: unknown): number {
  return encoder.encode(JSON.stringify(value)).length;
}

/** The characters of text, counted as code points, as the engine counts them. */
function chars(text: string): number {
  let n = 0;
  for (const _ of text) n++;
  return n;
}

/** Whether value is one of list's. */
function listed<T extends string>(list: readonly T[], value: unknown): value is T {
  return typeof value === "string" && (list as readonly string[]).includes(value);
}

/** value where it is a whole number from 0 to most, null otherwise. */
function whole(value: unknown, most: number): number | null {
  const n = typeof value === "number" && Number.isSafeInteger(value) ? value : -1;
  return n >= 0 && n <= most ? n : null;
}

/** What an id asks about, by its letter. */
const ASKED_ABOUT: Readonly<Record<(typeof BROWSER_ASK_LETTERS)[number], AskedAbout>> = {
  f: "field",
  p: "page",
  d: "prompt",
};

/** What id asks about, or null where this build cannot tell: a letter it does not know, or no digits after it. */
function askedAbout(id: string): AskedAbout | null {
  const letter = id.slice(0, 1);
  const read = listed(BROWSER_ASK_LETTERS, letter) && /^\d+$/.test(id.slice(1));
  return read ? ASKED_ABOUT[letter] : null;
}

/** What a refusal asks the person's word about, or null where it asks none. */
function asks(refused: Refused): AskedAbout | null {
  return refused.reason === "unknown_field" ? askedAbout(refused.field) : null;
}

/** events less the first typed characters of the text they begin with, the text gone where none is left. */
function untyped(events: readonly BrowserInputEvent[], typed: number): BrowserInputEvent[] {
  const [first, ...rest] = events;
  if (first?.kind !== "text" || typed === 0) return [...events];
  // A text naming Shift is one space: typed at all, it went whole.
  if (first.modifiers) return rest;
  const text = [...first.text].slice(typed).join("");
  return text === "" ? rest : [{ ...first, text }, ...rest];
}

/** The modifiers an event names, as one string to compare. */
function heldKeys(e: BrowserInputEvent): string {
  return "modifiers" in e ? (e.modifiers ?? []).join(" ") : "";
}

/** What an event leaves pressed on the box, by a name of its own, and whether it lets go of it. */
function press(e: BrowserInputEvent): { name: string; down: boolean } | null {
  if (e.kind === "mouse" && (e.action === "down" || e.action === "up")) {
    return { name: `mouse ${e.button ?? "left"}`, down: e.action === "down" };
  }
  if (e.kind === "key" && (e.action === "down" || e.action === "up")) {
    return { name: `key ${e.key ?? e.code ?? ""}`, down: e.action === "down" };
  }
  return null;
}

/** Whether events answer a page's dialog: the answer, and the word a prompt's text goes after. */
function answersDialog(events: readonly BrowserInputEvent[]): boolean {
  return (
    events.some((e) => e.kind === "dialog") &&
    events.every((e) => e.kind === "dialog" || e.kind === "confirm_field")
  );
}

/** Whether e only moves the pointer, a button held or not. */
function moving(e: BrowserInputEvent): boolean {
  return e.kind === "mouse" && e.action === "move";
}

/** Whether e is an act of the person's: anything but a move ([moving]) and a release. */
export function acted(e: BrowserInputEvent): boolean {
  return e.kind !== "release" && !moving(e);
}

/** Whether e is typing: a text, or a key. */
function typing(e: BrowserInputEvent): boolean {
  return e.kind === "text" || e.kind === "key";
}

/** How a modifier the box holds down is named in a record of what is pressed. */
const MODIFIER = "modifier ";

/**
 * The modifiers e plays with, which the box presses for it and keeps down
 * after it, letting go of any other first: a text's none but a space's Shift;
 * null for an event that leaves them as they are.
 */
function modifiersOf(e: BrowserInputEvent): readonly string[] | null {
  if (e.kind === "text" || e.kind === "key" || e.kind === "mouse" || e.kind === "wheel") {
    return e.modifiers ?? [];
  }
  return null;
}

/**
 * pressed after events play on it (the module doc's "What the box holds
 * pressed"): each press added, each let go dropped, and each event's
 * modifiers held in place of the last; all let go by a release or a tab put in
 * view. A left press or let go may play without its modifiers (a select
 * offered instead, a press held back), so it lets none go.
 */
function pressing(pressed: Set<string>, events: readonly BrowserInputEvent[]): void {
  for (const e of events) {
    if (e.kind === "release" || e.kind === "tab") pressed.clear();
    const want = modifiersOf(e);
    if (want) {
      const left = e.kind === "mouse" && e.action !== "move" && (e.button ?? "left") === "left";
      for (const name of [...pressed]) {
        const held = name.startsWith(MODIFIER) ? name.slice(MODIFIER.length) : null;
        if (held !== null && !left && !want.includes(held)) pressed.delete(name);
      }
      for (const m of want) pressed.add(MODIFIER + m);
    }
    const p = press(e);
    if (p?.down) pressed.add(p.name);
    else if (p) pressed.delete(p.name);
  }
}

/**
 * Whether events, unplayed, leave a box holding pressed with what the person
 * let go of: any of it that would be held no more once they played
 * ([pressing]).
 */
function letsGo(pressed: ReadonlySet<string>, events: readonly BrowserInputEvent[]): boolean {
  const after = new Set(pressed);
  pressing(after, events);
  return [...pressed].some((name) => !after.has(name));
}

/** Whether e may leave anything held: a button or a key it presses, or a modifier it plays with. */
function mayPress(e: BrowserInputEvent): boolean {
  return press(e) !== null || (modifiersOf(e)?.length ?? 0) > 0;
}

/** Settles a copy's answer. */
type Settle = (answer: CopyAnswer) => void;

/** Events that go in one batch, never split, and the copy among them, if any. */
interface Group {
  readonly events: readonly BrowserInputEvent[];
  /** The events' bytes in a body's `events`, with the commas between them. */
  readonly bytes: number;
  readonly settle: Settle | null;
  /**
   * When the person did it, or gave the word that vouched for it, on this
   * page's clock: an act is sent within a lease of it.
   */
  readonly at: number;
  /** The newest act among the events, by its place among the person's ([Outbox.acts]); 0 with none. */
  readonly act: number;
  /** How many characters went first of the text it began with, refused part way in an earlier batch. */
  readonly typed: number;
  /**
   * It goes ahead of a word, asked or given: an answer to a page's dialog, or
   * a release in place of what was dropped, queued while the word is asked or
   * among what goes ahead of it ([Outbox.ahead]).
   */
  readonly ahead: boolean;
  /**
   * The person did it on the page, or gave the word for it: all but a release
   * made as their hands leave or in place of what was dropped, which stamps no
   * batch, its instant only when it was made ([Outbox.build]).
   */
  readonly theirs: boolean;
}

/**
 * When the person did what a DOM event stamped at (its `timeStamp`), on this
 * page's clock: at, unless the browser gave none or stamps events on another
 * clock, as one counting from 1970 does, which puts it past now; then now.
 */
export function actedAt(at: number | undefined): number {
  const now = performance.now();
  return at !== undefined && at >= 0 && at <= now ? at : now;
}

/** events as a group, done now and no act of the person's unless more says. */
function groupOf(
  events: readonly BrowserInputEvent[],
  more: Partial<Omit<Group, "events" | "bytes">> = {},
): Group {
  const { settle = null, at = performance.now(), act = 0, typed = 0 } = more;
  const { ahead = false, theirs = true } = more;
  const bytes = events.reduce((n, e) => n + jsonBytes(e), 0) + events.length - 1;
  return { events, bytes, settle, at, act, typed, ahead, theirs };
}

/** groups' events, in order. */
function eventsOf(groups: readonly Group[]): BrowserInputEvent[] {
  return groups.flatMap((g) => g.events);
}

/** A batch from its first send until it is answered. */
interface Batch {
  readonly body: Readonly<BrowserInputBody>;
  readonly groups: readonly Group[];
  /** The newest act it holds ([Group.act]): applied, it clears a notice said before that act. */
  readonly act: number;
  /** When it is given up unsent: a lease after the oldest act it holds; never with none. */
  readonly staleAt: number;
  /** It holds what goes ahead of a word ([Group.ahead]), and nothing else. */
  readonly ahead: boolean;
  /** A send of it awaits its answer. */
  out: boolean;
  /** Tries in a row the engine named no wait for, for the backoff. */
  failed: number;
  /** Whether the box was said to have queued it, which starts the idle clock once. */
  anchored: boolean;
  /** Whether a try may have reached the seat's holder: nothing answered it, or its outcome was unknown. */
  reached: boolean;
}

/** The event a batch was refused at: why, the id it asks with, "" for none, and how many characters of its text went first. */
interface Refused {
  index: number;
  reason: InputRefusal | null;
  field: string;
  typed: number;
}

/** A batch's `200` as read: the refusal it names, if any, and a copy's text. */
interface Played {
  refused: Refused | null;
  copied: { text: string; cut: boolean } | null;
}

/**
 * A `200`'s body to a batch of events, as this build reads it, or null for one
 * it cannot: a `typed` past the length of the text refused, or of an event
 * that is no text, leaves what went unknown, so nothing goes again on it.
 */
function readPlayed(body: unknown, events: readonly BrowserInputEvent[]): Played | null {
  if (typeof body !== "object" || body === null) return null;
  const b = body as Partial<Record<keyof BrowserInputPlayed, unknown>>;
  const copied =
    typeof b.copied === "string" ? { text: b.copied, cut: b.copied_cut === true } : null;
  const result = listed(BROWSER_BATCH_RESULTS, b.result) ? b.result : null;
  if (result === "applied") return { refused: null, copied };
  const index = whole(b.index, events.length - 1);
  if (result !== "refused" || index === null) return null;
  const stopped = events[index]!;
  const length = stopped.kind === "text" ? chars(stopped.text) : 0;
  const typed = whole(b.typed === undefined ? 0 : b.typed, length);
  if (typed === null) return null;
  const reason = listed(BROWSER_INPUT_REFUSALS, b.reason) ? b.reason : null;
  const field = typeof b.field === "string" ? b.field : "";
  return { refused: { index, reason, field, typed }, copied };
}

/** The hold input goes under: its take and epoch, and its lease (`ttl_ms`), which bounds input's wait. */
interface Hold {
  take: string;
  epoch: number;
  lease: number;
}

/** The hold a state names input under, once its `202` is answered. */
function holdOf(s: ControlState): Hold | null {
  if (s.phase === "idle" || s.phase === "confirming" || s.phase === "ended") return null;
  return s.taken ? { take: s.take, epoch: s.taken.epoch, lease: s.taken.ttl_ms } : null;
}

/** A launch's input to its browser ([outboxOf]); the module doc says how it is sent. */
export class Outbox {
  private snapshot: OutboxState = { unavailable: false, boot: "", ask: null, notice: null };
  private readonly listeners = new Set<() => void>();
  /** The hold input goes under, null with none. */
  private hold: Hold | null = null;
  private queue: Group[] = [];
  private inflight: Batch | null = null;
  private nextSeq = 1;
  /** The person's acts so far, never counted back ([Group.act]). */
  private acts = 0;
  /** Not before then is the batch in flight sent again. */
  private retryAt = 0;
  /** The job's bucket as this panel can know it: its tokens when last counted, and when. */
  private tokens = BROWSER_BATCH_BURST;
  private tokensAt = performance.now();
  /** What the box holds pressed, as the events it applied say. */
  private readonly pressed = new Set<string>();
  /** The boot of the newest view, "" before any; never one the browser left ([retired]). */
  private boot = "";
  /** Boots the browser left, by a view naming another or a batch refused `boot_changed`. */
  private readonly retired = new Set<string>();
  private unavailable = false;
  private notice: InputNotice | null = null;
  /** The person's acts when the notice was said: one done since may clear it. */
  private noticeAfter = 0;
  /**
   * The ask, and what waits on the person's word for it, what its batch did not
   * play: first the rest of the group it asks about, empty where that was one
   * text typed whole.
   */
  private asked: { ask: InputAsk; groups: readonly Group[] } | null = null;
  /** Each batch's stamp, by `seq`, where it has one, until a paint measures it ([build]). */
  private readonly stamps = new Map<number, number>();
  /** What the hold's batches measured and none has carried yet, the oldest first. */
  private samples: BrowserLatencySample[] = [];
  /**
   * When the person last gave their word ([confirmAsk]), 0 before: what waited
   * on it is stamped no earlier. A word of an earlier hold floors nothing of a
   * later one, every act of which comes after it.
   */
  private worded = 0;
  private wake: ReturnType<typeof setTimeout> | undefined;
  /** The most a group's events may take in a body: the bound less the largest head a batch has. */
  private readonly room: number;

  constructor(private readonly store: ControlStore) {
    const head = {
      launch_id: store.launchId,
      take: "00000000-0000-0000-0000-000000000000",
      epoch: Number.MAX_SAFE_INTEGER,
      seq: Number.MAX_SAFE_INTEGER,
      boot: "0".repeat(16),
      events: [],
    };
    this.room = BROWSER_BATCH_MAX_BYTES - jsonBytes(head);
    store.subscribe(() => this.storeChanged());
    this.storeChanged();
  }

  /** The state, the same object until it changes (`useSyncExternalStore`). */
  readonly state = (): OutboxState => this.snapshot;

  /** Calls listener at every change of [state]; the function returned stops it. */
  readonly subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  /**
   * Whether input is taken now: the store holds the browser and is not
   * checking the hold, the box plays input, and a boot is known that the
   * browser has not left. What the capture made otherwise is not queued.
   */
  accepting(): boolean {
    const s = this.store.state();
    return this.hold !== null && s.phase === "held" && !s.checking && this.playing();
  }

  /** Whether the box plays input of the boot in view: it does, and the boot is known and not left. */
  private playing(): boolean {
    return !this.unavailable && this.boot !== "" && !this.retired.has(this.boot);
  }

  /**
   * Queues events to go in one batch, in order, the person having done them at
   * at, the `timeStamp` of the DOM event they were read from ([actedAt]);
   * false, queuing none, where input is not taken ([accepting]), a point was
   * read from another boot's frame, a text holds more than
   * `BROWSER_TEXT_MAX_CHARS` characters (said), or they could not fit one
   * batch. A copy goes through [copy].
   */
  push(events: BrowserInputEvent[], at?: number): boolean {
    if (!this.accepting() || events.length === 0 || events.some((e) => e.kind === "copy")) {
      return false;
    }
    return this.enqueue(events, null, actedAt(at));
  }

  /**
   * Queues a copy of the page's selection, then after (a cut's key) in the
   * same batch, asked at at as [push] takes it; its answer once it plays or is
   * dropped, after the person's word where it waits on one, and `lost` where
   * it is not queued or not played.
   */
  copy(after: BrowserInputEvent[] = [], at?: number): Promise<CopyAnswer> {
    return new Promise((settle) => {
      const queued =
        this.accepting() &&
        !after.some((e) => e.kind === "copy") &&
        this.enqueue([{ kind: "copy" }, ...after], settle, actedAt(at));
      if (!queued) settle({ kind: "lost" });
    });
  }

  /**
   * Lets go of everything the box may hold down, as the person's hands leave
   * the browser while the hold goes on, or as they let go of a button off the
   * page, at at as [push] takes it: queued last, and only where something, a
   * modifier an event played with included, would still be held once what is
   * in flight, what goes ahead of a word, what waits on it and the rest of the
   * queue have played in turn. Any of that dropped instead is made good
   * ([makeGood]).
   */
  release(at?: number): void {
    if (this.hold === null || !this.playing()) return;
    const ahead = this.ahead();
    const before = [
      ...(this.inflight?.groups ?? []),
      ...this.queue.slice(0, ahead),
      ...(this.asked?.groups ?? []),
      ...this.queue.slice(ahead),
    ];
    if (this.pressedAfter(before).size === 0) return;
    // Never ahead of a word, as one in place of what was dropped may go: what
    // waits on it may press what this lets go of.
    const theirs = at !== undefined;
    this.queue.push(groupOf([{ kind: "release" }], { at: actedAt(at), theirs }));
    this.pump();
  }

  /**
   * The person gives their word to ask, at at as [push] takes it: its id goes,
   * then what waited on it, ahead of what they did meanwhile. What it asked
   * about and the typing that runs on from it go within a lease of the word;
   * what they did from their first other act on, within a lease of when they
   * did it. Nothing where ask is no longer the one asked: a word given to one
   * ask never answers the next.
   */
  confirmAsk(ask: InputAsk, at?: number): void {
    const asked = this.asked;
    if (asked?.ask !== ask) return;
    this.asked = null;
    const worded = actedAt(at);
    this.worded = worded;
    // The box keeps the word past its batch, as long as the module doc says,
    // so what waited may go in a later one.
    const word = groupOf([{ kind: "confirm_field", field: asked.ask.id }], {
      act: ++this.acts,
      at: worded,
    });
    // Behind what goes ahead of a word ([Group.ahead]), which waits on none.
    const ahead = this.queue.slice(0, this.ahead());
    // The word vouches for no click, which played late could act on a page
    // that has moved on.
    const held = [...asked.groups, ...this.queue.slice(ahead.length)];
    const other = held.findIndex((g, i) => i > 0 && g.act > 0 && !g.events.every(typing));
    const vouched = other < 0 ? held.length : other;
    this.queue = [...ahead, word, ...held.map((g, i) => (i < vouched ? { ...g, at: worded } : g))];
    this.publish();
    this.pump();
  }

  /**
   * The person keeps ask out: what waited on their word is dropped, with all
   * they did since but an answer to a page's dialog, and said. Nothing where
   * ask is no longer the one asked.
   */
  dismissAsk(ask: InputAsk): void {
    const asked = this.asked;
    if (asked?.ask !== ask) return;
    this.asked = null;
    // Behind what goes ahead of a word, which never waited on it.
    const ahead = this.ahead();
    this.queue.splice(ahead, 0, ...asked.groups);
    this.dropFrom(ahead, this.queue.length);
    this.noted({ kind: "kept_out", typed: asked.ask.typed });
    this.publish();
    this.pump();
  }

  /**
   * A press, or a drag's let go, the person made as the picture moved where it
   * could not be kept did not reach where they aimed: said, while input is
   * taken.
   */
  moved(): void {
    if (this.accepting()) this.say({ kind: "moved" });
  }

  /**
   * A frame is painted on the person's screen (`lib/useBrowserStream.ts`'s
   * `onPaint`): each batch its tag lists, of the hold, done since that screen's
   * stream opened and not measured yet, gives its sample.
   */
  readonly painted = ({ tag, at, since }: BrowserPaint): void => {
    if (tag.epoch !== this.hold?.epoch) return;
    for (const seq of tag.seqs) {
      const from = this.stamps.get(seq);
      if (from === undefined || from < since) continue;
      this.stamps.delete(seq);
      const ms = Math.round(at - from);
      if (ms <= BROWSER_LATENCY_MAX_MS) this.samples.push({ seq, key_to_paint_ms: ms });
    }
    this.samples = this.samples.slice(-BROWSER_LATENCY_MAX_SAMPLES);
  };

  /** Queues events done at at as one group, coalesced with the last where it may be; false where they cannot go. */
  private enqueue(events: BrowserInputEvent[], settle: Settle | null, at: number): boolean {
    for (const e of events) {
      if ((e.kind === "mouse" || e.kind === "wheel") && e.frame.boot !== this.boot) return false;
      if (e.kind === "text" && chars(e.text) > BROWSER_TEXT_MAX_CHARS) {
        this.say({ kind: "too_long" });
        return false;
      }
    }
    const act = events.some(acted) ? ++this.acts : 0;
    // An answer to a page's dialog goes ahead of what waits on a word.
    const ahead = this.asked !== null && answersDialog(events);
    const group = groupOf(events, { settle, act, at, ahead });
    if (events.length > BROWSER_BATCH_MAX_EVENTS || group.bytes > this.room) return false;
    const coalesced = settle === null && events.length === 1 && this.coalesce(events[0]!, act, at);
    if (!coalesced) this.queue.splice(ahead ? this.ahead() : this.queue.length, 0, group);
    this.pump();
    return true;
  }

  /** How many groups at the queue's head go ahead of a word ([Group.ahead]). */
  private ahead(): number {
    const at = this.queue.findIndex((g) => !g.ahead);
    return at === -1 ? this.queue.length : at;
  }

  /**
   * How many groups at the queue's head the next batch may take: those that go
   * ahead of a word, alone, while any are queued or a word is asked; else all.
   */
  private going(): number {
    const ahead = this.ahead();
    return ahead > 0 || this.asked ? ahead : this.queue.length;
  }

  /**
   * Runs e, the person's act-th act, done at at, into the last group queued
   * where both are one event alike; whether it did. The group keeps its first
   * event's instant, but a move, which replaces the one before it.
   */
  private coalesce(e: BrowserInputEvent, act: number, at: number): boolean {
    const last = this.queue.at(-1);
    const prev = last?.events.length === 1 && last.settle === null ? last.events[0]! : null;
    if (!last || !prev || prev.kind !== e.kind || heldKeys(prev) !== heldKeys(e)) return false;
    if (prev.kind === "mouse" && e.kind === "mouse") {
      if (prev.action !== "move" || e.action !== "move") return false;
      this.queue[this.queue.length - 1] = groupOf([e], { at });
      return true;
    }
    if (prev.kind === "wheel" && e.kind === "wheel") {
      const dx = prev.dx + e.dx;
      const dy = prev.dy + e.dy;
      const within = Math.abs(dx) <= BROWSER_WHEEL_MAX && Math.abs(dy) <= BROWSER_WHEEL_MAX;
      if (prev.x !== e.x || prev.y !== e.y || !within) return false;
      this.queue[this.queue.length - 1] = groupOf([{ ...e, dx, dy }], { ...last, act });
      return true;
    }
    if (prev.kind === "text" && e.kind === "text" && prev.source === e.source) {
      // A text naming Shift is one space, which the engine takes alone.
      if (prev.modifiers || e.modifiers) return false;
      const room = BROWSER_TEXT_MAX_CHARS - chars(prev.text);
      if (room <= 0) return false;
      const added = [...e.text];
      const [head, rest] = [added.slice(0, room).join(""), added.slice(room).join("")];
      const joined = { ...prev, text: prev.text + head };
      this.queue[this.queue.length - 1] = groupOf([joined], { ...last, act });
      if (rest !== "") this.queue.push(groupOf([{ ...e, text: rest }], { act, at }));
      return true;
    }
    return false;
  }

  /** The store said something: its hold, its phase, or the view's boot. */
  private storeChanged(): void {
    const hold = holdOf(this.store.state());
    if (hold?.take !== this.hold?.take || hold?.epoch !== this.hold?.epoch) this.restart(hold);
    const boot = this.store.boot();
    // A view of no boot, one before the box reported, leaves the last known.
    if (boot !== "" && boot !== this.boot && !this.retired.has(boot)) {
      if (this.boot !== "") this.restarted();
      this.boot = boot;
    }
    this.publish();
    this.pump();
  }

  /** Another hold, or none: input starts afresh, at `seq` 1, with nothing pressed. */
  private restart(hold: Hold | null): void {
    this.lose(this.queue);
    this.queue = [];
    if (this.inflight) this.lose(this.inflight.groups);
    this.inflight = null;
    this.unask();
    this.hold = hold;
    this.nextSeq = 1;
    this.retryAt = 0;
    this.pressed.clear();
    this.unavailable = false;
    this.notice = null;
    this.stamps.clear();
    this.samples = [];
  }

  /** The browser left its boot: what was queued and asked against it is dropped, and said. */
  private restarted(): void {
    this.retired.add(this.boot);
    this.lose(this.queue);
    this.queue = [];
    this.unask();
    this.pressed.clear();
    this.noted({ kind: "restarted" });
  }

  /** Settles the copies of groups never played. */
  private lose(groups: readonly Group[]): void {
    for (const g of groups) g.settle?.({ kind: "lost" });
  }

  /** Nothing is asked any more: what waited on the word is dropped unplayed. */
  private unask(): void {
    this.lose(this.asked?.groups ?? []);
    this.asked = null;
  }

  /** The notice is said now: only an act done after it clears it ([cleared]). */
  private noted(notice: InputNotice): void {
    this.notice = notice;
    this.noticeAfter = this.acts;
  }

  private say(notice: InputNotice): void {
    this.noted(notice);
    this.publish();
  }

  /** What an answer to batch says, said: nothing of a batch of a boot the browser left. */
  private tell(batch: Batch, notice: InputNotice): void {
    if (batch.body.boot === this.boot) this.noted(notice);
  }

  private publish(): void {
    const next: OutboxState = {
      unavailable: this.unavailable,
      boot: this.retired.has(this.boot) ? "" : this.boot,
      ask: this.asked?.ask ?? null,
      notice: this.notice,
    };
    const s = this.snapshot;
    const same = s.unavailable === next.unavailable && s.boot === next.boot && s.ask === next.ask;
    if (same && s.notice === next.notice) return;
    this.snapshot = next;
    for (const listener of [...this.listeners]) listener();
  }

  /**
   * Sends the next batch, or the one in flight again, if it may go now; else
   * waits for when it may. Input past its lease goes no more (the module
   * doc's "Input waits a lease at most").
   */
  private pump(): void {
    clearTimeout(this.wake);
    this.wake = undefined;
    if (!this.accepting() || this.inflight?.out) return;
    const now = performance.now();
    if (this.inflight && now >= this.inflight.staleAt) this.giveUp(this.inflight);
    const batch = this.inflight;
    if (!batch) {
      this.dropStale(now);
      if (this.going() === 0) return;
    } else if (now < this.retryAt) {
      return this.wakeAt(Math.min(this.retryAt, batch.staleAt));
    }
    this.refill(now);
    if (this.tokens < 1 - TOKEN_SLACK) {
      return this.wakeAt(now + ((1 - this.tokens) * 1000) / BROWSER_BATCH_RATE);
    }
    void this.send(batch ?? this.build());
  }

  /**
   * A batch past its lease, given up unsent with the queue behind it, or with
   * what goes ahead of a word behind it where it held such: its `seq` freed
   * unless a try may have reached the holder.
   */
  private giveUp(batch: Batch): void {
    this.inflight = null;
    this.lose(batch.groups);
    if (!batch.reached) this.nextSeq = batch.body.seq;
    const behind = this.queue.length;
    this.dropped(batch, batch.reached);
    // All but a release just gone ahead of it; behind what went ahead of a
    // word, never the word or what waits on it, which rest on none of it. A
    // queue of another boot was made after the restart was said, and rests on
    // nothing of the batch.
    const to = batch.ahead ? this.ahead() : this.queue.length;
    if (batch.body.boot === this.boot) this.dropFrom(this.queue.length - behind, to);
    this.tell(batch, { kind: "lost" });
    this.publish();
  }

  /**
   * What the next batch may take ([going]) is dropped unsent from its first act
   * a lease old on, and said: what waits on a word is judged as its turn comes.
   */
  private dropStale(now: number): void {
    const lease = this.hold?.lease ?? Infinity;
    const going = this.going();
    const stale = this.queue.slice(0, going).findIndex((g) => g.act > 0 && now - g.at >= lease);
    if (stale < 0) return;
    this.dropFrom(stale, going);
    this.say({ kind: "lost" });
  }

  /** The queue's groups from the from-th to the to-th are dropped, unplayed, and made good. */
  private dropFrom(from: number, to: number): void {
    const groups = this.queue.splice(from, Math.max(0, to - from));
    this.lose(groups);
    this.makeGood(eventsOf(groups), from);
  }

  /** The bucket's tokens at now. */
  private refill(now: number): void {
    this.tokens = Math.min(
      BROWSER_BATCH_BURST,
      this.tokens + ((now - this.tokensAt) * BROWSER_BATCH_RATE) / 1000,
    );
    this.tokensAt = now;
  }

  /** A try came back: it pays now, the latest the job's bucket can have charged it. */
  private paid(): void {
    this.refill(performance.now());
    this.tokens -= 1;
  }

  private wakeAt(at: number): void {
    this.wake = setTimeout(() => this.pump(), Math.max(0, Math.ceil(at - performance.now())));
  }

  /**
   * The next batch: whole groups off the queue's head that may go now, within
   * the bounds, one copy at most, and the samples that wait, where they fit
   * beside them.
   */
  private build(): Batch {
    const hold = this.hold!;
    const head = {
      launch_id: this.store.launchId,
      take: hold.take,
      epoch: hold.epoch,
      seq: this.nextSeq++,
      boot: this.boot,
    };
    let bytes = jsonBytes({ ...head, events: [] });
    let count = 0;
    let copies = 0;
    const groups: Group[] = [];
    for (const g of this.queue.slice(0, this.going())) {
      const added = g.bytes + (groups.length > 0 ? 1 : 0);
      const copy = g.settle ? 1 : 0;
      const fits =
        count + g.events.length <= BROWSER_BATCH_MAX_EVENTS &&
        bytes + added <= BROWSER_BATCH_MAX_BYTES &&
        copies + copy <= 1;
      if (groups.length > 0 && !fits) break;
      groups.push(g);
      count += g.events.length;
      bytes += added;
      copies += copy;
    }
    this.queue = this.queue.slice(groups.length);
    const events = eventsOf(groups);
    // `,"latency":[…]` is the object's bytes less its braces, and a comma.
    const fit = bytes + jsonBytes({ latency: this.samples }) - 1 <= BROWSER_BATCH_MAX_BYTES;
    const latency = fit ? this.samples.splice(0) : [];
    const body: BrowserInputBody = { ...head, events, ...(latency.length > 0 && { latency }) };
    Object.freeze(events);
    Object.freeze(latency);
    Object.freeze(body);
    // From the first thing the person did of it but move the pointer, which
    // would time the pointer's travel to what it clicks or lets go (the module
    // doc), and never from a release made for nothing they did
    // ([Group.theirs]), which would date what they did early: a batch of those
    // alone is not measured. The word floors only what waited on it, never
    // what goes ahead.
    const did = groups.filter((g) => g.theirs && !g.events.every(moving)).map((g) => g.at);
    const first = did.length > 0 ? Math.min(...did) : null;
    const floored = first === null || groups[0]!.ahead ? first : Math.max(this.worded, first);
    this.stamp(head.seq, floored);
    const staleAt = Math.min(...groups.filter((g) => g.act > 0).map((g) => g.at)) + hold.lease;
    const batch: Batch = {
      body,
      groups,
      act: Math.max(...groups.map((g) => g.act)),
      staleAt,
      ahead: groups[0]!.ahead,
      out: false,
      failed: 0,
      anchored: false,
      reached: false,
    };
    this.inflight = batch;
    return batch;
  }

  /**
   * Stamps the batch numbered seq at at, or not at all for null, in place of
   * one that number was freed from, and forgets every stamp too old to give a
   * sample the engine takes.
   */
  private stamp(seq: number, at: number | null): void {
    this.stamps.delete(seq);
    if (at !== null) this.stamps.set(seq, at);
    const oldest = performance.now() - BROWSER_LATENCY_MAX_MS;
    for (const [s, from] of this.stamps) {
      if (from < oldest) this.stamps.delete(s);
    }
  }

  private async send(batch: Batch): Promise<void> {
    batch.out = true;
    let body: unknown;
    try {
      const answer = await rest.request(
        "POST",
        `/executors/${pathSegment(this.store.turnId)}/browser/input`,
        { body: batch.body, timeoutMs: INPUT_TIMEOUT_MS },
      );
      body = answer.body;
    } catch (err) {
      batch.out = false;
      this.paid();
      if (!(err instanceof RestError)) throw err;
      if (this.inflight === batch) this.refused(batch, err);
      return;
    }
    batch.out = false;
    this.paid();
    if (this.inflight === batch) this.played(batch, body);
  }

  /** The box's `200`: what it applied, the refusal, a copy's text; the module doc says what follows. */
  private played(batch: Batch, body: unknown): void {
    this.inflight = null;
    const events = batch.body.events;
    const played = readPlayed(body, events);
    const refused = played?.refused ?? null;
    // An answer this build cannot read says nothing of what applied: what was
    // pressed is let go, in case the batch pressed it.
    const upTo = played ? (refused?.index ?? events.length) : 0;
    const current = batch.body.boot === this.boot;
    // The box forgets an old boot's presses with its browser. An event it
    // refused may have pressed its modifiers before it stopped, and a text
    // typed in part held its own alone, as one typed whole does.
    if (current) {
      pressing(this.pressed, events.slice(0, refused && refused.typed > 0 ? upTo + 1 : upTo));
      const stopped = refused ? events[upTo] : undefined;
      for (const m of (stopped && modifiersOf(stopped)) ?? []) this.pressed.add(MODIFIER + m);
    }
    // A copy is answered once it plays or is dropped: one that waits on the
    // person's word, as what waited goes or is kept out.
    const waits = current && refused !== null && this.asksNow(refused) !== null;
    let at = 0;
    for (const g of batch.groups) {
      const copyAt = at + g.events.findIndex((e) => e.kind === "copy");
      at += g.events.length;
      if (!g.settle || (waits && copyAt >= upTo)) continue;
      if (!played || copyAt > upTo) {
        g.settle({ kind: "lost" });
      } else if (copyAt === upTo) {
        g.settle({ kind: "refused", reason: refused?.reason ?? null });
      } else {
        g.settle(played.copied ? { kind: "copied", ...played.copied } : { kind: "lost" });
      }
    }
    if (!played) {
      this.dropped(batch, true);
      this.tell(batch, { kind: "lost" });
    } else if (!refused) {
      this.cleared(batch.act);
    } else if (current && refused.reason === "boot_changed") {
      this.restarted();
    } else if (current) {
      this.stopped(batch, refused);
    }
    // Input waits before the store, told, hears of anything that would send more.
    if (refused?.reason === "not_held") this.store.recheck();
    this.anchor(batch);
    this.publish();
    this.pump();
  }

  /**
   * The person's act-th act ([Group.act]) was applied, was a copy of nothing,
   * or waits on their word: a notice said before it is past.
   */
  private cleared(act: number): void {
    if (act > this.noticeAfter) this.notice = null;
  }

  /**
   * What refused asks the person's word about, null where it asks none: one ask
   * waits at a time, so an answer refused for a word while another is asked
   * asks none, and is dropped and said.
   */
  private asksNow(refused: Refused): AskedAbout | null {
    return this.asked === null ? asks(refused) : null;
  }

  /**
   * The box refused an event of batch, of the boot in view: what it did not
   * play goes next after a copy of nothing, waits on the person's word where
   * the box asks for it, and is dropped and said where it does neither.
   */
  private stopped(batch: Batch, refused: Refused): void {
    // The group refused in, and where in it the event is.
    let i = 0;
    let from = refused.index;
    for (; from >= batch.groups[i]!.events.length; i++) from -= batch.groups[i]!.events.length;
    const group = batch.groups[i]!;
    const left = group.events.slice(from);
    if (refused.reason === "no_selection" && left[0]?.kind === "copy") {
      // A copy begins its group, and its answer is given: the rest goes next.
      // What played ahead of it, and the copy, clear a notice as acts applied
      // do; what goes next has not played.
      const after = left.slice(1);
      const rest = after.length > 0 ? [groupOf(after, { ...group, settle: null, typed: 0 })] : [];
      this.queue.unshift(...rest, ...batch.groups.slice(i + 1));
      this.cleared(Math.max(...batch.groups.slice(0, i + 1).map((g) => g.act)));
      return;
    }
    // Its rest is as old an act, its copy's answer still to come where that is
    // not played, and waits on a word asked for it. An earlier batch's count is
    // of the text the group began with.
    const rest = groupOf(untyped(left, refused.typed), {
      ...group,
      settle: left.some((e) => e.kind === "copy") ? group.settle : null,
      typed: refused.typed + (from === 0 ? group.typed : 0),
      ahead: false,
    });
    const unplayed = [rest, ...batch.groups.slice(i + 1)];
    const typed = unplayed.reduce((n, g) => n + g.typed, 0);
    const what = this.asksNow(refused);
    if (what === null) {
      this.makeGood(eventsOf(unplayed));
      this.noted({ kind: "refused", reason: refused.reason, typed });
      return;
    }
    // What the ask is about waits on the word; what goes ahead of one after it, ahead.
    const waits = (g: Group) => !g.ahead && !answersDialog(g.events);
    const after = [...batch.groups.slice(i + 1), ...this.queue];
    this.asked = {
      ask: { what, id: refused.field, typed },
      groups: [rest, ...batch.groups.slice(i + 1).filter(waits)],
    };
    const ahead = after.filter((g) => !waits(g)).map((g) => ({ ...g, ahead: true }));
    this.queue = [...ahead, ...this.queue.filter(waits)];
    // What played, and what waits on the word, clear a notice; what goes ahead
    // of the word has not played.
    this.cleared(Math.max(...batch.groups.filter((g, k) => k <= i || waits(g)).map((g) => g.act)));
  }

  /**
   * The whole of batch is dropped, and made good: where what became of it is
   * unknown (`unsure`), what it may have pressed too. The box forgets an old
   * boot's presses with its browser.
   */
  private dropped(batch: Batch, unsure: boolean): void {
    if (batch.body.boot !== this.boot) return;
    const { events } = batch.body;
    if (unsure && events.some(mayPress)) this.releaseAt(0);
    else this.makeGood(events);
  }

  /**
   * events are dropped at their turn, behind the queue's first at groups:
   * where the box, by then, holds what they would have let go of ([letsGo]), a
   * release goes in their place.
   */
  private makeGood(events: readonly BrowserInputEvent[], at = 0): void {
    if (letsGo(this.pressedAfter(this.queue.slice(0, at)), events)) this.releaseAt(at);
  }

  /** What the box will hold pressed once groups have played. */
  private pressedAfter(groups: readonly Group[]): Set<string> {
    const pressed = new Set(this.pressed);
    pressing(pressed, eventsOf(groups));
    return pressed;
  }

  /**
   * A release, in place of what was dropped, is queued behind the first at
   * groups: ahead of a word where it lands among what goes ahead of one, or at
   * its end while one is asked, since it rests on no word ([Group.ahead]).
   */
  private releaseAt(at: number): void {
    const ahead = this.ahead();
    const first = at < ahead || (this.asked !== null && at <= ahead);
    this.queue.splice(at, 0, groupOf([{ kind: "release" }], { ahead: first, theirs: false }));
  }

  /** The box queued batch, or may have: the idle clock starts again, once a `seq`. */
  private anchor(batch: Batch): void {
    if (batch.anchored) return;
    batch.anchored = true;
    this.store.queued();
  }

  /** A batch refused, or not answered: the module doc says what each does. */
  private refused(batch: Batch, err: RestError): void {
    const code = err.unanswered ? "" : err.code;
    const unknown = !err.unanswered && err.status === 503 && err.body.outcome === "unknown";
    if (err.unanswered || unknown) batch.reached = true;
    const wait = againAfter(err, () => batch.failed++);
    if (wait !== null) {
      // The same body again, and an armed one only once the store holds the
      // browser ([accepting]), since a view may say so before the holder does.
      this.retryAt = performance.now() + wait;
      if (unknown) this.anchor(batch);
      this.pump();
      return;
    }
    this.inflight = null;
    this.lose(batch.groups);
    // Refused before the seat's holder heard of this try, and of no earlier one.
    const before = [400, 403, 413, 415, 503].includes(err.status);
    const freed = before && !batch.reached;
    if (freed) this.nextSeq = batch.body.seq;
    if (err.status === 409 && code === "out_of_order") {
      const expected = err.body.expected;
      const next = Number.isSafeInteger(expected) ? (expected as number) : 0;
      // The box takes `expected` next, past every seq it gave up, and a release
      // first lets go of whatever the batches it gave up left pressed, which
      // of a boot the browser left it forgot with its browser.
      this.nextSeq = next > batch.body.seq ? next : batch.body.seq + 1;
      if (batch.body.boot === this.boot) this.releaseAt(0);
      this.tell(batch, { kind: "lost" });
      this.anchor(batch);
    } else if (err.status === 409 && code === "control_unavailable") {
      this.lose(this.queue);
      this.queue = [];
      this.unavailable = true;
    } else if (err.status === 401 || code === "control_not_held" || code === "not_running") {
      this.store.inputRefused(err);
    } else if (!freed) {
      // What became of it is unknown: an earlier try, or this one before its refusal, may have played.
      this.dropped(batch, true);
      this.tell(batch, { kind: "lost" });
    } else {
      this.dropped(batch, false);
      const unplayed = err.status === 403 || err.status === 503;
      this.tell(batch, unplayed ? { kind: "unplayed", refusal: err } : { kind: "unreadable" });
    }
    // Input waits before the store, told, hears of anything that would send more.
    if (err.status === 403) this.store.recheck();
    this.publish();
    this.pump();
  }
}

/** Every launch's outbox, by its control store. */
const outboxes = new WeakMap<ControlStore, Outbox>();

/** The outbox of store's launch, made the first time it is asked for. */
export function outboxOf(store: ControlStore): Outbox {
  let outbox = outboxes.get(store);
  if (!outbox) {
    outbox = new Outbox(store);
    outboxes.set(store, outbox);
  }
  return outbox;
}
