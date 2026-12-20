/**
 * What a person holding a seat's browser answers and asks for beside its
 * picture: the page's dialogs, its select and its file chooser, the box's ask
 * before typing, every refusal and notice, the page's bar, the text field and
 * a copy. The real control store, outbox and capture over a faked engine, in
 * a panel laid out as `BrowserPanel.tsx` lays it out, on a faked clock.
 */

import {
  act,
  cleanup,
  createEvent,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import { Announcer } from "@crewlethq/ui";
import { StrictMode } from "react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import { buildPageView } from "~/app/assistant/view.ts";
import { BROWSER_INPUT_REFUSALS, BROWSER_TEXT_MAX_CHARS } from "~/contract/browser.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import type { BrowserPicture } from "~/lib/useBrowserStream.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { sessionRestored } from "~/protocol/signin.ts";
import type { BrowserInputEvent, BrowserView } from "~/protocol/types.ts";
import {
  TAKEN,
  applied,
  controlEngine,
  controlView,
  deferred,
  refusal,
  refusedAt,
  type Answer,
} from "~/test/browserControl.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { withDerived } from "~/test/org.ts";
import {
  CONTROL_ORG,
  CONTROL_READER,
  PAGE_TABS,
  controlPage,
  driven,
  held,
  hold,
  nextLaunch,
  pageDialog,
  pageSelect,
  pageTab,
  take,
  type Shown,
} from "./testkit.tsx";
import { outboxOf } from "./outbox.ts";
import {
  ANSWER_OUT,
  ASK_HEARD,
  BAR_LABEL,
  BY_HAND,
  COPY_WORDS,
  DIALOG_DOES,
  DIALOG_TITLES,
  INPUT_WORDS,
  KEYS_HELP,
  ON_TAB,
  OPTION_CHOSEN,
  OPTION_UNAVAILABLE,
  PAGE_WROTE,
  PAGE_WROTE_CUT,
  PAGE_WROTE_NOTHING,
  PAUSED_WORDS,
  PROMPT_EMPTY,
  PROMPT_LABEL,
  PROMPT_LONG,
  PROMPT_SUGGESTED,
  REFUSED_UNKNOWN,
  REFUSED_WORDS,
  SELECT_CUT,
  SELECT_LIST,
  SELECT_TITLE,
  SINK_HELP,
  SINK_LABEL,
  TABS_LABEL,
  TEXT_LABEL,
  TEXT_SEND,
  TYPING_ANSWERS,
  TYPING_ASKS,
  UNAVAILABLE_WORDS,
  fileWords,
  keptOutWords,
  moreWords,
  typingWaits,
} from "./pageWords.ts";
import { SEEN_MS } from "./presses.ts";
import { controlOf } from "./store.ts";
import { WAYS_OUT_WORDS } from "./words.ts";

const TURN = "0190a5c1-0000-7000-8000-00000000c0de";
const engine = controlEngine();
/** What the clipboard was given, each its words once they came, or that it was given none. */
let clipboard: Promise<string>[];
/** Whether the web browser takes the write. */
let takes: boolean;

/** A clipboard item, as a web browser makes one of a promise of its words. */
class Item {
  static supports = (type: string) => type === "text/plain";
  constructor(readonly parts: Record<string, Promise<Blob>>) {}
}

/** The animation frames asked for and neither drawn nor called off, by handle. */
const frames = new Map<number, FrameRequestCallback>();
/** The tasks posted on a message channel and not yet run, as the case lets them come. */
let posted: (() => void)[];
/** Every message port made, open or closed. */
let ports: Port[];

/** A message port as a web browser's: once closed, it hears nothing. */
class Port {
  onmessage: (() => void) | null = null;
  open = true;
  close() {
    this.open = false;
  }
}

/** A message channel as a web browser's: a message posted to port2 reaches port1 in a task. */
class Channel {
  readonly port1 = new Port();
  readonly port2 = {
    postMessage: () => {
      posted.push(() => {
        if (this.port1.open) this.port1.onmessage?.();
      });
    },
  };
  constructor() {
    ports.push(this.port1);
  }
}

/** The web browser runs its next frame's animation callbacks, and paints it. */
function animationFrame() {
  const due = [...frames.values()];
  frames.clear();
  act(() => {
    for (const draw of due) draw(performance.now());
  });
}

/** The web browser runs the tasks posted, in order. */
function tasks() {
  act(() => {
    for (const run of posted.splice(0)) run();
  });
}

/** The web browser shows what is committed: its next frame, painted, then the tasks after it. */
function paint() {
  animationFrame();
  tasks();
}

/** The message ports still open. */
const open = () => ports.filter((port) => port.open);

beforeEach(() => {
  vi.useFakeTimers({
    toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "performance", "Date"],
  });
  // A FRAME COMES ONLY WHERE A CASE PAINTS ONE, as a page in view draws one
  // and a hidden one none: a press is taken only once what it lands on is
  // shown (`presses.ts`).
  frames.clear();
  posted = [];
  ports = [];
  let asked = 0;
  vi.stubGlobal("requestAnimationFrame", (draw: FrameRequestCallback) => {
    frames.set(++asked, draw);
    return asked;
  });
  vi.stubGlobal("cancelAnimationFrame", (handle: number) => void frames.delete(handle));
  vi.stubGlobal("MessageChannel", Channel);
  vi.spyOn(Math, "random").mockReturnValue(1);
  engine.forget();
  engine.settle();
  vi.stubGlobal("fetch", vi.fn(engine.fetch));
  clipboard = [];
  takes = true;
  vi.stubGlobal("ClipboardItem", Item);
  const write = async ([item]: Item[]) => {
    const given = item!.parts["text/plain"]!;
    clipboard.push(
      given.then(
        (blob) => blob.text(),
        () => "nothing",
      ),
    );
    await given;
    if (!takes) throw new DOMException("Write permission denied.", "NotAllowedError");
  };
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { write } });
});

afterEach(async () => {
  engine.settle();
  cleanup();
  window.dispatchEvent(new Event("pagehide"));
  await vi.runAllTimersAsync();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  Reflect.deleteProperty(navigator, "clipboard");
  sessionRestored();
});

/**
 * A panel of a job of its own, its reader known, held by them and showing the
 * page extra says, every request before forgotten; its picture drawn where
 * shown names a frame, and under StrictMode where strict says, as the
 * dashboard draws it in development.
 */
async function holding(extra: Partial<BrowserView> = {}, shown: Shown = {}, strict = false) {
  const client = new Store();
  client.applyOrg(withDerived(CONTROL_ORG) as never);
  const socket = new LiveSocket(client);
  socket.query = ((what: string) =>
    what === "viewer" ? Promise.resolve(CONTROL_READER) : new Promise(() => {})) as never;
  const launch = nextLaunch();
  const { Page, show, acting } = controlPage(TURN, launch, shown);
  const panel = (
    <ClientContext.Provider value={{ store: client, socket }}>
      <Announcer label="Announcements" />
      <ViewerProvider>
        <Page picture={shown.frame?.url ?? ""} />
      </ViewerProvider>
    </ClientContext.Provider>
  );
  const { container, unmount } = render(strict ? <StrictMode>{panel}</StrictMode> : panel);
  const at = driven(
    container,
    show,
    engine,
    (change) => act(change),
    (ms) => act(() => vi.advanceTimersByTimeAsync(ms)),
  );
  await at.pass();
  await hold(at);
  /** The view shows the page so, its tabs every case's. */
  const page = (more: Partial<BrowserView>) =>
    at.show({ view: held(undefined, { tabs: PAGE_TABS, ...more }) });
  page(extra);
  await at.pass();
  engine.forget();
  /** Sends text from the text field, the box answering its batch as given. */
  const send = async (text: string, ...answers: Answer[]) => {
    if (answers.length > 0) engine.answer("input", ...answers);
    at.write(text);
    at.press("Send");
    await at.pass();
  };
  /** The newest batch's events, and the instant the outbox measures it from: none where it gives no sample. */
  const newest = () => {
    const body = engine.of("input").at(-1)!.body!;
    const stamps = outboxOf(controlOf(TURN, launch))["stamps"];
    return { events: body.events, from: stamps.get(body.seq as number) };
  };
  return { ...at, page, send, newest, leave: unmount, acting };
}

const layer = () => screen.getByRole("group", { name: "Control of Ada's browser" });
const asked = () => layer().querySelector<HTMLElement>(".browser-control-page-ask");
const button = (name: string) => within(layer()).getByRole("button", { name });
const heard = () => within(layer()).getByRole("status").textContent;
const sink = () => screen.getByLabelText<HTMLTextAreaElement>(SINK_LABEL);
const focused = () => document.activeElement;
const batches = () => engine.batches();
/** Every attribute's value in the layer, a field's `value` among them: none may hold a word the person typed. */
const attributes = () =>
  [...layer().querySelectorAll("*")].flatMap((el) => [...el.attributes].map((a) => a.value));
const textField = () => screen.getByRole<HTMLTextAreaElement>("textbox", { name: TEXT_LABEL });
const promptField = () => screen.getByRole<HTMLInputElement>("textbox", { name: PROMPT_LABEL });

type At = Awaited<ReturnType<typeof holding>>;

/** Shows what is drawn now, and waits until it has stood: a press of it is taken from then. */
async function stood(at: At) {
  paint();
  await at.pass(SEEN_MS);
}

/** Waits until an ask drawn now takes a press, then presses its answer so named. */
async function answer(at: At, name: string) {
  await stood(at);
  at.press(name);
  await at.pass();
}

/** Focuses the keys to the page, as Type into the page does. */
function keysToPage() {
  act(() => button("Type into the page").click());
}

/**
 * A key pressed on el as a web browser plays it, el focused first: Enter
 * clicks el as it goes down, and Space as it is let go, unless the page stops
 * either; the let go lands wherever focus is by then.
 */
function pressKey(el: HTMLElement, key: "Enter" | " ") {
  act(() => el.focus());
  act(() => {
    if (fireEvent.keyDown(el, { key }) && key === "Enter") fireEvent.click(el, { detail: 0 });
  });
  const at = document.activeElement as HTMLElement;
  act(() => {
    if (fireEvent.keyUp(at, { key }) && key === " " && at === el)
      fireEvent.click(el, { detail: 0 });
  });
}

/** A key held down on el: its repeat, as a web browser plays it. */
function keyHeld(el: HTMLElement, key: "Enter" | " ") {
  act(() => {
    if (fireEvent.keyDown(el, { key, repeat: true }) && key === "Enter") {
      fireEvent.click(el, { detail: 0 });
    }
  });
}

/** A screen reader's press: a click no pointer and no key made. */
function readerClick(el: HTMLElement) {
  act(() => void fireEvent.click(el, { detail: 0 }));
}

/** How long a busy page takes, in these cases, to read what the person did. */
const BUSY_MS = 40;

/** How long a frame lasts, at about sixty frames a second. */
const FRAME_MS = 16;

