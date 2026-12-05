/**
 * A new sheet, made the way a person makes one: a title, a way in, columns
 * shaped in the grid, and Create, which writes the sheet, its schema and its
 * rows and opens it.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";
import { Router } from "~/app/router.tsx";
import { TestClient } from "~/test/client.tsx";
import { ViewerProvider } from "~/lib/viewer.ts";
import { RETRY_AFTER_MAX_MS } from "~/contract/retry.ts";
import { keyedWrite, type KeyedAnswer, type KeyedRequest } from "~/lib/keyedWrite.ts";
import { RestError } from "~/protocol/index.ts";
import { settled } from "~/test/settle.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";
import { dataRefusalText } from "~/lib/artifacts/words.ts";
import { SheetCreate } from "./SheetCreate.tsx";
import { draftField, openFrame, setDraft } from "../draftTesting.ts";

vi.mock("~/lib/keyedWrite.ts", async () => {
  const actual = await vi.importActual<typeof import("~/lib/keyedWrite.ts")>("~/lib/keyedWrite.ts");
  const write = vi.fn();
  return {
    ...actual,
    keyedWrite: write,
    useKeyedGesture: () => actual.useKeyedGesture(write),
  };
});
vi.mock("~/lib/store-hooks.ts", async () => {
  const actual =
    await vi.importActual<typeof import("~/lib/store-hooks.ts")>("~/lib/store-hooks.ts");
  return { ...actual, useOrg: () => null };
});
const fileArtifactTask = vi.hoisted(() => vi.fn());
vi.mock("./fileTask.ts", async (original) => ({
  ...(await original<typeof import("./fileTask.ts")>()),
  useFileArtifactTask: () => ({ fileArtifactTask, busy: false, refusal: null, held: null }),
}));
vi.mock("./WhoBuildsIt.tsx", () => ({
  useWhoBuildsIt: () => ({
    builders: [{ seat: { handle: "analyst", name: "Analyst" }, suggested: true }],
    seat: "analyst",
    setSeat: () => {},
    project: "ENG",
    setProject: () => {},
    projects: [],
    projectsLoading: false,
  }),
  WhoBuildsIt: () => <p>Agent: Analyst</p>,
}));
// THE BRAND NOTE under Ask an agent reads the company's brand over the
// socket, which these tests, mounted with no client, do not serve.
vi.mock("~/components/brand.tsx", () => ({ BrandAgentNote: () => null }));
vi.mock("~/lib/artifacts/access.ts", async () => {
  const actual = await vi.importActual<typeof import("~/lib/artifacts/access.ts")>(
    "~/lib/artifacts/access.ts",
  );
  return { ...actual, useArtifactAccess: () => ({ can: true, as: "ada", acts: [] }) };
});

const ID = "0192f2c4-3333-7000-8000-00000000000a";
const sent: KeyedRequest[] = [];

beforeEach(() => {
  sent.length = 0;
  vi.mocked(keyedWrite).mockImplementation(async (req: KeyedRequest): Promise<KeyedAnswer> => {
    sent.push(req);
    if (req.method === "POST" && req.path === "/artifacts") {
      return { kind: "done", pending: false, body: { artifact: ID } };
    }
    return { kind: "done", pending: false, body: { verdict: "applied", seq: 1 } };
  });
});
afterEach(cleanup);

function mount(hash = "#/artifacts/new/sheet") {
  location.hash = hash;
  // A CLIENT TO STAND IN: the page reads the folder tree for its Save in.
  return render(
    <TestClient>
      <ViewerProvider>
        <Router>
          <LayerHost>
            <ToastProvider>
              <SheetCreate />
            </ToastProvider>
          </LayerHost>
        </Router>
      </ViewerProvider>
    </TestClient>,
  );
}

const grid = () => screen.getByRole("grid");
const headers = () =>
  within(grid())
    .getAllByRole("columnheader")
    .slice(1)
    .map((h) => h.textContent?.split(",")[0]);
const create = () => screen.getByRole("button", { name: /Create sheet/ });

test("it opens on a blank sheet, the title focused, and Create waits for a title", () => {
  mount();
  expect(document.activeElement).toBe(screen.getByRole("textbox", { name: "Sheet title" }));
  expect(headers()).toEqual(["Name"]);
  expect(screen.getByRole("radio", { name: /Blank/ })).toHaveProperty("checked", true);
  fireEvent.click(create());
  expect(sent).toEqual([]);
  expect(screen.getByText("Give it a title.")).toBeTruthy();
});

test("a template swaps the grid to its columns and examples, which the reader may drop", () => {
  mount();
  fireEvent.click(screen.getByRole("radio", { name: /Tracker/ }));
  expect(headers()).toEqual(["Task", "Owner", "Status", "Priority", "Due", "Notes"]);
  expect(within(grid()).getAllByText("Draft the launch announcement").length).toBeGreaterThan(0);
  fireEvent.click(screen.getByRole("checkbox", { name: "Start with the example rows" }));
  expect(within(grid()).queryAllByText("Draft the launch announcement")).toEqual([]);
  // Back to Blank and to the Tracker again: each keeps its own draft.
  fireEvent.click(screen.getByRole("radio", { name: /Blank/ }));
  expect(headers()).toEqual(["Name"]);
  fireEvent.click(screen.getByRole("radio", { name: /Tracker/ }));
  expect(within(grid()).queryAllByText("Draft the launch announcement")).toEqual([]);
});

test("Create writes the sheet, its schema and its rows in the order drawn, and opens it", async () => {
  mount("#/artifacts/new/sheet?item=ENG-12");
  fireEvent.change(screen.getByRole("textbox", { name: "Sheet title" }), {
    target: { value: "Launch plan" },
  });
  fireEvent.click(screen.getByRole("radio", { name: /Tracker/ }));
  expect(screen.getByText("It will be listed on ENG-12.")).toBeTruthy();
  fireEvent.keyDown(screen.getByRole("textbox", { name: "Sheet title" }), {
    key: "Enter",
    metaKey: true,
  });
  await waitFor(() => expect(location.hash).toBe(`#/artifacts/${ID}`));
  expect(sent.map((r) => `${r.method} ${r.path}`)).toEqual([
    "POST /artifacts",
    `PUT /artifacts/${ID}/data/schema`,
    `POST /artifacts/${ID}/data/writes`,
  ]);
  expect(sent[0]!.body).toEqual({ kind: "sheet", title: "Launch plan", work_item: "ENG-12" });
  const schema = sent[1]!.body as { collections: { name: string; columns: { key: string }[] }[] };
  expect(schema.collections[0]!.name).toBe("tasks");
  const ops = (sent[2]!.body as { ops: { doc: string; fields: { task: string } }[] }).ops;
  expect(ops.map((o) => o.fields.task)).toEqual([
    "Draft the launch announcement",
    "Review the pricing page",
    "Book the customer interviews",
  ]);
  expect(ops.map((o) => o.doc).sort()).toEqual(ops.map((o) => o.doc));
});

// STARTED IN A FOLDER, FILED THERE: New on a folder's page opens the kind's
// page with `?folder=`, the bar says where it will be saved, and the create
// carries the folder (the engine decides whether the reader may file there).
test("a sheet started in a folder is filed in it, and the bar says where it is saved", async () => {
  const folder = "0192f2c4-4444-7000-8000-00000000000b";
  mount(`#/artifacts/new/sheet?folder=${folder}`);
  expect(screen.getAllByRole("button", { name: /Save in/ }).length).toBeGreaterThan(0);
  fireEvent.change(screen.getByRole("textbox", { name: "Sheet title" }), {
    target: { value: "Launch plan" },
  });
  fireEvent.keyDown(screen.getByRole("textbox", { name: "Sheet title" }), {
    key: "Enter",
    metaKey: true,
  });
  await waitFor(() => expect(location.hash).toBe(`#/artifacts/${ID}`));
  expect(sent[0]!.body).toEqual({ kind: "sheet", title: "Launch plan", folder });
});

test("a refused row batch still opens the sheet, and says how many rows went in", async () => {
  vi.mocked(keyedWrite).mockImplementation(async (req: KeyedRequest): Promise<KeyedAnswer> => {
    sent.push(req);
    if (req.path === "/artifacts") return { kind: "done", pending: false, body: { artifact: ID } };
    if (req.path.endsWith("/data/writes")) {
      return { kind: "refused", text: "The store is full.", error: null } as unknown as KeyedAnswer;
    }
    return { kind: "done", pending: false, body: {} };
  });
  mount();
  fireEvent.change(screen.getByRole("textbox", { name: "Sheet title" }), {
    target: { value: "Budget" },
  });
  fireEvent.click(screen.getByRole("radio", { name: /Budget/ }));
  fireEvent.click(create());
  await waitFor(() => expect(location.hash).toBe(`#/artifacts/${ID}`));
  expect(await screen.findByText("The sheet was made, and its rows were not written")).toBeTruthy();
});

// A SPENT WRITE BUDGET IS WAITED OUT FOR THE WAIT IT NAMED, a second at least
// and thirty seconds at most (`throttledWaitMs`). A zero, or no header, sent
// again at once meets the same refusal; an hour unbounded holds the new
// sheet's rows for the hour, and a month, past 2^31-1 ms, fires the timer at
// once: either way the batch's retries are spent in a millisecond.
// Mutations: drop the floor; wait the header unbounded.
test("a row batch the write budget refused is sent again after the wait it named, a second at least and thirty seconds at most", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  try {
    for (const [after, waited] of [
      [null, 1_000],
      [0, 1_000],
      [3, 3_000],
      [3600, RETRY_AFTER_MAX_MS],
      [2592000, RETRY_AFTER_MAX_MS],
    ] as const) {
      const said = `Retry-After: ${after ?? "none"}`;
      sent.length = 0;
      let refused = false;
      vi.mocked(keyedWrite).mockImplementation(async (req: KeyedRequest): Promise<KeyedAnswer> => {
        sent.push(req);
        if (req.path === "/artifacts") {
          return { kind: "done", pending: false, body: { artifact: ID } };
        }
        if (req.path.endsWith("/data/writes") && !refused) {
          refused = true;
          return {
            kind: "refused",
            text: "Slow down",
            stale: false,
            error: new RestError(429, { error: "write_budget" }, after, true),
          };
        }
        return { kind: "done", pending: false, body: { verdict: "applied", seq: 1 } };
      });
      const writes = () => sent.filter((r) => r.path.endsWith("/data/writes")).length;
      const { unmount } = mount();
      fireEvent.change(screen.getByRole("textbox", { name: "Sheet title" }), {
        target: { value: "Launch plan" },
      });
      fireEvent.click(screen.getByRole("radio", { name: /Tracker/ }));
      fireEvent.click(create());
      await settled(() => sent.length);
      expect(writes(), said).toBe(1);
      await act(() => vi.advanceTimersByTimeAsync(waited - 1));
      expect(writes(), said).toBe(1);
      await act(() => vi.advanceTimersByTimeAsync(1));
      await settled(() => sent.length);
      expect(writes(), said).toBe(2);
      expect(location.hash, said).toBe(`#/artifacts/${ID}`);
      unmount();
    }
  } finally {
    vi.useRealTimers();
  }
});

/** The real keyed write, which reads the engine's answers the suite's `fetch` gives. */
const realWrite = (
  await vi.importActual<typeof import("~/lib/keyedWrite.ts")>("~/lib/keyedWrite.ts")
).keyedWrite;

