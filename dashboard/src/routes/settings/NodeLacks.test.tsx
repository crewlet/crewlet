/** What Settings › Nodes says of a machine without what agents need, and of an agent that runs nowhere. */

import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import { groupNotices, NoticeList } from "@crewlethq/ui";
import { NodeLacksCard, unplaceableNotices } from "./NodeLacks.tsx";
import type { FleetNode, UnplaceableSeat } from "~/protocol/types.ts";
import { TestClient } from "~/test/client.tsx";

afterEach(cleanup);

const node = (lacks?: FleetNode["lacks"]): FleetNode => ({
  id: "core-1",
  roles: [],
  broker: "member",
  seats: 0,
  ...(lacks ? { lacks } : {}),
});

/** Each notice of the list on the page: its title, its lines and its detail. */
const notices = () =>
  [...document.querySelectorAll<HTMLElement>(".crewlet-notice-list__item")].map((el) => ({
    el,
    title: el.querySelector(".crewlet-notice-list__title")?.textContent,
    line: el.querySelector(".crewlet-notice-list__line")?.textContent ?? "",
    detail: el.querySelector(".crewlet-notice-list__detail")?.textContent ?? "",
  }));

// WHAT A PERSON READS IS WHAT TO PUT THERE, and for whom: of a cell in the node's own words, which name the
// image or the daemon that it stumbled over.
//
// Mutations, each red: say one thing's words of another; leave out who needs it; take another node's word on
// its cell, or the word of one that is ready; draw the card where nothing is missing.
test("a node says what it is without, who needs it and what to do", async () => {
  const cell = (over: object) => ({ detail: "", fix: null, checked_at: null, ...over });
  const runners = {
    default_run_in: "container",
    declared: true,
    cells: {},
    nodes: [
      { id: "core-2", container: cell({ state: "not_ready", detail: "another node's" }) },
      {
        id: "core-1",
        direct: cell({ state: "ready", detail: "a job starts here" }),
        container: cell({
          state: "not_ready",
          detail: "docker did not answer a version read within 5s",
          fix: "Start Docker on this node",
        }),
      },
    ],
  };
  render(
    <TestClient answers={{ llm_runners: runners }}>
      <NodeLacksCard
        node={node([
          { kind: "cell", name: "container", seats: ["dev", "qa"] },
          { kind: "cell", name: "direct", seats: ["pm"] },
          { kind: "cell", name: "kubernetes", seats: ["pm"] },
          { kind: "program", name: "codex", seats: ["qa"] },
          { kind: "box-program", name: "claude", seats: ["dev"] },
          { kind: "sign-in", name: "opus", seats: ["dev"] },
          { kind: "gpu", name: "a100", seats: ["dev"] },
        ])}
      />
    </TestClient>,
  );
  await screen.findByText(/did not answer/);
  // ALL OF THEM, past what the list folds.
  fireEvent.click(screen.getByRole("button", { name: "Show 4 more" }));
  await screen.findByText(/a100/);
  expect(notices().map(({ title, line, detail }) => [title, line, detail])).toEqual([
    [
      "No run starts in a container here",
      "Needed by: dev, qa",
      "Docker did not answer a version read within 5s. Start Docker on this node.",
    ],
    ["No run starts beside the engine here", "Needed by: pm", ""],
    ["No run starts in a pod from here", "Needed by: pm", ""],
    [
      "The engine doesn’t find codex here",
      "Needed by: qa",
      "Install it for the user that the engine runs as, in a directory on the engine’s PATH.",
    ],
    [
      "A run doesn’t find claude here",
      "Needed by: dev",
      "Install it for the user that the engine runs as.",
    ],
    ["Nothing signs opus in here", "Needed by: dev", "Sign it in from its page, which says how."],
    ["There is no a100 here", "Needed by: dev", ""],
  ]);
  const to = (name: string) => screen.getAllByRole("link", { name })[0]!.getAttribute("href");
  expect(to("qa")).toBe("#/company/org/seats/qa");
  expect(to("its page")).toBe("#/settings/models/opus");
});

