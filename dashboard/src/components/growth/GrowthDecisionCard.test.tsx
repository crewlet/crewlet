/**
 * A person allows exactly what the card shows: money in the account's own
 * currency from exact micros, every published text whole, the agent's and
 * the vendor's words as plain text, and an irreversible admin act held for a
 * confirmation.
 */

import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";

import { artifactHref } from "~/components/ArtifactLink.tsx";
import type { GrowthCard } from "~/contract/growth.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { GrowthDecisionCard, accountLine, growthCardRows } from "./GrowthDecisionCard.tsx";

afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

const later = () => new Date(Date.now() + 23 * 3_600_000).toISOString();

function spend(extra: Partial<GrowthCard> = {}): GrowthCard {
  return {
    act: "spend",
    product: "acme_ads",
    app: "Acme Ads",
    tool: "acme_ads_raise_budget",
    does: "",
    account: {
      product: "acme_ads",
      account: "123-456-7890",
      account_name: "Nimbus Ads",
      currency: "EUR",
      time_zone: "Europe/Berlin",
    },
    acts: [
      {
        target: "Spring sale",
        summary: "Raise the daily budget",
        danger: false,
        text_limit: 0,
        target_rating: 0,
        changes: [
          {
            field: "amount_micros",
            label: "Daily budget",
            before: "40000000",
            after: "60000000",
            money: true,
          },
        ],
      },
    ],
    money: {
      currency: "EUR",
      delta_micros: "20000000",
      daily_micros: "140000000",
      daily_after_micros: "160000000",
      per_change_cap_micros: "50000000",
      daily_cap_micros: "200000000",
    },
    findings: [],
    reason: "It spent its **whole** budget by 14:00 on each of the last 5 days.",
    lapses_at: later(),
    moved: false,
    other_open_asks: 0,
    sends: [],
    files: [],
    ...extra,
  };
}

function draw(card: GrowthCard, extra: Partial<Parameters<typeof GrowthDecisionCard>[0]> = {}) {
  return render(
    <GrowthDecisionCard
      card={card}
      question="Raise the daily budget of Spring sale?"
      state="pending"
      note=""
      onNote={() => {}}
      onAllow={() => {}}
      onDeny={() => {}}
      {...extra}
    />,
  );
}

test("a spend card says the budget before and after, and the account's capacity against both caps, in the account's currency", () => {
  draw(spend());
  expect(screen.getByText("Raise the daily budget of Spring sale?")).toBeTruthy();
  expect(screen.getByText(/Nimbus Ads \(123-456-7890\) · EUR · Europe\/Berlin/)).toBeTruthy();
  expect(screen.getByText("€40.00")).toBeTruthy();
  expect(screen.getByText("€60.00")).toBeTruthy();
  expect(
    screen.getByLabelText(
      "€140.00 set, +€20.00 with this change: €160.00 of the €200.00 daily cap",
    ),
  ).toBeTruthy();
  expect(
    screen.getByText(
      /This change adds €20\.00 of the €50\.00 one change may add\. Caps limit the budgets agents may set\./,
    ),
  ).toBeTruthy();
  expect(screen.getByRole("button", { name: "Allow once" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "Deny" })).toBeTruthy();
});

// WHAT A CAP DOESN'T PROMISE is the vendor's rule, as the app's module has it; a card without
// one says what the caps limit alone. Mutation: leave the card's own words out, and this is red.
test("a spend card says how the vendor may spend past a budget", () => {
  draw(spend());
  expect(screen.getByText(/one change may add\. Caps limit [^.]*\.$/)).toBeTruthy();
  cleanup();
  const money = { ...spend().money!, overdelivery: "Acme Desk may spend more on a Monday." };
  draw(spend({ product: "desk_eu", app: "Acme Desk", money }));
  expect(
    screen.getByText(/one change may add\. Caps limit [^.]*\. Acme Desk may spend more on a Mon/),
  ).toBeTruthy();
});