/**
 * Fires on el the event made for it, as a web browser stamps it (`timeStamp`)
 * ago ms before the page reads it, a busy page's wait; that instant.
 */
function late(el: HTMLElement, made: (el: HTMLElement) => Event, ago = BUSY_MS): number {
  const e = made(el);
  const at = performance.now() - ago;
  Object.defineProperty(e, "timeStamp", { value: at });
  act(() => void fireEvent(el, e));
  return at;
}

/**
 * A pointer's press of el, made ago ms before the page reads it, and its
 * click half that: the click's instant.
 */
function pointed(el: HTMLElement, ago = 2 * BUSY_MS): number {
  late(el, (el) => createEvent.pointerDown(el), ago);
  return late(el, (el) => createEvent.click(el, { detail: 1 }), ago / 2);
}

/** The page's tabs, as the bar draws them. */
const tabs = () => within(screen.getByRole("list", { name: TABS_LABEL })).getAllByRole("button");

describe("a page's dialogs", () => {
  // EACH DIALOG IS ANSWERED AS ITS TYPE ASKS, the page's words said to be the
  // page's, and an answer hands the keys back to the picture.
  //
  // Mutation: answer every dialog by accepting it, draw a message as Crewlet's
  // words, or leave focus on the answer.
  test.each([
    ["alert", "OK", "accept"],
    ["confirm", "OK", "accept"],
    ["confirm", "Cancel", "dismiss"],
    ["prompt", "Cancel", "dismiss"],
    ["beforeunload", "Leave", "accept"],
    ["beforeunload", "Stay", "dismiss"],
  ] as const)("a page's %s answered %s sends %s", async (type, press, action) => {
    const message = type === "beforeunload" ? "" : "Delete 3 invoices?\nThis cannot be undone.";
    const at = await holding({ dialogs: [pageDialog("d1", type, message)] });
    const ask = asked()!;
    expect(within(ask).getByText(DIALOG_TITLES[type])).toBeTruthy();
    expect(ask.textContent).toContain(DIALOG_DOES[type]);
    if (message) {
      const words = within(ask).getByText(/Delete 3 invoices/);
      expect(words.getAttribute("dir")).toBe("auto");
      expect(words.textContent).toBe(message);
      expect(words.closest(".browser-control-page-words")?.firstElementChild?.textContent).toBe(
        PAGE_WROTE,
      );
    }
    await answer(at, press);
    expect(batches()).toEqual([[{ kind: "dialog", dialog: "d1", action }]]);
    expect(focused()).toBe(sink());
  });

  // Mutation: draw a cut message as whole.
  test("a message the box cut says only its start is shown", async () => {
    await holding({ dialogs: [pageDialog("d1", "alert", "A long notice", { cut: true })] });
    expect(asked()!.textContent).toContain(PAGE_WROTE_CUT);
  });

  // A PROMPT'S ANSWER IS THE PERSON'S WORD that their text goes to it, in the
  // same batch, ahead of it; left empty it is the page's own suggestion, which
  // the ask says.
  //
  // Mutation: send the text with no confirm_field, in a batch of its own, or
  // an empty answer as text.
  test("a prompt answered with text lets it in first, and empty takes the page's suggestion", async () => {
    const at = await holding({
      dialogs: [pageDialog("d1", "prompt", "Name the folder", { default: "Untitled folder" })],
    });
    const suggested = within(asked()!).getByText("Untitled folder");
    expect(suggested.getAttribute("dir")).toBe("auto");
    expect(suggested.closest(".browser-control-page-words")?.firstElementChild?.textContent).toBe(
      PROMPT_SUGGESTED,
    );
    expect(asked()!.textContent).toContain(PROMPT_EMPTY.suggested);
    expect(screen.getByRole<HTMLInputElement>("textbox", { name: PROMPT_LABEL }).value).toBe("");
    await answer(at, "OK");
    expect(batches()).toEqual([[{ kind: "dialog", dialog: "d1", action: "accept" }]]);

    engine.forget();
    at.page({ dialogs: [pageDialog("d2", "prompt", "Name the folder")] });
    await at.pass();
    expect(asked()!.textContent).toContain(PROMPT_EMPTY.none);
    expect(asked()!.textContent).not.toContain(PROMPT_SUGGESTED);
    const field = screen.getByRole<HTMLInputElement>("textbox", { name: PROMPT_LABEL });
    fireEvent.change(field, { target: { value: "quarterly reports" } });
    await stood(at);
    fireEvent.keyDown(field, { key: "Enter" });
    await at.pass();
    expect(batches()).toEqual([
      [
        { kind: "confirm_field", field: "d2" },
        { kind: "dialog", dialog: "d2", action: "accept", text: "quarterly reports" },
      ],
    ]);
  });

  // WHAT IS TYPED INTO A PROMPT GOES WITH ITS DIALOG, and is nowhere but its
  // field: in no attribute, no live region and no page outline.
  //
  // Mutation: keep a prompt's answer past its dialog.
  test("a prompt's answer goes with its dialog, and is nowhere but its field", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "prompt", "Your code?")] });
    fireEvent.change(promptField(), { target: { value: "s3cret-answer" } });
    await at.pass();
    expect(promptField().value).toBe("s3cret-answer");
    expect(attributes().join(" ")).not.toContain("s3cret");
    expect(layer().outerHTML).not.toContain("s3cret");
    expect(JSON.stringify(buildPageView(document.body))).not.toContain("s3cret");
    expect(heard()).not.toContain("s3cret");

    // Drawn again after another tab's, in front for a while, it keeps what
    // was typed, in its field alone.
    const prompt = pageDialog("d1", "prompt", "Your code?");
    const other = pageDialog("d2", "alert", "Saved.", { tab: "t2" });
    const front = (id: string) => PAGE_TABS.map((tab) => ({ ...tab, front: tab.id === id }));
    at.page({ tabs: front("t2"), dialogs: [prompt, other] });
    await at.pass();
    expect(screen.queryByRole("textbox", { name: PROMPT_LABEL })).toBeNull();
    at.page({ tabs: front("t1"), dialogs: [prompt, other] });
    await at.pass();
    expect(promptField().value).toBe("s3cret-answer");
    expect(layer().outerHTML).not.toContain("s3cret");

    at.page({ dialogs: [] });
    await at.pass();
    at.page({ dialogs: [pageDialog("d1", "prompt", "Your code?")] });
    await at.pass();
    expect(screen.getByRole<HTMLInputElement>("textbox", { name: PROMPT_LABEL }).value).toBe("");
  });

  // A LONG ANSWER IS SAID WHERE IT IS, as its field's error, for a touch
  // screen too.
  //
  // Mutation: send a prompt's answer past the bound, cut it, or say why only
  // in OK's description.
  test("a prompt's answer past the bound holds OK and says so", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "prompt", "Paste it")] });
    const field = promptField();
    fireEvent.change(field, { target: { value: "x".repeat(BROWSER_TEXT_MAX_CHARS + 1) } });
    await stood(at);
    expect(screen.getByRole("button", { name: "OK", description: PROMPT_LONG })).toBeTruthy();
    const shown = within(asked()!)
      .getAllByText(PROMPT_LONG)
      .filter((el) => el.closest(".crewlet-visually-hidden") === null);
    expect(shown).toHaveLength(1);
    expect(
      screen.getByRole("textbox", {
        name: PROMPT_LABEL,
        description: (words) => words.includes(PROMPT_LONG),
      }),
    ).toBe(field);
    expect(field.getAttribute("aria-invalid")).toBe("true");
    at.press("OK");
    fireEvent.keyDown(field, { key: "Enter" });
    await at.pass();
    expect(batches()).toEqual([]);
  });

  // CANCEL SENDS NO ANSWER, whatever the field holds, and a long one holds OK
  // alone; the bound is the box's, in code points, and an answer goes as the
  // box takes text.
  //
  // Mutation: send the text with Cancel, hold Cancel beside a long answer,
  // hold an answer at the bound, or send one as typed.
  test("Cancel sends no text, and an answer at the bound goes as the box takes text", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "prompt", "Paste it")] });
    fireEvent.change(promptField(), { target: { value: "x".repeat(BROWSER_TEXT_MAX_CHARS + 1) } });
    await answer(at, "Cancel");
    expect(batches()).toEqual([[{ kind: "dialog", dialog: "d1", action: "dismiss" }]]);

    engine.forget();
    at.page({ dialogs: [pageDialog("d2", "prompt", "Paste it")] });
    await at.pass();
    const wide = "\u{1F600}".repeat(BROWSER_TEXT_MAX_CHARS - 2);
    fireEvent.change(promptField(), { target: { value: `${wide}a\u0007b` } });
    await answer(at, "OK");
    expect(batches()).toEqual([
      [
        { kind: "confirm_field", field: "d2" },
        { kind: "dialog", dialog: "d2", action: "accept", text: `${wide}ab` },
      ],
    ]);
  });

  // ONE ASK AT A TIME: the page in view's dialog first, as the page waits on
  // it; another tab's says which; the rest are counted.
  //
  // Mutation: draw the dialogs in the box's order whatever is in view, or name
  // no tab.
  test("the page in view's dialog comes first, another tab's says which, and the rest are counted", async () => {
    const at = await holding({
      dialogs: [
        pageDialog("d2", "confirm", "Send the invoice now?", { tab: "t2" }),
        pageDialog("d1", "alert", "Saved."),
        pageDialog("d3", "prompt", "Who should it go to?", { tab: "t2" }),
      ],
    });
    expect(layer().querySelectorAll(".browser-control-page-ask")).toHaveLength(1);
    expect(asked()!.textContent).toContain("Saved.");
    expect(asked()!.textContent).toContain(moreWords(2));
    await answer(at, "OK");
    at.page({
      dialogs: [
        pageDialog("d2", "confirm", "Send the invoice now?", { tab: "t2" }),
        pageDialog("d3", "prompt", "Who should it go to?", { tab: "t2" }),
      ],
    });
    await at.pass();
    expect(asked()!.textContent).toContain(`${ON_TAB} Invoices · Acme Billing`);
    expect(asked()!.textContent).toContain(moreWords(1));
    engine.forget();
    await answer(at, "Cancel");
    expect(batches()).toEqual([[{ kind: "dialog", dialog: "d2", action: "dismiss" }]]);
  });

  // AN ANSWER OUT HOLDS ITS ASK until the page drops it or the box refuses it:
  // pressed again meanwhile, it would go twice.
  //
  // Mutation: let an answer's buttons go on while one is out, or after a refusal.
  test("an answer out holds its ask, and a refusal lets it be answered again", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "confirm", "Go on?")] });
    engine.answer("input", refusedAt("dialog", "no_dialog"));
    await answer(at, "OK");
    expect(layer().textContent).toContain(REFUSED_WORDS.no_dialog);
    expect(button("OK").getAttribute("aria-busy")).toBeNull();

    engine.forget();
    engine.answer("input", "hang");
    await answer(at, "OK");
    expect(button("OK").getAttribute("aria-busy")).toBe("true");
    expect(button("Cancel").getAttribute("aria-busy")).toBeNull();
    expect(screen.getByRole("button", { name: "Cancel", description: ANSWER_OUT })).toBeTruthy();
    await answer(at, "Cancel");
    expect(batches()).toHaveLength(1);
  });

  // ANOTHER TAB'S IS NAMED BY ITS TITLE AND ITS HOST, drawn and heard, so a
  // page titled as something else still says where it is; a cut title is
  // marked so.
  //
  // Mutation: name the tab by its title alone, hear no tab, or draw a cut
  // title whole.
  test("another tab's dialog names the tab by its title and host", async () => {
    await holding({
      tabs: [PAGE_TABS[0]!, { ...PAGE_TABS[1]!, title: "Invoices", title_cut: true }],
      dialogs: [pageDialog("d2", "confirm", "Send it?", { tab: "t2" })],
    });
    expect(asked()!.textContent).toContain(`${ON_TAB} Invoices…, billing.example.com`);
    expect(heard()).toContain(`${ON_TAB} Invoices…, billing.example.com.`);
  });

  // A LEAVE DIALOG'S PAGE WRITES NOTHING OF IT in a web browser of today, so
  // its empty message is not said to be missing; any other's is.
  //
  // Mutation: say an empty leave dialog's message is missing, or another's not.
  test("an empty message is said, but a leave dialog's", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "beforeunload", "")] });
    expect(asked()!.textContent).not.toContain(PAGE_WROTE_NOTHING);
    at.page({ dialogs: [pageDialog("d2", "alert", "")] });
    await at.pass();
    expect(asked()!.textContent).toContain(PAGE_WROTE_NOTHING);
  });
});