/**
 * The engine's answers to the new sheet's writes: the sheet and its schema
 * made, and each row batch answered by `batch(n)` for its nth request (a
 * Response, a rejection for no answer at all, or null for applied), read by
 * the real keyed write so the wait is read as the engine's answer carries it.
 */
function engineAnswers(batch: (n: number) => Promise<Response> | null) {
  let n = 0;
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => {
      const answer = batch(++n);
      if (answer) return answer;
      return new Response(JSON.stringify({ verdict: "applied", seq: n, op_id: "k" }), {
        status: 200,
        headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
      });
    }),
  );
  vi.mocked(keyedWrite).mockImplementation(async (req: KeyedRequest): Promise<KeyedAnswer> => {
    sent.push(req);
    if (req.path === "/artifacts") return { kind: "done", pending: false, body: { artifact: ID } };
    if (req.path.endsWith("/data/writes")) return realWrite(req);
    return { kind: "done", pending: false, body: {} };
  });
  return () => sent.filter((r) => r.path.endsWith("/data/writes"));
}

/** The engine's 503 for a write it could not decide, with what extra says and its Retry-After. */
function undecided(after: number | null, extra: Record<string, unknown> = {}) {
  return Promise.resolve(
    new Response(
      JSON.stringify({ error: "unavailable", outcome: "unknown", op_id: "k", ...extra }),
      {
        status: 503,
        headers: {
          ...ENGINE_HEADERS,
          "Content-Type": "application/json",
          ...(after === null ? {} : { "Retry-After": String(after) }),
        },
      },
    ),
  );
}

