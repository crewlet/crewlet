/**
 * A choice that approves one exact thing (ADR-0125) is sent from under the
 * whole question: off a list, which draws its headline, it opens the question
 * first, and every other answer goes at once.
 */

import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";
import { AskList } from "./DecisionRow.tsx";
import { useConnection, useOrg } from "~/lib/store-hooks.ts";
import { useViewer, type ViewerState } from "~/lib/viewer.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";
import { withDerived } from "~/test/org.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import type { WorkAskRow } from "~/protocol/index.ts";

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

const QUESTION = "May sre run a command on api-1 as ops?";
const COMMAND = "sh -s -- --every-node";
// LONGER THAN A SCREEN, its last line the one that matters.
const STDIN = [
  ...Array.from({ length: 150 }, (_, i) => `echo "step ${i + 1}"`),
  "systemctl restart api",
].join("\n");
const ASKED = [
  "sre asks to run this command on the server `api-1` (10.0.0.7, port 22) as `ops`, once.",
  "**Command**",
  `\`\`\`text\n${COMMAND}\n\`\`\``,
  "**Standard input**",
  `\`\`\`text\n${STDIN}\n\`\`\``,
  "**Reason given**",
  "The api is stuck after the deploy.",
].join("\n\n");

/** The ask as a list's row carries it. */
function ask(over: Partial<WorkAskRow> = {}): WorkAskRow {
  return {
    id: "t-1",
    key: "OPS-7",
    project: "OPS",
    title: "The api answers 502",
    type: "task",
    status: "in_progress",
    comment: "c-1",
    asked_by: "sre",
    asked_at: "2031-04-17T09:00:00Z",
    body: ASKED,
    open: true,
    decision: {
      question: QUESTION,
      options: [
        { id: "run", label: "Run it once", detail: "Runs the command quoted above once." },
        { id: "not-now", label: "Not now" },
      ],
      recommended: "run",
      role: "approver",
    },
    act: { kind: "ssh_operate", approve: "run" },
    ...over,
  } as WorkAskRow;
}

let sent: Record<string, unknown>[];
/** Every comment write answered as the engine answers one it refused, or, by default, took. */
let refused: boolean;

