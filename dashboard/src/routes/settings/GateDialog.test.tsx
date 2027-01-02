/**
 * The evict and readmit dialog: one gesture over every identity-claiming log,
 * answered per log, finished under the operation id it was minted with.
 *
 * EVERY ANSWER HERE IS THE ENGINE'S OWN RENDERING, read from the golden its Go
 * test regenerates (`internal/api/testdata/gate_answer.json`). The suite this
 * replaced typed its own fixtures — a top-level `outcome`, an op id of `op-7`
 * no node mints — and passed for as long as the route had stopped writing that
 * shape, while the dialog rendered every gesture, one applied on every log
 * included, as "no acknowledgement, this is the case to retry".
 */

import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { engineFile } from "~/test/engineFiles.ts";
import { GATE_REQUEST_TIMEOUT_MS } from "~/contract/gate.ts";
import type { RetentionEvictionCheck, RetentionGateResult } from "~/protocol/index.ts";
import { finishable, GateDialog, GateOutcome } from "./GateDialog.tsx";
import type { GateGesture } from "./GateDialog.tsx";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";

interface Golden {
  answers: Record<string, RetentionGateResult>;
  refusals: Record<string, { status: number; body: Record<string, unknown> }>;
  checks: Record<string, RetentionEvictionCheck>;
}

const golden = engineFile<Golden>("internal/api/testdata/gate_answer.json");
const answer = (name: string): RetentionGateResult => {
  const a = golden.answers[name];
  if (!a) throw new Error(`the golden has no answer named ${name}`);
  return structuredClone(a);
};

/** The engine's grammar, as the route checks an op id a caller brings. */
const OP_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\.[!-~]+$/;

/** One request the dialog sent. */
interface Sent {
  path: string;
  query: URLSearchParams;
}

/** What the dialog asks as it opens, before anybody confirms anything. */
const isCheck = (input: RequestInfo | URL) =>
  new URL(String(input), "http://engine.test").searchParams.get("dry_run") === "true";

function answered(reply: { status: number; body: unknown }): Response {
  return new Response(JSON.stringify(reply.body), {
    status: reply.status,
    headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
  });
}

const nothingLost = { status: 200, body: golden.checks["nothing"] };

/** A fetch that answers each gesture with the next of `replies`, and a check with nothing lost. */
function engine(...replies: { status: number; body: unknown }[]): Sent[] {
  const sent: Sent[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      if (isCheck(input)) return answered(nothingLost);
      const url = new URL(String(input), "http://engine.test");
      sent.push({ path: url.pathname, query: url.searchParams });
      return answered(replies[Math.min(sent.length - 1, replies.length - 1)]!);
    }),
  );
  return sent;
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

/** Types the node id and presses the gesture's own button. */
function confirmAndPress(node: string, verb: "Evict" | "Readmit") {
  fireEvent.change(screen.getByLabelText(`Type ${node} to confirm`), { target: { value: node } });
  fireEvent.click(screen.getByRole("button", { name: verb }));
}

// AN EVICTION IS ONE PART OF A NODE'S REMOVAL, and leaves whatever else counts the node as it was.
// Mutation: say it of a readmission too, or lead to anywhere but the node's page.
test("an eviction says where a node that won't come back is removed", () => {
  const way = () => screen.queryByRole("link", { name: "remove it" })?.getAttribute("href");
  render(<GateDialog node="node-4" evict onHeld={() => {}} onClose={() => {}} />);
  expect(way()).toBe("#/settings/nodes/node-4");
  cleanup();
  render(<GateDialog node="node-4" evict={false} onHeld={() => {}} onClose={() => {}} />);
  expect(way()).toBeUndefined();
});

