/**
 * A press, end to end: what the person is told, and what the screen reads
 * next.
 *
 * WRITES ARE CONFIRMED, NOT OPTIMISTIC — so the case that matters is the whole
 * loop: the change answers with a position, this tab's floor rises to it, and
 * the question on screen is asked again AT that floor, which is what makes the
 * redraw include the press. A hook that toasted "done" and left the screen
 * polling at `stale` would pass every smaller test here.
 */

import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { useState } from "react";
import { ToastProvider } from "@crewlethq/ui";

import { caveatToast, useAct } from "./useAct.ts";
import { useQuery } from "./useQuery.ts";
import { useClient, useConnection } from "./store-hooks.ts";
import { useViewer, type ViewerState } from "./viewer.ts";
import { WriteButton } from "~/components/WriteButton.tsx";
import { session } from "~/protocol/session.ts";
import { CONFIRM_ASKS } from "~/protocol/act.ts";
import { eventually } from "~/test/settle.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";

// NO ORG: the company's services are not known, so every write is the
// engine's to decide, as on a node that has not sent its chart yet.
vi.mock("./store-hooks.ts", () => ({
  useClient: vi.fn(),
  useConnection: vi.fn(),
  useOrg: () => null,
}));
vi.mock("./viewer.ts", () => ({ useViewer: vi.fn() }));

const BOUND: ViewerState = {
  login: "jane.founder",
  grants: ["worklet"],
  admin: false,
  worklet: true,
  doclet: false,
  chatlet: false,
  gitlet: false,
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  acts: ["set_pins", "update_work_item"],
  project: "",
  kind: "human",
  unbound: false,
  anonymous: false,
  loading: false,
  asking: false,
  failed: null,
  failedRefusal: null,
  configWriter: true,
  configManagedBy: [],
  assistant: "no_model",
  assistantModel: null,
  assistantReadsImages: false,
  assistantCanAssign: false,
  chatVendors: [],
};

interface Sent {
  kind: string;
  params: Record<string, unknown>;
}

let sent: Sent[];