test("money keeps every digit an int64 of micros can hold, and each currency its own digits", () => {
  const card = spend({
    account: {
      product: "acme_ads",
      account: "act_1",
      account_name: "Big",
      currency: "JPY",
      time_zone: "Asia/Tokyo",
    },
    acts: [
      {
        target: "Brand",
        summary: "Raise the daily budget",
        danger: false,
        text_limit: 0,
        target_rating: 0,
        changes: [
          {
            field: "amount",
            label: "Daily budget",
            before: "9007199254740993000000",
            after: "9007199254740994000000",
            money: true,
          },
        ],
      },
    ],
    money: null,
  });
  draw(card);
  expect(screen.getByText("¥9,007,199,254,740,993")).toBeTruthy();
  expect(screen.getByText("¥9,007,199,254,740,994")).toBeTruthy();
});

test("the agent's reason and the vendor's findings are plain text, never Markdown", () => {
  draw(spend({ findings: ["Destination not working: **https://example.com**"] }));
  expect(
    screen.getByText("It spent its **whole** budget by 14:00 on each of the last 5 days."),
  ).toBeTruthy();
  expect(screen.getByText("Destination not working: **https://example.com**")).toBeTruthy();
  expect(document.querySelector("strong")).toBeNull();
});

test("another open ask on the same thing is said, since allowing one voids the other", () => {
  draw(spend({ other_open_asks: 1 }));
  expect(
    screen.getByText(/Another open ask changes the same thing: allowing this one voids it\./),
  ).toBeTruthy();
});

test("a batch of ten replies shows every reply whole, under the review it answers, with its length against the limit", () => {
  const reply = "x".repeat(349) + "!";
  const card: GrowthCard = {
    ...spend(),
    act: "public_post",
    product: "acme_shop",
    app: "Acme Shop",
    tool: "acme_shop_reply_to_reviews",
    account: {
      product: "acme_ads",
      account: "com.example.notes",
      account_name: "Nimbus Notes",
      currency: "USD",
      time_zone: "America/Los_Angeles",
    },
    money: null,
    acts: Array.from({ length: 10 }, (_, index) => ({
      target: `review-${index}`,
      summary: "Reply to a review",
      danger: false,
      changes: [],
      text: reply,
      text_limit: 350,
      target_excerpt: `Review ${index} says the app logs out.`,
      target_rating: (index % 5) + 1,
      target_author: `Reader ${index}`,
    })),
  };
  draw(card, { question: "Reply to 10 reviews of Nimbus Notes?" });
  expect(screen.getAllByText(reply)).toHaveLength(10);
  expect(screen.getAllByText("350 of 350 characters")).toHaveLength(10);
  expect(screen.getAllByRole("img", { name: "Rated 3 out of 5" })).toHaveLength(2);
  expect(screen.getByText("Reader 9")).toBeTruthy();
  expect(screen.getByText("Reply to a review, 10 of 10")).toBeTruthy();
  expect(
    screen.getByText(
      /All 10 are published on Acme Shop for everybody who can read them there, and allowed/,
    ),
  ).toBeTruthy();
});

test("an irreversible admin act is drawn in danger and held until the person confirms it", () => {
  const onAllow = vi.fn();
  const card: GrowthCard = {
    ...spend(),
    act: "account_admin",
    money: null,
    acts: [
      {
        target: "Old campaign",
        summary: "Delete the campaign",
        text_limit: 0,
        target_rating: 0,
        changes: [
          { field: "status", label: "Status", before: "PAUSED", after: "REMOVED", money: false },
        ],
        danger: true,
      },
    ],
  };
  draw(card, { question: "Delete the campaign Old campaign?", onAllow });
  const allow = screen.getByRole("button", { name: "Allow once" });
  expect(allow.getAttribute("aria-disabled")).toBe("true");
  expect(
    screen.getByText("Allowing it asks you to confirm it’s you unless you did recently"),
  ).toBeTruthy();
  fireEvent.click(screen.getByRole("checkbox", { name: /cannot be undone/ }));
  expect(screen.getByRole("button", { name: "Allow once" }).getAttribute("aria-disabled")).not.toBe(
    "true",
  );
});

test("an ask past its lapse is expired and offers no answer", () => {
  draw(spend({ lapses_at: new Date(Date.now() - 1000).toISOString() }));
  expect(screen.queryByRole("button", { name: "Allow once" })).toBeNull();
  expect(screen.getAllByText(/expired/i).length).toBeGreaterThan(0);
  expect(screen.queryByRole("button", { name: "Deny" })).toBeNull();
});

