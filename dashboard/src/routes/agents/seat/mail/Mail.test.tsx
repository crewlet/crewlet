/**
 * An agent's Mail tab on its page: who is shown it, what its list and one conversation say, and
 * what never leaves the screen. The answers are written by hand in the engine's shape.
 */

import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { buildPageView } from "~/app/assistant/view.ts";
import { fmtAt } from "~/lib/format.ts";
import { QueryError } from "~/protocol/index.ts";
import { settled } from "~/test/settle.ts";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import {
  email,
  id,
  LIST,
  MAYA,
  NOBODY_ASKED,
  NOON,
  page,
  refused,
  sent,
  TOM_WROTE,
  whole,
} from "./fixtures.ts";
import { MAIL_PAGE } from "./Mail.tsx";
import { atNoon, MAIL_AT, mailAnswers, mountMaya, reader } from "./rig.tsx";

/** Told once for a conversation, and only where something came in. */
const REMARKS = "What stands in ⟦ ⟧ is a remark of Crewlet's.";

beforeEach(() => {
  atNoon(NOON);
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  location.hash = "#/";
});

const tabs = () => screen.getAllByRole("tab").map((t) => t.textContent);
const entries = () =>
  [...document.querySelectorAll<HTMLElement>(".thread-entry")].map((row) => row.textContent ?? "");
/** The open conversation's emails, the first on the page first. */
const emails = () => [...document.querySelectorAll<HTMLElement>(".mail-email")];

/** Maya's Mail tab once its list is drawn, and what the page asked. */
async function opened(
  rows: Parameters<typeof mailAnswers>[0],
  {
    over = {},
    ...options
  }: { over?: Record<string, unknown> } & Parameters<typeof mountMaya>[1] = {},
) {
  const mail = mailAnswers(rows, over);
  mountMaya(mail.answers, options);
  await settled(() => mail.asked.length);
  return mail;
}

/** One conversation, opened by a press on its row. */
async function choose(name: RegExp) {
  fireEvent.click(await screen.findByRole("button", { name }));
}

describe("who is shown the tab", () => {
  test("an administrator and whoever leads the agent, with its address to copy", async () => {
    for (const viewer of [ADMIN_VIEWER, reader("jane")]) {
      await opened(LIST, { viewer });
      expect(tabs()).toContain("Mail");
      expect(screen.getByText(MAYA)).toBeTruthy();
      expect(screen.getByRole("button", { name: /^Copy/ })).toBeTruthy();
      cleanup();
    }
  });

  // NOBODY ELSE SEES THAT IT EXISTS: not a tab with a lock on it, and no question the engine would
  // refuse. Mutation: draw the tab for everybody, as Activity is.
  test("a colleague who doesn't lead the agent finds no tab, whatever the address says", async () => {
    const mail = await opened(LIST, { viewer: reader("bo") });
    expect(tabs()).not.toContain("Mail");
    expect(screen.getByRole("tab", { name: "Overview", selected: true })).toBeTruthy();
    expect(mail.asked).toEqual([]);
    expect(document.body.textContent).not.toContain("example.com");
  });

  // OFF MEANS OFF, but what was kept stays readable, by an administrator alone.
  test("while email is off only an administrator finds what is kept", async () => {
    const lead = await opened(LIST, { viewer: reader("jane"), domain: "" });
    expect(tabs()).not.toContain("Mail");
    expect(lead.asked).toEqual([]);
    cleanup();

    const nothing = await opened([], { domain: "" });
    expect(tabs()).not.toContain("Mail");
    expect(nothing.asked.map((a) => a.params)).toEqual([{ agent: "maya", limit: 1 }]);
    cleanup();

    await opened(LIST, { domain: "" });
    expect(tabs()).toContain("Mail");
    expect(screen.getByText(/Email is off, so Maya has no address/)).toBeTruthy();
    expect(screen.queryByText(MAYA)).toBeNull();
    expect(entries()).toHaveLength(6);
    expect(screen.getByRole("button", { name: "Erase emails" })).toBeTruthy();
  });

  test("a refusal of the engine's is said, and no list is drawn", async () => {
    await opened([], {
      over: {
        email_messages: () =>
          Promise.reject(new QueryError("unauthorized", { reason: "no_grant", grants: ["admin"] })),
      },
    });
    expect(await screen.findByText(/admin/i, { selector: ".crewlet-callout *" })).toBeTruthy();
    expect(entries()).toEqual([]);
  });
});

