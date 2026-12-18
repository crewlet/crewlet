/**
 * Deleting a seat's harness memory: asked first, saying what goes with it, and
 * sent as exactly the file or the entry pressed.
 */

import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";

import { DeleteMemoryButton, deleteMemoryWords, recordsKeptWords } from "./HarnessMemoryDelete.tsx";
import { useConnection, useOrg } from "~/lib/store-hooks.ts";
import { useViewer, type ViewerState } from "~/lib/viewer.ts";
import { withDerived } from "~/test/org.ts";

vi.mock("~/lib/store-hooks.ts", () => ({
  useConnection: vi.fn(),
  useOrg: vi.fn(),
  useClient: vi.fn(),
}));
vi.mock("~/lib/viewer.ts", () => ({ useViewer: vi.fn() }));

const JANE: ViewerState = {
  login: "founder",
  grants: ["admin"],
  admin: true,
  worklet: true,
  doclet: true,
  chatlet: true,
  gitlet: true,
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  acts: ["delete_seat_memory"],
  project: "",
  kind: "human",
  unbound: false,
  anonymous: false,
  loading: false,
  asking: false,
  failed: null,
  failedRefusal: null,
  configWriter: true,
  configManagedBy: [],
  assistant: "no_model",
  assistantModel: null,
  assistantReadsImages: false,
  assistantCanAssign: false,
  chatVendors: [],
};

let sent: { tool: string; body: { args: Record<string, unknown> } }[];
let answer: Record<string, unknown>;

beforeEach(() => {
  sent = [];
  answer = { outcome: "applied", position: "CREWLET_EXECUTOR_LOG@1:9" };
  vi.mocked(useViewer).mockReturnValue(JANE);
  vi.mocked(useConnection).mockReturnValue({ connected: true, accessRefused: null } as never);
  vi.mocked(useOrg).mockReturnValue(
    withDerived({
      name: "Nimbus",
      roles: [
        { name: "Ana", handle: "ana", kind: "agent" },
        { name: "Jane Founder", handle: "jane", kind: "human" },
      ],
    }) as never,
  );
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit) => {
      sent.push({
        tool: new URL(url).pathname.split("/").pop()!,
        body: JSON.parse(init.body as string) as never,
      });
      return new Response(JSON.stringify(answer), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    }),
  );
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const mount = (node: React.ReactNode) =>
  render(
    <LayerHost>
      <ToastProvider>{node}</ToastProvider>
    </LayerHost>,
  );

// A FILE'S DELETE ASKS FIRST, says its index lines go and a running job keeps
// what it loaded, and sends the file alone: no `entry`, which would delete
// one entry instead.
test("deleting a file asks first, then sends the seat, harness and path alone", async () => {
  mount(
    <DeleteMemoryButton target={{ handle: "ana", harness: "claude-code", path: "notes.md" }} />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Delete notes.md" }));
  let dialog = await screen.findByRole("dialog", { name: /Delete notes\.md\?/ });
  expect(dialog.textContent).toContain("points to it, as an index does, goes with it");
  expect(dialog.textContent).toContain(
    "keeps what its harness already loaded until its next launch",
  );
  fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(sent).toEqual([]);

  fireEvent.click(screen.getByRole("button", { name: "Delete notes.md" }));
  dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
  await waitFor(() => expect(sent).toHaveLength(1));
  expect(sent[0]!.tool).toBe("delete_seat_memory");
  expect(sent[0]!.body.args).toEqual({ handle: "ana", harness: "claude-code", path: "notes.md" });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
});

// AN ENTRY'S DELETE NAMES ITS KEY, and says its file goes once emptied.
test("deleting an entry sends its key and says an emptied file goes", async () => {
  const target = { handle: "ana", harness: "claude-code", path: "MEMORY.md", entry: "notes.md" };
  expect(deleteMemoryWords(target)).toContain("If it is the file's last, the file goes too");
  mount(<DeleteMemoryButton target={target} />);
  fireEvent.click(screen.getByRole("button", { name: "Delete the entry “notes.md” of MEMORY.md" }));
  const dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
  await waitFor(() => expect(sent).toHaveLength(1));
  expect(sent[0]!.body.args).toEqual(target);
});

// A SKILL'S DELETE SENDS ITS DIRECTORY ALONE, the one path the engine deletes a
// skill by, with no `entry` and nothing naming a file inside it, and says every
// file in it goes.
test("deleting a skill sends its directory as the path and says every file in it goes", async () => {
  const target = { handle: "ana", harness: "claude-code", path: "skills/deploy", skill: true };
  mount(<DeleteMemoryButton target={target} />);
  fireEvent.click(screen.getByRole("button", { name: "Delete the skill skills/deploy" }));
  const dialog = await screen.findByRole("dialog", { name: /Delete the skill skills\/deploy\?/ });
  expect(dialog.textContent).toContain("its directory and every file in it are deleted");
  expect(dialog.textContent).toContain("its curation record where the harness keeps one");
  fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
  await waitFor(() => expect(sent).toHaveLength(1));
  expect(sent[0]!.body.args).toEqual({
    handle: "ana",
    harness: "claude-code",
    path: "skills/deploy",
  });
});

// A SKILL'S RECORD THE ENGINE COULD NOT TAKE IS SAID: the answer's
// `records_kept` names each file still holding the deleted skill's record, in
// the done toast, and an answer naming none adds nothing.
test("a skill's delete names a record file the engine could not take its record out of", async () => {
  expect(recordsKeptWords({ outcome: "applied" })).toBeUndefined();
  expect(recordsKeptWords({ records_kept: [] })).toBeUndefined();
  answer = { ...answer, receipt: { records_kept: ["skills/.usage.json"] } };
  mount(
    <DeleteMemoryButton
      target={{ handle: "ana", harness: "hermes", path: "skills/deploy", skill: true }}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Delete the skill skills/deploy" }));
  const dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
  expect((await screen.findAllByText(/still in skills\/\.usage\.json/)).length).toBeGreaterThan(0);
});