beforeEach(() => {
  sent = [];
  vi.mocked(useViewer).mockReturnValue(BOUND);
  vi.mocked(useConnection).mockReturnValue({ connected: true, accessRefused: null } as never);
  vi.mocked(useClient).mockReturnValue({
    socket: {
      query: vi.fn(async (kind: string, params: Record<string, unknown>) => {
        sent.push({ kind, params });
        return { views: [] };
      }),
    },
  } as never);
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

/**
 * A faked clock for a case that asserts something does NOT happen later: a
 * retry, a refusal that clears itself, a press queued for a reconnect. Timers
 * only — the stubbed answers are promises, and `eventually` (Vitest's own
 * wait) keeps the real clock, so a case waits with it rather than with
 * testing-library's, whose timeout this clock would hold back.
 */
function fakeTimers() {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
}

/**
 * Runs every timer pending now on the case's faked clock, inside `act`: what a
 * press or its answer armed to happen later has then happened, so an absence
 * asserted after it holds for good rather than for as long as the case waited.
 */
async function runPendingTimers() {
  await act(() => vi.runOnlyPendingTimersAsync());
}

/** Runs out, on the faked clock, every wait before an unknown answer is asked again. */
async function runOutRechecks() {
  for (let i = 0; i <= CONFIRM_ASKS; i++) await runPendingTimers();
}

/** How many times one press is sent when the engine, each time, could not decide it. */
const SENDS_UNCONFIRMED = 1 + CONFIRM_ASKS;

/** One press as the act route received it: its operation key, and its body. */
interface Post {
  /** The `Idempotency-Key` it carried — the write's identity. */
  opId: string | null;
  args: unknown;
}

/** What one request to the act route carried. */
function received(init: RequestInit): Post {
  return {
    opId: new Headers(init.headers).get("Idempotency-Key"),
    args: (JSON.parse(init.body as string) as { args: unknown }).args,
  };
}

/** The engine's act route, answering every press with `answer`. */
/**
 * The engine's `503` for a write it could not decide, naming the two seconds
 * `authz.RetryUndecidedSeconds` names, as `httpjson.UnknownOutcome` writes it.
 */
function undecided(): Response {
  return new Response(
    JSON.stringify({ tool: "set_pins", error: "unavailable", outcome: "unknown" }),
    {
      status: 503,
      headers: { ...ENGINE_HEADERS, "Content-Type": "application/json", "Retry-After": "2" },
    },
  );
}

function engine(answer: () => Response) {
  const posts: Post[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (_url: string, init: RequestInit) => {
      posts.push(received(init));
      return answer();
    }),
  );
  return posts;
}

const json = (payload: unknown, status: number) =>
  new Response(JSON.stringify(payload), {
    status,
    headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
  });

/** A screen that reads a tracker question and pins a view. */
function Screen() {
  useQuery("work_views", { container: "workspace" });
  const pin = useAct("set_pins");
  return (
    <WriteButton
      write={pin}
      onPress={() => void pin.run({ views: { add: ["v1"] } }, { done: "Pinned Triage" })}
    >
      Pin
    </WriteButton>
  );
}

function mount() {
  return render(
    <ToastProvider>
      <Screen />
    </ToastProvider>,
  );
}

test("an applied press is re-read at the position it landed at, and named in a toast", async () => {
  engine(() =>
    json({ tool: "set_pins", outcome: "applied", position: "CREWLET_TRACKER_LOG@1:900" }, 200),
  );
  mount();
  await waitFor(() => expect(sent).toHaveLength(1));
  // BEFORE ANY WRITE the question names no floor of its own — unless an
  // earlier case in this file raised the tab's, which is exactly what a tab
  // does, so only the next read is asserted on.
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  await waitFor(() => expect(sent).toHaveLength(2));
  expect(sent[1]!.params).toMatchObject({
    container: "workspace",
    read_level: "session",
    min_position: ["CREWLET_TRACKER_LOG@1:900"],
  });
  expect((await screen.findAllByText("Pinned Triage")).length).toBeGreaterThan(0);
});

// A WRITE WITH AN INVERSE OFFERS IT on its toast: Undo runs the press it
// names. Mutation: drop the label's undo from the applied toast, and this fails.
test("an applied press with an undo offers it on its toast", async () => {
  engine(() => json({ tool: "set_pins", outcome: "applied" }, 200));
  const undone = vi.fn();
  function Undoable() {
    const pin = useAct("set_pins");
    return (
      <WriteButton
        write={pin}
        onPress={() =>
          void pin.run({ views: { add: ["v1"] } }, { done: "Pinned Triage", undo: undone })
        }
      >
        Pin
      </WriteButton>
    );
  }
  render(
    <ToastProvider>
      <Undoable />
    </ToastProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  fireEvent.click(await screen.findByRole("button", { name: "Undo" }));
  expect(undone).toHaveBeenCalledTimes(1);
});

test("pending tells the person this node has not applied it, and the reads wait for it", async () => {
  engine(() =>
    json({ tool: "set_pins", outcome: "pending", position: "CREWLET_TRACKER_LOG@1:901" }, 200),
  );
  mount();
  await waitFor(() => expect(sent).toHaveLength(1));
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  expect((await screen.findAllByText(/This node has not applied it yet/)).length).toBeGreaterThan(
    0,
  );
  await waitFor(() => expect(sent).toHaveLength(2));
  expect(sent[1]!.params).toMatchObject({ min_position: ["CREWLET_TRACKER_LOG@1:901"] });
  expect(session.floor("tracker")).toBe("CREWLET_TRACKER_LOG@1:901");
});

// A WRITE WHOSE ANSWER SAYS MORE SAYS IT: a press whose label reads the tool's
// receipt (`landed`) is told in those words — a note the turn reads once its
// question is answered is not "not applied yet" — and the generic sentence
// stands where the receipt says nothing the label can read.
test("a press that reads its receipt is told in the receipt's words", async () => {
  engine(() =>
    json(
      { tool: "set_pins", outcome: "pending", receipt: { reads: "later" }, position: null },
      200,
    ),
  );
  function Said({ landed }: { landed: (receipt: unknown) => string | undefined }) {
    const pin = useAct("set_pins");
    return (
      <WriteButton
        write={pin}
        onPress={() => void pin.run({ views: { add: ["v1"] } }, { done: "Pinned Triage", landed })}
      >
        Pin
      </WriteButton>
    );
  }
  const reading = (receipt: unknown) =>
    (receipt as { reads?: string } | null)?.reads === "later" ? "It is read later." : undefined;
  const view = render(
    <ToastProvider>
      <Said landed={reading} />
    </ToastProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  expect((await screen.findAllByText("It is read later.")).length).toBeGreaterThan(0);
  expect(screen.queryByText(/This node has not applied it yet/)).toBeNull();
  view.unmount();

  render(
    <ToastProvider>
      <Said landed={() => undefined} />
    </ToastProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  expect((await screen.findAllByText(/This node has not applied it yet/)).length).toBeGreaterThan(
    0,
  );
});

// UNKNOWN IS ASKED AGAIN ONLY ON THE ENGINE'S WAIT, and once that is spent a
// Retry the person presses sends the SAME operation key: the engine takes it
// as the write's identity, so the retry is the first attempt again rather than
// a second change.
test("unknown is asked again under its key, then stays on screen with a Retry of the same key", async () => {
  fakeTimers();
  const posts = engine(() => undecided());
  mount();
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  await eventually(() =>
    expect(screen.getAllByText(/Checking that it landed/).length).toBeGreaterThan(0),
  );
  await runOutRechecks();
  await eventually(() =>
    expect(screen.getAllByText(/Could not confirm\. It may have landed/).length).toBeGreaterThan(0),
  );
  expect(screen.queryAllByText(/Checking that it landed/)).toHaveLength(0);
  expect(posts).toHaveLength(SENDS_UNCONFIRMED);
  expect(new Set(posts.map((p) => p.opId)).size).toBe(1);
  // NOTHING MORE ON ITS OWN once the person is told: the Retry is theirs.
  await runPendingTimers();
  expect(posts).toHaveLength(SENDS_UNCONFIRMED);
  fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  await eventually(() => expect(posts.length).toBeGreaterThan(SENDS_UNCONFIRMED));
  await runOutRechecks();
  expect(posts[0]!.opId).toBeTruthy();
  expect(new Set(posts.map((p) => p.opId)).size).toBe(1);

  // AND A NEW PRESS IS A NEW OPERATION, pressed once the retry has answered:
  // a button whose write is still out is busy and takes no press, so pressed
  // a commit early the press went nowhere.
  await eventually(() =>
    expect(screen.getByRole("button", { name: "Pin" }).getAttribute("aria-busy")).toBeNull(),
  );
  const before = posts.length;
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  await eventually(() => expect(posts.length).toBe(before + 1));
  expect(posts[before]!.opId).not.toBe(posts[0]!.opId);
});

// A CHANGE THAT LANDED UNDER A SLOW STORE, first answered unknown, is found
// landed when asked again under its key: its own toast, never a Retry.
// Mutation: return the first unknown from act(), and the warning is drawn.
test("an unknown answer that is found landed becomes the change's toast, with no Retry", async () => {
  fakeTimers();
  const answers = [
    () => undecided(),
    () => undecided(),
    () =>
      json({ tool: "set_pins", outcome: "applied", position: "CREWLET_TRACKER_LOG@1:940" }, 200),
  ];
  const posts: Post[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (_url: string, init: RequestInit) => {
      posts.push(received(init));
      return answers[Math.min(posts.length, answers.length) - 1]!();
    }),
  );
  mount();
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  await eventually(() =>
    expect(screen.getAllByText(/Checking that it landed/).length).toBeGreaterThan(0),
  );
  await runOutRechecks();
  await eventually(() => expect(screen.getAllByText("Pinned Triage").length).toBeGreaterThan(0));
  expect(posts).toHaveLength(3);
  expect(new Set(posts.map((p) => p.opId)).size).toBe(1);
  expect(screen.queryAllByText(/Checking that it landed/)).toHaveLength(0);
  expect(screen.queryAllByText(/Could not confirm/)).toHaveLength(0);
  expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
  expect(session.floor("tracker")).toBe("CREWLET_TRACKER_LOG@1:940");
});

/** Two presses of one control, each pinning a different view. */
function TwoPresses() {
  const pin = useAct("set_pins");
  return (
    <>
      <WriteButton
        write={pin}
        onPress={() => void pin.run({ views: { add: ["va"] } }, { done: "Pinned A" })}
      >
        Pin A
      </WriteButton>
      <WriteButton
        write={pin}
        onPress={() => void pin.run({ views: { add: ["vb"] } }, { done: "Pinned B" })}
      >
        Pin B
      </WriteButton>
    </>
  );
}

// A TOAST'S RETRY IS BOUND TO ITS OWN PRESS. The toast stays while the person
// goes on working, so a Retry that read "the last press" when clicked sent
// whatever was pressed since — another change, under another operation key —
// and the press the toast was about was never retried at all.
test("an unknown press's Retry sends that press, whatever was pressed since", async () => {
  fakeTimers();
  const posts: Post[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (_url: string, init: RequestInit) => {
      posts.push(received(init));
      // PIN A IS NEVER CONFIRMED until the person retries it; Pin B lands.
      const pinA = JSON.stringify(received(init).args).includes("va");
      if (pinA && posts.length === 1) return new Response("bad gateway", { status: 502 });
      return json(
        {
          tool: "set_pins",
          outcome: "applied",
          position: `CREWLET_TRACKER_LOG@1:95${posts.length}`,
        },
        200,
      );
    }),
  );
  render(
    <ToastProvider>
      <TwoPresses />
    </ToastProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "Pin A" }));
  await eventually(() => expect(posts.length).toBe(1));
  await runOutRechecks();
  await eventually(() =>
    expect(screen.getAllByText(/Could not confirm\. It may have landed/).length).toBeGreaterThan(0),
  );
  await eventually(() =>
    expect(screen.getByRole("button", { name: "Pin B" }).getAttribute("aria-busy")).toBeNull(),
  );
  fireEvent.click(screen.getByRole("button", { name: "Pin B" }));
  await eventually(() => expect(screen.getAllByText("Pinned B").length).toBeGreaterThan(0));
  const before = posts.length;

  fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  await eventually(() => expect(posts.length).toBe(before + 1));
  expect(posts[before]).toEqual(posts[0]);
  expect(posts[before]!.args).toEqual({ views: { add: ["va"] } });
});

