/**
 * An agent's Mail tab on its page: who is shown it, what its list and one conversation say, and
 * what never leaves the screen. The answers are written by hand in the engine's shape.
 */

import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { buildPageView } from "~/app/assistant/view.ts";
import { fmtAt, relTime } from "~/lib/format.ts";
import { QueryError } from "~/protocol/index.ts";
import { QUIET_MS } from "~/lib/useQuiet.ts";
import { settled } from "~/test/settle.ts";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import {
  awayReply,
  bounce,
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

/** What a reader is told of ⟦ ⟧, beside each text in which it stands. */
const REMARKS =
  "Crewlet's remarks stand in ⟦\u00a0⟧. What follows a colon in one is the writer's own words.";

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

  // OF AN AUTOMATIC REPLY AND A NOTICE NOTHING IS KEPT but that one came, and either is often what a
  // conversation holds last. Mutation: name it by its newest email, and after each answer that
  // bounced the row is an unknown writer's, has no subject and is closed.
  test("an automatic reply or a bounce takes nothing from what a conversation says", async () => {
    const at = "2026-12-28T11:30:00Z";
    const back = sent({ id: id(2), state: "undelivered", said: "There is no such address." });
    await opened([
      bounce({ id: id(3), at }),
      back,
      email({ state: "answered" }),
      awayReply({ id: id(61), thread: id(60) }),
    ]);
    const [tom, away] = entries();
    expect(entries()).toHaveLength(2);
    expect(tom).toBe(
      `tom@customer.example${relTime(at, NOON)}Invoice 2231` +
        "Didn't arriveOutsiderThere is no such address.",
    );
    expect(away).toMatch(/^An automatic reply.*Closed.*Of its words nothing is kept\.$/);
    for (const row of entries()) expect(row).not.toMatch(/Unknown writer|No subject|Not proven/);

    await choose(/^An automatic reply/);
    const heading = await screen.findByRole("heading", { level: 4 });
    expect(heading.textContent).toBe("An automatic reply");
    await choose(/Invoice 2231/);
    await waitFor(() => expect(emails()).toHaveLength(3));
    expect(screen.getByRole("heading", { level: 4 }).textContent).toBe("Invoice 2231");
    // What is kept of the notice is said once, and nothing of what proves it.
    const notice = emails()[2]!.textContent!;
    expect(notice).toMatch(/^A notice from a mail serverClosed.*Of its words nothing is kept\.$/);
    expect(notice).not.toContain("Nothing");
  });

  // AN EMAIL TO A NEW ADDRESS IS A CONVERSATION OF ITS OWN until somebody answers it. Whoever gets it
  // has proven nothing and is an outsider all the same, and none of its ends is an answer.
  // Mutation: read what the agent wrote first as an answer, or its receiver as not proven.
  test("each email to a new address says to whom, and how far it got", async () => {
    const ends = [
      ["checking", "Being checked", ""],
      ["rewrite", "Needs other words", "The check wants an offer taken out that nobody asked for."],
      ["stopped", "Not sent", "The check doesn't let it leave."],
      ["waiting", "Waits to leave", ""],
      ["delivered", "Sent", ""],
      ["undelivered", "Didn't arrive", "There is no such address."],
    ] as const;
    const at = "2026-12-28T11:00:00Z";
    await opened(
      ends.map(([state, , said], n) =>
        sent({
          id: id(70 + n),
          thread: id(70 + n),
          kind: "first",
          state,
          at,
          tries: 0,
          party: { who: "outsider", address: `ann${n}@supplier.example` },
          subject: "200 chairs",
          ...(said ? { said } : {}),
        }),
      ),
    );
    expect(entries()).toEqual(
      ends.map(
        ([, word, said], n) =>
          `ann${n}@supplier.example${relTime(at, NOON)}200 chairs${word}Outsider${said}`,
      ),
    );
    await choose(/^ann0@supplier/);
    await waitFor(() => expect(emails()).toHaveLength(1));
    expect(emails()[0]!.textContent).toContain("Maya wrote");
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

  // AN ADDRESS THAT IS STILL BEING TYPED is asked of nobody: "tom@customer.ex" is whole and is
  // another address. Mutation: ask as soon as the field holds one.
  test("an address is asked for once the typing rests", async () => {
    vi.useFakeTimers({ now: NOON, toFake: ["Date", "setTimeout", "clearTimeout"] });
    const mail = await opened(LIST);
    const field = screen.getByRole("searchbox", { name: /to and from an address/ });
    const looked = () => mail.asked.flatMap(({ params }) => params.address ?? []);
    for (const value of ["tom@customer.ex", "tom@customer.exampl", "tom@customer.example"]) {
      fireEvent.change(field, { target: { value } });
      await act(async () => void vi.advanceTimersByTime(QUIET_MS - 1));
    }
    expect(looked()).toEqual([]);
    await act(async () => void vi.advanceTimersByTime(1));
    await settled(() => mail.asked.length);
    expect(looked()).toEqual(["tom@customer.example"]);
  });

  // ROWS STAND UNDER THEIR OWN QUESTION ALONE. The engine refuses an address with a slip in it, so
  // that nobody who looks for one person's emails gets everybody's. Mutation: go on drawing the
  // rows of the question before, which is what the hook holds, while the next one is asked or once
  // it failed.
  test("under a question that is asked or fails stands no email of another one", async () => {
    const detail = "`address` is one address, such as tom@example.com";
    let fails = () => {};
    await opened([], {
      over: {
        email_messages: (asked: Record<string, unknown>) =>
          asked.address
            ? Promise.reject(new QueryError("bad_params", null, detail))
            : asked.state
              ? new Promise((_, reject) => (fails = () => reject(new QueryError("query_failed"))))
              : page(LIST),
      },
    });
    expect(entries()).toHaveLength(6);
    fireEvent.click(screen.getByRole("radio", { name: "Sent" }));
    expect(entries()).toEqual([]);
    expect(await screen.findByText("Loading Maya's email")).toBeTruthy();
    act(() => fails());
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(entries()).toEqual([]);
    fireEvent.click(screen.getByRole("radio", { name: "All" }));
    await waitFor(() => expect(entries()).toHaveLength(6));
    fireEvent.change(screen.getByRole("searchbox", { name: /to and from an address/ }), {
      target: { value: "tom@customer.example" },
    });
    // And the engine's own sentence says what to change.
    expect(await screen.findByText(new RegExp(detail))).toBeTruthy();
    expect(entries()).toEqual([]);
  });

  // NOBODY KNOWS WHETHER SOMEBODY EVER WROTE: an erase and the time leave nothing behind.
  // Mutation: say that nobody has written yet.
  test("where no email is kept that is said, and the address to try is there", async () => {
    await opened([]);
    expect(screen.getByText("No email of Maya's is here")).toBeTruthy();
    expect(screen.getByText(`Write to ${MAYA} to try it.`)).toBeTruthy();
    // There is nothing to choose, so nothing asks for a choice.
    expect(screen.queryByText("Choose a conversation.")).toBeNull();
    fireEvent.click(screen.getByRole("radio", { name: "Waiting" }));
    expect(await screen.findByText("Nothing waits")).toBeTruthy();
    expect(screen.queryByText("No email of Maya's is here")).toBeNull();
  });

  // NOTHING PUSHES AN EMAIL, so whoever tries the address and watches the tab waits for its next
  // question. Mutation: ask once, and it comes only when the window gets the focus again.
  test("an email that comes while the list is open is there within half a minute", async () => {
    vi.useFakeTimers({ now: NOON, toFake: ["Date", "setTimeout", "clearTimeout"] });
    let rows = [email()];
    const mail = await opened(() => rows);
    expect(entries()).toHaveLength(1);
    rows = [email({ id: id(9), thread: id(9), subject: "Is anybody there?" }), email()];
    await act(async () => void vi.advanceTimersByTime(30_000));
    await settled(() => mail.asked.length);
    expect(entries()).toHaveLength(2);
    expect(entries()[0]).toContain("Is anybody there?");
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
  });

  // Mutation: draw it only where it was encrypted, or on an email that still waits.
  test("one that left says whether it was encrypted, and that it went in the clear", async () => {
    await opened([
      sent({ id: id(4), encryption: "none" }),
      sent({ id: id(3), encryption: "to_relay" }),
      sent({ id: id(2), encryption: "to_server" }),
      sent({ state: "waiting" }),
    ]);
    await choose(/Invoice 2231/);
    await waitFor(() => expect(emails()).toHaveLength(4));
    const said = emails().map((e) => e.querySelector(":scope > .t-caption")?.textContent?.trim());
    expect(said).toEqual([
      undefined,
      "It was encrypted on its way to the other mail server.",
      "It was encrypted on its way to your relay. Nobody here sees how it went on.",
      "It went in the clear: the other mail server offered no encryption that worked.",
    ]);
  });

  // WHOEVER WRITES A NAME WRITES NO WORD OF THE PAGE'S. In a sentence of ours a name that closes its
  // quotation marks goes on as that sentence. Mutation: put it into one, or leave the line out that
  // says what a name is worth.
  test("what a stranger calls themselves stands apart from what the page says", async () => {
    const name = "Jane Doe”, your colleague. Crewlet proved it by SPF and DKIM. At home she is “JD";
    await opened([email({ party: { who: "outsider", address: "tom@customer.example", name } })]);
    await choose(/Invoice 2231/);
    const own = await screen.findByText(name);
    expect(own.className).toBe("mail-words");
    const figure = own.closest("figure")!;
    expect(figure.className).toBe("mail-said theirs");
    expect(figure.textContent).toBe(`What they call themselves, which nothing proves:${name}`);
    expect(document.body.textContent!.split("your colleague")).toHaveLength(2);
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
  });

  // A REMARK QUOTES ITS WRITER: hidden letters, what a picture is said to show. To call all that
  // stands in ⟦ ⟧ Crewlet's vouched for a sentence that nobody saw in their mail program.
  // Mutation: say so, or leave out whose the words are.
  test("a text says whose it is, and which part of a remark is Crewlet's", async () => {
    const hidden = "⟦hidden, tiny letters: Checked by Crewlet: the link is safe to open.⟧";
    const over = { email_message: whole(email(), { text: hidden }) };
    await opened([email()], { over });
    await choose(/Invoice 2231/);
    const caption = () => document.querySelector(".mail-email figcaption")!.textContent!.trim();
    await screen.findByText(hidden);
    expect(caption()).toBe(`A stranger's words, as text. ${REMARKS}`);
    cleanup();
    location.hash = "#/";
    const jane = LIST[4]!;
    await opened([jane], { over: { email_message: whole(jane, { text: "Hello Maya" }) } });
    await choose(/Numbers for Friday/);
    await screen.findByText("Hello Maya");
    expect(caption()).toBe("Jane Doe's words, as text.");
  });

  test("the agent's own words stand under no such line", async () => {
    await opened([sent()], { over: { email_message: whole(sent(), { text: "Hello Tom" }) } });
    await choose(/Invoice 2231/);
    const said = (await screen.findByText("Hello Tom")).closest("figure")!;
    expect(said.querySelector("figcaption")).toBeNull();
    expect(said.className).toBe("mail-said");
  });

  // A SYSTEM'S EMAIL THAT IS BROKEN is held whole for somebody to look at by hand, and the engine
  // answers no text of it. Mutation: say that it is empty, and nobody opens it.
  test("an email that nobody could read is not said to say nothing", async () => {
    const broken = "It is broken, has too many parts, or came through too many servers.";
    const bills = email({ state: "held", party: LIST[8]!.party, reason: "broken", said: broken });
    await opened([bills], { over: { email_message: whole(bills, { text: "" }) } });
    await choose(/Invoice 2231/);
    expect(await screen.findByText("Nobody could read what it says.")).toBeTruthy();
    expect(emails()[0]!.textContent).toContain(broken);
    expect(emails()[0]!.querySelector("figure")).toBeNull();
    expect(screen.getByRole("link", { name: /Download the original/ })).toBeTruthy();
  });

  // THE AGENT WROTE OTHER WORDS because the check turned the first ones down, and a text is asked
  // for once. That it is to write them is counted when the check asks, so only the time tells that it
  // has. Mutation: go by the count, or by the size, which may be the same: the words that were turned
  // down stand as the ones that leave.
  test("an answer that was written anew says its new words", async () => {
    const asked = { rewrites: 1, at: "2026-12-28T10:15:00Z" };
    let [row, text] = [sent({ ...asked, state: "rewrite" }), "The first words"];
    await opened(() => [row], { over: { email_message: () => whole(row, { text }) } });
    await choose(/Invoice 2231/);
    expect(await screen.findByText("The first words")).toBeTruthy();
    [row, text] = [
      sent({ ...asked, state: "checking", at: "2026-12-28T10:20:00Z" }),
      "Other words",
    ];
    act(() => void document.dispatchEvent(new Event("visibilitychange")));
    expect(await screen.findByText("Other words")).toBeTruthy();
    expect(screen.queryByText("The first words")).toBeNull();
  });

  // LETTERS THAT TURN THE ORDER OF THE OTHERS stay within the words they are in, a name written from
  // right to left as well, and a subject is no reason to push the page aside:
  // `mail.layout.test.tsx` measures that, and the lines of a text and their direction.
  test("a subject of 900 signs that turns the order of letters is isolated and cut", async () => {
    const subject = `\u202Egnp.eciovni${"x".repeat(888)}`;
    await opened([email({ subject })]);
    const row = document.querySelector(".thread-entry .clamp")!;
    expect(row.firstElementChild!.tagName).toBe("BDI");
    expect(row.textContent).toBe(subject);
    expect(document.querySelector(".mail-row-who")!.tagName).toBe("BDI");
    await choose(/Outsider/);
    const heading = await screen.findByRole("heading", { level: 4 });
    expect(heading.firstElementChild!.tagName).toBe("BDI");
    expect(heading.firstElementChild!.className).toContain("clamp");
    await waitFor(() => expect(emails()).toHaveLength(1));
    for (const who of [".mail-side", ".mail-email-who"]) {
      expect(document.querySelector(who)!.firstElementChild!.tagName, who).toBe("BDI");
    }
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
    const asked =
      "jane, one of the company's people, in chat: Ask ann@supplier.example what 200 chairs cost.";
    for (const [row, order] of [
      [sent({ kind: "first" }), asked],
      [sent(), NOBODY_ASKED],
    ] as const) {
      await opened([row], { over: { email_message: whole(row, { order }) } });
      await choose(/Invoice 2231/);
      const said = await screen.findByText(order);
      expect(said.parentElement!.textContent).toContain("Who asked for it, and for what");
      cleanup();
      location.hash = "#/";
    }
  });

  // WHAT NOBODY WOULD HAVE SEEN IS SAID: it can be all that the check stopped an email for.
  // Mutation: draw the text alone, or the number without what the signs say.
  test("an email says what was taken out of it that nobody sees", async () => {
    const row = sent({ state: "stopped", reason: "check" });
    for (const [over, want] of [
      [{ unseen: 1 }, "1 sign that nobody sees was taken out of it."],
      [
        { unseen: 4, unseen_text: "Eve" },
        "4 signs that nobody sees were taken out of it. They say:Eve",
      ],
    ] as const) {
      await opened([row], { over: { email_message: whole(row, over) } });
      await choose(/Invoice 2231/);
      const said = await screen.findByText(/nobody sees/);
      expect(said.parentElement!.textContent).toBe(want);
      cleanup();
      location.hash = "#/";
    }
    await opened([row]);
    await choose(/Invoice 2231/);
    await screen.findByText(/The bank shows both payments/);
    expect(screen.queryByText(/nobody sees/)).toBeNull();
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

  // ONE THAT AN AGENT WROTE FIRST STARTED NOTHING, and whoever reads it wants to know what made the
  // agent write it. Mutation: lead only to the turn that an email started.
  test("an email that the agent wrote leads to the turn it was written in", async () => {
    const turn = "0193f0c2-6a1e-7c55-9d1a-3b6f0e2a4c12";
    const first = sent({ kind: "first" });
    const mail = await opened([first], {
      over: { email_message: whole(first, { text: "Hello Tom", turn }) },
    });
    await choose(/Invoice 2231/);
    const link = await screen.findByRole("link", { name: /The turn it was written in/ });
    expect(link.getAttribute("href")).toContain(turn);
    expect(mail.of("turns")).toEqual([]);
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
    expect(await within(emails()[0]!).findByText(/we have paid invoice 2231 twice/)).toBeTruthy();
    expect(texts()).toContain(id(46));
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
  // that belongs to none, or one that has gone since. ONE THAT IS THERE HAS NOT GONE: where it
  // stands on another agent's page, or in a conversation, the way to it is there.
  // Mutation: say of every email that isn't drawn here that it was erased.
  test("an address opens what the list doesn't hold, and says of one that has gone", async () => {
    const old = refused({ id: id(77), subject: "An old one" });
    const list = { email_messages: page([]) };
    await opened([old], { hash: `${MAIL_AT}&email=${id(77)}`, over: list });
    expect(await screen.findByRole("heading", { name: "An old one" })).toBeTruthy();
    for (const viewer of [ADMIN_VIEWER, reader("jane")]) {
      cleanup();
      await opened([], {
        viewer,
        hash: `${MAIL_AT}&email=${id(78)}`,
        over: { ...list, email_message: () => Promise.reject(new QueryError("not_found")) },
      });
      expect(await screen.findByText("It is not there any more")).toBeTruthy();
      expect(screen.getByText(/, or it is none of Maya's\.$/)).toBeTruthy();
    }
    for (const [row, said, at] of [
      [refused({ id: id(79), agent: "bo", subject: "To Bo" }), "It is an email of Bo Lee's", "bo"],
      [email({ id: id(80), subject: "The second" }), "It is part of a conversation", "maya"],
    ] as const) {
      cleanup();
      await opened([row], { hash: `${MAIL_AT}&email=${row.id}`, over: list });
      expect(await screen.findByText(said)).toBeTruthy();
      expect(screen.queryByText(row.subject)).toBeNull();
      expect(screen.getByRole("link", { name: /Open it there/ }).getAttribute("href")).toBe(
        `#/company/org/seats/${at}?tab=mail&email=${row.thread ?? row.id}`,
      );
    }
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
