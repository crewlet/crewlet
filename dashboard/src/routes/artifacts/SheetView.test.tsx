import { afterEach, describe, expect, test, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import type { KeyedAnswer, KeyedRequest } from "~/lib/keyedWrite.ts";
import {
  QueryError,
  RestError,
  type ArtifactDetail,
  type DataDoc,
  type LiveSocket,
} from "~/protocol/index.ts";
import { ArtifactDataStore } from "~/lib/artifacts/datastore.ts";
import type { ArtifactRoom } from "~/lib/artifacts/room.ts";
import type { PresenceReport } from "./presence.ts";
import { SheetView, unconfirmedSyncWords } from "./SheetView.tsx";

vi.mock("~/app/router.tsx", () => ({
  useParam: () => ["", () => {}],
  useNavigator: () => () => {},
  useRoute: () => ({ path: [], query: {}, hash: "" }),
}));
vi.mock("~/lib/store-hooks.ts", () => ({ useConnection: () => ({ connected: true }) }));
vi.mock("~/lib/useQuery.ts", () => ({
  useQuery: () => ({ data: null, loading: false, error: null }),
}));
const schemaWrite = vi.fn();
vi.mock("~/lib/keyedWrite.ts", async () => {
  const actual = await vi.importActual<typeof import("~/lib/keyedWrite.ts")>("~/lib/keyedWrite.ts");
  return {
    ...actual,
    useKeyedGesture: () => ({ run: schemaWrite, busy: false, answer: null, reset: () => {} }),
  };
});
vi.mock("~/lib/artifacts/people.ts", () => ({
  useArtifactPeople: () => ({ sheetPeople: [] }),
  cellPresence: () => [],
}));

afterEach(cleanup);

const SCHEMA = {
  role: "editor",
  collections: [
    {
      name: "rows",
      title: "Tasks",
      create: "contributor",
      delete: "contributor",
      columns: [
        { key: "note", label: "Note", type: "text" },
        { key: "task", label: "Task", type: "text", required: true },
      ],
    },
  ],
};

/** A row of the sheet's one collection, as the engine holds it. */
function row(id: string, fields: Record<string, unknown>): DataDoc {
  const by = { name: "maya", kind: "human" };
  const at = "2026-10-18T10:00:00Z";
  return {
    collection: "rows",
    id,
    fields,
    version: 1,
    created_by: by,
    created_at: at,
    updated_by: by,
    updated_at: at,
  };
}

function draw(
  schema: unknown,
  write: (req: KeyedRequest) => Promise<KeyedAnswer>,
  docs: DataDoc[] = [],
) {
  const query = vi.fn(async (kind: string, params?: { doc?: string }) => {
    if (kind === "artifact_data_schema") return schema;
    if (kind === "artifact_data") {
      return {
        docs,
        through: 1,
        position: { stream: "data", generation: 0, seq: 1 },
        complete: true,
      };
    }
    if (kind === "artifact_data_doc") {
      const held = docs.find((d) => d.id === params?.doc);
      if (!held) throw new QueryError("not_found");
      return held;
    }
    return {};
  });
  const store = new ArtifactDataStore({
    artifact: "a1",
    socket: { query } as unknown as LiveSocket,
    via: { via: "dashboard" },
    clientID: "client-1",
    newKey: () => "key",
    write,
    offersRetry: true,
  });
  render(
    <SheetView
      detail={{ id: "a1", title: "Tracker", role: "editor" } as unknown as ArtifactDetail}
      store={store}
      room={{ others: [] } as unknown as ArtifactRoom}
      presence={{ at: () => {} } as unknown as PresenceReport}
      drawn={[]}
    />,
  );
  return store;
}

describe("Add row", () => {
  test("on a sheet with a required column writes nothing, names what it needs and takes the cursor there", async () => {
    const write = vi.fn(async (): Promise<KeyedAnswer> => {
      throw new Error("nothing should be written");
    });
    draw(SCHEMA, write);
    fireEvent.click(await screen.findByRole("button", { name: "Add row" }));
    expect(await screen.findByText("Row 1 needs Task before it saves.")).toBeTruthy();
    expect(write).not.toHaveBeenCalled();
    await waitFor(() => expect(document.activeElement?.getAttribute("aria-colindex")).toBe("3"));
    expect(document.activeElement?.getAttribute("role")).toBe("gridcell");
  });

  test("a refused add says why on the strip instead of Saved", async () => {
    const store = draw(
      {
        role: "editor",
        collections: [
          { ...SCHEMA.collections[0], columns: [{ key: "note", label: "Note", type: "text" }] },
        ],
      },
      async () => ({
        kind: "refused",
        text: "Refused",
        stale: false,
        error: new RestError(409, {
          error: "quota_exceeded",
          verdict: "quota",
          detail: "This sheet is full.",
        }),
      }),
    );
    fireEvent.click(await screen.findByRole("button", { name: "Add row" }));
    expect(await screen.findByText(/^Not saved: /)).toBeTruthy();
    expect(screen.queryByText("Saved")).toBeNull();
    act(() => fireEvent.click(screen.getByRole("button", { name: "Dismiss" })));
    expect(store.addNotice).toBeNull();
    expect(await screen.findByText("Saved")).toBeTruthy();
  });
});

describe("a change nobody could confirm", () => {
  const NOTES = {
    role: "editor",
    collections: [
      { ...SCHEMA.collections[0], columns: [{ key: "note", label: "Note", type: "text" }] },
    ],
  };
  const unknown: KeyedAnswer = { kind: "unknown", key: "key", text: "Try again." };
  const noAccess: KeyedAnswer = {
    kind: "refused",
    text: "Refused",
    stale: false,
    error: new RestError(403, { error: "forbidden" }),
  };

  // IT MAY HAVE LANDED, so the strip never says it was not saved: Retry is
  // offered while asking again can be answered, and once a Retry is refused
  // for good the change is counted as not confirmed until it is dismissed.
  // Mutation: leave the strip to the kit's words, and it says "Could not
  // save." and then "1 change not saved".
  test("is said not confirmed on the strip, with Retry, and with Dismiss once a Retry is refused", async () => {
    const answers = [unknown, noAccess];
    const store = draw(NOTES, async () => answers.shift()!, [row("r1", { note: "Old" })]);
    await screen.findByText("Saved");
    await act(() => store.edit("rows", [{ rowId: "r1", field: "note", value: "New" }]));
    expect(await screen.findByText("Could not confirm.")).toBeTruthy();
    await act(async () => fireEvent.click(screen.getByRole("button", { name: "Retry" })));
    expect(await screen.findByText("1 change not confirmed")).toBeTruthy();
    expect(screen.queryByText(/not saved|Could not save/)).toBeNull();
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    act(() => fireEvent.click(screen.getByRole("button", { name: "Dismiss" })));
    expect(await screen.findByText("Saved")).toBeTruthy();
  });

  // NEVER THE KIT'S "Could not save." OR "not saved" of a change that may
  // have landed: a Retry's own words while one is offered, and the cells no
  // Retry will send counted as not confirmed, beside every other refused cell
  // counted as not saved.
  // Mutations: answer null for either, and the strip falls back to the kit's;
  // count the cells let go alone, and the change not saved goes unsaid.
  test("the strip's words: a Retry's first, then the cells no Retry will send, then those not saved", () => {
    expect(unconfirmedSyncWords(2, 3, 5)).toBe("Could not confirm.");
    expect(unconfirmedSyncWords(0, 1, 1)).toBe("1 change not confirmed");
    expect(unconfirmedSyncWords(0, 3, 3)).toBe("3 changes not confirmed");
    expect(unconfirmedSyncWords(0, 1, 2)).toBe("1 change not confirmed, 1 change not saved");
    expect(unconfirmedSyncWords(0, 2, 5)).toBe("2 changes not confirmed, 3 changes not saved");
    expect(unconfirmedSyncWords(0, 0, 2)).toBeNull();
  });

  // A CHANGE NOT SAVED IS SAID BESIDE ONE NOT CONFIRMED: once a cell is let
  // go, a later edit the engine refuses on its first sending is counted on
  // the strip too, never hidden behind the let-go cell's words.
  // Mutation: count the let-go cells alone, and the strip says "1 change not
  // confirmed" with two cells marked.
  test("counts a change not saved beside one not confirmed", async () => {
    const invalid: KeyedAnswer = {
      kind: "refused",
      text: "Refused",
      stale: false,
      error: new RestError(400, {
        error: "validation_error",
        detail: "The value does not fit this column.",
      }),
    };
    const answers = [unknown, noAccess, invalid];
    const store = draw(NOTES, async () => answers.shift()!, [
      row("r1", { note: "Old" }),
      row("r2", { note: "Two" }),
    ]);
    await screen.findByText("Saved");
    await act(() => store.edit("rows", [{ rowId: "r1", field: "note", value: "New" }]));
    await act(async () => fireEvent.click(screen.getByRole("button", { name: "Retry" })));
    expect(await screen.findByText("1 change not confirmed")).toBeTruthy();
    await act(() => store.edit("rows", [{ rowId: "r2", field: "note", value: "Too long" }]));
    expect(await screen.findByText("1 change not confirmed, 1 change not saved")).toBeTruthy();
  });

  // A NEW ROW WITH NO CELL TO SAY IT ON says it on the strip, never "Saved".
  // Mutation: set no notice for it, and the strip reads "Saved".
  test("adding a row is said on the strip once its Retry is refused", async () => {
    const answers = [unknown, noAccess];
    const store = draw(NOTES, async () => answers.shift()!);
    fireEvent.click(await screen.findByRole("button", { name: "Add row" }));
    expect(await screen.findByText("Could not confirm.")).toBeTruthy();
    await act(async () => fireEvent.click(screen.getByRole("button", { name: "Retry" })));
    expect(
      await screen.findByText(
        "A new row could not be confirmed, and sending it again was refused. You can view this but not change it.",
      ),
    ).toBeTruthy();
    expect(screen.queryByText("Saved")).toBeNull();
    act(() => fireEvent.click(screen.getByRole("button", { name: "Dismiss" })));
    expect(store.addNotice).toBeNull();
  });
});

describe("an empty sheet", () => {
  // A SHEET IS ONE TABLE: its editor names the columns in the sheet itself,
  // in words, and the one collection behind them is written for them. Set up
  // columns opened the Data panel's schema editor, which asked for a
  // lowercase collection name before a single column.
  test("names its columns in place and saves them as the sheet's one table", async () => {
    schemaWrite.mockReset();
    schemaWrite.mockResolvedValue({ kind: "done", pending: false, body: {} });
    const write = vi.fn(async (): Promise<KeyedAnswer> => {
      throw new Error("no row is written");
    });
    draw({ role: "editor", collections: [] }, write);
    expect(await screen.findByText("No columns yet")).toBeTruthy();
    expect(screen.queryByText(/collection/i)).toBeNull();
    const save = screen.getByRole("button", { name: "Save columns" });
    expect(save.getAttribute("aria-disabled")).toBe("true");
    fireEvent.change(screen.getByRole("textbox", { name: "Column 1" }), {
      target: { value: "Team" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Add a column" }));
    fireEvent.change(screen.getByRole("textbox", { name: "Column 2" }), {
      target: { value: "Due date" },
    });
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Save columns" }));
    });
    expect(schemaWrite).toHaveBeenCalledOnce();
    const req = schemaWrite.mock.calls[0]![0];
    expect(req).toMatchObject({ method: "PUT", path: "/artifacts/a1/data/schema" });
    expect(req.body.collections).toHaveLength(1);
    expect(req.body.collections[0]).toMatchObject({ name: "rows", preset: "shared" });
    expect(req.body.collections[0].columns).toEqual([
      { key: "team", type: "text", label: "Team", primary: true },
      { key: "due_date", type: "text", label: "Due date" },
    ]);
  });

  test("two names that would be one column are held, said in the names typed", async () => {
    draw({ role: "editor", collections: [] }, vi.fn());
    fireEvent.change(await screen.findByRole("textbox", { name: "Column 1" }), {
      target: { value: "Due date" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Add a column" }));
    fireEvent.change(screen.getByRole("textbox", { name: "Column 2" }), {
      target: { value: "Due-date" },
    });
    const save = screen.getByRole("button", { name: "Save columns" });
    expect(save.getAttribute("aria-disabled")).toBe("true");
    expect(document.getElementById(save.getAttribute("aria-describedby")!)?.textContent).toBe(
      "“Due date” and “Due-date” would be the same column. Rename one.",
    );
  });

  test("a reader who cannot edit is told who sets the columns up", async () => {
    draw({ role: "viewer", collections: [] }, vi.fn());
    expect(
      await screen.findByText("The people who can edit this sheet set up its columns."),
    ).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Save columns" })).toBeNull();
  });
});