// AN ANSWERED CHANGE SETTLES ITS UNKNOWN: a press that came back unknown and
// the same change pressed again and landed left the warning on screen, its
// Retry offering to send what was already decided. A lost answer names no
// wait, so it is told at once, never checked on a timer of the client's own.
// Mutations: keep the toast, and the warning outlives the answer; ask a lost
// answer again on a wait of the client's own, and it is sent more than once.
test("an unknown toast goes once the same change is pressed again and lands", async () => {
  fakeTimers();
  const posts: Post[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (_url: string, init: RequestInit) => {
      posts.push(received(init));
      if (posts.length === 1) return Promise.reject(new TypeError("Failed to fetch"));
      return json(
        { tool: "set_pins", outcome: "applied", position: "CREWLET_TRACKER_LOG@1:960" },
        200,
      );
    }),
  );
  render(
    <ToastProvider>
      <TwoPresses />
    </ToastProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "Pin A" }));
  await eventually(() => expect(posts.length).toBe(1));
  await eventually(() =>
    expect(screen.getAllByText(/Could not confirm\. It may have landed/).length).toBeGreaterThan(0),
  );
  await runOutRechecks();
  expect(posts, "a lost answer sent again on a wait the engine never named").toHaveLength(1);
  expect(screen.queryAllByText(/Checking that it landed/)).toHaveLength(0);
  // SAID FOR A PERSON: the reason first, the change as a statement, and none
  // of the browser's transport words.
  const said = document.body.textContent ?? "";
  expect(said).toContain(
    "The connection dropped before the engine answered. The change: Pinned A.",
  );
  expect(said).not.toContain("Failed to fetch");
  await eventually(() =>
    expect(screen.getByRole("button", { name: "Pin A" }).getAttribute("aria-busy")).toBeNull(),
  );
  fireEvent.click(screen.getByRole("button", { name: "Pin A" }));
  await eventually(() => expect(posts).toHaveLength(2));
  await eventually(() => expect(screen.getAllByText("Pinned A").length).toBeGreaterThan(0));
  await eventually(() => expect(screen.queryAllByText(/Could not confirm/)).toHaveLength(0));
  expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
});

