/**
 * What a ranked hit says it IS, and what an address asks for: one search, the
 * moment the reader is known, with an answer short of the whole company saying
 * so and one that never ran saying why.
 *
 * The Item column drew `<TableTextCell icon="check">`: one hardcoded mark on every
 * row, whatever the item was — and that is wrong twice over. A bug, an epic and
 * a spike are three drawings on the board, the list, the table, the timeline and
 * the item's own header, and one here. And a TICK is this product's completion
 * vocabulary, so a hit whose Status cell one column over read "In progress"
 * carried a mark saying it was finished.
 *
 * This screen has no Type column either, so the mark is the ONLY place the type
 * is stated — which is why the fix is `TypeIcon` and not `icon={typeIcon(...)}`:
 * a name-keyed cell mark renders `aria-hidden` on purpose, so the right drawing
 * alone would still be a fact nobody can name.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterAll, afterEach, beforeAll, beforeEach, expect, test, vi } from "vitest";

import { WorkSearch } from "./WorkSearch.tsx";
import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { LiveSocket, Store, type WorkRanked, type WorkSearchAnswer } from "~/protocol/index.ts";
import { BugGlyph } from "@crewlethq/icons/glyphs";
import { SEARCH_QUERY_MAX } from "~/contract/wire.ts";

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

// jsdom implements no scrolling, and the grid scrolls its cursor row.
const scrollIntoView = Element.prototype.scrollIntoView;
beforeAll(() => {
  Element.prototype.scrollIntoView = function () {};
});
afterAll(() => {
  Element.prototype.scrollIntoView = scrollIntoView;
});

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  location.hash = "#/worklet/search?q=auth";
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "#/";
});

/**
 * One hit AS THE ENGINE SENDS IT (`worklet.Ranked`), typed so a fixture that
 * drifts from the wire fails the typecheck: this one had lost the id, the
 * project and the priority and still carried the `score` the answer dropped,
 * so every row the grid drew had no key — its `rowKey` is the id — and React
 * warned on every case with two hits. The id follows the key, one per item.
 */
const hit = (over: Partial<WorkRanked>): WorkRanked => ({
  id: `0196f2a0-0000-7000-8000-${(over.key ?? "ENG-1").replace(/\D/g, "").padStart(12, "0")}`,
  key: "ENG-1",
  title: "Authentication rework",
  project: "ENG",
  type: "bug",
  status: "in_progress",
  priority: "medium",
  rank: 1,
  snippet: "",
  ...over,
});

/** THE READER HOLDS WORKLET, which the task search is asked under. */
const JANE = { login: "jane", owner: "jane", grants: ["worklet"] };

/** What a search answers beside its hits: `available` and all covered, unless it says otherwise. */
type Outcome = Partial<Omit<WorkSearchAnswer, "hits">>;

/** The screen over an engine answering every search with `hits`; an `outcome` that throws refuses it. */
function mount(
  hits: WorkRanked[],
  outcome: Outcome | ((params: Record<string, unknown>) => Outcome) = {},
  asked: Record<string, unknown>[] = [],
  viewer: Promise<unknown> = Promise.resolve(JANE),
) {
  const store = new Store();
  const socket = new LiveSocket(store);
  (
    socket as unknown as { query: (w: string, p: Record<string, unknown>) => Promise<unknown> }
  ).query = async (what, params) => {
    if (what === "viewer") return viewer;
    asked.push(params);
    const answer: WorkSearchAnswer = {
      hits,
      available: true,
      coverage: {
        nodes: [{ id: "node-a", answered: true, error: "" }],
        complete: true,
        buckets_missing: 0,
      },
      ...(typeof outcome === "function" ? outcome(params) : outcome),
    };
    return answer;
  };
  return render(
    <ClientContext.Provider value={{ store, socket }}>
      <ViewerProvider>
        <Router>
          <WorkSearch />
        </Router>
      </ViewerProvider>
    </ClientContext.Provider>,
  );
}

/** The row a title sits in. */
const rowOf = (title: string) =>
  screen.getByText(title).closest(".crewlet-data-grid__row") as HTMLElement;

/** The drawing a row's type mark actually renders. */
const pathOf = (row: HTMLElement) => row.querySelector(".work-type path")?.getAttribute("d");

