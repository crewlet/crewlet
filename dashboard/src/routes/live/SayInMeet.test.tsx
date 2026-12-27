/**
 * What a person writes to a meet: sent to everyone in it as they wrote it, kept until the
 * engine took it, and never lost to a meet that ended while they were writing.
 */

import { Announcer } from "@crewlethq/ui";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { SayInMeet } from "./SayInMeet.tsx";
import { Router } from "~/app/router.tsx";
import { MEET_MESSAGE_MAX_RUNES } from "~/contract/meet.ts";
import { useAct, type Act } from "~/lib/useAct.ts";
import type { ActResult } from "~/protocol/act.ts";
import type { MeetRow } from "~/protocol/index.ts";
import { WithClient, namedClient } from "~/test/namedRefs.tsx";

vi.mock("~/lib/useAct.ts", () => ({ useAct: vi.fn() }));
// Only the box's dictation asks who reads: what may be sent is `useAct`'s, above.
vi.mock("~/lib/viewer.ts", () => ({ useViewer: () => ({ admin: false }) }));

const ID = "6f1d2c3b-0a9e-4c8d-9b7a-1e2f3a4b5c6d";

const MEET: MeetRow = {
  id: ID,
  summary: "Settle the launch date",
  work: { kind: "work_item", id: "0198-task", text: "ENG-287" },
  depth: 1,
  caller: { seat: "pm", turn_id: "t-1", launch_id: "l-1", works_for: "founder" },
  participants: [],
  status: "open",
  budget: 16,
  used: 2,
  closed_by: "",
  close_reason: "",
  opened_at: "2026-12-20T10:00:00Z",
  last_at: "2026-12-20T10:02:00Z",
  closed_at: "",
};

const LANDED: ActResult = {
  kind: "pending",
  tool: "steer_meet",
  opId: "op-1",
  position: null,
  domain: null,
  receipt: {},
  caveats: [],
};

/** The press each case watches, answering `result` once it is asked. */
let run: ReturnType<typeof vi.fn>;

function answering(result: () => Promise<ActResult>): void {
  run = vi.fn(result);
  vi.mocked(useAct).mockReturnValue({
    access: { can: true, as: "ada", acts: ["steer_meet"] },
    busy: false,
    refusal: null,
    run,
    retry: vi.fn(),
    dismiss: vi.fn(),
  } as unknown as Act<"steer_meet"> as never);
}

beforeEach(() => answering(() => Promise.resolve(LANDED)));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const { client } = namedClient();
const drawn = (meet: MeetRow) => (
  <Router>
    <WithClient client={client}>
      <SayInMeet meet={meet} />
      <Announcer />
    </WithClient>
  </Router>
);

const box = () => screen.getByLabelText<HTMLTextAreaElement>("Message everyone in the meet");
const send = () => screen.getByRole("button", { name: "Send" });
const write = (words: string) => fireEvent.change(box(), { target: { value: words } });

// Mutation: send the words untrimmed or to another meet, or leave them in the box once the
// engine took them, and this goes red.
test("a message is sent to everyone in this meet, and leaves the box once the engine took it", async () => {
  render(drawn(MEET));
  write("  use staging ");
  fireEvent.click(send());
  expect(run).toHaveBeenCalledExactlyOnceWith(
    { meet_id: ID, message: "use staging" },
    expect.objectContaining({ done: "Sent your message to the meet" }),
  );
  const label = run.mock.calls[0]![1] as { landed: () => string };
  expect(label.landed()).toBe("Each agent reads it at its next step.");
  await waitFor(() => expect(box().value).toBe(""));
});

// Mutation: empty the box on whatever came back, and a refused message is lost.
test.each(["refused", "unknown"] as const)(
  "a message whose answer is %s stays in the box",
  async (kind) => {
    const answer = Promise.resolve({ kind } as unknown as ActResult);
    answering(() => answer);
    render(drawn(MEET));
    write("use staging");
    await act(async () => {
      fireEvent.click(send());
      await answer;
    });
    expect(run).toHaveBeenCalledOnce();
    expect(box().value).toBe("use staging");
  },
);

// Mutation: empty the box of whatever is in it, and the words typed meanwhile go with those
// that were sent.
test("what is typed while a message is on its way stays", async () => {
  let land = (_: ActResult) => {};
  const answer = new Promise<ActResult>((resolve) => (land = resolve));
  answering(() => answer);
  render(drawn(MEET));
  write("use staging");
  fireEvent.click(send());
  write("use staging, not production");
  await act(async () => {
    land(LANDED);
    await answer;
  });
  expect(box().value).toBe("use staging, not production");
});

// A MEET ENDS WITHOUT ASKING WHOEVER IS WRITING TO IT, so what they wrote is kept, read only,
// with where to write it instead; an empty box has nothing to keep and goes.
//
// Mutation: draw the box only while the meet is open, and the words go with it.
test("a meet that ends keeps what somebody was writing, and an empty box goes", async () => {
  const over: MeetRow = { ...MEET, status: "closed", closed_at: "2026-12-20T10:05:00Z" };
  const view = render(drawn(MEET));
  write("use staging");
  view.rerender(drawn(over));
  expect(box().value).toBe("use staging");
  expect(box().readOnly).toBe(true);
  expect(send().getAttribute("aria-disabled")).toBe("true");
  expect(screen.getByText(/The meet ended before you sent this/).textContent).toContain(
    "Write it on Task: ENG-287 instead.",
  );
  cleanup();

  render(drawn(over));
  expect(screen.queryByLabelText("Message everyone in the meet")).toBeNull();
});

// THE BOUND IS THE ENGINE'S, IN CHARACTERS: a message past it is held whole, never cut, and
// one at it is sent, an emoji counting as the one character the engine counts.
//
// Mutation: count the string's length, or cut what is typed at the bound.
test("a message past the bound waits to be shortened, whole", () => {
  render(drawn(MEET));
  const long = "a".repeat(MEET_MESSAGE_MAX_RUNES + 1);
  write(long);
  expect(send().getAttribute("aria-disabled")).toBe("true");
  expect(send().getAttribute("title")).toBe(
    `A message is at most ${MEET_MESSAGE_MAX_RUNES} characters.`,
  );
  expect(box().value).toBe(long);
  write("🚀".repeat(MEET_MESSAGE_MAX_RUNES));
  expect(send().getAttribute("aria-disabled")).not.toBe("true");
});
