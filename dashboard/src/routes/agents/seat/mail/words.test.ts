/** An agent's emails in words: each case names what a reader would be told wrongly without it. */

import { describe, expect, test } from "vitest";
import type { EmailRow, EmailRowState } from "~/contract/email.ts";
import { fmtAt } from "~/lib/format.ts";
import { email, id, LIST, NOON, refused, sent, TALK } from "./fixtures.ts";
import {
  cameTo,
  conversationCameTo,
  conversationOf,
  conversationsOf,
  filterOf,
  hasWords,
  headlineOf,
  isAddress,
  MAIL_FILTERS,
  mayHaveTurn,
  proofOf,
  sideOf,
  threadOfKey,
  turnOrigin,
  whyOf,
} from "./words.ts";

/** How each state is said, and under which filter it stands. The type holds it to every state. */
const STATES: Record<EmailRowState, { out: boolean; word: string; filter: string }> = {
  refused: { out: false, word: "Refused", filter: "refused" },
  held: { out: false, word: "Held back", filter: "refused" },
  checked: { out: false, word: "Not taken yet", filter: "waiting" },
  accepted: { out: false, word: "Not read yet", filter: "waiting" },
  handed: { out: false, word: "With the agent", filter: "waiting" },
  answered: { out: false, word: "Answered", filter: "answered" },
  closed: { out: false, word: "Closed", filter: "all" },
  checking: { out: true, word: "Being checked", filter: "waiting" },
  rewrite: { out: true, word: "Needs other words", filter: "waiting" },
  stopped: { out: true, word: "Not sent", filter: "refused" },
  waiting: { out: true, word: "On its way", filter: "waiting" },
  delivered: { out: true, word: "Sent", filter: "sent" },
  undelivered: { out: true, word: "Didn't arrive", filter: "sent" },
  unsure: { out: true, word: "May not have arrived", filter: "sent" },
  dropped: { out: true, word: "Not sent", filter: "all" },
};

const nameOf = (handle: string) => (handle === "jane" ? "Jane Doe" : handle);

describe("how far an email got", () => {
  // A STATE WITHOUT ITS OWN WORD would be drawn as the engine writes it.
  test("every state is said in words", () => {
    for (const [state, said] of Object.entries(STATES)) {
      expect(cameTo(email({ state: state as EmailRowState }), NOON).word, state).toBe(said.word);
    }
  });

  // EVERY EMAIL IS UNDER ONE FILTER AT MOST, so what waits is never listed as done, and one under
  // none is still under All. Mutation: put `held` under Waiting as well.
  test("every state stands under one filter, or under All alone", () => {
    for (const [state, said] of Object.entries(STATES)) {
      const under = MAIL_FILTERS.filter((f) => (f.states as readonly string[]).includes(state));
      expect(
        under.map((f) => f.value),
        state,
      ).toEqual(said.filter === "all" ? [] : [said.filter]);
    }
    expect(filterOf("nothing we know").value).toBe("all");
    expect(filterOf("all").states).toEqual([]);
  });

  // UNTIL WHEN, because an agent that is slow and one that is late are two different things.
  test("who waits for an answer is told until when, and that it is late", () => {
    const until = "2026-12-28T14:00:00Z";
    const row = email({ state: "accepted", answer_by: until });
    expect(cameTo(row, NOON).word).toBe(`Waits for an answer until ${fmtAt(until, NOON)}`);
    expect(cameTo({ ...row, late: true }, NOON)).toEqual({
      word: `Should be answered since ${fmtAt(until, NOON)}`,
      tone: "warning",
    });
  });

  // A CONVERSATION WHOSE NEWEST EMAIL IS THE ANSWER IS ANSWERED, and one that got Crewlet's own
  // sentence is not. Mutation: read both off the email's own state, "Sent".
  test("a conversation ends in its answer, or in the word that none came", () => {
    expect(conversationCameTo(sent(), NOON).word).toBe("Answered");
    expect(conversationCameTo(sent({ kind: "sentence" }), NOON).word).toBe("No answer came");
    expect(conversationCameTo(sent({ kind: "first" }), NOON).word).toBe("Sent");
    expect(conversationCameTo(sent({ state: "waiting" }), NOON).word).toBe("On its way");
  });

  // THE ENGINE SAYS WHY: a rule that a newer one adds is told in its words.
  test("why is the engine's sentence, else its own few words", () => {
    expect(whyOf(refused({ reason: "spam", said: "The checks took it for spam." }))).toBe(
      "The checks took it for spam.",
    );
    expect(whyOf(refused({ reason: "a rule of tomorrow" }))).toBe("a rule of tomorrow");
    expect(whyOf(email())).toBe("");
  });
});

