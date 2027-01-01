/** An agent's emails in words: each case names what a reader would be told wrongly without it. */

import { describe, expect, test } from "vitest";
import type { EmailEncryption, EmailRow, EmailRowState } from "~/contract/email.ts";
import { fmtAt } from "~/lib/format.ts";
import { awayReply, bounce, email, id, LIST, NOON, refused, sent, TALK } from "./fixtures.ts";
import {
  cameTo,
  conversationCameTo,
  conversationOf,
  conversationsOf,
  filterOf,
  hasWords,
  headlineOf,
  isAddress,
  leftOf,
  MAIL_FILTERS,
  mayHaveTurn,
  noteOf,
  proofOf,
  sideOf,
  threadOfKey,
  turnOrigin,
  whyOf,
  wordless,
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
  waiting: { out: true, word: "Waits to leave", filter: "waiting" },
  delivered: { out: true, word: "Sent", filter: "sent" },
  undelivered: { out: true, word: "Didn't arrive", filter: "sent" },
  unsure: { out: true, word: "May not have arrived", filter: "sent" },
  dropped: { out: true, word: "Not sent", filter: "all" },
};

const nameOf = (handle: string) => (handle === "jane" ? "Jane Doe" : handle);

/** The one conversation of some emails, the newest first. */
const talkOf = (...rows: EmailRow[]) => {
  const talks = conversationsOf(rows);
  expect(talks).toHaveLength(1);
  return talks[0]!;
};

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
      word: `Answer overdue since ${fmtAt(until, NOON)}`,
      tone: "warning",
    });
  });

  // A CONVERSATION WHOSE NEWEST EMAIL IS THE ANSWER IS ANSWERED, and one that got Crewlet's own
  // sentence is not. Mutation: read both off the email's own state, "Sent".
  test("a conversation ends in its answer, or in the word that none came", () => {
    const came = (over: Partial<EmailRow>) => conversationCameTo(talkOf(sent(over)), NOON).word;
    expect(came({})).toBe("Answered");
    expect(came({ kind: "sentence" })).toBe("No answer came");
    expect(came({ kind: "first" })).toBe("Sent");
    expect(came({ state: "waiting" })).toBe("On its way");
  });

  // AN ANSWER COVERS ONLY WHAT ITS AGENT HAD: Tom wrote twice, and the answer to his first email is
  // newer than his second, which still waits. Mutation: take the newest email's word alone.
  test("while somebody waits for an answer the conversation says that, whatever came since", () => {
    const [soon, later] = ["2026-12-28T14:00:00Z", "2026-12-29T09:03:00Z"];
    const second = email({
      id: id(2),
      state: "accepted",
      at: "2026-12-28T09:03:00Z",
      answer_by: later,
    });
    const rows = [
      sent({ id: id(4), answers: id(1), at: "2026-12-28T09:04:00Z" }),
      second,
      email({ state: "answered", at: "2026-12-28T09:02:00Z" }),
    ];
    const said = (all: EmailRow[]) => conversationCameTo(talkOf(...all), NOON);
    expect(said(rows).word).toBe(`Waits for an answer until ${fmtAt(later, NOON)}`);
    expect(said([rows[0]!, { ...second, late: true }, rows[2]!])).toEqual({
      word: `Answer overdue since ${fmtAt(later, NOON)}`,
      tone: "warning",
    });
    // Of two that wait, the one that is owed its answer first.
    const first = email({ state: "handed", answer_by: soon });
    expect(said([second, first]).word).toBe(`Waits for an answer until ${fmtAt(soon, NOON)}`);
    expect(said([rows[0]!, rows[2]!]).word).toBe("Answered");
  });

  // AN EMAIL THAT NOBODY HAS TRIED IS NOT ON ITS WAY: where a budget is used up it stands for hours,
  // and its reader has to learn until when. Mutation: say "On its way" of every one that waits.
  test("an email that can't leave yet says until when, and one that is tried again when", () => {
    const [due, over] = ["2026-12-29T00:00:00Z", "2026-12-28T11:59:00Z"];
    const said = (row: Partial<EmailRow>) => cameTo(sent({ state: "waiting", ...row }), NOON);
    expect(said({ tries: 0, due, reason: "no_room" })).toEqual({
      word: `Not sent before ${fmtAt(due, NOON)}`,
      tone: "warning",
    });
    expect(said({ tries: 0, due: over })).toEqual({ word: "Waits to leave", tone: "neutral" });
    // One that may leave at once is due by the engine's clock, and this reader's is behind it.
    expect(said({ tries: 0, due }).word).toBe("Waits to leave");
    expect(said({ tries: 1, due, reason: "451 4.7.1 try later" })).toEqual({
      word: `Next try ${fmtAt(due, NOON)}`,
      tone: "warning",
    });
    expect(said({ tries: 2, due }).word).toBe(`Next try ${fmtAt(due, NOON)}`);
    // The first try has the time of a second one while it still runs.
    expect(said({ tries: 1, due })).toEqual({ word: "On its way", tone: "neutral" });
    expect(said({ tries: 3, due: over, reason: "451" }).word).toBe("On its way");
  });

  // THAT AN EMAIL WENT IN THE CLEAR IS SAID, and of one that went to a relay nobody claims to know more
  // than the way there. Mutation: say of every one that left that it was encrypted, or of a relay what
  // is said of the receiver's own server.
  test("an email that left says whether it was encrypted, as far as anybody knows", () => {
    const said = (encryption?: string) =>
      leftOf(sent({ encryption: encryption as EmailEncryption | undefined }));
    expect(said("to_server")).toBe("It was encrypted on its way to the other mail server.");
    expect(said("to_relay")).toBe(
      "It was encrypted on its way to your relay. Nobody here sees how it went on.",
    );
    expect(said("none")).toBe(
      "It went in the clear: the other mail server offered no encryption that worked.",
    );
    expect(said()).toBe("");
    expect(said("a word of a newer engine")).toBe("");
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
    const talks = conversationsOf(LIST);
    const newest = talks.map((talk) => talk.newest.id);
    expect(newest).toEqual([id(3), id(12), id(21), id(22), id(31), id(41)]);
    expect(talks.map((talk) => talk.id)).toEqual([id(1), id(11), id(21), id(22), id(31), id(41)]);
    expect(conversationOf(TALK[0]!)).toBe(id(1));
    expect(conversationOf(refused({ id: id(21) }))).toBe(id(21));
  });

  test("a list of nothing has none, and one of 500 has 500", () => {
    expect(conversationsOf([])).toEqual([]);
    const many = Array.from({ length: 500 }, (_, n) => email({ id: id(n), thread: id(n) }));
    expect(conversationsOf(many)).toHaveLength(500);
  });

  // OF AN AUTOMATIC REPLY AND A NOTICE NOTHING IS KEPT but that one came, so neither says with whom
  // a conversation is, about what, or what it came to: it says when something came last.
  // Mutation: take all of it from the newest email.
  test("a conversation is what its newest letter says, also after an automatic reply", () => {
    const at = "2026-12-28T11:00:00Z";
    const back = sent({ id: id(2), state: "undelivered", said: "There is no such address." });
    for (const line of [awayReply({ id: id(5), at }), bounce({ id: id(5), at })]) {
      const talk = talkOf(line, back, email());
      expect(talk.newest).toBe(line);
      expect(talk.letter).toBe(back);
      expect(sideOf(talk.letter, nameOf).name).toBe("tom@customer.example");
      expect(conversationCameTo(talk, NOON)).toEqual({ word: "Didn't arrive", tone: "danger" });
      expect(whyOf(talk.stands)).toBe("There is no such address.");
      // Where the list holds nothing else of it, it goes by what it is.
      expect(talkOf(line).letter).toBe(line);
    }
    expect(noteOf(awayReply())).toBe("An automatic reply");
    expect(noteOf(bounce())).toBe("A notice from a mail server");
    expect(noteOf(email())).toBe("");
  });
});