test("the note to the agent is the person's own, sent with either answer", () => {
  const onNote = vi.fn();
  draw(spend(), { onNote });
  fireEvent.change(screen.getByRole("textbox", { name: /Note to the agent/ }), {
    target: { value: "Keep it under €50." },
  });
  expect(onNote).toHaveBeenCalledWith("Keep it under €50.");
});

test("an account named as its own ID is said once, and the rows end with the reason", () => {
  expect(
    accountLine(
      spend({
        account: {
          product: "acme_ads",
          account: "act_9",
          account_name: "act_9",
          currency: "KWD",
          time_zone: "Asia/Kuwait",
        },
      }),
    ),
  ).toBe("act_9 · KWD · Asia/Kuwait");
  const rows = growthCardRows(spend());
  expect(rows[0]).toMatchObject({ kind: "fact", label: "Account" });
  expect(rows.at(-1)).toMatchObject({ kind: "fact", label: "The agent's reason" });
  expect(within(document.body).queryByText("act_9")).toBeNull();
});

test("an amount whose currency nobody named is never drawn as bare micros, and cannot be allowed here", () => {
  const card = spend({ money: null });
  card.account = { ...card.account, currency: "" };
  draw(card);
  expect(screen.queryByText(/40000000|60000000/)).toBeNull();
  expect(screen.getAllByText("An amount in an unnamed currency")).toHaveLength(2);
  expect(
    screen.getAllByText(
      /did not say which currency the amounts are in, so this cannot be allowed here/,
    ).length,
  ).toBeGreaterThan(0);
  expect(screen.getByRole("button", { name: "Allow once" }).getAttribute("aria-disabled")).toBe(
    "true",
  );
  expect(screen.getByRole("button", { name: "Deny" }).getAttribute("aria-disabled")).not.toBe(
    "true",
  );
});

test("a change that lowers the daily budgets says so, and draws only what stays set", () => {
  draw(
    spend({
      money: {
        currency: "EUR",
        delta_micros: "-5000000",
        daily_micros: "140000000",
        daily_after_micros: "135000000",
        per_change_cap_micros: "50000000",
        daily_cap_micros: "200000000",
      },
    }),
  );
  expect(screen.getByText(/This change lowers the daily budgets by €5\.00\./)).toBeTruthy();
  expect(screen.queryByText(/adds -€5\.00|adds −€5\.00/)).toBeNull();
});

test("Allow once held for a denial on its way says why beside it", () => {
  draw(spend(), { held: "Sending your denial." });
  expect(screen.getAllByText("Sending your denial.").length).toBeGreaterThan(0);
  expect(screen.queryByText("Applying")).toBeNull();
});

test("a public act without text is drawn as the fields it changes, and a live delete waits for a tick", () => {
  const live: GrowthCard = {
    ...spend(),
    act: "public_post",
    product: "acme_shop",
    app: "Acme Shop",
    money: null,
    acts: [
      {
        target: "Nimbus Notes, version 4.2",
        summary: "change AppInfoLocalizations",
        danger: false,
        text_limit: 0,
        target_rating: 0,
        changes: [
          {
            field: "subtitle",
            label: "Subtitle",
            before: "Notes that sync",
            after: "Notes for teams",
            money: false,
          },
        ],
      },
      {
        target: "Spring event",
        summary: "delete AppEvents",
        changes: [],
        danger: true,
        text_limit: 0,
        target_rating: 0,
      },
    ],
  };
  draw(live);
  expect(screen.getByText("Notes that sync")).toBeTruthy();
  expect(screen.getByText("Notes for teams")).toBeTruthy();
  expect(screen.getByText(/Customers see all 2 on Acme Shop/)).toBeTruthy();
  expect(screen.queryByText(/can read/)).toBeNull();
  expect(screen.getByText("What will change (2)")).toBeTruthy();
  expect(screen.getByRole("checkbox", { name: /cannot be undone/ })).toBeTruthy();
});

