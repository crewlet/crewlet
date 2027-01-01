/**
 * "Not yet" on an ask (ADR-0122): a typed phrase becomes the one day the
 * dialog shows, a day outside tomorrow to 90 days ahead is never sent, and the
 * answer is one write naming the ask, with `later` alone.
 */

import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";
import { laterBlocked, laterDay } from "./AskLater.tsx";
import { AnswerAsk, type AskAnswer } from "./answers.tsx";
import { useConnection, useOrg } from "~/lib/store-hooks.ts";
import { useViewer, type ViewerState } from "~/lib/viewer.ts";
import { withDerived } from "~/test/org.ts";

vi.mock("~/lib/store-hooks.ts", () => ({
  useConnection: vi.fn(),
  useOrg: vi.fn(),
  useClient: vi.fn(),
}));
vi.mock("~/lib/viewer.ts", () => ({ useViewer: vi.fn() }));

const JANE = {
  login: "founder",
  grants: ["worklet"],
  worklet: true,
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  acts: ["comment_on_work_item"],
  kind: "human",
  loading: false,
  configWriter: true,
  configManagedBy: [],
} as unknown as ViewerState;

// A Thursday.
const TODAY = "2031-04-17";

describe("laterDay", () => {
  test.each([
    ["tomorrow", "2031-04-18"],
    ["Tomorrow ", "2031-04-18"],
    ["next week", "2031-04-21"],
    ["monday", "2031-04-21"],
    ["thu", "2031-04-24"],
    ["in 3 days", "2031-04-20"],
    ["+3d", "2031-04-20"],
    ["2 weeks", "2031-05-01"],
    ["2031-05-02", "2031-05-02"],
    ["someday", ""],
    ["2031-02-30", ""],
  ])("%s is %s", (phrase, day) => {
    expect(laterDay(phrase, TODAY)).toBe(day);
  });

  test("only tomorrow to 90 days ahead may be sent", () => {
    expect(laterBlocked("2031-04-18", TODAY)).toBeUndefined();
    expect(laterBlocked("2031-07-16", TODAY)).toBeUndefined();
    expect(laterBlocked("2031-07-17", TODAY)).toMatch(/within 90 days/);
    expect(laterBlocked(TODAY, TODAY)).toMatch(/after today/);
    expect(laterBlocked("", TODAY)).toMatch(/Type a date/);
  });
});

let sent: Record<string, unknown>[];

beforeEach(() => {
  sent = [];
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date(`${TODAY}T10:00:00Z`));
  vi.mocked(useViewer).mockReturnValue(JANE);
  vi.mocked(useConnection).mockReturnValue({ connected: true, accessRefused: null } as never);
  vi.mocked(useOrg).mockReturnValue(
    withDerived({
      name: "Nimbus",
      roles: [{ name: "Release", handle: "release", kind: "agent" }],
    }) as never,
  );
  vi.stubGlobal(
    "fetch",
    vi.fn(async (_url: string, init: RequestInit) => {
      sent.push((JSON.parse(init.body as string) as { args: Record<string, unknown> }).args);
      return new Response(
        JSON.stringify({ outcome: "applied", position: "CREWLET_TRACKER_LOG@1:3" }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      );
    }),
  );
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

function mount(onAnswered: (a: AskAnswer) => void) {
  render(
    <ToastProvider>
      <LayerHost>
        <AnswerAsk
          item="ENG-52"
          comment="c-31"
          asker="Release"
          askedBy="release"
          act={undefined}
          body=""
          options={[
            { id: "verified", label: "Verified, upload the build" },
            { id: "review", label: "Still under review" },
          ]}
          recommended="verified"
          open={false}
          onOpenChange={() => {}}
          onAnswered={onAnswered}
          layout="buttons"
        />
      </LayerHost>
    </ToastProvider>,
  );
}

test("Not yet sends one answer naming the ask, with the day shown and the reason", async () => {
  const answered = vi.fn();
  mount(answered);
  fireEvent.click(screen.getByRole("button", { name: /Not yet/ }));
  fireEvent.click(await screen.findByRole("menuitem", { name: "Type when…" }));
  fireEvent.change(screen.getByLabelText("When"), { target: { value: "monday" } });
  expect(screen.getByText("Apr 21, 2031").parentElement?.textContent).toBe(
    "Check back on Apr 21, 2031",
  );
  fireEvent.change(screen.getByLabelText("Reason (optional)"), {
    target: { value: "Play is still reviewing the account" },
  });
  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: "Put off" }));
  });
  await waitFor(() => expect(sent).toHaveLength(1));
  expect(sent[0]).toEqual({
    item: "ENG-52",
    answers: "c-31",
    later: { until: "2031-04-21", reason: "Play is still reviewing the account" },
  });
  expect(answered).toHaveBeenCalledWith({
    kind: "later",
    until: "2031-04-21",
    reason: "Play is still reviewing the account",
  });
});

test("a phrase naming no day, or a day past 90, sends nothing", async () => {
  mount(() => {});
  fireEvent.click(screen.getByRole("button", { name: /Not yet/ }));
  fireEvent.click(await screen.findByRole("menuitem", { name: "Type when…" }));
  for (const phrase of ["someday", "100 days"]) {
    fireEvent.change(screen.getByLabelText("When"), { target: { value: phrase } });
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Put off" }));
    });
  }
  expect(sent).toHaveLength(0);
});
