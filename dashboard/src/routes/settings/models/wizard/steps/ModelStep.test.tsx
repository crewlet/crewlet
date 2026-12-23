/**
 * The Model step: the harness's own aliases as choices, and "Another model" for
 * any other id.
 *
 * The invariant: an edit opens on the choice its model is, whenever the
 * aliases arrive. They come from a query that answers after the first render,
 * and the step decided once, on that render, that `haiku` was "another
 * model". Until the reader chooses, the choice is read from the aliases as
 * they stand; once they choose, it is theirs.
 */

import { useState } from "react";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import type { ModelsAnswer } from "~/protocol/models.ts";
import { emptyDraft, type Draft } from "../draft.ts";
import { EXECUTORS } from "../../fixtures.ts";
import { ModelStep } from "./ModelStep.tsx";

// What the harness answered: Haiku runs a model the catalogue does not list yet.
const ALIASES = [
  { id: "opus", name: "Opus", model: "claude-opus-5-5" },
  { id: "sonnet", name: "Sonnet", model: "claude-sonnet-5-5" },
  { id: "haiku", name: "Haiku", model: "claude-haiku-9-9" },
];

const listing = vi.hoisted(() => ({ answer: null as unknown }));
vi.mock("~/lib/useQuery.ts", () => ({
  useQuery: () => ({
    data: listing.answer,
    loading: listing.answer === null,
    error: null,
    refusal: null,
    refetch: () => {},
  }),
}));

const answered: ModelsAnswer = {
  source: "models.dev",
  fetched_at: null,
  provider: "anthropic",
  aliases: ALIASES,
  models: [
    { id: "claude-opus-5-5", name: "Claude Opus 5.5" },
    { id: "claude-sonnet-5-5", name: "Claude Sonnet 5.5" },
    { id: "claude-haiku-4-5", name: "Claude Haiku 4.5" },
  ],
  docs_url: "https://example.com/models",
};

let latest: Draft;
function Step({ model, method = "api-key" }: { model: string; method?: Draft["method"] }) {
  const [draft, setDraft] = useState<Draft>({
    ...emptyDraft(EXECUTORS),
    key: "fast",
    model,
    method,
  });
  latest = draft;
  return (
    <ModelStep
      draft={draft}
      error={undefined}
      effortError={undefined}
      onChange={(next) => setDraft((d) => ({ ...d, model: next }))}
      onEffort={(effort) => setDraft((d) => ({ ...d, effort }))}
    />
  );
}

/** Opens the step as an edit does: the aliases answer only after the first render. */
function openEdit(model: string, method?: Draft["method"], answer = answered) {
  listing.answer = null;
  const view = render(<Step model={model} method={method} />);
  listing.answer = answer;
  view.rerender(<Step model={model} method={method} />);
}

const checked = (name: string | RegExp) =>
  (screen.getByRole("radio", { name }) as HTMLInputElement).checked;

afterEach(() => {
  cleanup();
  listing.answer = null;
});

test.each(ALIASES)(
  "an edit of a model on $id opens on $name, however late the aliases answer",
  ({ id, name }) => {
    openEdit(id);
    expect(checked(new RegExp(`^${name}`))).toBe(true);
    expect(checked(/^Another model/)).toBe(false);
    expect(screen.queryByRole("combobox", { name: /Model id/ })).toBeNull();
    expect(latest.model).toBe(id);
  },
);

test("an alias names the model the harness runs it as today, by the catalogue's name or its id", () => {
  openEdit("opus");
  expect(screen.getByText("Runs Claude Opus 5.5 today.")).toBeTruthy();
  expect(screen.getByText("Runs Claude Sonnet 5.5 today.")).toBeTruthy();
  expect(screen.getByText("Runs claude-haiku-9-9 today.")).toBeTruthy();
});

test.each(["cloud", "unchanged"] as const)(
  "a %s sign-in, which may run an alias elsewhere, names no model",
  (method) => {
    openEdit("opus", method);
    expect(screen.getAllByText("Claude Code picks the model on this sign-in.")).toHaveLength(3);
    expect(screen.queryByText(/today/)).toBeNull();
  },
);

// A HARNESS THAT COULD NOT BE ASKED COSTS ITS NAMES ALONE: the field still takes
// any id with the catalogue's suggestions, and says what is missing and why.
test("a harness that could not be asked for its names says why, and any id is still taken", () => {
  openEdit("opus", "api-key", {
    ...answered,
    aliases: [],
    aliases_reason: "claude is not installed on this node",
  });
  expect(screen.queryByRole("radio")).toBeNull();
  const field = screen.getByRole("combobox", { name: /^Model/ }) as HTMLInputElement;
  expect(field.value).toBe("opus");
  expect(
    screen.getByText(
      /Suggestions from models\.dev\. Claude Code's own names are missing: claude is not installed on this node\.$/,
    ),
  ).toBeTruthy();
});

test("a full model id opens on Another model, named as the catalogue names it and said to be a fixed version", () => {
  openEdit("claude-haiku-4-5");
  expect(checked(/^Another model/)).toBe(true);
  expect(checked(/^Haiku/)).toBe(false);
  expect((screen.getByRole("combobox", { name: /Model id/ }) as HTMLInputElement).value).toBe(
    "claude-haiku-4-5",
  );
  expect(screen.getByText("Claude Haiku 4.5, a fixed version.")).toBeTruthy();
  expect(screen.queryByText("Any model id the harness takes.")).toBeNull();
});

test("an id the catalogue does not list is described as any id the harness takes", () => {
  openEdit("claude-experimental-x");
  expect(checked(/^Another model/)).toBe(true);
  expect(screen.getByText("Any model id the harness takes.")).toBeTruthy();
  expect(screen.queryByText(/a fixed version/)).toBeNull();
});

test("once the reader chooses, the choice is theirs: Another model stays chosen while its field is empty", () => {
  openEdit("haiku");
  fireEvent.click(screen.getByRole("radio", { name: /^Another model/ }));
  expect(latest.model).toBe("");
  expect(checked(/^Another model/)).toBe(true);
  fireEvent.click(screen.getByRole("radio", { name: /^Sonnet/ }));
  expect(latest.model).toBe("sonnet");
  expect(checked(/^Sonnet/)).toBe(true);
});

// THE EFFORT CONTROL OFFERS THE HARNESS'S OWN LEVELS ON EVERY MODEL, one nobody
// here has heard of included: what a level does on it is the harness's to say. A
// harness with no setting says why instead of offering one.
test.each(["opus", "claude-haiku-4-5", "a-model-shipped-today"])(
  "the effort control offers every level the harness takes on %s",
  (model) => {
    openEdit(model);
    fireEvent.click(screen.getByRole("combobox", { name: /Reasoning effort/ }));
    for (const level of ["Harness default", "low", "medium", "high", "xhigh", "max"])
      expect(screen.getByRole("option", { name: level })).toBeTruthy();
    fireEvent.mouseDown(screen.getByRole("option", { name: "xhigh" }));
    expect(latest.effort).toBe("xhigh");
  },
);

test("a harness with no effort setting says why", () => {
  render(
    <ModelStep
      draft={{ ...emptyDraft(EXECUTORS), harness: "qwen-code", model: "qwen3-coder-plus" }}
      error={undefined}
      effortError={undefined}
      onChange={() => {}}
      onEffort={() => {}}
    />,
  );
  expect(screen.queryByRole("combobox", { name: /Reasoning effort/ })).toBeNull();
  expect(
    screen.getByText(
      /No reasoning effort setting here. Qwen Code reads its reasoning effort only from its own settings file/,
    ),
  ).toBeTruthy();
});
