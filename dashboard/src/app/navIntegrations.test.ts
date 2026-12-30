/**
 * The Integrations page stands in the sidebar where every sentence says it does: the
 * dashboard's and, through `internal/seataccess`'s gate, the engine's.
 */

import { expect, test } from "vitest";
import { INTEGRATIONS_PAGE } from "~/contract/integrations.ts";
import { SIDEBAR_GROUPS, workspaceRow } from "./nav.ts";

test("the sidebar has the Integrations page where sentences send people", () => {
  const row = workspaceRow("integrations");
  const group = SIDEBAR_GROUPS.find((g) => g.place === row?.place);
  expect(`${group?.label} › ${row?.label}`).toBe(INTEGRATIONS_PAGE);
});