describe("a press answers only what was seen", () => {
  // A NEW ASK CAN BE DRAWN WITHIN A ROUND TRIP, in the last one's place: a
  // press begun before it could be seen, the second click of a double click,
  // or a held key's repeat answers nothing. A press is judged by when it began:
  // a pointer's as it went down, a key's as it went down.
  //
  // Mutation: take any press, or judge one by when it ended.
  test("a press begun too soon, a second click or a held key answers nothing", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "confirm", "Go on?")] });
    pressKey(button("OK"), "Enter");
    readerClick(button("OK"));
    fireEvent.pointerDown(button("OK"));
    act(() => button("Cancel").focus());
    fireEvent.keyDown(button("Cancel"), { key: " " });
    await stood(at);
    fireEvent.click(button("OK"), { detail: 1 });
    fireEvent.pointerDown(button("OK"));
    fireEvent.click(button("OK"), { detail: 2 });
    keyHeld(button("OK"), "Enter");
    keyHeld(button("Cancel"), " ");
    act(() => {
      if (fireEvent.keyUp(button("Cancel"), { key: " " })) {
        fireEvent.click(button("Cancel"), { detail: 0 });
      }
    });
    await at.pass();
    expect(batches()).toEqual([]);

    pressKey(button("Cancel"), "Enter");
    await at.pass();
    expect(batches()).toEqual([[{ kind: "dialog", dialog: "d1", action: "dismiss" }]]);
  });

  // A PRESS IS TIMED BY WHEN THE PERSON MADE IT, as its event says, never by
  // when a busy page reads it: one made before what it lands on had stood
  // does nothing however late it is read, below what comes by itself too.
  //
  // Mutation: time any of these presses by when the page reads it.
  test.each<[string, Partial<BrowserView>, (at: At, ago: number) => void]>([
    [
      "a click",
      { dialogs: [pageDialog("d1", "confirm", "Go on?")] },
      (_, ago) => void pointed(button("OK"), ago),
    ],
    [
      "a screen reader's click",
      { dialogs: [pageDialog("d1", "confirm", "Go on?")] },
      (_, ago) => void late(button("OK"), (el) => createEvent.click(el, { detail: 0 }), ago),
    ],
    [
      "Enter",
      { dialogs: [pageDialog("d1", "confirm", "Go on?")] },
      (_, ago) => {
        act(() => button("OK").focus());
        late(button("OK"), (el) => createEvent.keyDown(el, { key: "Enter" }), ago);
      },
    ],
    [
      "Space",
      { dialogs: [pageDialog("d1", "confirm", "Go on?")] },
      (_, ago) => {
        act(() => button("OK").focus());
        late(button("OK"), (el) => createEvent.keyDown(el, { key: " " }), ago);
        fireEvent.keyUp(button("OK"), { key: " " });
      },
    ],
    [
      "Enter in a prompt's field",
      { dialogs: [pageDialog("d1", "prompt", "Name?")] },
      (_, ago) => {
        fireEvent.change(promptField(), { target: { value: "notes" } });
        late(promptField(), (el) => createEvent.keyDown(el, { key: "Enter" }), ago);
      },
    ],
    [
      "Enter in the page's list",
      { select: pageSelect(5) },
      (_, ago) => {
        const list = screen.getByRole("listbox", { name: SELECT_LIST });
        late(list, (el) => createEvent.keyDown(el, { key: "Enter" }), ago);
      },
    ],
    [
      "a choice",
      { select: pageSelect(5) },
      (_, ago) => {
        const option = within(asked()!).getAllByRole("option")[1]!;
        late(option, (el) => createEvent.mouseDown(el, { detail: 1 }), ago);
      },
    ],
    [
      "Send",
      {},
      (at, ago) => {
        at.write("hello");
        pointed(button(TEXT_SEND), ago);
      },
    ],
    ["a tab", {}, (_, ago) => void pointed(tabs()[1]!, ago)],
    ["Back", {}, (_, ago) => void pointed(button("Back"), ago)],
  ])(
    "%s made too soon does nothing, however late the page reads it",
    async (_what, view, press) => {
      const at = await holding(view);
      // Shown, then read BUSY_MS after it may be taken, and made BUSY_MS before.
      paint();
      await at.pass(SEEN_MS + BUSY_MS);
      press(at, 2 * BUSY_MS);
      await at.pass();
      expect(batches()).toEqual([]);
    },
  );

  // NOTHING HAS STOOD BEFORE THE FRAME THAT SHOWS IT IS PAINTED: a page busy
  // past the commit paints it late, and a slow device paints a frame well
  // after its animation callbacks, so a press made meanwhile, aimed at what
  // the screen still showed, lands on it by the new layout however long after
  // the commit, or the callbacks, it was made. It does nothing, and one made
  // SEEN_MS after the task that follows the paint is taken: an ask's, and
  // below what comes by itself, the tabs' and Send's alike.
  //
  // Mutations: count from the commit, or from the frame's callbacks.
  test.each<[string, Partial<BrowserView>, (at: At, ago: number) => void, unknown[]]>([
    [
      "an answer",
      { dialogs: [pageDialog("d1", "confirm", "Go on?")] },
      (_, ago) => void pointed(button("OK"), ago),
      [{ kind: "dialog", dialog: "d1", action: "accept" }],
    ],
    ["a tab", {}, (_, ago) => void pointed(tabs()[1]!, ago), [{ kind: "tab", tab: "t2" }]],
    [
      "Send",
      {},
      (at, ago) => {
        at.write("hello");
        pointed(button(TEXT_SEND), ago);
      },
      [{ kind: "text", text: "hello", source: "typed" }],
    ],
    ["Back", {}, (_, ago) => void pointed(button("Back"), ago), [{ kind: "nav", action: "back" }]],
  ])(
    "%s pressed before the frame that shows it was painted does nothing",
    async (_what, view, press, events) => {
      const at = await holding(view);
      // The page busy, no frame: the press begun SEEN_MS after the commit, and read after.
      await at.pass(SEEN_MS + 2 * BUSY_MS);
      press(at, 2 * BUSY_MS);
      await at.pass();
      expect(batches()).toEqual([]);
      // Its frame slow to paint: the press begun SEEN_MS after its callbacks, read after the task.
      animationFrame();
      await at.pass(SEEN_MS + 2 * BUSY_MS);
      tasks();
      press(at, 2 * BUSY_MS);
      await at.pass();
      expect(batches()).toEqual([]);
      await at.pass(SEEN_MS);
      press(at, 0);
      await at.pass();
      expect(batches()).toEqual([events]);
    },
  );

  // A PAGE THAT DRAWS NO FRAME, as a hidden tab, shows nothing: however long
  // it waits, no press is taken, and the wait runs from the first frame it
  // paints.
  //
  // Mutation: count from the commit.
  test("a page that draws no frame takes no press, and the wait runs from its first", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "confirm", "Go on?")] });
    await at.pass(10 * SEEN_MS);
    at.press("OK");
    await at.pass();
    expect(batches()).toEqual([]);
    paint();
    await at.pass(SEEN_MS - 1);
    at.press("OK");
    await at.pass();
    expect(batches()).toEqual([]);
    await at.pass(1);
    at.press("OK");
    await at.pass();
    expect(batches()).toEqual([[{ kind: "dialog", dialog: "d1", action: "accept" }]]);
  });

  // WHAT MOVES BEFORE THE FRAME THAT SHOWS IT IS PAINTED waits for the next,
  // since that frame may show it where it stood before: a commit that moves
  // it calls the wait off, and a paint that finds it moved by what no commit
  // here drew counts nothing.
  //
  // Mutations: keep the wait through a commit that moves it, or count from a
  // paint wherever it finds it.
  test.each<[string, (at: At) => void]>([
    ["a commit", (at) => at.page({ dialogs: [pageDialog("d1", "confirm", "Go on?")] })],
    ["what no commit here drew", () => {}],
  ])("an ask moved by %s before its frame is painted waits for the next", async (_by, moved) => {
    const at = await holding({ dialogs: [pageDialog("d1", "confirm", "Go on?")] });
    let top = 0;
    Object.defineProperty(asked()!, "offsetTop", { configurable: true, get: () => top });
    animationFrame();
    top = 40;
    moved(at);
    tasks();
    await at.pass(SEEN_MS);
    at.press("OK");
    await at.pass();
    expect(batches()).toEqual([]);
    await answer(at, "OK");
    expect(batches()).toEqual([[{ kind: "dialog", dialog: "d1", action: "accept" }]]);
  });

  // A WAIT OUTLASTS EVERY COMMIT THAT LEAVES ITS ELEMENT READY WHERE IT STOOD:
  // a panel drawn again in every frame commits between each frame and the
  // task after it, and what it shows stands from the first frame painted.
  //
  // Mutation: call a pending wait off at every commit.
  test("an ask drawn again between each frame and the task after it stands from the first", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "confirm", "Go on?")] });
    for (let frame = 0; frame < 3; frame++) {
      animationFrame();
      at.page({ dialogs: [pageDialog("d1", "confirm", "Go on?")] });
      tasks();
      await at.pass(FRAME_MS);
    }
    await at.pass(SEEN_MS - 3 * FRAME_MS);
    pointed(button("OK"), 0);
    await at.pass();
    expect(batches()).toEqual([[{ kind: "dialog", dialog: "d1", action: "accept" }]]);
  });

  // NOTHING WAITS ON A FRAME FOR A PANEL GONE: none is left asked for and no
  // message port open, whether it goes before its frame or between the frame
  // and the task after it, and nothing runs for it after.
  //
  // Mutation: leave a wait pending as its panel goes.
  test.each<[string, () => void]>([
    ["before its frame", () => {}],
    ["between its frame and the task after it", animationFrame],
  ])("a panel gone %s leaves nothing waiting on a frame", async (_when, then) => {
    const at = await holding({ dialogs: [pageDialog("d1", "confirm", "Go on?")] });
    then();
    expect(frames.size + open().length).toBeGreaterThan(0);
    at.leave();
    tasks();
    expect([frames.size, open().length]).toEqual([0, 0]);
  });

  // A MOUNT WAITS AFRESH, StrictMode's second too, after an unmount that
  // called the first mount's wait off.
  //
  // Mutation: call the wait off as the ask unmounts, but leave it pending.
  test("an ask drawn under StrictMode takes a press once shown", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "confirm", "Go on?")] }, {}, true);
    await answer(at, "OK");
    expect(batches()).toEqual([[{ kind: "dialog", dialog: "d1", action: "accept" }]]);
  });

  // NOTHING OF AN ANSWER'S PRESS OUTLIVES IT: its key let go where focus went,
  // on the picture, an answer refused takes a key and a screen reader's click
  // again, each judged by its own time.
  //
  // Mutation: keep a key's time until it is let go on the ask, and judge a
  // later screen reader's click by it.
  test("an answer refused is answered again by a key or a screen reader's click", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "confirm", "Go on?")] });
    keysToPage();
    await stood(at);
    const refused = refusedAt("dialog", "page_unresponsive");
    engine.answer("input", refused, refused);
    pressKey(button("OK"), "Enter");
    await at.pass();
    expect(focused()).toBe(sink());
    expect(layer().textContent).toContain(REFUSED_WORDS.page_unresponsive);
    await stood(at);
    pressKey(button("OK"), " ");
    await at.pass();
    await stood(at);
    readerClick(button("OK"));
    await at.pass();
    const accept = [{ kind: "dialog", dialog: "d1", action: "accept" }];
    expect(batches()).toEqual([accept, accept, accept]);
  });

  // A SPACE LET GO ON A HELD ANSWER PRESSES NOTHING, and leaves nothing to
  // judge the next press by.
  //
  // Mutation: judge a click no pointer made by when the last key went down.
  test("a Space on a held answer leaves nothing behind", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "confirm", "Go on?")] });
    const renewed = deferred();
    engine.answer("renew", renewed.promise);
    await at.send("hello", () => refusal(403, "unauthorized"));
    expect(button("OK").getAttribute("aria-disabled")).toBe("true");
    pressKey(button("OK"), " ");
    renewed.give(engineJson({ epoch: TAKEN.epoch }, 200));
    await at.pass();
    await stood(at);
    engine.forget();
    readerClick(button("OK"));
    await at.pass();
    expect(batches()).toEqual([[{ kind: "dialog", dialog: "d1", action: "accept" }]]);
  });

  // A SPACE PRESSES ONLY THE ANSWER IT WENT DOWN AND CAME UP ON, focus never
  // leaving it between.
  //
  // Mutation: keep a Space down while focus leaves its answer.
  test("a Space whose focus left its answer and came back presses nothing", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "confirm", "Go on?")] });
    await stood(at);
    act(() => button("OK").focus());
    fireEvent.keyDown(button("OK"), { key: " " });
    act(() => button("Cancel").focus());
    act(() => button("OK").focus());
    fireEvent.keyUp(button("OK"), { key: " " });
    await at.pass();
    expect(batches()).toEqual([]);
  });

  // AN ASK HELD WHILE THE HOLD IS CHECKED stays drawn, and is answered only
  // once its answers have been shown live a while: a press aimed at what
  // stood there before answers nothing, and a frame asked for before they
  // were held, which shows them held, counts nothing.
  //
  // Mutations: count from when the ask was first drawn, or keep a wait for a
  // frame through the commit that holds the answers.
  test.each<[string, (at: At) => Promise<void>]>([
    ["after it stood", stood],
    ["before a frame showed it", async () => {}],
  ])(
    "an ask whose answers come back, held %s, takes a press only once they have stood",
    async (_when, before) => {
      const at = await holding({ dialogs: [pageDialog("d1", "confirm", "Go on?")] });
      await before(at);
      const renewed = deferred();
      engine.answer("renew", renewed.promise);
      await at.send("hello", () => refusal(403, "unauthorized"));
      const ask = asked();
      expect(button("OK").getAttribute("aria-disabled")).toBe("true");
      paint();
      await at.pass(SEEN_MS);
      renewed.give(engineJson({ epoch: TAKEN.epoch }, 200));
      await at.pass();
      expect([asked(), button("OK").getAttribute("aria-disabled")]).toEqual([ask, null]);
      engine.forget();
      at.press("OK");
      await at.pass();
      expect(batches()).toEqual([]);
      await answer(at, "OK");
      expect(batches()).toEqual([[{ kind: "dialog", dialog: "d1", action: "accept" }]]);
    },
  );

  // THE WORD GIVEN TO ONE ASK NEVER ANSWERS THE NEXT, though the next is drawn
  // in its place within the round trip, the same field's again included. (The
  // outbox's own suite holds a word to the ask it was given to.)
  //
  // Mutation: take a press of the next ask as it is drawn, or key an ask by
  // the id it names, so the same field's next ask is the last one still.
  test.each(["f2", "f1"])(
    "a press drawn for one ask never answers the next, asking about %s",
    async (next) => {
      const at = await holding();
      await at.send(
        "hello",
        refusedAt("text", "unknown_field", { field: "f1" }),
        refusedAt("text", "unknown_field", { field: next, typed: 2 }),
      );
      const first = asked();
      await answer(at, TYPING_ANSWERS.through);
      expect(asked()).not.toBe(first);
      at.press(TYPING_ANSWERS.through);
      await at.pass();
      expect(batches().map((events) => events[0])).toEqual([
        { kind: "text", text: "hello", source: "typed" },
        { kind: "confirm_field", field: "f1" },
      ]);
      expect(asked()!.textContent).toContain(typingWaits(2));
    },
  );

  // EVERY ASK'S CLOCK STANDS STILL WHILE ITS ANSWERS ARE HELD OR ONE IS OUT,
  // and starts again as they come back: a press aimed at them as they come
  // back answers nothing, and a second choice while one is out sends nothing.
  //
  // Mutation: let an ask's clock run while its answers are held, or while
  // one of them is out.
  test("the box's ask, a dialog and a list each take a press only once their answers have stood", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "alert", "Saved.")] });
    await at.send("hello", refusedAt("text", "unknown_field", { field: "f1" }));
    const renewed = deferred();
    engine.answer("renew", renewed.promise);
    engine.answer("input", () => refusal(403, "unauthorized"));
    await answer(at, "OK");
    at.page({ dialogs: [] });
    paint();
    await at.pass(SEEN_MS);
    expect(button(TYPING_ANSWERS.through).getAttribute("aria-disabled")).toBe("true");
    renewed.give(engineJson({ epoch: TAKEN.epoch }, 200));
    await at.pass();
    engine.forget();
    at.press(TYPING_ANSWERS.through);
    await at.pass();
    expect(batches()).toEqual([]);

    await answer(at, TYPING_ANSWERS.out);
    at.page({ dialogs: [pageDialog("d2", "confirm", "Go on?")] });
    const out = deferred();
    engine.answer("input", out.promise);
    await answer(at, "OK");
    paint();
    await at.pass(SEEN_MS);
    out.give(refusedAt("dialog", "page_unresponsive")(engine.of("input").at(-1)!.body!));
    await at.pass();
    expect(button("OK").getAttribute("aria-busy")).toBeNull();
    engine.forget();
    at.press("Cancel");
    await at.pass();
    expect(batches()).toEqual([]);

    at.page({ dialogs: [], select: pageSelect(5) });
    await stood(at);
    const chosen = deferred();
    engine.answer("input", chosen.promise);
    const options = () => within(asked()!).getAllByRole("option");
    fireEvent.mouseDown(options()[1]!, { detail: 1 });
    paint();
    await at.pass(SEEN_MS);
    fireEvent.mouseDown(options()[3]!, { detail: 1 });
    chosen.give(refusedAt("select", "option_unknown")(engine.of("input").at(-1)!.body!));
    await at.pass();
    fireEvent.mouseDown(options()[4]!, { detail: 1 });
    await at.pass();
    expect(batches()).toEqual([[{ kind: "select", select: "s4", value: "v1" }]]);
  });

  // THE PROMPT'S FIELD AND THE PAGE'S LIST ANSWER BY ENTER only once they
  // have stood, and never by a held key's repeat.
  //
  // Mutation: send a prompt's answer, or a choice, on any Enter.
  test("Enter in a prompt's field or the page's list answers only once it has stood", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "prompt", "Name?")] });
    fireEvent.change(promptField(), { target: { value: "notes" } });
    fireEvent.keyDown(promptField(), { key: "Enter" });
    await stood(at);
    fireEvent.keyDown(promptField(), { key: "Enter", repeat: true });
    await at.pass();
    expect(batches()).toEqual([]);

    at.page({ dialogs: [], select: pageSelect(5) });
    await at.pass();
    const list = screen.getByRole("listbox", { name: SELECT_LIST });
    fireEvent.keyDown(list, { key: "Enter" });
    await stood(at);
    fireEvent.keyDown(list, { key: "Enter", repeat: true });
    await at.pass();
    expect(batches()).toEqual([]);
    fireEvent.keyDown(list, { key: "Enter" });
    await at.pass();
    expect(batches()).toEqual([[{ kind: "select", select: "s4", value: "v2" }]]);
  });
});

