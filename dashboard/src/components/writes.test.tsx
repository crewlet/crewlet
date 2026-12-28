/**
 * What each write control sends, and when it declines to.
 *
 * `app/writeGate.test.tsx` holds every control's GATING; this holds the
 * change it makes — the arguments the engine receives are the only thing the
 * press is for, and a control that sent the right tool with the wrong
 * argument would be refused on every press.
 */

import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";

import { AssignButton } from "./answers.tsx";
import {
  DeleteViewButton,
  EditProjectButton,
  PinButton,
  RestoreButton,
  SaveViewButton,
} from "./writes.tsx";
import { VIEW_NAME_MAX_BYTES } from "~/contract/work.ts";
import { targetLabel } from "~/lib/work.ts";
import { useConnection, useOrg } from "~/lib/store-hooks.ts";
import { PROJECT_EDIT_HELD } from "~/lib/useWriteAccess.ts";
import { useViewer, type ViewerState } from "~/lib/viewer.ts";
import { pick } from "~/testing.tsx";
import { withDerived } from "~/test/org.ts";
import { settled } from "~/test/settle.ts";

vi.mock("~/lib/store-hooks.ts", () => ({
  useConnection: vi.fn(),
  useOrg: vi.fn(),
  useClient: vi.fn(),
}));
vi.mock("~/lib/viewer.ts", () => ({ useViewer: vi.fn() }));

const JANE: ViewerState = {
  login: "founder",
  grants: ["admin", "worklet", "doclet"],
  admin: true,
  worklet: true,
  doclet: true,
  chatlet: true,
  gitlet: true,
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  acts: [
    "update_work_item",
    "restore_work_item",
    "set_pins",
    "mark_inbox",
    "write_project",
    "save_work_view",
    "delete_work_view",
  ],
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
  chatVendor: null,
  trackerVendor: null,
  knowledgeVendor: null,
};

let sent: { tool: string; body: { request_id: string; args: Record<string, unknown> } }[];

