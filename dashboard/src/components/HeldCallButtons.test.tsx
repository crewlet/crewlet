import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { ToastProvider } from "@crewlethq/ui";

import { HeldCallButtons } from "./HeldCallButtons.tsx";
import { answerHeldCall, readHeldCall } from "~/lib/heldCall.ts";
import { RestError } from "~/protocol/rest.ts";
import { afterMicrotasks } from "~/test/settle.ts";

vi.mock("~/lib/heldCall.ts", async (actual) => ({
  ...(await actual<typeof import("~/lib/heldCall.ts")>()),
  answerHeldCall: vi.fn(async () => ({ outcome: "pending" })),
  readHeldCall: vi.fn(async () => ({
    id: "h1",
    question: "May sre run a command on api-1 as crewlet-ops?",
    arguments: { host: "api-1", command: "sudo sh -s", stdin: "echo one\necho two\n" },
    arguments_sha256: "ab".repeat(32),
    card: null,
  })),
}));

vi.mock("~/lib/useWriteAccess.ts", () => ({
  useAnswerHold: () => "Only the seat's lead answers this.",
}));

afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

/** What the review shows of the call's arguments (`ExactText.tsx`). */
const shown = () => document.querySelector(".exact-text")?.textContent;

// AN OPERATE CALL IS ALLOWED ONCE ONLY AFTER IT IS READ WHOLE: it offers no
// Always allow, its approvers are decided by the engine rather than held here,
// and Allow once opens the whole call and answers with the digest it showed.
test("an operate call is allowed once only after it is read whole", async () => {
  render(
    <ToastProvider>
      <HeldCallButtons id="h1" seat="sre" fixed approvers="ssh" />
    </ToastProvider>,
  );
  expect(screen.queryByText("Always allow")).toBeNull();
  const review = screen.getByText("Review and allow once").closest("button");
  expect(review?.disabled || review?.getAttribute("aria-disabled") === "true").toBe(false);
  fireEvent.click(review as HTMLButtonElement);
  await waitFor(() => expect(readHeldCall).toHaveBeenCalledWith("h1", expect.any(AbortSignal)));
  await waitFor(() => expect(shown()).toContain("echo two"));
  fireEvent.click(screen.getByRole("button", { name: "Allow once" }));
  await waitFor(() => expect(answerHeldCall).toHaveBeenCalledWith("h1", "once", "ab".repeat(32)));
});

// NOTHING OF THE CALL IS HIDDEN FROM WHOEVER ALLOWS IT, so the review draws
// exactly what the server is handed (`ExactText.tsx`). Mutation: draw the
// arguments as any other text, and a sign that nobody sees is drawn as nothing.
test("the review draws the call's arguments exactly", async () => {
  const args = { host: "api-1", command: "sh -s", stdin: "echo on\u{200b}e\n\u{202e}echo two\n" };
  vi.mocked(readHeldCall).mockResolvedValueOnce({
    id: "h1",
    server: "ssh",
    tool: "ssh_operate",
    seat: "sre",
    turn_id: "t-1",
    launch_id: "l-1",
    question: "May sre run a command on api-1 as crewlet-ops?",
    context: "",
    arguments: args,
    arguments_sha256: "ef".repeat(32),
    card: null,
  });
  render(
    <ToastProvider>
      <HeldCallButtons id="h1" seat="sre" fixed approvers="ssh" act="ssh_operate" />
    </ToastProvider>,
  );
  fireEvent.click(screen.getByText("Review and allow once").closest("button") as HTMLElement);
  const dialog = await screen.findByRole("dialog", { name: "Review the call" });
  await waitFor(() => expect(shown()).toBe(JSON.stringify(args, null, 2)));
  const marks = [...dialog.querySelectorAll<HTMLElement>("[data-says]")];
  expect(marks.map((mark) => mark.dataset.says)).toEqual(["\\u200b", "\\u202e"]);
});

// ANY OTHER HELD CALL KEEPS ITS THREE ANSWERS, held to the seat's rule.
test("any other held call keeps its three answers", () => {
  render(
    <ToastProvider>
      <HeldCallButtons id="h2" seat="swe" />
    </ToastProvider>,
  );
  expect(screen.getByText("Always allow")).toBeTruthy();
  const once = screen.getByText("Allow once").closest("button");
  expect(once?.disabled || once?.getAttribute("aria-disabled") === "true").toBe(true);
});

// A MERGE IS REVIEWED AS ITS REQUEST: read whole like any fixed call and
// answered with the digest shown, its values drawn as text rather than JSON.
// Mutation: draw a merge's arguments through the JSON block, and this is red.
test("a merge's review reads as the merge, and Allow once names what was shown", async () => {
  vi.mocked(readHeldCall).mockResolvedValueOnce({
    id: "h3",
    server: "crewlet",
    tool: "ask_to_merge",
    seat: "sre",
    turn_id: "t-3",
    launch_id: "l-3",
    question: "May sre merge web!42 at 4f1c2a9b7e3d?",
    context: "",
    arguments: {
      change: "web!42",
      head: "4f1c2a9b7e3d5f60718293a4b5c6d7e8f9012345",
      method: "squash",
      reason: "**urgent** [see](https://evil.example)",
    },
    arguments_sha256: "cd".repeat(32),
    card: null,
  });
  render(
    <ToastProvider>
      <HeldCallButtons id="h3" seat="sre" fixed approvers="release" act="pr_merge" />
    </ToastProvider>,
  );
  fireEvent.click(screen.getByText("Review and allow once").closest("button") as HTMLElement);
  const dialog = await screen.findByRole("dialog", { name: "Review the merge" });
  expect(within(dialog).getByText("One squashed commit")).toBeTruthy();
  expect(within(dialog).getByText("**urgent** [see](https://evil.example)")).toBeTruthy();
  expect(dialog.querySelector("a, strong, pre")).toBeNull();
  fireEvent.click(within(dialog).getByRole("button", { name: "Allow once" }));
  await waitFor(() => expect(answerHeldCall).toHaveBeenCalledWith("h3", "once", "cd".repeat(32)));
});

// A CALL REFUSED FOR NOW is read again once the wait the engine named is out,
// the dialog still reading meanwhile; read once, it said the refusal and Allow
// once stayed off until it was closed and opened again. Mutation: read it once.
test("a call the engine refused naming a wait is read again once it is out", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  vi.mocked(readHeldCall).mockClear();
  vi.mocked(readHeldCall).mockRejectedValueOnce(
    new RestError(503, { error: "unavailable", message: "Not yet." }, 2, true),
  );
  render(
    <ToastProvider>
      <HeldCallButtons id="h1" seat="sre" fixed approvers="ssh" />
    </ToastProvider>,
  );
  fireEvent.click(screen.getByText("Review and allow once").closest("button") as HTMLElement);
  await afterMicrotasks();
  expect(screen.getByText("Reading the call.")).toBeTruthy();
  await act(() => vi.advanceTimersByTimeAsync(1_999));
  expect(readHeldCall).toHaveBeenCalledTimes(1);
  expect(screen.getByText("Reading the call.")).toBeTruthy();
  await act(() => vi.advanceTimersByTimeAsync(1));
  await afterMicrotasks();
  expect(readHeldCall).toHaveBeenCalledTimes(2);
  expect(shown()).toContain("echo two");
});
