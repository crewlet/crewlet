/**
 * What the Meets screens claim about a meet, and when they read it again.
 *
 * A meet's page reads `meet{id}` once and again on each live row naming it,
 * and on a timer only for a reader no row is pushed to; it draws the messages
 * in the meet's own order with every missing one said; and it tells "could not
 * look", "no such meet" and "the meet is gone but its words are not" apart.
 */

import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import type { ReactElement } from "react";
import { MEET_POLL_MS, MeetScreen, Meets } from "./Meets.tsx";
import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import type { MeetAnswer, MeetMessage, MeetRow, MeetsAnswer } from "~/protocol/index.ts";
import { FRAME_ANSWERS } from "~/test/viewer.ts";

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

/** Somebody who leads a seat, and holds no Admin access. */
const LEAD_VIEWER = {
  login: "ada.okonkwo",
  owner: "ada",
  handle: "ada",
  name: "Ada Okonkwo",
  kind: "human",
  grants: ["worklet"],
  acts: ["steer_meet"],
};

const ID = "6f1d2c3b-0a9e-4c8d-9b7a-1e2f3a4b5c6d";
const OTHER = "0b9d2a52-6d1c-4f0e-9a51-2a7f3c1d9e41";

function meet(over: Partial<MeetRow> = {}): MeetRow {
  return {
    id: ID,
    summary: "Settle the launch date",
    depth: 1,
    caller: { seat: "pm", turn_id: "t-1", launch_id: "l-1", works_for: "founder" },
    participants: [
      {
        seat: "swe",
        run: "",
        needed: true,
        state: "joined",
        how: "run",
        reason: "",
        at: "2026-12-20T10:00:00Z",
        waiting: "",
        turn_id: "t-2",
        launch_id: "l-2",
        done: false,
      },
    ],
    status: "open",
    budget: 16,
    used: 2,
    closed_by: "",
    close_reason: "",
    opened_at: "2026-12-20T10:00:00Z",
    last_at: "2026-12-20T10:02:00Z",
    closed_at: "",
    ...over,
  };
}

function message(seq: number, words: string): MeetMessage {
  return {
    seq,
    at: "2026-12-20T10:01:00Z",
    from: seq % 2 ? "pm" : "swe",
    to: [],
    words,
    asks_answer: false,
    kind: "",
    event_id: `e-${seq}`,
    turn_id: "t-1",
  };
}

function answer(over: Partial<MeetAnswer> = {}): MeetAnswer {
  return {
    meet: meet(),
    available: true,
    messages: [],
    cut: false,
    coverage: { nodes: [], complete: true },
    ...over,
  };
}

/** Every question the screen asked, in order. */
let asked: { what: string; params: unknown }[] = [];

function mount(
  answers: { meet?: () => MeetAnswer; meets?: () => MeetsAnswer; viewer?: () => unknown },
  node: ReactElement = <MeetScreen id={ID} />,
) {
  asked = [];
  const store = new Store();
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string, params: unknown) => Promise<unknown> }).query = (
    what: string,
    params: unknown,
  ) => {
    asked.push({ what, params });
    if (what === "meet" && answers.meet) return Promise.resolve(answers.meet());
    if (what === "meets" && answers.meets) return Promise.resolve(answers.meets());
    if (what === "viewer" && answers.viewer) return Promise.resolve(answers.viewer());
    return Promise.resolve(FRAME_ANSWERS[what] ?? {});
  };
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <ViewerProvider>
        <Router>{node}</Router>
      </ViewerProvider>
    </ClientContext.Provider>,
  );
  return store;
}

/** A live row of a meet, as the socket pushes one. */
function liveRow(id: string, meetId: string) {
  return {
    id,
    type: "meet_message_sent",
    category: "meet",
    source: "engine",
    actor: "pm",
    summary: "pm said something in a meet",
    timestamp: new Date().toISOString(),
    trace_id: "",
    span_id: "",
    parent_span_id: "",
    topic: "",
    failed: false,
    meet_id: meetId,
  };
}