beforeEach(() => {
  sent = [];
  vi.mocked(useViewer).mockReturnValue(JANE);
  vi.mocked(useConnection).mockReturnValue({ connected: true, accessRefused: null } as never);
  vi.mocked(useOrg).mockReturnValue(
    withDerived({
      name: "Nimbus",
      roles: [
        { name: "Ada Okonkwo", handle: "ada", kind: "agent" },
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
      return new Response(
        JSON.stringify({ outcome: "applied", position: "CREWLET_TRACKER_LOG@1:3" }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      );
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

// CONDITIONAL ON WHAT THE PERSON LOOKED AT: the version on screen goes as
// `if_match`, so a colleague's change in between is refused rather than
// overwritten — and the reason goes with an assignee, never without one.
test("assigning names the task, the seat, the version on screen and the reason", async () => {
  mount(<AssignButton item="ENG-42" version={7} assignee="" />);
  fireEvent.click(screen.getByRole("button", { name: "Assign" }));
  const dialog = await screen.findByRole("dialog");
  pick(within(dialog).getByLabelText("Assignee"), /Ada Okonkwo/);
  fireEvent.change(within(dialog).getByLabelText(/Why it is theirs now/), {
    target: { value: "  You wrote the login flow  " },
  });
  fireEvent.click(within(dialog).getByRole("button", { name: "Assign" }));
  await waitFor(() => expect(sent).toHaveLength(1));
  expect(sent[0]!.tool).toBe("update_work_item");
  expect(sent[0]!.body.args).toEqual({
    item: "ENG-42",
    assignee: "ada",
    if_match: 7,
    reason: "You wrote the login flow",
  });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
});

test("assigning to whoever holds it already is declined, and says so", async () => {
  mount(<AssignButton item="ENG-42" version={7} assignee="ada" />);
  fireEvent.click(screen.getByRole("button", { name: "Reassign" }));
  const dialog = await screen.findByRole("dialog");
  const confirm = within(dialog).getByRole("button", { name: "Assign" });
  expect(confirm.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(confirm);
  expect(dialog.textContent).toContain("Choose somebody other than who holds it now.");
  // THE DECLINED PRESS IS HELD TO HAVING SENT NOTHING BY THE SEND AFTER IT: a
  // valid assignment made next is the first request and the only one, which
  // a press that went out anyway — at once or a moment later — would not be.
  pick(within(dialog).getByLabelText("Assignee"), /Jane Founder/);
  fireEvent.click(within(dialog).getByRole("button", { name: "Assign" }));
  await waitFor(() => expect(sent.length).toBeGreaterThan(0));
  await settled(() => sent.length);
  expect(sent.map((s) => s.body.args.assignee)).toEqual(["jane"]);
});

// A GRID DRAWS ONE PER ROW: each is named for its task, so a screen reader's
// list of the page's buttons says which task each brings back.
// THE DIALOG OPENS ON "NOBODY" WHERE NOBODY HOLDS IT: its button said Unassign
// and its reason named a holder, as if the press would take the task off somebody.
test("a task nobody holds offers Assign, never Unassign, until a seat is chosen", async () => {
  mount(<AssignButton item="ENG-42" version={7} assignee="" />);
  fireEvent.click(screen.getByRole("button", { name: "Assign" }));
  const dialog = await screen.findByRole("dialog");
  expect(within(dialog).queryByRole("button", { name: "Unassign" })).toBeNull();
  const confirm = within(dialog).getByRole("button", { name: "Assign" });
  expect(confirm.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(confirm);
  expect(dialog.textContent).toContain("Choose who to assign it to.");
  expect(dialog.textContent).not.toContain("who holds it now");
  expect(sent).toHaveLength(0);
});

test("a task somebody holds offers Unassign once Nobody is chosen", async () => {
  mount(<AssignButton item="ENG-42" version={7} assignee="ada" />);
  fireEvent.click(screen.getByRole("button", { name: "Reassign" }));
  const dialog = await screen.findByRole("dialog");
  pick(within(dialog).getByLabelText("Assignee"), /Nobody/);
  expect(within(dialog).getByRole("button", { name: "Unassign" })).toBeTruthy();
});

test("restoring names the task, in the button's name and in what it sends", async () => {
  mount(<RestoreButton item="ENG-9" />);
  const button = screen.getByRole("button", { name: "Restore ENG-9" });
  expect(button.textContent).toContain("Restore");
  fireEvent.click(button);
  await waitFor(() => expect(sent).toHaveLength(1));
  expect(sent[0]).toMatchObject({ tool: "restore_work_item", body: { args: { item: "ENG-9" } } });
});

// A GESTURE, NEVER THE WHOLE STRIP: `set` would replace every pin, and a
// strip read in another tab before this one moved would drop that tab's.
test("pinning adds the one view and unpinning removes it, never replacing the strip", async () => {
  mount(<PinButton view="v-1" name="Triage" pinned={false} />);
  fireEvent.click(screen.getByRole("button", { name: "Pin" }));
  await waitFor(() => expect(sent).toHaveLength(1));
  expect(sent[0]!.body.args).toEqual({ views: { add: ["v-1"] } });
  cleanup();
  mount(<PinButton view="v-1" name="Triage" pinned />);
  fireEvent.click(screen.getByRole("button", { name: "Unpin" }));
  await waitFor(() => expect(sent).toHaveLength(2));
  expect(sent[1]!.body.args).toEqual({ views: { remove: ["v-1"] } });
});

// A VIEW IS DELETED ONLY ONCE THE READER SAID YES, and by its id: the press
// opens the question, Cancel sends nothing, and Delete view sends the one
// `delete_work_view` naming the view, after which the page is told to leave.
test("deleting a view asks first, then sends its id and nothing else", async () => {
  const left = vi.fn();
  mount(
    <DeleteViewButton view={{ id: "v-9", name: "Triage", personal: false }} onDeleted={left} />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Delete view" }));
  let dialog = await screen.findByRole("dialog", { name: /Delete the view “Triage”\?/ });
  expect(dialog.textContent).toContain("everyone who sees it");
  expect(dialog.textContent).toContain("Nothing brings the view back.");
  fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(sent).toEqual([]);

  fireEvent.click(screen.getByRole("button", { name: "Delete view" }));
  dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("button", { name: "Delete view" }));
  await waitFor(() => expect(sent).toHaveLength(1));
  expect(sent[0]!.tool).toBe("delete_work_view");
  expect(sent[0]!.body.args).toEqual({ id: "v-9" });
  await waitFor(() => expect(left).toHaveBeenCalledTimes(1));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
});

// A VIEW'S NAME PAST THE ENGINE'S CAP IS HELD WHOLE AND SAID, NEVER CUT. The
// field carried `maxLength={80}` — a figure the engine never held, in
// characters rather than its 128 bytes — so a pasted name was cut by the
// browser, silently, short of what the engine would take.
test("a view's name past the engine's cap is held whole and said", async () => {
  mount(<SaveViewButton container="workspace" type="list" params={{}} />);
  fireEvent.click(screen.getByRole("button", { name: "View" }));
  const name = (await screen.findByRole("textbox", { name: "Name" })) as HTMLInputElement;
  const typed = "n".repeat(VIEW_NAME_MAX_BYTES + 20);
  fireEvent.change(name, { target: { value: typed } });
  expect(name.value).toBe(typed);
  expect(document.body.textContent).toContain("This view's name is 20 characters too long.");
  fireEvent.click(screen.getByRole("button", { name: "Save view" }));
  expect(sent).toEqual([]);
  // AND ONE THE OLD 80-CHARACTER CUT WOULD HAVE CLIPPED IS TAKEN WHOLE.
  const long = "v".repeat(100);
  fireEvent.change(name, { target: { value: long } });
  fireEvent.click(screen.getByRole("button", { name: "Save view" }));
  await waitFor(() => expect(sent).toHaveLength(1));
  expect(sent[0]!.body.args.name).toBe(long);
});

// THE LEAD'S DAY, SET OR CLEARED, and nothing else about the project: an
// empty date is the tool's `null`, which clears the target, rather than an
// empty string it would have to coerce — and the day already set is declined,
// so a press always changes something.
test("editing a project sets its target date, and clearing it sends null", async () => {
  mount(<EditProjectButton project="ENG" name="Core platform" target="2031-06-30" />);
  fireEvent.click(screen.getByRole("button", { name: "Edit project" }));
  // THE PROJECT BY ITS NAME, as the page it was pressed on is headed.
  let dialog = await screen.findByRole("dialog", { name: "Edit Core platform" });
  const save = () => within(dialog).getByRole("button", { name: "Save" });
  expect(save().getAttribute("aria-disabled")).toBe("true");
  fireEvent.change(within(dialog).getByLabelText(/Target date/), {
    target: { value: "2031-07-15" },
  });
  fireEvent.click(save());
  await waitFor(() => expect(sent).toHaveLength(1));
  expect(sent[0]).toMatchObject({
    tool: "write_project",
    body: { args: { project: "ENG", target_date: "2031-07-15" } },
  });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  // AND THE DAY AS THE PAGE WRITES IT, never the wire's ISO form.
  expect(document.body.textContent).toContain(
    `Set Core platform's target to ${targetLabel("2031-07-15")}`,
  );
  expect(document.body.textContent).not.toContain("to 2031-07-15");

  fireEvent.click(screen.getByRole("button", { name: "Edit project" }));
  dialog = await screen.findByRole("dialog", { name: "Edit Core platform" });
  fireEvent.click(within(dialog).getByRole("button", { name: "Clear target date" }));
  fireEvent.click(save());
  await waitFor(() => expect(sent).toHaveLength(2));
  expect(sent[1]!.body.args).toEqual({ project: "ENG", target_date: null });
});

// ONLY WHAT MOVED IS SENT, because the engine decides each facet on its own:
// a lead who chose a default assignee is not asked about the archive, and the
// archive is a press that says what it is. Mutation: send every facet and the
// args carry the unchanged target and archive.
test("editing a project sends only the facets that moved, and archiving says so first", async () => {
  mount(
    <EditProjectButton
      project="ENG"
      name="Core platform"
      target="2031-06-30"
      assignee=""
      archived={false}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Edit project" }));
  let dialog = await screen.findByRole("dialog", { name: "Edit Core platform" });
  pick(within(dialog).getByLabelText("Default assignee"), /^Ada Okonkwo/);
  fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
  await waitFor(() => expect(sent).toHaveLength(1));
  expect(sent[0]!.body.args).toEqual({ project: "ENG", default_assignee: "ada" });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(document.body.textContent).toContain("New work in Core platform now lands on Ada Okonkwo");

  fireEvent.click(screen.getByRole("button", { name: "Edit project" }));
  dialog = await screen.findByRole("dialog", { name: "Edit Core platform" });
  fireEvent.click(within(dialog).getByRole("switch", { name: /Archived/ }));
  // THE PRESS THAT TAKES IT OUT OF CIRCULATION NAMES ITSELF, under a callout.
  expect(within(dialog).getByText(/Nobody can file new work in Core platform/)).toBeTruthy();
  fireEvent.click(within(dialog).getByRole("button", { name: "Archive project" }));
  await waitFor(() => expect(sent).toHaveLength(2));
  expect(sent[1]!.body.args).toEqual({ project: "ENG", archived: true });
});

// A PROJECT'S STUCK WINDOW IS THE LEAD'S TO SET HERE (ADR-0162), within the
// engine's bounds: a number outside them is held before Save, and an empty
// field restores the default, which the tool reads as `null`.
test("editing a project sets its stuck window, holds one out of bounds, and clears it", async () => {
  mount(<EditProjectButton project="ENG" name="Core platform" stuck={4} />);
  fireEvent.click(screen.getByRole("button", { name: "Edit project" }));
  let dialog = await screen.findByRole("dialog", { name: "Edit Core platform" });
  const save = () => within(dialog).getByRole("button", { name: "Save" });
  const field = () => within(dialog).getByLabelText(/Stuck after/) as HTMLInputElement;
  expect(field().value).toBe("4");
  fireEvent.change(field(), { target: { value: "200" } });
  expect(save().getAttribute("aria-disabled")).toBe("true");
  expect(
    within(dialog).getAllByText("A whole number of hours from 1 to 168.").length,
  ).toBeGreaterThan(0);
  fireEvent.change(field(), { target: { value: "1" } });
  fireEvent.click(save());
  await waitFor(() => expect(sent).toHaveLength(1));
  expect(sent[0]!.body.args).toEqual({ project: "ENG", stuck_after_hours: 1 });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(document.body.textContent).toContain("Items in Core platform now read stuck after 1 hour");

  fireEvent.click(screen.getByRole("button", { name: "Edit project" }));
  dialog = await screen.findByRole("dialog", { name: "Edit Core platform" });
  fireEvent.change(field(), { target: { value: "" } });
  fireEvent.click(save());
  await waitFor(() => expect(sent).toHaveLength(2));
  expect(sent[1]!.body.args).toEqual({ project: "ENG", stuck_after_hours: null });
});

// THE PROJECT'S OWN RULE, BEFORE ANYTHING IS FILLED: a project's settings
// are its lead's or an admin's, which the engine decides. Held only by the
// act's Worklet access, the button opened the dialog for any Worklet reader,
// who chose a date and was refused at Save.
test("Edit project is held for a reader neither the project's lead nor an admin, and open to its lead", () => {
  const PRIYA: ViewerState = {
    ...JANE,
    login: "priya",
    handle: "priya",
    owner: "priya",
    admin: false,
    grants: ["worklet"],
  };
  vi.mocked(useViewer).mockReturnValue(PRIYA);
  const { unmount } = mount(
    <EditProjectButton project="ENG" name="Core platform" target="" lead="jane" />,
  );
  const held = screen.getByRole("button", { name: "Edit project" });
  expect(held.getAttribute("aria-disabled")).toBe("true");
  expect(document.getElementById(held.getAttribute("aria-describedby")!)?.textContent).toBe(
    PROJECT_EDIT_HELD,
  );
  fireEvent.click(held);
  expect(screen.queryByRole("dialog")).toBeNull();
  unmount();
  mount(<EditProjectButton project="ENG" name="Core platform" target="" lead="priya" />);
  fireEvent.click(screen.getByRole("button", { name: "Edit project" }));
  expect(screen.getByRole("dialog", { name: "Edit Core platform" })).toBeTruthy();
});

// ENTER IS A SUBMIT THE SAVE BUTTON NEVER SEES: the dialog is a form, so a
// second Enter while the first answer is pending reached the write again and
// sent it twice.
test("a project's edit sends once while its answer is pending", async () => {
  let answer!: (r: Response) => void;
  vi.mocked(fetch).mockImplementation(async (url, init) => {
    sent.push({
      tool: new URL(String(url)).pathname.split("/").pop()!,
      body: JSON.parse((init as RequestInit).body as string) as never,
    });
    return new Promise<Response>((resolve) => {
      answer = resolve;
    });
  });
  mount(<EditProjectButton project="ENG" name="Core platform" target="" />);
  fireEvent.click(screen.getByRole("button", { name: "Edit project" }));
  const dialog = await screen.findByRole("dialog", { name: "Edit Core platform" });
  fireEvent.change(within(dialog).getByLabelText(/Target date/), {
    target: { value: "2031-07-15" },
  });
  const form = dialog.closest("form") ?? dialog.querySelector("form")!;
  fireEvent.submit(form);
  await waitFor(() => expect(sent).toHaveLength(1));
  fireEvent.submit(form);
  fireEvent.submit(form);
  answer(
    new Response(JSON.stringify({ outcome: "applied", position: "CREWLET_TRACKER_LOG@1:3" }), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    }),
  );
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(sent).toHaveLength(1);
});
