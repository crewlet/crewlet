/**
 * The thinking indicator is the turn's live line: the Assistant's mark after
 * everything the turn has drawn, saying Thinking or the running step, and the
 * mark alone while the answer's words arrive. No caret is drawn in the words,
 * and the run chip is drawn from the first step, closed while the turn runs.
 */

import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import type { AssistantCardEvent } from "~/contract/assistant.ts";
import { Router } from "~/app/router.tsx";
import type { CardHandlers } from "./blocks.tsx";
import { mentionsOf, readsOf } from "./mentions.ts";
import { CUT_LINE, PLAN_ASKED_LINE, Thread } from "./Thread.tsx";
import { EMPTY, type TurnView } from "./turn.ts";
import { expectConsole } from "~/test/console.ts";

// THE READS AN ANSWER WORKS OUT, counted: the real ones, through a spy.
vi.mock("./mentions.ts", async (importOriginal) => {
  const real = await importOriginal<typeof import("./mentions.ts")>();
  return { ...real, readsOf: vi.fn(real.readsOf), mentionsOf: vi.fn(real.mentionsOf) };
});

// THE CARDS A CASE BREAKS, by id: the real card drawer for every other.
const broken = vi.hoisted(() => new Set<string>());
vi.mock("./blocks.tsx", async (importOriginal) => {
  const real = await importOriginal<typeof import("./blocks.tsx")>();
  return {
    ...real,
    CardBlock: (props: Parameters<typeof real.CardBlock>[0]) => {
      if (broken.has(props.event.card_id)) throw new Error("a card this build cannot draw");
      return real.CardBlock(props);
    },
  };
});

afterEach(() => {
  cleanup();
  broken.clear();
});

const on: CardHandlers = {
  approve: () => {},
  decline: () => {},
  prepareAgain: () => {},
  openHere: () => {},
  ask: () => {},
  undo: () => {},
};

const turn: TurnView = {
  key: "k",
  id: "t",
  phase: "thinking",
  seq: 1,
  question: "Which agents spent the most?",
  page: null,
  attachments: [],
  askedAt: "2026-10-24T09:41:00Z",
  answeredAt: null,
  stepsDone: 0,
  steps: [],
  replies: [],
  cards: [],
  proposals: {},
  actions: [],
  actionStates: {},
  done: null,
  error: null,
  refusal: null,
  stopping: false,
};

const card: AssistantCardEvent = {
  card_id: "c",
  message_id: "m",
  card: {
    type: "entity",
    entity: { kind: "task", id: "FAIR-1", title: "Settle-up algorithm" },
  },
} as AssistantCardEvent;

/** The indicator, its status line, and a caret, as the design system draws them. */
const INDICATOR = ".crewlet-thinking";
const STATUS = ".crewlet-thinking__status";
const ELAPSED = ".crewlet-thinking__elapsed";
const CARET = ".crewlet-prose--streaming";

const running = {
  step_id: "s",
  index: 1,
  tool: "list_agents",
  label: "Listing the agents",
  state: "running" as const,
  started_at: "2026-10-24T09:41:00Z",
};

function draw(t: TurnView, retryDisabledReason?: string, deleted = false) {
  return render(
    <Router>
      <Thread
        view={{ ...EMPTY, id: "c1", turns: [t], deleted }}
        now={Date.parse("2026-10-24T09:41:02Z")}
        on={on}
        opened={new Set()}
        onRetry={() => {}}
        retryDisabledReason={retryDisabledReason}
        onReconnect={() => {}}
      />
    </Router>,
  );
}

test("says Thinking once, with no run chip and no placeholder, before the first step", () => {
  const { container } = draw(turn);
  expect(container.querySelector(STATUS)!.textContent).toBe("Thinking");
  expect(container.querySelector(ELAPSED)!.textContent).toBe("2s");
  expect(container.querySelector('[class*="crewlet-skeleton"]')).toBeNull();
  expect(container.querySelector(".crewlet-run-chip")).toBeNull();
  // Announced once, through the indicator's own status region.
  expect(screen.getAllByRole("status").map((s) => s.textContent)).toEqual(["Thinking"]);
});

test("says the running step, under a run chip that stays closed while it runs", () => {
  const { container } = draw({ ...turn, phase: "working", steps: [running] });
  expect(container.querySelector(STATUS)!.textContent).toBe("Listing the agents");
  const chip = container.querySelector(".crewlet-run-chip")!;
  expect(chip.querySelector("[aria-expanded]")!.getAttribute("aria-expanded")).toBe("false");
});

