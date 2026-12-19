/**
 * A copy of a held browser's selection: what reaches the person's clipboard,
 * what is said of it, and what a web browser that refuses the write leaves on
 * the page. The real store and outbox over a faked engine, on a faked clock,
 * and a clipboard that keeps what it is given as a web browser's does.
 */

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { BROWSER_TEXT_MAX_CHARS } from "~/contract/browser.ts";
import { sessionRestored } from "~/protocol/signin.ts";
import { applied, controlEngine, controlView, deferred, refusedAt } from "~/test/browserControl.ts";
import { ByHand, useCopying } from "./Copying.tsx";
import { outboxOf, type Outbox } from "./outbox.ts";
import { BY_HAND, COPY_WORDS } from "./pageWords.ts";
import { controlOf } from "./store.ts";
import { nextLaunch } from "./testkit.tsx";

const TURN = "0190a5c1-0000-7000-8000-00000000c0de";
const BOOT = "0123456789abcdef";
/** The page's words, which no sentence of the panel's may hold. */
const SECRET = "invoice 4471, due friday";

const engine = controlEngine();
/** What the clipboard was given, each its words once they came, or that it was given none. */
let clipboard: Promise<string | "nothing">[];
/** Whether the web browser takes the write. */
let takes: boolean;

class Item {
  static supports = (type: string) => type === "text/plain";
  constructor(readonly parts: Record<string, Promise<Blob>>) {}
}

beforeEach(() => {
  vi.useFakeTimers({
    toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "performance", "Date"],
  });
  clipboard = [];
  takes = true;
  engine.forget();
  engine.settle();
  vi.stubGlobal("fetch", vi.fn(engine.fetch));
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
  Reflect.deleteProperty(navigator, "clipboard");
  sessionRestored();
});

const pass = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms));

/** A held browser's copies as its panel draws them, with the press that asks for one and an act on the page. */
function Copies({ outbox }: { outbox: Outbox }) {
  const { onCopy, wentOn, said, unwritten, onCopied, onDone } = useCopying(outbox);
  return (
    <>
      <button type="button" onClick={(e) => onCopy(outbox.copy([], e.timeStamp))}>
        Copy
      </button>
      <button type="button" onClick={(e) => outbox.confirmAsk(outbox.state().ask!, e.timeStamp)}>
        Let it in
      </button>
      <button type="button" onClick={wentOn}>
        Act
      </button>
      <p data-testid="said" data-refused={said?.refused}>
        {said?.words}
      </p>
      {unwritten && <ByHand unwritten={unwritten} onCopied={onCopied} onDone={onDone} />}
    </>
  );
}

/** A browser taken, held and in view, and its copies drawn. */
async function mounted() {
  const store = controlOf(TURN, nextLaunch());
  store.ask();
  store.confirm();
  await pass();
  act(() => store.viewed(controlView("held", { holder: "jane" }), BOOT));
  const outbox = outboxOf(store);
  const { container } = render(<Copies outbox={outbox} />);
  return { store, outbox, container };
}

/** Presses the button so named, as a pointer or a key does. */
function press(name: string) {
  const button = screen.getByRole("button", { name });
  act(() => {
    button.focus();
    button.click();
  });
}
const said = () => screen.getByTestId("said").textContent;
/** Whether what is said is the box's refusal, drawn as one. */
const refused = () => screen.getByTestId("said").dataset.refused === "true";
const field = () => screen.queryByRole<HTMLTextAreaElement>("textbox", { name: BY_HAND.label });
/** What the person has selected of a field's words. */
const selected = (el: HTMLTextAreaElement) =>
  el.value.slice(el.selectionStart ?? 0, el.selectionEnd ?? 0);
/** Whether any word of the page's is on the panel but in the field that shows it. */
const leaks = (container: HTMLElement) => {
  const copy = container.cloneNode(true) as HTMLElement;
  for (const el of copy.querySelectorAll("textarea")) el.textContent = "";
  return copy.outerHTML.includes(SECRET);
};

// A WEB BROWSER TAKES A CLIPBOARD WRITE FROM A PRESS ALONE, and the page's
// words are a round trip behind it, so the write is made at the press, of
// words still to come.
//
// Mutation: write once the words are here, and the press writes nothing.
test("a copy is written at its press, and said once its words are in it", async () => {
  const { container } = await mounted();
  const answer = deferred();
  engine.answer("input", answer.promise);
  press("Copy");
  expect(clipboard).toHaveLength(1);
  expect(said()).toBe("");
  const asked = engine.of("input")[0]!;
  expect(engine.batches()).toEqual([[{ kind: "copy" }]]);
  answer.give(applied(SECRET)(asked.body!));
  await pass();
  expect(await clipboard[0]).toBe(SECRET);
  expect(said()).toBe(COPY_WORDS.whole);
  expect(field()).toBeNull();
  expect(leaks(container)).toBe(false);

  // It is said until the person acts on the page again.
  press("Act");
  expect(said()).toBe("");
});

