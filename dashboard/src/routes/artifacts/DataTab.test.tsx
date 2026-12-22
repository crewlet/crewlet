/**
 * The Data panel's rows: what its strip says of a change the engine has not
 * settled, the same words as the sheet's own.
 */

import { afterEach, describe, expect, test, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { ToastProvider } from "@crewlethq/ui";
import type { KeyedAnswer } from "~/lib/keyedWrite.ts";
import {
  QueryError,
  RestError,
  type ArtifactDetail,
  type DataDoc,
  type LiveSocket,
} from "~/protocol/index.ts";
import { ArtifactDataStore } from "~/lib/artifacts/datastore.ts";
import { DataTab } from "./DataTab.tsx";

vi.mock("~/app/router.tsx", () => ({
  useParam: () => ["", () => {}],
  useNavigator: () => () => {},
  useRoute: () => ({ path: [], query: {}, hash: "" }),
}));
vi.mock("~/lib/artifacts/people.ts", () => ({ useArtifactPeople: () => ({ sheetPeople: [] }) }));

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const SCHEMA = {
  role: "editor",
  store: { docs: 1, footprint: 1024 },
  collections: [
    {
      name: "rows",
      title: "Tasks",
      create: "contributor",
      delete: "contributor",
      columns: [{ key: "note", label: "Note", type: "text" }],
    },
  ],
};

const by = { name: "maya", kind: "human" };
const R1: DataDoc = {
  collection: "rows",
  id: "r1",
  fields: { note: "Old" },
  version: 1,
  created_by: by,
  created_at: "2026-10-18T10:00:00Z",
  updated_by: by,
  updated_at: "2026-10-18T10:00:00Z",
};

function draw(answers: KeyedAnswer[]) {
  const query = vi.fn(async (kind: string, params?: { doc?: string }) => {
    if (kind === "artifact_data_schema") return SCHEMA;
    if (kind === "artifact_data") {
      return {
        docs: [R1],
        through: 1,
        position: { stream: "data", generation: 0, seq: 1 },
        complete: true,
      };
    }
    if (kind === "artifact_data_doc") {
      if (params?.doc === R1.id) return R1;
      throw new QueryError("not_found");
    }
    return {};
  });
  const store = new ArtifactDataStore({
    artifact: "a1",
    socket: { query } as unknown as LiveSocket,
    via: { via: "dashboard" },
    clientID: "client-1",
    newKey: () => "key",
    write: async () => answers.shift()!,
    offersRetry: true,
  });
  render(
    <ToastProvider>
      <DataTab
        detail={{ id: "a1", title: "Tracker", role: "editor" } as unknown as ArtifactDetail}
        store={store}
      />
    </ToastProvider>,
  );
  return store;
}

describe("the Data panel's export", () => {
  // AN EXPORT REFUSED IS SAID BY WHO ANSWERED: a gateway's words are not the
  // engine's, so the toast says who answered, never the gateway's detail
  // (`refusalText`).
  // Mutation: toast the read's `message`, and the gateway's detail is said.
  test("an export a gateway refused says who answered", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          new Response(JSON.stringify({ error: "bad_gateway", detail: "Upstream failed" }), {
            status: 502,
            headers: { "Content-Type": "application/json" },
          }),
      ),
    );
    draw([]);
    fireEvent.click(await screen.findByRole("button", { name: "Export CSV" }));
    expect(await screen.findByText("Something in front of the engine answered 502.")).toBeTruthy();
    expect(screen.queryByText(/Upstream failed/)).toBeNull();
  });
});

describe("the Data panel's rows", () => {
  // A CHANGE THAT MAY HAVE LANDED IS NEVER SAID NOT SAVED: Retry is offered
  // while asking again can be answered, and once a Retry is refused for good
  // the change is counted as not confirmed until it is dismissed.
  // Mutation: leave the strip to the kit's words, and it says "Could not
  // save." and then "1 change not saved".
  test("say a change nobody could confirm is not confirmed, never not saved", async () => {
    const store = draw([
      { kind: "unknown", key: "key", text: "Try again." },
      { kind: "refused", text: "Refused", stale: false, error: new RestError(403, {}) },
    ]);
    await screen.findByText("Saved");
    await act(() => store.edit("rows", [{ rowId: "r1", field: "note", value: "New" }]));
    expect(await screen.findByText("Could not confirm.")).toBeTruthy();
    await act(async () => fireEvent.click(screen.getByRole("button", { name: "Retry" })));
    expect(await screen.findByText("1 change not confirmed")).toBeTruthy();
    expect(screen.queryByText(/not saved|Could not save/)).toBeNull();
  });

  // A CHANGE NOT SAVED IS SAID BESIDE ONE NOT CONFIRMED, as the sheet's strip
  // says it. Mutation: hand the strip the let-go cells alone, and it says "1
  // change not confirmed" with two cells marked.
  test("count a change not saved beside one not confirmed", async () => {
    const store = draw([
      { kind: "unknown", key: "key", text: "Try again." },
      { kind: "refused", text: "Refused", stale: false, error: new RestError(403, {}) },
      {
        kind: "refused",
        text: "Refused",
        stale: false,
        error: new RestError(400, { error: "validation_error", detail: "Too long." }),
      },
    ]);
    await screen.findByText("Saved");
    await act(() => store.edit("rows", [{ rowId: "r1", field: "note", value: "New" }]));
    const retry = await screen.findByRole("button", { name: "Retry" });
    await act(async () => fireEvent.click(retry));
    expect(await screen.findByText("1 change not confirmed")).toBeTruthy();
    await act(() => store.edit("rows", [{ rowId: "r1", field: "owner", value: "Too long" }]));
    expect(await screen.findByText("1 change not confirmed, 1 change not saved")).toBeTruthy();
  });
});