test("stands after a card a read built, rather than going", () => {
  const { container } = draw({ ...turn, cards: [card] });
  expect(screen.getByText("Settle-up algorithm")).toBeTruthy();
  const indicator = container.querySelector(INDICATOR)!;
  const drawn = screen.getByText("Settle-up algorithm");
  expect(drawn.compareDocumentPosition(indicator) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
});

// THE CARET IS GONE: it stood on a line of its own after the last block, and
// alone above the cards of a silent round. The mark stands after the words,
// saying the answer is still being written and for how long.
test("says Answering after a streaming answer, and draws no caret in it", () => {
  const { container } = draw({
    ...turn,
    phase: "working",
    replies: [
      { id: "m0", text: "" },
      { id: "m", text: "Both of your agents are idle.\n\n- pm\n- engineer" },
    ],
  });
  expect(container.querySelector(CARET)).toBeNull();
  expect(container.querySelector(INDICATOR)).not.toBeNull();
  expect(container.querySelector(STATUS)!.textContent).toBe("Answering");
  expect(container.querySelector(ELAPSED)!.textContent).toBe("2s");
  const words = screen.getByText(/Both of your agents are idle/);
  expect(
    words.compareDocumentPosition(container.querySelector(INDICATOR)!) &
      Node.DOCUMENT_POSITION_FOLLOWING,
  ).toBeTruthy();
});

// A TICK CHANGES THE NUMBER ALONE: the words' line is the same node from one
// second to the next, so its fade and its shimmer never start again, and the
// time is its own part. Mutation: put the time back into the status words,
// and the line is a new node every second.
test("the clock's tick keeps the status line's node and changes only the time", () => {
  const streaming: TurnView = {
    ...turn,
    phase: "working",
    replies: [{ id: "m", text: "Both of your agents are idle." }],
  };
  const at = (now: string) => (
    <Router>
      <Thread
        view={{ ...EMPTY, id: "c1", turns: [streaming] }}
        now={Date.parse(now)}
        on={on}
        opened={new Set()}
        onRetry={() => {}}
        onReconnect={() => {}}
      />
    </Router>
  );
  const { container, rerender } = render(at("2026-10-24T09:41:07Z"));
  const status = container.querySelector(STATUS)!;
  const elapsed = container.querySelector(ELAPSED)!;
  expect([status.textContent, elapsed.textContent]).toEqual(["Answering", "7s"]);
  rerender(at("2026-10-24T09:41:08Z"));
  expect(container.querySelector(STATUS)).toBe(status);
  expect(container.querySelector(ELAPSED)).toBe(elapsed);
  expect([status.textContent, elapsed.textContent]).toEqual(["Answering", "8s"]);
});

test("goes once the turn waits on the person or has ended", () => {
  for (const phase of ["awaiting_approval", "completed", "stopped"] as const) {
    const { container, unmount } = draw({ ...turn, phase });
    expect(container.querySelector(INDICATOR), phase).toBeNull();
    unmount();
  }
});

test("a run that took no step has no count and nothing to open", () => {
  const { container } = draw({
    ...turn,
    phase: "completed",
    done: { state: "completed", duration_ms: 1000, steps: 0 },
    replies: [{ id: "m", text: "Nothing to look up." }],
  });
  expect(container.textContent).not.toContain("0 steps");
  expect(container.querySelector("[aria-expanded]")).toBeNull();
});

const failed = (error: NonNullable<TurnView["error"]>): TurnView => ({
  ...turn,
  phase: "failed",
  done: { state: "failed", duration_ms: 1000, steps: 0 },
  error,
});

// A MODEL FAILURE IS TOLD IN THE ENGINE'S WORDS, with its hint, and Try again
// waits on what must change first: Send's own reason holds it off.
test("a signed-out model says so with its hint, and Try again waits until it is signed in", () => {
  draw(
    failed({
      code: "model_signed_out",
      message: "Ask Crewlet's model is signed out, so it cannot answer.",
      hint: "Ask an administrator to sign Ask Crewlet's model in again.",
      retryable: false,
    }),
    "Ask Crewlet's model is signed out",
  );
  expect(screen.getByText("Ask Crewlet's model is signed out, so it cannot answer.")).toBeTruthy();
  expect(document.body.textContent).toContain(
    "Ask an administrator to sign Ask Crewlet's model in again.",
  );
  expect(screen.getByRole("button", { name: /Try again/ }).getAttribute("aria-disabled")).toBe(
    "true",
  );
});

// A FAILED TURN READ BACK FROM ITS TRANSCRIPT carries its code's sentence and
// no word on whether waiting helps; it is still asked again with one press.
// Mutation: gate Try again on `retryable` and a reloaded failure offers none.
test("a failed turn read back from its transcript offers Try again, which asks the same question", () => {
  const asked: string[] = [];
  render(
    <Router>
      <Thread
        view={{
          ...EMPTY,
          id: "c1",
          turns: [
            failed({
              code: "model_unavailable",
              message: "Ask Crewlet's model did not answer.",
              retryable: false,
            }),
          ],
        }}
        now={Date.parse("2026-10-24T09:41:02Z")}
        on={on}
        opened={new Set()}
        onRetry={(text) => asked.push(text)}
        onReconnect={() => {}}
      />
    </Router>,
  );
  fireEvent.click(screen.getByRole("button", { name: "Try again" }));
  expect(asked).toEqual(["Which agents spent the most?"]);
});

test("a model that took too long offers Try again, held off while Send is", () => {
  const timeout = failed({
    code: "model_timeout",
    message: "Ask Crewlet's model took too long to answer.",
    hint: "Ask again, or ask a narrower question.",
    retryable: true,
  });
  const { unmount } = draw(timeout);
  expect(screen.getByRole("button", { name: "Try again" }).getAttribute("aria-disabled")).not.toBe(
    "true",
  );
  unmount();
  draw(timeout, "Ask Crewlet's model is signed out");
  expect(screen.getByRole("button", { name: /Try again/ }).getAttribute("aria-disabled")).toBe(
    "true",
  );
});

test("a turn stopped before it wrote a word still says how it ended", () => {
  draw({ ...turn, phase: "stopped", replies: [] });
  expect(
    screen.getByText(
      "Stopped. It was stopped before it finished. Nothing changed. Ask again to pick it up where it stopped.",
    ),
  ).toBeTruthy();
});

test("a turn stopped after an empty round says how it ended, the empty prose hidden", () => {
  const { container } = draw({ ...turn, phase: "stopped", replies: [{ id: "m", text: "" }] });
  expect(
    screen.getByText(
      "Stopped. It was stopped before it finished. Nothing changed. Ask again to pick it up where it stopped.",
    ),
  ).toBeTruthy();
  expect(container.querySelectorAll(".crewlet-prose").length).toBe(1);
});

test("a turn that failed before it wrote a word shows its sentence", () => {
  draw({
    ...turn,
    phase: "failed",
    error: {
      code: "model_timeout",
      message: "Ask Crewlet's model took too long to answer.",
      retryable: true,
    },
  });
  expect(screen.getByText("Ask Crewlet's model took too long to answer.")).toBeTruthy();
});

// A SNAPSHOT THAT LEFT PART OF THE TURN OUT SAYS SO where the turn begins,
// right under the question, and a turn drawn whole says nothing.
test("a turn whose snapshot was cut says so under its question, and a whole one does not", () => {
  const { container, unmount } = draw({ ...turn, phase: "completed", cut: true });
  const line = screen.getByText(CUT_LINE);
  const question = screen.getByText(turn.question);
  expect(question.compareDocumentPosition(line) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(line.closest("p")).not.toBeNull();
  expect(container.textContent).toContain("Reopen the conversation");
  unmount();
  draw({ ...turn, phase: "completed" });
  expect(screen.queryByText(CUT_LINE)).toBeNull();
});

// THE PLAN'S OWN QUESTION IS DRAWN AS THE PLAN'S (ADR-0186): it says the plan
// asked it, and is never drawn as the person's words; the person's own
// question is. Mutation: draw the plan's question as the person's, and this
// fails.
test("a question the plan asked is drawn as the plan's, never as the person's", () => {
  const { container, unmount } = draw({
    ...turn,
    phase: "completed",
    asked: { plan_id: "p1", step: "invite", act: "missing" },
  });
  expect(screen.getByText(PLAN_ASKED_LINE)).toBeTruthy();
  expect(container.querySelector(".crewlet-message--self")).toBeNull();
  expect(screen.queryByLabelText("You said")).toBeNull();
  unmount();
  const own = draw({ ...turn, phase: "completed" });
  expect(screen.queryByText(PLAN_ASKED_LINE)).toBeNull();
  expect(own.container.querySelector(".crewlet-message--self")).not.toBeNull();
});

test("a sent question shows the images it carried as chips under its bubble", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(new Uint8Array([137, 80, 78, 71]))),
  );
  vi.stubGlobal(
    "URL",
    Object.assign(URL, { createObjectURL: () => "blob:sent/1", revokeObjectURL: () => {} }),
  );
  const { container } = draw({
    ...turn,
    phase: "completed",
    attachments: [
      {
        file_id: "f1",
        name: "screenshot.png",
        media_type: "image/png",
        size: 4,
        download: "/assistant/conversations/c1/files/f1",
      },
    ],
  });
  const bubble = container.querySelector(".crewlet-message__attachment")!;
  expect(bubble.textContent).toContain("screenshot.png");
  expect(bubble.querySelector("button")).toBeNull();
  await waitFor(() => expect(bubble.querySelector("img")?.getAttribute("src")).toBe("blob:sent/1"));
  vi.unstubAllGlobals();
});