// WHAT AN EVICTION COMES TO IS SAID AS THE DIALOG OPENS, in the engine's words, and it's asked
// as a check that is forced: the eviction itself is judged once somebody makes it. Each log's loss
// and what a later re-anchor costs are sentences apart. NO LOG IS SAID TO LOSE NOTHING where that
// wasn't read. A readmission and a gesture that is held already ask nothing.
// Mutations: confirm with it; ask without force; say "No log" beside a loss, or over what wasn't
// read; leave out the re-anchor's sentence; ask for a readmission or a held gesture.
test("the dialog says what the eviction comes to before it is confirmed", async () => {
  const none = /No log is known to lose anything by it/;
  let reply: { status: number; body: unknown } = nothingLost;
  const asked: URL[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      asked.push(new URL(String(input), "http://engine.test"));
      return answered(reply);
    }),
  );
  const open = (evict: boolean, held?: GateGesture) =>
    render(
      <GateDialog node="node-4" evict={evict} held={held} onHeld={() => {}} onClose={() => {}} />,
    );

  open(true);
  expect(screen.getByText("Looking at what only it holds…")).toBeTruthy();
  expect(await screen.findByText(none)).toBeTruthy();
  expect(asked[0]!.pathname).toBe("/worklet/retention/evict/node-4");
  expect(Object.fromEntries(asked[0]!.searchParams)).toEqual({ dry_run: "true", force: "true" });
  cleanup();

  const lost = golden.checks["lost"]!;
  reply = { status: 200, body: lost };
  open(true);
  expect(await screen.findByText(`${lost.domains[1]!.gives_up}.`)).toBeTruthy();
  expect(screen.getByText(`${lost.domains[1]!.reanchor_gives_up}.`)).toBeTruthy();
  expect(screen.getByText(`${lost.gives_up}.`)).toBeTruthy();
  expect(screen.queryByText(none)).toBeNull();
  cleanup();

  const unread = golden.checks["unread"]!;
  reply = { status: 200, body: unread };
  open(true);
  expect(await screen.findByText(`${unread.domains[1]!.gives_up}.`)).toBeTruthy();
  expect(screen.queryByText(none)).toBeNull();
  cleanup();
  reply = { status: 200, body: { ...golden.checks["nothing"]!, all_read: false } };
  open(true);
  expect(await screen.findByText(`${golden.checks["nothing"]!.gives_up}.`)).toBeTruthy();
  expect(screen.queryByText(none)).toBeNull();
  cleanup();

  // WHERE NOBODY CAN SAY IT THE FORM IS THERE ALL THE SAME.
  reply = golden.refusals["eviction_unjudged"]!;
  open(true);
  expect(await screen.findByText(/What only it holds couldn't be read/)).toBeTruthy();
  fireEvent.change(screen.getByLabelText("Type node-4 to confirm"), {
    target: { value: "node-4" },
  });
  expect(screen.getByRole<HTMLButtonElement>("button", { name: "Evict" }).disabled).toBe(false);
  cleanup();

  const before = asked.length;
  open(false);
  cleanup();
  open(true, { opId: answer("unknown").op_id, force: false, answer: answer("unknown") });
  expect(asked.length).toBe(before);
});

// --- the outcome, per log -------------------------------------------------

// APPLIED ON EVERY LOG IS THE CONFIRMATION — and it is what the old dialog
// rendered as "no acknowledgement", sending the operator to press again.
test("a gesture applied on every log renders as the confirmation", () => {
  render(<GateOutcome result={answer("applied")} evict />);
  expect(screen.getByRole("status").className).toContain("success");
  expect(screen.getByText(/evicted on every log/)).toBeTruthy();
  expect(screen.queryByText(/No acknowledgement/)).toBeNull();
  expect(screen.getByText(/CREWLET_PAGES_LOG 4410/)).toBeTruthy();
});

// WHAT AN EVICTION GIVES UP IS SAID on the log it was read from, in the engine's words.
// So is as of when that is known. Mutation: leave either sentence out.
test("an eviction names what the node had read and the log doesn't hold", () => {
  render(<GateOutcome result={answer("gives_up")} evict />);
  expect(screen.getByRole("status").className).toContain("success");
  expect(screen.getByText(/node-4 had read CREWLET_PAGES_LOG up to record 4633/)).toBeTruthy();
  expect(screen.getByText(/is known by its report of 2026-09-21T12:00:05Z/)).toBeTruthy();
});

// `pending` IS DURABLE AND UNRESOLVED: not success, not a failure, and never
// something to retry, because a fresh gesture appends a second record.
test("a gesture pending on a log is not rendered as success and says not to retry", () => {
  render(<GateOutcome result={answer("pending")} evict />);
  const banner = screen.getByRole("status");
  expect(banner.className).not.toContain("success");
  expect(banner.className).toContain("warning");
  expect(screen.getByText("Don’t retry.")).toBeTruthy();
  expect(screen.getByText(/still applying here/)).toBeTruthy();
});

// A RECORD THAT WAITS ON A REANCHOR HERE is pending for as long as nobody runs one, so the
// log says so and the headline never promises it finishes by itself. Mutations: show a
// hint on an unfinished log alone; keep the headline of a log that is still applying.
test("a log whose record waits on a reanchor says so", () => {
  const result = answer("pending");
  result.domains[1]!.hint = "This node applies it once you re-anchor that log here.";
  render(<GateOutcome result={result} evict />);
  expect(screen.getByText(result.domains[1]!.hint)).toBeTruthy();
  expect(screen.getByText("Don’t retry.")).toBeTruthy();
  expect(screen.getByText(/waiting for you here/)).toBeTruthy();
  expect(screen.queryByText(/still applying here/)).toBeNull();
});

// AN UNKNOWN LOG HAS NO POSITION — never "sequence 0", which reads as a record
// at the log's origin — and it is the one a finish under the same id is for.
test("an unknown log shows no position and offers finishing under the gesture's id", () => {
  const result = answer("unknown");
  render(<GateOutcome result={result} evict />);
  expect(screen.getByRole("alert").className).toContain("danger");
  expect(screen.getByText(/Finish it with the same operation id\./)).toBeTruthy();
  expect(screen.getByText(result.op_id)).toBeTruthy();
  expect(screen.getByText(/may not be recorded/)).toBeTruthy();
  expect(screen.queryByText(/sequence 0/)).toBeNull();
  expect(screen.queryByText(/CREWLET_PAGES_LOG 0/)).toBeNull();
  expect(finishable({ opId: result.op_id, force: false, answer: result })).toBe(true);
});