/**
 * Make a sheet titled title from start (a template's name, or rows of a CSV to
 * import), running pressing as Create is about to be pressed.
 */
async function makeSheet(start: RegExp | string[], pressing: () => void = () => {}) {
  mount();
  fireEvent.change(screen.getByRole("textbox", { name: "Sheet title" }), {
    target: { value: "Launch plan" },
  });
  if (start instanceof RegExp) fireEvent.click(screen.getByRole("radio", { name: start }));
  else {
    fireEvent.click(screen.getByRole("radio", { name: /Import a CSV/ }));
    const file = new File([["Task", ...start].join("\n")], "plan.csv", { type: "text/csv" });
    await act(async () => {
      fireEvent.change(document.querySelector('input[type="file"]')!, {
        target: { files: [file] },
      });
    });
    await waitFor(() => expect(headers()).toEqual(["Task"]));
    fireEvent.change(screen.getByRole("textbox", { name: "Sheet title" }), {
      target: { value: "Launch plan" },
    });
  }
  pressing();
  fireEvent.click(create());
  await settled(() => sent.length);
}

// AN UNDECIDED ROW BATCH GOES AGAIN ON THE ENGINE'S WORD: under its key, once
// the wait the engine named has passed and not a millisecond before, a wait
// past thirty seconds bounded there by `retryAfterMs`.
// Mutation: send it again on a wait of the client's own, and it goes before
// the engine's two seconds.
test("a row batch the engine could not decide is sent again under its key after the wait it named, and no sooner", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  try {
    for (const [after, waited] of [
      [2, 2_000],
      [3600, RETRY_AFTER_MAX_MS],
    ] as const) {
      sent.length = 0;
      const writes = engineAnswers((n) => (n === 1 ? undecided(after) : null));
      await makeSheet(/Tracker/);
      const said = `Retry-After: ${after}`;
      expect(writes(), said).toHaveLength(1);
      await act(() => vi.advanceTimersByTimeAsync(waited - 1));
      expect(writes(), said).toHaveLength(1);
      await act(() => vi.advanceTimersByTimeAsync(1));
      await settled(() => sent.length);
      expect(writes(), said).toHaveLength(2);
      expect(writes()[1]!.key, said).toBe(writes()[0]!.key);
      expect(location.hash, said).toBe(`#/artifacts/${ID}`);
      expect(screen.queryByText(/not confirmed|not written/), said).toBeNull();
      cleanup();
    }
  } finally {
    vi.useRealTimers();
  }
});