describe("which ask comes first", () => {
  // THE DIALOG IN VIEW COMES BEFORE THE BOX'S ASK BEFORE TYPING, however they
  // came: the box types nothing on a page while a dialog is open there, so the
  // dialog is the newer, and the typing could not go until it is answered. Its
  // answer goes though the person's word is still to come.
  //
  // Mutation: draw the ask before typing first, or hold the dialog's answer
  // behind the word.
  test.each(["opened in view", "brought in front"])(
    "a dialog %s while typing waits is answered first",
    async (how) => {
      const confirm = pageDialog("d1", "confirm", "Go on?", { tab: "t2" });
      const at = await holding(how === "brought in front" ? { dialogs: [confirm] } : {});
      await at.send("hello", refusedAt("text", "unknown_field", { field: "f1" }));
      expect(within(asked()!).getByText(TYPING_ASKS.field.title)).toBeTruthy();
      at.page(
        how === "brought in front"
          ? {
              tabs: PAGE_TABS.map((tab) => ({ ...tab, front: tab.id === "t2" })),
              dialogs: [confirm],
            }
          : { dialogs: [{ ...confirm, tab: "t1" }] },
      );
      await at.pass();
      expect(within(asked()!).getByText(DIALOG_TITLES.confirm)).toBeTruthy();
      expect(asked()!.textContent).toContain(moreWords(1));
      engine.forget();
      await answer(at, "OK");
      expect(batches()).toEqual([[{ kind: "dialog", dialog: "d1", action: "accept" }]]);

      at.page({ dialogs: [] });
      engine.forget();
      await answer(at, TYPING_ANSWERS.through);
      expect(batches()).toEqual([
        [
          { kind: "confirm_field", field: "f1" },
          { kind: "text", text: "hello", source: "typed" },
        ],
      ]);
    },
  );

  // AN ASK ABOUT A PROMPT'S OWN ANSWER CAME OF THAT PROMPT, so it comes
  // first, and shows what the prompt asks, as the page's words.
  //
  // Mutation: draw the prompt first, or leave out what it asks.
  test("an ask about a prompt's answer comes before the prompt, and shows its question", async () => {
    const at = await holding({ dialogs: [pageDialog("d2", "prompt", "Name the folder")] });
    await at.send("quarterly", refusedAt("text", "unknown_field", { field: "d2" }));
    const ask = asked()!;
    expect(within(ask).getByText(TYPING_ASKS.prompt.title)).toBeTruthy();
    const words = within(ask).getByText("Name the folder");
    expect(words.closest(".browser-control-page-words")?.firstElementChild?.textContent).toBe(
      PAGE_WROTE,
    );
    expect(ask.textContent).toContain(moreWords(1));
  });

  // THE SELECT, WHICH THE PERSON'S OWN PRESS OPENED, comes after what holds
  // the page's input up, and before the dialogs of other tabs.
  //
  // Mutation: draw the select before the page's dialog, or after another tab's.
  test("the select comes after the dialog in view and before another tab's", async () => {
    const other = pageDialog("d2", "confirm", "Send it?", { tab: "t2" });
    const at = await holding({ select: pageSelect(3), dialogs: [other] });
    expect(within(asked()!).getByText(SELECT_TITLE)).toBeTruthy();
    expect(asked()!.textContent).toContain(moreWords(1));
    at.page({ select: pageSelect(3), dialogs: [other, pageDialog("d1", "alert", "Saved.")] });
    await at.pass();
    expect(within(asked()!).getByText(DIALOG_TITLES.alert)).toBeTruthy();
    expect(asked()!.textContent).toContain(moreWords(2));
  });
});