const reads = (what: string) => asked.filter((a) => a.what === what).length;

// THE PUSH IS THE ONLY SIGNAL. Mutation: key `useMeetMoves` on any meet's row
// (drop the id match), and the other meet's row asks a second time.
test("a live row naming this meet reads it again, and one naming another does not", async () => {
  const store = mount({ meet: () => answer() });
  expect(await screen.findByText("Settle the launch date")).toBeTruthy();
  expect(reads("meet")).toBe(1);

  await act(async () => store.applyEvent(liveRow("r-other", OTHER) as never));
  expect(reads("meet")).toBe(1);

  await act(async () => store.applyEvent(liveRow("r-this", ID) as never));
  await waitFor(() => expect(reads("meet")).toBe(2));
});

// A LEAD'S PAGE MOVES ON A TIMER, since the engine pushes rows to an admin alone; an
// admin's asks nothing between them. Either asks once as it opens, whoever reads it
// known. Mutation: poll for an admin too, or for nobody; or ask before the viewer has
// answered, and an admin's page asks twice as it opens.
test.each([
  { reader: "a lead", viewer: LEAD_VIEWER, later: 2 },
  { reader: "an admin", viewer: FRAME_ANSWERS.viewer, later: 1 },
])("$reader's page asks once as it opens and $later times by the timer", async (reader) => {
  vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ["setTimeout", "clearTimeout"] });
  mount({ meet: () => answer(), viewer: () => reader.viewer });
  expect(await screen.findByText("Settle the launch date")).toBeTruthy();
  expect(reads("meet")).toBe(1);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(MEET_POLL_MS);
  });
  expect(reads("meet")).toBe(reader.later);
});