test("a node with everything draws nothing, and asks nothing", () => {
  const asked: string[] = [];
  const view = render(
    <TestClient asked={asked}>
      <NodeLacksCard node={node()} />
    </TestClient>,
  );
  expect(view.container.textContent).toBe("");
  expect(asked).toEqual([]);
});

// AGENTS WITH ONE REASON ARE ONE ROW: one thing put on one node has them all run. Each thing is said once,
// with the nodes without it.
//
// Mutations, each red: one row an agent; one reason for two that wait for different nodes; say a thing once
// per node; leave out the node it waits for, or those that take nobody now; offer one agent's page for several.
test("agents that run nowhere are told by what keeps them from every node", () => {
  const on = (...nodes: string[]) =>
    nodes.map((n) => ({ node: n, lacks: [{ kind: "cell", name: "container" }] }));
  const unsigned = [{ node: "core-1", lacks: [{ kind: "sign-in", name: "opus" }] }];
  const seats: UnplaceableSeat[] = [
    { handle: "any", placement: {}, closed: ["n1", "n2", "n3", "n4", "n5"] },
    { handle: "busy", placement: {}, missing: on("core-1"), closed: ["core-3"] },
    { handle: "dev", placement: {}, missing: on("core-1", "core-2") },
    { handle: "gpu", placement: { node: "core-9" } },
    {
      handle: "mixed",
      placement: {},
      missing: [
        ...on("core-1"),
        { node: "core-2", lacks: [{ kind: "box-program", name: "codex" }] },
      ],
    },
    { handle: "pm", placement: {}, missing: unsigned, waits_for: "laptop-1" },
    { handle: "qa", placement: {}, missing: on("core-1", "core-2") },
    { handle: "ux", placement: {}, missing: unsigned, waits_for: "laptop-2" },
    { handle: "wide", placement: {}, missing: on("n1", "n2", "n3", "n4", "n5") },
  ];
  render(
    <NoticeList
      collapseAfter={9}
      notices={groupNotices(unplaceableNotices(seats), { count: (s) => `${s.length} roles` })}
    />,
  );
  const last = "That’s where the work was last done, and no node that’s up is signed in for it: ";
  expect(notices().map(({ title, line, detail }) => [title, line, detail])).toEqual([
    [
      "any: Waits for n1, n2, n3 or 2 more",
      "",
      "n1, n2, n3 and 2 more could do the work, but take no agents right now.",
    ],
    [
      "busy: Waits for core-3",
      "",
      "core-3 could do the work, but takes no agents right now; no run starts in a container on core-1.",
    ],
    [
      "2 roles: Can’t be placed",
      "dev, qa",
      "Because no run starts in a container on core-1 and core-2.",
    ],
    ["gpu: Can’t be placed", "", "Because no live node that runs seats is named core-9."],
    [
      "mixed: Can’t be placed",
      "",
      "Because no run starts in a container on core-1; a run doesn’t find codex on core-2.",
    ],
    ["pm: Waits for laptop-1", "", `${last}nothing signs opus in on core-1.`],
    ["ux: Waits for laptop-2", "", `${last}nothing signs opus in on core-1.`],
    ["wide: Can’t be placed", "", "Because no run starts in a container on n1, n2, n3 and 2 more."],
  ]);
  const links = (i: number) =>
    within(notices()[i]!.el)
      .getAllByRole("link")
      .map((a) => a.getAttribute("href"));
  expect(links(1)).toEqual([
    "#/settings/nodes/core-3",
    "#/settings/nodes/core-1",
    "#/company/org/seats/busy",
  ]);
  expect(links(2)).toEqual(["#/settings/nodes/core-1", "#/settings/nodes/core-2"]);
  expect(links(3)).toEqual(["#/company/org/seats/gpu"]);
});
