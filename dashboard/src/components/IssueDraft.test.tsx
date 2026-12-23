/**
 * The editor of an issue drafted for a likely bug in Crewlet: whose text it
 * holds as the page learns more, what this tab keeps of it, what Ask Crewlet
 * reads and sets, and what leaves the browser on each press.
 */

import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { ClientContext } from "~/lib/store-hooks.ts";
import type { StepsCounted } from "~/lib/issueDraft.ts";
import type { StepMark } from "~/lib/phases.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { context, openFrame, setDraft } from "~/routes/artifacts/draftTesting.ts";
import { healthFrame } from "~/test/health.ts";
import { IssueDrafts, StepIssueDraft } from "./IssueDraft.tsx";

afterEach(() => {
  cleanup();
  sessionStorage.clear();
});

const mark = (last: string): StepMark => ({
  tool: "mcp__crewlet__work_update",
  call: "",
  made: 1,
  failed: 1,
  worked: false,
  first: "",
  last,
  harness: "",
  release: "",
  runIn: "",
  cause: "crewlet",
  why: "",
});

/** The editor in a page whose engine runs v0.2.0, and a way to draw it again as the page would. */
function mount(last: string, counted?: StepsCounted, about = "finding/1") {
  const store = new Store();
  store.applyHealth(healthFrame({ version: "v0.2.0" }));
  const socket = new LiveSocket(store);
  const page = (words: string, count?: StepsCounted) => (
    <ClientContext.Provider value={{ store, socket }}>
      <IssueDrafts>
        <StepIssueDraft about={about} mark={mark(words)} counted={count} />
      </IssueDrafts>
    </ClientContext.Provider>
  );
  const { rerender } = render(page(last, counted));
  return { store, again: (words: string, count?: StepsCounted) => rerender(page(words, count)) };
}

const title = () => screen.getByRole<HTMLInputElement>("textbox", { name: "Title" });
const text = () => screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Description" });
const press = () => screen.getByRole("link", { name: /Open on GitHub/ });
const opened = () => new URL(press().getAttribute("href")!).searchParams;

// THE PAGE LEARNS MORE WHILE A PERSON WRITES: a finding is checked every hour. A
// draft nobody touched says the newest, and one somebody changed is theirs.
//
// Mutations, each red: hold the first draft; draw the newest over an edit.
test("a draft follows the page until a person changes it", () => {
  const { store, again } = mount("exit code 1", { turns: 3, agents: 1, crewlet: 3 });
  expect(text().value).toContain("3 turns of 1 agent");
  expect(text().value).toContain("Crewlet version: v0.2.0");
  again("exit code 2", { turns: 4, agents: 2, crewlet: 4 });
  expect(title().value).toBe("mcp__crewlet__work_update: exit code 2");
  expect(text().value).toContain("4 turns of 2 agents");

  fireEvent.change(text(), { target: { value: "Mine." } });
  again("exit code 3", { turns: 5, agents: 2, crewlet: 5 });
  act(() => store.applyHealth(healthFrame({ version: "v0.3.0" })));
  expect(text().value).toBe("Mine.");
  expect(title().value).toBe("mcp__crewlet__work_update: exit code 2");
});

// WHAT SOMEBODY WROTE IS THE TAB'S UNTIL THEY LET IT GO: folding the draft away or
// leaving its page unmounts it. Another draft holds none of it, and discarding it
// gives back the draft the page would make now.
//
// Mutations, each red: keep nothing; keep every draft under one key; discard on
// screen alone; offer to discard what nobody wrote.
test("what somebody wrote is there when the draft is drawn again", () => {
  const discard = () => screen.queryByRole("button", { name: "Discard changes" });
  mount("exit code 1");
  expect(discard()).toBeNull();
  fireEvent.change(text(), { target: { value: "Mine." } });
  fireEvent.change(title(), { target: { value: "Mine too" } });
  cleanup();
  mount("exit code 1", undefined, "finding/2");
  expect(title().value).toBe("mcp__crewlet__work_update: exit code 1");
  cleanup();
  mount("exit code 2");
  expect([title().value, text().value]).toEqual(["Mine too", "Mine."]);

  fireEvent.click(discard()!);
  expect(title().value).toBe("mcp__crewlet__work_update: exit code 2");
  expect(text().value).toContain("## What happened");
  expect(discard()).toBeNull();
  cleanup();
  mount("exit code 3");
  expect(title().value).toBe("mcp__crewlet__work_update: exit code 3");
});

