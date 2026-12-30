/**
 * The pages sentences send people to stand in the navigation where every sentence says
 * they do: the dashboard's and, through `internal/wordsgate`'s gate, the engine's.
 */

import { expect, test } from "vitest";
import { INTEGRATIONS_PAGE } from "~/contract/integrations.ts";
import { MODELS_PAGE } from "~/contract/models.ts";
import { crumbsFor } from "./crumbs.ts";
import { SIDEBAR_GROUPS, workspaceRow } from "./nav.ts";
import { MODELS_PATH } from "./routes.ts";

test("the sidebar has the Integrations page where sentences send people", () => {
  const row = workspaceRow("integrations");
  const group = SIDEBAR_GROUPS.find((g) => g.place === row?.place);
  expect(`${group?.label} › ${row?.label}`).toBe(INTEGRATIONS_PAGE);
});

test("Settings has the models' page where sentences send people", () => {
  const trail = crumbsFor([...MODELS_PATH]).map((c) => c.label);
  expect(trail.join(" › ")).toBe(MODELS_PAGE);
});