describe("the box's ask before typing", () => {
  // WORDED BY WHAT IS ASKED, with how long a yes lasts and what waits on it,
  // read whole as focus reaches it; let through, only what was not typed goes,
  // and the keys go back to the picture; kept out, it is dropped and said.
  //
  // Mutation: word every ask as a field's, leave how long a yes lasts out of
  // what is read, send the text whole again, keep nothing out, or leave focus
  // on the ask.
  test.each([
    ["f7", "field"],
    ["p3", "page"],
    ["d2", "prompt"],
  ] as const)("an ask about %s says what it is and how long a yes lasts", async (id, what) => {
    const at = await holding();
    await at.send("hello world", refusedAt("text", "unknown_field", { field: id, typed: 4 }));
    const ask = asked()!;
    const words = TYPING_ASKS[what];
    expect(within(ask).getByText(words.title)).toBeTruthy();
    const read = ask
      .getAttribute("aria-describedby")!
      .split(" ")
      .map((part) => document.getElementById(part)?.textContent)
      .join(" ");
    expect(read).toBe(`${words.words} ${words.lasts} ${typingWaits(4)}`);
    expect(heard()).toContain(`${words.title} ${ASK_HEARD}`);
    engine.forget();
    await answer(at, TYPING_ANSWERS.through);
    expect(batches()).toEqual([
      [
        { kind: "confirm_field", field: id },
        { kind: "text", text: "o world", source: "typed" },
      ],
    ]);
    expect(focused()).toBe(sink());
  });

  test("kept out, what waited is dropped and said", async () => {
    const at = await holding();
    await at.send("hello world", refusedAt("text", "unknown_field", { field: "f1", typed: 4 }));
    engine.forget();
    await answer(at, TYPING_ANSWERS.out);
    expect(batches()).toEqual([]);
    expect(layer().textContent).toContain(keptOutWords(4));
    expect(asked()).toBeNull();
    expect(focused()).toBe(sink());
  });

  // TAB REACHES WHAT HOLDS THE PAGE'S INPUT UP from the picture, and Escape
  // leaves it answering nothing; a dialog of another tab is reached otherwise.
  //
  // Mutation: let Tab go to the page while an ask holds it up, or reach a
  // dialog of another tab by it.
  test("Tab reaches an ask that holds the page up, and Escape goes back answering nothing", async () => {
    const at = await holding({
      dialogs: [pageDialog("d2", "confirm", "Send it?", { tab: "t2" })],
    });
    keysToPage();
    fireEvent.keyDown(sink(), { key: "Tab", code: "Tab" });
    await at.pass();
    expect(focused()).toBe(sink());
    expect(batches()).toEqual([[{ kind: "key", action: "press", key: "Tab" }]]);

    engine.forget();
    at.page({ dialogs: [pageDialog("d1", "confirm", "Go on?")] });
    await at.pass();
    fireEvent.keyDown(sink(), { key: "Tab", code: "Tab" });
    expect(focused()).toBe(asked());
    fireEvent.keyDown(asked()!, { key: "Escape" });
    expect(focused()).toBe(sink());
    await at.pass();
    expect(batches()).toEqual([]);
  });
});

describe("a page's select", () => {
  // THE PAGE'S LIST, AS THE BOX SENT IT: the chosen option marked, one
  // unavailable shown and not choosable, the cut said; one choice sends one
  // value, an empty one left out.
  //
  // Mutation: choose an unavailable option, send an empty value, or say no cut.
  test("one choice sends one value, and an unavailable one none", async () => {
    const at = await holding({ select: pageSelect(10, true) });
    const ask = asked()!;
    expect(within(ask).getByText(SELECT_TITLE)).toBeTruthy();
    expect(ask.textContent).toContain(SELECT_CUT);
    const options = within(ask).getAllByRole("option");
    expect(options).toHaveLength(10);
    expect(options[2]!.textContent).toContain(OPTION_CHOSEN);
    expect(options[6]!.getAttribute("aria-disabled")).toBe("true");
    expect(options[6]!.textContent).toContain(OPTION_UNAVAILABLE);

    await stood(at);
    fireEvent.mouseDown(options[6]!, { detail: 1 });
    fireEvent.mouseDown(options[1]!, { detail: 2 });
    await at.pass();
    expect(batches()).toEqual([]);
    fireEvent.mouseDown(options[0]!, { detail: 1 });
    await at.pass();
    expect(batches()).toEqual([[{ kind: "select", select: "s4" }]]);

    engine.forget();
    at.page({ select: { ...pageSelect(10), id: "s5" } });
    await stood(at);
    const list = screen.getByRole("listbox", { name: SELECT_LIST });
    fireEvent.keyDown(list, { key: "ArrowDown" });
    fireEvent.keyDown(list, { key: "Enter" });
    await at.pass();
    expect(batches()).toEqual([[{ kind: "select", select: "s5", value: "v3" }]]);
  });

  // THE LIST TAKES THE KEYBOARD FROM THE PICTURE AS IT OPENS, as the popup the
  // person's press opened would, and Escape hands it back choosing nothing.
  //
  // Mutation: focus the list from anywhere, or choose on Escape.
  test("the list takes the keys from the picture as it opens, and Escape gives them back", async () => {
    const at = await holding();
    keysToPage();
    at.page({ select: pageSelect(5) });
    await at.pass();
    const list = screen.getByRole("listbox", { name: SELECT_LIST });
    expect(focused()).toBe(list);
    fireEvent.keyDown(list, { key: "Escape" });
    expect(focused()).toBe(sink());

    // Only as it opens: drawn again, it leaves the keys where Escape put them.
    at.page({ select: pageSelect(5), tabs: [...PAGE_TABS, pageTab("t3", "Help")] });
    await at.pass();
    expect(focused()).toBe(sink());

    act(() => button("Back").focus());
    at.page({ select: { ...pageSelect(5), id: "s6" } });
    await at.pass();
    expect(focused()).toBe(button("Back"));
    expect(batches()).toEqual([]);
  });

  // A CHOICE HANDS THE KEYS BACK TO THE PICTURE, as every answer does.
  //
  // Mutation: leave focus on the list.
  test("a choice hands the keys back to the picture", async () => {
    const at = await holding();
    keysToPage();
    at.page({ select: pageSelect(5) });
    await stood(at);
    fireEvent.mouseDown(within(asked()!).getAllByRole("option")[3]!, { detail: 1 });
    await at.pass();
    expect(batches()).toEqual([[{ kind: "select", select: "s4", value: "v3" }]]);
    expect(focused()).toBe(sink());
  });

  // A PICKER'S REFUSAL SAYS WHAT TO DO for a list, a date, a time and a colour
  // alike, beside any list the page offers: no refused press opens one, the
  // box offering a list for the press on it.
  //
  // Mutation: say the refusal only where no list is offered.
  test("a picker's refusal is said beside a list offered", async () => {
    const at = await holding({ select: pageSelect(3) });
    await at.send("12 30", refusedAt("text", "picker_hidden"));
    expect(layer().textContent).toContain(REFUSED_WORDS.picker_hidden);
  });
});

describe("a file chooser", () => {
  // NOTHING IS UPLOADED, AND NOTHING IS ASKED: the page's ask is said, with the
  // tab where it is not the one in view.
  //
  // Mutation: offer a press on it, or name no tab.
  test("a file asked for is said, with nothing to press", async () => {
    const at = await holding({ file_chooser: { tab: "t1", multiple: false } });
    const parts = layer().querySelector<HTMLElement>(".browser-control-page")!;
    const said = within(parts).getByText(fileWords(false)).closest(".crewlet-callout")!;
    expect(said.querySelector("button, input")).toBeNull();
    expect(asked()).toBeNull();
    expect(heard()).toContain(fileWords(false));
    at.page({ file_chooser: { tab: "t2", multiple: true } });
    await at.pass();
    const where = `${ON_TAB} Invoices · Acme Billing, billing.example.com`;
    expect(layer().textContent).toContain(`${fileWords(true)} ${where}`);
    expect(heard()).toContain(`${fileWords(true)} ${where}.`);
  });
});