// NO WAIT NAMED, NOT SENT AGAIN: a zero, an unvouched outcome (which carries
// no Retry-After: sent again it would poll the one node that cannot answer)
// and no answer at all each stop the rows, and the sheet says they are
// unconfirmed, never that they were not written, since the batch may have
// landed.
// Mutations: send it again on a wait of the client's own; say its rows were
// not written.
test("a row batch whose undecided answer named no wait is not sent again, and the sheet says its rows are unconfirmed", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  try {
    for (const [what, answer] of [
      ["a wait of zero", () => undecided(0)],
      ["an unvouched outcome", () => undecided(null, { unvouched: true })],
      ["no answer at all", () => Promise.reject(new TypeError("Failed to fetch"))],
    ] as const) {
      sent.length = 0;
      const writes = engineAnswers((n) => (n === 1 ? answer() : null));
      await makeSheet(/Tracker/);
      await act(() => vi.advanceTimersByTimeAsync(3 * RETRY_AFTER_MAX_MS));
      await settled(() => sent.length);
      expect(writes(), what).toHaveLength(1);
      expect(location.hash, what).toBe(`#/artifacts/${ID}`);
      expect(
        screen.getByText("The sheet was made, and its rows were not confirmed"),
        what,
      ).toBeTruthy();
      expect(
        screen.getByText(
          "Nobody could confirm whether its 3 rows were written. The sheet shows the rows it holds: add any it is missing.",
        ),
        what,
      ).toBeTruthy();
      expect(screen.queryByText(/were not written/), what).toBeNull();
      cleanup();
    }
  } finally {
    vi.useRealTimers();
  }
});