// A BROWSER THAT REFUSES STORAGE takes nothing but the keeping: the draft holds
// what is written in it for as long as it is on screen.
//
// Mutation: let the refusal through.
test("a browser that keeps nothing still lets a person write", () => {
  const refused = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new DOMException("denied", "SecurityError");
  });
  try {
    const { again } = mount("exit code 1");
    fireEvent.change(text(), { target: { value: "Mine." } });
    again("exit code 2");
    expect(text().value).toBe("Mine.");
    expect(refused).toHaveBeenCalled();
  } finally {
    refused.mockRestore();
  }
});

// ASK CREWLET READS EVERY DRAFT OPEN ON THE PAGE as the one draft a page carries, and
// a change a person approved lands in the field it names and is theirs from then
// on, kept as their own words are.
//
// Mutations, each red: tell it of no draft; tell it of the last one alone; put two
// at one place; take a title GitHub would not.
test("the drafts on a page are one draft Ask Crewlet reads and sets", () => {
  openFrame("live.turn");
  const store = new Store();
  const shown = () =>
    render(
      <ClientContext.Provider value={{ store, socket: new LiveSocket(store) }}>
        <IssueDrafts>
          <StepIssueDraft about="turn/0" place={100} mark={mark("exit code 1")} />
          <StepIssueDraft about="turn/1" place={101} mark={mark("exit code 2")} />
        </IssueDrafts>
      </ClientContext.Provider>,
    );
  shown();
  const fields = () => context().draft?.fields.map((f) => `${f.path}: ${f.value.split("\n")[0]}`);
  expect(fields()).toEqual([
    "issue_100.title: mcp__crewlet__work_update: exit code 1",
    "issue_100.description: ## What happened",
    "issue_101.title: mcp__crewlet__work_update: exit code 2",
    "issue_101.description: ## What happened",
  ]);
  for (const bad of [" ", "two\nlines"]) {
    expect(setDraft({ "issue_101.title": bad })).toMatchObject({ outcome: "invalid" });
  }
  expect(
    setDraft({ "issue_101.title": "work_update fails", "issue_101.description": "Said shorter." }),
  ).toMatchObject({ outcome: "applied" });
  cleanup();
  expect(context().draft ?? null).toBeNull();
  shown();
  expect(fields()).toEqual([
    "issue_100.title: mcp__crewlet__work_update: exit code 1",
    "issue_100.description: ## What happened",
    "issue_101.title: work_update fails",
    "issue_101.description: Said shorter.",
  ]);
});

// GITHUB'S FORM OPENS WITH THE FIELDS AS THEY STAND, in a tab of its own that is
// never told which dashboard it came from, below the words that say what to take
// out: opening it sends the text.
//
// Mutations, each red: link the draft as it was first made; say what to take out
// after the press.
test("the press opens what the fields hold, under what to take out", () => {
  mount("exit code 1");
  fireEvent.change(title(), { target: { value: "work_update fails" } });
  fireEvent.change(text(), { target: { value: "It fails & fails." } });
  expect(Object.fromEntries(opened())).toEqual({
    title: "work_update fails",
    body: "It fails & fails.",
  });
  expect(press().getAttribute("target")).toBe("_blank");
  expect(press().getAttribute("rel")).toContain("noreferrer");
  const warning = screen.getByText("An issue is public");
  expect(warning.compareDocumentPosition(press()) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(screen.getByRole("link", { name: /private report/ }).getAttribute("href")).toBe(
    "https://github.com/crewlet/crewlet/security/advisories/new",
  );
});

// A TEXT GITHUB'S SIGN-IN WOULD LOSE is copied, and the page says so: opened
// without it, the form's empty description reads as the draft being lost.
//
// Mutations, each red: say nothing of it; copy the draft as it was first made.
test("a description too long for a link is said to be one to copy", async () => {
  const writeText = vi.fn().mockResolvedValue(undefined);
  const had = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  try {
    mount("exit code 1");
    expect(screen.queryByText(/too long for a link/)).toBeNull();
    const long = "a".repeat(8_000);
    fireEvent.change(text(), { target: { value: long } });
    expect(screen.getByText(/too long for a link/)).toBeDefined();
    expect([...opened().keys()]).toEqual(["title"]);
    fireEvent.click(screen.getByRole("button", { name: "Copy the description" }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(long));
  } finally {
    if (had) Object.defineProperty(navigator, "clipboard", had);
    else delete (navigator as unknown as Record<string, unknown>).clipboard;
  }
});