test("a reply that replaces one shows the words it takes down", () => {
  const card: GrowthCard = {
    ...spend(),
    act: "public_post",
    money: null,
    acts: [
      {
        target: "review 1",
        summary: "reply to a review",
        danger: false,
        text_limit: 0,
        target_rating: 0,
        text: "Fixed in 4.2, thank you.",
        target_author: "A reader",
        changes: [
          {
            field: "responseBody",
            label: "Reply",
            before: "We are looking into it.",
            after: "Fixed in 4.2, thank you.",
            money: false,
          },
        ],
      },
    ],
  };
  draw(card);
  expect(screen.getByText("We are looking into it.")).toBeTruthy();
  expect(screen.getByText("Fixed in 4.2, thank you.")).toBeTruthy();
  // A REPLY TO NOTHING RATED draws no stars: the engine sends 0 for none, never no key.
  expect(screen.queryByRole("img", { name: /^Rated / })).toBeNull();
});

/** What the card draws exactly (`ExactText.tsx`): each request, and words with a sign that nobody sees. */
const exactly = () => [...document.querySelectorAll(".exact-text")].map((text) => text.textContent);

/** A call of an installed module's tool: what the agent said, and the request it comes to. */
function refund(extra: Partial<GrowthCard> = {}): GrowthCard {
  return {
    ...spend(),
    product: "desk",
    app: "Acme Desk",
    tool: "desk_eu_refund",
    does: "Refund ticket T-12",
    account: {
      product: "desk",
      connection: "desk_eu",
      account: "desk_eu",
      account_name: "Acme GmbH",
    },
    acts: [
      {
        target: "",
        summary: "",
        danger: true,
        text_limit: 0,
        target_rating: 0,
        changes: [
          { field: "ticket", label: "Ticket", before: "", after: "T-12", money: false },
          { field: "note", label: "Note", before: "", after: "Sorry,\n**twice**", money: false },
        ],
      },
    ],
    money: null,
    reason: "Charged twice.",
    sends: [
      {
        method: "POST",
        address: "https://desk.example.com/api/tickets/T-12/refunds",
        as: "agent",
        own: true,
        where: {},
        header: { "X-Region": "eu" },
        body: '{"note":"Sorry"}',
        undo: false,
      },
    ],
    ...extra,
  };
}

test("a module's call is read whole: whose app it is, what the agent said, and the request itself", () => {
  draw(refund(), { question: "May ops refund ticket T-12 at Acme Desk?" });
  expect(screen.getByText("Refund ticket T-12")).toBeTruthy();
  expect(screen.getByText("Acme Desk")).toBeTruthy();
  expect(screen.getByText("Acme GmbH (desk_eu)")).toBeTruthy();
  expect(
    screen.getByRole("checkbox", { name: "I understand this cannot be undone in Acme Desk." }),
  ).toBeTruthy();
  // WHAT IT SAYS IS NO CHANGE OF A VALUE, and names no target of its own.
  const rows = growthCardRows(refund());
  expect(rows.map((row) => `${row.kind} ${String(row.label)}`)).toEqual([
    "fact Account",
    "fact Ticket",
    "fact Note",
    "fact The agent's reason",
    "fact What is sent",
  ]);
  expect(screen.getByText(/\*\*twice\*\*/).textContent).toBe("Sorry,\n**twice**");
  fireEvent.click(screen.getByText("The whole request"));
  expect(exactly()).toEqual([
    'POST https://desk.example.com/api/tickets/T-12/refunds\nX-Region: eu\n\n{"note":"Sorry"}',
  ]);
  expect(
    screen.getByText("Sent in the agent's own name, with a credential that isn't shown."),
  ).toBeTruthy();
});