test("an answer works out its reads and mentions once while its words and cards are the same", () => {
  const keyed: AssistantCardEvent = {
    card_id: "k",
    message_id: "m",
    card: {
      type: "entity",
      entity: {
        kind: "task",
        id: "FAIR-1",
        key: "FAIR-1",
        title: "Settle-up algorithm",
        open: { label: "FAIR-1", screen: "item", href: "#/worklet/FAIR-1" },
      },
    },
  } as AssistantCardEvent;
  const answered: TurnView = {
    ...turn,
    phase: "working",
    replies: [{ id: "m", text: "FAIR-1 is next." }],
    cards: [keyed],
  };
  const view = { ...EMPTY, id: "c1", turns: [answered] };
  // THE DRAWER BUILDS ITS HANDLERS INLINE: a fresh object every render.
  const at = (now: string, handlers: CardHandlers) => (
    <Router>
      <Thread
        view={view}
        now={Date.parse(now)}
        on={{ ...handlers }}
        opened={new Set()}
        onRetry={() => {}}
        retryDisabledReason={undefined}
        onReconnect={() => {}}
      />
    </Router>
  );
  const first = { ...on, openHere: vi.fn() };
  const newest = { ...on, openHere: vi.fn() };
  const { rerender } = render(at("2026-10-24T09:41:02Z", first));
  const reads = vi.mocked(readsOf).mock.calls.length;
  const mentions = vi.mocked(mentionsOf).mock.calls.length;
  // THE CLOCK TICKS AND THE HANDLERS ARE REBUILT, the turn does not change:
  // nothing is worked out again.
  rerender(at("2026-10-24T09:41:03Z", first));
  rerender(at("2026-10-24T09:41:04Z", newest));
  expect(vi.mocked(readsOf).mock.calls.length).toBe(reads);
  expect(vi.mocked(mentionsOf).mock.calls.length).toBe(mentions);
  // AND A CHIP RUNS THE NEWEST HANDLER, not the one it was drawn with.
  fireEvent.click(screen.getByRole("button", { name: /FAIR-1/ }));
  fireEvent.click(within(screen.getByRole("dialog")).getByRole("link", { name: "Open FAIR-1" }), {
    button: 0,
  });
  expect(newest.openHere).toHaveBeenCalledOnce();
  expect(first.openHere).not.toHaveBeenCalled();
});