// A REFUSAL OUTLASTS THE TOAST: it is drawn beside the control that caused it
// and stays until the next press, because a sentence naming the field that
// was wrong is gone from a toast before it has been read.
test("a refusal is drawn beside the control and stays until the next press", async () => {
  fakeTimers();
  engine(() =>
    json({ error: "invalid", tool: "set_pins", detail: "views: v9 is not a view" }, 422),
  );
  mount();
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  const refusal = () => document.querySelector(".crewlet-refusal-strip");
  await eventually(() => expect(refusal()?.textContent).toContain("views: v9 is not a view"));
  expect(refusal()?.getAttribute("role")).toBe("alert");
  await runPendingTimers();
  expect(refusal()?.textContent).toContain("views: v9 is not a view");
});

// A REFUSAL IS DRAWN IN A PERSON'S WORDS (ADR-0060): the engine's detail is a
// sentence written for whoever pressed, drawn as plain text with no value
// marked in it; and a refusal nobody worded for a person carries no detail,
// so its code's own sentence is what is drawn.
test("a refusal is drawn in the person's words, or in its code's own sentence", async () => {
  const person =
    "That choice is not one of this decision's options. Pick one of the options shown, or answer in words.";
  engine(() => json({ error: "invalid", tool: "set_pins", detail: person }, 422));
  mount();
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  const refusal = () => document.querySelector(".crewlet-refusal-strip");
  await waitFor(() => expect(refusal()?.textContent).toContain(person));
  expect(refusal()?.querySelector("code")).toBeNull();
  cleanup();

  const floor =
    "That change was refused, and nothing was written. Check what was entered, then try again.";
  engine(() => json({ error: "invalid", tool: "set_pins", message: floor }, 422));
  mount();
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  await waitFor(() => expect(refusal()?.textContent).toContain(floor));
});