// AN UNKNOWN THIS NODE CANNOT SETTLE IS SENT TO ANOTHER NODE: its ledger may
// have lost the row the operation needs, so the same gesture here answers the
// same way every time — and a dialog offering it as the remedy sent the
// operator round that loop.
test("an unvouched log says this node cannot tell and sends the gesture elsewhere", () => {
  const result = answer("unvouched");
  render(<GateOutcome result={result} evict />);
  expect(screen.getByText(/whether it’s recorded/).textContent).toBe(
    "unknown whether it’s recorded",
  );
  expect(screen.getByText(result.domains[1]!.hint!)).toBeTruthy();
  expect(screen.getByText(/Open this dashboard on a node the fleet still counts/)).toBeTruthy();
  expect(screen.queryByText(/logs have it/)).toBeNull();
  expect(screen.queryByText(/Finish this gesture sends it again/)).toBeNull();
  expect(screen.queryByText(/may not be recorded/)).toBeNull();
});

// A FULL LOG IS NOT TOLD TO RETRY — the same request is refused the same way
// until its ceiling moves — and it shows the engine's own sentence. But its
// gesture is still finished under its OWN id once there is room, so it is kept.
test("a full log is not offered a retry, shows its hint, and keeps the gesture", () => {
  const result = answer("log_full");
  render(<GateOutcome result={result} evict />);
  expect(screen.queryByText(/logs have it/)).toBeNull();
  expect(screen.queryByText(/Finish this gesture sends it again/)).toBeNull();
  expect(screen.getByText(result.domains[1]!.hint!)).toBeTruthy();
  expect(screen.getByText(/Fix what each log below names/)).toBeTruthy();
  expect(screen.getByText(/^Give CREWLET_\w+ more room with/)).toBeTruthy();
  expect(finishable({ opId: result.op_id, force: false, answer: result })).toBe(true);
});

// A RECORD TO NAME IS A COMMAND, since the dialog has no control for it: whole, so that it can be
// pasted, and under the gesture's own id. One that was forced is refused again without the flag.
test.each([false, true])("a log that asks for a record shows the command, forced: %s", (force) => {
  const result = answer("name_record");
  render(<GateOutcome result={result} evict force={force} />);
  const past = result.domains[1]!.past!;
  expect(past).toHaveLength(2);
  expect(screen.getByText(/^To go past it, run/).textContent).toContain(
    `crewlet retention evict node-4 -confirm node-4 -op-id ${result.op_id}${force ? " -force" : ""} -past ${past[0]} -past ${past[1]}`,
  );
  expect(finishable({ opId: result.op_id, force: false, answer: result })).toBe(true);
});

// A LOG CAN SAY BOTH: what the eviction gives up there, and at which record this node waits with it.
// Mutation: show one of the two alone.
test("a log that gives something up and waits at a record says both", () => {
  const result = answer("pending_at_bad_record_gives_up");
  render(<GateOutcome result={result} evict />);
  expect(screen.getByText(result.domains[1]!.gives_up!)).toBeTruthy();
  expect(screen.getByText(result.domains[1]!.hint!)).toBeTruthy();
  expect(screen.queryByText(/still applying here/)).toBeNull();
});

// A SUPERSEDED OPERATION CAN NEVER BE FINISHED, so nothing offers to.
test("a superseded operation offers no finish and says it needs another remedy", () => {
  const result = answer("superseded");
  render(<GateOutcome result={result} evict />);
  expect(screen.getByText("This operation can’t finish.")).toBeTruthy();
  expect(finishable({ opId: result.op_id, force: false, answer: result })).toBe(false);
});

// --- the request: the id, the finish, the force, the deadline -------------

// THE TYPED CONFIRMATION, AND AN ID IN THE ENGINE'S GRAMMAR, TRAVEL — minted
// in the browser before the first request, so a request that never answers
// still leaves a handle on the gesture. And no force nobody asked for.
test("the gesture carries the confirmation and an op id the route accepts", async () => {
  const sent = engine({ status: 200, body: answer("applied") });
  render(<GateDialog node="node-2" evict onHeld={() => {}} onClose={() => {}} />);
  confirmAndPress("node-2", "Evict");
  await waitFor(() => expect(sent.length).toBe(1));

  expect(sent[0]!.path).toBe("/worklet/retention/evict/node-2");
  expect(sent[0]!.query.get("confirm")).toBe("node-2");
  const opId = sent[0]!.query.get("op_id") ?? "";
  expect(opId).toMatch(OP_ID);
  expect(opId.endsWith(".evict-node-2")).toBe(true);
  // THE MINT INSTANT IS NOW, which the ledger reads.
  const minted = parseInt(opId.slice(0, 8) + opId.slice(9, 13), 16);
  expect(Math.abs(minted - Date.now())).toBeLessThan(60_000);
  expect(sent[0]!.query.has("force")).toBe(false);
});

