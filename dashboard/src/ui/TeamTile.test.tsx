/** A team's tile: whose tint it is, and that every tint is drawn. */
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { cleanup, render } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import { TeamTile, teamTint } from "./TeamTile.tsx";

afterEach(cleanup);

const tile = (team: { id: string; name: string }) => {
  const { container } = render(<TeamTile team={team} />);
  return container.querySelector<HTMLElement>(".team-tile")!;
};

// Mutation: take the tint from the name.
test("a team that is renamed keeps its tint and takes its new letter", () => {
  const names = ["Platform", "Delivery", "Infrastructure", "Quality", "Support", "Research"];
  const tiles = names.map((name) => tile({ id: "core", name }));
  expect(new Set(tiles.map((t) => t.dataset.tint)).size).toBe(1);
  expect(tiles.map((t) => t.textContent)).toEqual(["P", "D", "I", "Q", "S", "R"]);
});

// Mutation: leave a tint out of the sheet, or hand every key the same one.
test("keys spread over the tints, and the sheet draws every one", () => {
  const sheet = readFileSync(resolve("src/styles/components.css"), "utf8");
  const tints = new Set(Array.from({ length: 200 }, (_, n) => teamTint(`team-${n}`)));
  expect(tints.size).toBe(4);
  for (const tint of tints) expect(sheet).toContain(`.team-tile[data-tint="${tint}"]`);
});

// A LETTER SAYS NOTHING READ ALOUD: the name stands beside it. Mutation: drop `aria-hidden`.
test("it is hidden from a reader who hears the page", () => {
  expect(tile({ id: "core", name: "élan" }).getAttribute("aria-hidden")).toBe("true");
  expect(tile({ id: "core", name: "élan" }).textContent).toBe("É");
});