/** A screen that pins a view and reads back the refusal its press came to. */
function Refused({ onRefusal }: { onRefusal: (r: unknown) => void }) {
  const pin = useAct("set_pins");
  onRefusal(pin.refusal);
  return (
    <WriteButton
      write={pin}
      onPress={() => void pin.run({ views: { add: ["v1"] } }, { done: "Pinned Triage" })}
    >
      Pin
    </WriteButton>
  );
}

// A REFUSAL ON AUTHORITY SAYS WHAT WOULD CHANGE IT: the grants the engine's
// deciding rule would have admitted this person on travel from the act
// transport's refused arm onto the hook's refusal, and the control draws
// them. Dropped on the way, the person was told "you do not hold what this
// change needs" and never what that was.
test("a refusal on authority carries the grants the engine named, and draws them", async () => {
  engine(() =>
    json(
      {
        error: "unauthorized",
        tool: "set_pins",
        reason: "needs access this person does not hold",
        grants: ["worklet"],
      },
      403,
    ),
  );
  let seen: unknown = null;
  render(
    <ToastProvider>
      <Refused onRefusal={(r) => (seen = r)} />
    </ToastProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  const refusal = () => document.querySelector(".crewlet-refusal-strip");
  await waitFor(() => expect(refusal()).not.toBeNull());
  expect(seen).toMatchObject({ grants: ["worklet"] });
  expect(refusal()?.textContent).toContain("You need Worklet access for this. Ask an admin.");
});

// AND A REFUSAL THAT IS NOT ON AUTHORITY NAMES NONE, rather than a grant
// nobody asked for: the control's "Needs …" line is for authority alone.
test("a refusal that is not on authority carries no grants", async () => {
  engine(() =>
    json({ error: "invalid", tool: "set_pins", detail: "views: v9 is not a view" }, 422),
  );
  let seen: unknown = null;
  render(
    <ToastProvider>
      <Refused onRefusal={(r) => (seen = r)} />
    </ToastProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  await waitFor(() => expect(document.querySelector(".crewlet-refusal-strip")).not.toBeNull());
  expect(seen).toMatchObject({ grants: [] });
  expect(document.querySelector(".crewlet-refusal-strip")?.textContent).not.toContain("Needs");
});

// OFFLINE IS DISABLED, NEVER QUEUED.
test("offline, the press sends nothing and says why", async () => {
  fakeTimers();
  vi.mocked(useConnection).mockReturnValue({ connected: false, accessRefused: null } as never);
  const posts = engine(() => json({}, 200));
  mount();
  const button = screen.getByRole("button", { name: "Pin" });
  expect(button.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(button);
  await runPendingTimers();
  expect(posts).toHaveLength(0);
  expect(document.body.textContent).toContain("Offline");
});

/** A press whose outcome the caller draws itself, abandonable through a signal. */
function Quiet({ signal, onResult }: { signal?: AbortSignal; onResult: (r: unknown) => void }) {
  const pin = useAct("set_pins");
  return (
    <button
      onClick={() =>
        void pin
          .run({ views: { add: ["v1"] } }, { done: "Pinned Triage", quiet: true }, { signal })
          .then(onResult)
      }
    >
      Quiet
    </button>
  );
}

// A QUIET PRESS IS DRAWN BY ITS CALLER — the palette's answer, over which a
// toast saying "Answered" would be the same fact twice — and resolves with the
// outcome for it to draw.
test("a quiet press raises no toast, and hands its caller the outcome", async () => {
  engine(() =>
    json({ tool: "set_pins", outcome: "applied", position: "CREWLET_TRACKER_LOG@1:950" }, 200),
  );
  const got = vi.fn();
  render(
    <ToastProvider>
      <Quiet onResult={got} />
    </ToastProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "Quiet" }));
  await waitFor(() => expect(got).toHaveBeenCalled());
  expect(got.mock.calls[0]![0]).toMatchObject({ kind: "applied" });
  expect(screen.queryByText("Pinned Triage")).toBeNull();
});

// AN ABANDONED PRESS IS NOT AN ANSWER: a later question superseded it, so it
// reports nothing and resolves with null rather than rejecting.
test("an abandoned press resolves with null and reports nothing", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(
      (_url: string, init: RequestInit) =>
        new Promise((_, reject) => {
          init.signal?.addEventListener("abort", () =>
            reject(new DOMException("aborted", "AbortError")),
          );
        }),
    ),
  );
  const controller = new AbortController();
  const got = vi.fn();
  render(
    <ToastProvider>
      <Quiet signal={controller.signal} onResult={got} />
    </ToastProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "Quiet" }));
  controller.abort();
  await waitFor(() => expect(got).toHaveBeenCalledWith(null));
  expect(screen.queryByText(/Could not confirm/)).toBeNull();
});