// Mutation: say a copy the box cut is copied, and the person loses its end.
test("a copy the box cut says that only its start was copied", async () => {
  await mounted();
  engine.answer("input", applied(SECRET, true));
  press("Copy");
  await pass();
  expect(await clipboard[0]).toBe(SECRET);
  expect(said()).toBe(COPY_WORDS.cut);
  expect(COPY_WORDS.cut).toContain(BROWSER_TEXT_MAX_CHARS.toLocaleString());
});

// A COPY OF NOTHING WRITES NOTHING, so what the person had on their clipboard
// stays, and is said as the box's refusal, drawn as one: the outbox gives no
// notice of it, leaving that to the copy's answer.
//
// Mutation: write the empty string for it, and the clipboard is emptied; say
// it as a copy that never went, which another try would not mend; or draw it
// as no refusal.
test("a copy of nothing writes nothing, and says the box's refusal", async () => {
  const { outbox } = await mounted();
  engine.answer("input", refusedAt("copy", "no_selection"));
  press("Copy");
  await pass();
  expect(await clipboard[0]).toBe("nothing");
  expect(outbox.state().notice).toBeNull();
  expect(said()).toBe(COPY_WORDS.unselected);
  expect(refused()).toBe(true);

  // Over once the person acts on the page again.
  press("Act");
  expect(said()).toBe("");
});

// ONE THAT CAME TO NOTHING OTHERWISE WRITES NOTHING, and is said once: by the
// outbox's notice where it says why, here where nothing does.
//
// Mutation: say it here whatever the outbox says, and it is said twice; or
// never, and a copy that was never sent says nothing at all.
test("a copy that came to nothing otherwise writes nothing, and says so once", async () => {
  const { store, outbox } = await mounted();
  engine.answer("input", refusedAt("copy", "sensitive_field"));
  press("Copy");
  await pass();
  expect(await clipboard[0]).toBe("nothing");
  expect(outbox.state().notice).toMatchObject({ kind: "refused", reason: "sensitive_field" });
  expect(said()).toBe("");

  // Input waits on the hold being checked, so this one is not sent.
  engine.answer("renew", "hang");
  act(() => store.recheck());
  press("Copy");
  await pass();
  expect(engine.of("input")).toHaveLength(1);
  expect(await clipboard[1]).toBe("nothing");
  expect(said()).toBe(COPY_WORDS.none);
  expect(field()).toBeNull();
});

// AN ASK FROM BEFORE THE PRESS SAYS NOTHING OF A COPY: only one the copy
// waits on does, so one that came to nothing while another waits is said here.
//
// Mutation: take any ask for the reason a copy came to nothing.
test("an ask from before the press does not say why a copy came to nothing", async () => {
  const { store, outbox } = await mounted();
  engine.answer("input", refusedAt("text", "unknown_field", { field: "f3" }));
  act(() => {
    outbox.push([{ kind: "text", text: "a", source: "typed" }]);
  });
  await pass();
  expect(outbox.state().ask).toMatchObject({ id: "f3" });
  engine.answer("renew", "hang");
  act(() => store.recheck());
  press("Copy");
  await pass();
  expect(await clipboard[0]).toBe("nothing");
  expect(said()).toBe(COPY_WORDS.none);
});

// ONE WAITING ON THE PERSON'S WORD is neither copied nor lost: the outbox
// answers it as it plays after the word, however many asks stand between, so
// the write its own press made takes its words.
//
// Mutation: answer a copy that waits on the word lost at the ask (`outbox.ts`),
// and its press writes nothing; or say it came to nothing while it waits.
test("a copy that waits on the person's word is written by its own press as it plays", async () => {
  const { outbox } = await mounted();
  engine.answer("input", refusedAt("text", "unknown_field", { field: "f3" }));
  act(() => {
    outbox.push([{ kind: "text", text: "a", source: "typed" }]);
  });
  press("Copy");
  await pass();
  expect(outbox.state().ask).toMatchObject({ what: "field", id: "f3" });
  expect(said()).toBe("");
  engine.answer("input", refusedAt("text", "unknown_field", { field: "f4" }));
  act(() => void outbox.confirmAsk(outbox.state().ask!));
  await pass();
  expect(outbox.state().ask).toMatchObject({ id: "f4" });
  expect(said()).toBe("");

  engine.answer("input", applied(SECRET));
  press("Let it in");
  await pass();
  expect(engine.batches().at(-1)).toEqual([
    { kind: "confirm_field", field: "f4" },
    { kind: "text", text: "a", source: "typed" },
    { kind: "copy" },
  ]);
  expect(clipboard).toHaveLength(1);
  expect(await clipboard[0]).toBe(SECRET);
  expect(said()).toBe(COPY_WORDS.whole);
});

