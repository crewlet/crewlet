/**
 * Creating a fleet: its members are any models on one harness, each said by
 * the model it runs, since the person ticking them decides what its seats may
 * run on. The first member sets the harness and suggests the name.
 */

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost } from "@crewlethq/ui";
import { Router } from "~/app/router.tsx";
import { TestClient } from "~/test/client.tsx";
import { modelEntry, modelsData } from "../fixtures.ts";
import { nameKey } from "../modelNames.ts";
import { FleetFlow } from "./FleetWizard.tsx";

const writes = vi.hoisted(() => ({
  created: [] as { key: string; body: Record<string, unknown> }[],
}));
vi.mock("~/protocol/configWrite.ts", async (actual) => ({
  ...(await actual<typeof import("~/protocol/configWrite.ts")>()),
  createEntity: async (_kind: string, key: string, body: Record<string, unknown>) => {
    writes.created.push({ key, body });
    return { kind: "saved", revisionId: "r2", epoch: 2, warnings: [], derived: null };
  },
}));

const planA = modelEntry({ key: "plan-a", model: "opus" });

beforeEach(() => {
  writes.created = [];
  window.location.hash = "#/settings/models?fleet=new";
  render(
    <TestClient>
      <LayerHost>
        <Router>
          <FleetFlow
            data={modelsData({
              entries: [
                planA,
                modelEntry({ key: "plan-b", model: "sonnet" }),
                modelEntry({ key: "review", harness: "codex", model: "gpt-6.1" }),
              ],
              names: new Map([[nameKey(planA), "Claude Opus 5.5"]]),
            })}
            fleetKey="new"
          />
        </Router>
      </LayerHost>
    </TestClient>,
  );
});

afterEach(cleanup);

const box = (key: string) =>
  screen.getByRole("checkbox", { name: new RegExp(`^${key}`) }) as HTMLInputElement;
const said = (key: string) => box(key).closest("label")?.textContent ?? "";
const press = (name: string) => fireEvent.click(screen.getByRole("button", { name }));

// Mutations: hold out a model with another id; let one on another harness in.
test("a fleet takes any models on one harness, each said by the model it runs", async () => {
  expect(said("plan-a")).toContain("Plan · Claude Opus 5.5");
  expect(said("plan-b")).toContain("Plan · sonnet");
  fireEvent.click(box("plan-a"));
  expect(box("plan-b").disabled).toBe(false);
  expect(box("review").disabled).toBe(true);
  expect(said("review")).toContain("Runs on Codex; this fleet runs on Claude Code.");
  // THE NAME FOLLOWS THE FIRST MEMBER'S MODEL until it is typed.
  const name = screen.getByRole("textbox", { name: /Fleet name/ }) as HTMLInputElement;
  expect(name.value).toBe("Claude Opus 5.5");
  fireEvent.click(box("plan-b"));
  expect(name.value).toBe("Claude Opus 5.5");
  press("Continue");
  press("Continue");
  press("Review and create");
  await waitFor(() => expect(writes.created).toHaveLength(1));
  expect(writes.created[0]).toEqual({
    key: "claude-opus-5-5",
    body: { name: "Claude Opus 5.5", strategy: "balanced", members: ["plan-a", "plan-b"] },
  });
});
