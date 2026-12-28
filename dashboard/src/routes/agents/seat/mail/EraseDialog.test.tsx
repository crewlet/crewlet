/**
 * Erasing an agent's emails: an administrator is told what goes before anything does, and what
 * an erase doesn't reach after it.
 */

import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { buildPageView } from "~/app/assistant/view.ts";
import { fmtDate, fromWall } from "~/lib/format.ts";
import { settled } from "~/test/settle.ts";
import { engineAnswer, stubEngine, type EngineCall } from "~/test/settingsScreen.tsx";
import { CHECK, email, ERASED, id, LIST, NOON, page } from "./fixtures.ts";
import { goesWords } from "./EraseDialog.tsx";
import { atNoon, mailAnswers, mountMaya } from "./rig.tsx";

beforeEach(() => {
  atNoon(NOON);
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  location.hash = "#/";
});

/** The engine's part: a look answers `check`, and an erase `erase`. */
function engine(
  check: unknown = CHECK,
  erase: () => Response = () => engineAnswer(ERASED, 200),
): EngineCall[] {
  return stubEngine((call) =>
    call.path.includes("dry_run=true") ? engineAnswer(check, 200) : erase(),
  );
}

async function opened() {
  const mail = mailAnswers(LIST);
  mountMaya(mail.answers);
  await settled(() => mail.asked.length);
  return mail;
}
const press = (name: string) => fireEvent.click(screen.getByRole("button", { name }));
const dialog = () => screen.findByRole("alertdialog");

/** The dialog of Tom's conversation, once it says what goes. */
async function counted() {
  fireEvent.click(screen.getByRole("button", { name: /Re: Invoice 2231/ }));
  fireEvent.click(await screen.findByRole("button", { name: "Erase" }));
  await screen.findByRole("button", { name: "Erase 3 emails" });
}

test("one conversation: what goes, the number that was confirmed, and what stays", async () => {
  const calls = engine();
  const mail = await opened();
  fireEvent.click(screen.getByRole("button", { name: /Re: Invoice 2231/ }));
  fireEvent.click(await screen.findByRole("button", { name: "Erase" }));
  const asks = await dialog();
  expect(await within(asks).findByText(/^3 emails of this conversation go for good/)).toBeTruthy();
  // NOTHING WENT BY LOOKING. Mutation: send the erase at once.
  expect(calls.map((c) => c.path)).toEqual(["/email/erase?dry_run=true"]);

  const before = mail.of("email_messages").length;
  press("Erase 3 emails");
  expect(await within(asks).findByText("3 emails are erased.")).toBeTruthy();
  expect(calls.at(-1)).toMatchObject({
    method: "POST",
    path: "/email/erase?confirm=3",
    body: { thread: id(1) },
  });
  // WHAT STAYS IS THE ENGINE'S TO SAY, each sentence as it comes.
  expect(
    within(asks)
      .getAllByRole("listitem")
      .map((li) => li.textContent),
  ).toEqual(ERASED.stays);
  // The list is asked again, and what was open is shut.
  await waitFor(() => expect(mail.of("email_messages").length).toBeGreaterThan(before));
  expect(location.hash).not.toContain("email=");
  fireEvent.click(within(asks).getAllByRole("button", { name: "Close" }).at(-1)!);
  expect(screen.queryByRole("alertdialog")).toBeNull();
});

// A REFUSED EMAIL BELONGS TO NO CONVERSATION, so it is erased by its own id.
// Mutation: send its id as `thread`, and nothing is found to erase.
test("a refused email is erased by itself", async () => {
  const calls = engine({ ...CHECK, emails: 1, newest: CHECK.oldest });
  await opened();
  fireEvent.click(screen.getByRole("button", { name: /Only today/ }));
  fireEvent.click(await screen.findByRole("button", { name: "Erase" }));
  expect(await screen.findByText(/^1 email goes for good, with its text and files/)).toBeTruthy();
  expect(screen.getByText("Erase this email for good?")).toBeTruthy();
  expect(calls[0]!.body).toEqual({ id: id(21) });
});