describe("what became of the person's input", () => {
  // EVERY REASON THE BOX REFUSES FOR HAS WORDS, with what to do next and how
  // much of a text went first; one this build does not know is said as such.
  // An ask, a restart and a copy of nothing each have cases of their own.
  //
  // Mutation: draw a reason with none, or another's, or leave out how much
  // went first.
  test.each(
    BROWSER_INPUT_REFUSALS.filter(
      (r) => r !== "unknown_field" && r !== "boot_changed" && r !== "no_selection",
    ),
  )("%s is said", async (reason) => {
    const at = await holding();
    await at.send("hello", refusedAt("text", reason, { typed: 2 }));
    expect(layer().textContent).toContain(
      `${REFUSED_WORDS[reason]} The first 2 characters you typed went in before Crewlet stopped.`,
    );
  });

  test("a reason this build does not know, and an ask about nothing it can name", async () => {
    const at = await holding();
    await at.send("hello", refusedAt("text", "a_reason_from_later"));
    expect(layer().textContent).toContain(REFUSED_UNKNOWN);
    await at.send("hello", refusedAt("text", "unknown_field", { field: "q9" }));
    expect(layer().textContent).toContain(REFUSED_WORDS.unknown_field);
  });

  // Mutation: drop a notice's words, or say one for input the box played.
  test.each([
    ["lost", () => refusal(409, "out_of_order", { expected: 9 }), INPUT_WORDS.lost],
    ["unreadable", () => refusal(400, "invalid_body", { why: "body" }), INPUT_WORDS.unreadable],
    ["unplayed", () => refusal(503, "unavailable"), INPUT_WORDS.unplayed],
  ] as const)("input %s is said", async (_name, answer, words) => {
    const at = await holding();
    await at.send("hello", answer);
    expect(layer().textContent).toContain(words);
  });

  test("a text past the bound is not sent, and is said", async () => {
    const at = await holding();
    await at.send("x".repeat(BROWSER_TEXT_MAX_CHARS + 1));
    expect(batches()).toEqual([]);
    expect(layer().textContent).toContain(INPUT_WORDS.tooLong);
  });

  // THE SAME REFUSAL TWICE IS HEARD TWICE: the region is drawn anew for the
  // second, whose words are the first's.
  //
  // Mutation: say a fact by its words alone.
  test("the same refusal twice is heard twice", async () => {
    const at = await holding();
    await at.send("a", refusedAt("text", "out_of_view"));
    const region = within(layer()).getByRole("status");
    const first = region.firstElementChild;
    expect(heard()).toBe(REFUSED_WORDS.out_of_view);
    await at.send("b", refusedAt("text", "out_of_view"));
    expect(heard()).toBe(REFUSED_WORDS.out_of_view);
    expect(region.firstElementChild).not.toBe(first);
  });

  // A BROWSER THAT RESTARTED SAYS SO, and its dialogs, of the old boot, go.
  test("a restart is said", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "alert", "Saved.")] });
    at.page({ boot: "fedcba9876543210", dialogs: [] });
    await at.pass();
    expect(layer().textContent).toContain(INPUT_WORDS.restarted);
    expect(asked()).toBeNull();
  });

  // A BOOT THE BROWSER HAS LEFT IS NEVER ACTED ON: its dialogs' and select's
  // ids name others now, whether a refusal said it restarted before a view of
  // the new boot came, or a stream behind another panel's still shows it.
  //
  // Mutation: draw and answer whatever view is shown, or say the hold is
  // being checked while it waits for the picture.
  test("a boot the browser has left asks nothing, and the parts wait for the picture", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "alert", "Saved.")] });
    await at.send("hello", refusedAt("text", "boot_changed"));
    expect(asked()).toBeNull();
    expect(layer().textContent).toContain(PAUSED_WORDS.waiting);
    expect(layer().textContent).toContain(INPUT_WORDS.restarted);

    at.page({ boot: "fedcba9876543210", dialogs: [pageDialog("d1", "alert", "New.")] });
    await at.pass();
    expect(asked()!.textContent).toContain("New.");
    at.page({ boot: "0123456789abcdef", dialogs: [pageDialog("d1", "alert", "Saved.")] });
    await at.pass(SEEN_MS);
    expect(asked()).toBeNull();
    expect(layer().textContent).toContain(PAUSED_WORDS.waiting);
    engine.forget();
    expect(screen.queryByRole("button", { name: "OK" })).toBeNull();
  });

  // A HOLD WHOSE BOX TAKES NO INPUT LEAVES HAND BACK ALONE, so the agent
  // hears what the person came to do, and says so while the hold lasts.
  //
  // Mutation: keep the page's parts, or Let go, for a box that plays none.
  test("a box that takes no input leaves Hand back alone", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "alert", "Saved.")] });
    await at.send("hello", () =>
      refusal(409, "control_unavailable", { why: "box", play: "batch" }),
    );
    expect(layer().textContent).toContain(UNAVAILABLE_WORDS);
    expect(heard()).toContain(UNAVAILABLE_WORDS);
    expect(layer().textContent).not.toContain(WAYS_OUT_WORDS);
    const row = () =>
      [...layer().querySelectorAll(".browser-control-row button")].map((b) => b.textContent);
    expect(
      within(layer())
        .getAllByRole("button")
        .map((b) => b.textContent),
    ).toEqual(["Hand back"]);
    at.page({ dialogs: [pageDialog("d2", "confirm", "Go on?")] });
    await at.pass();
    expect(asked()).toBeNull();
    expect(heard()).not.toContain(DIALOG_TITLES.confirm);
    at.show({ stop: { code: "superseded" }, again: "Watch here", live: false });
    await at.pass();
    expect(layer().textContent).toContain(UNAVAILABLE_WORDS);
    at.press("Hand back");
    expect(row()).toEqual(["Hand back", "Keep control"]);
  });

  // INPUT IS NOT SENT WHILE THE HOLD IS CHECKED, and one line says why.
  test("while the hold is checked, the page's parts wait and say why", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "alert", "Saved.")] });
    engine.answer("renew", "hang");
    await at.send("hello", () => refusal(403, "unauthorized"));
    expect(layer().textContent).toContain(PAUSED_WORDS.checking);
    expect(
      screen.getByRole("button", { name: "OK", description: PAUSED_WORDS.checking }),
    ).toBeTruthy();
  });
});

describe("the page's bar", () => {
  // THE TABS ARE ONES THE PERSON PUTS IN FRONT, in the box's order; back,
  // forward and reload go to the page in view.
  //
  // Mutation: send the tab in front, reorder the tabs by which is in front, or
  // send another action.
  test("a tab is put in front by its press, and the bar goes back, forward and again", async () => {
    const at = await holding({
      tabs: [
        pageTab("t1", "Example Domain", { url: "https://example.com/" }),
        pageTab("t2", "Invoices · Acme Billing", { front: true }),
      ],
    });
    const tabs = within(screen.getByRole("list", { name: "Tabs" })).getAllByRole("button");
    expect(tabs.map((t) => t.textContent)).toEqual([
      "Example Domain example.com",
      "Invoices · Acme Billing in front t2.example.com",
    ]);
    expect(tabs[1]!.getAttribute("aria-current")).toBe("true");
    act(() => tabs[1]!.click());
    act(() => tabs[0]!.click());
    for (const name of ["Back", "Forward", "Reload"]) at.press(name);
    await at.pass(1_000);
    expect(batches().flat()).toEqual([
      { kind: "tab", tab: "t1" },
      { kind: "nav", action: "back" },
      { kind: "nav", action: "forward" },
      { kind: "nav", action: "reload" },
    ]);
  });

  // THE TABS ARE THE PAGE'S, under a heading of their own in view, each title
  // set apart by the rule a quotation takes, so a title written as one of
  // Crewlet's presses reads as a tab's; a tab with no title is said in
  // Crewlet's words, which are not set apart.
  //
  // Mutations: name the list for a screen reader alone; draw a title as the
  // press's own words.
  test("the tabs stand under their heading, each title set apart as the page's", async () => {
    await holding({
      tabs: [pageTab("t1", "Hand back", { front: true }), pageTab("t2", "")],
    });
    const list = screen.getByRole("list", { name: TABS_LABEL });
    const heading = document.getElementById(list.getAttribute("aria-labelledby") ?? "");
    expect(heading?.textContent).toBe(TABS_LABEL);
    expect(heading?.classList.contains("sr-only")).toBe(false);
    const [titled, untitled] = within(list).getAllByRole("button");
    expect(titled!.querySelector(".browser-control-tab-quote")?.textContent).toBe("Hand back");
    expect(untitled!.querySelector(".browser-control-tab-quote")).toBeNull();
  });

  // A COPY IS WRITTEN AT ITS PRESS, of words still to come, and said once;
  // the next is heard as well, though its words are the same.
  //
  // Mutation: keep what the last copy said until the next is answered.
  test("Copy copies the page's selection, and says so", async () => {
    const at = await holding();
    at.press("Copy");
    await at.pass();
    expect(batches()).toEqual([[{ kind: "copy" }]]);
    expect(await Promise.all(clipboard)).toEqual(["the selection"]);
    expect(layer().textContent).toContain(COPY_WORDS.whole);
    expect(heard()).toBe(COPY_WORDS.whole);
    const first = within(layer()).getByRole("status").firstElementChild;
    at.press("Copy");
    await at.pass();
    expect(heard()).toBe(COPY_WORDS.whole);
    expect(within(layer()).getByRole("status").firstElementChild).not.toBe(first);

    // Over once the person acts on the page again.
    await at.send("x");
    expect(layer().textContent).not.toContain(COPY_WORDS.whole);
  });

  // A COPY THAT WAITED ON THE PERSON'S WORD is written by its own press, the
  // one a web browser took the write from: it plays after the word, and is
  // answered then.
  //
  // Mutation: answer a copy that waits on the word lost at the ask (`outbox.ts`).
  test("a copy that waited on the person's word is written as they let their typing through", async () => {
    const at = await holding();
    const first = deferred();
    engine.answer("input", first.promise);
    await at.send("a");
    at.write("hello");
    at.press("Send");
    at.press("Copy");
    engine.answer("input", refusedAt("text", "unknown_field", { field: "f1" }));
    first.give(applied()(engine.of("input")[0]!.body!));
    await at.pass();
    expect(clipboard).toHaveLength(1);
    expect(layer().textContent).not.toContain(COPY_WORDS.none);
    await answer(at, TYPING_ANSWERS.through);
    expect(batches().at(-1)).toEqual([
      { kind: "confirm_field", field: "f1" },
      { kind: "text", text: "hello", source: "typed" },
      { kind: "copy" },
    ]);
    expect(clipboard).toHaveLength(1);
    expect(await clipboard[0]).toBe("the selection");
    expect(layer().textContent).toContain(COPY_WORDS.whole);
  });

  // THE TEXT FIELD'S WORDS GO AS TEXT, and stay where they are not taken.
  //
  // Mutation: clear the field whether its words went or not, or name them in
  // an attribute.
  test("the text field sends its words, and keeps them while they cannot go", async () => {
    const at = await holding();
    const field = () => screen.getByRole<HTMLTextAreaElement>("textbox", { name: TEXT_LABEL });
    at.write("bonjour à tous");
    fireEvent.keyDown(field(), { key: "Enter" });
    await at.pass();
    expect(batches()).toEqual([[{ kind: "text", text: "bonjour à tous", source: "typed" }]]);
    expect(field().value).toBe("");
    expect(attributes().join(" ")).not.toContain("bonjour");

    engine.answer("renew", "hang");
    await at.send("hello", () => refusal(403, "unauthorized"));
    engine.forget();
    at.write("à plus tard");
    fireEvent.keyDown(field(), { key: "Enter" });
    await at.pass();
    expect(batches()).toEqual([]);
    expect(field().value).toBe("à plus tard");
    expect(attributes().join(" ")).not.toContain("plus tard");
  });
});

