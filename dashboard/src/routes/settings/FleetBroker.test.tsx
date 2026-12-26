/**
 * The broker panel renders the ENGINE'S OWN ANSWER: `GET /fleet/broker` as the
 * Go test in `internal/api` writes it from an `engine.BrokerView`
 * (`internal/api/testdata/fleet_broker_answer.json`), for the reason the
 * placement card reads its own golden — a fixture typed here agrees with the
 * panel whatever the engine sends.
 */

import { afterEach, describe, expect, test, vi } from "vitest";

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";

import { BrokerMembership, brokerRows, groupSummary, voterState } from "./FleetBroker.tsx";
import { ToastProvider } from "@crewlethq/ui";
import { Router } from "~/app/router.tsx";
import { toastText } from "~/testing.tsx";
import { engineFile } from "~/test/engineFiles.ts";
import type { FleetBrokerAnswer } from "~/protocol/index.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";
import type { AwayNode } from "~/contract/fleet.ts";

const golden = engineFile<FleetBrokerAnswer>("internal/api/testdata/fleet_broker_answer.json");
function answer(): FleetBrokerAnswer {
  return structuredClone(golden);
}

/** A node's peer id, as the engine's answer carries it. */
function peerOf(node: string): string {
  const n =
    golden.group!.peers.find((p) => p.name === node) ?? golden.nodes!.find((x) => x.node === node);
  if (!n) throw new Error(`the engine's answer names no ${node}`);
  return n.peer;
}

/**
 * The engine's answer as a member that restarted after these voters died
 * would give it: counted by peer id, with no name — and a finding about one
 * naming no node.
 */
function nameless(a: FleetBrokerAnswer, ...nodes: string[]): FleetBrokerAnswer {
  for (const p of a.group!.peers) if (nodes.includes(p.name)) p.name = "";
  for (const f of a.findings) if (nodes.includes(f.node)) f.node = "";
  return a;
}

/** A fetch that answers every request with `reply`, recording what was sent. */
function engine(reply: { status: number; body: unknown }): URL[] {
  const sent: URL[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      sent.push(new URL(String(input), "http://engine.test"));
      return new Response(JSON.stringify(reply.body), {
        status: reply.status,
        headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
      });
    }),
  );
  return sent;
}

function panel(a?: FleetBrokerAnswer, error?: string, onChanged?: () => void) {
  // IN A ROUTER, because a live node's name links to its own fleet page.
  return render(
    <ToastProvider>
      <Router>
        <BrokerMembership answer={a} error={error} onChanged={onChanged} />
      </Router>
    </ToastProvider>,
  );
}