/** A conversation of `turns`, drawn. */
function drawTurns(turns: TurnView[]) {
  return render(
    <Router>
      <Thread
        view={{ ...EMPTY, id: "c1", turns }}
        now={Date.parse("2026-10-24T09:41:05Z")}
        on={on}
        opened={new Set()}
        onRetry={() => {}}
        onReconnect={() => {}}
      />
    </Router>,
  );
}

const keysPage = "https://appstoreconnect.apple.com/access/integrations/api";

/** A goal plan whose one step at the vendor links the key page. */
const keyPlan = {
  card_id: "plan-card",
  message_id: "m1",
  card: {
    type: "plan",
    plan: {
      plan_id: "plan-1",
      source: "goal",
      title: "Give the SRE agent its key",
      from: "Composed by Ask Crewlet",
      revision: 1,
      stopped: false,
      steps: [
        {
          id: "make-key",
          title: "Generate a team key at Apple",
          where: "App Store Connect",
          kind: "outside",
          state: "next",
          outside: {
            integration: "app_store_connect",
            place: "api_keys",
            root: "console",
            path: "access/integrations/api",
            declared: true,
            label: ["App Store Connect", "Integrations"],
            url: keysPage,
            host: "appstoreconnect.apple.com",
          },
        },
      ],
    },
  },
} as AssistantCardEvent;

/** A vendor link card to `url`, on the turn's message `message`. */
const linkTo = (id: string, message: string, url: string) =>
  ({
    card_id: id,
    message_id: message,
    card: {
      type: "open_outside",
      open_outside: {
        integration: "app_store_connect",
        place: "api_keys",
        root: "console",
        path: "access/integrations/api",
        declared: true,
        label: ["App Store Connect", "Integrations"],
        url,
        host: "appstoreconnect.apple.com",
      },
    },
  }) as AssistantCardEvent;

const answered = (key: string, message: string, cards: AssistantCardEvent[]): TurnView => ({
  ...turn,
  key,
  id: key,
  phase: "completed",
  question: `Question ${key}`,
  replies: [{ id: message, text: `Answer ${key}.` }],
  cards,
});

// EVERY LINK CARD THE ENGINE DREW IS DRAWN: the engine alone decides which
// links an answer carries (none for a target the active plan's current step
// carries) and tells the model what is on screen, so a card the model was told
// is shown is never hidden here. Mutation: hide a repeated link, or one the
// plan's step carries, and the count goes down.
test("every link card the engine drew is drawn, repeats included", () => {
  const other = "https://appstoreconnect.apple.com/access/users";
  drawTurns([
    answered("t1", "m0", [linkTo("l0", "m0", other)]),
    answered("t2", "m1", [keyPlan]),
    answered("t3", "m3", [linkTo("l1", "m3", keysPage), linkTo("l2", "m3", other)]),
  ]);
  const hrefs = screen
    .getAllByRole("link", { name: /Open in new tab/ })
    .map((l) => l.getAttribute("href"));
  expect(hrefs.filter((h) => h === other)).toHaveLength(2);
  // THE PLAN STEP'S OWN LINK, and the card the engine drew for it.
  expect(hrefs.filter((h) => h === keysPage)).toHaveLength(2);
});

// A RUN IN THE DESKTOP BROWSER IS ITS STEP'S: the thread draws no bubble and no
// turn for it, and the step draws it, saying how it ended from the plan's
// record alone, never in the run's own words (ADR-0186). Mutation: draw it as
// a turn, or its words in the step, and this fails.
test("a turn worked in the desktop browser is drawn in its plan step, never as a question", () => {
  const run: TurnView = {
    ...answered("t3", "m3", []),
    question: "Do the plan step in my browser.",
    browser: { plan_id: "plan-1", step: "make-key" },
  };
  drawTurns([answered("t2", "m1", [keyPlan]), run]);
  expect(screen.queryByText("Do the plan step in my browser.")).toBeNull();
  expect(screen.queryByText("Answer t3.")).toBeNull();
  expect(screen.getByText("Reading where the step stands…")).toBeTruthy();
});