describe("the list", () => {
  test("each conversation says who, about what, and what it came to", async () => {
    const mail = await opened(LIST);
    const [tom, jane, spam, boss, ann, bills] = entries();
    expect(entries()).toHaveLength(6);
    expect(tom).toContain("tom@customer.example");
    expect(tom).toContain("Re: Invoice 2231");
    expect(tom).toContain(`Waits for an answer until ${fmtAt("2026-12-29T10:50:00Z", NOON)}`);
    expect(tom).toContain("Outsider");
    expect(jane).toMatch(/Jane Doe.*Answered.*Colleague.*jane\.doe@example\.com/);
    expect(spam).toMatch(/Refused.*The checks took it for spam\./);
    // Nobody could tell who that was, so he isn't called what he calls himself.
    expect(boss).toMatch(/^ceo@example\.org.*Refused.*Not proven/);
    expect(boss).not.toContain("Jane Doe");
    expect(ann).toMatch(/Didn't arrive.*550 5\.1\.1 no such user/);
    expect(bills).toMatch(/Bills.*Closed.*Listed system/);
    expect(mail.of("email_messages")[0]!.params).toEqual({ agent: "maya", limit: MAIL_PAGE });
  });

  test("a filter asks for its states, and stands in the page's address", async () => {
    const mail = await opened(LIST);
    fireEvent.click(screen.getByRole("radio", { name: "Refused" }));
    await waitFor(() => expect(mail.of("email_messages").at(-1)!.params.state).toBeTruthy());
    expect(mail.of("email_messages").at(-1)!.params).toEqual({
      agent: "maya",
      limit: MAIL_PAGE,
      state: "refused,held,stopped",
    });
    expect(location.hash).toContain("emails=refused");
  });

  // AN ADDRESS STANDS IN NO URL: a browser keeps those, and its history is synced and shared.
  // Mutation: keep the field in a parameter of the page's address.
  test("an address that is looked for goes to the engine and into no URL", async () => {
    const mail = await opened(LIST);
    const field = screen.getByRole("searchbox", { name: /to and from an address/ });
    fireEvent.change(field, { target: { value: "tom@customer" } });
    expect(await screen.findByText(/Write the whole address/)).toBeTruthy();
    expect(mail.asked.some((a) => "address" in a.params)).toBe(false);
    fireEvent.change(field, { target: { value: " tom@customer.example " } });
    await waitFor(() =>
      expect(mail.of("email_messages").at(-1)!.params.address).toBe("tom@customer.example"),
    );
    expect(location.hash).toBe(MAIL_AT);
    // Emptied, the field looks for nobody at once: whom it held is asked for no more.
    const before = mail.asked.length;
    fireEvent.click(screen.getByRole("button", { name: "Clear the address" }));
    fireEvent.click(screen.getByRole("radio", { name: "Refused" }));
    await waitFor(() => expect(mail.asked.at(-1)!.params.state).toContain("refused"));
    expect(mail.asked.slice(before).some((a) => "address" in a.params)).toBe(false);
  });

  test("nobody has written yet, and the address to try is there", async () => {
    await opened([]);
    expect(screen.getByText("Nobody has written to Maya yet")).toBeTruthy();
    expect(screen.getByText(`Write to ${MAYA} to try it.`)).toBeTruthy();
    // There is nothing to choose, so nothing asks for a choice.
    expect(screen.queryByText("Choose a conversation.")).toBeNull();
    fireEvent.click(screen.getByRole("radio", { name: "Waiting" }));
    expect(await screen.findByText("Nothing waits")).toBeTruthy();
    expect(screen.queryByText("Nobody has written to Maya yet")).toBeNull();
  });

  // A POLL THAT FAILS TAKES NOTHING FROM THE SCREEN, and the reader is told that it failed.
  // Mutation: draw the error in the list's place.
  test("a list that can't be asked again stays, and says so", async () => {
    let asked = 0;
    await opened([], {
      over: {
        email_messages: () =>
          asked++ === 0 ? page(LIST) : Promise.reject(new QueryError("unavailable")),
      },
    });
    act(() => void document.dispatchEvent(new Event("visibilitychange")));
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.getByRole("button", { name: /Re: Invoice 2231/ })).toBeTruthy();
  });

  // A PAGE AT A TIME, by the engine's cursor: 500 conversations are no reason to ask for all.
  test("500 conversations are drawn as far as they are loaded, and more come at a press", async () => {
    const many = Array.from({ length: 500 }, (_, n) =>
      email({ id: id(n + 1000), thread: id(n + 1000), subject: `Question ${n}` }),
    );
    const mail = await opened([], {
      over: {
        email_messages: (params: { before?: string }) =>
          params.before
            ? page(many.slice(100, 200), { more: true, next: "second" })
            : page(many.slice(0, 100), { more: true, next: "first" }),
      },
    });
    expect(entries()).toHaveLength(100);
    fireEvent.click(screen.getByRole("button", { name: "Load older emails" }));
    await waitFor(() => expect(entries()).toHaveLength(200));
    expect(mail.of("email_messages").at(-1)!.params).toEqual({
      agent: "maya",
      limit: MAIL_PAGE,
      before: "first",
    });
  });
});