// A BATCH STOPPED UNDECIDED AFTER OTHERS LANDED, or before them, says which
// rows were confirmed, which nobody could confirm and which were never sent.
// Mutation: say the stopped batch's rows were not written, or count them
// with the ones confirmed.
test("a batch stopped undecided says how many rows were confirmed, which were not, and which were never sent", async () => {
  const rows = Array.from({ length: 250 }, (_, i) => `Row ${i + 1}`);
  for (const [stops, title, message] of [
    [
      2,
      "The sheet was made with 100 of 250 rows confirmed",
      "Nobody could confirm whether the next 100 rows were written, and the 50 rows after them were not sent. The sheet shows the rows it holds: add any it is missing.",
    ],
    [
      1,
      "The sheet was made, and its rows were not confirmed",
      "Nobody could confirm whether the first 100 rows were written, and the 150 rows after them were not sent. The sheet shows the rows it holds: add any it is missing.",
    ],
  ] as const) {
    sent.length = 0;
    const writes = engineAnswers((n) =>
      n === stops ? Promise.reject(new TypeError("Failed to fetch")) : null,
    );
    await makeSheet(rows);
    await waitFor(() => expect(location.hash).toBe(`#/artifacts/${ID}`));
    expect(writes()).toHaveLength(stops);
    expect(await screen.findByText(title)).toBeTruthy();
    expect(screen.getByText(message)).toBeTruthy();
    cleanup();
  }
});

/** The engine's answer of status with body, under these headers beside its own. */
function answered(status: number, body: object, headers: Record<string, string> = {}) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { ...ENGINE_HEADERS, "Content-Type": "application/json", ...headers },
    }),
  );
}