/** Two presses through `run`, the second naming the first's operation key. */
function Repeat({ onResult }: { onResult: (r: unknown) => void }) {
  const pin = useAct("set_pins");
  const [first, setFirst] = useState("");
  return (
    <>
      <button
        onClick={() =>
          void pin
            .run({ views: { add: ["v1"] } }, { done: "Pinned", quiet: true })
            .then((r) => setFirst(r?.opId ?? ""))
        }
      >
        First
      </button>
      <button
        onClick={() =>
          void pin
            .run({ views: { add: ["v1"] } }, { done: "Pinned", quiet: true }, { opId: first })
            .then(onResult)
        }
      >
        Again
      </button>
    </>
  );
}

// A CALLER THAT KEEPS ITS OWN PRESSES REPEATS ONE UNDER ITS KEY. The chat
// outbox holds a row per message nobody answered for, each with a Retry of its
// own, so the hook's one held refusal cannot be what a retry reads — and a
// retry sent under a fresh key is a second message rather than the first again.
test("a press naming an earlier press's operation key is that press again", async () => {
  fakeTimers();
  const posts = engine(() => undecided());
  const got = vi.fn();
  render(
    <ToastProvider>
      <Repeat onResult={got} />
    </ToastProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "First" }));
  await eventually(() => expect(posts).toHaveLength(1));
  await runOutRechecks();
  await eventually(() => expect(posts).toHaveLength(SENDS_UNCONFIRMED));
  fireEvent.click(screen.getByRole("button", { name: "Again" }));
  await eventually(() => expect(posts.length).toBeGreaterThan(SENDS_UNCONFIRMED));
  await runOutRechecks();
  await eventually(() => expect(got).toHaveBeenCalled());
  expect(posts).toHaveLength(2 * SENDS_UNCONFIRMED);
  expect(posts[0]!.opId).toBeTruthy();
  expect(new Set(posts.map((p) => p.opId)).size).toBe(1);
  expect(got.mock.calls[0]![0]).toMatchObject({ opId: posts[0]!.opId });
});