describe("a copy, a cut and a paste", () => {
  /** What the person has on their own clipboard, which a paste reads. */
  const PASTED = "from my clipboard";
  /** The keys a cut goes with where the person pressed none of the box's: Mod+X's. */
  const CUT_KEYS: BrowserInputEvent = {
    kind: "key",
    action: "press",
    code: "KeyX",
    modifiers: ["Control"],
  };
  const strips = () =>
    [...layer().querySelectorAll(".crewlet-refusal-strip")].map((el) => el.textContent);

  /** The web browser's own copy, cut or paste, of its menu or a key it was left, on the keys to the page. */
  function browserRuns(runs: "copy" | "cut" | "paste") {
    if (runs !== "paste") return void fireEvent[runs](sink());
    const clipboardData = { getData: (type: string) => (type === "text/plain" ? PASTED : "") };
    fireEvent.paste(sink(), { clipboardData });
  }

  /**
   * A key on the keys to the page as the person's web browser plays it: its
   * press, then, where nothing claimed it, the copy, cut or paste the browser
   * binds it to, and its let go.
   */
  function played(init: KeyboardEventInit, runs: "copy" | "cut" | "paste") {
    act(() => {
      if (fireEvent.keyDown(sink(), init)) browserRuns(runs);
      fireEvent.keyUp(sink(), init);
    });
  }

  // EVERY WAY A PERSON COPIES WRITES THEIR CLIPBOARD ONCE, through what the
  // copy's answer came to: copied, only its start where the box cut it, the
  // box's refusal of a copy of nothing, which writes nothing, or the words to
  // copy by hand where the web browser refused the write. A chord the capture
  // claims runs no copy of the browser's own; a key it leaves runs one.
  //
  // Mutation: hand the capture a copy of its own, or leave a chord it sends
  // unclaimed, and the clipboard is written twice or not at all; or draw a
  // copy of nothing as no refusal, say it as a copy that never went, or leave
  // it unheard.
  test.each<[string, (at: At) => void]>([
    ["the bar's Copy", (at) => at.press("Copy")],
    ["Control+C", () => played({ key: "c", code: "KeyC", ctrlKey: true }, "copy")],
    ["Control+Insert", () => played({ key: "Insert", code: "Insert", ctrlKey: true }, "copy")],
    ["the keyboard's Copy key", () => played({ key: "Copy", code: "Copy" }, "copy")],
    ["the web browser's menu", () => act(() => browserRuns("copy"))],
  ])("a copy by %s writes the clipboard once, as its answer says", async (_way, copy) => {
    const at = await holding();
    /** A copy, its batch answered so. */
    const made = async (answer: Answer) => {
      engine.answer("input", answer);
      keysToPage();
      copy(at);
      await at.pass(1_000);
    };
    await made(applied());
    expect(heard()).toBe(COPY_WORDS.whole);
    expect(strips()).toEqual([]);
    await made(applied("the selection", true));
    expect(heard()).toBe(COPY_WORDS.cut);
    expect(strips()).toEqual([]);
    await made(refusedAt("copy", "no_selection"));
    expect(heard()).toBe(REFUSED_WORDS.no_selection);
    expect(strips()).toEqual([REFUSED_WORDS.no_selection]);
    takes = false;
    await made(applied());
    expect(screen.getByRole<HTMLTextAreaElement>("textbox", { name: BY_HAND.label }).value).toBe(
      "the selection",
    );
    expect(heard()).toBe(BY_HAND.words);

    expect(batches()).toEqual(Array.from({ length: 4 }, () => [{ kind: "copy" }]));
    expect(await Promise.all(clipboard)).toEqual([
      "the selection",
      "the selection",
      "nothing",
      "the selection",
    ]);
  });

  // A CUT IS A COPY WITH ITS KEYS AFTER IT, in one batch, so the page reads the
  // cut the person made: written once, and said as a copy is. Of nothing, its
  // keys still go, next, as the person's own browser plays them at a caret,
  // and the box's refusal is said.
  //
  // Mutation: send a cut's keys alone or before its copy, or drop them after a
  // copy of nothing.
  test.each<[string, () => void, BrowserInputEvent]>([
    ["Control+X", () => played({ key: "x", code: "KeyX", ctrlKey: true }, "cut"), CUT_KEYS],
    [
      "Shift+Delete",
      () => played({ key: "Delete", code: "Delete", shiftKey: true }, "cut"),
      { kind: "key", action: "press", key: "Delete", modifiers: ["Shift"] },
    ],
    ["the keyboard's Cut key", () => played({ key: "Cut", code: "Cut" }, "cut"), CUT_KEYS],
    ["the web browser's menu", () => act(() => browserRuns("cut")), CUT_KEYS],
  ])("a cut by %s is a copy with its keys after it", async (_way, cut, keys) => {
    const at = await holding();
    keysToPage();
    cut();
    await at.pass(1_000);
    expect(heard()).toBe(COPY_WORDS.whole);

    engine.answer("input", refusedAt("copy", "no_selection"));
    cut();
    await at.pass(1_000);
    expect(heard()).toBe(REFUSED_WORDS.no_selection);
    expect(strips()).toEqual([REFUSED_WORDS.no_selection]);
    expect(batches()).toEqual([[{ kind: "copy" }, keys], [{ kind: "copy" }, keys], [keys]]);
    expect(await Promise.all(clipboard)).toEqual(["the selection", "nothing"]);
  });

  // A COPY OR A CUT OF NOTHING CLEARS A REFUSAL SAID BEFORE IT, as an act
  // applied does, so the box's refusal of it stands alone.
  //
  // Mutation: leave the refusal standing past a copy of nothing, or say a
  // copy of nothing as a refusal of the outbox's too.
  test.each<[string, () => void]>([
    ["copy", () => played({ key: "c", code: "KeyC", ctrlKey: true }, "copy")],
    ["cut", () => played({ key: "x", code: "KeyX", ctrlKey: true }, "cut")],
  ])("a %s of nothing clears a refusal said before it", async (_what, copy) => {
    const at = await holding();
    await at.send("a", refusedAt("text", "out_of_view"));
    expect(strips()).toEqual([REFUSED_WORDS.out_of_view]);
    engine.answer("input", refusedAt("copy", "no_selection"));
    keysToPage();
    copy();
    await at.pass(1_000);
    expect(strips()).toEqual([REFUSED_WORDS.no_selection]);
    expect(heard()).toBe(REFUSED_WORDS.no_selection);
  });

  // A PASTE GOES AS TEXT, the web browser's own, read from the person's
  // clipboard and never the box's: nothing is written, and what the last copy
  // said is over, as at any act on the page.
  //
  // Mutation: claim a paste's chord, and the person's words never come; or
  // let a paste leave what the last copy said.
  test.each<[string, () => void]>([
    ["Control+V", () => played({ key: "v", code: "KeyV", ctrlKey: true }, "paste")],
    ["Shift+Insert", () => played({ key: "Insert", code: "Insert", shiftKey: true }, "paste")],
    ["the web browser's menu", () => act(() => browserRuns("paste"))],
  ])("a paste by %s goes as text", async (_way, paste) => {
    const at = await holding();
    at.press("Copy");
    await at.pass(1_000);
    expect(heard()).toBe(COPY_WORDS.whole);
    keysToPage();
    paste();
    await at.pass(1_000);
    expect(batches()).toEqual([
      [{ kind: "copy" }],
      [{ kind: "text", text: PASTED, source: "paste" }],
    ]);
    expect(clipboard).toHaveLength(1);
    expect(layer().textContent).not.toContain(COPY_WORDS.whole);
  });
});

describe("the page while its picture is not live", () => {
  // ONLY THE ANSWERS TO WHAT THE PAGE ASKS GO while the picture is not live:
  // they need no picture, and a dialog can hold the frames up until it is
  // answered. The keys are let go and leave the page, and the panel's picture
  // takes the pointer no more; the bar, the tabs and the text field wait,
  // each saying why, as one line does; and Tab reaches nothing from a picture
  // not live.
  //
  // Mutation: capture while the picture is not live, keep the picture's props
  // on it, let go of nothing as the keys leave, hold the answers with the
  // rest, or say nothing of why the rest waits.
  test("only the answers go, and the rest say why they wait", async () => {
    const at = await holding();
    expect(at.acting()).not.toBeNull();
    keysToPage();
    fireEvent.keyDown(sink(), { key: "ArrowDown", code: "ArrowDown", shiftKey: true });
    await at.pass();
    engine.forget();
    at.show({ live: false });
    await at.pass();
    expect(at.acting()).toBeNull();
    expect(batches()).toEqual([[{ kind: "release" }]]);
    expect(screen.queryByLabelText(SINK_LABEL)).toBeNull();
    expect(layer().textContent).toContain(PAUSED_WORDS.blind);
    expect(heard()).toContain(PAUSED_WORDS.blind);
    at.page({ dialogs: [pageDialog("d1", "confirm", "Go on?")] });
    await at.pass();
    expect(heard()).toContain(DIALOG_TITLES.confirm);
    expect(heard()).not.toContain(ASK_HEARD);
    for (const name of ["Type into the page", "Back", "Copy", TEXT_SEND]) {
      expect(screen.getByRole("button", { name, description: PAUSED_WORDS.blind })).toBeTruthy();
    }
    const tabs = within(screen.getByRole("list", { name: TABS_LABEL })).getAllByRole("button");
    expect(tabs[1]!.getAttribute("aria-disabled")).toBe("true");

    engine.forget();
    at.write("hello");
    fireEvent.keyDown(textField(), { key: "Enter" });
    act(() => tabs[1]!.click());
    await answer(at, "OK");
    expect(batches()).toEqual([[{ kind: "dialog", dialog: "d1", action: "accept" }]]);
    expect(textField().value).toBe("hello");
  });
});