// ONCE A BATCH'S ANSWER WAS UNKNOWN, ONLY A LANDED ONE SETTLES IT. The engine
// checks access and takes its write budget before it looks the key up, so a
// refusal of the key sent again says nothing of whether the first sending
// landed: the rows stay unconfirmed, before other batches landed or after,
// and a landed answer after a refused one still confirms them.
// Mutation: word the stop by the batch's last answer alone, and rows that may
// have landed are said not written, for the person to add twice.
test("an undecided row batch whose re-send is refused says its rows are unconfirmed, never not written, until an answer says it landed", async () => {
  const budget = () => answered(429, { error: "write_budget" }, { "Retry-After": "1" });
  const forbidden = () => answered(403, { error: "forbidden", message: "Not yours to write." });
  // THE CLOCK IS FAKED FROM THE PRESS: jsdom reads an imported file on timers
  // of its own, which a clock faked before it never runs.
  const make = async (start: RegExp | string[], batch: (n: number) => Promise<Response> | null) => {
    sent.length = 0;
    const writes = engineAnswers(batch);
    try {
      await makeSheet(start, () => vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] }));
      await act(() => vi.advanceTimersByTimeAsync(3 * RETRY_AFTER_MAX_MS));
      await settled(() => sent.length);
    } finally {
      vi.useRealTimers();
    }
    return writes();
  };
  for (const [what, start, batch, sends, title, message] of [
    [
      "over the write budget on each re-send",
      /Tracker/,
      (n: number) => (n === 1 ? undecided(2) : budget()),
      3,
      "The sheet was made, and its rows were not confirmed",
      "Nobody could confirm whether its 3 rows were written. The sheet shows the rows it holds: add any it is missing.",
    ],
    [
      "refused on access on its re-send",
      /Tracker/,
      (n: number) => (n === 1 ? undecided(2) : forbidden()),
      2,
      "The sheet was made, and its rows were not confirmed",
      "Nobody could confirm whether its 3 rows were written. The sheet shows the rows it holds: add any it is missing.",
    ],
    [
      "refused on access after a batch landed",
      Array.from({ length: 250 }, (_, i) => `Row ${i + 1}`),
      (n: number) => (n === 2 ? undecided(2) : n === 3 ? forbidden() : null),
      3,
      "The sheet was made with 100 of 250 rows confirmed",
      "Nobody could confirm whether the next 100 rows were written, and the 50 rows after them were not sent. The sheet shows the rows it holds: add any it is missing.",
    ],
  ] as const) {
    expect(await make(start, batch), what).toHaveLength(sends);
    expect(location.hash, what).toBe(`#/artifacts/${ID}`);
    expect(screen.getByText(title), what).toBeTruthy();
    expect(screen.getByText(message), what).toBeTruthy();
    expect(screen.queryByText(/not written/), what).toBeNull();
    cleanup();
  }
  const landed = await make(/Tracker/, (n) => (n === 1 ? undecided(2) : n === 2 ? budget() : null));
  expect(landed.map((w) => w.key)).toEqual(Array(3).fill(landed[0]!.key));
  expect(screen.getAllByText("Started “Launch plan”")).not.toHaveLength(0);
  expect(screen.queryByText(/not confirmed|not written/)).toBeNull();
});

// A BATCH THE ENGINE DECIDED AGAINST STOPS THE REST, its rows not written: a
// refusal after others landed counts the rows that went in and gives the
// engine's reason, and a budget still spent after the batch's retries says
// the rows were not written and to wait, never that they are unconfirmed.
// Mutation: word every stop as unconfirmed, and a batch the engine decided
// against reads as one that may have landed.
test("a batch refused, or still over the write budget after its retries, says which rows were written and why the rest were not", async () => {
  const check = (what: string, sends: number, title: string, message: string) => {
    expect(writes(), what).toHaveLength(sends);
    expect(location.hash, what).toBe(`#/artifacts/${ID}`);
    expect(screen.getByText(title), what).toBeTruthy();
    expect(screen.getByText(message), what).toBeTruthy();
    expect(screen.queryByText(/not confirmed/), what).toBeNull();
    cleanup();
  };

  sent.length = 0;
  let writes = engineAnswers((n) =>
    n === 2 ? answered(422, { error: "write_refused", verdict: "invalid" }) : null,
  );
  await makeSheet(Array.from({ length: 250 }, (_, i) => `Row ${i + 1}`));
  await waitFor(() => expect(location.hash).toBe(`#/artifacts/${ID}`));
  check(
    "refused after a batch landed",
    2,
    "The sheet was made with 100 of 250 rows",
    dataRefusalText("invalid"),
  );

  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  try {
    sent.length = 0;
    writes = engineAnswers(() => answered(429, { error: "write_budget" }, { "Retry-After": "1" }));
    await makeSheet(/Tracker/);
    await act(() => vi.advanceTimersByTimeAsync(3 * RETRY_AFTER_MAX_MS));
    await settled(() => sent.length);
    check(
      "over budget through its retries",
      3,
      "The sheet was made, and its rows were not written",
      "Too many changes at once. Wait a moment, then try again.",
    );
  } finally {
    vi.useRealTimers();
  }
});