// FINISH IS THE SAME REQUEST UNDER THE SAME ID. A second press that minted a
// fresh one was a second gesture over the logs the first one reached.
test("finishing a partial gesture re-sends the same op id", async () => {
  const held: (GateGesture | null)[] = [];
  const sent = engine(
    { status: 200, body: answer("unknown") },
    { status: 200, body: answer("applied") },
  );
  render(<GateDialog node="node-4" evict onHeld={(g) => held.push(g)} onClose={() => {}} />);
  confirmAndPress("node-4", "Evict");
  await waitFor(() => expect(screen.getByRole("button", { name: "Finish this gesture" })));
  // THE SCREEN HOLDS IT, so a close does not lose it.
  expect(held.at(-1)?.opId).toBe(sent[0]!.query.get("op_id"));

  fireEvent.click(screen.getByRole("button", { name: "Finish this gesture" }));
  await waitFor(() => expect(sent.length).toBe(2));
  expect(sent[1]!.query.get("op_id")).toBe(sent[0]!.query.get("op_id"));
  await waitFor(() => expect(screen.getByText(/evicted on every log/)).toBeTruthy());
  // AND ONCE EVERY LOG HOLDS IT THERE IS NOTHING LEFT TO FINISH — but it is
  // still HELD, complete, until the screen's report shows it: let go of now,
  // the row offered "Evict…" again and a reopen minted a second gesture.
  expect(held.at(-1)?.answer?.complete).toBe(true);
  expect(held.at(-1)?.opId).toBe(sent[0]!.query.get("op_id"));
  expect(finishable(held.at(-1)!)).toBe(false);
  expect(screen.queryByRole("button", { name: "Finish this gesture" })).toBeNull();
});

// A REFUSAL NAMING NOTHING MORE IS THE ENGINE'S SENTENCE FOR ITS CODE, never
// the bare code.
// Mutation: say the refusal's `message`, and "conflict" is drawn.
test("a refusal naming nothing more says the engine's sentence, not its code", async () => {
  engine({
    status: 409,
    body: { error: "conflict", message: "Another gesture holds this node." },
  });
  render(<GateDialog node="node-4" evict onHeld={() => {}} onClose={() => {}} />);
  confirmAndPress("node-4", "Evict");
  await waitFor(() => expect(screen.getByText("Another gesture holds this node.")).toBeTruthy());
  expect(screen.queryByText("conflict")).toBeNull();
});

// AND ONE THE ENGINE WROTE NO SENTENCE FOR is the dashboard's words for its
// code ([engineWords]), never the code alone, which `message` falls back to.
// Mutation: say `message` after the sentence, and "conflict" is drawn.
test("a refusal naming no sentence says the dashboard's words for its code, not the code", async () => {
  engine({ status: 409, body: { error: "conflict" } });
  render(<GateDialog node="node-4" evict onHeld={() => {}} onClose={() => {}} />);
  confirmAndPress("node-4", "Evict");
  // THE REFUSAL DRAWN, in whatever words: a wrong one fails below at once.
  await waitFor(() => expect(screen.getAllByText(/conflict/).length).toBeGreaterThan(0));
  expect(screen.queryByText("conflict")).toBeNull();
  expect(screen.getByText("The engine refused this (conflict).")).toBeTruthy();
});

// THE ENGINE'S `unreadable_body` REFUSED THE GESTURE: its body did not reach
// the engine whole, so nothing was written, and it is said in the engine's
// sentence beside the form, never held as a gesture to finish. A body the
// reader could not read is held, its "No answer" in the reader's own words,
// under the engine's mark or not ([RestError.unread]), which under the mark
// claim nobody answered in front of the engine.
// Mutations: read that code as the reader's own state, and the refusal is held
// as "No answer (unreadable_body)" with Finish; take the reader's state from
// the body's code, and the cut-off answer is said as a status with no code;
// say an unread answer as a proxy's whatever its mark, and the one cut short
// says something in front of it answered.
test("the engine's unreadable_body refused the gesture; a body nobody could read is held", async () => {
  const held: (GateGesture | null)[] = [];
  engine({
    status: 400,
    body: {
      error: "unreadable_body",
      message: "The request body did not arrive in full. Send it again.",
    },
  });
  render(<GateDialog node="node-4" evict onHeld={(g) => held.push(g)} onClose={() => {}} />);
  confirmAndPress("node-4", "Evict");
  await waitFor(() =>
    expect(
      screen.getByText("The request body did not arrive in full. Send it again."),
    ).toBeTruthy(),
  );
  expect(screen.queryByText(/No answer/)).toBeNull();
  expect(screen.queryByRole("button", { name: "Finish this gesture" })).toBeNull();
  expect(held).toEqual([]);
  cleanup();

  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () =>
        new Response('{"error":"unreadable_bo', {
          status: 400,
          headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
        }),
    ),
  );
  render(<GateDialog node="node-4" evict onHeld={(g) => held.push(g)} onClose={() => {}} />);
  confirmAndPress("node-4", "Evict");
  await waitFor(() => expect(screen.getByText(/No answer/)).toBeTruthy());
  expect(held.at(-1)?.unanswered).toBe(
    "a 400 came back but could not be read, so nothing here knows what it said",
  );
});

// AN OPERATION NO REQUEST CAN FINISH IS LET GO OF, so the next gesture on that
// node is rightly a new one.
test("an operation no request can finish is not held", async () => {
  const held: (GateGesture | null)[] = [];
  engine({ status: 200, body: answer("superseded") });
  render(<GateDialog node="node-4" evict onHeld={(g) => held.push(g)} onClose={() => {}} />);
  confirmAndPress("node-4", "Evict");
  await waitFor(() => expect(held.length).toBe(1));
  expect(held[0]).toBeNull();
});