// A LEAD IS OFFERED NO PAGE THAT IS AN ADMIN'S: a turn's own and the event log, each of
// which would answer them with a lock. What they came for is all there, the box included.
// Mutation: draw a transcript's link, a run's or the event log's for every reader.
test("a lead reads the whole meet, with no way to a page that is an admin's", async () => {
  const joined = meet().participants[0]!;
  mount({
    meet: () =>
      answer({
        meet: meet({ participants: [joined, { ...joined, seat: "pm", run: "t-9" }] }),
        messages: [message(1, "Friday?"), { ...message(2, "Yes."), from: "pm/t-9" }],
        cut: true,
      }),
    viewer: () => LEAD_VIEWER,
  });
  expect(await screen.findByText("Friday?")).toBeTruthy();
  expect(screen.getByText("Yes.").closest("li")?.textContent).toContain("pm (its run)");
  expect(screen.getByText(/An admin finds the rest in the event log\./)).toBeTruthy();
  expect(screen.getByRole("textbox", { name: /Message everyone in the meet/ })).toBeTruthy();
  const admins = screen
    .getAllByRole("link")
    .map((a) => a.getAttribute("href") ?? "")
    .filter((to) => /^#\/live\/(turns|events)/.test(to));
  expect(admins).toEqual([]);
});

// A MISSING SEQ IS SAID. Mutation: draw the messages without the gap line, and
// seq 1 runs straight into seq 4 as if nothing had been said between.
test("a gap in the meet's order is drawn where it is", async () => {
  mount({
    meet: () => answer({ messages: [message(1, "Friday?"), message(4, "Friday it is.")] }),
  });
  expect(await screen.findByText("Friday it is.")).toBeTruthy();
  expect(screen.getByText(/Messages 2 to 3 are not here\./)).toBeTruthy();
});

test("a meet whose messages are all here draws no gap", async () => {
  mount({ meet: () => answer({ messages: [message(1, "Friday?"), message(2, "Yes.")] }) });
  expect(await screen.findByText("Yes.")).toBeTruthy();
  expect(screen.queryByText(/not here/)).toBeNull();
});

// THREE ANSWERS, NOT TWO. Mutation: treat `meet: null` alone as "no such
// meet", and a record that could not be read claims the meet is gone.
test("a record that could not be read is not a meet that is gone", async () => {
  mount({ meet: () => answer({ meet: null, available: false, note: "store down" }) });
  expect(await screen.findByText("Can’t read meets from this node right now.")).toBeTruthy();
  expect(screen.queryByText("No such meet in the record")).toBeNull();
});

// A PURGED RECORD'S WORDS ARE STILL READ. Mutation: draw the conversation only
// beside a record, and an old link lands on "No such meet" over words the log holds.
test("a meet gone from the record still draws the messages the log holds", async () => {
  mount({ meet: () => answer({ meet: null, messages: [message(1, "Friday?")] }) });
  expect(await screen.findByText("Friday?")).toBeTruthy();
  expect(screen.getByText("The meet is gone, but its messages are still in the log.")).toBeTruthy();
  expect(screen.queryByText("No such meet in the record")).toBeNull();
});

test("an id neither the record nor the log holds is one not-found state", async () => {
  mount({ meet: () => answer({ meet: null }) });
  expect(await screen.findByText("No such meet in the record")).toBeTruthy();
  // OVER ALL THE LOG KEEPS: naming no window, the log opens on the one its
  // reader last chose there, and a meet older than that shows nothing.
  // Mutation: drop the window from the address.
  expect(screen.getByRole("link", { name: "Open in the event log" }).getAttribute("href")).toBe(
    `#/live/events?meet=${ID}&window=30d`,
  );
});

// EVERY SEAT'S TRANSCRIPT IS ONE PRESS FROM ITS NAME, the caller's included: a meet
// carries what its seats said to each other, and what each one's model wrote
// and did is its own turn's. Mutation: link the turn's page with no tab, put the link
// in a column of its own, or leave the caller's row reading "optional", and a case
// fails.
test("each seat links the transcript of the turn it met in", async () => {
  const joined = meet().participants[0]!;
  mount({
    meet: () =>
      answer({
        meet: meet({
          participants: [
            { ...joined, seat: "pm", needed: false, turn_id: "t-1" },
            { ...joined, how: "started" },
            { ...joined, seat: "cto", state: "called", how: "", turn_id: "" },
          ],
        }),
      }),
  });
  const links = await screen.findAllByRole("link", { name: /transcript/i });
  expect(links.map((a) => [a.getAttribute("aria-label"), a.getAttribute("href")])).toEqual([
    ["pm’s transcript", "#/live/turns/t-1?tab=transcript"],
    ["swe’s transcript", "#/live/turns/t-2?tab=transcript"],
  ]);
  const cells = links.map((a) => a.closest("[role=cell]")?.textContent);
  expect(cells.map((text) => /pm|swe/.exec(text ?? "")?.[0])).toEqual(["pm", "swe"]);
  expect(screen.getByText("called it")).toBeTruthy();
  expect(screen.getByText("started for it")).toBeTruthy();
  expect(screen.queryByText("optional")).toBeNull();
});

// EACH MESSAGE LEADS TO THE TRANSCRIPT OF THE TURN THAT WROTE IT, where what its writer
// did before it is. Crewlet's own word has no turn. Mutation: link the participant's
// turn in place of the message's own, or link a message with none.
test("each message links the transcript of the turn that wrote it", async () => {
  mount({
    meet: () =>
      answer({
        meet: null,
        messages: [
          { ...message(1, "Friday?"), turn_id: "t-1" },
          { ...message(2, "Yes."), turn_id: "t-7" },
          { ...message(3, "swe left the meet."), from: "", turn_id: "" },
        ],
      }),
  });
  const links = await screen.findAllByRole("link", { name: /transcript/i });
  expect(links.map((a) => [a.getAttribute("aria-label"), a.getAttribute("href")])).toEqual([
    ["pm’s transcript, message 1", "#/live/turns/t-1?tab=transcript"],
    ["swe’s transcript, message 2", "#/live/turns/t-7?tab=transcript"],
  ]);
});

// A DECLINE SAYS WHY, in a person's words. Mutation: draw `p.reason` raw, and
// the row reads "at_capacity".
test("a seat that could not join says why in a sentence", async () => {
  mount({
    meet: () =>
      answer({
        meet: meet({
          participants: [
            {
              ...meet().participants[0]!,
              seat: "cto",
              needed: false,
              state: "declined",
              reason: "at_capacity",
              turn_id: "",
              launch_id: "",
            },
          ],
        }),
      }),
  });
  expect(await screen.findByText("Every run it may have at once is on other work.")).toBeTruthy();
  expect(screen.queryByText("at_capacity")).toBeNull();
});

/** The outcome's card, once the page is drawn. */
const outcomeCard = async () => {
  const head = await screen.findByText("Outcome", { selector: ".crewlet-card__title" });
  return head.closest<HTMLElement>(".crewlet-card")!;
};

/** A meet of pm, swe and cto in which pm put the outcome in message 2 and `done` are done. */
function withOutcome(done: string[], over: Partial<MeetRow> = {}): MeetRow {
  const joined = meet().participants[0]!;
  return meet({
    participants: ["pm", "swe", "cto"].map((seat) => ({
      ...joined,
      seat,
      done: done.includes(seat),
    })),
    outcome: { seq: 2, by: "pm", at: "2026-12-20T10:02:00Z" },
    ...over,
  });
}

const closedBy = (closed_by: string, close_reason = "outcome"): Partial<MeetRow> => ({
  status: "closed",
  closed_by,
  close_reason,
  closed_at: "2026-12-20T10:05:00Z",
});

// HOW THE MEET ENDED, OR WHAT IT STILL WAITS FOR, WITH THE OUTCOME PUT TO IT: whose it
// is, its words, and who was not done with it. Mutation: name one that is done or one
// that left among those not done, say another's close as Crewlet's, or draw an open
// meet's outcome as if it had closed on it, and a case fails.
test.each([
  {
    name: "nobody put one yet",
    row: meet(),
    says: "Still open: nobody has put an outcome to it yet.",
  },
  {
    name: "open, and one is not done",
    row: withOutcome(["pm", "swe"]),
    says:
      "It closes once everyone in it is done with the outcome. Not done yet: cto." +
      "pm put it in message 2:Launch on Friday.",
  },
  {
    name: "everyone was done",
    row: withOutcome(["pm", "swe", "cto"], closedBy("")),
    says:
      "Crewlet closed it. Everyone in it was done with its outcome." +
      "pm put it in message 2:Launch on Friday.",
  },
  {
    name: "closed without the others",
    row: withOutcome(["pm"], closedBy("pm")),
    says:
      "pm closed it before everyone was done with the outcome. Not done: swe and cto." +
      "pm put it in message 2:Launch on Friday.",
  },
  {
    name: "closed idle, one having left",
    row: {
      ...withOutcome(["pm"], closedBy("", "idle")),
      participants: withOutcome(["pm"]).participants.map((p) =>
        p.seat === "cto" ? { ...p, state: "left", reason: "ended" } : p,
      ),
    },
    says:
      "Crewlet closed it. Nobody spoke in it for too long. Not done: swe." +
      "pm put it in message 2:Launch on Friday.",
  },
  {
    name: "closed with none put",
    row: meet(closedBy("", "everyone_left")),
    says: "Crewlet closed it. Everyone left.",
  },
])(
  "the outcome's card says how the meet ended or what it waits for: $name",
  async ({ row, says }) => {
    const put = { ...message(2, "Launch on Friday."), from: "pm", kind: "outcome" };
    mount({ meet: () => answer({ meet: row, messages: [message(1, "Friday?"), put] }) });
    expect((await outcomeCard()).textContent).toBe("Outcome" + says);
  },
);

// AN OUTCOME WHOSE MESSAGE IS NOT HERE IS SAID TO BE MISSING: the record says that one
// stands, and only its words are the log's. Mutation: draw the card without the line, and
// a meet with an outcome reads as one that has none.
test("an outcome whose message the log no longer holds is said", async () => {
  mount({ meet: () => answer({ meet: withOutcome(["pm"]), messages: [message(1, "Friday?")] }) });
  expect((await outcomeCard()).textContent).toContain(
    "pm put it in message 2, which is not here. A node may not have answered, or the log no longer holds it.",
  );
});

// WHO IS DONE IS ON EACH ONE'S ROW ONCE THERE IS AN OUTCOME TO BE DONE WITH. Mutation:
// draw "not done" before one is put, or on the row of a seat that is out of the meet.
test("each row says whether its seat is done with the outcome", async () => {
  const rows = async (row: MeetRow) => {
    mount({ meet: () => answer({ meet: row }) });
    await outcomeCard();
    const cells = screen.getAllByRole("row").map((r) => r.textContent ?? "");
    const said = ["pm", "swe", "cto"].map((seat) => {
      const text = cells.find((cell) => cell.includes(`${seat}`) && !cell.includes("Needed")) ?? "";
      return /not done yet|not done|done/.exec(text)?.[0] ?? "";
    });
    cleanup();
    return said;
  };
  const left = (row: MeetRow): MeetRow => ({
    ...row,
    participants: row.participants.map((p) => (p.seat === "cto" ? { ...p, state: "left" } : p)),
  });
  expect(await rows(left(withOutcome(["pm"])))).toEqual(["done", "not done yet", ""]);
  expect(await rows(left(withOutcome(["pm"], closedBy("pm"))))).toEqual(["done", "not done", ""]);
  expect(await rows({ ...withOutcome([]), outcome: undefined })).toEqual(["", "", ""]);
});

// WHAT A MESSAGE DOES TOWARD THE END IS SAID BESIDE IT, in a word a person knows, and a
// kind this build has none for as its own word. Mutation: draw the kind's code, or drop it.
test("a message says what it is in the meet", async () => {
  mount({
    meet: () =>
      answer({
        messages: [
          { ...message(1, "Friday?"), kind: "outcome" },
          { ...message(2, "Not without the rollback."), kind: "missing" },
          { ...message(3, "Everyone is done."), kind: "closing" },
          { ...message(4, "Later."), kind: "adjourned" },
          message(5, "Yes."),
        ],
      }),
  });
  expect(await screen.findByText("Yes.")).toBeTruthy();
  const tags = [...document.querySelectorAll("[data-seq]")].map((li) =>
    [...li.querySelectorAll(".crewlet-tag")].map((tag) => tag.textContent),
  );
  expect(tags).toEqual([["outcome"], ["still missing"], ["closing"], ["adjourned"], []]);
});

// A PERSON WHO SPOKE IS TOLD FROM THE AGENTS, who are in the meet and the person is not.
// Mutation: drop the tag, or draw it on every message, and one reads as the other.
test("a person's message says a person wrote it", async () => {
  mount({
    meet: () =>
      answer({
        messages: [
          { ...message(1, "Use staging."), from: "ada", from_kind: "human", turn_id: "" },
          { ...message(2, "Which one?"), to: ["ada"], asks_answer: true },
          { ...message(3, "Either."), from: "grace.hopper", from_kind: "operator", turn_id: "" },
        ],
      }),
  });
  expect(await screen.findByText("Either.")).toBeTruthy();
  const tags = [...document.querySelectorAll("[data-seq]")].map((li) =>
    [...li.querySelectorAll(".crewlet-tag")].map((tag) => tag.textContent),
  );
  expect(tags).toEqual([["person"], ["asks an answer"], ["person"]]);
});

// A PERSON SPEAKS IN A MEET FROM ITS PAGE WHILE IT IS OPEN, before anybody has said
// anything too, and in one that is over there is nothing to write to.
// Mutation: draw the box on a meet that is over, or only once it has messages.
test("an open meet's page has a box to message everyone in it, and a closed one's has none", async () => {
  mount({ meet: () => answer() });
  expect(await screen.findByLabelText("Message everyone in the meet")).toBeTruthy();
  cleanup();

  mount({ meet: () => answer({ meet: meet(closedBy("pm")), messages: [message(1, "Friday?")] }) });
  expect(await screen.findByText("Friday?")).toBeTruthy();
  expect(screen.queryByLabelText("Message everyone in the meet")).toBeNull();
});

// WHERE THE OUTCOME WAS POSTED IS SAID ONCE IT WAS, by the words the engine
// names the place with. Mutation: draw the place's id, or the line without one.
test("the outcome says where it was posted, once it was", async () => {
  const closed = withOutcome(["pm", "swe", "cto"], closedBy(""));
  mount({ meet: () => answer({ meet: closed }) });
  await outcomeCard();
  expect(screen.queryByText(/Posted on/)).toBeNull();
  cleanup();

  const posted = { ...closed, outcome_posted: { kind: "work_item", id: "t-7", text: "ENG-7" } };
  mount({ meet: () => answer({ meet: posted }) });
  expect((await screen.findByText(/Posted on/)).textContent).toBe("Posted on Task: ENG-7.");
});

// A RUN IS ITS SEAT AND ITS TURN: one of the caller's own runs (`pm/t-9`) is
// named as its seat, with a link to the run's transcript, wherever a key names
// it, and its row says it is another run of that seat.
// Mutation: draw a key through the seat's name alone, or link the run column
// by the participant's turn alone, and a case fails.
test("a run of the caller's seat is its seat with a link to its run", async () => {
  const run = {
    ...meet().participants[0]!,
    seat: "pm",
    run: "t-9",
    needed: true,
    turn_id: "",
    launch_id: "",
  };
  mount({
    meet: () =>
      answer({
        meet: meet({
          participants: [meet().participants[0]!, run],
          outcome: { seq: 1, by: "pm/t-9", at: "2026-12-20T10:02:00Z" },
          ...closedBy("pm/t-9"),
        }),
        messages: [
          { ...message(1, "The rollback is merged."), from: "pm/t-9", to: ["swe", "pm/t-9"] },
        ],
      }),
  });
  expect((await screen.findAllByText("The rollback is merged.")).length).toBeGreaterThan(0);
  const runPage = "#/live/turns/t-9?tab=transcript";
  const named = screen.getAllByRole("link", { name: "its run" });
  // The message's writer and one it is to; then the meet's closer, among those not done,
  // and as the outcome's writer.
  expect(named.map((a) => a.getAttribute("href"))).toEqual(Array(5).fill(runPage));
  const row = screen.getByRole("link", { name: "pm’s transcript, another of its runs" });
  expect(row.getAttribute("href")).toBe(runPage);
  expect(screen.getByText("another run")).toBeTruthy();
  expect(screen.queryByText(/pm\/t-9/)).toBeNull();
});

// A CUT LISTING SAYS SO on every count. Mutation: drop the `cut` branch of a
// stat's sub-line, and a page of the newest meets reads as the whole record.
test("the list's counts say when the list is cut", async () => {
  mount(
    { meets: () => ({ meets: [meet()], available: true, state: "all", truncated: true }) },
    <Meets />,
  );
  expect(await screen.findByText("of the most recent")).toBeTruthy();
  expect(screen.getByText("across the most recent meets only")).toBeTruthy();
});

test("the list reads again on a live row of any meet", async () => {
  const store = mount(
    { meets: () => ({ meets: [meet()], available: true, state: "all", truncated: false }) },
    <Meets />,
  );
  expect(await screen.findByText("Settle the launch date")).toBeTruthy();
  expect(reads("meets")).toBe(1);
  await act(async () => store.applyEvent(liveRow("r-1", OTHER) as never));
  await waitFor(() => expect(reads("meets")).toBe(2));
});