describe("who is on the other side", () => {
  const side = (row: EmailRow) => sideOf(row, nameOf);

  test("a colleague and a system are named, and everybody else is an address", () => {
    expect(side(LIST[3]!)).toMatchObject({
      name: "Jane Doe",
      address: "jane.doe@example.com",
      taken: "Colleague",
      stranger: false,
    });
    expect(side(LIST.at(-1)!)).toMatchObject({ name: "Bills", taken: "Listed system" });
    const site = email({
      party: { who: "site", address: "mail@shop.example", seat: "shop.example" },
    });
    expect(side(site)).toMatchObject({
      name: "shop.example",
      taken: "Site it signed up at",
      stranger: false,
    });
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
    expect(side(refused({ party: { who: "outsider" } }))).toMatchObject({
      name: "Unknown writer",
      taken: "Not proven",
    });
    // Whom the agent wrote to first has nothing to prove.
    expect(
      side(sent({ kind: "first", party: { who: "outsider", address: "ann@b.example" } })).taken,
    ).toBe("Outsider");
  });

  // AN AUTOMATIC REPLY WAS PROVEN before it was taken, and its line keeps no proof: to say that
  // nothing proves it would be false. Mutation: read the proof of every email that came in.
  test("what came in says what proves its writer, and what the agent wrote needs no proof", () => {
    expect(proofOf(email())).toBe("Proven by SPF and DKIM.");
    expect(proofOf(LIST[6]!)).toBe("Nothing proves who wrote it.");
    for (const row of [sent(), awayReply(), bounce()]) expect(proofOf(row), row.kind).toBe("");
  });

  // AN ADMINISTRATOR ASKS WHY THEIR OWN EMAIL COUNTED AS A STRANGER'S. Mutation: leave the reason out.
  test("behind the proof it says why a colleague's address counts as an outsider's", () => {
    const doubt = "This is the address of one of your people.";
    const party = { who: "outsider", address: "jane.doe@example.com", doubt } as const;
    expect(proofOf(email({ party: { ...party, proof: "DKIM" } }))).toBe(`Proven by DKIM. ${doubt}`);
    expect(proofOf(email({ party }))).toBe(`Nothing proves who wrote it. ${doubt}`);
    expect(side(email({ party: { ...party, proof: "DKIM" } })).taken).toBe("Outsider");
  });

  test("an email's line says who wrote it", () => {
    const tom = side(TALK[0]!);
    const line = (row: EmailRow) => headlineOf(row, "Maya", tom);
    expect(line(email())).toBe("tom@customer.example wrote");
    expect(line(sent())).toBe("Maya answered");
    expect(line(sent({ kind: "first" }))).toBe("Maya wrote");
    expect(line(sent({ kind: "colleague" }))).toBe("Maya wrote");
    expect(line(sent({ kind: "sentence" }))).toBe("Crewlet wrote that there is no answer");
    expect(line(awayReply())).toBe("An automatic reply");
    expect(line(bounce())).toBe("A notice from a mail server");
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

  // THE PLACE OF ITS WORDS SAYS WHY THEY AREN'T THERE, unless the engine's reason says it already.
  test("an email without words says what became of them, once", () => {
    expect(wordless(refused())).toBe("Nothing is kept of what it says.");
    expect(wordless(sent({ kind: "sentence", size: 0 }))).toBe(
      "It is Crewlet's own sentence, which says that no answer came.",
    );
    for (const line of [awayReply(), bounce()]) {
      expect(whyOf(line)).toContain("Of its words nothing is kept.");
      expect(wordless(line)).toBe("");
    }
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

  // ONLY A WHOLE ADDRESS IS ASKED FOR: half of one matches nothing, which reads as "nobody wrote",
  // and one with a slip in it is refused by the engine (`mailtext.ParseAddress`).
  test("half an address and one with a slip are not asked for", () => {
    const at = "@customer.example";
    const longest = "a".repeat(254 - at.length) + at;
    for (const whole of [
      "tom@customer.example",
      "Tom.Meyer+news@mail.customer.example",
      "o'neil_{x}@a-b.example",
      "0@1.example",
      longest,
    ]) {
      expect(isAddress(whole), whole).toBe(true);
    }
    for (const slip of [
      ...["", "tom", "tom@", "tom@customer", "@customer.example", "a b@c.example"],
      ...["tom@customer.example,", "tom@customer.example.", "tom@customer..example"],
      ...["mailto:tom@customer.example", '"tom@customer.example"', "<tom@customer.example>"],
      ...["jürgen@firma.example", "tom@firmä.example", ".tom@customer.example", "to..m@c.example"],
      ...["tom@-customer.example", "tom@customer-.example", "tom@10.0.0.1", "a@b@c.example"],
      ...[`tom@${"a".repeat(64)}.example`, `a${longest}`],
    ]) {
      expect(isAddress(slip), slip).toBe(false);
    }
  });
});