test("a press on a header opens its settings; Add column appends one and opens it", () => {
  mount();
  fireEvent.click(screen.getByRole("button", { name: "Add column" }));
  expect(headers()).toEqual(["Name", "Column 2"]);
  const dialog = screen.getByRole("dialog", { name: "Column settings for Column 2" });
  fireEvent.change(within(dialog).getByRole("textbox", { name: "Name" }), {
    target: { value: "Due date" },
  });
  expect(headers()).toEqual(["Name", "Due date"]);
  fireEvent.click(within(dialog).getByRole("button", { name: "Use Date" }));
  fireEvent.click(within(dialog).getByRole("button", { name: "Done" }));
  expect(screen.queryByRole("dialog")).toBeNull();
  fireEvent.click(within(grid()).getAllByRole("columnheader")[1]!);
  expect(screen.getByRole("dialog", { name: "Column settings for Name" })).toBeTruthy();
});

test("a CSV is read in the browser, typed by its values, and titles the sheet", async () => {
  mount();
  fireEvent.click(screen.getByRole("radio", { name: /Import a CSV/ }));
  const file = new File(
    ['Gate,Budget,Approved\nSecurity review,"12,500",yes\nLoad test,800,no\n'],
    "launch-gates.csv",
    {
      type: "text/csv",
    },
  );
  const input = document.querySelector<HTMLInputElement>('input[type="file"]')!;
  expect(screen.getByText("Choose a CSV file, or drop one here")).toBeTruthy();
  await act(async () => {
    fireEvent.change(input, { target: { files: [file] } });
  });
  await waitFor(() => expect(headers()).toEqual(["Gate", "Budget", "Approved"]));
  expect(screen.getByRole("textbox", { name: "Sheet title" })).toHaveProperty(
    "value",
    "Launch gates",
  );
  expect(screen.getByText(/2 rows, 3 columns\. Every value fits its column\./)).toBeTruthy();
  expect(within(grid()).getByText("12,500")).toBeTruthy();
});

test("a file that cannot be read as CSV says why, on the page", async () => {
  mount();
  fireEvent.click(screen.getByRole("radio", { name: /Import a CSV/ }));
  const file = new File(['a,b\n1,"never closed\n'], "broken.csv", { type: "text/csv" });
  await act(async () => {
    fireEvent.change(document.querySelector('input[type="file"]')!, { target: { files: [file] } });
  });
  expect(
    await screen.findByText("broken.csv has a quote that is never closed, starting on line 2."),
  ).toBeTruthy();
});

