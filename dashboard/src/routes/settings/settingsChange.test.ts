/** How a change of settings reads before it is made, a node's or that of all nodes. */

import { expect, test } from "vitest";
import { moveGroups } from "./settingsChange.ts";

// WHAT MOVES IS WHAT SOMEBODY SEES CHANGE: one that nobody gave had a value all the same.
// Mutations: say of every such one that it is new; draw one set to what it had as moving to the same;
// put them all on one card.
test("a change goes from what each setting had, on the card that it is on", () => {
  const had: Record<string, unknown> = { "stream.replicas": 3, "node.max_concurrent": 4 };
  const moves = [
    { path: "stream.replicas", class: "fleet", person: false, after: 5 },
    { path: "node.max_concurrent", class: "open", person: false, after: 4 },
    { path: "stream.event_retention_hours", class: "fleet", person: false, before: 24 },
    { path: "node.roles", class: "open", person: false, after: ["data"] },
  ];
  expect(moveGroups(moves, (path) => had[path], "Not set")).toEqual([
    {
      key: "Broker",
      subject: "Broker",
      subjectText: "Broker",
      rows: [
        { kind: "changed", label: "Copies of every stream", from: "3", to: "5" },
        { kind: "changed", label: "Events are kept for", from: "1 day", to: "Not set" },
      ],
    },
    {
      key: "Node",
      subject: "Node",
      subjectText: "Node",
      rows: [
        { kind: "added", label: "Turns at once", to: "4" },
        { kind: "added", label: "Roles", to: "data" },
      ],
    },
  ]);
});
