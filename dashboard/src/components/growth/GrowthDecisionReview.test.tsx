/**
 * A held growth call is decided on its card: Allow once names the digest of
 * what was shown, either answer carries the person's note, and a refused
 * answer is said on the card while the call still waits.
 */

import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { ToastProvider } from "@crewlethq/ui";

import type { DelegatedAct } from "~/contract/delegated.ts";
import type { GrowthCard } from "~/contract/growth.ts";
import { buildPageView } from "~/app/assistant/view.ts";
import { HeldCallButtons } from "~/components/HeldCallButtons.tsx";
import { answerHeldCall, readHeldCall } from "~/lib/heldCall.ts";
import { RestError } from "~/protocol/index.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { GrowthDecision, GrowthDecisionReview } from "./GrowthDecisionReview.tsx";

/**
 * The engine's refusal, under its mark, as the held call's REST routes reject
 * with it: its words in `detail`.
 */
const refused = (status: number, code: string, detail: string) =>
  new RestError(status, { error: code, detail }, null, true);

/** The engine refusing a read for now, naming two seconds to wait. */
const refusedForNow = () =>
  new RestError(503, { error: "unavailable", detail: "Not yet." }, 2, true);

const CARD: GrowthCard = {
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
  money: null,
  findings: [],
  reason: "Spent out by noon.",
  lapses_at: new Date(Date.now() + 3_600_000).toISOString(),
  moved: false,
  other_open_asks: 0,
  sends: [],
  files: [],
};

const WHOLE = {
  id: "h1",
  server: "crewlet",
  tool: "acme_ads_raise_budget",
  seat: "growth",
  turn_id: "t",
  launch_id: "l",
  question: "Raise the daily budget of Spring sale?",
  context: "",
  arguments: { campaign: "1", amount: "60.00" },
  arguments_sha256: "ef".repeat(32),
  card: CARD as GrowthCard | null,
};

vi.mock("~/lib/heldCall.ts", async (actual) => ({
  ...(await actual<typeof import("~/lib/heldCall.ts")>()),
  answerHeldCall: vi.fn(async () => ({ outcome: "pending" })),
  readHeldCall: vi.fn(async () => WHOLE),
}));

vi.mock("~/lib/useWriteAccess.ts", () => ({ useAnswerHold: () => undefined }));

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.mocked(answerHeldCall).mockClear();
  vi.mocked(readHeldCall).mockClear();
});

// THE PRIMARY ARMS ON THE CASE'S CLOCK: it takes no pointer for a moment
// after it appears (the kit's ProposalCard, `data-arming`), so the case runs
// that moment out and presses it armed, as a pointer can, rather than
// sleeping past it. Mutation: send Allow once without the digest of what was
// shown, and the answer names none.
test("allow once names the digest of what was shown, and carries the note back to the agent", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  const onAnswered = vi.fn();
  render(<GrowthDecisionReview id="h1" onClose={() => {}} onAnswered={onAnswered} />);
  await afterMicrotasks();
  fireEvent.change(screen.getByRole("textbox", { name: /Note to the agent/ }), {
    target: { value: "Once only." },
  });
  const allow = screen.getByRole("button", { name: "Allow once" });
  expect(allow.hasAttribute("data-arming")).toBe(true);
  await act(() => vi.runOnlyPendingTimersAsync());
  expect(allow.hasAttribute("data-arming")).toBe(false);
  fireEvent.click(allow);
  await afterMicrotasks();
  expect(answerHeldCall).toHaveBeenCalledWith("h1", "once", "ef".repeat(32), "Once only.");
  expect(onAnswered).toHaveBeenCalledWith(expect.stringMatching(/^Allowed once/), true);
});

test("deny names no digest and still carries the note", async () => {
  render(<GrowthDecisionReview id="h1" onClose={() => {}} onAnswered={() => {}} />);
  await screen.findByText("Raise the daily budget of Spring sale?");
  fireEvent.change(screen.getByRole("textbox", { name: /Note to the agent/ }), {
    target: { value: "Not this week." },
  });
  fireEvent.click(screen.getByRole("button", { name: "Deny" }));
  await waitFor(() =>
    expect(answerHeldCall).toHaveBeenCalledWith("h1", "deny", undefined, "Not this week."),
  );
});