// A RUN'S OTHER CARDS STAY WHERE THEY CAME: a plan the run revised is the
// plan's newest card, drawn whole, while the earlier one folds. Mutation:
// draw nothing of a run outside its step, and the plan disappears.
test("a plan revision a browser run drew stays in the thread", () => {
  const revised = {
    ...keyPlan,
    card_id: "plan-card-2",
    message_id: "m3",
    card: {
      ...keyPlan.card,
      plan: {
        ...keyPlan.card.plan!,
        revision: 2,
        revised: { reason: "the key is per agent" },
        title: "Give the SRE agent its own key",
      },
    },
  } as AssistantCardEvent;
  const run: TurnView = {
    ...answered("t3", "m3", [revised]),
    browser: { plan_id: "plan-1", step: "make-key" },
  };
  drawTurns([answered("t2", "m1", [keyPlan]), run]);
  expect(screen.getByText("Updated below")).toBeTruthy();
  expect(screen.getByRole("heading", { name: "Give the SRE agent its own key" })).toBeTruthy();
});

// A LIVE RUN THAT ADJUSTED ITS PLAN IS STILL ITS STEP'S (ADR-0186): the
// revision it drew mid-run is the plan's newest card, saying what it was
// updated after and listing every step dropped since the choice with its own
// reason, and the run, waiting on the person, is drawn in the new card's
// step once. Mutation: list only the latest revision's drop, drop a step's
// reason, or tie a run to the card it started under, and this fails.
test("a live run that adjusted its plan is drawn in the revised card's step, with every drop's reason", () => {
  const revised = {
    ...keyPlan,
    card_id: "plan-card-2",
    message_id: "m3",
    card: {
      ...keyPlan.card,
      plan: {
        ...keyPlan.card.plan!,
        revision: 3,
        revised: {
          dropped: [
            { id: "tell", title: "Tell the team", reason: "finding the team told", revision: 2 },
            {
              id: "revoke",
              title: "Revoke the old key",
              reason: "finding it revoked",
              revision: 3,
            },
          ],
          reason: "finding it revoked",
        },
      },
    },
  } as AssistantCardEvent;
  const run: TurnView = {
    ...answered("t3", "m3", [revised]),
    phase: "awaiting_approval",
    replies: [],
    steps: [
      {
        ...running,
        tool: "browser_handoff",
        label: "Your turn in your browser: Sign in to Apple.",
        state: "waiting",
      },
    ],
    browser: { plan_id: "plan-1", step: "make-key" },
  };
  drawTurns([answered("t2", "m1", [keyPlan]), run]);
  expect(screen.getByText("Updated below")).toBeTruthy();
  expect(screen.getByText("Updated after: finding it revoked")).toBeTruthy();
  expect(screen.getByText("Tell the team")).toBeTruthy();
  expect(screen.getByText("after finding the team told")).toBeTruthy();
  expect(screen.getByText("after finding it revoked")).toBeTruthy();
  expect(screen.getAllByText("Sign in to Apple.")).toHaveLength(1);
  const step = screen.getByText("Generate a team key at Apple").closest("li")!;
  expect(within(step).getByText("Sign in to Apple.")).toBeTruthy();
});

// A RECORD A BROWSER RUN READ IS A CHIP, never a card: the run's cards go
// through the answer's own split of reads from cards, as a turn's do, so the
// card drawer is never handed a read (it refuses one, which once took down
// the whole drawer and Ask Crewlet's page). Mutation: draw a run's cards with
// `CardBlock` directly, and its turn draws its failure instead.
test("a record a browser run read is on its Also looked up line, and the run draws", () => {
  const read = {
    card_id: "read-1",
    message_id: "m3",
    card: {
      type: "entity",
      entity: { kind: "task", id: "OPS-7", title: "Rotate the signing key" },
    },
  } as AssistantCardEvent;
  const run: TurnView = {
    ...answered("t3", "m3", [read]),
    browser: { plan_id: "plan-1", step: "make-key" },
  };
  drawTurns([answered("t2", "m1", [keyPlan]), run]);
  const line = screen.getByRole("list", { name: "Also looked up" });
  expect(within(line).getByText("Rotate the signing key")).toBeTruthy();
  expect(screen.queryByRole("alert")).toBeNull();
  expect(screen.getByRole("heading", { name: "Give the SRE agent its key" })).toBeTruthy();
});

/** A notice card `id` on the turn's message `message`. */
const notice = (id: string, message: string, text: string) =>
  ({
    card_id: id,
    message_id: message,
    card: { type: "notice", notice: { tone: "info", text } },
  }) as AssistantCardEvent;