// ALLOW ONCE SENDS EVERY SIGN OF IT, so words that hold one nobody sees have all of them
// beneath, and a request is drawn so as it is (`ExactText.tsx`). Mutation: draw a value, a
// text, the words that it replaces or the request as they come, and a place has no mark.
test("what is allowed is drawn exactly wherever it holds a sign that nobody sees", () => {
  const held = (words: string) => `${words}\u{200b}!`;
  const change = { field: "note", label: "Note", money: false };
  const act = {
    target: "",
    summary: "",
    danger: false,
    text_limit: 0,
    target_rating: 0,
    changes: [],
  };
  const exact = (acts: GrowthCard["acts"], extra: Partial<GrowthCard> = {}) => {
    draw(refund({ reason: "", sends: [], acts, ...extra }));
    const drawn = exactly();
    expect(document.querySelectorAll("[data-says='\\\\u200b']")).toHaveLength(drawn.length);
    cleanup();
    return drawn;
  };
  const module = {
    ...act,
    target: held("Ticket"),
    summary: "answer it",
    text: held("Done"),
    changes: [{ ...change, before: held("old"), after: held("new") }],
  };
  const file = {
    label: "Icon",
    type: "image/png",
    size: 9,
    sha256: "ab".repeat(32),
    artifact: "a-1",
    path: held("icon"),
    version: 1,
  };
  expect(exact([module], { reason: held("Asked"), files: [file] })).toEqual([
    held("Ticket").concat(": answer it"),
    held("old"),
    held("new"),
    held("Done"),
    held("icon"),
    held("Asked"),
  ]);
  // A POST, A LIVE EDIT AND THE REQUEST, as the engine's own cards have them.
  const reply = {
    ...act,
    text: held("Thanks"),
    changes: [{ ...change, before: held("Hi"), after: "" }],
  };
  expect(exact([reply], { does: "", act: "public_post" })).toEqual([held("Hi"), held("Thanks")]);
  const edit = {
    ...act,
    target: held("Page"),
    changes: [{ ...change, before: "", after: held("x") }],
  };
  expect(exact([edit], { does: "", act: "spend" })).toEqual([held("Page"), held("x")]);
  const [sent] = refund().sends;
  expect(exact([act], { sends: [{ ...sent!, header: {}, body: held("{}") }] })).toEqual([
    `POST ${sent!.address}\n\n${held("{}")}`,
  ]);
  // WHAT HOLDS NONE IS DRAWN ONCE, a picture among its words included.
  expect(exact([{ ...act, text: "Thanks ❤\u{fe0f}\u{a0}!" }])).toEqual([]);
});

/** What a module's program plans: two changes, one of which answers somebody. */
function planned(extra: Partial<GrowthCard> = {}): GrowthCard {
  const act = { danger: false, text_limit: 0, target_rating: 0, changes: [] };
  return refund({
    tool: "desk_eu_move",
    does: "Move two tickets to the desk in Bonn",
    acts: [
      {
        ...act,
        target: "Ticket 12",
        summary: "",
        changes: [
          { field: "desk", label: "Desk", before: "Berlin", after: "Bonn", money: false },
          { field: "owner", label: "Owner", before: "Ana", after: "", money: false },
          { field: "due", label: "Due", before: "", after: "Friday", money: false },
        ],
      },
      {
        ...act,
        target: "Ticket 13",
        summary: "tell the customer",
        text: "Bonn has it now.",
        text_limit: 350,
        target_excerpt: "Where is my ticket?",
        target_rating: 2,
        target_author: "Ana",
      },
    ],
    findings: ["Bonn is closed on Friday."],
    ...extra,
  });
}

// ALL THAT A PROGRAM SAYS OF A CHANGE IS WHAT IS ALLOWED, whatever the call's class, so
// each word of it has its place on the card. Mutation: draw the text of a public act
// alone, and nobody reads what the customer is told.
test("a change that a module's program plans is read whole, in every class", () => {
  for (const act of ["account_admin", "spend", "public_post"] as const) {
    const rows = growthCardRows(planned({ act }));
    expect(rows.map((row) => `${row.kind} ${String(row.label)}`)).toEqual([
      "fact Account",
      "fact Change 1 of 2",
      "changed Desk",
      "removed Owner",
      "fact Due",
      "fact Change 2 of 2",
      "fact What it answers",
      "added Text",
      "fact The agent's reason",
      "fact What is sent",
    ]);
  }
  draw(planned({ act: "account_admin" }));
  expect(screen.getByText("Move two tickets to the desk in Bonn")).toBeTruthy();
  expect(screen.getByText("What will change (2)")).toBeTruthy();
  expect(screen.getByText("Ticket 13: tell the customer")).toBeTruthy();
  expect(screen.getByText("Bonn has it now.")).toBeTruthy();
  expect(screen.getByText("16 of 350 characters")).toBeTruthy();
  expect(screen.getByText("Where is my ticket?")).toBeTruthy();
  expect(screen.getByRole("img", { name: /^Rated 2/ })).toBeTruthy();
  expect(screen.getByText("Worth knowing, says Acme Desk's integration:")).toBeTruthy();
  expect(screen.getByText("Bonn is closed on Friday.")).toBeTruthy();
  cleanup();

  // ONE CHANGE needs no number, and one that its program refuses by now has no request.
  const [first] = planned().acts;
  draw(planned({ acts: [first!], sends: [] }));
  expect(screen.getByText("What changes")).toBeTruthy();
  expect(screen.getByText("Ticket 12")).toBeTruthy();
});