describe("broker membership", () => {
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  test("every live node and every voter is a row, the voter no node is included", () => {
    // node-c is counted by the group and no live node is it: the member an
    // operator is looking for, so it must have a row of its own.
    const rows = brokerRows(answer());
    expect(rows.map((r) => r.node)).toEqual([
      "node-a",
      "node-b",
      "node-c",
      "node-d",
      "old-1",
      "sat-eu-1",
    ]);
    // EACH ROW IS KEYED BY THE PEER ID the group counts it by.
    expect(rows.find((r) => r.node === "node-c")!.peer).toBe(peerOf("node-c"));
    const gone = rows.find((r) => r.node === "node-c")!;
    expect(gone.kind).toBeUndefined();
    expect(voterState(gone.voter)).toBe("offline, last heard 1h 30m ago");
    expect(voterState(rows.find((r) => r.node === "sat-eu-1")!.voter)).toBe("not a voter");
    expect(voterState(rows.find((r) => r.node === "node-a")!.voter)).toBe("leader");
  });

  // THE HEAD COUNTS WHAT THE TABLE SHOWS: counting the group's voters said 0
  // over a table listing the one node that advertises a broker. Mutation:
  // count the voters and this reads 4.
  test("the card's count is its rows, voters and advertising nodes alike", () => {
    const { container } = panel(answer());
    expect(container.querySelector(".crewlet-card__header .crewlet-count")?.textContent).toBe(
      String(brokerRows(answer()).length),
    );
  });

  test("the group line says whose view it is and who leads — or that nobody does", () => {
    const a = answer();
    expect(groupSummary(a.group!, a.group_from)).toBe(
      "Metadata group of acme, as node-a reports it: 4 voters, led by node-a",
    );
    expect(groupSummary({ ...a.group!, leader: undefined }, a.group_from)).toBe(
      "Metadata group of acme: no leader. Electing one, or quorum lost.",
    );
  });

  test("each disagreement is said in words, and a dead member offers its removal", () => {
    panel(answer());
    expect(screen.getByText("Dead member")).toBeTruthy();
    expect(screen.getByText("Unknown broker")).toBeTruthy();
    expect(screen.getByText("no live node")).toBeTruthy();
    expect(screen.getByText("unknown")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Remove from the group" })).toBeTruthy();
  });

  // A NODE THAT RESTARTS IS A VOTER NO LIVE NODE IS, and no member to remove: its
  // broker comes back. Named by the node that says so, whatever the answering member
  // has heard, and by its bare reason where a newer node gives one of its own.
  // Mutations: read a voter's node off its name alone; say that no live node is it;
  // say an overdue one restarts, or that a stopped one is nobody's.
  test("a voter whose node is away says what the node is doing", () => {
    const said = (a: FleetBrokerAnswer) => {
      const { container, unmount } = panel(a);
      const row = [...container.querySelectorAll("tr, [role=row]")].find((r) =>
        r.textContent?.includes(peerOf("node-d")),
      );
      const text = row?.textContent ?? "";
      unmount();
      return text;
    };
    expect(said(answer())).toContain("restarting");
    expect(said(nameless(answer(), "node-d"))).toMatch(/node-d.*restarting/);
    const [away] = answer().away;
    const of = (over: Partial<AwayNode>) => ({ ...answer(), away: [{ ...away!, ...over }] });
    expect(said(of({ reason: "stop" }))).toContain("stopping");
    expect(said(of({ reason: "drain", state: "drained" }))).toContain("drained");
    expect(said(of({ reason: "drain", state: "draining" }))).toContain("draining");
    expect(said(of({ reason: "moving" }))).toContain("moving");
    // ONE THAT WAS TO BE BACK BY NOW is no node on its way back, and one that somebody stopped is
    // as it is, whether or not anything still answers for it.
    expect(said(of({ overdue: true }))).toContain("no live node");
    for (const overdue of [false, true]) {
      expect(said(of({ reason: "stop", state: "stopped", overdue }))).toContain("stopped");
    }
  });

  test("an unread group is said to be unread, never drawn as an empty one", () => {
    const a = answer();
    delete a.group;
    delete a.group_from;
    a.group_error = "node-a did not answer";
    panel(a);
    expect(
      screen.getByText(
        "Couldn’t read the metadata group: node-a did not answer. Showing what nodes advertise.",
      ),
    ).toBeTruthy();
  });

  // ONE EMBEDDED BROKER IS NOT A FAILED READ: it has no group by design, and
  // a warning naming the broker's refusal told an admin something was wrong.
  test("a solo broker is said plainly, with no warning and no group columns", () => {
    const a = answer();
    delete a.group;
    delete a.group_from;
    a.solo = true;
    a.nodes = a.nodes!.slice(0, 1);
    a.findings = [];
    const { container } = panel(a);
    expect(screen.getByText("One embedded broker, with no cluster")).toBeTruthy();
    expect(container.querySelector(".crewlet-callout")).toBeNull();
    expect(screen.queryByText(/Couldn’t read the metadata group/)).toBeNull();
    expect(screen.queryByText("not a voter")).toBeNull();
    expect(screen.queryByRole("columnheader", { name: /Voter/ })).toBeNull();
  });

  // A READ THE ENGINE REFUSED ON AUTHORITY names the grant that would admit
  // the reader — Admin, the question's own — rather than saying the
  // membership could not be read, which reads as a broker in trouble.
  test("a refused read says which grant would admit the reader", () => {
    render(
      <Router>
        <BrokerMembership
          error="unauthorized"
          refusal={{ reason: "no_grant", grants: ["admin"] }}
        />
      </Router>,
    );
    expect(
      screen.getByText(/This answer needs Admin access\. An admin can give it to you\./),
    ).toBeTruthy();
    // The sentence for a refusal NO access would change is not drawn beside it.
    expect(screen.queryByText(/no access would change that/)).toBeNull();
  });

  test("an external cluster's fleet is told whose membership it is", () => {
    panel({ node: "node-a", kind: "client", external: true, nodes: [], away: [], findings: [] });
    expect(screen.getByText("An external NATS cluster")).toBeTruthy();
    expect(screen.queryByText("Advertises")).toBeNull();
  });

  test("a voter nobody can name is still matched to its live node, and its own row by peer id", () => {
    // What a member answers once it has restarted since node-c died: node-c
    // is counted by its peer id alone, and node-b — live, and a voter — under
    // a name the answer does not carry.
    const a = nameless(answer(), "node-b", "node-c");
    const rows = brokerRows(a);
    expect(rows.map((r) => r.node)).toEqual([
      "",
      "node-a",
      "node-b",
      "node-d",
      "old-1",
      "sat-eu-1",
    ]);
    expect(rows[0]!.peer).toBe(peerOf("node-c"));
    expect(voterState(rows.find((r) => r.node === "node-b")!.voter)).toBe("current");
  });

  test("removing a voter nobody can name types its peer id and goes by the peer route", async () => {
    const gone = peerOf("node-c");
    const sent = engine({ status: 200, body: { node: "", peer: gone, by: "node-a" } });
    panel(nameless(answer(), "node-c"));
    expect(screen.getByText(`peer ${gone}`)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Remove from the group" }));
    fireEvent.change(screen.getByLabelText(`Type ${gone} to confirm`), {
      target: { value: gone },
    });
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    // SAID BY ITS TOAST, and the dialog closes: no line is left inside it.
    await waitFor(() => expect(toastText()).toMatch(/is no longer a voter/));
    expect(toastText()).toContain("Removed through node-a's system account.");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(sent[0]!.pathname).toBe(`/fleet/broker/remove-peer/${gone}`);
    expect(sent[0]!.searchParams.get("confirm")).toBe(gone);
  });

  test("removing a gone member types its id and sends no force", async () => {
    const sent = engine({
      status: 200,
      body: { node: "node-c", by: "node-a", group: { cluster: "acme", peers: [] } },
    });
    const onChanged = vi.fn();
    panel(answer(), undefined, onChanged);
    fireEvent.click(screen.getByRole("button", { name: "Remove from the group" }));
    const remove = screen.getByRole("button", { name: "Remove" });
    expect((remove as HTMLButtonElement).disabled).toBe(true);
    // A GONE MEMBER NEEDS NO FORCE, so the dialog asks for none.
    expect(screen.queryByText("Remove it although it is running")).toBeNull();
    fireEvent.change(screen.getByLabelText("Type node-c to confirm"), {
      target: { value: "node-c" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(toastText()).toContain("node-c is no longer a voter"));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(sent).toHaveLength(1);
    expect(sent[0]!.pathname).toBe("/fleet/broker/remove/node-c");
    expect(sent[0]!.searchParams.get("confirm")).toBe("node-c");
    expect(sent[0]!.searchParams.get("force")).toBeNull();
    expect(onChanged).toHaveBeenCalled();
  });

  test("a member still running is removed only as a second, forced decision", async () => {
    // node-b is live AS A MEMBER, and the finding asks for its removal: the
    // engine refuses a running member unforced, since it rejoins the group
    // at its next restart.
    const a = answer();
    a.findings = [
      { kind: "dead_member", node: "node-b", peer: peerOf("node-b"), detail: "wedged" },
    ];
    const sent = engine({
      status: 200,
      body: { node: "node-b", peer: peerOf("node-b"), by: "node-a" },
    });
    panel(a);
    fireEvent.click(screen.getByRole("button", { name: "Remove from the group" }));
    fireEvent.change(screen.getByLabelText("Type node-b to confirm"), {
      target: { value: "node-b" },
    });
    const remove = screen.getByRole("button", { name: "Remove" }) as HTMLButtonElement;
    expect(remove.disabled).toBe(true);
    fireEvent.click(screen.getByText("Remove it although it is running"));
    expect(remove.disabled).toBe(false);
    fireEvent.click(remove);
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]!.searchParams.get("force")).toBe("true");
  });

  // A NODE THAT RESTARTS WHILE ITS REMOVAL IS TYPED was dead when the button was
  // pressed, and is on its way back when it is sent.
  // Mutations: ask for force by the live nodes alone, or for one that somebody stopped, which
  // the engine removes as it is.
  test("a member on its way back is removed only as a forced decision", () => {
    const { rerender } = panel(answer());
    fireEvent.click(screen.getByRole("button", { name: "Remove from the group" }));
    const asksForce = (over?: Partial<AwayNode>) => {
      const a = answer();
      if (over) {
        a.away.push({ ...a.away[0]!, node: "node-c", peer: peerOf("node-c"), ...over });
      }
      rerender(
        <ToastProvider>
          <Router>
            <BrokerMembership answer={a} />
          </Router>
        </ToastProvider>,
      );
      return screen.queryByText("Remove it although it is running") !== null;
    };
    expect(asksForce()).toBe(false);
    expect(asksForce({ state: "starting" })).toBe(true);
    expect(asksForce({ reason: "stop", state: "draining" })).toBe(true);
    expect(asksForce({ reason: "stop", state: "stopped" })).toBe(false);
  });

  test("a voter whose node now runs as a leaf is removed without force", async () => {
    // The member sat-eu-1 was is gone for good: its node is alive as a LEAF,
    // whose broker runs no JetStream and never rejoins — so the engine removes
    // it unforced, and the dialog must not ask for a decision it does not need.
    const a = answer();
    a.group!.peers.push({
      name: "sat-eu-1",
      peer: peerOf("sat-eu-1"),
      current: false,
      offline: true,
      active: 0,
    });
    a.findings = [
      {
        kind: "dead_member",
        node: "sat-eu-1",
        peer: peerOf("sat-eu-1"),
        detail: "its node now runs as a leaf",
      },
    ];
    const sent = engine({
      status: 200,
      body: { node: "sat-eu-1", peer: peerOf("sat-eu-1"), by: "node-a" },
    });
    panel(a);
    fireEvent.click(screen.getByRole("button", { name: "Remove from the group" }));
    expect(screen.queryByText("Remove it although it is running")).toBeNull();
    fireEvent.change(screen.getByLabelText("Type sat-eu-1 to confirm"), {
      target: { value: "sat-eu-1" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]!.searchParams.get("force")).toBeNull();
  });

  test("a refusal reaches the operator with the engine's own detail and hint", async () => {
    engine({
      status: 503,
      body: {
        error: "no_leader",
        detail: "the metadata group has no leader",
        hint: "bring enough members back for a quorum",
      },
    });
    panel(answer());
    fireEvent.click(screen.getByRole("button", { name: "Remove from the group" }));
    fireEvent.change(screen.getByLabelText("Type node-c to confirm"), {
      target: { value: "node-c" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    await waitFor(() =>
      expect(screen.getByText(/bring enough members back for a quorum/)).toBeTruthy(),
    );
  });

  // THE ENGINE'S `unreadable_body` IS ITS REFUSAL of a removal whose body did
  // not reach it whole, which removed nobody: said in its sentence, never as
  // no answer. A body the reader could not read is no answer, in the reader's
  // own words, under the engine's mark or not ([RestError.unread]), which
  // under the mark claim nobody answered in front of the engine.
  // Mutations: read that code as the reader's own state, and the refusal is
  // "No answer (unreadable_body)"; name the reader's state with it, and an
  // answer cut short is a refusal; say an unread answer as a proxy's whatever
  // its mark, and the one cut short says something in front answered.
  test("the engine's unreadable_body is its refusal; a body nobody could read is no answer", async () => {
    const press = () => {
      panel(answer());
      fireEvent.click(screen.getByRole("button", { name: "Remove from the group" }));
      fireEvent.change(screen.getByLabelText("Type node-c to confirm"), {
        target: { value: "node-c" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    };
    engine({
      status: 400,
      body: {
        error: "unreadable_body",
        message: "The request body did not arrive in full. Send it again.",
      },
    });
    press();
    await waitFor(() =>
      expect(
        screen.getByText("The request body did not arrive in full. Send it again."),
      ).toBeTruthy(),
    );
    expect(screen.queryByText(/No answer/)).toBeNull();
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
    press();
    await waitFor(() => expect(screen.getByText(/No answer/)).toBeTruthy());
    expect(
      screen.getByText(/a 400 came back but could not be read, so nothing here knows what it said/),
    ).toBeTruthy();
    expect(screen.queryByText(/in front of/)).toBeNull();
  });

  // A REFUSAL NAMING NOTHING MORE IS THE ENGINE'S SENTENCE FOR ITS CODE, never
  // the bare code.
  // Mutation: say the refusal's `message`, and "conflict" is drawn.
  test("a refusal naming nothing more says the engine's sentence, not its code", async () => {
    engine({
      status: 409,
      body: { error: "conflict", message: "The group moved while this was asked." },
    });
    panel(answer());
    fireEvent.click(screen.getByRole("button", { name: "Remove from the group" }));
    fireEvent.change(screen.getByLabelText("Type node-c to confirm"), {
      target: { value: "node-c" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    await waitFor(() =>
      expect(screen.getByText("The group moved while this was asked.")).toBeTruthy(),
    );
    expect(screen.queryByText("conflict")).toBeNull();
  });

  // AND ONE THE ENGINE WROTE NO SENTENCE FOR is the dashboard's words for its
  // code ([engineWords]), never the code alone, which `message` falls back to.
  // Mutation: say `message` after the sentence, and "conflict" is drawn.
  test("a refusal naming no sentence says the dashboard's words for its code, not the code", async () => {
    engine({ status: 409, body: { error: "conflict" } });
    panel(answer());
    fireEvent.click(screen.getByRole("button", { name: "Remove from the group" }));
    fireEvent.change(screen.getByLabelText("Type node-c to confirm"), {
      target: { value: "node-c" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    // THE REFUSAL DRAWN, in whatever words: a wrong one fails below at once.
    await waitFor(() => expect(screen.getAllByText(/conflict/).length).toBeGreaterThan(0));
    expect(screen.queryByText("conflict")).toBeNull();
    expect(screen.getByText("The engine refused this (conflict).")).toBeTruthy();
  });
});