// LAST IN THE FILE, because the tab's floor it raises is shared with every
// case above. THE INCIDENT: answering a decision left a toast that never went away,
// telling a person to "Use ask: backend-engineer", the receipt's `warnings`
// written for a model. A press is told the engine's PERSON words from
// `caveats`, and the receipt's model words are never drawn.
test("a press is told its caveats in a person's words, never the receipt's model words", async () => {
  engine(() =>
    json(
      {
        tool: "set_pins",
        outcome: "applied",
        position: "CREWLET_TRACKER_LOG@1:990",
        receipt: { warnings: ["Use ask: backend-engineer, if you are expecting a reply."] },
        caveats: [
          {
            code: "unaddressed_comment",
            message: "@backend-engineer will see this comment, but it does not ask them anything.",
            action: "none",
          },
        ],
      },
      200,
    ),
  );
  mount();
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  expect((await screen.findAllByText(/does not ask them anything/)).length).toBeGreaterThan(0);
  expect(screen.queryByText(/Use ask:/)).toBeNull();
});

// A PENDING PRESS'S CAVEATS ARE SAID AFTER ITS OWN SENTENCE, in one toast.
test("a pending press's caveats follow its own sentence", () => {
  expect(
    caveatToast(
      [{ code: "date_truncated", message: "Saved as 2026-03-04.", action: "none" }],
      "Sent. This node has not applied it yet.",
    ),
  ).toEqual({
    variant: "info",
    message: "Sent. This node has not applied it yet. Saved as 2026-03-04.",
  });
});

// A CONTROL THAT DRAWS ITS PRESS'S CAVEATS ITSELF is not told them again in
// the toast: the board draws a card's missed place beside the board.
test("a press whose control draws its caveats toasts the press alone", async () => {
  engine(() =>
    json(
      {
        tool: "set_pins",
        outcome: "applied",
        position: "CREWLET_TRACKER_LOG@1:991",
        receipt: {},
        caveats: [
          { code: "lane_changed_not_placed", message: "Drawn by the board.", action: "none" },
        ],
      },
      200,
    ),
  );
  function Drawer() {
    const pin = useAct("set_pins");
    return (
      <WriteButton
        write={pin}
        onPress={() =>
          void pin.run({ views: { add: ["v1"] } }, { done: "Pinned Triage", drawsCaveats: true })
        }
      >
        Pin
      </WriteButton>
    );
  }
  render(
    <ToastProvider>
      <Drawer />
    </ToastProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  expect((await screen.findAllByText("Pinned Triage")).length).toBeGreaterThan(0);
  expect(screen.queryByText("Drawn by the board.")).toBeNull();
});

test("a caveat that asks nothing goes by itself, and one that needs a person stays", () => {
  expect(caveatToast([])).toBeNull();
  // NOTHING TO DO: the kit's info toast, which goes by itself.
  expect(
    caveatToast([
      { code: "date_truncated", message: "Saved as 2026-03-04.", action: "none" },
      { code: "body_links_capped", message: "Only the first 25 are linked.", action: "none" },
    ]),
  ).toEqual({ variant: "info", message: "Saved as 2026-03-04. Only the first 25 are linked." });
  // ONE THAT NEEDS A PERSON makes the press's toast a warning, which the kit
  // keeps until it is dismissed.
  expect(
    caveatToast([
      { code: "date_truncated", message: "Saved as 2026-03-04.", action: "none" },
      { code: "default_assignee_gone", message: "Assign it to someone.", action: "required" },
    ]),
  ).toEqual({ variant: "warning", message: "Saved as 2026-03-04. Assign it to someone." });
});