// A FILE IS ALLOWED BY ITS BYTES, which no card can show: so it says what they are, and
// opens at the version that has them. Mutation: link to the artifact alone, and whoever
// decides looks at whatever it holds by then.
test("a module's call says which files it sends, and opens each where it can be looked at", async () => {
  const sha256 = "9f2c".repeat(16);
  const files = [
    { label: "Image", type: "image/png", size: 48_123, sha256, version: 3 },
    { label: "Sound", type: "audio/ogg", size: 512, sha256, version: 0 },
  ].map((file) => ({ ...file, artifact: "0f3c", path: `media/${file.label}` }));
  expect(growthCardRows(refund({ files })).map((row) => String(row.label))).toEqual([
    "Account",
    "Ticket",
    "Note",
    "Image",
    "Sound",
    "The agent's reason",
    "What is sent",
  ]);
  draw(refund({ files }));
  expect(screen.getByText("media/Image")).toBeTruthy();
  expect(screen.getAllByText(sha256)).toHaveLength(2);
  expect(
    screen.getByText(/^image\/png, 47 KiB, from an artifact you can't open here$/),
  ).toBeTruthy();
  cleanup();

  const store = new Store();
  const socket = new LiveSocket(store);
  vi.spyOn(socket, "query").mockResolvedValue({ kind: "html", title: "Posters" } as never);
  render(
    <ClientContext.Provider value={{ store, socket }}>
      {growthCardRows(refund({ files })).map((row, index) => (
        <div key={index}>{"value" in row ? row.value : null}</div>
      ))}
    </ClientContext.Provider>,
  );
  const links = await screen.findAllByRole("link", { name: /Posters/ });
  expect(links.map((link) => link.getAttribute("href"))).toEqual([
    artifactHref("0f3c", 3),
    artifactHref("0f3c"),
  ]);
  expect(links[0]!.textContent).toContain("version 3");
});

test("a module's call says in whose name each of its requests goes", () => {
  const [one] = refund().sends;
  draw(
    refund({
      sends: [
        { ...one!, as: "company", own: false, header: {}, body: "" },
        { ...one!, method: "DELETE", as: "nobody", own: false },
        { ...one!, method: "PUT", where: { project: "abc-0001", mode: "plain" } },
      ],
    }),
  );
  fireEvent.click(screen.getByText("All 3 requests"));
  expect(exactly()).toContain("POST https://desk.example.com/api/tickets/T-12/refunds");
  expect(exactly()).toContainEqual(expect.stringMatching(/^DELETE https:/));
  expect(
    screen.getByText("Sent in the company's name, with a credential that isn't shown."),
  ).toBeTruthy();
  expect(screen.getByText("Sent without a credential.")).toBeTruthy();
  expect(
    screen.getByText(
      "Sent in the agent's own name, with a credential that isn't shown. Signed for project abc-0001, mode plain.",
    ),
  ).toBeTruthy();
});

test("a request that would undo the others says so, and each keeps the name of the id it waits for", () => {
  const [one] = refund().sends;
  draw(
    refund({
      sends: [
        { ...one!, method: "PUT", address: "https://desk.example.com/api/drafts/{draft.id}" },
        {
          ...one!,
          method: "DELETE",
          address: "https://desk.example.com/api/drafts/{draft.id}",
          undo: true,
        },
      ],
    }),
  );
  fireEvent.click(screen.getByText("All 2 requests"));
  expect(exactly()[0]).toMatch(/^PUT https:.*\/drafts\/{draft\.id}/);
  const undoes = screen.getAllByText(/Not part of the change: it throws away what was begun/);
  expect(undoes).toHaveLength(1);
  expect(undoes[0]!.textContent).toContain("Sent in the agent's own name");
});