beforeEach(() => {
  sent = [];
  refused = false;
  vi.mocked(useViewer).mockReturnValue(JANE);
  vi.mocked(useConnection).mockReturnValue({ connected: true, accessRefused: null } as never);
  vi.mocked(useOrg).mockReturnValue(
    withDerived({
      name: "Nimbus",
      roles: [{ name: "SRE", handle: "sre", kind: "agent" }],
    }) as never,
  );
  vi.stubGlobal(
    "fetch",
    vi.fn(async (_url: string, init: RequestInit) => {
      sent.push((JSON.parse(init.body as string) as { args: Record<string, unknown> }).args);
      return refused
        ? new Response(JSON.stringify({ error: "unauthorized" }), {
            status: 403,
            headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
          })
        : new Response(
            JSON.stringify({ outcome: "applied", position: "CREWLET_TRACKER_LOG@1:3" }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
    }),
  );
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function mount(row: WorkAskRow) {
  render(
    <ToastProvider>
      <LayerHost>
        <AskList
          rows={[row]}
          decider={{ handle: "jane" }}
          now={Date.parse("2031-04-17T10:00:00Z")}
        />
      </LayerHost>
    </ToastProvider>,
  );
}

const press = async (
  name: string | RegExp,
  within_ = screen as Pick<typeof screen, "getByRole">,
) => {
  fireEvent.click(within_.getByRole("button", { name }));
  await afterMicrotasks();
};
const review = () => screen.getByRole("dialog", { name: QUESTION });
const blocks = (root: HTMLElement) =>
  [...root.querySelectorAll(".exact-text")].map((pre) => pre.textContent);

// Mutation: send the approving choice from the row, or fold what the review
// draws, and this goes red.
test("the approving choice opens the whole question, and is sent from under it", async () => {
  mount(ask());
  expect(document.body.textContent).not.toContain(COMMAND);
  expect(screen.queryByRole("button", { name: "Accept" })).toBeNull();

  await press("Review and accept");
  expect(sent).toEqual([]);
  expect(blocks(review())).toEqual([COMMAND, STDIN]);
  expect(review().textContent).toContain("The api is stuck after the deploy.");

  await press("Run it once", within(review()));
  expect(sent).toEqual([{ item: "OPS-7", answers: "c-1", choice: "run" }]);
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(document.querySelector(".decision-answered")?.textContent).toContain("Run it once");
});

// Mutation: review only the recommended option's Accept, and Send approves
// from the open list.
test("chosen among the open options, it is reviewed first too", async () => {
  mount(ask());
  await press("Change");
  await press("Review and send");
  expect(sent).toEqual([]);
  expect(blocks(review())).toEqual([COMMAND, STDIN]);
  // LEFT UNSENT, the question still waits.
  await press("Cancel", within(review()));
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(sent).toEqual([]);
});

// THE ASKER MAY RECOMMEND ANOTHER OPTION than the one that approves. Mutation: take the
// recommended one for it, and the command is approved from the row.
test("the option that approves is the act's, whichever is recommended", async () => {
  mount(ask({ decision: { ...ask().decision!, recommended: "not-now" } }));
  await press("Change");
  fireEvent.click(screen.getByRole("radio", { name: /Run it once/ }));
  await press("Review and send");
  expect(sent).toEqual([]);
  expect(blocks(review())).toEqual([COMMAND, STDIN]);
  await press("Cancel", within(review()));

  cleanup();
  mount(ask({ decision: { ...ask().decision!, recommended: "not-now" } }));
  await press("Accept");
  expect(sent).toEqual([{ item: "OPS-7", answers: "c-1", choice: "not-now" }]);
});

// Mutation: review every option of an ask that carries an act, and "Not now"
// waits behind a dialog.
test("an answer that approves nothing goes at once", async () => {
  mount(ask());
  await press("Change");
  fireEvent.click(screen.getByRole("radio", { name: /Not now/ }));
  await press("Send");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(sent).toEqual([{ item: "OPS-7", answers: "c-1", choice: "not-now" }]);
  cleanup();

  mount(ask());
  await press("Change");
  fireEvent.click(screen.getByRole("radio", { name: /Something else/ }));
  fireEvent.change(screen.getByRole("textbox", { name: "Something else" }), {
    target: { value: "Drain the node first." },
  });
  await press("Send");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(sent[1]).toEqual({ item: "OPS-7", answers: "c-1", body: "Drain the node first." });
  cleanup();

  // THE SAME OPTIONS WITH NO ACT approve nothing by themselves.
  const { act: _, ...plain } = ask();
  mount(plain);
  await press("Accept");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(sent[2]).toEqual({ item: "OPS-7", answers: "c-1", choice: "run" });
});

// Mutation: close the review on a refusal, and the press seems to have sent it.
test("a refused choice keeps the question open with the refusal in view", async () => {
  refused = true;
  mount(ask());
  await press("Review and accept");
  await press("Run it once", within(review()));
  expect(sent).toHaveLength(1);
  expect(within(review()).getByRole("alert").textContent).not.toBe("");
  expect(blocks(review())).toEqual([COMMAND, STDIN]);
});

// A LIST MAY LEAVE A QUESTION'S WORDS OUT to stay short. Mutation: offer the
// choice under an empty review, and it approves what nobody was shown.
test("a question whose words the list left out is answered where they are shown", async () => {
  mount(ask({ body: "", body_not_included: "9000 bytes, left out" }));
  await press("Review and accept");
  expect(within(review()).queryByRole("button", { name: "Run it once" })).toBeNull();
  expect(
    within(review()).getByRole("link", { name: "Open it in the Inbox" }).getAttribute("href"),
  ).toBe("#/inbox/ask/c-1");
  expect(sent).toEqual([]);
});