describe("the conversations of a list", () => {
  test("each stands once, by its newest email, and a refused email by itself", () => {
    const rows = conversationsOf(LIST);
    expect(rows.map((row) => row.id)).toEqual([id(3), id(12), id(21), id(22), id(31), id(41)]);
    expect(conversationOf(TALK[0]!)).toBe(id(1));
    expect(conversationOf(refused({ id: id(21) }))).toBe(id(21));
  });

  test("a list of nothing has none, and one of 500 has 500", () => {
    expect(conversationsOf([])).toEqual([]);
    const many = Array.from({ length: 500 }, (_, n) => email({ id: id(n), thread: id(n) }));
    expect(conversationsOf(many)).toHaveLength(500);
  });
});

describe("who is on the other side", () => {
  const side = (row: EmailRow) => sideOf(row.party, nameOf);

  test("a colleague and a system are named, and everybody else is an address", () => {
    expect(side(LIST[3]!)).toMatchObject({
      name: "Jane Doe",
      address: "jane.doe@example.com",
      taken: "Colleague",
      stranger: false,
    });
    expect(side(LIST.at(-1)!)).toMatchObject({ name: "Bills", taken: "Listed system" });
    expect(
      sideOf({ who: "site", address: "mail@shop.example", seat: "shop.example" }, nameOf),
    ).toMatchObject({ name: "shop.example", taken: "Site it signed up at", stranger: false });
    expect(side(TALK[0]!)).toMatchObject({
      name: "tom@customer.example",
      taken: "Outsider",
      stranger: true,
    });
  });

  // THE OLDEST TRICK: a stranger calls himself what a colleague is called. Their name is never
  // what the list calls them. Mutation: name an outsider by `party.name`.
  test("a stranger who calls himself Jane Doe is his address, and his name only what he says", () => {
    const boss = side(LIST[6]!);
    expect(boss).toEqual({
      name: "ceo@example.org",
      address: "ceo@example.org",
      taken: "Not proven",
      ownName: "Jane Doe",
      stranger: true,
    });
    expect(sideOf({}, nameOf).name).toBe("Unknown writer");
  });

  test("what came in says what proves its writer, and what the agent wrote needs no proof", () => {
    expect(proofOf(email())).toBe("Proven by SPF and DKIM.");
    expect(proofOf(LIST[6]!)).toBe("Nothing proves who wrote it.");
    expect(proofOf(sent())).toBe("");
  });

  test("an email's line says who wrote it", () => {
    const tom = side(TALK[0]!);
    const line = (row: EmailRow) => headlineOf(row, "Maya", tom);
    expect(line(email())).toBe("tom@customer.example wrote");
    expect(line(sent())).toBe("Maya answered");
    expect(line(sent({ kind: "first" }))).toBe("Maya wrote");
    expect(line(sent({ kind: "colleague" }))).toBe("Maya wrote");
    expect(line(sent({ kind: "sentence" }))).toBe("Crewlet wrote that there is no answer");
    expect(line(email({ kind: "automatic" }))).toBe("An automatic reply from tom@customer.example");
    expect(line(email({ kind: "returned" }))).toBe("A notice from a mail server");
  });
});

describe("what can be asked of an email", () => {
  // A REFUSED EMAIL HAS NO WORDS TO ASK FOR, and no turn of the agent's is about it.
  test("a refused email has neither words nor a turn", () => {
    expect(hasWords(refused())).toBe(false);
    expect(mayHaveTurn(refused())).toBe(false);
    expect(hasWords(email())).toBe(true);
    expect(mayHaveTurn(email())).toBe(true);
  });

  test("an email of the agent's started a turn only where it was told of it", () => {
    expect(mayHaveTurn(sent())).toBe(false);
    expect(mayHaveTurn(sent({ state: "undelivered" }))).toBe(true);
    expect(mayHaveTurn(sent({ rewrites: 1 }))).toBe(true);
    expect(mayHaveTurn(email({ state: "accepted" }))).toBe(false);
    expect(mayHaveTurn(email({ kind: "automatic", state: "closed" }))).toBe(false);
  });

  test("a turn's conversation is one of email's, or none", () => {
    expect(turnOrigin(email())).toBe(`email:${id(1)}`);
    expect(threadOfKey(`email:${id(1)}`)).toBe(id(1));
    expect(threadOfKey("chatlet:room:eng")).toBe("");
  });

  // ONLY A WHOLE ADDRESS IS ASKED FOR: half of one matches nothing, which reads as "nobody wrote".
  test("half an address is not asked for", () => {
    for (const whole of ["tom@customer.example", "tom+news@customer.example"]) {
      expect(isAddress(whole), whole).toBe(true);
    }
    for (const half of ["", "tom", "tom@", "tom@customer", "@customer.example", "a b@c.example"]) {
      expect(isAddress(half), half).toBe(false);
    }
  });
});