// A LIVE NODE'S REFUSAL OFFERS FORCE — as a control, since this screen has no
// -force — behind its own tick and a second typed confirmation; and a Finish of
// a forced gesture stays forced, or it is judged again against the lease the
// operator overrode.
test("a refused eviction offers force, and a forced gesture's finish carries it", async () => {
  const refusal = golden.refusals["eviction_refused"]!;
  const sent = engine(
    refusal,
    { status: 200, body: answer("unknown") },
    { status: 200, body: answer("applied") },
  );
  render(<GateDialog node="node-4" evict onHeld={() => {}} onClose={() => {}} />);
  confirmAndPress("node-4", "Evict");
  await waitFor(() => expect(screen.getByText(/may not be evicted/)).toBeTruthy());
  // THE ENGINE'S SENTENCE, WHICH NAMES NO FLAG.
  expect(screen.getByText(String(refusal.body.hint))).toBeTruthy();
  expect(screen.queryByText(/-force/)).toBeNull();
  expect(screen.getByText("Wait until it shows as not live, then evict again.")).toBeTruthy();

  // UNDER THE REFUSAL IT IS THE WAY PAST, on the foot. Mutation: leave it in the body, and it lies
  // out of sight behind the refusal.
  const tick = screen.getByRole("checkbox", { name: "Force the eviction" });
  const refused = screen.getByRole("alert");
  expect(refused.closest(".modal-outcome")!.contains(tick)).toBe(true);
  expect(refused.compareDocumentPosition(tick)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
  fireEvent.click(tick);
  const force = screen.getByRole("button", { name: "Force eviction" });
  expect((force as HTMLButtonElement).disabled).toBe(true);
  fireEvent.change(screen.getByLabelText("Type node-4 again to force it"), {
    target: { value: "node-4" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Force eviction" }));
  await waitFor(() => expect(sent.length).toBe(2));
  expect(sent[1]!.query.get("force")).toBe("true");
  // A REFUSAL WROTE NOTHING, so the gesture keeps its id.
  expect(sent[1]!.query.get("op_id")).toBe(sent[0]!.query.get("op_id"));

  await waitFor(() => screen.getByRole("button", { name: "Finish this gesture" }));
  fireEvent.click(screen.getByRole("button", { name: "Finish this gesture" }));
  await waitFor(() => expect(sent.length).toBe(3));
  expect(sent[2]!.query.get("force")).toBe("true");
  expect(sent[2]!.query.get("op_id")).toBe(sent[0]!.query.get("op_id"));
});

// WHAT AN EVICTION DOES is said before it is pressed, and a readmission,
// which deletes nothing, says none of it.
test("an eviction says what becomes deletable and whose rows can be lost", () => {
  render(<GateDialog node="node-4" evict onHeld={() => {}} onClose={() => {}} />);
  const group = screen.getByRole("group", { name: "When you evict it" });
  expect(group.textContent).toContain("Records it never applied become deletable.");
  expect(group.textContent).toContain(
    "Rows only it holds can be lost: it keeps them until it takes another node's snapshot, which replaces them.",
  );
  cleanup();
  render(<GateDialog node="node-4" evict={false} onHeld={() => {}} onClose={() => {}} />);
  expect(screen.queryByRole("group", { name: "When you evict it" })).toBeNull();
});

/** What this dialog says of an eviction alone, beside a refusal that offers force. The engine's hint may name one in either. */
const evictionsOwnWords = [
  /The trim stops waiting for/,
  "When you evict it",
  "Finish an eviction started on another node",
  "Force the eviction",
  "Only if you know it’s gone. Its records stop applying everywhere.",
];

// AN UNJUDGED EVICTION — coordination unreachable, exactly when an absent node
// most needs evicting — offers force too.
test("an eviction nobody could judge offers force", async () => {
  engine(golden.refusals["eviction_unjudged"]!);
  render(<GateDialog node="node-4" evict onHeld={() => {}} onClose={() => {}} />);
  confirmAndPress("node-4", "Evict");
  await waitFor(() => expect(screen.getByText(/Couldn.t tell whether node-4/)).toBeTruthy());
  expect(screen.getByRole("checkbox", { name: "Force the eviction" })).toBeTruthy();
  for (const words of evictionsOwnWords) expect(screen.getByText(words)).toBeTruthy();
});

// A REFUSED READMISSION SAYS WHAT TO DO, NOT ONLY WHY, offers no force where
// the engine names none, and renders no outcome: nothing was written.
test("a refused readmission renders its reason and its remedy, and no outcome", async () => {
  const refusal = golden.refusals["readmission_refused"]!;
  engine(refusal);
  render(<GateDialog node="node-4" evict={false} onHeld={() => {}} onClose={() => {}} />);
  confirmAndPress("node-4", "Readmit");
  await waitFor(() => expect(screen.getByText(/may not be readmitted/)).toBeTruthy());
  expect(screen.getByText(String(refusal.body.hint))).toBeTruthy();
  expect(screen.getByText(/Wait until it has caught up or taken a snapshot/)).toBeTruthy();
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(screen.queryByText(/is readmitted/)).toBeNull();
});

// ONE OF A NODE A GENERATION BACK CAN BE FORCED, in a readmission's words and under the same id. Mutations: offer it for an eviction
// alone; say the eviction's words; send it without the flag.
test("a readmission refused over an earlier generation offers force", async () => {
  const refusal = golden.refusals["readmission_refused"]!;
  const sent = engine(
    { ...refusal, body: { ...refusal.body, actions: ["wait", "force"] } },
    { status: 200, body: answer("applied") },
  );
  render(<GateDialog node="node-4" evict={false} onHeld={() => {}} onClose={() => {}} />);
  confirmAndPress("node-4", "Readmit");
  const tick = await screen.findByRole("checkbox", { name: "Force the readmission" });
  expect(screen.getByText(/Re-anchor the log on node-4 afterwards/)).toBeTruthy();
  for (const words of evictionsOwnWords) expect(screen.queryByText(words)).toBeNull();
  fireEvent.click(tick);
  fireEvent.change(screen.getByLabelText("Type node-4 again to force it"), {
    target: { value: "node-4" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Force readmission" }));
  await waitFor(() => expect(sent.length).toBe(2));
  expect(sent[0]!.query.get("force")).toBeNull();
  expect(sent[1]!.query.get("force")).toBe("true");
  expect(sent[1]!.query.get("op_id")).toBe(sent[0]!.query.get("op_id"));
});

// A READMISSION NOBODY COULD JUDGE renders the engine's sentence and its way
// past — the same request again, here or on another node — and never the
// catch-up advice a refusal below the floor gets: the node's position is not
// what is wrong, a read the judgement needed is.
test("an unjudged readmission offers to ask again, not to wait for the node", async () => {
  const refusal = golden.refusals["readmission_unjudged"]!;
  engine(refusal);
  render(<GateDialog node="node-4" evict={false} onHeld={() => {}} onClose={() => {}} />);
  confirmAndPress("node-4", "Readmit");
  await waitFor(() => expect(screen.getByText(String(refusal.body.hint))).toBeTruthy());
  expect(
    screen.getByText("Nothing was written. Send it again once the cause has cleared."),
  ).toBeTruthy();
  expect(screen.getByText(/Open this dashboard on a node the fleet still counts/)).toBeTruthy();
  expect(screen.queryByText(/Wait for it to catch up/)).toBeNull();
  expect(screen.queryByText(/is readmitted/)).toBeNull();
});

// A REQUEST NOBODY ANSWERED KEEPS ITS ID. The engine allows a gesture its own
// answer budget and finishes it whatever the connection does; the dialog gave
// up at thirty seconds holding nothing, and the only way on was a second
// gesture.
test("a gesture that times out keeps its op id and offers to finish it", async () => {
  vi.useFakeTimers();
  const sent: Sent[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (isCheck(input)) return Promise.resolve(answered(nothingLost));
      const url = new URL(String(input), "http://engine.test");
      sent.push({ path: url.pathname, query: url.searchParams });
      return new Promise<Response>((_resolve, reject) => {
        init?.signal?.addEventListener("abort", () =>
          reject(new DOMException("aborted", "AbortError")),
        );
      });
    }),
  );
  const held: (GateGesture | null)[] = [];
  render(<GateDialog node="node-4" evict onHeld={(g) => held.push(g)} onClose={() => {}} />);
  confirmAndPress("node-4", "Evict");

  // NOT GIVEN UP AT THE DEFAULT THIRTY SECONDS.
  await act(async () => {
    await vi.advanceTimersByTimeAsync(31_000);
  });
  expect(screen.queryByText(/No answer/)).toBeNull();

  // AND NOT BEFORE THE ENGINE'S OWN WAIT, which is past the node's bound.
  await act(async () => {
    await vi.advanceTimersByTimeAsync(GATE_REQUEST_TIMEOUT_MS - 31_000 - 1);
  });
  expect(screen.queryByText(/No answer/)).toBeNull();

  await act(async () => {
    await vi.advanceTimersByTimeAsync(1);
  });
  expect(screen.getByText(/No answer/)).toBeTruthy();
  const opId = sent[0]!.query.get("op_id")!;
  expect(screen.getByText(opId)).toBeTruthy();
  expect(held.at(-1)?.opId).toBe(opId);

  fireEvent.click(screen.getByRole("button", { name: "Finish this gesture" }));
  expect(sent.length).toBe(2);
  expect(sent[1]!.query.get("op_id")).toBe(opId);
});

// AN ANSWER THE ENGINE DID NOT WRITE IS NOT A REFUSAL. A reverse proxy whose
// read timeout is shorter than the fifty seconds the node takes to answer a
// gesture (`engine.GateAnswerBudget`) hands a slow eviction to the browser as a
// gateway's 504 with an HTML page, and a 200 can be cut off part way through.
// Read as a refusal, the dialog never held the gesture, offered no Finish, and
// closing it lost the id of a gesture the node went on to finish.
test("a gateway's answer or a cut-off one keeps the op id and offers to finish it", async () => {
  for (const reply of [
    () =>
      new Response("<html><body><h1>504 Gateway Time-out</h1></body></html>", {
        status: 504,
        headers: { "Content-Type": "text/html" },
      }),
    () =>
      new Response(JSON.stringify({ message: "upstream closed" }), {
        headers: ENGINE_HEADERS,
        status: 502,
      }),
    () =>
      new Response('{"node":"node-4","op_id":"01a0c4', {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    // CUT SHORT UNDER THE ENGINE'S MARK, which says nothing of what it did
    // either ([RestError.unread]). Mutation: name the reader's state with the
    // engine's code, and this reads as the engine's refusal.
    () =>
      new Response('{"node":"node-4","op_id":"01a0c4', {
        status: 200,
        headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
      }),
  ]) {
    const sent: Sent[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        if (isCheck(input)) return answered(nothingLost);
        const url = new URL(String(input), "http://engine.test");
        sent.push({ path: url.pathname, query: url.searchParams });
        return sent.length === 1
          ? reply()
          : new Response(JSON.stringify(answer("applied")), {
              status: 200,
              headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
            });
      }),
    );
    const held: (GateGesture | null)[] = [];
    render(<GateDialog node="node-4" evict onHeld={(g) => held.push(g)} onClose={() => {}} />);
    confirmAndPress("node-4", "Evict");
    await waitFor(() => expect(screen.getByText(/No answer/)).toBeTruthy());
    const opId = sent[0]!.query.get("op_id")!;
    expect(held.at(-1)?.opId).toBe(opId);
    expect(held.at(-1)?.unanswered).toBeTruthy();
    // NEVER THE REFUSAL'S FORM: nothing to type again, and no fresh id.
    expect(screen.queryByLabelText("Type node-4 to confirm")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Finish this gesture" }));
    await waitFor(() => expect(sent.length).toBe(2));
    expect(sent[1]!.query.get("op_id")).toBe(opId);
    await waitFor(() => expect(screen.getByText(/evicted on every log/)).toBeTruthy());
    cleanup();
    vi.unstubAllGlobals();
  }
});

// A REFUSED FINISH KEEPS WHAT THE GESTURE ALREADY HEARD. Finish re-runs the
// judgement, so it can come back `503 eviction_unjudged` — and a refusal wrote
// nothing THIS TIME, which says nothing about the logs the first request
// reached. The dialog dropped the per-log answer and the operation id and fell
// back to "Type node-4 to confirm", as though no gesture had been made.
test("a refused finish renders beside the answer it already had", async () => {
  const result = answer("unknown");
  const sent = engine(golden.refusals["eviction_unjudged"]!, {
    status: 200,
    body: answer("applied"),
  });
  const held: (GateGesture | null)[] = [];
  render(
    <GateDialog
      node="node-4"
      evict
      held={{ opId: result.op_id, force: false, answer: result }}
      onHeld={(g) => held.push(g)}
      onClose={() => {}}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Finish this gesture" }));
  await waitFor(() => expect(screen.getByText(/Couldn.t tell whether node-4/)).toBeTruthy());
  expect(screen.getByText(/Finishing it was refused, and wrote nothing/)).toBeTruthy();
  // THE ANSWER IS STILL THERE: its operation, and Finish under it.
  expect(screen.getByText(result.op_id)).toBeTruthy();
  expect(screen.queryByLabelText("Type node-4 to confirm")).toBeNull();
  expect(screen.getByRole("button", { name: "Finish this gesture" })).toBeTruthy();
  // AND THE SCREEN STILL HOLDS IT: a refusal is not a new state of the gesture.
  expect(held).toEqual([]);

  // THE REFUSAL'S OWN REMEDY IS OFFERED BESIDE IT, force carried under the
  // gesture's own id.
  fireEvent.click(screen.getByRole("checkbox", { name: "Force the eviction" }));
  fireEvent.change(screen.getByLabelText("Type node-4 again to force it"), {
    target: { value: "node-4" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Force eviction" }));
  await waitFor(() => expect(sent.length).toBe(2));
  expect(sent[1]!.query.get("op_id")).toBe(result.op_id);
  expect(sent[1]!.query.get("force")).toBe("true");
});

// A DIALOG REOPENED ON A HELD GESTURE OFFERS TO FINISH IT, with nothing to type
// and nothing freshly minted: the gesture was confirmed when it started.
test("a dialog reopened on an unfinished gesture offers finish under its id", async () => {
  const result = answer("unknown");
  const sent = engine({ status: 200, body: answer("applied") });
  render(
    <GateDialog
      node="node-4"
      evict
      held={{ opId: result.op_id, force: false, answer: result }}
      onHeld={() => {}}
      onClose={() => {}}
    />,
  );
  expect(screen.queryByRole("textbox")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Finish this gesture" }));
  await waitFor(() => expect(sent.length).toBe(1));
  expect(sent[0]!.query.get("op_id")).toBe(result.op_id);
});

// A GESTURE STARTED ELSEWHERE IS FINISHED HERE UNDER ITS OWN ID: a node that is
// itself evicted cannot write, and its gesture is finished through another.
test("a pasted operation id is the one the gesture is sent under", async () => {
  const earlier = answer("unknown").op_id;
  const sent = engine({ status: 200, body: answer("applied") });
  render(<GateDialog node="node-4" evict onHeld={() => {}} onClose={() => {}} />);
  fireEvent.change(
    screen.getByLabelText(/^Operation id of the (eviction|readmission) to finish$/),
    {
      target: { value: earlier },
    },
  );
  fireEvent.change(screen.getByLabelText("Type node-4 to confirm"), {
    target: { value: "node-4" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Evict" }));
  await waitFor(() => expect(sent.length).toBe(1));
  expect(sent[0]!.query.get("op_id")).toBe(earlier);
});

// A FINISH NOBODY ANSWERED KEEPS WHAT THE GESTURE ALREADY HEARD, as a refused
// one does. It replaced the gesture with the operation id and the reason
// alone, so the per-log outcomes left the screen — and the two paths disagreed
// about whether a Finish that failed to settle anything erased what was known.
test("a finish that goes unanswered keeps the answer the gesture already had", async () => {
  const result = answer("unknown");
  engine({ status: 504, body: { message: "gateway timeout" } });
  const held: (GateGesture | null)[] = [];
  render(
    <GateDialog
      node="node-4"
      evict
      held={{ opId: result.op_id, force: false, answer: result }}
      onHeld={(g) => held.push(g)}
      onClose={() => {}}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Finish this gesture" }));
  await waitFor(() => expect(screen.getByText(/No answer/)).toBeTruthy());
  // THE PER-LOG ANSWER IS STILL ON SCREEN, and HELD with the gesture.
  expect(screen.getByText(/may not be recorded/)).toBeTruthy();
  expect(screen.getByText(/CREWLET_TRACKER_LOG 918280002/)).toBeTruthy();
  expect(held.at(-1)?.answer).toEqual(result);
  expect(held.at(-1)?.unanswered).toBeTruthy();
  expect(screen.getByRole("button", { name: "Finish this gesture" })).toBeTruthy();
});

// A PASTED ID THE ROUTE REFUSED CAN BE CORRECTED. After a first request was
// refused, the field was hidden and the refused id re-sent by every submit
// until the dialog was closed — `op_id_invalid` each time.
test("a refused pasted id stays editable, and a corrected one is what is sent", async () => {
  const good = answer("unknown").op_id;
  const sent = engine(
    { status: 400, body: { error: "op_id_invalid", detail: "not an id this engine minted" } },
    { status: 200, body: answer("applied") },
  );
  render(<GateDialog node="node-4" evict onHeld={() => {}} onClose={() => {}} />);
  fireEvent.change(
    screen.getByLabelText(/^Operation id of the (eviction|readmission) to finish$/),
    {
      target: { value: "not-an-id" },
    },
  );
  confirmAndPress("node-4", "Evict");
  await waitFor(() => expect(screen.getByText(/not an id this engine minted/)).toBeTruthy());
  expect(sent[0]!.query.get("op_id")).toBe("not-an-id");

  // STILL THERE, and the corrected id is the one sent.
  fireEvent.change(
    screen.getByLabelText(/^Operation id of the (eviction|readmission) to finish$/),
    {
      target: { value: good },
    },
  );
  fireEvent.click(screen.getByRole("button", { name: "Evict" }));
  await waitFor(() => expect(sent.length).toBe(2));
  expect(sent[1]!.query.get("op_id")).toBe(good);
});

// AND A REFUSED PASTED ID IS NOT TAKEN UP: cleared, the next attempt is a
// fresh gesture rather than the refused id sent again.
test("a refused pasted id, cleared, is not sent again", async () => {
  const sent = engine(
    { status: 400, body: { error: "op_id_invalid", detail: "not an id this engine minted" } },
    { status: 200, body: answer("applied") },
  );
  render(<GateDialog node="node-4" evict onHeld={() => {}} onClose={() => {}} />);
  fireEvent.change(
    screen.getByLabelText(/^Operation id of the (eviction|readmission) to finish$/),
    {
      target: { value: "not-an-id" },
    },
  );
  confirmAndPress("node-4", "Evict");
  await waitFor(() => expect(screen.getByText(/not an id this engine minted/)).toBeTruthy());
  fireEvent.change(
    screen.getByLabelText(/^Operation id of the (eviction|readmission) to finish$/),
    {
      target: { value: "" },
    },
  );
  fireEvent.click(screen.getByRole("button", { name: "Evict" }));
  await waitFor(() => expect(sent.length).toBe(2));
  expect(sent[1]!.query.get("op_id")).not.toBe("not-an-id");
  expect(sent[1]!.query.get("op_id")).toMatch(OP_ID);
});

// AND A REFUSED FIRST ATTEMPT UNDER A MINTED ID LEAVES THE FIELD THERE: an
// operator refused here — the node is live, say — may be finishing a gesture
// started on another node, and the field that takes its id was hidden the
// moment the dialog held an id of its own.
test("after a refused first attempt, an earlier gesture's id can still be pasted", async () => {
  const earlier = answer("unknown").op_id;
  const sent = engine(golden.refusals["eviction_refused"]!, {
    status: 200,
    body: answer("applied"),
  });
  render(<GateDialog node="node-4" evict onHeld={() => {}} onClose={() => {}} />);
  confirmAndPress("node-4", "Evict");
  await waitFor(() => expect(screen.getByText(/may not be evicted/)).toBeTruthy());
  fireEvent.change(
    screen.getByLabelText(/^Operation id of the (eviction|readmission) to finish$/),
    {
      target: { value: earlier },
    },
  );
  fireEvent.click(screen.getByRole("button", { name: "Evict" }));
  await waitFor(() => expect(sent.length).toBe(2));
  expect(sent[1]!.query.get("op_id")).toBe(earlier);
});