describe("one conversation", () => {
  test("its emails stand in the order they came, each with what proves it", async () => {
    const mail = await opened(LIST);
    await choose(/Re: Invoice 2231/);
    await waitFor(() => expect(emails()).toHaveLength(3));
    const [first, answer, last] = emails().map((e) => e.textContent ?? "");
    expect(first).toContain("tom@customer.example wrote");
    expect(first).toContain("Proven by SPF and DKIM.");
    expect(first).toContain("Answered");
    expect(answer).toContain("Maya answered");
    expect(answer).not.toContain("Proven");
    expect(last).toContain("Waits for an answer until");
    // The address holds the conversation's id and nothing of whose it is.
    expect(location.hash).toBe(`${MAIL_AT}&email=${id(1)}`);
    expect(mail.of("email_messages").at(-1)!.params).toEqual({ agent: "maya", thread: id(1) });
    expect(screen.getByText(/Calls themselves/).textContent).toContain("Tom Meyer");
  });

  // A STRANGER'S WORDS ARE TEXT: what looks like a page in them builds none, and what looks like a
  // link is none. Mutation: hand the text to `dangerouslySetInnerHTML`, or to a renderer.
  test("a script and a link in it are letters", async () => {
    const wrote = `⟦text⟧\n<script>alert(1)</script><img src=x onerror=alert(2)>\nhttps://bank.example/t`;
    await opened([email()], {
      over: { email_message: whole(email(), { text: wrote }) },
    });
    await choose(/Invoice 2231/);
    const said = await screen.findByText(/alert\(1\)/);
    expect(said.textContent).toBe(wrote);
    expect(said.children).toHaveLength(0);
    expect(said.closest("figure")!.querySelectorAll("a, img, script")).toHaveLength(0);
    // And they are said to be a stranger's, with Crewlet's own remarks told apart.
    expect(within(said.closest("figure")!).getByText("A stranger's words, as text.")).toBeTruthy();
    expect(screen.getByText(REMARKS)).toBeTruthy();
  });

  // ⟦ ⟧ IS EXPLAINED ONLY WHERE IT STANDS, and the agent's own words are nobody else's.
  test("the agent's own words stand under no such line", async () => {
    await opened([sent()], { over: { email_message: whole(sent(), { text: "Hello Tom" }) } });
    await choose(/Invoice 2231/);
    const said = (await screen.findByText("Hello Tom")).closest("figure")!;
    expect(said.querySelector("figcaption")).toBeNull();
    expect(said.className).toBe("mail-said");
    expect(screen.queryByText(REMARKS)).toBeNull();
  });

  // LETTERS THAT TURN THE ORDER OF THE OTHERS stay within the words they are in, and a subject is
  // no reason to push the page aside: `mail.layout.test.tsx` measures that.
  test("a subject of 900 signs that turns the order of letters is isolated and cut", async () => {
    const subject = `\u202Egnp.eciovni${"x".repeat(888)}`;
    await opened([email({ subject })]);
    const row = document.querySelector(".thread-entry .clamp")!;
    expect(row.firstElementChild!.tagName).toBe("BDI");
    expect(row.textContent).toBe(subject);
    await choose(/Outsider/);
    const heading = await screen.findByRole("heading", { level: 4 });
    expect(heading.firstElementChild!.tagName).toBe("BDI");
    expect(heading.firstElementChild!.className).toContain("clamp");
  });

  test("a refused email says why, and what it says is neither there nor asked for", async () => {
    const mail = await opened(LIST);
    await choose(/Only today/);
    await waitFor(() => expect(emails()).toHaveLength(1));
    const text = emails()[0]!.textContent!;
    expect(text).toContain("The checks took it for spam.");
    expect(text).toContain("Its sender was given the reference 7K2F-9XQ1.");
    expect(text).toContain("Nothing is kept of what it says.");
    await settled(() => mail.asked.length);
    expect(mail.of("email_message")).toEqual([]);
    expect(mail.of("turns")).toEqual([]);
    expect(screen.queryByRole("link", { name: /original/ })).toBeNull();
    // Nobody can hand it on to the agent, so nothing offers that.
    expect(within(emails()[0]!).queryAllByRole("button")).toEqual([]);
  });

  test("an email that was asked for says by whom, beside its words", async () => {
    await opened([sent()], {
      over: { email_message: whole(sent(), { text: "Hello Tom", order: NOBODY_ASKED }) },
    });
    await choose(/Invoice 2231/);
    const order = await screen.findByText(NOBODY_ASKED);
    expect(order.parentElement!.textContent).toContain("Who asked for it, and for what");
  });

  // THE ORIGINAL IS A DOWNLOAD, with the sentence that such a file can do harm.
  test("the email as it came is a download, and the warning stands beside it", async () => {
    await opened([email()]);
    await choose(/Invoice 2231/);
    const link = await screen.findByRole("link", { name: /Download the original/ });
    expect(link.getAttribute("href")).toBe(`/email/messages/${id(1)}/original`);
    expect(link.hasAttribute("download")).toBe(true);
    expect(link.hasAttribute("target")).toBe(false);
    expect(link.parentElement!.textContent).toContain("A file that came by email can do harm.");
  });

  test("an email leads to the turn it started, and to none where there was none", async () => {
    const turn = "0193f0c2-6a1e-7c55-9d1a-3b6f0e2a4c11";
    const mail = await opened([email()], {
      over: { turns: { turns: [{ turn_id: turn }], next: null } },
    });
    await choose(/Invoice 2231/);
    const link = await screen.findByRole("link", { name: /The turn it started/ });
    expect(link.getAttribute("href")).toContain(turn);
    expect(mail.of("turns").at(-1)!.params).toEqual({
      origin: `email:${id(1)}`,
      seat: "maya",
      since: email().at,
      limit: 1,
    });
    cleanup();
    location.hash = "#/";
    await opened([email()]);
    await choose(/Invoice 2231/);
    await screen.findByRole("link", { name: /Download the original/ });
    expect(screen.queryByRole("link", { name: /The turn it started/ })).toBeNull();
  });

  // EACH TEXT IS A QUESTION OF ITS OWN: a talk of a year doesn't ask for all of them at once.
  test("the newest three say what they say, and an older one at a press", async () => {
    const talk = Array.from({ length: 5 }, (_, n) =>
      email({ id: id(50 - n), thread: id(46), subject: `Question ${50 - n}` }),
    );
    const mail = await opened(talk);
    await choose(/Question 50/);
    await waitFor(() => expect(emails()).toHaveLength(5));
    await settled(() => mail.asked.length);
    const texts = () => mail.of("email_message").map((a) => a.params.id);
    expect(texts()).toEqual([id(48), id(49), id(50)]);
    fireEvent.click(within(emails()[0]!).getByRole("button", { name: "Show what it says" }));
    await waitFor(() => expect(texts()).toContain(id(46)));
    expect(within(emails()[0]!).getByText(/we have paid invoice 2231 twice/)).toBeTruthy();
  });

  test("a long text is cut, and whole at a press", async () => {
    const long = `${"word ".repeat(2000)}the end`;
    await opened([email()], { over: { email_message: whole(email(), { text: long }) } });
    await choose(/Invoice 2231/);
    const all = await screen.findByRole("button", { name: "Show all" });
    expect(document.body.textContent).not.toContain("the end");
    fireEvent.click(all);
    expect(document.body.textContent).toContain("the end");
  });

  // A LINK THAT SOMEBODY SENDS ON opens what the list doesn't hold: a conversation, a refused email
  // that belongs to none, or one that has gone since.
  test("an address opens what the list doesn't hold, and says of one that has gone", async () => {
    const old = refused({ id: id(77), subject: "An old one" });
    const list = { email_messages: page([]) };
    await opened([old], { hash: `${MAIL_AT}&email=${id(77)}`, over: list });
    expect(await screen.findByRole("heading", { name: "An old one" })).toBeTruthy();
    cleanup();
    await opened([], {
      hash: `${MAIL_AT}&email=${id(78)}`,
      over: { ...list, email_message: () => Promise.reject(new QueryError("not_found")) },
    });
    expect(await screen.findByText("It is not there any more")).toBeTruthy();
    cleanup();
    // Another agent's email is not drawn on this one's page.
    const theirs = refused({ id: id(79), agent: "theo", subject: "Theo's" });
    await opened([theirs], { hash: `${MAIL_AT}&email=${id(79)}`, over: list });
    expect(await screen.findByText("It is not there any more")).toBeTruthy();
  });
});

// ASK CREWLET READS NO EMAIL: one can carry a link that signs somebody in, and what the checks
// refused must reach no model. What it is told of a screen leaves the whole tab out.
// Mutation: drop the mark from the tab's section.
test("the assistant is told nothing of what the tab shows", async () => {
  await opened(LIST);
  await choose(/Re: Invoice 2231/);
  await screen.findAllByText(/we have paid invoice 2231 twice/);
  expect(document.body.textContent).toContain(TOM_WROTE);
  const view = JSON.stringify(buildPageView(document.body));
  expect(view).toContain("Overview");
  for (const theirs of ["Invoice", "customer.example", "2231", MAYA, "spam", "Refused"]) {
    expect(view, theirs).not.toContain(theirs);
  }
});

test("who may only read is offered no erasing", async () => {
  await opened(LIST, { viewer: reader("jane") });
  await choose(/Re: Invoice 2231/);
  await waitFor(() => expect(emails()).toHaveLength(3));
  expect(screen.queryByRole("button", { name: /Erase/ })).toBeNull();
});