// ONE CARD THAT CANNOT BE DRAWN COSTS ITS OWN TURN: the turn keeps its
// question and says its answer could not be shown, with Try again and the
// details to copy, while every other turn stays drawn. Mutation: take the
// turn's boundary away, and the throw takes the whole thread with it.
test("a card that cannot be drawn costs its own turn, which says so and draws again", () => {
  expectConsole("error", /a card this build cannot draw/);
  broken.add("n2");
  drawTurns([
    answered("t1", "m1", [notice("n1", "m1", "The first answer's notice")]),
    answered("t2", "m2", [notice("n2", "m2", "The second answer's notice")]),
  ]);
  expect(screen.getByText("Answer t1.")).toBeTruthy();
  expect(screen.getByText("The first answer's notice")).toBeTruthy();
  const failed = screen.getByText("This answer could not be shown").closest(".ask-turn")!;
  expect(within(failed as HTMLElement).getByRole("button", { name: "Copy details" })).toBeTruthy();
  expect(screen.getByText("Question t2")).toBeTruthy();

  broken.delete("n2");
  fireEvent.click(within(failed as HTMLElement).getByRole("button", { name: "Try again" }));
  expect(screen.getByText("The second answer's notice")).toBeTruthy();
  expect(screen.queryByText("This answer could not be shown")).toBeNull();
});

// A TURN THAT FAILED IS NO ALERT: a reload of a conversation with several is
// read once, not as a burst of alerts. Mutation: give a turn's fallback the
// alert role, and the thread fires one per turn.
test("turns that cannot be drawn raise no alert", () => {
  expectConsole("error", /a card this build cannot draw/);
  broken.add("n1");
  broken.add("n2");
  drawTurns([
    answered("t1", "m1", [notice("n1", "m1", "The first answer's notice")]),
    answered("t2", "m2", [notice("n2", "m2", "The second answer's notice")]),
  ]);
  expect(screen.getAllByText("This answer could not be shown")).toHaveLength(2);
  expect(screen.queryAllByRole("alert")).toHaveLength(0);
});

// FOCUS LANDS ON THE TURN TRY AGAIN DREW, never on the body: the button that
// held it went with the fallback. Mutation: reset the boundary alone, and
// focus falls to the body.
test("Try again on a turn moves focus to the turn it drew again", () => {
  expectConsole("error", /a card this build cannot draw/);
  broken.add("n2");
  drawTurns([answered("t2", "m2", [notice("n2", "m2", "The second answer's notice")])]);
  const again = screen.getByRole("button", { name: "Try again" });
  again.focus();
  broken.delete("n2");
  fireEvent.click(again);
  const turn = screen.getByText("The second answer's notice").closest(".ask-turn");
  expect(document.activeElement).toBe(turn);
});

// A BROWSER RUN WAITING ON A HAND-OFF NEEDS THE PERSON, never a finished turn
// nor an approval: with no plan in the thread to draw it, its chip says so.
// Mutation: draw a parked browser run as waiting for an approval it has no
// card for, or as done, and this fails.
test("a browser run waiting on a hand-off says it needs the person's input", () => {
  drawTurns([
    {
      ...turn,
      phase: "browsing",
      browser: { plan_id: "plan-elsewhere", step: "make-key" },
      steps: [
        {
          ...running,
          tool: "browser_handoff",
          label: "Your turn in your browser: Sign in to Apple.",
          state: "waiting",
        },
      ],
    },
  ]);
  expect(screen.getAllByText("Needs your input").length).toBeGreaterThan(0);
  expect(screen.queryByText("Waiting for your approval")).toBeNull();
  expect(screen.queryByText(/^Done/)).toBeNull();
});

// A REPLACED PLAN'S RUN KEEPS ITS CHANGE APPROVABLE: no step draws it, so the
// thread does. Mutation: leave a run's proposals to its step whatever its
// plan, and the card is gone.
test("a browser run of a replaced plan keeps its change in the thread", () => {
  const newer = {
    ...keyPlan,
    card_id: "plan-card-2",
    message_id: "m5",
    card: {
      ...keyPlan.card,
      plan: { ...keyPlan.card.plan!, plan_id: "plan-2", title: "A newer plan" },
    },
  } as AssistantCardEvent;
  const change = {
    card_id: "prop-1",
    message_id: "m3",
    card: {
      type: "proposal",
      proposal: {
        proposal_id: "p-run",
        scope: "company",
        tool: "create_task",
        title: "File the follow-up",
        changes: [],
        digest: `sha256:${"0".repeat(64)}`,
        expires_at: "2099-01-01T00:00:00Z",
        state: "proposed",
        approve_label: "Approve",
      },
    },
  } as unknown as AssistantCardEvent;
  const run: TurnView = {
    ...answered("t3", "m3", [change]),
    browser: { plan_id: "plan-1", step: "make-key" },
  };
  drawTurns([answered("t2", "m1", [keyPlan]), run, answered("t5", "m5", [newer])]);
  expect(screen.getByText("Replaced by a newer plan")).toBeTruthy();
  expect(screen.getByText("File the follow-up")).toBeTruthy();
});

// A REPLACED PLAN'S LIVE RUN STILL SAYS THE PERSON'S TURN: no step draws it, so
// the thread draws its hand-off. Mutation: draw only its cards, and the
// hand-off is gone.
test("a live browser run of a replaced plan still shows its hand-off", () => {
  const newer = {
    ...keyPlan,
    card_id: "plan-card-2",
    message_id: "m5",
    card: {
      ...keyPlan.card,
      plan: { ...keyPlan.card.plan!, plan_id: "plan-2", title: "A newer plan" },
    },
  } as AssistantCardEvent;
  const run: TurnView = {
    ...answered("t3", "m3", []),
    phase: "awaiting_approval",
    steps: [
      {
        ...running,
        tool: "browser_handoff",
        label: "Your turn in your browser: Sign in to Apple.",
        state: "waiting",
      },
    ],
    browser: { plan_id: "plan-1", step: "make-key" },
  };
  drawTurns([answered("t2", "m1", [keyPlan]), answered("t5", "m5", [newer]), run]);
  expect(screen.getByText("Replaced by a newer plan")).toBeTruthy();
  expect(screen.getByText("Sign in to Apple.")).toBeTruthy();
});