describe("the page while held", () => {
  // KEYS THE PICTURE LETS GO OF BY ITSELF, as it stops being live, land on the
  // controls and none of their presses: the keys still coming would press one.
  // There a key that types or moves does nothing, as it would scroll the
  // dashboard or go back a page; Tab moves on, a shortcut is the person's, and
  // once the keyboard has left the controls they take no key.
  //
  // Mutations: land them where a control that goes lands its focus, the row's
  // first press; leave such keys to the web browser; take Tab or a shortcut;
  // go on taking them once the keyboard has left.
  test("keys the picture lets go of by itself land on the controls, and do nothing there", async () => {
    const at = await holding();
    keysToPage();
    expect(focused()).toBe(sink());
    at.show({ live: false });
    await at.pass();
    expect(screen.queryByLabelText(SINK_LABEL)).toBeNull();
    expect(focused()).toBe(layer());
    /** Whether a key pressed on the controls is left to the web browser. */
    const left = (key: string, held: Record<string, boolean> = {}) =>
      fireEvent.keyDown(layer(), { key, ...held });
    const typed = [" ", "x", "Enter", "Backspace", "ArrowDown", "PageDown", "End", "Home"];
    expect(typed.map((key) => left(key))).toEqual(typed.map(() => false));
    expect([left("ArrowLeft", { altKey: true }), left("ArrowUp", { metaKey: true })]).toEqual([
      false,
      false,
    ]);
    expect([left("Tab"), left("f", { ctrlKey: true })]).toEqual([true, true]);
    act(() => button("Hand back").focus());
    act(() => layer().focus());
    expect(left(" ")).toBe(true);
  });

  // THE BAR FIRST, with how keys leave the page drawn under it for every
  // hand; then what the page asks, near the picture even on a phone; then the
  // text field and the tabs, which what comes by itself moves.
  //
  // Mutation: draw the ask below the text field, or how keys leave for a
  // screen reader alone.
  test("the bar, how keys leave, the ask, then the text field and the tabs", async () => {
    await holding({ dialogs: [pageDialog("d1", "confirm", "Go on?")] });
    const caption = within(layer()).getByText(KEYS_HELP);
    const order = [
      within(layer()).getByRole("group", { name: BAR_LABEL }),
      caption,
      asked()!,
      textField(),
      screen.getByRole("list", { name: TABS_LABEL }),
    ];
    for (const [i, el] of order.slice(1).entries()) {
      expect(order[i]!.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    }
    expect(caption.closest(".sr-only")).toBeNull();
    keysToPage();
    expect(
      screen.getByRole("textbox", { name: SINK_LABEL, description: `${KEYS_HELP} ${SINK_HELP}` }),
    ).toBe(sink());
  });

  // ESCAPE HELD LEAVES THE PAGE for the bar's way back in, as the caption says.
  //
  // Mutation: leave focus nowhere as the hold ends capture.
  test("Escape held leaves the page for the bar's way back in", async () => {
    const at = await holding();
    keysToPage();
    fireEvent.keyDown(sink(), { key: "Escape", code: "Escape" });
    await at.pass(2_000);
    expect(focused()).toBe(button("Type into the page"));
    expect(batches()).toEqual([]);
  });

  // WORDS LEFT TO COPY BY HAND ARE HEARD, as the field holding them is drawn.
  //
  // Mutation: say nothing of them.
  test("a write the web browser refuses is heard, and leaves the words to copy by hand", async () => {
    const at = await holding();
    takes = false;
    at.press("Copy");
    await at.pass();
    expect(heard()).toContain(BY_HAND.words);
    expect(screen.getByRole("textbox", { name: BY_HAND.label })).toBeTruthy();
  });

  // EVERY PART STAYS OUT OF THE PAGE OUTLINE AND UNDER THE ROW, and an ask is
  // never a dialog: one covers the page, which ends the stream.
  test("the page's parts stand under the row, and are no dialog", async () => {
    await holding({ dialogs: [pageDialog("d1", "confirm", "Go on?")] });
    const parts = [...layer().children].map((el) => el.className);
    expect(parts.indexOf("browser-control-page")).toBeGreaterThan(
      parts.indexOf("browser-control-row"),
    );
    expect(document.querySelectorAll("dialog, form, [role$=dialog], [aria-modal]")).toHaveLength(0);
    expect(JSON.stringify(buildPageView(document.body))).not.toContain("Go on?");
  });

  // NOTHING OF ONE HOLD OUTLIVES IT: what the page asked, a prompt's answer,
  // even where the next hold finds the same prompt open.
  //
  // Mutation: keep the page's parts from one hold to the next.
  test("a hold's end takes its parts with it", async () => {
    const at = await holding({ dialogs: [pageDialog("d1", "prompt", "Name?")] });
    const field = () => screen.getByRole<HTMLInputElement>("textbox", { name: PROMPT_LABEL });
    fireEvent.change(field(), { target: { value: "draft words" } });
    at.press("Let go");
    await at.pass();
    expect(layer().querySelector(".browser-control-page")).toBeNull();
    expect(layer().textContent).not.toContain("draft words");
    at.show({ view: { control: controlView("free") } });
    await at.pass();
    await take(at);
    at.page({ dialogs: [pageDialog("d1", "prompt", "Name?")] });
    await at.pass();
    expect(field().value).toBe("");
  });
});

describe("when the person did it", () => {
  const confirm = { dialogs: [pageDialog("d1", "confirm", "Go on?")] };
  /** How long a case holds Space down. */
  const HELD_MS = 300;
  /** Past SEEN_MS by more than any press here is made before it is read: each is taken. */
  const STOOD_MS = SEEN_MS + HELD_MS + BUSY_MS;

  // EVERY ANSWER, PRESS AND WORD GOES AT THE INSTANT ITS EVENT SAYS THE PERSON
  // MADE IT, as the capture's events do, so how fast it showed counts a busy
  // page's wait to read it: a click's, the key that pressed an answer (Space
  // as it was let go), Enter's in a prompt's field, the press the page's list
  // chose within, and the word letting typing through, what waited on it
  // measured from then.
  //
  // Mutations, each red: drop the instant in the panel's push or copy, an
  // answer's click or keys, the prompt's Enter, a choice, the bar, a tab, Send
  // or the word; or take Space's from its press rather than its let go.
  test.each<[string, Partial<BrowserView>, (at: At) => number | Promise<number>, unknown[]]>([
    [
      "a dialog's answer clicked",
      confirm,
      () => pointed(button("OK")),
      [{ kind: "dialog", dialog: "d1", action: "accept" }],
    ],
    [
      "a dialog's answer by Enter",
      confirm,
      () => {
        act(() => button("Cancel").focus());
        return late(button("Cancel"), (el) => createEvent.keyDown(el, { key: "Enter" }));
      },
      [{ kind: "dialog", dialog: "d1", action: "dismiss" }],
    ],
    [
      "a dialog's answer by Space",
      confirm,
      () => {
        act(() => button("OK").focus());
        late(button("OK"), (el) => createEvent.keyDown(el, { key: " " }), HELD_MS);
        return late(button("OK"), (el) => createEvent.keyUp(el, { key: " " }));
      },
      [{ kind: "dialog", dialog: "d1", action: "accept" }],
    ],
    [
      "a prompt's answer by Enter",
      { dialogs: [pageDialog("d1", "prompt", "Name?")] },
      () => {
        fireEvent.change(promptField(), { target: { value: "notes" } });
        return late(promptField(), (el) => createEvent.keyDown(el, { key: "Enter" }));
      },
      [
        { kind: "confirm_field", field: "d1" },
        { kind: "dialog", dialog: "d1", action: "accept", text: "notes" },
      ],
    ],
    [
      "a choice by the pointer",
      { select: pageSelect(5) },
      () => {
        const option = within(asked()!).getAllByRole("option")[1]!;
        return late(option, (el) => createEvent.mouseDown(el, { detail: 1 }));
      },
      [{ kind: "select", select: "s4", value: "v1" }],
    ],
    [
      "a choice by Enter",
      { select: pageSelect(5) },
      () => {
        const list = screen.getByRole("listbox", { name: SELECT_LIST });
        return late(list, (el) => createEvent.keyDown(el, { key: "Enter" }));
      },
      [{ kind: "select", select: "s4", value: "v2" }],
    ],
    ["Back", {}, () => pointed(button("Back")), [{ kind: "nav", action: "back" }]],
    ["Copy", {}, () => pointed(button("Copy")), [{ kind: "copy" }]],
    ["a tab", {}, () => pointed(tabs()[1]!), [{ kind: "tab", tab: "t2" }]],
    [
      "Send",
      {},
      (at) => {
        at.write("hello");
        return pointed(button(TEXT_SEND));
      },
      [{ kind: "text", text: "hello", source: "typed" }],
    ],
    [
      "the word letting typing through",
      {},
      async (at) => {
        await at.send("hello", refusedAt("text", "unknown_field", { field: "f1" }));
        paint();
        await at.pass(STOOD_MS);
        return pointed(button(TYPING_ANSWERS.through));
      },
      [
        { kind: "confirm_field", field: "f1" },
        { kind: "text", text: "hello", source: "typed" },
      ],
    ],
  ])("%s goes at the instant of its press", async (_what, view, pressed, events) => {
    const at = await holding(view);
    paint();
    await at.pass(STOOD_MS);
    const instant = await pressed(at);
    await at.pass();
    expect(at.newest()).toEqual({ events, from: instant });
  });

  /** The panel's newest frame, of every case's boot: a 1280 by 800 viewport, drawn at half size. */
  const PICTURE: BrowserPicture = {
    url: "data:,",
    meta: {
      v: 1,
      boot: "0123456789abcdef",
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
    },
  };

  // THE CAPTURE'S EVENTS GO THROUGH THE PANEL AT THEIR INSTANTS: a key's, a
  // copy's chord's, and a button let go off the page's, its release going
  // with the let go; the hands leaving give none, being nothing the person did
  // on the page (`capture.ts`).
  //
  // Mutations, each red: drop the instant in the panel's push, copy or
  // release, or give the hands leaving one.
  test("the capture's events reach the outbox at their instants, a let go off the page's too", async () => {
    const at = await holding({}, { frame: PICTURE });
    const picture = document.querySelector<HTMLElement>(".browser-frame img")!;
    vi.spyOn(picture, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 640, 400));
    await at.pass(SEEN_MS);
    keysToPage();
    const tab = late(sink(), (el) => createEvent.keyDown(el, { key: "Tab", code: "Tab" }));
    await at.pass();
    expect(at.newest()).toEqual({
      events: [{ kind: "key", action: "press", key: "Tab" }],
      from: tab,
    });
    const copied = late(sink(), (el) =>
      createEvent.keyDown(el, { key: "c", code: "KeyC", ctrlKey: true }),
    );
    await at.pass();
    expect(at.newest()).toEqual({ events: [{ kind: "copy" }], from: copied });

    const point = { clientX: 100, clientY: 50, button: 0 };
    fireEvent.mouseDown(picture, { ...point, detail: 1 });
    await at.pass(1_000);
    const letGo = late(picture, (el) => createEvent.mouseUp(el, { ...point, clientX: 700 }));
    await at.pass();
    expect(at.newest()).toEqual({ events: [{ kind: "release" }], from: letGo });
    fireEvent.mouseDown(picture, { ...point, detail: 1 });
    await at.pass(1_000);
    act(() => sink().blur());
    await at.pass();
    expect(at.newest()).toEqual({ events: [{ kind: "release" }], from: undefined });
  });
});