// A WRITE THE WEB BROWSER REFUSES LEAVES THE WORDS TO COPY BY HAND: selected,
// in a field that takes no change, and in nothing else of the panel's. Copied
// whole they go at once, written by the field itself, which is gone before the
// web browser would read its selection; a part of them is the web browser's
// own to copy.
//
// Mutation: leave the words after they are copied; let the web browser read a
// field already gone, and it copies nothing; or say them in the sentence.
test("a write the web browser refuses leaves the words selected, and they go once copied", async () => {
  const { container } = await mounted();
  takes = false;
  engine.answer("input", applied(SECRET));
  press("Copy");
  await pass();
  expect(said()).toBe("");
  const at = field()!;
  expect(at.value).toBe(SECRET);
  expect(at.readOnly).toBe(true);
  expect(document.activeElement).toBe(at);
  expect(selected(at)).toBe(SECRET);
  expect(leaks(container)).toBe(false);

  const setData = vi.fn<(type: string, text: string) => void>();
  at.setSelectionRange(0, 7);
  expect(fireEvent.copy(at, { clipboardData: { setData } })).toBe(true);
  expect(setData).not.toHaveBeenCalled();
  expect(field()).toBe(at);

  at.select();
  expect(fireEvent.copy(at, { clipboardData: { setData } })).toBe(false);
  expect(setData).toHaveBeenCalledWith("text/plain", SECRET);
  expect(field()).toBeNull();
  expect(said()).toBe(COPY_WORDS.whole);
});

// COPIED BY HAND, A COPY THE BOX CUT SAYS SO still.
//
// Mutation: say a cut copy copied by hand is whole.
test("a copy the box cut, copied by hand, says that only its start was copied", async () => {
  await mounted();
  takes = false;
  engine.answer("input", applied(SECRET, true));
  press("Copy");
  await pass();
  const at = field()!;
  at.select();
  expect(fireEvent.copy(at, { clipboardData: { setData: () => {} } })).toBe(false);
  expect(said()).toBe(COPY_WORDS.cut);
});

// Mutation: keep the last copy's words beside the next, or past Done.
test("the words left to copy by hand go with Done and with the next copy", async () => {
  await mounted();
  takes = false;
  engine.answer("input", applied(SECRET, true));
  press("Copy");
  await pass();
  expect(screen.getByText(BY_HAND.cut, { exact: false })).toBeTruthy();
  press(BY_HAND.done);
  expect(field()).toBeNull();
  expect(said()).toBe("");

  press("Copy");
  await pass();
  expect(field()).not.toBeNull();
  engine.answer("input", "hang");
  press("Copy");
  expect(field()).toBeNull();
});

// FOCUS MOVES UNDER THE PERSON'S OWN HAND: one who has gone on since their
// press keeps their place, the next key they type still the page's, and the
// words wait in the field for them.
//
// Mutation: focus the field whatever they did since.
test("a person who went on since their press keeps their place", async () => {
  await mounted();
  takes = false;
  const answer = deferred();
  engine.answer("input", answer.promise);
  press("Copy");
  const at = document.activeElement;
  act(() => fireEvent.click(screen.getByRole("button", { name: "Act" })));
  answer.give(applied(SECRET)(engine.of("input")[0]!.body!));
  await pass();
  expect(field()?.value).toBe(SECRET);
  expect(document.activeElement).toBe(at);
  act(() => field()!.focus());
  expect(selected(field()!)).toBe(SECRET);
});

// Mutation: focus the field wherever focus went since the press.
test("a person whose focus moved since their press keeps it", async () => {
  await mounted();
  takes = false;
  const answer = deferred();
  engine.answer("input", answer.promise);
  press("Copy");
  const went = screen.getByRole("button", { name: "Act" });
  act(() => went.focus());
  answer.give(applied(SECRET)(engine.of("input")[0]!.body!));
  await pass();
  expect(field()?.value).toBe(SECRET);
  expect(document.activeElement).toBe(went);
});

// Mutation: say each copy as it is answered, and an old one's fate is told of
// the copy under way.
test("the newest copy alone speaks", async () => {
  await mounted();
  takes = false;
  const first = deferred();
  engine.answer("input", first.promise);
  press("Copy");
  press("Copy");
  first.give(applied(SECRET)(engine.of("input")[0]!.body!));
  engine.answer("input", "hang");
  await pass();
  expect(clipboard).toHaveLength(2);
  expect(said()).toBe("");
  expect(field()).toBeNull();
});