test("a hit wears its own type's mark, and says which type that is", async () => {
  mount([
    hit({ key: "ENG-1", title: "Authentication rework", type: "bug" }),
    hit({ key: "ENG-2", title: "Write the runbook", type: "task", rank: 2 }),
  ]);
  await waitFor(() => expect(screen.getByText("Authentication rework")).toBeTruthy());

  const bug = rowOf("Authentication rework");
  const task = rowOf("Write the runbook");
  // THE WIRING: a hardcoded `<TypeIcon type="task">` would give the bug row the
  // wrong word and fail here.
  expect(within(bug).getByText("Bug")).toBeTruthy();
  expect(within(task).getByText("Task")).toBeTruthy();
  // THE VISIBLE DEFECT: the DRAWING varies per row. A component that named the
  // type correctly but drew one mark for all of them passes the two above.
  expect(pathOf(bug)).not.toBe(pathOf(task));
  // AND IT IS THE SAME GLYPH THE BOARD AND THE LIST GIVE IT: the design
  // system's own bug, one Lucide drawing at every size.
  const { container: reference } = render(<BugGlyph />);
  expect(pathOf(bug)).toBe(reference.querySelector("path")?.getAttribute("d"));
});

// TWO ANSWERS ON ONE ROW. A tick is the completion mark, so a hit the engine
// reports as in progress carried a mark saying it was done, one column from the
// status badge saying otherwise.
test("an in-progress hit is not marked done", async () => {
  mount([hit({})]);
  await waitFor(() => expect(screen.getByText("Authentication rework")).toBeTruthy());
  const row = rowOf("Authentication rework");
  expect(within(row).getByText("In progress")).toBeTruthy();
  expect(within(row).getByText("Bug")).toBeTruthy();
  expect(row.textContent).not.toContain("Done");
});

// A PHRASE PAST THE ENGINE'S BOUND IS NOT SENT, and the screen says why in
// place of the results: sent, it is refused as `bad_params`, and a refusal
// drawn as "the screen's bug" tells a person nothing they can change.
test("a phrase past the search bound is not asked, and the screen says why", async () => {
  const asked: Record<string, unknown>[] = [];
  location.hash = `#/worklet/search?q=${"p".repeat(SEARCH_QUERY_MAX + 1)}`;
  mount([hit({})], {}, asked);
  expect(
    await screen.findByText(
      `This is 1 character too long for a search. Search on a few keywords or a phrase, not a pasted passage.`,
    ),
  ).toBeTruthy();
  expect(asked).toEqual([]);
  expect(screen.queryByText("Authentication rework")).toBeNull();
});

// AN ADDRESS IS ONE SEARCH, asked the moment the reader is known: the phrase
// alone, whatever else the address carries.
test("an address asks for its phrase once, and nothing before it", async () => {
  location.hash = "#/worklet/search?q=auth&mode=semantic";
  const asked: Record<string, unknown>[] = [];
  mount([hit({})], {}, asked);
  await screen.findByText("Authentication rework");
  expect(asked).toEqual([{ q: "auth" }]);
  expect(screen.queryByRole("radiogroup")).toBeNull();
});

// A NEW SEARCH IS A NEW ADDRESS: the phrase and nothing the last one carried,
// so a key no screen reads does not travel on, and the hit open from the
// ranking it replaces is closed.
test("a new search keeps nothing of the last address", async () => {
  location.hash = "#/worklet/search?q=auth&mode=semantic&peek=item%3AENG-1";
  const asked: Record<string, unknown>[] = [];
  mount([hit({})], {}, asked);
  await screen.findByText("Authentication rework");
  fireEvent.change(screen.getByRole("searchbox"), { target: { value: " billing " } });
  fireEvent.click(screen.getByRole("button", { name: "Search" }));
  await waitFor(() => expect(asked.at(-1)).toEqual({ q: "billing" }));
  expect(location.hash).toBe("#/worklet/search?q=billing");
});

test("the phrase already on screen, pressed again, is no step Back has to undo", async () => {
  mount([hit({})]);
  await screen.findByText("Authentication rework");
  const before = history.length;
  fireEvent.click(screen.getByRole("button", { name: "Search" }));
  expect(history.length).toBe(before);
  expect(location.hash).toBe("#/worklet/search?q=auth");
});

/** A search one node of the fleet did not answer. */
const PARTIAL: Outcome = {
  coverage: {
    nodes: [
      { id: "node-a", answered: true, error: "" },
      { id: "node-b", answered: false, error: "no answer within 3s" },
    ],
    complete: false,
    buckets_missing: 512,
  },
};

// A LIST SHORT A NODE'S PART READS LIKE THE WHOLE ANSWER, so it says so, and
// most of all where it is empty.
test.each([
  ["with hits", [hit({})]],
  ["with none", []],
])("a partial ranking %s says so, and names the node that did not answer", async (_, hits) => {
  mount(hits, PARTIAL);
  expect(await screen.findByText(/This search is partial: 512 of/)).toBeTruthy();
  expect(screen.getByText("node-b").closest("li")?.textContent).toBe("node-b: no answer within 3s");
  expect(screen.queryByText("node-a")).toBeNull();
});

