/**
 * What a fleet answer is missing, read once per node however many answers
 * name it: the note and a widget's gaps both count from this.
 */

import { expect, test } from "vitest";

import { missingFrom } from "./coverage.ts";

const node = (id: string, answered: boolean, error = "") => ({ id, answered, error });

test("a node silent on two answers is named once, with the first reason", () => {
  const got = missingFrom([
    { complete: false, nodes: [node("b", false, "no answer inside the fleet read budget")] },
    undefined,
    { complete: false, nodes: [node("a", true), node("b", false, "a newer protocol")] },
  ]);
  expect(got).toEqual({
    nodes: [{ id: "b", error: "no answer inside the fleet read budget" }],
    incomplete: true,
  });
});