test("a refused answer is said on the card, which still waits", async () => {
  vi.mocked(answerHeldCall).mockRejectedValueOnce(
    refused(409, "conflict", "The budget moved since this was asked."),
  );
  const onClose = vi.fn();
  render(<GrowthDecisionReview id="h1" onClose={onClose} onAnswered={() => {}} />);
  await screen.findByText("Raise the daily budget of Spring sale?");
  fireEvent.click(screen.getByRole("button", { name: "Deny" }));
  expect(await screen.findByText(/The budget moved since this was asked/)).toBeTruthy();
  expect(onClose).not.toHaveBeenCalled();
  expect(screen.getByRole("button", { name: "Deny" })).toBeTruthy();
});

test("a held growth call offers its card to decide on, never Always allow", async () => {
  render(
    <ToastProvider>
      <HeldCallButtons
        id="h1"
        seat="growth"
        fixed
        approvers="admin"
        act={"spend" as DelegatedAct}
      />
    </ToastProvider>,
  );
  expect(screen.queryByRole("button", { name: "Always allow" })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Review and decide" }));
  expect(await screen.findByText("Raise the daily budget of Spring sale?")).toBeTruthy();
  expect(readHeldCall).toHaveBeenCalledWith("h1", expect.any(AbortSignal));
});

test("a call whose card could not be read is decided on the call itself, Deny included", async () => {
  vi.mocked(readHeldCall).mockResolvedValueOnce({ ...WHOLE, card: null });
  render(<GrowthDecision id="h1" onAnswered={() => {}} />);
  expect(await screen.findByText(/this ask comes without its card/)).toBeTruthy();
  expect(screen.getByText("Raise the daily budget of Spring sale?")).toBeTruthy();
  // Every argument, whole: the code block colours the JSON in parts.
  expect(document.body.textContent).toContain('"amount": "60.00"');
  fireEvent.click(screen.getByRole("button", { name: "Allow once" }));
  await waitFor(() =>
    expect(answerHeldCall).toHaveBeenCalledWith("h1", "once", "ef".repeat(32), ""),
  );
  expect(screen.getByRole("button", { name: "Deny" })).toBeTruthy();
});

test("a denial on its way holds Allow once with what is happening, never Applying", async () => {
  let settle = () => {};
  vi.mocked(answerHeldCall).mockImplementationOnce(
    () => new Promise((resolve) => (settle = () => resolve({ outcome: "pending" } as never))),
  );
  render(<GrowthDecision id="h1" onAnswered={() => {}} />);
  await screen.findByText("Raise the daily budget of Spring sale?");
  fireEvent.click(screen.getByRole("button", { name: "Deny" }));
  expect((await screen.findAllByText("Sending your denial.")).length).toBeGreaterThan(0);
  expect(screen.queryByText("Applying")).toBeNull();
  // A second press while the first is on its way sends nothing more.
  fireEvent.click(screen.getByRole("button", { name: "Deny" }));
  expect(answerHeldCall).toHaveBeenCalledTimes(1);
  settle();
});

test("a refused answer reads the call again, so the card says where it stands", async () => {
  vi.mocked(answerHeldCall).mockRejectedValueOnce(refused(409, "conflict", "The call moved."));
  vi.mocked(readHeldCall)
    .mockResolvedValueOnce(WHOLE)
    .mockResolvedValueOnce({ ...WHOLE, card: { ...CARD, moved: true } });
  render(<GrowthDecision id="h1" onAnswered={() => {}} />);
  await screen.findByText("Raise the daily budget of Spring sale?");
  fireEvent.click(screen.getByRole("button", { name: "Deny" }));
  await waitFor(() => expect(readHeldCall).toHaveBeenCalledTimes(2));
  // A moved target runs nothing if allowed: Allow once is held with why, and Deny stays.
  expect((await screen.findAllByText(/moved since the agent asked/)).length).toBeGreaterThan(0);
  expect(screen.getByRole("button", { name: "Allow once" }).getAttribute("aria-disabled")).toBe(
    "true",
  );
  fireEvent.click(screen.getByRole("button", { name: "Deny" }));
  await waitFor(() => expect(answerHeldCall).toHaveBeenLastCalledWith("h1", "deny", undefined, ""));
});

test("a call that cannot be read again after a refusal keeps its card, and says both", async () => {
  vi.mocked(answerHeldCall).mockRejectedValueOnce(refused(409, "conflict", "The call moved."));
  vi.mocked(readHeldCall)
    .mockResolvedValueOnce(WHOLE)
    .mockRejectedValueOnce(refused(503, "unavailable", "The runs could not be read; try again."));
  render(<GrowthDecision id="h1" onAnswered={() => {}} />);
  await screen.findByText("Raise the daily budget of Spring sale?");
  fireEvent.click(screen.getByRole("button", { name: "Deny" }));
  expect(await screen.findByText(/The call moved\./)).toBeTruthy();
  expect(
    await screen.findByText(/could not be read again: The runs could not be read/),
  ).toBeTruthy();
  expect(screen.getByRole("button", { name: "Deny" })).toBeTruthy();
});

test("the next held call opens fresh, never with the last one's note", async () => {
  const { rerender } = render(<GrowthDecision id="h1" onAnswered={() => {}} />);
  await screen.findByText("Raise the daily budget of Spring sale?");
  fireEvent.change(screen.getByRole("textbox", { name: /Note to the agent/ }), {
    target: { value: "For the last one." },
  });
  rerender(<GrowthDecision id="h2" onAnswered={() => {}} />);
  await waitFor(() => expect(readHeldCall).toHaveBeenLastCalledWith("h2", expect.any(AbortSignal)));
  const note = await screen.findByRole("textbox", { name: /Note to the agent/ });
  expect((note as HTMLTextAreaElement).value).toBe("");
});

// A CALL REFUSED FOR NOW is read again once the wait the engine named is out,
// the card reading meanwhile; read once, the card said the refusal and could
// not be decided until it was opened again. Mutation: read it once.
test("a call the engine refused naming a wait is read again once it is out", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  vi.mocked(readHeldCall).mockRejectedValueOnce(refusedForNow());
  render(<GrowthDecision id="h1" onAnswered={() => {}} />);
  await afterMicrotasks();
  expect(screen.getByText("Reading the call.")).toBeTruthy();
  await act(() => vi.advanceTimersByTimeAsync(1_999));
  expect(readHeldCall).toHaveBeenCalledTimes(1);
  expect(screen.getByText("Reading the call.")).toBeTruthy();
  await act(() => vi.advanceTimersByTimeAsync(1));
  await afterMicrotasks();
  expect(readHeldCall).toHaveBeenCalledTimes(2);
  expect(screen.getByText("Raise the daily budget of Spring sale?")).toBeTruthy();
});