// A SITE'S RUN OUTSIDE A PLAN IS DRAWN IN ITS TURN as a plan step's run is
// (ADR-0187): what it did, one row per action, with no run chip and no step's
// words. Mutation: draw it as an ordinary turn's chip, and this fails.
test("a site the person allowed is drawn in its turn with what the browser did", () => {
  drawTurns([
    {
      ...turn,
      phase: "browsing",
      steps: [
        {
          ...running,
          step_id: "s-1",
          index: 1,
          tool: "browser_open",
          label: "Asking to use google.com in your browser",
          state: "done",
          summary: "Allowed google.com",
        },
        {
          ...running,
          step_id: "s-2",
          index: 2,
          tool: "browser_read",
          label: "Reading the page",
          state: "done",
          summary: "Read the page",
        },
      ],
    },
  ]);
  fireEvent.click(screen.getByRole("button", { name: /Used the browser \(2 actions\)/ }));
  expect(screen.getByText("Allowed google.com")).toBeTruthy();
  expect(screen.getByText("Read the page")).toBeTruthy();
  expect(screen.queryByText(/Not done in your browser/)).toBeNull();
});

// A SITE'S RUN KEEPS ITS TURN WHOLE: the turn's other steps stay listed, a
// change it prepared is drawn once (in its answer), and only what ran in the
// browser is counted: a site refused before it ran, or declined, is no action.
// Mutation: hide the non-browser steps, draw the change in the run as well,
// or count the refused call, and this fails.
test("a site's run keeps its other steps, draws its change once, and counts what ran", () => {
  const change = {
    card_id: "prop-site",
    message_id: "m-site",
    card: {
      type: "proposal",
      proposal: {
        proposal_id: "p-site",
        scope: "company",
        tool: "create_task",
        title: "File what the page said",
        changes: [],
        digest: `sha256:${"0".repeat(64)}`,
        expires_at: "2099-01-01T00:00:00Z",
        state: "proposed",
        approve_label: "Approve",
      },
    },
  } as unknown as AssistantCardEvent;
  const step = (index: number, tool: string, state: string, summary: string) => ({
    ...running,
    step_id: `s-${index}`,
    index,
    tool,
    label: summary,
    state,
    summary,
  });
  drawTurns([
    {
      ...answered("t-site", "m-site", [change]),
      steps: [
        step(1, "browser_open", "refused", "Not opened: a local name"),
        step(2, "browser_open", "failed", "Not allowed"),
        step(3, "browser_open", "done", "Allowed google.com"),
        step(4, "browser_read", "done", "Read the page"),
        step(5, "read_api", "done", "Read the tasks"),
        step(6, "browser_use_tab", "failed", "Not allowed in front"),
        step(7, "browser_tabs", "done", "Listed the tabs"),
      ],
    } as unknown as TurnView,
  ]);
  expect(screen.getAllByText("File what the page said")).toHaveLength(1);
  fireEvent.click(screen.getByRole("button", { name: /Used the browser \(3 actions\)/ }));
  expect(screen.queryByText("Not allowed")).toBeNull();
  expect(screen.queryByText("Not allowed in front")).toBeNull();
  expect(screen.getByText("Read the tasks", { exact: false })).toBeTruthy();
});

// THE APP ASKING ABOUT A SITE NEEDS THE PERSON: a waiting browser_open, or
// browser_use_tab for the page in front, is "Needs your input" with what to
// answer, never the run at work. Mutation: draw it as "Working in your
// browser", and this fails.
test("a site the app is asking about says it needs the person's input", () => {
  for (const tool of ["browser_open", "browser_use_tab"]) {
    cleanup();
    drawTurns([
      {
        ...turn,
        phase: "browsing",
        steps: [
          {
            ...running,
            tool,
            label: "Asking to use google.com in your browser",
            state: "waiting",
          },
        ],
      },
    ]);
    expect(screen.getAllByText("Needs your input").length, tool).toBeGreaterThan(0);
    expect(screen.getByText("Answer the Crewlet app's question about the site.")).toBeTruthy();
    expect(screen.queryByText("Working in your browser"), tool).toBeNull();
  }
});

