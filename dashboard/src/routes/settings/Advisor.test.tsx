/**
 * Settings › Advisor: what the Advisor may do with nobody asked, the engine's own row of it,
 * changed in place as a patch of its one key.
 */

import { act, cleanup, fireEvent, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import type { SettingsAnswer } from "~/contract/settings.ts";
import type { CompanyDocument } from "~/protocol/index.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import {
  engineAnswer,
  mountSettings,
  savedAnswer,
  stubEngine,
  validAnswer,
} from "~/test/settingsScreen.tsx";
import { AdvisorSettings } from "./Advisor.tsx";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "";
});

const DOC = { name: "Acme", advisor: { model: "assistant" } } as unknown as CompanyDocument;

const SETTINGS: SettingsAnswer = {
  settings: [
    {
      key: "advisor.acts_alone",
      group: "advisor",
      kind: "switch",
      value: true,
      default: true,
      set: false,
      off: false,
      has_off: false,
    },
  ],
};

// THE SWITCH SAYS WHAT IT LETS THE ADVISOR DO, on the page and in both its states, and turning
// it off writes its one key. Mutations: send the whole advisor block; draw On and Off; leave
// out what the few things are.
test("what the Advisor may do by itself is said, and turned off as one key", async () => {
  const calls = stubEngine((call) => {
    if (call.method === "GET") return engineAnswer(DOC, 200, { ETag: '"r1"' });
    if (call.path.includes("dry_run=true")) return validAnswer();
    return savedAnswer();
  });
  mountSettings(<AdvisorSettings />, { settings: SETTINGS }, { hash: "#/settings/advisor" });
  await act(afterMicrotasks);
  expect(
    screen.getByText(
      /test a model or a tool server, ask a model's vendor again, try again .* and repair damaged copies/,
    ),
  ).toBeDefined();
  const row = within(screen.getByRole("table", { name: "Without asking" })).getByRole("row", {
    name: /What it may do by itself/,
  });
  expect(within(row).getByText("A few harmless things")).toBeDefined();
  expect(within(row).getByText("Default")).toBeDefined();

  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: "Change What it may do by itself" }));
  });
  const choices = screen.getAllByRole("radio");
  expect(choices.map((c) => c.textContent)).toEqual([
    "Default (A few harmless things)",
    "A few harmless things",
    "Nothing",
  ]);
  fireEvent.click(choices[2]!);
  await act(async () => {
    fireEvent.submit(choices[2]!.closest("form")!);
  });
  await act(afterMicrotasks);
  const save = calls.find((c) => c.method === "PATCH" && !c.path.includes("dry_run"));
  expect(save!.body).toEqual({
    advisor: { acts_alone: false },
    _summary: "Advisor: What it may do by itself set to Nothing (advisor.acts_alone)",
  });
});