// THE READ AFTER A REFUSED ANSWER, refused for now, is made again once the
// wait is out, the card kept and nothing said of it meanwhile; the next
// refusal's read ends it, so an older answer never lands over a newer one.
// Mutation: read it once, or leave the last read running beside the next.
test("a call read again after a refused answer waits out a wait the engine named, ended by the next read", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  vi.mocked(answerHeldCall)
    .mockRejectedValueOnce(refused(409, "conflict", "The call moved."))
    .mockRejectedValueOnce(refused(409, "conflict", "The call moved."));
  vi.mocked(readHeldCall)
    .mockResolvedValueOnce(WHOLE)
    .mockRejectedValueOnce(refusedForNow())
    .mockRejectedValueOnce(refusedForNow())
    .mockResolvedValueOnce({ ...WHOLE, card: { ...CARD, moved: true } });
  render(<GrowthDecision id="h1" onAnswered={() => {}} />);
  await afterMicrotasks();
  fireEvent.click(screen.getByRole("button", { name: "Deny" }));
  await afterMicrotasks();
  expect(readHeldCall).toHaveBeenCalledTimes(2);
  await act(() => vi.advanceTimersByTimeAsync(1_000));
  fireEvent.click(screen.getByRole("button", { name: "Deny" }));
  await afterMicrotasks();
  expect(readHeldCall).toHaveBeenCalledTimes(3);
  await act(() => vi.advanceTimersByTimeAsync(1_999));
  expect(readHeldCall).toHaveBeenCalledTimes(3);
  expect(screen.queryByText(/could not be read again/)).toBeNull();
  await act(() => vi.advanceTimersByTimeAsync(1));
  await afterMicrotasks();
  expect(readHeldCall).toHaveBeenCalledTimes(4);
  expect(screen.getAllByText(/moved since the agent asked/).length).toBeGreaterThan(0);
});

// ASK CREWLET READS NO EMAIL, and the card of a call that a run holding one
// wants to make can repeat it. A decision row opens the card in a dialog, which
// is drawn outside the row, so the dialog is marked itself.
// Mutation: open the card from its buttons without the mark.
test("the card of a call out of an email is told to its person and not to Ask Crewlet", async () => {
  for (const emails of ["written", undefined]) {
    render(
      <ToastProvider>
        <HeldCallButtons id="h1" seat="growth" act="spend" emails={emails} />
      </ToastProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Review and decide" }));
    expect(await screen.findByText("Raise the daily budget")).toBeTruthy();
    const told = JSON.stringify(buildPageView(document.body));
    expect(told.includes("Raise the daily budget"), told).toBe(!emails);
    expect(told).toContain("An agent asks");
    cleanup();
  }
});