test("an address goes in the body and in no URL, and half of one isn't asked for", async () => {
  const calls = engine({ ...CHECK, agents: ["jane", "maya"] });
  await opened();
  press("Erase emails");
  const asks = await dialog();
  const look = () => within(asks).getByRole<HTMLButtonElement>("button", { name: "See what goes" });
  const field = within(asks).getByRole("textbox", { name: "Address" });
  fireEvent.change(field, { target: { value: "tom@customer" } });
  expect(look().disabled).toBe(true);
  fireEvent.change(field, { target: { value: " tom@customer.example " } });
  fireEvent.click(look());
  const said = await within(asks).findByText(/^3 emails to and from tom@customer\.example go/);
  // OF EVERY AGENT, which is said before anything goes.
  expect(said.textContent).toContain(`of Jane Doe and Maya, on ${fmtDate(CHECK.oldest)}.`);
  expect(calls[0]!.body).toEqual({ address: "tom@customer.example" });
  expect(calls.map((c) => c.path).join() + location.hash).not.toContain("customer");
  // And a slip in it can be mended.
  press("Back to what to erase");
  expect(within(asks).getByRole<HTMLInputElement>("textbox", { name: "Address" }).value).toBe(
    " tom@customer.example ",
  );
});

test("a day means its start where the reader is", async () => {
  const calls = engine();
  await opened();
  press("Erase emails");
  const asks = await dialog();
  fireEvent.click(within(asks).getByRole("radio", { name: "Before a day" }));
  fireEvent.change(within(asks).getByLabelText("Everything before"), {
    target: { value: "2026-12-01" },
  });
  press("See what goes");
  const start = new Date(fromWall("2026-12-01T00:00")!).toISOString();
  expect(
    await within(asks).findByText((text) =>
      text.startsWith(`3 emails from before ${fmtDate(start)} go`),
    ),
  ).toBeTruthy();
  expect(calls[0]!.body).toEqual({ older_than: start });
});

// A NUMBER THAT IS NO LONGER TRUE CONFIRMS NOTHING: the reader looks again and is asked again.
// Mutation: keep the last count, and the next press confirms what nobody has read.
test("where an email came in between nothing goes, and the reader looks again", async () => {
  const calls = engine(CHECK, () =>
    engineAnswer(
      { error: "invalid", detail: "now 4 emails would go, and `?confirm=` says …" },
      422,
    ),
  );
  await opened();
  await counted();
  press("Erase 3 emails");
  const alert = await screen.findByText(/An email came or went since you were asked/);
  expect(alert.textContent).not.toContain("confirm");
  // And what was open stays open: a refusal of the engine's took nothing.
  expect(location.hash).toContain(`email=${id(1)}`);
  expect(screen.queryByRole("button", { name: "Erase 3 emails" })).toBeNull();
  press("Look again");
  expect(await screen.findByRole("button", { name: "Erase 3 emails" })).toBeTruthy();
  expect(calls.map((c) => c.path.split("?")[1])).toEqual([
    "dry_run=true",
    "confirm=3",
    "dry_run=true",
  ]);
});

// SOME MAY HAVE GONE where the erase broke off half-way or no answer came, and whose they were nobody
// can say. So nothing that was read before stays: the open conversation is shut, and the pages that
// were loaded are asked for anew. Mutation: tell the tab only of an erase that went through.
test.each([
  [
    "it broke off half-way",
    () =>
      engineAnswer(
        { error: "unavailable", detail: "2 of them are erased: ask again", erased: 2 },
        503,
      ),
    /2 of them are erased/,
  ],
  [
    "no answer came",
    () => {
      throw new TypeError("the connection is gone");
    },
    /./,
  ],
] as const)("after an erase of which %s nothing stays that may be gone", async (_, erase, says) => {
  engine(CHECK, erase);
  let gone = false;
  const old = email({ id: id(90), thread: id(90), subject: "An old one" });
  const mail = mailAnswers([], {
    email_messages: (asked: { before?: string }) =>
      gone ? page([]) : asked.before ? page([old]) : page(LIST, { more: true, next: "older" }),
  });
  mountMaya(mail.answers);
  await settled(() => mail.asked.length);
  press("Load older emails");
  expect(await screen.findByRole("button", { name: /An old one/ })).toBeTruthy();
  await counted();
  gone = true;
  press("Erase 3 emails");
  expect((await within(await dialog()).findByRole("alert")).textContent).toMatch(says);
  await settled(() => mail.asked.length);
  expect(location.hash).not.toContain("email=");
  expect(document.querySelectorAll(".thread-entry")).toHaveLength(0);
  expect(document.body.textContent).not.toMatch(/Invoice 2231|An old one/);
});

