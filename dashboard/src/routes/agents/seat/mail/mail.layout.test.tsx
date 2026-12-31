/**
 * AN AGENT'S MAIL TAB, LAID OUT: what a stranger wrote decides nothing of the page's width. The
 * longest subject, address and name that an email can have, and a text of one line, stay in their
 * boxes on a phone and on a wide screen, in the list, in the conversation and in the dialog.
 */
import { cleanup, fireEvent, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { SeatScreen } from "~/routes/agents/Seat.tsx";
import { ellipsed, overflowing, sidewaysScrollers } from "~/test/layout.tsx";
import { laidOut } from "~/test/laidOut.ts";
import { engineAnswer, stubEngine } from "~/test/settingsScreen.tsx";
import { eventually } from "~/test/settle.ts";
import { CONVERSATION_ID } from "./Conversation.tsx";
import { CHECK, email, id, LIST, NOON, page as answered, sent, whole } from "./fixtures.ts";
import { atNoon, mailAnswers, mountMaya } from "./rig.tsx";

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  location.hash = "";
});

/** Letters without a space among them, as many as each may have. */
const WIDE = {
  subject: "W".repeat(900),
  address: `${"a".repeat(64)}@${"b".repeat(63)}.${"c".repeat(63)}.${"d".repeat(53)}.example`,
  name: "M".repeat(200),
  text: `⟦text⟧\n${"L".repeat(3000)}`,
};
const party = {
  who: "outsider" as const,
  address: WIDE.address,
  name: WIDE.name,
  proof: "SPF and DKIM",
};
const said = `The other mail server said: ${"5".repeat(400)}`;
const ROWS = [
  sent({ id: LIST[1]!.id, state: "undelivered", party, subject: WIDE.subject, reason: "5", said }),
  email({ state: "answered", party, subject: WIDE.subject }),
];

/** The page in the frame's boxes, against which it measures itself: beside each other, or stacked. */
const framed = (
  <div className="app">
    <main
      className="crewlet-app-shell__main"
      style={{ display: "block", blockSize: "900px", overflowY: "auto" }}
    >
      <div
        className="crewlet-app-shell__content"
        style={{ display: "flex", flexDirection: "column" }}
      >
        <SeatScreen handle="maya" />
      </div>
    </main>
  </div>
);

/** Nothing of `box` runs past it, and nothing in or around it can be moved sideways. */
function staysInside(box: Element) {
  expect(overflowing(box)).toEqual([]);
  expect(sidewaysScrollers(box)).toEqual([]);
}

async function drawn() {
  await document.fonts.ready;
  await laidOut();
}

// Mutations, each red: take `overflow-wrap` from an email, or from the line on the other side; take
// `min-width: 0` from a row's name; leave the list and the conversation side by side on a phone.
test.each([390, 1280])("the widest email stays in its boxes at %i px", async (width) => {
  await page.viewport(width, 900);
  atNoon(NOON);
  const mail = mailAnswers(ROWS, {
    email_message: (params: { id: string }) =>
      whole(
        ROWS.find((row) => row.id === params.id)!,
        { text: WIDE.text, order: WIDE.text },
      ),
  });
  mountMaya(mail.answers, { children: framed });
  const row = await screen.findByRole("button", { name: /WWW/ });
  await drawn();
  const tab = screen.getByRole("region", { name: "Maya's email" });
  staysInside(tab);
  // WHEN IT CAME IS READ WHOLE, however long the address beside it is.
  const [who, when] = row.querySelectorAll(".mail-row-top > *");
  expect(ellipsed(who!)).toBe(true);
  expect(ellipsed(when!)).toBe(false);
  expect(when!.getBoundingClientRect().left).toBeGreaterThan(who!.getBoundingClientRect().right);

  fireEvent.click(row);
  expect(await screen.findAllByText(/LLL/)).toHaveLength(4);
  await drawn();
  staysInside(tab);
});

// THE LINES OF A TEXT ARE ITS WRITER'S, and each runs the way its own letters do: a list that is one
// line, or an answer in Hebrew that begins at the wrong end, is read as something else.
// Mutations, each red: take `white-space`, or `unicode-bidi`, from the words.
test("a text keeps its lines, and each of them its direction", async () => {
  await page.viewport(1280, 900);
  atNoon(NOON);
  const lines = ["Hello Maya, where is the order that I paid on Monday?", "שלום"];
  const said = whole(email(), { text: lines.join("\n") });
  mountMaya(mailAnswers([email()], { email_message: said }).answers, { children: framed });
  fireEvent.click(await screen.findByRole("button", { name: /Invoice 2231/ }));
  const words = await screen.findByText(/Hello Maya/);
  await drawn();
  const [first, second] = lines.map((line) => {
    const at = document.createRange();
    const from = words.textContent!.indexOf(line);
    at.setStart(words.firstChild!, from);
    at.setEnd(words.firstChild!, from + line.length);
    return at.getBoundingClientRect();
  });
  expect(second!.top).toBeGreaterThan(first!.top + first!.height / 2);
  // The short one ends where the long one does, and begins there.
  expect(first!.right - second!.right).toBeLessThan(first!.width / 4);
  expect(second!.left).toBeGreaterThan(first!.left + first!.width / 2);
});

// Mutation: scroll to it once, and it stands half-way down the screen once its emails are there.
test("on a phone a chosen conversation stands at the top, also once its emails have come", async () => {
  await page.viewport(390, 900);
  atNoon(NOON);
  let answer: (() => void) | undefined;
  const mail = mailAnswers(ROWS, {
    email_messages: ({ thread }: { thread?: string }) =>
      thread
        ? new Promise((resolve) => (answer = () => resolve(answered(ROWS))))
        : answered([
            ...ROWS,
            ...LIST.map((row, n) => ({ ...row, id: id(n + 50), thread: id(n + 50) })),
          ]),
  });
  mountMaya(mail.answers, { children: framed });
  fireEvent.click(await screen.findByRole("button", { name: /WWW/ }));
  await eventually(() => expect(answer).toBeDefined());
  await laidOut();
  answer!();
  await screen.findAllByText(/Hello Maya/);
  const heading = document.getElementById(CONVERSATION_ID)!;
  expect(document.activeElement).toBe(heading);
  await eventually(() => expect(heading.getBoundingClientRect().top).toBeLessThan(100));
});

test("the dialog that erases stays inside a phone's screen", async () => {
  await page.viewport(390, 900);
  atNoon(NOON);
  stubEngine(() => engineAnswer({ ...CHECK, agents: ["maya", "x".repeat(60)] }, 200));
  mountMaya(mailAnswers(ROWS).answers, { children: framed });
  fireEvent.click(await screen.findByRole("button", { name: "Erase emails" }));
  const asks = await screen.findByRole("alertdialog");
  fireEvent.change(within(asks).getByRole("textbox", { name: "Address" }), {
    target: { value: WIDE.address },
  });
  fireEvent.click(within(asks).getByRole("button", { name: "See what goes" }));
  await within(asks).findByText(/^3 emails to and from aaa/);
  await drawn();
  staysInside(asks);
  expect(asks.getBoundingClientRect().right).toBeLessThanOrEqual(390);
});