test("Cancel with something typed asks before discarding it", () => {
  mount();
  fireEvent.change(screen.getByRole("textbox", { name: "Sheet title" }), {
    target: { value: "Plan" },
  });
  fireEvent.click(screen.getAllByRole("button", { name: "Cancel" })[0]!);
  expect(screen.getByRole("alertdialog", { name: "Discard this sheet?" })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Discard" }));
  expect(location.hash).toBe("#/artifacts");
});

test("Ask an agent opens the hand-off beside the grid, files a task with the brief, and lands on it", async () => {
  fileArtifactTask.mockResolvedValue({ item: "ENG-42", key: "ENG-42", linked: null });
  mount();
  fireEvent.change(screen.getByRole("textbox", { name: "Sheet title" }), {
    target: { value: "Hiring pipeline" },
  });
  fireEvent.click(screen.getAllByRole("button", { name: "Ask an agent" })[0]!);
  const panel = screen.getByRole("complementary", { name: "Ask an agent" });
  // THE PAGE STAYS: the grid and the row policy are still there beside it.
  expect(screen.getByRole("grid")).toBeTruthy();
  expect(screen.getByText("Who can change rows")).toBeTruthy();
  const ask = within(panel).getByRole("button", { name: "Ask" });
  fireEvent.click(ask);
  expect(fileArtifactTask).not.toHaveBeenCalled();
  expect(within(panel).getAllByText("Say what the sheet should hold.").length).toBeGreaterThan(0);
  // AN UNTOUCHED BLANK GRID says nothing the brief does not: only the title goes.
  expect(within(panel).getByText("“Hiring pipeline”")).toBeTruthy();
  expect(within(panel).queryByText(/columns?$/)).toBeNull();
  fireEvent.click(within(panel).getByRole("button", { name: "Hiring pipeline" }));
  fireEvent.click(ask);
  await waitFor(() => expect(location.hash).toBe("#/worklet/ENG-42"));
  expect(fileArtifactTask).toHaveBeenCalledWith({
    kind: "sheet",
    title: "Hiring pipeline",
    brief: "A hiring pipeline: each candidate's role, stage, interviewer and next step.",
    seat: "analyst",
    project: "ENG",
  });
  expect(sent).toEqual([]);
});

test("the columns shaped in the grid go to the agent with the brief", async () => {
  fileArtifactTask.mockResolvedValue({ item: "ENG-43", key: "ENG-43", linked: null });
  mount();
  fireEvent.change(screen.getByRole("textbox", { name: "Sheet title" }), {
    target: { value: "Launch" },
  });
  fireEvent.click(screen.getByRole("radio", { name: /Tracker/ }));
  fireEvent.click(screen.getAllByRole("button", { name: "Ask an agent" })[0]!);
  const panel = screen.getByRole("complementary", { name: "Ask an agent" });
  expect(within(panel).getByText(/^\d+ columns/)).toBeTruthy();
  fireEvent.change(within(panel).getByRole("textbox", { name: "What should the sheet hold?" }), {
    target: { value: "The launch gates." },
  });
  fireEvent.click(within(panel).getByRole("button", { name: "Ask" }));
  await waitFor(() => expect(fileArtifactTask).toHaveBeenCalled());
  const brief = fileArtifactTask.mock.calls.at(-1)![0].brief as string;
  expect(brief.startsWith("The launch gates.\n\nStart from these columns:\n- ")).toBe(true);
});

// WHAT IS SHAPED IS THE ASSISTANT'S TO READ, and a change it proposes picks
// the way in as a press of its card would; the grid stays the reader's.
test("the sheet being made is the assistant's to read, and a draft.set picks its template", async () => {
  openFrame("artifacts-new");
  mount();
  expect(draftField("start")).toMatchObject({ value: "blank", editable: true });
  expect(draftField("columns")).toMatchObject({ value: "Name (Text)", kind: "list" });
  expect(draftField("columns")).not.toHaveProperty("editable");
  expect(setDraft({ title: "Launch tracker", start: "tracker" })).toMatchObject({
    outcome: "applied",
  });
  expect(headers()).toEqual(["Task", "Owner", "Status", "Priority", "Due", "Notes"]);
  expect(screen.getByRole("textbox", { name: "Sheet title" })).toHaveProperty(
    "value",
    "Launch tracker",
  );
  await waitFor(() => expect(draftField("start")?.value).toBe("tracker"));
  expect(setDraft({ columns: "Task" })).toMatchObject({ outcome: "invalid" });
});