// THE ENGINE ERASES FOR HALF A MINUTE where there is much, which is as long as the page waits for
// any other write. And the dialog stays until it is over, or nobody reads what is left.
// Mutation: send it with the usual deadline, or let the dialog be closed meanwhile.
test("an erase of half a minute is waited for, and the dialog can't be left", async () => {
  vi.useFakeTimers({ now: NOON, toFake: ["Date", "setTimeout", "clearTimeout"] });
  vi.stubGlobal("fetch", (url: string, { signal }: RequestInit) =>
    url.includes("dry_run")
      ? Promise.resolve(engineAnswer(CHECK, 200))
      : new Promise((_, reject) => {
          signal!.addEventListener("abort", () => reject(signal!.reason as Error));
        }),
  );
  const mail = await opened();
  press("Erase emails");
  fireEvent.change(screen.getByRole("textbox", { name: "Address" }), {
    target: { value: "tom@customer.example" },
  });
  press("See what goes");
  await settled(() => mail.asked.length);
  press("Erase 3 emails");
  await act(async () => void vi.advanceTimersByTime(59_999));
  const asks = screen.getByRole("alertdialog");
  expect(within(asks).queryByRole("alert")).toBeNull();
  fireEvent.keyDown(asks, { key: "Escape" });
  expect(screen.queryByRole("alertdialog")).toBe(asks);
  await act(async () => void vi.advanceTimersByTime(1));
  expect(within(asks).getByRole("alert").textContent).toContain("did not answer");
  fireEvent.keyDown(asks, { key: "Escape" });
  expect(screen.queryByRole("alertdialog")).toBeNull();
});

test("what one erase had no time for is offered again", async () => {
  engine({ ...CHECK, emails: 10_000, more: true }, () =>
    engineAnswer({ ...ERASED, erased: 7000, more: true }, 200),
  );
  await opened();
  fireEvent.click(screen.getByRole("button", { name: /Re: Invoice 2231/ }));
  fireEvent.click(await screen.findByRole("button", { name: "Erase" }));
  expect(await screen.findByText(/^More than 10,000 emails of this conversation/)).toBeTruthy();
  press("Erase all of them");
  expect(await screen.findByText(/^7,000 emails are erased\. The time for one erase/)).toBeTruthy();
  press("See the rest");
  expect(await screen.findByRole("button", { name: "Erase all of them" })).toBeTruthy();
});

test("where nothing is there nothing is offered", async () => {
  engine({ emails: 0, more: false, unanswered: 0, agents: [] });
  await opened();
  fireEvent.click(screen.getByRole("button", { name: /Re: Invoice 2231/ }));
  fireEvent.click(await screen.findByRole("button", { name: "Erase" }));
  expect(await screen.findByText(/^There is no email of this conversation/)).toBeTruthy();
  expect(
    within(await dialog())
      .getAllByRole("button")
      .map((b) => b.textContent),
  ).not.toContain("Erase 0 emails");
});

// THE DIALOG STANDS OUTSIDE THE TAB on the page, so the tab's mark doesn't hold it.
// Mutation: drop the mark from the dialog, and the assistant is told the address.
test("the assistant is told nothing of the dialog", async () => {
  engine();
  await opened();
  press("Erase emails");
  const asks = await dialog();
  fireEvent.change(within(asks).getByRole("textbox", { name: "Address" }), {
    target: { value: "tom@customer.example" },
  });
  press("See what goes");
  await within(asks).findByText(/tom@customer\.example/);
  const view = JSON.stringify(buildPageView(document.body));
  for (const theirs of ["customer.example", "Erase", "3 emails"]) {
    expect(view, theirs).not.toContain(theirs);
  }
});

test("what goes is said for one email as for many", () => {
  const maya = () => "Maya";
  const one = { ...CHECK, emails: 1, newest: CHECK.oldest };
  expect(goesWords({ id: id(1) }, one, maya)).toMatch(
    /^1 email goes for good, with its text and files: of Maya, on .*\. Nothing brings it back\.$/,
  );
  // SOMEBODY MAY STILL WAIT, and nothing tells them that no answer comes. Mutation: leave it out.
  const waits = "and gets none, and no word that there is none. Nothing brings";
  expect(goesWords({ id: id(1) }, { ...one, unanswered: 1 }, maya)).toContain(
    `. Somebody still waits for an answer to it, ${waits} it back.`,
  );
  expect(goesWords({ thread: id(1) }, { ...CHECK, unanswered: 2 }, maya)).toContain(
    `. Somebody still waits for an answer to 2 of them, ${waits} them back.`,
  );
  const long = { ...CHECK, oldest: "2026-11-02T10:00:00Z" };
  expect(goesWords({ address: "a@b.example" }, long, maya)).toContain(
    `3 emails to and from a@b.example go for good, with their text and files: ` +
      `of Maya, from ${fmtDate(long.oldest)} to ${fmtDate(long.newest)}. Nothing brings them back.`,
  );
});