// A SITE RUN'S OTHER STEPS SAY NO RUN STATE OF THEIR OWN: while the app asks,
// while the browser works and once it is done, the run's state is said once,
// by the site's run, and their chip counts only themselves. Mutation: build
// their chip from the turn's phase, and it says the run's state a second time.
test("a site run's other steps never say a second run state", () => {
  const read = {
    ...running,
    step_id: "s-r",
    tool: "read_api",
    label: "Read the tasks",
    state: "done" as const,
  };
  const open = (state: "waiting" | "done") => ({
    ...running,
    step_id: "s-o",
    index: 2,
    tool: "browser_open",
    label: "Asking to use google.com in your browser",
    state,
    ...(state === "done" ? { summary: "Allowed google.com" } : {}),
  });
  const page = {
    ...running,
    step_id: "s-p",
    index: 3,
    tool: "browser_read",
    label: "Reading the page",
  };
  const others = () => screen.getByRole("button", { name: /Steps outside the browser/ });

  const view = draw({ ...turn, phase: "browsing", steps: [read, open("waiting")] });
  expect(screen.getAllByText("Needs your input").length).toBeGreaterThan(0);
  expect(screen.queryByText("Working in your browser")).toBeNull();
  expect(others().textContent).toContain("1 step");
  view.unmount();

  const working = draw({ ...turn, phase: "browsing", steps: [read, open("done"), page] });
  expect(screen.getAllByText("Working in your browser")).toHaveLength(1);
  expect(others().textContent).toContain("1 step");
  working.unmount();

  draw({
    ...turn,
    phase: "completed",
    done: { state: "completed", steps: 3, duration_ms: 4000 },
    steps: [read, open("done"), { ...page, state: "done" as const }],
  } as unknown as TurnView);
  expect(others().textContent).toContain("1 step");
  expect(others().textContent).not.toContain("3 steps");
  expect(screen.queryByText(/Done in/)).toBeNull();
});

// AN ENDED TURN'S OTHER STEPS SHOW NO LIVE MARK: a step the turn left running
// or waiting takes the turn's end (stopped, here), never a spinner on a
// turn that is over. Mutation: keep the live mark, and this fails.
test("an ended site run's other steps take the turn's end, never a live mark", () => {
  const read = { ...running, step_id: "s-r", tool: "read_api", label: "Read the tasks" };
  const open = {
    ...running,
    step_id: "s-o",
    index: 2,
    tool: "browser_open",
    label: "Asking to use google.com in your browser",
    state: "done" as const,
    summary: "Allowed google.com",
  };
  draw({ ...turn, phase: "stopped", steps: [read, open] });
  const chip = screen
    .getByRole("button", { name: /Steps outside the browser/ })
    .closest(".crewlet-run-chip");
  expect(chip?.classList.contains("crewlet-run-chip--stopped")).toBe(true);
  expect(chip?.classList.contains("crewlet-run-chip--working")).toBe(false);
});

// A STOP ALWAYS SAYS WHY AND WHAT PICKS IT UP: the person's own Stop, a plan
// that took its step's run back, its conversation's deletion, or, where this
// tab did not send the stop, that it was stopped before it finished; a plan
// step's run is picked up by the step's Try again and any other turn by
// asking again, while nothing picks up a turn of a deleted conversation,
// which takes no more questions, whatever stopped it. Mutations: draw
// "Stopped." with no reason, as it was, or offer a turn of a deleted
// conversation a way on, and this fails.
test("a stopped turn says why it stopped and what picks it up", () => {
  const { unmount } = draw({ ...turn, phase: "stopped", replies: [], stoppedBy: "you" });
  expect(
    screen.getByText(
      "Stopped. You stopped it before it finished. Nothing changed. Ask again to pick it up where it stopped.",
    ),
  ).toBeTruthy();
  unmount();
  const guided = draw({ ...turn, phase: "stopped", replies: [], stoppedBy: "plan_guided" });
  expect(
    screen.getByText(/^Stopped\. You switched to Walk me through it before it finished\./),
  ).toBeTruthy();
  guided.unmount();
  const gone = draw(
    { ...turn, phase: "stopped", replies: [], stoppedBy: "conversation_deleted" },
    undefined,
    true,
  );
  expect(
    screen.getByText("Stopped. Its conversation was deleted before it finished. Nothing changed."),
  ).toBeTruthy();
  gone.unmount();
  draw({ ...turn, phase: "stopped", replies: [], stoppedBy: "you" }, undefined, true);
  expect(
    screen.getByText("Stopped. You stopped it before it finished. Nothing changed."),
  ).toBeTruthy();
});

// A CONVERSATION THAT COULD NOT BE READ AGAIN says so under it, in the words
// its read failed with, while what is drawn may be behind, and says nothing
// once a read answers. Mutation: draw nothing for it, and this fails.
test("a conversation that could not be read again says it may be out of date, in the words its read failed with", () => {
  const full = "This node's state log is full. An administrator frees room before it takes more.";
  const drawn = (behind: string | null) => (
    <Router>
      <Thread
        view={{ ...EMPTY, id: "c1", turns: [turn], behind }}
        now={Date.parse("2026-10-24T09:41:02Z")}
        on={on}
        opened={new Set()}
        onRetry={() => {}}
        onReconnect={() => {}}
      />
    </Router>
  );
  const { rerender } = render(drawn(full));
  expect(screen.getByText("This conversation may be out of date")).toBeTruthy();
  expect(
    screen.getByText(`${full} Open it again from Conversations to see where it stands.`),
  ).toBeTruthy();
  rerender(drawn(null));
  expect(screen.queryByText("This conversation may be out of date")).toBeNull();
});