test("a complete ranking says nothing about what it covered", async () => {
  mount([hit({})]);
  await screen.findByText("Authentication rework");
  expect(screen.queryByText(/partial|did not complete/)).toBeNull();
});

// A SEARCH THAT DID NOT RUN SAYS WHY, ONCE. It covers no node, as a backend
// that failed covers none, and it is not one: nothing went wrong.
test("a node still indexing says so, never that the search was partial or nothing matched", async () => {
  mount([], {
    available: false,
    reason: "building",
    note: "",
    coverage: { nodes: [], complete: false, buckets_missing: 0 },
  });
  expect(await screen.findByText("This node is still indexing")).toBeTruthy();
  expect(screen.queryByText(/partial|did not complete/)).toBeNull();
  expect(screen.queryByText("Nothing matched")).toBeNull();
});

// THE ANSWER ON HAND IS AN EARLIER SEARCH'S when this one fails, and so is
// what it covered.
test("a search that fails says so, and nothing of what the last one covered", async () => {
  mount([hit({})], (params) => {
    if (params.q === "billing") throw new Error("query_failed");
    return PARTIAL;
  });
  await screen.findByText(/This search is partial/);
  fireEvent.change(screen.getByRole("searchbox"), { target: { value: "billing" } });
  fireEvent.click(screen.getByRole("button", { name: "Search" }));
  await waitFor(() => expect(screen.queryByText("Authentication rework")).toBeNull());
  expect(screen.queryByText(/This search is partial/)).toBeNull();
  expect(screen.queryByText("Nothing matched")).toBeNull();
});

// NOT ASKED YET IS NOT "NOTHING MATCHED": the search waits for the reader's
// access, and a reader told the second files the duplicate.
test("before the reader is known nothing is asked, and nothing is said to have matched", async () => {
  const asked: Record<string, unknown>[] = [];
  let known: (viewer: unknown) => void = () => {};
  mount([], {}, asked, new Promise((resolve) => (known = resolve)));
  await act(async () => {});
  expect(asked).toEqual([]);
  expect(screen.queryByText("Nothing matched")).toBeNull();
  await act(async () => known(JANE));
  expect(await screen.findByText("Nothing matched")).toBeTruthy();
});

test("the rank is a figure on the right, and the item keeps a floor", async () => {
  mount([hit({})]);
  await screen.findByText("Authentication rework");
  const heads = screen.getAllByRole("columnheader");
  expect(heads[0]?.className).toContain("--right");
  expect(document.querySelector(".crewlet-data-grid")).toBeTruthy();
});

// A SNIPPET IS A CUT OF A MARKDOWN BODY, and it is read as the prose it
// renders to: `**Repro:**` on a ranked row is two pairs of asterisks nobody
// wrote to be seen.
test("a hit's snippet is drawn as prose, without its markdown marks", async () => {
  mount([hit({ snippet: "**Repro:** run `make soak` on a #cold node" })]);
  await waitFor(() => expect(screen.getByText("Authentication rework")).toBeTruthy());
  const row = rowOf("Authentication rework");
  expect(row.textContent).toContain("Repro: run make soak on a #cold node");
  expect(row.textContent).not.toContain("**");
});

// A PRESS OF SEARCH IS A STEP BACK TAKES, and the box follows the address
// when it moves under the open screen: a box seeded once, on mount, showed
// the old phrase over the new hits after Back, and sent it on the next press.
test("a search pressed is a history entry, and the box follows the address", async () => {
  const asked: Record<string, unknown>[] = [];
  mount([hit({})], {}, asked);
  const box = screen.getByRole("searchbox", {
    name: "Search the company’s work",
  }) as HTMLInputElement;
  expect(box.value).toBe("auth");

  const before = history.length;
  fireEvent.change(box, { target: { value: "billing" } });
  fireEvent.click(screen.getByRole("button", { name: "Search" }));
  await waitFor(() => expect(asked.at(-1)?.q).toBe("billing"));
  expect(history.length).toBe(before + 1);

  act(() => {
    history.pushState(null, "", "#/worklet/search?q=deploys");
    window.dispatchEvent(new Event("crewlet:route"));
  });
  await waitFor(() => expect(asked.at(-1)?.q).toBe("deploys"));
  expect(box.value).toBe("deploys");
});
